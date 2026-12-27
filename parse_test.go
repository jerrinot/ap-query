package main

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestShortName(t *testing.T) {
	t.Parallel()
	tests := []struct {
		input string
		want  string
	}{
		{"com/example/App.process", "App.process"},
		{"com.example.App.process", "App.process"},
		{"App.process", "App.process"},
		{"process", "process"},
		{"a.b.c.D.run", "D.run"},

		// Native frames from shared libraries
		{"libc.so.6.__sched_yield", "__sched_yield"},
		{"libc.so.6.epoll_wait", "epoll_wait"},
		{"libc.so.6.__futex_abstimed_wait_common", "__futex_abstimed_wait_common"},
		{"libasyncProfiler.so.WallClock::signalHandler", "WallClock::signalHandler"},
		{"libquestdb.so.Java_io_questdb_std_Vect_binarySearch64Bit", "Java_io_questdb_std_Vect_binarySearch64Bit"},
		{"libstdc++.so.6.some_function", "some_function"},
		{"ld-linux-x86-64.so.2.dl_main", "dl_main"},
		{"libpthread.so.0.__pthread_mutex_lock", "__pthread_mutex_lock"},
	}
	for _, tt := range tests {
		got := shortName(tt.input)
		if got != tt.want {
			t.Errorf("shortName(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

func TestMatchesMethod(t *testing.T) {
	t.Parallel()
	tests := []struct {
		frame   string
		pattern string
		want    bool
	}{
		{"com/example/App.process", "App.process", true},
		{"com/example/App.process", "process", true},
		{"com/example/App.process", "com.example", true},
		{"com/example/App.process", "Foo.bar", false},
		{"com.example.App.process", "App.process", true},
	}
	for _, tt := range tests {
		got := matchesMethod(tt.frame, tt.pattern)
		if got != tt.want {
			t.Errorf("matchesMethod(%q, %q) = %v, want %v", tt.frame, tt.pattern, got, tt.want)
		}
	}
}

func TestStackLinesParallel(t *testing.T) {
	t.Parallel()
	// Verify that lines slice is parallel to frames
	s := stack{
		frames: []string{"A.a", "B.b", "C.c"},
		lines:  []uint32{10, 0, 42},
		count:  5,
	}
	if len(s.frames) != len(s.lines) {
		t.Errorf("frames len %d != lines len %d", len(s.frames), len(s.lines))
	}
	if s.lines[0] != 10 {
		t.Errorf("lines[0] = %d, want 10", s.lines[0])
	}
	if s.lines[2] != 42 {
		t.Errorf("lines[2] = %d, want 42", s.lines[2])
	}
}

func TestParseCollapsedBasic(t *testing.T) {
	t.Parallel()
	r := strings.NewReader("A;B;C 10\nX;Y 5\n")
	sf, err := parseCollapsed(r)
	if err != nil {
		t.Fatal(err)
	}
	if len(sf.stacks) != 2 {
		t.Fatalf("expected 2 stacks, got %d", len(sf.stacks))
	}
	if sf.totalSamples != 15 {
		t.Errorf("totalSamples=%d, want 15", sf.totalSamples)
	}
	// First stack
	s := sf.stacks[0]
	if len(s.frames) != 3 || s.frames[0] != "A" || s.frames[1] != "B" || s.frames[2] != "C" {
		t.Errorf("stack[0].frames=%v, want [A B C]", s.frames)
	}
	if s.count != 10 {
		t.Errorf("stack[0].count=%d, want 10", s.count)
	}
}

func TestParseCollapsedThreads(t *testing.T) {
	t.Parallel()
	r := strings.NewReader("[main tid=1];A;B 10\n[worker];C 5\n")
	sf, err := parseCollapsed(r)
	if err != nil {
		t.Fatal(err)
	}
	if len(sf.stacks) != 2 {
		t.Fatalf("expected 2 stacks, got %d", len(sf.stacks))
	}
	if sf.stacks[0].thread != "main" {
		t.Errorf("stack[0].thread=%q, want \"main\"", sf.stacks[0].thread)
	}
	if sf.stacks[1].thread != "worker" {
		t.Errorf("stack[1].thread=%q, want \"worker\"", sf.stacks[1].thread)
	}
	// Frames should not include the thread marker
	if sf.stacks[0].frames[0] != "A" {
		t.Errorf("stack[0].frames[0]=%q, want \"A\"", sf.stacks[0].frames[0])
	}
}

func TestParseCollapsedLineAnnotations(t *testing.T) {
	t.Parallel()
	r := strings.NewReader("A.main:10_[0];B.process:42_[j] 100\n")
	sf, err := parseCollapsed(r)
	if err != nil {
		t.Fatal(err)
	}
	if len(sf.stacks) != 1 {
		t.Fatalf("expected 1 stack, got %d", len(sf.stacks))
	}
	s := sf.stacks[0]
	if s.frames[0] != "A.main" || s.frames[1] != "B.process" {
		t.Errorf("frames=%v, want [A.main B.process]", s.frames)
	}
	if s.lines[0] != 10 || s.lines[1] != 42 {
		t.Errorf("lines=%v, want [10 42]", s.lines)
	}
}

func TestParseCollapsedEmptyLines(t *testing.T) {
	t.Parallel()
	r := strings.NewReader("\n\nA;B 10\n\nbadline no count\n\nC;D 5\n\n")
	sf, err := parseCollapsed(r)
	if err != nil {
		t.Fatal(err)
	}
	if len(sf.stacks) != 2 {
		t.Fatalf("expected 2 stacks, got %d", len(sf.stacks))
	}
	if sf.totalSamples != 15 {
		t.Errorf("totalSamples=%d, want 15", sf.totalSamples)
	}
}

func TestParseCollapsedMixedThreads(t *testing.T) {
	t.Parallel()
	r := strings.NewReader("[main tid=1];A;B 10\nC;D 5\n[worker];E 3\n")
	sf, err := parseCollapsed(r)
	if err != nil {
		t.Fatal(err)
	}
	if len(sf.stacks) != 3 {
		t.Fatalf("expected 3 stacks, got %d", len(sf.stacks))
	}
	if sf.stacks[0].thread != "main" {
		t.Errorf("stack[0].thread=%q, want \"main\"", sf.stacks[0].thread)
	}
	if sf.stacks[1].thread != "" {
		t.Errorf("stack[1].thread=%q, want \"\"", sf.stacks[1].thread)
	}
	if sf.stacks[2].thread != "worker" {
		t.Errorf("stack[2].thread=%q, want \"worker\"", sf.stacks[2].thread)
	}
}

func TestDetectFormat(t *testing.T) {
	t.Parallel()
	tests := []struct {
		path string
		want profileFormat
	}{
		{"profile.jfr", formatJFR},
		{"profile.jfr.gz", formatJFR},
		{"profile.JFR", formatJFR},
		{"profile.JFR.GZ", formatJFR},
		{"profile.pb.gz", formatPprof},
		{"profile.pb", formatPprof},
		{"profile.pprof", formatPprof},
		{"profile.pprof.gz", formatPprof},
		{"stacks.txt", formatCollapsed},
		{"stacks.collapsed", formatCollapsed},
		{"stacks.gz", formatCollapsed},
		{"-", formatCollapsed},
		{"unknown", formatCollapsed},
	}
	for _, tt := range tests {
		got := detectFormat(tt.path)
		if got != tt.want {
			t.Errorf("detectFormat(%q) = %v, want %v", tt.path, got, tt.want)
		}
	}
}

func TestFilterByThread(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a"}, lines: []uint32{0}, count: 10, thread: "main"},
		{frames: []string{"B.b"}, lines: []uint32{0}, count: 5, thread: "worker-1"},
		{frames: []string{"C.c"}, lines: []uint32{0}, count: 3, thread: "main-loop"},
	})

	filtered := sf.filterByThread("main")
	if len(filtered.stacks) != 2 {
		t.Errorf("expected 2 stacks matching 'main', got %d", len(filtered.stacks))
	}
	if filtered.totalSamples != 13 {
		t.Errorf("expected totalSamples=13, got %d", filtered.totalSamples)
	}
}

func TestIsIdleLeaf(t *testing.T) {
	t.Parallel()
	tests := []struct {
		frame string
		want  bool
	}{
		{"libc.so.6.__futex_abstimed_wait_common", true},
		{"libc.so.6.__sched_yield", true},
		{"libc.so.6.epoll_wait", true},
		{"java/lang/Thread.sleep", true},
		{"java/lang/Object.wait", true},
		{"java/util/concurrent/locks/LockSupport.park", true},
		{"java/util/concurrent/locks/LockSupport.parkNanos", true},
		{"sun/misc/Unsafe.park", true},
		{"libc.so.6.pthread_cond_wait", true},
		{"libc.so.6.pthread_cond_timedwait", true},
		// JDK variants with numeric suffixes
		{"java/lang/Object.wait0", true},
		{"java/lang/Thread.sleep0", true},

		// Non-idle
		{"io/questdb/mp/Worker.run", false},
		{"java/util/HashMap.resize", false},
		{"libc.so.6.__memmove_avx_unaligned_erms", false},

		// False-positive prevention: class name contains idle class as substring
		{"com/example/TransactionObject.waitFor", false},
		{"com/example/WorkerThread.sleepUntilReady", false},
		{"com/example/MyThread.sleeper", false},
		{"com/example/ObjectMapper.waitForResult", false},
	}
	for _, tt := range tests {
		got := isIdleLeaf(tt.frame)
		if got != tt.want {
			t.Errorf("isIdleLeaf(%q) = %v, want %v", tt.frame, got, tt.want)
		}
	}
}

func TestFilterIdle(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "B.b"}, lines: []uint32{0, 0}, count: 10},
		{frames: []string{"A.a", "java/lang/Thread.sleep"}, lines: []uint32{0, 0}, count: 20},
		{frames: []string{"C.c", "libc.so.6.__futex_abstimed_wait_common"}, lines: []uint32{0, 0}, count: 30},
		{frames: []string{"D.d"}, lines: []uint32{0}, count: 5},
	})

	filtered := sf.filterIdle()
	if len(filtered.stacks) != 2 {
		t.Errorf("expected 2 non-idle stacks, got %d", len(filtered.stacks))
	}
	if filtered.totalSamples != 15 {
		t.Errorf("expected totalSamples=15, got %d", filtered.totalSamples)
	}
}

