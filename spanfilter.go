package main

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
	"time"
)

// spanFilter selects profiler.Span events by tag and minimum duration.
type spanFilter struct {
	tag      *regexp.Regexp // nil = any tag
	minNanos int64          // 0 = any duration
}

// parseSpanFilter builds a filter from the --span and --span-min flag values.
// The tag is a RE2 regex matched against the whole tag, like jfrconv --tag.
func parseSpanFilter(tagRaw, minRaw string) (*spanFilter, error) {
	if tagRaw == "" && minRaw == "" {
		return nil, nil
	}
	f := &spanFilter{}
	if tagRaw != "" {
		re, err := regexp.Compile("^(?:" + tagRaw + ")$")
		if err != nil {
			return nil, fmt.Errorf("invalid --span regex %q: %w", tagRaw, err)
		}
		f.tag = re
	}
	if minRaw != "" {
		d, err := time.ParseDuration(minRaw)
		if err != nil {
			return nil, fmt.Errorf("invalid --span-min value %q: %w", minRaw, err)
		}
		if d < 0 {
			return nil, fmt.Errorf("--span-min must not be negative (got %s)", minRaw)
		}
		f.minNanos = d.Nanoseconds()
	}
	return f, nil
}

func (f *spanFilter) matches(s *spanEvent) bool {
	if f == nil {
		return true
	}
	if s.durationNanos < f.minNanos {
		return false
	}
	return f.tag == nil || f.tag.MatchString(s.tag)
}

// spanIndex answers "is a matching span open on this thread at this time". Per thread the span
// boundaries are sorted and the number of open spans at each boundary is precomputed, so a lookup
// is a binary search. Nested spans, e.g. a commit span enclosing its task spans, count once.
type spanIndex struct {
	byTid map[uint64]*spanIntervals
}

type spanIntervals struct {
	bounds []int64 // sorted boundary times
	depth  []int   // number of open spans in [bounds[i], bounds[i+1])
}

type intervalDeltas map[uint64]map[int64]int

func (deltas intervalDeltas) add(tid uint64, start, end int64) {
	d := deltas[tid]
	if d == nil {
		d = make(map[int64]int)
		deltas[tid] = d
	}
	d[start]++
	d[end]--
}

func newSpanIndex(spans []spanEvent, f *spanFilter) *spanIndex {
	deltas := make(intervalDeltas)
	for i := range spans {
		s := &spans[i]
		if s.durationNanos <= 0 || !f.matches(s) {
			continue
		}
		deltas.add(s.tid, s.offsetNanos, s.offsetNanos+s.durationNanos)
	}
	return deltas.index()
}

func (deltas intervalDeltas) index() *spanIndex {
	idx := &spanIndex{byTid: make(map[uint64]*spanIntervals, len(deltas))}
	for tid, d := range deltas {
		bounds := make([]int64, 0, len(d))
		for t := range d {
			bounds = append(bounds, t)
		}
		slices.Sort(bounds)
		depth := make([]int, len(bounds))
		open := 0
		for i, t := range bounds {
			open += d[t]
			depth[i] = open
		}
		idx.byTid[tid] = &spanIntervals{bounds: bounds, depth: depth}
	}
	return idx
}

// contains reports whether a matching span is open on the thread at the given time.
func (idx *spanIndex) contains(tid uint64, nanos int64) bool {
	in := idx.byTid[tid]
	if in == nil {
		return false
	}
	// last boundary <= nanos
	i := sort.Search(len(in.bounds), func(i int) bool { return in.bounds[i] > nanos }) - 1
	return i >= 0 && in.depth[i] > 0
}

// filterTimed returns a new slice containing the events that fall inside a
// matching span on their own thread, leaving the input slice unmodified.
func (idx *spanIndex) filterTimed(events []timedEvent) []timedEvent {
	var out []timedEvent
	for _, e := range events {
		if idx.contains(e.tid, e.offsetNanos) {
			out = append(out, e)
		}
	}
	return out
}
