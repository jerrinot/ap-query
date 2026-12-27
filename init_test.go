package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestVersionOutput(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	printVersion(context.Background(), &buf, "0.20", func(context.Context, string, time.Duration) (string, error) {
		return "v0.20", nil
	})
	if !strings.Contains(buf.String(), "ap-query version 0.20") {
		t.Errorf("expected version header, got %q", buf.String())
	}
	if strings.Contains(buf.String(), "newer version") {
		t.Errorf("unexpected update notice when already latest: %q", buf.String())
	}

	buf.Reset()
	printVersion(context.Background(), &buf, "0.20", func(context.Context, string, time.Duration) (string, error) {
		return "v0.22", nil
	})
	if !strings.Contains(buf.String(), "A newer version is available: v0.22") {
		t.Errorf("expected update notice, got %q", buf.String())
	}
}

func TestArchiveName(t *testing.T) {
	t.Parallel()
	name := archiveName()
	expected := "ap-query_" + runtime.GOOS + "_" + runtime.GOARCH + ".tar.gz"
	if name != expected {
		t.Errorf("archiveName() = %q, want %q", name, expected)
	}
	if !strings.HasPrefix(name, "ap-query_") {
		t.Errorf("expected prefix ap-query_, got %q", name)
	}
	if !strings.HasSuffix(name, ".tar.gz") {
		t.Errorf("expected suffix .tar.gz, got %q", name)
	}
}

func TestParseChecksums(t *testing.T) {
	t.Parallel()
	input := "abc123  ap-query_linux_amd64.tar.gz\ndef456  ap-query_darwin_arm64.tar.gz\n"
	m, err := parseChecksums(strings.NewReader(input))
	if err != nil {
		t.Fatal(err)
	}
	if len(m) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(m))
	}
	if m["ap-query_linux_amd64.tar.gz"] != "abc123" {
		t.Errorf("linux hash = %q, want abc123", m["ap-query_linux_amd64.tar.gz"])
	}
	if m["ap-query_darwin_arm64.tar.gz"] != "def456" {
		t.Errorf("darwin hash = %q, want def456", m["ap-query_darwin_arm64.tar.gz"])
	}
}

func TestParseChecksumsEmpty(t *testing.T) {
	t.Parallel()
	_, err := parseChecksums(strings.NewReader(""))
	if err == nil {
		t.Error("expected error for empty checksums")
	}
}

func TestParseChecksumsBlankLines(t *testing.T) {
	t.Parallel()
	input := "\nabc123  file1.tar.gz\n\n\ndef456  file2.tar.gz\n\n"
	m, err := parseChecksums(strings.NewReader(input))
	if err != nil {
		t.Fatal(err)
	}
	if len(m) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(m))
	}
}

func TestDownloadURL(t *testing.T) {
	t.Parallel()
	url := downloadURL("v1.2.3", "ap-query_linux_amd64.tar.gz")
	expected := "https://github.com/jerrinot/ap-query/releases/download/v1.2.3/ap-query_linux_amd64.tar.gz"
	if url != expected {
		t.Errorf("downloadURL() = %q, want %q", url, expected)
	}
}

func TestIsGoInstall(t *testing.T) {
	t.Parallel()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("cannot determine home dir")
	}

	tests := []struct {
		path string
		want bool
	}{
		{filepath.Join(home, "go", "bin", "ap-query"), true},
		{filepath.Join(home, "go", "bin", "sub", "ap-query"), false},
		{"/usr/local/bin/ap-query", false},
		{"/opt/ap-query/ap-query", false},
		{filepath.Join(home, ".local", "bin", "ap-query"), false},
	}

	for _, tt := range tests {
		got := isGoInstall(tt.path)
		if got != tt.want {
			t.Errorf("isGoInstall(%q) = %v, want %v", tt.path, got, tt.want)
		}
	}
}

func TestIsGoInstallCustomGOPATH(t *testing.T) {
	t.Setenv("GOPATH", "/custom/gopath")

	if !isGoInstall("/custom/gopath/bin/ap-query") {
		t.Error("expected true for custom GOPATH/bin")
	}
	if isGoInstall("/other/bin/ap-query") {
		t.Error("expected false for non-GOPATH path")
	}
}

