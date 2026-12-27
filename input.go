package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

type profileFormat int

const (
	formatCollapsed profileFormat = iota
	formatJFR
	formatPprof
)

// claimedFormat returns the format a file name promises. Names that promise
// nothing, including "-" for stdin, map to formatCollapsed.
func claimedFormat(path string) profileFormat {
	p := strings.ToLower(path)
	switch {
	case strings.HasSuffix(p, ".jfr"), strings.HasSuffix(p, ".jfr.gz"):
		return formatJFR
	case strings.HasSuffix(p, ".pb.gz"), strings.HasSuffix(p, ".pb"),
		strings.HasSuffix(p, ".pprof"), strings.HasSuffix(p, ".pprof.gz"):
		return formatPprof
	default:
		return formatCollapsed
	}
}

// isJFR reports whether data starts with a JFR chunk header.
func isJFR(data []byte) bool {
	return len(data) >= 4 && binary.BigEndian.Uint32(data) == jfrChunkMagic
}

// looksBinary returns true if data contains non-text bytes, indicating a raw
// protobuf rather than collapsed text. Collapsed text is printable ASCII
// (0x20–0x7E) plus whitespace (\n, \r, \t). Anything outside that range —
// control chars below 0x20 or high bytes >= 0x7F (protobuf varints, UTF-8
// multibyte) — counts as binary.
func looksBinary(data []byte) bool {
	for _, b := range data[:min(len(data), 256)] {
		if b > 0x7e || (b < 0x20 && b != '\n' && b != '\r' && b != '\t') {
			return true
		}
	}
	return false
}

// inputName is how messages refer to an input path.
func inputName(path string) string {
	if path == "-" {
		return "stdin"
	}
	return path
}

// readInput reads a whole profile from path, or from stdin for "-". Gzip is
// recognized by content, so a compressed profile may have any name.
func readInput(path string, stdin io.Reader) ([]byte, error) {
	src := stdin
	size := 0
	if path != "-" {
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		// Size the buffer up front: growing it is slow for large recordings.
		if info, err := f.Stat(); err == nil && info.Mode().IsRegular() {
			size = int(info.Size())
		}
		src = f
	}

	br := bufio.NewReader(src)
	if magic, _ := br.Peek(2); bytes.Equal(magic, []byte{0x1f, 0x8b}) {
		gz, err := gzip.NewReader(br)
		if err != nil {
			return nil, fmt.Errorf("%s: gzip: %w", inputName(path), err)
		}
		data, err := io.ReadAll(gz) // verifies the checksum at the end
		if err != nil {
			return nil, fmt.Errorf("%s: gzip: %w", inputName(path), err)
		}
		return data, nil
	}

	var buf bytes.Buffer
	buf.Grow(size + bytes.MinRead)
	if _, err := buf.ReadFrom(br); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func errNotJFR(name string) error {
	return fmt.Errorf("%s is not a JFR recording (no JFR header: empty, truncated or another format)", name)
}

// parseInput parses data in the format its content shows. A misnamed recording
// must never be read as text: strings embedded in it would pass for methods.
// The name is only used to reject a .jfr without a JFR header and to accept
// pprof's legacy text formats.
func parseInput(path string, data []byte, opts loadOpts) (*recording, error) {
	name := inputName(path)
	claimed := claimedFormat(path)

	switch {
	case isJFR(data):
		if path == "-" {
			return nil, errors.New("cannot read a JFR recording from stdin; pass its file path instead")
		}
		parsed, err := parseJFR(data, opts.events, opts.parseOpts())
		if err != nil {
			return nil, err
		}
		return &recording{name: name, format: formatJFR, parsed: parsed}, nil

	case claimed == formatJFR:
		return nil, errNotJFR(name)

	case opts.requireJFR != "":
		return nil, errors.New(opts.requireJFR)
	}

	var pprofErr error
	if claimed == formatPprof || looksBinary(data) {
		var parsed *parsedProfile
		parsed, pprofErr = parsePprofFromReader(bytes.NewReader(data), opts.events)
		if pprofErr == nil {
			return &recording{name: name, format: formatPprof, parsed: parsed}, nil
		}
		if claimed == formatPprof {
			return nil, fmt.Errorf("%s: %w", name, pprofErr)
		}
		// Collapsed text with non-ASCII method names also looks binary.
	}

	sf, err := parseCollapsed(bytes.NewReader(data), opts.errOut)
	if err != nil && pprofErr != nil {
		return nil, fmt.Errorf("%s: not a JFR, pprof or collapsed-stack profile (%w)", name, pprofErr)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return &recording{name: name, format: formatCollapsed, sf: sf}, nil
}
