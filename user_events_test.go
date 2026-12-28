package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.starlark.net/starlark"
)

const userFixture = "testdata/user-events.jfr"

func TestUserEventsCLI(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		cmd          string
		flags        []string
		want, absent string
	}{
		{"events", nil, "USER EVENT COUNT demo.write 3 demo.raw 1 demo.split 1", ""},
		{"info", []string{"--expand", "0"}, "User events: demo.write (3), demo.raw (1), demo.split (1)", "demo.write (3 samples)"},
		{"user-events", nil, "demo.write 3 250ms 83ms 200ms demo.raw 1 - - - demo.split 1 - - -", ""},
		{"user-events", []string{"--type", "demo.write", "--group-by", "table"}, "café 2 50ms 25ms 50ms my trades 1 200ms 200ms 200ms", "demo.split"},
		{"user-events", []string{"--list", "--sort", "rows", "--top", "1"}, "demo-worker demo.split - table=\"my trades\" rows=15", "dur_ns="},
		{"user-events", []string{"--list", "--type", "demo.write", "--sort", "dur_ns", "--top", "1"}, "demo-worker demo.write 200ms table=\"my trades\" rows=10 dur_ns=200000000", "café"},
		{"user-events", []string{"--span", "commit", "--type", "demo.write", "--where", "table=my trades", "--where", "rows=10"}, "demo.write 1 200ms 200ms 200ms", "demo.split"},
		{"user-events", []string{"--thread", "demo-", "--where", "table=café", "--list"}, "demo-worker demo.write 50ms table=café rows=2", "demo.split"},
		{"user-events", []string{"--list", "--type", "demo.raw"}, "demo.raw - plain text", "demo-worker"},
		{"user-events", []string{"--to", "0s"}, "No user events match.", "demo.write"},
		{"user-events", []string{"--where", "other="}, "No user events match.", "demo.write"},
		{"spans", []string{"--during", "demo.write", "--where", "table=absent"}, "cpu samples: 0 in window", ""},
		{"timeline", []string{"--buckets", "1", "--compare", "cpu,wall", "--overlay", "demo.write"}, "CPU/WALL demo.write", ""},
		{"hot", []string{"--during", "demo.write", "--during-min", "100ms", "--where", "table=my trades", "--span", "commit"}, "UserEventWorkload.busy", "no samples"},
		{"hot", []string{"--during", "demo.write", "--where", "rows=1"}, "no samples", "UserEventWorkload.busy"},
		{"hot", []string{"--during", "demo.write", "--where", "rows=2", "--span", "commit"}, "no samples", "UserEventWorkload.busy"},
		{"threads", []string{"--during", "demo.write"}, "demo-worker", "DestroyJavaVM"},
	} {
		t.Run(tc.cmd+" "+strings.Join(tc.flags, " "), func(t *testing.T) {
			code, out, errOut := runCLIForTest(t, append([]string{tc.cmd, userFixture}, tc.flags...), nil)
			s := strings.Join(strings.Fields(out), " ")
			if code != 0 || !strings.Contains(s, tc.want) || tc.absent != "" && strings.Contains(s, tc.absent) {
				t.Fatalf("code %d, want %q without %q, got %s (%s)", code, tc.want, tc.absent, s, errOut)
			}
		})
	}
}

