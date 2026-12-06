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
	require.NoError(t, build("--target", "web", "../../demos/live/todo", "-o", out))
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
// (TestBuildWeb: todo's declares none).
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

func TestBuildWebRefuses(t *testing.T) {
	assert.ErrorContains(t, build("--target", "web", "../../demos/live/todo"), "name it with -o")
	assert.ErrorContains(t, build("--target", "web", "../../demos/live/search", "-o", t.TempDir()), "dang serve")
	assert.ErrorContains(t, build("--target", "wasm", "../../demos/live/todo"), `unknown target "wasm"`)
}
