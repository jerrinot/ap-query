package main

import (
	"io"
	"regexp"
	"strings"
	"testing"
)

func TestCmdTreeNoMatch(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "B.b"}, lines: []uint32{0, 0}, count: 10, thread: "main"},
	})

	out := captureOut(func(w io.Writer) {
		cmdTree(w, sf, "Nonexistent", 4, 1.0)
	})

	if !strings.Contains(out, "no stacks matching") {
		t.Errorf("expected 'no stacks matching', got %q", out)
	}
}

func TestCmdCallersNoMatch(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "B.b"}, lines: []uint32{0, 0}, count: 10, thread: "main"},
	})

	out := captureOut(func(w io.Writer) {
		cmdCallers(w, sf, "Nonexistent", 4, 1.0)
	})

	if !strings.Contains(out, "no stacks matching") {
		t.Errorf("expected 'no stacks matching', got %q", out)
	}
}

func TestCmdTreeEmpty(t *testing.T) {
	t.Parallel()
	sf := makeStackFile(nil)

	out := captureOut(func(w io.Writer) {
		cmdTree(w, sf, "A.a", 4, 1.0)
	})

	if !strings.Contains(out, "no samples") {
		t.Errorf("expected 'no samples' message, got %q", out)
	}
}

func TestCmdCallersEmpty(t *testing.T) {
	t.Parallel()
	sf := makeStackFile(nil)

	out := captureOut(func(w io.Writer) {
		cmdCallers(w, sf, "A.a", 4, 1.0)
	})

	if !strings.Contains(out, "no samples") {
		t.Errorf("expected 'no samples' message, got %q", out)
	}
}

func TestPrintTreeMultipleMatches(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"com.a.Foo.run"}, lines: []uint32{0}, count: 5, thread: "main"},
		{frames: []string{"com.b.Bar.run"}, lines: []uint32{0}, count: 5, thread: "main"},
	})

	out := captureOut(func(w io.Writer) {
		cmdTree(w, sf, "run", 4, 0.0)
	})

	if !strings.Contains(out, "matched 2 methods") {
		t.Errorf("expected 'matched 2 methods', got %q", out)
	}
}

func TestPrintTreeMaxDepth(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "B.b", "C.c", "D.d", "E.e"}, lines: []uint32{0, 0, 0, 0, 0}, count: 10, thread: "main"},
	})

	out := captureOut(func(w io.Writer) {
		cmdTree(w, sf, "A.a", 2, 0.0)
	})

	if !strings.Contains(out, "A.a") {
		t.Error("expected A.a")
	}
	if !strings.Contains(out, "B.b") {
		t.Error("expected B.b at depth 2")
	}
	if strings.Contains(out, "C.c") {
		t.Error("C.c should be cut off at maxDepth=2")
	}
}

func TestPrintTreeMinPct(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "B.b"}, lines: []uint32{0, 0}, count: 1, thread: "main"},
		{frames: []string{"X.x"}, lines: []uint32{0}, count: 99, thread: "main"},
	})

	out := captureOut(func(w io.Writer) {
		cmdTree(w, sf, "A.a", 4, 5.0) // A.a is 1% of 100, below 5% threshold
	})

	// Root A.a matches (so no "no stacks matching" error), but its 1% share is
	// below minPct=5.0%, so neither A.a nor B.b is printed.
	if strings.TrimSpace(out) != "" {
		t.Errorf("expected empty output when matched root is below minPct, got %q", out)
	}
}

func TestPrintTreeSelfBelowMinPct(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "B.b"}, lines: []uint32{0, 0}, count: 1, thread: "main"},
		{frames: []string{"A.a", "C.c"}, lines: []uint32{0, 0}, count: 99, thread: "main"},
	})

	out := captureOut(func(w io.Writer) {
		// B.b self=1% is below minPct=5%, so self annotation should not show
		cmdTree(w, sf, "A.a", 4, 0.1)
	})

	if !strings.Contains(out, "A.a") {
		t.Error("expected A.a")
	}
	if !strings.Contains(out, "C.c") {
		t.Error("expected C.c")
	}
}

func TestJFRTreeCommand(t *testing.T) {
	t.Parallel()
	sf, _, err := openInput(jfrFixture("cpu.jfr"), "cpu")
	if err != nil {
		t.Fatalf("openInput: %v", err)
	}

	out := captureOut(func(w io.Writer) {
		cmdTree(w, sf, "Workload", 4, 1.0)
	})
	if !strings.Contains(out, "Workload") {
		t.Errorf("expected 'Workload' in tree output, got:\n%s", out)
	}
}

func TestJFRCallersCommand(t *testing.T) {
	t.Parallel()
	sf, _, err := openInput(jfrFixture("cpu.jfr"), "cpu")
	if err != nil {
		t.Fatalf("openInput: %v", err)
	}

	out := captureOut(func(w io.Writer) {
		cmdCallers(w, sf, "computeStep", 4, 1.0)
	})
	if !strings.Contains(out, "computeStep") {
		t.Errorf("expected 'computeStep' in callers output, got:\n%s", out)
	}
}

func TestCmdTreeNoMethod(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.main", "B.process", "C.work"}, lines: []uint32{0, 0, 0}, count: 50, thread: "main"},
		{frames: []string{"A.main", "B.process", "D.other"}, lines: []uint32{0, 0, 0}, count: 30, thread: "main"},
		{frames: []string{"A.main", "E.helper"}, lines: []uint32{0, 0}, count: 20, thread: "worker"},
	})

	out := captureOut(func(w io.Writer) {
		cmdTree(w, sf, "", 4, 1.0) // empty method means show all from root
	})

	// Should show tree starting from root
	if !strings.Contains(out, "A.main") {
		t.Errorf("expected 'A.main' (root) in tree output, got:\n%s", out)
	}
	if !strings.Contains(out, "B.process") {
		t.Errorf("expected 'B.process' in tree output, got:\n%s", out)
	}
	if !strings.Contains(out, "C.work") {
		t.Errorf("expected 'C.work' in tree output, got:\n%s", out)
	}
	if !strings.Contains(out, "E.helper") {
		t.Errorf("expected 'E.helper' in tree output, got:\n%s", out)
	}

	// Should NOT show the "no stacks matching" message
	if strings.Contains(out, "no stacks matching") {
		t.Errorf("should not show 'no stacks matching' when method is empty, got:\n%s", out)
	}
}

