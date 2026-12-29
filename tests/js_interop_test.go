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

	"github.com/vito/dang/v2/pkg/dang"
)

// buildAndRunJS compiles dir's main.dang to JS and runs it under node,
// returning what it prints, what it says on stderr, and how it exits.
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
	cmd := exec.Command(node, bundle)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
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

// TestJSCallbackOverflow: a callback running out of the JS engine's stack
// stops the program, as Dang code doing so anywhere does, rather than raising
// a JSError a rescue could take for the binding's.
func TestJSCallbackOverflow(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	dir := t.TempDir()
	for name, content := range map[string]string{
		"x.mjs": "export const call = (f) => f(1);\n",
		"main.dang": `import JS

@js(module: "./x.mjs")
call(&f(x: Int!): Int!): Int! {
  f(1)
}

deep(n: Int!): Int! {
  deep(n + 1) + 1
}

print(call { x => deep(x) } rescue { e: Error! => 0 })
`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, stderr, err := buildAndRunJS(t, node, dir)
	if err == nil || got != "" || !strings.Contains(stderr, jsRefusal) {
		t.Errorf("want it to stop with %q, got %v\n%s\n%s", jsRefusal, err, got, stderr)
	}
}
