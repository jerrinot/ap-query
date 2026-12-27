package main

import (
	"cmp"
	"fmt"
	"io"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

type timelineOpts struct {
	eventType  string
	buckets    int
	resolution string
	method     string
	topMethod  bool
	noIdle     bool
	hide       *regexp.Regexp
	thread     string
	window     *durationWindow // nil = full recording
	topN       int
	pct        bool
	overlays   []string
}

type timelineCompareOpts struct {
	leftEvent  string
	rightEvent string
	buckets    int
	resolution string
	noIdle     bool
	thread     string
	window     *durationWindow // nil = full recording
	overlays   []string
}

func newTimelineCmd(ioStreams appIO) *cobra.Command {
	var shared sharedFlags
	var overlays []string
	var buckets int
	var resolution string
	var compare string
	var method string
	var noTopMethod bool
	var topN int
	var pctFlag bool
	var hide string
	cmd := &cobra.Command{
		Use:   "timeline <file>",
		Short: "Sample distribution over time (JFR only)",
		Example: strings.Join([]string{
			"  ap-query timeline profile.jfr --buckets 20",
			"  ap-query timeline profile.jfr --method HashMap.get --pct",
			"  ap-query timeline profile.jfr --compare cpu,wall --thread worker",
		}, "\n"),
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			compareLeft, compareRight, compareEnabled, err := parseTimelineCompare(compare)
			if err != nil {
				return err
			}
			if compareEnabled {
				if shared.event != "" {
					return fmt.Errorf("--event cannot be used with --compare")
				}
				if method != "" {
					return fmt.Errorf("--method cannot be used with --compare")
				}
				if pctFlag {
					return fmt.Errorf("--pct cannot be used with --compare")
				}
				if hide != "" {
					return fmt.Errorf("--hide cannot be used with --compare")
				}
				if topN > 0 {
					return fmt.Errorf("--top cannot be used with --compare")
				}
				if noTopMethod {
					return fmt.Errorf("--no-top-method cannot be used with --compare")
				}
			}

			req := shared.toRequest(args[0])
			req.overlays = overlays
			req.requireJFRMsg = "timeline requires a JFR file (pprof and collapsed text lack per-sample timestamps)"
			req.needTimed = true
			lp, err := loadProfile(ioStreams, req)
			if err != nil {
				return err
			}
			for i, name := range overlays {
				if name == "" {
					return fmt.Errorf("--overlay requires a user event type")
				}
				if slices.Contains(overlays[:i], name) {
					return fmt.Errorf("duplicate --overlay %q", name)
				}
				if err := checkUserType(lp.rec.parsed.userCounts, name); err != nil {
					return err
				}
			}
			win := &durationWindow{fromNanos: lp.fromNanos, toNanos: lp.toNanos}
			if compareEnabled {
				return cmdTimelineCompare(ioStreams, lp.rec.parsed, timelineCompareOpts{
					leftEvent:  compareLeft,
					rightEvent: compareRight,
					buckets:    buckets,
					resolution: resolution,
					noIdle:     shared.noIdle,
					thread:     shared.thread,
					window:     win,
					overlays:   overlays,
				})
			}
			hideRe, err := compileHideRegex(hide)
			if err != nil {
				return err
			}
			return cmdTimeline(ioStreams, lp.rec.parsed, timelineOpts{
				eventType:  lp.eventType,
				buckets:    buckets,
				resolution: resolution,
				method:     method,
				topMethod:  !noTopMethod,
				noIdle:     shared.noIdle,
				hide:       hideRe,
				thread:     shared.thread,
				window:     win,
				topN:       topN,
				pct:        pctFlag,
				overlays:   overlays,
			})
		},
	}
	shared.register(cmd)
	cmd.Flags().StringArrayVar(&overlays, "overlay", nil, "Count TYPE at emission time, including buckets with no matching samples (repeatable)")
	cmd.Flags().IntVar(&buckets, "buckets", 0, "Number of time buckets (at most one per nanosecond, default: auto ~20)")
	cmd.Flags().StringVar(&resolution, "resolution", "", "Fixed width for bucket labels (e.g. 1s, 500ms). Counts stop at the window end")
	cmd.Flags().StringVar(&compare, "compare", "", "Compare events as a ratio (cpu,wall or wall,cpu; incompatible with --event/--method/--pct/--hide/--top/--no-top-method)")
	cmd.Flags().StringVarP(&method, "method", "m", "", "Only count samples containing METHOD")
	cmd.Flags().BoolVar(&noTopMethod, "no-top-method", false, "Omit per-bucket hot method annotation")
	cmd.Flags().IntVar(&topN, "top", 0, "Show up to N buckets by sample count, then buckets with only overlay events")
	cmd.Flags().BoolVar(&pctFlag, "pct", false, "Show method percentage per bucket")
	cmd.Flags().StringVar(&hide, "hide", "", "Remove matching frames before analysis (regex)")
	return cmd
}

