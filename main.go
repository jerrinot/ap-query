// ap-query: analyze profiling recordings (JFR, pprof, or collapsed text).
//
// Usage:
//
//	ap-query <command> [flags] <file>
//
// Input: .jfr/.jfr.gz → JFR binary; .pb.gz/.pb/.pprof → pprof protobuf;
// all other files → collapsed text; stdin (-) → auto-detect (binary = pprof, text = collapsed).
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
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
// Shared preprocessing
// ---------------------------------------------------------------------------

type profileContext struct {
	sf            *stackFile
	parsed        *parsedProfile // nil for collapsed input
	hasMetadata   bool
	eventType     string
	eventCounts   map[string]int
	fromNanos     int64
	toNanos       int64
	spanNanos     int64
	stacksByEvent map[string]*stackFile // populated only when needCrossEvent is set
}

type preprocessOpts struct {
	during              string
	duringMin           string
	where               []string
	overlays            []string
	eventFlag           string
	thread              string
	fromStr             string
	toStr               string
	noIdle              bool
	spanTag             string // --span: keep samples inside spans whose tag matches this regex
	spanMin             string // --span-min: ... and that lasted at least this long
	collectSpans        bool   // the command needs parsed.spans
	countUsers          bool   // collect user event counts (info)
	needTimed           bool   // force per-sample timestamp collection (timeline, spans)
	needCrossEvent      bool   // populate stacksByEvent for CPU vs WALL summary (info)
	skipStackFilters    bool   // command filters timedEvents itself (timeline, spans)
	quietEventSelection bool   // suppress stderr event-selection banner (info, timeline)
	quietWindow         bool   // suppress stderr window/span banners (timeline)
	requireJFRMsg       string // non-empty rejects non-JFR input with this error message
	path                string
}

