package dang

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestInlineESModule(t *testing.T) {
	for name, tc := range map[string]struct {
		src     string
		exports map[string]string
		body    string
		err     string
	}{
		"declarations": {
			src: "export function f(x) { return x; }\nexport async function g() {}\nexport function* h() {}\n" +
				"export const a = 1;\nexport let b = 2;\nexport var c = 3;\nexport class D {}\n",
			exports: map[string]string{"f": "f", "g": "g", "h": "h", "a": "a", "b": "b", "c": "c", "D": "D"},
			body: "function f(x) { return x; }\nasync function g() {}\nfunction* h() {}\n" +
				"const a = 1;\nlet b = 2;\nvar c = 3;\nclass D {}\n",
		},
		"lists": {
			src:     "function f() {}\nconst g = 1;\nexport { f, g as gee };\nexport {\n  f as eff,\n};\n",
			exports: map[string]string{"f": "f", "gee": "g", "eff": "f"},
			body:    "function f() {}\nconst g = 1;\n\n\n\n\n",
		},
		"indented and look-alikes": {
			src:     "  export function f() {}\nconst exports = {};\nconst importance = 1;\nimportance;\nconst x = import(\"./y.mjs\");\n",
			exports: map[string]string{"f": "f"},
			body:    "  function f() {}\nconst exports = {};\nconst importance = 1;\nimportance;\nconst x = import(\"./y.mjs\");\n",
		},
		"import":           {src: "import { x } from \"./x.mjs\";\n", err: "line 1: a binding module can't import"},
		"import namespace": {src: "import * as x from \"./x.mjs\";\n", err: "can't import"},
		"import bare":      {src: "import \"./x.mjs\";\n", err: "can't import"},
		"default":          {src: "export default function f() {}\n", err: "default exports aren't supported"},
		"star":             {src: "export * from \"./x.mjs\";\n", err: "re-exports aren't supported"},
		"from":             {src: "export { x } from \"./x.mjs\";\n", err: "re-exports aren't supported"},
		"destructuring":    {src: "export const { a, b } = o;\n", err: "line 1: unsupported export"},
		"duplicate":        {src: "export function f() {}\nexport { f };\n", err: "line 2: f is exported twice"},
		"unterminated":     {src: "export { f,\n", err: "unterminated export list"},
	} {
		t.Run(name, func(t *testing.T) {
			body, exports, err := inlineESModule(tc.src)
			if tc.err != "" {
				require.ErrorContains(t, err, tc.err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.exports, exports)
			require.Equal(t, tc.body, body)
		})
	}
}

// A block parameter's directives are checked like an argument's.
func TestBlockParamDirectivesChecked(t *testing.T) {
	dir := writeFiles(t, map[string]string{"main.dang": "pub f(&q: Int! @bogus): Int! { q }\n\nprint(f { 1 })\n"})
	err := RunFile(context.Background(), filepath.Join(dir, "main.dang"), false)
	require.ErrorContains(t, err, "directive @bogus not declared")
}

// writeFiles writes files (path -> content) under a fresh directory.
func writeFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for path, content := range files {
		full := filepath.Join(dir, path)
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(t, os.WriteFile(full, []byte(content), 0o644))
	}
	return dir
}

// clockModule is a binding module with a JS-only function, and a function
// of its own reaching it.
var clockModule = map[string]string{
	"clock/clock.dang": `import JS

@js(module: "./clock.mjs", only: true)
pub now: String! {
  raise "JS only"
}

pub stamp(label: String!): String! {
  label + " at " + now
}

pub plain: String! {
  "plain"
}
`,
	"clock/clock.mjs": "export function now() { return \"12:00\"; }\n",
	"app/dang.toml":   "[imports.Clock]\npath = \"../clock\"\n",
}

func clockApp(t *testing.T, main string) string {
	t.Helper()
	files := map[string]string{"app/main.dang": main}
	for k, v := range clockModule {
		files[k] = v
	}
	return filepath.Join(writeFiles(t, files), "app")
}

