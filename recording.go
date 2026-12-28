package main

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"regexp"
)

// loadOpts says what to read from a recording.
type loadOpts struct {
	keepJFR        bool                // scripts can request new views of the same recording
	requireJFR     string              // error to return for any other format, "" accepts all
	events         map[string]struct{} // nil = metadata/counts only
	collectTimed   bool
	window         *durationWindow
	spanFilter     *spanFilter
	operation      *operationFilter
	during         *userFilter
	collectSpans   bool
	countUsers     bool
	collectUsers   bool
	userTypes      []string
	warnLargeCount bool
	errOut         io.Writer
}

func (o loadOpts) parseOpts() parseOpts {
	return parseOpts{
		during:            o.during,
		countUsers:        o.countUsers,
		collectUsers:      o.collectUsers,
		userTypes:         o.userTypes,
		collectTimestamps: o.collectTimed,
		window:            o.window,
		warnLargeCount:    o.warnLargeCount,
		collectSpans:      o.collectSpans,
		spanFilter:        o.spanFilter,
		operation:         o.operation,
		errOut:            o.errOut,
	}
}

// recording holds the parsed contents of a single profile input (JFR, pprof,
// or collapsed text, whether from a file path or stdin).
type recording struct {
	name   string // for messages
	format profileFormat
	parsed *parsedProfile // non-nil for JFR or pprof
	sf     *stackFile     // non-nil for collapsed text
}

func loadRecording(path string, in io.Reader, opts loadOpts) (*recording, error) {
	// A JFR recording cannot come from stdin, so don't wait for other input.
	if opts.requireJFR != "" && path == "-" {
		return nil, errors.New(opts.requireJFR)
	}
	data, err := readInput(path, in)
	if err != nil {
		return nil, err
	}
	rec, err := parseInput(path, data, opts)
	if err == nil && opts.keepJFR && rec.format == formatJFR {
		rec.parsed.jfrData = data
	}
	return rec, err
}

func (r *recording) hasMetadata() bool { return r.parsed != nil }

// rawEventCounts returns the samples per event type before any filter, or nil
// for collapsed text, which does not record its event type.
func (r *recording) rawEventCounts() map[string]int {
	if r.parsed == nil {
		return nil
	}
	return r.parsed.eventCounts
}

// scopedEventCounts is rawEventCounts limited to the time window, spans and
// user events the recording was loaded with.
func (r *recording) scopedEventCounts() map[string]int {
	if r.parsed != nil && r.parsed.timedEvents != nil {
		return eventCountsFromTimedEvents(r.parsed.timedEvents)
	}
	return r.rawEventCounts()
}

func (r *recording) spanNanos() int64 {
	if r.parsed == nil {
		return 0
	}
	return r.parsed.spanNanos
}

func (r *recording) sampleSet(event string) *sampleSet {
	if r.parsed == nil {
		return newAggregatedSamples(r.sf)
	}
	if r.parsed.timedEvents != nil {
		return &sampleSet{
			sf:       r.parsed.stacksByEvent[event],
			timed:    r.parsed.timedEvents[event],
			hasTimed: true,
		}
	}
	return newAggregatedSamples(r.parsed.stacksByEvent[event])
}

// whyEmpty explains why loading event with the given scope flags selected
// nothing.
func (r *recording) whyEmpty(event, scope string) string {
	total := r.rawEventCounts()[event]
	switch {
	case r.parsed == nil:
		return r.name + " has no stacks"
	case total == 0:
		return r.name + " has no sample events"
	case scope != "":
		return fmt.Sprintf("all %d %s samples removed by %s", total, event, scope)
	default:
		return fmt.Sprintf("none of the %d %s samples has a stack trace", total, event)
	}
}

// sampleSet represents a filtered set of profiling samples, backed either by
// aggregated stacks (*stackFile, low-memory fast path for non-timed queries)
// or individual timed events ([]timedEvent, when timestamps are active).
type sampleSet struct {
	sf       *stackFile
	timed    []timedEvent
	hasTimed bool
	whyEmpty string // set when no samples are left
}

