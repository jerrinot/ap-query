package main

import (
	"cmp"
	"fmt"
	"io"
	"slices"
	"strings"

	"go.starlark.net/starlark"
)

// Listing records does not need a timestamped copy of every stack sample.
// Load each list on demand and share it with profiles derived from open().
type scriptRecords struct {
	data         []byte
	users        *parsedProfile
	queries      []*querySummary
	spans        []spanEvent
	maxSpanNanos int64
}

func (p *starlarkProfile) methodQueries(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var n int
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "n?", (*countValue)(&n)); err != nil {
		return nil, err
	}
	if p.records == nil {
		return nil, fmt.Errorf("queries requires JFR data")
	}
	if p.records.queries == nil {
		c := newQueryCollector(-1, nil)
		errOut := scriptIO(thread).err
		if err := c.parse(p.records.data, errOut); err != nil {
			return nil, err
		}
		p.records.queries, _ = c.rows(nil, nil, 0, errOut)
	}
	window := durationWindow{fromNanos: p.scopeOrigin(), toNanos: p.scopeEnd(-1)}
	var out []starlark.Value
	for _, q := range p.records.queries {
		if window.contains(q.offset) && strings.Contains(q.thread, p.userThread) {
			out = append(out, &scriptQuery{querySummary: q})
			if len(out) == n {
				break
			}
		}
	}
	return starlark.NewList(out), nil
}

func (p *starlarkProfile) spanSource(method string, errOut io.Writer) ([]spanEvent, error) {
	if p.records == nil {
		return nil, fmt.Errorf("%s requires JFR data", method)
	}
	if p.records.spans == nil && p.parsed.spanCount > 0 {
		rec, err := parseJFR(p.records.data, nil, parseOpts{collectSpans: true, errOut: errOut})
		if err != nil {
			return nil, err
		}
		p.records.spans = rec.spans
		slices.SortStableFunc(p.records.spans, func(a, b spanEvent) int { return cmp.Compare(a.offsetNanos, b.offsetNanos) })
		for i := range rec.spans {
			p.records.maxSpanNanos = max(p.records.maxSpanNanos, rec.spans[i].durationNanos)
		}
	}
	spans := p.records.spans
	if p.scope == nil {
		return spans, nil
	}
	// Look back by the longest span so the window includes overlapping tasks.
	byStart := func(s spanEvent, t int64) int { return cmp.Compare(s.offsetNanos, t) }
	lo, _ := slices.BinarySearchFunc(spans, p.scopeOrigin()-p.records.maxSpanNanos, byStart)
	hi, _ := slices.BinarySearchFunc(spans, p.scopeEnd(-1), byStart)
	return spans[lo:hi], nil
}

func (p *starlarkProfile) includesSpan(s spanEvent) bool {
	window := durationWindow{fromNanos: p.scopeOrigin(), toNanos: p.scopeEnd(-1)}
	return strings.Contains(s.thread, p.userThread) && window.overlaps(s.offsetNanos, s.durationNanos)
}

func (p *starlarkProfile) methodSpans(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var tag string
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "tag?", &tag); err != nil {
		return nil, err
	}
	filter, err := parseSpanFilter(tag, "")
	if err != nil {
		return nil, err
	}
	spans, err := p.spanSource(b.Name(), scriptIO(thread).err)
	if err != nil {
		return nil, err
	}
	var out []starlark.Value
	for i := range spans {
		s := &spans[i]
		if p.includesSpan(*s) && filter.matches(s) {
			out = append(out, &scriptSpan{spanEvent: s})
		}
	}
	return starlark.NewList(out), nil
}

func (p *starlarkProfile) methodSpan(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var tag string
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "tag", &tag); err != nil {
		return nil, err
	}
	if tag == "" {
		return nil, fmt.Errorf("span requires a tag")
	}
	filter, err := parseSpanFilter(tag, "")
	if err != nil {
		return nil, err
	}
	errOut := scriptIO(thread).err
	spans, err := p.spanSource(b.Name(), errOut)
	if err != nil {
		return nil, err
	}
	index := newSpanIndex(spans, filter)
	child, err := p.selectIntervals(index, errOut)
	if err != nil {
		return nil, err
	}
	child.spanFilters = append(slices.Clip(p.spanFilters), index)
	return child, nil
}

