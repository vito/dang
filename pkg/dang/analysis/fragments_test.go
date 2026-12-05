package analysis_test

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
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

// A module defining `live`, a live app, can't wait for GraphQL: the editor
// reports a read outside a query block, in any file of it, focused or not,
// as the commands running the app do.
func TestDiagnosticsRefuseLiveGraphQL(t *testing.T) {
	schema, err := dang.SchemaFromSDLFile(filepath.Join("..", "..", "..", "tests", "gqlserver", "schema.graphqls"))
	require.NoError(t, err)
	component := "type App implements Component[String!] {\n  names: [String!]! = []\n\n" +
		"  update(msg: String!): App! {\n    emit load\n    self\n  }\n\n" +
		"  view: Node[String!]! { p(names.join(\", \")) }\n}\n"
	files := map[string]string{
		"app/main.dang": "import HTML\nimport Live\nimport Test\n\nfragment Named on User {{name}}\n\n" +
			"pub load: Cmd[String!]! { query { users.{{...Named}} }.map { us => us[0]!.name } }\n\n" +
			component + "\nlet live = start(App)\n",
		"app/names.dang": "import Test\n\npub names = users.{{name}}\n",
	}
	for _, focus := range []string{"", "app/names.dang"} {
		a, err := analysis.Analyze(context.Background(), mapFS(files), "app", analysis.Options{
			ImportConfigs: []dang.ImportConfig{{Name: "Test", Schema: schema}},
			Focus:         focus,
		})
		require.NoError(t, err)
		diags := a.Diagnostics()
		require.Len(t, diags, 1, "focus %q", focus)
		require.Equal(t, "app/names.dang", diags[0].Path)
		require.Equal(t, analysis.SeverityError, diags[0].Severity)
		require.Contains(t, diags[0].Message, "GraphQL outside a query block")
		require.Contains(t, diags[0].Message, "compute with the data in .map")
		require.Equal(t, analysis.Pos{Line: 3, Column: len("pub names = ") + 1}, diags[0].Range.Start)
	}

	// Without `live`, it's no live app, whatever it imports: GraphQL
	// anywhere.
	files["app/main.dang"] = strings.TrimSuffix(files["app/main.dang"], "\nlet live = start(App)\n")
	for _, focus := range []string{"", "app/names.dang"} {
		a, err := analysis.Analyze(context.Background(), mapFS(files), "app", analysis.Options{
			ImportConfigs: []dang.ImportConfig{{Name: "Test", Schema: schema}},
			Focus:         focus,
		})
		require.NoError(t, err)
		require.Empty(t, a.Diagnostics(), "focus %q", focus)
	}
}

