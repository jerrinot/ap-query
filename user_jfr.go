package main

import (
	"fmt"
	"slices"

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

// Resolve type and thread references while the parser still holds this
// chunk's constant pools. Counts and timeline overlays need no payloads.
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
		if !c.collect {
			e.data = ""
		}
		e.thread = resolveThread(p, record.EventThread)
		c.events = append(c.events, e)
	}
	return nil
}

// Completions can fire after the last task closed. Explicit span filters
// still require a matching interval on the emitting thread.
func (c *userCollector) filterBySpans(index *spanIndex, requireSpan bool) {
	c.events = slices.DeleteFunc(c.events, func(e userEvent) bool {
		if !requireSpan && c.operations != nil && e.name == c.operations.name {
			return false
		}
		return !index.contains(e.tid, e.offsetNanos)
	})
}
