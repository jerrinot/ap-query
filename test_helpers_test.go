package main

import (
	"bytes"
	"compress/gzip"
	"io"
	"os"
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
	return rec.sampleSet(eventType).stacks(), rec.hasMetadata(), nil
}

// parseJFRData reads and parses the JFR recording at path.
func parseJFRData(path string, stackEvents map[string]struct{}, opts parseOpts) (*parsedProfile, error) {
	buf, err := readInput(path, nil)
	if err != nil {
		return nil, err
	}
	if !isJFR(buf) {
		return nil, errNotJFR(path)
	}
	p, err := parseJFR(buf, stackEvents, opts)
	if err == nil {
		p.jfrData = buf
	}
	return p, err
}

func parsePprofData(path string, events map[string]struct{}) (*parsedProfile, error) {
	rec, err := loadRecording(path, nil, loadOpts{events: events})
	if err != nil {
		return nil, err
	}
	return rec.parsed, nil
}

// writeTemp writes a file into a fresh directory and returns its path.
func writeTemp(t *testing.T, name string, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	mustNoErr(t, os.WriteFile(path, data, 0o600))
	return path
}

func gzipped(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	_, err := gw.Write(data)
	mustNoErr(t, err)
	mustNoErr(t, gw.Close())
	return buf.Bytes()
}

func readFixture(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	mustNoErr(t, err)
	return data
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
