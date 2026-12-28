// ap-query: analyze profiling recordings (JFR, pprof, or collapsed text).
//
// Usage:
//
//	ap-query <command> [flags] <file>
//
// The input format is detected from the content, whatever the file is called.
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

var version = "dev"

// appIO carries the standard streams for a CLI invocation so commands never
// couple directly to global os.Stdin/os.Stdout/os.Stderr.
type appIO struct {
	in  io.Reader
	out io.Writer
	err io.Writer
}

func stdIO() appIO {
	return appIO{in: os.Stdin, out: os.Stdout, err: os.Stderr}
}

func (a appIO) withDefaults() appIO {
	if a.in == nil {
		a.in = strings.NewReader("")
	}
	if a.out == nil {
		a.out = io.Discard
	}
	if a.err == nil {
		a.err = io.Discard
	}
	return a
}

// exitError lets subcommands request a specific exit status (e.g. script fail=1, error=2)
// without calling os.Exit directly.
type exitError struct {
	code int
	msg  string // empty when stderr was already written
}

func (e *exitError) Error() string { return e.msg }

// ---------------------------------------------------------------------------
// Shared flag helpers
// ---------------------------------------------------------------------------

type scopeFlags struct {
	thread       string
	from         string
	to           string
	span         string
	spanMin      string
	operation    string
	operationMin string
}

type sharedFlags struct {
	scopeFlags
	during    string
	duringMin string
	where     []string
	event     string
	noIdle    bool
}

func (s *sharedFlags) register(cmd *cobra.Command) {
	cmd.Flags().StringVarP(&s.event, "event", "e", "", "Event type: cpu, wall, alloc, lock, or hardware counter name (default: cpu)")
	cmd.Flags().BoolVar(&s.noIdle, "no-idle", false, "Remove idle leaf frames")
	cmd.Flags().StringVar(&s.during, "during", "", "Keep samples on the emitting thread during TYPE (uses dur_ns, JFR only)")
	cmd.Flags().StringVar(&s.duringMin, "during-min", "", "Minimum duration for --during, e.g. 10ms")
	cmd.Flags().StringArrayVar(&s.where, "where", nil, "Require a key=value field on --during events (repeatable)")
	s.scopeFlags.register(cmd)
}

func (s *scopeFlags) register(cmd *cobra.Command) {
	cmd.Flags().StringVarP(&s.thread, "thread", "t", "", "Filter to threads matching substring")
	cmd.Flags().StringVar(&s.from, "from", "", "Start of time window (JFR only)")
	cmd.Flags().StringVar(&s.to, "to", "", "End of time window (JFR only)")
	cmd.Flags().StringVar(&s.span, "span", "", "Match spans by whole-tag regular expression (JFR only)")
	cmd.Flags().StringVar(&s.spanMin, "span-min", "", "Minimum duration of each individual span, e.g. 500ms (JFR only)")
	cmd.Flags().Func("operation", "Select tasks across threads by completion `TYPE` (questdb.query or questdb.wal.txn, JFR only)", nonEmptyValue(&s.operation))
	cmd.Flags().Func("operation-min", "Minimum `DURATION` of the whole operation, e.g. 100ms (query elapsed_ns or WAL dur_ns)", nonEmptyValue(&s.operationMin))
}

func nonEmptyValue(dst *string) func(string) error {
	return func(value string) error {
		if value == "" {
			return errors.New("must not be empty")
		}
		*dst = value
		return nil
	}
}

// parseScope builds the selection shared by sample and user-event commands.
func (s *scopeFlags) parseScope(path string) (profileRequest, error) {
	req := profileRequest{path: path}
	window, err := parseDurationWindow("--from", s.from, "--to", s.to)
	if err != nil {
		return req, err
	}
	if window.specified {
		req.window = &window
	}
	if req.spanFilter, err = parseSpanFilter(s.span, s.spanMin); err != nil {
		return req, err
	}
	req.operation, err = parseOperation(s.operation, s.operationMin)
	return req, err
}

func (s *sharedFlags) toRequest(path string) (profileRequest, error) {
	req, err := s.parseScope(path)
	if err != nil {
		return req, err
	}
	req.event, req.scope = s.event, s.scopeArgs()
	if req.during, err = parseDuring(s.during, s.duringMin, s.where); err != nil {
		return req, err
	}
	switch {
	case s.operation != "":
		req.requireJFR = "--operation requires a JFR file"
	case req.spanFilter != nil:
		req.requireJFR = "--span/--span-min require a JFR file (spans are async-profiler JFR events)"
	case req.during != nil:
		req.requireJFR = "--during requires a JFR file"
	case req.window != nil:
		req.requireJFR = "--from/--to require a JFR file (pprof and collapsed text have no per-sample timestamps)"
	}
	return req, nil
}

