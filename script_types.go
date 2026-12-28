package main

import (
	"cmp"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"time"

	"go.starlark.net/starlark"
)

// ---------------------------------------------------------------------------
// Shared Starlark value helpers
// ---------------------------------------------------------------------------

// starlarkBase provides the common Freeze and Truth methods shared by all
// custom Starlark value types.
type starlarkBase struct{}

func (starlarkBase) Freeze()              {}
func (starlarkBase) Truth() starlark.Bool { return starlark.True }

// attrSpec binds a Starlark type's attribute getters and names in one place so
// Attr and AttrNames can never drift.
type attrSpec[T any] struct {
	typeName string
	getters  map[string]func(T) starlark.Value
	names    []string
}

func newAttrSpec[T any](typeName string, getters map[string]func(T) starlark.Value) attrSpec[T] {
	names := make([]string, 0, len(getters))
	for k := range getters {
		names = append(names, k)
	}
	slices.Sort(names)
	return attrSpec[T]{typeName: typeName, getters: getters, names: names}
}

func (a attrSpec[T]) attr(recv T, name string) (starlark.Value, error) {
	if fn, ok := a.getters[name]; ok {
		return fn(recv), nil
	}
	return nil, starlark.NoSuchAttrError(fmt.Sprintf("%s has no .%s attribute", a.typeName, name))
}

func (a attrSpec[T]) attrNames() []string { return slices.Clone(a.names) }

func (a attrSpec[T]) hash() (uint32, error) {
	return 0, fmt.Errorf("unhashable type: %s", a.typeName)
}

// ---------------------------------------------------------------------------
// starlarkProfile
// ---------------------------------------------------------------------------

type starlarkProfile struct {
	starlarkBase
	records     *scriptRecords // recording-wide, shared by time slices and filters
	spanFilters []*spanIndex   // restrict user events as well as samples
	userThread  string         // open(thread=...) also applies to records without a stack
	samples     *sampleSet
	parsed      *parsedProfile
	timedParsed *parsedProfile // lazy re-parse with timestamps
	scope       *timeScope
	event       string
	events      []string
	path        string
	stackList   *starlark.List // cached
}

type timeScope struct {
	originNanos int64
	spanNanos   int64
}

func newStarlarkProfile(sf *stackFile, parsed *parsedProfile, event, path string) *starlarkProfile {
	return newStarlarkProfileFromSamples(newAggregatedSamples(sf), parsed, event, path)
}

func newStarlarkProfileFromSamples(samples *sampleSet, parsed *parsedProfile, event, path string) *starlarkProfile {
	var records *scriptRecords
	var events []string
	if parsed != nil {
		events = sortedEventNames(parsed.eventCounts)
		if parsed.jfrData != nil {
			records = &scriptRecords{data: parsed.jfrData}
		}
	}
	return &starlarkProfile{
		records: records,
		samples: samples,
		parsed:  parsed,
		event:   event,
		events:  events,
		path:    path,
	}
}

func (p *starlarkProfile) stacks() *stackFile {
	return p.samples.stacks()
}

func (p *starlarkProfile) cloneChild(samples *sampleSet, parsed *parsedProfile) *starlarkProfile {
	child := *p
	child.samples, child.parsed, child.stackList = samples, parsed, nil
	return &child
}

func (p *starlarkProfile) cloneScopedChild(samples *sampleSet, parsed *parsedProfile, originNanos, spanNanos int64) *starlarkProfile {
	child := p.cloneChild(samples, parsed)
	child.setScope(originNanos, spanNanos)
	return child
}

func (p *starlarkProfile) setScope(originNanos, spanNanos int64) {
	p.scope = &timeScope{
		originNanos: originNanos,
		spanNanos:   spanNanos,
	}
}

func (p *starlarkProfile) scopeOrigin() int64 {
	if p.scope != nil {
		return p.scope.originNanos
	}
	return 0
}

func (p *starlarkProfile) scopeEnd(fallback int64) int64 {
	if p.scope != nil {
		return p.scope.originNanos + p.scope.spanNanos
	}
	return fallback
}

func (p *starlarkProfile) effectiveDuration() float64 {
	if p.scope != nil {
		return float64(p.scope.spanNanos) / 1e9
	}
	if p.parsed != nil && p.parsed.spanNanos > 0 {
		return float64(p.parsed.spanNanos) / 1e9
	}
	return 0
}

func (p *starlarkProfile) summaryString() string {
	sf := p.stacks()
	return fmt.Sprintf("%s: %d samples, %.1fs, %d stacks", p.event, sf.totalSamples, p.effectiveDuration(), len(sf.stacks))
}

