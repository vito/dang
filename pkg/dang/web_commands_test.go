package dang

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

const viewCommandStatic = `type T { self {
  write: String! emits Cmd[Int!]! { emit saveItem("k", "v").discard; "ok" }
  wrap: String! { write }
  s: String! = wrap
} }`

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
		widget = `type Widgets { div: View[Int!]! { text(wrap) } }`
		mark   = `scalar Mark { new(raw: String!) { write } }`
		label  = `let label(s: String! = wrap): String! { s }`
		ctor   = `type Label { s: String! = wrap }`
		both   = `let both(&a: String!, &b: String!): String! { a + b }`
		opt    = `let opt(&f: String! = null): String! { f ?? "ok" }`
		pane   = `interface Pane implements View[Int!] {
  render: String!
  map[b](&f(msg: Int!): b): View[b]!
}
type Leaf { render: String! { write }; map[b](&f(msg: Int!): b): View[b]! { div } }`
		show    = `let show(&a: String!, &b: String! = { a }): String! { b }`
		apply   = label + "\n" + `let apply(&f(s: String!): String!): String! { f("ok") }`
		decode  = `let decode(s: String!): Int! { wrap.length }`
		foreign = `import JS
@js(module: "./format.mjs", pure: true)
`
		unknown = "cannot verify"
		loss    = "→ write: Web commands"
	)
	genericPane := "interface Renderable { render: String! }\n" + strings.Replace(pane, `type Leaf {`, `type Leaf[a] implements Renderable { value: a;`, 1)
	const choose = `let r: Renderable! = Leaf(1); case (r) { p: Pane! => p
else => text("safe") }`
	ctx := WithStdModuleCache(ContextWithTarget(context.Background(), TargetWeb), &sync.Map{})
	for _, tc := range []struct{ name, decl, view, want string }{
		{"optional", opt, `text(opt { write })`, loss},
		{"optional ref", opt, `text(opt(f: &wrap))`, loss},
		{"optional omitted", opt, `text(opt)`, ""},
		{"optional handled", opt, `text(opt { write } handle { c: Cmd! => null })`, ""},
		{"nullable field", `type Config { &title: String! = null }`, `text(Config { wrap }.title ?? "ok")`, unknown},
		{"nullable local", "", `let f = if (true) { &wrap } else { null }; text(f ?? "ok")`, unknown},
		{"nullable index", "", `let fs = [&wrap, null]; text(fs[0] ?? "ok")`, unknown},
		{"generic lookalike", strings.Replace(pane, `type Leaf {`, `type Leaf[a] { value: a;`, 1), `text("ok")`, ""},
		{"generic declared", strings.Replace(pane, `type Leaf {`, `type Leaf[a] implements Pane { value: a;`, 1), `let x: Pane! = Leaf(1); x`, "Leaf.render → write"},
		{"generic pattern", genericPane, choose, "Leaf.render → write"},
		{"generic pattern render", genericPane, strings.Replace(choose, `=> p`, `=> { let v: View[Int!]! = p; text(v.render) }`, 1), "Leaf.render → write"},
		{"generic pattern slot", strings.Replace(genericPane, `render: String! { write }`, `&render: String! = { wrap }`, 1), choose, unknown},
		{"generic pattern safe", strings.Replace(genericPane, `{ write }`, `{ "ok" }`, 1), choose, ""},
		{"generic pattern unused", genericPane + "\nlet unused: View[Int!]! { " + choose + " }", `text("ok")`, ""},
		{"structural view", pane, `let x: Pane! = Leaf; x`, "Leaf.render → write"},
		{"structural slot", strings.Replace(pane, `render: String! { write }`, `&render: String! = { wrap }`, 1), `let x: Pane! = Leaf; x`, unknown},
		{"structural render", pane, `let x: Pane! = Leaf; let y: View[Int!]! = x; text(y.render)`, "Leaf.render → write"},
		{"structural child", `interface Child implements Component[Int!] {
  view: View[Int!]!
  update(msg: Int!): Component[Int!]! emits Cmd[Int!]!
}
type Leaf { update(msg: Int!): Component[Int!]! emits Cmd[Int!]! { raise "no update" }; view: View[Int!]! { text(write) } }`, `let x: Child! = Leaf; embedView(x) { n => n }`, "Leaf.view → write"},
		{"other shape", `interface Label { render: String! }
type Leaf { render: String! { write } }`, `text("ok")`, ""},
		{"decoded", label, `let x: Decoded! = JSON.decode("null"); text(label(x))`, loss},
		{"decoded default", `let accept(data: Decoded! = JSON.decode(wrap)): String! { "ok" }`, `let x: Decoded! = JSON.decode("null"); text(accept(x))`, loss},
		{"decoded constructor", ctor, `let x: Decoded! = JSON.decode("null"); text(Label(x).s)`, loss},
		{"decoded nullable field", `type Label { s: String = wrap }`, `let x: Decoded! = JSON.decode("null"); text(Label(s: x).s ?? "ok")`, ""},
		{"nullable override", `type Label { s: String = wrap }`, `text(Label(null).s ?? "ok")`, ""},
		{"nullable omitted", `type Label { s: String = wrap }`, `text(Label.s ?? "ok")`, loss},
		{"explicit new null", `type Label { s: String!; new(t: String! = wrap) { s = t; self } }`, `text(Label(null).s)`, loss},
		{"lazy app", `let initial = wrap`, `text(initial)`, loss},
		{"eager static", viewCommandStatic, `text(T.s)`, ""},
		{"local static", "", viewCommandStatic + `; text("ok")`, "T statics → wrap → T.write"},
		{"map stores", decode, `let m = ["a": &decode]; let n = m.with("b", &decode); input(onInput: n["b"]!)`, ""},
		{"map eager key", decode, `let m = ["a": &decode]; let n = m.with(wrap, &decode); input(onInput: n["b"]!)`, loss},
		{"via reference", apply, `text(apply(f: &label))`, ""},
		{"via relay", apply + "\n" + `let relay(&g(s: String!): String!): String! { apply(f: &g) }`, `text(relay(g: &label))`, ""},
		{"via nullable", label + "\n" + `let twice(&f(s: String): String!): String! { f("ok") + f(null) }`, `text(twice(f: &label))`, loss},
		{"via nullable first", label + "\n" + `let twice(&f(s: String): String!): String! { f(null) + f("ok") }`, `text(twice(f: &label))`, loss},
		{"override first", show, `text(show(a: &wrap) { "ok" } + show(a: { "ok" }))`, ""},
		{"override last", show, `text(show(a: { "ok" }) + show(a: &wrap) { "ok" })`, ""},
		{"use default", show, `text(show(a: { "ok" }) { "ok" } + show(a: &wrap))`, loss},
		{"prelude", "", `text(URL("https://example.com").host ?? "ok")`, ""},
		{"prelude implicit", "", `let u: URL! = "https://example.com"; text(u.host ?? "ok")`, ""},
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

func TestAppViewCommandLoad(t *testing.T) {
	ctx := WithStdModuleCache(ContextWithTarget(context.Background(), TargetWeb), &sync.Map{})
	const writer = `import Web
let write: String! emits Cmd[Int!]! { emit saveItem("k", "v").discard; "lost" }
`
	for _, tc := range []struct {
		name, imports, view, init string
		loss                      bool
	}{
		{"read", "", `import Lib; text(Lib.initial)`, `pub initial = write`, true},
		{"other", "", `import Lib; text(Lib.safe)`, `pub initial = write`, true},
		{"eager", "import Lib\n", `text(Lib.initial)`, `pub initial = write`, false},
		{"again", "import Lib\n", `import Lib; text(Lib.initial)`, `pub initial = write`, false},
		{"dependency", "", `import Outer; text("ok")`, `pub initial = write`, true},
		{"transitive", "import Outer\n", `import Lib; text(initial)`, `pub initial = write`, false},
		{"static", "", `import Lib; text("ok")`, viewCommandStatic, true},
		{"static eager", "import Lib\n", `text(T.s)`, viewCommandStatic, false},
		{"unused", "", `import Lib; text(Lib.safe)`, `pub initial: String! { write }`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := writeFiles(t, map[string]string{
				"lib/main.dang":   writer + tc.init + "\npub safe = \"ok\"\n",
				"outer/main.dang": "import Lib\n",
				"outer/dang.toml": "[imports.Lib]\npath = \"../lib\"\n",
				"app/dang.toml":   "[imports.Lib]\npath = \"../lib\"\n[imports.Outer]\npath = \"../outer\"\n",
				"app/main.dang":   tc.imports + strings.Replace(profileApp, `text("ok")`, tc.view, 1),
			})
			var want string
			if tc.loss {
				want = "→ import "
			}
			checkViewCommandLoad(t, ctx, root, want)
		})
	}
}

