package main

import (
	"fmt"
	"math"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

func newTimelineCmd() *cobra.Command {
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

			opts := shared.toOpts(args[0], "timeline")
			opts.overlays = overlays
			pctx, err := preprocessProfile(opts)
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
				if err := checkUserType(pctx.parsed.userCounts, name); err != nil {
					return err
				}
			}
			if compareEnabled {
				return cmdTimelineCompare(pctx.parsed, compareLeft, compareRight, buckets, resolution,
					shared.noIdle, shared.thread, pctx.fromNanos, pctx.toNanos, overlays...)
			}
			var hideRe *regexp.Regexp
			if hide != "" {
				re, err := regexp.Compile(hide)
				if err != nil {
					return fmt.Errorf("invalid --hide regex: %v", err)
				}
				hideRe = re
			}
			return cmdTimeline(pctx.parsed, pctx.eventType, buckets, resolution, method,
				!noTopMethod, shared.noIdle, hideRe, shared.thread,
				pctx.fromNanos, pctx.toNanos, topN, pctFlag, overlays...)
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
	if a == "cpu" && b == "wall" {
		return "cpu", "wall", true, nil
	}
	if a == "wall" && b == "cpu" {
		return "cpu", "wall", true, nil
	}
	return "", "", false, fmt.Errorf("invalid --compare %q (expected cpu,wall or wall,cpu)", raw)
}