var profileAttrs = newAttrSpec("Profile", map[string]func(*starlarkProfile) starlark.Value{
	"stacks":   func(p *starlarkProfile) starlark.Value { return p.buildStackList() },
	"samples":  func(p *starlarkProfile) starlark.Value { return starlark.MakeInt(p.samples.totalSamples()) },
	"duration": func(p *starlarkProfile) starlark.Value { return starlark.Float(p.effectiveDuration()) },
	"start": func(p *starlarkProfile) starlark.Value {
		if p.scope != nil {
			return starlark.Float(float64(p.scope.originNanos) / 1e9)
		}
		return starlark.Float(0)
	},
	"end": func(p *starlarkProfile) starlark.Value {
		if p.scope != nil {
			return starlark.Float(float64(p.scope.originNanos+p.scope.spanNanos) / 1e9)
		}
		return starlark.Float(p.effectiveDuration())
	},
	"event": func(p *starlarkProfile) starlark.Value { return starlark.String(p.event) },
	"events": func(p *starlarkProfile) starlark.Value {
		elems := make([]starlark.Value, len(p.events))
		for i, e := range p.events {
			elems[i] = starlark.String(e)
		}
		return starlark.NewList(elems)
	},
	"path":        func(p *starlarkProfile) starlark.Value { return starlark.String(p.path) },
	"hot":         func(p *starlarkProfile) starlark.Value { return starlark.NewBuiltin("hot", p.methodHot) },
	"threads":     func(p *starlarkProfile) starlark.Value { return starlark.NewBuiltin("threads", p.methodThreads) },
	"filter":      func(p *starlarkProfile) starlark.Value { return starlark.NewBuiltin("filter", p.methodFilter) },
	"group_by":    func(p *starlarkProfile) starlark.Value { return starlark.NewBuiltin("group_by", p.methodGroupBy) },
	"user_events": func(p *starlarkProfile) starlark.Value { return starlark.NewBuiltin("user_events", p.methodUserEvents) },
	"queries":     func(p *starlarkProfile) starlark.Value { return starlark.NewBuiltin("queries", p.methodQueries) },
	"spans":       func(p *starlarkProfile) starlark.Value { return starlark.NewBuiltin("spans", p.methodSpans) },
	"span":        func(p *starlarkProfile) starlark.Value { return starlark.NewBuiltin("span", p.methodSpan) },
	"during":      func(p *starlarkProfile) starlark.Value { return starlark.NewBuiltin("during", p.methodDuring) },
	"timeline":    func(p *starlarkProfile) starlark.Value { return starlark.NewBuiltin("timeline", p.methodTimeline) },
	"split":       func(p *starlarkProfile) starlark.Value { return starlark.NewBuiltin("split", p.methodSplit) },
	"tree":        func(p *starlarkProfile) starlark.Value { return starlark.NewBuiltin("tree", p.methodTree) },
	"trace":       func(p *starlarkProfile) starlark.Value { return starlark.NewBuiltin("trace", p.methodTrace) },
	"callers":     func(p *starlarkProfile) starlark.Value { return starlark.NewBuiltin("callers", p.methodCallers) },
	"no_idle":     func(p *starlarkProfile) starlark.Value { return starlark.NewBuiltin("no_idle", p.methodNoIdle) },
	"summary":     func(p *starlarkProfile) starlark.Value { return starlark.NewBuiltin("summary", p.methodSummary) },
})

func (p *starlarkProfile) String() string        { return p.summaryString() }
func (p *starlarkProfile) Type() string          { return profileAttrs.typeName }
func (p *starlarkProfile) Hash() (uint32, error) { return profileAttrs.hash() }
func (p *starlarkProfile) Attr(name string) (starlark.Value, error) {
	return profileAttrs.attr(p, name)
}
func (p *starlarkProfile) AttrNames() []string { return profileAttrs.attrNames() }

func (p *starlarkProfile) buildStackList() *starlark.List {
	if p.stackList != nil {
		return p.stackList
	}
	sf := p.stacks()
	elems := make([]starlark.Value, len(sf.stacks))
	for i := range sf.stacks {
		elems[i] = newStarlarkStack(&sf.stacks[i])
	}
	list := starlark.NewList(elems)
	list.Freeze()
	p.stackList = list
	return list
}

func hotMethodList(sf *stackFile, n int, fqn bool, sortBy string) (*starlark.List, error) {
	ranked, err := computeHotSorted(sf, fqn, sortBy)
	if err != nil {
		return nil, err
	}
	ranked = ranked[:truncate(len(ranked), n)]
	elems := make([]starlark.Value, len(ranked))
	for i, e := range ranked {
		elems[i] = &starlarkMethod{entry: e, totalSamples: sf.totalSamples}
	}
	return starlark.NewList(elems), nil
}

func (p *starlarkProfile) methodHot(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var n int
	var fqn bool
	var sortBy string
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "n?", (*countValue)(&n), "fqn?", &fqn, "sort?", &sortBy); err != nil {
		return nil, err
	}
	return hotMethodList(p.stacks(), n, fqn, sortBy)
}

func (p *starlarkProfile) methodThreads(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var n int
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "n?", (*countValue)(&n)); err != nil {
		return nil, err
	}
	sf := p.stacks()
	ranked, _, _ := computeThreads(sf)
	ranked = ranked[:truncate(len(ranked), n)]
	elems := make([]starlark.Value, len(ranked))
	for i, e := range ranked {
		elems[i] = &starlarkThread{entry: e, totalSamples: sf.totalSamples}
	}
	return starlark.NewList(elems), nil
}