// The interpreter refuses code reaching a @js(only: true) binding when it
// checks the program, wherever the binding is reached from; code that only
// could reach one is fine until something runs it.
func TestJSOnlyReach(t *testing.T) {
	const refused = "is a @js(only: true) binding"
	for name, tc := range map[string]struct {
		main string
		// script runs main.dang with RunFile, dir the directory with
		// RunDir, and host loads it with LoadDir, whose host may call
		// its public functions.
		script, dir, host string
	}{
		"direct": {
			main:   "import Clock\n\nprint(now)\n",
			script: refused, dir: refused, host: refused,
		},
		"through a module function": {
			main:   "import Clock\n\nprint(stamp(\"x\"))\n",
			script: "through `stamp`", dir: "through `stamp`", host: "through `stamp`",
		},
		"through a block": {
			main:   "import Clock\n\nprint([1].map { x => now })\n",
			script: refused, dir: refused, host: refused,
		},
		"through a stored reference": {
			main:   "import Clock\n\nlet f = &now\nprint(f())\n",
			script: refused, dir: refused, host: refused,
		},
		"through a statics field": {
			main:   "import Clock\n\ntype T {\n  self {\n    at: String! = now\n  }\n}\n\nprint(T.at)\n",
			script: refused, dir: refused, host: refused,
		},
		// Field defaults run wherever a value is made, so declaring the
		// type is reaching them.
		"through a field default": {
			main:   "import Clock\n\ntype T {\n  at: String! = now\n}\n\nprint(plain)\n",
			script: "through `T`", dir: "through `T`", host: "through `T`",
		},
		"through an interface": {
			main: "import Clock\n\ninterface Named {\n  name: String!\n}\n\n" +
				"type A implements Named {\n  pub name: String! {\n    now\n  }\n}\n\n" +
				"let n: Named! = A()\nprint(n.name)\n",
			script: "through `Named.name` → `A.name`", dir: "through `Named.name` → `A.name`", host: "through `Named.name` → `A.name`",
		},
		"through a structural interface": {
			main: "import Clock\n\ninterface Named {\n  name: String!\n}\n\n" +
				"type B {\n  pub name: String! {\n    stamp(\"b\")\n  }\n}\n\n" +
				"let n: Named! = B()\nprint(n.name)\n",
			script: "through `Named.name` → `B.name` → `stamp`", dir: refused, host: refused,
		},
		"through an interface, unreached": {
			main: "import Clock\n\ninterface Named {\n  name: String!\n}\n\n" +
				"type A implements Named {\n  pub name: String! {\n    now\n  }\n}\n\n" +
				"type C implements Named {\n  pub name: String! {\n    \"c\"\n  }\n}\n\n" +
				"let later(n: Named!): String! {\n  n.name\n}\n\nprint(C().name)\n",
		},
		"unreached": {
			main: "import Clock\n\nlet later: String! {\n  stamp(\"x\")\n}\n\nprint(plain)\n",
		},
		"exported": {
			main: "import Clock\n\npub view: String! {\n  stamp(\"x\")\n}\n\nprint(plain)\n",
			host: "through `view` → `stamp`",
		},
	} {
		t.Run(name, func(t *testing.T) {
			check := func(what, want string, err error) {
				t.Helper()
				if want == "" {
					require.NoError(t, err, what)
					return
				}
				require.Error(t, err, what)
				require.Contains(t, err.Error(), refused, what)
				require.Contains(t, err.Error(), want, what)
			}
			app := clockApp(t, tc.main)
			ctx := context.Background()
			check("RunFile", tc.script, RunFile(ctx, filepath.Join(app, "main.dang"), false))
			_, err := RunDir(ctx, app, false)
			check("RunDir", tc.dir, err)
			mod, err := LoadDir(ctx, app, LoadOptions{})
			if err == nil {
				mod.Close()
			}
			check("LoadDir", tc.host, err)
			// The JS backend compiles them all.
			_, err = CompileJS(ctx, app, JSOptions{})
			require.NoError(t, err, "CompileJS")
		})
	}
}