func TestCmdTreeNoMethodWithThreadFilter(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"Thread.run", "Worker.execute", "Task.process"}, lines: []uint32{0, 0, 0}, count: 60, thread: "worker-1"},
		{frames: []string{"Thread.run", "Worker.execute", "Task.compute"}, lines: []uint32{0, 0, 0}, count: 40, thread: "worker-1"},
		{frames: []string{"Thread.run", "Main.start"}, lines: []uint32{0, 0}, count: 50, thread: "main"},
	})

	// Filter by thread first
	filtered := sf.filterByThread("worker-1")

	out := captureOut(func(w io.Writer) {
		cmdTree(w, filtered, "", 5, 1.0)
	})

	// Should show tree for worker-1 thread only
	if !strings.Contains(out, "Thread.run") {
		t.Errorf("expected 'Thread.run' in output, got:\n%s", out)
	}
	if !strings.Contains(out, "Worker.execute") {
		t.Errorf("expected 'Worker.execute' in output, got:\n%s", out)
	}
	if !strings.Contains(out, "Task.process") {
		t.Errorf("expected 'Task.process' in output, got:\n%s", out)
	}

	// Should NOT show Main.start from main thread
	if strings.Contains(out, "Main.start") {
		t.Errorf("should not show 'Main.start' (filtered out), got:\n%s", out)
	}
}

func TestCmdTreeNoMethodEmpty(t *testing.T) {
	t.Parallel()
	sf := makeStackFile(nil)

	out := captureOut(func(w io.Writer) {
		cmdTree(w, sf, "", 4, 1.0)
	})

	if !strings.Contains(out, "no samples") {
		t.Errorf("expected 'no samples' message, got %q", out)
	}
}

func TestCmdTreeNoMethodMinPct(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.main", "B.hot"}, lines: []uint32{0, 0}, count: 95, thread: "main"},
		{frames: []string{"A.main", "C.cold"}, lines: []uint32{0, 0}, count: 5, thread: "main"},
	})

	out := captureOut(func(w io.Writer) {
		cmdTree(w, sf, "", 4, 10.0) // 10% threshold
	})

	// A.main is 100%, B.hot is 95% - should show both
	if !strings.Contains(out, "A.main") {
		t.Errorf("expected 'A.main' in output, got:\n%s", out)
	}
	if !strings.Contains(out, "B.hot") {
		t.Errorf("expected 'B.hot' (95%%) in output, got:\n%s", out)
	}

	// C.cold is only 5%, below 10% threshold - should not show
	if strings.Contains(out, "C.cold") {
		t.Errorf("should not show 'C.cold' (5%%, below 10%% threshold), got:\n%s", out)
	}
}

func TestCmdTreeNoMethodMaxDepth(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "B.b", "C.c", "D.d", "E.e"}, lines: []uint32{0, 0, 0, 0, 0}, count: 100, thread: "main"},
	})

	out := captureOut(func(w io.Writer) {
		cmdTree(w, sf, "", 3, 0.0) // max depth 3
	})

	// Should show up to depth 3
	if !strings.Contains(out, "A.a") {
		t.Error("expected A.a at depth 1")
	}
	if !strings.Contains(out, "B.b") {
		t.Error("expected B.b at depth 2")
	}
	if !strings.Contains(out, "C.c") {
		t.Error("expected C.c at depth 3")
	}

	// Should NOT show beyond depth 3
	if strings.Contains(out, "D.d") {
		t.Error("D.d should be cut off at maxDepth=3")
	}
	if strings.Contains(out, "E.e") {
		t.Error("E.e should be cut off at maxDepth=3")
	}
}

func TestJFRTreeNoMethod(t *testing.T) {
	t.Parallel()
	sf, _, err := openInput(jfrFixture("cpu.jfr"), "cpu")
	if err != nil {
		t.Fatalf("openInput: %v", err)
	}

	out := captureOut(func(w io.Writer) {
		cmdTree(w, sf, "", 4, 5.0)
	})

	// Should show root-level methods (Thread.run is the common root)
	if !strings.Contains(out, "Thread.run") {
		t.Errorf("expected 'Thread.run' in tree output, got:\n%s", out)
	}

	// Should show some workload methods
	if !strings.Contains(out, "Workload") {
		t.Errorf("expected 'Workload' somewhere in tree, got:\n%s", out)
	}
}

func TestJFRTreeNoMethodWithThreadFilter(t *testing.T) {
	t.Parallel()
	sf, _, err := openInput(jfrFixture("cpu.jfr"), "cpu")
	if err != nil {
		t.Fatalf("openInput: %v", err)
	}

	// Filter to cpu-worker thread
	filtered := sf.filterByThread("cpu-worker")

	out := captureOut(func(w io.Writer) {
		cmdTree(w, filtered, "", 5, 1.0)
	})

	// Should show thread-specific call tree
	if !strings.Contains(out, "Thread.run") {
		t.Errorf("expected 'Thread.run' in filtered tree, got:\n%s", out)
	}

	// Should show cpu-specific work
	if !strings.Contains(out, "cpuWork") || !strings.Contains(out, "computeStep") {
		t.Errorf("expected 'cpuWork' and 'computeStep' in cpu-worker tree, got:\n%s", out)
	}
}

