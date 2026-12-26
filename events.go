package main

import (
	"fmt"

	"github.com/spf13/cobra"
)

func newEventsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "events <file>",
		Short: "List event types in a JFR or pprof file",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			path := args[0]
			if path != "-" && detectFormat(path) == formatCollapsed {
				return fmt.Errorf("events command requires a JFR or pprof file")
			}
			return cmdEvents(path)
		},
	}
}

func cmdEvents(path string) error {
	var parsed *parsedProfile
	var err error
	if path == "-" {
		res, err := parseStdin(nil)
		if err != nil {
			return err
		}
		if res.parsed == nil {
			return fmt.Errorf("events command requires a JFR or pprof file (stdin appears to be collapsed text)")
		}
		parsed = res.parsed
	} else {
		if detectFormat(path) == formatJFR {
			parsed, err = parseJFRData(path, nil, parseOpts{countUsers: true})
		} else {
			parsed, err = parseStructuredProfile(path, nil)
		}
		if err != nil {
			return err
		}
	}
	if parsed == nil {
		return fmt.Errorf("events command requires a JFR or pprof file")
	}
	if len(parsed.eventCounts) > 0 {
		fmt.Printf("%-10s %9s\n", "EVENT", "SAMPLES")
		total := 0
		for _, e := range sortEventCounts(parsed.eventCounts) {
			fmt.Printf("%-10s %9d\n", e.name, e.samples)
			total += e.samples
		}
		fmt.Printf("%-10s %9d\n", "total", total)
		if len(parsed.userCounts) > 0 {
			fmt.Println()
		}
	} else if len(parsed.userCounts) == 0 {
		fmt.Println("no supported events found")
	}
	if len(parsed.userCounts) > 0 {
		fmt.Printf("%-24s %9s\n", "USER EVENT", "COUNT")
		for _, e := range sortEventCounts(parsed.userCounts) {
			fmt.Printf("%-24s %9d\n", displayUserText(e.name), e.samples)
		}
	}
	return nil
}
