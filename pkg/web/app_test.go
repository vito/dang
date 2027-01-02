package web

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/vito/dang/v2/pkg/dang"
)

// writeApp writes files, by path, in a new directory, returning the one
// named app in it, whose dang.toml, if it has one, declares the web target.
func writeApp(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range files {
		if name == "app/dang.toml" {
			content = "target = \"web\"\n\n" + content
		}
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(root, "app")
}

// with is files, and more over them.
func with(files map[string]string, more ...string) map[string]string {
	files = maps.Clone(files)
	for i := 0; i < len(more); i += 2 {
		files[more[i]] = more[i+1]
	}
	return files
}

// commands are what runs or builds the web app in a directory, by name:
// each gives the error it refuses it with, if any.
var commands = map[string]func(t *testing.T, dir string) error{
	"serve":          serveWith(Options{}),
	"serve --server": serveWith(Options{Server: true}),
	"build --target web": func(t *testing.T, dir string) error {
		_, err := SiteFiles(context.Background(), dir, dang.JSOptions{})
		return err
	},
}

func serveWith(opts Options) func(*testing.T, string) error {
	return func(t *testing.T, dir string) error {
		opts := opts
		opts.Logf = t.Logf
		host, err := NewHost(context.Background(), dir, opts)
		if err == nil {
			host.Close()
		}
		return err
	}
}

var ansi = regexp.MustCompile("\x1b\\[[0-9;]*m")

// refuses checks that err says each of want.
func refuses(t *testing.T, err error, want ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("accepted, want it refused with %q", want)
	}
	contains(t, ansi.ReplaceAllString(err.Error(), ""), want...)
}

const counterApp = `import HTML
import Web

type Up {}

type Counter implements Component[Up!] {
  count: Int! = 0

  update(msg: Up!): Counter! {
    count += 1
    self
  }

  view: View[Up!]! {
    button("${count}", onClick: Up)
  }
}

`

// An app doesn't need a config to be checked by a host. Neither host may
// run an initializer first or ignore a declaration unused by the backend.
func TestAppBoundary(t *testing.T) {
	for name, run := range commands {
		t.Run(name, func(t *testing.T) {
			for _, tc := range []struct{ code, want string }{
				{`let seed = UUID.v4`, "UUID.v4"},
				{`let seed = &Random.float`, "Random.float"},
				{`let seed = (UUID).{{v7}}`, "UUID.v7"},
				{`let log = &print`, "writes to stdout"},
				{"let n = 0\nn += 1", "cannot reassign module binding n"},
				{`@js(module: "./read.mjs", pure: false)
let read: Int! { 0 }`, "cannot prove @js pure"},
			} {
				dir := writeApp(t, map[string]string{"app/main.dang": "import JS\n" + counterApp + tc.code + "\nlet app = start(Counter)\n"})
				refuses(t, run(t, dir), tc.want, "main.dang:")
			}
		})
	}
}

