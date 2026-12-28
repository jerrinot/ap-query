package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"testing"
)

func TestQueryContextCLI(t *testing.T) {
	t.Parallel()
	data := readFixture(t, operationFixture)
	zipped := writeTemp(t, "trace.gz", gzipped(t, data))
	var reference string
	for _, path := range []string{operationFixture, zipped} {
		code, out, errOut := runCLIForTest(t, []string{"queries", path, "--id", "0", "--context", "--from", "4s"}, nil)
		if code != 0 || errOut != "" {
			t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errOut)
		}
		if reference != "" && out != reference {
			t.Fatalf("gzip: %s vs %s", reference, out)
		}
		reference = out
		lines := strings.Join(strings.Fields(out), " ")
		for _, want := range []string{"Query 0 elapsed=6.25s wait=6.00s outcome=ok", "table=trades table_id=7 txn=36 seq_txn=30",
			"open ", "first ", "101 0 8.00ms 11.00ms", "reduce ", "2 threads", "5 1 51.00ms 15.00ms", "CPU covers", "wall ",
			"helper q:0:reduce reader_mmaps=1 replacements=1 old_refs=2"} {
			if !strings.Contains(lines, want) {
				t.Errorf("no %q in %s", want, out)
			}
		}
		if strings.Contains(out, "seq_from=31") || strings.Contains(out, "source=ambiguous") || strings.Count(out, "reader_mmaps=") != 1 {
			t.Fatalf("unexpected WAL or mapping attribution: %s", out)
		}
	}
	code, out, errOut := runCLIForTest(t, []string{"queries", operationFixture, "--id", "10", "--context", "--vs-id", "0"}, nil)
	if code != 0 || errOut != "" || !strings.Contains(out, "Query 10 elapsed=90.00ms") || strings.Contains(out, "CPU covers") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errOut)
	}
	assertQueryLines(t, out, "elapsed 6.25s 90.00ms -6.16s")
	last := writeTemp(t, "last.jfr", data[binary.BigEndian.Uint64(data[8:]):])
	code, out, errOut = runCLIForTest(t, []string{"queries", last, "--id", "0", "--context"}, nil)
	if code != 0 || !strings.Contains(out, "No recorded query phases.") || !strings.Contains(errOut, "began before recording") {
		t.Fatalf("partial: exit %d, stdout %q, stderr %q", code, out, errOut)
	}
	code, out, errOut = runCLIForTest(t, []string{"queries", operationFixture, "--id", "0", "--context", "--where", "table=other"}, nil)
	if code != 0 || out != "No queries match.\n" || errOut != "" {
		t.Fatalf("filtered: exit %d, stdout %q, stderr %q", code, out, errOut)
	}
	code, out, errOut = runCLIForTest(t, []string{"queries", operationFixture, "--context"}, nil)
	if code == 0 || out != "" || !strings.Contains(errOut, "--context requires --id") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errOut)
	}
}

func TestPhaseHot(t *testing.T) {
	t.Parallel()
	idx := newSpanIndex([]spanEvent{{tid: 1, offsetNanos: 10, durationNanos: 5}, {tid: 1, offsetNanos: 12, durationNanos: 6}}, nil)
	ev := func(name string, tid uint64, at int64, weight int) timedEvent {
		return timedEvent{tid: tid, offsetNanos: at, stackKey: name, frames: []string{name}, weight: weight}
	}
	p := &parsedProfile{execEventName: "cpu", timedEvents: map[string][]timedEvent{
		"cpu": {ev("A.cpu", 1, 15, 1)},
		"wall": {ev("B.before", 1, 9, 50), ev("B.start", 1, 10, 1), ev("C.otherThread", 2, 12, 100),
			ev("pkg.D.inside", 1, 14, 8), ev("B.late", 1, 18, 30)},
	}}
	if got := phaseHot(p, idx); got != "wall 8/9 D.inside" {
		t.Fatal(got)
	}
	p.timedEvents["wall"] = []timedEvent{ev("B.late", 1, 18, 30)}
	if got := phaseHot(p, idx); got != "cpu 1/1 A.cpu" {
		t.Fatal(got)
	}
	p.execEventName = "page-faults"
	if got := phaseHot(p, idx); got != "-" {
		t.Fatal(got)
	}
	p.timedEvents["page-faults"] = p.timedEvents["cpu"]
	if got := phaseHot(p, idx); got != "page-faults 1/1 A.cpu" {
		t.Fatal(got)
	}
}

