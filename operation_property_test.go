package main

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

func TestOperationCorrelation(t *testing.T) {
	t.Parallel()
	for seed := range uint64(1000) {
		checkOperationCorrelation(t, seed)
	}
}

func FuzzOperationCorrelation(f *testing.F) {
	f.Add(uint64(0))
	f.Add(uint64(1))
	f.Fuzz(checkOperationCorrelation)
}

// Generate the intended relationships before encoding tags and payloads.
// The reference model uses a linear scan, independent of both indexes.
func checkOperationCorrelation(t *testing.T, seed uint64) {
	r := rand.New(rand.NewPCG(seed, 1))
	name := "questdb.query"
	if seed%2 == 1 {
		name = "questdb.wal.txn"
	}
	type task struct {
		spanEvent
		duration int64 // operation duration, -1 if this task has no completion
	}
	thresholds := []int64{0, 1 + r.Int64N(80)}
	var selected, partial [2]int
	var completions []userEvent
	var tasks []task
	var samples []timedEvent
	for i := range 6 {
		// Each pair of WAL attempts shares a transaction sequence.
		id := fmt.Sprint(i)
		tag := "q:" + id + ":" + []string{"open", "first", "reduce"}[i%3]
		fields := []string{"id=" + id}
		key := "elapsed_ns"
		if name == "questdb.wal.txn" {
			seq := fmt.Sprint(i / 2)
			fields = []string{"table_id=7", "seq_from=" + seq}
			prefix := "wal:7:" + seq
			if i%2 == 1 {
				fields = append(fields, "attempt=2")
				prefix += ":retry2"
			}
			tag, key = prefix+":copy", "dur_ns"
		}
		end, duration := 1+r.Int64N(39), 1+r.Int64N(80)
		fields = append(fields, fmt.Sprintf("%s=%d", key, duration))
		parent := int64(-1)
		if r.IntN(6) != 0 {
			parent = duration
			for j, minNanos := range thresholds {
				if duration >= minNanos {
					selected[j]++
					if duration > end {
						partial[j]++
					}
				}
			}
			r.Shuffle(len(fields), func(i, j int) { fields[i], fields[j] = fields[j], fields[i] })
			completions = append(completions, userEvent{tid: 9, name: name,
				offsetNanos: end, data: strings.Join(fields, " ")})
		}
		for range 3 {
			// A span can begin before the first captured chunk that reports it.
			start, length := r.Int64N(50)-10, 1+r.Int64N(15)
			s := spanEvent{tid: r.Uint64N(2), tag: tag,
				offsetNanos: start, durationNanos: length}
			tasks = append(tasks, task{s, parent})
		}
	}
	for i := range 40 {
		samples = append(samples, timedEvent{tid: r.Uint64N(2),
			offsetNanos: int64(i), weight: 1 + r.IntN(5)})
	}
	r.Shuffle(len(completions), func(i, j int) { completions[i], completions[j] = completions[j], completions[i] })
	r.Shuffle(len(tasks), func(i, j int) { tasks[i], tasks[j] = tasks[j], tasks[i] })
	for j, minNanos := range thresholds {
		idx := newOperationIndex(operationFilter{name: name, minNanos: minNanos})
		for _, e := range completions {
			idx.add(e)
		}
		if idx.selected != selected[j] || idx.partial != partial[j] {
			t.Fatalf("seed %d, min %d: selected %d (%d partial), want %d (%d partial)",
				seed, minNanos, idx.selected, idx.partial, selected[j], partial[j])
		}
		var spans, want []spanEvent
		for _, task := range tasks {
			spans = append(spans, task.spanEvent)
			if task.duration >= minNanos {
				want = append(want, task.spanEvent)
			}
		}
		got := idx.selectSpans(spans, nil)
		if !slices.Equal(got, want) {
			t.Fatalf("seed %d, min %d: spans %v, want %v", seed, minNanos, got, want)
		}
		var expected []timedEvent
		for _, e := range samples {
			for _, s := range want {
				if s.tid == e.tid && s.offsetNanos <= e.offsetNanos && e.offsetNanos < s.offsetNanos+s.durationNanos {
					expected = append(expected, e)
					break
				}
			}
		}
		kept := newSpanIndex(got, nil).filterTimed(samples)
		if !slices.EqualFunc(kept, expected, func(a, b timedEvent) bool {
			return a.tid == b.tid && a.offsetNanos == b.offsetNanos && a.weight == b.weight
		}) {
			t.Fatalf("seed %d, min %d: samples %v, want %v", seed, minNanos, kept, expected)
		}
	}
}