// Both hosts must reject an unproved mark, even when the server would
// evaluate the view eagerly or the JS bundle wouldn't need the declaration.
func TestCheckMemo(t *testing.T) {
	// Enter each cycle from both sides, in separate programs: an earlier
	// rejection mustn't mask a missed edge from the other starting point.
	const cycle = `left(s: String!): View[String!]! {
  if (s == "loop") { right(s) } else { print(s); p(s) }
}
right(s: String!): View[String!]! { left(s) }
`
	const records = `type Left { children: [Right!]!; extras: [Extra!]! }
type Right { children: [Left!]! }
`
	const callback = records + `type Extra { &read(): String! }
`
	for name, tc := range map[string]struct{ src, want string }{
		"cycle left":  {cycle + `let probe = left("x") @memoize`, "left: cannot prove call to print"},
		"cycle right": {cycle + `let probe = right("x") @memoize`, "right: left: cannot prove call to print"},
		"data left": {callback + `panel(x: Left!): View[String!]! { p("x") }
probe(x: Left!): View[String!]! { panel(x) @memoize }`, "immutable data"},
		"data right": {callback + `panel(x: Right!): View[String!]! { p("x") }
probe(x: Right!): View[String!]! { panel(x) @memoize }`, "immutable data"},
		"opaque": {records + `type Extra { value: Decoded! }
panel(x: Right!): View[String!]! { p("x") }
probe(x: Right!): View[String!]! { panel(x) @memoize }`, "immutable data"},
		"recursive argument": {`let outside = "ambient"
panel(s: String!): View[String!]! { if (false) { panel(outside) } else { p(s) } }
let probe = panel("x") @memoize`, "read of outside"},
		"predicate": {`test(s: String!): Boolean! { print(s); true }
panel(s: String!): View[String!]! { if (false and test(s)) { p(s) } else { p("x") } }
let probe = panel("x") @memoize`, "test: cannot prove call to print"},
		"subject": {`let outside = "ambient"
panel(s: String!): View[String!]! { case (outside) { else => p(s) } }
let probe = panel("x") @memoize`, "read of outside"},
		"pattern": {`test(s: String!): String! { print(s); s }
panel(s: String!): View[String!]! { case (s) {
  "x" => p(s)
  test(s) => p(s)
  else => p(s)
} }
let probe = panel("x") @memoize`, "test: cannot prove call to print"},
		"guard": {`let outside = true
panel(s: String!): View[String!]! { case {
  outside => p(s)
  else => p(s)
} }
let probe = panel("x") @memoize`, "read of outside"},
		"arm scope": {`let outside = "ambient"
panel(s: String): View[String!]! { case (s) {
  outside: String! => p(outside)
  else => p(outside)
} }
let probe = panel("x") @memoize`, "read of outside"},
		"case scalar": {`scalar Pick { new(s: String!) { print(s); UUID.v4 } }
panel(s: String!): View[String!]! { case (s) {
  "x" => p(s)
  else => { [[s]] :: [[Pick!]!]!; p(s) }
} }
let probe = panel("x") @memoize`, "conversion to Pick"},
		"emit": {`panel(s: String!): View[String!]! emits String! { if (false) { emit s }; p(s) }
probe(s: String!): View[String!]! emits String! { panel(s) @memoize }`, "cannot reuse an emit"},
		"declaration": {`@memoize panel(s: String!): View[String!]! { p(s) }`, "not the declaration"},
		"lookalike": {`directive @memoize on CALL
panel(s: String!): View[String!]! { p(s) }
let probe = panel("x") @memoize`, "only Web's"},
		"custom": {`type Other implements View[String!] {
  render: String! { "other" }
  map[b](&f(msg: String!): b): View[b]! { p("x") }
}
panel(other: Other!): View[String!]! { other }
let probe = panel(Other) @memoize`, "immutable data"},
		"reassigned": {`panel(s: String!): View[String!]! { p(s) }
other(s: String!): View[String!]! { print(s); p(s) }
panel = &other
print(panel("x") @memoize.render)`, "fixed module function"},
		"result": {`label(s: String!): String! { s }
let probe = label("x") @memoize`, "non-null HTML View"},
		"scalar payload": {`scalar Pick { new(s: String!) { print(s); UUID.v4 } }
panel(s: String!): View[Pick!]! { button("go", onClick: s :: Pick!) }
let probe = panel("x") @memoize`, "conversion to Pick"},
		"scalar return": {`scalar Pick { new(s: String!) { print(s); UUID.v4 } }
msg(): Pick! { "x" }
panel(s: String!): View[Pick!]! { button(s, onClick: msg()) }
let probe = panel("x") @memoize`, "conversion to Pick"},
		"scalar discarded": {`scalar Pick { new(s: String!) { print(s); UUID.v4 } }
msg(): Pick! { "x" }
panel(s: String!): View[String!]! { msg(); button(s, onClick: s) }
let probe = panel("x") @memoize`, "msg: conversion to Pick"},
		"scalar list": {`scalar Pick { new(s: String!) { print(s); UUID.v4 } }
msgs(xs: [[String!]!]!): [[Pick!]!]! { xs :: [[Pick!]!]! }
panel(s: String!): View[[[Pick!]!]!]! { button(s, onClick: msgs([[s]])) }
let probe = panel("x") @memoize`, "conversion to Pick"},
		"effect": {`title(s: String!): String! { print(s); s }
panel(s: String!): View[String!]! { p(title(s)) }
let probe = panel("x") @memoize`, "panel: title: cannot prove call to print"},
		"captured": {`let other = "outside"
panel(s: String!): View[String!]! { button(s, onClick: other) }
let probe = panel("x") @memoize`, "read of other"},
		"default": {`panel(s: String!, t: String! = "default"): View[String!]! { p(t) }
let probe = panel("x") @memoize`, "pass all arguments"},
		"generic": {`panel[a](s: a!): View[a!]! { button("x", onClick: s) }
let probe = panel("x") @memoize`, "non-generic"},
		"indirect": {`panel(s: String!): View[String!]! { p(s) }
let f = &panel
let probe = f("x") @memoize`, "directly"},
		"shadowed": {`panel(s: String!): View[String!]! { p(s) }
probe: View[String!]! { let panel = &panel; panel("x") @memoize }`, "direct module call"},
		"foreign": {`@js(module: "./time.js")
tick(s: String!): String! { s }
panel(s: String!): View[String!]! { p(tick(s)) }
let probe = panel("x") @memoize`, "tick"},
		"callback": {`type Box { &get(): String! }
panel(b: Box!): View[String!]! { p(b.get) }
let probe = panel(Box { "x" }) @memoize`, "immutable data"},
		"getter": {`type Box { row: View[String!]! { print("x"); p("x") } }
let probe = Box.row @memoize`, "call to print"},
		"stored": {`type Box { row: View[String!]! }
let probe = Box(p("x")).row @memoize`, "fixed module function"},
		"static": {`type Source { self { title: String! = "outside" } }
panel(s: String!): View[String!]! { p(Source.title) }
let probe = panel("x") @memoize`, "stored data field"},
		"map": {`panel(xs: [String!]!): View[String!]! { div { xs.map { x => print(x); p(x) } } }
let probe = panel(["x"]) @memoize`, "call to print"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := writeApp(t, map[string]string{
				"app/main.dang": "import JS\n" + counterApp + tc.src + "\nlet app = start(Counter)\n",
				"app/time.js":   "export function tick(s) { return Date.now().toString(); }",
			})
			for _, run := range commands {
				refuses(t, run(t, dir), "@memoize", tc.want)
			}
		})
	}
}