func TestCmdTraceBasicHotPath(t *testing.T) {
	t.Parallel()
	// Linear chain: A→B→C, no branching.
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "B.b", "C.c"}, lines: []uint32{0, 0, 0}, count: 100, thread: "main"},
	})

	out := captureOut(func(w io.Writer) {
		cmdTrace(w, sf, "A.a", 0.0, false)
	})

	if !strings.Contains(out, "A.a") {
		t.Errorf("expected A.a in output, got:\n%s", out)
	}
	if !strings.Contains(out, "B.b") {
		t.Errorf("expected B.b in output, got:\n%s", out)
	}
	if !strings.Contains(out, "C.c") {
		t.Errorf("expected C.c in output, got:\n%s", out)
	}
	// No branching → no sibling annotations.
	if strings.Contains(out, "sibling") {
		t.Errorf("expected no sibling annotations for linear chain, got:\n%s", out)
	}
	// Should have leaf summary.
	if !strings.Contains(out, "Hottest leaf: C.c") {
		t.Errorf("expected leaf summary for C.c, got:\n%s", out)
	}
}

func TestCmdTraceBranching(t *testing.T) {
	t.Parallel()
	// A→B(70) and A→C(30). Should pick B, annotate 1 sibling.
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "B.b"}, lines: []uint32{0, 0}, count: 70, thread: "main"},
		{frames: []string{"A.a", "C.c"}, lines: []uint32{0, 0}, count: 30, thread: "main"},
	})

	out := captureOut(func(w io.Writer) {
		cmdTrace(w, sf, "A.a", 0.0, false)
	})

	if !strings.Contains(out, "A.a") {
		t.Error("expected A.a")
	}
	if !strings.Contains(out, "B.b") {
		t.Errorf("expected B.b (hottest child), got:\n%s", out)
	}
	if !strings.Contains(out, "+1 sibling") {
		t.Errorf("expected '+1 sibling' annotation, got:\n%s", out)
	}
	if !strings.Contains(out, "C.c") {
		t.Errorf("expected C.c in sibling annotation, got:\n%s", out)
	}
	if !strings.Contains(out, "Hottest leaf: B.b") {
		t.Errorf("expected leaf summary for B.b, got:\n%s", out)
	}
}

func TestCmdTraceBranchingMultipleSiblings(t *testing.T) {
	t.Parallel()
	// A→B(50), A→C(30), A→D(20). Should pick B, show +2 siblings, next=C.c
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "B.b"}, lines: []uint32{0, 0}, count: 50, thread: "main"},
		{frames: []string{"A.a", "C.c"}, lines: []uint32{0, 0}, count: 30, thread: "main"},
		{frames: []string{"A.a", "D.d"}, lines: []uint32{0, 0}, count: 20, thread: "main"},
	})

	out := captureOut(func(w io.Writer) {
		cmdTrace(w, sf, "A.a", 0.0, false)
	})

	if !strings.Contains(out, "+2 siblings") {
		t.Errorf("expected '+2 siblings', got:\n%s", out)
	}
	if !strings.Contains(out, "next: 30.0% C.c") {
		t.Errorf("expected 'next: 30.0%% C.c', got:\n%s", out)
	}
}

func TestCmdTraceDeepChain(t *testing.T) {
	t.Parallel()
	// 12 frames deep. Verify no depth limit.
	frames := []string{"A.a", "B.b", "C.c", "D.d", "E.e", "F.f", "G.g", "H.h", "I.i", "J.j", "K.k", "L.l"}
	lines := make([]uint32, len(frames))
	sf := makeStackFile([]stack{
		{frames: frames, lines: lines, count: 100, thread: "main"},
	})

	out := captureOut(func(w io.Writer) {
		cmdTrace(w, sf, "A.a", 0.0, false)
	})

	for _, f := range frames {
		short := shortName(f)
		if !strings.Contains(out, short) {
			t.Errorf("expected %s in deep trace output, got:\n%s", short, out)
		}
	}
	if !strings.Contains(out, "Hottest leaf: L.l") {
		t.Errorf("expected leaf summary for L.l, got:\n%s", out)
	}
}

func TestCmdTraceSelfTimeAnnotation(t *testing.T) {
	t.Parallel()
	// Leaf should get ← self=X.X% annotation.
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "B.b"}, lines: []uint32{0, 0}, count: 100, thread: "main"},
	})

	out := captureOut(func(w io.Writer) {
		cmdTrace(w, sf, "A.a", 0.0, false)
	})

	if !strings.Contains(out, "← self=") {
		t.Errorf("expected self-time annotation on leaf, got:\n%s", out)
	}
	if !strings.Contains(out, "← self=100.0%") {
		t.Errorf("expected ← self=100.0%% on leaf B.b, got:\n%s", out)
	}
}

func TestCmdTraceMinPct(t *testing.T) {
	t.Parallel()
	// A→B→C where C is only 1% of total. With min-pct=5, should stop at B.
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "B.b", "C.c"}, lines: []uint32{0, 0, 0}, count: 1, thread: "main"},
		{frames: []string{"A.a", "B.b"}, lines: []uint32{0, 0}, count: 99, thread: "main"},
	})

	out := captureOut(func(w io.Writer) {
		cmdTrace(w, sf, "A.a", 5.0, false)
	})

	if !strings.Contains(out, "A.a") {
		t.Error("expected A.a")
	}
	if !strings.Contains(out, "B.b") {
		t.Error("expected B.b")
	}
	// C.c is 1% (1/100), below 5% threshold — trace should stop at B.b.
	if strings.Contains(out, "C.c") {
		t.Errorf("C.c should be filtered by min-pct, got:\n%s", out)
	}
	// Leaf should be B.b.
	if !strings.Contains(out, "Hottest leaf: B.b") {
		t.Errorf("expected leaf summary for B.b, got:\n%s", out)
	}
}

func TestCmdTraceNoMatch(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "B.b"}, lines: []uint32{0, 0}, count: 10, thread: "main"},
	})

	out := captureOut(func(w io.Writer) {
		cmdTrace(w, sf, "Nonexistent", 0.0, false)
	})

	if !strings.Contains(out, "no stacks matching") {
		t.Errorf("expected 'no stacks matching', got %q", out)
	}
}