func TestUserEventsErrors(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ args, want string }{
		{"user-events testdata/cpu.pb.gz", "requires a JFR"},
		{"user-events missing.jfr", "no such file"},
		{"user-events " + userFixture + " --type absent", "not found"},
		{"user-events " + userFixture + " --sort rows", "--list"},
		{"user-events " + userFixture + " --list --group-by table", "--group-by"},
		{"user-events " + userFixture + " --where table", "key=value"},
		{"user-events " + userFixture + " --from 5s --to 4s", "--to"},
		{"user-events " + userFixture + " --span (", "--span"},
		{"user-events " + userFixture + " --list --sort absent", "not found"},
		{"user-events " + userFixture + " --where a=x --where a=b", "duplicate"},
		{"hot " + userFixture + " --during demo.write --during-min abc", "invalid --during-min"},
		{"user-events " + userFixture + " --top -1", "--top"},
		{"hot " + userFixture + " --where key=1", "--during"},
		{"hot " + userFixture + " --during-min 1s", "--during"},
		{"hot " + userFixture + " --during demo.write --during-min -1s", "negative"},
		{"hot " + userFixture + " --during demo.split", "dur_ns"},
		{"hot " + userFixture + " --during typo", "not found"},
		{"hot testdata/cpu.pb.gz --during demo.write", "JFR"},
		{"spans " + userFixture + " --list --during demo.write --where table=absent", "--list"},
		{"spans " + userFixture + " --list --during-min 1ms", "--list"},
		{"spans " + userFixture + " --list --where rows=1", "--list"},
		{"timeline " + userFixture + " --overlay nope", "not found"},
		{"timeline " + userFixture + " --overlay demo.write --overlay demo.write", "duplicate"},
	} {
		t.Run(tc.args, func(t *testing.T) {
			code, out, errOut := runCLIForTest(t, strings.Fields(tc.args), nil)
			if code == 0 || !strings.Contains(errOut, tc.want) {
				t.Fatalf("want %q, got code %d, %s %s", tc.want, code, out, errOut)
			}
		})
	}
}

func TestUserEventsScript(t *testing.T) {
	t.Parallel()
	code, out, errOut := runCLIForTest(t, []string{"script", "-c", `
p = open("testdata/user-events.jfr")
u = p.user_events("demo.write")
print(len(u), u[0].type, u[0].thread, u[0].fields["table"], u[0].duration_ns, u[0].offset > 0)
print(u[1].fields["table"], u[2].duration_ns, p.user_events("demo.split")[0].duration_ns)
print(len(open(p.path, thread="demo-worker").user_events()), len(open(p.path, end="0s").user_events()))
slow = p.during("demo.write", min_duration="100ms")
fast = p.during("demo.write", max_duration="100ms")
print(slow.samples > 0, fast.samples > 0, slow.samples + fast.samples == p.during("demo.write").samples)
print(slow.threads()[0].name, slow.samples == slow.timeline(buckets=1)[0].samples)
print(p.during("demo.write", where={"table": "my trades"}).samples == slow.samples)
print(slow.during("demo.write", max_duration="100ms").samples)
print(type(diff(fast, slow)))
parts = p.split([u[0].offset - 0.01])
print(len(parts[0].user_events("demo.write")), parts[0].during("demo.write").samples > 0)
print(len(p.filter(lambda s: False).during("demo.write").stacks))
`}, nil)
	const want = "3 demo.write demo-worker my trades 200000000 True\ncafé 0 None\n4 0\nTrue True True\ndemo-worker True\nTrue\n0\nDiff\n0 True\n0\n"
	if code != 0 || out != want {
		t.Fatalf("expected %q, got %q (%s)", want, out, errOut)
	}
}

