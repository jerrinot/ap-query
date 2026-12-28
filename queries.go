package main

import (
	"cmp"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
)

const (
	queryReader = "questdb.reader"
	pageFaults  = "questdb.page_faults"
)

type querySummary struct {
	id, elapsed, wait, offset int64
	open, first, reduce       int64
	minor, major              int64
	outcome, thread           string
	readers                   []string
}

func newQueriesCmd(streams appIO) *cobra.Command {
	var top int
	var context bool
	var min time.Duration
	var from, to, vsFrom, vsTo string
	var terms []string
	id, vsID := int64(-1), int64(-1)
	cmd := &cobra.Command{
		Use:   "queries <file>",
		Short: "Find slow QuestDB queries, inspect one ID or compare IDs and time windows",
		Long: `List completed QuestDB queries, longest first. ELAPSED includes client WAIT.
OPEN, FIRST and REDUCE sum recorded work in cursor setup, first fetch and
parallel tasks. Tasks can overlap. A reader snapshot can appear without OPEN.
MINOR and MAJOR sum Linux page faults during FIRST and REDUCE.
Older recordings can also include OPEN faults.
A dash means missing data. QuestDB omits fault events when both counts are zero.

--id 321 --context shows the phase starts, workers and top methods by self
samples (wall, then the execution event). CPU covers only intervals reporting
faults. Related activity includes WAL batches, merges and reader mappings
through completion. Mapping rows name the open, first or reduce span, which
can belong to another query reading the same table version. When a query reads
multiple versions, source=ambiguous means the mapping could belong to any
of them. --where cannot identify the source because mmap events omit table IDs.
old_refs counts references to a mapping when QuestDB replaced it.

--id 321 --vs-id 318 compares a query with an explicit baseline. Add --context
for 321's details. Check the SQL in the server log before comparing IDs.
Specify each ID and window bound at most once.
--from/--to select completions in [from, to), keeping earlier work. Add
--vs-from or --vs-to for a second window. DELTA is right minus left.
Percentiles use nearest ranks on recorded values before --top. A suffix
like (n=7) means only seven queries reported that metric. Fast setups often
leave no span, so open.p99 can skew high and even exceed elapsed.p99.
Omit --min to compare elapsed time across all matching queries.

--min compares exact durations before rounding. All query views show two
decimal places for microseconds, milliseconds and seconds.

Filters apply to both sides. All --where terms must match one questdb.reader.
Only matching readers appear. Query totals still include all recorded work.`,
		Example: `  ap-query queries profile.jfr --min 100ms --top 5
  ap-query queries profile.jfr --id 321 --context
  ap-query queries profile.jfr --id 321 --vs-id 318
  ap-query queries profile.jfr --where table=ticks --from 5s --to 1m --vs-from 1m --vs-to 2m
  ap-query queries profile.jfr --where table_id=8 --where txn=2391
  ap-query user-events profile.jfr --span 'q:321:.*' --list`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if min < 0 {
				return fmt.Errorf("--min must not be negative")
			}
			if vsID >= 0 && id < 0 {
				return fmt.Errorf("--vs-id requires --id")
			}
			if context && id < 0 {
				return fmt.Errorf("--context requires --id")
			}
			if vsID >= 0 && !context && cmd.Flags().Changed("top") {
				return fmt.Errorf("--top limits a query list and cannot be used with --vs-id")
			}
			window, err := parseDurationWindow("--from", from, "--to", to)
			if err != nil {
				return err
			}
			var second *durationWindow
			if vsFrom != "" || vsTo != "" {
				if !window.specified {
					return fmt.Errorf("a window comparison requires --from or --to")
				}
				if id >= 0 || cmd.Flags().Changed("top") {
					return fmt.Errorf("a window comparison cannot use --id or --top")
				}
				vs, err := parseDurationWindow("--vs-from", vsFrom, "--vs-to", vsTo)
				if err != nil {
					return err
				}
				second = &vs
			}
			where, err := parseWhere(terms)
			if err != nil {
				return err
			}
			streams = streams.withDefaults()
			queries := newQueryCollector(id, where)
			queries.vsID = vsID
			if context {
				queries.context = newQueryContext()
			}
			data, err := queries.read(args[0], streams.err)
			if err != nil {
				return err
			}
			return queries.print(streams, data, window, second, int64(min), top)
		},
	}
	windowBound(cmd, &from, "from", "Include queries completed at or after `DURATION` from the start")
	windowBound(cmd, &to, "to", "Include queries completed before `DURATION` from the start")
	windowBound(cmd, &vsFrom, "vs-from", "Start the second window at `DURATION` from the start")
	windowBound(cmd, &vsTo, "vs-to", "End the second window at `DURATION` from the start")
	cmd.Flags().DurationVar(&min, "min", 0, "Minimum elapsed time, including client wait")
	queryID := func(dest *int64) func(string) error {
		return func(value string) error {
			if *dest >= 0 {
				return fmt.Errorf("must not be repeated")
			}
			*dest = parseOperationNumber(value)
			if *dest < 0 {
				return fmt.Errorf("expected a non-negative query ID")
			}
			return nil
		}
	}
	cmd.Flags().Func("id", "Select a single query `ID`", queryID(&id))
	cmd.Flags().BoolVar(&context, "context", false, "Show --id phase details, sampled methods and related reader and writer activity")
	cmd.Flags().Func("vs-id", "Compare --id with this baseline `ID` (delta = --id minus --vs-id)", queryID(&vsID))
	cmd.Flags().StringArrayVar(&terms, "where", nil, "Require a questdb.reader key=value field (repeatable)")
	countVar(cmd, &top, "top", 20, "Limit query rows or related events with --context (0 = unlimited)")
	return cmd
}

