package tests

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vito/dang/v2/pkg/dang"
)

// buildAndRunJS compiles dir's main.dang to JS and runs it under node,
// returning what it prints, what it says on stderr, and how it exits. Not
// finishing in 10 seconds fails the test: that is no way to stop.
func buildAndRunJS(t *testing.T, node, dir string) (string, string, error) {
	t.Helper()
	js, err := dang.CompileJS(context.Background(), filepath.Join(dir, "main.dang"), dang.JSOptions{})
	if err != nil {
		t.Fatalf("compiling to JS: %v", err)
	}
	bundle := filepath.Join(dir, "main.js")
	if err := os.WriteFile(bundle, []byte(js), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, bundle)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("node didn't finish: %v\n%.600s", ctx.Err(), stderr.String())
	}
	return stdout.String(), stderr.String(), err
}

// lookAlikes is a binding module whose text is full of what looks like module
// syntax, and whose exports each return some of it.
const lookAlikes = "#!/usr/bin/env node\n" +
	"/*\nexport const commented = 1\n*/\n" +
	"export const template = () => `first\nexport const sample = 1\n  export { sample }\nimport x from \"y\"\nexport default x\nawait x\n`;\n" +
	"export const substituted = () => `a ${[1, 2].map((n) => `\nexport const inner${n} = ${{ n }.n}\n`).join(\"}\")}\nexport const after = 1`;\n" +
	"export const raw = () => String.raw`\\n${1}\r\nexport {\\`}`;\n" +
	"const quoted = \"export {\\\nexport const c = 1\"\n" +
	"const slashes = /[/`]export \\/{/.source + 8 / 2 / 1\n" +
	"const self = typeof this\n" +
	"export {\n  quoted as text, // export { nothing }\n  joined,\n  line,\n}\n" +
	"(function () { hoisted = self })()\n" +
	"var hoisted\n" +
	"function joined() { return [quoted, slashes, hoisted].join(\"|\"); }\n" +
	"function line() { return new Error().stack.split(\"\\n\")[1].match(/:(\\d+):\\d+\\)?$/)[1] - lineOf; }\n" +
	"const lineOf = new Error().stack.split(\"\\n\")[1].match(/:(\\d+):\\d+\\)?$/)[1];\n" +
	"export const one = () => \"1\", two = () => `export const two = ${one()}\n`\n"

