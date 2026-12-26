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
        worker.setUncaughtExceptionHandler((thread, error) -> {
            error.printStackTrace();
            System.exit(1);
        });
        worker.start();
        busy(450);
        worker.join();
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