func (c *queryCollector) read(path string, errOut io.Writer) ([]byte, error) {
	if path == "-" {
		return nil, fmt.Errorf("queries requires a JFR file")
	}
	data, err := readInput(path, nil)
	if err != nil {
		return nil, err
	}
	if !isJFR(data) {
		return nil, fmt.Errorf("queries requires a JFR file: %w", errNotJFR(path))
	}
	return data, c.parse(data, errOut)
}

func (c *queryCollector) parse(data []byte, errOut io.Writer) error {
	p, err := parseJFR(data, nil, c.parseOpts(errOut))
	if err != nil {
		return err
	}
	if err := checkUserType(p.userCounts, queryOperation); err != nil {
		return err
	}
	if len(c.where) > 0 {
		return checkUserType(p.userCounts, queryReader)
	}
	return nil
}

func (c *queryCollector) print(streams appIO, data []byte, window durationWindow, second *durationWindow, minElapsed int64, top int) error {
	rows, other := c.rows(&window, second, minElapsed, streams.err)
	if second != nil {
		return printQueryWindows(streams.out, window, *second, rows, other)
	}
	if c.vsID >= 0 {
		// Only the selected IDs can be present. Both must pass the filters.
		for _, n := range []int64{c.vsID, c.id} {
			if !slices.Contains(rows, c.byID[n]) {
				fmt.Fprintf(streams.out, "No match for query %d.\n", n)
				return nil
			}
		}
		if err := printQueryDiff(streams.out, c.byID[c.vsID], c.byID[c.id]); err != nil || c.context == nil {
			return err
		}
	}
	if c.context != nil && len(rows) > 0 {
		return c.context.print(streams.out, data, c.byID[c.id], top)
	}
	return printQueries(streams.out, rows, top)
}

// Rows are descending. The nearest rank from the low end is ceil(n*p/100).
func queryElapsed(rows []*querySummary, p int) int64 {
	if len(rows) == 0 {
		return -1
	}
	return rows[len(rows)*(100-p)/100].elapsed
}

func printQueries(out io.Writer, rows []*querySummary, top int) error {
	if len(rows) == 0 {
		fmt.Fprintln(out, "No queries match.")
		return nil
	}
	fmt.Fprintf(out, "Queries: %d\n", len(rows))
	if len(rows) > 1 {
		fmt.Fprintf(out, "Elapsed: p50=%s p95=%s p99=%s\n",
			queryDuration(queryElapsed(rows, 50)), queryDuration(queryElapsed(rows, 95)), queryDuration(queryElapsed(rows, 99)))
	}
	rows = rows[:truncate(len(rows), top)]
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tELAPSED\tWAIT\tOPEN\tFIRST\tREDUCE\tMINOR\tMAJOR\tOUTCOME\tREADERS")
	for _, q := range rows {
		fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", q.id, queryDuration(q.elapsed), queryDuration(q.wait),
			queryDuration(q.open), queryDuration(q.first), queryDuration(q.reduce), queryCount(q.minor), queryCount(q.major), q.outcome, q.readerText())
	}
	return w.Flush()
}

func (q *querySummary) readerText() string {
	if len(q.readers) == 0 {
		return "-"
	}
	names := make([]string, len(q.readers))
	prefix := "id=" + strconv.FormatInt(q.id, 10) + " "
	for i, data := range q.readers {
		names[i] = displayUserText(strings.TrimPrefix(data, prefix))
	}
	return strings.Join(names, " | ")
}

type readerVersion struct {
	table, txn, seq int64
}

// Self-joins can report a snapshot more than once.
func (q *querySummary) reader() (version readerVersion, multiple bool) {
	missing := readerVersion{-1, -1, -1}
	version = missing
	for i, data := range q.readers {
		e := userEvent{data: data}
		v := readerVersion{queryNumber(e, "table_id"), queryNumber(e, "txn"), queryNumber(e, "seq_txn")}
		if i > 0 && version != v {
			return missing, true
		}
		version = v
	}
	return version, false
}