func TestCheckMemoImport(t *testing.T) {
	// The builder itself stays fixed, but a call inside it would now
	// print. Checking only the module containing the mark would miss it.
	files := map[string]string{
		"app/dang.toml": "[imports.Lib]\npath = \"../lib\"\n",
		"lib/main.dang": `import HTML
import Web

display(s: String!): String! { s }
panel(s: String!): View[String!]! { p(display(s)) }
show(s: String!): View[String!]! { panel(s) @memoize }
`,
		"app/main.dang": `import HTML
import Web
import Lib

other(s: String!): String! { print(s); s }
type App implements Component[String!] {
  update(msg: String!): App! { self }
  view: View[String!]! { Lib.show("x") }
}
let app = start(App)
`,
	}
	app := files["app/main.dang"]
	dir := writeApp(t, with(files, "app/main.dang", app+`display = &other`))
	copyDir := writeApp(t, with(files, "app/main.dang", strings.Replace(app, "print(s); s", "s.toUpper", 1)+`
copies: View[String!]! {
  let display = &Lib.display
  display = &other
  let leaf = &text
  leaf = &text
  let a = panel("a") @memoize
  Lib.panel("b") @memoize
}
`))
	// A writable block import affects neither the provider (including
	// its own marked calls) nor the bare binding in another block.
	const replace = `
replacement(s: String!): View[String!]! { span(s) }
`
	local := writeApp(t, with(files, "app/main.dang", app+replace+`
override: String! {
  import Lib
  panel = &replacement
  panel("first").render
}
untouched: String! {
  import Lib
  panel("third") @memoize.render
}
assert { override == "<span>first</span>" }
assert { Lib.panel("second") @memoize.render == "<p>second</p>" }
assert { untouched == "<p>third</p>" }
`))
	before := writeApp(t, with(files, "app/main.dang", app+replace+`
probe: String! {
  import Lib
  let read: String! { panel("x") @memoize.render }
  panel = &replacement
  read
}
`))
	after := writeApp(t, with(files, "app/main.dang", app+replace+`
probe: String! {
  import Lib
  panel = &replacement
  import Lib
  panel("x") @memoize.render
}
`))
	// Despite its name, the qualified call isn't a back edge to the
	// local function. Follow it into Lib, even in the untaken arm.
	shadow := writeApp(t, with(files,
		"lib/main.dang", `import HTML
panel(s: String!): View[String!]! { print(s); p(s) }
`,
		"app/main.dang", counterApp+`import Lib
panel(s: String!): View[String!]! { if (true) { p(s) } else { Lib.panel(s) } }
let probe = panel("x") @memoize
let app = start(Counter)
`))
	for name, run := range commands {
		refuses(t, run(t, shadow), "@memoize", "panel: panel: cannot prove call to print")
		refuses(t, run(t, dir), "@memoize", "display")
		refuses(t, run(t, before), "@memoize", "fixed module function")
		refuses(t, run(t, after), "@memoize", "fixed module function")
		if err := run(t, local); err != nil {
			t.Errorf("%s rejected a write to a block import: %v", name, err)
		}
		if err := run(t, copyDir); err != nil {
			t.Errorf("%s rejected writes to copies: %v", name, err)
		}
	}
}

