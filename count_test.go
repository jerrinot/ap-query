package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"go.starlark.net/starlark"
)

func TestCountValue(t *testing.T) {
	t.Parallel()
	const initial = 7
	tests := []struct {
		name    string
		assign  func(*countValue) error
		want    int
		wantErr string
	}{
		{name: "flag", assign: func(c *countValue) error { return c.Set("12") }, want: 12},
		{name: "flag zero", assign: func(c *countValue) error { return c.Set("0") }, want: 0},
		{name: "flag hex like IntVar", assign: func(c *countValue) error { return c.Set("0x10") }, want: 16},
		{name: "flag negative", assign: func(c *countValue) error { return c.Set("-1") }, wantErr: "must not be negative"},
		{name: "flag text", assign: func(c *countValue) error { return c.Set("many") }, wantErr: "invalid syntax"},
		{name: "flag empty", assign: func(c *countValue) error { return c.Set("") }, wantErr: "invalid syntax"},
		{name: "flag fraction", assign: func(c *countValue) error { return c.Set("2.5") }, wantErr: "invalid syntax"},
		{name: "flag too large", assign: func(c *countValue) error { return c.Set("99999999999999999999") }, wantErr: "out of range"},
		{name: "script", assign: func(c *countValue) error { return c.Unpack(starlark.MakeInt(12)) }, want: 12},
		{name: "script negative", assign: func(c *countValue) error { return c.Unpack(starlark.MakeInt(-1)) }, wantErr: "must not be negative"},
		{name: "script text", assign: func(c *countValue) error { return c.Unpack(starlark.String("12")) }, wantErr: "got string, want int"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := countValue(initial)
			err := tt.assign(&c)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("want error containing %q, got %v", tt.wantErr, err)
				}
				if c != initial {
					t.Fatalf("rejected value changed the count to %d", c)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if int(c) != tt.want {
				t.Fatalf("got %d, want %d", c, tt.want)
			}
		})
	}
}

// No command has a use for a negative count, so none may accept one.
func TestCLIRejectsNegativeCounts(t *testing.T) {
	t.Parallel()
	want := map[string][]string{
		"callers":     {"depth"},
		"diff":        {"top"},
		"hot":         {"top"},
		"info":        {"expand", "top-methods", "top-threads"},
		"lines":       {"top"},
		"queries":     {"top"},
		"spans":       {"top"},
		"threads":     {"top"},
		"timeline":    {"buckets", "top"},
		"tree":        {"depth"},
		"user-events": {"top"},
	}
	for _, cmd := range newRootCmd(discardIO()).Commands() {
		// cobra prints one flag per line, with the type after the name.
		var got []string
		for line := range strings.Lines(cmd.Flags().FlagUsages()) {
			fields := strings.Fields(line)
			for i, f := range fields {
				if i+1 < len(fields) && strings.HasPrefix(f, "--") && fields[i+1] == "int" {
					got = append(got, strings.TrimPrefix(f, "--"))
				}
			}
		}
		slices.Sort(got)
		if !slices.Equal(got, want[cmd.Name()]) {
			t.Errorf("%s has int flags %v, want %v", cmd.Name(), got, want[cmd.Name()])
		}
		for _, name := range got {
			t.Run(cmd.Name()+" --"+name, func(t *testing.T) {
				code, stdout, stderr := runCLIForTest(t, []string{cmd.Name(), jfrFixture("cpu.jfr"), "--" + name, "-1"}, nil)
				wantErr := fmt.Sprintf(`invalid argument "-1" for "--%s" flag: must not be negative`, name)
				if code != 1 || stdout != "" || !strings.Contains(stderr, wantErr) {
					t.Fatalf("exit %d, want 1 and %q\nstdout: %s\nstderr: %s", code, wantErr, stdout, stderr)
				}
			})
		}
	}
}

func TestCLITopZeroIsUnlimited(t *testing.T) {
	t.Parallel()
	var input strings.Builder
	for i := range 30 {
		fmt.Fprintf(&input, "[thread-%d];main;m%d 1\n", i, i)
	}
	rows := func(args ...string) int {
		t.Helper()
		code, stdout, stderr := runCLIForTest(t, args, strings.NewReader(input.String()))
		if code != 0 {
			t.Fatalf("%v: exit %d: %s", args, code, stderr)
		}
		first, _, _ := strings.Cut(stdout, "\n\n") // hot prints two tables
		n := 0
		for line := range strings.Lines(first) {
			if strings.Contains(line, "3.3%") {
				n++
			}
		}
		return n
	}
	for _, tt := range []struct {
		args []string
		want int
	}{
		{[]string{"hot", "-"}, 10},
		{[]string{"hot", "-", "--top", "3"}, 3},
		{[]string{"hot", "-", "--top", "0"}, 30},
		{[]string{"threads", "-"}, 30},
		{[]string{"threads", "-", "--top", "0"}, 30},
	} {
		if got := rows(tt.args...); got != tt.want {
			t.Errorf("%v printed %d rows, want %d", tt.args, got, tt.want)
		}
	}
}

func TestScriptRejectsNegativeCounts(t *testing.T) {
	t.Parallel()
	for _, call := range []string{
		"p.hot(-1)",
		"p.hot(n=-1)",
		"p.threads(-1)",
		"p.tree(depth=-1)",
		`p.callers("a", depth=-1)`,
		"p.timeline(buckets=-1)",
		"p.timeline(buckets=1)[0].hot(-1)",
		"diff(p, p, top=-1)",
	} {
		t.Run(call, func(t *testing.T) {
			stderr := runScriptExpectFail(t, fmt.Sprintf("p = open(%q)\n%s", scriptFixture("cpu.jfr"), call))
			if !strings.Contains(stderr, "must not be negative") {
				t.Fatalf("want 'must not be negative', got %q", stderr)
			}
		})
	}
}