func TestDisplayNameFQN(t *testing.T) {
	t.Parallel()
	got := displayName("com/example/App.process", true)
	if got != "com.example.App.process" {
		t.Errorf("displayName(fqn=true) = %q, want com.example.App.process", got)
	}
	got = displayName("com/example/App.process", false)
	if got != "App.process" {
		t.Errorf("displayName(fqn=false) = %q, want App.process", got)
	}
}

func TestSplitCollapsedLineEdgeCases(t *testing.T) {
	t.Parallel()
	tests := []struct {
		line      string
		wantStr   string
		wantCount int
	}{
		{"A;B;C 10", "A;B;C", 10},
		{"", "", 0},
		{"nospace", "", 0},
		{"A;B -5", "", 0},
		{"A;B 0", "", 0},
		{"A;B abc", "", 0},
		{" 10", "", 0}, // space at position 0, i < 1
	}
	for _, tt := range tests {
		s, c := splitCollapsedLine(tt.line)
		if s != tt.wantStr || c != tt.wantCount {
			t.Errorf("splitCollapsedLine(%q) = (%q, %d), want (%q, %d)", tt.line, s, c, tt.wantStr, tt.wantCount)
		}
	}
}

func TestParseAnnotatedFrameEdgeCases(t *testing.T) {
	t.Parallel()
	tests := []struct {
		frame    string
		wantName string
		wantLine uint32
	}{
		{"A.main:10_[0]", "A.main", 10},
		{"B.process:42_[j]", "B.process", 42},
		{"plain.method", "plain.method", 0},
		{"Method_[j]", "Method_[j]", 0},         // suffix stripped but no colon
		{"Method:abc_[j]", "Method:abc_[j]", 0}, // non-numeric line
		{"A:10", "A", 10},                       // no _[] suffix, still annotated
	}
	for _, tt := range tests {
		name, line := parseAnnotatedFrame(tt.frame)
		if name != tt.wantName || line != tt.wantLine {
			t.Errorf("parseAnnotatedFrame(%q) = (%q, %d), want (%q, %d)",
				tt.frame, name, line, tt.wantName, tt.wantLine)
		}
	}
}

