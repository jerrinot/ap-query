package main

import (
	"errors"
	"fmt"
	"io"
	"regexp"
)

// loadOpts configures pure recording loading without CLI banners or stack filters.
type loadOpts struct {
	events         map[string]struct{} // nil = metadata/counts only
	collectTimed   bool
	window         *durationWindow
	spanFilter     *spanFilter
	during         *userFilter
	collectSpans   bool
	countUsers     bool
	collectUsers   bool
	userTypes      []string
	warnLargeCount bool
	errOut         io.Writer
}

// recording holds the parsed contents of a single profile input (JFR, pprof,
// or collapsed text, whether from a file path or stdin).
type recording struct {
	format profileFormat  // resolved format (stdin resolved to formatPprof or formatCollapsed)
	parsed *parsedProfile // non-nil for JFR or pprof
	sf     *stackFile     // non-nil for collapsed text
}

func loadRecording(path string, in io.Reader, opts loadOpts) (*recording, error) {
	if path == "-" {
		res, err := parseStdin(in, opts.events)
		if err != nil {
			return nil, err
		}
		if res.parsed != nil {
			return &recording{format: formatPprof, parsed: res.parsed}, nil
		}
		return &recording{format: formatCollapsed, sf: res.sf}, nil
	}

	switch format := detectFormat(path); format {
	case formatJFR:
		parsed, err := parseJFRData(path, opts.events, parseOpts{
			during:            opts.during,
			countUsers:        opts.countUsers,
			collectUsers:      opts.collectUsers,
			userTypes:         opts.userTypes,
			collectTimestamps: opts.collectTimed,
			window:            opts.window,
			warnLargeCount:    opts.warnLargeCount,
			collectSpans:      opts.collectSpans,
			spanFilter:        opts.spanFilter,
			errOut:            opts.errOut,
		})
		if err != nil {
			return nil, err
		}
		return &recording{format: formatJFR, parsed: parsed}, nil
	case formatPprof:
		parsed, err := parsePprofData(path, opts.events)
		if err != nil {
			return nil, err
		}
		return &recording{format: formatPprof, parsed: parsed}, nil
	default:
		rc, err := openReader(path)
		if err != nil {
			return nil, err
		}
		defer rc.Close()
		sf, err := parseCollapsed(rc)
		if err != nil {
			return nil, err
		}
		return &recording{format: formatCollapsed, sf: sf}, nil
	}
}

func (r *recording) hasMetadata() bool { return r.parsed != nil }

func (r *recording) rawEventCounts() map[string]int {
	if r.parsed == nil {
		return nil
	}
	return r.parsed.eventCounts
}

func (r *recording) eventCounts(useTimed bool) map[string]int {
	if r.parsed == nil {
		return nil
	}
	if useTimed && r.parsed.timedEvents != nil {
		return eventCountsFromTimedEvents(r.parsed.timedEvents)
	}
	return r.parsed.eventCounts
}

func (r *recording) spanNanos() int64 {
	if r.parsed == nil {
		return 0
	}
	return r.parsed.spanNanos
}

func (r *recording) sampleSet(event string, timed bool) *sampleSet {
	if r.parsed != nil {
		if timed && r.parsed.timedEvents != nil {
			return &sampleSet{
				sf:       r.parsed.stacksByEvent[event],
				timed:    r.parsed.timedEvents[event],
				hasTimed: true,
			}
		}
		return newAggregatedSamples(r.parsed.stacksByEvent[event])
	}
	return newAggregatedSamples(r.sf)
}

// validateExplicitEvent validates an explicitly-requested event name against
// the recording's unfiltered metadata (for CLI commands).
func (r *recording) validateExplicitEvent(event string) error {
	if isKnownEventType(event) {
		return nil
	}
	if r.parsed == nil {
		return fmt.Errorf("unknown event type %q (valid: %s)", event, validEventTypesString())
	}
	if r.parsed.eventCounts[event] == 0 {
		return eventNotFoundError(event, r.parsed.eventCounts, "no events in file")
	}
	return nil
}

