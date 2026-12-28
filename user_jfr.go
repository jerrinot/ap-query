package main

import (
	"fmt"

	"github.com/grafana/jfr-parser/parser"
)

type userEvent struct {
	offsetNanos int64 // emission time relative to the recording start
	tid         uint64
	thread      string
	name        string
	data        string
}

type userCollector struct {
	onUser     func(userEvent) error
	counts     map[string]int
	events     []userEvent
	types      map[string]bool
	collect    bool
	during     *userIntervals
	operations *operationIndex
}

func newUserCollector(opts parseOpts) userCollector {
	d := userCollector{onUser: opts.onUser}
	if opts.operation != nil {
		d.operations = newOperationIndex(*opts.operation)
	}
	if opts.countUsers || opts.collectUsers || len(opts.userTypes) > 0 || opts.during != nil || d.operations != nil {
		d.counts = make(map[string]int)
		d.collect = opts.collectUsers
		if len(opts.userTypes) > 0 {
			d.types = make(map[string]bool, len(opts.userTypes))
			for _, name := range opts.userTypes {
				d.types[name] = true
			}
		}
		if opts.during != nil {
			d.during = newUserIntervals(*opts.during)
		}
	}
	return d
}

func (c *userCollector) matchReaderByID(name string) bool {
	return name == queryReader && c.operations != nil && c.operations.name == queryOperation
}

// Resolve type and thread references while the parser still holds this
// chunk's constant pools.
func (c *userCollector) add(p *parser.Parser, origin int64) error {
	record := p.UserEvent
	i, ok := p.UserEventTypes.IDMap[record.Type]
	if !ok {
		return fmt.Errorf("unknown user event name ID %d", record.Type)
	}
	name := p.UserEventTypes.UserEventType[i].Name
	c.counts[name]++
	completion := c.operations != nil && c.operations.name == name
	retain := c.types[name] || c.types == nil && c.collect
	during := c.during != nil && c.during.filter.name == name
	if !retain && !during && !completion {
		return nil
	}
	h := p.ChunkHeader()
	e := userEvent{
		offsetNanos: ticksToNanos(record.StartTime, h.StartTicks, h.StartNanos, uint64(origin), h.TicksPerSecond),
		tid:         uint64(record.EventThread),
		name:        name,
		data:        record.Data,
	}
	if c.onUser != nil {
		e.thread = resolveThread(p, record.EventThread)
		return c.onUser(e)
	}
	if completion && !c.operations.add(e) {
		retain = false
	}
	if during {
		c.during.add(e)
	}
	if retain {
		// A later chunk can contain the completion for a reader overlay.
		if !c.collect && !c.matchReaderByID(name) {
			e.data = ""
		}
		e.thread = resolveThread(p, record.EventThread)
		c.events = append(c.events, e)
	}
	return nil
}

// Completions can follow the last task and reader snapshots can lack a
// setup span. Explicit span filters still require a task at emission.
func (c *userCollector) filterBySpans(index *spanIndex, requireSpan bool) {
	out := c.events[:0]
	for _, e := range c.events {
		byID := c.operations != nil && e.name == c.operations.name
		if c.matchReaderByID(e.name) {
			id := operationID{id: queryNumber(e, "id")}
			if !c.operations.ids[id].selected {
				continue
			}
			byID = true
			if !c.collect {
				e.data = ""
			}
		}
		if (requireSpan || !byID) && !index.contains(e.tid, e.offsetNanos) {
			continue
		}
		out = append(out, e)
	}
	clear(c.events[len(out):])
	c.events = out
}
