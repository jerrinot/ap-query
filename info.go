package main

import (
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"
)

func newInfoCmd(ioStreams appIO) *cobra.Command {
	var shared sharedFlags
	var expand int
	var topThreads int
	var topMethods int
	cmd := &cobra.Command{
		Use:   "info <file>",
		Short: "One-shot triage: events, threads, hot methods, and drill-down",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			req, err := shared.toRequest(args[0])
			if err != nil {
				return err
			}
			req.countUsers = true
			lp, err := loadProfile(ioStreams, req)
			if err != nil {
				return err
			}
			samples := applyStackFilters(ioStreams.err, lp.samples, shared.thread, shared.noIdle, "")
			sf := samples.stacks()
			reportSpans(ioStreams.err, shared.span, shared.spanMin)
			reportWindow(ioStreams.err, lp.window)
			reportWallIdleHint(ioStreams.err, sf, lp.eventType, shared.noIdle)

			var userCounts map[string]int
			var stacksByEvent map[string]*stackFile
			if lp.rec.parsed != nil {
				userCounts = lp.rec.parsed.userCounts
				if shared.thread == "" {
					stacksByEvent = lp.rec.parsed.stacksByEvent
					if shared.noIdle && stacksByEvent != nil {
						filtered := make(map[string]*stackFile, len(stacksByEvent))
						for k, v := range stacksByEvent {
							filtered[k] = v.filterIdle()
						}
						stacksByEvent = filtered
					}
				}
			}
			cmdInfo(ioStreams.out, sf, infoOpts{
				eventType:     lp.eventType,
				hasMetadata:   lp.rec.hasMetadata(),
				eventCounts:   lp.rec.scopedEventCounts(),
				userCounts:    userCounts,
				expand:        expand,
				topThreads:    topThreads,
				topMethods:    topMethods,
				spanNanos:     lp.rec.spanNanos(),
				stacksByEvent: stacksByEvent,
				whyEmpty:      samples.whyEmpty,
			})
			return nil
		},
	}
	shared.register(cmd)
	cmd.Flags().IntVar(&expand, "expand", 3, "Auto-expand top N hot methods (0=off)")
	cmd.Flags().IntVar(&topThreads, "top-threads", 10, "Threads shown (0=all)")
	cmd.Flags().IntVar(&topMethods, "top-methods", 20, "Hot methods shown (0=all)")
	return cmd
}

type infoOpts struct {
	eventType     string
	hasMetadata   bool
	eventCounts   map[string]int
	userCounts    map[string]int
	expand        int
	topThreads    int
	topMethods    int
	spanNanos     int64
	stacksByEvent map[string]*stackFile
	whyEmpty      string // reason if there are no samples
}

