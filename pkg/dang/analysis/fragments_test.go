package analysis_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/vito/dang/v2/pkg/dang"
	"github.com/vito/dang/v2/pkg/dang/analysis"
)

const fragmentsSource = `import Test

"""
A user's name and handle.
"""
fragment UserBits on User {{name, handle: id}}

fragment PostBits on Post {{title, author.{{...UserBits}}}}

pub feed = posts(limit: 1).{{...PostBits}}
pub people = users.{{...UserBits, age}}

pub describe(u: UserBits!): String! { u.name }
`

func analyzeFragments(t *testing.T, files map[string]string) *analysis.Analysis {
	t.Helper()
	schema, err := dang.SchemaFromSDLFile(filepath.Join("..", "..", "..", "tests", "gqlserver", "schema.graphqls"))
	require.NoError(t, err)
	a, err := analysis.Analyze(context.Background(), mapFS(files), ".", analysis.Options{
		ImportConfigs: []dang.ImportConfig{{Name: "Test", Schema: schema}},
	})
	require.NoError(t, err)
	require.Empty(t, a.Diagnostics())
	return a
}

func TestInspectFragments(t *testing.T) {
	src := fragmentsSource
	a := analyzeFragments(t, map[string]string{"main.dang": src})

	decl := at(t, src, "fragment UserBits", 0, len("fragment "))

	// A spread names the fragment's declaration, in nested selections and
	// other fragments' bodies too.
	for _, spread := range []analysis.Pos{
		at(t, src, "...UserBits}}}}", 0, len("...")),
		at(t, src, "...UserBits, age", 0, len("...")),
	} {
		sym, err := a.Inspect("main.dang", spread)
		require.NoError(t, err)
		require.Equal(t, "UserBits", sym.Name)
		require.Equal(t, analysis.KindFragment, sym.Kind)
		require.Equal(t, decl, sym.Definition.Range.Start)
		require.Equal(t, "A user's name and handle.", sym.Doc)
		require.Equal(t, "{name: String!, handle: ID!}", sym.Type)
	}

	// The declaration's name is the fragment.
	sym, err := a.Inspect("main.dang", decl)
	require.NoError(t, err)
	require.Equal(t, analysis.KindFragment, sym.Kind)
}

// Fragments coming back to themselves through an argument are reported, once
// and where the spread closing the cycle is, rather than expanded forever:
// editors run this check at every edit. This needs Go to bound the time.
func TestFragmentArgumentCycles(t *testing.T) {
	const post = `type Post {
  title: String!
  ex(n: Int!): String! { title }
}
`
	const first = "fragment First on Post {{title, s: ex([Post(\"a\").{{...Second}}].length)}}\n"
	const second = "fragment Second on Post {{title, s: ex([Post(\"a\").{{...First}}].length)}}\n"
	for _, tc := range []struct {
		name, src string
		// message is part of the error, at the spread at; none if empty.
		message, at string
	}{
		{
			name:    "itself",
			src:     post + "fragment F on Post {{title, s: ex([Post(\"a\").{{...F}}].length)}}\n",
			message: "fragment F spreads itself in a field's argument",
			at:      "...F}}",
		},
		{
			name:    "each other",
			src:     post + first + second,
			message: "First -> Second -> First",
			at:      "...First}}",
		},
		{
			name:    "each other, declared in the other order",
			src:     post + second + first,
			message: "Second -> First -> Second",
			at:      "...Second}}",
		},
		{
			// Evaluating it never ends, but checking it does: the argument
			// has a type of its own.
			name: "through a variable with an annotation",
			src: post + `let cnt: Int! { [Post("a").{{...F}}].length }
fragment F on Post {{title, s: ex(cnt)}}
`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			type result struct {
				a   *analysis.Analysis
				err error
			}
			done := make(chan result, 1)
			go func() {
				a, err := analysis.Analyze(context.Background(), mapFS(map[string]string{"main.dang": tc.src}), ".", analysis.Options{})
				done <- result{a, err}
			}()
			var res result
			select {
			case res = <-done:
			case <-time.After(30 * time.Second):
				// Nothing can stop it, and it would use up the memory.
				panic("checking " + tc.name + " doesn't end")
			}
			require.NoError(t, res.err)
			diags := res.a.Diagnostics()
			if tc.message == "" {
				require.Empty(t, diags)
				return
			}
			require.Len(t, diags, 1)
			require.Contains(t, diags[0].Message, tc.message)
			require.Equal(t, "main.dang", diags[0].Path)
			require.Equal(t, at(t, tc.src, tc.at, 0, 0), diags[0].Range.Start)
		})
	}
}

func TestReferencesOfFragments(t *testing.T) {
	src := fragmentsSource
	a := analyzeFragments(t, map[string]string{"main.dang": src})

	want := []analysis.Pos{
		at(t, src, "fragment UserBits", 0, len("fragment ")),
		at(t, src, "...UserBits}}}}", 0, len("...")),
		at(t, src, "...UserBits, age", 0, len("...")),
	}
	require.Equal(t, want, starts(a.References("main.dang", want[0])))
	require.Equal(t, want, starts(a.References("main.dang", want[2])))
}

func TestCompleteFragmentSpreads(t *testing.T) {
	ctx := context.Background()
	scope := testScope(t, fragmentsSource)

	for _, tc := range []struct {
		input string
		want  []string
	}{
		// Fragments whose condition the receiver satisfies, and `on`.
		{"users.{{...|}}", []string{"UserBits", "on"}},
		{"users.{{name, ...U|}}", []string{"UserBits"}},
		{"posts(limit: 1).{{...|}}", []string{"PostBits", "on"}},
		// In a nested selection, from the field's type.
		{"posts(limit: 1).{{author.{{...|}}}}", []string{"UserBits", "on"}},
	} {
		t.Run(tc.input, func(t *testing.T) {
			text, pos := cursorAt(tc.input)
			got := analysis.Complete(ctx, scope, text, pos)
			require.Equal(t, tc.want, labels(got.Items))
		})
	}
}

// cursorAt removes the | marking the cursor from input, returning the text
// and the cursor's position, on input's one line.
func cursorAt(input string) (string, analysis.Pos) {
	i := strings.Index(input, "|")
	return input[:i] + input[i+1:], analysis.Pos{Line: 1, Column: i + 1}
}

func TestCompleteSelectionFields(t *testing.T) {
	ctx := context.Background()
	scope := testScope(t, fragmentsSource)

	for _, tc := range []struct {
		input string
		want  string
	}{
		{"users.{{na|}}", "name"},
		{"users.{{name, ag|}}", "age"},
		{"users.{{who: na|}}", "name"},
		{"posts(limit: 1).{{author.{{ema|}}}}", "emails"},
		// A fragment's body selects from its type condition.
		{"fragment F on Post {{tit|}}", "title"},
		// An inline fragment's from its type.
		{"search(query: \"x\").{{... on User {{ema|}}}}", "emails"},
	} {
		t.Run(tc.input, func(t *testing.T) {
			text, pos := cursorAt(tc.input)
			got := analysis.Complete(ctx, scope, text, pos)
			require.Contains(t, labels(got.Items), tc.want)
		})
	}
}