func TestFilterByThreadEmpty(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a"}, lines: []uint32{0}, count: 10, thread: "main"},
	})

	filtered := sf.filterByThread("")
	if filtered != sf {
		t.Error("filterByThread('') should return same stackFile")
	}
}

func TestParseCollapsedOnlyThreadMarker(t *testing.T) {
	t.Parallel()
	r := strings.NewReader("[main tid=1] 10\n")
	sf, err := parseCollapsed(r)
	if err != nil {
		t.Fatal(err)
	}
	// Line with only a thread marker and no frames should be skipped
	if len(sf.stacks) != 0 {
		t.Errorf("expected 0 stacks, got %d", len(sf.stacks))
	}
}

func TestOpenInputCollapsed(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "stacks.txt")
	mustNoErr(t, os.WriteFile(path, []byte("A;B;C 10\nX;Y 5\n"), 0644))

	sf, hasMetadata, err := openInput(path, "cpu")
	if err != nil {
		t.Fatal(err)
	}
	if hasMetadata {
		t.Error("expected hasMetadata=false for .txt file")
	}
	if len(sf.stacks) != 2 {
		t.Errorf("expected 2 stacks, got %d", len(sf.stacks))
	}
	if sf.totalSamples != 15 {
		t.Errorf("totalSamples=%d, want 15", sf.totalSamples)
	}
}

func TestOpenReaderGzip(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "stacks.txt.gz")

	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	gw.Write([]byte("A;B;C 10\nX;Y 5\n"))
	gw.Close()
	mustNoErr(t, os.WriteFile(path, buf.Bytes(), 0644))

	rc, err := openReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()

	sf, err := parseCollapsed(rc)
	if err != nil {
		t.Fatal(err)
	}
	if len(sf.stacks) != 2 {
		t.Fatalf("expected 2 stacks, got %d", len(sf.stacks))
	}
	if sf.totalSamples != 15 {
		t.Errorf("totalSamples=%d, want 15", sf.totalSamples)
	}
}

func TestOpenInputNonExistent(t *testing.T) {
	t.Parallel()
	_, _, err := openInput("/nonexistent/file.txt", "cpu")
	if err == nil {
		t.Error("expected error for nonexistent file")
	}
}

func TestReadJFRBytesNonExistent(t *testing.T) {
	t.Parallel()
	_, err := readJFRBytes("/nonexistent/file.jfr")
	if err == nil {
		t.Error("expected error for nonexistent file")
	}
}

func TestReadJFRBytesRegular(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "test.jfr")
	content := []byte("fake jfr content")
	mustNoErr(t, os.WriteFile(path, content, 0644))

	data, err := readJFRBytes(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, content) {
		t.Errorf("content = %q, want %q", data, content)
	}
}

func TestReadJFRBytesGzip(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "test.jfr.gz")

	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	gw.Write([]byte("fake jfr content"))
	gw.Close()
	mustNoErr(t, os.WriteFile(path, buf.Bytes(), 0644))

	data, err := readJFRBytes(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "fake jfr content" {
		t.Errorf("content = %q, want 'fake jfr content'", data)
	}
}

func TestOpenReaderPlainFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "stacks.txt")
	mustNoErr(t, os.WriteFile(path, []byte("A;B 10\n"), 0644))

	rc, err := openReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()

	data, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "A;B 10\n" {
		t.Errorf("content = %q", data)
	}
}

func TestOpenReaderNonExistent(t *testing.T) {
	t.Parallel()
	_, err := openReader("/nonexistent/file.txt")
	if err == nil {
		t.Error("expected error")
	}
}

func TestOpenReaderBadGzip(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "bad.gz")
	mustNoErr(t, os.WriteFile(path, []byte("not gzip data"), 0644))

	_, err := openReader(path)
	if err == nil {
		t.Error("expected error for bad gzip")
	}
}

func TestJFRDiscoverEventsSingle(t *testing.T) {
	t.Parallel()
	tests := []struct {
		file      string
		wantEvent string
	}{
		{"cpu.jfr", "cpu"},
		{"wall.jfr", "wall"},
		{"alloc.jfr", "alloc"},
		{"lock.jfr", "lock"},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			parsed, err := parseJFRData(jfrFixture(tt.file), nil, parseOpts{})
			if err != nil {
				t.Fatalf("parseJFRData(%s): %v", tt.file, err)
			}
			counts := parsed.eventCounts
			if len(counts) != 1 {
				t.Errorf("expected exactly 1 event type, got %d: %v", len(counts), counts)
			}
			n, ok := counts[tt.wantEvent]
			if !ok {
				t.Errorf("expected event type %q, got %v", tt.wantEvent, counts)
			}
			if n <= 0 {
				t.Errorf("expected >0 samples for %q, got %d", tt.wantEvent, n)
			}
		})
	}
}

func TestJFRDiscoverEventsMulti(t *testing.T) {
	t.Parallel()
	parsed, err := parseJFRData(jfrFixture("multi.jfr"), nil, parseOpts{})
	if err != nil {
		t.Fatalf("parseJFRData: %v", err)
	}
	counts := parsed.eventCounts
	if len(counts) < 2 {
		t.Errorf("expected >=2 event types in multi.jfr, got %d: %v", len(counts), counts)
	}
	for name, n := range counts {
		if n <= 0 {
			t.Errorf("event %q has %d samples, expected >0", name, n)
		}
	}
}

func TestParseJFRDataAllEventsMatchesSingleEventParsing(t *testing.T) {
	t.Parallel()
	path := jfrFixture("multi.jfr")

	parsed, err := parseJFRData(path, allEventTypes(), parseOpts{})
	if err != nil {
		t.Fatalf("parseJFRData: %v", err)
	}

	for _, eventType := range []string{"cpu", "wall", "alloc", "lock"} {
		single, err := parseJFRData(path, singleEventType(eventType), parseOpts{})
		if err != nil {
			t.Fatalf("parseJFRData(%s): %v", eventType, err)
		}
		want := single.stacksByEvent[eventType]
		if want == nil {
			want = &stackFile{}
		}
		got := parsed.stacksByEvent[eventType]
		if got == nil {
			got = &stackFile{}
		}
		if got.totalSamples != want.totalSamples {
			t.Errorf("%s totalSamples=%d, want %d", eventType, got.totalSamples, want.totalSamples)
		}
	}
}

