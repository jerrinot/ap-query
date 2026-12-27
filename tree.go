package main

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"
)

func newTreeCmd(ioStreams appIO) *cobra.Command {
	var shared sharedFlags
	var method string
	var depth int
	var minPct float64
	var hide string
	cmd := &cobra.Command{
		Use:   "tree <file>",
		Short: "Call tree descending from a method (optional -m; shows all if omitted)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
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
			cmdTree(ioStreams.out, sf, method, depth, minPct)
			return nil
		},
	}
	shared.register(cmd)
	cmd.Flags().StringVarP(&method, "method", "m", "", "Substring match on method name")
	cmd.Flags().IntVar(&depth, "depth", 4, "Max depth")
	cmd.Flags().Float64Var(&minPct, "min-pct", 1.0, "Hide nodes below this %")
	cmd.Flags().StringVar(&hide, "hide", "", "Remove matching frames before analysis (regex)")
	return cmd
}

func cmdTree(w io.Writer, sf *stackFile, method string, maxDepth int, minPct float64) {
	if sf.totalSamples == 0 {
		fmt.Fprintln(w, "no samples (empty profile or all filtered out)")
		return
	}
	pt := buildTreePT(sf, method)
	pt.fprintTree(w, sf, treeDisplayMethod(method), maxDepth, minPct, true)
}
