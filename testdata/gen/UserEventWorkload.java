import one.profiler.Recording;
import one.profiler.Span;

import java.lang.foreign.Arena;
import java.lang.foreign.FunctionDescriptor;
import java.lang.foreign.Linker;
import java.lang.foreign.MemorySegment;
import java.lang.foreign.SymbolLookup;
import java.lang.invoke.MethodHandle;
import java.nio.charset.StandardCharsets;
import java.nio.file.Path;
import java.util.List;

import static java.lang.foreign.ValueLayout.*;

// JDK 22+ for the C API. Use fixed payloads so summary totals and predicates
// can be checked independently of the sampling rate and test machine.
public class UserEventWorkload {
    private static volatile long sink;
    private static MethodHandle emit;
    private static MethodHandle register;

    public static void main(String[] args) throws Throwable {
        if (Recording.state() != Recording.RUNNING) {
            throw new IllegalStateException("Start async-profiler with Span support (4.5+)");
        }
        SymbolLookup library = SymbolLookup.libraryLookup(Path.of(args[0]), Arena.global());
        Linker linker = Linker.nativeLinker();
        register = linker.downcallHandle(library.findOrThrow("asprof_register_jfr_event"),
                FunctionDescriptor.of(JAVA_INT, ADDRESS));
        emit = linker.downcallHandle(library.findOrThrow("asprof_emit_jfr_event"),
                FunctionDescriptor.of(ADDRESS, JAVA_INT, ADDRESS, JAVA_LONG));
        if (args.length > 1 && args[1].equals("operations")) {
            operations();
            return;
        }
        if (args.length > 1 && args[1].equals("joins")) {
            joins();
            return;
        }
        // Change pool IDs across JVMs for the multi-chunk test.
        boolean second = args.length > 1 && args[1].equals("second");
        int first = type(second ? "demo.raw" : "demo.write");
        int split = type("demo.split");
        int last = type(second ? "demo.write" : "demo.raw");
        int write = second ? last : first;
        int raw = second ? first : last;
        record(raw, "plain text");
        Thread worker = new Thread(() -> {
            try {
                long span = Span.start();
                busy(250);
                record(split, "table=\"my trades\" rows=15");
                record(write, "table=\"my trades\" rows=10 dur_ns=200000000");
                Span.end(span, "commit");
                busy(120);
                record(write, "table=café rows=2 dur_ns=50000000");
                record(write, "table=café rows=1 dur_ns=0");
            } catch (Throwable t) {
                throw new AssertionError(t);
            }
        }, second ? "second-worker" : "demo-worker");
        startWorker(worker);
        busy(450);
        worker.join();
    }

    // Both join orders, a self-join, and two unrelated snapshots. Query
    // zero runs last so its report can include mappings from the others.
    static void joins() throws Throwable {
        int reader = type("questdb.reader");
        int query = type("questdb.query");
        int mmap = type("questdb.mmap");
        String trades = "table=trades table_id=7 txn=2 seq_txn=2";
        String other = "table=other table_id=8 txn=3 seq_txn=3";
        var snapshots = List.of(
                List.of(trades, other),
                List.of(other, trades),
                List.of(trades, trades),
                List.of("table=other table_id=8 txn=2 seq_txn=2"),
                List.of("table=trades table_id=7 txn=1 seq_txn=1")
        );
        record(type("questdb.wal.txn"), "table_id=7 seq_from=2 seq_to=2 dur_ns=1000");
        // A fast join borrows both readers without mapping or sampling its setup.
        record(reader, "id=5 " + trades);
        record(reader, "id=5 " + other);
        record(query, "id=5 elapsed_ns=1000 client_wait_ns=0 outcome=ok");
        for (int id = snapshots.size() - 1; id >= 0; id--) {
            long start = Span.start();
            record(mmap, id == 0 ? "tag=MMAP_TABLE_READER old_refs=4" : "tag=MMAP_TABLE_READER");
            for (String snapshot : snapshots.get(id)) {
                record(reader, "id=" + id + " " + snapshot);
            }
            Span.end(start, "q:" + id + ":open");
            int elapsed = id == 0 ? 4_570_000 : 4_490_000;
            record(query, "id=" + id + " elapsed_ns=" + elapsed + " client_wait_ns=0 outcome=ok");
        }
    }

    // Two queries share a reducer. The slow query completes in the next
    // chunk. A WAL batch and its replay use the same table and sequence.
    static void operations() throws Throwable {
        int reader = type("questdb.reader");
        int faults = type("questdb.page_faults");
        int query = type("questdb.query");
        int wal = type("questdb.wal.txn");
        int mmap = type("questdb.mmap");
        Thread worker = new Thread(() -> {
            try {
                long slow = Span.start();
                busy(100);
                record(mmap, "len=4096 addr=0x2000 old_addr=0x1000 old_len=2048 old_refs=2 tag=MMAP_TABLE_READER");
                record(faults, "span=q:0:reduce minor=5 major=1 user_us=51000 sys_us=15000");
                Span.end(slow, "q:0:reduce");
                long fast = Span.start();
                busy(40);
                Span.end(fast, "q:10:reduce");
                long copy = Span.start();
                busy(80);
                record(mmap, "len=8192");
                Span.end(copy, "wal:7:31:retry2:copy");
            } catch (Throwable t) {
                throw new AssertionError(t);
            }
        }, "helper");
        long start = Span.start();
        busy(20);
        record(reader, "id=0 table=trades table_id=7 txn=36 seq_txn=30 rows=500 partitions=1");
        Span.end(start, "q:0:open");
        startWorker(worker);
        start = Span.start();
        busy(30);
        record(faults, "span=q:0:first minor=101 major=0 user_us=8000 sys_us=11000");
        Span.end(start, "q:0:first");
        start = Span.start();
        busy(70);
        Span.end(start, "q:0:reduce");
        start = Span.start();
        busy(20);
        record(wal, "table=trades table_id=7 seq_from=31 seq_to=32 dur_ns=20000000");
        Span.end(start, "wal:7:31:apply");
        start = Span.start();
        worker.join();
        record(wal, "table=trades table_id=7 seq_from=31 seq_to=32 attempt=2 dur_ns=150000000");
        Span.end(start, "wal:7:31:retry2:apply");
        record(query, "id=10 elapsed_ns=90000000 client_wait_ns=0 outcome=error");
        Thread.sleep(6_000); // rotate the JFR chunk before publishing the query ID
        record(query, "id=0 elapsed_ns=6250000000 client_wait_ns=6000000000 outcome=ok");
    }

    static void startWorker(Thread worker) {
        worker.setUncaughtExceptionHandler((thread, error) -> {
            error.printStackTrace();
            System.exit(1);
        });
        worker.start();
    }

    static int type(String name) throws Throwable {
        int key = (int) register.invokeExact(Arena.global().allocateFrom(name));
        if (key < 0) throw new AssertionError(name);
        return key;
    }

    static void record(int type, String payload) throws Throwable {
        byte[] bytes = payload.getBytes(StandardCharsets.UTF_8);
        MemorySegment data = Arena.global().allocateFrom(JAVA_BYTE, bytes);
        MemorySegment error = (MemorySegment) emit.invokeExact(type, data, (long) bytes.length);
        if (!error.equals(MemorySegment.NULL)) throw new AssertionError(payload);
    }

    static void busy(int millis) {
        long end = System.nanoTime() + millis * 1_000_000L;
        long x = sink;
        while (System.nanoTime() < end) x += x ^ 31;
        sink = x;
    }
}