func (p *starlarkProfile) methodFilter(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var fn starlark.Callable
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &fn); err != nil {
		return nil, err
	}
	sf := p.stacks()
	newSf := &stackFile{}
	var keptKeys map[stackKey]bool
	if p.samples.hasTimed {
		keptKeys = make(map[stackKey]bool)
	}
	for i := range sf.stacks {
		st := &sf.stacks[i]
		wrapped := newStarlarkStack(st)
		result, err := starlark.Call(thread, fn, starlark.Tuple{wrapped}, nil)
		if err != nil {
			return nil, err
		}
		if result.Truth() {
			newSf.stacks = append(newSf.stacks, *st)
			newSf.totalSamples += st.count
			if keptKeys != nil {
				keptKeys[stackKey{frames: buildStackKeyWithLines(st.frames, st.lines), thread: st.thread}] = true
			}
		}
	}
	var samples *sampleSet
	if p.samples.hasTimed {
		var kept []timedEvent
		for i := range p.samples.timed {
			e := p.samples.timed[i]
			if keptKeys[stackKey{frames: e.stackKey, thread: e.thread}] {
				kept = append(kept, e)
			}
		}
		samples = &sampleSet{sf: newSf, timed: kept, hasTimed: true}
	} else {
		samples = newAggregatedSamples(newSf)
	}
	return p.cloneChild(samples, p.parsed), nil
}

func (p *starlarkProfile) methodGroupBy(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var fn starlark.Callable
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &fn); err != nil {
		return nil, err
	}
	sf := p.stacks()
	groups := make(map[string]*stackFile)
	var groupByStack map[stackKey]string
	if p.samples.hasTimed {
		groupByStack = make(map[stackKey]string, len(sf.stacks))
	}
	for i := range sf.stacks {
		st := &sf.stacks[i]
		wrapped := newStarlarkStack(st)
		result, err := starlark.Call(thread, fn, starlark.Tuple{wrapped}, nil)
		if err != nil {
			return nil, err
		}
		if result == starlark.None {
			continue
		}
		key, ok := starlark.AsString(result)
		if !ok {
			return nil, fmt.Errorf("group_by: key function must return a string or None, got %s", result.Type())
		}
		gsf := groups[key]
		if gsf == nil {
			gsf = &stackFile{}
			groups[key] = gsf
		}
		gsf.stacks = append(gsf.stacks, *st)
		gsf.totalSamples += st.count
		if groupByStack != nil {
			groupByStack[stackKey{frames: buildStackKeyWithLines(st.frames, st.lines), thread: st.thread}] = key
		}
	}
	var timedByGroup map[string][]timedEvent
	if p.samples.hasTimed {
		timedByGroup = make(map[string][]timedEvent, len(groups))
		for i := range p.samples.timed {
			e := p.samples.timed[i]
			if key, ok := groupByStack[stackKey{frames: e.stackKey, thread: e.thread}]; ok {
				timedByGroup[key] = append(timedByGroup[key], e)
			}
		}
	}
	dict := starlark.NewDict(len(groups))
	for key, gsf := range groups {
		var samples *sampleSet
		if p.samples.hasTimed {
			samples = &sampleSet{sf: gsf, timed: timedByGroup[key], hasTimed: true}
		} else {
			samples = newAggregatedSamples(gsf)
		}
		dict.SetKey(starlark.String(key), p.cloneChild(samples, p.parsed))
	}
	return dict, nil
}

func (p *starlarkProfile) ensureTimedParsed(errOut io.Writer) (*parsedProfile, error) {
	if p.timedParsed == nil && p.parsed != nil && p.parsed.timedEvents != nil {
		p.timedParsed = p.parsed
	}
	if p.timedParsed == nil {
		if p.records == nil {
			return nil, nil // no timestamps to read
		}
		parsed, err := parseJFR(p.records.data, singleEventType(p.event), parseOpts{collectTimestamps: true, errOut: errOut})
		if err != nil {
			return nil, err
		}
		p.timedParsed = parsed
	}
	return p.timedParsed, nil
}

// span and during can discard samples outside their intervals before
// resolving stacks. Preserve any earlier stack, thread or time selection.
func (p *starlarkProfile) selectIntervals(index *spanIndex, errOut io.Writer) (*starlarkProfile, error) {
	parsed := cmp.Or(p.timedParsed, p.parsed)
	var events []timedEvent
	switch {
	case p.samples.hasTimed:
		events = index.filterTimed(p.samples.timed)
	case parsed.timedEvents != nil || p.records == nil:
		events = matchTimedToStacks(index.filterTimed(parsed.timedEvents[p.event]), p.stacks())
	default:
		selected, err := parseJFR(p.records.data, singleEventType(p.event), parseOpts{sampleSpans: index, errOut: errOut})
		if err != nil {
			return nil, err
		}
		parsed = selected
		events = p.resolveTimedEvents(parsed)
	}
	return p.cloneChild(newTimedSamples(events), parsed), nil
}

// resolveTimedEvents returns the timed events for this profile. When samples
// already carries timed events (from open with start/end, split, during, or a
// timeline bucket — including any subsequent filter/group_by/no_idle), those
// exact events are returned directly. Only a lazily re-parsed non-timed profile
// falls back to matching against its aggregated stack set.
func (p *starlarkProfile) resolveTimedEvents(timed *parsedProfile) []timedEvent {
	if p.samples.hasTimed {
		return p.samples.timed
	}
	return matchTimedToStacks(timed.timedEvents[p.event], p.stacks())
}

