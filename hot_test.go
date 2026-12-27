package main

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"testing"
)

func TestComputeHot(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "B.b", "C.c"}, lines: []uint32{0, 0, 0}, count: 10, thread: "main"},
		{frames: []string{"A.a", "B.b"}, lines: []uint32{0, 0}, count: 5, thread: "main"},
		{frames: []string{"A.a", "D.d"}, lines: []uint32{0, 0}, count: 3, thread: "main"},
	})

	ranked := computeHot(sf, false)
	if len(ranked) == 0 {
		t.Fatal("computeHot returned empty")
	}

	// Self counts: C.c=10, B.b=5, D.d=3; A.a has selfCount=0 (never a leaf)
	if ranked[0].name != "C.c" || ranked[0].selfCount != 10 {
		t.Errorf("expected C.c with self=10 at top, got %s with self=%d", ranked[0].name, ranked[0].selfCount)
	}
	if ranked[1].name != "B.b" || ranked[1].selfCount != 5 {
		t.Errorf("expected B.b with self=5 at #2, got %s with self=%d", ranked[1].name, ranked[1].selfCount)
	}

	// Total counts: A.a=18 (all), B.b=15 (10+5), C.c=10, D.d=3
	found := make(map[string]hotEntry)
	for _, e := range ranked {
		found[e.name] = e
	}

	if e, ok := found["A.a"]; !ok {
		t.Error("A.a missing from results (should appear as total-only entry)")
	} else {
		if e.selfCount != 0 {
			t.Errorf("A.a selfCount=%d, want 0", e.selfCount)
		}
		if e.totalCount != 18 {
			t.Errorf("A.a totalCount=%d, want 18", e.totalCount)
		}
	}
	if e, ok := found["B.b"]; ok {
		if e.totalCount != 15 {
			t.Errorf("B.b total=%d, want 15", e.totalCount)
		}
	}
}

func TestCmdHotDualOutput(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "B.b", "C.c"}, lines: []uint32{0, 0, 0}, count: 10, thread: "main"},
		{frames: []string{"A.a", "B.b"}, lines: []uint32{0, 0}, count: 5, thread: "main"},
		{frames: []string{"A.a", "D.d"}, lines: []uint32{0, 0}, count: 3, thread: "main"},
	})

	out := captureOut(func(w io.Writer) {
		mustNoErr(t, cmdHot(w, sf, 0, false, 0))
	})

	if !strings.Contains(out, "=== RANK BY SELF TIME ===") {
		t.Fatal("expected self-time section header")
	}
	if !strings.Contains(out, "=== RANK BY TOTAL TIME ===") {
		t.Fatal("expected total-time section header")
	}

	// Total-time section should have A.a first (total=18)
	totalIdx := strings.Index(out, "=== RANK BY TOTAL TIME ===")
	totalSection := out[totalIdx:]
	lines := strings.Split(strings.TrimSpace(totalSection), "\n")
	// lines[0] = header, lines[1] = column header, lines[2] = first data row
	if len(lines) < 3 {
		t.Fatalf("expected at least 3 lines in total section, got %d", len(lines))
	}
	if !strings.Contains(lines[2], "A.a") {
		t.Errorf("expected A.a first in total-time section, got %q", lines[2])
	}

	// SAMPLES column in total-time section must reflect totalCount, not selfCount.
	// A.a is a pure dispatcher (selfCount=0, totalCount=18) — its SAMPLES must be 18.
	if !strings.Contains(lines[2], "18") {
		t.Errorf("expected A.a to show 18 samples in total-time section, got %q", lines[2])
	}
	// Self-time section: A.a should show 0 samples (selfCount=0)
	selfIdx := strings.Index(out, "=== RANK BY SELF TIME ===")
	selfSection := out[selfIdx:totalIdx]
	if !strings.Contains(selfSection, "A.a") {
		t.Error("expected A.a in self-time section")
	}
	for _, line := range strings.Split(selfSection, "\n") {
		if strings.Contains(line, "A.a") {
			// Should end with 0 samples
			fields := strings.Fields(line)
			last := fields[len(fields)-1]
			if last != "0" {
				t.Errorf("expected A.a to show 0 samples in self-time section, got %q", last)
			}
			break
		}
	}
}

func TestComputeHotEmpty(t *testing.T) {
	t.Parallel()
	sf := makeStackFile(nil)
	ranked := computeHot(sf, false)
	if ranked != nil {
		t.Errorf("expected nil for empty stackFile, got %v", ranked)
	}
}

func TestComputeThreads(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a"}, lines: []uint32{0}, count: 10, thread: "main"},
		{frames: []string{"B.b"}, lines: []uint32{0}, count: 5, thread: "worker-1"},
		{frames: []string{"C.c"}, lines: []uint32{0}, count: 3, thread: "main"},
		{frames: []string{"D.d"}, lines: []uint32{0}, count: 2, thread: ""},
	})

	ranked, noThread, hasThread := computeThreads(sf)
	if !hasThread {
		t.Fatal("expected hasThread=true")
	}
	if noThread != 2 {
		t.Errorf("noThread=%d, want 2", noThread)
	}
	if len(ranked) != 2 {
		t.Fatalf("expected 2 threads, got %d", len(ranked))
	}
	if ranked[0].name != "main" || ranked[0].samples != 13 {
		t.Errorf("expected main=13 at top, got %s=%d", ranked[0].name, ranked[0].samples)
	}
	if ranked[1].name != "worker-1" || ranked[1].samples != 5 {
		t.Errorf("expected worker-1=5 at #2, got %s=%d", ranked[1].name, ranked[1].samples)
	}
}

func TestComputeThreadsNoThreadInfo(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a"}, lines: []uint32{0}, count: 10, thread: ""},
	})

	_, _, hasThread := computeThreads(sf)
	if hasThread {
		t.Error("expected hasThread=false")
	}
}

func TestCmdCollapse(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "B.b", "C.c"}, lines: []uint32{0, 0, 0}, count: 10, thread: "main"},
		{frames: []string{"X.x", "Y.y"}, lines: []uint32{0, 0}, count: 3, thread: ""},
	})

	out := captureOut(func(w io.Writer) {
		cmdCollapse(w, sf)
	})

	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 lines, got %d: %q", len(lines), out)
	}

	// Check thread prefix on first line
	if !strings.HasPrefix(lines[0], "[main];") {
		t.Errorf("expected [main] prefix, got %q", lines[0])
	}
	if !strings.HasSuffix(lines[0], " 10") {
		t.Errorf("expected count 10, got %q", lines[0])
	}
	if !strings.Contains(lines[0], "A.a;B.b;C.c") {
		t.Errorf("expected frames A.a;B.b;C.c, got %q", lines[0])
	}

	// No thread prefix on second line
	if strings.HasPrefix(lines[1], "[") {
		t.Errorf("expected no thread prefix, got %q", lines[1])
	}
	if !strings.HasSuffix(lines[1], " 3") {
		t.Errorf("expected count 3, got %q", lines[1])
	}
}

func TestCmdLines(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "com.example.B.process"}, lines: []uint32{10, 42}, count: 5, thread: "main"},
		{frames: []string{"A.a", "com.example.B.process"}, lines: []uint32{10, 99}, count: 3, thread: "main"},
		{frames: []string{"A.a", "com.example.B.process"}, lines: []uint32{10, 42}, count: 2, thread: "worker"},
	})

	out := captureOut(func(w io.Writer) {
		mustNoErr(t, cmdLines(w, sf, "B.process", 0, false))
	})

	if !strings.Contains(out, "SOURCE:LINE") {
		t.Error("expected header")
	}
	if !strings.Contains(out, "B.process:42") {
		t.Errorf("expected B.process:42, got %q", out)
	}
	if !strings.Contains(out, "B.process:99") {
		t.Errorf("expected B.process:99, got %q", out)
	}

	// Line 42 should have count 7 (5+2), line 99 should have count 3
	lines := strings.Split(strings.TrimSpace(out), "\n")
	// First data line (after header) should be line 42 with 7 samples
	if len(lines) < 2 {
		t.Fatalf("expected at least 2 lines, got %d", len(lines))
	}
	if !strings.Contains(lines[1], "B.process:42") {
		t.Errorf("expected B.process:42 first (highest count), got %q", lines[1])
	}
}

func TestCmdLinesNoMatch(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "B.b"}, lines: []uint32{10, 20}, count: 5, thread: "main"},
	})

	out := captureOut(func(w io.Writer) {
		mustNoErr(t, cmdLines(w, sf, "Nonexistent", 0, false))
	})

	if !strings.Contains(out, "no stacks matching") {
		t.Errorf("expected 'no stacks matching', got %q", out)
	}
}

func TestCmdInfo(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "B.b"}, lines: []uint32{0, 0}, count: 10, thread: "main"},
		{frames: []string{"C.c"}, lines: []uint32{0}, count: 5, thread: "worker"},
	})

	out := captureOut(func(w io.Writer) {
		cmdInfo(w, sf, infoOpts{eventType: "cpu", hasMetadata: true, eventCounts: map[string]int{"cpu": 15}, topThreads: 5, topMethods: 10})
	})

	if !strings.Contains(out, "=== THREADS (top") {
		t.Error("expected THREADS section")
	}
	if !strings.Contains(out, "main") {
		t.Error("expected 'main' thread")
	}
	if !strings.Contains(out, "=== RANK BY SELF TIME (top") {
		t.Error("expected RANK BY SELF TIME section")
	}
	if !strings.Contains(out, "=== RANK BY TOTAL TIME (top") {
		t.Error("expected RANK BY TOTAL TIME section")
	}
	if !strings.Contains(out, "Total samples: 15") {
		t.Errorf("expected 'Total samples: 15', got %q", out)
	}
	if !strings.Contains(out, "Event: cpu") {
		t.Error("expected 'Event: cpu' header")
	}
}

