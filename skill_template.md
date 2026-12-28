---
name: jfr
description: >
  Profiling: JFR, pprof, async-profiler, hot methods, flame graph, cpu/wall/alloc/lock,
  performance regression, QuestDB query latency, spans, user events, collapsed stacks.
allowed-tools: Bash, Read, Grep, Glob
---
<!-- ap-query: asprof={{ASPROF_PATH}} -->

# Performance Analysis

Analyze profiling data with `{{AP_QUERY_PATH}}`.
Run `{{AP_QUERY_PATH}} --help` for full command and flag reference.
Run `{{AP_QUERY_PATH}} <command> --help` for command-specific help.

Supported input formats, detected from the content. File names don't matter (`profile.jfr.1` works)
and any input may be gzipped. Anything else fails with `not a JFR, pprof or collapsed-stack profile`:
- **JFR** — async-profiler recordings. Full feature set including timeline, `--from`/`--to`, threads, `split()`.
- **pprof** — Go runtime, pprof-rs, gperftools, py-spy, OTel. Supports hot/tree/callers/trace/diff/filter/collapse/lines/events/info/script. No timeline or `--from`/`--to` (pprof lacks per-sample timestamps).
- **Collapsed text** — one `frame;frame;frame count` per line. Most basic format, no event types or line numbers.
  A few malformed lines are skipped with a warning on stderr.
- **stdin** (`-`) — pprof or collapsed text. JFR needs a file path.

Always prefer JFR or pprof over collapsed text. Both preserve event types (cpu/wall/alloc/lock),
line numbers, and thread info — collapsed text loses event separation and may lack line data.
If the user has collapsed text, `{{AP_QUERY_PATH}}` accepts it, but suggest re-profiling with
`{{ASPROF_PATH}} -o jfr` if they need deeper analysis.

## Profiling

Use `{{ASPROF_PATH}}` to record profiles. Common invocations:

- CPU profiling: `{{ASPROF_PATH}} -d 30 -o jfr -f profile.jfr <pid>`
- Wall-clock:    `{{ASPROF_PATH}} -d 30 -e wall -o jfr -f profile.jfr <pid>`
- Allocations:   `{{ASPROF_PATH}} -d 30 -e alloc -o jfr -f profile.jfr <pid>`
- Lock contention: `{{ASPROF_PATH}} -d 30 -e lock -o jfr -f profile.jfr <pid>`

## Workflow

