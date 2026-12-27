package main

import (
	"cmp"
	"fmt"
	"io"
	"math"
	"slices"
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

type diffOpts struct {
	event    string
	thread   string
	minDelta float64
	top      int
	fqn      bool
}

func newDiffCmd(ioStreams appIO) *cobra.Command {
	var opts diffOpts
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
				return runSingleFileWindowDiff(ioStreams, path, beforeWindow, afterWindow, opts)
			}
			if windowMode {
				return fmt.Errorf("--from/--to/--vs-from/--vs-to can only be used with single-file diff mode")
			}
			return runTwoFileDiff(ioStreams, args[0], args[1], opts)
		},
	}
	cmd.Flags().StringVarP(&opts.event, "event", "e", "", "Event type: cpu, wall, alloc, lock, or hardware counter name (default: cpu)")
	cmd.Flags().StringVarP(&opts.thread, "thread", "t", "", "Filter to threads matching substring")
	cmd.Flags().Float64Var(&opts.minDelta, "min-delta", 0.5, "Hide entries below this % change")
	countVar(cmd, &opts.top, "top", 0, "Limit output rows (default: unlimited)")
	cmd.Flags().BoolVar(&opts.fqn, "fqn", false, "Show fully-qualified names")
	cmd.Flags().Var(&singleAssignStringValue{name: "--from", value: &fromStr}, "from", "Start of first time window (single-file JFR diff only)")
	cmd.Flags().Var(&singleAssignStringValue{name: "--to", value: &toStr}, "to", "End of first time window (single-file JFR diff only)")
	cmd.Flags().Var(&singleAssignStringValue{name: "--vs-from", value: &vsFromStr}, "vs-from", "Start of second time window (single-file JFR diff only)")
	cmd.Flags().Var(&singleAssignStringValue{name: "--vs-to", value: &vsToStr}, "vs-to", "End of second time window (single-file JFR diff only)")
	return cmd
}

// diffSide is one of the two sample sources of a diff.
type diffSide struct {
	name    string
	counts  map[string]int // samples per event type, nil for collapsed text
	samples *sampleSet
}

func runTwoFileDiff(ioStreams appIO, beforePath, afterPath string, opts diffOpts) error {
	ioStreams = ioStreams.withDefaults()
	lo := loadOpts{events: eventsToParse(opts.event), errOut: ioStreams.err}
	beforeRec, err := loadRecording(beforePath, ioStreams.in, lo)
	if err != nil {
		return err
	}
	afterRec, err := loadRecording(afterPath, ioStreams.in, lo)
	if err != nil {
		return err
	}
	if err := checkExplicitEvent(opts.event, beforeRec, afterRec); err != nil {
		return err
	}

	event, reason := resolveEventTypeForDiff(cmp.Or(opts.event, defaultEvent), opts.event != "", beforeRec.rawEventCounts(), afterRec.rawEventCounts())
	side := func(rec *recording) diffSide {
		return diffSide{name: rec.name, counts: rec.rawEventCounts(), samples: rec.sampleSet(event)}
	}
	showDiff(ioStreams, event, reason, side(beforeRec), side(afterRec), opts)
	return nil
}

// showDiff applies the thread filter to both sides and prints the comparison.
// An empty side is called out, because it turns every method into NEW or GONE.
func showDiff(ioStreams appIO, event string, reason eventSelectionReason, before, after diffSide, opts diffOpts) {
	printEventSelectionForDiff(ioStreams.err, event, reason, before.counts, after.counts)

	var empty []string
	for _, side := range []*diffSide{&before, &after} {
		total := side.samples.totalSamples()
		side.samples = side.samples.filterThread(opts.thread)
		switch {
		case total == 0:
			empty = append(empty, fmt.Sprintf("%s has no %s samples", side.name, event))
		case side.samples.empty():
			empty = append(empty, fmt.Sprintf("all %d samples of %s removed by --thread %s", total, side.name, quoteArg(opts.thread)))
		}
	}
	switch len(empty) {
	case 2:
		fmt.Fprintf(ioStreams.out, "no samples: %s\n", strings.Join(empty, "; "))
		return
	case 1:
		category := "NEW"
		if after.samples.empty() {
			category = "GONE"
		}
		fmt.Fprintf(ioStreams.err, "warning: %s, so everything is listed as %s\n", empty[0], category)
	}
	cmdDiff(ioStreams.out, before.samples.stacks(), after.samples.stacks(), opts.minDelta, opts.top, opts.fqn)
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

func runSingleFileWindowDiff(ioStreams appIO, path string, beforeWindow, afterWindow durationWindow, opts diffOpts) error {
	ioStreams = ioStreams.withDefaults()

	// Parse the JFR once over the bounding interval of both windows.
	minFrom := int64(-1)
	if beforeWindow.fromNanos >= 0 && afterWindow.fromNanos >= 0 {
		minFrom = min(beforeWindow.fromNanos, afterWindow.fromNanos)
	}
	maxTo := int64(-1)
	if beforeWindow.toNanos >= 0 && afterWindow.toNanos >= 0 {
		maxTo = max(beforeWindow.toNanos, afterWindow.toNanos)
	}

	rec, err := loadRecording(path, ioStreams.in, loadOpts{
		requireJFR:   "single-file window diff requires a JFR file",
		events:       eventsToParse(opts.event),
		collectTimed: true,
		window:       &durationWindow{fromNanos: minFrom, toNanos: maxTo},
		errOut:       ioStreams.err,
	})
	if err != nil {
		return err
	}
	if err := checkExplicitEvent(opts.event, rec); err != nil {
		return err
	}

	event, reason := resolveEventTypeForDiff(cmp.Or(opts.event, defaultEvent), opts.event != "", rec.rawEventCounts(), rec.rawEventCounts())
	side := func(name string, w durationWindow) diffSide {
		timed := filterTimedWindow(rec.parsed.timedEvents, w)
		return diffSide{name: name, counts: eventCountsFromTimedEvents(timed), samples: newTimedSamples(timed[event])}
	}
	showDiff(ioStreams, event, reason, side("the --from/--to window", beforeWindow), side("the --vs-from/--vs-to window", afterWindow), opts)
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
			if delta == 0 || math.Abs(delta) < minDelta {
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

	slices.SortFunc(res.regressions, func(a, b diffEntry) int {
		return cmp.Or(cmp.Compare(b.delta, a.delta), cmp.Compare(a.name, b.name))
	})
	slices.SortFunc(res.improvements, func(a, b diffEntry) int {
		return cmp.Or(cmp.Compare(a.delta, b.delta), cmp.Compare(a.name, b.name))
	})
	slices.SortFunc(res.added, func(a, b diffEntry) int {
		return cmp.Or(cmp.Compare(b.after, a.after), cmp.Compare(a.name, b.name))
	})
	slices.SortFunc(res.removed, func(a, b diffEntry) int {
		return cmp.Or(cmp.Compare(b.before, a.before), cmp.Compare(a.name, b.name))
	})
	slices.SortFunc(res.all, func(a, b diffEntry) int {
		return cmp.Or(cmp.Compare(math.Abs(b.delta), math.Abs(a.delta)), cmp.Compare(a.name, b.name))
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