func TestIsGoInstallGOBIN(t *testing.T) {
	t.Setenv("GOBIN", "/custom/bin")

	if !isGoInstall("/custom/bin/ap-query") {
		t.Error("expected true for GOBIN path")
	}
	if isGoInstall("/other/bin/ap-query") {
		t.Error("expected false for non-GOBIN path")
	}
}

func TestExtractBinary(t *testing.T) {
	t.Parallel()
	// Create an in-memory tar.gz with an "ap-query" entry
	content := []byte("fake-binary-content-12345")

	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)

	hdr := &tar.Header{
		Name: "ap-query",
		Mode: 0755,
		Size: int64(len(content)),
	}
	if err := tw.WriteHeader(hdr); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(content); err != nil {
		t.Fatal(err)
	}
	tw.Close()
	gw.Close()

	got, err := extractBinary(buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, content) {
		t.Errorf("extracted content = %q, want %q", got, content)
	}
}

func TestExtractBinaryNotFound(t *testing.T) {
	t.Parallel()
	// Create tar.gz without "ap-query"
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)

	hdr := &tar.Header{
		Name: "other-file",
		Mode: 0644,
		Size: 4,
	}
	tw.WriteHeader(hdr)
	tw.Write([]byte("test"))
	tw.Close()
	gw.Close()

	_, err := extractBinary(buf.Bytes())
	if err == nil {
		t.Error("expected error when ap-query not in archive")
	}
}

func TestExtractBinaryInSubdir(t *testing.T) {
	t.Parallel()
	// Binary nested in a subdirectory (filepath.Base still matches)
	content := []byte("nested-binary")

	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)

	hdr := &tar.Header{
		Name: "ap-query_linux_amd64/ap-query",
		Mode: 0755,
		Size: int64(len(content)),
	}
	tw.WriteHeader(hdr)
	tw.Write(content)
	tw.Close()
	gw.Close()

	got, err := extractBinary(buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, content) {
		t.Errorf("extracted = %q, want %q", got, content)
	}
}

