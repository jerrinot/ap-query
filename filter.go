package main

import (
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"
)

func newFilterCmd(ioStreams appIO) *cobra.Command {
	var shared sharedFlags
	var method string
	var inclCallers bool
	cmd := &cobra.Command{
		Use:   "filter <file>",
		Short: "Output stacks passing through a method (-m required)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if method == "" {
				return fmt.Errorf("-m/--method required")
			}
			pctx, err := preprocessProfile(ioStreams, shared.toOpts(args[0]))
			if err != nil {
				return err
			}
			cmdFilter(ioStreams.out, pctx.sf, method, inclCallers)
			return nil
		},
	}
	shared.register(cmd)
	cmd.Flags().StringVarP(&method, "method", "m", "", "Substring match on method name (required)")
	cmd.Flags().BoolVar(&inclCallers, "include-callers", false, "Include caller frames in output")
	return cmd
}

func cmdFilter(w io.Writer, sf *stackFile, method string, includeCallers bool) {
	if sf.totalSamples == 0 {
		fmt.Fprintln(w, "no samples (empty profile or all filtered out)")
		return
	}
	matched := 0
	for i := range sf.stacks {
		st := &sf.stacks[i]
		for j, fr := range st.frames {
			if matchesMethod(fr, method) {
				outFrames := st.frames[j:]
				if includeCallers {
					outFrames = st.frames
				}
				fmt.Fprintf(w, "%s%s %d\n", threadPrefix(st.thread), strings.Join(outFrames, ";"), st.count)
				matched++
				break
			}
		}
	}
	if matched == 0 {
		noMatchMessage(w, sf, method)
	}
}