// Every command running a web app holds its `app` to being a Runtime of std
// Web, as the checker types it, whatever the module compiles to.
func TestCheckApp(t *testing.T) {
	for name, tc := range map[string]struct {
		src string
		// want is what the refusal says, "" for an app accepted.
		want []string
	}{
		"a runtime":         {src: counterApp + "let app = start(Counter)\n"},
		"a public runtime":  {src: counterApp + "pub app = start(Counter)\n"},
		"a declared one":    {src: counterApp + "let app: Runtime[Up!]! = start(Counter)\n"},
		"with a first msg":  {src: counterApp + "let app = start(Counter, init: Up)\n"},
		"no app":            {src: counterApp, want: []string{"app doesn't define app", "let app = start(App, init: Load)"}},
		"an imported app":   {src: "import Lib\n\nlet n = 1\n", want: []string{"doesn't define app"}},
		"an Int":            {src: "let app = 1\n", want: []string{"`app` is of type Int!, not a Runtime of the Web module", "main.dang:1:1", "start(App)"}},
		"the component":     {src: counterApp + "let app = Counter\n", want: []string{"not a Runtime of the Web module", "main.dang:19:1"}},
		"its own Runtime":   {src: "type Runtime { html: String! = \"\"; commands: String! = \"[]\" }\nlet app = Runtime\n", want: []string{"not a Runtime of the Web module"}},
		"a nullable one":    {src: counterApp + "let app: Runtime[Up!] = start(Counter)\n", want: []string{"`app` may be null"}},
		"a function":        {src: counterApp + "let app: Runtime[Up!]! { start(Counter) }\n", want: []string{"`app` is a function"}},
		"text of an export": {src: "let text = \"\\nreturn {\\n  app: 1,\\n  get app() {\"\n", want: []string{"doesn't define app"}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := writeApp(t, map[string]string{
				"app/main.dang": tc.src,
				"app/dang.toml": "[imports.Lib]\npath = \"../lib\"\n",
				"lib/main.dang": counterApp + "pub app = start(Counter)\n",
			})
			for command, run := range commands {
				t.Run(command, func(t *testing.T) {
					err := run(t, dir)
					if tc.want != nil {
						refuses(t, err, tc.want...)
					} else if err != nil {
						t.Fatal(err)
					}
				})
			}
		})
	}
}

// Only a web app needs an app: the JS compiler takes any module.
func TestCompileJSNeedsNoApp(t *testing.T) {
	dir := writeApp(t, map[string]string{"app/main.dang": "pub app = 1\n"})
	if _, err := dang.CompileJS(context.Background(), dir, dang.JSOptions{}); err != nil {
		t.Fatal(err)
	}
}

// usersFiles are an app and a library, Users, that queries a GraphQL import
// of its own, Test: the app's to configure.
var usersFiles = map[string]string{
	"schema.graphqls": `type Query { users: [User!]! }
type Mutation { addUser(name: String!): User! }
type User { name: String! }
`,
	"users/dang.toml": testImport,
	"users/main.dang": `import Test
import Web

pub names: Task[[String!]!]! {
  query { users.{{name}} }.map { us => us.map { u => u.name } }
}

pub adding(name: String!): GraphQL.Mutation[{{name: String!}}!]! {
  GraphQL.mutation { Mutation.addUser(name: name).{{name}} }
}
`,
	"app/dang.toml": "[imports.Users]\npath = \"../users\"\n",
	"app/main.dang": `import HTML
import Users
import Web

type Load {}
type Loaded { names: [String!]! }
union Msg = Load | Loaded

type App implements Component[Msg!] {
  names: [String!]! = []

  update(msg: Msg!): App! {
    case (msg) {
      l: Load! => { emit Users.names.attempt(onSuccess: Loaded, onError: { e => raise e }) }
      l: Loaded! => { names = l.names }
    }
    self
  }

  view: View[Msg!]! {
    ul { names.map { n => li(n) } }
  }
}

let app = start(App, init: Load)
`,
}

