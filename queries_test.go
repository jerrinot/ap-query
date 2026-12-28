package main

import (
	"bytes"
	"encoding/binary"
	"math"
	"os"
	"regexp"
	"strings"
	"testing"
)

func TestQueriesCLI(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		flags        []string
		want, absent string
	}{
		{"slowest", []string{"--top", "1"}, "0 6.25s 6.00s", "10 90.00ms"},
		{"across workers and chunks", []string{"--min", "6.25s"}, "106 1 ok table=trades table_id=7 txn=36 seq_txn=30", "90.00ms"},
		{"inclusive", []string{"--min", "90ms", "--top", "0"}, "10 90.00ms 0ns - -", "No queries"},
		{"completion only", []string{"--from", "4s", "--to", "10s"}, "106 1 ok table=trades", "90.00ms"},
		{"before completion", []string{"--to", "4s"}, "10 90.00ms 0ns - -", "6.25s"},
		{"empty window", []string{"--from", "1s", "--to", "1s"}, "No queries match.", "6.25s"},
		{"id zero", []string{"--id", "0"}, "106 1 ok", "90.00ms"},
		{"without counters", []string{"--id", "10"}, "- - error -", "6.25s"},
		{"same snapshot", []string{"--where", "table_id=7", "--where", "txn=36"}, "106 1 ok", "90.00ms"},
		{"different snapshot", []string{"--where", "txn=30"}, "No queries match.", "6.25s"},
		{"none above", []string{"--min", "6250000001ns"}, "No queries match.", "6.25s"},
		{"no such id", []string{"--id", "9223372036854775807"}, "No queries match.", "6.25s"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, out, errOut := runCLIForTest(t, append([]string{"queries", operationFixture}, tc.flags...), nil)
			line := strings.Join(strings.Fields(out), " ")
			if code != 0 || !strings.Contains(line, tc.want) || strings.Contains(line, tc.absent) {
				t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errOut)
			}
		})
	}
}

func TestQueriesFractionalMinimum(t *testing.T) {
	t.Parallel()
	code, out, errOut := runCLIForTest(t, []string{"queries", "testdata/joins.jfr", "--min", "4.5ms"}, nil)
	if code != 0 || errOut != "" {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	assertQueryLines(t, out, "Queries: 1")
	if !strings.Contains(strings.Join(strings.Fields(out), " "), "0 4.57ms 0ns") {
		t.Fatal(out)
	}
}

func TestQueriesErrors(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{operationFixture, "--id", "-1"}, "--id"},
		{[]string{operationFixture, "--id", "9223372036854775808"}, "--id"},
		{[]string{operationFixture, "--id="}, "--id"},
		{[]string{"-"}, "requires a JFR"},
		{[]string{writeTemp(t, "truncated.jfr", readFixture(t, operationFixture)[:80])}, "parse event"},
		{[]string{operationFixture, "--from", "2s", "--to", "1s"}, "--to"},
		{[]string{operationFixture, "--from", "-1s"}, "--from"},
		{[]string{operationFixture, "--to", "bad"}, "--to"},
		{[]string{operationFixture, "--min", "-1ms"}, "--min"},
		{[]string{operationFixture, "--min", "bad"}, "--min"},
		{[]string{operationFixture, "--where", "table_id"}, "--where"},
		{[]string{operationFixture, "--top", "-1"}, "--top"},
		{[]string{"testdata/spans.jfr"}, "questdb.query"},
		{[]string{"testdata/perf.collapsed"}, "requires a JFR"},
		{[]string{"missing.jfr"}, "missing.jfr"},
	} {
		code, _, errOut := runCLIForTest(t, append([]string{"queries"}, tc.args...), nil)
		if code == 0 || !strings.Contains(errOut, tc.want) {
			t.Errorf("%v: exit %d, stderr %q", tc.args, code, errOut)
		}
	}
}

