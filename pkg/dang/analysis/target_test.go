package analysis_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/vito/dang/v2/pkg/dang"
	"github.com/vito/dang/v2/pkg/dang/analysis"
)

func TestWebApplicationDiagnostics(t *testing.T) {
	files := map[string]string{
		"app/main.dang": "import Web\n",
		"app/view.dang": `import Web
import HTML
type App implements Component[Int!] {
  update(msg: Int!): App! { self }
  view: View[Int!]! { text(UUID.v4) }
}`,
	}
	// Adding an entry point changes the profile, but neither the target
	// nor the cached source of the sibling declaring the component.
	opts := analysis.Options{Target: dang.TargetWeb, Parses: &analysis.ParseCache{}, StdModuleCache: &sync.Map{}}
	library, err := analysis.Analyze(context.Background(), mapFS(files), "app", opts)
	require.NoError(t, err)
	require.Empty(t, library.Diagnostics())
	files["app/main.dang"] += "let app = start(App)\n"
	for _, focus := range []string{"", "app/view.dang"} {
		opts.Focus = focus
		a, err := analysis.Analyze(context.Background(), mapFS(files), "app", opts)
		require.NoError(t, err)
		require.Len(t, a.Diagnostics(), 1)
		require.Equal(t, "app/view.dang", a.Diagnostics()[0].Path)
		require.Contains(t, a.Diagnostics()[0].Message, "UUID.v4")
	}
}

// The hint of names.dang, which imports no Web: main.dang's import of it
// isn't names.dang's.
const queryAsDataHint = "on the web target this is a query, not its data: nothing is sent until a host fetches it, so return the query or pass it on, and compute with its data where it is fetched (a web app imports Web and emits `fetch(...).result { r => ... }`)"

// A directory is analysed for the target it declares: on the web target a
// GraphQL expression is a query, and using one as its data is a type error
// with a hint, in any file, focused or not. What the directory imports or
// names decides nothing: with no target it is a script, which reads.
func TestDiagnosticsOnTheWebTarget(t *testing.T) {
	schema, err := dang.SchemaFromSDLFile(filepath.Join("..", "..", "..", "tests", "gqlserver", "schema.graphqls"))
	require.NoError(t, err)
	files := map[string]string{
		"app/main.dang": "import Web\nimport Test\n\nfragment Named on User {{name}}\n\n" +
			"pub load: Task[[Named!]!]! { query { users.{{...Named}} } }\n\nlet app = true\n",
		"app/names.dang": "import Test\n\npub names = users.{{name}}.map { u => u.name }\n",
	}
	imports := []dang.ImportConfig{{Name: "Test", Schema: schema}}
	// As the LSP says it: the directory's dang.toml, in the context.
	declared := dang.ContextWithProjectConfig(context.Background(), "app/dang.toml", &dang.ProjectConfig{Target: dang.TargetWeb})

	for name, tc := range map[string]struct {
		ctx  context.Context
		opts analysis.Options
	}{
		"the option":             {context.Background(), analysis.Options{Target: dang.TargetWeb}},
		"the option, focused":    {context.Background(), analysis.Options{Target: dang.TargetWeb, Focus: "app/names.dang"}},
		"the dang.toml":          {declared, analysis.Options{}},
		"the dang.toml, focused": {declared, analysis.Options{Focus: "app/names.dang"}},
	} {
		t.Run(name, func(t *testing.T) {
			tc.opts.ImportConfigs = imports
			a, err := analysis.Analyze(tc.ctx, mapFS(files), "app", tc.opts)
			require.NoError(t, err)
			diags := a.Diagnostics()
			require.Len(t, diags, 1)
			require.Equal(t, "app/names.dang", diags[0].Path)
			require.Equal(t, analysis.SeverityError, diags[0].Severity)
			require.Equal(t, `field "map" not found in GraphQL.Query[[{name: String!}!]!]`, diags[0].Message)
			require.Equal(t, "query-as-data", diags[0].Pitfall)
			require.Equal(t, queryAsDataHint, diags[0].Hint)
			require.Equal(t, analysis.Pos{Line: 3, Column: len("pub names = ") + 1}, diags[0].Range.Start)
		})
	}

	// No target: a script, whatever it imports and names.
	for _, focus := range []string{"", "app/names.dang"} {
		a, err := analysis.Analyze(context.Background(), mapFS(files), "app", analysis.Options{ImportConfigs: imports, Focus: focus})
		require.NoError(t, err)
		require.Empty(t, a.Diagnostics(), "focus %q", focus)
	}
}

