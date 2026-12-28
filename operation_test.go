package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const operationFixture = "testdata/operations.jfr"

func TestOperationSamples(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, operation, min, tag string
		extra                     []string
		phase                     string
	}{
		{"slow query", "questdb.query", "6.25s", "q:0:(open|first|reduce)", nil, ""},
		{"both queries", "questdb.query", "90ms", "q:(0|10):(open|first|reduce)", nil, ""},
		{"helper before completion", "questdb.query", "1s", "q:0:reduce", []string{"-t", "helper", "--to", "2s"}, ""},
		{"retry", "questdb.wal.txn", "150ms", "wal:7:31:retry2:.*", nil, ""},
		{"retry wall", "questdb.wal.txn", "100ms", "wal:7:31:retry2:.*", []string{"-e", "wall"}, ""},
		{"retry phase", "questdb.wal.txn", "100ms", "wal:7:31:retry2:copy", nil, ".*:copy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := append([]string{"collapse", operationFixture}, tc.extra...)
			code, want, errOut := runCLIForTest(t, append(base, "--span", tc.tag), nil)
			if code != 0 || want == "" || !strings.Contains(want, "helper") {
				t.Fatalf("raw tag selection: %q, %s", want, errOut)
			}
			args := append(base, "--operation", tc.operation, "--operation-min", tc.min)
			if tc.phase != "" {
				args = append(args, "--span", tc.phase)
			}
			code, got, errOut := runCLIForTest(t, args, nil)
			// collapse iterates an unordered stack map. Compare every frame and weight.
			actual, expected := strings.Split(got, "\n"), strings.Split(want, "\n")
			slices.Sort(actual)
			slices.Sort(expected)
			if code != 0 || !slices.Equal(actual, expected) || strings.Contains(errOut, "warning:") {
				t.Fatalf("%v: exit %d, %s\nwant %q, got %q", args, code, errOut, expected, actual)
			}
		})
	}
}

func TestOperationCLI(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, cmd    string
		flags        []string
		want, absent string
	}{
		{"cursor open", "spans", []string{"--operation", "questdb.query", "--span", ".*:open", "--list"}, "q:0:open", "q:0:first"},
		{"first fetch", "spans", []string{"--operation", "questdb.query", "--span", ".*:first"}, "q:0:first", "q:0:reduce"},
		{"reader before completion chunk", "user-events", []string{"--operation", "questdb.query", "--operation-min", "1s", "--type", "questdb.reader", "--to", "2s", "--list"}, "id=0 table=trades", "id=10 "},
		{"first fetch faults", "user-events", []string{"--operation", "questdb.query", "--span", ".*:first", "--type", "questdb.page_faults", "--list"}, "span=q:0:first minor=101 major=0 user_us=8000 sys_us=11000", "reduce"},
		{"shared mapping", "user-events", []string{"--operation", "questdb.query", "--where", "old_refs=2", "--list"}, "old_addr=0x1000 old_len=2048 old_refs=2", "len=8192"},
		{"slow spans", "spans", []string{"--operation", "questdb.query", "--operation-min", "100ms"}, "q:0:reduce", "q:10:reduce"},
		{"both attempts", "spans", []string{"--list", "--operation", "questdb.wal.txn"}, "Spans: 3,", "q:"},
		{"one helper", "spans", []string{"--list", "--operation", "questdb.wal.txn", "--operation-min", "21ms", "-t", "helper", "--from", "0s", "--to", "2s"}, "wal:7:31:retry2:copy", ":apply"},
		{"task threshold", "spans", []string{"--operation", "questdb.query", "--span-min", "1s"}, "No spans match.", "q:"},
		{"zero samples", "spans", []string{"--operation", "questdb.query", "--from", "4s", "-e", "cpu", "--thread", "helper"}, "0 0.0% 2", "wal:"},
		{"query mapping", "user-events", []string{"--type", "questdb.mmap", "--list", "--operation", "questdb.query", "--operation-min", "1s"}, "helper questdb.mmap - len=4096", "8192"},
		{"retry mapping", "user-events", []string{"--type", "questdb.mmap", "--list", "--operation", "questdb.wal.txn", "--span", ".*:copy", "--where", "len=8192"}, "helper questdb.mmap - len=8192", "4096"},
		{"threshold", "hot", []string{"--operation", "questdb.query", "--operation-min", "6250000001ns"}, "removed by --operation questdb.query --operation-min 6250000001ns", "RANK"},
		{"other operation", "hot", []string{"--operation", "questdb.query", "--span", "wal:.*"}, "no samples:", "RANK"},
		{"during stays local", "hot", []string{"--operation", "questdb.wal.txn", "--during", "questdb.wal.txn", "-t", "helper"}, "no samples:", "RANK"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := append([]string{tc.cmd, operationFixture}, tc.flags...)
			code, out, errOut := runCLIForTest(t, args, nil)
			out = strings.Join(strings.Fields(out), " ")
			if code != 0 || !strings.Contains(out, tc.want) || strings.Contains(out, tc.absent) {
				t.Fatalf("%v: exit %d, stdout %q, stderr %q", args, code, out, errOut)
			}
		})
	}
}