func TestReplaceBinary(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	origPath := filepath.Join(dir, "ap-query")

	// Create original file with specific permissions
	if err := os.WriteFile(origPath, []byte("old"), 0755); err != nil {
		t.Fatal(err)
	}

	newContent := []byte("new-binary-content")
	if err := replaceBinary(origPath, newContent); err != nil {
		t.Fatal(err)
	}

	// Verify content replaced
	got, err := os.ReadFile(origPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, newContent) {
		t.Errorf("content = %q, want %q", got, newContent)
	}

	// Verify permissions preserved
	info, err := os.Stat(origPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0755 {
		t.Errorf("permissions = %o, want 755", info.Mode().Perm())
	}
}

func TestAsprofSearchDirs(t *testing.T) {
	t.Parallel()
	dirs := defaultAsprofLocator().searchDirs()
	if len(dirs) == 0 {
		t.Fatal("asprofSearchDirs returned empty list")
	}

	// Should include known directories
	found := false
	for _, d := range dirs {
		if d == "/opt/async-profiler/bin" {
			found = true
			break
		}
	}
	if !found {
		t.Error("expected /opt/async-profiler/bin in search dirs")
	}

	found = false
	for _, d := range dirs {
		if d == "/usr/local/bin" {
			found = true
			break
		}
	}
	if !found {
		t.Error("expected /usr/local/bin in search dirs")
	}
}

func TestSkillTemplateRendering(t *testing.T) {
	t.Parallel()
	content := strings.ReplaceAll(skillTemplate, "{{AP_QUERY_PATH}}", "/usr/local/bin/ap-query")
	content = strings.ReplaceAll(content, "{{ASPROF_PATH}}", "/opt/async-profiler/bin/asprof")

	// Placeholders should be gone
	if strings.Contains(content, "{{AP_QUERY_PATH}}") {
		t.Error("{{AP_QUERY_PATH}} placeholder still present")
	}
	if strings.Contains(content, "{{ASPROF_PATH}}") {
		t.Error("{{ASPROF_PATH}} placeholder still present")
	}

	// Frontmatter should be intact
	if !strings.HasPrefix(content, "---\n") {
		t.Error("expected frontmatter start")
	}
	if !strings.Contains(content, "name: jfr") {
		t.Error("expected 'name: jfr' in frontmatter")
	}

	// Paths should be embedded
	if !strings.Contains(content, "/usr/local/bin/ap-query") {
		t.Error("expected ap-query path in rendered content")
	}
	if !strings.Contains(content, "/opt/async-profiler/bin/asprof") {
		t.Error("expected asprof path in rendered content")
	}
}

func TestFindAsprof(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	loc := asprofLocator{
		homeDir:  home,
		lookPath: func(string) (string, error) { return "", exec.ErrNotFound },
	}

	if got := loc.find(); got != "" {
		t.Fatalf("expected no asprof, got %q", got)
	}

	// a search directory under the home wins once it exists
	binDir := filepath.Join(home, ".ap-query", "bin")
	if err := os.MkdirAll(binDir, 0755); err != nil {
		t.Fatal(err)
	}
	inHome := filepath.Join(binDir, "asprof")
	if err := os.WriteFile(inHome, []byte("#!/bin/sh\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if got := loc.find(); got != inHome {
		t.Fatalf("expected %q from the home search dirs, got %q", inHome, got)
	}

	// PATH takes precedence over the search directories
	onPath := filepath.Join(home, "on-path", "asprof")
	loc.lookPath = func(string) (string, error) { return onPath, nil }
	if got := loc.find(); got != onPath {
		t.Fatalf("expected %q from PATH, got %q", onPath, got)
	}
}

func TestAsprofDownloadURL(t *testing.T) {
	t.Parallel()
	url, isTarGz := asprofDownloadURL("v4.3", "4.3")
	if runtime.GOOS == "darwin" {
		if isTarGz {
			t.Error("expected zip for macOS")
		}
		if !strings.Contains(url, "macos.zip") {
			t.Errorf("expected macos.zip in URL, got %s", url)
		}
	} else {
		if !isTarGz {
			t.Error("expected tar.gz for Linux")
		}
		if !strings.Contains(url, "linux-") {
			t.Errorf("expected linux- in URL, got %s", url)
		}
	}
	if !strings.Contains(url, "v4.3") {
		t.Errorf("expected v4.3 in URL, got %s", url)
	}
	if !strings.Contains(url, "async-profiler-4.3") {
		t.Errorf("expected async-profiler-4.3 in URL, got %s", url)
	}
}

func TestAsprofSearchDirsIncludesApQuery(t *testing.T) {
	t.Parallel()
	dirs := defaultAsprofLocator().searchDirs()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("cannot determine home dir")
	}
	expected := filepath.Join(home, ".ap-query", "bin")
	found := false
	for _, d := range dirs {
		if d == expected {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected %s in search dirs", expected)
	}
}

func TestResolveTargetsExplicit(t *testing.T) {
	t.Parallel()
	// Explicit flags bypass auto-detection
	targets := resolveTargets("/nonexistent", true, false, false)
	if len(targets) != 1 || targets[0] != "claude" {
		t.Errorf("expected [claude], got %v", targets)
	}

	targets = resolveTargets("/nonexistent", false, true, false)
	if len(targets) != 1 || targets[0] != "codex" {
		t.Errorf("expected [codex], got %v", targets)
	}

	targets = resolveTargets("/nonexistent", true, true, false)
	if len(targets) != 2 {
		t.Errorf("expected 2 targets, got %v", targets)
	}
}

func TestResolveTargetsAutoDetect(t *testing.T) {
	// Global scope: codex uses .codex
	t.Run("global", func(t *testing.T) {
		dir := t.TempDir()

		// No agent dirs → empty
		targets := resolveTargets(dir, false, false, false)
		if len(targets) != 0 {
			t.Errorf("expected empty, got %v", targets)
		}

		// Create .claude → detects claude only
		mustNoErr(t, os.MkdirAll(filepath.Join(dir, ".claude"), 0755))
		targets = resolveTargets(dir, false, false, false)
		if len(targets) != 1 || targets[0] != "claude" {
			t.Errorf("expected [claude], got %v", targets)
		}

		// Create .codex → detects both
		mustNoErr(t, os.MkdirAll(filepath.Join(dir, ".codex"), 0755))
		targets = resolveTargets(dir, false, false, false)
		if len(targets) != 2 {
			t.Errorf("expected 2 targets, got %v", targets)
		}
	})

	// Global scope: CODEX_HOME overrides ~/.codex
	t.Run("global_codex_home", func(t *testing.T) {
		dir := t.TempDir()
		codexHome := t.TempDir()
		t.Setenv("CODEX_HOME", codexHome)

		// CODEX_HOME dir exists → detects codex
		targets := resolveTargets(dir, false, false, false)
		if len(targets) != 1 || targets[0] != "codex" {
			t.Errorf("expected [codex] with CODEX_HOME, got %v", targets)
		}
	})

	// Project scope: codex uses .agents
	t.Run("project", func(t *testing.T) {
		dir := t.TempDir()

		// Create .agents → detects codex
		mustNoErr(t, os.MkdirAll(filepath.Join(dir, ".agents"), 0755))
		targets := resolveTargets(dir, false, false, true)
		if len(targets) != 1 || targets[0] != "codex" {
			t.Errorf("expected [codex], got %v", targets)
		}

		// Create .claude too → detects both
		mustNoErr(t, os.MkdirAll(filepath.Join(dir, ".claude"), 0755))
		targets = resolveTargets(dir, false, false, true)
		if len(targets) != 2 {
			t.Errorf("expected 2 targets, got %v", targets)
		}
	})

	// Project scope: .codex alone does NOT trigger codex detection
	t.Run("project_codex_dir_ignored", func(t *testing.T) {
		dir := t.TempDir()

		mustNoErr(t, os.MkdirAll(filepath.Join(dir, ".codex"), 0755))
		targets := resolveTargets(dir, false, false, true)
		if len(targets) != 0 {
			t.Errorf("expected empty (project ignores .codex), got %v", targets)
		}
	})
}

func TestExpandPath(t *testing.T) {
	t.Parallel()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("cannot determine home dir")
	}

	// Tilde expansion
	got := expandPath("~/test/path")
	expected := filepath.Join(home, "test", "path")
	if got != expected {
		t.Errorf("expandPath(~/test/path) = %q, want %q", got, expected)
	}

	// Absolute path unchanged
	got = expandPath("/absolute/path")
	if got != "/absolute/path" {
		t.Errorf("expandPath(/absolute/path) = %q, want /absolute/path", got)
	}

	// Relative path made absolute
	got = expandPath("relative/path")
	if !filepath.IsAbs(got) {
		t.Errorf("expandPath(relative/path) = %q, expected absolute", got)
	}
}

func TestExtractTarGz(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)

	entries := []struct {
		name    string
		content string
		mode    int64
		isDir   bool
	}{
		{"async-profiler-4.3-linux-x64/", "", 0755, true},
		{"async-profiler-4.3-linux-x64/bin/", "", 0755, true},
		{"async-profiler-4.3-linux-x64/bin/asprof", "#!/bin/bash\necho asprof", 0755, false},
		{"async-profiler-4.3-linux-x64/lib/libasyncProfiler.so", "fake-lib", 0644, false},
	}

	for _, e := range entries {
		if e.isDir {
			tw.WriteHeader(&tar.Header{Name: e.name, Typeflag: tar.TypeDir, Mode: e.mode})
		} else {
			tw.WriteHeader(&tar.Header{Name: e.name, Typeflag: tar.TypeReg, Mode: e.mode, Size: int64(len(e.content))})
			tw.Write([]byte(e.content))
		}
	}
	tw.Close()
	gw.Close()

	dir := t.TempDir()
	if err := extractTarGz(buf.Bytes(), dir); err != nil {
		t.Fatal(err)
	}

	// Verify flattened extraction
	asprofPath := filepath.Join(dir, "bin", "asprof")
	data, err := os.ReadFile(asprofPath)
	if err != nil {
		t.Fatalf("asprof not found: %v", err)
	}
	if !strings.Contains(string(data), "asprof") {
		t.Errorf("unexpected asprof content: %q", data)
	}

	info, err := os.Stat(asprofPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0111 == 0 {
		t.Error("expected executable permission on asprof")
	}

	libPath := filepath.Join(dir, "lib", "libasyncProfiler.so")
	if _, err := os.Stat(libPath); err != nil {
		t.Fatalf("lib file not found: %v", err)
	}
}

func TestExtractTarGzPathTraversal(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)

	// Entry that tries to escape destDir
	content := "malicious"
	tw.WriteHeader(&tar.Header{
		Name:     "toplevel/../../etc/evil",
		Typeflag: tar.TypeReg,
		Mode:     0644,
		Size:     int64(len(content)),
	})
	tw.Write([]byte(content))
	tw.Close()
	gw.Close()

	dir := t.TempDir()
	if err := extractTarGz(buf.Bytes(), dir); err != nil {
		t.Fatal(err)
	}

	// The evil file should NOT have been written
	if _, err := os.Stat(filepath.Join(dir, "..", "etc", "evil")); err == nil {
		t.Error("path traversal should have been blocked")
	}
}