func TestJFRBranchMissesExecEvent(t *testing.T) {
	t.Parallel()
	parsed, err := parseJFRData(jfrFixture("branch-misses.jfr"), nil, parseOpts{})
	if err != nil {
		t.Fatalf("parseJFRData: %v", err)
	}
	counts := parsed.eventCounts
	if _, ok := counts["branch-misses"]; !ok {
		t.Errorf("expected 'branch-misses' event in branch-misses.jfr, got %v", counts)
	}
	if _, ok := counts["cpu"]; ok {
		t.Errorf("expected no 'cpu' event in branch-misses.jfr, got %v", counts)
	}
	if len(counts) != 1 {
		t.Errorf("expected exactly 1 event type in branch-misses.jfr, got %v", counts)
	}
	if parsed.execEventName != "branch-misses" {
		t.Errorf("expected execEventName='branch-misses', got %q", parsed.execEventName)
	}
}

func TestCollapseRoundTrip(t *testing.T) {
	t.Parallel()
	tests := []struct {
		fixture string
		event   string
	}{
		{"cpu.jfr", "cpu"},
		{"wall.jfr", "wall"},
		{"alloc.jfr", "alloc"},
		{"lock.jfr", "lock"},
	}

	for _, tt := range tests {
		t.Run(tt.fixture, func(t *testing.T) {
			// 1. Parse JFR directly
			parsed, err := parseJFRData(jfrFixture(tt.fixture), singleEventType(tt.event), parseOpts{})
			if err != nil {
				t.Fatalf("parseJFRData: %v", err)
			}
			jfrSF := parsed.stacksByEvent[tt.event]
			if jfrSF == nil {
				t.Fatalf("no stacks for event %q", tt.event)
			}

			// 2. Collapse to text
			collapsed := captureOut(func(w io.Writer) { cmdCollapse(w, jfrSF) })

			// 3. Parse collapsed text back
			roundTripSF, err := parseCollapsed(strings.NewReader(collapsed))
			if err != nil {
				t.Fatalf("parseCollapsed: %v", err)
			}

			// 4. Aggregate both sides (normalises line-number-only differences)
			jfrAgg := aggregateStacks(jfrSF)
			rtAgg := aggregateStacks(roundTripSF)

			// 5. Total sample counts must match
			if jfrSF.totalSamples != roundTripSF.totalSamples {
				t.Errorf("totalSamples mismatch: jfr=%d roundTrip=%d", jfrSF.totalSamples, roundTripSF.totalSamples)
			}

			// 6. Aggregated map sizes must match
			if len(jfrAgg) != len(rtAgg) {
				t.Errorf("aggregated key count mismatch: jfr=%d roundTrip=%d", len(jfrAgg), len(rtAgg))
			}

			// 7. Every key/count must match in both directions
			for key, jfrCount := range jfrAgg {
				rtCount, ok := rtAgg[key]
				if !ok {
					t.Errorf("key present in jfr but missing after round-trip: %q (count=%d)", key, jfrCount)
					continue
				}
				if jfrCount != rtCount {
					t.Errorf("count mismatch for %q: jfr=%d roundTrip=%d", key, jfrCount, rtCount)
				}
			}
			for key, rtCount := range rtAgg {
				if _, ok := jfrAgg[key]; !ok {
					t.Errorf("key present after round-trip but missing in jfr: %q (count=%d)", key, rtCount)
				}
			}
		})
	}
}

func TestParsePerfCollapsed(t *testing.T) {
	t.Parallel()
	f, err := os.Open(filepath.Join("testdata", "perf.collapsed"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	sf, err := parseCollapsed(f)
	if err != nil {
		t.Fatalf("parseCollapsed: %v", err)
	}

	if len(sf.stacks) == 0 {
		t.Fatal("expected non-empty stacks from perf fixture")
	}

	// Every stack must have at least one frame and a positive count.
	for i, st := range sf.stacks {
		if len(st.frames) == 0 {
			t.Errorf("stack[%d]: no frames", i)
		}
		if st.count <= 0 {
			t.Errorf("stack[%d]: count=%d, want >0", i, st.count)
		}
	}

	// Total samples must equal the sum of individual counts.
	sum := 0
	for _, st := range sf.stacks {
		sum += st.count
	}
	if sf.totalSamples != sum {
		t.Errorf("totalSamples=%d, want sum of counts=%d", sf.totalSamples, sum)
	}

	// Perf collapsed stacks have no thread markers (process name is a plain
	// frame, not "[thread]"), so every stack should have an empty thread.
	for i, st := range sf.stacks {
		if st.thread != "" {
			t.Errorf("stack[%d]: unexpected thread=%q in perf data", i, st.thread)
		}
	}

	// Spot-check: "dd" must appear as the root frame of every stack (the
	// process name that stackcollapse-perf.pl prepends).
	for i, st := range sf.stacks {
		if st.frames[0] != "dd" {
			t.Errorf("stack[%d]: root frame=%q, want \"dd\"", i, st.frames[0])
		}
	}

	// Spot-check: kernel symbols must survive parsing intact.
	found := false
	for _, st := range sf.stacks {
		for _, fr := range st.frames {
			if fr == "chacha_permute" {
				found = true
			}
		}
	}
	if !found {
		t.Error("expected kernel frame \"chacha_permute\" in perf stacks")
	}

	// Commands must work on perf data. Smoke-test hot and tree.
	hotOut := captureOut(func(w io.Writer) {
		mustNoErr(t, cmdHot(w, sf, 5, false, 0))
	})
	if !strings.Contains(hotOut, "SELF%") {
		t.Errorf("hot output missing header, got:\n%s", hotOut)
	}
	if !strings.Contains(hotOut, "chacha_permute") {
		t.Errorf("hot output missing expected top method, got:\n%s", hotOut)
	}

	treeOut := captureOut(func(w io.Writer) {
		cmdTree(w, sf, "chacha_permute", 4, 1.0)
	})
	if !strings.Contains(treeOut, "chacha_permute") {
		t.Errorf("tree output missing target method, got:\n%s", treeOut)
	}
}

func TestHideFramesBasic(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "Framework.wrap", "B.b", "C.c"}, lines: []uint32{1, 2, 3, 4}, count: 10, thread: "main"},
	})
	re := regexp.MustCompile("Framework")
	got := sf.hideFrames(re)

	if len(got.stacks) != 1 {
		t.Fatalf("expected 1 stack, got %d", len(got.stacks))
	}
	st := got.stacks[0]
	wantFrames := []string{"A.a", "B.b", "C.c"}
	wantLines := []uint32{1, 3, 4}
	if len(st.frames) != len(wantFrames) {
		t.Fatalf("frames len=%d, want %d", len(st.frames), len(wantFrames))
	}
	for i := range wantFrames {
		if st.frames[i] != wantFrames[i] {
			t.Errorf("frames[%d]=%q, want %q", i, st.frames[i], wantFrames[i])
		}
		if st.lines[i] != wantLines[i] {
			t.Errorf("lines[%d]=%d, want %d", i, st.lines[i], wantLines[i])
		}
	}
	if st.count != 10 {
		t.Errorf("count=%d, want 10", st.count)
	}
	if st.thread != "main" {
		t.Errorf("thread=%q, want main", st.thread)
	}
	if got.totalSamples != sf.totalSamples {
		t.Errorf("totalSamples=%d, want %d", got.totalSamples, sf.totalSamples)
	}
}