func TestOperationReadersWithoutSpans(t *testing.T) {
	t.Parallel()
	// Query 5 took 1 us and opened two tables without a recorded task.
	for _, tc := range []struct {
		flags, want string
	}{
		{"--operation-min 1us", "questdb.reader 2 - - -"},
		{"--operation-min 1001ns", "No user events match."},
		{"--span q:.*", "No user events match."},
		{"--span-min 0s", "No user events match."},
		{"--thread helper", "No user events match."},
		{"--to 0s", "No user events match."},
	} {
		args := []string{"user-events", "testdata/joins.jfr", "--operation", "questdb.query", "--type", "questdb.reader", "--where", "id=5"}
		code, out, errOut := runCLIForTest(t, append(args, strings.Fields(tc.flags)...), nil)
		if code != 0 || !strings.HasSuffix(strings.Join(strings.Fields(out), " "), tc.want) {
			t.Errorf("%s: exit %d, stdout %q, stderr %q", tc.flags, code, out, errOut)
		}
	}
	// Five other queries contribute eight readers inside setup spans.
	args := []string{"timeline", "testdata/joins.jfr", "--operation", "questdb.query", "--overlay", "questdb.reader", "--overlay", "questdb.query", "--buckets", "1"}
	code, out, errOut := runCLIForTest(t, args, nil)
	if code != 0 || !strings.HasSuffix(strings.Join(strings.Fields(out), " "), " 10 6") {
		t.Fatalf("timeline: exit %d, stdout %q, stderr %q", code, out, errOut)
	}
}

func TestOperationMissingCompletion(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(operationFixture)
	if err != nil {
		t.Fatal(err)
	}
	size := binary.BigEndian.Uint64(data[8:])
	if size >= uint64(len(data)) {
		t.Fatal("expected query completion in a later chunk")
	}
	first := writeTemp(t, "first.jfr", data[:size])
	code, out, errOut := runCLIForTest(t, []string{"spans", first, "--operation", "questdb.query", "--list"}, nil)
	if code != 0 || !strings.Contains(out, "q:10:reduce") || strings.Contains(out, "q:0:reduce") || !strings.Contains(errOut, "without a completion") {
		t.Fatalf("first chunk: %d %q %q", code, out, errOut)
	}
	code, out, errOut = runCLIForTest(t, []string{"spans", first, "--span", "q:0:reduce", "--list"}, nil)
	if code != 0 || !strings.Contains(out, "Spans: 2,") || strings.Contains(errOut, "warning:") {
		t.Fatalf("raw spans: %d %q %q", code, out, errOut)
	}
}