func resolveBucketRange(fromNanos, toNanos, span int64, events []timedEvent) (bucketOrigin, bucketSpan int64) {
	if fromNanos >= 0 {
		bucketOrigin = fromNanos
	}
	if fromNanos >= 0 && toNanos >= 0 {
		bucketSpan = toNanos - fromNanos
	} else if fromNanos >= 0 && span > 0 && span > fromNanos {
		bucketSpan = span - fromNanos
	} else if fromNanos >= 0 {
		// fromNanos at or beyond recording span — effective span is zero.
	} else if toNanos >= 0 {
		bucketSpan = toNanos
	} else if span > 0 {
		bucketSpan = span
	} else if len(events) > 0 {
		// Zero span from chunk headers: derive from event range.
		maxOffset := events[0].offsetNanos
		for i := range events {
			if events[i].offsetNanos > maxOffset {
				maxOffset = events[i].offsetNanos
			}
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
	} else if resolution != "" {
		d, parseErr := time.ParseDuration(resolution)
		if parseErr != nil {
			return 0, 0, fmt.Errorf("invalid resolution %q: %v", resolution, parseErr)
		}
		bucketWidth = d.Nanoseconds()
		if bucketWidth <= 0 {
			return 0, 0, fmt.Errorf("resolution must be positive")
		}
		numBuckets = int(1 + (bucketSpan-1)/bucketWidth)
	} else if numBuckets <= 0 {
		// Auto: ~20 buckets, clamped [5, 40].
		numBuckets = int(float64(bucketSpan) / float64(time.Second) / 1.5)
		if numBuckets < 5 {
			numBuckets = 5
		}
		if numBuckets > 40 {
			numBuckets = 40
		}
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

func cmdTimeline(parsed *parsedProfile, eventType string,
	buckets int, resolution string, method string, topMethod bool,
	noIdle bool, hide *regexp.Regexp, thread string, fromNanos, toNanos int64,
	topN int, pct bool, overlays ...string) error {

	events := parsed.timedEvents[eventType]
	bucketOrigin, bucketSpan := resolveBucketRange(fromNanos, toNanos, parsed.spanNanos, events)

	// Idle filtering for timeline.
	if noIdle {
		var totalBefore int
		for i := range events {
			totalBefore += events[i].weight
		}
		var filtered []timedEvent
		for i := range events {
			if len(events[i].frames) == 0 || !isIdleLeaf(events[i].frames[len(events[i].frames)-1]) {
				filtered = append(filtered, events[i])
			}
		}
		events = filtered
		var filteredWeight int
		for i := range events {
			filteredWeight += events[i].weight
		}
		if totalBefore > 0 {
			fmt.Fprintf(os.Stderr, "Idle filter: %d/%d samples remain (%.1f%% idle removed)\n",
				filteredWeight, totalBefore, pctOf(totalBefore-filteredWeight, totalBefore))
		}
	}

	// Hide matching frames so they don't appear as the hot method.
	if hide != nil {
		for i := range events {
			var frames []string
			for _, fr := range events[i].frames {
				if !matchesHide(fr, hide) {
					frames = append(frames, fr)
				}
			}
			events[i].frames = frames
		}
	}

	// Thread filtering for timeline (applied here, not in main).
	if thread != "" {
		var totalBefore int
		for i := range events {
			totalBefore += events[i].weight
		}
		var filtered []timedEvent
		for i := range events {
			if strings.Contains(events[i].thread, thread) {
				filtered = append(filtered, events[i])
			}
		}
		events = filtered
		var filteredWeight int
		for i := range events {
			filteredWeight += events[i].weight
		}
		if totalBefore > 0 {
			fmt.Fprintf(os.Stderr, "Thread filter: %s — %d/%d samples (%.1f%%)\n",
				thread, filteredWeight, totalBefore, pctOf(filteredWeight, totalBefore))
		}
	}

	// Count total weight before method filtering.
	var totalWeight int
	for i := range events {
		totalWeight += events[i].weight
	}

	// Method filtering.
	preMethodEvents := events
	var matchedWeight int
	if method != "" {
		var methodFiltered []timedEvent
		for i := range events {
			for _, fr := range events[i].frames {
				if matchesMethod(fr, method) {
					methodFiltered = append(methodFiltered, events[i])
					matchedWeight += events[i].weight
					break
				}
			}
		}
		events = methodFiltered
	} else {
		matchedWeight = totalWeight
	}

	if pct && method == "" {
		return fmt.Errorf("--pct requires --method")
	}

	if method != "" && matchedWeight == 0 && len(overlays) == 0 {
		noMatchMessage(os.Stdout, stackFileFromEvents(preMethodEvents), method)
		return nil
	}

	numBuckets, bucketWidth, err := computeBucketWidth(bucketSpan, buckets, resolution)
	if err != nil {
		return err
	}
	const maxBuckets = 10_000
	if numBuckets > maxBuckets {
		return fmt.Errorf("bucket count %d exceeds maximum (%d); use a larger --resolution or fewer --buckets", numBuckets, maxBuckets)
	}

	// Assign events to buckets.
	bucketCounts := make([]int, numBuckets)
	type bucketData struct {
		eventIdxs []int
	}
	var perBucket []bucketData
	if topMethod {
		perBucket = make([]bucketData, numBuckets)
	}

	assignBucket := func(offsetNanos int64) int {
		return timelineBucket(offsetNanos, bucketOrigin, bucketWidth, numBuckets)
	}
	overlay := makeOverlays(parsed.userEvents, overlays, thread, fromNanos, toNanos, numBuckets, assignBucket)

	for i := range events {
		e := &events[i]
		idx := assignBucket(e.offsetNanos)
		bucketCounts[idx] += e.weight
		if topMethod {
			perBucket[idx].eventIdxs = append(perBucket[idx].eventIdxs, i)
		}
	}

	// Total (pre-method-filter) counts per bucket for --pct mode.
	var totalBucketCounts []int
	if pct {
		totalBucketCounts = make([]int, numBuckets)
		for i := range preMethodEvents {
			idx := assignBucket(preMethodEvents[i].offsetNanos)
			totalBucketCounts[idx] += preMethodEvents[i].weight
		}
	}

	// --top N: select highest-sample buckets.
	var displayBuckets []int
	if topN > 0 {
		type idxCount struct {
			idx, count int
		}
		var nonEmpty []idxCount
		for i, c := range bucketCounts {
			if c > 0 || overlay.hasEvents(i) {
				nonEmpty = append(nonEmpty, idxCount{i, c})
			}
		}
		sort.SliceStable(nonEmpty, func(a, b int) bool {
			return nonEmpty[a].count > nonEmpty[b].count
		})
		n := topN
		if n > len(nonEmpty) {
			n = len(nonEmpty)
		}
		displayBuckets = make([]int, n)
		for i := 0; i < n; i++ {
			displayBuckets[i] = nonEmpty[i].idx
		}
		sort.Ints(displayBuckets) // restore time order
	}

	// Print header.
	durationStr := formatDuration(bucketSpan)
	widthStr := formatBucketWidth(bucketWidth)
	header := fmt.Sprintf("Duration: %s  Buckets: %d (%s each)  Event: %s", durationStr, numBuckets, widthStr, eventType)
	if topN > 0 {
		header += fmt.Sprintf("  Top: %d", topN)
	}
	if method != "" {
		header += fmt.Sprintf("  Matched: %d/%d", matchedWeight, totalWeight)
	} else {
		header += fmt.Sprintf("  Total: %d", matchedWeight)
	}
	fmt.Println(header)
	fmt.Println()

	// Compute peak threshold (>2x median) from ALL buckets.
	sortedCounts := make([]int, numBuckets)
	copy(sortedCounts, bucketCounts)
	sort.Ints(sortedCounts)
	median := sortedCounts[numBuckets/2]
	peakThreshold := median * 2

	// Find max for bar scaling from displayed buckets only.
	maxCount := 0
	maxPct := 0.0
	if displayBuckets != nil {
		for _, i := range displayBuckets {
			if bucketCounts[i] > maxCount {
				maxCount = bucketCounts[i]
			}
			if pct && totalBucketCounts[i] > 0 {
				p := 100.0 * float64(bucketCounts[i]) / float64(totalBucketCounts[i])
				if p > maxPct {
					maxPct = p
				}
			}
		}
	} else {
		for i := 0; i < numBuckets; i++ {
			if bucketCounts[i] > maxCount {
				maxCount = bucketCounts[i]
			}
			if pct && totalBucketCounts[i] > 0 {
				p := 100.0 * float64(bucketCounts[i]) / float64(totalBucketCounts[i])
				if p > maxPct {
					maxPct = p
				}
			}
		}
	}

	// Print column header.
	valueCol := "Samples"
	if pct {
		valueCol = "    Pct"
	}
	if topMethod {
		fmt.Printf("%-17s %7s%s  %-40s  %s\n", "Time", valueCol, overlay.header(), "", "Hot Method (self)")
	} else {
		fmt.Printf("%-17s %7s%s\n", "Time", valueCol, overlay.header())
	}

	const barWidth = 40

	// Build iteration list.
	var iterBuckets []int
	if displayBuckets != nil {
		iterBuckets = displayBuckets
	} else {
		iterBuckets = make([]int, numBuckets)
		for i := range iterBuckets {
			iterBuckets[i] = i
		}
	}

	for _, i := range iterBuckets {
		timeLabel := timelineBucketRange(bucketOrigin, bucketSpan, bucketWidth, i, numBuckets).label()

		count := bucketCounts[i]

		// Value column (count or percentage).
		var valueStr string
		var barFraction float64
		if pct {
			var pctVal float64
			if totalBucketCounts[i] > 0 {
				pctVal = 100.0 * float64(count) / float64(totalBucketCounts[i])
			}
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

		// Bar.
		barLen := int(barFraction * barWidth)
		if barLen > barWidth {
			barLen = barWidth
		}
		bar := strings.Repeat("\u2588", barLen)

		// Peak annotation.
		peak := ""
		if count > peakThreshold && peakThreshold > 0 {
			peak = "  <- peak"
		}

		// Top method annotation.
		topMethodStr := ""
		if topMethod && count > 0 {
			topName := ""
			topCount := 0
			bucketSelfCounts := make(map[string]int)
			for _, eventIdx := range perBucket[i].eventIdxs {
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
				methodPct := pctOf(topCount, count)
				topMethodStr = fmt.Sprintf("  %s (%.0f%%)", topName, methodPct)
			}
		}

		if topMethod {
			fmt.Printf("%-17s %s%s  %-40s%s%s\n", timeLabel, valueStr, overlay.row(i), bar, topMethodStr, peak)
		} else {
			fmt.Printf("%-17s %s%s  %s%s\n", timeLabel, valueStr, overlay.row(i), bar, peak)
		}
	}
	return nil
}

func cmdTimelineCompare(parsed *parsedProfile, leftEvent, rightEvent string,
	buckets int, resolution string, noIdle bool, thread string, fromNanos, toNanos int64, overlays ...string) error {

	if parsed == nil {
		return fmt.Errorf("timeline compare requires parsed profile data")
	}
	if parsed.eventCounts[leftEvent] == 0 || parsed.eventCounts[rightEvent] == 0 {
		var available []string
		for name, n := range parsed.eventCounts {
			if n > 0 {
				available = append(available, name)
			}
		}
		sort.Strings(available)
		if len(available) == 0 {
			return fmt.Errorf("timeline compare requires cpu and wall events (no events in file)")
		}
		return fmt.Errorf("timeline compare requires cpu and wall events (available: %s)", strings.Join(available, ", "))
	}

	leftEvents := parsed.timedEvents[leftEvent]
	rightEvents := parsed.timedEvents[rightEvent]
	rangeEvents := make([]timedEvent, 0, len(leftEvents)+len(rightEvents))
	rangeEvents = append(rangeEvents, leftEvents...)
	rangeEvents = append(rangeEvents, rightEvents...)
	bucketOrigin, bucketSpan := resolveBucketRange(fromNanos, toNanos, parsed.spanNanos, rangeEvents)

	if noIdle {
		var totalBefore int
		for i := range leftEvents {
			totalBefore += leftEvents[i].weight
		}
		leftEvents = filterIdleEvents(leftEvents)
		var filteredWeight int
		for i := range leftEvents {
			filteredWeight += leftEvents[i].weight
		}
		if totalBefore > 0 {
			fmt.Fprintf(os.Stderr, "Idle filter (cpu): %d/%d samples remain (%.1f%% idle removed)\n",
				filteredWeight, totalBefore, pctOf(totalBefore-filteredWeight, totalBefore))
		}

		totalBefore = 0
		for i := range rightEvents {
			totalBefore += rightEvents[i].weight
		}
		rightEvents = filterIdleEvents(rightEvents)
		filteredWeight = 0
		for i := range rightEvents {
			filteredWeight += rightEvents[i].weight
		}
		if totalBefore > 0 {
			fmt.Fprintf(os.Stderr, "Idle filter (wall): %d/%d samples remain (%.1f%% idle removed)\n",
				filteredWeight, totalBefore, pctOf(totalBefore-filteredWeight, totalBefore))
		}
	}

	if thread != "" {
		var totalBefore int
		for i := range leftEvents {
			totalBefore += leftEvents[i].weight
		}
		var leftFiltered []timedEvent
		for i := range leftEvents {
			if strings.Contains(leftEvents[i].thread, thread) {
				leftFiltered = append(leftFiltered, leftEvents[i])
			}
		}
		leftEvents = leftFiltered
		var filteredWeight int
		for i := range leftEvents {
			filteredWeight += leftEvents[i].weight
		}
		if totalBefore > 0 {
			fmt.Fprintf(os.Stderr, "Thread filter (cpu): %s — %d/%d samples (%.1f%%)\n",
				thread, filteredWeight, totalBefore, pctOf(filteredWeight, totalBefore))
		}

		totalBefore = 0
		for i := range rightEvents {
			totalBefore += rightEvents[i].weight
		}
		var rightFiltered []timedEvent
		for i := range rightEvents {
			if strings.Contains(rightEvents[i].thread, thread) {
				rightFiltered = append(rightFiltered, rightEvents[i])
			}
		}
		rightEvents = rightFiltered
		filteredWeight = 0
		for i := range rightEvents {
			filteredWeight += rightEvents[i].weight
		}
		if totalBefore > 0 {
			fmt.Fprintf(os.Stderr, "Thread filter (wall): %s — %d/%d samples (%.1f%%)\n",
				thread, filteredWeight, totalBefore, pctOf(filteredWeight, totalBefore))
		}
	}

	numBuckets, bucketWidth, err := computeBucketWidth(bucketSpan, buckets, resolution)
	if err != nil {
		return err
	}
	const maxBuckets = 10_000
	if numBuckets > maxBuckets {
		return fmt.Errorf("bucket count %d exceeds maximum (%d); use a larger --resolution or fewer --buckets", numBuckets, maxBuckets)
	}

	leftCounts := make([]int, numBuckets)
	rightCounts := make([]int, numBuckets)
	assignBucket := func(offsetNanos int64) int {
		return timelineBucket(offsetNanos, bucketOrigin, bucketWidth, numBuckets)
	}
	overlay := makeOverlays(parsed.userEvents, overlays, thread, fromNanos, toNanos, numBuckets, assignBucket)

	leftTotal := 0
	for i := range leftEvents {
		idx := assignBucket(leftEvents[i].offsetNanos)
		leftCounts[idx] += leftEvents[i].weight
		leftTotal += leftEvents[i].weight
	}

	rightTotal := 0
	for i := range rightEvents {
		idx := assignBucket(rightEvents[i].offsetNanos)
		rightCounts[idx] += rightEvents[i].weight
		rightTotal += rightEvents[i].weight
	}

	durationStr := formatDuration(bucketSpan)
	widthStr := formatBucketWidth(bucketWidth)
	fmt.Printf("Duration: %s  Buckets: %d (%s each)  Compare: cpu/wall  Total: cpu=%d wall=%d\n\n",
		durationStr, numBuckets, widthStr, leftTotal, rightTotal)
	fmt.Printf("%-17s %8s %8s %9s%s\n", "Time", "CPU", "WALL", "CPU/WALL", overlay.header())

	for i := 0; i < numBuckets; i++ {
		timeLabel := timelineBucketRange(bucketOrigin, bucketSpan, bucketWidth, i, numBuckets).label()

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

		fmt.Printf("%-17s %8d %8d %9s%s\n", timeLabel, cpuCount, wallCount, ratio, overlay.row(i))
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
		// Non-round sub-ms values: show fractional ms (truncated).
		ms := float64(nanos) / float64(time.Millisecond)
		return fmt.Sprintf("%.1fms", ms)
	}
}

func formatDuration(nanos int64) string {
	if nanos < 0 {
		nanos = 0
	}
	d := time.Duration(nanos) * time.Nanosecond
	totalSec := d.Seconds()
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
