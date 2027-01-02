package dang

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"
)

// What programs may write of host commands is tested in Dang: tests/web's
// host_command cases. These are what a host sees of them, and what the file
// system can do.

// hostProgram is a program with host commands in every place an expression can
// be, a library's reached only through another, and two files of one name.
var hostProgram = map[string]string{
	"layout/layout.dang": `import Web
pub measure(selector: String!): Task[Int!]! {
  hostCommand("./js/page.mjs", "measure", {{selector}}) { r => r :: Int! }
}
pub flash[m]: Cmd[m]! { hostNotify("./js/page.mjs", "flash", {{}}) }
`,
	"layout/js/page.mjs": "export const measure = () => 1;\nexport const flash = () => {};\nexport const unused = () => {};\n",
	"cards/dang.toml":    "[imports.Boxes]\npath = \"../layout\"\n",
	"cards/cards.dang":   "import Boxes\nimport Web\npub card: Task[Int!]! { Boxes.measure(\"#card\") }\n",
	"app/dang.toml":      "target = \"web\"\n[imports.Cards]\npath = \"../cards\"\n[imports.Page]\npath = \"../page\"\n",
	"page/page.dang":     "import Web\npub page: Cmd[Int!]! { hostNotify(\"./x.mjs\", \"go\", {{}}) }\n",
	"page/x.mjs":         "export const go = () => {};\n",
	"app/x.mjs":          "export const go = () => {};\n",
	"app/main.dang": `import Cards
import Page
import Web

let go: Cmd[Int!]! = hostNotify("./x.mjs", "go", {{at: "value"}})
inArgument(c: Cmd[Int!]! = hostNotify("./x.mjs", "go", {{at: "default"}})): Cmd[Int!]! { c }
type Holder {
  field: Cmd[Int!]! = hostNotify("./x.mjs", "go", {{at: "field"}})
  self { static: Cmd[Int!]! = hostNotify("./x.mjs", "go", {{at: "static"}}) }
  all: [Cmd[Int!]!]! {
    let nested: Cmd[Int!]! { hostNotify("./x.mjs", "go", {{at: "nested"}}) }
    let blocks = [1].map { n => if (n == 1) { hostNotify("./x.mjs", "go", {{at: "block"}}) } else { nested } }
    [nested, inArgument, inArgument(hostNotify("./x.mjs", "go", {{at: "argument"}})), field] + blocks
  }
}
let shown = Holder.all.map { c => c.module } + [Holder.static.module, go.module, Cards.card.discard.module, Page.page.module]
print(shown.join("\n"))
`,
}

// checked is a program loaded from dir, once bound if bind says so.
func loadHostProgram(t *testing.T, dir string, bind bool) (script string, cmds []HostCommand, js string, err error) {
	t.Helper()
	js, err = CompileJS(context.Background(), dir, JSOptions{Checked: func(m *CheckedModule) (err error) {
		cmds = m.HostCommands()
		if bind {
			script, err = m.BindHostCommands()
		}
		return err
	}})
	return script, cmds, js, err
}

// Every call is found and bound, wherever it is, a library's that only another
// library imports too; each file is one entry, whoever names it and however
// often, and the script is the same wherever the program is.
func TestBindHostCommands(t *testing.T) {
	dir := filepath.Join(writeFiles(t, hostProgram), "app")
	script, cmds, js, err := loadHostProgram(t, dir, true)
	require.NoError(t, err)
	var found []string
	for _, c := range cmds {
		found = append(found, c.Import+" "+c.File+" "+c.Export)
	}
	own := " ./x.mjs go"
	require.Equal(t, []string{
		"Boxes ./js/page.mjs measure", "Boxes ./js/page.mjs flash", "Page ./x.mjs go",
		own, own, own, own, own, own, own,
	}, found)
	for _, id := range []string{"Boxes/js/page.mjs", "Page/x.mjs", "app/x.mjs"} {
		require.Equal(t, 1, strings.Count(script, `"js:`+id+`": once(`), id)
		require.Contains(t, js, id)
	}
	require.NotContains(t, js, "./x.mjs")
	require.NotContains(t, script, "get unused")
	require.NotContains(t, script, `get "unused"`)

	again, _, _, err := loadHostProgram(t, filepath.Join(writeFiles(t, hostProgram), "app"), true)
	require.NoError(t, err)
	require.Equal(t, script, again)

	// A program nothing bound says what is written: a test plays its page.
	script, _, js, err = loadHostProgram(t, dir, false)
	require.NoError(t, err)
	require.Empty(t, script)
	require.Contains(t, js, "./x.mjs")
}

