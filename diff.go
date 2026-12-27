package main

import (
	"fmt"
	"io"
	"math"
	"sort"
	"strings"

	"github.com/spf13/cobra"
)

type singleAssignStringValue struct {
	name   string
	value  *string
	wasSet bool
}

func (s *singleAssignStringValue) String() string {
	if s.value == nil {
		return ""
	}
	return *s.value
}

func (s *singleAssignStringValue) Set(v string) error {
	if s.wasSet {
		return fmt.Errorf("%s must not be repeated", s.name)
	}
	s.wasSet = true
	if s.value != nil {
		*s.value = v
	}
	return nil
}

func (s *singleAssignStringValue) Type() string {
	return "string"
}

type diffSide struct {
	path        string
	parsed      *parsedProfile // non-nil for JFR/pprof
	collapsedSF *stackFile     // non-nil for collapsed stdin
}

func parseDiffSide(ioStreams appIO, path string, eventsToParse map[string]struct{}) (diffSide, error) {
	if path == "-" {
		res, err := parseStdin(ioStreams.in, eventsToParse)
		if err != nil {
			return diffSide{}, err
		}
		if res.parsed != nil {
			return diffSide{path: path, parsed: res.parsed}, nil
		}
		return diffSide{path: path, collapsedSF: res.sf}, nil
	}
	p, err := parseStructuredProfile(path, eventsToParse, ioStreams.err)
	if err != nil {
		return diffSide{}, err
	}
	return diffSide{path: path, parsed: p}, nil
}

func (s diffSide) eventCounts() map[string]int {
	if s.parsed != nil {
		return s.parsed.eventCounts
	}
	return nil
}

func (s diffSide) stackFile(eventType string) (*stackFile, error) {
	switch {
	case s.parsed != nil:
		if sf := s.parsed.stacksByEvent[eventType]; sf != nil {
			return sf, nil
		}
		return &stackFile{}, nil
	case s.collapsedSF != nil:
		return s.collapsedSF, nil
	default:
		sf, _, err := openInput(s.path, eventType)
		return sf, err
	}
}

func newDiffCmd(ioStreams appIO) *cobra.Command {
	var event string
	var thread string
	var minDelta float64
	var top int
	var fqn bool
	var fromStr string
	var toStr string
	var vsFromStr string
	var vsToStr string
	cmd := &cobra.Command{
		Use:   "diff <before> <after> | diff <file> --from DURATION [--to DURATION] --vs-from DURATION [--vs-to DURATION]",
		Short: "Compare two profiles: shows REGRESSION / IMPROVEMENT / NEW / GONE",
		Example: strings.Join([]string{
			"  ap-query diff before.jfr after.jfr --min-delta 0.5",
			"  ap-query diff profile.jfr --from 55s --to 1m05s --vs-from 2m45s --vs-to 3m10s",
		}, "\n"),
		Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			windowMode := fromStr != "" || toStr != "" || vsFromStr != "" || vsToStr != ""
			if len(args) == 1 {
				path := args[0]
				if !windowMode {
					return fmt.Errorf("single-file diff requires two time windows: --from/--to and --vs-from/--vs-to")
				}
				if detectFormat(path) != formatJFR {
					return fmt.Errorf("single-file window diff requires a JFR file")
				}
				beforeWindow, err := parseDurationWindow("--from", fromStr, "--to", toStr)
				if err != nil {
					return err
				}
				if !beforeWindow.specified {
					return fmt.Errorf("single-file diff requires at least one of --from or --to")
				}
				afterWindow, err := parseDurationWindow("--vs-from", vsFromStr, "--vs-to", vsToStr)
				if err != nil {
					return err
				}
				if !afterWindow.specified {
					return fmt.Errorf("single-file diff requires at least one of --vs-from or --vs-to")
				}
				return runSingleFileWindowDiff(ioStreams, path, beforeWindow, afterWindow, event, thread, minDelta, top, fqn)
			}
			if windowMode {
				return fmt.Errorf("--from/--to/--vs-from/--vs-to can only be used with single-file diff mode")
			}
			return runTwoFileDiff(ioStreams, args[0], args[1], event, thread, minDelta, top, fqn)
		},
	}
	cmd.Flags().StringVarP(&event, "event", "e", "", "Event type: cpu, wall, alloc, lock, or hardware counter name (default: cpu)")
	cmd.Flags().StringVarP(&thread, "thread", "t", "", "Filter to threads matching substring")
	cmd.Flags().Float64Var(&minDelta, "min-delta", 0.5, "Hide entries below this % change")
	cmd.Flags().IntVar(&top, "top", 0, "Limit output rows (default: unlimited)")
	cmd.Flags().BoolVar(&fqn, "fqn", false, "Show fully-qualified names")
	cmd.Flags().Var(&singleAssignStringValue{name: "--from", value: &fromStr}, "from", "Start of first time window (single-file JFR diff only)")
	cmd.Flags().Var(&singleAssignStringValue{name: "--to", value: &toStr}, "to", "End of first time window (single-file JFR diff only)")
	cmd.Flags().Var(&singleAssignStringValue{name: "--vs-from", value: &vsFromStr}, "vs-from", "Start of second time window (single-file JFR diff only)")
	cmd.Flags().Var(&singleAssignStringValue{name: "--vs-to", value: &vsToStr}, "vs-to", "End of second time window (single-file JFR diff only)")
	return cmd
}

