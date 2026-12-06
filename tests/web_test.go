package tests

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/vito/dang/v2/pkg/dang"
	"github.com/vito/dang/v2/pkg/ioctx"
	"gotest.tools/v3/golden"
)

var ansiCodes = regexp.MustCompile("\x1b\\[[0-9;]*m")

// TestWeb runs the web target's cases, web/*: each a module that
// web/dang.toml governs, declaring `target = "web"` and importing Test (from
// web/schema.graphqls) and Users (web/users). A case is a .dang file, or a
// directory with a main.dang for one that needs more: a dang.toml of its own,
// a library of its own beside it. The rest of web/ is shared by every case.
//
// Each case is built as every command builds it: run by the interpreter
// (dang <dir>), loaded by a host to serve it from the server (dang serve
// --server), and compiled to JS (dang serve, dang build). They must agree:
//
//   - a case with a golden, testdata/web/<case>.golden, is refused by all
//     three with that text (go test ./tests -update writes it);
//   - any other is accepted by all three, and its JS, run under node, prints
//     what the interpreter printed: its asserts hold in both.
func TestWeb(t *testing.T) {
	entries, err := os.ReadDir("web")
	if err != nil {
		t.Fatal(err)
	}
	var shared, cases []os.DirEntry
	for _, entry := range entries {
		_, err := os.Stat(filepath.Join("web", entry.Name(), "main.dang"))
		if strings.HasSuffix(entry.Name(), ".dang") || err == nil {
			cases = append(cases, entry)
		} else {
			shared = append(shared, entry)
		}
	}
	node, _ := exec.LookPath("node")
	for _, entry := range cases {
		name := strings.TrimSuffix(entry.Name(), ".dang")
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// The case is built alone, in a copy of web/ holding the shared
			// files and no other case: a file case is its module's only file.
			root := t.TempDir()
			web := filepath.Join(root, "web")
			for _, file := range shared {
				copyEntry(t, file, web)
			}
			copyEntry(t, entry, web)
			dir := web
			if entry.IsDir() {
				dir = filepath.Join(web, name)
			}

			ctx := context.Background()
			var printed bytes.Buffer
			_, runErr := dang.RunDir(ioctx.StdoutToContext(ctx, &printed), dir, false)
			mod, loadErr := dang.LoadDir(dang.ContextWithTarget(ctx, dang.TargetWeb), dir, dang.LoadOptions{})
			if loadErr == nil {
				mod.Close()
			}
			js, jsErr := dang.CompileJS(ctx, dir, dang.JSOptions{})

			verdict := func(err error) string {
				if err == nil {
					return ""
				}
				// Paths as the case is in the repository: web/<case>...
				return strings.ReplaceAll(ansiCodes.ReplaceAllString(err.Error(), ""), root+string(filepath.Separator), "")
			}
			want := verdict(runErr)
			for what, err := range map[string]error{"LoadDir": loadErr, "CompileJS": jsErr} {
				if got := verdict(err); got != want {
					t.Errorf("%s and RunDir disagree\nRunDir:\n%s\n%s:\n%s", what, want, what, got)
				}
			}

			goldenFile := filepath.Join("web", name+".golden")
			if runErr != nil {
				golden.Assert(t, want, goldenFile)
				return
			}
			if _, err := os.Stat(filepath.Join("testdata", goldenFile)); err == nil {
				t.Fatalf("accepted, but testdata/%s holds the error it was refused with: delete it", goldenFile)
			}
			if node == "" || t.Failed() {
				return
			}
			bundle := filepath.Join(root, "main.js")
			if err := os.WriteFile(bundle, []byte(js), 0o644); err != nil {
				t.Fatal(err)
			}
			var out, stderr bytes.Buffer
			cmd := exec.Command(node, bundle)
			cmd.Stdout, cmd.Stderr = &out, &stderr
			if err := cmd.Run(); err != nil {
				t.Fatalf("node: %v\n%s", err, stderr.String())
			}
			if out.String() != printed.String() {
				t.Errorf("output differs\ninterpreter:\n%s\njs:\n%s", printed.String(), out.String())
			}
		})
	}
}

// copyEntry copies the file or directory entry of web/ into dir.
func copyEntry(t *testing.T, entry os.DirEntry, dir string) {
	t.Helper()
	from, to := filepath.Join("web", entry.Name()), filepath.Join(dir, entry.Name())
	if entry.IsDir() {
		if err := os.CopyFS(to, os.DirFS(from)); err != nil {
			t.Fatal(err)
		}
		return
	}
	data, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, data, 0o644); err != nil {
		t.Fatal(err)
	}
}
