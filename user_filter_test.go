package main

import (
	"maps"
	"testing"
)

func TestUserEventFields(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		data string
		want map[string]string
	}{
		{`table="hello \"世界\" 🌎" wal=0 key="a=b" empty="" esc="\\\t\n\r"`, map[string]string{"table": "hello \"世界\" 🌎", "wal": "0", "key": "a=b", "empty": "", "esc": "\\\t\n\r"}},
		{"bare  k=abc=def\tother=2 bad value=", map[string]string{"k": "abc=def", "other": "2", "value": ""}},
		{`bad="unterminated dur_ns=5`, nil},
		{`ok=1 bad="quoted"tail =nokey`, map[string]string{"ok": "1"}},
		{"", nil},
	} {
		e := userEvent{data: tc.data}
		if got := maps.Collect(e.fields); !maps.Equal(got, tc.want) {
			t.Errorf("%q => %q, want %q", tc.data, got, tc.want)
		}
	}
}

func TestUserEventDuringIntervals(t *testing.T) {
	t.Parallel()
	events := []userEvent{
		{tid: 1, name: "work", data: "dur_ns=10", offsetNanos: 22},
		{tid: 1, name: "work", data: "dur_ns=10", offsetNanos: 20},
		{tid: 2, name: "work", data: "dur_ns=0", offsetNanos: 20},
		{tid: 2, name: "work", data: "dur_ns=-1", offsetNanos: 21},
		{tid: 2, name: "work", data: "dur_ns=999999999999999999999", offsetNanos: 23},
		{tid: 2, name: "other", data: "dur_ns=100", offsetNanos: 30},
	}
	index, err := (userFilter{name: "work"}).intervals(events)
	if err != nil {
		t.Fatal(err)
	}
	for i := int64(0); i <= 30; i++ {
		if index.contains(1, i) != (10 <= i && i < 22) || index.contains(2, i) {
			t.Errorf("wrong match at %d", i)
		}
	}
	in := []timedEvent{{tid: 1, offsetNanos: 12, weight: 3}, {tid: 1, offsetNanos: 22, weight: 4}}
	if got := index.filterTimed(in); len(got) != 1 || got[0].weight != 3 {
		t.Fatalf("expected 3 samples, got %v", got)
	}
}
