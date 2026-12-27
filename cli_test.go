package main

import (
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
)

func TestEventSelectionAfterFilter(t *testing.T) {
	t.Parallel()
	// Parse multi.jfr with a time range that may exclude some event types.
	parsed, err := parseJFRData(jfrFixture("multi.jfr"), allEventTypes(), parseOpts{
		collectTimestamps: true,
	})
	if err != nil {
		t.Fatalf("parseJFRData: %v", err)
	}
	// Should have multiple event types.
	if len(parsed.timedEvents) == 0 {
		t.Fatal("expected timed events")
	}
	// Recompute counts from timed events.
	filteredCounts := make(map[string]int)
	for et, events := range parsed.timedEvents {
		for _, e := range events {
			filteredCounts[et] += e.weight
		}
	}
	// resolveEventType should work on filtered counts.
	eventType, _ := resolveEventType("cpu", false, filteredCounts)
	if eventType == "" {
		t.Error("resolveEventType returned empty")
	}
}

func TestPerCommandHelp(t *testing.T) {
	t.Parallel()
	commands := []string{"hot", "tree", "trace", "callers", "threads", "filter", "events", "collapse", "diff", "lines", "info", "timeline"}
	for _, cmd := range commands {
		t.Run(cmd, func(t *testing.T) {
			code, stdout, _ := runCLIForTest(t, []string{cmd, "--help"}, nil)
			if code != 0 {
				t.Errorf("%s --help exit code = %d, want 0", cmd, code)
			}
			if !strings.Contains(strings.ToLower(stdout), cmd) {
				t.Errorf("%s --help output should mention '%s', got:\n%s", cmd, cmd, stdout)
			}
		})
	}
}

func TestCLIHelpAndFlagValidation(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		args       []string
		wantCode   int
		wantStdout string
		wantStderr string
	}{
		{"hot short help", []string{"hot", "-h"}, 0, "hot", ""},
		{"script help", []string{"script", "--help"}, 0, "Starlark", ""},
		{"global help", []string{"--help"}, 0, "timeline profile.jfr --compare cpu,wall", ""},
		{"unknown command help", []string{"nonexistent", "--help"}, 1, "", "unknown command"},
		{"unknown flag", []string{"hot", jfrFixture("cpu.jfr"), "--tp", "5"}, 1, "", "unknown flag"},
		{"negative --from", []string{"hot", jfrFixture("cpu.jfr"), "--from", "-1s"}, 1, "", "must not be negative"},
		{"negative --to", []string{"hot", jfrFixture("cpu.jfr"), "--to", "-500ms"}, 1, "", "must not be negative"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, stdout, stderr := runCLIForTest(t, tt.args, nil)
			if code != tt.wantCode {
				t.Fatalf("exit code = %d, want %d (stdout=%q stderr=%q)", code, tt.wantCode, stdout, stderr)
			}
			if tt.wantStdout != "" && !strings.Contains(stdout, tt.wantStdout) {
				t.Errorf("stdout missing %q:\n%s", tt.wantStdout, stdout)
			}
			if tt.wantStderr != "" && !strings.Contains(stderr, tt.wantStderr) {
				t.Errorf("stderr missing %q:\n%s", tt.wantStderr, stderr)
			}
		})
	}
}

func TestNoIdleHint(t *testing.T) {
	t.Parallel()
	const highIdle = "[main];A.main;java.lang.Thread.sleep 60\n[main];A.main;B.work 40\n"
	const lowIdle = "[main];A.main;java.lang.Thread.sleep 30\n[main];A.main;B.work 70\n"
	tests := []struct {
		name     string
		args     []string
		stdin    string
		wantHint bool
	}{
		{"wall >50% idle", []string{"hot", "--event", "wall", "-"}, highIdle, true},
		{"wall >50% with --no-idle", []string{"hot", "--event", "wall", "--no-idle", "-"}, highIdle, false},
		{"wall <50% idle", []string{"hot", "--event", "wall", "-"}, lowIdle, false},
		{"cpu jfr", []string{"hot", jfrFixture("cpu.jfr")}, "", false},
		{"lock jfr", []string{"hot", "--event", "lock", jfrFixture("lock.jfr")}, "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var in io.Reader
			if tt.stdin != "" {
				in = strings.NewReader(tt.stdin)
			}
			_, _, stderr := runCLIForTest(t, tt.args, in)
			hasHint := strings.Contains(stderr, "Hint:") && strings.Contains(stderr, "--no-idle")
			if hasHint != tt.wantHint {
				t.Errorf("hasHint = %v, want %v; stderr:\n%s", hasHint, tt.wantHint, stderr)
			}
		})
	}
}

