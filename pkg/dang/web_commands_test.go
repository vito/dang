package dang

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

// Check each variation against the same cached standard library. Include a
// real stopped call in the graph even for the positive cases: a whole-module
// veto would reject them, a shortcut based on the view's own row misses all
// the negatives.
func TestAppViewCommands(t *testing.T) {
	const common = `import Web
import HTML
let write: String! emits Cmd[Int!]! { emit saveItem("key", "value").discard; "sent?" }
let wrap: String! { write }
`
	const (
		widget  = `type Widgets { div: View[Int!]! { text(wrap) } }`
		mark    = `scalar Mark { new(raw: String!) { write } }`
		label   = `let label(s: String! = wrap): String! { s }`
		ctor    = `type Label { s: String! = wrap }`
		both    = `let both(&a: String!, &b: String!): String! { a + b }`
		foreign = `import JS
@js(module: "./format.mjs", pure: true)
`
		unknown = "cannot verify"
		loss    = "→ write: Web commands"
	)
	ctx := WithStdModuleCache(ContextWithTarget(context.Background(), TargetWeb), &sync.Map{})
	for _, tc := range []struct{ name, decl, view, want string }{
		{"earlier", widget, `let HTML = Widgets; let helper: View[Int!]! { (HTML).div }; helper`, loss},
		{"later", widget, `let helper: View[Int!]! { (HTML).div }; let HTML = Widgets; helper`, ""},
		{"explicit", mark, `text(Mark("hi"))`, "Mark.new → write"},
		{"implicit", mark, `let x: Mark! = "hi"; text(x)`, "Mark.new → write"},
		{"generic decode", mark + "\n" + `type Box[a] { value: a }`, `let x: Box[Mark!]! = JSON.decode("{\"value\":\"hi\"}"); text(x.value)`, unknown},
		{"omitted", label, `text(label)`, loss},
		{"null", label, `text(label(null))`, loss},
		{"supplied", label, `text(label("ok"))`, ""},
		{"constructor", ctor, `text(Label.s)`, loss},
		{"extension", `type Box[a] { val: a }
extend type Box[Int!] { show: String! { wrap } }`, `text(Box(1).show)`, loss},
		{"selected extension", `type Box[a] { val: a }
extend type Box[Int!] { show: String! { wrap } }`, `text(Box(1).{{show}}.show)`, loss},
		{"unused fragment", `type T { show(s: String!): String! { s } }`, `fragment F on T {{show(wrap)}}; text("ok")`, ""},
		{"override", ctor, `text(Label("ok").s)`, ""},
		{"named", both, `text(both(a: &wrap, b: { "ok" }))`, loss},
		{"relay", both + "\n" + `let pass(&g: String!): String! { both(a: &g, b: { "ok" }) }`, `text(pass { wrap })`, loss},
		{"skip", `let skip(&g: String!): String! { "ok" }`, `text(skip { wrap })`, ""},
		{"mixed", `type Log { n: Int! }
let mixed: String! emits Log! { emit Log(1); write }`, `text(mixed handle { l: Log! => null })`, loss},
		{"recursive", `let r(n: Int!): String! { if (n == 0) { wrap } else { r(n-1) } }`, `text(r(2))`, loss},
		{"eager", "", `button("go", onClick: wrap.length)`, loss},
		{"install", `let decodeIt(s: String!): Int! { wrap.length }`, `input(onInput: &decodeIt)`, ""},
		{"builtin", "", `text([1].map { write }.join(""))`, loss},
		{"dot", "", `1.{ n => text(write) }`, unknown},
		{"handled dot", "", `1.{ n => text(write handle { c: Cmd! => null }) }`, ""},
		{"replaced", "", `let title: String! { "ok" }; title = &wrap; text(title)`, unknown},
		{"alias", "", `let title: String! { "ok" }; title = &wrap; let alias = &title; text(alias)`, unknown},
		{"join", "", `let title: String! { "ok" }; let alias = if (false) { &title } else { &wrap }; text(alias)`, unknown},
		{"memo", `let line(s: String!): View[Int!]! { text(s) }`, `line(wrap) @memoize`, loss},
		{"render", `type Leaf implements View[Int!] { render: String! { write }; map[b](&f(msg: Int!): b): View[b]! { div } }`, `div { [Leaf] }`, "Leaf.render → write"},
		{"map", `type Leaf implements View[Int!] { render: String! { "ok" }; map[b](&f(msg: Int!): b): View[b]! { text(write) } }`, `Leaf.map { n => n }`, loss},
		{"child", `type Child implements Component[Int!] { update(msg: Int!): Child! { self }; view: View[Int!]! { text(wrap) } }`, `embedView(Child) { n => n }`, "Child.view → wrap"},
		{"foreign callback", foreign + `let format(&f: String!): String! { "ok" }`, `text(format { wrap })`, loss},
		{"foreign fallback", foreign + `let format: String! { wrap }`, `text(format)`, loss},
		{"foreign argument", foreign + `let format(s: String!): String! { s }`, `text(format(wrap))`, loss},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := common + tc.decl + "\n" + strings.Replace(strings.TrimPrefix(profileApp, "import Web\nimport HTML\n"), `text("ok")`, tc.view, 1)
			dir := writeFiles(t, map[string]string{"main.dang": src})
			err := CheckDir(ctx, dir)
			if tc.want == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.want)
				require.ErrorContains(t, err, "main.dang:")
			}
		})
	}
}

