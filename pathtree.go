package main

import (
	"fmt"
	"io"
	"sort"
	"strings"
)

// treeNode is a single node in a call/caller trie.
type treeNode struct {
	name     string
	samples  int
	self     int
	children map[string]*treeNode
}

func (n *treeNode) sortedChildren() []*treeNode {
	if len(n.children) == 0 {
		return nil
	}
	children := make([]*treeNode, 0, len(n.children))
	for _, c := range n.children {
		children = append(children, c)
	}
	sort.Slice(children, func(i, j int) bool {
		if children[i].samples != children[j].samples {
			return children[i].samples > children[j].samples
		}
		return children[i].name < children[j].name
	})
	return children
}

// pathTree holds path-aggregated sample counts for tree/callers/trace display.
type pathTree struct {
	root         treeNode
	matchedNames map[string]bool
	totalSamples int
}

func newPathTree(totalSamples int) *pathTree {
	return &pathTree{
		matchedNames: make(map[string]bool),
		totalSamples: totalSamples,
	}
}

func (pt *pathTree) addPath(path []string, count int) {
	if len(path) == 0 {
		return
	}
	cur := &pt.root
	for _, seg := range path {
		if cur.children == nil {
			cur.children = make(map[string]*treeNode)
		}
		child := cur.children[seg]
		if child == nil {
			child = &treeNode{name: seg}
			cur.children[seg] = child
		}
		child.samples += count
		cur = child
	}
	cur.self += count
}

func printMatchedHeader(w io.Writer, matchedNames map[string]bool) {
	if len(matchedNames) <= 1 {
		return
	}
	names := make([]string, 0, len(matchedNames))
	for n := range matchedNames {
		names = append(names, n)
	}
	sort.Strings(names)
	fmt.Fprintf(w, "# matched %d methods: %s\n", len(matchedNames), strings.Join(names, ", "))
}

// aggregateFromRoot builds a path tree starting from the root of all stacks.
// Used when no specific method is specified for the tree command.
func aggregateFromRoot(sf *stackFile) *pathTree {
	pt := newPathTree(sf.totalSamples)
	for i := range sf.stacks {
		st := &sf.stacks[i]
		if len(st.frames) == 0 {
			continue
		}
		path := make([]string, len(st.frames))
		for j, fr := range st.frames {
			path[j] = shortName(fr)
		}
		pt.addPath(path, st.count)
	}
	return pt
}

// aggregatePaths walks every stack in sf, finds frames matching method,
// and calls extract to get the path to aggregate. extract receives the
// stack's frames slice and the index of the matched frame.
func aggregatePaths(sf *stackFile, method string, extract func(frames []string, matchIdx int) []string) *pathTree {
	pt := newPathTree(sf.totalSamples)
	for i := range sf.stacks {
		st := &sf.stacks[i]
		for j, fr := range st.frames {
			if matchesMethod(fr, method) {
				pt.matchedNames[shortName(fr)] = true
				pt.addPath(extract(st.frames, j), st.count)
				break
			}
		}
	}
	return pt
}

// fprintTree prints the aggregated path tree to w. If showSelf is true,
// leaf nodes annotate their self-time percentage. sf is used for no-match
// suggestions; pass nil to skip suggestions.
func (pt *pathTree) fprintTree(w io.Writer, sf *stackFile, method string, maxDepth int, minPct float64, showSelf bool) {
	if len(pt.root.children) == 0 {
		noMatchMessage(w, sf, method)
		return
	}

	printMatchedHeader(w, pt.matchedNames)

	var walk func(node *treeNode, depth, indent int)
	walk = func(node *treeNode, depth, indent int) {
		pct := pctOf(node.samples, pt.totalSamples)
		if pct < minPct {
			return
		}
		pad := strings.Repeat("  ", indent)
		selfSuffix := ""
		if showSelf && node.self > 0 {
			if selfPct := pctOf(node.self, pt.totalSamples); selfPct >= minPct {
				selfSuffix = fmt.Sprintf("  ← self=%.1f%%", selfPct)
			}
		}
		fmt.Fprintf(w, "%s[%.1f%%] %s%s\n", pad, pct, node.name, selfSuffix)
		if depth >= maxDepth {
			return
		}
		for _, child := range node.sortedChildren() {
			walk(child, depth+1, indent+1)
		}
	}

	for _, root := range pt.root.sortedChildren() {
		walk(root, 1, 0)
	}
}

// buildTreePT aggregates a downward call tree for the given method.
// If method is empty, builds a root tree of all stacks.
func buildTreePT(sf *stackFile, method string) *pathTree {
	if method == "" {
		return aggregateFromRoot(sf)
	}
	return aggregatePaths(sf, method, func(frames []string, j int) []string {
		path := make([]string, len(frames)-j)
		for k := j; k < len(frames); k++ {
			path[k-j] = shortName(frames[k])
		}
		return path
	})
}

// buildCallersPT aggregates an upward callers tree for the given method.
func buildCallersPT(sf *stackFile, method string) *pathTree {
	return aggregatePaths(sf, method, func(frames []string, j int) []string {
		path := make([]string, j+1)
		for k := 0; k <= j; k++ {
			path[j-k] = shortName(frames[k])
		}
		return path
	})
}

// treeDisplayMethod returns the display string for tree headers.
func treeDisplayMethod(method string) string {
	if method == "" {
		return "(all)"
	}
	return method
}

// computeTreeString returns the call tree for the given method as a string.
// If method is empty, builds a root tree of all stacks.
func computeTreeString(sf *stackFile, method string, maxDepth int, minPct float64) string {
	if sf.totalSamples == 0 {
		return ""
	}
	pt := buildTreePT(sf, method)
	var buf strings.Builder
	pt.fprintTree(&buf, sf, treeDisplayMethod(method), maxDepth, minPct, true)
	return strings.TrimRight(buf.String(), "\n")
}

// computeCallersString returns the callers tree for the given method as a string.
func computeCallersString(sf *stackFile, method string, maxDepth int, minPct float64) string {
	if sf.totalSamples == 0 {
		return ""
	}
	pt := buildCallersPT(sf, method)
	var buf strings.Builder
	pt.fprintTree(&buf, sf, method, maxDepth, minPct, false)
	return strings.TrimRight(buf.String(), "\n")
}