// A browserless page must see the same distinct connections as a real one.
// The calls in the library and the app have identical literal arguments.
func TestHostSourceIdentity(t *testing.T) {
	dir := filepath.Join(writeFiles(t, map[string]string{
		"app/dang.toml": "target = \"web\"\n[imports.Feed]\npath = \"../feed\"\n",
		"app/feed.mjs":  "export function events() {}",
		"feed/feed.mjs": "export function events() {}",
		"feed/feed.dang": `import Web
pub source: Sub[Signal!]! { hostSource("./feed.mjs", "events", {{}}) }
`,
		"app/main.dang": `import Feed
import HTML
import Web

type App implements Subscribing[Signal!] {
  subscriptions: [Sub[Signal!]!]! {
    [Feed.source, hostSource("./feed.mjs", "events", {{}}), Feed.source]
  }
  update(msg: Signal!): App! { self }
  view: View[Signal!]! { p("ok") }
}
let app = start(App)
assert { app.live.map { l => l.subs.length } == [2, 1] }
`,
	}), "app")
	ctx := context.Background()
	_, err := RunDir(ctx, dir, false)
	require.NoError(t, err)
	require.NoError(t, RunFile(ctx, filepath.Join(dir, "main.dang"), false))
	for _, bind := range []bool{false, true} {
		var opts LoadOptions
		if bind {
			opts.Checked = func(m *CheckedModule) error {
				_, err := m.BindHostCommands()
				return err
			}
		}
		mod, err := LoadDir(ctx, dir, opts)
		require.NoError(t, err)
		defer mod.Close()
		sizes, _, err := mod.Eval(ctx, "sizes", `JSON.encode(app.live.map { l => l.subs.length })`)
		require.NoError(t, err)
		require.Equal(t, "[2,1]", sizes.String())
		_, _, js, err := loadHostProgram(t, dir, bind)
		require.NoError(t, err)
		nodeOutput(t, js) // runs the same assertion
	}
}

// The interpreter names what a bound program calls as the compiler does.
func TestBoundHostCommandsRun(t *testing.T) {
	files := map[string]string{}
	for name, src := range hostProgram {
		files[name] = src
	}
	files["app/main.dang"] = strings.Replace(files["app/main.dang"], "print(shown.join(\"\\n\"))", "pub said: String! { shown.join(\"\\n\") }", 1)
	dir := filepath.Join(writeFiles(t, files), "app")
	for name, bind := range map[string]bool{"bound": true, "unbound": false} {
		t.Run(name, func(t *testing.T) {
			ctx := ContextWithTarget(context.Background(), TargetWeb)
			mod, err := LoadDir(ctx, dir, LoadOptions{Checked: func(m *CheckedModule) error {
				if bind {
					_, err := m.BindHostCommands()
					return err
				}
				return nil
			}})
			require.NoError(t, err)
			defer mod.Close()
			said, _, err := mod.Eval(ctx, "said", "said")
			require.NoError(t, err)
			want := strings.Repeat("js:app/x.mjs\n", 7) + "js:Boxes/js/page.mjs\njs:Page/x.mjs"
			if !bind {
				want = strings.Repeat("js:./x.mjs\n", 7) + "js:./js/page.mjs\njs:./x.mjs"
			}
			require.Equal(t, want, said.String())
		})
	}
}