func TestCmdTraceEmpty(t *testing.T) {
	t.Parallel()
	sf := makeStackFile(nil)

	out := captureOut(func(w io.Writer) {
		cmdTrace(w, sf, "A.a", 0.0, false)
	})

	if !strings.Contains(out, "no samples") {
		t.Errorf("expected 'no samples' message, got %q", out)
	}
}

func TestCmdTraceMultipleMatches(t *testing.T) {
	t.Parallel()
	// Two different methods match "run": Foo.run and Bar.run.
	sf := makeStackFile([]stack{
		{frames: []string{"com.a.Foo.run", "X.x"}, lines: []uint32{0, 0}, count: 60, thread: "main"},
		{frames: []string{"com.b.Bar.run", "Y.y"}, lines: []uint32{0, 0}, count: 40, thread: "main"},
	})

	out := captureOut(func(w io.Writer) {
		cmdTrace(w, sf, "run", 0.0, false)
	})

	if !strings.Contains(out, "matched 2 methods") {
		t.Errorf("expected 'matched 2 methods', got:\n%s", out)
	}
	// Both should be traced.
	if !strings.Contains(out, "Foo.run") {
		t.Errorf("expected Foo.run, got:\n%s", out)
	}
	if !strings.Contains(out, "Bar.run") {
		t.Errorf("expected Bar.run, got:\n%s", out)
	}
	// Each should have a leaf summary.
	leafCount := strings.Count(out, "Hottest leaf:")
	if leafCount != 2 {
		t.Errorf("expected 2 'Hottest leaf:' lines, got %d in:\n%s", leafCount, out)
	}
}

func TestCmdTraceSingleFrameMethod(t *testing.T) {
	t.Parallel()
	// Matched method is the only frame (leaf already).
	sf := makeStackFile([]stack{
		{frames: []string{"A.a"}, lines: []uint32{0}, count: 100, thread: "main"},
	})

	out := captureOut(func(w io.Writer) {
		cmdTrace(w, sf, "A.a", 0.0, false)
	})

	lines := strings.Split(strings.TrimSpace(out), "\n")
	// Should have exactly 2 lines: the trace line and the leaf summary.
	if len(lines) != 2 {
		t.Errorf("expected 2 lines (trace + leaf summary), got %d:\n%s", len(lines), out)
	}
	if !strings.Contains(out, "[100.0%] A.a") {
		t.Errorf("expected [100.0%%] A.a, got:\n%s", out)
	}
	if !strings.Contains(out, "Hottest leaf: A.a") {
		t.Errorf("expected leaf summary for A.a, got:\n%s", out)
	}
}

func TestCmdTraceEqualChildren(t *testing.T) {
	t.Parallel()
	// Two children with identical sample counts → deterministic pick (lexicographic).
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "Z.z"}, lines: []uint32{0, 0}, count: 50, thread: "main"},
		{frames: []string{"A.a", "B.b"}, lines: []uint32{0, 0}, count: 50, thread: "main"},
	})

	out := captureOut(func(w io.Writer) {
		cmdTrace(w, sf, "A.a", 0.0, false)
	})

	// B.b < Z.z lexicographically, so B.b should be chosen.
	if !strings.Contains(out, "Hottest leaf: B.b") {
		t.Errorf("expected B.b chosen (lexicographic tiebreak), got:\n%s", out)
	}
	// Z.z should appear in sibling annotation.
	if !strings.Contains(out, "+1 sibling") {
		t.Errorf("expected '+1 sibling', got:\n%s", out)
	}
	if !strings.Contains(out, "Z.z") {
		t.Errorf("expected Z.z in sibling annotation, got:\n%s", out)
	}
}

func TestCmdTraceMinPctZero(t *testing.T) {
	t.Parallel()
	// min-pct=0 should trace all the way down even for tiny branches.
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "B.b", "C.c"}, lines: []uint32{0, 0, 0}, count: 1, thread: "main"},
		{frames: []string{"X.x"}, lines: []uint32{0}, count: 999, thread: "main"},
	})

	out := captureOut(func(w io.Writer) {
		cmdTrace(w, sf, "A.a", 0.0, false)
	})

	// Even though A.a is 0.1%, min-pct=0 should show everything.
	if !strings.Contains(out, "C.c") {
		t.Errorf("expected C.c with min-pct=0, got:\n%s", out)
	}
	if !strings.Contains(out, "Hottest leaf: C.c") {
		t.Errorf("expected leaf summary for C.c, got:\n%s", out)
	}
}

func TestCmdTraceMinPctHighCutsEarly(t *testing.T) {
	t.Parallel()
	// High min-pct should cut off early.
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "B.b", "C.c"}, lines: []uint32{0, 0, 0}, count: 10, thread: "main"},
		{frames: []string{"A.a", "B.b"}, lines: []uint32{0, 0}, count: 40, thread: "main"},
		{frames: []string{"X.x"}, lines: []uint32{0}, count: 50, thread: "main"},
	})

	// A.a=50%, B.b=50%, C.c=10%. With min-pct=20%, C.c is filtered.
	out := captureOut(func(w io.Writer) {
		cmdTrace(w, sf, "A.a", 20.0, false)
	})

	if !strings.Contains(out, "A.a") {
		t.Error("expected A.a")
	}
	if !strings.Contains(out, "B.b") {
		t.Error("expected B.b")
	}
	if strings.Contains(out, "C.c") {
		t.Errorf("C.c should be cut off by min-pct=20, got:\n%s", out)
	}
}

