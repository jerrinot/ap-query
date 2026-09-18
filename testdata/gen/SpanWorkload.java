import one.profiler.Span;

/**
 * Workload program for generating the profiler.Span fixtures. It uses the async-profiler Span
 * API (one.profiler.Span, vendored under one/profiler from async-profiler 4.5) to tag time
 * intervals of busy work; the agent must be loaded for the spans to be recorded.
 *
 * Mode "single" (default): the main thread opens 40 spans tagged "inside", each ~40ms of busy
 * work, with ~10ms of busy work between them, so about 80% of its samples fall inside a span.
 *
 * Mode "multichunk": two threads run spans of ~1.5s tagged "t0"/"t1" for 12s with short
 * untagged gaps. With chunktime=5 some spans straddle a chunk rotation: they are written in a
 * later chunk than they started in, which is what the parser's span offset handling must cope
 * with. The main thread additionally opens one 12s span tagged "main" around everything.
 */
public class SpanWorkload {

    static volatile long sink;

    public static void main(String[] args) throws Exception {
        String mode = args.length > 0 ? args[0] : "single";
        if (mode.equals("multichunk")) {
            multichunk();
        } else {
            single();
        }
    }

    static void single() {
        for (int i = 0; i < 40; i++) {
            long span = Span.start();
            busy(40);
            Span.end(span, "inside");
            busy(10);
        }
    }

    static void multichunk() throws Exception {
        final long durationMs = 12_000;
        long outer = Span.start();
        Thread[] threads = new Thread[2];
        for (int t = 0; t < threads.length; t++) {
            final String tag = "t" + t;
            threads[t] = new Thread(() -> {
                long end = System.nanoTime() + durationMs * 1_000_000;
                while (System.nanoTime() < end) {
                    long span = Span.start();
                    busy(1_500);
                    Span.end(span, tag);
                    busy(100);
                }
            }, "span-worker-" + t);
            threads[t].start();
        }
        for (Thread t : threads) {
            t.join();
        }
        Span.end(outer, "main");
    }

    static void busy(long ms) {
        long end = System.nanoTime() + ms * 1_000_000;
        long x = sink;
        while (System.nanoTime() < end) {
            x += x ^ 31;
        }
        sink = x;
    }
}