func TestExtractZip(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	// Create directory entries
	for _, dir := range []string{"async-profiler-4.3-macos/", "async-profiler-4.3-macos/bin/", "async-profiler-4.3-macos/lib/"} {
		hdr := &zip.FileHeader{Name: dir}
		hdr.SetMode(0755 | os.ModeDir)
		if _, err := zw.CreateHeader(hdr); err != nil {
			t.Fatal(err)
		}
	}

	// Create file entries
	files := []struct {
		name    string
		content string
	}{
		{"async-profiler-4.3-macos/bin/asprof", "#!/bin/bash\necho asprof"},
		{"async-profiler-4.3-macos/lib/libasyncProfiler.dylib", "fake-lib"},
	}
	for _, f := range files {
		w, err := zw.Create(f.name)
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(f.content))
	}
	zw.Close()

	dir := t.TempDir()
	if err := extractZip(buf.Bytes(), dir); err != nil {
		t.Fatal(err)
	}

	asprofPath := filepath.Join(dir, "bin", "asprof")
	data, err := os.ReadFile(asprofPath)
	if err != nil {
		t.Fatalf("asprof not found: %v", err)
	}
	if !strings.Contains(string(data), "asprof") {
		t.Errorf("unexpected content: %q", data)
	}

	libPath := filepath.Join(dir, "lib", "libasyncProfiler.dylib")
	if _, err := os.Stat(libPath); err != nil {
		t.Fatalf("lib file not found: %v", err)
	}
}