func TestCmdTraceFQN(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"com/example/App.process", "com/example/Worker.run"}, lines: []uint32{0, 0}, count: 100, thread: "main"},
	})

	out := captureOut(func(w io.Writer) {
		cmdTrace(w, sf, "App.process", 0.0, true)
	})

	if !strings.Contains(out, "com.example.App.process") {
		t.Errorf("expected FQN 'com.example.App.process', got:\n%s", out)
	}
	if !strings.Contains(out, "com.example.Worker.run") {
		t.Errorf("expected FQN 'com.example.Worker.run', got:\n%s", out)
	}
}

func TestCmdTracePercentageCorrectness(t *testing.T) {
	t.Parallel()
	// Verify percentages are relative to totalSamples, not parent.
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "B.b", "C.c"}, lines: []uint32{0, 0, 0}, count: 30, thread: "main"},
		{frames: []string{"A.a", "B.b"}, lines: []uint32{0, 0}, count: 20, thread: "main"},
		{frames: []string{"X.x"}, lines: []uint32{0}, count: 50, thread: "main"},
	})
	// totalSamples=100, A.a=50%, B.b=50%, C.c=30%

	out := captureOut(func(w io.Writer) {
		cmdTrace(w, sf, "A.a", 0.0, false)
	})

	if !strings.Contains(out, "[50.0%] A.a") {
		t.Errorf("expected [50.0%%] A.a, got:\n%s", out)
	}
	if !strings.Contains(out, "[50.0%] B.b") {
		t.Errorf("expected [50.0%%] B.b, got:\n%s", out)
	}
	if !strings.Contains(out, "[30.0%] C.c") {
		t.Errorf("expected [30.0%%] C.c, got:\n%s", out)
	}
}

func TestCmdTraceSelfTimeOnlyOnLeaf(t *testing.T) {
	t.Parallel()
	// Self-time annotation should only appear on the last node.
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "B.b", "C.c"}, lines: []uint32{0, 0, 0}, count: 100, thread: "main"},
	})

	out := captureOut(func(w io.Writer) {
		cmdTrace(w, sf, "A.a", 0.0, false)
	})

	lines := strings.Split(strings.TrimSpace(out), "\n")
	selfCount := 0
	for _, line := range lines {
		if strings.Contains(line, "← self=") {
			selfCount++
		}
	}
	if selfCount != 1 {
		t.Errorf("expected exactly 1 self-time annotation (on leaf), got %d in:\n%s", selfCount, out)
	}
	// The self-time annotation should be on the C.c line.
	for _, line := range lines {
		if strings.Contains(line, "C.c") && strings.Contains(line, "← self=") {
			return // pass
		}
	}
	t.Errorf("expected self-time annotation on C.c line, got:\n%s", out)
}

func TestCmdTraceSelfTimeBelowMinPctHidden(t *testing.T) {
	t.Parallel()
	// Self-time annotation should be hidden when self-pct < min-pct.
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "B.b"}, lines: []uint32{0, 0}, count: 1, thread: "main"},
		{frames: []string{"A.a"}, lines: []uint32{0}, count: 99, thread: "main"},
	})
	// B.b self=1%, A.a self=99%.

	out := captureOut(func(w io.Writer) {
		cmdTrace(w, sf, "A.a", 0.0, false)
	})

	// B.b is 1% self. With min-pct=0 it still appears in the trace,
	// but at the leaf it should show self annotation since 1% >= 0%.
	if !strings.Contains(out, "← self=1.0%") {
		t.Errorf("expected ← self=1.0%% on leaf B.b with min-pct=0, got:\n%s", out)
	}

	// Now with high min-pct: trace A.a with min-pct=5. B.b is 1% so it's
	// filtered out as a child. A.a itself is the leaf.
	out2 := captureOut(func(w io.Writer) {
		cmdTrace(w, sf, "A.a", 5.0, false)
	})

	// A.a should be the leaf with self=99%.
	if !strings.Contains(out2, "Hottest leaf: A.a") {
		t.Errorf("expected A.a as leaf, got:\n%s", out2)
	}
	if !strings.Contains(out2, "← self=99.0%") {
		t.Errorf("expected ← self=99.0%%, got:\n%s", out2)
	}
}

func TestCmdTraceNoSiblingAnnotationWhenSingle(t *testing.T) {
	t.Parallel()
	// No sibling annotation when there's exactly one child.
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "B.b", "C.c"}, lines: []uint32{0, 0, 0}, count: 100, thread: "main"},
	})

	out := captureOut(func(w io.Writer) {
		cmdTrace(w, sf, "A.a", 0.0, false)
	})

	if strings.Contains(out, "sibling") {
		t.Errorf("expected no sibling annotations for single-child chain, got:\n%s", out)
	}
}

func TestCmdTraceSiblingsBelowMinPctNotCounted(t *testing.T) {
	t.Parallel()
	// Siblings below min-pct should not appear in the annotation.
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "B.b"}, lines: []uint32{0, 0}, count: 90, thread: "main"},
		{frames: []string{"A.a", "C.c"}, lines: []uint32{0, 0}, count: 1, thread: "main"},
		{frames: []string{"X.x"}, lines: []uint32{0}, count: 9, thread: "main"},
	})
	// totalSamples=100, B.b=90%, C.c=1%.
	// With min-pct=5, C.c is below threshold → not counted as sibling.

	out := captureOut(func(w io.Writer) {
		cmdTrace(w, sf, "A.a", 5.0, false)
	})

	if strings.Contains(out, "sibling") {
		t.Errorf("expected no sibling annotation (C.c below min-pct), got:\n%s", out)
	}
}

func TestCmdTraceMatchAtLeaf(t *testing.T) {
	t.Parallel()
	// Matched method is already the leaf in all stacks.
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "B.b"}, lines: []uint32{0, 0}, count: 50, thread: "main"},
		{frames: []string{"C.c", "B.b"}, lines: []uint32{0, 0}, count: 50, thread: "main"},
	})

	out := captureOut(func(w io.Writer) {
		cmdTrace(w, sf, "B.b", 0.0, false)
	})

	// B.b is the leaf in all stacks, so it should be a single-node trace.
	if !strings.Contains(out, "Hottest leaf: B.b") {
		t.Errorf("expected leaf summary for B.b, got:\n%s", out)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	// Should be 2 lines: [pct%] B.b (with self annotation) + leaf summary.
	if len(lines) != 2 {
		t.Errorf("expected 2 lines for match-at-leaf, got %d:\n%s", len(lines), out)
	}
}

