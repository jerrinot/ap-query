package main

import (
	"bytes"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func captureOut(fn func(io.Writer)) string {
	var buf bytes.Buffer
	fn(&buf)
	return buf.String()
}

func captureAppOut(fn func(appIO)) string {
	var buf bytes.Buffer
	fn(appIO{in: strings.NewReader(""), out: &buf, err: io.Discard})
	return buf.String()
}

func discardIO() appIO {
	return appIO{in: strings.NewReader(""), out: io.Discard, err: io.Discard}
}

func openInput(path, eventType string) (*stackFile, bool, error) {
	rec, err := loadRecording(path, strings.NewReader(""), loadOpts{events: singleEventType(eventType)})
	if err != nil {
		return nil, false, err
	}
	return rec.sampleSet(eventType, false).stacks(), rec.hasMetadata(), nil
}

func mustNoErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func makeStackFile(stacks []stack) *stackFile {
	sf := &stackFile{}
	for _, s := range stacks {
		sf.stacks = append(sf.stacks, s)
		sf.totalSamples += s.count
	}
	return sf
}

func runCLIForTest(t *testing.T, args []string, stdin io.Reader) (int, string, string) {
	t.Helper()
	if stdin == nil {
		stdin = strings.NewReader("")
	}
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	exitCode := runCLI(args, appIO{in: stdin, out: &stdout, err: &stderr})
	return exitCode, stdout.String(), stderr.String()
}

// isolateAsprofDiscovery makes findAsprof see only the given home directory: nothing on PATH
// and no system directories. It restores the seams when the test ends.
func isolateAsprofDiscovery(t *testing.T, home string) {
	t.Helper()
	t.Setenv("HOME", home)
	origLookPath, origSystemDirs := lookPath, asprofSystemDirs
	lookPath = func(string) (string, error) { return "", exec.ErrNotFound }
	asprofSystemDirs = nil
	t.Cleanup(func() {
		lookPath, asprofSystemDirs = origLookPath, origSystemDirs
	})
}

func jfrFixture(name string) string {
	return filepath.Join("testdata", name)
}

// aggregateStacks normalises a stackFile into map["thread||frame1;frame2;..."] → totalCount,
// collapsing entries that differ only by line numbers.
func aggregateStacks(sf *stackFile) map[string]int {
	m := make(map[string]int, len(sf.stacks))
	for i := range sf.stacks {
		st := &sf.stacks[i]
		key := st.thread + "||" + strings.Join(st.frames, ";")
		m[key] += st.count
	}
	return m
}
