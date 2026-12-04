package analysis_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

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

// A component's view is @nonblocking, so it queries GraphQL only in query
// blocks: the editor reports a view reaching a query anywhere else, through
// a sibling file, as dang check does. (Focused on one file, the analysis
// doesn't infer its siblings' bodies, so what blocks there goes unseen
// until the whole directory is checked.)
func TestDiagnosticsRefuseBlockingGraphQL(t *testing.T) {
	schema, err := dang.SchemaFromSDLFile(filepath.Join("..", "..", "..", "tests", "gqlserver", "schema.graphqls"))
	require.NoError(t, err)
	files := map[string]string{
		"app/main.dang": "import HTML\nimport Live\nimport Test\n\nfragment Named on User {{name}}\n\n" +
			"pub load: Cmd[[Named!]!]! { query { users.{{...Named}} } }\n\n" +
			"type App implements Component[String!] {\n  update(msg: String!): App! { self }\n\n  view: Node[String!]! { p(names.join(\", \")) }\n}\n",
		"app/names.dang": "import Test\n\npub names: [String!]! { users.{{name}}.map { u => u.name } }\n",
	}
	for _, focus := range []string{""} {
		a, err := analysis.Analyze(context.Background(), mapFS(files), "app", analysis.Options{
			ImportConfigs: []dang.ImportConfig{{Name: "Test", Schema: schema}},
			Focus:         focus,
		})
		require.NoError(t, err)
		diags := a.Diagnostics()
		require.Len(t, diags, 1, "focus %q", focus)
		require.Equal(t, "app/main.dang", diags[0].Path)
		require.Equal(t, analysis.SeverityError, diags[0].Severity)
		require.Contains(t, diags[0].Message, "`App.view` is @nonblocking (Component), but it blocks here: it calls `names`, which runs a `.{{ }}` selection on GraphQL (names.dang:3)")
		require.Contains(t, diags[0].Message, "compute with the data in .map")
	}

	// Without a component, it's a script: GraphQL anywhere.
	files["app/main.dang"] = "import Live\nimport Test\n\nfragment Named on User {{name}}\n\n" +
		"pub load: Cmd[[Named!]!]! { query { users.{{...Named}} } }\n"
	a, err := analysis.Analyze(context.Background(), mapFS(files), "app", analysis.Options{
		ImportConfigs: []dang.ImportConfig{{Name: "Test", Schema: schema}},
	})
	require.NoError(t, err)
	require.Empty(t, a.Diagnostics())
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
