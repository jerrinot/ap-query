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
	counts  map[string]int
	events  []userEvent
	types   map[string]bool
	collect bool
	during  *userIntervals
}

func newUserCollector(opts parseOpts) userCollector {
	var d userCollector
	if opts.countUsers || opts.collectUsers || len(opts.userTypes) > 0 || opts.during != nil {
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
	retain := c.types[name] || c.types == nil && c.collect
	during := c.during != nil && c.during.filter.name == name
	if !retain && !during {
		return nil
	}
	h := p.ChunkHeader()
	e := userEvent{
		offsetNanos: spanTicksToNanos(record.StartTime, h.StartTicks, h.StartNanos, uint64(origin), h.TicksPerSecond),
		tid:         uint64(record.EventThread),
		name:        name,
		data:        record.Data,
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