func parseTimelineCompare(raw string) (left, right string, enabled bool, err error) {
	if raw == "" {
		return "", "", false, nil
	}
	parts := strings.Split(raw, ",")
	if len(parts) != 2 {
		return "", "", false, fmt.Errorf("invalid --compare %q (expected cpu,wall or wall,cpu)", raw)
	}
	a := strings.ToLower(strings.TrimSpace(parts[0]))
	b := strings.ToLower(strings.TrimSpace(parts[1]))
	if (a == "cpu" && b == "wall") || (a == "wall" && b == "cpu") {
		return "cpu", "wall", true, nil
	}
	return "", "", false, fmt.Errorf("invalid --compare %q (expected cpu,wall or wall,cpu)", raw)
}

func resolveBucketRange(fromNanos, toNanos, span int64, events []timedEvent) (bucketOrigin, bucketSpan int64) {
	if fromNanos >= 0 {
		bucketOrigin = fromNanos
	}
	switch {
	case fromNanos >= 0 && toNanos >= 0:
		bucketSpan = toNanos - fromNanos
	case fromNanos >= 0 && span > fromNanos:
		bucketSpan = span - fromNanos
	case fromNanos >= 0:
		// fromNanos at or beyond recording span — effective span is zero.
	case toNanos >= 0:
		bucketSpan = toNanos
	case span > 0:
		bucketSpan = span
	case len(events) > 0:
		maxOffset := events[0].offsetNanos
		for i := range events {
			maxOffset = max(maxOffset, events[i].offsetNanos)
		}
		bucketSpan = maxOffset - bucketOrigin
	}
	return
}

func computeBucketWidth(bucketSpan int64, buckets int, resolution string) (numBuckets int, bucketWidth int64, err error) {
	numBuckets = buckets

	if resolution != "" && numBuckets > 0 {
		return 0, 0, fmt.Errorf("--buckets and --resolution are mutually exclusive")
	}

	if bucketSpan <= 0 {
		return 1, 0, nil
	}
	if resolution != "" {
		d, parseErr := time.ParseDuration(resolution)
		if parseErr != nil {
			return 0, 0, fmt.Errorf("invalid resolution %q: %w", resolution, parseErr)
		}
		bucketWidth = d.Nanoseconds()
		if bucketWidth <= 0 {
			return 0, 0, fmt.Errorf("resolution must be positive")
		}
		numBuckets = int(1 + (bucketSpan-1)/bucketWidth)
	} else if numBuckets <= 0 {
		// Auto: ~20 buckets, clamped [5, 40].
		numBuckets = min(max(int(float64(bucketSpan)/float64(time.Second)/1.5), 5), 40)
	}
	if bucketWidth == 0 {
		// Each nonempty window can hold at most one bucket per nanosecond.
		numBuckets = int(min(int64(numBuckets), bucketSpan))
		bucketWidth = bucketSpan / int64(numBuckets)
	}
	return numBuckets, bucketWidth, nil
}

type bucketRange struct {
	startNanos, endNanos int64
	width                int64
}

func timelineBucketRange(origin, span, width int64, i, count int) bucketRange {
	start := origin + int64(i)*width
	end := origin + span
	if i+1 < count {
		end = start + width
	}
	return bucketRange{start, end, width}
}

// A fixed-resolution label covers the full grid cell. The actual interval
// stops at the window end, or includes leftover nanoseconds for --buckets.
func (b bucketRange) label() string {
	end := b.endNanos
	if b.startNanos <= math.MaxInt64-b.width {
		end = max(end, b.startNanos+b.width)
	}
	return formatTimelineTimestamp(b.startNanos, b.width) + "-" + formatTimelineTimestamp(end, b.width)
}

