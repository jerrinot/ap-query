package main

import (
	"io"
	"slices"
	"strings"
	"testing"
)

func TestCmdDiff(t *testing.T) {
	t.Parallel()
	before := makeStackFile([]stack{
		{frames: []string{"com.example.A.doWork"}, lines: []uint32{0}, count: 20, thread: "main"},
		{frames: []string{"com.example.B.process"}, lines: []uint32{0}, count: 10, thread: "main"},
		{frames: []string{"com.example.C.gone"}, lines: []uint32{0}, count: 5, thread: "main"},
	})
	after := makeStackFile([]stack{
		{frames: []string{"com.example.A.doWork"}, lines: []uint32{0}, count: 10, thread: "main"},
		{frames: []string{"com.example.B.process"}, lines: []uint32{0}, count: 30, thread: "main"},
		{frames: []string{"com.example.D.newMethod"}, lines: []uint32{0}, count: 5, thread: "main"},
	})

	out := captureOut(func(w io.Writer) {
		cmdDiff(w, before, after, 0.5, 0, false)
	})

	if !strings.Contains(out, "REGRESSION") {
		t.Error("expected REGRESSION section")
	}
	if !strings.Contains(out, "B.process") {
		t.Error("expected B.process in regression")
	}
	if !strings.Contains(out, "IMPROVEMENT") {
		t.Error("expected IMPROVEMENT section")
	}
	if !strings.Contains(out, "A.doWork") {
		t.Error("expected A.doWork in improvement")
	}
	if !strings.Contains(out, "NEW") {
		t.Error("expected NEW section")
	}
	if !strings.Contains(out, "D.newMethod") {
		t.Error("expected D.newMethod in new")
	}
	if !strings.Contains(out, "GONE") {
		t.Error("expected GONE section")
	}
	if !strings.Contains(out, "C.gone") {
		t.Error("expected C.gone in gone")
	}
}

func TestCmdDiffNoChanges(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a"}, lines: []uint32{0}, count: 10, thread: "main"},
	})

	out := captureOut(func(w io.Writer) {
		cmdDiff(w, sf, sf, 0.5, 0, false)
	})

	if !strings.Contains(out, "no significant changes") {
		t.Errorf("expected 'no significant changes', got %q", out)
	}
}

func TestSelfPcts(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"com.example.A.run"}, lines: []uint32{0}, count: 30, thread: "main"},
		{frames: []string{"com.example.B.exec"}, lines: []uint32{0}, count: 70, thread: "main"},
	})

	pcts := selfPcts(sf, false)
	if pcts["A.run"] != 30.0 {
		t.Errorf("A.run = %.1f, want 30.0", pcts["A.run"])
	}
	if pcts["B.exec"] != 70.0 {
		t.Errorf("B.exec = %.1f, want 70.0", pcts["B.exec"])
	}
}

func TestCmdDiffWithTop(t *testing.T) {
	t.Parallel()
	before := makeStackFile([]stack{
		{frames: []string{"A.a"}, lines: []uint32{0}, count: 10, thread: "main"},
		{frames: []string{"B.b"}, lines: []uint32{0}, count: 10, thread: "main"},
		{frames: []string{"C.c"}, lines: []uint32{0}, count: 10, thread: "main"},
	})
	after := makeStackFile([]stack{
		{frames: []string{"A.a"}, lines: []uint32{0}, count: 20, thread: "main"},
		{frames: []string{"B.b"}, lines: []uint32{0}, count: 25, thread: "main"},
		{frames: []string{"C.c"}, lines: []uint32{0}, count: 30, thread: "main"},
	})

	out := captureOut(func(w io.Writer) {
		cmdDiff(w, before, after, 0.1, 1, false)
	})

	if !strings.Contains(out, "REGRESSION") {
		t.Error("expected REGRESSION section")
	}
	// Count regression lines
	regrCount := 0
	inRegr := false
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "REGRESSION") {
			inRegr = true
			continue
		}
		if inRegr && strings.HasPrefix(line, "  ") {
			regrCount++
		} else {
			inRegr = false
		}
	}
	if regrCount > 1 {
		t.Errorf("expected at most 1 regression with top=1, got %d", regrCount)
	}
}

func TestCmdDiffFQN(t *testing.T) {
	t.Parallel()
	before := makeStackFile([]stack{
		{frames: []string{"com/example/A.doWork"}, lines: []uint32{0}, count: 20, thread: "main"},
		{frames: []string{"com/example/B.process"}, lines: []uint32{0}, count: 10, thread: "main"},
	})
	after := makeStackFile([]stack{
		{frames: []string{"com/example/A.doWork"}, lines: []uint32{0}, count: 10, thread: "main"},
		{frames: []string{"com/example/B.process"}, lines: []uint32{0}, count: 30, thread: "main"},
	})

	out := captureOut(func(w io.Writer) {
		cmdDiff(w, before, after, 0.1, 0, true)
	})

	if !strings.Contains(out, "com.example.A.doWork") {
		t.Errorf("expected FQN name in diff output, got %q", out)
	}
}

