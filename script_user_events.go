package main

import (
	"fmt"
	"sort"

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
)

func (p *starlarkProfile) userSource(method, name string) (*parsedProfile, error) {
	parsed, err := p.ensureTimedParsed(true)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", method, err)
	}
	if parsed == nil {
		return nil, fmt.Errorf("%s requires JFR data", method)
	}
	if err := checkUserType(parsed.userCounts, name); err != nil {
		return nil, err
	}
	return parsed, nil
}

func (p *starlarkProfile) includesUserEvent(e userEvent) bool {
	return e.inScope(p.scopeOrigin(), p.scopeEnd(-1), p.userThread, nil)
}

func (p *starlarkProfile) methodUserEvents(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var name string
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "type?", &name); err != nil {
		return nil, err
	}
	parsed, err := p.userSource(b.Name(), name)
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
	sort.SliceStable(records, func(i, j int) bool { return records[i].offsetNanos < records[j].offsetNanos })
	out := make([]starlark.Value, len(records))
	for i, e := range records {
		fields := starlark.NewDict(0)
		for key, value := range e.fields {
			k := starlark.String(key)
			if _, exists, _ := fields.Get(k); !exists {
				if err := fields.SetKey(k, starlark.String(value)); err != nil {
					return nil, err
				}
			}
		}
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
			"fields":      fields,
			"duration_ns": duration,
		})
	}
	return starlark.NewList(out), nil
}

func (p *starlarkProfile) methodDuring(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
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
	parsed, err := p.userSource(b.Name(), f.name)
	if err != nil {
		return nil, err
	}
	index, err := f.intervals(parsed.userEvents)
	if err != nil {
		return nil, err
	}
	// resolveTimedEvents returns a private slice, preserving the parent's
	// samples when filtering in place and the timestamps of identical stacks.
	events := index.filterTimed(p.resolveTimedEvents(parsed))
	return p.cloneScopedChild(buildStackFileFromTimed(events), parsed, events, p.scopeOrigin(), p.scopeEnd(parsed.spanNanos)-p.scopeOrigin()), nil
}