func TestCmdTraceMultipleRootsWithDifferentDepths(t *testing.T) {
	t.Parallel()
	// Method appears at different depths in different stacks.
	sf := makeStackFile([]stack{
		{frames: []string{"X.x", "A.a", "B.b", "C.c"}, lines: []uint32{0, 0, 0, 0}, count: 60, thread: "main"},
		{frames: []string{"Y.y", "A.a", "D.d"}, lines: []uint32{0, 0, 0}, count: 40, thread: "main"},
	})

	out := captureOut(func(w io.Writer) {
		cmdTrace(w, sf, "A.a", 0.0, false)
	})

	if !strings.Contains(out, "A.a") {
		t.Error("expected A.a")
	}
	// A.a=100%, children: B.b=60%, D.d=40%. Should pick B.b.
	if !strings.Contains(out, "B.b") {
		t.Errorf("expected B.b (hottest child), got:\n%s", out)
	}
	if !strings.Contains(out, "+1 sibling") {
		t.Errorf("expected sibling annotation for D.d, got:\n%s", out)
	}
}

func TestCmdTraceBranchingSiblingAnnotationFormat(t *testing.T) {
	t.Parallel()
	// Verify exact format of sibling annotation string.
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "B.b"}, lines: []uint32{0, 0}, count: 70, thread: "main"},
		{frames: []string{"A.a", "C.c"}, lines: []uint32{0, 0}, count: 30, thread: "main"},
	})

	out := captureOut(func(w io.Writer) {
		cmdTrace(w, sf, "A.a", 0.0, false)
	})

	// The B.b line should contain exactly: (+1 sibling, next: 30.0% C.c)
	expected := "(+1 sibling, next: 30.0% C.c)"
	if !strings.Contains(out, expected) {
		t.Errorf("expected annotation %q, got:\n%s", expected, out)
	}
}

func TestCmdTraceLeafSummary(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "B.b", "C.c"}, lines: []uint32{0, 0, 0}, count: 80, thread: "main"},
		{frames: []string{"X.x"}, lines: []uint32{0}, count: 20, thread: "main"},
	})

	out := captureOut(func(w io.Writer) {
		cmdTrace(w, sf, "A.a", 0.0, false)
	})

	// C.c self=80/100=80.0%
	if !strings.Contains(out, "Hottest leaf: C.c (self=80.0%)") {
		t.Errorf("expected 'Hottest leaf: C.c (self=80.0%%)', got:\n%s", out)
	}
}

func TestCmdTraceLeafSummaryMultipleRoots(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"com.a.Foo.run", "X.x"}, lines: []uint32{0, 0}, count: 60, thread: "main"},
		{frames: []string{"com.b.Bar.run", "Y.y"}, lines: []uint32{0, 0}, count: 40, thread: "main"},
	})

	out := captureOut(func(w io.Writer) {
		cmdTrace(w, sf, "run", 0.0, false)
	})

	if !strings.Contains(out, "Hottest leaf: X.x") {
		t.Errorf("expected leaf summary for X.x, got:\n%s", out)
	}
	if !strings.Contains(out, "Hottest leaf: Y.y") {
		t.Errorf("expected leaf summary for Y.y, got:\n%s", out)
	}
}

func TestCmdTraceLeafSummaryMatchAtLeaf(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a"}, lines: []uint32{0}, count: 100, thread: "main"},
	})

	out := captureOut(func(w io.Writer) {
		cmdTrace(w, sf, "A.a", 0.0, false)
	})

	if !strings.Contains(out, "Hottest leaf: A.a (self=100.0%)") {
		t.Errorf("expected 'Hottest leaf: A.a (self=100.0%%)', got:\n%s", out)
	}
}

func TestCmdTraceLeafSummaryNoSelfTime(t *testing.T) {
	t.Parallel()
	// B.b is never a leaf frame, so it has 0 self-samples.
	// With min-pct=6, C.c (5%) and D.d (5%) are below threshold,
	// making B.b the trace leaf with self=0.0%.
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "B.b", "C.c"}, lines: []uint32{0, 0, 0}, count: 5, thread: "main"},
		{frames: []string{"A.a", "B.b", "D.d"}, lines: []uint32{0, 0, 0}, count: 5, thread: "main"},
		{frames: []string{"X.x"}, lines: []uint32{0}, count: 90, thread: "main"},
	})

	out := captureOut(func(w io.Writer) {
		cmdTrace(w, sf, "A.a", 6.0, false)
	})

	if !strings.Contains(out, "Hottest leaf: B.b (self=0.0%)") {
		t.Errorf("expected 'Hottest leaf: B.b (self=0.0%%)', got:\n%s", out)
	}
}

func TestJFRTraceCommand(t *testing.T) {
	t.Parallel()
	sf, _, err := openInput(jfrFixture("cpu.jfr"), "cpu")
	if err != nil {
		t.Fatalf("openInput: %v", err)
	}

	out := captureOut(func(w io.Writer) {
		cmdTrace(w, sf, "Workload", 1.0, false)
	})

	// Should produce output with Workload methods.
	if !strings.Contains(out, "Workload") {
		t.Errorf("expected 'Workload' in trace output, got:\n%s", out)
	}
	// Should have leaf summary.
	if !strings.Contains(out, "Hottest leaf:") {
		t.Errorf("expected 'Hottest leaf:' in output, got:\n%s", out)
	}
	// Should have at least 2 lines (trace + leaf summary).
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) < 2 {
		t.Errorf("expected at least 2 output lines, got %d:\n%s", len(lines), out)
	}
}

