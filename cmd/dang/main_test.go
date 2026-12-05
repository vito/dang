package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// dang --target checks and runs a module for a target its dang.toml doesn't
// declare, and asks it to declare nothing: a library's author sees what a
// build importing it for that target sees.
func TestRunTarget(t *testing.T) {
	schema, err := filepath.Abs("../../tests/gqlserver/schema.graphqls")
	require.NoError(t, err)
	module := func(config string) string {
		dir := t.TempDir()
		imports := "\n[imports.Test]\nschema = \"" + filepath.ToSlash(schema) + "\"\n"
		require.NoError(t, os.WriteFile(filepath.Join(dir, "dang.toml"), []byte(config+imports), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "main.dang"), []byte("import Test\n\npub who: String! {\n  primaryUser.{{name}}.name\n}\n"), 0o644))
		return dir
	}
	check := func(dir, target string) error {
		return run(context.Background(), Config{File: dir, Target: target})
	}
	const queryAsData = "on the web target this is a query, not its data"

	// A script's library, checked for the web.
	library := module("")
	require.NoError(t, check(library, ""))
	require.NoError(t, check(library, "script"))
	err = check(library, "web")
	require.ErrorContains(t, err, queryAsData)
	assert.NotContains(t, err.Error(), "doesn't declare")

	// A web library, checked for a script.
	library = module("target = \"web\"\n")
	assert.ErrorContains(t, check(library, ""), queryAsData)
	assert.ErrorContains(t, check(library, "web"), queryAsData)
	require.NoError(t, check(library, "script"))

	assert.ErrorContains(t, check(library, "js"), `unknown target "js" (web and script are supported)`)
}