func TestUserEventsMultiChunk(t *testing.T) {
	t.Parallel()
	// The second JVM registers the same names in reverse order and uses
	// a different worker. Each chunk has its own clock and constant pools.
	first, err := os.ReadFile(userFixture)
	if err != nil {
		t.Fatal(err)
	}
	second, err := os.ReadFile("testdata/user-events-only.jfr")
	if err != nil {
		t.Fatal(err)
	}
	delta := int64(binary.BigEndian.Uint64(second[32:])) - int64(binary.BigEndian.Uint64(first[32:]))
	if delta <= 0 {
		t.Fatal("expected a later second recording")
	}
	path := filepath.Join(t.TempDir(), "combined.jfr")
	if err := os.WriteFile(path, append(first, second...), 0600); err != nil {
		t.Fatal(err)
	}
	opts := parseOpts{collectUsers: true, userTypes: []string{"demo.write"}}
	p, err := parseJFRData(path, nil, opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.userEvents) != 6 || p.userCounts["demo.write"] != 6 || p.userCounts["demo.split"] != 2 || p.userCounts["demo.raw"] != 2 {
		t.Fatalf("unexpected writes or counts: %+v %v", p.userEvents, p.userCounts)
	}
	later, err := parseJFRData("testdata/user-events-only.jfr", nil, opts)
	if err != nil {
		t.Fatal(err)
	}
	for i, e := range p.userEvents {
		worker := "demo-worker"
		if i >= 3 {
			worker = "second-worker"
			if e.offsetNanos != delta+later.userEvents[i-3].offsetNanos {
				t.Fatalf("wrong clock for write %d: %+v", i, e)
			}
		}
		if e.thread != worker || e.duration() != []int64{200_000_000, 50_000_000, 0}[i%3] {
			t.Fatalf("wrong thread or type at %d: %+v", i, e)
		}
	}
}

func TestUserEventsScriptErrors(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ expr, want string }{
		{"p.during('demo.write', min_duration='bad')", "min_duration"},
		{"p.during('demo.write', min_duration='3ms', max_duration='2ms')", "max_duration"},
		{"p.during('demo.split')", "dur_ns"},
		{"p.during('demo.write',where={'x':1})", "string keys and values"},
		{"p.during('')", "requires a user event type"},
		{"p.during()", "missing"},
		{"p.user_events(5)", "string"},
		{"p.user_events('oops')", "not found"},
		{"open('testdata/cpu.pb.gz').user_events()", "JFR"},
	} {
		code, _, errOut := runCLIForTest(t, []string{"script", "-c", fmt.Sprintf("p=open(%q)\n%s", userFixture, tc.expr)}, nil)
		if code == 0 || !strings.Contains(errOut, tc.want) {
			t.Errorf("want %s to fail with %q, got %s", tc.expr, tc.want, errOut)
		}
	}
}

func TestTimelinePartialBucket(t *testing.T) {
	t.Parallel()
	// 800ms falls in the first 1s bucket even if the last bucket is only 0.5s.
	parsed := &parsedProfile{spanNanos: 1_500_000_000, timedEvents: map[string][]timedEvent{
		"cpu": {{offsetNanos: 800_000_000, weight: 7}},
	}}
	var outBuf bytes.Buffer
	if err := cmdTimeline(appIO{out: &outBuf, err: io.Discard}, parsed, timelineOpts{eventType: "cpu", resolution: "1s"}); err != nil {
		t.Fatal(err)
	}
	out := outBuf.String()
	if !strings.Contains(strings.Join(strings.Fields(out), " "), "0.0s-1.0s 7") {
		t.Fatal(out)
	}
}

func TestUserEventsOnly(t *testing.T) {
	t.Parallel()
	const file = "testdata/user-events-only.jfr"
	code, out, errOut := runCLIForTest(t, []string{"events", file}, nil)
	if code != 0 || strings.Join(strings.Fields(out), " ") != "Spans: 1 USER EVENT COUNT demo.write 3 demo.raw 1 demo.split 1" {
		t.Fatalf("events: %s %s", out, errOut)
	}
	code, out, errOut = runCLIForTest(t, []string{"script", "-c", `
p = open("testdata/user-events-only.jfr")
print(len(p.user_events()), p.samples, p.events, p.during("demo.write").samples)
print(len(open(p.path, start="0s").user_events()))
`}, nil)
	if code != 0 || out != "5 0 [] 0\n5\n" {
		t.Fatalf("script: %s %s", out, errOut)
	}
	code, _, errOut = runCLIForTest(t, []string{"script", "-c", `open("testdata/user-events-only.jfr",event="cpu")`}, nil)
	if code == 0 || !strings.Contains(errOut, "no sample events") {
		t.Errorf("explicit missing event: %s", errOut)
	}
}