// matchTimedToStacks selects timed events belonging to sf's stack set for a
// profile opened without timestamps and later upgraded via ensureTimedParsed.
func matchTimedToStacks(all []timedEvent, sf *stackFile) []timedEvent {
	remaining := make(map[stackKey]int, len(sf.stacks))
	for i := range sf.stacks {
		st := &sf.stacks[i]
		k := stackKey{
			frames: buildStackKeyWithLines(st.frames, st.lines),
			thread: st.thread,
		}
		remaining[k] += st.count
	}

	out := make([]timedEvent, 0, len(all))
	for i := range all {
		e := all[i]
		k := stackKey{frames: e.stackKey, thread: e.thread}
		left := remaining[k]
		if left <= 0 {
			continue
		}
		if e.weight > left {
			e.weight = left
		}
		out = append(out, e)
		remaining[k] = left - e.weight
	}
	return out
}

func (p *starlarkProfile) methodTimeline(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var resolutionVal starlark.Value
	var buckets int
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "resolution?", &resolutionVal, "buckets?", (*countValue)(&buckets)); err != nil {
		return nil, err
	}

	var resolution string
	if resolutionVal != nil {
		switch v := resolutionVal.(type) {
		case starlark.String:
			resolution = string(v)
		case starlark.Int:
			if len(args) > 0 {
				return nil, fmt.Errorf("timeline: numeric resolution requires keyword form: timeline(resolution=%v)", v)
			}
			n, ok := v.Int64()
			if !ok {
				return nil, fmt.Errorf("timeline: resolution integer too large")
			}
			resolution = fmt.Sprintf("%ds", n)
		case starlark.Float:
			if len(args) > 0 {
				return nil, fmt.Errorf("timeline: numeric resolution requires keyword form: timeline(resolution=%v)", v)
			}
			f := float64(v)
			if math.IsNaN(f) || math.IsInf(f, 0) {
				return nil, fmt.Errorf("timeline: resolution must be a finite number, got %v", v)
			}
			if f <= 0 {
				return nil, fmt.Errorf("resolution must be positive")
			}
			if f >= float64(math.MaxInt64)/float64(time.Second) {
				return nil, fmt.Errorf("timeline: resolution %v too large", v)
			}
			d := time.Duration(f * float64(time.Second))
			if d <= 0 {
				return nil, fmt.Errorf("resolution must be positive")
			}
			resolution = d.String()
		case starlark.NoneType:
			// default
		default:
			return nil, fmt.Errorf("timeline: resolution must be string, int, or float, got %s", resolutionVal.Type())
		}
	}

	errOut := scriptIO(thread).err
	timed, err := p.ensureTimedParsed(errOut)
	if err != nil {
		return nil, fmt.Errorf("timeline: %w", err)
	}
	if timed == nil {
		return nil, fmt.Errorf("timeline: requires JFR data (pprof and collapsed text lack per-sample timestamps)")
	}

	events := p.resolveTimedEvents(timed)
	if len(events) == 0 {
		hasRecords, err := p.hasTimelineRecords(errOut)
		if err != nil {
			return nil, fmt.Errorf("timeline: %w", err)
		}
		if !hasRecords {
			return starlark.NewList(nil), nil
		}
	}

	fromNanos := int64(-1)
	toNanos := int64(-1)
	if p.scope != nil {
		fromNanos = p.scope.originNanos
		toNanos = p.scope.originNanos + p.scope.spanNanos
	}
	bucketOrigin, bucketSpan := resolveBucketRange(fromNanos, toNanos, timed.spanNanos, events)
	numBuckets, bucketWidth, err := computeBucketWidth(bucketSpan, buckets, resolution)
	if err != nil {
		return nil, err
	}
	const maxScriptBuckets = 1_000_000
	if numBuckets > maxScriptBuckets {
		return nil, fmt.Errorf("timeline: bucket count %d exceeds maximum (%d); use a larger resolution", numBuckets, maxScriptBuckets)
	}

	// Assign events to buckets.
	bucketEvents := make([][]timedEvent, numBuckets)
	for i := range events {
		e := &events[i]
		idx := timelineBucket(e.offsetNanos, bucketOrigin, bucketWidth, numBuckets)
		bucketEvents[idx] = append(bucketEvents[idx], *e)
	}

	elems := make([]starlark.Value, numBuckets)
	for i := 0; i < numBuckets; i++ {
		var samples int
		for _, e := range bucketEvents[i] {
			samples += e.weight
		}
		elems[i] = &starlarkBucket{
			bucketRange: timelineBucketRange(bucketOrigin, bucketSpan, bucketWidth, i, numBuckets),
			samples:     samples,
			events:      bucketEvents[i],
			parent:      p,
		}
	}
	return starlark.NewList(elems), nil
}

// A bucket can contain spans or user events even when it has no samples.
func (p *starlarkProfile) hasTimelineRecords(errOut io.Writer) (bool, error) {
	if p.records != nil {
		spans, err := p.spanSource("timeline", errOut)
		if err != nil {
			return false, err
		}
		if slices.ContainsFunc(spans, p.includesSpan) {
			return true, nil
		}
	}
	users, err := p.ensureUsers(errOut)
	if err != nil {
		return false, err
	}
	return users != nil && slices.ContainsFunc(users.userEvents, p.includesUserEvent), nil
}

