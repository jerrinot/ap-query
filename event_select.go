package main

import (
	"cmp"
	"fmt"
	"io"
	"slices"
	"strings"
)

const defaultEvent = "cpu"

var validEventTypes = []string{"cpu", "wall", "alloc", "lock"}

func isKnownEventType(s string) bool {
	return slices.Contains(validEventTypes, s)
}

func validEventTypesString() string {
	return strings.Join(validEventTypes, ", ")
}

type eventSelectionReason string

const (
	eventReasonUnknown              eventSelectionReason = "unknown"
	eventReasonExplicit             eventSelectionReason = "explicit"
	eventReasonSingleAvailable      eventSelectionReason = "single_available"
	eventReasonDefaultPresent       eventSelectionReason = "default_present"
	eventReasonFallbackDominant     eventSelectionReason = "fallback_dominant"
	eventReasonDiffCommon           eventSelectionReason = "diff_common"
	eventReasonDiffNoCommonFallback eventSelectionReason = "diff_no_common_fallback"
	eventReasonDiffOneSidedMetadata eventSelectionReason = "diff_one_sided_metadata"
)

// eventsToParse returns the event types to read for an --event value: only that
// one, or all of them so a default can be picked.
func eventsToParse(event string) map[string]struct{} {
	if event == "" {
		return allEventTypes()
	}
	return singleEventType(event)
}

// checkExplicitEvent verifies that an --event value exists in at least one of
// the recordings. Collapsed text does not record its event type, so if there is
// nothing else, only the name is checked.
func checkExplicitEvent(event string, recs ...*recording) error {
	if event == "" {
		return nil
	}
	var names []string
	var counts map[string]int
	for _, r := range recs {
		if r.hasMetadata() {
			names = append(names, r.name)
			counts = combineEventCounts(counts, r.rawEventCounts())
		}
	}
	if len(names) == 0 {
		if !isKnownEventType(event) {
			return fmt.Errorf("unknown event type %q (valid: %s)", event, validEventTypesString())
		}
		return nil
	}
	if counts[event] > 0 {
		return nil
	}
	available := "no sample events"
	if events := sortedEventNames(counts); len(events) > 0 {
		available = "available: " + strings.Join(events, ", ")
	}
	return fmt.Errorf("event %q not found in %s (%s)", event, strings.Join(names, " or "), available)
}

func resolveEventType(requested string, explicit bool, counts map[string]int) (selected string, reason eventSelectionReason) {
	if explicit {
		return requested, eventReasonExplicit
	}
	if len(counts) == 0 {
		return requested, eventReasonUnknown
	}
	if len(counts) == 1 {
		best := dominantEvent(counts)
		if best == "" {
			return requested, eventReasonUnknown
		}
		return best, eventReasonSingleAvailable
	}
	if counts[requested] > 0 {
		return requested, eventReasonDefaultPresent
	}
	best := dominantEvent(counts)
	if best == "" {
		return requested, eventReasonUnknown
	}
	return best, eventReasonFallbackDominant
}

func resolveEventTypeForDiff(requested string, explicit bool, beforeCounts, afterCounts map[string]int) (selected string, reason eventSelectionReason) {
	if explicit {
		return requested, eventReasonExplicit
	}
	beforeKnown := beforeCounts != nil
	afterKnown := afterCounts != nil
	if beforeKnown && afterKnown {
		common := commonEventCounts(beforeCounts, afterCounts)
		if len(common) > 0 {
			selected, _ := resolveEventType(requested, false, common)
			return selected, eventReasonDiffCommon
		}
		combined := combineEventCounts(beforeCounts, afterCounts)
		selected, _ := resolveEventType(requested, false, combined)
		return selected, eventReasonDiffNoCommonFallback
	}
	if beforeKnown || afterKnown {
		// Mixed-format diff (JFR + collapsed): keep requested/default event.
		// We cannot verify event compatibility from collapsed input metadata.
		return requested, eventReasonDiffOneSidedMetadata
	}
	return requested, eventReasonUnknown
}

func printEventSelectionForSingle(w io.Writer, eventType string, reason eventSelectionReason, counts map[string]int) {
	others := formatEventList(counts, eventType)
	if len(others) == 0 {
		return
	}
	fmt.Fprintf(w, "Event: %s (%s)\n", eventType, selectionModeLabel(reason))
	fmt.Fprintf(w, "Also available: %s\n", strings.Join(others, ", "))
}