// What a live app's code reaches in a library is reported where the app
// reaches it, with the way there, as the commands running the app report
// it: in the file the call is written in, whichever file is being edited,
// and again when the editor's std modules were compiled by an analysis
// before.
func TestDiagnosticsLiveReachesLibrary(t *testing.T) {
	root := t.TempDir()
	write := func(name, text string) {
		t.Helper()
		full := filepath.Join(root, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(t, os.WriteFile(full, []byte(text), 0o644))
	}
	schemaFile, err := filepath.Abs(filepath.Join("..", "..", "..", "tests", "gqlserver", "schema.graphqls"))
	require.NoError(t, err)
	schema, err := dang.SchemaFromSDLFile(schemaFile)
	require.NoError(t, err)
	write("users/dang.toml", "[imports.Test]\nschema = "+strconv.Quote(filepath.ToSlash(schemaFile))+"\n")
	write("users/users.dang", "import Test\n\npub listUsers: [String!]! {\n  users.{{name}}.map { u => u.name }\n}\n\npub shout(s: String!): String! {\n  s.toUpper\n}\n\n"+
		"interface Source {\n  names: [String!]!\n}\n\ntype Remote implements Source {\n  pub names: [String!]! { listUsers }\n}\n\npub cached = users.{{name}}.length\n")
	main := "import HTML\nimport Live\nimport Users\n\n" +
		"type App implements Component[String!] {\n  names: [String!]! = []\n\n" +
		"  update(msg: String!): App! {\n    names = loaded\n    self\n  }\n\n" +
		"  view: Node[String!]! { p(shout(names.join(\", \"))) }\n}\n\nlet live = start(App)\n"
	helpers := "import Users\n\npub loaded: [String!]! {\n  Users.listUsers\n}\n\n" +
		"pub sourced(s: Source!): [String!]! {\n  s.names\n}\n\npub count: Int! {\n  Users.cached\n}\n"
	write("app/main.dang", main)
	write("app/helpers.dang", helpers)

	wants := []struct {
		line    int
		message string
	}{
		{4, "this reaches GraphQL outside a query block (`loaded` → `Users.listUsers` (users/users.dang:3) → reads `users.{{…}}`), but this module's `live` is compiled to JS, or run by a host"},
		// Through an interface, to a type of the library's.
		{8, "(`sourced` → `s.names` → `Remote.names` (users/users.dang:16) → `listUsers` (users/users.dang:3) → reads `users.{{…}}`)"},
		// Through a declaration of the library's, whose initializer reads.
		{12, "(`count` → `Users.cached` (users/users.dang:19) → reads `users.{{…}}`)"},
	}
	// As an editor analyzes again and again: keeping its std modules, and
	// the parses of unchanged files, which keep the modules they imported.
	std, parses := &sync.Map{}, &analysis.ParseCache{}
	for _, focus := range []string{"", "app/helpers.dang", "app/main.dang"} {
		for range 2 {
			a, err := analysis.Analyze(context.Background(), os.DirFS(root), "app", analysis.Options{
				Root: root,
				ImportConfigs: []dang.ImportConfig{
					{Name: "Test", Schema: schema},
					{Name: "Users", DangModuleDir: filepath.Join(root, "users")},
				},
				StdModuleCache: std,
				Parses:         parses,
				Focus:          focus,
			})
			require.NoError(t, err)
			diags := a.Diagnostics()
			if focus == "app/main.dang" {
				// The errors are the other file's.
				require.Empty(t, diags, "focus %q", focus)
				continue
			}
			require.Len(t, diags, len(wants), "focus %q", focus)
			for i, want := range wants {
				require.Equal(t, "app/helpers.dang", diags[i].Path)
				require.Contains(t, diags[i].Message, want.message)
				require.Equal(t, analysis.Pos{Line: want.line, Column: 3}, diags[i].Range.Start)
			}
		}
	}
}

// A library with top-level statements is compiled whole, so a live app
// importing it reaches all of it: reported at the import, each time the
// editor analyzes, with the library's module kept from an analysis before.
func TestDiagnosticsLiveLibraryStatements(t *testing.T) {
	root := t.TempDir()
	write := func(name, text string) {
		t.Helper()
		full := filepath.Join(root, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(t, os.WriteFile(full, []byte(text), 0o644))
	}
	schemaFile, err := filepath.Abs(filepath.Join("..", "..", "..", "tests", "gqlserver", "schema.graphqls"))
	require.NoError(t, err)
	schema, err := dang.SchemaFromSDLFile(schemaFile)
	require.NoError(t, err)
	write("users/dang.toml", "[imports.Test]\nschema = "+strconv.Quote(filepath.ToSlash(schemaFile))+"\n")
	write("users/users.dang", "import Test\n\npub listUsers: [String!]! {\n  users.{{name}}.map { u => u.name }\n}\n\npub fine = \"fine\"\n\nprint(\"loaded\")\n")
	write("app/main.dang", "import HTML\nimport Live\nimport Users\n\n"+
		"type App implements Component[String!] {\n  update(msg: String!): App! { self }\n\n"+
		"  view: Node[String!]! { p(fine) }\n}\n\nlet live = start(App)\n")

	std, parses := &sync.Map{}, &analysis.ParseCache{}
	for i := range 3 {
		a, err := analysis.Analyze(context.Background(), os.DirFS(root), "app", analysis.Options{
			Root: root,
			ImportConfigs: []dang.ImportConfig{
				{Name: "Test", Schema: schema},
				{Name: "Users", DangModuleDir: filepath.Join(root, "users")},
			},
			StdModuleCache: std,
			Parses:         parses,
			Focus:          "app/main.dang",
		})
		require.NoError(t, err)
		diags := a.Diagnostics()
		require.Len(t, diags, 1, "analysis %d", i)
		require.Contains(t, diags[0].Message, "(the top level of `Users` → `listUsers`, compiled with `Users`, which has top-level statements (users/users.dang:3) → reads `users.{{…}}`)")
		require.Equal(t, analysis.Pos{Line: 3, Column: 1}, diags[0].Range.Start)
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