func TestOperationErrors(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"hot", operationFixture, "--operation="}, "--operation"},
		{[]string{"user-events", operationFixture, "--operation", "", "--list"}, "--operation"},
		{[]string{"spans", operationFixture, "--operation", "questdb.query", "--operation-min", ""}, "--operation-min"},
		{[]string{"timeline", operationFixture, "--operation-min="}, "--operation-min"},
		{[]string{"threads", operationFixture, "--operation=", "--operation", "questdb.query"}, "--operation"},
		{[]string{"hot", operationFixture, "--operation-min", "1s"}, "--operation-min requires --operation"},
		{[]string{"hot", operationFixture, "--operation", "query"}, "invalid --operation"},
		{[]string{"user-events", operationFixture, "--operation", "questdb.query", "--operation-min", "-1ms"}, "--operation-min must not be negative"},
		{[]string{"spans", operationFixture, "--operation", "questdb.query", "--operation-min", "2"}, "invalid --operation-min"},
		{[]string{"hot", pprofCPUFixture, "--operation", "questdb.query"}, "--operation requires a JFR file"},
		{[]string{"hot", "-", "--operation", "questdb.query"}, "--operation requires a JFR file"},
	} {
		code, _, errOut := runCLIForTest(t, tc.args, strings.NewReader("A;B 1\n"))
		if code != 1 || !strings.Contains(errOut, tc.want) {
			t.Errorf("%v: exit %d, stderr %q", tc.args, code, errOut)
		}
	}
}

func TestOperationIdentity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, operation, data string
		want, reject          []string
	}{
		{"zero query", "questdb.query", "id=0 elapsed_ns=0", []string{"q:0:open", "q:0:first", "q:0:reduce"}, []string{"q:10:open", "q:0:first:other", "q:0:open:", "q:10:reduce", "q:0", "q:0:reduce:other", "q:-0:reduce", "q::reduce", "wal:0:0:apply"}},
		{"large id", "questdb.query", "elapsed_ns=9223372036854775807 id=9223372036854775807", []string{"q:9223372036854775807:reduce"}, []string{"q:9223372036854775808:reduce", "q:0:reduce", "q:9223372036854775807:other"}},
		{"wal", "questdb.wal.txn", `table="trades a" table_id=3 seq_from=20 seq_to=30 dur_ns=1`, []string{"wal:3:20:apply", "wal:3:20:partition", "wal:3:20:open", "wal:3:20:copy"}, []string{"wal:3:30:apply", "wal:4:20:apply", "wal:3:20:retry2:apply", "wal:3:20:retry1:apply", "wal:3:20:append", "wal:3:20", "q:20:reduce"}},
		{"wal retry", "questdb.wal.txn", "table_id=3 seq_from=20 attempt=12 dur_ns=10", []string{"wal:3:20:retry12:apply"}, []string{"wal:3:20:apply", "wal:3:20:retry2:apply", "wal:3:20:retry12:copy:open", "wal:3:20:retry:copy"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			idx := newOperationIndex(operationFilter{name: tc.operation})
			idx.add(userEvent{offsetNanos: 1, data: tc.data})
			var spans []spanEvent
			for _, tag := range append(slices.Clone(tc.reject), tc.want...) {
				spans = append(spans, spanEvent{tag: tag, durationNanos: 2})
			}
			var got []string
			for _, s := range idx.selectSpans(spans, nil) {
				got = append(got, s.tag)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("spans %q, want %q", got, tc.want)
			}
		})
	}
}

