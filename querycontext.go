package main

import (
	"cmp"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"text/tabwriter"
)

// Keep intervals for one query and reader mapping times for all workers.
// In a second pass the query's spans and snapshot are known, so we can
// skip unrelated stacks and look for related activity on other workers.
type queryContext struct {
	spans    []spanEvent
	faults   map[string]*phaseFaults
	mappings map[uint64][]readerMapping
}

type phaseFaults struct {
	minor, major, user, sys int64
}

type readerMapping struct {
	at, refs int64
}

func newQueryContext() *queryContext {
	return &queryContext{faults: make(map[string]*phaseFaults), mappings: make(map[uint64][]readerMapping)}
}

func (c *queryContext) addFaults(phase string, e userEvent, minor, major int64) error {
	f := c.faults[phase]
	if f == nil {
		f = &phaseFaults{}
		c.faults[phase] = f
	}
	// The collector has already checked the query-wide sums for overflow.
	f.minor += minor
	f.major += major
	addCPU := func(dst *int64, key string) bool {
		us := queryNumber(e, key)
		if us < 0 || *dst < 0 {
			// A partial sum would understate CPU across the recorded intervals.
			*dst = -1
			return true
		}
		return us <= math.MaxInt64/1000 && addQueryValue(dst, us*1000)
	}
	if !addCPU(&f.user, "user_us") || !addCPU(&f.sys, "sys_us") {
		return fmt.Errorf("%s CPU time overflow", phase)
	}
	return nil
}

func (c *queryContext) addMapping(e userEvent) {
	if tag, _ := e.field("tag"); tag == "MMAP_TABLE_READER" {
		c.mappings[e.tid] = append(c.mappings[e.tid], readerMapping{e.offsetNanos, queryNumber(e, "old_refs")})
	}
}

func (c *queryContext) print(out io.Writer, data []byte, q *querySummary, top int) error {
	r := c.related(q)
	opts := parseOpts{sampleSpans: newSpanIndex(c.spans, nil)}
	if len(r.mappings) > 0 {
		opts.onSpan = r.addSpan
	}
	if r.reader.table >= 0 {
		opts.userTypes = []string{walOperation, "questdb.partition.merge"}
		if len(r.mappings) > 0 {
			opts.userTypes = append(opts.userTypes, queryReader)
		}
		opts.onUser = r.addEvent
	}
	p, err := parseJFR(data, map[string]struct{}{"wall": {}, "cpu": {}}, opts)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "Query %d elapsed=%s wait=%s outcome=%s end=%.6fs\n", q.id, queryDuration(q.elapsed), queryDuration(q.wait), q.outcome, float64(q.offset)/1e9)
	if len(q.readers) > 0 {
		fmt.Fprintln(out, "Reader", q.readerText())
	}
	if err := c.printPhases(out, q, p); err != nil {
		return err
	}
	if r.multiple {
		fmt.Fprintln(out, "Multiple snapshots. Use --where table_id=... to select a snapshot.")
	}
	return r.print(out, top)
}

func (c *queryContext) printPhases(out io.Writer, q *querySummary, p *parsedProfile) error {
	if len(c.spans) == 0 && len(c.faults) == 0 {
		fmt.Fprintln(out, "No recorded query phases.")
		return nil
	}
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "PHASE\tSTART\tTHREAD\tWORK\tMINOR\tMAJOR\tUSER_CPU\tSYS_CPU\tTOP SELF")
	for _, phase := range []struct {
		name string
		work int64
	}{{"open", q.open}, {"first", q.first}, {"reduce", q.reduce}} {
		f := c.faults[phase.name]
		if phase.work < 0 && f == nil {
			continue
		}
		if f == nil {
			f = &phaseFaults{-1, -1, -1, -1}
		}
		var spans []spanEvent
		for _, s := range c.spans {
			if _, name := queryTag(s.tag); name == phase.name {
				spans = append(spans, s)
			}
		}
		start, thread, hot := "-", "-", "-"
		if len(spans) > 0 {
			first := slices.MinFunc(spans, func(a, b spanEvent) int { return cmp.Compare(a.offsetNanos, b.offsetNanos) })
			start = fmt.Sprintf("%.6fs", float64(first.offsetNanos)/1e9)
			thread = displayUserText(cmp.Or(first.thread, "-"))
			index := newSpanIndex(spans, nil)
			if n := len(index.byTid); n > 1 {
				thread = fmt.Sprintf("%d threads", n)
			}
			hot = phaseHot(p, index)
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", phase.name, start, thread, queryDuration(phase.work),
			queryCount(f.minor), queryCount(f.major), queryDuration(f.user), queryDuration(f.sys), hot)
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if len(c.faults) > 0 {
		fmt.Fprintln(out, "CPU covers whole intervals reporting faults.")
	}
	return nil
}