func runTwoFileDiff(ioStreams appIO, beforePath, afterPath, event, thread string, minDelta float64, top int, fqn bool) error {
	ioStreams = ioStreams.withDefaults()
	eventExplicit := event != ""
	eventType := event
	if eventType == "" {
		eventType = "cpu"
	}
	if !isKnownEventType(eventType) {
		beforeFmt := detectFormat(beforePath)
		afterFmt := detectFormat(afterPath)
		if (beforeFmt == formatCollapsed && beforePath != "-") &&
			(afterFmt == formatCollapsed && afterPath != "-") {
			return fmt.Errorf("unknown event type %q (valid: %s)", eventType, validEventTypesString())
		}
	}

	eventsToParse := allEventTypes()
	if eventExplicit {
		eventsToParse = singleEventType(eventType)
	}

	beforeSide, err := parseDiffSide(ioStreams, beforePath, eventsToParse)
	if err != nil {
		return err
	}
	afterSide, err := parseDiffSide(ioStreams, afterPath, eventsToParse)
	if err != nil {
		return err
	}

	beforeEventCounts := beforeSide.eventCounts()
	afterEventCounts := afterSide.eventCounts()
	eventType, eventReason := resolveEventTypeForDiff(eventType, eventExplicit, beforeEventCounts, afterEventCounts)

	if eventExplicit && !isKnownEventType(eventType) {
		combined := combineEventCounts(beforeEventCounts, afterEventCounts)
		if combined[eventType] == 0 {
			return eventNotFoundError(eventType, combined, "no events in files")
		}
	}

	before, err := beforeSide.stackFile(eventType)
	if err != nil {
		return err
	}
	after, err := afterSide.stackFile(eventType)
	if err != nil {
		return err
	}
	if thread != "" {
		before = before.filterByThread(thread)
		after = after.filterByThread(thread)
	}
	printEventSelectionForDiff(ioStreams.err, eventType, eventReason, beforeEventCounts, afterEventCounts)
	cmdDiff(ioStreams.out, before, after, minDelta, top, fqn)
	return nil
}

func filterTimedWindow(timedByEvent map[string][]timedEvent, w durationWindow) map[string][]timedEvent {
	out := make(map[string][]timedEvent, len(timedByEvent))
	for eventType, events := range timedByEvent {
		var matched []timedEvent
		for i := range events {
			if w.contains(events[i].offsetNanos) {
				matched = append(matched, events[i])
			}
		}
		if len(matched) > 0 {
			out[eventType] = matched
		}
	}
	return out
}

