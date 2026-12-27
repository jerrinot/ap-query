package main

import (
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"
)

func newCollapseCmd(ioStreams appIO) *cobra.Command {
	var shared sharedFlags
	cmd := &cobra.Command{
		Use:   "collapse <file>",
		Short: "Emit collapsed-stack text (useful for piping JFR output)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			pctx, err := preprocessProfile(ioStreams, shared.toOpts(args[0]))
			if err != nil {
				return err
			}
			cmdCollapse(ioStreams.out, pctx.sf)
			return nil
		},
	}
	shared.register(cmd)
	return cmd
}

func cmdCollapse(w io.Writer, sf *stackFile) {
	for i := range sf.stacks {
		st := &sf.stacks[i]
		fmt.Fprintf(w, "%s%s %d\n", threadPrefix(st.thread), strings.Join(st.frames, ";"), st.count)
	}
}
