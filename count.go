package main

import (
	"errors"
	"strconv"

	"github.com/spf13/cobra"
	"go.starlark.net/starlark"
)

var errNegativeCount = errors.New("must not be negative")

// countValue is an int that rejects negative numbers, such as a row limit or a
// tree depth. It reads CLI flags and script arguments.
type countValue int

func (c *countValue) String() string { return strconv.Itoa(int(*c)) }

func (c *countValue) Type() string { return "int" }

func (c *countValue) Set(s string) error {
	n, err := strconv.ParseInt(s, 0, strconv.IntSize)
	if err != nil {
		return err
	}
	return c.assign(int(n))
}

// Unpack implements starlark.Unpacker.
func (c *countValue) Unpack(v starlark.Value) error {
	var n int
	if err := starlark.AsInt(v, &n); err != nil {
		return err
	}
	return c.assign(n)
}

func (c *countValue) assign(n int) error {
	if n < 0 {
		return errNegativeCount
	}
	*c = countValue(n)
	return nil
}

// countVar defines a flag like IntVar that rejects negative numbers.
func countVar(cmd *cobra.Command, p *int, name string, value int, usage string) {
	*p = value
	cmd.Flags().Var((*countValue)(p), name, usage)
}
