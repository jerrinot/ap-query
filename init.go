package main

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	_ "embed"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

func newInitCmd(ioStreams appIO) *cobra.Command {
	var opts initOpts
	cmd := &cobra.Command{
		Use:   "init",
		Short: "Install agent skill for JFR profiling analysis",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return cmdInit(cmd.Context(), ioStreams, opts)
		},
	}
	cmd.Flags().StringVar(&opts.asprof, "asprof", "", "Path to asprof binary")
	cmd.Flags().BoolVar(&opts.force, "force", false, "Overwrite existing skill file")
	cmd.Flags().BoolVar(&opts.project, "project", false, "Install to project directory instead of global")
	cmd.Flags().BoolVar(&opts.claude, "claude", false, "Target Claude agent")
	cmd.Flags().BoolVar(&opts.codex, "codex", false, "Target Codex agent")
	cmd.Flags().BoolVar(&opts.stdout, "stdout", false, "Print rendered skill to stdout instead of installing")
	return cmd
}

//go:embed skill_template.md
var skillTemplate string

// skillDir returns the absolute skill directory for an agent.
// Codex uses .agents for project-local installs, .codex (or $CODEX_HOME) for global.
func skillDir(agent, baseDir string, project bool) string {
	switch agent {
	case "claude":
		return filepath.Join(baseDir, ".claude", "skills", "jfr")
	case "codex":
		if project {
			return filepath.Join(baseDir, ".agents", "skills", "jfr")
		}
		base := filepath.Join(baseDir, ".codex")
		if h := os.Getenv("CODEX_HOME"); h != "" {
			base = h
		}
		return filepath.Join(base, "skills", "jfr")
	default:
		panic("unknown agent: " + agent)
	}
}

type initOpts struct {
	asprof   string
	force    bool
	project  bool
	claude   bool
	codex    bool
	stdout   bool
	locator  *asprofLocator
	fetchTag releaseFetcher
}

func cmdInit(ctx context.Context, ioStreams appIO, opts initOpts) error {
	ioStreams = ioStreams.withDefaults()
	loc := defaultAsprofLocator()
	if opts.locator != nil {
		loc = *opts.locator
	}
	fetchTag := opts.fetchTag
	if fetchTag == nil {
		fetchTag = fetchLatestReleaseTag
	}

	apQueryPath, err := resolveSelfExecutable()
	if err != nil {
		return err
	}

	// Find asprof: explicit flag > PATH/common dirs > prompt or download.
	asprofPath := opts.asprof
	if asprofPath != "" {
		asprofPath = expandPath(asprofPath)
		if _, err := os.Stat(asprofPath); err != nil {
			return fmt.Errorf("asprof not found at %s", asprofPath)
		}
	} else {
		asprofPath = loc.find()
		if asprofPath != "" {
			fmt.Fprintf(ioStreams.err, "Found asprof: %s\n", asprofPath)
		} else {
			asprofPath, err = promptOrDownloadAsprof(ctx, ioStreams, opts.stdout, loc, fetchTag)
			if err != nil {
				return err
			}
		}
	}

	content := strings.ReplaceAll(skillTemplate, "{{AP_QUERY_PATH}}", apQueryPath)
	content = strings.ReplaceAll(content, "{{ASPROF_PATH}}", asprofPath)

	if opts.stdout {
		fmt.Fprint(ioStreams.out, content)
		return nil
	}

	var baseDir string
	if opts.project {
		baseDir, err = os.Getwd()
		if err != nil {
			return fmt.Errorf("cannot determine working directory: %w", err)
		}
	} else {
		baseDir, err = loc.resolveHome()
		if err != nil {
			return fmt.Errorf("cannot determine home directory: %w", err)
		}
	}

	targets := resolveTargets(baseDir, opts.claude, opts.codex, opts.project)
	if len(targets) == 0 {
		expected := ".codex"
		if opts.project {
			expected = ".agents"
		}
		return fmt.Errorf("no agent configuration found (neither .claude nor %s exists)\n  use --claude or --codex to create one explicitly", expected)
	}

	for _, t := range targets {
		if err := writeSkill(ioStreams.err, baseDir, t, content, opts.force, opts.project); err != nil {
			return err
		}
	}

	fmt.Fprintf(ioStreams.err, "  ap-query: %s\n", apQueryPath)
	fmt.Fprintf(ioStreams.err, "  asprof:   %s\n", asprofPath)
	return nil
}

// resolveTargets decides which agent directories to install to.
// If explicit flags are set, use those (creating dirs as needed).
// Otherwise auto-detect which agent config dirs exist under baseDir.
func resolveTargets(baseDir string, claude, codex, project bool) []string {
	if claude || codex {
		var targets []string
		if claude {
			targets = append(targets, "claude")
		}
		if codex {
			targets = append(targets, "codex")
		}
		return targets
	}

	var targets []string
	for _, agent := range []string{"claude", "codex"} {
		// Config root is 2 levels above the skill dir (above skills/jfr).
		configDir := filepath.Dir(filepath.Dir(skillDir(agent, baseDir, project)))
		if _, err := os.Stat(configDir); err == nil {
			targets = append(targets, agent)
		}
	}
	return targets
}

