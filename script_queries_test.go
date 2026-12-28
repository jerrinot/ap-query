package main

import (
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"go.starlark.net/starlark"
)

func TestScriptReusesOpenedJFR(t *testing.T) {
	t.Parallel()
	path := writeTemp(t, "recording.jfr.gz", gzipped(t, readFixture(t, operationFixture)))
	open := starlark.NewBuiltin("open", builtinOpen)
	v, err := builtinOpen(nil, open, starlark.Tuple{starlark.String(path)}, nil)
	mustNoErr(t, err)
	mustNoErr(t, os.Rename(path, path+".moved"))
	out := mustRunScript(t, `
print(len(p.queries()), len(p.spans()), p.span("q:0:first").samples > 0)
print(len(p.user_events("questdb.query")), p.timeline(buckets=1)[0].samples == p.samples)
	`, withPredeclared("p", v))
	if out != "2 8 True\n2 True\n" {
		t.Fatal(out)
	}
}

func TestScriptSpanKeepsSelectedSamples(t *testing.T) {
	t.Parallel()
	open := starlark.NewBuiltin("open", builtinOpen)
	value, err := builtinOpen(nil, open, starlark.Tuple{starlark.String(operationFixture), starlark.String("cpu")}, nil)
	mustNoErr(t, err)
	p := value.(*starlarkProfile)
	fn := starlark.NewBuiltin("span", p.methodSpan)
	v, err := p.methodSpan(nil, fn, starlark.Tuple{starlark.String("q:0:first")}, nil)
	mustNoErr(t, err)
	child := v.(*starlarkProfile)
	if p.timedParsed != nil || len(child.parsed.timedEvents) != 1 || len(child.parsed.timedEvents["cpu"]) != child.samples.totalSamples() || child.samples.totalSamples() == 0 {
		t.Fatal("selecting a span retained unrelated samples")
	}
}

func TestScriptEventsBeforeSpan(t *testing.T) {
	t.Parallel()
	open := starlark.NewBuiltin("open", builtinOpen)
	v, err := builtinOpen(nil, open, starlark.Tuple{starlark.String(operationFixture), starlark.String("wall")}, nil)
	mustNoErr(t, err)
	p := v.(*starlarkProfile)
	out := mustRunScript(t, `
print(len(p.user_events("questdb.query")))
first = p.span("q:0:first")
reduce = p.span("q:0:reduce")
print(first.samples > 0, reduce.samples > 0)
print([e.fields["len"] for e in reduce.user_events("questdb.mmap")])
print(len(p.user_events("questdb.mmap")))
`, withPredeclared("p", p))
	if out != "2\nTrue True\n[\"4096\"]\n2\n" {
		t.Fatal(out)
	}
	if p.timedParsed != nil {
		t.Fatal("reading user events should not materialize every wall sample")
	}
}

func TestScriptDuringKeepsSelectedSamples(t *testing.T) {
	t.Parallel()
	open := starlark.NewBuiltin("open", builtinOpen)
	v, err := builtinOpen(nil, open, starlark.Tuple{starlark.String(userFixture), starlark.String("cpu")}, nil)
	mustNoErr(t, err)
	p := v.(*starlarkProfile)
	out := mustRunScript(t, `
writes = p.during("demo.write", where={"table": "my trades"})
print(writes.samples > 0 and writes.samples < p.samples, len(writes.user_events("demo.write")))
print(writes.start == p.start, writes.end == p.end)
`, withPredeclared("p", p))
	if out != "True 3\nTrue True\n" {
		t.Fatal(out)
	}
	if p.timedParsed != nil {
		t.Fatal("during should only keep matching samples")
	}
}

func TestScriptDuringWithPreloadedSamples(t *testing.T) {
	t.Parallel()
	parsed, err := parseJFR(readFixture(t, userFixture), singleEventType("cpu"), parseOpts{collectTimestamps: true, collectUsers: true})
	mustNoErr(t, err)
	p := newStarlarkProfile(parsed.stacksByEvent["cpu"], parsed, "cpu", userFixture)
	out := mustRunScript(t, `
writes = p.during("demo.write")
print(writes.samples > 0, writes.threads()[0].name)
`, withPredeclared("p", p))
	if out != "True demo-worker\n" {
		t.Fatal(out)
	}
}