// testImport declares Test, its endpoint unreachable: nothing sends to it
// while an app loads.
const testImport = `[imports.Test]
schema = "../schema.graphqls"
endpoint = "http://127.0.0.1:1/query"
`

// An app configures every GraphQL import its modules query, or is refused as
// it loads, saying which module queries what: its requests are sent with the
// app's clients, by name, on either host.
func TestLibraryClients(t *testing.T) {
	usersPath := "[imports.Users]\npath = \"../users\"\n"
	noEndpoint := strings.Replace(testImport, "endpoint", "# endpoint", 1)
	// Billing queries an import it calls Test too.
	billing := with(usersFiles,
		"billing/dang.toml", testImport,
		"billing/main.dang", "import Test\n\npub due: GraphQL.Query[{{n: [{{name: String!}}!]!}}!]! {\n  GraphQL.query { Test.{{n: users.{{name}}}} }\n}\n",
		"app/main.dang", strings.Replace(usersFiles["app/main.dang"], "import Users\n", "import Billing\nimport Users\n", 1),
	)
	both := usersPath + "\n[imports.Billing]\npath = \"../billing\"\n"
	for name, tc := range map[string]struct {
		files map[string]string
		want  []string
	}{
		"missing": {
			files: usersFiles,
			want:  []string{"Users queries and mutates Test, which ", filepath.Join("app", "dang.toml") + " doesn't declare: add [imports.Test] with the endpoint to use"},
		},
		"configured": {files: with(usersFiles, "app/dang.toml", usersPath+testImport)},
		"without an endpoint": {
			files: with(usersFiles, "app/dang.toml", usersPath+noEndpoint),
			want:  []string{"Users queries and mutates Test, which ", " declares without an endpoint: add the endpoint to use to [imports.Test]"},
		},
		"a Dang module of its name": {
			files: with(usersFiles, "app/dang.toml", usersPath+"\n[imports.Test]\npath = \"../users\"\n"),
			want:  []string{"[imports.Test] is a Dang module (path)"},
		},
		// Declaring a schema asks for nothing.
		"unused by the library": {
			files: with(usersFiles, "users/main.dang", "import Test\nimport Web\n\npub names: Task[[String!]!]! { loadItem(\"names\").map { v => [] } }\n"),
		},
		"unused by the app": {
			files: with(usersFiles, "app/dang.toml", noEndpoint, "app/main.dang", "import Test\n"+counterApp+"let app = start(Counter)\n"),
		},
		"queried by the app": {
			files: with(usersFiles, "app/dang.toml", noEndpoint, "app/main.dang", "import Test\n"+counterApp+"let q = GraphQL.query { users.{{name}} }\nlet app = start(Counter)\n"),
			want:  []string{"the app queries Test, which ", " declares without an endpoint"},
		},
		// Written as the expression it is on the web target.
		"queried by an expression": {
			files: with(usersFiles, "app/dang.toml", noEndpoint, "app/main.dang", "import Test\n"+counterApp+"let q = users.{{name}}\nlet app = start(Counter)\n"),
			want:  []string{"the app queries Test, which ", " declares without an endpoint"},
		},
		"mutated by a library's expression": {
			files: with(usersFiles, "users/main.dang", "import Test\nimport Web\n\npub names: Task[[String!]!]! { loadItem(\"names\").map { v => [] } }\npub add(name: String!): GraphQL.Mutation[{{name: String!}}!]! { Mutation.addUser(name: name).{{name}} }\n"),
			want:  []string{"Users mutates Test, which ", " doesn't declare"},
		},
		// Reached through another library.
		"a library's library": {
			files: with(usersFiles,
				"team/dang.toml", usersPath,
				"team/main.dang", "import Users\nimport Web\n\npub names: Task[[String!]!]! { Users.names }\n",
				"app/dang.toml", "[imports.Team]\npath = \"../team\"\n",
				"app/main.dang", strings.ReplaceAll(usersFiles["app/main.dang"], "Users", "Team"),
			),
			want: []string{"Users queries and mutates Test, which "},
		},
		// One name is one endpoint, the app's, for whichever module.
		"two modules, missing": {
			files: with(billing, "app/dang.toml", both),
			want:  []string{"Billing queries Test, which ", "\nUsers queries and mutates Test, which "},
		},
		"two modules, configured": {files: with(billing, "app/dang.toml", both+testImport)},
	} {
		t.Run(name, func(t *testing.T) {
			dir := writeApp(t, tc.files)
			for _, command := range []string{"serve", "serve --server"} {
				t.Run(command, func(t *testing.T) {
					err := commands[command](t, dir)
					if tc.want != nil {
						refuses(t, err, tc.want...)
					} else if err != nil {
						t.Fatal(err)
					}
				})
			}
		})
	}
}

