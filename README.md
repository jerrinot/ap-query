# ap-query

CLI for analyzing [async-profiler](https://github.com/async-profiler/async-profiler) JFR recordings.

Built for coding agents (Claude Code, Codex, etc.), not for human-first
interactive profiling workflows. Born out of frustration from watching agents
struggle with raw profiling data - burning tokens, polluting context, and
still getting lost. 

## Quick Start

### 1) Install `ap-query`

```bash
curl -fsSL https://raw.githubusercontent.com/jerrinot/ap-query/master/install.sh | sh
```

### 2) Install the agent skill

```bash
# global skill installation for all projects
ap-query init
# or just for the current project directory
ap-query init --project

```

### 3) Ask your agent to run the workflow

```text
Profile this program with async-profiler and analyze the result with ap-query.
Start with hotspot triage, then drill down and report concrete next actions.
```

## Detailed Guide

### Agent Integration

`ap-query init` writes a `SKILL.md` file for your agent so it knows how to
profile/analyze JVM recordings with `ap-query`.

The command auto-detects `asprof` and `ap-query` paths and embeds them into the
skill file. If `asprof` is missing, it can download async-profiler to
`~/.ap-query/`.

Some agents may auto-activate the skill based on prompt context. If not, ask
explicitly to use `ap-query`.

### Install Modes

- Project-local: `ap-query init --project --codex` or `ap-query init --project --claude`
- Global: `ap-query init --codex` or `ap-query init --claude`

### Input Types

The format is detected from the content. File names don't matter and any input may be gzipped.

- JFR: all commands and flags
- pprof: no JFR records (`queries`, `spans`, `user-events`) or time filters (`timeline`, `--from`/`--to`, `--span`, `--operation`, `--during`)
- collapsed-stack text: one `frame;frame count` per line, no event types
- `-`: read pprof or collapsed text from stdin

Other files are rejected. So is an `--event` that the recording doesn't contain.

### Empty results and exit codes

- 0: the command ran. If filters removed every sample, the output says which one:
  `no samples: all 1980 samples removed by --thread worker`
- 1: an error, or `hot --assert-below` failed. The assertion also fails without samples.
- `script` exits with 1 after `fail()` and with 2 for bad flags, script errors and timeouts.

### Application events in JFR

`events` lists sample counts, span counts and async-profiler user events
separately. Use a type from your recording in place of `demo.write`.

```bash
ap-query events profile.jfr
ap-query user-events profile.jfr --type demo.write --group-by table
ap-query user-events profile.jfr --type demo.write --list --sort dur_ns --top 5
ap-query timeline profile.jfr --resolution 1s --overlay demo.write --overlay demo.split
ap-query hot profile.jfr --during demo.write --where 'table=my trades' --during-min 100ms
```

`user-events` reads `key=value` fields and keeps the original payload for
`--list`. Overlays count events when they fire. If your application emits a
`dur_ns` field at completion, `--during` estimates the operation's interval
and selects samples on the same thread. See `ap-query script --help` for
`Profile.user_events()` and `Profile.during()`.

The fixtures in `testdata/user-events*.jfr` include a recording with no
stack samples. Regenerate just these fixtures with JDK 22+ and async-profiler
4.5+ using `./testdata/gen/generate.sh /path/to/libasyncProfiler.so user-events`.
Use `spans-only` in place of `user-events` to regenerate the span fixture
with no stack samples.

### Slow QuestDB queries and WAL batches

Run `queries` to see which phases of a slow request have recorded work.
It lists completions by elapsed time, longest first. The count includes
all matches before the default limit of 20. For two or more matches it also
shows elapsed p50, p95 and p99 using nearest ranks before applying that limit.
Use `--top 0` for all rows.

```sh
ap-query events profile.jfr
ap-query queries profile.jfr --where table=ticks --from 5s --to 1m --vs-from 1m --vs-to 2m
ap-query queries profile.jfr --min 100ms --top 5
ap-query queries profile.jfr --id 321 --context
ap-query queries profile.jfr --id 321 --vs-id 318
ap-query queries profile.jfr --where table_id=8 --where txn=2391
ap-query spans profile.jfr --span 'q:321:.*' --list
ap-query user-events profile.jfr --span 'q:321:.*' --list
ap-query user-events profile.jfr --type questdb.partition.merge --where table_id=8 --where target_txn=2391 --list
ap-query user-events profile.jfr --type questdb.mmap --where tag=MMAP_TABLE_READER --group-by old_refs
```

**Inspect one query.** `--context` shows each phase's earliest start, worker
or thread count, total work, faults, CPU and top method by self samples.
It prefers wall samples and falls back to the execution event for that phase.
Related activity includes matching writer events and reader mappings through
completion, even when another query opened the same table version. Each
`open`, `first` or `reduce` mapping row starts at that span's first
`MMAP_TABLE_READER` event. `replacements`
counts mappings with `old_refs`, shown as one value or a range. Use `--top`
to limit related rows. Check the original span to inspect individual addresses.
A matching table version alone cannot prove which addresses the query accessed.

For a join, `q:50:open reader_mmaps=5 source=ambiguous` means query 50
made five mappings during setup and read multiple table versions. Mapping
events omit table IDs, so filtering with `--where` cannot tell which table
those mappings belong to.

**Compare two IDs.** Give `--id` and the baseline `--vs-id` once each. Add `--context` to include
details for `--id` in the same run. Check the SQL in the server log first.
The query events omit SQL and a table can have many different queries.
The CLI compares transaction numbers only for the same table ID. For joins
use `--where table_id=...` to select one table version.

**Compare two windows.** `--from` and `--to` select the baseline. Add
`--vs-from` or `--vs-to` to compare a second period in the same JFR.
Supply at least one bound per window and omit `--id` and `--top`. As with
`diff`, a bound must have a value and can appear only once. Each percentile
uses only queries with a recorded value for that metric. A suffix such as
`(n=7)` means seven queries contributed out of a larger window. Phase p99s
can come from different queries. Both comparison modes apply filters to
both sides and compute DELTA as right minus left before rounding.

- `--from` includes the given offset. `--to` excludes it. The window selects
  query completions and keeps all recorded work for those queries.
  Omit `--min` to compare elapsed time across all matching queries.
- `ELAPSED` includes `WAIT` for the client. `--min` includes the stated duration
  and compares nanoseconds before rounding. Lists, comparisons and `--context`
  show two decimal places for microseconds, milliseconds and seconds.
- `OPEN`, `FIRST` and `REDUCE` sum recorded span durations by phase across
  workers. Parallel tasks can overlap. Fast setups often leave no span,
  so `open.p99` can skew high and even exceed `elapsed.p99`. Use
  `elapsed.p99` to compare query latency.
- `MINOR` and `MAJOR` sum Linux page faults during first fetch and reduction
  tasks. Older recordings can also include setup faults. A minor fault can
  install a page already in memory. A major fault can require storage I/O.
  A dash means no recorded value. QuestDB skips zero-fault intervals.
  On each `questdb.page_faults` event, `user_us` and `sys_us` measure the
  thread's user and kernel CPU time across the entire span interval.
  They include work unrelated to fault handling.
- `READERS` lists table versions even if `OPEN` is missing. QuestDB can skip
  the setup span when it contains only reader snapshots and no samples.
  All `--where` terms must match the same `questdb.reader` event. Only
  matching readers appear. Query totals still include all recorded work.

Only completed queries count. If the CLI warns about missing completions,
look at raw spans for the affected ID. A capture that starts mid-query can
show full elapsed time with only some of the work. Filters on reader fields
require a reader event during cursor setup.

**Check a pattern across the recording.** In Starlark, `p.queries()` lists
completed queries in descending elapsed time. Time and thread filters select
completions. `p.spans()` lists intervals overlapping the window in start order.
Both methods work independently of sample filters. `p.span(tag)` restricts
samples and user events to the matching spans on their own threads. Tags
use whole-string regular expressions. Use a single pattern to select a group
of queries because each selection may scan the recording.
If `events` lists both CPU and wall samples, `open()` defaults to CPU.
Use `open(ARGS[0], event="wall")` for the wall samples shown by `--context`.

```sh
ap-query script -c '
p = open(ARGS[0])
slow = [q for q in p.queries() if q.elapsed_ns >= 100000000]
print("slow", len(slow), "with counters", len([q for q in slow if q.minor != None]))
if slow:
    tag = "q:%d:first" % slow[0].id
    first = p.span(tag)
    print(tag, len(p.spans(tag)), "spans", first.samples, first.event, "samples")
    for m in first.hot(3):
        print(m.name, m.self)
' -- profile.jfr
```

Derived profiles share the uncompressed JFR and cache the user events, queries
and spans on first use. Select a span before calling `timeline()` to keep
fewer samples in memory. For one query, `queries --id 321 --context` needs
no script. See `script --help` for all fields and the meaning of `None`.

Even without stack samples, `timeline()` returns buckets for spans and user
events. Inspect `bucket.profile.spans()` and `bucket.profile.user_events()`.
Each bucket includes every span it overlaps, so summing span counts across
buckets can count a long span twice.

If a slow fetch has many minor faults, compare other queries with the same
`table_id` and `txn`. Look for large `questdb.mmap` or `questdb.munmap` events
in their query spans. A different worker may have changed the mappings.
An `mmap` with `old_refs` records a resize that needed a new mapping because
other users still held the old one. `old_addr` and `old_len` identify that
mapping. Check the timestamps as the OS can reuse addresses.
For WAL tables, check the batch whose `seq_from` through `seq_to` range
contains that reader's `seq_txn`. The table transaction `txn` and the WAL
sequence use different counters. A `questdb.partition.merge` event shows a
merge into a composite partition. Compare its `target_txn` with the reader's
`txn` and check for a completed WAL batch. A merge alone cannot prove a commit.

With QuestDB task spans and completion events in the same JFR, use
`--operation` to follow work across threads. For example, find the methods
running on behalf of queries that took at least 100 ms, then inspect the
workers and memory mappings for slow WAL batches.

```sh
ap-query hot profile.jfr -e cpu --operation questdb.query --operation-min 100ms
ap-query spans profile.jfr --operation questdb.query --operation-min 100ms
ap-query threads profile.jfr --operation questdb.wal.txn --operation-min 50ms
ap-query user-events profile.jfr --type questdb.mmap --operation questdb.wal.txn --operation-min 50ms --span '.*:copy'
```

| Completion type | Duration field | Task tags |
|---|---|---|
| `questdb.query` | `elapsed_ns`, including client wait | `q:<id>:open`, `q:<id>:first`, `q:<id>:reduce` |
| `questdb.wal.txn` | `dur_ns` | `wal:<table_id>:<seq_from>:<phase>`, with `:retryN` before the phase on replay |

The minimum is inclusive. Omit `--operation-min` to include all valid completions
of that type. Both flags require a value when present. The CLI reads completions
across the whole recording, even outside `--from`, `--to` or `--thread`. Those
flags still limit the output.

The CLI matches tasks by query ID or by WAL table ID, first transaction
and retry attempt. A delay in recording the completion event doesn't
exclude earlier tasks.

For slow indexed queries, try `--span 'q:.*:open'` to see cursor setup (including
reader refresh), then `--span 'q:.*:first'` for the first fetch. A serial aggregate
can do the entire scan on that fetch. These spans exclude time between calls
and later fetches. Parallel tasks have their own `reduce` spans on any worker.
Older recordings can have only `reduce` spans.

- `--span` matches a whole tag. `--span-min` tests each task separately.
  A 300 ms query can have only 2 ms tasks. Use `--operation-min 100ms` to find it.
- `--during` intersects the selection on the emitting thread. Adding
  `--during questdb.wal.txn` can exclude every helper.
- `user-events` and timeline overlays include selected completions and events
  emitted inside their tasks. With `--operation questdb.query` they also match
  `questdb.reader` by query ID, even without a setup span. Adding `--span` or
  `--span-min` requires a matching span at emission, which can exclude readers
  and completions.
- Stderr reports how many selected operations have task spans before other
  filters. A serial query can have none. If an operation began before capture,
  the CLI warns and keeps the tasks it can see. Sample totals may be incomplete.
- The CLI warns and skips tasks without a completion and completions with
  missing or invalid IDs or durations. Inspect raw tasks with
  `--span 'q:.*'` or `--span 'wal:.*'` alone.

Regenerate the two-chunk recording with
`./testdata/gen/generate.sh /path/to/libasyncProfiler.so operations` (JDK 22+, async-profiler 4.5+).

### `init` Options

| Flag | Description |
|------|-------------|
| `--asprof PATH` | Explicit path to `asprof` (skips auto-detection and interactive prompt) |
| `--project` | Install into the current directory instead of home |
| `--force` | Overwrite existing skill files |
| `--claude` | Install only for Claude Code (`.claude/skills/jfr/`) |
| `--codex` | Install only for Codex (`.codex/skills/jfr/` global, `.agents/skills/jfr/` project) |
| `--stdout` | Dump rendered skill to stdout (for piping into custom agents) |

### Full Reference

```bash
ap-query --help
```