func TestCmdInfoDurationHeader(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "B.b"}, lines: []uint32{10, 20}, count: 100, thread: "main"},
	})

	out := captureOut(func(w io.Writer) {
		cmdInfo(w, sf, infoOpts{eventType: "cpu", hasMetadata: true, eventCounts: map[string]int{"cpu": 100}, topThreads: 5, topMethods: 10, spanNanos: 30_000_000_000}) // 30s
	})

	if !strings.Contains(out, "Duration: 30.0s") {
		t.Errorf("expected 'Duration: 30.0s' header, got:\n%s", out)
	}
	if !strings.Contains(out, "Samples: 100 (cpu)") {
		t.Errorf("expected 'Samples: 100 (cpu)' header, got:\n%s", out)
	}
	// When duration is shown, the separate "Event:" header should not appear
	if strings.Contains(out, "Event: cpu") {
		t.Error("expected no separate 'Event:' header when duration is shown")
	}
}

func TestCmdInfoNoDurationForNonJFR(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a"}, lines: []uint32{0}, count: 10, thread: "main"},
	})

	out := captureOut(func(w io.Writer) {
		cmdInfo(w, sf, infoOpts{eventType: "cpu", topThreads: 5, topMethods: 10})
	})

	if strings.Contains(out, "Duration:") {
		t.Error("expected no Duration header for non-JFR input")
	}
}

func TestCmdInfoAlsoAvailable(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a"}, lines: []uint32{0}, count: 10, thread: "main"},
	})

	out := captureOut(func(w io.Writer) {
		cmdInfo(w, sf, infoOpts{eventType: "wall", hasMetadata: true, eventCounts: map[string]int{"wall": 10, "cpu": 200, "alloc": 50}, topThreads: 5, topMethods: 10})
	})

	if !strings.Contains(out, "Event: wall") {
		t.Error("expected 'Event: wall' header")
	}
	if !strings.Contains(out, "Also available:") {
		t.Error("expected 'Also available' footer")
	}
	if !strings.Contains(out, "cpu (200 samples)") {
		t.Errorf("expected cpu count in footer, got %q", out)
	}
	if !strings.Contains(out, "alloc (50 samples)") {
		t.Errorf("expected alloc count in footer, got %q", out)
	}
}

func TestCmdInfoExpand(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "B.b", "C.c"}, lines: []uint32{10, 20, 30}, count: 10, thread: "main"},
		{frames: []string{"A.a", "B.b"}, lines: []uint32{10, 20}, count: 5, thread: "main"},
		{frames: []string{"A.a", "D.d"}, lines: []uint32{10, 40}, count: 3, thread: "worker"},
	})

	out := captureOut(func(w io.Writer) {
		cmdInfo(w, sf, infoOpts{eventType: "cpu", expand: 2, topThreads: 10, topMethods: 20})
	})

	// Should have drill-down sections for top 2 methods (C.c and B.b)
	if !strings.Contains(out, "=== DRILL-DOWN: C.c") {
		t.Error("expected DRILL-DOWN for C.c")
	}
	if !strings.Contains(out, "=== DRILL-DOWN: B.b") {
		t.Error("expected DRILL-DOWN for B.b")
	}
	if strings.Contains(out, "=== DRILL-DOWN: D.d") {
		t.Error("should not expand D.d (only top 2)")
	}
	if !strings.Contains(out, "--- tree (callees) ---") {
		t.Error("expected tree section")
	}
	if !strings.Contains(out, "--- callers ---") {
		t.Error("expected callers section")
	}
	if !strings.Contains(out, "--- lines ---") {
		t.Error("expected lines section")
	}
}

func TestCmdInfoExpandZero(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "B.b"}, lines: []uint32{10, 20}, count: 10, thread: "main"},
	})

	out := captureOut(func(w io.Writer) {
		cmdInfo(w, sf, infoOpts{eventType: "cpu", topThreads: 10, topMethods: 20})
	})

	if strings.Contains(out, "DRILL-DOWN") {
		t.Error("expected no DRILL-DOWN when expand=0")
	}
}

func TestCmdInfoExpandNoLineInfo(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "B.b"}, lines: []uint32{0, 0}, count: 10, thread: "main"},
		{frames: []string{"C.c"}, lines: []uint32{0}, count: 5, thread: "main"},
	})

	out := captureOut(func(w io.Writer) {
		cmdInfo(w, sf, infoOpts{eventType: "cpu", expand: 2, topThreads: 10, topMethods: 20})
	})

	// Drill-down should appear but without lines section
	if !strings.Contains(out, "=== DRILL-DOWN:") {
		t.Error("expected DRILL-DOWN section")
	}
	if strings.Contains(out, "--- lines ---") {
		t.Error("expected no lines section when no line info")
	}
}