// sendsApp is the app of usersFiles loading from the library with load, whose
// result is made a message there and then.
func sendsApp(load string) string {
	return strings.Replace(usersFiles["app/main.dang"], "emit Users.names.attempt(onSuccess: Loaded, onError: { e => raise e })", load, 1)
}

// Only its host sends an app's GraphQL. The app's code, or a library's, written
// to send some itself is refused as the app loads, whether or not the app
// reaches it, and the same way by both hosts; GraphQL it only describes loads.
// Nothing is sent either way.
func TestSendsGraphQLItself(t *testing.T) {
	var requests atomic.Int64
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_, _ = w.Write([]byte(`{"data": {"users": [{"name": "ann"}]}}`))
	}))
	t.Cleanup(api.Close)
	config := strings.Replace(testImport, "http://127.0.0.1:1/query", api.URL, 1)
	library := func(src string) map[string]string {
		return with(usersFiles,
			"users/dang.toml", config,
			"users/main.dang", usersFiles["users/main.dang"]+src,
			"app/dang.toml", usersFiles["app/dang.toml"]+config)
	}
	reached := func(files map[string]string, load string) map[string]string {
		return with(files, "app/main.dang", strings.Replace(files["app/main.dang"], "emit Users.names.attempt(onSuccess: Loaded, onError: { e => raise e })", load, 1))
	}
	own := func(src string) map[string]string {
		files := library("")
		return with(files, "app/main.dang", "import Test\n"+files["app/main.dang"]+src)
	}
	const (
		asData = "\npub now: [{{name: String!}}!]! {\n  Test.users.{{name}}\n}\n"
		run    = "\npub now: [{{name: String!}}!]! {\n  GraphQL.run(GraphQL.query { users.{{name}} })\n}\n"
		send   = "\npub add: String! {\n  GraphQL.send(adding(\"x\")).name\n}\n"
		query  = "on the web target this is a query, not its data"
	)
	for name, tc := range map[string]struct {
		files map[string]string
		// want is what the refusal says, none for an app accepted.
		want []string
	}{
		"a library's read, reached":   {reached(library(asData), "names = Users.now.map { u => u.name }"), []string{query, filepath.Join("users", "main.dang") + ":12:"}},
		"a library's read, unreached": {library(asData), []string{query, filepath.Join("users", "main.dang") + ":12:"}},
		"a library's GraphQL.run":     {library(run), []string{"GraphQL.run is unavailable on the web target", filepath.Join("users", "main.dang") + ":13:3"}},
		"a library's GraphQL.send":    {library(send), []string{"GraphQL.send is unavailable on the web target", filepath.Join("users", "main.dang") + ":13:3"}},
		"its own read":                {own("let all: Int! { users.{{name}}.length }\n"), []string{query, filepath.Join("app", "main.dang") + ":27:"}},
		"its own GraphQL.run":         {own("let all = GraphQL.run(GraphQL.query { users.{{name}} })\n"), []string{"GraphQL.run is unavailable on the web target"}},
		"its own GraphQL.send":        {own("let all = GraphQL.send(GraphQL.mutation { Mutation.addUser(name: \"x\").{{name}} })\n"), []string{"GraphQL.send is unavailable on the web target"}},

		// Evaluated as the app loads, each is the query it describes.
		"a library's top level": {library("\nlet all = Test.users.{{name}}\n"), nil},
		"its own top level":     {own("let all = users.{{name}}\nlet one = Mutation.addUser(name: \"x\").{{name}}\n"), nil},
	} {
		t.Run(name, func(t *testing.T) {
			dir := writeApp(t, tc.files)
			for _, command := range []string{"serve", "serve --server"} {
				err := commands[command](t, dir)
				if tc.want != nil {
					refuses(t, err, tc.want...)
				} else if err != nil {
					t.Errorf("%s: %v", command, err)
				}
			}
		})
	}
	if n := requests.Load(); n != 0 {
		t.Errorf("the import got %d requests, want none", n)
	}
}