// A native import can enter a view before it returns to its importer.
// Earlier variables and earlier imports have run, not later ones.
func TestAppViewCommandDuringLoad(t *testing.T) {
	ctx := WithStdModuleCache(ContextWithTarget(context.Background(), TargetWeb), &sync.Map{})
	const writer = `import Web
let write: String! emits Cmd[Int!]! { emit saveItem("k", "v").discard; "lost" }
let wrap: String! { write }
`
	const component = `import HTML
type App implements Component[Int!] {
  update(msg: Int!): App! { self }
  view: View[Int!]! { VIEW }
}
`
	const (
		running = "pub running = start(App)\n"
		initial = "let initial = wrap\n"
		outer   = "import Outer\n"
		lib     = "import Lib\n"
		app     = "let app = Outer.running"
		local   = `import Lib; text(Lib.initial)`
	)
	mainView := func(view string) string {
		return strings.Replace(strings.ReplaceAll(profileApp, "App", "Main"), `text("ok")`, view, 1)
	}
	for _, tc := range []struct{ name, main, setup, view, want string }{
		{"late", outer + app, running + initial, `text(initial)`, "App.view → initial"},
		{"early", outer + app, initial + running, `text(initial)`, ""},
		{"helper", outer + app, "let run: Runtime[Int!]! { start(App) }\npub running = run\npub initial = wrap\nlet get: String! { initial }", `text(get)`, "App.view → get → initial"},
		{"forward read", outer + app, "pub first = running\n" + initial + running, `text(initial)`, "App.view → initial"},
		{"block", "let app = { import Outer; Outer.running }", running + initial, `text(initial)`, "App.view → initial"},
		{"block dependency", "let app = { import Outer; Outer.running }", lib + running, local, ""},
		{"later import", outer + lib + app, running, local, "App.view → import Lib"},
		{"earlier import", lib + outer + app, running, local, ""},
		{"dependency", outer + lib + app, lib + running, local, ""},
		{"after imports", outer + lib + "import Web\nlet app = start(Outer.App)", "", local, ""},
		{"other runtime", outer + lib + mainView(local), running, `text("ok")`, ""},
		{"completed export", outer + mainView(`text(initial)`), running + "pub initial = wrap", `text("ok")`, ""},
		{"dependency component", "import Boot\n" + lib + "let app = Boot.running", "", local, "App.view → import Lib"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := writeFiles(t, map[string]string{
				"lib/main.dang":   writer + "pub initial = wrap\n",
				"outer/main.dang": writer + strings.Replace(component, "VIEW", tc.view, 1) + tc.setup,
				"outer/dang.toml": "[imports.Lib]\npath = \"../lib\"\n",
				"boot/main.dang":  outer + "import Web\n" + running,
				"boot/dang.toml":  "[imports.Outer]\npath = \"../outer\"\n",
				"app/dang.toml":   "[imports.Lib]\npath = \"../lib\"\n[imports.Outer]\npath = \"../outer\"\n[imports.Boot]\npath = \"../boot\"\n",
				"app/main.dang":   tc.main,
			})
			checkViewCommandLoad(t, ctx, root, tc.want)
		})
	}
}

func checkViewCommandLoad(t *testing.T, ctx context.Context, root, want string) {
	t.Helper()
	dir := filepath.Join(root, "app")
	check := func(err error) {
		t.Helper()
		if want == "" {
			require.NoError(t, err)
		} else {
			require.ErrorContains(t, err, want)
			require.ErrorContains(t, err, "write: Web commands")
		}
	}
	m, err := LoadDir(ctx, dir, LoadOptions{Checked: (*CheckedModule).CheckWebApp})
	if m != nil {
		defer m.Close()
	}
	check(err)
	_, err = CompileJS(ctx, dir, JSOptions{Checked: (*CheckedModule).CheckWebApp})
	check(err)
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