func cmdInfo(w io.Writer, sf *stackFile, opts infoOpts) {
	// === Header ===
	if opts.spanNanos > 0 {
		fmt.Fprintf(w, "Duration: %s  Samples: %d (%s)\n\n", formatDuration(opts.spanNanos), sf.totalSamples, opts.eventType)
	} else if opts.hasMetadata && len(opts.eventCounts) > 0 {
		fmt.Fprintf(w, "Event: %s\n\n", opts.eventType)
	}

	// === CPU vs WALL ===
	printCrossEventSummary(w, opts.stacksByEvent, opts.topThreads)

	// === THREADS ===
	ranked, _, hasThread := computeThreads(sf)
	if hasThread {
		shown := ranked[:truncate(len(ranked), opts.topThreads)]
		fmt.Fprintf(w, "=== THREADS (top %d) ===\n", len(shown))
		for _, e := range shown {
			pct := pctOf(e.samples, sf.totalSamples)
			fmt.Fprintf(w, "%-30s %9d %6.1f%%\n", e.name, e.samples, pct)
		}
		fmt.Fprintln(w)
	}

	// === HOT METHODS ===
	hot := computeHot(sf, false)
	if len(hot) > 0 {
		printHotTables(w, hot, opts.topMethods, sf.totalSamples, true)
	}

	fmt.Fprintf(w, "\nTotal samples: %d", sf.totalSamples)
	if opts.whyEmpty != "" {
		fmt.Fprintf(w, " (%s)", opts.whyEmpty)
	}
	fmt.Fprintln(w)

	// === DRILL-DOWN ===
	if opts.expand > 0 && len(hot) > 0 {
		drillDown := hot[:truncate(len(hot), opts.expand)]
		for _, h := range drillDown {
			sp := pctOf(h.selfCount, sf.totalSamples)
			fmt.Fprintf(w, "\n=== DRILL-DOWN: %s (self=%.1f%%) ===\n", h.name, sp)

			fmt.Fprintln(w, "--- tree (callees) ---")
			cmdTree(w, sf, h.name, 3, 1.0)

			fmt.Fprintln(w, "--- callers ---")
			cmdCallers(w, sf, h.name, 3, 1.0)

			lines, _ := computeLines(sf, h.name, 5, false)
			if len(lines) > 0 {
				fmt.Fprintln(w, "--- lines ---")
				for _, le := range lines {
					pct := pctOf(le.samples, sf.totalSamples)
					fmt.Fprintf(w, "%s:%-8d %8d %6.1f%%\n", le.name, le.line, le.samples, pct)
				}
			}
		}
	}

	// === Other available events ===
	if opts.hasMetadata && len(opts.eventCounts) > 1 {
		others := formatEventList(opts.eventCounts, opts.eventType)
		if len(others) > 0 {
			fmt.Fprintf(w, "\nAlso available: %s\n", strings.Join(others, ", "))
		}
	}

	if len(opts.userCounts) > 0 {
		names := make([]string, 0, len(opts.userCounts))
		for _, e := range sortEventCounts(opts.userCounts) {
			names = append(names, fmt.Sprintf("%s (%d)", displayUserText(e.name), e.samples))
		}
		fmt.Fprintf(w, "\nUser events: %s\n", strings.Join(names, ", "))
	}
}

func printCrossEventSummary(w io.Writer, stacksByEvent map[string]*stackFile, topGroups int) {
	if stacksByEvent == nil {
		return
	}
	cpuSF := stacksByEvent["cpu"]
	wallSF := stacksByEvent["wall"]
	if cpuSF == nil || wallSF == nil || cpuSF.totalSamples == 0 || wallSF.totalSamples == 0 {
		return
	}

	cpuThreads, _, cpuHas := computeThreads(cpuSF)
	wallThreads, _, wallHas := computeThreads(wallSF)
	if !cpuHas || !wallHas {
		return
	}

	// Compute group assignments from the combined thread set so that
	// a thread pool appearing in only one event type still merges
	// consistently with the other side.
	combined := make([]threadEntry, 0, len(cpuThreads)+len(wallThreads))
	combined = append(combined, cpuThreads...)
	combined = append(combined, wallThreads...)
	assignments := assignGroups(combined)

	cpuGroups := groupThreadsWith(cpuThreads, assignments)
	wallGroups := groupThreadsWith(wallThreads, assignments)

	wallMap := make(map[string]threadGroupEntry, len(wallGroups))
	for _, g := range wallGroups {
		wallMap[g.name] = g
	}

	type row struct {
		name    string
		threads int
		cpuPct  float64
		wallPct float64
	}

	seen := make(map[string]bool, len(cpuGroups)+len(wallGroups))
	var rows []row

	// CPU groups first (sorted by CPU samples).
	for _, cg := range cpuGroups {
		seen[cg.name] = true
		wg := wallMap[cg.name]
		cp := pctOf(cg.samples, cpuSF.totalSamples)
		wp := pctOf(wg.samples, wallSF.totalSamples)
		rows = append(rows, row{cg.name, max(cg.threads, wg.threads), cp, wp})
	}
	// Wall-only groups (not seen in CPU).
	for _, wg := range wallGroups {
		if seen[wg.name] {
			continue
		}
		wp := pctOf(wg.samples, wallSF.totalSamples)
		rows = append(rows, row{wg.name, wg.threads, 0, wp})
	}

	shown := rows[:truncate(len(rows), topGroups)]
	fmt.Fprintf(w, "=== CPU vs WALL ===\n")
	fmt.Fprintf(w, "%-30s %7s %7s\n", "GROUP (threads)", "CPU%", "WALL%")
	for _, r := range shown {
		label := fmt.Sprintf("%s (%d)", r.name, r.threads)
		fmt.Fprintf(w, "%-30s %6.1f%% %6.1f%%\n", label, r.cpuPct, r.wallPct)
	}
	fmt.Fprintln(w)
}
