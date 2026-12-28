package main

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"
)

// An omitted bound leaves a comparison window open. Reject an empty
// argument so a missing shell variable cannot silently widen the window.
func windowBound(cmd *cobra.Command, dst *string, name, usage string) {
	cmd.Flags().Func(name, usage, func(s string) error {
		if *dst != "" {
			return fmt.Errorf("--%s must not be repeated", name)
		}
		return nonEmptyValue(dst)(s)
	})
}

type durationWindow struct {
	fromNanos int64
	toNanos   int64
	specified bool
	fromText  string // the start as the user gave it, e.g. "--from 5s"
}

func (w *durationWindow) bounds() (fromNanos, toNanos int64) {
	if w == nil {
		return -1, -1
	}
	return w.fromNanos, w.toNanos
}

func (w *durationWindow) contains(offsetNanos int64) bool {
	if w == nil {
		return true
	}
	return (w.fromNanos < 0 || offsetNanos >= w.fromNanos) &&
		(w.toNanos < 0 || offsetNanos < w.toNanos)
}

// overlaps reports whether an interval was running at some point in the window.
// An interval of length 0 counts if it starts in the window.
func (w *durationWindow) overlaps(startNanos, lengthNanos int64) bool {
	if w == nil {
		return true
	}
	if w.fromNanos >= 0 && w.fromNanos == w.toNanos {
		return false
	}
	return (w.toNanos < 0 || startNanos < w.toNanos) &&
		(w.fromNanos < 0 || startNanos >= w.fromNanos || startNanos+lengthNanos > w.fromNanos)
}

func parseDurationWindow(fromName, fromRaw, toName, toRaw string) (durationWindow, error) {
	w := durationWindow{
		fromNanos: -1,
		toNanos:   -1,
	}
	if fromRaw == "" && toRaw == "" {
		return w, nil
	}
	w.specified = true

	if fromRaw != "" {
		w.fromText = fromName + " " + fromRaw
		d, err := time.ParseDuration(fromRaw)
		if err != nil {
			return w, fmt.Errorf("invalid %s value %q: %w", fromName, fromRaw, err)
		}
		w.fromNanos = d.Nanoseconds()
		if w.fromNanos < 0 {
			return w, fmt.Errorf("%s must not be negative (got %s)", fromName, fromRaw)
		}
	}

	if toRaw != "" {
		d, err := time.ParseDuration(toRaw)
		if err != nil {
			return w, fmt.Errorf("invalid %s value %q: %w", toName, toRaw, err)
		}
		w.toNanos = d.Nanoseconds()
		if w.toNanos < 0 {
			return w, fmt.Errorf("%s must not be negative (got %s)", toName, toRaw)
		}
	}

	if w.fromNanos >= 0 && w.toNanos >= 0 && w.toNanos < w.fromNanos {
		return w, fmt.Errorf("%s must be >= %s", toName, fromName)
	}

	return w, nil
}