func TestScriptIntervalSamples(t *testing.T) {
	t.Parallel()
	data := readFixture(t, operationFixture)
	span, err := parseSpanFilter("q:0:first", "")
	mustNoErr(t, err)
	all, err := parseJFR(data, singleEventType("cpu"), parseOpts{collectSpans: true, collectTimestamps: true})
	mustNoErr(t, err)
	index := newSpanIndex(all.spans, span)
	want := index.filterTimed(all.timedEvents["cpu"])
	selected, err := parseJFR(data, singleEventType("cpu"), parseOpts{sampleSpans: index})
	mustNoErr(t, err)
	if len(want) == 0 || !reflect.DeepEqual(selected.timedEvents["cpu"], want) {
		t.Fatal("filtering before resolving stacks changed the selected samples")
	}
}

func TestScriptIntervalsMatchCollapse(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		file, args, setup, selection string
		flags                        []string
	}{
		{operationFixture, `event="wall"`, "", `span("q:0:.*")`, []string{"-e", "wall", "--span", "q:0:.*"}},
		{operationFixture, `event="cpu"`, "p.timeline(buckets=2)", `span("q:0:first")`, []string{"-e", "cpu", "--span", "q:0:first"}},
		{operationFixture, `event="wall", thread="helper", end="4s"`, "", `span("q:0:reduce")`, []string{"-e", "wall", "-t", "helper", "--to", "4s", "--span", "q:0:reduce"}},
		{userFixture, `event="cpu"`, "", `during("demo.write", where={"table":"my trades"})`, []string{"-e", "cpu", "--during", "demo.write", "--where", "table=my trades"}},
	} {
		code, want, errOut := runCLIForTest(t, append([]string{"collapse", tc.file}, tc.flags...), nil)
		if code != 0 || want == "" {
			t.Fatalf("collapse %v: exit %d: %s", tc.flags, code, errOut)
		}
		got := mustRunScript(t, fmt.Sprintf("p=open(%q, %s)\n%s\nemit_all(p.%s)", tc.file, tc.args, tc.setup, tc.selection))
		if !slices.Equal(slices.Sorted(strings.Lines(got)), slices.Sorted(strings.Lines(want))) {
			t.Errorf("%s and collapse %v disagree:\nscript:\n%s\nCLI:\n%s", tc.selection, tc.flags, got, want)
		}
	}
}

func TestScriptSpansWithoutSamples(t *testing.T) {
	t.Parallel()
	out := mustRunScript(t, `
p = open("testdata/spans-only.jfr")
print(p.samples, p.events, len(p.spans()), len(p.spans("inside")), p.span("inside").samples)
u = open("testdata/user-events-only.jfr")
print(len(u.spans("commit")), u.span("commit").samples, len(u.span("commit").user_events("demo.write")))
`)
	if out != "0 [] 40 40 0\n1 0 1\n" {
		t.Fatal(out)
	}
}

func TestScriptTimelineOnlySpans(t *testing.T) {
	t.Parallel()
	out := mustRunScript(t, `
p = open("testdata/spans-only.jfr")
print([(b.samples, len(b.profile.spans("inside"))) for b in p.timeline(buckets=1)])
s = p.spans()[0]
mid = int(s.offset * 1e9) + s.duration_ns // 2
start = "%dns" % mid
end = "%dns" % (mid + 2)
q = open(p.path, thread=s.thread, start=start, end=end)
print([(b.samples, len(b.profile.spans())) for b in q.timeline(buckets=2)])
print(len(open(p.path, thread="absent").timeline(buckets=1)))
print(len(open(p.path, start=start, end=start).timeline(buckets=1)))
`)
	if out != "[(0, 40)]\n[(0, 1), (0, 1)]\n0\n0\n" {
		t.Fatal(out)
	}
}

