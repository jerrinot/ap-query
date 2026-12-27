package main

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadInput(t *testing.T) {
	t.Parallel()
	const text = "A;B;C 10\nX;Y 5\n"
	tests := []struct {
		name string
		file string
		data []byte
	}{
		{"plain", "stacks.txt", []byte(text)},
		{"gzip", "stacks.txt.gz", gzipped(t, []byte(text))},
		{"gzip without extension", "stacks", gzipped(t, []byte(text))},
		{"plain despite .gz", "stacks.gz", []byte(text)},
		{"concatenated gzip", "stacks.gz", append(gzipped(t, []byte(text[:9])), gzipped(t, []byte(text[9:]))...)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := readInput(writeTemp(t, tt.file, tt.data), nil)
			if err != nil || string(got) != text {
				t.Errorf("file: got %q, %v", got, err)
			}
			got, err = readInput("-", bytes.NewReader(tt.data))
			if err != nil || string(got) != text {
				t.Errorf("stdin: got %q, %v", got, err)
			}
		})
	}
}

func TestReadInputErrors(t *testing.T) {
	t.Parallel()
	if _, err := readInput(filepath.Join(t.TempDir(), "missing.jfr"), nil); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing file: %v", err)
	}
	if _, err := readInput(t.TempDir(), nil); err == nil {
		t.Error("expected an error for a directory")
	}
	full := gzipped(t, []byte("A;B;C 10\n"))
	for name, data := range map[string][]byte{
		"header":   full[:5],
		"checksum": full[:len(full)-4],
	} {
		if _, err := readInput(writeTemp(t, "bad", data), nil); err == nil || !strings.Contains(err.Error(), "gzip") {
			t.Errorf("truncated %s: %v", name, err)
		}
	}
}

// A profile must read the same under any name. JFR content used to be parsed as
// text unless the name ended in .jfr, which reported strings embedded in the
// recording as hot methods.
func TestFormatIgnoresFileName(t *testing.T) {
	t.Parallel()
	jfr := readFixture(t, jfrFixture("cpu.jfr"))
	pprof := readFixture(t, pprofCPUFixture)
	text := readFixture(t, jfrFixture("perf.collapsed"))
	tests := []struct {
		fixture string
		file    string
		data    []byte
	}{
		{jfrFixture("cpu.jfr"), "profile.jfr.1", jfr},
		{jfrFixture("cpu.jfr"), "recording.bin", jfr},
		{jfrFixture("cpu.jfr"), "recording", gzipped(t, jfr)},
		{jfrFixture("cpu.jfr"), "actually-jfr.pprof", jfr},
		{pprofCPUFixture, "cpu.prof", pprof},
		{pprofCPUFixture, "cpu", decompressPprof(t, pprofCPUFixture)},
		{jfrFixture("perf.collapsed"), "out.dat", text},
		{jfrFixture("perf.collapsed"), "out", gzipped(t, text)},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			_, want, _ := runCLIForTest(t, []string{"hot", tt.fixture}, nil)
			code, got, stderr := runCLIForTest(t, []string{"hot", writeTemp(t, tt.file, tt.data)}, nil)
			if code != 0 || got != want {
				t.Errorf("exit %d, stderr %q, got:\n%s\nwant:\n%s", code, stderr, got, want)
			}
		})
	}
}

func TestJFROnlyFeaturesIgnoreFileName(t *testing.T) {
	t.Parallel()
	path := writeTemp(t, "recording.1", readFixture(t, userFixture))
	for _, args := range [][]string{
		{"timeline", path},
		{"spans", path},
		{"user-events", path},
		{"hot", path, "--from", "0s"},
		{"hot", path, "--span", "commit"},
		{"hot", path, "--during", "demo.write"},
		{"diff", path, "--to", "250ms", "--vs-from", "250ms"},
		{"script", "-c", `p = open(ARGS[0]); print(len(p.timeline(buckets=3)), len(p.split([0.1])), len(p.user_events()))`, "--", path},
	} {
		code, stdout, stderr := runCLIForTest(t, args, nil)
		if code != 0 || stdout == "" || strings.HasPrefix(stdout, "no samples") {
			t.Errorf("%v: exit %d, stdout %q, stderr %q", args, code, stdout, stderr)
		}
	}
}