func printEventSelectionForDiff(w io.Writer, eventType string, reason eventSelectionReason, beforeCounts, afterCounts map[string]int) {
	beforeKnown := beforeCounts != nil
	afterKnown := afterCounts != nil
	oneSided := beforeKnown != afterKnown
	if len(beforeCounts) <= 1 && len(afterCounts) <= 1 && !oneSided && reason != eventReasonDiffNoCommonFallback {
		return
	}
	fmt.Fprintf(w, "Event: %s (%s)\n", eventType, selectionModeLabel(reason))
	if oneSided {
		side := "before"
		if afterKnown {
			side = "after"
		}
		fmt.Fprintf(w, "Warning: only %s input exposes JFR event metadata. Comparing event %q against untyped collapsed input; event compatibility could not be verified.\n", side, eventType)
		fmt.Fprintf(w, "Tip: if the collapsed input was derived from JFR, regenerate it with `ap-query collapse --event %s` to match.\n", eventType)
	}
	if reason == eventReasonDiffNoCommonFallback {
		fmt.Fprintln(w, "Warning: no common event type across both recordings; selected event may be missing in one file.")
	}
	if len(beforeCounts) > 1 {
		others := formatEventList(beforeCounts, eventType)
		if len(others) > 0 {
			fmt.Fprintf(w, "Before also available: %s\n", strings.Join(others, ", "))
		}
	}
	if len(afterCounts) > 1 {
		others := formatEventList(afterCounts, eventType)
		if len(others) > 0 {
			fmt.Fprintf(w, "After also available: %s\n", strings.Join(others, ", "))
		}
	}
}

func selectionModeLabel(reason eventSelectionReason) string {
	switch reason {
	case eventReasonExplicit:
		return "from --event"
	case eventReasonSingleAvailable:
		return "only available"
	case eventReasonDefaultPresent:
		return "default present"
	case eventReasonFallbackDominant:
		return "dominant fallback"
	case eventReasonDiffCommon:
		return "common across files"
	case eventReasonDiffNoCommonFallback:
		return "no common event; dominant fallback"
	case eventReasonDiffOneSidedMetadata:
		return "single-sided metadata; kept requested"
	default:
		return "selected"
	}
}

func dominantEvent(counts map[string]int) string {
	ranked := sortEventCounts(counts)
	if len(ranked) == 0 {
		return ""
	}
	return ranked[0].name
}

func formatEventList(counts map[string]int, skip string) []string {
	ranked := sortEventCounts(counts)
	out := make([]string, 0, len(ranked))
	for _, e := range ranked {
		if e.name == skip {
			continue
		}
		out = append(out, fmt.Sprintf("%s (%d samples)", e.name, e.samples))
	}
	return out
}

type eventCount struct {
	name    string
	samples int
}

func sortEventCounts(counts map[string]int) []eventCount {
	ranked := make([]eventCount, 0, len(counts))
	for name, samples := range counts {
		ranked = append(ranked, eventCount{name: name, samples: samples})
	}
	slices.SortFunc(ranked, func(a, b eventCount) int {
		return cmp.Or(
			cmp.Compare(b.samples, a.samples),
			cmp.Compare(eventRank(a.name), eventRank(b.name)),
			cmp.Compare(a.name, b.name),
		)
	})
	return ranked
}

func eventRank(name string) int {
	if rank := slices.Index(validEventTypes, name); rank >= 0 {
		return rank
	}
	return 99
}

func combineEventCounts(a, b map[string]int) map[string]int {
	out := make(map[string]int)
	for name, n := range a {
		out[name] += n
	}
	for name, n := range b {
		out[name] += n
	}
	return out
}

func commonEventCounts(a, b map[string]int) map[string]int {
	out := make(map[string]int)
	for name, n := range a {
		if n > 0 && b[name] > 0 {
			out[name] = n + b[name]
		}
	}
	return out
}

func sortedEventNames(counts map[string]int) []string {
	names := make([]string, 0, len(counts))
	for name, n := range counts {
		if n > 0 {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}
