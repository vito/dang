package dang

// Round 7 probes from r4-dagger: how a Dagger embedder and a Dagger script
// fare at the tip. Not part of the suite.

import (
	"bytes"
	"context"

	"github.com/vito/dang/v2/pkg/ioctx"
	"os"
	"path/filepath"
	"testing"
)

func r7Client() *scriptClient {
	return &scriptClient{handle: func(ctx context.Context, q string) (any, error) {
		return map[string]any{
			"base": map[string]any{"stdout": "hi", "id": "c1", "withFile": map[string]any{"stdout": "hi", "id": "c2"}},
			"file": map[string]any{"id": "f1", "sync": "f1"},
		}, nil
	}}
}

func r7Ctx(t *testing.T, client *scriptClient) context.Context {
	schema, err := SchemaFromSDL(runAheadSchema, "runahead.graphqls")
	if err != nil {
		t.Fatal(err)
	}
	return ContextWithImportConfigs(context.Background(), ImportConfig{
		Name:       "Test",
		Schema:     schema,
		Client:     client,
		AutoImport: true,
	})
}

// A Dagger module (no dang.toml of its own) under a repository whose root
// dang.toml declares the web target, loaded the way the Dagger SDK does.
func TestR7EmbedderUnderWebToml(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "dang.toml"), []byte("target = \"web\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mod := filepath.Join(root, "ci")
	if err := os.MkdirAll(mod, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mod, "main.dang"), []byte("pub greeting: String! {\n  base.stdout\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	client := r7Client()
	ctx := r7Ctx(t, client)
	m, err := LoadDir(ctx, mod, LoadOptions{})
	if err != nil {
		t.Errorf("PROBE embedder under web dang.toml: refused:\n%s", ansiCodes.ReplaceAllString(err.Error(), ""))
		return
	}
	defer m.Close()
	val, _, err := m.Eval(ctx, "", "greeting")
	t.Errorf("PROBE embedder under web dang.toml: accepted: %v %v sent=%v", val, err, client.sent())
}

// What the accepted web cases print.
func TestR7WebCasesPrint(t *testing.T) {
	for _, name := range []string{"r7_publish_fetch", "r7_node_qualified"} {
		var out bytes.Buffer
		_, err := RunDir(ioctx.StdoutToContext(context.Background(), &out), filepath.Join("..", "..", "tests", "web", name), false)
		msg := ""
		if err != nil {
			msg = ansiCodes.ReplaceAllString(err.Error(), "")
		}
		t.Errorf("PROBE %s:\n%s\nerr: %s", name, out.String(), msg)
	}
}

// A script's effect as a statement, and sync as a statement, still run.
func TestR7ScriptStatementsRun(t *testing.T) {
	client := r7Client()
	ctx := r7Ctx(t, client)
	m, err := LoadDir(ctx, t.TempDir(), LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	_, _, err = m.Eval(ctx, "", "file(name: \"a\").sync\nbase.stdout\n\"done\"")
	t.Errorf("PROBE script statements: err=%v sent=%q", err, client.sent())
}
