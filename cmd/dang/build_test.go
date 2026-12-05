package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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
	require.NoError(t, build("--target", "web", "../../demos/live/todo", "-o", out))
	for _, name := range []string{"index.html", "app.js", "client.js", "style.css"} {
		_, err := os.Stat(filepath.Join(out, name))
		assert.NoError(t, err, name)
	}
	index, err := os.ReadFile(filepath.Join(out, "index.html"))
	require.NoError(t, err)
	assert.Contains(t, string(index), `<script src="app.js"></script>`)
}

func TestBuildWebRefuses(t *testing.T) {
	assert.ErrorContains(t, build("--target", "web", "../../demos/live/todo"), "name it with -o")
	assert.ErrorContains(t, build("--target", "web", "../../demos/ghdash", "-o", t.TempDir()), "dang serve")
	assert.ErrorContains(t, build("--target", "wasm", "../../demos/live/todo"), `unknown target "wasm"`)
}

// A live app whose update calls a library function that reads GraphQL is
// refused by the build as by every other command: by the checker, at the
// app's call, with the way to the read, before the JS backend sees it.
// The interpreter, running or checking the directory (dang <dir>), says the
// same.
func TestBuildRefusesWaiting(t *testing.T) {
	root := t.TempDir()
	schema, err := filepath.Abs("../../tests/gqlserver/schema.graphqls")
	require.NoError(t, err)
	test := "[imports.Test]\nschema = " + strconv.Quote(filepath.ToSlash(schema)) + "\n"
	for name, content := range map[string]string{
		"users/dang.toml":  test,
		"users/users.dang": "import Test\n\npub namesNow: [String!]! {\n  users.{{name}}.map { u => u.name }\n}\n\npub shout(s: String!): String! {\n  s.toUpper\n}\n",
		"app/dang.toml":    "[imports.Users]\npath = \"../users\"\n",
		"app/main.dang": "import HTML\nimport Live\nimport Users\n\n" +
			"type App implements Component[String!] {\n  names: [String!]! = []\n\n" +
			"  update(msg: String!): App! {\n    names = Users.namesNow\n    self\n  }\n\n" +
			"  view: Node[String!]! { p(shout(names.join(\", \"))) }\n}\n\nlet live = start(App)\n",
	} {
		path := filepath.Join(root, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
	}
	app := filepath.Join(root, "app")
	const want = "this reaches GraphQL outside a query block (`App.update` → `Users.namesNow` (users/users.dang:3) → reads `users.{{…}}`), but this module's `live` is compiled to JS, or run by a host, where code can't wait for a response"
	errs := map[string]error{
		"build --target js":  build("--target", "js", app),
		"build --target web": build("--target", "web", app, "-o", filepath.Join(root, "site")),
		"dang <dir>":         run(context.Background(), Config{File: app}),
	}
	for what, err := range errs {
		require.ErrorContains(t, err, want, what)
		// A source frame at the app's call, not the backend's bare
		// filename.
		assert.Contains(t, err.Error(), "names = Users.namesNow", what)
		assert.NotContains(t, err.Error(), "js: unsupported", what)
		assert.Equal(t, errs["dang <dir>"].Error(), err.Error(), what)
	}

	// The library's reading function unused, the app builds.
	main := filepath.Join(app, "main.dang")
	src, err := os.ReadFile(main)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(main, []byte(strings.Replace(string(src), "names = Users.namesNow", "names = [shout(msg)]", 1)), 0o644))
	require.NoError(t, build("--target", "web", app, "-o", filepath.Join(root, "site")))
}
