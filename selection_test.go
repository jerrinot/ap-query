package main

import (
	"fmt"
	"strings"
	"testing"
)

// An explicitly requested event that is not in the recording used to print "no
// samples" and exit 0 for cpu, wall, alloc and lock.
func TestExplicitEventMustExist(t *testing.T) {
	t.Parallel()
	cpu := jfrFixture("cpu.jfr")
	const missing = `event "wall" not found in testdata/cpu.jfr (available: cpu)`
	tests := []struct {
		args []string
		want string
	}{
		{[]string{"hot", cpu}, missing},
		{[]string{"tree", cpu}, missing},
		{[]string{"trace", cpu, "-m", "Workload"}, missing},
		{[]string{"callers", cpu, "-m", "Workload"}, missing},
		{[]string{"lines", cpu, "-m", "Workload"}, missing},
		{[]string{"filter", cpu, "-m", "Workload"}, missing},
		{[]string{"threads", cpu}, missing},
		{[]string{"collapse", cpu}, missing},
		{[]string{"info", cpu}, missing},
		{[]string{"timeline", cpu}, missing},
		{[]string{"spans", cpu}, missing},
		{[]string{"hot", cpu, "--from", "1h"}, missing},
		{[]string{"diff", cpu, "--to", "1s", "--vs-from", "1s"}, missing},
		{[]string{"diff", cpu, jfrFixture("perf.collapsed")}, missing},
		{[]string{"diff", cpu, jfrFixture("alloc.jfr")}, `event "wall" not found in testdata/cpu.jfr or testdata/alloc.jfr (available: alloc, cpu)`},
		{[]string{"hot", pprofAllocFixture}, `event "wall" not found in testdata/alloc.pb.gz (available: alloc)`},
		{[]string{"hot", "testdata/user-events-only.jfr"}, "(no sample events)"},
	}
	for _, tt := range tests {
		t.Run(strings.Join(tt.args, " "), func(t *testing.T) {
			code, stdout, stderr := runCLIForTest(t, append(tt.args, "--event", "wall"), nil)
			if code != 1 || stdout != "" || !strings.Contains(stderr, tt.want) {
				t.Errorf("exit %d, stdout %q, stderr %q, want %q", code, stdout, stderr, tt.want)
			}
		})
	}
	stderr := runScriptExpectCode(t, `open("testdata/cpu.jfr", event="wall")`, 2)
	if !strings.Contains(stderr, missing) {
		t.Errorf("script: %q", stderr)
	}
}

func TestExplicitEventOnCollapsedText(t *testing.T) {
	t.Parallel()
	// The text does not say which event it holds, so known names pass.
	for event, wantCode := range map[string]int{"wall": 0, "cpu": 0, "cache-misses": 1} {
		code, _, stderr := runCLIForTest(t, []string{"hot", "-", "-e", event}, strings.NewReader("A;B 1\n"))
		if code != wantCode || wantCode != 0 && !strings.Contains(stderr, "unknown event type") {
			t.Errorf("%s: exit %d, stderr %q", event, code, stderr)
		}
	}
}

// An empty result must say what emptied it.
func TestNoSamplesNamesTheFilter(t *testing.T) {
	t.Parallel()
	const cpuSamples = 1980 // in cpu.jfr
	filters := []struct {
		flags []string
		want  string
	}{
		{[]string{"-t", "nosuchthread"}, fmt.Sprintf("no samples: all %d samples removed by --thread nosuchthread", cpuSamples)},
		{[]string{"-t", "no such"}, fmt.Sprintf(`no samples: all %d samples removed by --thread "no such"`, cpuSamples)},
		{[]string{"--from", "1h"}, fmt.Sprintf("no samples: all %d cpu samples removed by --from 1h", cpuSamples)},
		{[]string{"--from", "0s", "--to", "0s"}, fmt.Sprintf("no samples: all %d cpu samples removed by --from 0s --to 0s", cpuSamples)},
		{[]string{"--span", "x", "--span-min", "1s"}, fmt.Sprintf("no samples: all %d cpu samples removed by --span x --span-min 1s", cpuSamples)},
	}
	commands := [][]string{
		{"hot"}, {"tree"}, {"threads"}, {"threads", "--group"}, {"timeline"},
		{"trace", "-m", "Workload"}, {"callers", "-m", "Workload"}, {"lines", "-m", "Workload"}, {"filter", "-m", "Workload"},
	}
	for _, f := range filters {
		for _, cmd := range commands {
			args := append(append([]string{}, cmd...), append(f.flags, jfrFixture("cpu.jfr"))...)
			t.Run(strings.Join(args, " "), func(t *testing.T) {
				code, stdout, stderr := runCLIForTest(t, args, nil)
				if code != 0 || strings.TrimSpace(stdout) != f.want {
					t.Errorf("exit %d, stdout %q, want %q (stderr %q)", code, stdout, f.want, stderr)
				}
			})
		}
		args := append([]string{"info", jfrFixture("cpu.jfr")}, f.flags...)
		_, stdout, _ := runCLIForTest(t, args, nil)
		if want := "Total samples: 0 (" + strings.TrimPrefix(f.want, "no samples: ") + ")"; !strings.Contains(stdout, want) {
			t.Errorf("%v: want %q, got:\n%s", args, want, stdout)
		}
	}
}