func runSingleFileWindowDiff(ioStreams appIO, path string, beforeWindow, afterWindow durationWindow, event, thread string, minDelta float64, top int, fqn bool) error {
	ioStreams = ioStreams.withDefaults()
	eventExplicit := event != ""
	eventType := event
	if eventType == "" {
		eventType = "cpu"
	}

	eventsToParse := allEventTypes()
	if eventExplicit {
		eventsToParse = singleEventType(eventType)
	}

	// Parse the JFR once over the bounding interval of both windows.
	minFrom := int64(-1)
	if beforeWindow.fromNanos >= 0 && afterWindow.fromNanos >= 0 {
		minFrom = min(beforeWindow.fromNanos, afterWindow.fromNanos)
	}
	maxTo := int64(-1)
	if beforeWindow.toNanos >= 0 && afterWindow.toNanos >= 0 {
		maxTo = max(beforeWindow.toNanos, afterWindow.toNanos)
	}

	parsed, err := parseJFRData(path, eventsToParse, parseOpts{
		collectTimestamps: true,
		window:            &durationWindow{fromNanos: minFrom, toNanos: maxTo},
		errOut:            ioStreams.err,
	})
	if err != nil {
		return err
	}

	beforeTimed := filterTimedWindow(parsed.timedEvents, beforeWindow)
	afterTimed := filterTimedWindow(parsed.timedEvents, afterWindow)
	beforeEventCounts := eventCountsFromTimedEvents(beforeTimed)
	afterEventCounts := eventCountsFromTimedEvents(afterTimed)

	eventType, eventReason := resolveEventTypeForDiff(eventType, eventExplicit, beforeEventCounts, afterEventCounts)

	if eventExplicit && !isKnownEventType(eventType) && parsed.eventCounts[eventType] == 0 {
		return eventNotFoundError(eventType, parsed.eventCounts, "no events in file")
	}

	before := buildStackFileFromTimed(beforeTimed[eventType])
	after := buildStackFileFromTimed(afterTimed[eventType])

	if thread != "" {
		before = before.filterByThread(thread)
		after = after.filterByThread(thread)
	}

	printEventSelectionForDiff(ioStreams.err, eventType, eventReason, beforeEventCounts, afterEventCounts)
	cmdDiff(ioStreams.out, before, after, minDelta, top, fqn)
	return nil
}

func selfPcts(sf *stackFile, fqn bool) map[string]float64 {
	counts := selfCounts(sf, fqn)
	pcts := make(map[string]float64, len(counts))
	if sf.totalSamples > 0 {
		for name, c := range counts {
			pcts[name] = pctOf(c, sf.totalSamples)
		}
	}
	return pcts
}

type diffEntry struct {
	name   string
	fqn    string
	before float64
	after  float64
	delta  float64
}

type diffResult struct {
	regressions  []diffEntry
	improvements []diffEntry
	added        []diffEntry
	removed      []diffEntry
	all          []diffEntry
}