func TestExtractZipPathTraversal(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	w, _ := zw.Create("toplevel/../../etc/evil")
	w.Write([]byte("malicious"))
	zw.Close()

	dir := t.TempDir()
	if err := extractZip(buf.Bytes(), dir); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(filepath.Join(dir, "..", "etc", "evil")); err == nil {
		t.Error("path traversal should have been blocked")
	}
}

func TestExtractZipTopLevelOnly(t *testing.T) {
	t.Parallel()
	// Top-level entry with no subpath should be skipped
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	hdr := &zip.FileHeader{Name: "toplevel/"}
	hdr.SetMode(0755 | os.ModeDir)
	zw.CreateHeader(hdr)
	zw.Close()

	dir := t.TempDir()
	if err := extractZip(buf.Bytes(), dir); err != nil {
		t.Fatal(err)
	}
}

func TestWriteSkill(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		agent   string
		project bool
		relPath string
	}{
		{"claude global", "claude", false, filepath.Join(".claude", "skills", "jfr", "SKILL.md")},
		{"codex global", "codex", false, filepath.Join(".codex", "skills", "jfr", "SKILL.md")},
		{"codex project", "codex", true, filepath.Join(".agents", "skills", "jfr", "SKILL.md")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := writeSkill(io.Discard, dir, tt.agent, "original", false, tt.project); err != nil {
				t.Fatalf("writeSkill: %v", err)
			}
			path := filepath.Join(dir, tt.relPath)
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("skill file not found: %v", err)
			}
			if string(data) != "original" {
				t.Errorf("content = %q, want 'original'", data)
			}
			if err := writeSkill(io.Discard, dir, tt.agent, "overwrite", false, tt.project); err == nil {
				t.Fatal("expected error overwriting existing SKILL.md without force")
			}
			if err := writeSkill(io.Discard, dir, tt.agent, "updated", true, tt.project); err != nil {
				t.Fatalf("writeSkill force: %v", err)
			}
			data, err = os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != "updated" {
				t.Errorf("content = %q, want 'updated'", data)
			}
		})
	}
}

func TestWriteSkillCodexHome(t *testing.T) {
	codexHome := t.TempDir()
	t.Setenv("CODEX_HOME", codexHome)

	baseDir := t.TempDir() // home dir, should be ignored for codex global
	if err := writeSkill(io.Discard, baseDir, "codex", "codex home", false, false); err != nil {
		t.Fatalf("writeSkill: %v", err)
	}

	path := filepath.Join(codexHome, "skills", "jfr", "SKILL.md")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("skill file not found: %v", err)
	}
	if string(data) != "codex home" {
		t.Errorf("content = %q, want 'codex home'", data)
	}
}