func TestThreadGroupName(t *testing.T) {
	t.Parallel()
	tests := []struct {
		input string
		want  string
	}{
		// --- basic suffix stripping ---
		{"worker-1", "worker"},
		{"pool_0", "pool"},
		{"GC Thread#54", "GC Thread"},
		{"main", "main"},
		{"DestroyJavaVM", "DestroyJavaVM"},

		// --- multi-level: drop all purely-numeric segments ---
		{"pool-1-thread-2", "pool-thread"},
		{"pool-2-thread-5", "pool-thread"},
		{"http-nio-8080-exec-1", "http-nio-exec"},
		{"http-nio-8443-exec-3", "http-nio-exec"},
		{"lettuce-nioEventLoop-4-1", "lettuce-nioEventLoop"},
		{"a_1_2", "a"},
		{"x-1-2-3-y", "x-y"},

		// --- trailing digit trimming ---
		{"CompilerThread0", "CompilerThread"},
		{"CompilerThread1", "CompilerThread"},
		{"vm0", "vm"},
		{"ab1", "ab"},
		{"abc123", "abc"},

		// trailing digit trimming: min-length threshold (remainder < 2 chars)
		{"G1", "G1"},
		{"a1", "a1"},
		{"Z9", "Z9"},

		// trailing digits: char before digit run must be a letter
		{"Connection(1)", "Connection(1)"},
		{"abc.123", "abc.123"},
		{"foo)7", "foo)7"},
		{"bar]3", "bar]3"},

		// --- real-world JVM thread names ---
		// Tomcat
		{"http-nio-8080-Acceptor", "http-nio-Acceptor"},
		{"http-nio-8080-Poller", "http-nio-Poller"},

		// Netty
		{"nioEventLoopGroup-2-1", "nioEventLoopGroup"},
		{"nioEventLoopGroup-2-2", "nioEventLoopGroup"},
		{"nioEventLoopGroup-3-1", "nioEventLoopGroup"},

		// Reactor
		{"reactor-http-nio-1", "reactor-http-nio"},
		{"reactor-http-nio-2", "reactor-http-nio"},

		// HikariCP
		{"HikariPool-1-housekeeper", "HikariPool-housekeeper"},
		{"HikariPool-2-housekeeper", "HikariPool-housekeeper"},

		// Quartz
		{"QuartzScheduler_Worker-1", "QuartzScheduler_Worker"},
		{"QuartzScheduler_Worker-2", "QuartzScheduler_Worker"},

		// ForkJoinPool
		{"ForkJoinPool-1-worker-1", "ForkJoinPool-worker"},
		{"ForkJoinPool-1-worker-2", "ForkJoinPool-worker"},
		{"ForkJoinPool.commonPool-worker-1", "ForkJoinPool.commonPool-worker"},
		{"ForkJoinPool.commonPool-worker-3", "ForkJoinPool.commonPool-worker"},

		// Vert.x (dot inside segment)
		{"vert.x-eventloop-thread-0", "vert.x-eventloop-thread"},
		{"vert.x-eventloop-thread-1", "vert.x-eventloop-thread"},
		{"vert.x-worker-thread-0", "vert.x-worker-thread"},

		// G1 GC threads
		{"G1 Main Marker", "G1 Main Marker"},
		{"G1 Conc#0", "G1 Conc"},
		{"G1 Conc#1", "G1 Conc"},
		{"G1 Refine#0", "G1 Refine"},
		{"G1 Refine#12", "G1 Refine"},
		{"G1 Young Gen", "G1 Young Gen"},

		// RMI — parens prevent digit trimming, IP not all-digits
		{"RMI TCP Connection(1)-127.0.0.1", "RMI TCP Connection(1)-127.0.0.1"},
		{"RMI TCP Connection(2)-127.0.0.1", "RMI TCP Connection(2)-127.0.0.1"},

		// C2 compiler
		{"C2 CompilerThread0", "C2 CompilerThread"},
		{"C2 CompilerThread1", "C2 CompilerThread"},

		// --- spaces are not separators ---
		{"G1 Young Gen", "G1 Young Gen"},
		{"VM Thread", "VM Thread"},
		{"Signal Dispatcher", "Signal Dispatcher"},

		// --- separator edge cases ---
		// trailing separator: empty segment dropped
		{"thread-", "thread"},
		{"abc_", "abc"},
		{"x#", "x"},

		// leading separator: empty segment dropped
		{"-abc-1", "abc"},
		{"_foo_2", "foo"},
		{"#bar", "bar"},

		// consecutive separators
		{"a--b", "a-b"},
		{"a---b", "a-b"},
		{"a-_b", "a_b"},
		{"a-_#b", "a#b"},

		// only separators
		{"-", "-"},
		{"#", "#"},
		{"_", "_"},
		{"--", "--"},
		{"-_#", "-_#"},

		// --- all-numeric inputs (fallback to original) ---
		{"123", "123"},
		{"42", "42"},
		{"0", "0"},
		{"123-456", "123-456"},
		{"1-2-3", "1-2-3"},
		{"#42", "#42"},
		{"_99_", "_99_"},

		// --- mixed separator types ---
		{"shared-network_118", "shared-network"},
		{"a-1_b-2#c-3", "a_b#c"},
		{"x_y-z", "x_y-z"},

		// --- empty / minimal ---
		{"", ""},
		{"a", "a"},
		{"1", "1"},

		// --- version-like suffixes: threshold protects short remainders ---
		{"test-v2", "test-v2"}, // "v2": remainder "v" is 1 char → keep
		{"log4j2", "log4j"},    // "log4j2": trailing "2", remainder "log4j" >= 2 → trim

		// --- names that must NOT merge with each other ---
		// (tested via groupThreads below, but also verify here)
		{"io-read-1", "io-read"},
		{"io-write-1", "io-write"},
		{"kafka-coordinator", "kafka-coordinator"},
		{"kafka-producer", "kafka-producer"},
		{"pool-1-read", "pool-read"},
		{"pool-1-write", "pool-write"},
	}
	for _, tt := range tests {
		got := threadGroupName(tt.input)
		if got != tt.want {
			t.Errorf("threadGroupName(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

// TestThreadGroupNameMerges verifies that specific thread names produce the
// same group name (i.e. would be merged by groupThreads).
func TestThreadGroupNameMerges(t *testing.T) {
	t.Parallel()
	shouldMerge := [][]string{
		{"worker-1", "worker-2", "worker-99"},
		{"pool-1-thread-2", "pool-2-thread-5", "pool-1-thread-9"},
		{"http-nio-8080-exec-1", "http-nio-8443-exec-3"},
		{"nioEventLoopGroup-2-1", "nioEventLoopGroup-3-4"},
		{"HikariPool-1-housekeeper", "HikariPool-2-housekeeper"},
		{"CompilerThread0", "CompilerThread1"},
		{"G1 Conc#0", "G1 Conc#1", "G1 Conc#12"},
		{"ForkJoinPool-1-worker-1", "ForkJoinPool-2-worker-3"},
		{"reactor-http-nio-1", "reactor-http-nio-2", "reactor-http-nio-10"},
		{"QuartzScheduler_Worker-1", "QuartzScheduler_Worker-2"},
		{"gc#0", "gc#1", "gc#2"},
		{"lettuce-nioEventLoop-4-1", "lettuce-nioEventLoop-5-2"},
		{"vert.x-eventloop-thread-0", "vert.x-eventloop-thread-1"},
	}
	for _, group := range shouldMerge {
		names := make(map[string]bool)
		for _, name := range group {
			names[threadGroupName(name)] = true
		}
		if len(names) != 1 {
			t.Errorf("expected all to merge: %v, got groups: %v", group, names)
		}
	}
}

// TestThreadGroupNameNoMerge verifies that specific thread names produce
// different group names (i.e. must NOT be merged).
func TestThreadGroupNameNoMerge(t *testing.T) {
	t.Parallel()
	shouldNotMerge := [][]string{
		{"io-read-1", "io-write-1"},
		{"pool-1-read", "pool-1-write"},
		{"kafka-coordinator", "kafka-producer"},
		{"http-nio-8080-Acceptor", "http-nio-8080-Poller"},
		{"vert.x-eventloop-thread-0", "vert.x-worker-thread-0"},
		{"ForkJoinPool.commonPool-worker-1", "ForkJoinPool-1-worker-1"},
		{"G1 Conc#0", "G1 Refine#0"},
		{"main", "Main Thread"},
		{"HikariPool-1-housekeeper", "HikariPool-1-connection-adder"},
	}
	for _, pair := range shouldNotMerge {
		a := threadGroupName(pair[0])
		b := threadGroupName(pair[1])
		if a == b {
			t.Errorf("should NOT merge but both map to %q: %v", a, pair)
		}
	}
}

func TestGroupThreads(t *testing.T) {
	t.Parallel()
	entries := []threadEntry{
		{"net-1", 100},
		{"net-2", 50},
		{"gc#0", 30},
		{"gc#1", 20},
		{"main", 10},
	}
	groups := groupThreads(entries)
	if len(groups) != 3 {
		t.Fatalf("expected 3 groups, got %d", len(groups))
	}
	// Sorted by samples descending: net(150), gc(50), main(10)
	if groups[0].name != "net" || groups[0].samples != 150 || groups[0].threads != 2 {
		t.Errorf("group[0] = %+v, want net/150/2", groups[0])
	}
	if groups[1].name != "gc" || groups[1].samples != 50 || groups[1].threads != 2 {
		t.Errorf("group[1] = %+v, want gc/50/2", groups[1])
	}
	if groups[2].name != "main" || groups[2].samples != 10 || groups[2].threads != 1 {
		t.Errorf("group[2] = %+v, want main/10/1", groups[2])
	}
}

func TestGroupThreadsMultiLevel(t *testing.T) {
	t.Parallel()
	entries := []threadEntry{
		{"pool-1-thread-2", 40},
		{"pool-2-thread-5", 30},
		{"pool-1-thread-9", 20},
		{"main", 10},
	}
	groups := groupThreads(entries)
	// pool-1-thread-2, pool-2-thread-5, pool-1-thread-9 all map to "pool-thread"
	if len(groups) != 2 {
		t.Fatalf("expected 2 groups, got %d: %+v", len(groups), groups)
	}
	if groups[0].name != "pool-thread" || groups[0].samples != 90 || groups[0].threads != 3 {
		t.Errorf("group[0] = %+v, want pool-thread/90/3", groups[0])
	}
	if groups[1].name != "main" || groups[1].samples != 10 || groups[1].threads != 1 {
		t.Errorf("group[1] = %+v, want main/10/1", groups[1])
	}
}

// TestGroupThreadsRealisticMix simulates a realistic JVM application with
// multiple thread pools and singleton threads.
func TestGroupThreadsRealisticMix(t *testing.T) {
	t.Parallel()
	entries := []threadEntry{
		// Tomcat HTTP pool — different ports merge
		{"http-nio-8080-exec-1", 50},
		{"http-nio-8080-exec-2", 40},
		{"http-nio-8443-exec-1", 30},
		// HikariCP — different pool IDs merge
		{"HikariPool-1-housekeeper", 20},
		{"HikariPool-2-housekeeper", 10},
		// G1 GC
		{"G1 Conc#0", 15},
		{"G1 Conc#1", 12},
		// Singletons
		{"main", 8},
		{"DestroyJavaVM", 3},
		// Compiler
		{"CompilerThread0", 5},
		{"CompilerThread1", 4},
	}
	groups := groupThreads(entries)

	// Build a map for easier assertion.
	gm := make(map[string]threadGroupEntry)
	for _, g := range groups {
		gm[g.name] = g
	}

	// Tomcat threads should all merge (port 8080 and 8443).
	if g, ok := gm["http-nio-exec"]; !ok {
		t.Errorf("expected group 'http-nio-exec', got groups: %+v", gm)
	} else {
		if g.threads != 3 || g.samples != 120 {
			t.Errorf("http-nio-exec: want 3 threads / 120 samples, got %+v", g)
		}
	}

	// HikariCP housekeepers merge across pool IDs.
	if g, ok := gm["HikariPool-housekeeper"]; !ok {
		t.Errorf("expected group 'HikariPool-housekeeper', got groups: %+v", gm)
	} else {
		if g.threads != 2 || g.samples != 30 {
			t.Errorf("HikariPool-housekeeper: want 2/30, got %+v", g)
		}
	}

	// G1 Conc threads merge.
	if g, ok := gm["G1 Conc"]; !ok {
		t.Errorf("expected group 'G1 Conc', got groups: %+v", gm)
	} else if g.threads != 2 || g.samples != 27 {
		t.Errorf("G1 Conc: want 2/27, got %+v", g)
	}

	// CompilerThread merges.
	if g, ok := gm["CompilerThread"]; !ok {
		t.Errorf("expected group 'CompilerThread', got groups: %+v", gm)
	} else if g.threads != 2 || g.samples != 9 {
		t.Errorf("CompilerThread: want 2/9, got %+v", g)
	}

	// Singletons stay separate.
	if _, ok := gm["main"]; !ok {
		t.Error("expected singleton group 'main'")
	}
	if _, ok := gm["DestroyJavaVM"]; !ok {
		t.Error("expected singleton group 'DestroyJavaVM'")
	}

	// Total: 6 groups.
	if len(groups) != 6 {
		t.Errorf("expected 6 groups, got %d: %+v", len(groups), gm)
	}
}

// TestGroupThreadsNoFalseMerge verifies that threads from different logical
// pools do not merge even though they share numeric-segment structure.
func TestGroupThreadsNoFalseMerge(t *testing.T) {
	t.Parallel()
	entries := []threadEntry{
		{"io-read-1", 50},
		{"io-read-2", 40},
		{"io-write-1", 30},
		{"io-write-2", 20},
		{"vert.x-eventloop-thread-0", 10},
		{"vert.x-worker-thread-0", 10},
	}
	groups := groupThreads(entries)
	gm := make(map[string]threadGroupEntry)
	for _, g := range groups {
		gm[g.name] = g
	}

	if gm["io-read"].threads != 2 || gm["io-read"].samples != 90 {
		t.Errorf("io-read: want 2/90, got %+v", gm["io-read"])
	}
	if gm["io-write"].threads != 2 || gm["io-write"].samples != 50 {
		t.Errorf("io-write: want 2/50, got %+v", gm["io-write"])
	}
	// Singletons keep their original name (no grouping without evidence).
	if gm["vert.x-eventloop-thread-0"].threads != 1 {
		t.Errorf("vert.x-eventloop-thread-0: want 1 thread, got %+v", gm["vert.x-eventloop-thread-0"])
	}
	if gm["vert.x-worker-thread-0"].threads != 1 {
		t.Errorf("vert.x-worker-thread-0: want 1 thread, got %+v", gm["vert.x-worker-thread-0"])
	}
	if len(groups) != 4 {
		t.Errorf("expected 4 groups, got %d: %+v", len(groups), gm)
	}
}

// TestGroupThreadsSingletonFallback verifies that threads with no grouping
// partner keep their original name instead of being normalised.
func TestGroupThreadsSingletonFallback(t *testing.T) {
	t.Parallel()
	entries := []threadEntry{
		// Two CompilerThreads → merge (2 members share normalised form).
		{"CompilerThread0", 40},
		{"CompilerThread1", 30},
		// One G1 Young Gen → singleton, keep original.
		{"G1 Young Gen", 20},
		// One log4j2-TF-1-Acceptor → singleton, keep original (preserves "2" and "1").
		{"log4j2-TF-1-Acceptor", 10},
		// One main → singleton, keep original.
		{"main", 5},
	}
	groups := groupThreads(entries)
	gm := make(map[string]threadGroupEntry)
	for _, g := range groups {
		gm[g.name] = g
	}

	if g := gm["CompilerThread"]; g.threads != 2 || g.samples != 70 {
		t.Errorf("CompilerThread: want 2/70, got %+v", g)
	}
	if _, ok := gm["G1 Young Gen"]; !ok {
		t.Errorf("expected singleton 'G1 Young Gen', got groups: %+v", gm)
	}
	if _, ok := gm["log4j2-TF-1-Acceptor"]; !ok {
		t.Errorf("expected singleton 'log4j2-TF-1-Acceptor', got groups: %+v", gm)
	}
	if _, ok := gm["main"]; !ok {
		t.Errorf("expected singleton 'main', got groups: %+v", gm)
	}
	if len(groups) != 4 {
		t.Errorf("expected 4 groups, got %d: %+v", len(groups), gm)
	}
}

// TestGroupThreadsSingletonBecomesGroupWithPeer verifies that a thread that
// would be a singleton on its own merges once a peer appears.
func TestGroupThreadsSingletonBecomesGroupWithPeer(t *testing.T) {
	t.Parallel()
	// With only one worker, it stays as-is.
	solo := []threadEntry{{"worker-1", 100}}
	g1 := groupThreads(solo)
	if g1[0].name != "worker-1" {
		t.Errorf("solo: expected 'worker-1', got %q", g1[0].name)
	}

	// Add a second worker — now they merge.
	pair := []threadEntry{{"worker-1", 100}, {"worker-2", 50}}
	g2 := groupThreads(pair)
	if len(g2) != 1 || g2[0].name != "worker" {
		t.Errorf("pair: expected single group 'worker', got %+v", g2)
	}
}

// TestAssignGroupsOriginalMatchesNormalized covers the case where one
// thread's original name equals another thread's normalised form.
// e.g. "worker" (already normalised) + "worker-1" → both map to "worker".
func TestAssignGroupsOriginalMatchesNormalized(t *testing.T) {
	t.Parallel()
	entries := []threadEntry{
		{"worker", 80},
		{"worker-1", 50},
	}
	a := assignGroups(entries)
	if a["worker"] != "worker" {
		t.Errorf("worker: expected 'worker', got %q", a["worker"])
	}
	if a["worker-1"] != "worker" {
		t.Errorf("worker-1: expected 'worker', got %q", a["worker-1"])
	}
}

// TestCrossEventCombinedAssignment verifies that printCrossEventSummary
// uses combined thread lists for grouping: a thread pool appearing in only
// one event type still merges if the other side has a peer.
func TestCrossEventCombinedAssignment(t *testing.T) {
	t.Parallel()
	// CPU has only worker-1; WALL has worker-1 + worker-2.
	// Without combined assignment, CPU side would be singleton "worker-1".
	// With combined assignment, both sides use "worker" because the
	// combined set has 2 distinct names mapping to "worker".
	cpuSF := makeStackFile([]stack{
		{frames: []string{"A.a"}, lines: []uint32{0}, count: 100, thread: "worker-1"},
	})
	wallSF := makeStackFile([]stack{
		{frames: []string{"A.a"}, lines: []uint32{0}, count: 50, thread: "worker-1"},
		{frames: []string{"A.a"}, lines: []uint32{0}, count: 50, thread: "worker-2"},
	})
	stacksByEvent := map[string]*stackFile{
		"cpu":  cpuSF,
		"wall": wallSF,
	}

	out := captureOut(func(w io.Writer) {
		cmdInfo(w, cpuSF, infoOpts{
			eventType:     "cpu",
			hasMetadata:   true,
			eventCounts:   map[string]int{"cpu": 100, "wall": 100},
			topThreads:    10,
			topMethods:    10,
			stacksByEvent: stacksByEvent,
		})
	})

	// The cross-event summary should show a "worker" group, not "worker-1".
	if !strings.Contains(out, "=== CPU vs WALL ===") {
		t.Fatalf("expected cross-event summary, got:\n%s", out)
	}
	// "worker (2)" indicates merged group with 2 threads.
	if !strings.Contains(out, "worker (2)") {
		t.Errorf("expected 'worker (2)' in cross-event summary, got:\n%s", out)
	}
}

func TestCmdInfoCrossEventSkippedWithZeroSamples(t *testing.T) {
	t.Parallel()
	cpuSF := makeStackFile([]stack{
		{frames: []string{"A.a"}, lines: []uint32{0}, count: 10, thread: "main"},
	})
	wallSF := &stackFile{totalSamples: 0}
	stacksByEvent := map[string]*stackFile{
		"cpu":  cpuSF,
		"wall": wallSF,
	}

	out := captureOut(func(w io.Writer) {
		cmdInfo(w, cpuSF, infoOpts{eventType: "cpu", hasMetadata: true, eventCounts: map[string]int{"cpu": 10, "wall": 0}, topThreads: 5, topMethods: 10, stacksByEvent: stacksByEvent})
	})

	if strings.Contains(out, "=== CPU vs WALL ===") {
		t.Error("expected no cross-event summary when wall has zero samples")
	}
}

// TestCmdInfoCrossEventIdleFiltered verifies that when stacksByEvent
// entries have been idle-filtered, the cross-event summary reflects the
// filtered data (not original unfiltered counts).
func TestCmdInfoCrossEventIdleFiltered(t *testing.T) {
	t.Parallel()
	// CPU: 80 active on worker-1, 20 idle (Object.wait) on io-1.
	// WALL: 30 active on worker-1, 70 idle (Object.wait) on io-1.
	cpuSF := makeStackFile([]stack{
		{frames: []string{"A.a"}, lines: []uint32{0}, count: 80, thread: "worker-1"},
		{frames: []string{"java/lang/Object.wait"}, lines: []uint32{0}, count: 20, thread: "io-1"},
	})
	wallSF := makeStackFile([]stack{
		{frames: []string{"A.a"}, lines: []uint32{0}, count: 30, thread: "worker-1"},
		{frames: []string{"java/lang/Object.wait"}, lines: []uint32{0}, count: 70, thread: "io-1"},
	})

	// Simulate --no-idle: filter both sides before passing to cmdInfo.
	filteredStacksByEvent := map[string]*stackFile{
		"cpu":  cpuSF.filterIdle(),
		"wall": wallSF.filterIdle(),
	}

	filteredCpuSF := cpuSF.filterIdle()
	out := captureOut(func(w io.Writer) {
		cmdInfo(w, filteredCpuSF, infoOpts{
			eventType:     "cpu",
			hasMetadata:   true,
			eventCounts:   map[string]int{"cpu": 100, "wall": 100},
			topThreads:    10,
			topMethods:    10,
			stacksByEvent: filteredStacksByEvent,
		})
	})

	// After idle filtering, only worker-1 remains (io-1 was idle).
	// Cross-event summary should NOT show io — its samples were all idle.
	if strings.Contains(out, "=== CPU vs WALL ===") {
		// With only one thread remaining, cross-event might still show if
		// both sides have data. Check that io is absent.
		if strings.Contains(out, "io") {
			t.Errorf("expected no 'io' in cross-event summary after idle filter, got:\n%s", out)
		}
	}

	// The worker should show 100% on CPU side (80/80 = 100%).
	if !strings.Contains(out, "100.0%") {
		t.Errorf("expected worker-1 at 100.0%% CPU after idle filter, got:\n%s", out)
	}
}

func TestCmdInfoCrossEvent(t *testing.T) {
	t.Parallel()
	cpuSF := makeStackFile([]stack{
		{frames: []string{"A.a"}, lines: []uint32{0}, count: 80, thread: "worker-1"},
		{frames: []string{"A.a"}, lines: []uint32{0}, count: 20, thread: "io-1"},
	})
	wallSF := makeStackFile([]stack{
		{frames: []string{"A.a"}, lines: []uint32{0}, count: 30, thread: "worker-1"},
		{frames: []string{"A.a"}, lines: []uint32{0}, count: 70, thread: "io-1"},
	})
	stacksByEvent := map[string]*stackFile{
		"cpu":  cpuSF,
		"wall": wallSF,
	}

	out := captureOut(func(w io.Writer) {
		cmdInfo(w, cpuSF, infoOpts{eventType: "cpu", hasMetadata: true, eventCounts: map[string]int{"cpu": 100, "wall": 100}, topThreads: 10, topMethods: 10, stacksByEvent: stacksByEvent})
	})

	if !strings.Contains(out, "=== CPU vs WALL ===") {
		t.Errorf("expected cross-event summary header, got:\n%s", out)
	}
	if !strings.Contains(out, "worker") {
		t.Errorf("expected 'worker' group in cross-event summary, got:\n%s", out)
	}
	if !strings.Contains(out, "io") {
		t.Errorf("expected 'io' group in cross-event summary, got:\n%s", out)
	}
	// worker: CPU=80%, WALL=30%
	if !strings.Contains(out, "80.0%") {
		t.Errorf("expected '80.0%%' for worker CPU, got:\n%s", out)
	}
}

func TestCmdInfoCrossEventWallOnlyGroup(t *testing.T) {
	t.Parallel()
	cpuSF := makeStackFile([]stack{
		{frames: []string{"A.a"}, lines: []uint32{0}, count: 100, thread: "worker-1"},
	})
	wallSF := makeStackFile([]stack{
		{frames: []string{"A.a"}, lines: []uint32{0}, count: 30, thread: "worker-1"},
		{frames: []string{"A.a"}, lines: []uint32{0}, count: 70, thread: "io-1"},
	})
	stacksByEvent := map[string]*stackFile{
		"cpu":  cpuSF,
		"wall": wallSF,
	}

	out := captureOut(func(w io.Writer) {
		cmdInfo(w, cpuSF, infoOpts{eventType: "cpu", hasMetadata: true, eventCounts: map[string]int{"cpu": 100, "wall": 100}, topThreads: 10, topMethods: 10, stacksByEvent: stacksByEvent})
	})

	// "io" group exists only in wall, should still appear with 0.0% CPU
	if !strings.Contains(out, "io") {
		t.Errorf("expected wall-only 'io' group in cross-event summary, got:\n%s", out)
	}
	if !strings.Contains(out, "0.0%") {
		t.Errorf("expected '0.0%%' CPU for wall-only group, got:\n%s", out)
	}
}

func TestCmdInfoCrossEventSkippedWithNil(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a"}, lines: []uint32{0}, count: 10, thread: "main"},
	})

	out := captureOut(func(w io.Writer) {
		cmdInfo(w, sf, infoOpts{eventType: "cpu", hasMetadata: true, eventCounts: map[string]int{"cpu": 10}, topThreads: 5, topMethods: 10})
	})

	if strings.Contains(out, "=== CPU vs WALL ===") {
		t.Error("expected no cross-event summary when stacksByEvent is nil")
	}
}

func TestCmdInfoCrossEventSkippedWithOnlyOneSide(t *testing.T) {
	t.Parallel()
	cpuSF := makeStackFile([]stack{
		{frames: []string{"A.a"}, lines: []uint32{0}, count: 10, thread: "main"},
	})
	stacksByEvent := map[string]*stackFile{
		"cpu": cpuSF,
	}

	out := captureOut(func(w io.Writer) {
		cmdInfo(w, cpuSF, infoOpts{eventType: "cpu", hasMetadata: true, eventCounts: map[string]int{"cpu": 10}, topThreads: 5, topMethods: 10, stacksByEvent: stacksByEvent})
	})

	if strings.Contains(out, "=== CPU vs WALL ===") {
		t.Error("expected no cross-event summary when only cpu present")
	}
}

func TestComputeLines(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "com.example.B.process"}, lines: []uint32{10, 42}, count: 5, thread: "main"},
		{frames: []string{"A.a", "com.example.B.process"}, lines: []uint32{10, 99}, count: 3, thread: "main"},
		{frames: []string{"A.a", "com.example.B.process"}, lines: []uint32{10, 42}, count: 2, thread: "worker"},
	})

	result, hasMethod := computeLines(sf, "B.process", 0, false)
	if !hasMethod {
		t.Fatal("expected hasMethod=true")
	}
	if len(result) != 2 {
		t.Fatalf("expected 2 line entries, got %d", len(result))
	}
	// Line 42 should be first with 7 samples
	if result[0].line != 42 || result[0].samples != 7 {
		t.Errorf("expected line 42 with 7 samples first, got line %d with %d", result[0].line, result[0].samples)
	}
	if result[1].line != 99 || result[1].samples != 3 {
		t.Errorf("expected line 99 with 3 samples second, got line %d with %d", result[1].line, result[1].samples)
	}
}

