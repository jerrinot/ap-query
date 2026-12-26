package main

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

func newSpansCmd() *cobra.Command {
	var shared sharedFlags
	var top int
	var list bool
	cmd := &cobra.Command{
		Use:   "spans <file>",
		Short: "Span tags with sample counts, or the longest spans (--list)",
		Long: `Summarizes async-profiler spans (profiler.Span events, async-profiler 4.5+).

Default: one row per tag with the number of spans, their total and longest duration, the threads
they ran on, and how many samples of the selected event fell inside them. This answers "who owns
the work in this recording".

--list: the longest spans, one row each, with UTC start time and offset. Use it to find the
slowest commit or request, then drill down with --span TAG on hot/tree/callers/timeline.

--span/--span-min restrict which spans are shown. --from/--to restrict the samples counted.
--during, --during-min and --where filter summary samples and cannot be used with --list.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if detectFormat(args[0]) != formatJFR {
				return fmt.Errorf("spans requires a JFR file (spans are async-profiler JFR events)")
			}
			if list && (shared.during != "" || shared.duringMin != "" || len(shared.where) > 0) {
				return fmt.Errorf("--list cannot use --during, --during-min or --where because it lists spans without counting samples")
			}
			opts := shared.toOpts(args[0], "spans")
			// The command shows spans and counts samples inside them itself; the sample filter
			// must not be applied up front, it would hide the samples of the other tags.
			filter, err := parseSpanFilter(opts.spanTag, opts.spanMin)
			if err != nil {
				return err
			}
			opts.spanTag = ""
			opts.spanMin = ""
			opts.collectSpans = true
			pctx, err := preprocessProfile(opts)
			if err != nil {
				return err
			}
			if !pctx.parsed.spanEventSeen {
				fmt.Fprintln(os.Stderr, "warning: recording has no profiler.Span events (needs async-profiler 4.5+ and an instrumented application)")
			}
			if list {
				cmdSpansList(pctx, filter, top)
			} else {
				events := pctx.parsed.timedEvents[pctx.eventType]
				if shared.thread != "" {
					events = filterEventsByThread(events, shared.thread)
				}
				if shared.noIdle {
					events = filterIdleEvents(events)
				}
				cmdSpansSummary(pctx, events, filter, top)
			}
			return nil
		},
	}
	shared.register(cmd)
	cmd.Flags().IntVar(&top, "top", 20, "Limit output rows (0 = unlimited)")
	cmd.Flags().BoolVar(&list, "list", false, "List the longest spans instead of the per-tag summary")
	return cmd
}

type spanTagStats struct {
	tag      string
	count    int
	total    int64
	longest  int64
	samples  int
	threads  map[uint64]struct{} // by tid: names can be empty or shared by restarted threads
	poolHint map[string]int      // samples by normalized thread name, for the pools column
}

// filterEventsByThread keeps the events of threads whose name contains the substring, the same
// match as stackFile.filterByThread.
func filterEventsByThread(events []timedEvent, thread string) []timedEvent {
	var out []timedEvent
	for i := range events {
		if strings.Contains(events[i].thread, thread) {
			out = append(out, events[i])
		}
	}
	return out
}

// samplesInSpans counts, per tag, the samples of the selected event that fall inside a span with
// that tag on the same thread. A sweep per thread over span boundaries and samples; a sample
// inside two spans of the same tag counts once for it.
func samplesInSpans(spans []spanEvent, events []timedEvent, stats map[string]*spanTagStats) {
	type boundary struct {
		nanos int64
		tag   string
		delta int
	}
	byTid := make(map[uint64][]boundary)
	for i := range spans {
		s := &spans[i]
		if _, ok := stats[s.tag]; !ok {
			continue
		}
		// A zero-length [start, end) interval covers no samples. Adding separate
		// end/start boundaries at the same timestamp would leave the tag open.
		if s.durationNanos <= 0 {
			continue
		}
		byTid[s.tid] = append(byTid[s.tid],
			boundary{s.offsetNanos, s.tag, 1},
			boundary{s.offsetNanos + s.durationNanos, s.tag, -1})
	}
	samplesByTid := make(map[uint64][]timedEvent)
	for _, e := range events {
		if _, ok := byTid[e.tid]; ok {
			samplesByTid[e.tid] = append(samplesByTid[e.tid], e)
		}
	}
	for tid, bounds := range byTid {
		samples := samplesByTid[tid]
		if len(samples) == 0 {
			continue
		}
		// ends before starts at equal times, so a span [a, b) does not cover a sample at b
		sort.Slice(bounds, func(i, j int) bool {
			if bounds[i].nanos != bounds[j].nanos {
				return bounds[i].nanos < bounds[j].nanos
			}
			return bounds[i].delta < bounds[j].delta
		})
		sort.Slice(samples, func(i, j int) bool { return samples[i].offsetNanos < samples[j].offsetNanos })
		open := make(map[string]int)
		b := 0
		for _, e := range samples {
			for b < len(bounds) && bounds[b].nanos <= e.offsetNanos {
				tag := bounds[b].tag
				if n := open[tag] + bounds[b].delta; n > 0 {
					open[tag] = n
				} else {
					// keep the map to the tags open right now, threads with many short-lived
					// tags (one per query) would otherwise scan every tag ever seen per sample
					delete(open, tag)
				}
				b++
			}
			for tag := range open {
				st := stats[tag]
				st.samples += e.weight
				st.poolHint[threadGroupName(e.thread)] += e.weight
			}
		}
	}
}

func cmdSpansSummary(pctx *profileContext, events []timedEvent, filter *spanFilter, top int) {
	stats := make(map[string]*spanTagStats)
	for i := range pctx.parsed.spans {
		s := &pctx.parsed.spans[i]
		if !filter.matches(s) {
			continue
		}
		st := stats[s.tag]
		if st == nil {
			st = &spanTagStats{tag: s.tag, threads: make(map[uint64]struct{}), poolHint: make(map[string]int)}
			stats[s.tag] = st
		}
		st.count++
		st.total += s.durationNanos
		if s.durationNanos > st.longest {
			st.longest = s.durationNanos
		}
		st.threads[s.tid] = struct{}{}
	}
	if len(stats) == 0 {
		fmt.Println("No spans match.")
		return
	}
	samplesInSpans(pctx.parsed.spans, events, stats)

	rows := make([]*spanTagStats, 0, len(stats))
	for _, st := range stats {
		rows = append(rows, st)
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].samples != rows[j].samples {
			return rows[i].samples > rows[j].samples
		}
		if rows[i].total != rows[j].total {
			return rows[i].total > rows[j].total
		}
		return rows[i].tag < rows[j].tag
	})

	totalSamples := 0
	for _, e := range events {
		totalSamples += e.weight
	}
	fmt.Printf("Span tags: %d (%s samples: %d in window)\n", len(rows), pctx.eventType, totalSamples)
	fmt.Printf("%-8s %-8s %-8s %-8s %-6s %-7s %s\n", "samples", "share", "spans", "total", "max", "threads", "tag  [pools]")
	shown := 0
	for _, st := range rows {
		if top > 0 && shown >= top {
			fmt.Printf("... %d more tags\n", len(rows)-shown)
			break
		}
		share := 0.0
		if totalSamples > 0 {
			share = 100 * float64(st.samples) / float64(totalSamples)
		}
		fmt.Printf("%-8d %-8s %-8d %-8s %-6s %-7d %s  [%s]\n",
			st.samples, fmt.Sprintf("%.1f%%", share), st.count, formatSpanDuration(st.total),
			formatSpanDuration(st.longest), len(st.threads), st.tag, formatPools(st.poolHint))
		shown++
	}
}

func cmdSpansList(pctx *profileContext, filter *spanFilter, top int) {
	spans := make([]*spanEvent, 0, len(pctx.parsed.spans))
	for i := range pctx.parsed.spans {
		s := &pctx.parsed.spans[i]
		if filter.matches(s) {
			spans = append(spans, s)
		}
	}
	if len(spans) == 0 {
		fmt.Println("No spans match.")
		return
	}
	sort.Slice(spans, func(i, j int) bool {
		if spans[i].durationNanos != spans[j].durationNanos {
			return spans[i].durationNanos > spans[j].durationNanos
		}
		return spans[i].offsetNanos < spans[j].offsetNanos
	})
	fmt.Printf("Spans: %d, longest first (start is UTC, offset is from recording start)\n", len(spans))
	fmt.Printf("%-24s %-9s %-9s %-24s %s\n", "start", "offset", "duration", "thread", "tag")
	for i, s := range spans {
		if top > 0 && i >= top {
			fmt.Printf("... %d more spans\n", len(spans)-i)
			break
		}
		start := time.Unix(0, pctx.parsed.originNanos+s.offsetNanos).UTC().Format("2006-01-02T15:04:05.000Z")
		fmt.Printf("%-24s %-9s %-9s %-24s %s\n", start, formatSpanDuration(s.offsetNanos), formatSpanDuration(s.durationNanos), s.thread, s.tag)
	}
}

// formatSpanDuration prints a duration in the unit that fits it: 850us, 327ms, 1.41s, 12.50s, 2m03s.
// Negative values are clamped to zero, like formatDuration.
func formatSpanDuration(nanos int64) string {
	if nanos < 0 {
		nanos = 0
	}
	d := time.Duration(nanos)
	switch {
	case d < time.Millisecond:
		return fmt.Sprintf("%dus", d.Microseconds())
	case d < time.Second:
		return fmt.Sprintf("%dms", d.Milliseconds())
	case d < time.Minute:
		return fmt.Sprintf("%.2fs", d.Seconds())
	default:
		return fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
	}
}

// formatPools lists the thread pools that hold a tag's samples, largest first, e.g.
// "shared-write 6974, wal-apply 22".
func formatPools(byPool map[string]int) string {
	type kv struct {
		name string
		n    int
	}
	rows := make([]kv, 0, len(byPool))
	for name, n := range byPool {
		rows = append(rows, kv{name, n})
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].n != rows[j].n {
			return rows[i].n > rows[j].n
		}
		return rows[i].name < rows[j].name
	})
	parts := make([]string, 0, len(rows))
	for i, r := range rows {
		if i == 3 {
			parts = append(parts, fmt.Sprintf("+%d more", len(rows)-i))
			break
		}
		parts = append(parts, fmt.Sprintf("%s %d", r.name, r.n))
	}
	return strings.Join(parts, ", ")
}