func filterTimedEventsWithReport(errOut io.Writer, events []timedEvent, noIdle bool, thread, label string) []timedEvent {
	suffix := ""
	if label != "" {
		suffix = " (" + label + ")"
	}
	if noIdle {
		before := sumEventWeights(events)
		events = filterIdleEvents(events)
		after := sumEventWeights(events)
		if before > 0 {
			fmt.Fprintf(errOut, "Idle filter%s: %d/%d samples remain (%.1f%% idle removed)\n",
				suffix, after, before, pctOf(before-after, before))
		}
	}
	if thread != "" {
		before := sumEventWeights(events)
		events = filterEventsByThread(events, thread)
		after := sumEventWeights(events)
		if before > 0 {
			fmt.Fprintf(errOut, "Thread filter%s: %s — %d/%d samples (%.1f%%)\n",
				suffix, thread, after, before, pctOf(after, before))
		}
	}
	return events
}

func hideFramesInTimedEvents(events []timedEvent, hide *regexp.Regexp) []timedEvent {
	out := make([]timedEvent, len(events))
	for i := range events {
		e := events[i]
		var frames []string
		var lines []uint32
		for j, fr := range e.frames {
			if !matchesHide(fr, hide) {
				frames = append(frames, fr)
				var ln uint32
				if j < len(e.lines) {
					ln = e.lines[j]
				}
				lines = append(lines, ln)
			}
		}
		e.frames = frames
		e.lines = lines
		e.stackKey = buildStackKeyWithLines(frames, lines)
		out[i] = e
	}
	return out
}

const maxTimelineBuckets = 10_000

type timelineGrid struct {
	origin     int64
	span       int64
	numBuckets int
	width      int64
	overlay    overlayColumns
}

func buildTimelineGrid(origin, span int64, buckets int, resolution string, userEvents []userEvent, overlays []string, thread string, fromNanos, toNanos int64) (timelineGrid, error) {
	numBuckets, width, err := computeBucketWidth(span, buckets, resolution)
	if err != nil {
		return timelineGrid{}, err
	}
	if numBuckets > maxTimelineBuckets {
		return timelineGrid{}, fmt.Errorf("bucket count %d exceeds maximum (%d); use a larger --resolution or fewer --buckets", numBuckets, maxTimelineBuckets)
	}
	g := timelineGrid{
		origin:     origin,
		span:       span,
		numBuckets: numBuckets,
		width:      width,
	}
	g.overlay = makeOverlays(userEvents, overlays, thread, fromNanos, toNanos, numBuckets, g.bucket)
	return g, nil
}

func (g timelineGrid) bucket(offsetNanos int64) int {
	return timelineBucket(offsetNanos, g.origin, g.width, g.numBuckets)
}

func (g timelineGrid) label(i int) string {
	return timelineBucketRange(g.origin, g.span, g.width, i, g.numBuckets).label()
}