func TestScriptSpansEmptyWindow(t *testing.T) {
	t.Parallel()
	out := mustRunScript(t, `
p = open("testdata/operations.jfr")
s = p.spans("q:0:open")[0]
mid = "%dns" % (int(s.offset * 1e9) + s.duration_ns // 2)
empty = open(p.path, start=mid, end=mid)
print(len(empty.spans()), len(empty.queries()), empty.samples)
`)
	if out != "0 0 0\n" {
		t.Fatal(out)
	}
}

func TestScriptQueries(t *testing.T) {
	t.Parallel()
	out := mustRunScript(t, `
p = open("testdata/operations.jfr")
slow, fast = p.queries()
print(type(slow), slow.id, slow.elapsed_ns, slow.client_wait_ns, slow.outcome, slow.minor, slow.major)
print(slow.open_ns > 0, slow.first_ns > 0, slow.reduce_ns > 0, slow.offset > fast.offset)
print(slow.readers[0]["table"], slow.readers[0]["seq_txn"], fast.readers)
print(fast.id, fast.open_ns, fast.first_ns, fast.minor, fast.major, fast.outcome)
print([q.id for q in p.queries(n=1)], len(p.queries(0)))
print([q.id for q in p.filter(lambda s: False).queries()])
print(len(open(p.path, thread="helper").queries()))
print([q.id for q in open(p.path, thread=slow.thread).queries() if q.id == 0])
parts = p.split(["4s"])
print([q.id for q in parts[0].queries()], [q.id for q in parts[1].queries()])
print(parts[1].queries()[0].minor, open(p.path, start="4s").queries()[0].minor)
print([len(b.profile.queries()) for b in p.timeline(buckets=2)])
print(len(open(p.path, end="0s").queries()))
`)
	const want = "Query 0 6250000000 6000000000 ok 106 1\nTrue True True True\ntrades 30 []\n" +
		"10 None None None None error\n[0] 2\n[0, 10]\n0\n[0]\n[10] [0]\n106 106\n[1, 1]\n0\n"
	if out != want {
		t.Fatalf("want %q, got %q", want, out)
	}
}

func TestScriptSpanRecords(t *testing.T) {
	t.Parallel()
	out := mustRunScript(t, `
p = open("testdata/operations.jfr")
spans = p.spans()
q = p.spans("q:0:.*")
print(type(spans[0]), len(spans), len(q), len(p.spans("q:0")), len(p.spans("q:10:reduce")))
print(q[0].tag, q[0].duration_ns == p.queries(1)[0].open_ns, q[0].tid > 0, q[0].thread)
print([s.offset for s in spans] == sorted([s.offset for s in spans]))
print(sorted([s.thread for s in p.spans("q:0:reduce")]))
print([s.tag for s in open(p.path, thread="helper").spans("q:0:.*")])
print(len(open(p.path, start="4s").spans()), len(open(p.path, end="0s").spans()))
half = q[0].offset + q[0].duration_ns / 2e9
a, b = p.split([half])
print(len(a.spans("q:0:open")), len(b.spans("q:0:open")), a.spans()[0].duration_ns == b.spans()[0].duration_ns)
print(len(open("testdata/cpu.jfr").spans()))
`)
	const want = "Span 8 4 0 1\nq:0:open True True main\nTrue\n[\"helper\", \"main\"]\n[\"q:0:reduce\"]\n0 0\n1 1 True\n0\n"
	if out != want {
		t.Fatalf("want %q, got %q", want, out)
	}
}

func TestScriptSpanSearchRange(t *testing.T) {
	t.Parallel()
	open := starlark.NewBuiltin("open", builtinOpen)
	v, err := builtinOpen(nil, open, starlark.Tuple{starlark.String(operationFixture)}, nil)
	mustNoErr(t, err)
	p := v.(*starlarkProfile)
	// No tags to check before the first task or during the six-second pause.
	for _, start := range []int64{0, 4_000_000_000} {
		p.setScope(start, 1)
		spans, err := p.spanSource("spans", nil)
		mustNoErr(t, err)
		if len(spans) != 0 {
			t.Fatalf("bucket at %dns still scans %d spans", start, len(spans))
		}
	}
}

