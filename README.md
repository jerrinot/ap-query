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
- pprof: no `timeline`, `--from`/`--to`, `--span`, `--operation` or `--during`, which need per-sample timestamps
- collapsed-stack text: one `frame;frame count` per line, no event types
- `-`: read pprof or collapsed text from stdin

Other files are rejected. So is an `--event` that the recording doesn't contain.

### Empty results and exit codes

- 0: the command ran. If filters removed every sample, the output says which one:
  `no samples: all 1980 samples removed by --thread worker`
- 1: an error, or `hot --assert-below` failed. The assertion also fails without samples.
- `script` exits with 1 after `fail()` and with 2 for bad flags, script errors and timeouts.

### Application events in JFR

`events` and `info` list async-profiler user events separately from stack
samples. Use a type from your recording in place of `demo.write`.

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

### Slow QuestDB queries and WAL batches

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
| `questdb.query` | `elapsed_ns`, including client wait | `q:<id>:reduce` |
| `questdb.wal.txn` | `dur_ns` | `wal:<table_id>:<seq_from>:<phase>`, with `:retryN` before the phase on replay |

The minimum is inclusive. Omit `--operation-min` to include all valid completions
of that type. Both flags require a value when present. The CLI reads completions
across the whole recording, even outside `--from`, `--to` or `--thread`. Those
flags still limit the output.

The CLI matches tasks by query ID or by WAL table ID, first transaction
and retry attempt. A delay in recording the completion event doesn't
exclude earlier tasks.

- `--span` matches a whole tag. `--span-min` tests each task separately.
  A 300 ms query can have only 2 ms tasks. Use `--operation-min 100ms` to find it.
- `--during` intersects the selection on the emitting thread. Adding
  `--during questdb.wal.txn` can exclude every helper.
- `user-events` and timeline overlays include selected completions and events
  emitted inside their tasks. Adding a span filter requires a matching span
  at emission, which can exclude the completion itself.
- Stderr reports how many selected operations have task spans before other
  filters. A serial query can have none. If an operation began before capture,
  the CLI warns and keeps the tasks it can see. Sample totals may be incomplete.
- The CLI warns and skips tasks without a completion and completions with
  missing or invalid IDs or durations. Inspect raw tasks with
  `--span 'q:.*:reduce'` or `--span 'wal:.*'` alone.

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