func writeSkill(errOut io.Writer, baseDir, agent, content string, force, project bool) error {
	dir := skillDir(agent, baseDir, project)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("cannot create directory %s: %w", dir, err)
	}
	skillPath := filepath.Join(dir, "SKILL.md")
	if _, err := os.Stat(skillPath); err == nil && !force {
		return fmt.Errorf("%s already exists (use --force to overwrite)", skillPath)
	}
	if err := os.WriteFile(skillPath, []byte(content), 0644); err != nil {
		return fmt.Errorf("cannot write %s: %w", skillPath, err)
	}
	if errOut != nil {
		fmt.Fprintf(errOut, "Skill installed: %s\n", skillPath)
	}
	return nil
}

// asprofLocator discovers an installed asprof binary on PATH or in common
// system/user directories without relying on mutable package globals.
type asprofLocator struct {
	lookPath   func(string) (string, error)
	systemDirs []string
	homeDir    string // overrides os.UserHomeDir when non-empty
}

func defaultAsprofLocator() asprofLocator {
	return asprofLocator{
		lookPath: exec.LookPath,
		systemDirs: []string{
			"/opt/async-profiler/bin",
			"/opt/homebrew/bin",
			"/usr/local/bin",
		},
	}
}

func (l asprofLocator) resolveHome() (string, error) {
	if l.homeDir != "" {
		return l.homeDir, nil
	}
	return os.UserHomeDir()
}

func (l asprofLocator) find() string {
	if l.lookPath != nil {
		if p, err := l.lookPath("asprof"); err == nil {
			if abs, err := filepath.Abs(p); err == nil {
				return abs
			}
			return p
		}
	}

	for _, dir := range l.searchDirs() {
		candidate := filepath.Join(dir, "asprof")
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	return ""
}

func (l asprofLocator) searchDirs() []string {
	dirs := append([]string(nil), l.systemDirs...)
	if home, err := l.resolveHome(); err == nil {
		dirs = append(dirs,
			filepath.Join(home, ".ap-query", "bin"),
			filepath.Join(home, ".sdkman", "candidates", "java", "current", "bin"),
			filepath.Join(home, ".local", "bin"),
		)
	}
	return dirs
}

// promptOrDownloadAsprof asks the user to provide a path or download automatically.
// In non-interactive mode (stdout), it downloads directly.
func promptOrDownloadAsprof(ctx context.Context, ioStreams appIO, nonInteractive bool, loc asprofLocator, fetchTag releaseFetcher) (string, error) {
	if !nonInteractive {
		fmt.Fprintln(ioStreams.err, "asprof not found.")
		fmt.Fprintf(ioStreams.err, "Enter path to asprof, or press Enter to download automatically: ")
		scanner := bufio.NewScanner(ioStreams.in)
		if scanner.Scan() {
			if p := strings.TrimSpace(scanner.Text()); p != "" {
				p = expandPath(p)
				if _, err := os.Stat(p); err != nil {
					return "", fmt.Errorf("asprof not found at %s", p)
				}
				return p, nil
			}
		}
		fmt.Fprintln(ioStreams.err, "Downloading async-profiler...")
	} else {
		fmt.Fprintln(ioStreams.err, "asprof not found, downloading async-profiler...")
	}

	p, err := downloadAsprof(ctx, loc, fetchTag)
	if err != nil {
		return "", fmt.Errorf("%w\n  install async-profiler manually and use --asprof PATH", err)
	}
	fmt.Fprintf(ioStreams.err, "Installed asprof: %s\n", p)
	return p, nil
}

// downloadAsprof fetches the latest async-profiler release and extracts it to ~/.ap-query/.
// Returns the absolute path to the asprof binary.
func downloadAsprof(ctx context.Context, loc asprofLocator, fetchTag releaseFetcher) (string, error) {
	if fetchTag == nil {
		fetchTag = fetchLatestReleaseTag
	}
	home, err := loc.resolveHome()
	if err != nil {
		return "", fmt.Errorf("cannot determine home directory: %w", err)
	}

	tag, err := fetchTag(ctx, "async-profiler/async-profiler", 10*time.Second)
	if err != nil {
		return "", fmt.Errorf("cannot check latest async-profiler version: %w", err)
	}
	ver := strings.TrimPrefix(tag, "v")
	url, isTarGz := asprofDownloadURL(tag, ver)

	client := &http.Client{Timeout: 60 * time.Second}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", fmt.Errorf("downloading %s: %w", url, err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("downloading %s: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("downloading %s: HTTP %d", url, resp.StatusCode)
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("reading download: %w", err)
	}

	installDir := filepath.Join(home, ".ap-query")
	if isTarGz {
		err = extractTarGz(data, installDir)
	} else {
		err = extractZip(data, installDir)
	}
	if err != nil {
		return "", fmt.Errorf("extracting async-profiler: %w", err)
	}

	asprofPath := filepath.Join(installDir, "bin", "asprof")
	if _, err := os.Stat(asprofPath); err != nil {
		return "", fmt.Errorf("asprof binary not found after extraction")
	}
	return asprofPath, nil
}