func TestUserEventOverlayScope(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		flags []string
		want  string
	}{
		{nil, "3 1"},
		{[]string{"--compare", "cpu,wall"}, "3 1"},
		{[]string{"--span", "commit"}, "1 1"},
		{[]string{"-t", "demo-worker"}, "3 1"},
		{[]string{"--to", "0s"}, "0 0"},
		{[]string{"--from", "0s", "--span-min", "1h"}, "0 0"},
		{[]string{"--during", "demo.write", "--span", "commit", "--compare", "cpu,wall"}, "1 1"},
	} {
		args := append([]string{"timeline", userFixture, "--buckets", "1", "--overlay", "demo.write", "--overlay", "demo.split"}, tc.flags...)
		code, out, errOut := runCLIForTest(t, args, nil)
		lines := strings.Split(strings.TrimSpace(out), "\n")
		fields := strings.Fields(lines[len(lines)-1])
		if code != 0 || len(lines) < 2 {
			t.Fatalf("%v: %s %s", args, out, errOut)
		}
		header := strings.Fields(lines[len(lines)-2])
		start := slices.Index(header, "demo.write")
		if start < 0 || start+1 >= len(header) || header[start+1] != "demo.split" || len(fields) < start+2 || strings.Join(fields[start:start+2], " ") != tc.want {
			t.Errorf("%v want %s, got %s %s", args, tc.want, out, errOut)
		}
	}
}

func TestUserEventsListOrder(t *testing.T) {
	t.Parallel()
	o := userOptions{order: "sequence", list: true}
	events := []userEvent{
		{offsetNanos: 2, data: "sequence=9007199254740993"},
		{offsetNanos: 1, data: "sequence=9007199254740992"},
		{offsetNanos: 3, data: "sequence=text"},
		{offsetNanos: 0, data: "other=0"},
	}
	var outBuf bytes.Buffer
	if err := o.printList(&outBuf, events); err != nil {
		t.Fatal(err)
	}
	out := outBuf.String()
	lines := strings.Split(strings.TrimSpace(out), "\n")
	for i, v := range events {
		if !strings.HasSuffix(lines[i+1], v.data) {
			t.Fatalf("expected %s at %d: %s", v.data, i, out)
		}
	}
}

func TestUserEventSummaryMissingField(t *testing.T) {
	t.Parallel()
	o := userOptions{group: "key"}
	events := []userEvent{{data: "key=<missing> dur_ns=5"}, {data: "key=\"\""}, {data: "other=0"}}
	var outBuf bytes.Buffer
	if err := o.printSummary(&outBuf, events); err != nil {
		t.Fatal(err)
	}
	out := outBuf.String()
	if len(strings.Split(strings.TrimSpace(out), "\n")) != 4 || !strings.Contains(out, "\"\"") {
		t.Fatal(out)
	}
}

func TestUserEventTimelineScopeEnd(t *testing.T) {
	t.Parallel()
	// Include writes exactly on both sides of the last bucket, plus one
	// beyond the scope but still inside the nominal 200ms bucket.
	events := []timedEvent{{offsetNanos: 200_000_000, stackKey: "A", frames: []string{"A"}, lines: []uint32{0}, weight: 1}}
	parsed := &parsedProfile{
		timedEvents: map[string][]timedEvent{"cpu": events},
		userCounts:  map[string]int{"demo.write": 4},
		userEvents: []userEvent{
			{name: "demo.write", offsetNanos: 199_999_999},
			{name: "demo.write", offsetNanos: 200_000_000},
			{name: "demo.write", offsetNanos: 375_000_000},
			{name: "demo.write", offsetNanos: 380_000_000},
		},
		spanNanos: 400_000_000,
	}
	p := newStarlarkProfile(buildStackFileFromTimed(events), parsed, "cpu", "test.jfr")
	p.setScope(0, 375_000_000)
	out := mustRunScript(t, `
b = p.timeline(resolution="200ms")[-1]
print(b.start, b.end, b.profile.duration, len(b.profile.user_events("demo.write")), len(p.user_events("demo.write")))
`, withPredeclared("p", p))
	if out != "0.2 0.375 0.175 1 2\n" {
		t.Fatalf("last bucket escaped parent scope: %q", out)
	}
}