// Wherever a call is, it is found, bound and run as what it was bound to: each
// program makes commands of the exports named, and says their modules.
func TestHostCommandsFoundAnywhere(t *testing.T) {
	const (
		first  = `hostNotify("./x.mjs", "first", {{}})`
		second = `hostNotify("./x.mjs", "second", {{}})`
	)
	for name, tc := range map[string]struct {
		decls, said string
		// found are the exports called, "first" by default.
		found []string
	}{
		"selected":           {said: `Web.{{c: ` + first + `}}.c.module`},
		"selected, no alias": {said: `Web.{{` + first + `}}.hostNotify.module`},
		"selected, answering": {
			said: `Web.{{c: hostCommand("./x.mjs", "first", {{}}, decode: { r => 1 })}}.c.discard.module`,
		},
		"selected, arguments named": {
			said: `Web.{{c: hostNotify(args: {{}}, name: "first", module: "./x.mjs")}}.c.module`,
		},
		"selected with another": {
			said:  `let both = Web.{{a: ` + first + `, b: ` + second + `}}; both.b.module`,
			found: []string{"first", "second"},
		},
		"selected twice under one key": {said: `Web.{{c: ` + first + `, c: ` + first + `}}.c.module`},
		"selected from further":        {said: `Web.{{c: ` + first + `.{{module}}}}.c.module`},
		"selected in a block":          {said: `[1].map { n => Web.{{c: ` + first + `}}.c.module }.join(",")`},
		"in a selected call's argument": {
			said:  `Web.{{c: hostNotify("./x.mjs", "first", {{also: ` + second + `.name}})}}.c.module`,
			found: []string{"first", "second"},
		},
		"in a selection's argument": {
			decls: `type Page { said(what: String!): String! { what } }`,
			said:  `Page.{{said(what: ` + first + `.module)}}.said`,
		},
		"selected in a selection's argument": {
			decls: `type Page { said(what: String!): String! { what } }`,
			said:  `Page.{{said(what: Web.{{c: ` + first + `}}.c.module)}}.said`,
		},
		"in a nested selection's argument": {
			decls: `type Page { said(what: String!): String! { what }; page: Page! { self } }`,
			said:  `Page.{{page.{{said(what: Web.{{c: ` + first + `}}.c.module)}}}}.page.said`,
		},
		"in a fragment": {
			decls: "type Page { said(what: String!): String! { what } }\n" +
				`fragment Said on Page {{said(what: Web.{{c: ` + first + `}}.c.module)}}`,
			said: `Page.{{...Said}}.said`,
		},
		"in a library's fragment": {said: `Lib.page.{{...Lib.Said}}.said`, found: []string{"lib"}},

		"in an interpolation": {said: `"${` + first + `.module}"`},
		"in a list":           {said: `[` + first + `][0]!.module`},
		"in a map":            {said: `["k": ` + first + `]["k"]!.module`},
		"in a record":         {said: `{{c: ` + first + `}}.c.module`},
		"in an index":         {said: `["js:app/x.mjs": "js:app/x.mjs"][` + first + `.module] ?? "none"`},
		"in an operand":       {said: `"" + ` + first + `.module`},
		"in a condition": {
			said:  `if (` + first + `.answers) { "answers" } else { ` + second + `.module }`,
			found: []string{"first", "second"},
		},
		"in a case":    {said: "case (1) {\n1 => " + first + ".module\nelse => \"\"\n}"},
		"in a rescue":  {said: `(raise "no") rescue { e: Error! => ` + first + `.module }`},
		"in a default": {decls: `let of(c: Cmd[Int!]! = ` + first + `): String! { c.module }`, said: `of`},
		"in a method added to a type": {
			decls: "type Page {}\nextend type Page { said: String! { " + first + ".module } }",
			said:  `Page.said`,
		},
		"in a constructor": {
			decls: `type Page { said: String!; new() { self.said = ` + first + `.module; self } }`,
			said:  `Page.said`,
		},
		"in a handler": {
			decls: "asks: Int! emits String! { emit \"x\"; 1 }",
			said:  `let said = ""; let n = asks handle { s: String! => said = ` + first + `.module }; said`,
		},
		"in what breaks": {said: `"${[1].each { n => break ` + first + `.module }}"`},
	} {
		t.Run(name, func(t *testing.T) {
			found := tc.found
			if found == nil {
				found = []string{"first"}
			}
			said := "js:app/x.mjs"
			if found[0] == "lib" {
				said = "js:Lib/x.mjs"
			}
			const exports = "export const first = 1, second = 2, lib = 3;\n"
			dir := filepath.Join(writeFiles(t, map[string]string{
				"lib/lib.dang": "import Web\ntype Page { said(what: String!): String! { what } }\npub page: Page! { Page }\n" +
					"fragment Said on Page {{said(what: Web.{{c: hostNotify(\"./x.mjs\", \"lib\", {{}})}}.c.module)}}\n",
				"lib/x.mjs":     exports,
				"app/x.mjs":     exports,
				"app/dang.toml": "target = \"web\"\n[imports.Lib]\npath = \"../lib\"\n",
				// A library's calls are its own, also where a fragment of its is
				// spread before the import.
				"app/main.dang": "import Web\n" + tc.decls + "\npub said: String! { " + tc.said + " }\nimport Lib\n",
			}), "app")

			_, cmds, js, err := loadHostProgram(t, dir, true)
			require.NoError(t, err)
			require.NotContains(t, js, "./x.mjs")
			var calls []string
			for _, c := range cmds {
				if c.Export != "lib" || found[0] == "lib" {
					calls = append(calls, c.Export)
				}
			}
			require.Equal(t, found, calls)

			ctx := ContextWithTarget(context.Background(), TargetWeb)
			mod, err := LoadDir(ctx, dir, LoadOptions{Checked: func(m *CheckedModule) error {
				_, err := m.BindHostCommands()
				return err
			}})
			require.NoError(t, err)
			defer mod.Close()
			val, _, err := mod.Eval(ctx, "said", "said")
			require.NoError(t, err)
			require.Equal(t, said, val.String())
		})
	}
}