// asprofDownloadURL returns the download URL and whether it's a tar.gz (vs zip).
func asprofDownloadURL(tag, ver string) (string, bool) {
	base := "https://github.com/async-profiler/async-profiler/releases/download/" + tag + "/"
	if runtime.GOOS == "darwin" {
		return base + "async-profiler-" + ver + "-macos.zip", false
	}
	arch := "x64"
	if runtime.GOARCH == "arm64" {
		arch = "arm64"
	}
	return base + "async-profiler-" + ver + "-linux-" + arch + ".tar.gz", true
}

// extractArchiveEntry flattens the top-level directory from rawName, guards against
// path traversal outside destDir, and creates a directory or regular file.
func extractArchiveEntry(destDir, rawName string, isDir bool, mode os.FileMode, content io.Reader) error {
	_, rel, ok := strings.Cut(rawName, "/")
	if !ok || rel == "" {
		return nil
	}
	target := filepath.Join(destDir, rel)
	if !strings.HasPrefix(target, filepath.Clean(destDir)+string(filepath.Separator)) {
		return nil
	}
	if isDir {
		return os.MkdirAll(target, 0755)
	}
	if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
		return err
	}
	out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, content)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

// extractTarGz extracts a tar.gz archive into destDir, flattening the top-level directory.
// e.g. async-profiler-4.3-linux-x64/bin/asprof → destDir/bin/asprof
func extractTarGz(data []byte, destDir string) error {
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return err
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := extractArchiveEntry(destDir, hdr.Name, true, 0755, nil); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := extractArchiveEntry(destDir, hdr.Name, false, os.FileMode(hdr.Mode), tr); err != nil {
				return err
			}
		}
	}
	return nil
}

// extractZip extracts a zip archive into destDir, flattening the top-level directory.
func extractZip(data []byte, destDir string) error {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return err
	}

	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			if err := extractArchiveEntry(destDir, f.Name, true, 0755, nil); err != nil {
				return err
			}
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		err = extractArchiveEntry(destDir, f.Name, false, f.Mode(), rc)
		rc.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func expandPath(p string) string {
	if strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(home, p[2:])
		}
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	return abs
}

// asprofRe is a legacy fallback for SKILL.md files rendered before the
// metadata comment was added.
var asprofRe = regexp.MustCompile("^`(.+?)\\s+-d\\s+30")

const asprofMetaPrefix = "<!-- ap-query: asprof="
const asprofMetaSuffix = " -->"

// extractAsprofFromSkill reads the embedded asprof metadata comment from a
// rendered SKILL.md, falling back to legacy command-line matching.
func extractAsprofFromSkill(content string) string {
	for line := range strings.Lines(content) {
		trimmed := strings.TrimSpace(line)
		if rest, ok := strings.CutPrefix(trimmed, asprofMetaPrefix); ok {
			if p, ok := strings.CutSuffix(rest, asprofMetaSuffix); ok {
				if p = strings.TrimSpace(p); p != "" {
					return p
				}
			}
		}
	}
	for line := range strings.Lines(content) {
		trimmed := strings.TrimSpace(line)
		idx := strings.Index(trimmed, "`")
		if idx < 0 {
			continue
		}
		if m := asprofRe.FindStringSubmatch(trimmed[idx:]); m != nil {
			return m[1]
		}
	}
	return ""
}

// updateInstalledSkills scans global skill directories for existing SKILL.md
// files and re-runs init on the new binary to regenerate them.
func updateInstalledSkills(ctx context.Context, ioStreams appIO, execPath string, loc asprofLocator) {
	ioStreams = ioStreams.withDefaults()
	home, err := loc.resolveHome()
	if err != nil {
		return
	}

	agents := []struct {
		name string
		flag string
	}{
		{"claude", "--claude"},
		{"codex", "--codex"},
	}

	for _, agent := range agents {
		dir := skillDir(agent.name, home, false)
		skillPath := filepath.Join(dir, "SKILL.md")

		data, err := os.ReadFile(skillPath)
		if err != nil {
			continue
		}
		content := string(data)
		if !strings.Contains(content, "name: jfr") {
			continue
		}

		// Try extracting asprof path from existing rendered content;
		// fall back to auto-detection if missing or stale.
		asprofPath := extractAsprofFromSkill(content)
		if asprofPath != "" {
			if _, err := os.Stat(asprofPath); err != nil {
				asprofPath = ""
			}
		}
		if asprofPath == "" {
			asprofPath = loc.find()
		}
		if asprofPath == "" {
			fmt.Fprintf(ioStreams.err, "warning: cannot determine asprof path for %s skill, skipping\n", agent.name)
			continue
		}

		cmd := exec.CommandContext(ctx, execPath, "init", "--force", agent.flag, "--asprof", asprofPath)
		cmd.Stdout = ioStreams.out
		cmd.Stderr = ioStreams.err
		if err := cmd.Run(); err != nil {
			fmt.Fprintf(ioStreams.err, "warning: failed to update %s skill: %v\n", agent.name, err)
		}
	}
}