func TestQueriesHelpAndSkill(t *testing.T) {
	t.Parallel()
	code, help, errOut := runCLIForTest(t, []string{"queries", "--help"}, nil)
	if code != 0 || errOut != "" {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	for _, pattern := range []string{
		`queries .* --id \d+ --context`, `queries .* --id \d+ --vs-id \d+`,
		`queries .* --vs-from \S+ --vs-to \S+`, `old_refs`, `source=ambiguous`, `\(n=\d+\)`,
		`open\.p99`, `elapsed\.p99`,
	} {
		re := regexp.MustCompile(pattern)
		if !re.MatchString(help) || !re.MatchString(skillTemplate) {
			t.Errorf("missing query guidance for %q", pattern)
		}
	}
}

func collectTestQueries(p *parsedProfile, where map[string]string) ([]*querySummary, error) {
	c := newQueryCollector(-1, where)
	for _, e := range p.userEvents {
		if err := c.addEvent(e); err != nil {
			return nil, err
		}
	}
	for _, s := range p.spans {
		if err := c.addSpan(s); err != nil {
			return nil, err
		}
	}
	rows, _ := c.rows(nil, nil, 0, nil)
	return rows, nil
}

func TestQuerySummary(t *testing.T) {
	t.Parallel()
	p := &parsedProfile{
		userEvents: []userEvent{
			{name: "questdb.page_faults", data: "span=q:4:reduce minor=5 major=2"},
			{name: "questdb.reader", data: `id=4 table="a b" table_id=6 txn=7 seq_txn=0`},
			{name: "questdb.reader", data: "id=4 table=c table_id=7 txn=8 seq_txn=1"},
			{name: queryOperation, data: "id=4 elapsed_ns=100 client_wait_ns=10 outcome=ok"},
			{name: queryOperation, data: "id=0 elapsed_ns=100"},
			{name: "questdb.page_faults", data: "span=q:4:first minor=37 major=0"},
			{name: "questdb.page_faults", data: "span=q:4:other minor=2 major=5"},
			{name: "questdb.page_faults", data: "span=q:4:first minor=-1 major=3"},
			{name: "questdb.page_faults", data: "span=q:3:first minor=52 major=3"},
		},
		spans: []spanEvent{
			{tag: "q:4:open", durationNanos: 5},
			{tag: "q:4:first", durationNanos: 6},
			{tag: "q:4:first", durationNanos: 12},
			{tag: "q:4:reduce", durationNanos: 40, tid: 2},
			{tag: "q:4:reduce", durationNanos: 40, tid: 3},
		},
	}
	rows, err := collectTestQueries(p, nil)
	if err != nil || len(rows) != 2 || rows[0].id != 0 || rows[0].wait != -1 || rows[0].minor != -1 {
		t.Fatalf("order and missing data: %v %v", rows, err)
	}
	q := rows[1]
	if q.id != 4 || q.elapsed != 100 || q.wait != 10 || q.open != 5 || q.first != 18 || q.reduce != 80 || q.minor != 42 || q.major != 2 || len(q.readers) != 2 {
		t.Fatalf("query: %+v", q)
	}
	rows, err = collectTestQueries(p, map[string]string{"table_id": "6", "txn": "8"})
	if err != nil || len(rows) != 0 {
		t.Fatalf("combined distinct readers: %v %v", rows, err)
	}
	rows, err = collectTestQueries(p, map[string]string{"table": "a b", "txn": "7"})
	if err != nil || len(rows) != 1 || len(rows[0].readers) != 1 || rows[0].reduce != 80 {
		t.Fatalf("filter: %v %v", rows, err)
	}
	p.userEvents = append(p.userEvents, userEvent{name: "questdb.page_faults", data: "span=q:4:open minor=9223372036854775807 major=0"})
	if _, err := collectTestQueries(p, nil); err == nil || !strings.Contains(err.Error(), "overflow") {
		t.Fatalf("overflow: %v", err)
	}
}

func TestQueriesReportsMatchingCount(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		flags []string
		count string
	}{
		{[]string{"--id", "0"}, "1"},
		{[]string{"--where", "table_id=7"}, "1"},
		{[]string{"--top", "1"}, "2"},
	} {
		code, out, errOut := runCLIForTest(t, append([]string{"queries", operationFixture}, tc.flags...), nil)
		if code != 0 || !strings.Contains(out, "Queries: "+tc.count+"\n") || strings.Contains(errOut, "2 selected") {
			t.Fatalf("%v: stdout %q, stderr %q", tc.flags, out, errOut)
		}
	}
}

