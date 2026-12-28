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
	var code string
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "script (-c CODE | FILE) [--timeout DURATION] [-- ARGS...]",
		Short: "Starlark scripting for custom analysis",
		RunE: func(cmd *cobra.Command, args []string) error {
			var scriptArgs []string
			if dash := cmd.ArgsLenAtDash(); dash >= 0 {
				args, scriptArgs = args[:dash], args[dash:]
			}
			file, err := scriptSource(cmd.Flags().Changed("code"), code, args)
			if err != nil {
				return &exitError{code: 2, msg: err.Error()}
			}
			if timeout <= 0 {
				return &exitError{code: 2, msg: fmt.Sprintf("--timeout must be positive (got %s)", timeout)}
			}
			if status := runScriptContext(cmd.Context(), ioStreams, code, file, scriptArgs, timeout); status != 0 {
				return &exitError{code: status}
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&code, "code", "c", "", "Execute inline Starlark code")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "Script timeout")
	cmd.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		return &exitError{code: 2, msg: err.Error()}
	})
	cmd.SetHelpFunc(func(*cobra.Command, []string) {
		fmt.Fprint(ioStreams.out, scriptHelpText)
	})
	return cmd
}

// scriptSource checks that there is exactly one script and returns its file
// name, or "" for inline code.
func scriptSource(inline bool, code string, files []string) (string, error) {
	switch {
	case inline && code == "":
		return "", errors.New("-c requires a non-empty script")
	case inline && len(files) > 0:
		return "", fmt.Errorf("unexpected argument %q after -c CODE; pass script arguments after --", files[0])
	case inline:
		return "", nil
	case len(files) == 0:
		return "", errors.New("script command requires -c '<code>' or a script file")
	case len(files) > 1:
		return "", fmt.Errorf("unexpected argument %q after the script file; pass script arguments after --", files[1])
	default:
		return files[0], nil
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

	window, err := parseDurationWindow("start", start, "end", end)
	if err != nil {
		return nil, fmt.Errorf("open: %w", err)
	}
	req := profileRequest{path: path, event: event, keepJFR: true}
	if window.specified {
		req.window = &window
		req.requireJFR = "start/end require a JFR file (pprof and collapsed text have no per-sample timestamps)"
	}
	lp, err := loadProfile(ioStreams, req)
	if err != nil {
		return nil, fmt.Errorf("open: %w", err)
	}

	profile := newStarlarkProfileFromSamples(lp.samples.filterThread(thread), lp.rec.parsed, lp.eventType, path)
	profile.userThread = thread
	if lp.window != nil {
		from, to := lp.window.bounds()
		from = max(from, 0)
		if to < 0 {
			to = lp.rec.spanNanos()
		}
		profile.setScope(from, max(to-from, 0))
	}

	if lp.rec.hasMetadata() && len(lp.rec.rawEventCounts()) == 0 && lp.rec.parsed.spanCount == 0 {
		// A JFR with neither samples nor spans can still have user events.
		users, err := profile.ensureUsers(ioStreams.err)
		if err != nil {
			return nil, fmt.Errorf("open: %w", err)
		}
		if users == nil || len(users.userCounts) == 0 {
			return nil, fmt.Errorf("open: no events found in %s", lp.rec.name)
		}
	}
	return profile, nil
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
		"top?", (*countValue)(&top),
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
