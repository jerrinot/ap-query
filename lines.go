package main

import (
	"fmt"
	"io"
	"sort"

	"github.com/spf13/cobra"
)

func newLinesCmd(ioStreams appIO) *cobra.Command {
	var shared sharedFlags
	var method string
	var top int
	var fqn bool
	cmd := &cobra.Command{
		Use:   "lines <file>",
		Short: "Source-line breakdown inside a method (-m required)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if method == "" {
				return fmt.Errorf("-m/--method required")
			}
			pctx, err := preprocessProfile(ioStreams, shared.toOpts(args[0]))
			if err != nil {
				return err
			}
			return cmdLines(ioStreams.out, pctx.sf, method, top, fqn)
		},
	}
	shared.register(cmd)
	cmd.Flags().StringVarP(&method, "method", "m", "", "Substring match on method name (required)")
	cmd.Flags().IntVar(&top, "top", 0, "Limit output rows (default: unlimited)")
	cmd.Flags().BoolVar(&fqn, "fqn", false, "Show fully-qualified names")
	return cmd
}

type lineEntry struct {
	name    string
	line    uint32
	samples int
}

// computeLines returns the per-source-line sample counts for the given method.
// hasMethod is true when frames match even if no line info is available.
func computeLines(sf *stackFile, method string, top int, fqn bool) (result []lineEntry, hasMethod bool) {
	if sf.totalSamples == 0 {
		return nil, false
	}

	type lineKey struct {
		name string
		line uint32
	}
	lineCounts := make(map[lineKey]int)

	for i := range sf.stacks {
		st := &sf.stacks[i]
		var seen map[lineKey]bool
		for j, fr := range st.frames {
			if !matchesMethod(fr, method) {
				continue
			}
			hasMethod = true
			if j >= len(st.lines) || st.lines[j] == 0 {
				continue
			}
			key := lineKey{displayName(fr, fqn), st.lines[j]}
			if seen == nil {
				seen = make(map[lineKey]bool)
			}
			if !seen[key] {
				lineCounts[key] += st.count
				seen[key] = true
			}
		}
	}

	if len(lineCounts) == 0 {
		return nil, hasMethod
	}

	ranked := make([]lineEntry, 0, len(lineCounts))
	for k, c := range lineCounts {
		ranked = append(ranked, lineEntry{k.name, k.line, c})
	}
	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].samples != ranked[j].samples {
			return ranked[i].samples > ranked[j].samples
		}
		if ranked[i].name != ranked[j].name {
			return ranked[i].name < ranked[j].name
		}
		return ranked[i].line < ranked[j].line
	})
	ranked = ranked[:truncate(len(ranked), top)]
	return ranked, true
}

func cmdLines(w io.Writer, sf *stackFile, method string, top int, fqn bool) error {
	if sf.totalSamples == 0 {
		fmt.Fprintln(w, "no samples (empty profile or all filtered out)")
		return nil
	}
	ranked, hasMethod := computeLines(sf, method, top, fqn)
	if ranked == nil {
		if hasMethod {
			return fmt.Errorf("no line info for frames matching '%s'", method)
		}
		noMatchMessage(w, sf, method)
		return nil
	}

	fmt.Fprintf(w, "%-40s %9s %7s\n", "SOURCE:LINE", "SAMPLES", "PCT")
	for _, e := range ranked {
		pct := pctOf(e.samples, sf.totalSamples)
		loc := fmt.Sprintf("%s:%d", e.name, e.line)
		fmt.Fprintf(w, "%-40s %9d %6.1f%%\n", loc, e.samples, pct)
	}
	return nil
}
