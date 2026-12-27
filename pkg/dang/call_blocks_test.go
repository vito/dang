package dang

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/vito/dang/v2/pkg/hm"
)

// countedForm is a form that counts how often it is checked.
type countedForm struct {
	Node
	checks *int
}

func (c countedForm) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	*c.checks++
	return c.Node.Infer(ctx, env, fresh)
}

// countBlockChecks type-checks src, and returns how often the body of a block
// argument was checked, and the error, if any.
func countBlockChecks(t *testing.T, src string) (int, string) {
	t.Helper()
	parsed, err := ParseWithRecovery("call_blocks_test", []byte(src))
	require.NoError(t, err)
	checks := 0
	parsed.(*FileBlock).Walk(func(n Node) bool {
		if block, ok := n.(*BlockArg); ok {
			body, ok := block.BodyNode.(*Block)
			require.True(t, ok, "%T", block.BodyNode)
			body.Forms = append([]Node{countedForm{&Boolean{Value: true}, &checks}}, body.Forms...)
		}
		return true
	})
	typeScope, _ := BuildScopesFromImports("", nil)
	ctx := withTopLevelFrame(context.Background(), typeScope)
	if _, err := InferFormsWithPhases(ctx, parsed.(*FileBlock).Forms, typeScope, hm.NewSimpleFresher()); err != nil {
		return checks, err.Error()
	}
	return checks, ""
}

// TestCallBlocksAreCheckedOnce nests calls in each other's blocks. A call
// settles its type variables by its other arguments and then checks its block
// against that, so each block is checked once, however deep and whether or not
// it fits.
func TestCallBlocksAreCheckedOnce(t *testing.T) {
	const decls = `type Box[a] { value: a }
let wide: Box[String]! = Box("ok")
seen[a](b: Box[a]!, x: a!, &d(v: a): a): a { d(x) }
both[a, b](x: a!, p: Box[a]!, y: b!, q: Box[b]!, &f(u: a): b): b { f(x) }
two[a](b: Box[a]!, x: a!, &f(v: a): a, &g(v: a): a): a { f(x); g(x) }
`
	const (
		both = `both("hi", Box("ok"), "hi", Box("ok")) { u%d => `
		// bothWide lets the block write null to its parameter.
		bothWide = `both("hi", wide, "hi", Box("ok")) { u%d => `
		seen     = `seen(Box("ok"), "hi") { u%d => `
		seenWide = `seen(wide, "hi") { u%d => `
		named    = `two(wide, "hi", f: { v => v }) { u%d => `
	)
	for _, tc := range []struct {
		name        string
		outer, call string
		// body is the innermost block's.
		body string
		err  string
		// each is how many blocks a call has, when not one.
		each int
	}{
		{name: "it fits", call: both, body: `u1`},
		{name: "null for the outermost's", outer: bothWide, call: both, body: `let last = u1; last = null; "x"`},
		{name: "null from each", call: seenWide, body: `null`},
		{name: "two blocks each", call: named, body: `null`, each: 2},
		{name: "null for the outermost's, which takes none", call: both, body: `let last = u1; last = null; "x"`, err: "as String!"},
		{name: "null from each, which take none", call: seen, body: `null`, err: "may be null"},
		{name: "a member that isn't there", call: both, body: `u1.nope`, err: "nope"},
		{
			name:  "a member of a narrowed variable that isn't there",
			outer: `both("hi", wide, "hi", Box("ok")) { u%d => let m = u1; if (u1 == "") { m = null }; `,
			call:  both,
			body:  `if (m != null) { m.nope }; "x"`,
			err:   "nope",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.outer == "" {
				tc.outer = tc.call
			}
			for _, depth := range []int{2, 4, 8, 16} {
				var src strings.Builder
				fmt.Fprintf(&src, tc.outer, 1)
				for i := 2; i <= depth; i++ {
					fmt.Fprintf(&src, tc.call, i)
				}
				src.WriteString(tc.body + strings.Repeat(" }", depth))
				checks, err := countBlockChecks(t, decls+"let r = { "+src.String()+" }")
				if tc.err == "" {
					require.Empty(t, err)
				} else {
					require.Contains(t, err, tc.err)
				}
				require.Equal(t, max(tc.each, 1)*depth, checks, "depth %d", depth)
			}
		})
	}
}