func TestNoSamplesOtherReasons(t *testing.T) {
	t.Parallel()
	const idle = "[main];A.main;java.lang.Thread.sleep 60\n"
	tests := []struct {
		name  string
		args  []string
		stdin string
		want  string
	}{
		{"idle", []string{"hot", "-", "--no-idle"}, idle, "no samples: all 60 samples removed by --no-idle"},
		{"thread before idle", []string{"hot", "-", "--no-idle", "-t", "x"}, idle, "no samples: all 60 samples removed by --thread x"},
		{"idle after thread", []string{"hot", "-", "--no-idle", "-t", "main"}, idle, "no samples: all 60 samples removed by --no-idle"},
		{"empty stdin", []string{"hot", "-"}, "", "no samples: stdin has no stacks"},
		{"empty stdin with filter", []string{"hot", "-", "-t", "x"}, "", "no samples: stdin has no stacks"},
		{"user events only", []string{"hot", "testdata/user-events-only.jfr"}, "", "no samples: testdata/user-events-only.jfr has no sample events"},
		{"during", []string{"hot", userFixture, "--during", "demo.write", "--where", "table=no such"}, "", `cpu samples removed by --during demo.write --where "table=no such"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, stdout, stderr := runCLIForTest(t, tt.args, strings.NewReader(tt.stdin))
			if code != 0 || !strings.Contains(stdout, tt.want) {
				t.Errorf("exit %d, stdout %q, want %q (stderr %q)", code, stdout, tt.want, stderr)
			}
		})
	}
}

func TestSamplesWithoutStacksAreExplained(t *testing.T) {
	t.Parallel()
	rec := &recording{name: "x.jfr", parsed: &parsedProfile{eventCounts: map[string]int{"cpu": 7}}}
	if got := rec.whyEmpty("cpu", ""); got != "none of the 7 cpu samples has a stack trace" {
		t.Error(got)
	}
}

// collapse feeds other tools, so its stdout stays empty.
func TestCollapseWithoutSamples(t *testing.T) {
	t.Parallel()
	code, stdout, stderr := runCLIForTest(t, []string{"collapse", jfrFixture("cpu.jfr"), "-t", "nosuchthread"}, nil)
	if code != 0 || stdout != "" || !strings.Contains(stderr, "no samples: all 1980 samples removed by --thread nosuchthread") {
		t.Errorf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}

// A CI gate that measured nothing used to pass.
func TestAssertBelowNeedsSamples(t *testing.T) {
	t.Parallel()
	cpu := jfrFixture("cpu.jfr")
	tests := []struct {
		name     string
		args     []string
		wantCode int
		wantErr  string
	}{
		{"passes", []string{cpu}, 0, ""},
		{"thread typo", []string{cpu, "-t", "nosuchthread"}, 1, "ASSERT FAILED: no samples: all 1980 samples removed by --thread nosuchthread"},
		{"window past the end", []string{cpu, "--from", "1h"}, 1, "ASSERT FAILED: no samples: all 1980 cpu samples removed by --from 1h"},
		{"missing event", []string{cpu, "-e", "alloc"}, 1, `event "alloc" not found`},
		{"empty stdin", []string{"-"}, 1, "ASSERT FAILED: no samples: stdin has no stacks"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, _, stderr := runCLIForTest(t, append([]string{"hot", "--assert-below", "99"}, tt.args...), nil)
			if code != tt.wantCode || !strings.Contains(stderr, tt.wantErr) {
				t.Errorf("exit %d, stderr %q, want %d %q", code, stderr, tt.wantCode, tt.wantErr)
			}
		})
	}
}

// Without --event, a time window must not switch to another event: two windows
// of one recording would silently compare cpu with wall.
func TestDefaultEventIgnoresTimeWindow(t *testing.T) {
	t.Parallel()
	path := jfrFixture("multi.jfr")
	parsed, err := parseJFRData(path, allEventTypes(), parseOpts{collectTimestamps: true})
	mustNoErr(t, err)
	cpuAt := make(map[int64]bool)
	for _, e := range parsed.timedEvents["cpu"] {
		cpuAt[e.offsetNanos] = true
	}
	at := int64(-1)
	for _, e := range parsed.timedEvents["wall"] {
		if !cpuAt[e.offsetNanos] {
			at = e.offsetNanos
			break
		}
	}
	if at < 0 {
		t.Fatal("fixture has no wall sample apart from cpu samples")
	}
	from, to := fmt.Sprintf("%dns", at), fmt.Sprintf("%dns", at+1)

	code, stdout, stderr := runCLIForTest(t, []string{"hot", path, "--from", from, "--to", to}, nil)
	if code != 0 || !strings.Contains(stdout, "cpu samples removed by --from") || !strings.Contains(stderr, "Also available: wall") {
		t.Errorf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	out := mustRunScript(t, fmt.Sprintf(`p = open(%q, start=%q, end=%q); print(p.event, p.samples)`, path, from, to))
	if out != "cpu 0\n" {
		t.Errorf("script: %q", out)
	}
}

// Text and pprof have no timestamps. Scripts used to ignore start/end for text
// and return the whole profile.
func TestTimeWindowNeedsJFR(t *testing.T) {
	t.Parallel()
	for _, path := range []string{jfrFixture("perf.collapsed"), pprofCPUFixture} {
		for _, bound := range []string{"start", "end"} {
			stderr := runScriptExpectCode(t, fmt.Sprintf(`open(%q, %s="5s")`, path, bound), 2)
			if !strings.Contains(stderr, "start/end require a JFR file") {
				t.Errorf("%s %s: %q", path, bound, stderr)
			}
		}
		code, stdout, stderr := runCLIForTest(t, []string{"tree", path, "--to", "5s"}, nil)
		if code != 1 || stdout != "" || !strings.Contains(stderr, "--from/--to require a JFR file") {
			t.Errorf("%s: exit %d, stdout %q, stderr %q", path, code, stdout, stderr)
		}
	}
}

func TestScriptWarnsAboutWindowPastTheEnd(t *testing.T) {
	t.Parallel()
	code, stdout, stderr := runScriptCapture(`print(open("testdata/cpu.jfr", start="1h").samples)`, "", nil, testTimeout, nil)
	if code != 0 || stdout != "0\n" || !strings.Contains(stderr, "warning: start 1h is beyond recording duration (5.0s)") {
		t.Errorf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}

func TestDiffWithoutSamples(t *testing.T) {
	t.Parallel()
	cpu, wall := jfrFixture("cpu.jfr"), jfrFixture("wall.jfr")
	tests := []struct {
		name       string
		args       []string
		wantStdout string
		wantStderr string
	}{
		{"both by thread", []string{cpu, cpu, "-t", "nosuch"}, "no samples: all 1980 samples of testdata/cpu.jfr removed by --thread nosuch; ", ""},
		{"both windows", []string{cpu, "--from", "1h", "--vs-from", "2h"}, "no samples: the --from/--to window has no cpu samples; the --vs-from/--vs-to window has no cpu samples", ""},
		{"after", []string{cpu, wall, "-e", "cpu"}, "GONE\n", "warning: testdata/wall.jfr has no cpu samples, so everything is listed as GONE"},
		{"before", []string{wall, cpu, "-e", "cpu"}, "NEW\n", "warning: testdata/wall.jfr has no cpu samples, so everything is listed as NEW"},
		{"unchanged", []string{cpu, cpu}, "no significant changes\n", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, stdout, stderr := runCLIForTest(t, append([]string{"diff"}, tt.args...), nil)
			if code != 0 || !strings.HasPrefix(stdout, tt.wantStdout) || !strings.Contains(stderr, tt.wantStderr) {
				t.Errorf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
			}
			if tt.wantStderr == "" && strings.Contains(stderr, "warning") {
				t.Errorf("unexpected warning: %q", stderr)
			}
		})
	}
}
