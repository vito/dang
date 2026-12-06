package analysis_test

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/vito/dang/v2/pkg/dang"
	"github.com/vito/dang/v2/pkg/dang/analysis"
)

// Probes of the editor on the web target from the red team's side,
// asserting what happens at this commit.

// DEFECT (documented as a known limit of #354, and the staleness of round
// 5): a library changing under a web app. With the caches a language
// server keeps, the app's analysis keeps the library it imported when its
// own files were last parsed. The library starts computing with GraphQL,
// which the web target refuses: `dang serve` refuses the app, and the
// editor goes on showing it clean, focused or not, until the importing
// file is edited or the server restarts. The other way round heals: a
// library that failed to compile isn't kept, so its fix is seen.
func TestRedteamEditorKeepsAStaleLibraryOnTheWebTarget(t *testing.T) {
	schema, err := filepath.Abs(filepath.Join("..", "..", "..", "tests", "gqlserver", "schema.graphqls"))
	require.NoError(t, err)
	root := t.TempDir()
	write := func(path, text string) {
		t.Helper()
		full := filepath.Join(root, path)
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(t, os.WriteFile(full, []byte(text), 0o644))
	}
	test := "[imports.Test]\nschema = \"" + filepath.ToSlash(schema) + "\"\n"
	const (
		describes = "import Test\n\npub everyone = GraphQL.query { users.{{name}} }\n"
		computes  = "import Test\n\npub everyone = GraphQL.query { users.{{name}} }\n\npub names: [String!]! {\n  users.{{name}}.map { u => u.name }\n}\n"
	)
	write("users/dang.toml", test)
	write("users/users.dang", describes)
	write("app/dang.toml", "target = \"web\"\n\n"+test+"\n[imports.Users]\npath = \"../users\"\n")
	write("app/main.dang", "import Users\n\npub shown = Users.everyone\n")

	parses, std := &analysis.ParseCache{}, &sync.Map{}
	editor := func(focus string) []analysis.Diagnostic {
		t.Helper()
		dir := filepath.Join(root, "app")
		configPath, config, err := dang.FindProjectConfig(dir)
		require.NoError(t, err)
		ctx := dang.ContextWithProjectConfig(context.Background(), configPath, config)
		imports, err := dang.ResolveImportConfigs(ctx, config, dir)
		require.NoError(t, err)
		a, err := analysis.Analyze(ctx, os.DirFS(dir), ".", analysis.Options{
			Root: dir, Focus: focus, ImportConfigs: imports, Parses: parses, StdModuleCache: std,
		})
		require.NoError(t, err)
		return a.Diagnostics()
	}
	command := func() error {
		mod, err := dang.LoadDir(context.Background(), filepath.Join(root, "app"), dang.LoadOptions{})
		if err == nil {
			mod.Close()
		}
		return err
	}

	require.Empty(t, editor("main.dang"))
	require.NoError(t, command())

	// The library starts computing with GraphQL.
	write("users/users.dang", computes)
	require.ErrorContains(t, command(), "is checked for the web target: field \"map\" not found")
	require.Empty(t, editor("main.dang"), "the editor saw the library change")
	require.Empty(t, editor(""), "the editor saw the library change, unfocused")

	// A new session sees it.
	parses, std = &analysis.ParseCache{}, &sync.Map{}
	require.NotEmpty(t, editor("main.dang"))

	// The fix is seen: a library that failed to compile isn't kept.
	write("users/users.dang", describes)
	require.NoError(t, command())
	require.Empty(t, editor("main.dang"))
}

// Holds: completion on the web target follows a mutation as it does a
// query. On its way to a field it offers the Mutation's fields and their
// arguments; once it is one, the Mutation's members.
func TestRedteamCompleteMutationsOnTheWebTarget(t *testing.T) {
	schema, err := dang.SchemaFromSDLFile(filepath.Join("..", "..", "..", "tests", "gqlserver", "schema.graphqls"))
	require.NoError(t, err)
	src := mapFS(map[string]string{"main.dang": "import Test\n\npub gone = Mutation.deleteUser(id: \"1\")\n"})
	a, err := analysis.Analyze(context.Background(), src, ".", analysis.Options{
		ImportConfigs: []dang.ImportConfig{{Name: "Test", Schema: schema}},
		Target:        dang.TargetWeb,
	})
	require.NoError(t, err)
	require.Empty(t, a.Diagnostics())
	complete := func(input string) []string {
		t.Helper()
		ctx := dang.ContextWithTarget(context.Background(), a.Target)
		scope := a.ScopeAt("main.dang", analysis.Pos{Line: 3, Column: 1})
		return labels(analysis.Complete(ctx, scope, input, analysis.Pos{Line: 1, Column: len(input) + 1}).Items)
	}
	require.Contains(t, complete("Mutation."), "deleteUser")
	require.Contains(t, complete("Test.Mutation."), "createUser")
	require.Contains(t, complete("Mutation.deleteUser("), "id")
	require.Contains(t, complete("Mutation.createUser(input: {{name: \"a\", email: \"b\", age: null :: Int}})."), "name")
	members := complete("Mutation.deleteUser(id: \"1\").")
	require.Contains(t, members, "document")
	require.Equal(t, members, complete("gone."))
}
