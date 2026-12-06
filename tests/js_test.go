package tests

import (
	"bufio"
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/vito/dang/v2/pkg/dang"
	"github.com/vito/dang/v2/pkg/ioctx"
)

// jsRefusal is in what the JS backend's runtime raises where it fails
// loudly rather than give another answer than the interpreter.
const jsRefusal = "JS backend"

// TestJSConformance holds the JS backend (dang build --target js) to its
// contract with the interpreter (docs/lit/web-apps.md#js-contract): the same
// answer, or a loud failure. js_conformance.txt lists every tests/test_*.dang
// and test_* directory module with its status (see hack/js-conformance,
// which regenerates it):
//
//   - pass: compiles to JS, runs under node and prints exactly what the
//     interpreter prints;
//   - raises: prints a prefix of that, then stops with an error naming the
//     JS backend;
//   - compile, graphql: refused at build time, or not run here;
//   - fail, outdiff: a divergence, which is a bug, so the test fails.
//
// A test the file doesn't list fails too: a new test gets a status.
func TestJSConformance(t *testing.T) {
	statuses, err := readConformance("js_conformance.txt")
	if err != nil {
		t.Fatal(err)
	}
	tests, err := filepath.Glob("test_*")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range tests {
		if _, ok := statuses[name]; !ok {
			t.Errorf("%s is not in js_conformance.txt: run hack/js-conformance", name)
		}
	}
	var run []string
	for name, line := range statuses {
		switch line.status {
		case "pass", "raises":
			run = append(run, name)
		case "compile", "graphql":
		case "fail", "outdiff":
			t.Errorf("%s diverges under JS (%s: %s): the JS backend must give the interpreter's answer or fail loudly", name, line.status, line.why)
		default:
			t.Errorf("%s: unknown status %q in js_conformance.txt", name, line.status)
		}
	}
	slices.Sort(run)

	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	tmp := t.TempDir()
	for _, name := range run {
		status := statuses[name].status
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()

			var want bytes.Buffer
			var err error
			if strings.HasSuffix(name, ".dang") {
				err = dang.RunFile(ioctx.StdoutToContext(ctx, &want), name, false)
			} else {
				_, err = dang.RunDir(ioctx.StdoutToContext(ctx, &want), name, false)
			}
			if err != nil {
				t.Fatalf("interpreter: %v", err)
			}

			js, err := dang.CompileJS(ctx, name, dang.JSOptions{})
			if err != nil {
				t.Fatalf("compiling to JS: %v", err)
			}
			bundle := filepath.Join(tmp, strings.TrimSuffix(name, ".dang")+".js")
			if err := os.WriteFile(bundle, []byte(js), 0o644); err != nil {
				t.Fatal(err)
			}
			var got, stderr bytes.Buffer
			cmd := exec.Command(node, bundle)
			cmd.Stdout, cmd.Stderr = &got, &stderr
			runErr := cmd.Run()
			if status == "raises" {
				if runErr == nil || !strings.Contains(stderr.String(), jsRefusal) {
					t.Fatalf("want it to stop with %q, got %v\n%s", jsRefusal, runErr, stderr.String())
				}
				if !strings.HasPrefix(want.String(), got.String()) {
					t.Errorf("output before it stops differs\ninterpreter:\n%s\njs:\n%s", want.String(), got.String())
				}
				return
			}
			if runErr != nil {
				t.Fatalf("node: %v\n%s", runErr, stderr.String())
			}
			if got.String() != want.String() {
				t.Errorf("output differs\ninterpreter:\n%s\njs:\n%s", want.String(), got.String())
			}
		})
	}
}

// TestJSRefusalsAreNotRescued: where the JS backend can't give the
// interpreter's answer it stops the program, and no rescue catches that,
// which would give the rescue's answer instead.
func TestJSRefusalsAreNotRescued(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	for name, src := range map[string]string{
		"an ID or a String": `idOrElse(plain: Boolean!): String! {
  let v = if (plain) { "s" } else { "x" :: ID! }
  case (v) {
    i: ID! => "id"
    else => "other"
  }
}

print({ idOrElse(true) } rescue { e: Error! => "rescued" })
`,
		"an Int past 2^53": `let big = 9007199254740991

print({ toString(big + 1) } rescue { e: Error! => "rescued" })
`,
		"a Numeric through a function value": `halve[a: Numeric](x: a!): a! { x / 2 }

let f = &halve

print({ toString(f(7)) } rescue { e: Error! => "rescued" })
`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			file := filepath.Join(dir, "main.dang")
			if err := os.WriteFile(file, []byte(src), 0o644); err != nil {
				t.Fatal(err)
			}
			js, err := dang.CompileJS(context.Background(), file, dang.JSOptions{})
			if err != nil {
				t.Fatalf("compiling to JS: %v", err)
			}
			bundle := filepath.Join(dir, "main.js")
			if err := os.WriteFile(bundle, []byte(js), 0o644); err != nil {
				t.Fatal(err)
			}
			out, err := exec.Command(node, bundle).CombinedOutput()
			if err == nil || strings.Contains(string(out), "rescued") || !strings.Contains(string(out), jsRefusal) {
				t.Fatalf("want it stopped by the JS backend, unrescued; got %v\n%s", err, out)
			}
		})
	}
}

type conformanceLine struct {
	status, why string
}

// readConformance reads js_conformance.txt: "STATUS NAME[: WHY]" per line.
func readConformance(path string) (map[string]conformanceLine, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	lines := map[string]conformanceLine{}
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		status, rest, ok := strings.Cut(scanner.Text(), " ")
		if !ok {
			continue
		}
		name, why, _ := strings.Cut(rest, ": ")
		lines[strings.TrimSuffix(name, ":")] = conformanceLine{status, why}
	}
	return lines, scanner.Err()
}

