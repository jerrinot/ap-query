package main

import (
	"fmt"
	"io"
	"slices"
	"strconv"
	"text/tabwriter"
	"time"
)

func queryDuration(ns int64) string {
	switch {
	case ns < 0:
		return "-"
	case ns < int64(time.Microsecond):
		return fmt.Sprintf("%dns", ns)
	case ns < int64(time.Millisecond):
		return fmt.Sprintf("%.2fus", float64(ns)/1e3)
	case ns < int64(time.Second):
		return fmt.Sprintf("%.2fms", float64(ns)/1e6)
	default:
		return fmt.Sprintf("%.2fs", float64(ns)/1e9)
	}
}

func queryCount(n int64) string {
	if n < 0 {
		return "-"
	}
	return strconv.FormatInt(n, 10)
}

func queryDelta(a, b int64, format func(int64) string) string {
	switch {
	case a < 0 || b < 0:
		return "-"
	case b > a:
		return "+" + format(b-a)
	case b < a:
		return "-" + format(a-b)
	default:
		return format(0)
	}
}

func printQueryDiff(out io.Writer, base, current *querySummary) error {
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintf(w, "METRIC\t%d\t%d\tDELTA\n", base.id, current.id)
	row := func(name string, a, b int64, format func(int64) string) {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", name, format(a), format(b), queryDelta(a, b, format))
	}
	row("elapsed", base.elapsed, current.elapsed, queryDuration)
	for _, m := range phaseMetrics {
		row(m.name, m.get(base), m.get(current), m.format)
	}
	fmt.Fprintf(w, "outcome\t%s\t%s\t-\n", base.outcome, current.outcome)
	a, multiA := base.reader()
	b, multiB := current.reader()
	if multiA || multiB {
		fmt.Fprintln(w, "Multiple snapshots. Use --where table_id=... to compare one table.")
	} else if len(base.readers)+len(current.readers) > 0 {
		fmt.Fprintf(w, "table_id\t%s\t%s\t-\n", queryCount(a.table), queryCount(b.table))
		if a.table >= 0 && a.table == b.table {
			row("txn", a.txn, b.txn, queryCount)
			row("seq_txn", a.seq, b.seq, queryCount)
		} else {
			fmt.Fprintf(w, "txn\t%s\t%s\t-\n", queryCount(a.txn), queryCount(b.txn))
			fmt.Fprintf(w, "seq_txn\t%s\t%s\t-\n", queryCount(a.seq), queryCount(b.seq))
		}
	}
	return w.Flush()
}

func queryWindowName(w durationWindow) string {
	to := "end"
	if w.toNanos >= 0 {
		to = time.Duration(w.toNanos).String()
	}
	return fmt.Sprintf("[%s,%s)", time.Duration(max(w.fromNanos, 0)), to)
}

type queryMetric struct {
	name   string
	get    func(*querySummary) int64
	format func(int64) string
}

var phaseMetrics = []queryMetric{
	{"wait", func(q *querySummary) int64 { return q.wait }, queryDuration},
	{"open", func(q *querySummary) int64 { return q.open }, queryDuration},
	{"first", func(q *querySummary) int64 { return q.first }, queryDuration},
	{"reduce", func(q *querySummary) int64 { return q.reduce }, queryDuration},
	{"minor", func(q *querySummary) int64 { return q.minor }, queryCount},
	{"major", func(q *querySummary) int64 { return q.major }, queryCount},
}

func (m queryMetric) p99(rows []*querySummary, values []int64) (int64, string) {
	for _, q := range rows {
		if v := m.get(q); v >= 0 {
			values = append(values, v)
		}
	}
	n := len(values)
	if n == 0 {
		return -1, "-"
	}
	slices.Sort(values)
	v := values[n-1-n/100]
	s := m.format(v)
	if n < len(rows) {
		s += fmt.Sprintf("(n=%d)", n)
	}
	return v, s
}

func printQueryWindows(out io.Writer, a, b durationWindow, left, right []*querySummary) error {
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintf(w, "METRIC\t%s\t%s\tDELTA\n", queryWindowName(a), queryWindowName(b))
	fmt.Fprintf(w, "queries\t%d\t%d\t%s\n", len(left), len(right), queryDelta(int64(len(left)), int64(len(right)), queryCount))
	for _, p := range []int{50, 95, 99} {
		x, y := queryElapsed(left, p), queryElapsed(right, p)
		fmt.Fprintf(w, "elapsed.p%d\t%s\t%s\t%s\n", p, queryDuration(x), queryDuration(y), queryDelta(x, y, queryDuration))
	}
	values := make([]int64, 0, max(len(left), len(right)))
	for _, m := range phaseMetrics {
		x, xs := m.p99(left, values)
		y, ys := m.p99(right, values)
		fmt.Fprintf(w, "%s.p99\t%s\t%s\t%s\n", m.name, xs, ys, queryDelta(x, y, m.format))
	}
	return w.Flush()
}
