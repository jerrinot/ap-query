package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestSampleSetAggregatedAndTimedParity(t *testing.T) {
	t.Parallel()
	events := []timedEvent{
		{offsetNanos: 1_000_000_000, stackKey: "Root;Work;Hot", frames: []string{"Root", "Work", "Hot"}, lines: []uint32{0, 0, 0}, thread: "worker-1", weight: 5},
		{offsetNanos: 2_000_000_000, stackKey: "Root;java/lang/Object.wait", frames: []string{"Root", "java/lang/Object.wait"}, lines: []uint32{0, 0}, thread: "worker-1", weight: 3},
		{offsetNanos: 3_000_000_000, stackKey: "Root;Other", frames: []string{"Root", "Other"}, lines: []uint32{0, 0}, thread: "main", weight: 2},
	}
	agg := newAggregatedSamples(buildStackFileFromTimed(events))
	timed := newTimedSamples(events)

	if agg.totalSamples() != 10 || timed.totalSamples() != 10 {
		t.Fatalf("totalSamples mismatch: agg=%d timed=%d", agg.totalSamples(), timed.totalSamples())
	}

	// Thread filter parity.
	if gotA, gotT := agg.filterThread("worker").totalSamples(), timed.filterThread("worker").totalSamples(); gotA != 8 || gotT != 8 {
		t.Fatalf("filterThread mismatch: agg=%d timed=%d", gotA, gotT)
	}

	// Idle filter parity.
	if gotA, gotT := agg.filterIdle().totalSamples(), timed.filterIdle().totalSamples(); gotA != 7 || gotT != 7 {
		t.Fatalf("filterIdle mismatch: agg=%d timed=%d", gotA, gotT)
	}

	// Hide frames preserves totalSamples denominator and aligns lines/stackKey on both paths.
	re := regexp.MustCompile(`^Work$`)
	aggHidden := agg.hideFrames(re)
	timedHidden := timed.hideFrames(re)
	if aggHidden.totalSamples() != 10 || timedHidden.totalSamples() != 10 {
		t.Fatalf("hideFrames totalSamples mismatch: agg=%d timed=%d", aggHidden.totalSamples(), timedHidden.totalSamples())
	}
	for _, st := range aggHidden.stacks().stacks {
		for _, fr := range st.frames {
			if fr == "Work" {
				t.Fatalf("aggregated hideFrames did not remove Work")
			}
		}
	}
	for _, e := range timedHidden.timed {
		if len(e.frames) != len(e.lines) {
			t.Fatalf("timed hideFrames misaligned lines: frames=%v lines=%v", e.frames, e.lines)
		}
		for _, fr := range e.frames {
			if fr == "Work" {
				t.Fatalf("timed hideFrames did not remove Work")
			}
		}
	}
	// Materializing hidden timed stacks must align lines, merge identical stacks, and keep totalSamples.
	timedMerge := newTimedSamples([]timedEvent{
		{offsetNanos: 1, stackKey: "Root:1;Wrap1:2;Leaf:3", frames: []string{"Root", "Wrap1", "Leaf"}, lines: []uint32{1, 2, 3}, thread: "t1", weight: 4},
		{offsetNanos: 2, stackKey: "Root:1;Wrap2:9;Leaf:3", frames: []string{"Root", "Wrap2", "Leaf"}, lines: []uint32{1, 9, 3}, thread: "t1", weight: 6},
		{offsetNanos: 3, stackKey: "Wrap1:5", frames: []string{"Wrap1"}, lines: []uint32{5}, thread: "t1", weight: 2},
	}).hideFrames(regexp.MustCompile(`^Wrap`))
	mergedSF := timedMerge.stacks()
	if mergedSF.totalSamples != 12 {
		t.Fatalf("expected totalSamples=12 (including fully-hidden stack), got %d", mergedSF.totalSamples)
	}
	if len(mergedSF.stacks) != 1 || mergedSF.stacks[0].count != 10 {
		t.Fatalf("expected 1 merged stack with count=10, got %+v", mergedSF.stacks)
	}
	if len(mergedSF.stacks[0].frames) != 2 || len(mergedSF.stacks[0].lines) != 2 || mergedSF.stacks[0].lines[1] != 3 {
		t.Fatalf("expected aligned frames/lines [Root:1 Leaf:3], got frames=%v lines=%v", mergedSF.stacks[0].frames, mergedSF.stacks[0].lines)
	}
}

func TestLoadRecordingAllFormats(t *testing.T) {
	t.Parallel()
	// Collapsed file
	dir := t.TempDir()
	collapsedPath := filepath.Join(dir, "sample.txt")
	mustNoErr(t, os.WriteFile(collapsedPath, []byte("A;B 4\n"), 0644))
	rec, err := loadRecording(collapsedPath, strings.NewReader(""), loadOpts{events: allEventTypes()})
	mustNoErr(t, err)
	if rec.format != formatCollapsed || rec.hasMetadata() || rec.sampleSet("cpu", false).totalSamples() != 4 {
		t.Fatalf("unexpected collapsed recording: %+v", rec)
	}

	// Collapsed stdin
	rec, err = loadRecording("-", strings.NewReader("X;Y 6\n"), loadOpts{events: allEventTypes()})
	mustNoErr(t, err)
	if rec.format != formatCollapsed || rec.hasMetadata() || rec.sampleSet("cpu", false).totalSamples() != 6 {
		t.Fatalf("unexpected stdin collapsed recording: %+v", rec)
	}

	// JFR
	rec, err = loadRecording(jfrFixture("cpu.jfr"), strings.NewReader(""), loadOpts{events: allEventTypes(), collectTimed: true})
	mustNoErr(t, err)
	if rec.format != formatJFR || !rec.hasMetadata() || !rec.sampleSet("cpu", true).hasTimed || rec.sampleSet("cpu", true).totalSamples() == 0 {
		t.Fatalf("unexpected JFR recording: format=%v meta=%v samples=%d", rec.format, rec.hasMetadata(), rec.sampleSet("cpu", true).totalSamples())
	}

	// pprof
	rec, err = loadRecording(pprofCPUFixture, strings.NewReader(""), loadOpts{events: allEventTypes()})
	mustNoErr(t, err)
	if rec.format != formatPprof || !rec.hasMetadata() {
		t.Fatalf("unexpected pprof recording: format=%v meta=%v", rec.format, rec.hasMetadata())
	}
}

func TestStarlarkTimedFilterAndDuringDoNotMutateParent(t *testing.T) {
	t.Parallel()
	out := mustRunScript(t, `
p = open("testdata/user-events.jfr", start="0s")
orig = p.samples
d = p.during("demo.write")
f = p.filter(lambda s: "busy" in s.leaf.name)
g = p.group_by(lambda s: s.thread)
g_total = 0
for v in g.values():
    g_total += v.samples
t_total = 0
for b in f.timeline(buckets=3):
    t_total += b.samples
print(p.samples == orig, d.samples > 0, f.samples > 0, g_total == orig)
print(t_total == f.samples)
`)
	if out != "True True True True\nTrue\n" {
		t.Fatalf("unexpected output: %q", out)
	}
}