func TestComputeLinesNoLineInfo(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "B.b"}, lines: []uint32{0, 0}, count: 10, thread: "main"},
	})

	result, hasMethod := computeLines(sf, "B.b", 0, false)
	if result != nil {
		t.Errorf("expected nil result, got %v", result)
	}
	if !hasMethod {
		t.Error("expected hasMethod=true (method exists but no line info)")
	}
}

func TestComputeLinesNoMatch(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "B.b"}, lines: []uint32{10, 20}, count: 5, thread: "main"},
	})

	result, hasMethod := computeLines(sf, "Nonexistent", 0, false)
	if result != nil {
		t.Errorf("expected nil result, got %v", result)
	}
	if hasMethod {
		t.Error("expected hasMethod=false")
	}
}

func TestAssertBelowPass(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a"}, lines: []uint32{0}, count: 10, thread: "main"},
		{frames: []string{"B.b"}, lines: []uint32{0}, count: 90, thread: "main"},
	})

	// Top method is B.b at 90%. Threshold 95% should pass.
	ranked := computeHot(sf, false)
	if len(ranked) == 0 {
		t.Fatal("expected ranked entries")
	}
	topPct := 100.0 * float64(ranked[0].selfCount) / float64(sf.totalSamples)
	if topPct >= 95.0 {
		t.Errorf("expected top pct < 95, got %.1f", topPct)
	}
}