func TestQueryLatencyBeforeLimit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		n    int
		want string
	}{
		{1, ""},
		{2, "Elapsed: p50=1.00ms p95=2.00ms p99=2.00ms"},
		{100, "Elapsed: p50=50.00ms p95=95.00ms p99=99.00ms"},
		{101, "Elapsed: p50=51.00ms p95=96.00ms p99=100.00ms"},
	} {
		var out bytes.Buffer
		var rows []*querySummary
		for i := tc.n; i > 0; i-- {
			rows = append(rows, &querySummary{id: int64(i), elapsed: int64(i) * 1_000_000})
		}
		if err := printQueries(&out, rows, 1); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), tc.want) || tc.want == "" && strings.Contains(out.String(), "Elapsed:") {
			t.Errorf("%d rows: %s", tc.n, out.String())
		}
	}
}

func TestQueriesMissingCompletion(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(operationFixture)
	if err != nil {
		t.Fatal(err)
	}
	size := binary.BigEndian.Uint64(data[8:])
	first := writeTemp(t, "first.jfr", data[:size])
	last := writeTemp(t, "last.jfr", data[size:])
	code, _, errOut := runCLIForTest(t, []string{"queries", last, "--where", "table=trades"}, nil)
	if code != 1 || !strings.Contains(errOut, "questdb.reader") {
		t.Fatalf("no reader: exit %d, stderr %q", code, errOut)
	}
	code, out, errOut := runCLIForTest(t, []string{"queries", last}, nil)
	if code != 0 || !strings.Contains(out, "6.25s") || !strings.Contains(errOut, "began before recording") {
		t.Fatalf("late start: exit %d, stdout %q, stderr %q", code, out, errOut)
	}
	for _, tc := range []struct {
		id   string
		want string
		warn bool
	}{
		{"0", "No queries match.", true},
		{"10", "10 90.00ms", false},
		{"17", "No queries match.", false},
	} {
		code, out, errOut := runCLIForTest(t, []string{"queries", first, "--id", tc.id}, nil)
		if code != 0 || !strings.Contains(strings.Join(strings.Fields(out), " "), tc.want) || strings.Contains(errOut, "without a completion") != tc.warn {
			t.Errorf("id %s: exit %d, stdout %q, stderr %q", tc.id, code, out, errOut)
		}
	}
}

func TestQueryCollectorKeepsOnlySelectedID(t *testing.T) {
	t.Parallel()
	c := newQueryCollector(10, nil)
	p, err := parseJFRData(operationFixture, nil, c.parseOpts(nil))
	if err != nil {
		t.Fatal(err)
	}
	if len(p.spans) != 0 || len(p.userEvents) != 0 || len(c.byID) != 1 || c.byID[10].elapsed != 90_000_000 || c.byID[10].reduce <= 0 {
		t.Fatalf("retained %d spans, %d events, queries %v", len(p.spans), len(p.userEvents), c.byID)
	}
}

func TestQueryCollectorIncomplete(t *testing.T) {
	t.Parallel()
	c := newQueryCollector(-1, nil)
	for _, e := range []userEvent{
		{name: queryOperation, data: "id=1 elapsed_ns=100", offsetNanos: 80},
		{name: queryOperation, data: "id=2 elapsed_ns=80", offsetNanos: 80},
		{name: queryOperation, data: "id=3 elapsed_ns=-5", offsetNanos: 500},
		{name: queryOperation, data: "elapsed_ns=5", offsetNanos: 500},
		{name: queryOperation, data: "id=4 elapsed_ns=5", offsetNanos: -1},
		{name: queryReader, data: "id=5 table=ticks"},
	} {
		if err := c.addEvent(e); err != nil {
			t.Fatal(err)
		}
	}
	var warnings bytes.Buffer
	got, _ := c.rows(nil, nil, 0, &warnings)
	if len(got) != 2 || got[0].id != 1 || got[1].id != 2 {
		t.Fatalf("rows %v", got)
	}
	for _, msg := range []string{"1 of 2 began before recording started", "3 invalid questdb.query completions", "without a completion (query count 1)"} {
		if !strings.Contains(warnings.String(), msg) {
			t.Errorf("want %q in %q", msg, warnings.String())
		}
	}
}

func TestQuerySpanOverflow(t *testing.T) {
	t.Parallel()
	c := newQueryCollector(-1, nil)
	if err := c.addSpan(spanEvent{tag: "q:9:first", durationNanos: math.MaxInt64}); err != nil {
		t.Fatal(err)
	}
	if err := c.addSpan(spanEvent{tag: "q:9:first", durationNanos: 1}); err == nil || err.Error() != "query 9: first duration overflow" {
		t.Fatalf("overflow: %v", err)
	}
}