func TestOperationInvalidCompletions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		op, tag, good string
		bad           []string
	}{
		{"questdb.query", "q:0:reduce", "id=0 elapsed_ns=200", []string{"", "id=0 dur_ns=10", "id=0 elapsed_ns=-1", "id=0 elapsed_ns=9223372036854775808", "elapsed_ns=10", "id=invalid elapsed_ns=10"}},
		{"questdb.wal.txn", "wal:1:0:apply", "table_id=1 seq_from=0 dur_ns=200", []string{"table=t seq_from=0 dur_ns=1", "table_id=1 dur_ns=2", "table_id=1 seq_from=0 elapsed_ns=1", "table_id=1 seq_from=0 attempt=0 dur_ns=1", "table_id=1 seq_from=-1 dur_ns=2"}},
	} {
		idx := newOperationIndex(operationFilter{name: tc.op})
		for _, payload := range tc.bad {
			idx.add(userEvent{data: payload})
		}
		if len(idx.ids) != 0 || idx.invalid != len(tc.bad) {
			t.Fatalf("%s: %+v", tc.op, idx)
		}
		idx.add(userEvent{offsetNanos: 200, data: tc.good})
		var diagnostic bytes.Buffer
		task := spanEvent{tag: tc.tag, durationNanos: 10}
		got := idx.selectSpans([]spanEvent{task}, &diagnostic)
		want := fmt.Sprintf("warning: skipped %d invalid %s completions (missing or invalid ID or duration)\nOperations: %s, 1 selected, 1 with task spans\n", len(tc.bad), tc.op, tc.op)
		if !slices.Equal(got, []spanEvent{task}) || diagnostic.String() != want {
			t.Errorf("%s: spans %v, %s", tc.op, got, &diagnostic)
		}
	}
}

func TestOperationNestedAndOverlapping(t *testing.T) {
	t.Parallel()
	idx := newOperationIndex(operationFilter{name: "questdb.query", minNanos: 10})
	for _, e := range []userEvent{
		{offsetNanos: 20, data: "id=1 elapsed_ns=10"},
		{offsetNanos: 24, data: "id=2 elapsed_ns=11"},
		{offsetNanos: 19, data: "id=3 elapsed_ns=9"},
		{offsetNanos: 30, data: "id=4 elapsed_ns=10"},
	} {
		idx.add(e)
	}
	spans := []spanEvent{
		{tag: "q:1:reduce", tid: 1, offsetNanos: 10, durationNanos: 10},
		{tag: "q:1:reduce", tid: 1, offsetNanos: 12, durationNanos: 4},
		{tag: "q:2:reduce", tid: 1, offsetNanos: 14, durationNanos: 10},
		{tag: "q:3:reduce", tid: 2, offsetNanos: 10, durationNanos: 10},
	}
	var diagnostic bytes.Buffer
	index := newSpanIndex(idx.selectSpans(spans, &diagnostic), nil)
	events := []timedEvent{{tid: 1, offsetNanos: 10, weight: 1}, {tid: 1, offsetNanos: 15, weight: 4}, {tid: 2, offsetNanos: 15, weight: 1}, {tid: 1, offsetNanos: 23, weight: 1}, {tid: 1, offsetNanos: 24, weight: 1}}
	kept := index.filterTimed(events)
	if len(kept) != 3 || sumEventWeights(kept) != 6 || kept[2].offsetNanos != 23 || !strings.Contains(diagnostic.String(), "3 selected, 2 with task spans") {
		t.Fatalf("events %v, %s", kept, &diagnostic)
	}
}

func TestOperationTimelineOverlay(t *testing.T) {
	t.Parallel()
	for _, compare := range [][]string{nil, {"--compare", "cpu,wall"}} {
		args := []string{"timeline", operationFixture, "--overlay", "questdb.mmap", "--operation", "questdb.query", "--operation-min", "1s", "--buckets", "1", "--to", "2s", "-t", "helper"}
		code, out, errOut := runCLIForTest(t, append(args, compare...), nil)
		header := strings.Fields(findLine(out, "questdb.mmap"))
		row := strings.Fields(findLine(out, "0.0s-2.0s"))
		column := slices.Index(header, "questdb.mmap")
		if code != 0 || column < 0 || column >= len(row) || row[column] != "1" {
			t.Fatalf("timeline %d: %s %s", code, out, errOut)
		}
	}
}