// TestJSKnownDivergences pins down where the JS backend still gives another
// answer than the interpreter without failing loudly: the contract's known
// exceptions (docs/lit/web-apps.md#js-contract), each waiting on a rule for
// which answer is right. Each fixture under js_divergences runs on both and
// must print today's two answers, so that a fix shows up here: when one
// fails, require agreement instead (a test_*.dang does) and drop the
// exception from the docs.
func TestJSKnownDivergences(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	for _, tc := range []struct {
		name, dir   string
		interpreter string
		js          string
	}{
		{
			// Q-34: imports are scoped per file by the interpreter, per
			// module by the JS backend.
			name:        "imports",
			dir:         "js_divergences/imports",
			interpreter: "one two\n",
			js:          "one one\n",
		},
		{
			// Q-33: the response decoders, on responses that break the
			// schema.
			name: "decoders",
			dir:  "js_divergences/decoders",
			interpreter: `unmatched union member: raised: no inline fragment matched __typename "Comment"
null in a non-null field: raised: ObjectSelection.convertGraphQLResultToModule: converting field "name": null is not allowed for String
unknown enum value: SIDEWAYS
`,
			js: `unmatched union member: neither
null in a non-null field: [null]
unknown enum value: raised: invalid enum value "SIDEWAYS"
`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			var interp bytes.Buffer
			if _, err := dang.RunDir(ioctx.StdoutToContext(ctx, &interp), tc.dir, false); err != nil {
				t.Fatalf("interpreter: %v", err)
			}
			js, err := dang.CompileJS(ctx, tc.dir, dang.JSOptions{})
			if err != nil {
				t.Fatalf("compiling to JS: %v", err)
			}
			bundle := filepath.Join(t.TempDir(), "main.js")
			if err := os.WriteFile(bundle, []byte(js), 0o644); err != nil {
				t.Fatal(err)
			}
			out, err := exec.Command(node, bundle).CombinedOutput()
			if err != nil {
				t.Fatalf("node: %v\n%s", err, out)
			}
			if interp.String() == string(out) {
				t.Fatalf("the backends agree now:\n%s\nthe divergence is fixed: require agreement, and drop it from the contract's known exceptions", out)
			}
			if interp.String() != tc.interpreter {
				t.Errorf("the interpreter's answer changed\nwant:\n%s\ngot:\n%s", tc.interpreter, interp.String())
			}
			if string(out) != tc.js {
				t.Errorf("the JS backend's answer changed\nwant:\n%s\ngot:\n%s", tc.js, out)
			}
		})
	}
}

// TestJSBindingsDev: a development build (dang build --dev) deep-freezes
// what @js bindings receive, so a binding mutating its argument throws,
// which raises a JSError; a production build hands it a copy to mutate.
func TestJSBindingsDev(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	dir := t.TempDir()
	lib, err := filepath.Abs("importjs")
	if err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(dir, lib)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"dang.toml": "[imports.Text]\npath = " + strconv.Quote(filepath.ToSlash(rel)) + "\n",
		"main.dang": `import JS
import Text

print(sortInPlace([3, 1, 2]) rescue {
  e: JSError! => "${e.name}: ${e.message}"
})
print(mapAll([1, 2]) { x => "${x}" })
`,
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		dev  bool
		want string
	}{
		{false, "[1, 2, 3]\n[\"1\", \"2\"]\n"},
		{true, "TypeError: Cannot assign to read only property '0' of object '[object Array]'\n[\"1\", \"2\"]\n"},
	} {
		js, err := dang.CompileJS(context.Background(), filepath.Join(dir, "main.dang"), dang.JSOptions{Dev: tc.dev})
		if err != nil {
			t.Fatalf("dev=%v: compiling to JS: %v", tc.dev, err)
		}
		bundle := filepath.Join(dir, "main.js")
		if err := os.WriteFile(bundle, []byte(js), 0o644); err != nil {
			t.Fatal(err)
		}
		var got, stderr bytes.Buffer
		cmd := exec.Command(node, bundle)
		cmd.Stdout, cmd.Stderr = &got, &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("dev=%v: node: %v\n%s", tc.dev, err, stderr.String())
		}
		if got.String() != tc.want {
			t.Errorf("dev=%v: got\n%s\nwant\n%s", tc.dev, got.String(), tc.want)
		}
	}
}

// TestJSRefusesCodecScalars: a YAML or TOML value is validated by parsing
// it, which the JS backend can't do yet, so code that makes one from a
// computed String doesn't compile rather than accepting anything. Literal
// text is fine: the type checker validates it.
func TestJSRefusesCodecScalars(t *testing.T) {
	for name, tc := range map[string]struct {
		src     string
		refused bool
	}{
		"cast":    {"let s = \"a: [\"\nlet y = (s :: YAML!)\n", true},
		"list":    {"let s = \"a = 1\"\nlet xs = ([s] :: [TOML!]!)\n", true},
		"decode":  {"type Doc {\n  body: YAML!\n}\n\nlet d: Doc! = JSON.decode(\"{}\")\n", true},
		"literal": {"let x: TOML! = \"a = 1\"\nlet ys: [YAML!]! = [\"a: 1\", \"- b\"]\n", false},
	} {
		t.Run(name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "main.dang")
			if err := os.WriteFile(file, []byte(tc.src), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := dang.CompileJS(context.Background(), file, dang.JSOptions{})
			switch {
			case !tc.refused && err != nil:
				t.Fatalf("want it compiled, got %v", err)
			case tc.refused && (err == nil || !strings.Contains(err.Error(), "decoding are not supported by the JS backend yet")):
				t.Fatalf("want the codec refused, got %v", err)
			}
		})
	}
}