func TestAssertBelowFail(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a"}, lines: []uint32{0}, count: 10, thread: "main"},
		{frames: []string{"B.b"}, lines: []uint32{0}, count: 90, thread: "main"},
	})

	// Top method is B.b at 90%. Threshold 50% should fail.
	ranked := computeHot(sf, false)
	if len(ranked) == 0 {
		t.Fatal("expected ranked entries")
	}
	topPct := 100.0 * float64(ranked[0].selfCount) / float64(sf.totalSamples)
	if topPct < 50.0 {
		t.Errorf("expected top pct >= 50, got %.1f", topPct)
	}
}

func TestCmdFilter(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "B.b", "C.c"}, lines: []uint32{0, 0, 0}, count: 10, thread: "main"},
		{frames: []string{"X.x", "Y.y"}, lines: []uint32{0, 0}, count: 3, thread: ""},
	})

	out := captureOut(func(w io.Writer) {
		cmdFilter(w, sf, "B.b", false)
	})

	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 1 {
		t.Fatalf("expected 1 line, got %d: %q", len(lines), out)
	}
	// Should output from B.b onward (excluding caller A.a)
	if !strings.Contains(lines[0], "B.b;C.c") {
		t.Errorf("expected B.b;C.c, got %q", lines[0])
	}
	if !strings.HasPrefix(lines[0], "[main];") {
		t.Errorf("expected [main] prefix, got %q", lines[0])
	}
	if !strings.HasSuffix(lines[0], " 10") {
		t.Errorf("expected count 10, got %q", lines[0])
	}
}

func TestCmdFilterIncludeCallers(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "B.b", "C.c"}, lines: []uint32{0, 0, 0}, count: 10, thread: ""},
	})

	out := captureOut(func(w io.Writer) {
		cmdFilter(w, sf, "B.b", true)
	})

	if !strings.Contains(out, "A.a;B.b;C.c") {
		t.Errorf("expected full stack with includeCallers, got %q", out)
	}
	// No thread prefix
	if strings.HasPrefix(strings.TrimSpace(out), "[") {
		t.Errorf("expected no thread prefix, got %q", out)
	}
}

func TestCmdFilterNoMatch(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "B.b"}, lines: []uint32{0, 0}, count: 10, thread: "main"},
	})

	out := captureOut(func(w io.Writer) {
		cmdFilter(w, sf, "Nonexistent", false)
	})

	if !strings.Contains(out, "no stacks matching") {
		t.Errorf("expected 'no stacks matching', got %q", out)
	}
}

