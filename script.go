package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"
	"go.starlark.net/starlark"
	"go.starlark.net/syntax"
)

func newScriptCmd(ioStreams appIO) *cobra.Command {
	return &cobra.Command{
		Use:                "script [flags] <file>",
		Short:              "Starlark scripting for custom analysis",
		DisableFlagParsing: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return cmdScript(cmd.Context(), ioStreams, args)
		},
	}
}

//go:embed script_help.txt
var scriptHelpText string

// scriptExitCode is returned internally by fail() to propagate exit code 1.
type scriptExitCode struct {
	code int
}

func (e *scriptExitCode) Error() string {
	return fmt.Sprintf("exit code %d", e.code)
}

func cmdScript(ctx context.Context, ioStreams appIO, args []string) error {
	ioStreams = ioStreams.withDefaults()
	for _, a := range args {
		if a == "-h" || a == "--help" {
			fmt.Fprint(ioStreams.out, scriptHelpText)
			return nil
		}
		if a == "--" {
			break
		}
	}

	var inline string
	var scriptFile string
	var scriptArgs []string
	timeout := 30 * time.Second

	for i := 0; i < len(args); {
		a := args[i]
		if a == "--" {
			scriptArgs = args[i+1:]
			break
		}
		switch a {
		case "-c":
			if i+1 >= len(args) {
				return &exitError{code: 2, msg: "-c requires a script string"}
			}
			inline = args[i+1]
			i += 2
		case "--timeout":
			if i+1 >= len(args) {
				return &exitError{code: 2, msg: "--timeout requires a duration value"}
			}
			d, err := time.ParseDuration(args[i+1])
			if err != nil {
				return &exitError{code: 2, msg: fmt.Sprintf("invalid --timeout value %q: %v", args[i+1], err)}
			}
			if d <= 0 {
				return &exitError{code: 2, msg: fmt.Sprintf("--timeout must be positive (got %q)", args[i+1])}
			}
			timeout = d
			i += 2
		default:
			if scriptFile == "" && inline == "" {
				scriptFile = a
				i++
			} else {
				return &exitError{code: 2, msg: fmt.Sprintf("unexpected argument %q", a)}
			}
		}
	}

	if inline == "" && scriptFile == "" {
		return &exitError{code: 2, msg: "script command requires -c '<code>' or a script file"}
	}

	if code := runScriptContext(ctx, ioStreams, inline, scriptFile, scriptArgs, timeout); code != 0 {
		return &exitError{code: code}
	}
	return nil
}

const threadIOKey = "appIO"

func scriptIO(thread *starlark.Thread) appIO {
	if thread != nil {
		if v, ok := thread.Local(threadIOKey).(appIO); ok {
			return v
		}
	}
	return appIO{}.withDefaults()
}

type extraPredeclared struct {
	name  string
	value starlark.Value
}

func withPredeclared(name string, value starlark.Value) extraPredeclared {
	return extraPredeclared{name: name, value: value}
}

func runScript(ioStreams appIO, inline, scriptFile string, scriptArgs []string, timeout time.Duration, extras ...extraPredeclared) int {
	return runScriptContext(context.Background(), ioStreams, inline, scriptFile, scriptArgs, timeout, extras...)
}