func newAggregatedSamples(sf *stackFile) *sampleSet {
	if sf == nil {
		sf = &stackFile{}
	}
	return &sampleSet{sf: sf}
}

func newTimedSamples(events []timedEvent) *sampleSet {
	return &sampleSet{timed: events, hasTimed: true}
}

func (s *sampleSet) stacks() *stackFile {
	if s.sf == nil {
		if s.hasTimed {
			s.sf = buildStackFileFromTimed(s.timed)
		} else {
			s.sf = &stackFile{}
		}
	}
	return s.sf
}

func (s *sampleSet) totalSamples() int {
	if s.sf != nil {
		return s.sf.totalSamples
	}
	if s.hasTimed {
		return sumEventWeights(s.timed)
	}
	return 0
}

func (s *sampleSet) empty() bool { return s.totalSamples() == 0 }

// noSamples is what commands print in place of a result.
func (s *sampleSet) noSamples() string { return "no samples: " + s.whyEmpty }

func (s *sampleSet) filterThread(thread string) *sampleSet {
	if thread == "" {
		return s
	}
	if s.hasTimed {
		return newTimedSamples(filterEventsByThread(s.timed, thread))
	}
	return newAggregatedSamples(s.stacks().filterByThread(thread))
}

func (s *sampleSet) filterIdle() *sampleSet {
	if s.hasTimed {
		return newTimedSamples(filterIdleEvents(s.timed))
	}
	return newAggregatedSamples(s.stacks().filterIdle())
}

func (s *sampleSet) hideFrames(re *regexp.Regexp) *sampleSet {
	if re == nil {
		return s
	}
	if s.hasTimed {
		return newTimedSamples(hideFramesInTimedEvents(s.timed, re))
	}
	return newAggregatedSamples(s.stacks().hideFrames(re))
}

// profileRequest describes which samples of a recording to load.
type profileRequest struct {
	keepJFR      bool
	path         string
	event        string          // "" picks cpu, or the dominant event without cpu
	window       *durationWindow // nil = full recording
	spanFilter   *spanFilter
	operation    *operationFilter
	during       *userFilter
	scope        string // the active selection flags for messages
	requireJFR   string // error to return for any other format, "" accepts all
	overlays     []string
	collectSpans bool
	countUsers   bool
	needTimed    bool
}

// loadedProfile holds the samples a profileRequest selected.
type loadedProfile struct {
	rec         *recording
	samples     *sampleSet
	eventType   string
	eventReason eventSelectionReason
	window      *durationWindow // clamped to the recording, nil = full recording
}

// loadProfile is the single path from a file to samples, for commands and
// scripts. An explicitly requested event must exist in the recording. The
// default event depends on the recording alone, so narrowing the scope never
// switches to another event.
func loadProfile(ioStreams appIO, req profileRequest) (*loadedProfile, error) {
	ioStreams = ioStreams.withDefaults()
	rec, err := loadRecording(req.path, ioStreams.in, loadOpts{
		keepJFR:        req.keepJFR,
		requireJFR:     req.requireJFR,
		events:         eventsToParse(req.event),
		collectTimed:   req.needTimed || req.collectSpans || req.window != nil,
		window:         req.window,
		spanFilter:     req.spanFilter,
		operation:      req.operation,
		collectSpans:   req.collectSpans,
		during:         req.during,
		countUsers:     req.countUsers,
		userTypes:      req.overlays,
		warnLargeCount: true,
		errOut:         ioStreams.err,
	})
	if err != nil {
		return nil, err
	}
	if err := checkExplicitEvent(req.event, rec); err != nil {
		return nil, err
	}

	if req.spanFilter != nil && !req.collectSpans && rec.parsed.spanCount == 0 {
		fmt.Fprintln(ioStreams.err, "warning: recording has no profiler.Span events (needs async-profiler 4.5+ and an instrumented application); result will be empty")
	}

	eventType, eventReason := resolveEventType(cmp.Or(req.event, defaultEvent), req.event != "", rec.rawEventCounts())
	samples := rec.sampleSet(eventType)
	if samples.empty() {
		samples.whyEmpty = rec.whyEmpty(eventType, req.scope)
	}
	return &loadedProfile{
		rec:         rec,
		samples:     samples,
		eventType:   eventType,
		eventReason: eventReason,
		window:      clampWindow(ioStreams.err, req.window, rec.spanNanos()),
	}, nil
}

