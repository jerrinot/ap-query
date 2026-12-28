package main

import (
	"cmp"
	"fmt"
	"io"
	"slices"

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
)

// A script can ask for a handful of user events in a file with millions
// of wall samples. Load the records once without materializing those samples.
func (p *starlarkProfile) ensureUsers(errOut io.Writer) (*parsedProfile, error) {
	if p.records == nil {
		return p.parsed, nil
	}
	if p.records.users == nil {
		users, err := parseJFR(p.records.data, nil, parseOpts{collectUsers: true, errOut: errOut})
		if err != nil {
			return nil, err
		}
		p.records.users = users
	}
	return p.records.users, nil
}

func (p *starlarkProfile) userSource(method, name string, errOut io.Writer) (*parsedProfile, error) {
	parsed, err := p.ensureUsers(errOut)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", method, err)
	}
	if parsed == nil || parsed.userCounts == nil {
		return nil, fmt.Errorf("%s requires JFR data", method)
	}
	if err := checkUserType(parsed.userCounts, name); err != nil {
		return nil, err
	}
	return parsed, nil
}

func (p *starlarkProfile) includesUserEvent(e userEvent) bool {
	if !e.inScope(p.scopeOrigin(), p.scopeEnd(-1), p.userThread) {
		return false
	}
	for _, idx := range p.spanFilters {
		if !idx.contains(e.tid, e.offsetNanos) {
			return false
		}
	}
	return true
}

func scriptFields(e userEvent) *starlark.Dict {
	fields := starlark.NewDict(0)
	for key, value := range e.fields {
		k := starlark.String(key)
		if _, exists, _ := fields.Get(k); !exists {
			// Fresh, mutable dictionary with string keys.
			fields.SetKey(k, starlark.String(value))
		}
	}
	return fields
}

func (p *starlarkProfile) methodUserEvents(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var name string
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "type?", &name); err != nil {
		return nil, err
	}
	parsed, err := p.userSource(b.Name(), name, scriptIO(thread).err)
	if err != nil {
		return nil, err
	}
	var records []*userEvent
	for i := range parsed.userEvents {
		e := &parsed.userEvents[i]
		if (name == "" || e.name == name) && p.includesUserEvent(*e) {
			records = append(records, e)
		}
	}
	slices.SortStableFunc(records, func(a, b *userEvent) int {
		return cmp.Compare(a.offsetNanos, b.offsetNanos)
	})
	out := make([]starlark.Value, len(records))
	for i, e := range records {
		var duration starlark.Value = starlark.None
		if d := e.duration(); d >= 0 {
			duration = starlark.MakeInt64(d)
		}
		out[i] = starlarkstruct.FromStringDict(starlark.String("UserEvent"), starlark.StringDict{
			"type":        starlark.String(e.name),
			"offset":      starlark.Float(float64(e.offsetNanos) / 1e9),
			"thread":      starlark.String(e.thread),
			"tid":         starlark.MakeUint64(e.tid),
			"data":        starlark.String(e.data),
			"fields":      scriptFields(*e),
			"duration_ns": duration,
		})
	}
	return starlark.NewList(out), nil
}

func (p *starlarkProfile) methodDuring(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var f userFilter
	var minRaw, maxRaw string
	var where *starlark.Dict
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "type", &f.name, "min_duration?", &minRaw, "max_duration?", &maxRaw, "where?", &where); err != nil {
		return nil, err
	}
	if f.name == "" {
		return nil, fmt.Errorf("during requires a user event type")
	}
	bounds, err := parseDurationWindow("min_duration", minRaw, "max_duration", maxRaw)
	if err != nil {
		return nil, err
	}
	f.minNanos = max(bounds.fromNanos, 0)
	if bounds.toNanos >= 0 {
		f.maxNanos = &bounds.toNanos
	}
	if where != nil {
		f.where = make(map[string]string, where.Len())
		for _, item := range where.Items() {
			key, ok := starlark.AsString(item[0])
			value, isString := starlark.AsString(item[1])
			if !ok || key == "" || !isString {
				return nil, fmt.Errorf("during: where requires string keys and values")
			}
			f.where[key] = value
		}
	}
	errOut := scriptIO(thread).err
	parsed, err := p.userSource(b.Name(), f.name, errOut)
	if err != nil {
		return nil, err
	}
	index, err := f.intervals(parsed.userEvents)
	if err != nil {
		return nil, err
	}
	return p.selectIntervals(index, errOut)
}
