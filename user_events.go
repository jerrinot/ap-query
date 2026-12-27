package main

import (
	"cmp"
	"fmt"
	"io"
	"math"
	"math/big"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

type userOptions struct {
	scopeFlags
	name, group, order string
	where              []string
	list               bool
	top                int
}

func newUserEventsCmd(ioStreams appIO) *cobra.Command {
	var o userOptions
	cmd := &cobra.Command{
		Use:   "user-events <file>",
		Short: "Summarize or list async-profiler user events (JFR only)",
		Long: `Summarize profiler.UserEvent records by type or by a key=value field.
Durations use nonnegative dur_ns values. Filters select events at their
emission time, including --span on the emitting thread. --list prints
recording offsets in time order unless --sort specifies a payload field.
--sort compares decimal values exactly, then text, then missing fields.
--group-by prints <missing> for absent keys and quotes ambiguous labels
such as "" for an empty value and "<missing>" for the literal string.`,
		Example: `  ap-query user-events profile.jfr --type demo.write --group-by table
  ap-query user-events profile.jfr --list --sort dur_ns --top 10`,
		Args: cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error { return o.run(ioStreams, args[0]) },
	}
	o.scopeFlags.register(cmd)
	cmd.Flags().StringVar(&o.name, "type", "", "Exact user event type")
	cmd.Flags().StringArrayVar(&o.where, "where", nil, "Require a key=value field (repeatable)")
	cmd.Flags().StringVar(&o.group, "group-by", "", "Summarize by payload field")
	cmd.Flags().BoolVar(&o.list, "list", false, "Print individual records")
	cmd.Flags().StringVar(&o.order, "sort", "", "Sort --list by field descending, numeric values first")
	cmd.Flags().IntVar(&o.top, "top", 20, "Limit output rows (0 = unlimited)")
	return cmd
}

func (o *userOptions) run(ioStreams appIO, path string) error {
	ioStreams = ioStreams.withDefaults()
	if detectFormat(path) != formatJFR {
		return fmt.Errorf("user-events requires a JFR file")
	}
	if o.top < 0 {
		return fmt.Errorf("--top must not be negative")
	}
	if o.group != "" && o.list {
		return fmt.Errorf("--group-by cannot be used with --list")
	}
	if o.order != "" && !o.list {
		return fmt.Errorf("--sort requires --list")
	}
	where, err := parseWhere(o.where)
	if err != nil {
		return err
	}
	window, err := parseDurationWindow("--from", o.from, "--to", o.to)
	if err != nil {
		return err
	}
	sf, err := parseSpanFilter(o.span, o.spanMin)
	if err != nil {
		return err
	}
	lo := loadOpts{collectUsers: true, collectSpans: sf != nil, errOut: ioStreams.err}
	if o.name != "" {
		lo.userTypes = []string{o.name}
	}
	rec, err := loadRecording(path, ioStreams.in, lo)
	if err != nil {
		return err
	}
	p := rec.parsed
	if err = checkUserType(p.userCounts, o.name); err != nil {
		return err
	}
	var spans *spanIndex
	if sf != nil {
		spans = newSpanIndex(p.spans, sf)
	}
	events := p.userEvents[:0]
	for _, e := range p.userEvents {
		if !e.inScope(window.fromNanos, window.toNanos, o.thread, spans) || !e.matchesFields(where) {
			continue
		}
		events = append(events, e)
	}
	if len(events) == 0 {
		fmt.Fprintln(ioStreams.out, "No user events match.")
		return nil
	}
	if o.list {
		return o.printList(ioStreams.out, events)
	}
	return o.printSummary(ioStreams.out, events)
}

func (e userEvent) inScope(from, to int64, thread string, spans *spanIndex) bool {
	return (from < 0 || e.offsetNanos >= from) && (to < 0 || e.offsetNanos < to) &&
		strings.Contains(e.thread, thread) && (spans == nil || spans.contains(e.tid, e.offsetNanos))
}

func userDuration(ns int64) string {
	if ns < 0 {
		return "-"
	}
	if ns < 1000 {
		return fmt.Sprintf("%dns", ns)
	}
	return formatSpanDuration(ns)
}

func userGroupLabel(value string, present bool) string {
	if !present {
		return "<missing>"
	}
	// Reserve the leading quote for escaped labels and protect whitespace
	// that would otherwise blend into the column padding.
	if value == "" || value == "<missing>" || value[0] == '"' || strings.TrimSpace(value) != value {
		return strconv.Quote(value)
	}
	return displayUserText(value)
}

func (o *userOptions) printSummary(w io.Writer, events []userEvent) error {
	type stats struct {
		name         string
		count, timed int
		total, max   int64
	}
	type groupKey struct {
		value   string
		present bool
	}
	groups := make(map[groupKey]*stats)
	for _, e := range events {
		key := groupKey{e.name, true}
		if o.group != "" {
			key.value, key.present = e.field(o.group)
		}
		g := groups[key]
		if g == nil {
			g = &stats{name: userGroupLabel(key.value, key.present)}
			groups[key] = g
		}
		g.count++
		if d := e.duration(); d >= 0 {
			if math.MaxInt64-g.total < d {
				return fmt.Errorf("total duration overflows for group %q", g.name)
			}
			g.timed++
			g.total += d
			g.max = max(d, g.max)
		}
	}
	rows := make([]*stats, 0, len(groups))
	for _, g := range groups {
		rows = append(rows, g)
	}
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.count != b.count {
			return a.count > b.count
		}
		return a.name < b.name
	})
	label := "TYPE"
	if o.group != "" {
		label = o.group
	}
	const format = "%-24s %9s %10s %10s %10s\n"
	fmt.Fprintf(w, format, label, "COUNT", "TOTAL", "AVG", "MAX")
	for _, g := range rows[:truncate(len(rows), o.top)] {
		total, avg, peak := "-", "-", "-"
		if g.timed > 0 {
			total, avg, peak = userDuration(g.total), userDuration(g.total/int64(g.timed)), userDuration(g.max)
		}
		fmt.Fprintf(w, format, g.name, strconv.Itoa(g.count), total, avg, peak)
	}
	return nil
}