// A host's snippets are interpreted too: they may not reach a JS-only
// binding, through the module's code or otherwise.
func TestJSOnlyReachFromSnippets(t *testing.T) {
	app := clockApp(t, "import Clock\n\nlet helper: String! {\n  stamp(\"x\")\n}\n\nlet fine: String! {\n  plain\n}\n")
	ctx := context.Background()
	mod, err := LoadDir(ctx, app, LoadOptions{})
	require.NoError(t, err)
	defer mod.Close()
	v, _, err := mod.Eval(ctx, "", "fine")
	require.NoError(t, err)
	require.Contains(t, v.String(), "plain")
	_, _, err = mod.Eval(ctx, "", "helper")
	require.ErrorContains(t, err, "this reaches `now` through `helper` → `stamp`")
}

// A program's own directive named @js is just a directive: its functions'
// blocks aren't held to anything.
func TestOwnJSDirective(t *testing.T) {
	dir := writeFiles(t, map[string]string{"main.dang": `directive @js(module: String!) on FIELD_DEFINITION

@js(module: "./x.mjs")
pub keep(&f(x: Int!): String!): String! {
  f(1)
}

let total = 0
print(keep { x =>
  total += x
  "${x}"
})
`})
	require.NoError(t, RunFile(context.Background(), filepath.Join(dir, "main.dang"), false))
	// Nor is it a binding to the JS backend: f's body compiles as usual.
	js, err := CompileJS(context.Background(), filepath.Join(dir, "main.dang"), JSOptions{})
	require.NoError(t, err)
	require.NotContains(t, js, "x.mjs")
}

// @js and JSError are std JS's: without `import JS` they aren't declared.
func TestJSDirectivesNeedImport(t *testing.T) {
	for name, tc := range map[string]struct{ dang, want string }{
		"@js":     {"@js(module: \"./x.mjs\")\npub f: Int! {\n  1\n}\n", "directive @js not declared"},
		"JSError": {"print(JSError(message: \"m\", name: \"n\").name)\n", "JSError"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := writeFiles(t, map[string]string{"main.dang": tc.dang})
			err := RunFile(context.Background(), filepath.Join(dir, "main.dang"), false)
			require.ErrorContains(t, err, tc.want)

			imported := writeFiles(t, map[string]string{"main.dang": "import JS\n\n" + tc.dang})
			require.NoError(t, RunFile(context.Background(), filepath.Join(imported, "main.dang"), false))
		})
	}
}

// @JS.js, qualified by the import, is std JS's @js all the same.
func TestQualifiedJSDirective(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"main.dang": "import JS\n\npub f: Int! @JS.js(module: \"./x.mjs\", only: true) {\n  1\n}\n\nprint(f)\n",
		"x.mjs":     "export function f() { return 1; }\n",
	})
	main := filepath.Join(dir, "main.dang")
	err := RunFile(context.Background(), main, false)
	require.ErrorContains(t, err, "is a @js(only: true) binding")

	js, err := CompileJS(context.Background(), main, JSOptions{})
	require.NoError(t, err)
	require.Contains(t, js, "x.mjs")
}