// clampWindow limits a window to the recording and warns if it starts later.
func clampWindow(errOut io.Writer, window *durationWindow, spanNanos int64) *durationWindow {
	if window == nil || spanNanos <= 0 {
		return window
	}
	clamped := *window
	if window.fromNanos >= spanNanos {
		fmt.Fprintf(errOut, "warning: %s is beyond recording duration (%s); result will be empty\n",
			window.fromText, formatDuration(spanNanos))
	}
	clamped.fromNanos = min(window.fromNanos, spanNanos)
	clamped.toNanos = min(window.toNanos, spanNanos)
	return &clamped
}

// applyStackFilters applies the thread and idle filters and reports the
// remaining sample counts to errOut. label tells apart the events of a
// comparison, "" otherwise.
func applyStackFilters(errOut io.Writer, samples *sampleSet, thread string, noIdle bool, label string) *sampleSet {
	if label != "" {
		label = " (" + label + ")"
	}
	if thread != "" && !samples.empty() {
		before := samples.totalSamples()
		samples = samples.filterThread(thread)
		after := samples.totalSamples()
		fmt.Fprintf(errOut, "Thread filter%s: %s — %d/%d samples (%.1f%%)\n",
			label, thread, after, before, pctOf(after, before))
		if after == 0 {
			samples.whyEmpty = fmt.Sprintf("all %d samples removed by --thread %s", before, quoteArg(thread))
		}
	}
	if noIdle && !samples.empty() {
		before := samples.totalSamples()
		samples = samples.filterIdle()
		after := samples.totalSamples()
		fmt.Fprintf(errOut, "Idle filter%s: %d/%d samples remain (%.1f%% idle removed)\n",
			label, after, before, pctOf(before-after, before))
		if after == 0 {
			samples.whyEmpty = fmt.Sprintf("all %d samples removed by --no-idle", before)
		}
	}
	return samples
}

func reportSpans(w io.Writer, spanTag, spanMin string) {
	switch {
	case spanTag != "" && spanMin != "":
		fmt.Fprintf(w, "Spans: tag %s, at least %s\n", spanTag, spanMin)
	case spanTag != "":
		fmt.Fprintf(w, "Spans: tag %s\n", spanTag)
	case spanMin != "":
		fmt.Fprintf(w, "Spans: at least %s\n", spanMin)
	}
}

func reportWindow(w io.Writer, window *durationWindow) {
	from, to := window.bounds()
	switch {
	case from >= 0 && to >= 0:
		fmt.Fprintf(w, "Window: %s to %s\n", formatDuration(from), formatDuration(to))
	case from >= 0:
		fmt.Fprintf(w, "Window: %s to end\n", formatDuration(from))
	case to >= 0:
		fmt.Fprintf(w, "Window: start to %s\n", formatDuration(to))
	}
}

func reportWallIdleHint(w io.Writer, sf *stackFile, eventType string, noIdle bool) {
	if eventType != "wall" || noIdle || sf.totalSamples == 0 {
		return
	}
	idleCount := 0
	for i := range sf.stacks {
		st := &sf.stacks[i]
		if len(st.frames) > 0 && isIdleLeaf(st.frames[len(st.frames)-1]) {
			idleCount += st.count
		}
	}
	if float64(idleCount)/float64(sf.totalSamples) > 0.5 {
		fmt.Fprintf(w, "Hint: %.0f%% of samples have idle leaf frames; consider --no-idle\n",
			pctOf(idleCount, sf.totalSamples))
	}
}