// Keep the raw numbers until the script reads a field. In particular,
// counting slow queries never needs to build all the reader dictionaries.
type scriptQuery struct {
	starlarkBase
	*querySummary
}

func scriptMeasurement(n int64) starlark.Value {
	if n < 0 {
		return starlark.None
	}
	return starlark.MakeInt64(n)
}

var queryAttrs = newAttrSpec("Query", map[string]func(*scriptQuery) starlark.Value{
	"id":             func(q *scriptQuery) starlark.Value { return starlark.MakeInt64(q.id) },
	"offset":         func(q *scriptQuery) starlark.Value { return starlark.Float(float64(q.offset) / 1e9) },
	"thread":         func(q *scriptQuery) starlark.Value { return starlark.String(q.thread) },
	"outcome":        func(q *scriptQuery) starlark.Value { return starlark.String(q.outcome) },
	"elapsed_ns":     func(q *scriptQuery) starlark.Value { return starlark.MakeInt64(q.elapsed) },
	"client_wait_ns": func(q *scriptQuery) starlark.Value { return scriptMeasurement(q.wait) },
	"open_ns":        func(q *scriptQuery) starlark.Value { return scriptMeasurement(q.open) },
	"first_ns":       func(q *scriptQuery) starlark.Value { return scriptMeasurement(q.first) },
	"reduce_ns":      func(q *scriptQuery) starlark.Value { return scriptMeasurement(q.reduce) },
	"minor":          func(q *scriptQuery) starlark.Value { return scriptMeasurement(q.minor) },
	"major":          func(q *scriptQuery) starlark.Value { return scriptMeasurement(q.major) },
	"readers": func(q *scriptQuery) starlark.Value {
		readers := make([]starlark.Value, len(q.readers))
		for i, data := range q.readers {
			readers[i] = scriptFields(userEvent{data: data})
		}
		return starlark.NewList(readers)
	},
})

func (q *scriptQuery) String() string {
	return fmt.Sprintf("Query(%d, %s)", q.id, queryDuration(q.elapsed))
}
func (q *scriptQuery) Type() string                             { return queryAttrs.typeName }
func (q *scriptQuery) Hash() (uint32, error)                    { return queryAttrs.hash() }
func (q *scriptQuery) Attr(name string) (starlark.Value, error) { return queryAttrs.attr(q, name) }
func (q *scriptQuery) AttrNames() []string                      { return queryAttrs.attrNames() }

type scriptSpan struct {
	starlarkBase
	*spanEvent
}

var spanAttrs = newAttrSpec("Span", map[string]func(*scriptSpan) starlark.Value{
	"tag":         func(s *scriptSpan) starlark.Value { return starlark.String(s.tag) },
	"offset":      func(s *scriptSpan) starlark.Value { return starlark.Float(float64(s.offsetNanos) / 1e9) },
	"duration_ns": func(s *scriptSpan) starlark.Value { return starlark.MakeInt64(s.durationNanos) },
	"thread":      func(s *scriptSpan) starlark.Value { return starlark.String(s.thread) },
	"tid":         func(s *scriptSpan) starlark.Value { return starlark.MakeUint64(s.tid) },
})

func (s *scriptSpan) String() string {
	return fmt.Sprintf("Span(%q, %s)", s.tag, queryDuration(s.durationNanos))
}
func (s *scriptSpan) Type() string                             { return spanAttrs.typeName }
func (s *scriptSpan) Hash() (uint32, error)                    { return spanAttrs.hash() }
func (s *scriptSpan) Attr(name string) (starlark.Value, error) { return spanAttrs.attr(s, name) }
func (s *scriptSpan) AttrNames() []string                      { return spanAttrs.attrNames() }
