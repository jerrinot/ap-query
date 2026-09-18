package main

import (
	"fmt"
	"strings"
	"testing"
)

// testdata/spans.jfr.gz: async-profiler 4.5 cpu recording (interval=1ms) of a program that opens
// 40 spans tagged "inside" on its main thread, each ~40ms of busy work, with ~10ms of busy work
// between them. About 80% of the main thread's samples fall inside a span.
const spansFixture = "testdata/spans.jfr.gz"

func TestSpanFilterParse(t *testing.T) {
	tests := []struct {
		name    string
		tag     string
		min     string
		wantNil bool
		wantErr string
	}{
		{name: "none", wantNil: true},
		{name: "tag only", tag: "trades~9"},
		{name: "min only", min: "500ms"},
		{name: "bad regex", tag: "(", wantErr: "invalid --span regex"},
		{name: "bad duration", min: "5x", wantErr: "invalid --span-min value"},
		{name: "negative duration", min: "-1s", wantErr: "must not be negative"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, err := parseSpanFilter(tt.tag, tt.min)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("expected error containing %q, got %v", tt.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if (f == nil) != tt.wantNil {
				t.Fatalf("filter nil = %v, want %v", f == nil, tt.wantNil)
			}
		})
	}
}

func TestSpanFilterMatches(t *testing.T) {
	f, err := parseSpanFilter("trades~9|q:.*", "100ms")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		span spanEvent
		want bool
	}{
		{spanEvent{tag: "trades~9", durationNanos: 200e6}, true},
		{spanEvent{tag: "trades~9", durationNanos: 50e6}, false},     // too short
		{spanEvent{tag: "trades~9:13", durationNanos: 200e6}, false}, // regex matches the whole tag
		{spanEvent{tag: "q:18", durationNanos: 100e6}, true},         // min is inclusive
		{spanEvent{tag: "quotes~10", durationNanos: 200e6}, false},
	}
	for _, tt := range tests {
		if got := f.matches(&tt.span); got != tt.want {
			t.Errorf("matches(%q, %dms) = %v, want %v", tt.span.tag, tt.span.durationNanos/1e6, got, tt.want)
		}
	}
	var nilFilter *spanFilter
	if !nilFilter.matches(&spanEvent{}) {
		t.Error("nil filter must match everything")
	}
}

func TestSpanIndexContains(t *testing.T) {
	spans := []spanEvent{
		{tid: 1, offsetNanos: 100, durationNanos: 100, tag: "a"}, // [100, 200)
		{tid: 1, offsetNanos: 150, durationNanos: 100, tag: "a"}, // [150, 250) nested
		{tid: 1, offsetNanos: 400, durationNanos: 50, tag: "b"},  // [400, 450)
		{tid: 2, offsetNanos: 0, durationNanos: 1000, tag: "a"},
	}
	all := newSpanIndex(spans, nil)
	tests := []struct {
		tid  uint64
		t    int64
		want bool
	}{
		{1, 99, false},
		{1, 100, true}, // start is inclusive
		{1, 199, true}, // still in first span
		{1, 200, true}, // first ended, nested one still open
		{1, 249, true},
		{1, 250, false}, // end is exclusive
		{1, 425, true},
		{1, 450, false},
		{2, 500, true},
		{3, 500, false}, // thread without spans
	}
	for _, tt := range tests {
		if got := all.contains(tt.tid, tt.t); got != tt.want {
			t.Errorf("contains(tid=%d, t=%d) = %v, want %v", tt.tid, tt.t, got, tt.want)
		}
	}

	onlyB, _ := parseSpanFilter("b", "")
	idx := newSpanIndex(spans, onlyB)
	if idx.contains(1, 150) || !idx.contains(1, 425) {
		t.Error("tag filter must select spans by tag")
	}

	events := []timedEvent{{tid: 1, offsetNanos: 150, weight: 1}, {tid: 1, offsetNanos: 300, weight: 1}, {tid: 2, offsetNanos: 10, weight: 3}}
	kept := all.filterTimed(events)
	if len(kept) != 2 || kept[0].offsetNanos != 150 || kept[1].tid != 2 {
		t.Errorf("filterTimed kept %v", kept)
	}
}

func TestTicksDurationToNanos(t *testing.T) {
	if got := ticksDurationToNanos(1_000_000_000, 1_000_000_000); got != 1e9 {
		t.Errorf("1s at 1GHz = %d", got)
	}
	if got := ticksDurationToNanos(3_000_000, 3_000_000_000); got != 1_000_000 {
		t.Errorf("1ms at 3GHz = %d", got)
	}
	if got := ticksDurationToNanos(5, 0); got != 0 {
		t.Errorf("zero frequency = %d", got)
	}
}