// Completion checks what is before the cursor for the target the directory
// was analysed for: on the web target a GraphQL expression completes as the
// query it is, and one on its way to a field as the object it selects from.
func TestCompleteOnTheWebTarget(t *testing.T) {
	schema, err := dang.SchemaFromSDLFile(filepath.Join("..", "..", "..", "tests", "gqlserver", "schema.graphqls"))
	require.NoError(t, err)
	src := mapFS(map[string]string{"main.dang": "import Test\n\npub names = users.{{name}}\n"})
	complete := func(t *testing.T, target dang.Target, input string) []string {
		t.Helper()
		a, err := analysis.Analyze(context.Background(), src, ".", analysis.Options{
			ImportConfigs: []dang.ImportConfig{{Name: "Test", Schema: schema}},
			Target:        target,
		})
		require.NoError(t, err)
		require.Empty(t, a.Diagnostics())
		require.Equal(t, target, a.Target)
		// As the LSP does: in the file's scope, which has its imports.
		ctx := dang.ContextWithTarget(context.Background(), a.Target)
		scope := a.ScopeAt("main.dang", analysis.Pos{Line: 3, Column: 1})
		got := analysis.Complete(ctx, scope, input, analysis.Pos{Line: 1, Column: len(input) + 1})
		return labels(got.Items)
	}

	// A query's members, not its data's: `.map` there is an error.
	web := complete(t, dang.TargetWeb, "users.{{name}}.")
	require.Contains(t, web, "document")
	require.NotContains(t, web, "map")
	require.Equal(t, web, complete(t, dang.TargetWeb, "names."))
	require.Equal(t, web, complete(t, dang.TargetWeb, "serverInfo.version."))
	// On the way to a field: the object's.
	require.Contains(t, complete(t, dang.TargetWeb, "serverInfo."), "version")
	require.Contains(t, complete(t, dang.TargetWeb, "Test.serverInfo."), "version")
	require.Contains(t, complete(t, dang.TargetWeb, "user(id: \"1\")."), "name")
	require.Contains(t, complete(t, dang.TargetWeb, "user("), "id")

	// A script's is its data.
	script := complete(t, "", "users.{{name}}.")
	require.Contains(t, script, "map")
	require.NotContains(t, script, "document")
	require.Contains(t, complete(t, "", "serverInfo."), "version")
}

func TestCompleteWebImportScopes(t *testing.T) {
	schema, err := dang.SchemaFromSDL(`type Query { hello: String! }`, "api.graphqls")
	require.NoError(t, err)
	ctx := dang.ContextWithTarget(context.Background(), dang.TargetWeb)
	for _, src := range []string{
		`import Test; f: String! { import Test; Test.hello.document }`,
		`type T { import Test; f: String! { Test.hello.document } }`,
		`f: String! { import Test; type Local { x: Int! }; Test.hello.document }`,
	} {
		a, err := analysis.Analyze(ctx, mapFS(map[string]string{"main.dang": src}), ".", analysis.Options{
			ImportConfigs: []dang.ImportConfig{{Name: "Test", Schema: schema}},
			Target:        dang.TargetWeb,
		})
		require.NoError(t, err)
		require.Empty(t, a.Diagnostics(), src)
		scope := a.ScopeAt("main.dang", at(t, src, "document", 0, 0))
		if strings.Contains(src, "type Local") {
			_, ok := scope.NamedType("Local")
			require.True(t, ok)
			_, ok = a.FileScope("main.dang").NamedType("Local")
			require.False(t, ok)
		}
		for _, input := range []string{"Test.hello.", "hello."} {
			got := analysis.Complete(ctx, scope, input, analysis.Pos{Line: 1, Column: len(input) + 1})
			require.Equal(t, []string{"api", "decode", "document", "request", "variables"}, labels(got.Items), "%s in %s", input, src)
		}
	}
}