func (p *starlarkProfile) methodSplit(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var timesList *starlark.List
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &timesList); err != nil {
		return nil, err
	}

	timed, err := p.ensureTimedParsed(scriptIO(thread).err)
	if err != nil {
		return nil, fmt.Errorf("split: %w", err)
	}
	if timed == nil {
		return nil, fmt.Errorf("split: requires JFR data (pprof and collapsed text lack per-sample timestamps)")
	}

	events := p.resolveTimedEvents(timed)

	// Parse and validate the split times.
	n := timesList.Len()
	splitNanos := make([]int64, n)
	scopeEnd := p.scopeEnd(timed.spanNanos)
	var scopeDurationNanos int64
	if p.scope != nil {
		scopeDurationNanos = p.scope.spanNanos
	} else {
		scopeDurationNanos = timed.spanNanos
	}
	// When span metadata is missing, derive from event range.
	if scopeDurationNanos == 0 && p.scope == nil && len(events) > 0 {
		var maxOffset int64
		for i := range events {
			if events[i].offsetNanos > maxOffset {
				maxOffset = events[i].offsetNanos
			}
		}
		scopeDurationNanos = maxOffset
		scopeEnd = maxOffset
	}
	for i := 0; i < n; i++ {
		v := timesList.Index(i)
		var nanos int64
		var sec float64
		if s, ok := v.(starlark.String); ok {
			d, parseErr := time.ParseDuration(string(s))
			if parseErr != nil {
				return nil, fmt.Errorf("split: invalid duration %q at index %d: %w", string(s), i, parseErr)
			}
			if d < 0 {
				return nil, fmt.Errorf("split: times must be non-negative, got %q at index %d", string(s), i)
			}
			nanos = d.Nanoseconds()
			sec = d.Seconds()
		} else if numF, ok := starlark.AsFloat(v); ok {
			if math.IsNaN(numF) || math.IsInf(numF, 0) {
				return nil, fmt.Errorf("split: times must be finite numbers, got %v at index %d", v, i)
			}
			if numF < 0 {
				return nil, fmt.Errorf("split: times must be non-negative, got %g at index %d", numF, i)
			}
			if numF >= float64(math.MaxInt64)/1e9 {
				return nil, fmt.Errorf("split: time %g exceeds scope duration %g", numF, float64(scopeDurationNanos)/1e9)
			}
			nanos = int64(numF * 1e9)
			sec = numF
		} else {
			return nil, fmt.Errorf("split: times must be floats or duration strings, got %s", v.Type())
		}
		if nanos > scopeDurationNanos {
			return nil, fmt.Errorf("split: time %g exceeds scope duration %g", sec, float64(scopeDurationNanos)/1e9)
		}
		if i > 0 && nanos <= splitNanos[i-1] {
			return nil, fmt.Errorf("split: times must be strictly increasing, got %g after %g", sec, float64(splitNanos[i-1])/1e9)
		}
		splitNanos[i] = nanos
	}

	// Convert scope-relative split times to global nanos for event comparison.
	globalSplitNanos := make([]int64, n)
	for i, ns := range splitNanos {
		globalSplitNanos[i] = p.scopeOrigin() + ns
	}

	// Partition events into len(splitNanos)+1 segments.
	segments := make([][]timedEvent, n+1)
	for i := range events {
		e := &events[i]
		seg := n // last segment by default
		for j, boundary := range globalSplitNanos {
			if e.offsetNanos < boundary {
				seg = j
				break
			}
		}
		segments[seg] = append(segments[seg], *e)
	}

	elems := make([]starlark.Value, len(segments))
	for i, seg := range segments {
		segStart := p.scopeOrigin()
		if i > 0 {
			segStart = globalSplitNanos[i-1]
		}
		segEnd := scopeEnd
		if i < n {
			segEnd = globalSplitNanos[i]
		}
		elems[i] = p.cloneScopedChild(newTimedSamples(seg), timed, segStart, segEnd-segStart)
	}
	return starlark.NewList(elems), nil
}

func (p *starlarkProfile) methodTree(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var method string
	depth := 4
	minPct := 1.0
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "method?", &method, "depth?", (*countValue)(&depth), "min_pct?", &minPct); err != nil {
		return nil, err
	}
	return starlark.String(computeTreeString(p.stacks(), method, depth, minPct)), nil
}

func (p *starlarkProfile) methodTrace(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var method string
	minPct := 0.5
	var fqn bool
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "method", &method, "min_pct?", &minPct, "fqn?", &fqn); err != nil {
		return nil, err
	}
	if method == "" {
		return nil, fmt.Errorf("trace: method must be non-empty")
	}
	return starlark.String(computeTraceString(p.stacks(), method, minPct, fqn)), nil
}

func (p *starlarkProfile) methodCallers(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var method string
	depth := 4
	minPct := 1.0
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "method", &method, "depth?", (*countValue)(&depth), "min_pct?", &minPct); err != nil {
		return nil, err
	}
	if method == "" {
		return nil, fmt.Errorf("callers: method must be non-empty")
	}
	return starlark.String(computeCallersString(p.stacks(), method, depth, minPct)), nil
}

func (p *starlarkProfile) methodNoIdle(_ *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	if err := starlark.UnpackPositionalArgs("no_idle", args, kwargs, 0); err != nil {
		return nil, err
	}
	return p.cloneChild(p.samples.filterIdle(), p.parsed), nil
}

