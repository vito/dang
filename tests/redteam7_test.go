package tests

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vito/dang/v2/pkg/dang"
	"github.com/vito/dang/v2/pkg/ioctx"
)

// Round 7 red-team probes of the JS backend's contract: the interpreter's
// answer, or a loud error no rescue catches. Each snippet runs under the
// interpreter and, compiled to JS, under node.

type r7Outcome struct {
	interp, js string
}

func r7Run(t *testing.T, node, src string) r7Outcome {
	t.Helper()
	dir := t.TempDir()
	file := filepath.Join(dir, "main.dang")
	if err := os.WriteFile(file, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var out bytes.Buffer
	var o r7Outcome
	if err := dang.RunFile(ioctx.StdoutToContext(ctx, &out), file, false); err != nil {
		t.Fatalf("interpreter: %v", err)
	}
	o.interp = strings.TrimSpace(out.String())
	js, err := dang.CompileJS(ctx, file, dang.JSOptions{})
	if err != nil {
		t.Fatalf("compiling to JS: %v", err)
	}
	bundle := filepath.Join(dir, "main.js")
	if err := os.WriteFile(bundle, []byte(js), 0o644); err != nil {
		t.Fatal(err)
	}
	var got, stderr bytes.Buffer
	cmd := exec.Command(node, bundle)
	cmd.Stdout, cmd.Stderr = &got, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("node: %v\n%s", err, stderr.String())
	}
	o.js = strings.TrimSpace(got.String())
	return o
}

// DEFECT (the JS backend's regexps aren't RE2). $re in js/runtime.js
// rewrites a Go pattern into a JS RegExp by text, and where the two engines
// read the same pattern differently, JS gives another answer, silently:
// `\s` takes NBSP and \v, (?U) is dropped, \p{Greek} falls back to a
// non-Unicode RegExp where it means "p{Greek}", \A under (?m) becomes a
// line start, an escaped backslash before A is rewritten, `$1x` in a
// template is a literal, and a flag group mid-pattern is an error the
// program's own rescue catches. TestJSConformance has no case of any.
// An Int past 2^53 decoded from JSON is refused by JS with an error a
// rescue catches too, against TestJSRefusalsAreNotRescued's rule. Every
// constant pattern RE2 refuses is refused at check time by both, which
// holds.
func TestRedteam7JSDiverges(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	for name, tc := range map[string]struct{ src, interp, js string }{
		`\s and NBSP`:      {"print(\"a\\u00a0b\".containsMatch(`\\s`))\nprint(\"a\\vb\".containsMatch(`\\s`))", "false\nfalse", "true\ntrue"},
		"ungreedy flag":    {"print(\"aaa\".match(`(?U)a+`)!.string)", "a", "aaa"},
		`\p{Greek}`:        {"print(\"α\".containsMatch(`\\p{Greek}`))", "true", "false"},
		`multiline \A`:     {"print(\"x\\nfoo\".containsMatch(`(?m)\\Afoo`))", "false", "true"},
		`escaped \\A`:      {"print(\"a\\\\Ab\".containsMatch(`a\\\\Ab`))", "true", "false"},
		"template $1x":     {"print(\"ab\".replaceMatches(`(a)`, \"$1x\"))", "b", "$<1x>b"},
		"mid-pattern flag": {"print({ toString(\"aB\".containsMatch(`a(?i)b`)) } rescue { e: Error! => \"rescued\" })", "true", "rescued"},
		"decoded Int past 2^53": {
			`print({ toString(JSON.decode("[9007199254740993]") :: [Int!]!) } rescue { e: Error! => "rescued: " + e.message })`,
			"[9007199254740993]",
			"rescued: [0]: integer 9007199254740993 is outside the JS backend's 53-bit Int range",
		},
		"U+FFFF shown": {`print(toString(["\uffff"]).length)`, "10", "5"},
	} {
		t.Run(name, func(t *testing.T) {
			o := r7Run(t, node, tc.src)
			if o.interp != tc.interp || o.js != tc.js {
				t.Errorf("interp %q (want %q), js %q (want %q)", o.interp, tc.interp, o.js, tc.js)
			}
		})
	}
}

// Holds: what the round 7 probes found the two backends agree on.
func TestRedteam7JSAgrees(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	for name, src := range map[string]string{
		"list values":     "let xs: [Int!]! = [1, 2]\nlet ys: [Int]! = xs\nys[0] = null\nlet zs = [[1], [2]]\nlet inner = zs[0]!\nzs[0]![0] = 8\nprint(\"${xs} ${ys} ${inner} ${zs}\")",
		"findIndex":       "print([3, 4, 5].findIndex { x => x > 3 })\nprint([3].findIndex { x => x > 9 })",
		"floats":          "print([1.0, 0.1 + 0.2, 1e21, 1.5e-7, 100000000000000000000.0, -0.0])\nprint(JSON.encode([1.0, 1e21, 0.5]))",
		"ints":            "print([-7 / 2, -7 % 2, 7 % -2])\nprint(JSON.decode(\"[1.0, 1e2]\") :: [Int!]!)",
		"strings":         "print([\"héllo\".length, \"😀x\".length, \"İ\".toLower.length, \"a😀b\".split(\"\").length])\nprint(\"ß\".toUpper)\nprint(\"😀\" < \"\\uFFFF\")",
		"datetime":        "print(DateTime(\"2026-01-01T00:00:00.9999Z\"))\nprint({ toString(DateTime(\"2026-01-01T00:00:00Z\\n\")) } rescue { e: Error! => \"raised\" })",
		`\z and $`:        "print(\"a\\n\".containsMatch(`a\\z`))\nprint(\"a\\n\".containsMatch(`a$`))",
	} {
		t.Run(name, func(t *testing.T) {
			o := r7Run(t, node, src)
			if o.interp != o.js {
				t.Errorf("interp:\n%s\njs:\n%s", o.interp, o.js)
			}
		})
	}
}
