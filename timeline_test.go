package main

import (
	"bytes"
	"fmt"
	"io"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestTimelineNoMatchMethod(t *testing.T) {
	t.Parallel()
	parsed := &parsedProfile{
		timedEvents: map[string][]timedEvent{
			"cpu": {
				{offsetNanos: 0, frames: []string{"A.a", "B.b"}, lines: []uint32{0, 0}, thread: "main", weight: 1},
				{offsetNanos: 1e9, frames: []string{"A.a", "C.c"}, lines: []uint32{0, 0}, thread: "main", weight: 1},
			},
		},
		spanNanos: 2e9,
		stacksByEvent: map[string]*stackFile{
			"cpu": makeStackFile([]stack{
				{frames: []string{"A.a", "B.b"}, lines: []uint32{0, 0}, count: 1, thread: "main"},
				{frames: []string{"A.a", "C.c"}, lines: []uint32{0, 0}, count: 1, thread: "main"},
			}),
		},
	}

	out := captureAppOut(func(io appIO) {
		mustNoErr(t, cmdTimeline(io, parsed, timelineOpts{eventType: "cpu", buckets: 5, method: "Nonexistent", topMethod: true}))
	})

	if !strings.Contains(out, "no stacks matching") {
		t.Errorf("expected 'no stacks matching', got:\n%s", out)
	}
}

func TestTimelineNoMatchAfterThreadFilter(t *testing.T) {
	t.Parallel()
	// Method exists in "worker" thread but not in "http" thread.
	// After thread filter, suggestions should only show methods from filtered view.
	parsed := &parsedProfile{
		timedEvents: map[string][]timedEvent{
			"cpu": {
				{offsetNanos: 0, frames: []string{"Worker.run", "Worker.process"}, lines: []uint32{0, 0}, thread: "worker-1", weight: 1},
				{offsetNanos: 1e9, frames: []string{"Http.handle", "Http.serve"}, lines: []uint32{0, 0}, thread: "http-1", weight: 1},
			},
		},
		spanNanos: 2e9,
		stacksByEvent: map[string]*stackFile{
			"cpu": makeStackFile([]stack{
				{frames: []string{"Worker.run", "Worker.process"}, lines: []uint32{0, 0}, count: 1, thread: "worker-1"},
				{frames: []string{"Http.handle", "Http.serve"}, lines: []uint32{0, 0}, count: 1, thread: "http-1"},
			}),
		},
	}

	out := captureAppOut(func(io appIO) {
		// Filter to "http" thread, search for "Worker" — should not suggest Worker.
		mustNoErr(t, cmdTimeline(io, parsed, timelineOpts{eventType: "cpu", buckets: 5, method: "Worker", topMethod: true, thread: "http"}))
	})

	if !strings.Contains(out, "no stacks matching") {
		t.Errorf("expected 'no stacks matching', got:\n%s", out)
	}
	// Suggestions should only come from filtered events (http thread).
	// Worker methods should not appear in the "similar:" line.
	if strings.Contains(out, "similar:") && strings.Contains(out, "Worker") {
		t.Errorf("should not suggest Worker methods after thread filter to 'http', got:\n%s", out)
	}

	// Positive case: typo on a method that IS in the filtered view should suggest it.
	out2 := captureAppOut(func(io appIO) {
		// Filter to "http" thread, search for "Htpp" (typo) — should suggest Http methods.
		mustNoErr(t, cmdTimeline(io, parsed, timelineOpts{eventType: "cpu", buckets: 5, method: "Htpp", topMethod: true, thread: "http"}))
	})
	if !strings.Contains(out2, "similar:") {
		t.Errorf("expected suggestions from filtered events for typo 'Htpp', got:\n%s", out2)
	}
	if !strings.Contains(out2, "Http") {
		t.Errorf("expected Http methods in suggestions, got:\n%s", out2)
	}
}

func TestFromToValidation(t *testing.T) {
	t.Parallel()
	// Test that --to < --from is detectable.
	t.Run("inverted range", func(t *testing.T) {
		from, _ := time.ParseDuration("10s")
		to, _ := time.ParseDuration("5s")
		if to >= from {
			t.Error("expected to < from")
		}
	})

	// Test invalid duration parsing.
	t.Run("invalid duration", func(t *testing.T) {
		_, err := time.ParseDuration("abc")
		if err == nil {
			t.Error("expected parse error for 'abc'")
		}
	})
}

func TestFromToFiltering(t *testing.T) {
	t.Parallel()
	// Parse cpu.jfr with full range.
	parsedFull, err := parseJFRData(jfrFixture("cpu.jfr"), singleEventType("cpu"), parseOpts{
		collectTimestamps: true,
	})
	if err != nil {
		t.Fatalf("parseJFRData full: %v", err)
	}
	fullEvents := parsedFull.timedEvents["cpu"]

	// Parse with a narrow time range (first 1 second).
	parsedFiltered, err := parseJFRData(jfrFixture("cpu.jfr"), singleEventType("cpu"), parseOpts{
		collectTimestamps: true,
		window:            &durationWindow{fromNanos: 0, toNanos: 1_000_000_000},
	})
	if err != nil {
		t.Fatalf("parseJFRData filtered: %v", err)
	}
	filteredEvents := parsedFiltered.timedEvents["cpu"]

	if len(filteredEvents) >= len(fullEvents) {
		t.Errorf("expected fewer events after filtering, full=%d filtered=%d",
			len(fullEvents), len(filteredEvents))
	}
	if len(filteredEvents) == 0 {
		t.Error("expected some events in first second")
	}

	// All filtered events should be within [0, 1s).
	for _, e := range filteredEvents {
		if e.offsetNanos < 0 || e.offsetNanos >= 1_000_000_000 {
			t.Errorf("event at %dns outside [0, 1s)", e.offsetNanos)
		}
	}
}

func TestCmdTimeline(t *testing.T) {
	t.Parallel()
	parsed, err := parseJFRData(jfrFixture("cpu.jfr"), allEventTypes(), parseOpts{
		collectTimestamps: true,
	})
	if err != nil {
		t.Fatalf("parseJFRData: %v", err)
	}
	out := captureAppOut(func(io appIO) {
		mustNoErr(t, cmdTimeline(io, parsed, timelineOpts{eventType: "cpu", buckets: 5}))
	})
	if !strings.Contains(out, "Duration:") {
		t.Error("expected Duration in header")
	}
	if !strings.Contains(out, "Buckets: 5") {
		t.Errorf("expected 5 buckets, got %q", out)
	}
	if !strings.Contains(out, "Total:") {
		t.Error("expected Total in header")
	}
	if !strings.Contains(out, "Samples") {
		t.Error("expected Samples column header")
	}
	// Should have 5 data rows.
	lines := strings.Split(strings.TrimSpace(out), "\n")
	dataLines := 0
	for _, line := range lines {
		if strings.Contains(line, "s-") && strings.Contains(line, "\u2588") {
			dataLines++
		}
	}
	// At least some data lines with bars.
	if dataLines < 3 {
		t.Errorf("expected >=3 data lines with bars, got %d", dataLines)
	}
}

func TestCmdTimelineMethod(t *testing.T) {
	t.Parallel()
	parsed, err := parseJFRData(jfrFixture("cpu.jfr"), allEventTypes(), parseOpts{
		collectTimestamps: true,
	})
	if err != nil {
		t.Fatalf("parseJFRData: %v", err)
	}
	out := captureAppOut(func(io appIO) {
		mustNoErr(t, cmdTimeline(io, parsed, timelineOpts{eventType: "cpu", buckets: 5, method: "Workload"}))
	})
	if !strings.Contains(out, "Matched:") {
		t.Errorf("expected 'Matched:' in header with --method, got %q", out)
	}
}

func TestCmdTimelineTopMethod(t *testing.T) {
	t.Parallel()
	parsed, err := parseJFRData(jfrFixture("cpu.jfr"), allEventTypes(), parseOpts{
		collectTimestamps: true,
	})
	if err != nil {
		t.Fatalf("parseJFRData: %v", err)
	}
	out := captureAppOut(func(io appIO) {
		mustNoErr(t, cmdTimeline(io, parsed, timelineOpts{eventType: "cpu", buckets: 5, topMethod: true}))
	})
	if !strings.Contains(out, "Hot Method (self)") {
		t.Error("expected 'Hot Method (self)' column header")
	}
	// Each non-zero bucket should have a method name with percentage.
	lines := strings.Split(strings.TrimSpace(out), "\n")
	for _, line := range lines {
		if strings.Contains(line, "s-") && strings.Contains(line, "\u2588") {
			if !strings.Contains(line, "%") {
				t.Errorf("expected %% in top-method line: %q", line)
			}
		}
	}
}

func TestCmdTimelineTopMethodAggregatesLeafSelfCounts(t *testing.T) {
	t.Parallel()
	parsed := &parsedProfile{
		timedEvents: map[string][]timedEvent{
			"cpu": {
				{offsetNanos: 100, stackKey: "A;X", frames: []string{"A", "X"}, lines: []uint32{0, 0}, weight: 2},
				{offsetNanos: 200, stackKey: "B;Y", frames: []string{"B", "Y"}, lines: []uint32{0, 0}, weight: 5},
				{offsetNanos: 300, stackKey: "C;Y", frames: []string{"C", "Y"}, lines: []uint32{0, 0}, weight: 3},
				{offsetNanos: 400, stackKey: "D;X", frames: []string{"D", "X"}, lines: []uint32{0, 0}, weight: 4},
			},
		},
		spanNanos: 1_000_000_000,
	}
	out := captureAppOut(func(io appIO) {
		mustNoErr(t, cmdTimeline(io, parsed, timelineOpts{eventType: "cpu", buckets: 1, topMethod: true}))
	})

	// X=6, Y=8, total=14 => Y is top at 57%.
	if !strings.Contains(out, "Y (57%)") {
		t.Fatalf("expected top method Y with 57%% share, got %q", out)
	}
}

func TestCmdTimelineHide(t *testing.T) {
	t.Parallel()
	// Stack "A;B;X" with weight 10, "A;B;Y" with weight 5.
	// Hiding X removes X from the first stack, making B the leaf.
	// B appears as leaf in 10 samples (from hidden X stack).
	// Y appears as leaf in 5 samples.
	// So B should be the hot method, not X.
	parsed := &parsedProfile{
		timedEvents: map[string][]timedEvent{
			"cpu": {
				{offsetNanos: 0, stackKey: "A;B;X", frames: []string{"A", "B", "X"}, lines: []uint32{0, 0, 0}, weight: 10},
				{offsetNanos: 0, stackKey: "A;B;Y", frames: []string{"A", "B", "Y"}, lines: []uint32{0, 0, 0}, weight: 5},
			},
		},
		spanNanos: 1_000_000_000,
	}
	hide := regexp.MustCompile("^X$")
	out := captureAppOut(func(io appIO) {
		mustNoErr(t, cmdTimeline(io, parsed, timelineOpts{eventType: "cpu", buckets: 1, topMethod: true, hide: hide}))
	})

	// Hide must not mutate parsed.timedEvents in place.
	if len(parsed.timedEvents["cpu"][0].frames) != 3 {
		t.Errorf("expected parsed.timedEvents to remain unmutated (3 frames), got %v", parsed.timedEvents["cpu"][0].frames)
	}

	// X must not appear as hot method.
	if strings.Contains(out, "X (") {
		t.Errorf("expected hidden method X to not appear as hot method, got:\n%s", out)
	}
	// B is now the leaf of the formerly X-topped stack.
	if !strings.Contains(out, "B (") {
		t.Errorf("expected B as hot method after hiding X, got:\n%s", out)
	}
}

func TestCmdTimelineZeroSpan(t *testing.T) {
	t.Parallel()
	// Single event at offset 0 — should not panic, should show 1 bucket.
	parsed := &parsedProfile{
		timedEvents: map[string][]timedEvent{
			"cpu": {{offsetNanos: 0, stackKey: "A;B", frames: []string{"A", "B"}, lines: []uint32{0, 0}, weight: 1}},
		},
		spanNanos: 0,
	}
	out := captureAppOut(func(io appIO) {
		mustNoErr(t, cmdTimeline(io, parsed, timelineOpts{eventType: "cpu"}))
	})
	if !strings.Contains(out, "Buckets: 1") {
		t.Errorf("expected 1 bucket for zero-span, got %q", out)
	}
	if !strings.Contains(out, "Total: 1") {
		t.Errorf("expected Total: 1, got %q", out)
	}
}

func TestCmdTimelineCollapsed(t *testing.T) {
	t.Parallel()
	// timeline requires JFR — verify detectFormat returns non-JFR for text paths.
	if detectFormat("-") != formatCollapsed {
		t.Error("expected detectFormat(-) = formatCollapsed")
	}
	if detectFormat("foo.txt") != formatCollapsed {
		t.Error("expected detectFormat(foo.txt) = formatCollapsed")
	}
	if detectFormat("foo.jfr") != formatJFR {
		t.Error("expected detectFormat(foo.jfr) = formatJFR")
	}
}

func TestCmdTimelineResolution(t *testing.T) {
	t.Parallel()
	parsed, err := parseJFRData(jfrFixture("cpu.jfr"), allEventTypes(), parseOpts{
		collectTimestamps: true,
	})
	if err != nil {
		t.Fatalf("parseJFRData: %v", err)
	}
	out := captureAppOut(func(io appIO) {
		mustNoErr(t, cmdTimeline(io, parsed, timelineOpts{eventType: "cpu", resolution: "1s"}))
	})
	if !strings.Contains(out, "1.0s each") {
		t.Errorf("expected '1.0s each' in header, got %q", out)
	}
}

func TestCmdTimelineFromTo(t *testing.T) {
	t.Parallel()
	parsed, err := parseJFRData(jfrFixture("cpu.jfr"), allEventTypes(), parseOpts{
		collectTimestamps: true,
		window:            &durationWindow{fromNanos: 1_000_000_000, toNanos: 3_000_000_000},
	})
	if err != nil {
		t.Fatalf("parseJFRData: %v", err)
	}
	out := captureAppOut(func(io appIO) {
		mustNoErr(t, cmdTimeline(io, parsed, timelineOpts{
			eventType: "cpu",
			buckets:   5,
			window:    &durationWindow{fromNanos: 1_000_000_000, toNanos: 3_000_000_000},
		}))
	})
	// Duration header should show the window span (2s), not full recording.
	if !strings.Contains(out, "Duration: 2.0s") {
		t.Errorf("expected 'Duration: 2.0s' in header, got %q", out)
	}
	// Time labels should start from 1.0s, not 0.0s.
	if !strings.Contains(out, "1.0s-") {
		t.Errorf("expected time labels starting at 1.0s, got %q", out)
	}
	if strings.Contains(out, " 0.0s-") {
		t.Errorf("time labels should not start at 0.0s when --from 1s, got %q", out)
	}
}

func TestCmdTimelineFromOnly(t *testing.T) {
	t.Parallel()
	parsed, err := parseJFRData(jfrFixture("cpu.jfr"), allEventTypes(), parseOpts{
		collectTimestamps: true,
		window:            &durationWindow{fromNanos: 1_000_000_000, toNanos: -1},
	})
	if err != nil {
		t.Fatalf("parseJFRData: %v", err)
	}
	out := captureAppOut(func(io appIO) {
		mustNoErr(t, cmdTimeline(io, parsed, timelineOpts{
			eventType: "cpu",
			buckets:   5,
			window:    &durationWindow{fromNanos: 1_000_000_000, toNanos: -1},
		}))
	})
	// Bucket origin should start at 1s.
	if !strings.Contains(out, "1.0s-") {
		t.Errorf("expected time labels starting at 1.0s, got %q", out)
	}
	// Duration should be (span - 1s), not the full span.
	if strings.Contains(out, " 0.0s-") {
		t.Errorf("time labels should not start at 0.0s when --from 1s, got %q", out)
	}
}

func TestFromBeyondSpanWarning(t *testing.T) {
	t.Parallel()
	path := jfrFixture("cpu.jfr")
	parsed, err := parseJFRData(path, allEventTypes(), parseOpts{
		collectTimestamps: true,
	})
	if err != nil {
		t.Fatalf("parseJFRData: %v", err)
	}

	exitCode, _, stderr := runCLIForTest(t, []string{"timeline", path, "--from", "100s"}, nil)
	if exitCode != 0 {
		t.Fatalf("exit code = %d, want 0; stderr=%q", exitCode, stderr)
	}

	want := fmt.Sprintf("warning: --from %s is beyond recording duration (%s); result will be empty",
		"100s", formatDuration(parsed.spanNanos))
	if !strings.Contains(stderr, want) {
		t.Errorf("expected warning %q, got %q", want, stderr)
	}
}

func TestToClamping(t *testing.T) {
	t.Parallel()
	path := jfrFixture("cpu.jfr")
	parsed, err := parseJFRData(path, allEventTypes(), parseOpts{
		collectTimestamps: true,
	})
	if err != nil {
		t.Fatalf("parseJFRData: %v", err)
	}

	exitCode, _, stderr := runCLIForTest(t, []string{"hot", path, "--to", "100s"}, nil)
	if exitCode != 0 {
		t.Fatalf("exit code = %d, want 0; stderr=%q", exitCode, stderr)
	}

	want := fmt.Sprintf("Window: start to %s", formatDuration(parsed.spanNanos))
	if !strings.Contains(stderr, want) {
		t.Errorf("expected clamped window %q, got %q", want, stderr)
	}
	if strings.Contains(stderr, "Window: start to 100.0s") {
		t.Errorf("expected --to to be clamped to recording duration, got %q", stderr)
	}
}

func TestTimelineRejectsNonJFR(t *testing.T) {
	t.Parallel()
	exitCode, _, stderr := runCLIForTest(t, []string{"timeline", "does-not-exist.collapsed"}, nil)
	if exitCode == 0 {
		t.Fatalf("exit code = 0, want non-zero; stderr=%q", stderr)
	}
	if !strings.Contains(stderr, "timeline requires a JFR file") {
		t.Fatalf("expected timeline-only validation error, got %q", stderr)
	}
	if strings.Contains(stderr, "no such file or directory") {
		t.Fatalf("expected rejection before openInput, got %q", stderr)
	}
}

type failOnReadReader struct{ t *testing.T }

func (r failOnReadReader) Read([]byte) (int, error) {
	r.t.Error("timeline unexpectedly read from stdin")
	return 0, io.EOF
}

func TestTimelineRejectsStdinWithoutReading(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	exitCode := runCLI([]string{"timeline", "-"}, appIO{
		in:  failOnReadReader{t: t},
		out: &stdout,
		err: &stderr,
	})
	if exitCode == 0 {
		t.Fatalf("exit code = 0, want non-zero; stderr=%q", stderr.String())
	}
	if !strings.Contains(stderr.String(), "timeline requires a JFR file") {
		t.Fatalf("expected timeline-only validation error, got %q", stderr.String())
	}
}

func TestTimelineBucketCountBound(t *testing.T) {
	t.Parallel()
	path := jfrFixture("cpu.jfr")

	exitCode, _, stderr := runCLIForTest(t, []string{"timeline", path, "--buckets", "10001"}, nil)
	if exitCode == 0 {
		t.Fatalf("exit code = 0, want non-zero; stderr=%q", stderr)
	}
	if !strings.Contains(stderr, "exceeds maximum (10000)") {
		t.Fatalf("expected max bucket validation, got %q", stderr)
	}

	parsed, err := parseJFRData(path, singleEventType("cpu"), parseOpts{
		collectTimestamps: true,
	})
	if err != nil {
		t.Fatalf("parseJFRData: %v", err)
	}
	resolutionNanos := parsed.spanNanos / 10001
	if resolutionNanos < 1 {
		resolutionNanos = 1
	}
	resolution := fmt.Sprintf("%dns", resolutionNanos)

	exitCode, _, stderr = runCLIForTest(t, []string{"timeline", path, "--resolution", resolution}, nil)
	if exitCode == 0 {
		t.Fatalf("resolution path exit code = 0, want non-zero; stderr=%q", stderr)
	}
	if !strings.Contains(stderr, "exceeds maximum (10000)") {
		t.Fatalf("expected max bucket validation for --resolution, got %q", stderr)
	}
}

func TestFromToCollapsedWarning(t *testing.T) {
	t.Parallel()
	exitCode, stdout, stderr := runCLIForTest(t, []string{"hot", "--from", "5s", "--to", "10s", "-"},
		strings.NewReader("A;B 1\n"))
	if exitCode != 0 {
		t.Fatalf("exit code = %d, want 0; stderr=%q", exitCode, stderr)
	}
	if !strings.Contains(stderr, "warning: --from/--to ignored for non-JFR input (no timestamps)") {
		t.Fatalf("expected non-JFR warning, got %q", stderr)
	}
	if strings.Contains(stderr, "Window:") {
		t.Fatalf("did not expect window echo after non-JFR warning, got %q", stderr)
	}
	if strings.TrimSpace(stdout) == "" {
		t.Fatal("expected non-empty hot output")
	}
}

func TestTimelineFromBeyondSpanClampsToZero(t *testing.T) {
	t.Parallel()
	// When --from is past the recording span without --to, bucketSpan should be 0 (single bucket).
	parsed := &parsedProfile{
		timedEvents: map[string][]timedEvent{
			"cpu": {{offsetNanos: 100_000_000_000, stackKey: "A;B", frames: []string{"A", "B"}, lines: []uint32{0, 0}, weight: 1}},
		},
		spanNanos: 5_000_000_000,
	}
	out := captureAppOut(func(io appIO) {
		mustNoErr(t, cmdTimeline(io, parsed, timelineOpts{
			eventType: "cpu",
			window:    &durationWindow{fromNanos: 100_000_000_000, toNanos: -1},
		}))
	})
	// Should produce a single bucket (zero span), not negative span confusion.
	if !strings.Contains(out, "Buckets: 1") {
		t.Errorf("expected 1 bucket for from-beyond-span, got %q", out)
	}
}

func TestTimelineFromToBothBeyondSpan(t *testing.T) {
	t.Parallel()
	// When both --from and --to are past the recording span, clamping must not
	// produce a negative span (toNanos < fromNanos). Both get clamped to spanNanos,
	// yielding a zero-width window and a single empty bucket.
	parsed := &parsedProfile{
		timedEvents: map[string][]timedEvent{
			"cpu": {},
		},
		spanNanos: 5_000_000_000,
	}
	// Simulate clamping from main.go: both values clamp to spanNanos.
	fromNanos := int64(100_000_000_000)
	toNanos := int64(200_000_000_000)
	if fromNanos >= parsed.spanNanos {
		fromNanos = parsed.spanNanos
	}
	if toNanos > parsed.spanNanos {
		toNanos = parsed.spanNanos
	}
	out := captureAppOut(func(io appIO) {
		mustNoErr(t, cmdTimeline(io, parsed, timelineOpts{
			eventType: "cpu",
			window:    &durationWindow{fromNanos: fromNanos, toNanos: toNanos},
		}))
	})
	if !strings.Contains(out, "Buckets: 1") {
		t.Errorf("expected 1 bucket for both-beyond-span, got %q", out)
	}
}

func TestCmdTimelineSubSecondResolutionLabels(t *testing.T) {
	t.Parallel()
	parsed := &parsedProfile{
		timedEvents: map[string][]timedEvent{
			"cpu": {
				{
					offsetNanos: 284_000_000_000, // 4m44.000s
					stackKey:    "A",
					frames:      []string{"A"},
					lines:       []uint32{0},
					weight:      1,
				},
			},
		},
		spanNanos: 300_000_000_000,
	}

	out := captureAppOut(func(io appIO) {
		mustNoErr(t, cmdTimeline(io, parsed, timelineOpts{
			eventType:  "cpu",
			resolution: "1ms",
			window:     &durationWindow{fromNanos: 284_000_000_000, toNanos: 284_003_000_000},
		}))
	})

	if !strings.Contains(out, "Buckets: 3 (1ms each)") {
		t.Errorf("expected millisecond bucket width in header, got %q", out)
	}
	if !strings.Contains(out, "4m44.000s-4m44.001s") {
		t.Errorf("expected millisecond precision time labels, got %q", out)
	}
}

func TestFormatDuration(t *testing.T) {
	t.Parallel()
	tests := []struct {
		nanos int64
		want  string
	}{
		{0, "0.0s"},
		{500_000_000, "0.5s"},
		{1_000_000_000, "1.0s"},
		{12_500_000_000, "12.5s"},
		{90_000_000_000, "1m30.0s"},
		{-1, "0.0s"},
	}
	for _, tt := range tests {
		got := formatDuration(tt.nanos)
		if got != tt.want {
			t.Errorf("formatDuration(%d) = %q, want %q", tt.nanos, got, tt.want)
		}
	}
}

func TestFormatBucketWidth(t *testing.T) {
	t.Parallel()
	tests := []struct {
		nanos int64
		want  string
	}{
		{0, "0.0s"},
		{1_000_000, "1ms"},
		{1_500_000, "1500us"},
		{609_352_600, "609.4ms"},
		{1_000_000_000, "1.0s"},
	}
	for _, tt := range tests {
		got := formatBucketWidth(tt.nanos)
		if got != tt.want {
			t.Errorf("formatBucketWidth(%d) = %q, want %q", tt.nanos, got, tt.want)
		}
	}
}

func TestTimeWindowEcho(t *testing.T) {
	t.Parallel()
	// --from/--to on non-timeline JFR command should echo window to stderr.
	tests := []struct {
		args []string
		want string
	}{
		{[]string{"--from", "1s", "--to", "3s"}, "Window: 1.0s to 3.0s"},
		{[]string{"--from", "1s"}, "Window: 1.0s to end"},
		{[]string{"--to", "3s"}, "Window: start to 3.0s"},
	}
	path := jfrFixture("cpu.jfr")
	for _, tt := range tests {
		args := append([]string{"hot"}, tt.args...)
		args = append(args, path)
		exitCode, _, stderr := runCLIForTest(t, args, nil)
		if exitCode != 0 {
			t.Fatalf("args=%v: exit code = %d, want 0; stderr=%q", args, exitCode, stderr)
		}
		if !strings.Contains(stderr, tt.want) {
			t.Errorf("args=%v: expected %q in stderr, got %q", args, tt.want, stderr)
		}
	}
}

func TestCmdTimelineTop(t *testing.T) {
	t.Parallel()
	parsed, err := parseJFRData(jfrFixture("cpu.jfr"), allEventTypes(), parseOpts{
		collectTimestamps: true,
	})
	if err != nil {
		t.Fatalf("parseJFRData: %v", err)
	}
	out := captureAppOut(func(io appIO) {
		mustNoErr(t, cmdTimeline(io, parsed, timelineOpts{eventType: "cpu", buckets: 10, topN: 3}))
	})
	if !strings.Contains(out, "Top: 3") {
		t.Errorf("expected 'Top: 3' in header, got:\n%s", out)
	}
	// Count data lines (lines with bars).
	lines := strings.Split(strings.TrimSpace(out), "\n")
	dataLines := 0
	for _, line := range lines {
		if strings.Contains(line, "s-") && strings.Contains(line, "\u2588") {
			dataLines++
		}
	}
	if dataLines != 3 {
		t.Errorf("expected 3 data lines with bars, got %d\nOutput:\n%s", dataLines, out)
	}
	// Verify time order: extract timestamps and confirm non-decreasing.
	var timestamps []string
	for _, line := range lines {
		if strings.Contains(line, "s-") && strings.Contains(line, "\u2588") {
			timestamps = append(timestamps, strings.Fields(line)[0])
		}
	}
	for i := 1; i < len(timestamps); i++ {
		if timestamps[i] < timestamps[i-1] {
			t.Errorf("timestamps not in order: %v", timestamps)
			break
		}
	}
}

func TestCmdTimelineTopExceedsBuckets(t *testing.T) {
	t.Parallel()
	parsed, err := parseJFRData(jfrFixture("cpu.jfr"), allEventTypes(), parseOpts{
		collectTimestamps: true,
	})
	if err != nil {
		t.Fatalf("parseJFRData: %v", err)
	}
	// --top 100 with only 5 buckets: should show all non-empty buckets.
	out := captureAppOut(func(io appIO) {
		mustNoErr(t, cmdTimeline(io, parsed, timelineOpts{eventType: "cpu", buckets: 5, topN: 100}))
	})
	lines := strings.Split(strings.TrimSpace(out), "\n")
	dataLines := 0
	for _, line := range lines {
		if strings.Contains(line, "s-") && strings.Contains(line, "\u2588") {
			dataLines++
		}
	}
	// All 5 buckets should have data in cpu.jfr, so all should show.
	if dataLines < 3 {
		t.Errorf("expected most buckets to show, got %d data lines\nOutput:\n%s", dataLines, out)
	}
	if dataLines > 5 {
		t.Errorf("expected at most 5 data lines, got %d", dataLines)
	}
}

func TestCmdTimelinePct(t *testing.T) {
	t.Parallel()
	parsed, err := parseJFRData(jfrFixture("cpu.jfr"), allEventTypes(), parseOpts{
		collectTimestamps: true,
	})
	if err != nil {
		t.Fatalf("parseJFRData: %v", err)
	}
	out := captureAppOut(func(io appIO) {
		mustNoErr(t, cmdTimeline(io, parsed, timelineOpts{eventType: "cpu", buckets: 5, method: "Workload", pct: true}))
	})
	if !strings.Contains(out, "Pct") {
		t.Errorf("expected 'Pct' column header, got:\n%s", out)
	}
	if strings.Contains(out, "Samples") {
		t.Errorf("expected no 'Samples' column header in pct mode, got:\n%s", out)
	}
	// Verify percentage values are present.
	lines := strings.Split(strings.TrimSpace(out), "\n")
	foundPct := false
	for _, line := range lines {
		if strings.Contains(line, "s-") && strings.Contains(line, "%") {
			foundPct = true
			break
		}
	}
	if !foundPct {
		t.Errorf("expected percentage values in output, got:\n%s", out)
	}
}

func TestCmdTimelinePctEmptyBucket(t *testing.T) {
	t.Parallel()
	parsed := &parsedProfile{
		timedEvents: map[string][]timedEvent{
			"cpu": {
				{offsetNanos: 100_000_000, frames: []string{"Workload.run"}, lines: []uint32{0}, weight: 4},
				{offsetNanos: 1_500_000_000, frames: []string{"Other.work"}, lines: []uint32{0}, weight: 5},
			},
		},
		spanNanos: 3_000_000_000,
	}
	// Bucket 0: 100% Workload; Bucket 1: 0% Workload (has Other); Bucket 2: completely empty (0/0 -> 0.0%).
	out := captureAppOut(func(io appIO) {
		if err := cmdTimeline(io, parsed, timelineOpts{eventType: "cpu", buckets: 3, method: "Workload", pct: true}); err != nil {
			t.Fatalf("cmdTimeline: %v", err)
		}
	})
	if strings.Contains(out, "NaN") || strings.Contains(out, "Inf") {
		t.Errorf("unexpected NaN/Inf in output:\n%s", out)
	}
	if !strings.Contains(out, "100.0%") {
		t.Errorf("expected 100.0%% for bucket 0, got:\n%s", out)
	}
	if strings.Count(out, "0.0%") < 2 {
		t.Errorf("expected 0.0%% for non-matching and empty buckets, got:\n%s", out)
	}
}

func TestCmdTimelinePctRequiresMethod(t *testing.T) {
	t.Parallel()
	path := jfrFixture("cpu.jfr")
	exitCode, _, stderr := runCLIForTest(t, []string{"timeline", path, "--pct"}, nil)
	if exitCode == 0 {
		t.Errorf("expected non-zero exit code, got 0")
	}
	if !strings.Contains(stderr, "--pct requires --method") {
		t.Errorf("expected '--pct requires --method' in stderr, got:\n%s", stderr)
	}
}

func TestCmdTimelinePctFlagBeforeFile(t *testing.T) {
	t.Parallel()
	// --pct before the file must not swallow the file path as a flag value.
	path := jfrFixture("cpu.jfr")
	exitCode, _, stderr := runCLIForTest(t, []string{"timeline", "--pct", "--method", "Workload", path}, nil)
	if exitCode != 0 {
		t.Errorf("expected exit code 0, got %d; stderr:\n%s", exitCode, stderr)
	}
}

func TestCmdTimelineTopWithPct(t *testing.T) {
	t.Parallel()
	parsed, err := parseJFRData(jfrFixture("cpu.jfr"), allEventTypes(), parseOpts{
		collectTimestamps: true,
	})
	if err != nil {
		t.Fatalf("parseJFRData: %v", err)
	}
	out := captureAppOut(func(io appIO) {
		mustNoErr(t, cmdTimeline(io, parsed, timelineOpts{eventType: "cpu", buckets: 10, method: "Workload", topN: 3, pct: true}))
	})
	if !strings.Contains(out, "Top: 3") {
		t.Errorf("expected 'Top: 3' in header, got:\n%s", out)
	}
	if !strings.Contains(out, "Pct") {
		t.Errorf("expected 'Pct' column header, got:\n%s", out)
	}
	// Count data lines: should be exactly 3.
	lines := strings.Split(strings.TrimSpace(out), "\n")
	dataLines := 0
	for _, line := range lines {
		if strings.Contains(line, "s-") && strings.Contains(line, "%") {
			dataLines++
		}
	}
	if dataLines != 3 {
		t.Errorf("expected 3 data lines, got %d\nOutput:\n%s", dataLines, out)
	}
}

func TestParseTimelineCompare(t *testing.T) {
	t.Parallel()
	tests := []struct {
		input      string
		left       string
		right      string
		enabled    bool
		wantErrSub string
	}{
		{input: "", enabled: false},
		{input: "cpu,wall", left: "cpu", right: "wall", enabled: true},
		{input: "CPU, wall", left: "cpu", right: "wall", enabled: true},
		{input: "wall,cpu", left: "cpu", right: "wall", enabled: true},
		{input: "cpu", wantErrSub: "expected cpu,wall or wall,cpu"},
	}
	for _, tt := range tests {
		left, right, enabled, err := parseTimelineCompare(tt.input)
		if tt.wantErrSub != "" {
			if err == nil {
				t.Fatalf("parseTimelineCompare(%q): expected error", tt.input)
			}
			if !strings.Contains(err.Error(), tt.wantErrSub) {
				t.Fatalf("parseTimelineCompare(%q): expected error containing %q, got %q", tt.input, tt.wantErrSub, err.Error())
			}
			continue
		}
		if err != nil {
			t.Fatalf("parseTimelineCompare(%q): %v", tt.input, err)
		}
		if enabled != tt.enabled || left != tt.left || right != tt.right {
			t.Fatalf("parseTimelineCompare(%q) = (%q,%q,%v), want (%q,%q,%v)",
				tt.input, left, right, enabled, tt.left, tt.right, tt.enabled)
		}
	}
}

func TestCmdTimelineCompare(t *testing.T) {
	t.Parallel()
	parsed, err := parseJFRData(jfrFixture("multi.jfr"), allEventTypes(), parseOpts{
		collectTimestamps: true,
	})
	if err != nil {
		t.Fatalf("parseJFRData: %v", err)
	}
	out := captureAppOut(func(io appIO) {
		if err := cmdTimelineCompare(io, parsed, timelineCompareOpts{leftEvent: "cpu", rightEvent: "wall", buckets: 8, thread: "worker"}); err != nil {
			t.Fatalf("cmdTimelineCompare: %v", err)
		}
	})
	if !strings.Contains(out, "Compare: cpu/wall") {
		t.Fatalf("expected compare header, got:\n%s", out)
	}
	if !strings.Contains(out, "CPU/WALL") {
		t.Fatalf("expected ratio column, got:\n%s", out)
	}
	if !strings.Contains(out, "3.29") {
		t.Fatalf("expected ratio values in output, got:\n%s", out)
	}
}

func TestCmdTimelineCompareRatioNA(t *testing.T) {
	t.Parallel()
	parsed := &parsedProfile{
		eventCounts: map[string]int{"cpu": 1, "wall": 1},
		timedEvents: map[string][]timedEvent{
			"cpu":  {},
			"wall": {},
		},
		spanNanos: 1_000_000_000,
	}
	out := captureAppOut(func(io appIO) {
		if err := cmdTimelineCompare(io, parsed, timelineCompareOpts{leftEvent: "cpu", rightEvent: "wall", buckets: 1}); err != nil {
			t.Fatalf("cmdTimelineCompare: %v", err)
		}
	})
	if !strings.Contains(out, "n/a") {
		t.Fatalf("expected n/a ratio for empty bucket, got:\n%s", out)
	}
	if strings.Contains(out, "0.00") {
		t.Fatalf("expected no 0.00 ratio for undefined buckets, got:\n%s", out)
	}
}

func TestCmdTimelineCompareMissingWall(t *testing.T) {
	t.Parallel()
	parsed, err := parseJFRData(jfrFixture("cpu.jfr"), allEventTypes(), parseOpts{
		collectTimestamps: true,
	})
	if err != nil {
		t.Fatalf("parseJFRData: %v", err)
	}
	err = cmdTimelineCompare(discardIO(), parsed, timelineCompareOpts{leftEvent: "cpu", rightEvent: "wall", buckets: 5})
	if err == nil {
		t.Fatal("expected error when wall event is missing")
	}
	if !strings.Contains(err.Error(), "requires cpu and wall events") {
		t.Fatalf("expected missing-event error, got %q", err.Error())
	}
}

func TestTimelineCompareFlagConflicts(t *testing.T) {
	t.Parallel()
	path := jfrFixture("multi.jfr")
	tests := []struct {
		name   string
		args   []string
		errSub string
	}{
		{
			name:   "event",
			args:   []string{"timeline", path, "--compare", "cpu,wall", "--event", "cpu"},
			errSub: "--event cannot be used with --compare",
		},
		{
			name:   "method",
			args:   []string{"timeline", path, "--compare", "cpu,wall", "--method", "Workload"},
			errSub: "--method cannot be used with --compare",
		},
		{
			name:   "pct",
			args:   []string{"timeline", path, "--compare", "cpu,wall", "--pct"},
			errSub: "--pct cannot be used with --compare",
		},
		{
			name:   "hide",
			args:   []string{"timeline", path, "--compare", "cpu,wall", "--hide", "Workload"},
			errSub: "--hide cannot be used with --compare",
		},
		{
			name:   "top",
			args:   []string{"timeline", path, "--compare", "cpu,wall", "--top", "3"},
			errSub: "--top cannot be used with --compare",
		},
		{
			name:   "no-top-method",
			args:   []string{"timeline", path, "--compare", "cpu,wall", "--no-top-method"},
			errSub: "--no-top-method cannot be used with --compare",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, _, stderr := runCLIForTest(t, tt.args, nil)
			if code == 0 {
				t.Fatalf("expected non-zero exit code for %s conflict", tt.name)
			}
			if !strings.Contains(stderr, tt.errSub) {
				t.Fatalf("expected stderr to contain %q, got:\n%s", tt.errSub, stderr)
			}
		})
	}
}