// The editor's caches don't carry a library across targets: analysed alone,
// with no target, a library whose functions read GraphQL is fine; as an
// import of a web app it is checked for the web, which the app's import
// reports; and alone again it is fine again, in one session, edits or none.
func TestTargetAcrossAnalyses(t *testing.T) {
	schema, err := filepath.Abs(filepath.Join("..", "..", "..", "tests", "gqlserver", "schema.graphqls"))
	require.NoError(t, err)
	root := t.TempDir()
	test := "[imports.Test]\nschema = \"" + filepath.ToSlash(schema) + "\"\n"
	library := "import Test\n\npub listUsers: [String!]! {\n  users.{{name}}.map { u => u.name }\n}\n"
	app := "import Users\n\npub shown = listUsers\n"
	for path, text := range map[string]string{
		"users/dang.toml":  test,
		"users/users.dang": library,
		"app/dang.toml":    "target = \"web\"\n\n" + test + "\n[imports.Users]\npath = \"../users\"\n",
		"app/main.dang":    app,
		// The same library, imported by a script.
		"script/dang.toml": test + "\n[imports.Users]\npath = \"../users\"\n",
		"script/main.dang": app,
	} {
		full := filepath.Join(root, path)
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(t, os.WriteFile(full, []byte(text), 0o644))
	}

	// One session: the caches an editor keeps between analyses.
	parses, std, modules := &analysis.ParseCache{}, &sync.Map{}, &sync.Map{}
	analyze := func(t *testing.T, name, focus string) []analysis.Diagnostic {
		t.Helper()
		dir := filepath.Join(root, name)
		configPath, config, err := dang.FindProjectConfig(dir)
		require.NoError(t, err)
		ctx := dang.ContextWithProjectConfig(context.Background(), configPath, config)
		imports, err := dang.ResolveImportConfigs(ctx, config, dir)
		require.NoError(t, err)
		// An embedder may keep compiled modules between builds too.
		ctx = dang.WithDangModuleCache(ctx, modules)
		a, err := analysis.Analyze(ctx, os.DirFS(dir), ".", analysis.Options{
			Root:           dir,
			Focus:          focus,
			ImportConfigs:  imports,
			Parses:         parses,
			StdModuleCache: std,
		})
		require.NoError(t, err)
		return a.Diagnostics()
	}

	for round := range 2 {
		require.Empty(t, analyze(t, "users", "users.dang"), "the library alone, round %d", round)
		require.Empty(t, analyze(t, "script", "main.dang"), "a script importing it, round %d", round)

		// The library's error, where the app imports it: the editor shows
		// the app's file. Its use there fails quietly: listUsers isn't
		// "not found".
		diags := analyze(t, "app", "main.dang")
		require.Len(t, diags, 1, "round %d", round)
		require.Equal(t, "main.dang", diags[0].Path)
		require.Equal(t, analysis.Pos{Line: 1, Column: 1}, diags[0].Range.Start)
		require.Equal(t, filepath.Join(root, "users", "users.dang")+":4:3: `Users` (imported at app/main.dang:1) is checked for the web target: field \"map\" not found in GraphQL.Query[[{name: String!}!]!]", diags[0].Message)
		require.Equal(t, "query-as-data", diags[0].Pitfall)

		// Checking every file reports it in the library's.
		diags = analyze(t, "app", "")
		require.Len(t, diags, 1)
		require.Empty(t, diags[0].Path)
		require.Contains(t, diags[0].Message, "`Users` (imported at app/main.dang:1) is checked for the web target: field \"map\" not found")
	}

	// The app declaring no target any more, its files are checked again,
	// and the library with them: for a script.
	require.NoError(t, os.WriteFile(filepath.Join(root, "app", "dang.toml"), []byte(test+"\n[imports.Users]\npath = \"../users\"\n"), 0o644))
	require.Empty(t, analyze(t, "app", "main.dang"))
}