// scopeArgs renders the flags that restrict which samples are loaded.
func (s *sharedFlags) scopeArgs() string {
	var args []string
	add := func(flag, value string) {
		if value != "" {
			args = append(args, flag+" "+quoteArg(value))
		}
	}
	add("--from", s.from)
	add("--to", s.to)
	add("--span", s.span)
	add("--span-min", s.spanMin)
	add("--operation", s.operation)
	add("--operation-min", s.operationMin)
	add("--during", s.during)
	add("--during-min", s.duringMin)
	for _, term := range s.where {
		add("--where", term)
	}
	return strings.Join(args, " ")
}

// quoteArg quotes a flag value if it would be ambiguous in a message.
func quoteArg(value string) string {
	if strings.ContainsAny(value, " \t\n\"'") {
		return strconv.Quote(value)
	}
	return value
}

// load loads the samples that the flags select, reporting the selection on
// stderr.
func (s *sharedFlags) load(ioStreams appIO, path string) (*sampleSet, error) {
	req, err := s.toRequest(path)
	if err != nil {
		return nil, err
	}
	lp, err := loadProfile(ioStreams, req)
	if err != nil {
		return nil, err
	}
	samples := applyStackFilters(ioStreams.err, lp.samples, s.thread, s.noIdle, "")
	printEventSelectionForSingle(ioStreams.err, lp.eventType, lp.eventReason, lp.rec.scopedEventCounts())
	reportSpans(ioStreams.err, s.span, s.spanMin)
	reportWindow(ioStreams.err, lp.window)
	reportWallIdleHint(ioStreams.err, samples.stacks(), lp.eventType, s.noIdle)
	return samples, nil
}

// show loads the selected samples and passes their stacks to render. Without
// samples it prints the reason instead.
func (s *sharedFlags) show(ioStreams appIO, path string, render func(*stackFile) error) error {
	samples, err := s.load(ioStreams, path)
	if err != nil {
		return err
	}
	if samples.empty() {
		fmt.Fprintln(ioStreams.out, samples.noSamples())
		return nil
	}
	return render(samples.stacks())
}

// ---------------------------------------------------------------------------
// Root command and main
// ---------------------------------------------------------------------------

func newRootCmd(ioStreams appIO) *cobra.Command {
	ioStreams = ioStreams.withDefaults()
	root := &cobra.Command{
		Use:     "ap-query <command> [flags] <file>",
		Short:   "Analyze profiling data (JFR, pprof, or collapsed text)",
		Version: version,
		Long: `ap-query: analyze profiling data (JFR, pprof, or collapsed text)

Input formats, detected from the content (gzip is fine, file names don't matter):
  JFR              full feature set, needs a file path
  pprof            no timeline/--from/--to/--span/--during/--operation
  collapsed text   one "frame;frame count" per line; no event types
  -                stdin: pprof or collapsed text

Exit codes: 0 = done, also if no sample matched (output starts with "no samples:"
and names the filter); 1 = error or failed --assert-below; script: see script --help.

Examples:
  ap-query events profile.jfr
  ap-query info profile.jfr
  ap-query user-events profile.jfr
  ap-query queries profile.jfr --min 100ms
  ap-query queries profile.jfr --id 321 --context
  ap-query queries profile.jfr --id 321 --vs-id 318
  ap-query hot profile.jfr --during demo.write --during-min 100ms
  ap-query hot profile.jfr --operation questdb.query --operation-min 100ms
  ap-query hot profile.jfr --event cpu --top 20
  ap-query hot cpu.pb.gz
  ap-query timeline profile.jfr
  ap-query timeline profile.jfr --compare cpu,wall --thread worker
  ap-query hot profile.jfr --from 5s --to 10s
  ap-query tree profile.jfr -m HashMap.resize --depth 6
  ap-query diff before.jfr after.pb.gz --min-delta 0.5
  ap-query diff profile.jfr --from 55s --to 1m05s --vs-from 2m45s --vs-to 3m10s
  ap-query collapse profile.jfr --event wall | ap-query hot -
  echo "A;B;C 10" | ap-query hot -

Run 'ap-query <command> --help' for command-specific help.`,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.Help()
			return fmt.Errorf("no command specified")
		},
	}
	root.SetIn(ioStreams.in)
	root.SetOut(ioStreams.out)
	root.SetErr(ioStreams.err)
	root.AddCommand(
		newHotCmd(ioStreams),
		newTreeCmd(ioStreams),
		newTraceCmd(ioStreams),
		newCallersCmd(ioStreams),
		newThreadsCmd(ioStreams),
		newSpansCmd(ioStreams),
		newFilterCmd(ioStreams),
		newCollapseCmd(ioStreams),
		newLinesCmd(ioStreams),
		newTimelineCmd(ioStreams),
		newInfoCmd(ioStreams),
		newDiffCmd(ioStreams),
		newEventsCmd(ioStreams),
		newUserEventsCmd(ioStreams),
		newQueriesCmd(ioStreams),
		newScriptCmd(ioStreams),
		newInitCmd(ioStreams),
		newUpdateCmd(ioStreams),
		newVersionCmd(ioStreams),
	)
	return root
}