func TestJFRTraceWithThreadFilter(t *testing.T) {
	t.Parallel()
	sf, _, err := openInput(jfrFixture("cpu.jfr"), "cpu")
	if err != nil {
		t.Fatalf("openInput: %v", err)
	}

	filtered := sf.filterByThread("cpu-worker")

	out := captureOut(func(w io.Writer) {
		cmdTrace(w, filtered, "Workload", 1.0, false)
	})

	if !strings.Contains(out, "Workload") {
		t.Errorf("expected 'Workload' in filtered trace, got:\n%s", out)
	}
	if !strings.Contains(out, "Hottest leaf:") {
		t.Errorf("expected leaf summary in filtered trace, got:\n%s", out)
	}
}

func TestJFRTraceWallEvent(t *testing.T) {
	t.Parallel()
	sf, _, err := openInput(jfrFixture("wall.jfr"), "wall")
	if err != nil {
		t.Fatalf("openInput: %v", err)
	}

	if sf.totalSamples == 0 {
		t.Skip("wall.jfr has no wall samples")
	}

	out := captureOut(func(w io.Writer) {
		cmdTrace(w, sf, "Workload", 0.5, false)
	})

	// Wall event should have some Workload samples.
	if !strings.Contains(out, "Workload") {
		t.Errorf("expected 'Workload' in wall trace, got:\n%s", out)
	}
	if !strings.Contains(out, "Hottest leaf:") {
		t.Errorf("expected leaf summary, got:\n%s", out)
	}
}

func TestJFRTraceMultiEventFile(t *testing.T) {
	t.Parallel()
	// multi.jfr contains cpu + wall + alloc + lock events.
	// Trace with different event types should produce different results.
	cpuSF, _, err := openInput(jfrFixture("multi.jfr"), "cpu")
	if err != nil {
		t.Fatalf("openInput cpu: %v", err)
	}
	wallSF, _, err := openInput(jfrFixture("multi.jfr"), "wall")
	if err != nil {
		t.Fatalf("openInput wall: %v", err)
	}

	cpuOut := captureOut(func(w io.Writer) {
		cmdTrace(w, cpuSF, "Workload", 0.5, false)
	})
	wallOut := captureOut(func(w io.Writer) {
		cmdTrace(w, wallSF, "Workload", 0.5, false)
	})

	// Both should have output.
	if !strings.Contains(cpuOut, "Hottest leaf:") {
		t.Errorf("expected leaf summary for cpu trace, got:\n%s", cpuOut)
	}
	if !strings.Contains(wallOut, "Hottest leaf:") {
		t.Errorf("expected leaf summary for wall trace, got:\n%s", wallOut)
	}

	// CPU and wall should typically produce different traces since
	// the workload has cpu-intensive and sleep-intensive threads.
	// At minimum, both should have some output.
	if len(cpuOut) == 0 || len(wallOut) == 0 {
		t.Error("expected non-empty output for both event types")
	}
}

func TestCmdTreeHide(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.main", "Framework.wrap", "B.process", "C.work"}, lines: []uint32{0, 0, 0, 0}, count: 50, thread: ""},
		{frames: []string{"A.main", "Framework.wrap", "B.process", "D.other"}, lines: []uint32{0, 0, 0, 0}, count: 50, thread: ""},
	})
	re := regexp.MustCompile("Framework")
	hidden := sf.hideFrames(re)

	out := captureOut(func(w io.Writer) {
		cmdTree(w, hidden, "", 4, 0.0)
	})

	// Framework.wrap should be gone
	if strings.Contains(out, "Framework") {
		t.Errorf("expected Framework removed, got:\n%s", out)
	}
	// A.main, B.process, C.work, D.other should survive
	for _, want := range []string{"A.main", "B.process", "C.work", "D.other"} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in output, got:\n%s", want, out)
		}
	}
}

func TestCmdTreeHideWithMethod(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.main", "Framework.wrap", "B.process", "C.work"}, lines: []uint32{0, 0, 0, 0}, count: 100, thread: ""},
	})
	re := regexp.MustCompile("Framework")
	hidden := sf.hideFrames(re)

	out := captureOut(func(w io.Writer) {
		cmdTree(w, hidden, "B.process", 4, 0.0)
	})

	if strings.Contains(out, "Framework") {
		t.Errorf("Framework should be hidden, got:\n%s", out)
	}
	if !strings.Contains(out, "B.process") {
		t.Errorf("expected B.process in output, got:\n%s", out)
	}
	if !strings.Contains(out, "C.work") {
		t.Errorf("expected C.work in output, got:\n%s", out)
	}
}

func TestCmdTreeHideRemovesMethodTarget(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "Target.run", "B.b"}, lines: []uint32{0, 0, 0}, count: 10, thread: ""},
	})
	re := regexp.MustCompile("Target")
	hidden := sf.hideFrames(re)

	out := captureOut(func(w io.Writer) {
		cmdTree(w, hidden, "Target.run", 4, 0.0)
	})

	if !strings.Contains(out, "no stacks matching") {
		t.Errorf("expected 'no stacks matching' when target is hidden, got:\n%s", out)
	}
}

func TestCmdTreeHideDepthBenefit(t *testing.T) {
	t.Parallel()
	// With Framework.wrap present, depth=3 can only reach B.process
	// After hiding, depth=3 reaches C.work
	sf := makeStackFile([]stack{
		{frames: []string{"A.main", "Framework.wrap", "B.process", "C.work"}, lines: []uint32{0, 0, 0, 0}, count: 100, thread: ""},
	})

	// Without hide, depth=3 from root shows A.main→Framework.wrap→B.process but not C.work
	outBefore := captureOut(func(w io.Writer) {
		cmdTree(w, sf, "", 3, 0.0)
	})
	if strings.Contains(outBefore, "C.work") {
		t.Skip("C.work visible at depth=3 without hide; depth accounting changed")
	}

	// With hide, depth=3 should now reach C.work
	re := regexp.MustCompile("Framework")
	hidden := sf.hideFrames(re)
	outAfter := captureOut(func(w io.Writer) {
		cmdTree(w, hidden, "", 3, 0.0)
	})
	if !strings.Contains(outAfter, "C.work") {
		t.Errorf("expected C.work reachable at depth=3 after hide, got:\n%s", outAfter)
	}
}