func (p *starlarkProfile) methodSummary(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 0); err != nil {
		return nil, err
	}
	return starlark.String(p.summaryString()), nil
}

// ---------------------------------------------------------------------------
// starlarkBucket
// ---------------------------------------------------------------------------

type starlarkBucket struct {
	starlarkBase
	bucketRange
	samples int
	events  []timedEvent
	parent  *starlarkProfile // profile that created this bucket
	profile *starlarkProfile // cached, lazy
}

var bucketAttrs = newAttrSpec("Bucket", map[string]func(*starlarkBucket) starlark.Value{
	"start":   func(b *starlarkBucket) starlark.Value { return starlark.Float(float64(b.startNanos) / 1e9) },
	"end":     func(b *starlarkBucket) starlark.Value { return starlark.Float(float64(b.endNanos) / 1e9) },
	"samples": func(b *starlarkBucket) starlark.Value { return starlark.MakeInt(b.samples) },
	"stacks":  func(b *starlarkBucket) starlark.Value { return b.buildProfile().buildStackList() },
	"hot":     func(b *starlarkBucket) starlark.Value { return starlark.NewBuiltin("hot", b.methodHot) },
	"profile": func(b *starlarkBucket) starlark.Value { return b.buildProfile() },
	"label":   func(b *starlarkBucket) starlark.Value { return starlark.String(b.label()) },
})

func (b *starlarkBucket) String() string {
	return fmt.Sprintf("<Bucket %.1fs-%.1fs samples=%d>", float64(b.startNanos)/1e9, float64(b.endNanos)/1e9, b.samples)
}
func (b *starlarkBucket) Type() string                             { return bucketAttrs.typeName }
func (b *starlarkBucket) Hash() (uint32, error)                    { return bucketAttrs.hash() }
func (b *starlarkBucket) Attr(name string) (starlark.Value, error) { return bucketAttrs.attr(b, name) }
func (b *starlarkBucket) AttrNames() []string                      { return bucketAttrs.attrNames() }

func (b *starlarkBucket) buildProfile() *starlarkProfile {
	if b.profile != nil {
		return b.profile
	}
	child := b.parent.cloneScopedChild(newTimedSamples(b.events), b.parent.parsed, b.startNanos, b.endNanos-b.startNanos)
	b.profile = child
	return child
}

func (b *starlarkBucket) methodHot(_ *starlark.Thread, bn *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	n := 5
	var sortBy string
	if err := starlark.UnpackArgs(bn.Name(), args, kwargs, "n?", (*countValue)(&n), "sort?", &sortBy); err != nil {
		return nil, err
	}
	return hotMethodList(b.buildProfile().stacks(), n, false, sortBy)
}

// ---------------------------------------------------------------------------
// starlarkStack
// ---------------------------------------------------------------------------

type starlarkStack struct {
	starlarkBase
	st        *stack
	frameList *starlark.List // cached
}

func newStarlarkStack(st *stack) *starlarkStack {
	return &starlarkStack{st: st}
}

var stackAttrs = newAttrSpec("Stack", map[string]func(*starlarkStack) starlark.Value{
	"frames":  func(s *starlarkStack) starlark.Value { return s.buildFrameList() },
	"thread":  func(s *starlarkStack) starlark.Value { return starlark.String(s.st.thread) },
	"samples": func(s *starlarkStack) starlark.Value { return starlark.MakeInt(s.st.count) },
	"leaf": func(s *starlarkStack) starlark.Value {
		if len(s.st.frames) == 0 {
			return starlark.None
		}
		return s.frameAt(len(s.st.frames) - 1)
	},
	"root": func(s *starlarkStack) starlark.Value {
		if len(s.st.frames) == 0 {
			return starlark.None
		}
		return s.frameAt(0)
	},
	"depth":      func(s *starlarkStack) starlark.Value { return starlark.MakeInt(len(s.st.frames)) },
	"has":        func(s *starlarkStack) starlark.Value { return starlark.NewBuiltin("has", s.methodHas) },
	"has_seq":    func(s *starlarkStack) starlark.Value { return starlark.NewBuiltin("has_seq", s.methodHasSeq) },
	"above":      func(s *starlarkStack) starlark.Value { return starlark.NewBuiltin("above", s.methodAbove) },
	"below":      func(s *starlarkStack) starlark.Value { return starlark.NewBuiltin("below", s.methodBelow) },
	"thread_has": func(s *starlarkStack) starlark.Value { return starlark.NewBuiltin("thread_has", s.methodThreadHas) },
})

func (s *starlarkStack) String() string {
	return fmt.Sprintf("<Stack depth=%d samples=%d>", len(s.st.frames), s.st.count)
}
func (s *starlarkStack) Type() string                             { return stackAttrs.typeName }
func (s *starlarkStack) Hash() (uint32, error)                    { return stackAttrs.hash() }
func (s *starlarkStack) Attr(name string) (starlark.Value, error) { return stackAttrs.attr(s, name) }
func (s *starlarkStack) AttrNames() []string                      { return stackAttrs.attrNames() }

func (s *starlarkStack) frameAt(i int) *starlarkFrame {
	var line uint32
	if i < len(s.st.lines) {
		line = s.st.lines[i]
	}
	return &starlarkFrame{raw: s.st.frames[i], line: line}
}