func runCLI(args []string, ioStreams appIO) int {
	return runCLIContext(context.Background(), args, ioStreams)
}

func runCLIContext(ctx context.Context, args []string, ioStreams appIO) int {
	ioStreams = ioStreams.withDefaults()
	root := newRootCmd(ioStreams)
	root.SetArgs(args)
	if err := root.ExecuteContext(ctx); err != nil {
		var ee *exitError
		if errors.As(err, &ee) {
			if ee.msg != "" {
				fmt.Fprintf(ioStreams.err, "error: %s\n", ee.msg)
			}
			return ee.code
		}
		fmt.Fprintf(ioStreams.err, "error: %v\n", err)
		return 1
	}
	return 0
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if code := runCLIContext(ctx, os.Args[1:], stdIO()); code != 0 {
		os.Exit(code)
	}
}

// ---------------------------------------------------------------------------
// update and version commands
// ---------------------------------------------------------------------------

type releaseFetcher func(ctx context.Context, repo string, timeout time.Duration) (string, error)

func newVersionCmd(ioStreams appIO) *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print version and check for updates",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, args []string) {
			printVersion(cmd.Context(), ioStreams.out, version, fetchLatestReleaseTag)
		},
	}
}

func newUpdateCmd(ioStreams appIO) *cobra.Command {
	var force bool
	cmd := &cobra.Command{
		Use:   "update",
		Short: "Download and install the latest release",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return cmdUpdate(cmd.Context(), ioStreams, version, force, fetchLatestReleaseTag)
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "Force update even for dev/go-install builds")
	return cmd
}

func resolveSelfExecutable() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("cannot determine executable path: %w", err)
	}
	resolved, err := filepath.EvalSymlinks(exe)
	if err != nil {
		return "", fmt.Errorf("cannot resolve executable path: %w", err)
	}
	return resolved, nil
}