func TestHideFramesConsecutive(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "Wrap.one", "Wrap.two", "B.b"}, lines: []uint32{0, 0, 0, 0}, count: 5, thread: ""},
	})
	re := regexp.MustCompile("Wrap")
	got := sf.hideFrames(re)

	if len(got.stacks) != 1 {
		t.Fatalf("expected 1 stack, got %d", len(got.stacks))
	}
	st := got.stacks[0]
	if len(st.frames) != 2 || st.frames[0] != "A.a" || st.frames[1] != "B.b" {
		t.Errorf("frames=%v, want [A.a B.b]", st.frames)
	}
}

func TestHideFramesAlternation(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "Foo.bar", "B.b", "Baz.qux", "C.c"}, lines: []uint32{0, 0, 0, 0, 0}, count: 7, thread: ""},
	})
	re := regexp.MustCompile("Foo|Baz")
	got := sf.hideFrames(re)

	if len(got.stacks) != 1 {
		t.Fatalf("expected 1 stack, got %d", len(got.stacks))
	}
	st := got.stacks[0]
	if len(st.frames) != 3 || st.frames[0] != "A.a" || st.frames[1] != "B.b" || st.frames[2] != "C.c" {
		t.Errorf("frames=%v, want [A.a B.b C.c]", st.frames)
	}
}

func TestHideFramesLeaf(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "B.b", "Leaf.work"}, lines: []uint32{0, 0, 0}, count: 10, thread: ""},
	})
	re := regexp.MustCompile("Leaf")
	got := sf.hideFrames(re)

	if len(got.stacks) != 1 {
		t.Fatalf("expected 1 stack, got %d", len(got.stacks))
	}
	st := got.stacks[0]
	// B.b becomes the new leaf
	if len(st.frames) != 2 || st.frames[1] != "B.b" {
		t.Errorf("frames=%v, want [A.a B.b]", st.frames)
	}
}

func TestHideFramesAllHidden(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "B.b"}, lines: []uint32{0, 0}, count: 10, thread: ""},
		{frames: []string{"A.a", "C.c"}, lines: []uint32{0, 0}, count: 5, thread: ""},
	})
	re := regexp.MustCompile(".*") // matches everything
	got := sf.hideFrames(re)

	if len(got.stacks) != 0 {
		t.Errorf("expected 0 stacks, got %d", len(got.stacks))
	}
	if got.totalSamples != sf.totalSamples {
		t.Errorf("totalSamples=%d, want %d (preserved from original)", got.totalSamples, sf.totalSamples)
	}
}

func TestHideFramesNoMatch(t *testing.T) {
	t.Parallel()
	sf := makeStackFile([]stack{
		{frames: []string{"A.a", "B.b", "C.c"}, lines: []uint32{1, 2, 3}, count: 10, thread: "main"},
	})
	re := regexp.MustCompile("Nonexistent")
	got := sf.hideFrames(re)

	if len(got.stacks) != 1 {
		t.Fatalf("expected 1 stack, got %d", len(got.stacks))
	}
	st := got.stacks[0]
	if len(st.frames) != 3 {
		t.Errorf("frames len=%d, want 3 (no match should keep all)", len(st.frames))
	}
	for i := range sf.stacks[0].frames {
		if st.frames[i] != sf.stacks[0].frames[i] {
			t.Errorf("frames[%d]=%q, want %q", i, st.frames[i], sf.stacks[0].frames[i])
		}
		if st.lines[i] != sf.stacks[0].lines[i] {
			t.Errorf("lines[%d]=%d, want %d", i, st.lines[i], sf.stacks[0].lines[i])
		}
	}
}

func TestHideFramesNormalized(t *testing.T) {
	t.Parallel()
	// Hide should match against normalized (slash→dot) names
	sf := makeStackFile([]stack{
		{frames: []string{"com/example/Wrap.handle", "com/example/App.run"}, lines: []uint32{0, 0}, count: 10, thread: ""},
	})
	re := regexp.MustCompile("com\\.example\\.Wrap")
	got := sf.hideFrames(re)

	if len(got.stacks) != 1 {
		t.Fatalf("expected 1 stack, got %d", len(got.stacks))
	}
	if got.stacks[0].frames[0] != "com/example/App.run" {
		t.Errorf("expected only App.run, got %v", got.stacks[0].frames)
	}
}