func TestOperationCompletions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		extra        []string
		want, absent string
	}{
		{"slow query", []string{"--operation-min", "1s", "--where", "outcome=ok"}, "id=0 elapsed_ns=6250000000", "id=10 "},
		{"early completion", []string{"--to", "2s"}, "id=10 elapsed_ns=90000000", "id=0 "},
		{"explicit task", []string{"--span", "q:.*"}, "No user events match.", "id="},
		{"explicit task length", []string{"--span-min", "0"}, "No user events match.", "id="},
		{"other thread", []string{"--thread", "helper"}, "No user events match.", "id="},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := []string{"user-events", operationFixture, "--operation", "questdb.query", "--type", "questdb.query", "--list"}
			code, out, errOut := runCLIForTest(t, append(args, tc.extra...), nil)
			if code != 0 || !strings.Contains(out, tc.want) || strings.Contains(out, tc.absent) {
				t.Fatalf("exit %d %q %q", code, out, errOut)
			}
		})
	}
	// The second chunk has a completion but no corresponding task or CPU sample.
	data, err := os.ReadFile(operationFixture)
	if err != nil {
		t.Fatal(err)
	}
	second := writeTemp(t, "second.jfr", data[binary.BigEndian.Uint64(data[8:]):])
	code, out, errOut := runCLIForTest(t, []string{"user-events", second, "--operation", "questdb.query", "--list"}, nil)
	if code != 0 || !strings.Contains(out, "id=0 elapsed_ns=6250000000") || !strings.Contains(errOut, "1 selected, 0 with task spans") || !strings.Contains(errOut, "began before recording") {
		t.Fatalf("second chunk: %d %q %q", code, out, errOut)
	}
	code, out, errOut = runCLIForTest(t, []string{"timeline", operationFixture, "--operation", "questdb.query", "--operation-min", "1s", "--from", "4s", "--overlay", "questdb.query", "--buckets", "1", "--compare", "cpu,wall"}, nil)
	if code != 0 || !strings.Contains(out, "questdb.query") || !strings.HasSuffix(strings.TrimSpace(out), " 1") {
		t.Fatalf("overlay: %d %q %q", code, out, errOut)
	}
}

func TestOperationNoCompletions(t *testing.T) {
	t.Parallel()
	code, out, errOut := runCLIForTest(t, []string{"hot", userFixture, "--operation", "questdb.query"}, nil)
	if code != 0 || !strings.Contains(out, "no samples:") || !strings.Contains(errOut, "warning: no questdb.query completions") {
		t.Fatalf("exit %d: %s %s", code, out, errOut)
	}
}

// Both reducers have the same tag. A summary must exclude samples from the
// shorter interval when --span-min excludes it from the span count.
func TestOperationSpanSummaryMinimum(t *testing.T) {
	t.Parallel()
	p, err := parseJFRData(operationFixture, singleEventType("cpu"), parseOpts{collectSpans: true, collectTimestamps: true})
	if err != nil {
		t.Fatal(err)
	}
	var longest spanEvent
	for _, s := range p.spans {
		if s.tag == "q:0:reduce" && s.durationNanos > longest.durationNanos {
			longest = s
		}
	}
	count := 0
	for _, e := range p.timedEvents["cpu"] {
		if e.tid == longest.tid && e.offsetNanos >= longest.offsetNanos && e.offsetNanos < longest.offsetNanos+longest.durationNanos {
			count += e.weight
		}
	}
	if count == 0 {
		t.Fatal("fixture needs a sampled reduction")
	}
	for _, selector := range [][]string{{"--operation", "questdb.query", "--operation-min", "1s"}, {"--span", "q:0:reduce"}} {
		args := []string{"spans", operationFixture, "--span-min", fmt.Sprintf("%dns", longest.durationNanos)}
		code, out, errOut := runCLIForTest(t, append(args, selector...), nil)
		fields := strings.Fields(findLine(out, "q:0:reduce"))
		if code != 0 || len(fields) < 3 || fields[0] != strconv.Itoa(count) || fields[2] != "1" {
			t.Fatalf("want %d samples in one span, got %d: %s %s", count, code, out, errOut)
		}
	}
}