func TestQueryContextMultipleReaders(t *testing.T) {
	t.Parallel()
	code, out, errOut := runCLIForTest(t, []string{"queries", "testdata/joins.jfr", "--id", "0", "--context"}, nil)
	if code != 0 || errOut != "" {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	for _, s := range []string{"table=trades", "table=other", "--where table_id=", "q:0:open reader_mmaps=1 replacements=1 old_refs=4 source=ambiguous"} {
		if !strings.Contains(out, s) {
			t.Errorf("no %q in %s", s, out)
		}
	}
	if strings.Contains(out, "wal.txn") || strings.Count(out, "reader_mmaps=") != 1 {
		t.Fatal(out)
	}
}

func TestQueryContextErrors(t *testing.T) {
	t.Parallel()
	c := newQueryCollector(0, nil)
	c.context = newQueryContext()
	data, err := c.read("testdata/joins.jfr", io.Discard)
	mustNoErr(t, err)
	q := c.byID[0]
	if err := c.context.print(io.Discard, data[:80], q, 0); err == nil || !strings.Contains(err.Error(), "parse event") {
		t.Errorf("partial JFR: %v", err)
	}
	if err := c.context.print(failedQueryOutput{}, data, q, 0); err != io.ErrClosedPipe {
		t.Errorf("closed pipe: %v", err)
	}
}

type failedQueryOutput struct{}

func (failedQueryOutput) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestQueryContextMappingSource(t *testing.T) {
	t.Parallel()
	// The filter hides the other table of both joins. Only the self-join
	// (query 2) can attribute its mapping to a single table version.
	code, out, errOut := runCLIForTest(t, []string{"queries", "testdata/joins.jfr", "--id", "0", "--context", "--where", "table_id=7"}, nil)
	if code != 0 || errOut != "" || strings.Contains(out, "table=other") || !strings.Contains(out, "wal.txn") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errOut)
	}
	var mappings []string
	for line := range strings.Lines(out) {
		if strings.Contains(line, "reader_mmaps=") {
			mappings = append(mappings, strings.Join(strings.Fields(line)[2:], " "))
		}
	}
	want := []string{
		"q:2:open reader_mmaps=1",
		"q:1:open reader_mmaps=1 source=ambiguous",
		"q:0:open reader_mmaps=1 replacements=1 old_refs=4 source=ambiguous",
	}
	if !slices.Equal(mappings, want) {
		t.Fatal(out)
	}
}

func TestQueryContextSkipsFutureMappings(t *testing.T) {
	t.Parallel()
	mappingsThrough := func(end int64) map[uint64][]readerMapping {
		c := newQueryContext()
		c.addMapping(userEvent{tid: 1, offsetNanos: 12, data: "tag=MMAP_TABLE_READER"})
		c.addMapping(userEvent{tid: 2, offsetNanos: 11, data: "tag=MMAP_TABLE_READER"})
		c.addMapping(userEvent{tid: 1, offsetNanos: 10, data: "tag=MMAP_TABLE_READER old_refs=2"})
		return c.related(&querySummary{offset: end}).mappings
	}
	if got := mappingsThrough(9); len(got) != 0 {
		t.Fatalf("retained future mappings %v", got)
	}
	if got := mappingsThrough(10); len(got) != 1 || !slices.Equal(got[1], []readerMapping{{at: 10, refs: 2}}) {
		t.Fatalf("expected only the mapping at completion, got %v", got)
	}
}