func cmdTimeline(ioStreams appIO, parsed *parsedProfile, opts timelineOpts) error {
	ioStreams = ioStreams.withDefaults()
	fromNanos, toNanos := opts.window.bounds()
	events := parsed.timedEvents[opts.eventType]
	bucketOrigin, bucketSpan := resolveBucketRange(fromNanos, toNanos, parsed.spanNanos, events)

	events = filterTimedEventsWithReport(ioStreams.err, events, opts.noIdle, opts.thread, "")
	if opts.hide != nil {
		events = hideFramesInTimedEvents(events, opts.hide)
	}

	totalWeight := sumEventWeights(events)
	preMethodEvents := events
	matchedWeight := totalWeight
	if opts.method != "" {
		matchedWeight = 0
		var methodFiltered []timedEvent
		for i := range events {
			for _, fr := range events[i].frames {
				if matchesMethod(fr, opts.method) {
					methodFiltered = append(methodFiltered, events[i])
					matchedWeight += events[i].weight
					break
				}
			}
		}
		events = methodFiltered
	}

	if opts.pct && opts.method == "" {
		return fmt.Errorf("--pct requires --method")
	}
	if opts.method != "" && matchedWeight == 0 && len(opts.overlays) == 0 {
		noMatchMessage(ioStreams.out, stackFileFromEvents(preMethodEvents), opts.method)
		return nil
	}

	grid, err := buildTimelineGrid(bucketOrigin, bucketSpan, opts.buckets, opts.resolution, parsed.userEvents, opts.overlays, opts.thread, fromNanos, toNanos)
	if err != nil {
		return err
	}

	bucketCounts := make([]int, grid.numBuckets)
	var perBucket [][]int
	if opts.topMethod {
		perBucket = make([][]int, grid.numBuckets)
	}

	for i := range events {
		idx := grid.bucket(events[i].offsetNanos)
		bucketCounts[idx] += events[i].weight
		if opts.topMethod {
			perBucket[idx] = append(perBucket[idx], i)
		}
	}

	var totalBucketCounts []int
	if opts.pct {
		totalBucketCounts = make([]int, grid.numBuckets)
		for i := range preMethodEvents {
			idx := grid.bucket(preMethodEvents[i].offsetNanos)
			totalBucketCounts[idx] += preMethodEvents[i].weight
		}
	}

	var iterBuckets []int
	if opts.topN > 0 {
		type idxCount struct {
			idx, count int
		}
		var nonEmpty []idxCount
		for i, c := range bucketCounts {
			if c > 0 || grid.overlay.hasEvents(i) {
				nonEmpty = append(nonEmpty, idxCount{i, c})
			}
		}
		slices.SortStableFunc(nonEmpty, func(a, b idxCount) int {
			return cmp.Compare(b.count, a.count)
		})
		n := min(opts.topN, len(nonEmpty))
		iterBuckets = make([]int, n)
		for i := range n {
			iterBuckets[i] = nonEmpty[i].idx
		}
		slices.Sort(iterBuckets)
	} else {
		iterBuckets = make([]int, grid.numBuckets)
		for i := range iterBuckets {
			iterBuckets[i] = i
		}
	}

	header := fmt.Sprintf("Duration: %s  Buckets: %d (%s each)  Event: %s",
		formatDuration(grid.span), grid.numBuckets, formatBucketWidth(grid.width), opts.eventType)
	if opts.topN > 0 {
		header += fmt.Sprintf("  Top: %d", opts.topN)
	}
	if opts.method != "" {
		header += fmt.Sprintf("  Matched: %d/%d", matchedWeight, totalWeight)
	} else {
		header += fmt.Sprintf("  Total: %d", matchedWeight)
	}
	fmt.Fprintln(ioStreams.out, header)
	fmt.Fprintln(ioStreams.out)

	// Peak threshold (>2x median) is computed across all buckets.
	sortedCounts := slices.Clone(bucketCounts)
	slices.Sort(sortedCounts)
	peakThreshold := sortedCounts[grid.numBuckets/2] * 2

	// Bar scale uses only the displayed buckets.
	maxCount := 0
	maxPct := 0.0
	for _, i := range iterBuckets {
		maxCount = max(maxCount, bucketCounts[i])
		if opts.pct && totalBucketCounts[i] > 0 {
			maxPct = max(maxPct, pctOf(bucketCounts[i], totalBucketCounts[i]))
		}
	}

	valueCol := "Samples"
	if opts.pct {
		valueCol = "    Pct"
	}
	if opts.topMethod {
		fmt.Fprintf(ioStreams.out, "%-17s %7s%s  %-40s  %s\n", "Time", valueCol, grid.overlay.header(), "", "Hot Method (self)")
	} else {
		fmt.Fprintf(ioStreams.out, "%-17s %7s%s\n", "Time", valueCol, grid.overlay.header())
	}

	const barWidth = 40
	for _, i := range iterBuckets {
		timeLabel := grid.label(i)
		count := bucketCounts[i]

		var valueStr string
		var barFraction float64
		if opts.pct {
			pctVal := pctOf(count, totalBucketCounts[i])
			valueStr = fmt.Sprintf("%5.1f%%", pctVal)
			if maxPct > 0 {
				barFraction = pctVal / maxPct
			}
		} else {
			valueStr = fmt.Sprintf("%7d", count)
			if maxCount > 0 {
				barFraction = float64(count) / float64(maxCount)
			}
		}

		barLen := min(int(barFraction*barWidth), barWidth)
		bar := strings.Repeat("\u2588", barLen)

		peak := ""
		if count > peakThreshold && peakThreshold > 0 {
			peak = "  <- peak"
		}

		topMethodStr := ""
		if opts.topMethod && count > 0 {
			topName := ""
			topCount := 0
			bucketSelfCounts := make(map[string]int)
			for _, eventIdx := range perBucket[i] {
				ev := events[eventIdx]
				if len(ev.frames) == 0 {
					continue
				}
				leaf := displayName(ev.frames[len(ev.frames)-1], false)
				newCount := bucketSelfCounts[leaf] + ev.weight
				bucketSelfCounts[leaf] = newCount
				if newCount > topCount {
					topCount = newCount
					topName = leaf
				}
			}
			if topName != "" && topCount > 0 {
				topMethodStr = fmt.Sprintf("  %s (%.0f%%)", topName, pctOf(topCount, count))
			}
		}

		if opts.topMethod {
			fmt.Fprintf(ioStreams.out, "%-17s %s%s  %-40s%s%s\n", timeLabel, valueStr, grid.overlay.row(i), bar, topMethodStr, peak)
		} else {
			fmt.Fprintf(ioStreams.out, "%-17s %s%s  %s%s\n", timeLabel, valueStr, grid.overlay.row(i), bar, peak)
		}
	}
	return nil
}

