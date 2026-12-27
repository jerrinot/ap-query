package main

import (
	"fmt"

	"github.com/spf13/cobra"
)

func newEventsCmd(ioStreams appIO) *cobra.Command {
	return &cobra.Command{
		Use:   "events <file>",
		Short: "List event types in a JFR or pprof file",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return cmdEvents(ioStreams, args[0])
		},
	}
}

func cmdEvents(ioStreams appIO, path string) error {
	ioStreams = ioStreams.withDefaults()
	if path != "-" && detectFormat(path) == formatCollapsed {
		return fmt.Errorf("events command requires a JFR or pprof file")
	}
	rec, err := loadRecording(path, ioStreams.in, loadOpts{countUsers: true, errOut: ioStreams.err})
	if err != nil {
		return err
	}
	if !rec.hasMetadata() {
		if path == "-" {
			return fmt.Errorf("events command requires a JFR or pprof file (stdin appears to be collapsed text)")
		}
		return fmt.Errorf("events command requires a JFR or pprof file")
	}
	parsed := rec.parsed
	if len(parsed.eventCounts) > 0 {
		fmt.Fprintf(ioStreams.out, "%-10s %9s\n", "EVENT", "SAMPLES")
		total := 0
		for _, e := range sortEventCounts(parsed.eventCounts) {
			fmt.Fprintf(ioStreams.out, "%-10s %9d\n", e.name, e.samples)
			total += e.samples
		}
		fmt.Fprintf(ioStreams.out, "%-10s %9d\n", "total", total)
		if len(parsed.userCounts) > 0 {
			fmt.Fprintln(ioStreams.out)
		}
	} else if len(parsed.userCounts) == 0 {
		fmt.Fprintln(ioStreams.out, "no supported events found")
	}
	if len(parsed.userCounts) > 0 {
		fmt.Fprintf(ioStreams.out, "%-24s %9s\n", "USER EVENT", "COUNT")
		for _, e := range sortEventCounts(parsed.userCounts) {
			fmt.Fprintf(ioStreams.out, "%-24s %9d\n", displayUserText(e.name), e.samples)
		}
	}
	return nil
}