// A file is read and parsed once in a check, however many calls name it, and
// again in the next: where it is and what it exports are checked for each call.
func TestHostFilesReadOnce(t *testing.T) {
	root := writeFiles(t, map[string]string{
		"main.dang":     "",
		"sub/more.dang": "",
		"sub/x.mjs":     "export const go = 1;\n",
		"sub/bad.mjs":   "export const go = ;\n",
	})
	require.NoError(t, os.Symlink("sub/x.mjs", filepath.Join(root, "link.mjs")))
	require.NoError(t, os.Mkdir(filepath.Join(root, "other"), 0o755))
	require.NoError(t, os.Symlink("../sub/x.mjs", filepath.Join(root, "other", "x.mjs")))
	file := filepath.Join(root, "sub", "x.mjs")
	files := hostFiles{}
	first, err := files.load(filepath.Join(root, "main.dang"), "./sub/x.mjs")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(file, []byte("export const changed = 1;\n"), 0o600))
	for from, named := range map[string]string{"main.dang": "./link.mjs", "sub/more.dang": "./x.mjs"} {
		again, err := files.load(filepath.Join(root, from), named)
		require.NoError(t, err)
		require.Equal(t, first.path, again.path)
		require.NoError(t, again.checkExport("go"))
		require.ErrorContains(t, again.checkExport("changed"), "doesn't export changed: it exports go")
		again.used["go"] = true
	}
	require.Empty(t, first.used)
	require.Len(t, files, 1)

	// Having been read doesn't let a file be named from outside its library.
	_, err = files.load(filepath.Join(root, "other", "o.dang"), "./x.mjs")
	require.ErrorContains(t, err, "./x.mjs is a link out of o.dang's directory")

	// What is wrong with one is said to each call that names it.
	for range 2 {
		_, err = files.load(filepath.Join(root, "main.dang"), "./sub/bad.mjs")
		require.ErrorContains(t, err, "./sub/bad.mjs: line 1: ")
	}

	next, err := hostFiles{}.load(filepath.Join(root, "main.dang"), "./sub/x.mjs")
	require.NoError(t, err)
	require.NoError(t, next.checkExport("changed"))
}