func TestCmdThreads(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a"}, lines: []uint32{0}, count: 10, thread: "main"},
		{frames: []string{"B.b"}, lines: []uint32{0}, count: 5, thread: "worker-1"},
		{frames: []string{"C.c"}, lines: []uint32{0}, count: 3, thread: ""},
	})

	out := captureOut(func(w io.Writer) {
		cmdThreads(w, sf, 0, false)
	})

	if !strings.Contains(out, "THREAD") {
		t.Error("expected THREAD header")
	}
	if !strings.Contains(out, "main") {
		t.Error("expected 'main' thread")
	}
	if !strings.Contains(out, "worker-1") {
		t.Error("expected 'worker-1' thread")
	}
	if !strings.Contains(out, "(no thread info)") {
		t.Error("expected '(no thread info)' for unthreaded samples")
	}
}

func TestCmdThreadsWithTop(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a"}, lines: []uint32{0}, count: 10, thread: "main"},
		{frames: []string{"B.b"}, lines: []uint32{0}, count: 5, thread: "worker-1"},
		{frames: []string{"C.c"}, lines: []uint32{0}, count: 3, thread: "worker-2"},
	})

	out := captureOut(func(w io.Writer) {
		cmdThreads(w, sf, 1, false)
	})

	if !strings.Contains(out, "main") {
		t.Error("expected 'main' thread")
	}
	if strings.Contains(out, "worker-2") {
		t.Error("expected worker-2 excluded by top=1")
	}
}

func TestCmdThreadsNoThreadInfo(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a"}, lines: []uint32{0}, count: 10, thread: ""},
	})

	out := captureOut(func(w io.Writer) {
		cmdThreads(w, sf, 0, false)
	})

	if !strings.Contains(out, "no thread info") {
		t.Errorf("expected 'no thread info', got %q", out)
	}
}

func TestCmdThreadsEmpty(t *testing.T) {
	t.Parallel()
	sf := makeStackFile(nil)

	out := captureOut(func(w io.Writer) {
		cmdThreads(w, sf, 0, false)
	})

	if strings.TrimSpace(out) != "" {
		t.Errorf("expected empty output, got %q", out)
	}
}

func TestCmdHotAssertBelowFails(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a"}, lines: []uint32{0}, count: 90, thread: "main"},
		{frames: []string{"B.b"}, lines: []uint32{0}, count: 10, thread: "main"},
	})

	// A.a is 90%, threshold 50% → should fail
	err := cmdHot(io.Discard, sf, 0, false, 50.0)
	if err == nil {
		t.Error("expected assert-below error")
	} else if !strings.Contains(err.Error(), "ASSERT FAILED") {
		t.Errorf("expected ASSERT FAILED, got %q", err.Error())
	}
}

func TestCmdHotAssertBelowPasses(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a"}, lines: []uint32{0}, count: 5, thread: "main"},
		{frames: []string{"B.b"}, lines: []uint32{0}, count: 5, thread: "main"},
	})

	// Each is 50%, threshold 90% → should pass
	err := cmdHot(io.Discard, sf, 0, false, 90.0)
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestCmdHotEmpty(t *testing.T) {
	t.Parallel()
	sf := makeStackFile(nil)
	err := cmdHot(io.Discard, sf, 0, false, 0)
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestCmdLinesErrorNoLineInfo(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "B.b"}, lines: []uint32{0, 0}, count: 10, thread: "main"},
	})

	err := cmdLines(io.Discard, sf, "B.b", 0, false)
	if err == nil {
		t.Error("expected error for method with no line info")
	} else if !strings.Contains(err.Error(), "no line info") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestCmdLinesWithTop(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a"}, lines: []uint32{10}, count: 5, thread: "main"},
		{frames: []string{"A.a"}, lines: []uint32{20}, count: 3, thread: "main"},
		{frames: []string{"A.a"}, lines: []uint32{30}, count: 1, thread: "main"},
	})

	out := captureOut(func(w io.Writer) {
		mustNoErr(t, cmdLines(w, sf, "A.a", 2, false))
	})

	lines := strings.Split(strings.TrimSpace(out), "\n")
	// header + 2 data lines
	if len(lines) != 3 {
		t.Errorf("expected 3 lines (header + 2 data), got %d: %q", len(lines), out)
	}
}

func TestComputeLinesWithFQN(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"com/example/A.run"}, lines: []uint32{42}, count: 10, thread: "main"},
	})

	result, hasMethod := computeLines(sf, "A.run", 0, true)
	if !hasMethod {
		t.Fatal("expected hasMethod=true")
	}
	if len(result) != 1 {
		t.Fatalf("expected 1 entry, got %d", len(result))
	}
	if result[0].name != "com.example.A.run" {
		t.Errorf("expected FQN name, got %q", result[0].name)
	}
}

func TestComputeHotFQN(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"com/example/A.run"}, lines: []uint32{0}, count: 10, thread: "main"},
	})

	ranked := computeHot(sf, true)
	if len(ranked) != 1 {
		t.Fatalf("expected 1 entry, got %d", len(ranked))
	}
	if ranked[0].name != "com.example.A.run" {
		t.Errorf("expected FQN name, got %q", ranked[0].name)
	}
}

func TestCmdHotWithTop(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a"}, lines: []uint32{0}, count: 10, thread: "main"},
		{frames: []string{"B.b"}, lines: []uint32{0}, count: 5, thread: "main"},
		{frames: []string{"C.c"}, lines: []uint32{0}, count: 3, thread: "main"},
		{frames: []string{"D.d"}, lines: []uint32{0}, count: 1, thread: "main"},
	})

	out := captureOut(func(w io.Writer) {
		mustNoErr(t, cmdHot(w, sf, 2, false, 0))
	})

	// Self-time section should have at most 2 entries
	selfIdx := strings.Index(out, "=== RANK BY SELF TIME ===")
	totalIdx := strings.Index(out, "=== RANK BY TOTAL TIME ===")
	selfSection := out[selfIdx:totalIdx]

	dataLines := 0
	for _, line := range strings.Split(selfSection, "\n") {
		if strings.Contains(line, "%") && !strings.Contains(line, "METHOD") {
			dataLines++
		}
	}
	if dataLines != 2 {
		t.Errorf("expected 2 data lines in self-time with top=2, got %d", dataLines)
	}
}

func TestCmdInfoNoThreads(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "B.b"}, lines: []uint32{0, 0}, count: 10, thread: ""},
	})

	out := captureOut(func(w io.Writer) {
		cmdInfo(w, sf, infoOpts{eventType: "cpu", topThreads: 10, topMethods: 20})
	})

	// Should NOT have THREADS section since no thread info
	if strings.Contains(out, "=== THREADS") {
		t.Error("expected no THREADS section when no thread info")
	}
	if !strings.Contains(out, "Total samples: 10") {
		t.Errorf("expected 'Total samples: 10', got %q", out)
	}
}

func TestComputeLinesDedupWithinStack(t *testing.T) {
	t.Parallel()
	// Same method appears twice in a recursive call at the same line
	sf := makeStackFile([]stack{
		{frames: []string{"A.recurse", "A.recurse"}, lines: []uint32{42, 42}, count: 10, thread: "main"},
	})

	result, hasMethod := computeLines(sf, "A.recurse", 0, false)
	if !hasMethod {
		t.Fatal("expected hasMethod=true")
	}
	if len(result) != 1 {
		t.Fatalf("expected 1 entry (deduped), got %d", len(result))
	}
	// Should count only once per stack despite two occurrences
	if result[0].samples != 10 {
		t.Errorf("expected 10 samples (deduped), got %d", result[0].samples)
	}
}

func TestJFRInfoAutoSelectWall(t *testing.T) {
	t.Parallel()
	path := jfrFixture("wall.jfr")

	// Parse with default "cpu" — should get 0 samples
	sf, _, err := openInput(path, "cpu")
	if err != nil {
		t.Fatalf("openInput: %v", err)
	}
	if sf.totalSamples != 0 {
		t.Fatalf("expected 0 cpu samples in wall.jfr, got %d", sf.totalSamples)
	}

	// Simulate auto-select: discover events, find best
	parsed, err := parseJFRData(path, nil, parseOpts{})
	if err != nil {
		t.Fatalf("parseJFRData: %v", err)
	}
	eventCounts := parsed.eventCounts
	eventType := "cpu"
	if eventCounts[eventType] == 0 {
		best, bestN := "", 0
		for name, n := range eventCounts {
			if n > bestN {
				best, bestN = name, n
			}
		}
		if best != "" {
			eventType = best
			sf, _, err = openInput(path, eventType)
			if err != nil {
				t.Fatalf("openInput with %s: %v", eventType, err)
			}
		}
	}

	if eventType != "wall" {
		t.Errorf("expected auto-select to pick 'wall', got %q", eventType)
	}

	out := captureOut(func(w io.Writer) {
		cmdInfo(w, sf, infoOpts{eventType: eventType, hasMetadata: true, eventCounts: eventCounts, topThreads: 10, topMethods: 20})
	})
	if !strings.Contains(out, "Event: wall") {
		t.Errorf("expected 'Event: wall' in output, got:\n%s", out)
	}
	if !strings.Contains(out, "Total samples:") {
		t.Errorf("expected 'Total samples:' in output, got:\n%s", out)
	}
	if strings.Contains(out, "Total samples: 0") {
		t.Errorf("expected non-zero total samples, got:\n%s", out)
	}
}