func runScriptContext(ctx context.Context, ioStreams appIO, inline, scriptFile string, scriptArgs []string, timeout time.Duration, extras ...extraPredeclared) int {
	ioStreams = ioStreams.withDefaults()
	fileOpts := &syntax.FileOptions{
		Set:             true,
		While:           true,
		TopLevelControl: true,
		GlobalReassign:  true,
		Recursion:       true,
	}

	argsElems := make([]starlark.Value, len(scriptArgs))
	for i, a := range scriptArgs {
		argsElems[i] = starlark.String(a)
	}

	predeclared := starlark.StringDict{
		"ARGS":     starlark.NewList(argsElems),
		"fail":     starlark.NewBuiltin("fail", builtinFail),
		"warn":     starlark.NewBuiltin("warn", builtinWarn),
		"open":     starlark.NewBuiltin("open", builtinOpen),
		"emit":     starlark.NewBuiltin("emit", builtinEmit),
		"emit_all": starlark.NewBuiltin("emit_all", builtinEmitAll),
		"match":    starlark.NewBuiltin("match", builtinMatch),
		"diff":     starlark.NewBuiltin("diff", builtinDiff),
		"round":    starlark.NewBuiltin("round", builtinRound),
		"ljust":    starlark.NewBuiltin("ljust", builtinLjust),
		"rjust":    starlark.NewBuiltin("rjust", builtinRjust),
	}
	for _, e := range extras {
		predeclared[e.name] = e.value
	}

	thread := &starlark.Thread{
		Name: "script",
		Print: func(_ *starlark.Thread, msg string) {
			fmt.Fprintln(ioStreams.out, msg)
		},
	}
	thread.SetLocal(threadIOKey, ioStreams)

	timer := time.AfterFunc(timeout, func() {
		thread.Cancel("script timed out")
	})
	defer timer.Stop()

	if ctx != nil {
		stopCancel := context.AfterFunc(ctx, func() {
			thread.Cancel("script cancelled")
		})
		defer stopCancel()
	}

	var err error
	if inline != "" {
		_, err = starlark.ExecFileOptions(fileOpts, thread, "<inline>", inline, predeclared)
	} else {
		_, err = starlark.ExecFileOptions(fileOpts, thread, scriptFile, nil, predeclared)
	}

	if err != nil {
		var exitErr *scriptExitCode
		if errors.As(err, &exitErr) {
			return exitErr.code
		}
		if evalErr, ok := err.(*starlark.EvalError); ok {
			fmt.Fprintf(ioStreams.err, "error: %s\n", evalErr.Msg)
			return 2
		}
		fmt.Fprintf(ioStreams.err, "error: %v\n", err)
		return 2
	}
	return 0
}

func builtinFail(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var msg string
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &msg); err != nil {
		return nil, err
	}
	fmt.Fprintln(scriptIO(thread).err, msg)
	return nil, &scriptExitCode{code: 1}
}

func builtinWarn(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var msg string
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &msg); err != nil {
		return nil, err
	}
	fmt.Fprintln(scriptIO(thread).err, msg)
	return starlark.None, nil
}

func builtinOpen(th *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	ioStreams := scriptIO(th)
	var path, event, start, end, thread string
	if err := starlark.UnpackArgs(b.Name(), args, kwargs,
		"path", &path,
		"event?", &event,
		"start?", &start,
		"end?", &end,
		"thread?", &thread,
	); err != nil {
		return nil, err
	}

	eventExplicit := event != ""
	if event == "" {
		event = "cpu"
	}
	format := detectFormat(path)
	if !isKnownEventType(event) && format == formatCollapsed && path != "-" {
		return nil, fmt.Errorf("open: unknown event type %q (valid: %s)", event, validEventTypesString())
	}
	if format == formatPprof && (start != "" || end != "") {
		return nil, fmt.Errorf("open: start/end not supported for pprof (no per-sample timestamps)")
	}

	var window durationWindow
	if format == formatJFR {
		var err error
		window, err = parseDurationWindow("start", start, "end", end)
		if err != nil {
			return nil, fmt.Errorf("open: %w", err)
		}
	}

	lo := loadOpts{
		events:         allEventTypes(),
		collectTimed:   window.specified,
		warnLargeCount: true,
		errOut:         ioStreams.err,
	}
	if window.specified {
		lo.window = &window
	}
	rec, err := loadRecording(path, ioStreams.in, lo)
	if err != nil {
		return nil, fmt.Errorf("open: %w", err)
	}

	switch rec.format {
	case formatJFR:
		// A short recording can contain user events without a single stack
		// sample. Keep explicit sample selection strict in this case.
		if !eventExplicit && len(rec.parsed.eventCounts) == 0 {
			lo.events = nil
			lo.collectUsers = true
			lo.collectTimed = true
			rec, err = loadRecording(path, ioStreams.in, lo)
			if err != nil {
				return nil, fmt.Errorf("open: %w", err)
			}
		}
		event, _ = resolveEventType(event, eventExplicit, rec.parsed.eventCounts)
		if eventExplicit || len(rec.parsed.eventCounts) > 0 || len(rec.parsed.userCounts) == 0 {
			if err := validateOpenEvent(rec.parsed.eventCounts, event, path); err != nil {
				return nil, err
			}
		}
		samples := rec.sampleSet(event, window.specified).filterThread(thread)
		profile := newStarlarkProfileFromSamples(samples, rec.parsed, event, path)
		profile.userThread = thread
		if window.specified {
			scopeStart := max(window.fromNanos, 0)
			scopeEnd := rec.parsed.spanNanos
			if window.toNanos >= 0 {
				scopeEnd = window.toNanos
			}
			if rec.parsed.spanNanos > 0 {
				scopeStart = min(scopeStart, rec.parsed.spanNanos)
				scopeEnd = min(scopeEnd, rec.parsed.spanNanos)
			}
			scopeEnd = max(scopeEnd, scopeStart)
			profile.setScope(scopeStart, scopeEnd-scopeStart)
		}
		return profile, nil

	case formatPprof:
		if start != "" || end != "" {
			return nil, fmt.Errorf("open: start/end not supported for pprof (no per-sample timestamps)")
		}
		source := path
		if path == "-" {
			source = "stdin"
		}
		event, _ = resolveEventType(event, eventExplicit, rec.parsed.eventCounts)
		if err := validateOpenEvent(rec.parsed.eventCounts, event, source); err != nil {
			return nil, err
		}
		samples := rec.sampleSet(event, false).filterThread(thread)
		return newStarlarkProfileFromSamples(samples, rec.parsed, event, path), nil

	default:
		if path == "-" && eventExplicit && !isKnownEventType(event) {
			return nil, fmt.Errorf("open: unknown event type %q (valid: %s)", event, validEventTypesString())
		}
		samples := rec.sampleSet(event, false).filterThread(thread)
		return newStarlarkProfileFromSamples(samples, nil, event, path), nil
	}
}