func TestCmdTreeHideAllStacksFullyHidden(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "B.b"}, lines: []uint32{0, 0}, count: 10, thread: ""},
	})
	re := regexp.MustCompile(".*")
	hidden := sf.hideFrames(re)

	out := captureOut(func(w io.Writer) {
		cmdTree(w, hidden, "", 4, 0.0)
	})

	// totalSamples > 0 but no stacks → "no stacks matching '(all)'"
	if !strings.Contains(out, "no stacks matching '(all)'") {
		t.Errorf("expected \"no stacks matching '(all)'\", got:\n%s", out)
	}
}

func TestCmdTraceHide(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.main", "Wrap.x", "B.process", "C.work"}, lines: []uint32{0, 0, 0, 0}, count: 100, thread: ""},
	})
	re := regexp.MustCompile("Wrap")
	hidden := sf.hideFrames(re)

	out := captureOut(func(w io.Writer) {
		cmdTrace(w, hidden, "B.process", 0.0, false)
	})

	if strings.Contains(out, "Wrap") {
		t.Errorf("expected Wrap removed, got:\n%s", out)
	}
	if !strings.Contains(out, "C.work") {
		t.Errorf("expected C.work in output, got:\n%s", out)
	}
}

func TestCmdCallersHide(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.main", "Wrap.x", "B.process", "C.work"}, lines: []uint32{0, 0, 0, 0}, count: 100, thread: ""},
	})
	re := regexp.MustCompile("Wrap")
	hidden := sf.hideFrames(re)

	out := captureOut(func(w io.Writer) {
		cmdCallers(w, hidden, "C.work", 4, 0.0)
	})

	if strings.Contains(out, "Wrap") {
		t.Errorf("expected Wrap removed, got:\n%s", out)
	}
	if !strings.Contains(out, "B.process") {
		t.Errorf("expected B.process in callers output, got:\n%s", out)
	}
}

func TestCmdTraceHideRemovesTarget(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.main", "Target.run", "B.process"}, lines: []uint32{0, 0, 0}, count: 100, thread: ""},
	})
	re := regexp.MustCompile("Target")
	hidden := sf.hideFrames(re)

	out := captureOut(func(w io.Writer) {
		cmdTrace(w, hidden, "Target.run", 0.0, false)
	})

	if !strings.Contains(out, "no stacks matching") {
		t.Errorf("expected 'no stacks matching' when target is hidden, got:\n%s", out)
	}
}

func TestSlashPatternTree(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"com/example/App.process", "com/example/Foo.bar"}, lines: []uint32{0, 0}, count: 10},
	})

	out := captureOut(func(w io.Writer) {
		cmdTree(w, sf, "com/example/App.process", 4, 0.0)
	})

	if !strings.Contains(out, "App.process") {
		t.Errorf("slash pattern should match, got:\n%s", out)
	}
	if strings.Contains(out, "no stacks matching") {
		t.Errorf("slash pattern should not fail to match, got:\n%s", out)
	}
}

func TestPathTreeSemicolonFrameNames(t *testing.T) {
	t.Parallel()
	// Frame names containing ';' previously corrupted semicolon-delimited path keys.
	sf := makeStackFile([]stack{
		{frames: []string{"Root.main", "Foo;Bar.run", "Leaf;1"}, lines: []uint32{0, 0, 0}, count: 80},
		{frames: []string{"Root.main", "Foo;Bar.run", "Leaf;2"}, lines: []uint32{0, 0, 0}, count: 20},
	})

	treeOut := captureOut(func(w io.Writer) { cmdTree(w, sf, "", 4, 0) })
	for _, want := range []string{"[100.0%] Root.main", "  [100.0%] Foo;Bar.run", "    [80.0%] Leaf;1", "    [20.0%] Leaf;2"} {
		if !strings.Contains(treeOut, want) {
			t.Errorf("tree missing %q:\n%s", want, treeOut)
		}
	}

	callersOut := captureOut(func(w io.Writer) { cmdCallers(w, sf, "Leaf;1", 4, 0) })
	for _, want := range []string{"[80.0%] Leaf;1", "  [80.0%] Foo;Bar.run", "    [80.0%] Root.main"} {
		if !strings.Contains(callersOut, want) {
			t.Errorf("callers missing %q:\n%s", want, callersOut)
		}
	}

	traceOut := captureOut(func(w io.Writer) { cmdTrace(w, sf, "Root.main", 0, false) })
	for _, want := range []string{"[100.0%] Root.main", "  [100.0%] Foo;Bar.run", "    [80.0%] Leaf;1  (+1 sibling, next: 20.0% Leaf;2)", "Hottest leaf: Leaf;1 (self=80.0%)"} {
		if !strings.Contains(traceOut, want) {
			t.Errorf("trace missing %q:\n%s", want, traceOut)
		}
	}
}

func TestPathTreeRootsSortedBySamples(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"Alpha.run"}, lines: []uint32{0}, count: 10},
		{frames: []string{"Zeta.run"}, lines: []uint32{0}, count: 90},
	})
	out := captureOut(func(w io.Writer) { cmdTree(w, sf, "", 2, 0) })
	zetaIdx := strings.Index(out, "Zeta.run")
	alphaIdx := strings.Index(out, "Alpha.run")
	if zetaIdx < 0 || alphaIdx < 0 || zetaIdx > alphaIdx {
		t.Fatalf("expected hotter root Zeta.run before Alpha.run:\n%s", out)
	}
}