func TestAppViewCommandsRequireRuntime(t *testing.T) {
	src := strings.Replace(profileApp, `text("ok")`, `text(write)`, 1) + `
let write: String! emits Cmd[Int!]! { emit saveItem("k", "v").discard; "ok" }
`
	ctx := WithStdModuleCache(ContextWithTarget(context.Background(), TargetWeb), &sync.Map{})
	for _, app := range []bool{false, true, false} {
		code := src
		if !app {
			code = strings.Replace(src, "let app = start(App)", "let app = App", 1)
		}
		dir := writeFiles(t, map[string]string{"main.dang": code})
		err := CheckDir(ctx, dir)
		if app {
			require.ErrorContains(t, err, "App.view → write")
		} else {
			require.NoError(t, err)
		}
	}
}

func TestAppViewCommandBindings(t *testing.T) {
	const lib = `import Web
let write: String! emits Cmd[Int!]! { emit saveItem("k", "v").discard; "lost" }
pub noisy: String! { write }
pub quiet: String! { "ok" }
type Row { show(s: String!): String! { s } }
fragment Line on Row {{show(noisy)}}
fragment Nested on Row {{...Line}}
`
	ctx := WithStdModuleCache(ContextWithTarget(context.Background(), TargetWeb), &sync.Map{})
	for _, tc := range []struct{ name, view, want string }{
		{"copy", `import Lib; text(noisy)`, "noisy → write"},
		{"same cell", `import Lib; quiet = &noisy; import Lib; text(quiet)`, "reassigned function"},
		{"other cell", `import Lib; noisy = &quiet; text(quiet)`, ""},
		{"fresh cell", `import Lib; quiet = &noisy; let s = { import Lib; quiet }; text(s)`, ""},
		{"module", `import Lib; quiet = &noisy; text(Lib.quiet)`, ""},
		{"fragment", `import Lib; let noisy: String! { "ok" }; text(Row.{{...Lib.Nested}}.show)`, "noisy → write"},
		{"enum", `import Lib; import HTML; CHECKBOX = HTML.InputType.EMAIL; import HTML; text(toString(CHECKBOX))`, ""},
		{"provisional", `import Lib; type T { let noisy: String! = "safe"; pub s = noisy }; text(T.s)`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := strings.Replace(profileApp, `text("ok")`, tc.view, 1)
			root := writeFiles(t, map[string]string{
				"lib/main.dang": lib,
				"app/dang.toml": "[imports.Lib]\npath = \"../lib\"\n",
				"app/main.dang": src,
			})
			dir := filepath.Join(root, "app")
			check := func(err error) {
				t.Helper()
				if tc.want == "" {
					require.NoError(t, err)
				} else {
					require.ErrorContains(t, err, tc.want)
				}
			}
			check(CheckDir(ctx, dir))
			_, err := CompileJS(ctx, dir, JSOptions{Checked: (*CheckedModule).CheckWebApp})
			check(err)
		})
	}
}

// Warming a library with a harmless instance doesn't close a stored slot.
// Another application can bring its own function with an empty public row.
func TestAppViewCommandsImported(t *testing.T) {
	ctx := WithDangModuleCache(ContextWithTarget(context.Background(), TargetWeb), &sync.Map{})
	root := writeFiles(t, map[string]string{
		"lib/main.dang": `import HTML
import Web
type App implements Component[Int!] {
  &fmt(n: Int!): String! = { n => "ok" }
  update(msg: Int!): App! { self }
  view: View[Int!]! { text(fmt(1)) }
}
let benign = App`,
		"app/dang.toml": "[imports.Lib]\npath = \"../lib\"\n",
		"app/main.dang": `import Web
import Lib
let write: String! emits Cmd[Int!]! { emit saveItem("k", "v").discard; "sent?" }
let bad(n: Int!): String! { write }
let app = start(App(fmt: &bad))`,
	})
	dir := filepath.Join(root, "app")
	for range 2 {
		require.ErrorContains(t, CheckDir(ctx, dir), "cannot verify that App.view → fmt")
		_, err := LoadDir(ctx, dir, LoadOptions{Checked: (*CheckedModule).CheckWebApp})
		require.ErrorContains(t, err, "lib/main.dang:")
		for _, ordinary := range []bool{true, false} {
			_, err := CompileJS(ctx, dir, JSOptions{Checked: (*CheckedModule).CheckWebApp, ordinaryHTML: ordinary})
			require.ErrorContains(t, err, "cannot verify that App.view → fmt")
		}
	}
}