// TestJSInlinedModule: what a binding's module holds means the same inlined in
// the bundle as in the module node imports, byte for byte.
func TestJSInlinedModule(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	dir := t.TempDir()
	names := []string{"template", "substituted", "raw", "joined", "one", "two"}
	var main strings.Builder
	main.WriteString("import JS\n")
	for _, name := range names {
		fmt.Fprintf(&main, "\n@js(module: \"./x.mjs\")\n%s: String! {\n  raise \"JS only\"\n}\n", name)
	}
	main.WriteString("\n@js(module: \"./x.mjs\")\nline: Int! {\n  raise \"JS only\"\n}\n\n")
	for _, name := range append(names, "line") {
		fmt.Fprintf(&main, "print(%s)\n", name)
	}
	for name, content := range map[string]string{
		"x.mjs":     lookAlikes,
		"main.dang": main.String(),
		"native.mjs": "import * as x from \"./x.mjs\";\n" +
			"for (const name of " + strings.ReplaceAll(fmt.Sprintf("%q", append(names, "line")), "\" \"", "\", \"") + ") process.stdout.write(x[name]() + \"\\n\");\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := exec.Command(node, filepath.Join(dir, "native.mjs")).CombinedOutput()
	if err != nil {
		t.Fatalf("native: %v\n%s", err, want)
	}
	if !strings.Contains(string(want), "\nexport const sample = 1\n") {
		t.Fatalf("the module doesn't hold what this tests:\n%s", want)
	}
	got, stderr, err := buildAndRunJS(t, node, dir)
	if err != nil {
		t.Fatalf("bundle: %v\n%s", err, stderr)
	}
	if got != string(want) {
		t.Errorf("the bundle differs from the module\nmodule:\n%q\nbundle:\n%q", want, got)
	}
}

// TestJSCallbackStops: a callback the JS backend can't answer for, as it runs
// out of the JS engine's stack or of exact integers, stops the program, as Dang
// code doing so anywhere does. Nothing takes that for an error it can handle:
// not a rescue, nor the binding's own catch.
func TestJSCallbackStops(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	for callback, body := range map[string]string{
		"overflow":             "deep(x)",
		"past 2^53":            "9007199254740991 + x - 2",
		"overflow, nested":     "call { y => deep(y) }",
		"past 2^53, nested":    "call { y => 9007199254740991 + y - 2 }",
		"then an error raised": "call { y => if (y == 1) { 9007199254740991 + y } else { raise \"no\" } }",
		// "calls again" would print, if the callback ran again.
		"then printing":           "if (x == 1) { 9007199254740991 + x } else { print(x)\n x }",
		"overflow, then printing": "if (x == 1) { deep(x) } else { print(x)\n x }",
	} {
		for binding, js := range map[string]string{
			"calls":       "(f) => f(1)",
			"catches":     "(f) => { try { return f(1) } catch { return 0 } }",
			"throws anew": "(f) => { try { return f(1) } catch { throw new Error('mine') } }",
			"calls again": "(f) => { try { return f(1) } catch { try { return f(2) } catch { return 0 } } }",
		} {
			t.Run(callback+"/"+binding, func(t *testing.T) {
				dir := t.TempDir()
				for name, content := range map[string]string{
					"x.mjs": "export const call = " + js + ";\n",
					"main.dang": `import JS

@js(module: "./x.mjs")
call(&f(x: Int!): Int!): Int! {
  f(1)
}

deep(n: Int!): Int! {
  deep(n + 1) + 1
}

print(call { x => ` + body + ` } rescue { e: Error! => 0 })
`,
				} {
					if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				got, stderr, err := buildAndRunJS(t, node, dir)
				if err == nil || got != "" || !strings.Contains(stderr, jsRefusal) {
					t.Errorf("want it to stop with %q, got %v\n%s\n%.600s", jsRefusal, err, got, stderr)
				}
			})
		}
	}
	t.Run("depths", func(t *testing.T) { testJSCallbackDepths(t, node) })
}

// testJSCallbackDepths: a binding called as the JS engine's stack runs out gives
// the interpreter's answer or stops the program, wherever in the runtime, the
// binding or its callback that happens. How deep that is depends on the engine,
// so either will do at any depth, but nothing else.
func testJSCallbackDepths(t *testing.T, node string) {
	deadline := time.Now().Add(2 * time.Minute)

	const calls = "(f) => f(1)"
	const catches = "(f) => { try { return f(1) } catch { return 0 } }"
	const walk = `walk(n: Int!): Int! {
  if (n == 0) { 0 } else { call { x => walk(n - 1) + 1 } }
}

`
	const down = `down(n: Int!): Int! {
  if (n == 0) { %s } else { down(n - 1) + 1 }
}

`
	// answers reports whether js answers at depth n, or else stops as it must.
	answers := func(t *testing.T, js, src string, n int) bool {
		t.Helper()
		t.Logf("%s at %d", t.Name(), n)
		if time.Now().After(deadline) {
			t.Fatal("out of time")
		}
		dir := t.TempDir()
		for name, content := range map[string]string{
			"x.mjs": "export const call = " + js + ";\n",
			"main.dang": `import JS

@js(module: "./x.mjs")
call(&f(x: Int!): Int!): Int! {
  f(1)
}

` + fmt.Sprintf(src, n),
		} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		got, stderr, err := buildAndRunJS(t, node, dir)
		if err == nil && got == fmt.Sprintf("%d\n", n) {
			return true
		}
		if err == nil || got != "" || !strings.Contains(stderr, jsRefusal) {
			t.Errorf("at %d: want %d, or a stop with %q, got %v\n%s\n%.600s", n, n, jsRefusal, err, got, stderr)
		}
		return false
	}

	for name, tc := range map[string]struct{ js, src string }{
		"the binding catches": {catches, walk + "print(walk(%d))\n"},
		"Dang rescues":        {calls, walk + "print(walk(%d) rescue { e: Error! => -1 })\n"},
	} {
		t.Run(name, func(t *testing.T) {
			answered := 0
			for n := 600; n <= 1800; n += 40 {
				if answers(t, tc.js, tc.src, n) {
					answered++
				}
			}
			t.Logf("answered at %d depths", answered)
		})
	}

	// These go wrong, if they do, at the few depths after the last that fits.
	for name, tc := range map[string]struct{ js, src string }{
		"the binding catches where the stack ends": {catches, strings.Replace(down, "%s", "call { x => x - 1 }", 1) + "print(down(%d))\n"},
		"Dang rescues where the stack ends":        {calls, strings.Replace(down, "%s", "call { x => x - 1 }", 1) + "print(down(%d) rescue { e: Error! => -1 })\n"},
		// The first toUpper compiles a regexp, which V8 fails to do there with an
		// error of its own.
		"a regexp where the stack ends": {catches, strings.Replace(down, "%s", `"ab".toUpper.length - 2`, 1) + "print(call { x => down(%d) })\n"},
	} {
		t.Run(name, func(t *testing.T) {
			fits, stops := 100, 9900
			for fits+1 < stops {
				if mid := (fits + stops) / 2; answers(t, tc.js, tc.src, mid) {
					fits = mid
				} else {
					stops = mid
				}
			}
			for n := stops; n < stops+15; n++ {
				answers(t, tc.js, tc.src, n)
			}
		})
	}
}