func fetchLatestReleaseTag(ctx context.Context, repo string, timeout time.Duration) (string, error) {
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, "https://api.github.com/repos/"+repo+"/releases/latest", nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GitHub API returned HTTP %d", resp.StatusCode)
	}
	var release struct {
		TagName string `json:"tag_name"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&release); err != nil {
		return "", err
	}
	if release.TagName == "" {
		return "", fmt.Errorf("empty tag in GitHub response")
	}
	return release.TagName, nil
}

func printVersion(ctx context.Context, w io.Writer, curVersion string, fetchTag releaseFetcher) {
	if fetchTag == nil {
		fetchTag = fetchLatestReleaseTag
	}
	fmt.Fprintf(w, "ap-query version %s\n", curVersion)
	latest, _ := fetchTag(ctx, "jerrinot/ap-query", 3*time.Second)
	if latest != "" && latest != curVersion && latest != "v"+curVersion {
		fmt.Fprintf(w, "A newer version is available: %s\n", latest)
		fmt.Fprintf(w, "  https://github.com/jerrinot/ap-query/releases/latest\n")
	}
}

func cmdUpdate(ctx context.Context, ioStreams appIO, curVersion string, force bool, fetchTag releaseFetcher) error {
	ioStreams = ioStreams.withDefaults()
	if fetchTag == nil {
		fetchTag = fetchLatestReleaseTag
	}
	if curVersion == "dev" && !force {
		return fmt.Errorf("cannot self-update a dev build; use 'go install' or download a release binary")
	}

	execPath, err := resolveSelfExecutable()
	if err != nil {
		return err
	}

	if isGoInstall(execPath) && !force {
		fmt.Fprintln(ioStreams.err, "It looks like ap-query was installed via 'go install'.")
		fmt.Fprintln(ioStreams.err, "Please update with:  go install github.com/jerrinot/ap-query@latest")
		return nil
	}

	latest, err := fetchTag(ctx, "jerrinot/ap-query", 3*time.Second)
	if err != nil {
		return fmt.Errorf("could not check latest version: %w", err)
	}
	if latest == "" {
		return fmt.Errorf("could not check latest version (empty tag)")
	}

	if strings.TrimPrefix(curVersion, "v") == strings.TrimPrefix(latest, "v") {
		fmt.Fprintf(ioStreams.out, "ap-query %s is already the latest version.\n", curVersion)
		return nil
	}

	fmt.Fprintf(ioStreams.out, "Updating ap-query %s → %s ...\n", curVersion, latest)

	client := &http.Client{Timeout: 30 * time.Second}

	checksumsURL := downloadURL(latest, "checksums.txt")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, checksumsURL, nil)
	if err != nil {
		return fmt.Errorf("downloading checksums: %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("downloading checksums: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("downloading checksums: HTTP %d", resp.StatusCode)
	}
	checksums, err := parseChecksums(resp.Body)
	if err != nil {
		return fmt.Errorf("parsing checksums: %w", err)
	}

	archive := archiveName()
	expectedHash, ok := checksums[archive]
	if !ok {
		return fmt.Errorf("no checksum found for %s", archive)
	}

	archiveData, err := downloadAndVerify(ctx, downloadURL(latest, archive), expectedHash, client)
	if err != nil {
		return err
	}

	binaryData, err := extractBinary(archiveData)
	if err != nil {
		return err
	}

	if err := replaceBinary(execPath, binaryData); err != nil {
		return err
	}

	fmt.Fprintf(ioStreams.out, "Successfully updated to ap-query %s\n", latest)
	updateInstalledSkills(ctx, ioStreams, execPath, defaultAsprofLocator())
	return nil
}

func isGoInstall(execPath string) bool {
	dir := filepath.Dir(execPath)

	if gobin := os.Getenv("GOBIN"); gobin != "" && dir == gobin {
		return true
	}

	gopath := os.Getenv("GOPATH")
	if gopath == "" {
		home, err := os.UserHomeDir()
		if err == nil {
			gopath = filepath.Join(home, "go")
		}
	}
	if gopath != "" && dir == filepath.Join(gopath, "bin") {
		return true
	}

	goroot := runtime.GOROOT()
	if goroot != "" && dir == filepath.Join(goroot, "bin") {
		return true
	}
	return false
}

func archiveName() string {
	return fmt.Sprintf("ap-query_%s_%s.tar.gz", runtime.GOOS, runtime.GOARCH)
}

func downloadURL(tag, filename string) string {
	return fmt.Sprintf("https://github.com/jerrinot/ap-query/releases/download/%s/%s", tag, filename)
}

func parseChecksums(r io.Reader) (map[string]string, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	result := make(map[string]string)
	for line := range strings.Lines(string(data)) {
		parts := strings.Fields(line)
		if len(parts) != 2 {
			continue
		}
		result[parts[1]] = parts[0]
	}
	if len(result) == 0 {
		return nil, fmt.Errorf("no checksums found")
	}
	return result, nil
}

func downloadAndVerify(ctx context.Context, url, expectedHash string, client *http.Client) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("downloading %s: %w", url, err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("downloading %s: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("downloading %s: HTTP %d", url, resp.StatusCode)
	}

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("reading response: %w", err)
	}

	h := sha256.Sum256(data)
	actual := hex.EncodeToString(h[:])
	if actual != expectedHash {
		return nil, fmt.Errorf("checksum mismatch: expected %s, got %s", expectedHash, actual)
	}
	return data, nil
}

func extractBinary(archiveData []byte) ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(archiveData))
	if err != nil {
		return nil, fmt.Errorf("decompressing archive: %w", err)
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("reading tar: %w", err)
		}
		if filepath.Base(hdr.Name) == "ap-query" && hdr.Typeflag == tar.TypeReg {
			data, err := io.ReadAll(tr)
			if err != nil {
				return nil, fmt.Errorf("extracting binary: %w", err)
			}
			return data, nil
		}
	}
	return nil, fmt.Errorf("ap-query binary not found in archive")
}

func replaceBinary(execPath string, newBinary []byte) error {
	dir := filepath.Dir(execPath)

	info, err := os.Stat(execPath)
	if err != nil {
		return fmt.Errorf("stat %s: %w", execPath, err)
	}
	mode := info.Mode().Perm()

	// Write to temp file in same directory (required for atomic rename).
	tmp, err := os.CreateTemp(dir, "ap-query-update-*")
	if err != nil {
		return fmt.Errorf("creating temp file: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)

	if _, err := tmp.Write(newBinary); err != nil {
		tmp.Close()
		return fmt.Errorf("writing temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("closing temp file: %w", err)
	}

	if err := os.Chmod(tmpPath, mode); err != nil {
		return fmt.Errorf("setting permissions: %w", err)
	}

	if err := os.Rename(tmpPath, execPath); err != nil {
		return fmt.Errorf("replacing binary: %w", err)
	}
	return nil
}