func TestIsGoInstallGOROOT(t *testing.T) {
	t.Parallel()
	goroot := runtime.GOROOT()
	if goroot == "" {
		t.Skip("GOROOT not set")
	}
	if !isGoInstall(filepath.Join(goroot, "bin", "ap-query")) {
		t.Error("expected true for GOROOT/bin")
	}
}

func TestParseChecksumsMalformedLines(t *testing.T) {
	t.Parallel()
	input := "abc123  file1.tar.gz\nthis is three fields\ndef456  file2.tar.gz\n"
	m, err := parseChecksums(strings.NewReader(input))
	if err != nil {
		t.Fatal(err)
	}
	// Malformed line should be skipped
	if len(m) != 2 {
		t.Errorf("expected 2 entries, got %d", len(m))
	}
}

func TestReplaceBinaryNonExistent(t *testing.T) {
	t.Parallel()
	err := replaceBinary("/nonexistent/path/ap-query", []byte("new"))
	if err == nil {
		t.Error("expected error for nonexistent path")
	}
}

func TestExtractAsprofFromSkill(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		content string
		want    string
	}{
		{
			name:    "metadata comment",
			content: "---\nname: jfr\n---\n<!-- ap-query: asprof=/opt/ap/bin/asprof -->\n",
			want:    "/opt/ap/bin/asprof",
		},
		{
			name:    "metadata comment with spaces takes precedence over prose",
			content: "<!-- ap-query: asprof=/home/user/my tools/asprof -->\n- CPU profiling: `/other/asprof -d 30`\n",
			want:    "/home/user/my tools/asprof",
		},
		{
			name:    "rendered skill template round-trip",
			content: strings.ReplaceAll(strings.ReplaceAll(skillTemplate, "{{ASPROF_PATH}}", "/custom/asprof"), "{{AP_QUERY_PATH}}", "/usr/bin/ap-query"),
			want:    "/custom/asprof",
		},
		{
			name: "valid rendered skill",
			content: `---
name: jfr
---
## Profiling

- CPU profiling: ` + "`/opt/async-profiler/bin/asprof -d 30 -o jfr -f profile.jfr <pid>`" + `
- Wall-clock:    ` + "`/opt/async-profiler/bin/asprof -d 30 -e wall -o jfr -f profile.jfr <pid>`" + `
`,
			want: "/opt/async-profiler/bin/asprof",
		},
		{
			name: "path with spaces",
			content: `---
name: jfr
---
- CPU profiling: ` + "`/home/user/my tools/asprof -d 30 -o jfr -f profile.jfr <pid>`" + `
`,
			want: "/home/user/my tools/asprof",
		},
		{
			name:    "no asprof lines",
			content: "---\nname: jfr\n---\nSome content without profiling commands.\n",
			want:    "",
		},
		{
			name:    "empty string",
			content: "",
			want:    "",
		},
		{
			name:    "garbage content",
			content: "random garbage\nno backticks here\njust text\n",
			want:    "",
		},
		{
			name:    "backtick but not asprof pattern",
			content: "use `ap-query hot profile.jfr` to see hot methods\n",
			want:    "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := extractAsprofFromSkill(tt.content)
			if got != tt.want {
				t.Errorf("extractAsprofFromSkill() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestUpdateInstalledSkillsNoSkills(t *testing.T) {
	t.Parallel()
	loc := asprofLocator{homeDir: t.TempDir()}
	// Should not panic or error when no skills exist
	updateInstalledSkills(context.Background(), discardIO(), "/nonexistent/ap-query", loc)
}

func TestUpdateInstalledSkillsStaleAsprofFallsBack(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake not portable to Windows")
	}

	tmpHome := t.TempDir()
	// The fallback must come from ~/.ap-query/bin, not from an asprof the host happens to have.
	loc := asprofLocator{
		homeDir:  tmpHome,
		lookPath: func(string) (string, error) { return "", exec.ErrNotFound },
	}

	// Install a SKILL.md with a stale (nonexistent) asprof path.
	dir := skillDir("claude", tmpHome, false)
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	stalePath := "/no/such/stale/asprof"
	content := "---\nname: jfr\n---\n- CPU profiling: `" + stalePath + " -d 30 -o jfr -f profile.jfr <pid>`\n"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	// Place a discoverable asprof in ~/.ap-query/bin (a search dir for asprofLocator).
	binDir := filepath.Join(tmpHome, ".ap-query", "bin")
	if err := os.MkdirAll(binDir, 0755); err != nil {
		t.Fatal(err)
	}
	realAsprof := filepath.Join(binDir, "asprof")
	if err := os.WriteFile(realAsprof, []byte("#!/bin/sh\n"), 0755); err != nil {
		t.Fatal(err)
	}

	// Create a fake ap-query binary that logs its arguments.
	argsFile := filepath.Join(tmpHome, "args.log")
	fakeExec := filepath.Join(tmpHome, "fake-ap-query")
	script := "#!/bin/sh\necho \"$@\" >> " + argsFile + "\n"
	if err := os.WriteFile(fakeExec, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}

	updateInstalledSkills(context.Background(), discardIO(), fakeExec, loc)

	// Verify the fake binary was called with the fallback path, not the stale one.
	data, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatalf("fake binary was not called: %v", err)
	}
	args := string(data)
	if strings.Contains(args, stalePath) {
		t.Errorf("stale path %q should not have been passed, got: %s", stalePath, args)
	}
	if !strings.Contains(args, realAsprof) {
		t.Errorf("expected fallback path %q in args, got: %s", realAsprof, args)
	}
}

func TestUpdateAndInitReturnErrors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	if err := cmdUpdate(ctx, discardIO(), "dev", false, nil); err == nil || !strings.Contains(err.Error(), "dev build") {
		t.Fatalf("expected dev build error from cmdUpdate, got %v", err)
	}

	out := captureAppOut(func(io appIO) {
		mustNoErr(t, cmdUpdate(ctx, io, "0.22", true, func(context.Context, string, time.Duration) (string, error) {
			return "v0.22", nil
		}))
	})
	if !strings.Contains(out, "already the latest version") {
		t.Errorf("expected already-latest message, got %q", out)
	}

	if err := cmdInit(ctx, discardIO(), initOpts{asprof: "/nonexistent/asprof"}); err == nil || !strings.Contains(err.Error(), "asprof not found") {
		t.Fatalf("expected error for missing --asprof, got %v", err)
	}
}