func TestTimelineNanosecondWindow(t *testing.T) {
	t.Parallel()
	events := []timedEvent{{offsetNanos: 10, stackKey: "A", frames: []string{"A"}, lines: []uint32{0}, weight: 1}}
	parsed := &parsedProfile{timedEvents: map[string][]timedEvent{"cpu": events}, spanNanos: 11}
	p := newStarlarkProfile(buildStackFileFromTimed(events), parsed, "cpu", "test.jfr")
	p.setScope(10, 1)
	out := mustRunScript(t, `
for bs in [p.timeline(buckets=5), p.timeline()]:
    b = bs[-1]
    print(len(bs), b.label, b.profile.duration, b.samples)
`, withPredeclared("p", p))
	if out != strings.Repeat("1 0.000000010s-0.000000011s 1e-09 1\n", 2) {
		t.Fatalf("one nanosecond window: %q", out)
	}
}

func TestUserEventsStackCommands(t *testing.T) {
	t.Parallel()
	for _, cmd := range []string{"tree", "trace", "callers", "lines", "filter", "collapse"} {
		t.Run(cmd, func(t *testing.T) {
			args := []string{cmd, userFixture, "--during", "demo.write", "--where", "table=my trades"}
			if cmd != "collapse" {
				args = append(args, "-m", "UserEventWorkload.busy")
			}
			code, out, errOut := runCLIForTest(t, args, nil)
			if code != 0 || !strings.Contains(out, "UserEventWorkload.busy") || strings.Contains(out, "DestroyJavaVM") {
				t.Fatalf("expected worker stacks: %s %s", out, errOut)
			}
			code, out, errOut = runCLIForTest(t, append(args, "-t", "DestroyJavaVM"), nil)
			if code != 0 || strings.Contains(out, "UserEventWorkload.busy") {
				t.Fatalf("expected empty selection: %s %s", out, errOut)
			}
		})
	}
}

func TestUserEventNoRecords(t *testing.T) {
	t.Parallel()
	code, out, errOut := runCLIForTest(t, []string{"user-events", "testdata/cpu.jfr"}, nil)
	if code != 0 || out != "No user events match.\n" {
		t.Fatalf("expected empty selection: %s %s", out, errOut)
	}
	code, _, errOut = runCLIForTest(t, []string{"timeline", "testdata/cpu.jfr", "--overlay", "demo.write"}, nil)
	if code == 0 || !strings.Contains(errOut, "no profiler.UserEvent") {
		t.Fatal(errOut)
	}
}

func TestUserEventScriptLazy(t *testing.T) {
	t.Parallel()
	parsed, err := parseJFRData(userFixture, allEventTypes(), parseOpts{})
	if err != nil {
		t.Fatal(err)
	}
	p := newStarlarkProfile(parsed.stacksByEvent["cpu"], parsed, "cpu", userFixture)
	if _, err := p.methodTimeline(nil, starlark.NewBuiltin("timeline", p.methodTimeline), nil, nil); err != nil {
		t.Fatal(err)
	}
	if p.timedParsed == nil || p.timedParsed.userEvents != nil {
		t.Fatal("sample-only timeline should not retain user records")
	}
	out := mustRunScript(t, `
print(len(p.user_events()), p.during("demo.write").samples > 0)
print(len(p.split(["10ms"])[1].user_events("demo.write")))
`, withPredeclared("p", p))
	if out != "5 True\n3\n" {
		t.Fatal(out)
	}
}