func TestOperationHelp(t *testing.T) {
	t.Parallel()
	for _, cmd := range []string{"hot", "tree", "callers", "threads", "spans", "user-events", "timeline", "info", "collapse"} {
		code, out, errOut := runCLIForTest(t, []string{cmd, "--help"}, nil)
		for _, phrase := range []string{"--operation ", "--operation-min ", "questdb.query", "questdb.wal.txn", "elapsed_ns", "dur_ns"} {
			if code != 0 || !strings.Contains(out, phrase) {
				t.Fatalf("%s --help: exit %d, missing %q (%s)", cmd, code, phrase, errOut)
			}
		}
	}
}

func TestOperationDelayedCompletion(t *testing.T) {
	t.Parallel()
	// QuestDB measured 50 ns of work, then emitted the event at 100 ns.
	// Both tasks belong to the operation, including the one ending before 50 ns.
	for _, tc := range []struct {
		name, tag, other, data string
	}{
		{"questdb.query", "q:3:reduce", "q:4:reduce", "id=3 elapsed_ns=50"},
		{"questdb.wal.txn", "wal:7:8:retry2:copy", "wal:7:8:copy", "table_id=7 seq_from=8 attempt=2 dur_ns=50"},
	} {
		idx := newOperationIndex(operationFilter{name: tc.name, minNanos: 50})
		idx.add(userEvent{offsetNanos: 100, data: tc.data})
		spans := []spanEvent{
			{tag: tc.tag, tid: 1, offsetNanos: 20, durationNanos: 10},
			{tag: tc.tag, tid: 2, offsetNanos: 50, durationNanos: 20},
			{tag: tc.other, tid: 3, offsetNanos: 50, durationNanos: 20},
		}
		samples := []timedEvent{
			{tid: 1, offsetNanos: 25, weight: 4},
			{tid: 1, offsetNanos: 30, weight: 1},
			{tid: 2, offsetNanos: 55, weight: 19},
			{tid: 3, offsetNanos: 55, weight: 1},
		}
		kept := newSpanIndex(idx.selectSpans(spans, nil), nil).filterTimed(samples)
		if len(kept) != 2 || kept[0].tid != 1 || kept[1].tid != 2 || sumEventWeights(kept) != 23 {
			t.Errorf("%s: expected both tasks and 23 samples, got %v", tc.name, kept)
		}
	}
}

func TestOperationIdentityIgnoresTaskTimes(t *testing.T) {
	t.Parallel()
	for _, duration := range []int64{0, 50} {
		idx := newOperationIndex(operationFilter{name: "questdb.query"})
		idx.add(userEvent{offsetNanos: 100, data: fmt.Sprintf("id=3 elapsed_ns=%d", duration)})
		var spans []spanEvent
		for _, start := range []int64{math.MinInt64, 0, 40, 41, 50, 90, 99, 100, 200} {
			spans = append(spans, spanEvent{tag: "q:3:reduce", offsetNanos: start, durationNanos: 10})
		}
		spans = append(spans, spanEvent{tag: "q:3:reduce", offsetNanos: 100})
		var diagnostic bytes.Buffer
		got := idx.selectSpans(slices.Clone(spans), &diagnostic)
		if !slices.Equal(got, spans) || strings.Contains(diagnostic.String(), "warning:") {
			t.Errorf("duration %d: got %v, %s", duration, got, &diagnostic)
		}
	}
}

func TestOperationPartialRecording(t *testing.T) {
	t.Parallel()
	// The query started before capture, but one task is visible.
	task := spanEvent{tag: "q:0:reduce", offsetNanos: 10, durationNanos: 20}
	for _, tc := range []struct {
		min  int64
		want []spanEvent
	}{
		{100, []spanEvent{task}},
		{101, nil},
	} {
		idx := newOperationIndex(operationFilter{name: "questdb.query", minNanos: tc.min})
		idx.add(userEvent{offsetNanos: 40, data: "id=0 elapsed_ns=100"})
		var diagnostic bytes.Buffer
		got := idx.selectSpans([]spanEvent{task}, &diagnostic)
		if !slices.Equal(got, tc.want) || strings.Contains(diagnostic.String(), "began before recording") != (len(tc.want) > 0) {
			t.Errorf("min %d: spans %v, %s", tc.min, got, &diagnostic)
		}
	}
}
