package dang

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Without import(), what is one is refused wherever it is and whatever it
// loads, and what only looks like one isn't.
func TestInlineESModuleWithoutDynamicImports(t *testing.T) {
	for name, src := range map[string]string{
		"package":         `const f = () => import("lodash");`,
		"URL":             `const f = () => import("https://example.com/x.mjs");`,
		"relative":        `const f = () => import("./y.mjs");`,
		"variable":        `const p = "./y.mjs"; const f = () => import(p);`,
		"template":        "const f = (n) => import(`./${n}.mjs`);",
		"data URL":        `import("data:text/javascript,export default 1").then((m) => m.default);`,
		"spaced":          "const f = () => import /* ( */\n  // (\n  ((p));",
		"with options":    `const f = () => import(p, { with: { type: "json" } });`,
		"in a template":   "const s = `a ${`b ${import(p)}`}`;",
		"after a regexp":  `const f = (s) => /import\(/.test(s) && import(s);`,
		"after a divide":  `const q = a / 2, f = () => import(p) / 2;`,
		"spread":          `const f = async () => [...import(p)];`,
		"in a key":        `const o = { [import(p)]: 1 };`,
		"a key's value":   `const o = { import: import(p) };`,
		"a default":       `const o = { import(p = import("x")) {} };`,
		"a field":         `class C { import = import(p); }`,
		"a static block":  `class C { static { import(p); } }`,
		"what is awaited": `const f = async () => { await import(p); };`,
		"what is thrown":  "const f = () => {\n  throw import(p);\n};",
	} {
		t.Run(name, func(t *testing.T) {
			require.NoError(t, checkJSModuleSyntax(src))
			_, _, err := inlineESModule(src, false)
			require.ErrorContains(t, err, "the module can't use import(), whatever it loads")
		})
	}
	// Phases of import() are refused with import.meta.
	_, _, err := inlineESModule(`const f = () => import.defer("x");`, false)
	require.ErrorContains(t, err, "import.defer isn't supported")

	const looksLike = "// import(\"x\")\n/* import(p) */\nconst s = \"import('x')\", t = `import(p) ${s} import(p)`, r = /import(p)/;\n" +
		"const o = { import(p) { return p; }, get import() { return 1; }, async *import(p) {} };\n" +
		"const q = { import: 1, async import(p) {} };\n" +
		"class C {\n  a = 1\n  import(p) {}\n  static import(p) {}\n  #import(p) {}\n  b() { return this.#import(1); }\n}\n" +
		"o.import(1); o?.import(1); o\n  .import(1);\nconst $import = (p) => p, imports = $import;\n$import(1); imports(1);\n"
	require.NoError(t, checkJSModuleSyntax(looksLike))
	body, _, err := inlineESModule(looksLike, false)
	require.NoError(t, err)
	require.Equal(t, looksLike, body)
}