func TestTimelineCompareCLI(t *testing.T) {
	t.Parallel()
	path := jfrFixture("multi.jfr")
	code, stdout, stderr := runCLIForTest(t, []string{"timeline", path, "--compare", "cpu,wall", "--thread", "worker", "--buckets", "8"}, nil)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr=%q", code, stderr)
	}
	if !strings.Contains(stdout, "Compare: cpu/wall") {
		t.Fatalf("expected compare header, got:\n%s", stdout)
	}
	if !strings.Contains(stdout, "CPU/WALL") {
		t.Fatalf("expected ratio column, got:\n%s", stdout)
	}
}

func TestTimelineCompareCLIReversedOrder(t *testing.T) {
	t.Parallel()
	path := jfrFixture("multi.jfr")
	code, stdout, stderr := runCLIForTest(t, []string{"timeline", path, "--compare", "wall,cpu", "--thread", "worker", "--buckets", "4"}, nil)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr=%q", code, stderr)
	}
	if !strings.Contains(stdout, "Compare: cpu/wall") {
		t.Fatalf("expected normalized compare header, got:\n%s", stdout)
	}
}

func TestTimelineHelpMentionsCompareConflicts(t *testing.T) {
	t.Parallel()
	code, stdout, _ := runCLIForTest(t, []string{"timeline", "--help"}, nil)
	if code != 0 {
		t.Fatalf("timeline --help exit code = %d, want 0", code)
	}
	if !strings.Contains(stdout, "--compare") || !strings.Contains(stdout, "incompatible with") {
		t.Fatalf("expected compare conflict guidance in timeline help, got:\n%s", stdout)
	}
}

func TestBucketsResolutionConflict(t *testing.T) {
	t.Parallel()
	code, _, stderr := runCLIForTest(t, []string{"timeline", jfrFixture("cpu.jfr"), "--buckets", "10", "--resolution", "1s"}, nil)
	if code == 0 {
		t.Error("expected non-zero exit for --buckets + --resolution")
	}
	if !strings.Contains(stderr, "mutually exclusive") {
		t.Errorf("expected 'mutually exclusive' in stderr, got:\n%s", stderr)
	}
}
