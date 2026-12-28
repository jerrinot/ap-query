package main

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

const (
	queryOperation = "questdb.query"
	walOperation   = "questdb.wal.txn"
)

type operationFilter struct {
	name     string
	minNanos int64
}

func parseOperation(name, minRaw string) (*operationFilter, error) {
	switch name {
	case queryOperation, walOperation:
	case "":
		if minRaw == "" {
			return nil, nil
		}
		return nil, fmt.Errorf("--operation-min requires --operation")
	default:
		return nil, fmt.Errorf("invalid --operation %q (expected %s or %s)", name, queryOperation, walOperation)
	}
	f := &operationFilter{name: name}
	if minRaw != "" {
		d, err := time.ParseDuration(minRaw)
		if err != nil {
			return nil, fmt.Errorf("invalid --operation-min: %w", err)
		}
		if d < 0 {
			return nil, fmt.Errorf("--operation-min must not be negative")
		}
		f.minNanos = int64(d)
	}
	return f, nil
}

// Query IDs are unique within a server process. A WAL replay can reuse
// both the table ID and the first transaction, so the attempt matters too.
type operationID struct {
	id             int64 // query id or WAL seq_from
	table, attempt int64
}

type completionState struct {
	selected, hasSpans bool
}

type operationIndex struct {
	operationFilter
	ids                        map[operationID]completionState
	invalid, selected, partial int
}

func newOperationIndex(f operationFilter) *operationIndex {
	return &operationIndex{operationFilter: f, ids: make(map[operationID]completionState)}
}

func parseOperationNumber(s string) int64 {
	n, err := strconv.ParseUint(s, 10, 63)
	if err != nil {
		return -1
	}
	return int64(n)
}

func queryCompletion(e userEvent) (id, elapsed int64) {
	id, elapsed = -1, -1
	for key, value := range e.fields {
		switch key {
		case "id":
			id = parseOperationNumber(value)
		case "elapsed_ns":
			elapsed = parseOperationNumber(value)
		}
	}
	return id, elapsed
}

// add records the operation for matching tasks and reports whether to
// include the completion itself. Thread and time filters apply afterwards.
func (idx *operationIndex) add(e userEvent) bool {
	id := operationID{id: -1}
	duration := int64(-1)
	if idx.name == queryOperation {
		id.id, duration = queryCompletion(e)
	} else {
		id.table, id.attempt = -1, 1
		for key, value := range e.fields {
			switch key {
			case "table_id":
				id.table = parseOperationNumber(value)
			case "seq_from":
				id.id = parseOperationNumber(value)
			case "attempt":
				id.attempt = parseOperationNumber(value)
			case "dur_ns":
				duration = parseOperationNumber(value)
			}
		}
	}
	if duration < 0 || e.offsetNanos < 0 || id.id < 0 || idx.name == walOperation && (id.table < 0 || id.attempt <= 0) {
		idx.invalid++
		return false
	}
	selected := duration >= idx.minNanos
	idx.ids[id] = completionState{selected: selected}
	if selected {
		idx.selected++
		// A late completion can reveal a partial capture but cannot pinpoint the first task.
		if duration > e.offsetNanos {
			idx.partial++
		}
	}
	return selected
}

func queryTag(tag string) (int64, string) {
	s, ok := strings.CutPrefix(tag, "q:")
	if ok {
		number, phase, _ := strings.Cut(s, ":")
		switch phase {
		case "open", "first", "reduce":
			return parseOperationNumber(number), phase
		}
	}
	return -1, ""
}

func (idx *operationIndex) spanID(tag string) (operationID, bool) {
	if idx.name == queryOperation {
		id, _ := queryTag(tag)
		return operationID{id: id}, id >= 0
	}
	s, ok := strings.CutPrefix(tag, "wal:")
	if !ok {
		return operationID{}, false
	}
	table, s, _ := strings.Cut(s, ":")
	seq, phase, _ := strings.Cut(s, ":")
	id := operationID{id: parseOperationNumber(seq), table: parseOperationNumber(table), attempt: 1}
	if retry, ok := strings.CutPrefix(phase, "retry"); ok {
		var n string
		n, phase, _ = strings.Cut(retry, ":")
		id.attempt = parseOperationNumber(n)
		if id.attempt < 2 {
			return operationID{}, false
		}
	}
	switch phase {
	case "apply", "partition", "open", "copy":
		return id, id.table >= 0 && id.id >= 0
	}
	return operationID{}, false
}

func (idx *operationIndex) selectSpans(spans []spanEvent, errOut io.Writer) []spanEvent {
	out := spans[:0]
	orphans, withSpans := 0, 0
	for _, span := range spans {
		id, ok := idx.spanID(span.tag)
		if !ok {
			continue
		}
		state, ok := idx.ids[id]
		if !ok {
			orphans++
			continue
		}
		if !state.selected {
			continue
		}
		if !state.hasSpans {
			state.hasSpans = true
			idx.ids[id] = state
			withSpans++
		}
		out = append(out, span)
	}
	clear(spans[len(out):])
	if idx.partial > 0 {
		warnf(errOut, "warning: %s task coverage may be incomplete (%d of %d began before recording started)\n", idx.name, idx.partial, idx.selected)
	}
	if idx.invalid > 0 {
		warnf(errOut, "warning: skipped %d invalid %s completions (missing or invalid ID or duration)\n", idx.invalid, idx.name)
	}
	if orphans > 0 {
		warnf(errOut, "warning: skipped %d %s task spans without a completion (failed attempt or incomplete recording). Use --span for raw tags.\n", orphans, idx.name)
	} else if len(idx.ids) == 0 && idx.invalid == 0 {
		warnf(errOut, "warning: no %s completions in recording\n", idx.name)
	}
	warnf(errOut, "Operations: %s, %d selected, %d with task spans\n", idx.name, idx.selected, withSpans)
	return out
}
