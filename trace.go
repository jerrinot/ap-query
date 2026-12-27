package main

import (
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/spf13/cobra"
)

func newTraceCmd(ioStreams appIO) *cobra.Command {
	var shared sharedFlags
	var method string
	var minPct float64
	var fqn bool
	var hide string
	cmd := &cobra.Command{
		Use:   "trace <file>",
		Short: "Hottest path from a method to leaf (-m required)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if method == "" {
				return fmt.Errorf("-m/--method required")
			}
			pctx, err := preprocessProfile(ioStreams, shared.toOpts(args[0]))
			if err != nil {
				return err
			}
			sf := pctx.sf
			if re, err := compileHideRegex(hide); err != nil {
				return err
			} else if re != nil {
				sf = sf.hideFrames(re)
			}
			cmdTrace(ioStreams.out, sf, method, minPct, fqn)
			return nil
		},
	}
	shared.register(cmd)
	cmd.Flags().StringVarP(&method, "method", "m", "", "Substring match on method name (required)")
	cmd.Flags().Float64Var(&minPct, "min-pct", 0.5, "Hide nodes below this %")
	cmd.Flags().BoolVar(&fqn, "fqn", false, "Show fully-qualified names")
	cmd.Flags().StringVar(&hide, "hide", "", "Remove matching frames before analysis (regex)")
	return cmd
}

func cmdTrace(w io.Writer, sf *stackFile, method string, minPct float64, fqn bool) {
	if sf.totalSamples == 0 {
		fmt.Fprintln(w, "no samples (empty profile or all filtered out)")
		return
	}
	writeTrace(w, sf, method, minPct, fqn)
}

func writeTrace(w io.Writer, sf *stackFile, method string, minPct float64, fqn bool) {
	pt := aggregatePaths(sf, method, func(frames []string, j int) []string {
		path := make([]string, len(frames)-j)
		for k := j; k < len(frames); k++ {
			path[k-j] = displayName(frames[k], fqn)
		}
		return path
	})

	if len(pt.samples) == 0 {
		noMatchMessage(w, sf, method)
		return
	}

	printMatchedHeader(w, pt.matchedNames)

	roots, childrenByParent := pt.indexChildren()
	sort.Slice(roots, func(i, j int) bool {
		si, sj := pt.samples[roots[i]], pt.samples[roots[j]]
		if si != sj {
			return si > sj
		}
		return roots[i] < roots[j]
	})

	for _, root := range roots {
		ftraceHottestPath(w, pt, childrenByParent, root, minPct)
	}
}

type traceChild struct {
	key     string
	name    string
	samples int
}

// childrenAboveMinPct returns direct children of prefix sorted by samples
// descending, with ties broken by name ascending.
func childrenAboveMinPct(pt *pathTree, childrenByParent map[string][]string, prefix string, minPct float64) []traceChild {
	var children []traceChild
	for _, key := range childrenByParent[prefix] {
		cnt := pt.samples[key]
		if pctOf(cnt, pt.totalSamples) >= minPct {
			children = append(children, traceChild{key, key[len(prefix)+1:], cnt})
		}
	}
	sort.Slice(children, func(i, j int) bool {
		if children[i].samples != children[j].samples {
			return children[i].samples > children[j].samples
		}
		return children[i].name < children[j].name
	})
	return children
}

// ftraceHottestPath walks from root following the hottest child at each level.
func ftraceHottestPath(w io.Writer, pt *pathTree, childrenByParent map[string][]string, rootKey string, minPct float64) {
	prefix := rootKey
	indent := 0
	// siblingAnnotation is computed when we pick a child, then printed
	// on that child's line (the next iteration).
	siblingAnnotation := ""

	for {
		samples := pt.samples[prefix]
		pct := pctOf(samples, pt.totalSamples)
		if pct < minPct {
			break
		}

		name := prefix
		if sep := strings.LastIndexByte(prefix, ';'); sep >= 0 {
			name = prefix[sep+1:]
		}
		pad := strings.Repeat("  ", indent)

		children := childrenAboveMinPct(pt, childrenByParent, prefix, minPct)
		isLeaf := len(children) == 0

		line := fmt.Sprintf("%s[%.1f%%] %s%s", pad, pct, name, siblingAnnotation)

		if isLeaf {
			selfCt := pt.selfSamples[prefix]
			selfPct := pctOf(selfCt, pt.totalSamples)
			if selfCt > 0 && selfPct >= minPct {
				line += fmt.Sprintf("  ← self=%.1f%%", selfPct)
			}
			fmt.Fprintln(w, line)
			fmt.Fprintf(w, "Hottest leaf: %s (self=%.1f%%)\n", name, selfPct)
			break
		}

		fmt.Fprintln(w, line)

		hottest := children[0]
		siblingAnnotation = ""
		if len(children) > 1 {
			next := children[1]
			nextPct := pctOf(next.samples, pt.totalSamples)
			n := len(children) - 1
			word := "siblings"
			if n == 1 {
				word = "sibling"
			}
			siblingAnnotation = fmt.Sprintf("  (+%d %s, next: %.1f%% %s)", n, word, nextPct, next.name)
		}

		prefix = hottest.key
		indent++
	}
}

// computeTraceString returns the hottest-path trace for the given method as a string.
func computeTraceString(sf *stackFile, method string, minPct float64, fqn bool) string {
	if sf.totalSamples == 0 {
		return ""
	}
	var buf strings.Builder
	writeTrace(&buf, sf, method, minPct, fqn)
	return strings.TrimRight(buf.String(), "\n")
}
