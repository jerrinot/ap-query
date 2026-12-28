#!/usr/bin/env bash
#
# Generate JFR test fixtures using async-profiler.
# Prerequisites: java (17+), async-profiler with libasyncProfiler.so
#
# Usage: ./generate.sh [/path/to/libasyncProfiler.so] [user-events|operations|joins|spans-only]
# User event and operation fixtures require JDK 22+ and async-profiler 4.5+.
#
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
TESTDATA_DIR="$(dirname "$SCRIPT_DIR")"
WORKLOAD="$SCRIPT_DIR/Workload.java"
MULTICHUNK_WORKLOAD="$SCRIPT_DIR/MultiChunkWorkload.java"
SPAN_WORKLOAD="$SCRIPT_DIR/SpanWorkload.java"

# Find libasyncProfiler.so
if [[ $# -ge 1 ]]; then
    AP_LIB="$1"
elif [[ -n "${ASPROF_LIB:-}" ]]; then
    AP_LIB="$ASPROF_LIB"
else
    # Try common locations
    for candidate in \
        "$HOME/devel/tools/async-profiler-4.3-linux-x64/lib/libasyncProfiler.so" \
        "$HOME/.ap-query/lib/libasyncProfiler.so" \
        "/usr/local/lib/libasyncProfiler.so" \
        "/opt/async-profiler/lib/libasyncProfiler.so"; do
        if [[ -f "$candidate" ]]; then
            AP_LIB="$candidate"
            break
        fi
    done
fi

if [[ -z "${AP_LIB:-}" || ! -f "$AP_LIB" ]]; then
    echo "ERROR: libasyncProfiler.so not found."
    echo "Usage: $0 /path/to/libasyncProfiler.so"
    echo "Or set ASPROF_LIB environment variable."
    exit 1
fi

echo "Using async-profiler: $AP_LIB"
echo "Output directory: $TESTDATA_DIR"

# Compile workload
echo "Compiling workload generators..."
javac -d "$SCRIPT_DIR" "$WORKLOAD" "$MULTICHUNK_WORKLOAD" "$SPAN_WORKLOAD" "$SCRIPT_DIR"/one/profiler/*.java

# Helper: profile with given agent options and output file
profile() {
    local outfile="$1"
    local agent_opts="$2"
    local main_class="${3:-Workload}"
    local basename
    basename="$(basename "$outfile")"

    echo "Generating $basename ($main_class, $agent_opts)..."
    java -agentpath:"$AP_LIB"="$agent_opts" \
         -cp "$SCRIPT_DIR" "$main_class" "${@:4}"

    if [[ ! -f "$outfile" ]]; then
        echo "ERROR: $outfile was not created"
        exit 1
    fi

    local size
    size=$(stat --printf='%s' "$outfile" 2>/dev/null || stat -f '%z' "$outfile")
    echo "  → $basename: ${size} bytes"
}

if [[ -z "${2:-}" || "${2:-}" == spans-only ]]; then
    # Span.end emits an interval even without any stack samples.
    outfile="$TESTDATA_DIR/spans-only.jfr"
    profile "$outfile" "start,event=cpu,interval=60s,jfropts=31,file=$outfile" SpanWorkload single
    if [[ "${2:-}" == spans-only ]]; then
        jfr summary "$outfile" | grep -E 'profiler.Span|ExecutionSample|UserEvent'
        exit 0
    fi
fi

if [[ "${2:-}" =~ ^(user-events|operations|joins)$ ]] || javac -version 2>&1 | grep -Eq '^javac (2[2-9]|[3-9][0-9])'; then
    javac -cp "$SCRIPT_DIR" -d "$SCRIPT_DIR" "$SCRIPT_DIR/UserEventWorkload.java"
    # Keep JVM properties, host details and library paths out of fixtures.
    if [[ -z "${2:-}" || "${2:-}" == joins ]]; then
        outfile="$TESTDATA_DIR/joins.jfr"
        java --enable-native-access=ALL-UNNAMED \
            -agentpath:"$AP_LIB"="start,event=cpu,interval=60s,jfropts=31,file=$outfile" \
            -cp "$SCRIPT_DIR" UserEventWorkload "$AP_LIB" joins
        if [[ "${2:-}" == joins ]]; then
            jfr print --events profiler.UserEvent,profiler.Span "$outfile"
            exit 0
        fi
    fi
    if [[ "${2:-}" != user-events ]]; then
        outfile="$TESTDATA_DIR/operations.jfr"
        java --enable-native-access=ALL-UNNAMED \
            -agentpath:"$AP_LIB"="start,cpu,wall,interval=2ms,wall=20ms,chunktime=5,jfropts=31,file=$outfile" \
            -cp "$SCRIPT_DIR" UserEventWorkload "$AP_LIB" operations
        if [[ "${2:-}" == operations ]]; then
            jfr print --events profiler.UserEvent,profiler.Span "$outfile"
            exit 0
        fi
    fi
    outfile="$TESTDATA_DIR/user-events.jfr"
    java --enable-native-access=ALL-UNNAMED \
        -agentpath:"$AP_LIB"="start,cpu,wall,interval=2ms,jfropts=31,file=$outfile" \
        -cp "$SCRIPT_DIR" UserEventWorkload "$AP_LIB"
    # Record the same events with a CPU interval longer than the workload.
    java --enable-native-access=ALL-UNNAMED \
        -agentpath:"$AP_LIB"="start,event=cpu,interval=60s,jfropts=31,file=$TESTDATA_DIR/user-events-only.jfr" \
        -cp "$SCRIPT_DIR" UserEventWorkload "$AP_LIB" second
    if [[ "${2:-}" == user-events ]]; then
        jfr print --events profiler.UserEvent,profiler.Span "$outfile"
        exit 0
    fi
fi

# Generate single-event JFR files
profile "$TESTDATA_DIR/cpu.jfr"   "start,event=cpu,file=$TESTDATA_DIR/cpu.jfr"
profile "$TESTDATA_DIR/wall.jfr"  "start,event=wall,file=$TESTDATA_DIR/wall.jfr"
profile "$TESTDATA_DIR/alloc.jfr" "start,event=alloc,file=$TESTDATA_DIR/alloc.jfr"
profile "$TESTDATA_DIR/lock.jfr"  "start,event=lock,file=$TESTDATA_DIR/lock.jfr"

# Hardware counter event (uses ExecutionSample in JFR, discovered via ActiveSetting)
profile "$TESTDATA_DIR/branch-misses.jfr" "start,event=branch-misses,file=$TESTDATA_DIR/branch-misses.jfr"

# Hardware counter + wall + alloc + lock (exercises perf event alongside standard events)
profile "$TESTDATA_DIR/branch-misses-all.jfr" "start,event=branch-misses,alloc,lock,wall,file=$TESTDATA_DIR/branch-misses-all.jfr"

# Multi-event: cpu + alloc + lock + wall
profile "$TESTDATA_DIR/multi.jfr" "start,cpu,alloc,lock,wall,file=$TESTDATA_DIR/multi.jfr"

# Multi-chunk CPU fixture (5s chunks, alternating hot methods every 1s)
profile "$TESTDATA_DIR/multichunk.jfr" "start,event=cpu,file=$TESTDATA_DIR/multichunk.jfr,chunktime=5,chunksize=262144" "MultiChunkWorkload"

# Span fixtures (profiler.Span events, need async-profiler 4.5+): single chunk, and 5s chunks
# with spans straddling chunk rotations
profile "$TESTDATA_DIR/spans.jfr" "start,event=cpu,interval=1ms,file=$TESTDATA_DIR/spans.jfr" "SpanWorkload" single
profile "$TESTDATA_DIR/spans-multichunk.jfr" "start,event=cpu,interval=1ms,file=$TESTDATA_DIR/spans-multichunk.jfr,chunktime=5,chunksize=262144" "SpanWorkload" multichunk

# Gzip files larger than 500KB
echo ""
echo "Checking file sizes..."
for f in "$TESTDATA_DIR"/*.jfr; do
    size=$(stat --printf='%s' "$f" 2>/dev/null || stat -f '%z' "$f")
    if (( size > 500000 )); then
        echo "  Compressing $(basename "$f") (${size} bytes)..."
        gzip -f "$f"
        gzsize=$(stat --printf='%s' "$f.gz" 2>/dev/null || stat -f '%z' "$f.gz")
        echo "  → $(basename "$f").gz: ${gzsize} bytes"
    fi
done

# Verify each fixture
echo ""
echo "Verifying fixtures..."
AP_QUERY="${AP_QUERY:-go run $SCRIPT_DIR/../..}"
for f in "$TESTDATA_DIR"/cpu.jfr* "$TESTDATA_DIR"/wall.jfr* "$TESTDATA_DIR"/alloc.jfr* \
         "$TESTDATA_DIR"/lock.jfr* "$TESTDATA_DIR"/branch-misses.jfr* \
         "$TESTDATA_DIR"/branch-misses-all.jfr* "$TESTDATA_DIR"/multi.jfr* \
         "$TESTDATA_DIR"/user-events*.jfr* "$TESTDATA_DIR"/operations*.jfr* "$TESTDATA_DIR"/joins*.jfr* "$TESTDATA_DIR"/multichunk.jfr* "$TESTDATA_DIR"/spans*.jfr*; do
    if [[ -f "$f" ]]; then
        echo "  $(basename "$f"):"
        $AP_QUERY events "$f" 2>&1 | sed 's/^/    /'
    fi
done

echo ""
echo "Done! Fixtures written to $TESTDATA_DIR/"
ls -lh "$TESTDATA_DIR"/*.jfr* 2>/dev/null