func TestInlineESModule(t *testing.T) {
	for name, tc := range map[string]struct {
		src     string
		exports map[string]string
		// body is what src becomes; by default, src itself.
		body string
		err  string
	}{
		"declarations": {
			src: "export function f(x) { return x; }\nexport async function g() {}\nexport function* h() {}\n" +
				"export const a = 1;\nexport let b = 2;\nexport var c = 3;\nexport class D {}\n",
			exports: map[string]string{"f": "f", "g": "g", "h": "h", "a": "a", "b": "b", "c": "c", "D": "D"},
			body: "function f(x) { return x; }\nasync function g() {}\nfunction* h() {}\n" +
				"const a = 1;\nlet b = 2;\nvar c = 3;\nclass D {}\n",
		},
		"several names": {
			src: "export const a = [1, 2], b = (x, y) => x, c = () => { return 1, 2 },\n  d = 4\nlet e, g\n" +
				"export let h, i\n\"s\", j\n",
			exports: map[string]string{"a": "a", "b": "b", "c": "c", "d": "d", "h": "h", "i": "i"},
			body: "const a = [1, 2], b = (x, y) => x, c = () => { return 1, 2 },\n  d = 4\nlet e, g\n" +
				"let h, i\n\"s\", j\n",
		},
		"placement": {
			src:     "  export function f() {} export /* why */ const g = 1; /* c */ export\nclass H {}",
			exports: map[string]string{"f": "f", "g": "g", "H": "H"},
			body:    "  function f() {} /* why */ const g = 1; /* c */ \nclass H {}",
		},
		// A list leaves an empty statement, or the statements around it
		// could run together, and its lines.
		"lists": {
			src: "function f() {}\nconst g = 1\nexport { f, g as gee };\nexport {\n  f as eff, // }\n  /* g */ g,\n}\n" +
				"export {}\n(f)()\nexport { g as gg } /re/.test(\"\")\n",
			exports: map[string]string{"f": "f", "gee": "g", "eff": "f", "g": "g", "gg": "g"},
			body:    "function f() {}\nconst g = 1\n;\n;\n\n\n\n;\n(f)()\n; /re/.test(\"\")\n",
		},
		"look-alikes": {
			src: "const exports = {};\nconst importance = 1;\nimportance;\nconst x = import(\"y\");\n" +
				"const o = { export: 1, import: 2, await: 3, default: 4 };\no.export; o.import; o\n.await\n",
			exports: map[string]string{},
		},
		"in a template": {
			src: "const t = `\nexport const sample = 1\nimport x from \"y\"\n${(() => { return `}\nexport { t }\n${1}` })()}\n" +
				"export default 1\nawait x\n`\n",
			exports: map[string]string{},
		},
		"in comments, strings and regular expressions": {
			src: "/*\nexport const a = 1\n*/\n// export { b }\nconst s = \"export {\\\nexport const c = 1\";\n" +
				"const r = /[/]export {\\/`/g, q = 4 / 2 / 1;\nif (s) /`/.test(s)\nconst d = {} / 1, e = (1) / 2 / 3\n{}\n/`/.test(s)\n",
			exports: map[string]string{},
		},
		"destructured": {
			src: "const { b, a /* the a */ } = o\nconst {\n  c // the c\n  ,\n  d /* = */ = 1, e: { f /* } */ }, ...g\n} = o\n" +
				"export { a, b, c, d, f, g }\n",
			exports: map[string]string{"a": "a", "b": "b", "c": "c", "d": "d", "f": "f", "g": "g"},
			body:    "const { b, a /* the a */ } = o\nconst {\n  c // the c\n  ,\n  d /* = */ = 1, e: { f /* } */ }, ...g\n} = o\n;\n",
		},
		"beyond ASCII": {
			src:     "\ufeffconst r = /`/g\ufeff; const é = \"ü\", 𠮷 = 1\u00a0\nexport const ñ = é\n",
			exports: map[string]string{"ñ": "ñ"},
			body:    "\ufeffconst r = /`/g\ufeff; const é = \"ü\", 𠮷 = 1\u00a0\nconst ñ = é\n",
		},
		"functions await": {
			src: "const f = async () => { await 1 }\nconst g = async x => await x, h = 1\nclass C { async m() { await 1 } }\n" +
				"const o = { async *m() { for await (const x of y) {} }, async: 1 }\n",
			exports: map[string]string{},
		},
		"hashbang": {
			src:     "#!/usr/bin/env node\nexport const a = 1\n",
			exports: map[string]string{"a": "a"},
			body:    "///usr/bin/env node\nconst a = 1\n",
		},
		"line ends": {
			src:     "export const a = `1\r\n2`\r\nexport {\r\n}\r\n",
			exports: map[string]string{"a": "a"},
			body:    "const a = `1\r\n2`\r\n;\n\r\n",
		},

		"import":              {src: "import { x } from \"./x.mjs\";\n", err: "line 1: the module can't import"},
		"import namespace":    {src: "import * as x from \"./x.mjs\";\n", err: "can't import"},
		"import bare":         {src: "import \"./x.mjs\";\n", err: "can't import"},
		"import later":        {src: "const a = 1; import x from \"x\"\n", err: "can't import"},
		"import.meta":         {src: "\nconst u = import.meta.url;\n", err: "line 2: import.meta isn't supported"},
		"relative import()":   {src: "const f = () => import(\"./y.mjs\");\n", err: "line 1: the module can't import \"./y.mjs\""},
		"default":             {src: "export default function f() {}\n", err: "default exports aren't supported"},
		"star":                {src: "export * from \"./x.mjs\";\n", err: "re-exports aren't supported"},
		"from":                {src: "export {\n  x\n}\nfrom \"./x.mjs\";\n", err: "line 1: re-exports aren't supported"},
		"destructuring":       {src: "export const { a, b } = o;\n", err: "line 1: unsupported export"},
		"later destructuring": {src: "export const a = 1,\n  [b] = o;\n", err: "line 2: unsupported export"},
		"string name":         {src: "const a = 1\nexport { a as \"b c\" }\n", err: "line 2: unsupported export a as \"b c\""},
		"duplicate":           {src: "export function f() {}\nexport { f };\n", err: "line 2: f is exported twice"},
		"undeclared":          {src: "const a = { b: 1 }.b\nexport { b };\n", err: "line 2: b is exported but not declared"},
		"undeclared key":      {src: "const { b /* , */ : a } = o\nexport { a, b };\n", err: "line 2: b is exported but not declared"},
		"nested":              {src: "{\n  export const a = 1\n}\n", err: "line 2: unexpected export"},
		"unterminated":        {src: "export { f,\n", err: "line 1: { is never closed"},
		"unterminated text":   {src: "\nconst a = `export {\n", err: "line 2: a template is never closed"},
		"await":               {src: "const f = async x => await x\nawait f()\n", err: "line 2: top-level await isn't supported"},
		"for await":           {src: "for await (const x of y) {}\n", err: "top-level await isn't supported"},
		"indented await":      {src: "if (true) {\n  await 1\n}\n", err: "line 2: top-level await isn't supported"},
		"return":              {src: "if (true) return\n", err: "line 1: return outside a function"},
		// Operators in a module, comments in the bundle.
		"HTML comment": {src: "let y = 1\nexport const x = 1 <!--y\n", err: "line 2: <!-- and --> start comments"},
	} {
		t.Run(name, func(t *testing.T) {
			body, exports, err := inlineESModule(tc.src, true)
			if tc.err != "" {
				require.ErrorContains(t, err, tc.err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.exports, exports)
			want := tc.body
			if want == "" {
				want = tc.src
			}
			require.Equal(t, want, body)
			// Every line stays where it was.
			require.Equal(t, strings.Count(tc.src, "\n"), strings.Count(body, "\n"))
		})
	}
}