func TestScriptSpanSelection(t *testing.T) {
	t.Parallel()
	for _, event := range []string{"cpu", "wall"} {
		code := fmt.Sprintf(`
p = open("testdata/operations.jfr", event=%q)
selected = p.span("q:0:.*")
reduce = selected.span(".*:reduce")
print(reduce.samples > 0, reduce.samples == p.span("q:0:reduce").samples)
print(selected.samples == p.span("q:0:open").samples + p.span("q:0:first").samples + reduce.samples)
print(selected.samples == selected.timeline(buckets=1)[0].samples)
print(reduce.span("q:10:reduce").samples, p.span("q:0").samples)
print(p.filter(lambda s: False).span("q:0:.*").samples, len(p.user_events("questdb.mmap")))
print([e.fields["len"] for e in reduce.user_events("questdb.mmap")])
print([e.fields["len"] for e in reduce.no_idle().split(["3s"])[0].user_events("questdb.mmap")])
print(len(selected.user_events("questdb.query")), len(p.user_events("questdb.query")))
print([t.name for t in open(p.path, thread="helper", event=p.event).span("q:0:.*").threads()])
print(open(p.path, start="4s", event=p.event).span("q:0:.*").samples)
`, event)
		const want = "True True\nTrue\nTrue\n0 0\n0 2\n[\"4096\"]\n[\"4096\"]\n0 2\n[\"helper\"]\n0\n"
		if got := mustRunScript(t, code); got != want {
			t.Errorf("%s: want %q, got %q", event, want, got)
		}
	}
}

func TestScriptQueryErrors(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ expr, want string }{
		{"p.queries(-1)", "must not be negative"},
		{"p.queries(n='all')", "int"},
		{"{p.queries(1)[0]: 1}", "unhashable type: Query"},
		{"{p.spans()[0]: 1}", "unhashable type: Span"},
		{"p.spans(1)", "string"},
		{"p.span()", "missing"},
		{"p.span('')", "tag"},
		{"p.span('[')", "regex"},
		{"p.spans('[')", "regex"},
		{"open('testdata/cpu.jfr').queries()", "questdb.query"},
		{"open('testdata/cpu.pb.gz').span('abc')", "JFR"},
		{"open('testdata/perf.collapsed').spans()", "JFR"},
		{"open('testdata/cpu.pb.gz').queries()", "JFR"},
	} {
		errOut := runScriptExpectCode(t, "p=open('testdata/operations.jfr')\n"+test.expr, 2)
		if !strings.Contains(errOut, test.want) {
			t.Errorf("%s: want %q in %q", test.expr, test.want, errOut)
		}
	}
}

func TestScriptQueryHelp(t *testing.T) {
	t.Parallel()
	code, out, errOut := runCLIForTest(t, []string{"script", "--help"}, nil)
	if code != 0 || errOut != "" {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	for _, s := range []string{"p.queries()", "p.spans(", "p.span(", "bucket.profile.spans()", "elapsed_ns", "client_wait_ns", "duration_ns"} {
		if !strings.Contains(out, s) || !strings.Contains(skillTemplate, s) {
			t.Errorf("missing help or skill for %q", s)
		}
	}
}

func TestScriptQueryValues(t *testing.T) {
	t.Parallel()
	out := mustRunScript(t, `
p = open("testdata/operations.jfr")
q = p.queries(1)[0]
s = p.spans("q:0:open")[0]
print(q, str(s).startswith('Span("q:0:open", '))
print(dir(q))
print(dir(s))
q.readers[0]["txn"] = "999"
print(q.readers[0]["txn"], p.queries(1)[0].readers[0]["txn"])
`)
	const want = `Query(0, 6.25s) True
["client_wait_ns", "elapsed_ns", "first_ns", "id", "major", "minor", "offset", "open_ns", "outcome", "readers", "reduce_ns", "thread"]
["duration_ns", "offset", "tag", "thread", "tid"]
36 36
`
	if out != want {
		t.Fatalf("want %q, got %q", want, out)
	}
}