func (s *starlarkStack) buildFrameList() *starlark.List {
	if s.frameList != nil {
		return s.frameList
	}
	elems := make([]starlark.Value, len(s.st.frames))
	for i := range s.st.frames {
		elems[i] = s.frameAt(i)
	}
	list := starlark.NewList(elems)
	list.Freeze()
	s.frameList = list
	return list
}

func (s *starlarkStack) methodHas(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var pattern string
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &pattern); err != nil {
		return nil, err
	}
	for _, fr := range s.st.frames {
		if matchesMethod(fr, pattern) {
			return starlark.True, nil
		}
	}
	return starlark.False, nil
}

func (s *starlarkStack) methodHasSeq(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	if len(kwargs) > 0 {
		return nil, fmt.Errorf("has_seq: unexpected keyword argument %s", kwargs[0][0])
	}
	if len(args) == 0 {
		return nil, fmt.Errorf("has_seq: requires at least one pattern argument")
	}
	patterns := make([]string, len(args))
	for i, a := range args {
		p, ok := starlark.AsString(a)
		if !ok {
			return nil, fmt.Errorf("has_seq: argument %d must be a string", i)
		}
		patterns[i] = p
	}
	pi := 0
	for _, fr := range s.st.frames {
		if matchesMethod(fr, patterns[pi]) {
			pi++
			if pi >= len(patterns) {
				return starlark.True, nil
			}
		}
	}
	return starlark.False, nil
}

func (s *starlarkStack) methodAbove(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var pattern string
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &pattern); err != nil {
		return nil, err
	}
	for i, fr := range s.st.frames {
		if matchesMethod(fr, pattern) {
			// Return frames above (closer to leaf = after this index).
			result := make([]starlark.Value, 0, len(s.st.frames)-i-1)
			for j := i + 1; j < len(s.st.frames); j++ {
				result = append(result, s.frameAt(j))
			}
			return starlark.NewList(result), nil
		}
	}
	return starlark.NewList(nil), nil
}

func (s *starlarkStack) methodBelow(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var pattern string
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &pattern); err != nil {
		return nil, err
	}
	for i, fr := range s.st.frames {
		if matchesMethod(fr, pattern) {
			// Return frames below (closer to root = before this index).
			result := make([]starlark.Value, i)
			for j := range i {
				result[j] = s.frameAt(j)
			}
			return starlark.NewList(result), nil
		}
	}
	return starlark.NewList(nil), nil
}

func (s *starlarkStack) methodThreadHas(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var pattern string
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &pattern); err != nil {
		return nil, err
	}
	return starlark.Bool(strings.Contains(s.st.thread, pattern)), nil
}

// ---------------------------------------------------------------------------
// starlarkFrame
// ---------------------------------------------------------------------------

type starlarkFrame struct {
	starlarkBase
	raw    string // original frame string from JFR/collapsed
	line   uint32
	parsed bool
	pkg    string
	cls    string
	method string
}

func (f *starlarkFrame) parse() {
	if f.parsed {
		return
	}
	f.parsed = true

	fqn := strings.ReplaceAll(f.raw, "/", ".")
	if strings.Contains(fqn, ".so.") {
		f.method = shortName(f.raw)
		return
	}

	lastDot := strings.LastIndexByte(fqn, '.')
	if lastDot < 0 {
		f.method = fqn
		return
	}
	f.method = fqn[lastDot+1:]
	prefix := fqn[:lastDot]
	if prevDot := strings.LastIndexByte(prefix, '.'); prevDot >= 0 {
		f.pkg = prefix[:prevDot]
		f.cls = prefix[prevDot+1:]
	} else {
		f.cls = prefix
	}
}

var frameAttrs = newAttrSpec("Frame", map[string]func(*starlarkFrame) starlark.Value{
	"name":   func(f *starlarkFrame) starlark.Value { return starlark.String(shortName(f.raw)) },
	"fqn":    func(f *starlarkFrame) starlark.Value { return starlark.String(strings.ReplaceAll(f.raw, "/", ".")) },
	"pkg":    func(f *starlarkFrame) starlark.Value { f.parse(); return starlark.String(f.pkg) },
	"cls":    func(f *starlarkFrame) starlark.Value { f.parse(); return starlark.String(f.cls) },
	"method": func(f *starlarkFrame) starlark.Value { f.parse(); return starlark.String(f.method) },
	"line":   func(f *starlarkFrame) starlark.Value { return starlark.MakeInt(int(f.line)) },
})

func (f *starlarkFrame) String() string                           { return shortName(f.raw) }
func (f *starlarkFrame) Type() string                             { return frameAttrs.typeName }
func (f *starlarkFrame) Hash() (uint32, error)                    { return frameAttrs.hash() }
func (f *starlarkFrame) Attr(name string) (starlark.Value, error) { return frameAttrs.attr(f, name) }
func (f *starlarkFrame) AttrNames() []string                      { return frameAttrs.attrNames() }

// ---------------------------------------------------------------------------
// starlarkMethod
// ---------------------------------------------------------------------------

type starlarkMethod struct {
	starlarkBase
	entry        hotEntry
	totalSamples int
}

