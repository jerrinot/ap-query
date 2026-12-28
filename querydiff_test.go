package main

import (
	"bytes"
	"math"
	"strings"
	"testing"
)

func TestCompareQueryIDs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		flags []string
		lines []string
	}{
		{[]string{"--id", "0", "--vs-id", "10"}, []string{
			"METRIC 10 0 DELTA", "elapsed 90.00ms 6.25s +6.16s", "wait 0ns 6.00s +6.00s",
			"minor - 106 -", "major - 1 -", "outcome error ok -", "table_id - 7 -", "txn - 36 -",
		}},
		{[]string{"--vs-id", "0", "--id", "10"}, []string{
			"METRIC 0 10 DELTA", "elapsed 6.25s 90.00ms -6.16s", "wait 6.00s 0ns -6.00s",
			"minor 106 - -", "major 1 - -", "outcome ok error -",
		}},
		{[]string{"--id", "0", "--vs-id", "17"}, []string{"No match for query 17."}},
		{[]string{"--id", "17", "--vs-id", "0"}, []string{"No match for query 17."}},
		{[]string{"--id", "0", "--vs-id", "10", "--where", "table_id=7"}, []string{"No match for query 10."}},
		{[]string{"--id", "0", "--vs-id", "10", "--from", "3s"}, []string{"No match for query 10."}},
		{[]string{"--id", "10", "--vs-id", "0", "--min", "1s"}, []string{"No match for query 10."}},
	} {
		code, out, errOut := runCLIForTest(t, append([]string{"queries", operationFixture}, tc.flags...), nil)
		if code != 0 || errOut != "" {
			t.Fatalf("%v: exit %d, stderr %q", tc.flags, code, errOut)
		}
		assertQueryLines(t, out, tc.lines...)
	}
}

func assertQueryLines(t *testing.T, out string, want ...string) {
	t.Helper()
	lines := make(map[string]bool)
	for line := range strings.Lines(out) {
		lines[strings.Join(strings.Fields(line), " ")] = true
	}
	for _, s := range want {
		if !lines[s] {
			t.Errorf("missing line %q in:\n%s", s, out)
		}
	}
}

func TestCompareQueryFlagErrors(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		flags string
		want  string
	}{
		{"--vs-id 0", "--vs-id requires --id"},
		{"--id 0 --id 10", "must not be repeated"},
		{"--id 0 --vs-id 10 --vs-id 0", "must not be repeated"},
		{"--id 10 --vs-id -1", "--vs-id"},
		{"--id 10 --vs-id 9223372036854775808", "--vs-id"},
		{"--id 10 --vs-id=", "--vs-id"},
		{"--id 10 --vs-id a", "--vs-id"},
		{"--id 0 --vs-id 10 --top 1", "--top"},
		{"--vs-from 1s", "--from or --to"},
		{"--from 1s --vs-to -1ns", "--vs-to"},
		{"--from 1s --vs-from bad", "--vs-from"},
		{"--from 1s --vs-from 4s --vs-to 3s", "--vs-to"},
		{"--from 1s --vs-from=", "--vs-from"},
		{"--to 1s --vs-from= --vs-to 2s", "--vs-from"},
		{"--from= --to 1s --vs-from 1s", "--from"},
		{"--from 1s --vs-from 2s --vs-from 3s", "--vs-from"},
		{"--to 1s --vs-from 2s --id 10", "--id"},
		{"--to 1s --vs-from 2s --top 0", "--top"},
	} {
		code, out, errOut := runCLIForTest(t, append([]string{"queries", operationFixture}, strings.Fields(tc.flags)...), nil)
		if code == 0 || out != "" || !strings.Contains(errOut, tc.want) {
			t.Errorf("%s: exit %d, stdout %q, stderr %q", tc.flags, code, out, errOut)
		}
	}
}

func TestCompareQueryWindows(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		flags string
		lines []string
	}{
		{"--to 4s --vs-from 4s", []string{"METRIC [0s,4s) [4s,end) DELTA", "queries 1 1 0",
			"elapsed.p50 90.00ms 6.25s +6.16s", "elapsed.p95 90.00ms 6.25s +6.16s", "elapsed.p99 90.00ms 6.25s +6.16s",
			"wait.p99 0ns 6.00s +6.00s", "minor.p99 - 106 -", "major.p99 - 1 -"}},
		{"--from 4s --vs-to 4s", []string{"queries 1 1 0", "elapsed.p99 6.25s 90.00ms -6.16s"}},
		{"--from 0s --vs-to 10s", []string{"queries 2 2 0", "elapsed.p50 90.00ms 90.00ms 0ns",
			"elapsed.p99 6.25s 6.25s 0ns", "minor.p99 106(n=1) 106(n=1) 0"}},
		{"--to 4s --vs-from 4s --where table_id=7", []string{"queries 0 1 +1", "elapsed.p99 - 6.25s -"}},
		{"--to 4s --vs-from 4s --min 1s", []string{"queries 0 1 +1", "elapsed.p99 - 6.25s -"}},
		{"--to 0s --vs-from 1s --vs-to 1s", []string{"queries 0 0 0", "elapsed.p99 - - -"}},
	} {
		code, out, errOut := runCLIForTest(t, append([]string{"queries", operationFixture}, strings.Fields(tc.flags)...), nil)
		if code != 0 || errOut != "" {
			t.Fatalf("%s: exit %d, stdout %q, stderr %q", tc.flags, code, out, errOut)
		}
		assertQueryLines(t, out, tc.lines...)
	}
}