For an unfamiliar recording, start with `{{AP_QUERY_PATH}} events profile.jfr`.
It counts samples, spans and user events separately. If it lists
`questdb.query` and the question is about latency, go straight to
[QuestDB operations](#questdb-operations-jfr-only). Use `info` for a broader profile.

1. **Triage**: `{{AP_QUERY_PATH}} info profile.jfr` — events, CPU vs WALL thread-group comparison (when both exist), top threads, top 20 hot methods.
2. **Drill down**: `{{AP_QUERY_PATH}} tree profile.jfr -m HashMap.resize --depth 6 --min-pct 0.5`
   Use `--hide REGEX` with tree, trace, or callers to remove framework/wrapper frames before analysis
   (e.g. `--hide "Thread\.(run|start)"` strips thread boilerplate).
3. **Trace**: `{{AP_QUERY_PATH}} trace profile.jfr -m HashMap.resize` — hottest path from method to leaf.
4. **Callers**: `{{AP_QUERY_PATH}} callers profile.jfr -m HashMap.resize`
5. **Lines**: `{{AP_QUERY_PATH}} lines profile.jfr -m HashMap.resize`
6. **Thread focus**: `{{AP_QUERY_PATH}} hot profile.jfr -t "http-nio" --top 20`
7. **Compare**:
   `{{AP_QUERY_PATH}} diff before.jfr after.jfr --min-delta 0.5` — REGRESSION/IMPROVEMENT/NEW/GONE.
   Unchanged methods are never listed. `--min-delta 0` shows every change.
   `{{AP_QUERY_PATH}} diff profile.jfr --from 55s --to 1m05s --vs-from 2m45s --vs-to 3m10s` — compare two windows in one JFR.
8. **Timeline**: `{{AP_QUERY_PATH}} timeline profile.jfr` — sample distribution over time.
   Use `--from 12s --to 14s` with any command to zoom into a time window.
   Use `--top 5` to show only the highest-sample buckets; `-m METHOD --pct` for relative percentages.
   Use `--compare cpu,wall` (or `wall,cpu`) for per-bucket CPU/WALL efficiency ratio (supports `--thread`, `--from/--to`, and bucket controls).
9. **CI gate**: `{{AP_QUERY_PATH}} hot profile.jfr --assert-below 15.0` — exits 1 with `ASSERT FAILED` if the top method >= threshold
   or if no samples are left to check.
10. **Export**: `{{AP_QUERY_PATH}} collapse profile.jfr` — emit collapsed-stack text for external tools.
11. **Filter**: `{{AP_QUERY_PATH}} filter profile.jfr -m HashMap.resize` — output only stacks passing through a method.
12. **Script**: `{{AP_QUERY_PATH}} script -c 'CODE'` or `{{AP_QUERY_PATH}} script file.star` — Starlark scripting for custom analysis.

## Event types (`--event`)

- **cpu** (default) — on-CPU samples only. Shows where the JVM is burning cycles.
- **wall** — wall-clock samples: includes threads blocked on I/O, locks, sleeps. Use when
  latency matters more than CPU usage (e.g. slow HTTP requests where threads wait on DB).
- **alloc** / **lock** — allocation and lock-contention hotspots.
- **Hardware counters** (branch-misses, cache-misses, cycles, etc.) — accepted when the profile
  was recorded with that event via async-profiler (`-e branch-misses`). These are discovered
  from JFR metadata and auto-selected when they are the only event in the file.

Without `--event`, commands use `cpu`, or the event with the most samples if the file has no `cpu`.
The choice depends on the whole file, never on `--from`/`--to` or other filters.
An explicit `--event` that the file lacks is an error that lists the available events.
`diff` fails only if both files lack it. If one does, a warning says so and everything is NEW or GONE.

When unsure, start with `cpu`. Switch to `wall` if the profile shows low CPU but high latency.
Use `--no-idle` with wall to strip idle leaf frames (futex, sleep, park, epoll_wait) and see only active work.

**pprof SampleType mapping**: pprof profiles map SampleTypes to these events automatically.
When multiple SampleTypes map to the same event, the highest-fidelity value wins
(e.g. `cpu/nanoseconds` over `samples/count`, `alloc_space/bytes` over `alloc_objects/count`).

## Time-range filtering (`--from`/`--to`)

Use `--from DURATION` and `--to DURATION` (relative to recording start) to restrict any command
to a time window. **JFR only** — an error for pprof and collapsed text, which lack per-sample timestamps.
Values use Go duration syntax: `500ms`, `2s`, `1m30s`.

- `{{AP_QUERY_PATH}} hot profile.jfr --from 12s --to 14s` — hot methods in a 2-second window.
- `{{AP_QUERY_PATH}} timeline profile.jfr --from 5s --to 15s` — timeline of a 10-second slice.

Combine with `timeline` to first identify spikes, then zoom in with `--from`/`--to` on any command.
For same-file time-window diff, use `diff <file> --from/--to ... --vs-from/--vs-to ...` (JFR only).
Supply each bound once with a duration. Omit a bound to leave that end open.

## Timeline flags

- `--buckets N` requests up to N time buckets, limited to one per nanosecond.
- `--resolution DURATION` sets a fixed bucket width (e.g. `1s`, `500ms`). Use it without `--buckets`.
  Labels show full intervals even when the time window ends partway through the last bucket.
- `--compare cpu,wall` (or `wall,cpu`) — show per-bucket CPU and WALL counts plus CPU/WALL ratio. Incompatible with `--event`, `--method`, `--pct`, `--hide`, `--top`, and `--no-top-method`.
- `-m METHOD` / `--method METHOD` — only count samples where the stack contains METHOD.
- `--no-top-method` — omit per-bucket hot method (by self time) annotation (shown by default).
- `--top N` selects up to N buckets by sample count and prints them in time order.
  Buckets containing only overlay events can fill remaining slots. Earlier buckets win ties.
- `--pct` — show method's percentage of each bucket's total (requires `--method`).
- Time labels automatically increase precision for sub-second buckets (for example, `4m44.000s-4m44.001s` at `--resolution 1ms`).

## Threads

By default all threads are aggregated. Use `-t THREAD` (substring match) to isolate one
thread or thread group — essential when different threads have different workloads
(e.g. `-t "http-nio"` vs `-t "kafka-consumer"`). The `threads` command shows the sample
distribution across threads to help pick the right filter.
Use `--group` with `threads` to aggregate by normalized name
(e.g. all `pool-1-thread-N` merge into `pool-thread`).

## Spans (`spans`, `--span`, `--span-min`)

Applications instrumented with the async-profiler 4.5+ Span API record `profiler.Span`
events: a time interval on one thread labeled with a tag, e.g. a table name, a query id
(`q:18`), a client (`client:admin@10.0.0.5`) or a commit (`trades~9:1837`). Spans attribute
samples to the work they belong to, across every thread that worked on it.

- `{{AP_QUERY_PATH}} spans profile.jfr` — one row per tag: samples of the selected event
  inside the tag's spans (sorted by that), share of all samples, number of spans, total and
  longest duration, threads, and the thread pools the samples ran on. Answers "who owns the
  work in this recording". `--from`/`--to`, `-t THREAD` and `--no-idle` scope the samples counted.
- `{{AP_QUERY_PATH}} spans profile.jfr --list --span 'trades~9:.*' --top 10` — the longest
  spans, with UTC start time and offset. Finds the slowest commit/request.
  `-t THREAD` keeps spans on matching threads. `--from`/`--to` keep spans that overlap the window,
  so `--from 12s --to 14s` shows what was running then, including spans that started earlier.
  Use `--during`, `--during-min` and `--where` with the summary to filter sample counts.
  `spans --list` rejects these sample filters.
- `--span REGEX` on `hot`, `tree`, `callers`, `threads`, `timeline`, ... keeps only samples that
  fall inside a matching span on the same thread. The regex must match the whole tag, so
  `--span 'trades~9'` is exact and `--span 'trades~9.*'` also matches its commits.
- `--span-min DURATION` tests each individual interval. A 300 ms query can consist
  entirely of 2 ms tasks. Use `--operation-min` below to find slow QuestDB operations.
- A sample matches a span on its own thread. Nested spans count
  once. Use `spans` to discover the application's tags.
- Wall-clock recordings include idle threads, so shares in `spans` are small; compare rows
  against each other, or use `--event cpu`.

## QuestDB operations (JFR only)

Find the slowest completions, inspect one, then compare it with a known
baseline. Use the QuestDB query log to check that two IDs ran the same SQL.
The recording omits SQL text. A table filter can include several statements.

```sh
{{AP_QUERY_PATH}} queries profile.jfr --where table=ticks --top 5
{{AP_QUERY_PATH}} queries profile.jfr --id 321 --context
{{AP_QUERY_PATH}} queries profile.jfr --id 321 --vs-id 318
{{AP_QUERY_PATH}} queries profile.jfr --where table=ticks --from 5s --to 1m --vs-from 1m --vs-to 2m
{{AP_QUERY_PATH}} hot profile.jfr -e wall --span 'q:321:first' --top 3
{{AP_QUERY_PATH}} queries profile.jfr --where table_id=8 --where txn=2391
{{AP_QUERY_PATH}} user-events profile.jfr --span 'q:319:open' --type questdb.mmap --list
```

- `--context` gives the phase start, summed work and top method by self samples
  (wall first, then the execution event). Check the sample count before drawing
  conclusions. Related activity shows matching WAL and merge events and
  `MMAP_TABLE_READER` calls through completion. Inspect the reported `open`,
  `first` or `reduce` span even if it belongs to another query. The offset
  marks its first mapping. A shared version alone cannot identify addresses.
- `source=ambiguous` means the query read multiple table versions. Mapping
  events omit the table ID. Even with `--where`, avoid assigning those
  mappings to a specific table.
- Use each ID and window bound once. `--vs-id` is the baseline.
  Add `--context` to see details for `--id` in the same run.
  For windows the baseline is `--from`/`--to`. DELTA is always
  right minus left. Filters apply to both sides. Use `--top` for query lists
  or to limit related events with `--context`.
- Each window percentile uses only queries with a recorded value for that
  metric. A suffix like `(n=7)` means only seven queries reported that metric.
  Fast setups often leave no span, so `open.p99` can skew high and even exceed
  `elapsed.p99`. Use `elapsed.p99` to compare query latency. A fault p99 can
  cover very few queries. Never add phase percentiles.
- `--from` (inclusive) and `--to` (exclusive) select completions. All recorded
  work for those queries still counts. With at least two matches, elapsed p50,
  p95 and p99 use nearest ranks before `--top`. Omit `--min` for baseline comparisons.
- `ELAPSED` includes client `WAIT`. The inclusive `--min` compares nanoseconds
  before rounding. Lists, comparisons and `--context` show two decimal places
  for microseconds, milliseconds and seconds.
  `OPEN`, `FIRST` and `REDUCE` sum recorded phase spans. Reducers can overlap.
- `MINOR` and `MAJOR` sum Linux page faults during `FIRST` and `REDUCE`.
  Older recordings can also include `OPEN` faults. A dash means missing
  data. QuestDB skips zero-fault intervals. Many minor faults can indicate
  new mappings of cached data. Major faults can involve storage I/O.
  On `questdb.page_faults`, `user_us` and `sys_us` give user and kernel CPU
  time for the whole interval reporting faults. Avoid attributing it all to faults.
- Only completed queries count. Check warnings for partial captures and
  missing completions. Inspect raw spans with `--span` if an ID is absent.
- Check `READERS` even if `OPEN` is missing. A reader snapshot carries the
  query ID and can appear without a setup span. In `queries`, all `--where`
  terms must match one `questdb.reader` event. Only matching readers appear.
  Query totals still include all recorded work.
- Compare reads with the same `table_id` and `txn`. Check their spans for
  large memory mappings and slow unmaps, including those on another worker.
  `old_refs` on `questdb.mmap` shows how many users held the old mapping
  when a resize required a new one. Check `old_addr`, `old_len` and the time
  window for a matching `questdb.munmap`. Addresses can recur.
  For WAL, match `table_id` and find `seq_txn` in the inclusive `seq_from` to
  `seq_to` range of `questdb.wal.txn`. The table's `txn` is a different counter.
  A `questdb.partition.merge` event targets a table transaction (`target_txn`).
  Check its completed WAL batch before attributing a visible change to the merge.

Use `events` to check for `questdb.query` or `questdb.wal.txn` completion events and
`spans` to check for task tags. To profile all recorded tasks of slow operations across
workers, use the same selection on `hot`, `tree`, `threads`, `spans`, `timeline` or `user-events`.

```sh
{{AP_QUERY_PATH}} hot profile.jfr -e cpu --operation questdb.query --operation-min 100ms
{{AP_QUERY_PATH}} user-events profile.jfr --type questdb.query --operation questdb.query --operation-min 100ms --list --sort elapsed_ns --top 5
{{AP_QUERY_PATH}} threads profile.jfr --operation questdb.wal.txn --operation-min 50ms
{{AP_QUERY_PATH}} user-events profile.jfr --type questdb.mmap --operation questdb.wal.txn --operation-min 50ms --span '.*:copy'
```

- Query selection uses `elapsed_ns` including client wait and joins `id` to `q:<id>:open`
  (cursor setup), `q:<id>:first` (first fetch) and `q:<id>:reduce` (parallel tasks).
  For serial aggregates check `--span 'q:.*:first'` for the scan. The owner spans exclude
  later fetches and time between calls. Older profiles may only have reductions.
- WAL selection uses `dur_ns` and joins `table_id`, `seq_from` and `attempt` to the apply,
  partition, open and copy phases. Attempt 1 has no suffix. Attempt 2 uses `wal:7:31:retry2:copy`.
- `--operation-min` is inclusive. Omit it for all valid completions of the given type.
  Both flags require a value when present. Completions outside the requested time window
  or thread still identify tasks. The CLI keeps all tasks with matching IDs, even
  when QuestDB emits the completion event late.
- If an operation began before recording started, only part of its work is visible.
  Check stderr for how many selected operations have task spans before interpreting empty output.
  A serial query may have no task spans. Samples cover only instrumented phases.
- `user-events` and timeline overlays include selected completions and events
  emitted inside their tasks. With `--operation questdb.query` they also match
  `questdb.reader` by query ID, even without a setup span. Adding `--span` or
  `--span-min` requires a matching span at emission and can exclude both readers
  and completions.
- `--during questdb.wal.txn` restricts samples to the emitting thread's intervals and can
  drop helpers. Use `--operation questdb.wal.txn` alone to follow the whole batch.
- If warnings mention missing or invalid completions, check raw tasks with
  `--span 'q:.*'` or `--span 'wal:.*'` without `--operation`. Never sum overlapping
  task durations to estimate latency.

## User events (JFR only)

`events` and `info` show recording-wide counts for `profiler.UserEvent` types separately from
sample counts. Use the actual type and field names in your recording. Keep `--event` for sample
types such as CPU and wall.

- `{{AP_QUERY_PATH}} user-events profile.jfr` groups by type. COUNT includes every record.
  TOTAL, AVG and MAX use records with a nonnegative integer `dur_ns` field, including zero.
  Overlapping durations add up. A dash means no valid durations.
- `{{AP_QUERY_PATH}} user-events profile.jfr --type demo.write --list --sort dur_ns --top 5`
  lists the five longest writes. Without `--sort`, records appear in time order. Sorting by field
  compares decimal values exactly, including large integers and scientific notation.
  Numbers come first, then text, both descending, then missing values. Both views default
  to 20 rows. Use `--top 0` for all.
- `{{AP_QUERY_PATH}} user-events profile.jfr --type demo.write --group-by table` summarizes
  by payload field. An absent key shows as `<missing>`, an empty value as `""`, and the
  literal string as `"<missing>"`. The output quotes and escapes ambiguous labels.
  Use `--where 'table=my trades'` for exact field values. Repeat with different keys to require all of them. The parser reads
  space-separated `key=value` fields and unescapes double-quoted values. `--list` also works
  with unstructured data.
- `{{AP_QUERY_PATH}} timeline profile.jfr --resolution 1s --overlay demo.write --overlay demo.split`
  adds a column per type, also with `--compare cpu,wall`. Overlays and `user-events` count
  emission points within `--from` (inclusive), `--to` (exclusive), `--thread`, `--span` and
  `--span-min`. Stack filters such as `--method` affect only the samples. Overlays remain
  visible even when the method matches no stacks.
- `{{AP_QUERY_PATH}} hot profile.jfr --during demo.write --where 'table=my trades' --during-min 100ms`
  keeps samples from the emitting thread during matching writes. Use the same flags on `tree`,
  `trace`, `callers` (with `-m METHOD`), `lines`, `threads`, `filter`, `collapse`, `info` and
  `timeline`. Combine with `--span` to require both intervals. `--during` scopes samples.
  Overlay counts still describe emission points.

Use `--during` only if the application records elapsed nanoseconds as `dur_ns` at completion.
The estimated interval is [emission minus duration, emission). Overlaps count each sample once.
Work on other threads needs separate instrumentation. A short operation can contain zero samples.
For point events without durations, use an overlay, then zoom into the window with `--from/--to`.

## Output options

Use `--fqn` to show fully-qualified class names (e.g. `java.util.HashMap.resize` instead of
`HashMap.resize`). Available on hot, trace, lines, and diff.

Use `--top N` to limit rows, or `--top 0` for all. By default hot prints 10 rows, spans, queries and user-events 20,
and diff (per category), lines and threads all. Negative numbers are an error.

## Empty results and exit codes

- Exit 0: the command ran. This includes empty results, so read the output.
- Exit 1: an error, or a failed `--assert-below`. The reason is on stderr.
- `script`: 0 = finished, 1 = `fail()` was called, 2 = bad flags, script error or timeout.

If no samples are left, commands print one line instead of a result, and it names the cause:
- `no samples: all 1980 samples removed by --thread worker` — loosen or fix that filter.
  With several scope flags (`--from`, `--span`, `--operation`, `--during`, ...) the line lists all of them. Drop one at a time.
- `no samples: x.jfr has no sample events` — nothing was sampled. Check `events` for user events.

`collapse` prints this line on stderr to keep stdout clean. `info` shows it next to `Total samples: 0`.
It does not mean the code is fast or idle. Never report it as a finding without fixing the filter first.

## No-match feedback

When `-m` matches nothing, commands print `no stacks matching '<method>'` with:
- **Fuzzy suggestions** — similar method names from the profile (case-insensitive, up to 5).
- **`$`-expansion hints** — warns about shell variable expansion eating `$` in inner-class names.

## Interpretation

- **Self% ≈ Total%** → leaf method, bottleneck is the method itself.
- **Total% >> Self%** → entry point, drill into `tree` to find real cost.
- Quote specific numbers. Mention the thread if you used `-t`.

## Starlark scripting (`script`)

For analysis that fixed commands cannot express: cross-event correlation, custom grouping,
compound predicates, multi-file comparison, CI budget enforcement.

Run `{{AP_QUERY_PATH}} script --help` for the full scripting API reference (types, functions, examples).
Pass either `-c CODE` or a script file. Script arguments go after `--` and arrive in `ARGS`. `--timeout` defaults to 30s.

For a JFR, use `p.queries()` for all completed QuestDB queries in descending
elapsed time, or `p.queries(5)` for the slowest five. Use `.id`, `.elapsed_ns`,
`.client_wait_ns`, `.open_ns`, `.first_ns`, `.reduce_ns`, `.minor`, `.major` and
`.readers` (list of dictionaries with string values). Missing measurements
are `None`. Time and thread filters select completions and keep all their work.

`p.spans()` lists intervals in start order. `p.spans("q:321:.*")` selects
whole tags by regex. Each has `.tag`, `.offset` in seconds, `.duration_ns`,
`.thread` and `.tid`. Query and span lists use the time and thread scope
independently of sample filters. `p.span(tag)` narrows samples and user events
to matching intervals. Use one regex for a group to avoid rescanning in a loop.
On large recordings, select a span before calling `timeline()` to limit how many
samples the script keeps. Derived profiles share the uncompressed JFR and cached records.
When both types are present, `open()` defaults to CPU and `queries --context`
prefers wall samples. Use `open("profile.jfr", event="wall")` for wall samples.

```python
p = open("profile.jfr")
slow = [q for q in p.queries() if q.elapsed_ns >= 100000000]
print("slow", len(slow), "with counters", len([q for q in slow if q.minor != None]))
if slow:
    first = p.span("q:%d:first" % slow[0].id)
    for m in first.hot(3):
        print(first.event, m.name, m.self, first.samples)
```

Key scripting APIs: `Profile.hot(sort="total")` ranks by total time instead of self time;
`Profile.no_idle()` filters idle leaf frames (scripting equivalent of `--no-idle`);
`Bucket.label` shows the grid interval. Use `Bucket.end` for the exact end of a partial bucket.
`Stack.thread_has(pattern)` substring-matches on thread name; `round(x, decimals=0)` rounds floats;
`ljust(value, width)`/`rjust(value, width)` justify strings (like Python's str.ljust/rjust);
`Profile.summary()` returns a one-line summary string;
`Profile.start`/`.end` return scope boundaries in seconds (0/duration for unscoped root profiles; `open(start=..., end=...)`, `split()`, and `bucket.profile` are scoped);
`Profile.timeline()` limits counts and bucket profiles to the current time window.
Use `bucket.profile.spans()` and `bucket.profile.user_events()` even in zero-sample buckets.
A span appears in each bucket it overlaps.
`open(path, start=..., end=...)` needs a JFR file and `end >= start`;
`open(path, event=...)` fails if the file lacks the event. Filters that match nothing give a Profile with `.samples == 0`, so check it before using percentages;
`Profile.split()` accepts duration strings (`"5s"`, `"1m30s"`) alongside float seconds;
`diff(a, b, min_delta=0.5, top=0, fqn=False)` compares two Profiles and skips unchanged methods — `top` limits entries per category, `fqn` uses fully-qualified names (changes aggregation granularity).

For application-specific analysis, `p.user_events("demo.write")` returns records in time order
with `.offset` in seconds, `.thread`, `.tid`, `.type`, `.data`, `.fields` (string values) and
`.duration_ns` (integer or None). To compare two tables, select writes by their exact field values.
Check that both groups have samples before interpreting the difference.

```python
p = open("profile.jfr")
cafe = p.during("demo.write", where={"table": "café"})
trades = p.during("demo.write", where={"table": "my trades"})
print("café samples", cafe.samples, "my trades samples", trades.samples)
for m in diff(cafe, trades).regressions:
    print(m.name, m.delta)
```

Windowing patterns (compare time windows within a single recording):
- `timeline()` → `bucket.profile` → `diff()`: regular-interval comparison.
- `split([boundary])` → `diff(parts[0], parts[1])`: ad-hoc boundary comparison.
