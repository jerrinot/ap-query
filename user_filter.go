package main

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// fields iterates over space-separated key=value pairs. Preserve opaque
// payloads verbatim in data even when they have no structured fields.
func (e userEvent) fields(yield func(string, string) bool) {
	const space = " \t\r\n"
	s := e.data
	for {
		s = strings.TrimLeft(s, space)
		i := strings.IndexAny(s, space+"=")
		if i < 0 {
			return
		}
		if s[i] != '=' {
			s = s[i:]
			continue
		}
		key := s[:i]
		s = s[i+1:]
		var value string
		if strings.HasPrefix(s, "\"") {
			end := 1
			for end < len(s) && s[end] != '"' {
				if s[end] == '\\' {
					end++
				}
				end++
			}
			if end >= len(s) {
				return
			}
			var err error
			value, err = strconv.Unquote(s[:end+1])
			s = s[end+1:]
			if len(s) > 0 && !strings.ContainsRune(space, rune(s[0])) {
				next := strings.IndexAny(s, space)
				if next < 0 {
					return
				}
				s = s[next:]
				continue
			}
			if err != nil {
				continue
			}
		} else {
			end := strings.IndexAny(s, space)
			if end < 0 {
				end = len(s)
			}
			value, s = s[:end], s[end:]
		}
		if key != "" && !yield(key, value) {
			return
		}
	}
}

func (e userEvent) field(name string) (string, bool) {
	for key, value := range e.fields {
		if key == name {
			return value, true
		}
	}
	return "", false
}

func (e userEvent) duration() int64 {
	s, _ := e.field("dur_ns")
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 {
		return -1
	}
	return n
}

type userFilter struct {
	name     string
	where    map[string]string
	minNanos int64
	maxNanos *int64
}

func parseWhere(terms []string) (map[string]string, error) {
	if len(terms) == 0 {
		return nil, nil
	}
	where := make(map[string]string, len(terms))
	for _, term := range terms {
		key, value, ok := strings.Cut(term, "=")
		if !ok || key == "" || strings.ContainsAny(key, " \t\r\n") {
			return nil, fmt.Errorf("invalid --where %q (expected key=value)", term)
		}
		if _, ok := where[key]; ok {
			return nil, fmt.Errorf("duplicate --where key %q", key)
		}
		where[key] = value
	}
	return where, nil
}

func (e userEvent) matchesFields(where map[string]string) bool {
	for key, want := range where {
		if got, ok := e.field(key); !ok || got != want {
			return false
		}
	}
	return true
}

func checkUserType(counts map[string]int, name string) error {
	if name == "" || counts[name] > 0 {
		return nil
	}
	if len(counts) == 0 {
		return fmt.Errorf("user event %q not found (no profiler.UserEvent records)", name)
	}
	names := make([]string, 0, len(counts))
	for k := range counts {
		names = append(names, displayUserText(k))
	}
	slices.Sort(names)
	return fmt.Errorf("user event %q not found (available: %s)", name, strings.Join(names, ", "))
}

func parseDuring(name, minRaw string, terms []string) (*userFilter, error) {
	if name == "" {
		if len(terms) > 0 || minRaw != "" {
			return nil, fmt.Errorf("--where and --during-min require --during TYPE")
		}
		return nil, nil
	}
	where, err := parseWhere(terms)
	if err != nil {
		return nil, err
	}
	f := &userFilter{name: name, where: where}
	if minRaw != "" {
		minDuration, err := time.ParseDuration(minRaw)
		if err != nil {
			return nil, fmt.Errorf("invalid --during-min: %w", err)
		}
		if minDuration < 0 {
			return nil, fmt.Errorf("--during-min must not be negative")
		}
		f.minNanos = int64(minDuration)
	}
	return f, nil
}

// A duration describes work that ended at emission. Keep the whole interval
// even when the event itself falls outside the requested sample window.
type userIntervals struct {
	filter      userFilter
	deltas      intervalDeltas
	hasDuration bool
}

func newUserIntervals(f userFilter) *userIntervals {
	return &userIntervals{filter: f, deltas: make(intervalDeltas)}
}

func (u *userIntervals) add(e userEvent) {
	f := u.filter
	if e.name != f.name {
		return
	}
	dur := e.duration()
	if dur < 0 {
		return
	}
	u.hasDuration = true
	if dur == 0 || dur < f.minNanos || f.maxNanos != nil && dur > *f.maxNanos || !e.matchesFields(f.where) {
		return
	}
	start := e.offsetNanos - dur
	if start < e.offsetNanos {
		u.deltas.add(e.tid, start, e.offsetNanos)
	}
}

func (u *userIntervals) index() (*spanIndex, error) {
	if !u.hasDuration {
		return nil, fmt.Errorf("user event %q has no valid dur_ns field for interval analysis", u.filter.name)
	}
	return u.deltas.index(), nil
}

func (f userFilter) intervals(events []userEvent) (*spanIndex, error) {
	u := newUserIntervals(f)
	for _, e := range events {
		u.add(e)
	}
	return u.index()
}

// Raw user data may include arbitrary binary or terminal control bytes.
func displayUserText(s string) string {
	if strconv.CanBackquote(s) && !strings.ContainsRune(s, '\t') {
		return s
	}
	return strconv.Quote(s)
}