func TestHotBranchMissesAutoSelect(t *testing.T) {
	t.Parallel()
	pctx, err := preprocessProfile(discardIO(), preprocessOpts{
		path: jfrFixture("branch-misses.jfr"),
	})
	if err != nil {
		t.Fatalf("preprocessProfile: %v", err)
	}
	if pctx.eventType != "branch-misses" {
		t.Errorf("expected auto-selected event type 'branch-misses', got %q", pctx.eventType)
	}
	if pctx.sf == nil || pctx.sf.totalSamples == 0 {
		t.Errorf("expected non-empty stackFile")
	}
}

func TestHotBranchMissesExplicit(t *testing.T) {
	t.Parallel()
	pctx, err := preprocessProfile(discardIO(), preprocessOpts{
		eventFlag: "branch-misses",
		path:      jfrFixture("branch-misses.jfr"),
	})
	if err != nil {
		t.Fatalf("preprocessProfile: %v", err)
	}
	if pctx.eventType != "branch-misses" {
		t.Errorf("expected event type 'branch-misses', got %q", pctx.eventType)
	}
	if pctx.sf == nil || pctx.sf.totalSamples == 0 {
		t.Errorf("expected non-empty stackFile")
	}
}

func TestHotBranchMissesCpuFails(t *testing.T) {
	t.Parallel()
	pctx, err := preprocessProfile(discardIO(), preprocessOpts{
		eventFlag: "cpu",
		path:      jfrFixture("branch-misses.jfr"),
	})
	if err != nil {
		t.Fatalf("preprocessProfile: %v", err)
	}
	// cpu is a known event type so it won't error, but the stackFile should be empty
	if pctx.sf.totalSamples != 0 {
		t.Errorf("expected 0 cpu samples in branch-misses.jfr, got %d", pctx.sf.totalSamples)
	}
}

func TestPreprocessBranchMissesCollapsedReject(t *testing.T) {
	t.Parallel()
	// Create a temp collapsed file
	tmp, err := os.CreateTemp("", "test-*.txt")
	if err != nil {
		t.Fatalf("create temp: %v", err)
	}
	defer os.Remove(tmp.Name())
	fmt.Fprintln(tmp, "A;B;C 10")
	tmp.Close()

	_, err = preprocessProfile(discardIO(), preprocessOpts{
		eventFlag: "branch-misses",
		path:      tmp.Name(),
	})
	if err == nil {
		t.Fatalf("expected error for unknown event on collapsed text")
	}
	if !strings.Contains(err.Error(), "unknown event type") {
		t.Errorf("expected 'unknown event type' error, got: %v", err)
	}
}

func TestPreprocessCollapsedStdinRejectsUnknownEvent(t *testing.T) {
	t.Parallel()
	// Collapsed text via stdin with an unknown event should be rejected.
	stdin := strings.NewReader("A;B;C 10\n")
	exitCode, _, stderr := runCLIForTest(t, []string{"hot", "-", "-e", "bogus"}, stdin)
	if exitCode == 0 {
		t.Fatalf("expected non-zero exit for unknown event on collapsed stdin")
	}
	if !strings.Contains(stderr, "unknown event type") {
		t.Errorf("expected 'unknown event type' error, got: %s", stderr)
	}
}

