package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func build(args ...string) error {
	cmd := buildCmd()
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs(args)
	return cmd.ExecuteContext(context.Background())
}

func TestBuildWeb(t *testing.T) {
	out := filepath.Join(t.TempDir(), "site")
	require.NoError(t, build("--target", "web", "../../demos/web/todo", "-o", out))
	for _, name := range []string{"index.html", "app.js", "client.js", "style.css"} {
		_, err := os.Stat(filepath.Join(out, name))
		assert.NoError(t, err, name)
	}
	index, err := os.ReadFile(filepath.Join(out, "index.html"))
	require.NoError(t, err)
	assert.Contains(t, string(index), `<script src="app.js"></script>`)
}

// dang build builds for the web target, whatever the module declares: one
// importing GraphQL must declare it in its dang.toml, where `dang <dir>` and
// the editor read it, and one importing none needs no dang.toml for it
// (TestBuildWebRefusesAmbient: an app without a config).
func TestBuildTarget(t *testing.T) {
	schema, err := filepath.Abs("../../tests/gqlserver/schema.graphqls")
	require.NoError(t, err)
	imports := "\n[imports.Test]\nschema = \"" + filepath.ToSlash(schema) + "\"\n"
	module := func(config, source string) string {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "dang.toml"), []byte(config+imports), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "main.dang"), []byte(source), 0o644))
		return dir
	}
	const queries = "import Test\n\npub who = primaryUser.{{name}}\n"

	undeclared := module("", queries)
	for _, target := range []string{"js", "web"} {
		err := build("--target", target, undeclared, "-o", filepath.Join(t.TempDir(), "out"))
		assert.ErrorContains(t, err, "Test is a GraphQL import in a build for the web target (dang serve, dang build), which "+filepath.Join(undeclared, "dang.toml")+" doesn't declare: add `target = \"web\"` at its top level", target)
	}

	// Declared, a GraphQL expression compiles to the query it describes.
	out := filepath.Join(t.TempDir(), "out.js")
	require.NoError(t, build("--target", "js", module("target = \"web\"\n", queries), "-o", out))
	js, err := os.ReadFile(out)
	require.NoError(t, err)
	assert.Contains(t, string(js), `$gqQuery("Test"`)

	// Used as its data, it is the checker's error, not the backend's.
	err = build("--target", "js", module("target = \"web\"\n", "import Test\n\npub who: String! {\n  primaryUser.{{name}}.name\n}\n"), "-o", out)
	assert.ErrorContains(t, err, `field "name" not found in GraphQL.Query[{name: String!}!]`)
	assert.ErrorContains(t, err, "on the web target this is a query, not its data")
}

// A JavaScript file alone has no place for what a library ships to the page, so
// a module needing any is refused, and nothing written.
func TestBuildJSRefusesHostCommands(t *testing.T) {
	for name, call := range map[string]string{
		"called":              `hostNotify("./x.mjs", "go", {{}})`,
		"selected":            `Web.{{c: hostNotify("./x.mjs", "go", {{}}, rendered: false)}}.c`,
		"selected, answering": `Web.{{hostCommand("./x.mjs", "go", {{}}, decode: { r => 1 })}}.hostCommand.discard`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(dir, "x.mjs"), []byte("export const go = 1;\n"), 0o644))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "main.dang"), []byte("import Web\n\npub go: Cmd[Int!]! {\n  "+call+"\n}\n"), 0o644))
			out := filepath.Join(t.TempDir(), "out.js")
			err := build("--target", "js", dir, "-o", out)
			assert.ErrorContains(t, err, "the page has to load ./x.mjs for this, and --target js writes the program alone")
			assert.ErrorContains(t, err, "main.dang:4:")
			assert.NoFileExists(t, out)
		})
	}
}

func TestBuildWebRefusesAmbient(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "main.dang")
	require.NoError(t, os.WriteFile(src, []byte(`import HTML
import Web

type App implements Component[Int!] {
  update(msg: Int!): App! { self }
  view: View[Int!]! { text(UUID.v7) }
}
let app = start(App)
`), 0o644))
	out := filepath.Join(t.TempDir(), "site")
	require.ErrorContains(t, build("--target", "web", dir, "-o", out), "UUID.v7")
	assert.NoDirExists(t, out)
	cmd := checkCmd()
	cmd.SetArgs([]string{"--target", "web", dir})
	require.ErrorContains(t, cmd.ExecuteContext(context.Background()), "UUID.v7")
}

func TestBuildWebRefuses(t *testing.T) {
	assert.ErrorContains(t, build("--target", "web", "../../demos/web/todo"), "name it with -o")
	assert.ErrorContains(t, build("--target", "web", "../../demos/web/search", "-o", t.TempDir()), "dang serve")
	assert.ErrorContains(t, build("--target", "wasm", "../../demos/web/todo"), `unknown target "wasm"`)
}