func phaseHot(p *parsedProfile, index *spanIndex) string {
	for _, event := range []string{"wall", p.execEventName} {
		events := index.filterTimed(p.timedEvents[event])
		if len(events) == 0 {
			continue
		}
		sf := buildStackFileFromTimed(events)
		top := computeHot(sf, false)[0]
		return fmt.Sprintf("%s %d/%d %s", displayUserText(event), top.selfCount, sf.totalSamples, displayUserText(top.name))
	}
	return "-"
}

type relatedActivity struct {
	at, id       int64 // id = -1 for a writer event
	thread, text string
}

// Reader events can arrive in either order. A join can match the selected
// snapshot and still map files for a different one, even with --where.
type snapshotMatch struct {
	selected, other bool
}

type queryRelated struct {
	reader   readerVersion
	multiple bool
	end      int64
	mappings map[uint64][]readerMapping
	readers  map[int64]snapshotMatch
	events   []relatedActivity
}

func (c *queryContext) related(q *querySummary) *queryRelated {
	for tid, mappings := range c.mappings {
		mappings = slices.DeleteFunc(mappings, func(m readerMapping) bool { return m.at > q.offset })
		if len(mappings) == 0 {
			delete(c.mappings, tid)
			continue
		}
		slices.SortFunc(mappings, func(a, b readerMapping) int { return cmp.Compare(a.at, b.at) })
		c.mappings[tid] = mappings
	}
	v, multiple := q.reader()
	return &queryRelated{
		reader: v, multiple: multiple, end: q.offset, mappings: c.mappings,
		readers: map[int64]snapshotMatch{q.id: {selected: true, other: multiple}},
	}
}

func (r *queryRelated) addEvent(e userEvent) error {
	table := queryNumber(e, "table_id")
	if e.name == queryReader {
		id := queryNumber(e, "id")
		match := r.readers[id]
		if table != r.reader.table || queryNumber(e, "txn") != r.reader.txn {
			match.other = true
		} else if r.reader.txn >= 0 && e.offsetNanos <= r.end {
			match.selected = true
		}
		r.readers[id] = match
		return nil
	}
	if e.offsetNanos > r.end || table != r.reader.table {
		return nil
	}
	switch e.name {
	case walOperation:
		from := queryNumber(e, "seq_from")
		if from < 0 || from > r.reader.seq || queryNumber(e, "seq_to") < r.reader.seq {
			return nil
		}
	case "questdb.partition.merge":
		if r.reader.txn < 0 || queryNumber(e, "target_txn") != r.reader.txn {
			return nil
		}
	}
	text := strings.TrimPrefix(e.name, "questdb.") + " " + displayUserText(e.data)
	r.events = append(r.events, relatedActivity{e.offsetNanos, -1, e.thread, text})
	return nil
}

// Mapping events carry no table ID. Report them on the query span where
// they occurred, never as proof that the selected query used an address.
func (r *queryRelated) addSpan(s spanEvent) error {
	m := r.mappings[s.tid]
	if len(m) == 0 || s.offsetNanos > r.end || s.durationNanos <= 0 {
		return nil
	}
	id, _ := queryTag(s.tag)
	if id < 0 {
		return nil
	}
	i, _ := slices.BinarySearchFunc(m, s.offsetNanos, func(x readerMapping, start int64) int { return cmp.Compare(x.at, start) })
	count, replacements := 0, 0
	lo, hi := int64(math.MaxInt64), int64(0)
	for _, v := range m[i:] {
		if v.at >= s.offsetNanos+s.durationNanos {
			break
		}
		count++
		if v.refs > 0 {
			replacements++
			lo, hi = min(lo, v.refs), max(hi, v.refs)
		}
	}
	if count > 0 {
		text := fmt.Sprintf("%s reader_mmaps=%d", s.tag, count)
		if replacements > 0 {
			text += fmt.Sprintf(" replacements=%d old_refs=%d", replacements, lo)
			if hi != lo {
				text += fmt.Sprintf("..%d", hi)
			}
		}
		r.events = append(r.events, relatedActivity{m[i].at, id, s.thread, text})
	}
	return nil
}

func (r *queryRelated) print(out io.Writer, top int) error {
	// A reader event can follow its mapping events, including across chunks.
	r.events = slices.DeleteFunc(r.events, func(e relatedActivity) bool { return e.id >= 0 && !r.readers[e.id].selected })
	events := r.events
	if len(events) == 0 {
		return nil
	}
	slices.SortStableFunc(events, func(a, b relatedActivity) int { return cmp.Compare(a.at, b.at) })
	fmt.Fprintln(out, "Related activity through completion")
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	for _, e := range events[:truncate(len(events), top)] {
		if e.id >= 0 && r.readers[e.id].other {
			e.text += " source=ambiguous"
		}
		fmt.Fprintf(w, "%.6fs\t%s\t%s\n", float64(e.at)/1e9, displayUserText(e.thread), e.text)
	}
	if top > 0 && top < len(events) {
		fmt.Fprintf(w, "... %d more\n", len(events)-top)
	}
	return w.Flush()
}
