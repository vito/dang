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

func TestBuildWebRefuses(t *testing.T) {
	assert.ErrorContains(t, build("--target", "web", "../../demos/live/todo"), "name it with -o")
	assert.ErrorContains(t, build("--target", "web", "../../demos/live/search", "-o", t.TempDir()), "dang serve")
	assert.ErrorContains(t, build("--target", "wasm", "../../demos/live/todo"), `unknown target "wasm"`)
}