func TestQueryContextActivity(t *testing.T) {
	t.Parallel()
	q := &querySummary{id: 8, offset: 200_000, readers: []string{"id=8 table=ticks table_id=7 txn=102 seq_txn=32"}}
	ctx := newQueryContext()
	// Deliberately out of order. An event at the start belongs to the open,
	// one at the end does not. Names alone cannot identify a worker.
	for _, m := range []struct {
		tid  uint64
		at   int64
		data string
	}{
		{3, 64, "tag=MMAP_TABLE_READER old_refs=2"},
		{3, 65, "tag=MMAP_TABLE_READER old_refs=4"},
		{3, 60, "tag=MMAP_TABLE_READER old_refs=3"},
		{5, 62, "tag=MMAP_TABLE_READER old_refs=99"},
		{3, 59, "tag=MMAP_TABLE_READER old_refs=99"},
		{3, 63, "tag=MMAP_TABLE_WRITER old_refs=99"},
		{6, 90, "tag=MMAP_TABLE_READER"},
		{7, 95, "tag=MMAP_TABLE_READER"},
		{3, 210, "tag=MMAP_TABLE_READER old_refs=99"},
	} {
		ctx.addMapping(userEvent{tid: m.tid, thread: "pool", offsetNanos: m.at * 1000, data: m.data})
	}
	related := ctx.related(q)
	for _, s := range []spanEvent{
		{tag: "q:5:open", tid: 3, thread: "pool", offsetNanos: 60_000, durationNanos: 5_000},
		{tag: "q:3:open", tid: 5, thread: "pool", offsetNanos: 60_000, durationNanos: 5_000},
		{tag: "q:4:open", tid: 3, offsetNanos: 50_000, durationNanos: 10_000},
		{tag: "q:5:first", tid: 3, thread: "pool", offsetNanos: 65_000, durationNanos: 5_000},
		{tag: "q:6:open", tid: 3, offsetNanos: 209_000, durationNanos: 5_000},
		{tag: "q:8:open", tid: 6, thread: "main", offsetNanos: 89_000, durationNanos: 2_000},
		{tag: "q:8:reduce", tid: 7, thread: "worker", offsetNanos: 94_000, durationNanos: 2_000},
		{tag: "q:8:unknown", tid: 3, offsetNanos: 58_000, durationNanos: 2_000},
	} {
		mustNoErr(t, related.addSpan(s))
	}
	for _, e := range []userEvent{
		{name: "questdb.reader", data: "id=5 table_id=7 txn=102"},
		{name: "questdb.reader", data: "id=3 table_id=9 txn=102"},
		{name: "questdb.reader", data: "id=4 table_id=7 txn=101"},
		{name: "questdb.reader", data: "id=6 table_id=7 txn=102"},
		{name: "questdb.wal.txn", offsetNanos: 40_000, thread: "wal", data: "table_id=7 seq_from=30 seq_to=32 attempt=2 rows=12"},
		{name: "questdb.wal.txn", data: "table_id=7 seq_from=33 seq_to=35 rows=99"},
		{name: "questdb.wal.txn", data: "table_id=7 seq_from=21 seq_to=31 rows=99"},
		{name: "questdb.wal.txn", data: "table_id=7 seq_to=35 rows=99"},
		{name: "questdb.wal.txn", data: "table_id=8 seq_from=32 seq_to=32 rows=99"},
		{name: "questdb.partition.merge", offsetNanos: 35_000, thread: "o3", data: "table_id=7 target_txn=102 incoming_rows=12 written_rows=24"},
		{name: "questdb.partition.merge", data: "table_id=8 target_txn=102 incoming_rows=99"},
		{name: "questdb.partition.merge", data: "table_id=7 target_txn=32 incoming_rows=99"},
		{name: "questdb.partition.merge", offsetNanos: 211_000, data: "table_id=7 target_txn=102 incoming_rows=99"},
	} {
		mustNoErr(t, related.addEvent(e))
	}
	var out bytes.Buffer
	mustNoErr(t, related.print(&out, 0))
	assertQueryLines(t, out.String(),
		"0.000035s o3 partition.merge table_id=7 target_txn=102 incoming_rows=12 written_rows=24",
		"0.000040s wal wal.txn table_id=7 seq_from=30 seq_to=32 attempt=2 rows=12",
		"0.000060s pool q:5:open reader_mmaps=2 replacements=2 old_refs=2..3",
		"0.000065s pool q:5:first reader_mmaps=1 replacements=1 old_refs=4",
		"0.000090s main q:8:open reader_mmaps=1",
		"0.000095s worker q:8:reduce reader_mmaps=1")
	if strings.Contains(out.String(), "99") || strings.Index(out.String(), "wal.txn") < strings.Index(out.String(), "partition.merge") {
		t.Fatalf("wrong related activity or order:\n%s", out.String())
	}
	out.Reset()
	mustNoErr(t, related.print(&out, 2))
	if !strings.Contains(out.String(), "4 more") || strings.Contains(out.String(), "q:8:open") {
		t.Fatal(out.String())
	}
}

func TestContextFaultCPU(t *testing.T) {
	t.Parallel()
	c := newQueryCollector(0, nil)
	c.context = newQueryContext()
	for _, data := range []string{
		"span=q:0:reduce minor=1 major=1 user_us=0 sys_us=3",
		"span=q:0:reduce minor=3 major=0 user_us=4 sys_us=5",
		"span=q:0:first minor=1 major=0",
		"span=q:1:first minor=2 major=2 user_us=3 sys_us=4",
	} {
		mustNoErr(t, c.addEvent(userEvent{name: pageFaults, data: data}))
	}
	var out bytes.Buffer
	mustNoErr(t, c.context.printPhases(&out, c.byID[0], nil))
	assertQueryLines(t, out.String(), "first - - - 1 0 - - -", "reduce - - - 4 1 4.00us 8.00us -")
	err := c.addEvent(userEvent{name: pageFaults, data: fmt.Sprintf("span=q:0:reduce minor=1 major=0 user_us=1 sys_us=%d", int64(math.MaxInt64))})
	if err == nil || !strings.Contains(err.Error(), "overflow") {
		t.Fatalf("CPU overflow: %v", err)
	}
}