func TestHTTPDownloadsHonorCancelledContext(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := fetchLatestReleaseTag(ctx, "jerrinot/ap-query", time.Second); err == nil {
		t.Fatal("expected error for cancelled context in fetchLatestReleaseTag")
	}
	if _, err := downloadAndVerify(ctx, "https://example.invalid/file", "deadbeef", &http.Client{Timeout: time.Second}); err == nil {
		t.Fatal("expected error for cancelled context in downloadAndVerify")
	}
}

func TestCmdInitWithInjectedLocatorAndFetcher(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	home := t.TempDir()
	binDir := filepath.Join(home, ".ap-query", "bin")
	mustNoErr(t, os.MkdirAll(binDir, 0755))
	fakeAsprof := filepath.Join(binDir, "asprof")
	mustNoErr(t, os.WriteFile(fakeAsprof, []byte("#!/bin/sh\n"), 0755))

	loc := asprofLocator{
		homeDir:  home,
		lookPath: func(string) (string, error) { return "", exec.ErrNotFound },
	}
	out := captureAppOut(func(io appIO) {
		mustNoErr(t, cmdInit(ctx, io, initOpts{stdout: true, locator: &loc}))
	})
	if !strings.Contains(out, "<!-- ap-query: asprof="+fakeAsprof+" -->") {
		t.Errorf("expected injected asprof path in stdout skill, got:\n%s", out)
	}

	emptyLoc := asprofLocator{
		homeDir:  t.TempDir(),
		lookPath: func(string) (string, error) { return "", exec.ErrNotFound },
	}
	err := cmdInit(ctx, discardIO(), initOpts{
		stdout:  true,
		locator: &emptyLoc,
		fetchTag: func(context.Context, string, time.Duration) (string, error) {
			return "", context.Canceled
		},
	})
	if err == nil || !strings.Contains(err.Error(), "cannot check latest async-profiler version") {
		t.Fatalf("expected download error from injected fetchTag, got %v", err)
	}
}