func preprocessProfile(ioStreams appIO, opts preprocessOpts) (*profileContext, error) {
	ioStreams = ioStreams.withDefaults()
	eventExplicit := opts.eventFlag != ""
	eventType := opts.eventFlag
	if eventType == "" {
		eventType = "cpu"
	}
	if !isKnownEventType(eventType) {
		format := detectFormat(opts.path)
		if format == formatCollapsed && opts.path != "-" {
			return nil, fmt.Errorf("unknown event type %q (valid: %s)", eventType, validEventTypesString())
		}
	}

	window, err := parseDurationWindow("--from", opts.fromStr, "--to", opts.toStr)
	if err != nil {
		return nil, err
	}
	fromNanos := window.fromNanos
	toNanos := window.toNanos
	needTimed := window.specified || opts.needTimed || opts.collectSpans

	spanFilter, err := parseSpanFilter(opts.spanTag, opts.spanMin)
	if err != nil {
		return nil, err
	}
	if spanFilter != nil {
		if detectFormat(opts.path) != formatJFR {
			return nil, fmt.Errorf("--span/--span-min require a JFR file (spans are async-profiler JFR events)")
		}
		needTimed = true
	}
	during, err := parseDuring(opts.during, opts.duringMin, opts.where)
	if err != nil {
		return nil, err
	}
	if during != nil {
		if detectFormat(opts.path) != formatJFR {
			return nil, fmt.Errorf("--during requires a JFR file")
		}
		needTimed = true
	}

	path := opts.path
	format := detectFormat(path)

	if opts.requireJFRMsg != "" && format != formatJFR {
		return nil, errors.New(opts.requireJFRMsg)
	}

	if needTimed && format != formatJFR {
		fmt.Fprintln(ioStreams.err, "warning: --from/--to ignored for non-JFR input (no timestamps)")
		needTimed = false
		fromNanos = -1
		toNanos = -1
	}

	var sf *stackFile
	var parsed *parsedProfile
	hasMetadata := false
	var eventCounts map[string]int
	eventReason := eventReasonUnknown

	eventsToParse := allEventTypes()
	if eventExplicit {
		eventsToParse = singleEventType(eventType)
	}

	switch format {
	case formatJFR:
		po := parseOpts{
			warnLargeCount: true,
			spanFilter:     spanFilter,
			collectSpans:   opts.collectSpans,
			during:         during,
			countUsers:     opts.countUsers,
			userTypes:      opts.overlays,
			errOut:         ioStreams.err,
		}
		if needTimed {
			po.collectTimestamps = true
			po.window = &durationWindow{fromNanos: fromNanos, toNanos: toNanos}
		}
		parsed, err = parseJFRData(path, eventsToParse, po)
		if err != nil {
			return nil, err
		}

		if spanFilter != nil && !parsed.spanEventSeen {
			fmt.Fprintln(ioStreams.err, "warning: recording has no profiler.Span events (needs async-profiler 4.5+ and an instrumented application); result will be empty")
		}
		if fromNanos >= 0 && parsed.spanNanos > 0 && fromNanos >= parsed.spanNanos {
			fmt.Fprintf(ioStreams.err, "warning: --from %s is beyond recording duration (%s); result will be empty\n",
				opts.fromStr, formatDuration(parsed.spanNanos))
			fromNanos = parsed.spanNanos
		}
		if toNanos >= 0 && parsed.spanNanos > 0 && toNanos > parsed.spanNanos {
			toNanos = parsed.spanNanos
		}
	case formatPprof:
		parsed, err = parsePprofData(path, eventsToParse)
		if err != nil {
			return nil, err
		}
	default:
		if path == "-" {
			res, err := parseStdin(ioStreams.in, eventsToParse)
			if err != nil {
				return nil, err
			}
			parsed = res.parsed
			sf = res.sf
		} else {
			sf, hasMetadata, err = openInput(path, eventType)
			if err != nil {
				return nil, err
			}
		}
	}

	if parsed != nil {
		hasMetadata = true
		if needTimed && parsed.timedEvents != nil {
			eventCounts = eventCountsFromTimedEvents(parsed.timedEvents)
		} else {
			eventCounts = parsed.eventCounts
		}
		eventType, eventReason = resolveEventType(eventType, eventExplicit, eventCounts)
		sf = parsed.stacksByEvent[eventType]
		if sf == nil {
			sf = &stackFile{}
		}
	}

	// Post-parse validation: reject explicitly-requested unknown events.
	// Check unfiltered metadata counts (parsed.eventCounts) so --from/--to
	// windows don't cause false rejections.
	if eventExplicit && !isKnownEventType(opts.eventFlag) {
		validationCounts := eventCounts
		if parsed != nil {
			validationCounts = parsed.eventCounts
		}
		if validationCounts == nil {
			return nil, fmt.Errorf("unknown event type %q (valid: %s)", eventType, validEventTypesString())
		}
		if validationCounts[eventType] == 0 {
			return nil, eventNotFoundError(eventType, validationCounts, "no events in file")
		}
	}

	if opts.thread != "" && !opts.skipStackFilters {
		totalBefore := sf.totalSamples
		sf = sf.filterByThread(opts.thread)
		if totalBefore > 0 {
			fmt.Fprintf(ioStreams.err, "Thread filter: %s — %d/%d samples (%.1f%%)\n",
				opts.thread, sf.totalSamples, totalBefore, pctOf(sf.totalSamples, totalBefore))
		}
	}

	if opts.noIdle && !opts.skipStackFilters {
		totalBefore := sf.totalSamples
		sf = sf.filterIdle()
		if totalBefore > 0 {
			fmt.Fprintf(ioStreams.err, "Idle filter: %d/%d samples remain (%.1f%% idle removed)\n",
				sf.totalSamples, totalBefore, pctOf(totalBefore-sf.totalSamples, totalBefore))
		}
	}

	if hasMetadata && !opts.quietEventSelection {
		printEventSelectionForSingle(ioStreams.err, eventType, eventReason, eventCounts)
	}

	if spanFilter != nil && !opts.quietWindow {
		switch {
		case opts.spanTag != "" && opts.spanMin != "":
			fmt.Fprintf(ioStreams.err, "Spans: tag %s, at least %s\n", opts.spanTag, opts.spanMin)
		case opts.spanTag != "":
			fmt.Fprintf(ioStreams.err, "Spans: tag %s\n", opts.spanTag)
		default:
			fmt.Fprintf(ioStreams.err, "Spans: at least %s\n", opts.spanMin)
		}
	}

	if needTimed && !opts.quietWindow {
		if fromNanos >= 0 && toNanos >= 0 {
			fmt.Fprintf(ioStreams.err, "Window: %s to %s\n", formatDuration(fromNanos), formatDuration(toNanos))
		} else if fromNanos >= 0 {
			fmt.Fprintf(ioStreams.err, "Window: %s to end\n", formatDuration(fromNanos))
		} else if toNanos >= 0 {
			fmt.Fprintf(ioStreams.err, "Window: start to %s\n", formatDuration(toNanos))
		}
	}

	if eventType == "wall" && !opts.noIdle && !opts.skipStackFilters {
		idleCount := 0
		for i := range sf.stacks {
			st := &sf.stacks[i]
			if len(st.frames) > 0 && isIdleLeaf(st.frames[len(st.frames)-1]) {
				idleCount += st.count
			}
		}
		if sf.totalSamples > 0 && float64(idleCount)/float64(sf.totalSamples) > 0.5 {
			fmt.Fprintf(ioStreams.err,
				"Hint: %.0f%% of samples have idle leaf frames; consider --no-idle\n",
				pctOf(idleCount, sf.totalSamples))
		}
	}

	var stacksByEvent map[string]*stackFile
	if opts.needCrossEvent && parsed != nil && opts.thread == "" {
		stacksByEvent = parsed.stacksByEvent
		if opts.noIdle && stacksByEvent != nil {
			filtered := make(map[string]*stackFile, len(stacksByEvent))
			for k, v := range stacksByEvent {
				filtered[k] = v.filterIdle()
			}
			stacksByEvent = filtered
		}
	}

	var spanNanos int64
	if parsed != nil {
		spanNanos = parsed.spanNanos
	}

	return &profileContext{
		sf:            sf,
		parsed:        parsed,
		hasMetadata:   hasMetadata,
		eventType:     eventType,
		eventCounts:   eventCounts,
		fromNanos:     fromNanos,
		toNanos:       toNanos,
		spanNanos:     spanNanos,
		stacksByEvent: stacksByEvent,
	}, nil
}