func TestUserEventSummaryOverflow(t *testing.T) {
	t.Parallel()
	opts := userOptions{}
	err := opts.printSummary(io.Discard, []userEvent{{name: "work", data: "dur_ns=9223372036854775807"}, {name: "work", data: "dur_ns=1"}})
	if err == nil || !strings.Contains(err.Error(), "overflows") {
		t.Fatalf("expected overflow, got %v", err)
	}
}

func TestUserEventsTop(t *testing.T) {
	t.Parallel()
	events := []userEvent{
		{offsetNanos: 8, data: "n=-4"},
		{offsetNanos: 7, data: "other=0"},
		{offsetNanos: 6, data: "n=100 key=late"},
		{offsetNanos: 5, data: "n=9.75"},
		{offsetNanos: 4, data: "n=abc"},
		{offsetNanos: 3, data: "n=1e2 key=early"},
		{offsetNanos: 3, data: "n=100 key=tied"},
		{offsetNanos: 1, data: "n=18446744073709551614"},
		{offsetNanos: 2, data: "n=18446744073709551615"},
		{offsetNanos: 1, data: "n=xyz"},
	}
	for _, tc := range []struct {
		order string
		want  []int
	}{
		{"n", []int{8, 7, 5, 6, 2, 3, 0, 9, 4, 1}},
		{"", []int{7, 9, 8, 5, 6, 4, 3, 2, 1, 0}},
	} {
		for _, top := range []int{0, 1, 2, 3, 4, 7, len(events), len(events) + 1} {
			o := userOptions{order: tc.order, list: true, top: top}
			var outBuf bytes.Buffer
			if err := o.printList(&outBuf, events); err != nil {
				t.Fatal(err)
			}
			out := outBuf.String()
			lines := strings.Split(strings.TrimSpace(out), "\n")[1:]
			want := tc.want
			if top > 0 && top < len(want) {
				want = want[:top]
			}
			if len(lines) != len(want) {
				t.Fatalf("order %s top %d: %s", tc.order, top, out)
			}
			for i, index := range want {
				if !strings.HasSuffix(lines[i], events[index].data) {
					t.Fatalf("order %s top %d row %d: want %s, got %s", tc.order, top, i, events[index].data, out)
				}
			}
		}
	}
}

func BenchmarkUserEventsTop(b *testing.B) {
	events := make([]userEvent, 10_000)
	for i := range events {
		events[i].data = fmt.Sprintf("table=abc rows=32 dur_ns=%d", i*7919%10_000)
	}
	o := userOptions{order: "dur_ns", list: true, top: 5}
	b.ReportAllocs()
	for b.Loop() {
		if err := o.printList(io.Discard, events); err != nil {
			b.Fatal(err)
		}
	}
}

func TestUserEventsTopLargeIntegers(t *testing.T) {
	// All these timestamps fall within a few float64 rounding intervals.
	events := make([]userEvent, 1024)
	for i := range events {
		events[i].data = fmt.Sprintf("ts=%d", 1_800_000_000_000_000_000+i)
	}
	o := userOptions{order: "ts", top: 5}
	allocs := testing.AllocsPerRun(3, func() {
		rows, err := o.listRows(events)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != o.top || cap(rows) > 2*o.top {
			t.Fatalf("got %d rows with capacity %d", len(rows), cap(rows))
		}
		for i, r := range rows {
			if r.event != &events[len(events)-1-i] {
				t.Fatalf("wrong timestamp at row %d: %s", i, r.field)
			}
		}
	})
	if allocs > 10 {
		t.Errorf("expected bounded storage for top 5, got %.0f allocations", allocs)
	}
}

func TestUserEventsSortLargeExponents(t *testing.T) {
	t.Parallel()
	events := []userEvent{{data: "n=9"}, {data: "n=1e400"}, {data: "n=1e300"}, {data: "n=1e350"}}
	rows, err := (&userOptions{order: "n"}).listRows(events)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"1e400", "1e350", "1e300", "9"} {
		if rows[i].field != want {
			t.Errorf("row %d: want %s, got %s", i, want, rows[i].field)
		}
	}
}