func TestSpansCommandSummary(t *testing.T) {
	code, stdout, stderr := runCLIForTest(t, []string{"spans", spansFixture}, nil)
	if code != 0 {
		t.Fatalf("exit %d, stderr: %s", code, stderr)
	}
	if !strings.Contains(stdout, "Span tags: 1") {
		t.Errorf("expected one tag, got:\n%s", stdout)
	}
	line := findLine(stdout, "inside")
	if line == "" {
		t.Fatalf("no row for tag 'inside':\n%s", stdout)
	}
	fields := strings.Fields(line)
	// samples share spans total max threads tag
	if fields[2] != "40" {
		t.Errorf("expected 40 spans, got %q in %q", fields[2], line)
	}
	if fields[5] != "1" {
		t.Errorf("expected 1 thread, got %q in %q", fields[5], line)
	}
	if strings.Contains(stderr, "no profiler.Span events") {
		t.Errorf("unexpected warning: %s", stderr)
	}
}

func TestSpansCommandList(t *testing.T) {
	code, stdout, _ := runCLIForTest(t, []string{"spans", spansFixture, "--list", "--top", "3"}, nil)
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(stdout, "Spans: 40, longest first") {
		t.Errorf("expected 40 spans, got:\n%s", stdout)
	}
	if !strings.Contains(stdout, "... 37 more spans") {
		t.Errorf("expected truncation notice, got:\n%s", stdout)
	}
	rows := 0
	for _, l := range strings.Split(stdout, "\n") {
		if strings.HasSuffix(strings.TrimSpace(l), " inside") || strings.HasSuffix(l, "inside") && strings.Contains(l, "Z ") {
			rows++
		}
	}
	if rows != 3 {
		t.Errorf("expected 3 listed spans, got %d:\n%s", rows, stdout)
	}
}

func TestSpansCommandFilters(t *testing.T) {
	code, stdout, _ := runCLIForTest(t, []string{"spans", spansFixture, "--span", "nomatch"}, nil)
	if code != 0 || !strings.Contains(stdout, "No spans match.") {
		t.Errorf("expected no match, exit %d:\n%s", code, stdout)
	}
	code, stdout, _ = runCLIForTest(t, []string{"spans", spansFixture, "--span-min", "1h"}, nil)
	if code != 0 || !strings.Contains(stdout, "No spans match.") {
		t.Errorf("expected no match for 1h minimum, exit %d:\n%s", code, stdout)
	}
	code, _, stderr := runCLIForTest(t, []string{"spans", "testdata/nonexistent.jfr"}, nil)
	if code == 0 {
		t.Errorf("expected failure for missing file, stderr: %s", stderr)
	}
	code, _, stderr = runCLIForTest(t, []string{"spans", "-"}, strings.NewReader("A;B 1\n"))
	if code == 0 || !strings.Contains(stderr, "requires a JFR file") {
		t.Errorf("expected JFR-only error for collapsed input, exit %d: %s", code, stderr)
	}
}

func TestSpanFilterOnHot(t *testing.T) {
	all := totalSamplesFromHot(t, []string{"hot", spansFixture, "--thread", "DestroyJavaVM"})
	inside := totalSamplesFromHot(t, []string{"hot", spansFixture, "--thread", "DestroyJavaVM", "--span", "inside"})
	if all == 0 || inside == 0 {
		t.Fatalf("no samples: all=%d inside=%d", all, inside)
	}
	ratio := float64(inside) / float64(all)
	// the program spends 40ms inside and 10ms outside each span: ~80%
	if ratio < 0.7 || ratio > 0.9 {
		t.Errorf("expected ~80%% of samples inside spans, got %.0f%% (%d of %d)", ratio*100, inside, all)
	}
	none := totalSamplesFromHot(t, []string{"hot", spansFixture, "--span", "nomatch"})
	if none != 0 {
		t.Errorf("expected 0 samples for a tag that matches nothing, got %d", none)
	}
	code, _, stderr := runCLIForTest(t, []string{"hot", "-", "--span", "inside"}, strings.NewReader("A;B 1\n"))
	if code == 0 || !strings.Contains(stderr, "require a JFR file") {
		t.Errorf("expected JFR-only error, exit %d: %s", code, stderr)
	}
}

// totalSamplesFromHot runs hot and returns the sample count of the top total-time frame,
// i.e. the root, which equals the number of samples after filtering.
func totalSamplesFromHot(t *testing.T, args []string) int {
	t.Helper()
	code, stdout, stderr := runCLIForTest(t, args, nil)
	if code != 0 {
		t.Fatalf("exit %d, stderr: %s", code, stderr)
	}
	i := strings.Index(stdout, "RANK BY TOTAL TIME")
	if i < 0 {
		// no samples after filtering: hot prints no ranking
		return 0
	}
	sec := stdout[i:]
	for _, l := range strings.Split(sec, "\n")[2:] {
		f := strings.Fields(l)
		if len(f) >= 4 {
			var n int
			if _, err := fmt.Sscan(f[len(f)-1], &n); err == nil {
				return n
			}
		}
	}
	t.Fatalf("could not find a total row in:\n%s", stdout)
	return 0
}

func findLine(s, substr string) string {
	for _, l := range strings.Split(s, "\n") {
		if strings.Contains(l, substr) {
			return l
		}
	}
	return ""
}