func TestNotAProfile(t *testing.T) {
	t.Parallel()
	jfr := readFixture(t, jfrFixture("cpu.jfr"))
	tests := []struct {
		name string
		file string
		data []byte
		want string
	}{
		{"markdown", "README.md", readFixture(t, "README.md"), `(line 1: "# ap-query")`},
		{"source code", "main.go", readFixture(t, "main.go"), "not a JFR, pprof or collapsed-stack profile"},
		{"binary", "data.bin", []byte{0xfe, 0xff, 0x00, 0x01, 0x80}, "not a JFR, pprof or collapsed-stack profile"},
		{"tail of a recording", "tail", jfr[len(jfr)/2:], "not a JFR, pprof or collapsed-stack profile"},
		{"text named .jfr", "stacks.jfr", []byte("A;B 10\n"), "is not a JFR recording"},
		{"empty .jfr", "empty.jfr", nil, "is not a JFR recording"},
		{"text named .pb", "stacks.pb", []byte("A;B 10\n"), "pprof parse"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := writeTemp(t, tt.file, tt.data)
			for _, args := range [][]string{{"hot", path}, {"info", path}, {"diff", path, path}} {
				code, stdout, stderr := runCLIForTest(t, args, nil)
				if code != 1 || stdout != "" || !strings.Contains(stderr, tt.want) || !strings.Contains(stderr, path) {
					t.Errorf("%v: exit %d, stdout %q, stderr %q", args, code, stdout, stderr)
				}
			}
			code, _, stderr := runCLIForTest(t, []string{"script", "-c", "open(ARGS[0])", "--", path}, nil)
			if code != 2 || !strings.Contains(stderr, tt.want) {
				t.Errorf("script: exit %d, stderr %q", code, stderr)
			}
		})
	}
}

func TestJFROnStdinIsExplained(t *testing.T) {
	t.Parallel()
	jfr := readFixture(t, jfrFixture("cpu.jfr"))
	for _, data := range [][]byte{jfr, gzipped(t, jfr)} {
		code, stdout, stderr := runCLIForTest(t, []string{"hot", "-"}, bytes.NewReader(data))
		if code != 1 || stdout != "" || !strings.Contains(stderr, "pass its file path") {
			t.Errorf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
		}
	}
}

func TestParseCollapsedMalformedLines(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		in          string
		wantSamples int
		wantWarning string
		wantErr     string
	}{
		{"empty", "", 0, "", ""},
		{"blank lines", "\n  \n\t\n", 0, "", ""},
		{"windows line ends", "A;B 10\r\nC 5\r\n", 15, "", ""},
		{"zero count", "A;B 0\nC 5\n", 5, "", ""},
		{"minority", "A;B 10\nEvent: cpu (default present)\nC 5\n", 15, `skipped 1 of 3 lines that are not "frame;frame count" (line 2: "Event: cpu (default present)")`, ""},
		{"half", "A;B 10\nbad\n", 10, "skipped 1 of 2 lines", ""},
		{"majority", "A;B 10\nbad\nworse\n", 0, "", `2 of 3 lines are not "frame;frame count" (line 2: "bad")`},
		{"count overflow", "A;B 99999999999999999999\n", 0, "", "1 of 1 lines"},
		{"huge count", "A;B 2000000000\n", 2_000_000_000, "", ""},
		{"long line is cut", strings.Repeat("x", 500) + "\n", 0, "", strings.Repeat("x", 60) + `")`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var warnings bytes.Buffer
			sf, err := parseCollapsed(strings.NewReader(tt.in), &warnings)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) || warnings.Len() > 0 {
					t.Fatalf("err = %v, warnings = %q, want error %q", err, warnings.String(), tt.wantErr)
				}
				return
			}
			mustNoErr(t, err)
			if sf.totalSamples != tt.wantSamples {
				t.Errorf("totalSamples = %d, want %d", sf.totalSamples, tt.wantSamples)
			}
			if (tt.wantWarning == "") != (warnings.Len() == 0) || !strings.Contains(warnings.String(), tt.wantWarning) {
				t.Errorf("warnings = %q, want %q", warnings.String(), tt.wantWarning)
			}
		})
	}
}

func TestCollapsedTextWithForeignBytes(t *testing.T) {
	t.Parallel()
	// Native symbols can hold any bytes. They make the text look binary.
	for _, in := range []string{"caf\xc3\xa9;run 10\nA;B 5\n", "caf\xe9;run 10\nA;B 5\n"} {
		rec, err := loadRecording(writeTemp(t, "stacks.txt", []byte(in)), nil, loadOpts{errOut: io.Discard})
		mustNoErr(t, err)
		if rec.format != formatCollapsed || rec.sf.totalSamples != 15 {
			t.Errorf("%q: %+v", in, rec)
		}
	}
}