// What the checker let through would still send nothing: the server evaluates
// the app where no request may be sent.
func TestEvalSendsNothing(t *testing.T) {
	var requests atomic.Int64
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_, _ = w.Write([]byte(`{"data": {"users": [{"name": "ann"}]}}`))
	}))
	t.Cleanup(api.Close)
	config := strings.Replace(testImport, "http://127.0.0.1:1/query", api.URL, 1)
	dir := writeApp(t, map[string]string{"app/main.dang": "", "schema.graphqls": usersFiles["schema.graphqls"]})
	for name, content := range map[string]string{
		"dang.toml": config,
		"main.dang": "import Test\n\npub reads: Int! { users.{{name}}.length }\npub runs: Int! { GraphQL.run(GraphQL.query { users.{{name}} }).length }\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Loaded as the script it is, whose GraphQL runs.
	mod, err := dang.LoadDir(context.Background(), dir, dang.LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mod.Close)
	session, err := mod.NewSession(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, src := range []string{"reads", "runs"} {
		_, err := eval(context.Background(), session, src)
		refuses(t, err, "a web app doesn't send GraphQL itself")
	}
	if n := requests.Load(); n != 0 {
		t.Errorf("the import got %d requests, want none", n)
	}
}

// A static site is refused for the GraphQL the compiler compiled of the app,
// its own or a library's, and nothing else: not an import nothing queries,
// nor a query nothing reaches, nor text that looks like a query's code.
func TestSiteGraphQL(t *testing.T) {
	const look = "\\$gqQuery(\\\"Test\\\", \\$gqMutation(\\\"Test\\\","
	for name, tc := range map[string]struct {
		files map[string]string
		want  []string
	}{
		"a query of its own": {
			files: with(usersFiles, "app/dang.toml", testImport, "app/main.dang", "import Test\n"+counterApp+"let q = GraphQL.query { users.{{name}} }\nlet app = start(Counter)\n"),
			want:  []string{"the app queries Test", "dang serve"},
		},
		"a mutation of its own": {
			files: with(usersFiles, "app/dang.toml", testImport, "app/main.dang", "import Test\n"+counterApp+"let m = GraphQL.mutation { Mutation.addUser(name: \"x\").{{name}} }\nlet app = start(Counter)\n"),
			want:  []string{"the app mutates Test", "dang serve"},
		},
		"a library's query": {files: usersFiles, want: []string{"(Users queries Test)", "dang serve"}},
		"a library's mutation": {
			files: with(usersFiles, "app/main.dang", "import Users\n"+counterApp+"let doc = Users.adding(\"x\").document\nlet app = start(Counter)\n"),
			want:  []string{"(Users mutates Test)", "dang serve"},
		},
		"a library's unreached query": {
			files: with(usersFiles, "app/main.dang", "import Users\n"+counterApp+"let app = start(Counter)\n"),
		},
		"an unused import": {
			files: with(usersFiles, "app/dang.toml", testImport, "app/main.dang", "import Test\n"+counterApp+"let app = start(Counter)\n"),
		},
		"text like a query's": {
			files: with(usersFiles, "app/main.dang", counterApp+"let text = \""+look+"\"\nlet app = start(Counter)\n"),
		},
		"a JS module's text like a query's": {
			files: with(usersFiles,
				"app/dang.toml", "",
				"app/look.js", "// $gqQuery(\"Test\", $gqMutation(\"Test\",\nexport const look = () => '$gqQuery(\"Test\", ...)';\n",
				"app/main.dang", "import JS\n"+counterApp+"@js(module: \"./look.js\", only: true, pure: true)\npub look(n: Int!): String! { raise \"JS only\" }\nlet app = start(Counter)\n",
			),
		},
	} {
		t.Run(name, func(t *testing.T) {
			files, err := SiteFiles(context.Background(), writeApp(t, tc.files), dang.JSOptions{})
			if tc.want != nil {
				refuses(t, err, tc.want...)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			// The text is there: it is what the answer doesn't go by.
			if strings.HasPrefix(name, "a JS module's") && !strings.Contains(files["app.js"], `$gqQuery("Test"`) {
				t.Error("app.js doesn't hold the module's text")
			}
		})
	}
}