func TestJFRInfoAlsoAvailable(t *testing.T) {
	t.Parallel()
	path := jfrFixture("multi.jfr")
	sf, _, err := openInput(path, "cpu")
	if err != nil {
		t.Fatalf("openInput: %v", err)
	}
	parsed, err := parseJFRData(path, nil, parseOpts{})
	if err != nil {
		t.Fatalf("parseJFRData: %v", err)
	}
	eventCounts := parsed.eventCounts

	out := captureOut(func(w io.Writer) {
		cmdInfo(w, sf, infoOpts{eventType: "cpu", hasMetadata: true, eventCounts: eventCounts, topThreads: 10, topMethods: 20})
	})
	if !strings.Contains(out, "Also available:") {
		t.Errorf("expected 'Also available:' in output, got:\n%s", out)
	}
}

func TestJFRHotCommand(t *testing.T) {
	t.Parallel()
	sf, _, err := openInput(jfrFixture("cpu.jfr"), "cpu")
	if err != nil {
		t.Fatalf("openInput: %v", err)
	}
	if sf.totalSamples == 0 {
		t.Fatal("expected >0 samples")
	}

	out := captureOut(func(w io.Writer) {
		mustNoErr(t, cmdHot(w, sf, 10, false, 0))
	})
	if !strings.Contains(out, "SELF") {
		t.Errorf("expected 'SELF' in hot output, got:\n%s", out)
	}
	if !strings.Contains(out, "TOTAL") {
		t.Errorf("expected 'TOTAL' in hot output, got:\n%s", out)
	}
}

func TestJFRThreadFilter(t *testing.T) {
	t.Parallel()
	sf, _, err := openInput(jfrFixture("cpu.jfr"), "cpu")
	if err != nil {
		t.Fatalf("openInput: %v", err)
	}
	totalBefore := sf.totalSamples

	filtered := sf.filterByThread("cpu-worker")
	if filtered.totalSamples == 0 {
		t.Error("expected >0 samples after filtering to cpu-worker")
	}
	if filtered.totalSamples >= totalBefore {
		t.Errorf("expected filtered samples (%d) < total (%d)", filtered.totalSamples, totalBefore)
	}
}

func TestJFRLinesCommand(t *testing.T) {
	t.Parallel()
	sf, _, err := openInput(jfrFixture("cpu.jfr"), "cpu")
	if err != nil {
		t.Fatalf("openInput: %v", err)
	}

	// Should not crash; may or may not find line info depending on profiler config
	err = cmdLines(io.Discard, sf, "computeStep", 0, false)
	// err is acceptable (no line info) — we just verify it doesn't panic
	_ = err
}

func TestJFRCollapseCommand(t *testing.T) {
	t.Parallel()
	sf, _, err := openInput(jfrFixture("cpu.jfr"), "cpu")
	if err != nil {
		t.Fatalf("openInput: %v", err)
	}

	out := captureOut(func(w io.Writer) {
		cmdCollapse(w, sf)
	})
	if len(out) == 0 {
		t.Error("expected non-empty collapsed output")
	}
	// Each line should have a space-separated count at the end
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if line == "" {
			continue
		}
		parts := strings.Split(line, " ")
		if len(parts) < 2 {
			t.Errorf("malformed collapsed line (no count): %q", line)
			continue
		}
		countStr := parts[len(parts)-1]
		if _, err := strconv.Atoi(countStr); err != nil {
			t.Errorf("last field is not a number in collapsed line: %q", line)
		}
	}
}

func TestJFREventsCommand(t *testing.T) {
	t.Parallel()
	out := captureAppOut(func(io appIO) {
		err := cmdEvents(io, jfrFixture("multi.jfr"))
		if err != nil {
			t.Fatalf("cmdEvents: %v", err)
		}
	})
	if !strings.Contains(out, "cpu") {
		t.Errorf("expected 'cpu' in events output, got:\n%s", out)
	}
}

func TestNoMatchSuggestions(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"com/example/App.process", "com/example/App.run"}, lines: []uint32{0, 0}, count: 10},
	})

	// "Appp" (typo) fuzzy-matches "App" segment with edit distance 1.
	out := captureOut(func(w io.Writer) {
		cmdTree(w, sf, "Appp", 4, 0.0)
	})

	if !strings.Contains(out, "no stacks matching") {
		t.Errorf("expected 'no stacks matching', got:\n%s", out)
	}
	if !strings.Contains(out, "similar:") {
		t.Errorf("expected suggestions, got:\n%s", out)
	}
	if !strings.Contains(out, "App.process") {
		t.Errorf("expected 'App.process' in suggestions, got:\n%s", out)
	}
}

func TestNoMatchDollarHint(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"com/example/Server$Handler.run"}, lines: []uint32{0}, count: 10},
	})

	// Pattern doesn't contain $, but profile has $ frames → hint about inner classes.
	out := captureOut(func(w io.Writer) {
		cmdTree(w, sf, "Nonexistent", 4, 0.0)
	})

	if !strings.Contains(out, "no stacks matching") {
		t.Errorf("expected 'no stacks matching', got:\n%s", out)
	}
	if !strings.Contains(out, "inner classes ($)") {
		t.Errorf("expected dollar hint about inner classes, got:\n%s", out)
	}
}

func TestNoMatchDollarInPattern(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"com/example/App.run"}, lines: []uint32{0}, count: 10},
	})

	out := captureOut(func(w io.Writer) {
		cmdTree(w, sf, "Server$Handler", 4, 0.0)
	})

	if !strings.Contains(out, "no stacks matching") {
		t.Errorf("expected 'no stacks matching', got:\n%s", out)
	}
	if !strings.Contains(out, "single quotes") {
		t.Errorf("expected single-quotes hint, got:\n%s", out)
	}
}

func TestFilterNoMatchMessage(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "B.b"}, lines: []uint32{0, 0}, count: 10},
	})

	out := captureOut(func(w io.Writer) {
		cmdFilter(w, sf, "Nonexistent", false)
	})

	if !strings.Contains(out, "no stacks matching") {
		t.Errorf("expected 'no stacks matching', got %q", out)
	}
}

func TestNoMatchNoSuggestions(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "B.b"}, lines: []uint32{0, 0}, count: 10},
	})

	out := captureOut(func(w io.Writer) {
		cmdTree(w, sf, "Zzzzzzz", 4, 0.0)
	})

	if !strings.Contains(out, "no stacks matching") {
		t.Errorf("expected 'no stacks matching', got:\n%s", out)
	}
	if strings.Contains(out, "similar:") {
		t.Errorf("expected no suggestions for completely unrelated pattern, got:\n%s", out)
	}
}

func TestSuggestMethodsLimit(t *testing.T) {
	t.Parallel()
	// Build a profile with 20 methods matching "Service".
	var stacks []stack
	for i := 0; i < 20; i++ {
		stacks = append(stacks, stack{
			frames: []string{fmt.Sprintf("com/example/Service%02d.handle", i)},
			lines:  []uint32{0},
			count:  1,
		})
	}
	sf := makeStackFile(stacks)

	suggestions, _ := suggestMethods(sf, "Service")
	if len(suggestions) > 5 {
		t.Errorf("expected at most 5 suggestions, got %d: %v", len(suggestions), suggestions)
	}
}

func TestSuggestMethodsCaseInsensitive(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"java/util/HashMap.resize"}, lines: []uint32{0}, count: 10},
	})

	suggestions, _ := suggestMethods(sf, "hashmap")
	found := false
	for _, s := range suggestions {
		if strings.Contains(s, "HashMap") {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected case-insensitive match for 'hashmap' to find HashMap, got %v", suggestions)
	}
}

func TestSuggestMethodsTransposition(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"java/util/HashMap.resize"}, lines: []uint32{0}, count: 10},
	})

	// "rezise" is "resize" with i and s transposed (edit distance 2).
	suggestions, _ := suggestMethods(sf, "rezise")
	found := false
	for _, s := range suggestions {
		if strings.Contains(s, "resize") {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected fuzzy match for 'rezise' to find HashMap.resize, got %v", suggestions)
	}
}

func TestLevenshtein(t *testing.T) {
	t.Parallel()
	tests := []struct {
		a, b string
		want int
	}{
		{"", "", 0},
		{"abc", "", 3},
		{"", "abc", 3},
		{"abc", "abc", 0},
		{"abc", "abd", 1},
		{"kitten", "sitting", 3},
		{"appp", "app", 1},
		{"rezise", "resize", 2},
	}
	for _, tt := range tests {
		got := levenshtein(tt.a, tt.b)
		if got != tt.want {
			t.Errorf("levenshtein(%q, %q) = %d, want %d", tt.a, tt.b, got, tt.want)
		}
	}
}

func TestMatchesMethodSlashPattern(t *testing.T) {
	t.Parallel()
	// Patterns with / should match against dot-normalized frames.
	if !matchesMethod("com/example/App.process", "com/example/App.process") {
		t.Error("slash pattern should match identical slash frame")
	}
	if !matchesMethod("com/example/App.process", "com.example.App.process") {
		t.Error("dot pattern should match slash frame")
	}
	if !matchesMethod("com/example/App.process", "App.process") {
		t.Error("short pattern should match slash frame")
	}
}

func TestSlashPatternSuggestions(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"com/example/App.process", "com/example/Foo.bar"}, lines: []uint32{0, 0}, count: 10},
	})

	// FQN pattern with typo should get suggestions via full-name comparison.
	out := captureOut(func(w io.Writer) {
		cmdTree(w, sf, "com/example/Appp.process", 4, 0.0)
	})

	if !strings.Contains(out, "no stacks matching") {
		t.Errorf("expected no match for typo, got:\n%s", out)
	}
	if !strings.Contains(out, "similar:") {
		t.Errorf("expected suggestions for FQN typo, got:\n%s", out)
	}
}