func TestQueryWindowsByCompletion(t *testing.T) {
	t.Parallel()
	// Completions 0..99 and 100..200. Elapsed time increases, but first
	// fetch work decreases and only every second query has counters.
	c := newQueryCollector(-1, nil)
	for i := int64(0); i <= 200; i++ {
		q := c.query(i)
		q.elapsed = i + 1
		q.first = 201 - i
		q.offset = 300 + i
		if i%2 == 0 {
			q.minor, q.major = i, 0
		}
	}
	a, b := durationWindow{fromNanos: 300, toNanos: 400}, durationWindow{fromNanos: 400, toNanos: 501}
	left, right := c.rows(&a, &b, 0, nil)
	var out bytes.Buffer
	mustNoErr(t, printQueryWindows(&out, a, b, left, right))
	assertQueryLines(t, out.String(), "queries 100 101 +1", "elapsed.p50 50ns 151ns +101ns",
		"elapsed.p95 95ns 196ns +101ns", "elapsed.p99 99ns 200ns +101ns",
		"first.p99 200ns 100ns -100ns", "minor.p99 98(n=50) 200(n=51) +102", "major.p99 0(n=50) 0(n=51) 0")
}

func TestQueryDelta(t *testing.T) {
	t.Parallel()
	base := &querySummary{id: 4652, elapsed: 17_779_900, wait: 0, open: 97_999, first: 17_498_861, reduce: -1,
		minor: -1, major: -1, outcome: "ok", readers: []string{"id=4652 table=ticks table_id=8 txn=723 seq_txn=251"}}
	target := &querySummary{id: 4655, elapsed: 141_780_328, wait: 0, open: 97_541, first: 141_587_872, reduce: -1,
		minor: 48_404, major: 0, outcome: "ok", readers: []string{"id=4655 table=ticks table_id=8 txn=724 seq_txn=252"}}
	var out bytes.Buffer
	mustNoErr(t, printQueryDiff(&out, base, target))
	assertQueryLines(t, out.String(),
		"METRIC 4652 4655 DELTA", "elapsed 17.78ms 141.78ms +124.00ms", "wait 0ns 0ns 0ns",
		"open 98.00us 97.54us -458ns", "first 17.50ms 141.59ms +124.09ms", "reduce - - -",
		"minor - 48404 -", "major - 0 -", "table_id 8 8 -", "txn 723 724 +1", "seq_txn 251 252 +1")
	// A self-join can open the same table version twice.
	base.readers = append(base.readers, base.readers[0])
	out.Reset()
	mustNoErr(t, printQueryDiff(&out, base, target))
	assertQueryLines(t, out.String(), "txn 723 724 +1")
	target.readers = []string{"id=4655 table=ticks table_id=9 txn=724 seq_txn=252"}
	base.minor, target.minor = math.MaxInt64, 0
	base.major, target.major = 0, 0
	out.Reset()
	mustNoErr(t, printQueryDiff(&out, base, target))
	assertQueryLines(t, out.String(), "table_id 8 9 -", "txn 723 724 -", "seq_txn 251 252 -",
		"minor 9223372036854775807 0 -9223372036854775807", "major 0 0 0")
	target.readers = append(target.readers, base.readers...)
	out.Reset()
	mustNoErr(t, printQueryDiff(&out, base, target))
	if strings.Contains(out.String(), "724") || strings.Contains(out.String(), "+1\n") || !strings.Contains(out.String(), "--where table_id=") {
		t.Fatal("ambiguous multi-reader comparison", out.String())
	}
	base.readers, target.readers = nil, nil
	out.Reset()
	mustNoErr(t, printQueryDiff(&out, base, target))
	if strings.Contains(out.String(), "txn") || strings.Contains(out.String(), "table_id") {
		t.Fatalf("old recordings have no readers: %s", out.String())
	}
}