// Fold spans and events into one row per ID as we parse them. A completion
// can be several chunks away from its reader or tasks, in either direction.
type queryCollector struct {
	id, vsID int64
	where    map[string]string
	context  *queryContext
	byID     map[int64]*querySummary
	invalid  int
}

func newQueryCollector(id int64, where map[string]string) *queryCollector {
	return &queryCollector{id: id, vsID: -1, where: where, byID: make(map[int64]*querySummary)}
}

func (c *queryCollector) parseOpts(errOut io.Writer) parseOpts {
	types := []string{queryOperation, queryReader, pageFaults}
	if c.context != nil {
		types = append(types, "questdb.mmap")
	}
	return parseOpts{userTypes: types, onSpan: c.addSpan, onUser: c.addEvent, errOut: errOut}
}

func (c *queryCollector) query(id int64) *querySummary {
	if id < 0 || c.id >= 0 && id != c.id && id != c.vsID {
		return nil
	}
	q := c.byID[id]
	if q == nil {
		q = &querySummary{id: id, elapsed: -1, open: -1, first: -1, reduce: -1, minor: -1, major: -1}
		c.byID[id] = q
	}
	return q
}

func (c *queryCollector) addSpan(s spanEvent) error {
	n, phase := queryTag(s.tag)
	q := c.query(n)
	if q == nil {
		return nil
	}
	var dst *int64
	switch phase {
	case "open":
		dst = &q.open
	case "first":
		dst = &q.first
	case "reduce":
		dst = &q.reduce
	}
	if !addQueryValue(dst, s.durationNanos) {
		return fmt.Errorf("query %d: %s duration overflow", n, phase)
	}
	if c.context != nil && n == c.id {
		c.context.spans = append(c.context.spans, s)
	}
	return nil
}

func (c *queryCollector) addEvent(e userEvent) error {
	switch e.name {
	case queryOperation:
		n, elapsed := queryCompletion(e)
		if n < 0 || elapsed < 0 || e.offsetNanos < 0 {
			c.invalid++
			return nil
		}
		if q := c.query(n); q != nil {
			q.elapsed, q.offset = elapsed, e.offsetNanos
			q.thread = e.thread
			q.wait = queryNumber(e, "client_wait_ns")
			outcome, ok := e.field("outcome")
			if !ok {
				outcome = "-"
			}
			q.outcome = displayUserText(outcome)
		}
	case queryReader:
		if q := c.query(queryNumber(e, "id")); q != nil && e.matchesFields(c.where) {
			q.readers = append(q.readers, e.data)
		}
	case pageFaults:
		tag, _ := e.field("span")
		n, phase := queryTag(tag)
		if q := c.query(n); q != nil {
			minor, major := queryNumber(e, "minor"), queryNumber(e, "major")
			if minor < 0 || major < 0 {
				return nil
			}
			if !addQueryValue(&q.minor, minor) || !addQueryValue(&q.major, major) {
				return fmt.Errorf("query %d: page fault count overflow", n)
			}
			if c.context != nil && n == c.id {
				return c.context.addFaults(phase, e, minor, major)
			}
		}
	case "questdb.mmap":
		if c.context != nil {
			c.context.addMapping(e)
		}
	}
	return nil
}

func (c *queryCollector) rows(window, other *durationWindow, minElapsed int64, errOut io.Writer) (rows, second []*querySummary) {
	orphans, partial, matches := 0, 0, 0
	for _, q := range c.byID {
		if len(c.where) > 0 && len(q.readers) == 0 {
			continue
		}
		if q.elapsed < 0 {
			orphans++
			continue
		}
		a, b := window.contains(q.offset), other != nil && other.contains(q.offset)
		if q.elapsed < minElapsed || !a && !b {
			continue
		}
		matches++
		if q.elapsed > q.offset {
			partial++
		}
		if a {
			rows = append(rows, q)
		}
		if b {
			second = append(second, q)
		}
	}
	if c.invalid > 0 {
		warnf(errOut, "warning: skipped %d invalid questdb.query completions (missing or invalid ID or duration)\n", c.invalid)
	}
	if orphans > 0 {
		warnf(errOut, "warning: skipped work without a completion (query count %d). Use --span for raw tags.\n", orphans)
	}
	if partial > 0 {
		warnf(errOut, "warning: questdb.query task coverage may be incomplete (%d of %d began before recording started)\n", partial, matches)
	}
	order := func(a, b *querySummary) int {
		return cmp.Or(cmp.Compare(b.elapsed, a.elapsed), cmp.Compare(a.id, b.id))
	}
	slices.SortFunc(rows, order)
	slices.SortFunc(second, order)
	return rows, second
}

func queryNumber(e userEvent, key string) int64 {
	s, _ := e.field(key)
	return parseOperationNumber(s)
}

func addQueryValue(dst *int64, n int64) bool {
	v := max(*dst, 0)
	if n > math.MaxInt64-v {
		return false
	}
	*dst = v + n
	return true
}
