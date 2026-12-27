package main

import (
	"cmp"
	"fmt"
	"io"
	"slices"

	"github.com/spf13/cobra"
)

func newHotCmd(ioStreams appIO) *cobra.Command {
	var shared sharedFlags
	var top int
	var fqn bool
	var assertBelow float64
	cmd := &cobra.Command{
		Use:   "hot <file>",
		Short: "Rank methods by self-time and total-time",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if assertBelow < 0 {
				return fmt.Errorf("--assert-below must not be negative (got %g)", assertBelow)
			}
			samples, err := shared.load(ioStreams, args[0])
			if err != nil {
				return err
			}
			if samples.empty() {
				if assertBelow > 0 {
					return fmt.Errorf("ASSERT FAILED: %s", samples.noSamples())
				}
				fmt.Fprintln(ioStreams.out, samples.noSamples())
				return nil
			}
			return cmdHot(ioStreams.out, samples.stacks(), top, fqn, assertBelow)
		},
	}
	shared.register(cmd)
	countVar(cmd, &top, "top", 10, "Limit output rows (0 = unlimited)")
	cmd.Flags().BoolVar(&fqn, "fqn", false, "Show fully-qualified names")
	cmd.Flags().Float64Var(&assertBelow, "assert-below", 0, "Exit 1 if top method self% >= F or there are no samples (for CI gates)")
	return cmd
}

type hotEntry struct {
	name       string
	fqn        string
	selfCount  int
	totalCount int
}

func selfCounts(sf *stackFile, fqn bool) map[string]int {
	counts := make(map[string]int)
	for i := range sf.stacks {
		st := &sf.stacks[i]
		if len(st.frames) > 0 {
			counts[displayName(st.frames[len(st.frames)-1], fqn)] += st.count
		}
	}
	return counts
}

func computeHot(sf *stackFile, fqn bool) []hotEntry {
	if sf.totalSamples == 0 {
		return nil
	}

	type fqnWeight struct {
		self  int
		total int
	}

	sc := selfCounts(sf, fqn)
	totalCounts := make(map[string]int)
	var fqnWeights map[string]map[string]*fqnWeight
	if !fqn {
		fqnWeights = make(map[string]map[string]*fqnWeight)
	}

	for i := range sf.stacks {
		st := &sf.stacks[i]
		seenKey := make(map[string]bool)
		var seenFQN map[string]bool
		if !fqn {
			seenFQN = make(map[string]bool)
		}
		leafIdx := len(st.frames) - 1
		for j, fr := range st.frames {
			if fqn {
				key := displayName(fr, true)
				if !seenKey[key] {
					totalCounts[key] += st.count
					seenKey[key] = true
				}
				continue
			}
			key, rawFQN := splitDisplayName(fr)
			if !seenKey[key] {
				totalCounts[key] += st.count
				seenKey[key] = true
			}
			m := fqnWeights[key]
			if m == nil {
				m = make(map[string]*fqnWeight)
				fqnWeights[key] = m
			}
			w := m[rawFQN]
			if w == nil {
				w = &fqnWeight{}
				m[rawFQN] = w
			}
			if !seenFQN[rawFQN] {
				w.total += st.count
				seenFQN[rawFQN] = true
			}
			if j == leafIdx {
				w.self += st.count
			}
		}
	}

	dominantFQN := func(name string) string {
		if fqn {
			return name
		}
		bestName := name
		var best *fqnWeight
		for candidate, w := range fqnWeights[name] {
			if best == nil ||
				w.self > best.self ||
				(w.self == best.self && w.total > best.total) ||
				(w.self == best.self && w.total == best.total && candidate < bestName) {
				bestName = candidate
				best = w
			}
		}
		return bestName
	}

	ranked := make([]hotEntry, 0, len(totalCounts))
	for name, tc := range totalCounts {
		ranked = append(ranked, hotEntry{
			name:       name,
			fqn:        dominantFQN(name),
			selfCount:  sc[name],
			totalCount: tc,
		})
	}
	slices.SortFunc(ranked, func(a, b hotEntry) int {
		return cmp.Or(
			cmp.Compare(b.selfCount, a.selfCount),
			cmp.Compare(b.totalCount, a.totalCount),
			cmp.Compare(a.name, b.name),
		)
	})
	return ranked
}

func sortHotByTotal(entries []hotEntry) {
	slices.SortFunc(entries, func(a, b hotEntry) int {
		return cmp.Or(
			cmp.Compare(b.totalCount, a.totalCount),
			cmp.Compare(b.selfCount, a.selfCount),
			cmp.Compare(a.name, b.name),
		)
	})
}

// computeHotSorted returns hot entries sorted by the given key ("self" or "total").
// An empty sortBy defaults to "self". Returns an error for unknown values.
func computeHotSorted(sf *stackFile, fqn bool, sortBy string) ([]hotEntry, error) {
	if sortBy == "" {
		sortBy = "self"
	}
	if sortBy != "self" && sortBy != "total" {
		return nil, fmt.Errorf("hot: sort must be \"self\" or \"total\", got %q", sortBy)
	}
	ranked := computeHot(sf, fqn)
	if sortBy == "total" {
		sortHotByTotal(ranked)
	}
	return ranked, nil
}

func printHotTables(w io.Writer, ranked []hotEntry, top, totalSamples int, showTopN bool) {
	selfRanked := ranked[:truncate(len(ranked), top)]

	if showTopN {
		fmt.Fprintf(w, "=== RANK BY SELF TIME (top %d) ===\n", len(selfRanked))
	} else {
		fmt.Fprintln(w, "=== RANK BY SELF TIME ===")
	}
	fmt.Fprintf(w, "%-50s %7s %7s %9s\n", "METHOD", "SELF%", "TOTAL%", "SAMPLES")
	for _, e := range selfRanked {
		sp := pctOf(e.selfCount, totalSamples)
		tp := pctOf(e.totalCount, totalSamples)
		fmt.Fprintf(w, "%-50s %6.1f%% %6.1f%% %9d\n", e.name, sp, tp, e.selfCount)
	}

	totalRanked := make([]hotEntry, len(ranked))
	copy(totalRanked, ranked)
	sortHotByTotal(totalRanked)
	totalRanked = totalRanked[:truncate(len(totalRanked), top)]

	fmt.Fprintln(w)
	if showTopN {
		fmt.Fprintf(w, "=== RANK BY TOTAL TIME (top %d) ===\n", len(totalRanked))
	} else {
		fmt.Fprintln(w, "=== RANK BY TOTAL TIME ===")
	}
	fmt.Fprintf(w, "%-50s %7s %7s %9s\n", "METHOD", "SELF%", "TOTAL%", "SAMPLES")
	for _, e := range totalRanked {
		sp := pctOf(e.selfCount, totalSamples)
		tp := pctOf(e.totalCount, totalSamples)
		fmt.Fprintf(w, "%-50s %6.1f%% %6.1f%% %9d\n", e.name, sp, tp, e.totalCount)
	}
}

func cmdHot(w io.Writer, sf *stackFile, top int, fqn bool, assertBelow float64) error {
	ranked := computeHot(sf, fqn)
	printHotTables(w, ranked, top, sf.totalSamples, false)

	if assertBelow > 0 {
		selfPct := pctOf(ranked[0].selfCount, sf.totalSamples)
		if selfPct >= assertBelow {
			return fmt.Errorf("ASSERT FAILED: %s self=%.1f%% >= threshold %.1f%%", ranked[0].name, selfPct, assertBelow)
		}
	}
	return nil
}