func TestPostParseValidationUnknownEvent(t *testing.T) {
	t.Parallel()
	// Requesting a non-existent perf event on a cpu.jfr should fail post-parse
	_, err := preprocessProfile(discardIO(), preprocessOpts{
		eventFlag: "cache-misses",
		path:      jfrFixture("cpu.jfr"),
	})
	if err == nil {
		t.Fatalf("expected error for 'cache-misses' on cpu.jfr")
	}
	if !strings.Contains(err.Error(), "cache-misses") || !strings.Contains(err.Error(), "not found") {
		t.Errorf("expected 'not found' error for cache-misses, got: %v", err)
	}
}

func TestHotBranchMissesExplicitWithEmptyWindow(t *testing.T) {
	t.Parallel()
	// -e branch-misses --from 1h on branch-misses.jfr: the window is empty
	// but the event exists in the file; should succeed with empty output.
	pctx, err := preprocessProfile(discardIO(), preprocessOpts{
		eventFlag: "branch-misses",
		path:      jfrFixture("branch-misses.jfr"),
		fromStr:   "1h",
	})
	if err != nil {
		t.Fatalf("expected no error for empty window, got: %v", err)
	}
	if pctx.sf.totalSamples != 0 {
		t.Errorf("expected 0 samples in empty window, got %d", pctx.sf.totalSamples)
	}
}

func TestHotCacheMissesOnCpuWithEmptyWindow(t *testing.T) {
	t.Parallel()
	// -e cache-misses --from 1h on cpu.jfr: event doesn't exist at all.
	_, err := preprocessProfile(discardIO(), preprocessOpts{
		eventFlag: "cache-misses",
		path:      jfrFixture("cpu.jfr"),
		fromStr:   "1h",
	})
	if err == nil {
		t.Fatalf("expected error for 'cache-misses' on cpu.jfr")
	}
	if !strings.Contains(err.Error(), "cache-misses") || !strings.Contains(err.Error(), "not found") {
		t.Errorf("expected 'not found' error for cache-misses, got: %v", err)
	}
}

func TestDeterministicTieBreaking(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"Root.main", "com/b/Mod.beta"}, lines: []uint32{1, 20}, count: 10, thread: "worker-b"},
		{frames: []string{"Root.main", "com/a/Mod.alpha"}, lines: []uint32{1, 10}, count: 10, thread: "worker-a"},
	})
	other := makeStackFile([]stack{
		{frames: []string{"Root.main", "com/c/Mod.gamma"}, lines: []uint32{1, 30}, count: 10, thread: "worker-c"},
		{frames: []string{"Root.main", "com/d/Mod.delta"}, lines: []uint32{1, 40}, count: 10, thread: "worker-d"},
	})

	wantHot := captureOut(func(w io.Writer) { mustNoErr(t, cmdHot(w, sf, 0, false, 0)) })
	wantTree := computeTreeString(sf, "", 4, 0)
	wantThreads := captureOut(func(w io.Writer) { cmdThreads(w, sf, 0, false) })
	wantLines := captureOut(func(w io.Writer) { mustNoErr(t, cmdLines(w, sf, "Mod", 0, false)) })
	wantDiff := captureOut(func(w io.Writer) { cmdDiff(w, sf, other, 0.5, 0, false) })

	for i := range 20 {
		if got := captureOut(func(w io.Writer) { mustNoErr(t, cmdHot(w, sf, 0, false, 0)) }); got != wantHot {
			t.Fatalf("iter %d: non-deterministic hot output", i)
		}
		if got := computeTreeString(sf, "", 4, 0); got != wantTree {
			t.Fatalf("iter %d: non-deterministic tree output", i)
		}
		if got := captureOut(func(w io.Writer) { cmdThreads(w, sf, 0, false) }); got != wantThreads {
			t.Fatalf("iter %d: non-deterministic threads output", i)
		}
		if got := captureOut(func(w io.Writer) { mustNoErr(t, cmdLines(w, sf, "Mod", 0, false)) }); got != wantLines {
			t.Fatalf("iter %d: non-deterministic lines output", i)
		}
		if got := captureOut(func(w io.Writer) { cmdDiff(w, sf, other, 0.5, 0, false) }); got != wantDiff {
			t.Fatalf("iter %d: non-deterministic diff output", i)
		}
	}
}
