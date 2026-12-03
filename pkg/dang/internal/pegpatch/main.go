// Command pegpatch edits the parser pigeon generates (dang.peg.go) where
// pigeon's own code is slow, and fails if pigeon's output has changed so a
// patch no longer applies, so a pigeon upgrade can't silently drop one.
//
// Usage: go run ./internal/pegpatch dang.peg.go
package main

import (
	"fmt"
	"os"
	"strings"
)

type patch struct {
	why      string
	old, new string
}

var patches = []patch{
	{
		// Pigeon snapshots the parser's state (the c.state of #{...} blocks)
		// before every choice, sequence, lookahead and action, to restore it
		// on backtracking, and each snapshot takes a map from a sync.Pool. The
		// grammar only keeps state inside a ``` template (the fence depth), so
		// nearly every snapshot is of an empty map: skip the pool for those,
		// and restore one by emptying the current map. This cuts the time
		// parsing takes by a quarter, and by 60% under the race detector,
		// whose sync.Pool is deliberately slow.
		why: "snapshot empty state as nil",
		old: `func (p *parser) cloneState() storeDict {
`,
		new: `func (p *parser) cloneState() storeDict {
	if len(p.cur.state) == 0 {
		return nil // see restoreState
	}
`,
	},
	{
		why: "restore a nil snapshot by emptying the state",
		old: `func (p *parser) restoreState(state storeDict) {
`,
		new: `func (p *parser) restoreState(state storeDict) {
	if state == nil {
		// The state was empty when cloneState took the snapshot.
		clear(p.cur.state)
		return
	}
`,
	},
}

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: pegpatch <generated parser>")
		os.Exit(2)
	}
	path := os.Args[1]
	src, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "pegpatch:", err)
		os.Exit(1)
	}
	out := string(src)
	for _, p := range patches {
		if n := strings.Count(out, p.old); n != 1 {
			fmt.Fprintf(os.Stderr, "pegpatch: %s: expected 1 match in %s, found %d; has pigeon's output changed?\n", p.why, path, n)
			os.Exit(1)
		}
		out = strings.Replace(out, p.old, p.new, 1)
	}
	if err := os.WriteFile(path, []byte(out), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "pegpatch:", err)
		os.Exit(1)
	}
}
