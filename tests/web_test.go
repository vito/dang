package tests

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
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
//     three with that text, or accepted by all three with those warnings (go
//     test ./tests -update writes it);
//   - any other is accepted by all three, without a warning;
//   - the JS of one accepted, run under node, prints what the interpreter
//     printed: its asserts hold in both.
func TestWeb(t *testing.T) {
	shared, cases := webCases(t)
	// A golden is a case's: one left behind by a case renamed or deleted
	// fails.
	goldens, err := filepath.Glob(filepath.Join("testdata", "web", "*.golden"))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range goldens {
		name := strings.TrimSuffix(filepath.Base(path), ".golden")
		if !slices.ContainsFunc(cases, func(e os.DirEntry) bool { return caseName(e) == name }) {
			t.Errorf("%s is no case's golden: delete it", path)
		}
	}
	node, _ := exec.LookPath("node")
	for _, entry := range cases {
		name := caseName(entry)
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root, dir := stageWebCase(t, shared, entry)

			// warning is a context whose warnings go to w.
			warning := func(w *bytes.Buffer) context.Context {
				return ioctx.StderrToContext(context.Background(), w)
			}
			var printed, runWarned, loadWarned, jsWarned bytes.Buffer
			_, runErr := dang.RunDir(ioctx.StdoutToContext(warning(&runWarned), &printed), dir, false)
			mod, loadErr := dang.LoadDir(dang.ContextWithTarget(warning(&loadWarned), dang.TargetWeb), dir, dang.LoadOptions{})
			if loadErr == nil {
				mod.Close()
			}
			js, jsErr := dang.CompileJS(warning(&jsWarned), dir, dang.JSOptions{})

			verdict := func(warned bytes.Buffer, err error) string {
				said := warned.String()
				if err != nil {
					said += err.Error()
				}
				// Paths as the case is in the repository: web/<case>...
				return strings.ReplaceAll(ansiCodes.ReplaceAllString(said, ""), root+string(filepath.Separator), "")
			}
			want := verdict(runWarned, runErr)
			for what, got := range map[string]string{
				"LoadDir":   verdict(loadWarned, loadErr),
				"CompileJS": verdict(jsWarned, jsErr),
			} {
				if got != want {
					t.Errorf("%s and RunDir disagree\nRunDir:\n%s\n%s:\n%s", what, want, what, got)
				}
			}

			goldenFile := filepath.Join("web", name+".golden")
			_, err := os.Stat(filepath.Join("testdata", goldenFile))
			switch {
			case want != "" && err != nil && !golden.FlagUpdate():
				t.Fatalf("refused or warned of, and has no testdata/%s: if it should be, write it with -update\n%s", goldenFile, want)
			case want != "":
				golden.Assert(t, want, goldenFile)
			case err == nil:
				t.Fatalf("accepted, but testdata/%s holds what was said of it: delete it", goldenFile)
			}
			if runErr != nil || node == "" || t.Failed() {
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

// The input objects of web/input_objects.dang are the same in a script,
// which declares no target.
func TestWebInputObjectsInAScript(t *testing.T) {
	shared, cases := webCases(t)
	i := slices.IndexFunc(cases, func(e os.DirEntry) bool { return caseName(e) == "input_objects" })
	if i < 0 {
		t.Fatal("no web/input_objects.dang")
	}
	_, dir := stageWebCase(t, shared, cases[i])
	if _, err := dang.RunDir(dang.ContextOverridingTarget(context.Background(), ""), dir, false); err != nil {
		t.Fatal(err)
	}
}

// webCases reads web/: the files every case shares, and the cases, each a
// .dang file or a directory with a main.dang.
func webCases(t *testing.T) (shared, cases []os.DirEntry) {
	t.Helper()
	entries, err := os.ReadDir("web")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		_, err := os.Stat(filepath.Join("web", entry.Name(), "main.dang"))
		if strings.HasSuffix(entry.Name(), ".dang") || err == nil {
			cases = append(cases, entry)
		} else {
			shared = append(shared, entry)
		}
	}
	return shared, cases
}

func caseName(entry os.DirEntry) string {
	return strings.TrimSuffix(entry.Name(), ".dang")
}

// stageWebCase copies the case alone into a copy of web/ holding the shared
// files and no other case, so that a file case is its module's only file. It
// returns the copy's root and the case's module directory.
func stageWebCase(t *testing.T, shared []os.DirEntry, entry os.DirEntry) (root, dir string) {
	t.Helper()
	root = t.TempDir()
	web := filepath.Join(root, "web")
	for _, file := range shared {
		copyEntry(t, file, web)
	}
	copyEntry(t, entry, web)
	if entry.IsDir() {
		return root, filepath.Join(web, entry.Name())
	}
	return root, web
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