func TestFuzzyScoreFQNTypo(t *testing.T) {
	t.Parallel()
	// Full-name comparison should catch FQN patterns with typos.
	score := fuzzyScore("com.example.App.process", "com.example.appp.process", 3)
	if score < 0 || score > 1 {
		t.Errorf("expected score 1 for single-char typo in FQN, got %d", score)
	}

	// Dotted pattern against short name with very different length should not match.
	score = fuzzyScore("App.process", "com.example.appp.process", 3)
	if score >= 0 {
		t.Errorf("expected no match for length-mismatched names, got %d", score)
	}

	// Dotted pattern with typo: "HashMap.rezise" vs "HashMap.resize".
	score = fuzzyScore("HashMap.resize", "hashmap.rezise", 3)
	if score < 0 {
		t.Errorf("expected match for dotted pattern typo, got %d", score)
	}
}

func TestSuggestMethodsFQNCollision(t *testing.T) {
	t.Parallel()
	// Two distinct FQNs with the same short name: both should appear as FQN.
	sf := makeStackFile([]stack{
		{frames: []string{"com/foo/Service.run"}, lines: []uint32{0}, count: 5},
		{frames: []string{"org/bar/Service.run"}, lines: []uint32{0}, count: 5},
	})

	suggestions, _ := suggestMethods(sf, "Service")
	// Both FQN forms should appear since "Service.run" is ambiguous.
	hasFoo := false
	hasBar := false
	for _, s := range suggestions {
		if strings.Contains(s, "com.foo.Service.run") {
			hasFoo = true
		}
		if strings.Contains(s, "org.bar.Service.run") {
			hasBar = true
		}
	}
	if !hasFoo || !hasBar {
		t.Errorf("expected FQN disambiguation for collision, got %v", suggestions)
	}
	// Neither suggestion should be the bare short name.
	for _, s := range suggestions {
		if s == "Service.run" {
			t.Errorf("expected FQN form, not short name %q, suggestions: %v", s, suggestions)
		}
	}
}

func TestCmdLinesEmpty(t *testing.T) {
	t.Parallel()
	sf := makeStackFile(nil)

	var err error
	out := captureOut(func(w io.Writer) {
		err = cmdLines(w, sf, "A.a", 0, false)
	})

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(out, "no samples") {
		t.Errorf("expected 'no samples' message, got %q", out)
	}
}

func TestCmdFilterEmpty(t *testing.T) {
	t.Parallel()
	sf := makeStackFile(nil)

	out := captureOut(func(w io.Writer) {
		cmdFilter(w, sf, "A.a", false)
	})

	if !strings.Contains(out, "no samples") {
		t.Errorf("expected 'no samples' message, got %q", out)
	}
}

func TestCmdEventsColumnLabelAndTotal(t *testing.T) {
	t.Parallel()
	out := captureAppOut(func(io appIO) {
		err := cmdEvents(io, jfrFixture("multi.jfr"))
		if err != nil {
			t.Fatalf("cmdEvents: %v", err)
		}
	})
	if !strings.Contains(out, "SAMPLES") {
		t.Errorf("expected SAMPLES header, got:\n%s", out)
	}
	if !strings.Contains(out, "total") {
		t.Errorf("expected total row, got:\n%s", out)
	}
	// Verify total equals sum of individual rows.
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) < 3 {
		t.Fatalf("expected at least 3 lines (header, events, total), got %d", len(lines))
	}
	sum := 0
	for _, line := range lines[1 : len(lines)-1] {
		fields := strings.Fields(line)
		if len(fields) >= 2 {
			n, err := strconv.Atoi(fields[len(fields)-1])
			if err == nil {
				sum += n
			}
		}
	}
	totalLine := lines[len(lines)-1]
	fields := strings.Fields(totalLine)
	if len(fields) < 2 {
		t.Fatalf("malformed total line: %q", totalLine)
	}
	totalVal, err := strconv.Atoi(fields[len(fields)-1])
	if err != nil {
		t.Fatalf("cannot parse total: %v", err)
	}
	if totalVal != sum {
		t.Errorf("total %d != sum of rows %d", totalVal, sum)
	}
}

func TestCmdThreadsGroup(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a"}, lines: []uint32{0}, count: 10, thread: "pool-1-thread-1"},
		{frames: []string{"B.b"}, lines: []uint32{0}, count: 8, thread: "pool-1-thread-2"},
		{frames: []string{"C.c"}, lines: []uint32{0}, count: 5, thread: "pool-1-thread-3"},
		{frames: []string{"D.d"}, lines: []uint32{0}, count: 3, thread: "main"},
	})

	out := captureOut(func(w io.Writer) {
		cmdThreads(w, sf, 0, true)
	})

	if !strings.Contains(out, "GROUP") {
		t.Error("expected GROUP header")
	}
	if !strings.Contains(out, "pool-thread") {
		t.Errorf("expected merged group 'pool-thread', got:\n%s", out)
	}
	if !strings.Contains(out, "(3 threads)") {
		t.Errorf("expected '(3 threads)' suffix, got:\n%s", out)
	}
	// Single-thread group should not have suffix.
	if strings.Contains(out, "main (1") {
		t.Errorf("single-thread group should not have count suffix, got:\n%s", out)
	}
}

func TestCmdThreadsGroupWithTop(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a"}, lines: []uint32{0}, count: 10, thread: "pool-1-thread-1"},
		{frames: []string{"B.b"}, lines: []uint32{0}, count: 8, thread: "pool-1-thread-2"},
		{frames: []string{"C.c"}, lines: []uint32{0}, count: 5, thread: "http-1"},
		{frames: []string{"D.d"}, lines: []uint32{0}, count: 3, thread: "http-2"},
		{frames: []string{"E.e"}, lines: []uint32{0}, count: 1, thread: "main"},
	})

	out := captureOut(func(w io.Writer) {
		cmdThreads(w, sf, 2, true)
	})

	lines := strings.Split(strings.TrimSpace(out), "\n")
	// Header + 2 data rows = 3 lines.
	if len(lines) != 3 {
		t.Errorf("expected 3 lines (header + 2 groups), got %d:\n%s", len(lines), out)
	}
}

func TestCmdThreadsGroupNoThreadBottom(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a"}, lines: []uint32{0}, count: 10, thread: "pool-1-thread-1"},
		{frames: []string{"B.b"}, lines: []uint32{0}, count: 5, thread: "pool-1-thread-2"},
		{frames: []string{"C.c"}, lines: []uint32{0}, count: 3, thread: ""},
	})

	out := captureOut(func(w io.Writer) {
		cmdThreads(w, sf, 0, true)
	})

	if !strings.Contains(out, "(no thread info)") {
		t.Errorf("expected '(no thread info)' row, got:\n%s", out)
	}
	// It should be the last line.
	lines := strings.Split(strings.TrimSpace(out), "\n")
	last := lines[len(lines)-1]
	if !strings.Contains(last, "(no thread info)") {
		t.Errorf("(no thread info) should be last line, got:\n%s", out)
	}
}

func TestCmdThreadsGroupCLI(t *testing.T) {
	t.Parallel()
	code, stdout, _ := runCLIForTest(t, []string{"threads", "--group", jfrFixture("cpu.jfr")}, nil)
	if code != 0 {
		t.Fatalf("threads --group exit code = %d, want 0", code)
	}
	if !strings.Contains(stdout, "GROUP") {
		t.Errorf("expected GROUP header in CLI output, got:\n%s", stdout)
	}
}

func TestCmdThreadsGroupFalse(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a"}, lines: []uint32{0}, count: 10, thread: "pool-1-thread-1"},
		{frames: []string{"B.b"}, lines: []uint32{0}, count: 5, thread: "pool-1-thread-2"},
	})

	out := captureOut(func(w io.Writer) {
		cmdThreads(w, sf, 0, false)
	})

	if !strings.Contains(out, "THREAD") {
		t.Error("expected THREAD header when group=false")
	}
	if strings.Contains(out, "GROUP") {
		t.Error("should not have GROUP header when group=false")
	}
}

func TestAssertBelowNegative(t *testing.T) {
	t.Parallel()
	code, _, stderr := runCLIForTest(t, []string{"hot", jfrFixture("cpu.jfr"), "--assert-below", "-5"}, nil)
	if code == 0 {
		t.Error("expected non-zero exit for --assert-below -5")
	}
	if !strings.Contains(stderr, "must not be negative") {
		t.Errorf("expected 'must not be negative' in stderr, got:\n%s", stderr)
	}
}

func TestAssertBelowZeroNoAssertion(t *testing.T) {
	t.Parallel()
	code, stdout, stderr := runCLIForTest(t, []string{"hot", jfrFixture("cpu.jfr"), "--assert-below", "0"}, nil)
	if code != 0 {
		t.Errorf("--assert-below 0 exit code = %d, want 0, stderr:\n%s", code, stderr)
	}
	if !strings.Contains(stdout, "SELF TIME") {
		t.Errorf("expected hot output, got:\n%s", stdout)
	}
}

func TestEventsBranchMisses(t *testing.T) {
	t.Parallel()
	out := captureAppOut(func(io appIO) {
		err := cmdEvents(io, jfrFixture("branch-misses.jfr"))
		if err != nil {
			t.Fatalf("cmdEvents: %v", err)
		}
	})
	if !strings.Contains(out, "branch-misses") {
		t.Errorf("expected 'branch-misses' in events output, got:\n%s", out)
	}
}
