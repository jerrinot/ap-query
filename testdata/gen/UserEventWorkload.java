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

    // Two queries share a reducer. The slow query completes in the next
    // chunk. A WAL batch and its replay use the same table and sequence.
    static void operations() throws Throwable {
        int query = type("questdb.query");
        int wal = type("questdb.wal.txn");
        int mmap = type("questdb.mmap");
        Thread worker = new Thread(() -> {
            try {
                long slow = Span.start();
                busy(100);
                record(mmap, "len=4096");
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
        startWorker(worker);
        long start = Span.start();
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