func computeDiff(before, after *stackFile, minDelta float64, top int, fqn bool) diffResult {
	beforePct := selfPcts(before, fqn)
	afterPct := selfPcts(after, fqn)

	var fqnByShort map[string]string
	if !fqn {
		beforeFQN := selfPcts(before, true)
		afterFQN := selfPcts(after, true)
		bestWeight := make(map[string]float64)
		fqnByShort = make(map[string]string)
		record := func(rawFQN string, weight float64) {
			short := shortName(rawFQN)
			prev, exists := fqnByShort[short]
			if !exists || weight > bestWeight[short] || (weight == bestWeight[short] && rawFQN < prev) {
				fqnByShort[short] = rawFQN
				bestWeight[short] = weight
			}
		}
		for f, p := range beforeFQN {
			record(f, p+afterFQN[f])
		}
		for f, p := range afterFQN {
			if _, seen := beforeFQN[f]; !seen {
				record(f, p)
			}
		}
	}

	allMethods := make(map[string]struct{}, len(beforePct)+len(afterPct))
	for m := range beforePct {
		allMethods[m] = struct{}{}
	}
	for m := range afterPct {
		allMethods[m] = struct{}{}
	}

	var res diffResult
	for m := range allMethods {
		b, inBefore := beforePct[m]
		a, inAfter := afterPct[m]
		delta := a - b

		entryFQN := m
		if !fqn {
			if f := fqnByShort[m]; f != "" {
				entryFQN = f
			}
		}

		switch {
		case inBefore && inAfter:
			if math.Abs(delta) < minDelta {
				continue
			}
			entry := diffEntry{name: m, fqn: entryFQN, before: b, after: a, delta: delta}
			res.all = append(res.all, entry)
			if delta > 0 {
				res.regressions = append(res.regressions, entry)
			} else {
				res.improvements = append(res.improvements, entry)
			}
		case inAfter:
			if a < minDelta {
				continue
			}
			entry := diffEntry{name: m, fqn: entryFQN, before: 0, after: a, delta: a}
			res.added = append(res.added, entry)
			res.all = append(res.all, entry)
		case inBefore:
			if b < minDelta {
				continue
			}
			entry := diffEntry{name: m, fqn: entryFQN, before: b, after: 0, delta: -b}
			res.removed = append(res.removed, entry)
			res.all = append(res.all, entry)
		}
	}

	sort.Slice(res.regressions, func(i, j int) bool {
		if res.regressions[i].delta != res.regressions[j].delta {
			return res.regressions[i].delta > res.regressions[j].delta
		}
		return res.regressions[i].name < res.regressions[j].name
	})
	sort.Slice(res.improvements, func(i, j int) bool {
		if res.improvements[i].delta != res.improvements[j].delta {
			return res.improvements[i].delta < res.improvements[j].delta
		}
		return res.improvements[i].name < res.improvements[j].name
	})
	sort.Slice(res.added, func(i, j int) bool {
		if res.added[i].after != res.added[j].after {
			return res.added[i].after > res.added[j].after
		}
		return res.added[i].name < res.added[j].name
	})
	sort.Slice(res.removed, func(i, j int) bool {
		if res.removed[i].before != res.removed[j].before {
			return res.removed[i].before > res.removed[j].before
		}
		return res.removed[i].name < res.removed[j].name
	})
	sort.Slice(res.all, func(i, j int) bool {
		ai, aj := math.Abs(res.all[i].delta), math.Abs(res.all[j].delta)
		if ai != aj {
			return ai > aj
		}
		return res.all[i].name < res.all[j].name
	})

	res.regressions = res.regressions[:truncate(len(res.regressions), top)]
	res.improvements = res.improvements[:truncate(len(res.improvements), top)]
	res.added = res.added[:truncate(len(res.added), top)]
	res.removed = res.removed[:truncate(len(res.removed), top)]
	res.all = res.all[:truncate(len(res.all), top)]
	return res
}

func cmdDiff(w io.Writer, before, after *stackFile, minDelta float64, top int, fqn bool) {
	res := computeDiff(before, after, minDelta, top, fqn)
	anyOutput := false

	if len(res.regressions) > 0 {
		fmt.Fprintln(w, "REGRESSION")
		for _, e := range res.regressions {
			fmt.Fprintf(w, "  %-50s %5.1f%% -> %5.1f%%  (+%.1f%%)\n", e.name, e.before, e.after, e.delta)
		}
		anyOutput = true
	}
	if len(res.improvements) > 0 {
		fmt.Fprintln(w, "IMPROVEMENT")
		for _, e := range res.improvements {
			fmt.Fprintf(w, "  %-50s %5.1f%% -> %5.1f%%  (%.1f%%)\n", e.name, e.before, e.after, e.delta)
		}
		anyOutput = true
	}
	if len(res.added) > 0 {
		fmt.Fprintln(w, "NEW")
		for _, e := range res.added {
			fmt.Fprintf(w, "  %-50s %.1f%%\n", e.name, e.after)
		}
		anyOutput = true
	}
	if len(res.removed) > 0 {
		fmt.Fprintln(w, "GONE")
		for _, e := range res.removed {
			fmt.Fprintf(w, "  %-50s %.1f%%\n", e.name, e.before)
		}
		anyOutput = true
	}

	if !anyOutput {
		fmt.Fprintln(w, "no significant changes")
	}
}
