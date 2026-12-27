package main

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"
)

func newCallersCmd(ioStreams appIO) *cobra.Command {
	var shared sharedFlags
	var method string
	var depth int
	var minPct float64
	var hide string
	cmd := &cobra.Command{
		Use:   "callers <file>",
		Short: "Callers ascending to a method (-m required)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if method == "" {
				return fmt.Errorf("-m/--method required")
			}
			hideRe, err := compileHideRegex(hide)
			if err != nil {
				return err
			}
			return shared.show(ioStreams, args[0], func(sf *stackFile) error {
				if hideRe != nil {
					sf = sf.hideFrames(hideRe)
				}
				cmdCallers(ioStreams.out, sf, method, depth, minPct)
				return nil
			})
		},
	}
	shared.register(cmd)
	cmd.Flags().StringVarP(&method, "method", "m", "", "Substring match on method name (required)")
	cmd.Flags().IntVar(&depth, "depth", 4, "Max depth")
	cmd.Flags().Float64Var(&minPct, "min-pct", 1.0, "Hide nodes below this %")
	cmd.Flags().StringVar(&hide, "hide", "", "Remove matching frames before analysis (regex)")
	return cmd
}

func cmdCallers(w io.Writer, sf *stackFile, method string, maxDepth int, minPct float64) {
	pt := buildCallersPT(sf, method)
	pt.fprintTree(w, sf, method, maxDepth, minPct, false)
}
