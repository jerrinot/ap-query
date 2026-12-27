package main

import (
	"testing"
	"time"
)

func TestUserEventDecoder(t *testing.T) {
	t.Parallel()
	p, err := parseJFRData(userFixture, nil, parseOpts{collectUsers: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.userEvents) != 5 || len(p.userCounts) != 3 || p.userCounts["demo.write"] != 3 || p.eventCounts["demo.write"] != 0 {
		t.Fatalf("events %v, counts %v", p.userEvents, p.userCounts)
	}
	var writes []userEvent
	for _, e := range p.userEvents {
		if e.name == "demo.write" {
			writes = append(writes, e)
		}
		if e.offsetNanos < 0 || e.offsetNanos >= p.spanNanos || e.tid == 0 {
			t.Errorf("bad timing or thread %+v", e)
		}
	}
	if len(writes) != 3 || writes[0].data != "table=\"my trades\" rows=10 dur_ns=200000000" || writes[1].data != "table=café rows=2 dur_ns=50000000" || writes[0].thread != "demo-worker" || writes[1].tid != writes[0].tid || writes[1].offsetNanos-writes[0].offsetNanos < int64(100*time.Millisecond) {
		t.Fatalf("unexpected writes: %+v", writes)
	}
	counts, err := parseJFRData(userFixture, nil, parseOpts{countUsers: true})
	if err != nil || len(counts.userEvents) != 0 || counts.userCounts["demo.write"] != 3 {
		t.Fatalf("counts: %+v %v", counts, err)
	}
}

func TestUserEventSelection(t *testing.T) {
	t.Parallel()
	// Overlays only need timestamps and identities. Collect full payloads
	// only when the query needs to inspect them.
	for _, tc := range []struct {
		opt         parseOpts
		count       int
		wantPayload bool
	}{
		{parseOpts{userTypes: []string{"demo.write"}}, 3, false},
		{parseOpts{collectUsers: true, userTypes: []string{"demo.write"}}, 3, true},
		{parseOpts{userTypes: []string{"demo.split"}, during: &userFilter{name: "demo.write"}}, 1, false},
	} {
		p, err := parseJFRData(userFixture, singleEventType("cpu"), tc.opt)
		if err != nil {
			t.Fatal(err)
		}
		if len(p.userEvents) != tc.count || len(p.userCounts) != 3 {
			t.Fatalf("events %v, counts %v", p.userEvents, p.userCounts)
		}
		for _, e := range p.userEvents {
			if e.name != tc.opt.userTypes[0] || (e.data != "") != tc.wantPayload {
				t.Errorf("unexpected record %+v", e)
			}
		}
		if tc.opt.during != nil && p.stacksByEvent["cpu"].totalSamples == 0 {
			t.Fatal("during lost its interval source")
		}
	}
}