func TestSelfPctsFQN(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"com/example/A.run"}, lines: []uint32{0}, count: 10, thread: "main"},
	})

	pcts := selfPcts(sf, true)
	if _, ok := pcts["com.example.A.run"]; !ok {
		t.Errorf("expected FQN key, got keys: %v", pcts)
	}
}

func TestCmdDiffFiltersSmallNewGone(t *testing.T) {
	t.Parallel()
	// NEW method with tiny percentage (below minDelta) should be filtered
	before := makeStackFile([]stack{
		{frames: []string{"A.a"}, lines: []uint32{0}, count: 100, thread: "main"},
		{frames: []string{"B.b"}, lines: []uint32{0}, count: 1, thread: "main"}, // B.b=1% in before, absent in after → GONE
	})
	after := makeStackFile([]stack{
		{frames: []string{"A.a"}, lines: []uint32{0}, count: 100, thread: "main"},
		{frames: []string{"C.c"}, lines: []uint32{0}, count: 1, thread: "main"}, // C.c=1% in after, absent in before → NEW
	})

	out := captureOut(func(w io.Writer) {
		cmdDiff(w, before, after, 5.0, 0, false) // minDelta=5%: both new/gone are <5%, filtered
	})

	if !strings.Contains(out, "no significant changes") {
		t.Errorf("expected 'no significant changes' with high minDelta, got %q", out)
	}
}

func TestCmdDiffSkipsUnchangedMethods(t *testing.T) {
	t.Parallel()
	before := makeStackFile([]stack{
		{frames: []string{"Same.s"}, count: 10},
		{frames: []string{"Up.u"}, count: 5},
		{frames: []string{"Down.d"}, count: 5},
	})
	after := makeStackFile([]stack{ // twice the samples, so equal counts are not equal shares
		{frames: []string{"Same.s"}, count: 20},
		{frames: []string{"Up.u"}, count: 11},
		{frames: []string{"Down.d"}, count: 9},
	})
	tests := []struct {
		name     string
		after    *stackFile
		minDelta float64
		want     string
	}{
		{"changed, no threshold", after, 0, "REGRESSION\n  Up.u 25.0% -> 27.5% (+2.5%)\nIMPROVEMENT\n  Down.d 25.0% -> 22.5% (-2.5%)\n"},
		{"changed, below threshold", after, 3, "no significant changes\n"},
		{"same profile, no threshold", before, 0, "no significant changes\n"},
		{"same profile, negative threshold", before, -1, "no significant changes\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := captureOut(func(w io.Writer) { cmdDiff(w, before, tt.after, tt.minDelta, 0, false) })
			if got := squeezeColumns(out); got != tt.want {
				t.Errorf("got:\n%s\nwant:\n%s", got, tt.want)
			}
			if all := computeDiff(before, tt.after, tt.minDelta, 0, false).all; slices.ContainsFunc(all, func(e diffEntry) bool { return e.delta == 0 }) {
				t.Errorf("unchanged methods in all: %v", all)
			}
		})
	}
}

// squeezeColumns removes column padding but keeps the indentation.
func squeezeColumns(s string) string {
	var b strings.Builder
	for line := range strings.Lines(s) {
		body := strings.TrimLeft(line, " ")
		b.WriteString(line[:len(line)-len(body)] + strings.Join(strings.Fields(body), " ") + "\n")
	}
	return b.String()
}

func TestCmdDiffTopAllCategories(t *testing.T) {
	t.Parallel()
	// Create scenario with regressions, improvements, new, and gone
	before := makeStackFile([]stack{
		{frames: []string{"A.a"}, lines: []uint32{0}, count: 20, thread: "main"},
		{frames: []string{"B.b"}, lines: []uint32{0}, count: 20, thread: "main"},
		{frames: []string{"Gone1.g"}, lines: []uint32{0}, count: 10, thread: "main"},
		{frames: []string{"Gone2.g"}, lines: []uint32{0}, count: 10, thread: "main"},
	})
	after := makeStackFile([]stack{
		{frames: []string{"A.a"}, lines: []uint32{0}, count: 30, thread: "main"}, // regression
		{frames: []string{"B.b"}, lines: []uint32{0}, count: 10, thread: "main"}, // improvement
		{frames: []string{"New1.n"}, lines: []uint32{0}, count: 10, thread: "main"},
		{frames: []string{"New2.n"}, lines: []uint32{0}, count: 10, thread: "main"},
	})

	out := captureOut(func(w io.Writer) {
		cmdDiff(w, before, after, 0.1, 1, false) // top=1: only 1 per category
	})

	if !strings.Contains(out, "REGRESSION") {
		t.Error("expected REGRESSION")
	}
	if !strings.Contains(out, "IMPROVEMENT") {
		t.Error("expected IMPROVEMENT")
	}
	if !strings.Contains(out, "NEW") {
		t.Error("expected NEW")
	}
	if !strings.Contains(out, "GONE") {
		t.Error("expected GONE")
	}
}

