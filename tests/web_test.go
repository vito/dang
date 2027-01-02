package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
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
//     printed: its asserts hold in both;
//   - none sends a request, which on the web target only a host does.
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
			requests := serveWebCase(t, root)
			defer func() {
				if sent := requests(); len(sent) != 0 {
					t.Errorf("sent %q", sent)
				}
			}()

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

// TestWebDemos runs web_demos/*, modules testing the libraries and apps of
// demos, which they import from where they are: by the interpreter, and compiled
// to JS.
func TestWebDemos(t *testing.T) {
	dirs, err := filepath.Glob(filepath.Join("web_demos", "*"))
	if err != nil || len(dirs) == 0 {
		t.Fatalf("no web_demos: %v", err)
	}
	for _, dir := range dirs {
		t.Run(filepath.Base(dir), func(t *testing.T) {
			var printed bytes.Buffer
			if _, err := dang.RunDir(ioctx.StdoutToContext(context.Background(), &printed), dir, false); err != nil {
				t.Error(err)
			}
			node, err := exec.LookPath("node")
			if err != nil {
				t.Skip("node is not installed")
			}
			js, err := dang.CompileJS(context.Background(), dir, dang.JSOptions{})
			if err != nil {
				t.Fatal(err)
			}
			bundle := filepath.Join(t.TempDir(), "main.js")
			if err := os.WriteFile(bundle, []byte(js), 0o644); err != nil {
				t.Fatal(err)
			}
			out, err := exec.Command(node, bundle).CombinedOutput()
			if err != nil {
				t.Fatalf("node: %v\n%s", err, out)
			}
			if filepath.Base(dir) == "task" {
				// Count builders even when they raise, and transforms even when discarded.
				const once = "onSuccess\nonError\nto Ok\nto Err\nto chain\nto chain\n" +
					"mapped fallback\nmapped fallback\nmapped Ada\nmapped fallback\n"
				if printed.String() != once || string(out) != once {
					t.Errorf("terminal calls: interpreter %q, JS %q, want %q", printed.String(), out, once)
				}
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

// In a script, which declares no target, asserting a query or a mutation is
// refused in the same words, less the web target's advice, and what is
// accepted of one does the same. Neither sends a request; asserting the
// Boolean! a GraphQL expression reads does, as it always did.
func TestWebAssertInAScript(t *testing.T) {
	ctx := dang.ContextOverridingTarget(context.Background(), "")
	shared, cases := webCases(t)
	stage := func(t *testing.T, name string) (dir string, requests func() []string) {
		t.Helper()
		i := slices.IndexFunc(cases, func(e os.DirEntry) bool { return caseName(e) == name })
		if i < 0 {
			t.Fatalf("no web/%s.dang", name)
		}
		root, dir := stageWebCase(t, shared, cases[i])
		return dir, serveWebCase(t, root)
	}

	t.Run("accepts", func(t *testing.T) {
		dir, requests := stage(t, "assert_accepts")
		var out bytes.Buffer
		if _, err := dang.RunDir(ioctx.StdoutToContext(ctx, &out), dir, false); err != nil {
			t.Fatal(err)
		}
		if want := "passed\nfailed\nfailed\npassed\nfailed\n"; out.String() != want {
			t.Errorf("printed %q, want %q", out.String(), want)
		}
		if sent := requests(); len(sent) != 0 {
			t.Errorf("sent %q", sent)
		}
	})

	t.Run("refuses", func(t *testing.T) {
		dir, requests := stage(t, "operations_in_assert")
		onWeb, err := os.ReadFile(filepath.Join("testdata", "web", "operations_in_assert.golden"))
		if err != nil {
			t.Fatal(err)
		}
		messages := regexp.MustCompile(`(?m)^Error: .*$`)
		want := messages.FindAllString(string(onWeb), -1)
		// (CompileJS checks a script for the web target, as TestWeb does.)
		_, runErr := dang.RunDir(ctx, dir, false)
		mod, loadErr := dang.LoadDir(ctx, dir, dang.LoadOptions{})
		if loadErr == nil {
			mod.Close()
		}
		for what, err := range map[string]error{"RunDir": runErr, "LoadDir": loadErr} {
			if err == nil {
				t.Errorf("%s accepted them", what)
				continue
			}
			got := ansiCodes.ReplaceAllString(err.Error(), "")
			if messages := messages.FindAllString(got, -1); len(want) == 0 || !slices.Equal(messages, want) {
				t.Errorf("%s says\n%s\nwant\n%s", what, strings.Join(messages, "\n"), strings.Join(want, "\n"))
			}
			if strings.Contains(got, "web target") {
				t.Errorf("%s advises a script on the web target\n%s", what, got)
			}
		}
		if sent := requests(); len(sent) != 0 {
			t.Errorf("sent %q", sent)
		}
	})

	t.Run("reads", func(t *testing.T) {
		dir, requests := stage(t, "assert_accepts")
		src := "import Test\n\nassert { isAdmin }\nassert { Mutation.removeUser(name: \"ann\") }\n"
		if err := os.WriteFile(filepath.Join(dir, "assert_accepts.dang"), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		// JS reads nothing itself, so it can't run this.
		if _, err := dang.CompileJS(ctx, dir, dang.JSOptions{}); err == nil {
			t.Error("CompileJS accepted it")
		}
		if sent := requests(); len(sent) != 0 {
			t.Errorf("compiling it sent %q", sent)
		}
		if _, err := dang.RunDir(ctx, dir, false); err != nil {
			t.Fatal(err)
		}
		if sent := requests(); len(sent) != 2 || !strings.Contains(sent[0], "isAdmin") || !strings.Contains(sent[1], "removeUser") {
			t.Errorf("sent %q, want the query and then the mutation, once each", sent)
		}
	})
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

// serveWebCase gives web/dang.toml's Test import, in the copy at root, an
// endpoint that answers whether isAdmin and removeUser are true, and returns
// a function listing the documents it was sent. A case with a dang.toml of its
// own has no endpoint, so sending anything fails there.
func serveWebCase(t *testing.T, root string) func() []string {
	t.Helper()
	var mu sync.Mutex
	var sent []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Query string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		sent = append(sent, req.Query)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data": {"isAdmin": true, "removeUser": true}}`)
	}))
	t.Cleanup(server.Close)
	config := filepath.Join(root, "web", "dang.toml")
	data, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	const test = "[imports.Test]\n"
	if !bytes.Contains(data, []byte(test)) {
		t.Fatal("web/dang.toml imports no Test")
	}
	data = bytes.Replace(data, []byte(test), fmt.Appendf(nil, "%sendpoint = %q\n", test, server.URL), 1)
	if err := os.WriteFile(config, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(sent)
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