// A binding the JS backend can't compile is a compile error naming why.
func TestJSBindingCompileErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		dang, js, want string
		// checker marks what the type checker refuses, the interpreter
		// too, rather than the JS backend.
		checker bool
	}{
		"unknown export": {
			dang: "@js(module: \"./x.mjs\")\npub f: Int! {\n  1\n}\n",
			js:   "export function g() { return 1; }\n",
			want: "x.mjs does not export f (for @js binding f)",
		},
		"missing module": {
			dang: "@js(module: \"./nope.mjs\")\npub f: Int! {\n  1\n}\n",
			want: "@js module: open",
		},
		"module imports": {
			dang: "@js(module: \"./x.mjs\")\npub f: Int! {\n  1\n}\n",
			js:   "import { g } from \"./g.mjs\";\nexport function f() { return g(); }\n",
			want: "@js module x.mjs: line 1: a binding module can't import",
		},
		"type variable": {
			dang: "@js(module: \"./x.mjs\")\npub f(x: a): a {\n  x\n}\n",
			js:   "export function f(x) { return x; }\n",
			want: "a type variable can't be checked at runtime",
		},
		"interface": {
			dang: "interface Named {\n  name: String!\n}\n\n@js(module: \"./x.mjs\")\npub f: Named! {\n  raise \"no\"\n}\n",
			js:   "export function f() { return {}; }\n",
			want: "Named is an interface or union",
		},
		"interface field": {
			dang: "interface Named {\n  name: String!\n}\n\ntype Holder {\n  pub n: Named!\n}\n\n" +
				"@js(module: \"./x.mjs\")\npub f: Holder! {\n  raise \"no\"\n}\n",
			js:   "export function f() { return {}; }\n",
			want: "Named is an interface or union",
		},
		"private field": {
			dang: "type Acct {\n  let id: Int!\n  pub name: String!\n}\n\n" +
				"@js(module: \"./x.mjs\")\npub f: Acct! {\n  Acct(id: 1, name: \"a\")\n}\n",
			js:   "export function f() { return { name: \"a\" }; }\n",
			want: "Acct's constructor needs its private field id",
		},
		"top-level await": {
			dang: "@js(module: \"./x.mjs\")\npub f: Int! {\n  1\n}\n",
			js:   "const one = await Promise.resolve(1);\nexport function f() { return one; }\n",
			want: "line 1: top-level await isn't supported",
		},
		"not a function": {
			dang: "@js(module: \"./x.mjs\")\npub f: Int! = 1\n",
			js:   "export const f = 1;\n",
			want: "@js binds functions, and f is not one",
		},
		// Placements the type checker refuses, for both backends.
		"method": {
			dang:    "type T {\n  @js(module: \"./x.mjs\")\n  pub f: Int! {\n    1\n  }\n}\n\npub t: Int! {\n  T.f\n}\n",
			js:      "export function f() { return 1; }\n",
			want:    "@js binds top-level functions, not methods, statics or local functions like T.f",
			checker: true,
		},
		"static": {
			dang:    "type T {\n  self {\n    @js(module: \"./x.mjs\")\n    pub f: Int! {\n      1\n    }\n  }\n}\n\npub t: Int! {\n  T.f\n}\n",
			js:      "export function f() { return 1; }\n",
			want:    "@js binds top-level functions, not methods, statics or local functions like",
			checker: true,
		},
		"local": {
			dang:    "pub t: Int! {\n  @js(module: \"./x.mjs\")\n  let f: Int! {\n    1\n  }\n  f\n}\n",
			js:      "export function f() { return 1; }\n",
			want:    "@js binds top-level functions, not methods, statics or local functions like f",
			checker: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			files := map[string]string{"main.dang": "import JS\n\n" + tc.dang}
			if tc.js != "" {
				files["x.mjs"] = tc.js
			}
			dir := writeFiles(t, files)
			main := filepath.Join(dir, "main.dang")
			_, err := CompileJS(context.Background(), main, JSOptions{})
			require.Error(t, err)
			require.True(t, strings.Contains(err.Error(), tc.want), "want %q in:\n%s", tc.want, err)
			var unsupported *JSCompileError
			if !tc.checker {
				require.ErrorAs(t, err, &unsupported)
				return
			}
			require.False(t, errors.As(err, &unsupported), "want a type error, got %v", err)
			err = RunFile(context.Background(), main, false)
			require.Error(t, err)
			require.Contains(t, err.Error(), tc.want)
		})
	}
}