const (
	missingField = iota
	textField
	negativeInfField
	negativeField
	zeroField
	positiveField
	positiveInfField
)

type userRow struct {
	event    *userEvent
	field    string
	kind     int
	digits   string
	places   int64
	exponent *big.Int
}

func (r *userRow) sortKey(key string) {
	s, ok := r.event.field(key)
	if !ok {
		return
	}
	r.field, r.kind = s, textField
	negative := strings.HasPrefix(s, "-")
	if negative || strings.HasPrefix(s, "+") {
		s = s[1:]
	}
	if s == "inf" || s == "Inf" {
		r.kind = positiveInfField
		if negative {
			r.kind = negativeInfField
		}
		return
	}

	// Compare significant digits at the same decimal position. For example,
	// 0012.30 and 1.23e1 both have digits "123" and two places before the
	// point. Even a very large exponent never needs expanding into zeros.
	expAt := strings.IndexAny(s, "eE")
	mantissa := s
	if expAt >= 0 {
		mantissa = s[:expAt]
	}
	whole, fraction, _ := strings.Cut(mantissa, ".")
	digits := whole + fraction
	if digits == "" {
		return
	}
	for i := range len(digits) {
		if digits[i] < '0' || digits[i] > '9' {
			return
		}
	}
	if expAt >= 0 {
		r.exponent, ok = new(big.Int).SetString(s[expAt+1:], 10)
		if !ok {
			return
		}
	}
	digits = strings.TrimLeft(digits, "0")
	if digits == "" {
		r.kind = zeroField
		return
	}
	r.kind = positiveField
	if negative {
		r.kind = negativeField
	}
	r.digits = strings.TrimRight(digits, "0")
	r.places = int64(len(digits) - len(fraction))
	if r.exponent != nil {
		r.exponent.Add(r.exponent, big.NewInt(r.places))
	}
}

func (r userRow) position() *big.Int {
	if r.exponent != nil {
		return r.exponent
	}
	return big.NewInt(r.places)
}

func compareUserRows(a, b userRow) int {
	if a.kind != b.kind {
		return cmp.Compare(b.kind, a.kind)
	}
	var d int
	switch a.kind {
	case positiveField, negativeField:
		if a.exponent == nil && b.exponent == nil {
			d = cmp.Compare(b.places, a.places)
		} else {
			d = b.position().Cmp(a.position())
		}
		if d == 0 {
			d = strings.Compare(b.digits, a.digits)
		}
		if a.kind == negativeField {
			d = -d
		}
	case textField:
		d = strings.Compare(b.field, a.field)
	}
	if d != 0 {
		return d
	}
	return cmp.Compare(a.event.offsetNanos, b.event.offsetNanos)
}

func (o *userOptions) listRows(events []userEvent) ([]userRow, error) {
	limit := truncate(len(events), o.top)
	if limit == 0 {
		return nil, nil
	}
	// Keep the best rows and one batch of candidates. Stable sorting
	// preserves recording order for ties within and across batches.
	rows := make([]userRow, 0, min(len(events), 2*limit))
	var cutoff *userRow
	for i := range events {
		r := userRow{event: &events[i]}
		if o.order != "" {
			r.sortKey(o.order)
		}
		if cutoff != nil && compareUserRows(r, *cutoff) >= 0 {
			continue
		}
		rows = append(rows, r)
		if len(rows) == cap(rows) {
			slices.SortStableFunc(rows, compareUserRows)
			rows = rows[:limit]
			cutoff = &rows[limit-1]
		}
	}
	if len(rows) > limit {
		slices.SortStableFunc(rows, compareUserRows)
		rows = rows[:limit]
	}
	if o.order != "" && rows[0].kind == missingField {
		return nil, fmt.Errorf("--sort field %q not found", o.order)
	}
	return rows, nil
}

func (o *userOptions) printList(w io.Writer, events []userEvent) error {
	rows, err := o.listRows(events)
	if err != nil {
		return err
	}
	const format = "%-15s %-22s %-24s %10s  %s\n"
	fmt.Fprintf(w, format, "OFFSET", "THREAD", "TYPE", "DURATION", "DATA")
	for _, r := range rows {
		e := r.event
		fmt.Fprintf(w, format, time.Duration(e.offsetNanos), displayUserText(e.thread), displayUserText(e.name), userDuration(e.duration()), displayUserText(e.data))
	}
	return nil
}