// sampleSet represents a filtered set of profiling samples, backed either by
// aggregated stacks (*stackFile, low-memory fast path for non-timed queries)
// or individual timed events ([]timedEvent, when timestamps are active).
type sampleSet struct {
	sf       *stackFile
	timed    []timedEvent
	hasTimed bool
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

// profileRequest describes a single-recording load & scope request without
// CLI presentation flags.
type profileRequest struct {
	path          string
	eventFlag     string
	fromStr       string
	toStr         string
	spanTag       string
	spanMin       string
	during        string
	duringMin     string
	where         []string
	overlays      []string
	collectSpans  bool
	countUsers    bool
	needTimed     bool
	requireJFRMsg string
}

// loadedProfile is the pure data result of loading, validating, and resolving
// the event type for a profile request.
type loadedProfile struct {
	rec         *recording
	samples     *sampleSet
	eventType   string
	eventReason eventSelectionReason
	eventCounts map[string]int
	fromNanos   int64
	toNanos     int64
	spanFilter  *spanFilter
	needTimed   bool
}

func loadProfile(ioStreams appIO, req profileRequest) (*loadedProfile, error) {
	ioStreams = ioStreams.withDefaults()
	eventExplicit := req.eventFlag != ""
	eventType := req.eventFlag
	if eventType == "" {
		eventType = "cpu"
	}
	format := detectFormat(req.path)
	if !isKnownEventType(eventType) && format == formatCollapsed && req.path != "-" {
		return nil, fmt.Errorf("unknown event type %q (valid: %s)", eventType, validEventTypesString())
	}

	window, err := parseDurationWindow("--from", req.fromStr, "--to", req.toStr)
	if err != nil {
		return nil, err
	}
	fromNanos := window.fromNanos
	toNanos := window.toNanos
	needTimed := window.specified || req.needTimed || req.collectSpans

	spanFilter, err := parseSpanFilter(req.spanTag, req.spanMin)
	if err != nil {
		return nil, err
	}
	if spanFilter != nil {
		if format != formatJFR {
			return nil, fmt.Errorf("--span/--span-min require a JFR file (spans are async-profiler JFR events)")
		}
		needTimed = true
	}
	during, err := parseDuring(req.during, req.duringMin, req.where)
	if err != nil {
		return nil, err
	}
	if during != nil {
		if format != formatJFR {
			return nil, fmt.Errorf("--during requires a JFR file")
		}
		needTimed = true
	}

	if req.requireJFRMsg != "" && format != formatJFR {
		return nil, errors.New(req.requireJFRMsg)
	}

	if needTimed && format != formatJFR {
		fmt.Fprintln(ioStreams.err, "warning: --from/--to ignored for non-JFR input (no timestamps)")
		needTimed = false
		fromNanos = -1
		toNanos = -1
	}

	eventsToParse := allEventTypes()
	if eventExplicit {
		eventsToParse = singleEventType(eventType)
	}

	lo := loadOpts{
		events:         eventsToParse,
		collectTimed:   needTimed,
		spanFilter:     spanFilter,
		collectSpans:   req.collectSpans,
		during:         during,
		countUsers:     req.countUsers,
		userTypes:      req.overlays,
		warnLargeCount: true,
		errOut:         ioStreams.err,
	}
	if needTimed {
		lo.window = &durationWindow{fromNanos: fromNanos, toNanos: toNanos}
	}

	rec, err := loadRecording(req.path, ioStreams.in, lo)
	if err != nil {
		return nil, err
	}

	if rec.format == formatJFR {
		if spanFilter != nil && !rec.parsed.spanEventSeen {
			fmt.Fprintln(ioStreams.err, "warning: recording has no profiler.Span events (needs async-profiler 4.5+ and an instrumented application); result will be empty")
		}
		if fromNanos >= 0 && rec.parsed.spanNanos > 0 && fromNanos >= rec.parsed.spanNanos {
			fmt.Fprintf(ioStreams.err, "warning: --from %s is beyond recording duration (%s); result will be empty\n",
				req.fromStr, formatDuration(rec.parsed.spanNanos))
			fromNanos = rec.parsed.spanNanos
		}
		if toNanos >= 0 && rec.parsed.spanNanos > 0 && toNanos > rec.parsed.spanNanos {
			toNanos = rec.parsed.spanNanos
		}
	}

	eventCounts := rec.eventCounts(needTimed)
	eventReason := eventReasonUnknown
	if rec.hasMetadata() {
		eventType, eventReason = resolveEventType(eventType, eventExplicit, eventCounts)
	}

	if eventExplicit {
		if err := rec.validateExplicitEvent(eventType); err != nil {
			return nil, err
		}
	}

	return &loadedProfile{
		rec:         rec,
		samples:     rec.sampleSet(eventType, needTimed),
		eventType:   eventType,
		eventReason: eventReason,
		eventCounts: eventCounts,
		fromNanos:   fromNanos,
		toNanos:     toNanos,
		spanFilter:  spanFilter,
		needTimed:   needTimed,
	}, nil
}

// applyStackFilters applies thread and idle filters to samples and reports
// sample counts to errOut.
func applyStackFilters(errOut io.Writer, samples *sampleSet, thread string, noIdle bool) *sampleSet {
	if thread != "" {
		totalBefore := samples.totalSamples()
		samples = samples.filterThread(thread)
		if totalBefore > 0 {
			after := samples.totalSamples()
			fmt.Fprintf(errOut, "Thread filter: %s — %d/%d samples (%.1f%%)\n",
				thread, after, totalBefore, pctOf(after, totalBefore))
		}
	}
	if noIdle {
		totalBefore := samples.totalSamples()
		samples = samples.filterIdle()
		if totalBefore > 0 {
			after := samples.totalSamples()
			fmt.Fprintf(errOut, "Idle filter: %d/%d samples remain (%.1f%% idle removed)\n",
				after, totalBefore, pctOf(totalBefore-after, totalBefore))
		}
	}
	return samples
}

func reportSpanAndWindow(w io.Writer, lp *loadedProfile, spanTag, spanMin string) {
	if lp.spanFilter != nil {
		switch {
		case spanTag != "" && spanMin != "":
			fmt.Fprintf(w, "Spans: tag %s, at least %s\n", spanTag, spanMin)
		case spanTag != "":
			fmt.Fprintf(w, "Spans: tag %s\n", spanTag)
		default:
			fmt.Fprintf(w, "Spans: at least %s\n", spanMin)
		}
	}
	if lp.needTimed {
		if lp.fromNanos >= 0 && lp.toNanos >= 0 {
			fmt.Fprintf(w, "Window: %s to %s\n", formatDuration(lp.fromNanos), formatDuration(lp.toNanos))
		} else if lp.fromNanos >= 0 {
			fmt.Fprintf(w, "Window: %s to end\n", formatDuration(lp.fromNanos))
		} else if lp.toNanos >= 0 {
			fmt.Fprintf(w, "Window: start to %s\n", formatDuration(lp.toNanos))
		}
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