func cmdTimelineCompare(ioStreams appIO, parsed *parsedProfile, opts timelineCompareOpts) error {
	ioStreams = ioStreams.withDefaults()
	if parsed == nil {
		return fmt.Errorf("timeline compare requires parsed profile data")
	}
	if parsed.eventCounts[opts.leftEvent] == 0 || parsed.eventCounts[opts.rightEvent] == 0 {
		available := sortedEventNames(parsed.eventCounts)
		if len(available) == 0 {
			return fmt.Errorf("timeline compare requires cpu and wall events (no events in file)")
		}
		return fmt.Errorf("timeline compare requires cpu and wall events (available: %s)", strings.Join(available, ", "))
	}

	fromNanos, toNanos := opts.window.bounds()
	leftEvents := parsed.timedEvents[opts.leftEvent]
	rightEvents := parsed.timedEvents[opts.rightEvent]
	rangeEvents := make([]timedEvent, 0, len(leftEvents)+len(rightEvents))
	rangeEvents = append(rangeEvents, leftEvents...)
	rangeEvents = append(rangeEvents, rightEvents...)
	bucketOrigin, bucketSpan := resolveBucketRange(fromNanos, toNanos, parsed.spanNanos, rangeEvents)

	leftEvents = filterTimedEventsWithReport(ioStreams.err, leftEvents, opts.noIdle, opts.thread, opts.leftEvent)
	rightEvents = filterTimedEventsWithReport(ioStreams.err, rightEvents, opts.noIdle, opts.thread, opts.rightEvent)

	grid, err := buildTimelineGrid(bucketOrigin, bucketSpan, opts.buckets, opts.resolution, parsed.userEvents, opts.overlays, opts.thread, fromNanos, toNanos)
	if err != nil {
		return err
	}

	leftCounts := make([]int, grid.numBuckets)
	rightCounts := make([]int, grid.numBuckets)

	leftTotal := 0
	for i := range leftEvents {
		idx := grid.bucket(leftEvents[i].offsetNanos)
		leftCounts[idx] += leftEvents[i].weight
		leftTotal += leftEvents[i].weight
	}

	rightTotal := 0
	for i := range rightEvents {
		idx := grid.bucket(rightEvents[i].offsetNanos)
		rightCounts[idx] += rightEvents[i].weight
		rightTotal += rightEvents[i].weight
	}

	fmt.Fprintf(ioStreams.out, "Duration: %s  Buckets: %d (%s each)  Compare: cpu/wall  Total: cpu=%d wall=%d\n\n",
		formatDuration(grid.span), grid.numBuckets, formatBucketWidth(grid.width), leftTotal, rightTotal)
	fmt.Fprintf(ioStreams.out, "%-17s %8s %8s %9s%s\n", "Time", "CPU", "WALL", "CPU/WALL", grid.overlay.header())

	for i := range grid.numBuckets {
		timeLabel := grid.label(i)
		cpuCount := leftCounts[i]
		wallCount := rightCounts[i]
		ratio := "n/a"
		if wallCount == 0 {
			if cpuCount > 0 {
				ratio = "inf"
			}
		} else {
			ratio = fmt.Sprintf("%.2f", float64(cpuCount)/float64(wallCount))
		}
		fmt.Fprintf(ioStreams.out, "%-17s %8d %8d %9s%s\n", timeLabel, cpuCount, wallCount, ratio, grid.overlay.row(i))
	}
	return nil
}

