package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func check(args ...string) error {
	cmd := checkCmd()
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs(args)
	return cmd.ExecuteContext(context.Background())
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644))
	}
}

// dang check checks a module or a file as dang <path> does before running
// it, and runs nothing: neither its top level nor an imported module's.
func TestCheck(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"lib/lib.dang":  "pub greeting = \"hi\"\n\nraise \"lib ran\"\n",
		"app/dang.toml": "[imports.Lib]\npath = \"../lib\"\n",
		"app/main.dang": "import Lib\n\nprint(Lib.greeting)\nraise \"app ran\"\n",
		"script.dang":   "print(\"hi\")\nraise \"script ran\"\n",
		"bad/main.dang": "pub x: Int! = \"no\"\n",
		"bad.dang":      "pub x: Int! = \"no\"\n",
	})
	app, script := filepath.Join(root, "app"), filepath.Join(root, "script.dang")

	require.NoError(t, check(app))
	require.NoError(t, check(script))
	// Running them is what raises.
	assert.ErrorContains(t, run(context.Background(), Config{File: app}), "lib ran")
	assert.ErrorContains(t, run(context.Background(), Config{File: script}), "script ran")

	// A type error is reported as running would report it.
	for _, bad := range []string{filepath.Join(root, "bad"), filepath.Join(root, "bad.dang")} {
		err := check(bad)
		require.Error(t, err, bad)
		assert.Equal(t, run(context.Background(), Config{File: bad}).Error(), err.Error(), bad)
	}

	assert.ErrorContains(t, check(filepath.Join(root, "missing")), "failed to access path")
	assert.Error(t, check())
}

// dang check --target checks a module for a target its dang.toml doesn't
// declare, and asks it to declare nothing: a library's author sees what a
// build importing it for that target sees.
func TestCheckTarget(t *testing.T) {
	schema, err := filepath.Abs("../../tests/gqlserver/schema.graphqls")
	require.NoError(t, err)
	module := func(config string) string {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{
			"dang.toml": config + "\n[imports.Test]\nschema = \"" + filepath.ToSlash(schema) + "\"\n",
			"main.dang": "import Test\n\npub who: String! {\n  primaryUser.{{name}}.name\n}\n",
		})
		return dir
	}
	checkFor := func(dir, target string) error {
		if target == "" {
			return check(dir)
		}
		return check("--target", target, dir)
	}
	const queryAsData = "on the web target this is a query, not its data"

	// A script's library, checked for the web.
	library := module("")
	require.NoError(t, checkFor(library, ""))
	require.NoError(t, checkFor(library, "script"))
	err = checkFor(library, "web")
	require.ErrorContains(t, err, queryAsData)
	assert.NotContains(t, err.Error(), "doesn't declare")

	// A web library, checked for a script.
	library = module("target = \"web\"\n")
	assert.ErrorContains(t, checkFor(library, ""), queryAsData)
	assert.ErrorContains(t, checkFor(library, "web"), queryAsData)
	require.NoError(t, checkFor(library, "script"))

	assert.ErrorContains(t, checkFor(library, "js"), `unknown target "js" (web and script are supported)`)
}

// Checking a module for the web target says the target is experimental.
func TestCheckWebTargetNotice(t *testing.T) {
	web, plain := t.TempDir(), t.TempDir()
	writeFiles(t, web, map[string]string{"dang.toml": "target = \"web\"\n", "main.dang": "pub x = 1\n"})
	writeFiles(t, plain, map[string]string{"main.dang": "pub x = 1\n"})
	stderr := func(args ...string) string {
		webTargetNoticeOnce = sync.Once{}
		var out bytes.Buffer
		cmd := checkCmd()
		cmd.SetOut(&bytes.Buffer{})
		cmd.SetErr(&out)
		cmd.SetArgs(args)
		require.NoError(t, cmd.ExecuteContext(context.Background()))
		return out.String()
	}
	assert.Equal(t, webTargetNotice+"\n", stderr(web))
	assert.Equal(t, webTargetNotice+"\n", stderr("--target", "web", plain))
	assert.Empty(t, stderr(plain))
	assert.Empty(t, stderr("--target", "script", web))
}