func validateOpenEvent(eventCounts map[string]int, event, source string) error {
	if eventCounts[event] > 0 {
		return nil
	}
	available := sortedEventNames(eventCounts)
	if len(available) == 0 {
		return fmt.Errorf("open: no events found in %s", source)
	}
	return fmt.Errorf("open: event %q not found in %s (available: %s)", event, source, strings.Join(available, ", "))
}

func builtinEmit(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var stackVal *starlarkStack
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &stackVal); err != nil {
		return nil, err
	}
	st := stackVal.st
	fmt.Fprintf(scriptIO(thread).out, "%s%s %d\n", threadPrefix(st.thread), strings.Join(st.frames, ";"), st.count)
	return starlark.None, nil
}

func builtinEmitAll(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var profileVal *starlarkProfile
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &profileVal); err != nil {
		return nil, err
	}
	cmdCollapse(scriptIO(thread).out, profileVal.stacks())
	return starlark.None, nil
}

func builtinMatch(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var s, pattern string
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 2, &s, &pattern); err != nil {
		return nil, err
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, fmt.Errorf("match: invalid regex %q: %w", pattern, err)
	}
	return starlark.Bool(re.MatchString(s)), nil
}

func builtinDiff(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var a, bProf *starlarkProfile
	minDelta := 0.5
	var top int
	var fqn bool
	if err := starlark.UnpackArgs(b.Name(), args, kwargs,
		"a", &a,
		"b", &bProf,
		"min_delta?", &minDelta,
		"top?", &top,
		"fqn?", &fqn,
	); err != nil {
		return nil, err
	}
	return &starlarkDiff{result: computeDiff(a.stacks(), bProf.stacks(), minDelta, top, fqn)}, nil
}

func builtinRound(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var xVal starlark.Value
	var decimals int
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "x", &xVal, "decimals?", &decimals); err != nil {
		return nil, err
	}
	x, ok := starlark.AsFloat(xVal)
	if !ok {
		return nil, fmt.Errorf("round: x must be a number, got %s", xVal.Type())
	}
	decimals = min(max(decimals, 0), 15)
	mult := math.Pow(10, float64(decimals))
	return starlark.Float(math.Round(x*mult) / mult), nil
}

func valToString(v starlark.Value) string {
	if s, ok := v.(starlark.String); ok {
		return string(s)
	}
	if b, ok := v.(starlark.Bytes); ok {
		return string(b)
	}
	return v.String()
}

func justifyString(s string, width int, leftAlign bool) starlark.String {
	charLen := utf8.RuneCountInString(s)
	if width <= 0 || charLen >= width {
		return starlark.String(s)
	}
	pad := strings.Repeat(" ", width-charLen)
	if leftAlign {
		return starlark.String(s + pad)
	}
	return starlark.String(pad + s)
}

func builtinLjust(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var val starlark.Value
	var width int
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "value", &val, "width", &width); err != nil {
		return nil, err
	}
	return justifyString(valToString(val), width, true), nil
}

func builtinRjust(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var val starlark.Value
	var width int
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "value", &val, "width", &width); err != nil {
		return nil, err
	}
	return justifyString(valToString(val), width, false), nil
}