func TestTimelineOverlayWithoutSamples(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		flags string
		want  string
	}{
		{"--method MissingMethod", "0 3 1"},
		{"--method MissingMethod --pct", "0.0% 3 1"},
		{"--method MissingMethod --top 1 --span commit", "0 1 1"},
		{"--during demo.write --where table=absent --top 1", "0 3 1"},
	} {
		t.Run(tc.flags, func(t *testing.T) {
			args := []string{"timeline", userFixture, "--buckets", "1", "--overlay", "demo.write", "--overlay", "demo.split"}
			code, out, errOut := runCLIForTest(t, append(args, strings.Fields(tc.flags)...), nil)
			lines := strings.Split(strings.TrimSpace(out), "\n")
			row := strings.Fields(lines[len(lines)-1])
			if code != 0 || !strings.Contains(out, "demo.write  demo.split") || len(row) != 4 || strings.Join(row[1:], " ") != tc.want {
				t.Fatalf("want zero-sample bucket %q, got %q (%s)", tc.want, out, errOut)
			}
		})
	}
	code, out, errOut := runCLIForTest(t, []string{"timeline", userFixture, "--method", "MissingMethod"}, nil)
	if code != 0 || !strings.HasPrefix(out, "no stacks matching 'MissingMethod'") || strings.Contains(out, "Buckets:") {
		t.Fatalf("without overlays: %q (%s)", out, errOut)
	}
}