func TestDiffWindowModeValidation(t *testing.T) {
	t.Parallel()
	path := jfrFixture("multi.jfr")
	tests := []struct {
		name       string
		args       []string
		wantZero   bool
		wantStdout string
		wantStderr string
	}{
		{"identical windows", []string{"diff", path, "--from", "0s", "--vs-from", "0s"}, true, "no significant changes", ""},
		{"missing vs window", []string{"diff", path, "--from", "0s"}, false, "", "requires at least one of --vs-from or --vs-to"},
		{"single file without windows", []string{"diff", path}, false, "", "requires two time windows"},
		{"two files with window flags", []string{"diff", path, path, "--from", "0s", "--vs-from", "0s"}, false, "", "can only be used with single-file diff mode"},
		{"non-JFR rejected", []string{"diff", jfrFixture("perf.collapsed"), "--from", "0s", "--vs-from", "1s"}, false, "", "single-file window diff requires a JFR file"},
		{"invalid vs range", []string{"diff", path, "--from", "0s", "--vs-from", "2s", "--vs-to", "1s"}, false, "", "--vs-to must be >= --vs-from"},
		{"empty bound", []string{"diff", path, "--from", "0s", "--vs-from=", "--vs-to", "1s"}, false, "", "--vs-from"},
		{"repeated --to", []string{"diff", path, "--from", "1s", "--to", "2s", "--vs-from", "3s", "--to", "4s"}, false, "", "--to must not be repeated"},
		{"repeated --vs-from", []string{"diff", path, "--from", "1s", "--vs-from", "2s", "--vs-from", "3s"}, false, "", "--vs-from must not be repeated"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, stdout, stderr := runCLIForTest(t, tt.args, nil)
			if (code == 0) != tt.wantZero {
				t.Fatalf("exit code = %d, wantZero=%v; stdout=%q stderr=%q", code, tt.wantZero, stdout, stderr)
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

func TestDiffBranchMisses(t *testing.T) {
	t.Parallel()
	cpuPath := jfrFixture("cpu.jfr")
	bmPath := jfrFixture("branch-misses.jfr")
	tests := []struct {
		name       string
		args       []string
		wantStdout string
		wantStderr string
	}{
		{"same file", []string{"diff", bmPath, bmPath}, "no significant changes", ""},
		{"cpu vs branch-misses warning", []string{"diff", cpuPath, bmPath}, "", "no common event"},
		{"explicit cpu", []string{"diff", cpuPath, bmPath, "-e", "cpu"}, "GONE", ""},
		{"explicit branch-misses", []string{"diff", cpuPath, bmPath, "-e", "branch-misses"}, "NEW", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, stdout, stderr := runCLIForTest(t, tt.args, nil)
			if code != 0 {
				t.Fatalf("exit code = %d; stderr=%q", code, stderr)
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

func TestSingleFileWindowDiffMatchesTwoParses(t *testing.T) {
	t.Parallel()
	path := jfrFixture("cpu.jfr")
	cases := []struct {
		name  string
		w1    durationWindow
		w2    durationWindow
		flags []string
	}{
		{
			name:  "overlapping windows",
			w1:    durationWindow{fromNanos: 0, toNanos: 3_000_000_000, specified: true},
			w2:    durationWindow{fromNanos: 1_000_000_000, toNanos: 4_000_000_000, specified: true},
			flags: []string{"--from", "0s", "--to", "3s", "--vs-from", "1s", "--vs-to", "4s"},
		},
		{
			name:  "open-ended windows",
			w1:    durationWindow{fromNanos: -1, toNanos: 2_000_000_000, specified: true},
			w2:    durationWindow{fromNanos: 2_000_000_000, toNanos: -1, specified: true},
			flags: []string{"--to", "2s", "--vs-from", "2s"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p1, err := parseJFRData(path, allEventTypes(), parseOpts{collectTimestamps: true, window: &tc.w1})
			mustNoErr(t, err)
			p2, err := parseJFRData(path, allEventTypes(), parseOpts{collectTimestamps: true, window: &tc.w2})
			mustNoErr(t, err)
			want := captureOut(func(w io.Writer) {
				cmdDiff(w, p1.stacksByEvent["cpu"], p2.stacksByEvent["cpu"], 0.5, 0, false)
			})
			got := captureAppOut(func(io appIO) {
				mustNoErr(t, runSingleFileWindowDiff(io, path, tc.w1, tc.w2, diffOpts{event: "cpu", minDelta: 0.5}))
			})
			if got != want {
				t.Errorf("single-pass diff mismatch:\ngot:\n%s\nwant:\n%s", got, want)
			}
			args := append([]string{"diff", path, "-e", "cpu"}, tc.flags...)
			code, cliOut, stderr := runCLIForTest(t, args, nil)
			if code != 0 {
				t.Fatalf("CLI diff %v failed (code %d): %s", args, code, stderr)
			}
			if cliOut != want {
				t.Errorf("CLI single-pass diff mismatch:\ngot:\n%s\nwant:\n%s", cliOut, want)
			}
		})
	}
}