func timelinePrecision(bucketWidth int64) int {
	switch {
	case bucketWidth <= 0:
		return 1
	case bucketWidth >= int64(100*time.Millisecond):
		return 1
	case bucketWidth >= int64(10*time.Millisecond):
		return 2
	case bucketWidth >= int64(time.Millisecond):
		return 3
	case bucketWidth >= int64(100*time.Microsecond):
		return 4
	case bucketWidth >= int64(10*time.Microsecond):
		return 5
	case bucketWidth >= int64(time.Microsecond):
		return 6
	case bucketWidth >= 100:
		return 7
	case bucketWidth >= 10:
		return 8
	default:
		return 9
	}
}

func formatTimelineTimestamp(nanos int64, bucketWidth int64) string {
	if nanos < 0 {
		nanos = 0
	}
	precision := timelinePrecision(bucketWidth)
	totalSec := float64(nanos) / float64(time.Second)
	if totalSec < 60 {
		return fmt.Sprintf("%.*fs", precision, totalSec)
	}
	minutes := int(totalSec) / 60
	sec := totalSec - float64(minutes*60)
	return fmt.Sprintf("%dm%0*.*fs", minutes, precision+3, precision, sec)
}

func formatBucketWidth(nanos int64) string {
	if nanos < 0 {
		nanos = 0
	}
	if nanos >= int64(time.Second) {
		return formatDuration(nanos)
	}
	switch {
	case nanos == 0:
		return "0.0s"
	case nanos%int64(time.Millisecond) == 0:
		return fmt.Sprintf("%dms", nanos/int64(time.Millisecond))
	case nanos%int64(time.Microsecond) == 0:
		return fmt.Sprintf("%dus", nanos/int64(time.Microsecond))
	default:
		return fmt.Sprintf("%.1fms", float64(nanos)/float64(time.Millisecond))
	}
}

func formatDuration(nanos int64) string {
	if nanos < 0 {
		nanos = 0
	}
	totalSec := time.Duration(nanos).Seconds()
	if totalSec < 60 {
		return fmt.Sprintf("%.1fs", totalSec)
	}
	minutes := int(totalSec) / 60
	sec := totalSec - float64(minutes*60)
	return fmt.Sprintf("%dm%.1fs", minutes, sec)
}

// Use the same boundaries as the displayed labels. In particular a partial
// last bucket must not move preceding samples or user events to the right.
func timelineBucket(offset, origin, width int64, n int) int {
	if width <= 0 || offset <= origin {
		return 0
	}
	return int(min((offset-origin)/width, int64(n-1)))
}

type overlayColumns []struct {
	label  string
	counts []int
}

func makeOverlays(events []userEvent, names []string, thread string, from, to int64, n int, bucket func(int64) int) overlayColumns {
	if len(names) == 0 {
		return nil
	}
	cols := make(overlayColumns, len(names))
	byName := make(map[string][]int, len(names))
	for i, name := range names {
		cols[i].label = displayUserText(name)
		cols[i].counts = make([]int, n)
		byName[name] = cols[i].counts
	}
	for _, e := range events {
		if counts := byName[e.name]; counts != nil && e.inScope(from, to, thread, nil) {
			counts[bucket(e.offsetNanos)]++
		}
	}
	return cols
}

func (cols overlayColumns) hasEvents(i int) bool {
	for _, c := range cols {
		if c.counts[i] > 0 {
			return true
		}
	}
	return false
}

func (cols overlayColumns) header() string {
	var s strings.Builder
	for _, c := range cols {
		fmt.Fprintf(&s, "  %s", c.label)
	}
	return s.String()
}

func (cols overlayColumns) row(i int) string {
	var s strings.Builder
	for _, c := range cols {
		fmt.Fprintf(&s, "  %*d", len(c.label), c.counts[i])
	}
	return s.String()
}