func TestTimelineTopKeepsOverlayOnlyBuckets(t *testing.T) {
	t.Parallel()
	p := &parsedProfile{
		spanNanos:   4_000_000_000,
		timedEvents: map[string][]timedEvent{"cpu": {{offsetNanos: 2_500_000_000, weight: 5}}},
		userEvents: []userEvent{
			{name: "work", offsetNanos: 1_500_000_000},
			{name: "work", offsetNanos: 3_500_000_000},
		},
	}
	for top, want := range map[int][]string{
		1: {"2.0s-3.0s 5 0"},
		2: {"1.0s-2.0s 0 1", "2.0s-3.0s 5 0"},
		4: {"1.0s-2.0s 0 1", "2.0s-3.0s 5 0", "3.0s-4.0s 0 1"},
	} {
		var outBuf bytes.Buffer
		if err := cmdTimeline(appIO{out: &outBuf, err: io.Discard}, p, timelineOpts{eventType: "cpu", buckets: 4, topN: top, overlays: []string{"work"}}); err != nil {
			t.Fatal(err)
		}
		out := outBuf.String()
		var got []string
		for _, line := range strings.Split(out, "\n") {
			if fields := strings.Fields(line); len(fields) >= 3 && strings.Contains(fields[0], "s-") {
				got = append(got, strings.Join(fields[:3], " "))
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("top %d: want %v, got %v", top, want, got)
		}
	}
}

func TestScriptTimelineWithoutSamples(t *testing.T) {
	t.Parallel()
	code, out, errOut := runCLIForTest(t, []string{"script", "-c", `
p = open("testdata/user-events-only.jfr")
print([(b.samples, len(b.profile.user_events("demo.write"))) for b in p.timeline(buckets=1)])
print([len(b.profile.user_events()) for b in open(p.path, thread="second-worker").timeline(buckets=1)])
print(len(open(p.path, thread="absent").timeline(buckets=1)))
print(len(open(p.path, end="0s").timeline(buckets=1)))
q = open("testdata/user-events.jfr")
empty = q.filter(lambda s: False)
print([(b.samples, len(b.profile.user_events())) for b in empty.timeline(buckets=1)])
q.timeline(buckets=1)
filtered = q.filter(lambda s: False)
print([len(b.profile.user_events()) for b in filtered.timeline(buckets=1)])
print(len(open("testdata/cpu.jfr").filter(lambda s: False).timeline(buckets=1)))
`}, nil)
	const want = "[(0, 3)]\n[4]\n0\n0\n[(0, 5)]\n[5]\n0\n"
	if code != 0 || out != want {
		t.Fatalf("want %q, got %q (%s)", want, out, errOut)
	}
}

func TestUserEventsExactOrder(t *testing.T) {
	t.Parallel()
	for _, pair := range [][2]string{
		{"18446744073709551616", "18446744073709551617"},
		{"-18446744073709551617", "-18446744073709551616"},
		{"0.123456789012345678901", "0.123456789012345678902"},
		{"-1.00000000000000000001", "-1"},
		{"9.999999999999999999999e399", "1e400"},
		{"1e-500", "1.00000000000000000001e-500"},
		{"9", "1e1000001"},
		{"-1e1000001", "-9"},
		{"1e99999999999999999999", "1e100000000000000000000"},
		{"0", "1e-99999999999999999999"},
		{"-2E-3", "-.001"},
		{"012.009", "+12.01"},
		{"1.2.3", "-9"},
		{"1e", "-9"},
		{".", "-9"},
		{"1/2", "-1"},
		{"0x10", "0"},
		{"-Inf", "-1e500"},
		{"1e500", "+Inf"},
	} {
		events := []userEvent{{offsetNanos: 1, data: "n=" + pair[0]}, {offsetNanos: 2, data: "n=" + pair[1]}}
		for _, top := range []int{0, 1} {
			rows, err := (&userOptions{order: "n", top: top}).listRows(events)
			if err != nil || len(rows) != 2-top || rows[0].field != pair[1] {
				t.Errorf("top %d: expected %s before %s, got %v (%v)", top, pair[1], pair[0], rows, err)
			}
		}
	}
}

func TestUserEventGroupLabels(t *testing.T) {
	t.Parallel()
	o := userOptions{group: "key"}
	events := []userEvent{
		{data: "key=\"\" dur_ns=1"},
		{data: "key=\"\\\"\\\"\" dur_ns=2"},
		{data: "key=<missing> dur_ns=3"},
		{data: "key=\"\\\"<missing>\\\"\" dur_ns=4"},
		{data: "dur_ns=5"},
		{data: "key=\"\\n\" dur_ns=6"},
		{data: "key=\"\\\"\\\\n\\\"\" dur_ns=7"},
		{data: "key=\" value \" dur_ns=8"},
		{data: "key=value dur_ns=9"},
	}
	var outBuf bytes.Buffer
	if err := o.printSummary(&outBuf, events); err != nil {
		t.Fatal(err)
	}
	out := outBuf.String()
	lines := strings.Split(strings.TrimSpace(out), "\n")[1:]
	want := []string{`""`, `"\"\""`, `"<missing>"`, `"\"<missing>\""`, "<missing>", `"\n"`, `"\"\\n\""`, `" value "`, "value"}
	if len(lines) != len(want) {
		t.Fatal(out)
	}
	for i, label := range want {
		d := fmt.Sprintf("%dns", i+1)
		expected := fmt.Sprintf("%-24s %9d %10s %10s %10s", label, 1, d, d, d)
		if !slices.Contains(lines, expected) {
			t.Errorf("missing %q in\n%s", expected, out)
		}
	}
}

func TestUserEventsEqualNumericKeys(t *testing.T) {
	t.Parallel()
	for _, values := range [][]string{
		{"-0.00", "0e+21", "0", "+.0"},
		{"01.00", "1e0", "1", "1000e-3"},
		{"0.001", "0.10E-2", ".0010", "1e-3"},
	} {
		var events []userEvent
		for i, value := range values {
			events = append(events, userEvent{offsetNanos: int64(len(values) - i), data: "n=" + value})
		}
		rows, err := (&userOptions{order: "n", top: 1}).listRows(events)
		if err != nil || len(rows) != 1 || rows[0].event != &events[len(events)-1] {
			t.Errorf("expected earliest event for equal keys %v, got %v (%v)", values, rows, err)
		}
	}
}
