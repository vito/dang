package dang

import (
	"context"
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

// A binding the JS backend can't compile is a compile error naming why.
func TestJSBindingCompileErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		dang, js, want string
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
		"method": {
			dang: "type T {\n  @js(module: \"./x.mjs\")\n  pub f: Int! {\n    1\n  }\n}\n\npub t: Int! {\n  T.f\n}\n",
			js:   "export function f() { return 1; }\n",
			want: "@js binds top-level functions, not methods like T.f",
		},
		"not a function": {
			dang: "@js(module: \"./x.mjs\")\npub f: Int! = 1\n",
			js:   "export const f = 1;\n",
			want: "@js binds functions, and f is not one",
		},
	} {
		t.Run(name, func(t *testing.T) {
			files := map[string]string{"main.dang": tc.dang}
			if tc.js != "" {
				files["x.mjs"] = tc.js
			}
			dir := writeFiles(t, files)
			_, err := CompileJS(context.Background(), filepath.Join(dir, "main.dang"), JSOptions{})
			require.Error(t, err)
			var unsupported *JSCompileError
			require.ErrorAs(t, err, &unsupported)
			require.True(t, strings.Contains(err.Error(), tc.want), "want %q in:\n%s", tc.want, err)
		})
	}
}