func TestHideFramesPartialStacks(t *testing.T) {
	t.Parallel()
	// One stack fully hidden, another survives
	sf := makeStackFile([]stack{
		{frames: []string{"Wrap.a"}, lines: []uint32{0}, count: 3, thread: ""},
		{frames: []string{"Wrap.a", "Real.b"}, lines: []uint32{0, 0}, count: 7, thread: ""},
	})
	re := regexp.MustCompile("Wrap")
	got := sf.hideFrames(re)

	if len(got.stacks) != 1 {
		t.Fatalf("expected 1 stack (the one with Real.b), got %d", len(got.stacks))
	}
	if got.stacks[0].frames[0] != "Real.b" {
		t.Errorf("surviving stack should be [Real.b], got %v", got.stacks[0].frames)
	}
	if got.totalSamples != 10 {
		t.Errorf("totalSamples=%d, want 10 (preserved)", got.totalSamples)
	}
}

func TestMatchesHide(t *testing.T) {
	t.Parallel()
	tests := []struct {
		frame string
		regex string
		want  bool
	}{
		{"com/example/App.process", "App\\.process", true},
		{"com/example/App.process", "com\\.example", true},
		{"com/example/App.process", "Foo\\.bar", false},
		{"com.example.App.process", "App\\.process", true},
		{"Thread.run", "Thread", true},
		{"Thread.run", "^Thread\\.run$", true},
		{"Thread.run", "^run$", false},
	}
	for _, tt := range tests {
		re := regexp.MustCompile(tt.regex)
		got := matchesHide(tt.frame, re)
		if got != tt.want {
			t.Errorf("matchesHide(%q, %q) = %v, want %v", tt.frame, tt.regex, got, tt.want)
		}
	}
}