// ---------------------------------------------------------------------------
// Shared flag helpers
// ---------------------------------------------------------------------------

type scopeFlags struct {
	thread  string
	from    string
	to      string
	span    string
	spanMin string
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
	cmd.Flags().StringVar(&s.spanMin, "span-min", "", "Match spans of at least this duration, e.g. 500ms (JFR only)")
}

func (s *sharedFlags) toOpts(path string) preprocessOpts {
	return preprocessOpts{
		eventFlag: s.event,
		during:    s.during,
		duringMin: s.duringMin,
		where:     s.where,
		thread:    s.thread,
		fromStr:   s.from,
		toStr:     s.to,
		noIdle:    s.noIdle,
		spanTag:   s.span,
		spanMin:   s.spanMin,
		path:      path,
	}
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

Input auto-detection:
  .jfr / .jfr.gz           ->  JFR binary (full feature set)
  .pb.gz / .pb / .pprof    ->  pprof protobuf (no timeline/--from/--to)
  everything else           ->  collapsed-stack text (one "frames count" per line)
  -  (stdin)                ->  auto-detect: binary = pprof, text = collapsed

Examples:
  ap-query info profile.jfr
  ap-query user-events profile.jfr
  ap-query hot profile.jfr --during demo.write --during-min 100ms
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
		newScriptCmd(ioStreams),
		newInitCmd(ioStreams),
		newUpdateCmd(ioStreams),
		newVersionCmd(ioStreams),
	)
	return root
}

func runCLI(args []string, ioStreams appIO) int {
	ioStreams = ioStreams.withDefaults()
	root := newRootCmd(ioStreams)
	root.SetArgs(args)
	if err := root.Execute(); err != nil {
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
	if code := runCLI(os.Args[1:], stdIO()); code != 0 {
		os.Exit(code)
	}
}

// ---------------------------------------------------------------------------
// update and version commands
// ---------------------------------------------------------------------------

func newVersionCmd(ioStreams appIO) *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print version and check for updates",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, args []string) {
			printVersion(ioStreams.out)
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
			return cmdUpdate(ioStreams, force)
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

func fetchLatestReleaseTag(repo string, timeout time.Duration) (string, error) {
	client := &http.Client{Timeout: timeout}
	resp, err := client.Get("https://api.github.com/repos/" + repo + "/releases/latest")
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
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

var latestReleaseTag = fetchLatestReleaseTag

func printVersion(w io.Writer) {
	fmt.Fprintf(w, "ap-query version %s\n", version)
	latest, _ := latestReleaseTag("jerrinot/ap-query", 3*time.Second)
	if latest != "" && latest != version && latest != "v"+version {
		fmt.Fprintf(w, "A newer version is available: %s\n", latest)
		fmt.Fprintf(w, "  https://github.com/jerrinot/ap-query/releases/latest\n")
	}
}

func cmdUpdate(ioStreams appIO, force bool) error {
	ioStreams = ioStreams.withDefaults()
	if version == "dev" && !force {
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

	latest, err := latestReleaseTag("jerrinot/ap-query", 3*time.Second)
	if err != nil || latest == "" {
		return fmt.Errorf("could not check latest version (network error?)")
	}

	if strings.TrimPrefix(version, "v") == strings.TrimPrefix(latest, "v") {
		fmt.Fprintf(ioStreams.out, "ap-query %s is already the latest version.\n", version)
		return nil
	}

	fmt.Fprintf(ioStreams.out, "Updating ap-query %s → %s ...\n", version, latest)

	client := &http.Client{Timeout: 30 * time.Second}

	checksumsURL := downloadURL(latest, "checksums.txt")
	resp, err := client.Get(checksumsURL)
	if err != nil {
		return fmt.Errorf("downloading checksums: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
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

	archiveData, err := downloadAndVerify(downloadURL(latest, archive), expectedHash, client)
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
	updateInstalledSkills(ioStreams, execPath)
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
	for _, line := range strings.Split(string(data), "\n") {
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

func downloadAndVerify(url, expectedHash string, client *http.Client) ([]byte, error) {
	resp, err := client.Get(url)
	if err != nil {
		return nil, fmt.Errorf("downloading %s: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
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