var methodAttrs = newAttrSpec("Method", map[string]func(*starlarkMethod) starlark.Value{
	"name": func(m *starlarkMethod) starlark.Value { return starlark.String(m.entry.name) },
	"fqn":  func(m *starlarkMethod) starlark.Value { return starlark.String(m.entry.fqn) },
	"self": func(m *starlarkMethod) starlark.Value { return starlark.MakeInt(m.entry.selfCount) },
	"self_pct": func(m *starlarkMethod) starlark.Value {
		return starlark.Float(pctOf(m.entry.selfCount, m.totalSamples))
	},
	"total": func(m *starlarkMethod) starlark.Value { return starlark.MakeInt(m.entry.totalCount) },
	"total_pct": func(m *starlarkMethod) starlark.Value {
		return starlark.Float(pctOf(m.entry.totalCount, m.totalSamples))
	},
})

func (m *starlarkMethod) String() string                           { return m.entry.name }
func (m *starlarkMethod) Type() string                             { return methodAttrs.typeName }
func (m *starlarkMethod) Hash() (uint32, error)                    { return methodAttrs.hash() }
func (m *starlarkMethod) Attr(name string) (starlark.Value, error) { return methodAttrs.attr(m, name) }
func (m *starlarkMethod) AttrNames() []string                      { return methodAttrs.attrNames() }

// ---------------------------------------------------------------------------
// starlarkThread
// ---------------------------------------------------------------------------

type starlarkThread struct {
	starlarkBase
	entry        threadEntry
	totalSamples int
}

var threadAttrs = newAttrSpec("Thread", map[string]func(*starlarkThread) starlark.Value{
	"name":    func(t *starlarkThread) starlark.Value { return starlark.String(t.entry.name) },
	"samples": func(t *starlarkThread) starlark.Value { return starlark.MakeInt(t.entry.samples) },
	"pct":     func(t *starlarkThread) starlark.Value { return starlark.Float(pctOf(t.entry.samples, t.totalSamples)) },
})

func (t *starlarkThread) String() string                           { return t.entry.name }
func (t *starlarkThread) Type() string                             { return threadAttrs.typeName }
func (t *starlarkThread) Hash() (uint32, error)                    { return threadAttrs.hash() }
func (t *starlarkThread) Attr(name string) (starlark.Value, error) { return threadAttrs.attr(t, name) }
func (t *starlarkThread) AttrNames() []string                      { return threadAttrs.attrNames() }

// ---------------------------------------------------------------------------
// starlarkDiff
// ---------------------------------------------------------------------------

type starlarkDiff struct {
	starlarkBase
	result diffResult
}

func diffEntryList(entries []diffEntry) *starlark.List {
	elems := make([]starlark.Value, len(entries))
	for i, e := range entries {
		elems[i] = &starlarkDiffEntry{entry: e}
	}
	return starlark.NewList(elems)
}

var diffAttrs = newAttrSpec("Diff", map[string]func(*starlarkDiff) starlark.Value{
	"regressions":  func(d *starlarkDiff) starlark.Value { return diffEntryList(d.result.regressions) },
	"improvements": func(d *starlarkDiff) starlark.Value { return diffEntryList(d.result.improvements) },
	"added":        func(d *starlarkDiff) starlark.Value { return diffEntryList(d.result.added) },
	"removed":      func(d *starlarkDiff) starlark.Value { return diffEntryList(d.result.removed) },
	"all":          func(d *starlarkDiff) starlark.Value { return diffEntryList(d.result.all) },
})

func (d *starlarkDiff) String() string                           { return fmt.Sprintf("<Diff entries=%d>", len(d.result.all)) }
func (d *starlarkDiff) Type() string                             { return diffAttrs.typeName }
func (d *starlarkDiff) Hash() (uint32, error)                    { return diffAttrs.hash() }
func (d *starlarkDiff) Attr(name string) (starlark.Value, error) { return diffAttrs.attr(d, name) }
func (d *starlarkDiff) AttrNames() []string                      { return diffAttrs.attrNames() }

// ---------------------------------------------------------------------------
// starlarkDiffEntry
// ---------------------------------------------------------------------------

type starlarkDiffEntry struct {
	starlarkBase
	entry diffEntry
}

var diffEntryAttrs = newAttrSpec("DiffEntry", map[string]func(*starlarkDiffEntry) starlark.Value{
	"name":   func(e *starlarkDiffEntry) starlark.Value { return starlark.String(e.entry.name) },
	"fqn":    func(e *starlarkDiffEntry) starlark.Value { return starlark.String(e.entry.fqn) },
	"before": func(e *starlarkDiffEntry) starlark.Value { return starlark.Float(e.entry.before) },
	"after":  func(e *starlarkDiffEntry) starlark.Value { return starlark.Float(e.entry.after) },
	"delta":  func(e *starlarkDiffEntry) starlark.Value { return starlark.Float(e.entry.delta) },
})

func (e *starlarkDiffEntry) String() string        { return e.entry.name }
func (e *starlarkDiffEntry) Type() string          { return diffEntryAttrs.typeName }
func (e *starlarkDiffEntry) Hash() (uint32, error) { return diffEntryAttrs.hash() }
func (e *starlarkDiffEntry) Attr(name string) (starlark.Value, error) {
	return diffEntryAttrs.attr(e, name)
}
func (e *starlarkDiffEntry) AttrNames() []string { return diffEntryAttrs.attrNames() }