// A file is told by where it is: libraries imported under one name have their
// own, and one library under two names has one.
func TestHostModuleIdentity(t *testing.T) {
	lib := func(name, imports string) string {
		return imports + "import Web\npub " + name + ": Cmd[Int!]! { hostNotify(\"./x.mjs\", \"go\", {{}}) }\n"
	}
	files := map[string]string{
		"one/one.dang":     lib("one", ""),
		"one/x.mjs":        "export const go = 1;\n",
		"two/two.dang":     lib("two", ""),
		"two/x.mjs":        "export const go = 2;\n",
		"left/dang.toml":   "[imports.Lib]\npath = \"../one\"\n",
		"left/left.dang":   lib("left", "import Lib\n"),
		"left/x.mjs":       "export const go = 3;\n",
		"right/dang.toml":  "[imports.Lib]\npath = \"../two\"\n[imports.Again]\npath = \"../one\"\n",
		"right/right.dang": lib("right", "import Lib\nimport Again\n"),
		"right/x.mjs":      "export const go = 4;\n",
		"app/dang.toml":    "target = \"web\"\n[imports.Left]\npath = \"../left\"\n[imports.Right]\npath = \"../right\"\n",
		"app/main.dang":    "import Left\nimport Right\nprint(1)\n",
	}
	script, _, _, err := loadHostProgram(t, filepath.Join(writeFiles(t, files), "app"), true)
	require.NoError(t, err)
	require.Equal(t, 4, strings.Count(script, ": once("), script)
	for id, value := range map[string]string{"Lib/x.mjs": "1", "Lib#2/x.mjs": "2", "Left/x.mjs": "3", "Right/x.mjs": "4"} {
		require.Contains(t, script, `"js:`+id+"\": once(function () {\nconst go = "+value+";")
	}
}

// A library's JavaScript is in its directory, wherever links lead.
func TestHostModuleLinks(t *testing.T) {
	const main = "import Web\nlet c: Cmd[Int!]! = hostNotify(\"./x.mjs\", \"go\", {{}})\n"
	link := func(t *testing.T, to string) error {
		root := writeFiles(t, map[string]string{
			"app/main.dang":  main,
			"app/js/in.mjs":  "export const go = () => {};\n",
			"other/out.mjs":  "export const go = () => {};\n",
			"other/key.text": "secret",
		})
		require.NoError(t, os.Symlink(filepath.FromSlash(to), filepath.Join(root, "app", "x.mjs")))
		_, _, _, err := loadHostProgram(t, filepath.Join(root, "app"), true)
		return err
	}
	require.NoError(t, link(t, "js/in.mjs"))
	require.ErrorContains(t, link(t, "../other/out.mjs"), "./x.mjs is a link out of main.dang's directory")
	err := link(t, "../other/key.text")
	require.ErrorContains(t, err, "is a link out of")
	require.NotContains(t, err.Error(), "secret")
	require.ErrorContains(t, link(t, "gone.mjs"), "./x.mjs doesn't exist")

	// The program itself may be reached through one.
	root := writeFiles(t, map[string]string{"real/main.dang": main, "real/x.mjs": "export const go = () => {};\n"})
	require.NoError(t, os.Symlink("real", filepath.Join(root, "linked")))
	script, _, _, err := loadHostProgram(t, filepath.Join(root, "linked"), true)
	require.NoError(t, err)
	require.Contains(t, script, `"js:app/x.mjs"`)
}

// A program that wasn't read from files has no JavaScript to give a page, and
// is refused where the page would need it, not before.
func TestBindHostCommandsFromFS(t *testing.T) {
	fsys := fstest.MapFS{"app/main.dang": {Data: []byte("import Web\npub c: Cmd[Int!]! { hostNotify(\"./x.mjs\", \"go\", {{}}) }\n")}}
	load := func(checked func(*CheckedModule) error) error {
		mod, err := LoadDir(ContextWithTarget(context.Background(), TargetWeb), "app", LoadOptions{FS: fsys, Checked: checked})
		if err == nil {
			mod.Close()
		}
		return err
	}
	require.NoError(t, load(nil))
	require.ErrorContains(t, load(func(m *CheckedModule) error {
		_, err := m.BindHostCommands()
		return err
	}), "./x.mjs can't be shipped: the program wasn't read from files")
	require.ErrorContains(t, load(func(m *CheckedModule) error {
		return m.RefuseHostCommands("this host won't")
	}), "hostNotify: the page has to load ./x.mjs for this, and this host won't")
}