func TestTicksToNanos(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name                                     string
		startTicks, hdrStartTicks, hdrStartNanos uint64
		originNanos, tps                         uint64
		want                                     int64
	}{
		{
			name:          "basic",
			startTicks:    1_000_100,
			hdrStartTicks: 1_000_000,
			hdrStartNanos: 5_000_000_000,
			originNanos:   5_000_000_000,
			tps:           1_000_000,
			want:          100_000, // 100 ticks / 1M tps = 0.0001s = 100000ns
		},
		{
			name:          "one second offset",
			startTicks:    2_000_000_000,
			hdrStartTicks: 1_000_000_000,
			hdrStartNanos: 10_000_000_000,
			originNanos:   10_000_000_000,
			tps:           1_000_000_000,
			want:          1_000_000_000,
		},
		{
			name:          "large ticks overflow safe",
			startTicks:    10_000_000_000,
			hdrStartTicks: 0,
			hdrStartNanos: 100,
			originNanos:   100,
			tps:           1_000_000_000,
			want:          10_000_000_000,
		},
		{
			name:          "zero tps guard",
			startTicks:    100,
			hdrStartTicks: 0,
			hdrStartNanos: 0,
			originNanos:   0,
			tps:           0,
			want:          0,
		},
		{
			name:          "multi chunk offset",
			startTicks:    500,
			hdrStartTicks: 0,
			hdrStartNanos: 2_000_000_000,
			originNanos:   1_000_000_000,
			tps:           1000,
			want:          1_500_000_000, // 1s chunk offset + 0.5s event offset
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ticksToNanos(tt.startTicks, tt.hdrStartTicks, tt.hdrStartNanos, tt.originNanos, tt.tps)
			if got != tt.want {
				t.Errorf("ticksToNanos() = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestScanChunkHeaders(t *testing.T) {
	t.Parallel()
	// Test with actual cpu.jfr fixture (single chunk).
	buf, err := readJFRBytes(jfrFixture("cpu.jfr"))
	if err != nil {
		t.Fatalf("readJFRBytes: %v", err)
	}
	origin, span, err := scanChunkHeaders(buf, nil)
	if err != nil {
		t.Fatalf("scanChunkHeaders: %v", err)
	}
	if origin <= 0 {
		t.Errorf("originNanos should be positive, got %d", origin)
	}
	if span <= 0 {
		t.Errorf("spanNanos should be positive, got %d", span)
	}
	// Span should be roughly 5 seconds for cpu.jfr.
	spanSec := float64(span) / 1e9
	if spanSec < 4.0 || spanSec > 10.0 {
		t.Errorf("expected span ~5s, got %.1fs", spanSec)
	}
}

func TestScanChunkHeadersMultiChunk(t *testing.T) {
	t.Parallel()
	buf, err := readJFRBytes(jfrFixture("multichunk.jfr"))
	if err != nil {
		t.Fatalf("readJFRBytes: %v", err)
	}
	origin, span, err := scanChunkHeaders(buf, nil)
	if err != nil {
		t.Fatalf("scanChunkHeaders: %v", err)
	}
	if origin <= 0 {
		t.Errorf("originNanos should be positive, got %d", origin)
	}
	if span <= 0 {
		t.Errorf("spanNanos should be positive, got %d", span)
	}
	// multichunk.jfr should have a span > 10s (multiple chunks).
	spanSec := float64(span) / 1e9
	if spanSec < 10.0 {
		t.Errorf("expected span >= 10s for multichunk, got %.1fs", spanSec)
	}
}

func TestScanChunkHeadersCorrupt(t *testing.T) {
	t.Parallel()
	// Buffer with no valid header.
	_, _, err := scanChunkHeaders([]byte{0, 0, 0, 0}, nil)
	if err == nil {
		t.Error("expected error for corrupt buffer")
	}
	// Empty buffer.
	_, _, err = scanChunkHeaders(nil, nil)
	if err == nil {
		t.Error("expected error for empty buffer")
	}
}

func TestWallSampleWeight(t *testing.T) {
	t.Parallel()
	parsed, err := parseJFRData(jfrFixture("wall.jfr"), singleEventType("wall"), parseOpts{
		collectTimestamps: true,
	})
	if err != nil {
		t.Fatalf("parseJFRData: %v", err)
	}
	events := parsed.timedEvents["wall"]
	if len(events) == 0 {
		t.Fatal("expected wall events")
	}
	// Check that at least some events have weight > 1 (wall batch samples).
	hasWeightGt1 := false
	totalWeight := 0
	for _, e := range events {
		totalWeight += e.weight
		if e.weight > 1 {
			hasWeightGt1 = true
		}
	}
	// totalWeight should match the stackFile totalSamples.
	sf := parsed.stacksByEvent["wall"]
	if sf == nil {
		t.Fatal("no wall stackFile")
	}
	if sf.totalSamples != totalWeight {
		t.Errorf("stackFile totalSamples=%d, timed totalWeight=%d", sf.totalSamples, totalWeight)
	}
	// It's possible all weights are 1 if the JFR doesn't use batch sampling.
	// Just log it.
	if !hasWeightGt1 {
		t.Logf("note: no wall events with weight > 1 in fixture (Samples field may be 1)")
	}
}

func TestTimedCollectionGatedByEventType(t *testing.T) {
	t.Parallel()
	// multi.jfr has cpu, wall, alloc, and lock events.
	// When requesting only cpu, the other types must not appear in timedByEvent.
	parsed, err := parseJFRData(jfrFixture("multi.jfr"), singleEventType("cpu"), parseOpts{
		collectTimestamps: true,
	})
	if err != nil {
		t.Fatalf("parseJFRData: %v", err)
	}
	for eventType, events := range parsed.timedEvents {
		if eventType != "cpu" && len(events) > 0 {
			t.Errorf("unexpected timed events for unrequested type %q: %d events", eventType, len(events))
		}
	}
	if cpuEvents := parsed.timedEvents["cpu"]; len(cpuEvents) == 0 {
		t.Error("expected cpu timed events to be collected")
	}
}

func TestBuildStackFileFromTimed(t *testing.T) {
	t.Parallel()
	events := []timedEvent{
		{stackKey: "A;B", frames: []string{"A", "B"}, lines: []uint32{0, 0}, thread: "main", weight: 3},
		{stackKey: "A;B", frames: []string{"A", "B"}, lines: []uint32{0, 0}, thread: "main", weight: 2},
		{stackKey: "A;C", frames: []string{"A", "C"}, lines: []uint32{0, 0}, thread: "main", weight: 1},
	}
	sf := buildStackFileFromTimed(events)
	if sf.totalSamples != 6 {
		t.Errorf("totalSamples = %d, want 6", sf.totalSamples)
	}
}

func TestWarnLargeCountPerCall(t *testing.T) {
	t.Parallel()
	path := jfrFixture("cpu.jfr")

	// Without warnLargeCount, no warning even on repeated calls.
	var errBuf bytes.Buffer
	parseJFRData(path, allEventTypes(), parseOpts{collectTimestamps: true, errOut: &errBuf})
	if strings.Contains(errBuf.String(), "events collected") {
		t.Error("warning should not appear when warnLargeCount is false")
	}

	// With warnLargeCount (fixture is small so warning won't fire based on count).
	errBuf.Reset()
	parseJFRData(path, allEventTypes(), parseOpts{collectTimestamps: true, warnLargeCount: true, errOut: &errBuf})
	if strings.Contains(errBuf.String(), "events collected") {
		t.Error("warning should not appear for small fixture")
	}
}

func TestPctOfZeroTotal(t *testing.T) {
	t.Parallel()
	result := pctOf(10, 0)
	if result != 0 {
		t.Errorf("pctOf(10, 0) = %f, want 0", result)
	}
}

func TestGzipTruncatedChecksum(t *testing.T) {
	t.Parallel()
	// Create a valid gzip stream, then truncate the last 4 bytes (CRC32 trailer).
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	gw.Write([]byte("A;B;C 10\n"))
	gw.Close()
	full := buf.Bytes()
	truncated := full[:len(full)-4]

	tmp := filepath.Join(t.TempDir(), "bad.txt.gz")
	mustNoErr(t, os.WriteFile(tmp, truncated, 0644))

	rc, err := openReader(tmp)
	if err != nil {
		t.Fatalf("openReader: %v", err)
	}
	_, readErr := io.ReadAll(rc)
	closeErr := rc.Close()
	if readErr == nil && closeErr == nil {
		t.Error("expected error for truncated gzip, got none")
	}
}

func TestScanChunkHeadersMaxUint64Size(t *testing.T) {
	t.Parallel()
	// Build a minimal chunk header with magic + MaxUint64 as size.
	buf := make([]byte, jfrChunkHeaderSize)
	binary.BigEndian.PutUint32(buf[0:], jfrChunkMagic)
	binary.BigEndian.PutUint64(buf[8:], math.MaxUint64)
	binary.BigEndian.PutUint64(buf[32:], 1000) // startNanos
	binary.BigEndian.PutUint64(buf[40:], 500)  // durationNanos

	// Should not panic; should process the one chunk then break.
	_, _, err := scanChunkHeaders(buf, nil)
	if err != nil {
		t.Errorf("expected no error (one valid chunk header), got: %v", err)
	}
}

func TestScanChunkHeadersOverflowSecondChunk(t *testing.T) {
	t.Parallel()
	// Two chunk headers: first valid (size = 68), second with size near
	// MaxInt64. Before the overflow fix, int64(pos)+size64 would wrap
	// negative, bypass the bounds check, and panic on the next iteration.
	buf := make([]byte, 2*jfrChunkHeaderSize)

	// First chunk: valid, size = 68 (exactly one header, advances to second).
	binary.BigEndian.PutUint32(buf[0:], jfrChunkMagic)
	binary.BigEndian.PutUint64(buf[8:], jfrChunkHeaderSize)
	binary.BigEndian.PutUint64(buf[32:], 1000)
	binary.BigEndian.PutUint64(buf[40:], 500)

	// Second chunk: valid magic, but size = MaxInt64 (overflow-triggering).
	off := jfrChunkHeaderSize
	binary.BigEndian.PutUint32(buf[off:], jfrChunkMagic)
	binary.BigEndian.PutUint64(buf[off+8:], uint64(math.MaxInt64))
	binary.BigEndian.PutUint64(buf[off+32:], 2000)
	binary.BigEndian.PutUint64(buf[off+40:], 300)

	// Must not panic. Both chunks are counted; second triggers truncation warning.
	_, _, err := scanChunkHeaders(buf, nil)
	if err != nil {
		t.Errorf("expected no error (two chunk headers parsed), got: %v", err)
	}
}

func TestNormalizeExecEvent(t *testing.T) {
	t.Parallel()
	tests := []struct {
		input string
		want  string
	}{
		{"cpu-clock", "cpu"},
		{"branch-misses", "branch-misses"},
		{"cache-misses", "cache-misses"},
		{"cycles", "cycles"},
		{"", ""},
	}
	for _, tt := range tests {
		got := normalizeExecEvent(tt.input)
		if got != tt.want {
			t.Errorf("normalizeExecEvent(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

func TestParseJFRBranchMissesSingleFilter(t *testing.T) {
	t.Parallel()
	parsed, err := parseJFRData(jfrFixture("branch-misses.jfr"), singleEventType("branch-misses"), parseOpts{})
	if err != nil {
		t.Fatalf("parseJFRData: %v", err)
	}
	sf := parsed.stacksByEvent["branch-misses"]
	if sf == nil || sf.totalSamples == 0 {
		t.Errorf("expected stacks for 'branch-misses', got nil/empty")
	}
}

func TestParseJFRCpuUnchanged(t *testing.T) {
	t.Parallel()
	parsed, err := parseJFRData(jfrFixture("cpu.jfr"), nil, parseOpts{})
	if err != nil {
		t.Fatalf("parseJFRData: %v", err)
	}
	counts := parsed.eventCounts
	if _, ok := counts["cpu"]; !ok {
		t.Errorf("expected 'cpu' event in cpu.jfr, got %v", counts)
	}
	if parsed.execEventName != "cpu" {
		t.Errorf("expected execEventName='cpu', got %q", parsed.execEventName)
	}
}

func TestParseJFRMultiUnchanged(t *testing.T) {
	t.Parallel()
	parsed, err := parseJFRData(jfrFixture("multi.jfr"), nil, parseOpts{})
	if err != nil {
		t.Fatalf("parseJFRData: %v", err)
	}
	counts := parsed.eventCounts
	if _, ok := counts["cpu"]; !ok {
		t.Errorf("expected 'cpu' event in multi.jfr, got %v", counts)
	}
	if _, ok := counts["wall"]; !ok {
		t.Errorf("expected 'wall' event in multi.jfr, got %v", counts)
	}
}

func TestParseJFRBranchMissesNilFilter(t *testing.T) {
	t.Parallel()
	parsed, err := parseJFRData(jfrFixture("branch-misses.jfr"), nil, parseOpts{})
	if err != nil {
		t.Fatalf("parseJFRData: %v", err)
	}
	if parsed.eventCounts["branch-misses"] == 0 {
		t.Errorf("expected >0 branch-misses samples, got 0")
	}
}

func TestParseJFRBranchMissesAll(t *testing.T) {
	t.Parallel()
	parsed, err := parseJFRData(jfrFixture("branch-misses-all.jfr.gz"), nil, parseOpts{})
	if err != nil {
		t.Fatalf("parseJFRData: %v", err)
	}
	for _, want := range []string{"branch-misses", "wall", "alloc", "lock"} {
		if parsed.eventCounts[want] == 0 {
			t.Errorf("expected >0 %s samples, got 0", want)
		}
	}
	if parsed.eventCounts["cpu"] > 0 {
		t.Errorf("expected no 'cpu' event, got %d", parsed.eventCounts["cpu"])
	}
	if parsed.execEventName != "branch-misses" {
		t.Errorf("expected execEventName='branch-misses', got %q", parsed.execEventName)
	}
}

func TestParseJFRMultichunkExecEventName(t *testing.T) {
	t.Parallel()
	parsed, err := parseJFRData(jfrFixture("multichunk.jfr"), nil, parseOpts{})
	if err != nil {
		t.Fatalf("parseJFRData: %v", err)
	}
	if parsed.execEventName != "cpu" {
		t.Errorf("expected execEventName='cpu' for multichunk, got %q", parsed.execEventName)
	}
	if parsed.eventCounts["cpu"] == 0 {
		t.Errorf("expected >0 cpu samples in multichunk, got 0")
	}
}

func TestParseJFRStrictWallFilterNoWidening(t *testing.T) {
	t.Parallel()
	// singleEventType("wall") should NOT collect execution-sample data
	// via ActiveSetting widening.
	parsed, err := parseJFRData(jfrFixture("multi.jfr"), singleEventType("wall"), parseOpts{})
	if err != nil {
		t.Fatalf("parseJFRData: %v", err)
	}
	if _, ok := parsed.stacksByEvent["cpu"]; ok {
		t.Errorf("strict wall filter should not collect cpu stacks")
	}
	if parsed.stacksByEvent["wall"] == nil || parsed.stacksByEvent["wall"].totalSamples == 0 {
		t.Errorf("expected wall stacks to be collected")
	}
}

func TestParseJFRStrictWallFilterNoWideningTimed(t *testing.T) {
	t.Parallel()
	// Same as above but with collectTimestamps — the timed path should
	// also respect strict filters.
	parsed, err := parseJFRData(jfrFixture("multi.jfr"), singleEventType("wall"), parseOpts{
		collectTimestamps: true,
	})
	if err != nil {
		t.Fatalf("parseJFRData: %v", err)
	}
	if parsed.timedEvents != nil {
		if _, ok := parsed.timedEvents["cpu"]; ok {
			t.Errorf("strict wall filter should not collect cpu timed events")
		}
		if events, ok := parsed.timedEvents["wall"]; !ok || len(events) == 0 {
			t.Errorf("expected wall timed events to be collected")
		}
	}
}

func TestParseJFRAllEventsDiscoversBranchMisses(t *testing.T) {
	t.Parallel()
	// allEventTypes() on branch-misses.jfr should discover branch-misses
	// via dynamic ActiveSetting add.
	parsed, err := parseJFRData(jfrFixture("branch-misses.jfr"), allEventTypes(), parseOpts{})
	if err != nil {
		t.Fatalf("parseJFRData: %v", err)
	}
	if parsed.eventCounts["branch-misses"] == 0 {
		t.Errorf("expected >0 branch-misses samples with allEventTypes, got 0")
	}
	if parsed.stacksByEvent["branch-misses"] == nil || parsed.stacksByEvent["branch-misses"].totalSamples == 0 {
		t.Errorf("expected branch-misses stacks with allEventTypes")
	}
}
