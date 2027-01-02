package dang

import (
	"bytes"
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/vito/dang/v2/pkg/ioctx"
)

func TestAppBuiltins(t *testing.T) {
	for _, def := range allBuiltins() {
		switch builtinLabel(def) {
		case "print", "UUID.v4", "UUID.v7", "Random.int", "Random.float", "Random.string", "GraphQL.run", "GraphQL.send":
			require.NotEmpty(t, appBuiltinFault(def), builtinLabel(def))
			_, err := def.Impl(appExecution(context.Background()), nil, Args{})
			require.ErrorContains(t, err, "in a Web application")
		default:
			require.Empty(t, appBuiltinFault(def), "review %s on both hosts", builtinLabel(def))
		}
	}
	require.NotEmpty(t, appBuiltinFault(BuiltinDef{Name: "future"}))
	require.NotEmpty(t, appBuiltinFault(BuiltinDef{Name: "encode", HostModule: NewType("JSON", ObjectKind)}))
}

const profileApp = `import Web
import HTML

type App implements Component[Int!] {
  update(msg: Int!): App! { self }
  view: View[Int!]! { text("ok") }
}
let app = start(App)
`

func TestAppTrustIsLocal(t *testing.T) {
	const trust = `@js(module: "./format.mjs", pure: true)
`
	ctx := WithStdModuleCache(ContextWithTarget(context.Background(), TargetWeb), &sync.Map{})
	for name, code := range map[string]string{
		"field":    `type T { pub label = UUID.v4 }`,
		"fallback": trust + `let label: String! { UUID.v4 }`,
		"default": trust + `let label(s: String! = UUID.v4): String! { s }
let result = label("given")`,
		"argument": trust + `let label(s: String!): String! { s }
let result = label(UUID.v4)`,
		"callback": trust + `let label(&f(n: Int!): String!): String! { "unused" }
let result = label { n => UUID.v4 }`,
		"conversion": `scalar Stamp { new(raw: String!) { UUID.v4 } }
` + trust + `let label(&f(s: Stamp!): String!): String! { "unused" }
let result = label { s => "safe" }`,
		"nested call": `type Box {
  scalar Mark { new(raw: String!) { UUID.v4 } }
  label: String! { let m: Mark! = Mark("hi"); m }
}`,
		"nested literal": `type Box {
  scalar Mark { new(raw: String!) { UUID.v4 } }
  label: String! { let m: Mark! = "hi"; m }
}`,
		"decoder": `let field: View[String!]! { input(onInput: { v => UUID.v4 }) }`,
		"eager":   `let field: View[String!]! { button("go", onClick: UUID.v4) }`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := writeFiles(t, map[string]string{"main.dang": "import JS\n" + profileApp + code + "\n"})
			require.ErrorContains(t, CheckDir(ctx, dir), "UUID.v4 uses ambient randomness")
		})
	}
}

// A member of a native type can be a GraphQL root, even though neither
// the receiver nor the result has a GraphQL type. It isn't a query plan.
func TestAppUnplannedRead(t *testing.T) {
	schema, err := SchemaFromSDL(`type Query { hello: String!, echo(name: String!): String! }`, "api.graphqls")
	require.NoError(t, err)
	client := &scriptClient{handle: func(context.Context, string) (any, error) {
		return map[string]any{"hello": "unexpected"}, nil
	}}
	ctx := ContextWithImportConfigs(ContextWithTarget(context.Background(), TargetWeb), ImportConfig{Name: "Api", Schema: schema, Client: client})
	for _, body := range []string{
		"type T { import Api }\nlet direct = T.hello",
		"type T { self { import Api } }\nlet direct = T.hello",
		"type T { import Api }\nlet projection = T.{{hello}}",
		`type T { import Api }
let projection = T.{{echo(name: "ok")}}`,
		`interface I { let hello: String! }
type T implements I { import Api }
let t: I! = T
let indirect = t.hello`,
		`interface I { let echo(name: String!): String! }
type T implements I { import Api }
let t: I! = T
let indirect = t.echo(name: "ok")`,
	} {
		src := body + "\n" + profileApp
		dir := writeFiles(t, map[string]string{"main.dang": src})
		require.ErrorContains(t, CheckDir(ctx, dir), "reads GraphQL directly")
		_, err := LoadDir(ctx, dir, LoadOptions{Eager: true})
		require.ErrorContains(t, err, "reads GraphQL directly")
		_, err = CompileJS(ctx, dir, JSOptions{})
		require.ErrorContains(t, err, "reads GraphQL directly")
		require.Empty(t, client.sent())
	}
}

func TestAppRootFragments(t *testing.T) {
	endpoint, requests := usersServer(t)
	const src = `import Test
interface I { let serverName: String! }
type T implements I { let serverName: String! { "ok" } }
let t: I! = T
let who = t.serverName
fragment F on Query {{serverName, user(name: who).{{name}}}}
fragment G on Query {{...F}}
let inline = Test.{{serverName, user(name: who).{{name}}}}
let named = Test.{{...F}}
let nested = GraphQL.query { Test.{{...G}} }
let same = inline.request == named.request and named.request == nested.request
`
	dir := filepath.Join(writeFiles(t, targetFiles("web", src+profileApp, "", endpoint)), "app")
	ctx := context.Background()
	require.NoError(t, CheckDir(ctx, dir))
	m, err := LoadDir(ctx, dir, LoadOptions{Eager: true, Checked: (*CheckedModule).CheckWebApp})
	require.NoError(t, err)
	defer m.Close()
	v, _, err := m.Eval(ctx, "", "same")
	require.NoError(t, err)
	require.Equal(t, "true", Display(v))
	v, _, err = m.Eval(ctx, "", "named.document")
	require.NoError(t, err)
	require.Contains(t, Display(v), "user(name:")
	_, err = CompileJS(ctx, dir, JSOptions{Checked: (*CheckedModule).CheckWebApp})
	require.NoError(t, err)
	require.Zero(t, requests.Load())
}

// Exercise the interpreter backstop independently of the static check:
// mark a script that would actually send a request as checked at load time.
func TestAppLazyGuard(t *testing.T) {
	endpoint, requests := usersServer(t)
	root := writeFiles(t, targetFiles("", "import Test\nlet app = Test.serverName\nlet token = UUID.v4\n", "", endpoint))
	for _, mode := range []string{"lookup", "session", "eager"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			m, err := LoadDir(ctx, filepath.Join(root, "app"), LoadOptions{Eager: mode == "eager", Checked: func(m *CheckedModule) error {
				m.files[0].webApp = true
				return nil
			}})
			if mode != "eager" {
				require.NoError(t, err)
				defer m.Close()
				if mode == "lookup" {
					_, _, err = m.ValueEnv.Lookup(ctx, "token")
					require.ErrorContains(t, err, "in a Web application")
					_, _, err = m.ValueEnv.Lookup(ctx, "app")
				} else {
					_, _, err = m.Eval(ctx, "", "app")
				}
			}
			require.ErrorContains(t, err, "only its host sends them")
			require.Zero(t, requests.Load())
		})
	}
}

func TestAppQueryArgumentImport(t *testing.T) {
	endpoint, requests := usersServer(t)
	for _, tc := range []struct{ name, library, want string }{
		{"query", "import Test\npub label: String! { serverName }", "query"},
		{"mutation", `import Test
pub label: String! { Mutation.addUser(name: "Joe").name }`, "mutation"},
		{"native", "type Inner { import Test }\npub label: String! { Inner.serverName }", "reads GraphQL directly"},
		{"data", `pub label: String! { "ok" }`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const op = "import Test\nlet op = GraphQL.query { user(name: { import Users; Users.label }).name }\n"
			files := targetFiles("web", op+strings.Replace(profileApp, `text("ok")`, `text(op.document)`, 1), tc.library+"\n", endpoint)
			files["other/main.dang"] = "import Users\n" + files["app/main.dang"]
			files["other/dang.toml"] = files["app/dang.toml"]
			root := writeFiles(t, files)
			for _, order := range [][]string{{"app", "other"}, {"other", "app"}} {
				ctx := WithDangModuleCache(context.Background(), &sync.Map{})
				for _, name := range order {
					dir := filepath.Join(root, name)
					check := func(err error) {
						t.Helper()
						if tc.want != "" {
							require.ErrorContains(t, err, tc.want)
							require.ErrorContains(t, err, "users.dang")
						} else {
							require.NoError(t, err)
						}
					}
					check(CheckDir(ctx, dir))
					for _, eager := range []bool{false, true} {
						m, err := LoadDir(ctx, dir, LoadOptions{Eager: eager, Checked: (*CheckedModule).CheckWebApp})
						check(err)
						if err == nil {
							_, found, err := m.ValueEnv.Lookup(ctx, "app")
							require.NoError(t, err)
							require.True(t, found)
							m.Close()
						}
					}
					_, err := CompileJS(ctx, dir, JSOptions{})
					check(err)
					require.Zero(t, requests.Load())
				}
			}
		})
	}
}

func TestAppContext(t *testing.T) {
	ctx := WithStdModuleCache(context.Background(), &sync.Map{})
	dir := writeFiles(t, map[string]string{"main.dang": profileApp})
	ordinary, err := LoadDir(ctx, dir, LoadOptions{})
	require.NoError(t, err)
	defer ordinary.Close()
	require.ErrorContains(t, ordinary.Checked().CheckWebApp(), "wasn't checked")
	other, _, err := ordinary.Eval(ctx, "", "app")
	require.NoError(t, err)

	mod, err := LoadDir(ContextWithTarget(ctx, TargetWeb), dir, LoadOptions{Checked: (*CheckedModule).CheckWebApp})
	require.NoError(t, err)
	defer mod.Close()
	require.NoError(t, mod.Checked().CheckWebApp())
	s, err := mod.NewSession(ctx)
	require.NoError(t, err)
	require.Error(t, s.Rebind("app", other))
	_, err = s.Check(ctx, "", `import Web
import HTML
type Other implements Component[Int!] {
  update(msg: Int!): Other! { self }
  view: View[Int!]! { text(UUID.v4) }
}
start(Other)`)
	require.ErrorContains(t, err, "ambient randomness")
	next, _, err := mod.Eval(ctx, "", "app.dispatch(1)")
	require.NoError(t, err)
	require.NoError(t, s.Rebind("app", next))
	for _, bind := range []bool{true, false} {
		s, err := mod.NewSession(ctx)
		require.NoError(t, err)
		if bind {
			s.BindString("app", "abc")
		} else {
			sn, err := s.Check(ctx, "", `let app = "abc"`)
			require.NoError(t, err)
			_, err = sn.Eval(ctx)
			require.NoError(t, err)
		}
		require.ErrorContains(t, s.Rebind("app", next), "shadowed")
		sn, err := s.Check(ctx, "", "app")
		require.NoError(t, err)
		v, err := sn.Eval(ctx)
		require.NoError(t, err)
		require.Equal(t, "String!", sn.Type.String())
		require.Equal(t, "abc", Display(v))
	}
}

func TestAppCandidateSession(t *testing.T) {
	var out bytes.Buffer
	ctx := ioctx.StdoutToContext(context.Background(), &out)
	root := writeFiles(t, map[string]string{
		"lib/main.dang": "type Thing { n: Int! = 1 }\npub one = Thing\nprint(\"once\")\n",
		"app/dang.toml": "target = \"web\"\n[imports.Lib]\npath = \"../lib\"\n",
		"app/main.dang": "import Lib\nlet app = Lib.one\n" + strings.Replace(profileApp, "let app =", "let r =", 1),
	})
	m, err := LoadDir(ctx, filepath.Join(root, "app"), LoadOptions{})
	require.NoError(t, err)
	defer m.Close()
	_, _, err = m.Eval(ctx, "", "import Lib\nLib.one")
	require.NoError(t, err)
	require.Equal(t, "once\n", out.String())
	_, _, err = m.Eval(ctx, "", `import Web
import Lib
let same: Lib.Thing! = app
let runtime: Runtime[Int!]! = r
print(runtime.html)`)
	require.NoError(t, err)
	require.Equal(t, "once\nok\n", out.String())
}

func TestAppDefaultImport(t *testing.T) {
	root := writeFiles(t, map[string]string{
		"lib/main.dang": "pub title = UUID.v4\n",
		"app/dang.toml": "target = \"web\"\n[imports.Lib]\npath = \"../lib\"\n",
		"app/main.dang": profileApp + "type T { pub label = { import Lib; Lib.title } }\n",
	})
	require.ErrorContains(t, CheckDir(context.Background(), filepath.Join(root, "app")), "UUID.v4 uses ambient randomness")
}

func TestAppImports(t *testing.T) {
	for _, tc := range []struct{ name, sibling, want string }{
		{"mixed", "pub unused: String! { UUID.v4 }", "UUID.v4"},
		{"initializer", `print("dep")`, "writes to stdout"},
		{"split", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			ctx := WithDangModuleCache(ContextWithTarget(ioctx.StdoutToContext(context.Background(), &out), TargetWeb), &sync.Map{})
			root := writeFiles(t, map[string]string{
				"leaf/title.dang":    "pub title = \"ok\"\n",
				"leaf/other.dang":    tc.sibling + "\n",
				"unlinked/main.dang": "print(UUID.v4)\n",
				"lib/dang.toml":      "[imports.Leaf]\npath = \"../leaf\"\n",
				"lib/main.dang":      "import Leaf\npub title = Leaf.title\n",
				"app/dang.toml":      "[imports.Lib]\npath = \"../lib\"\n[imports.Again]\npath = \"../lib/../leaf\"\n",
				"app/main.dang":      "import Lib\nimport Again\n" + strings.Replace(profileApp, `text("ok")`, `text(Lib.title)`, 1),
			})
			// Warm an ordinary web-target cache. A library is not an app.
			require.NoError(t, CheckDir(ctx, filepath.Join(root, "lib")))
			dir := filepath.Join(root, "app")
			for _, eager := range []bool{false, true} {
				m, err := LoadDir(ctx, dir, LoadOptions{Eager: eager, Checked: (*CheckedModule).CheckWebApp})
				if tc.want == "" {
					require.NoError(t, err)
					m.Close()
				} else {
					require.ErrorContains(t, err, tc.want)
					require.ErrorContains(t, err, "import Lib: import Leaf:")
					require.ErrorContains(t, err, "other.dang:1:")
				}
			}
			js, err := CompileJS(ctx, dir, JSOptions{})
			if tc.want != "" {
				require.ErrorContains(t, err, tc.want)
			} else {
				require.NoError(t, err)
				for _, marker := range []string{"Math.random", "Date.now", "$stdout", "crypto.getRandomValues"} {
					require.NotContains(t, js, marker)
				}
			}
			require.Empty(t, out.String(), "no initializer may run before refusal")
		})
	}
}

// The assertion is a trust boundary, not verification or isolation. Node
// observes both module initialization and a dishonest export's hidden state.
func TestAppForeignTrust(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	for _, tc := range []struct{ name, js, want string }{
		{"honest", `export function format(s) { return s.toUpperCase() }`, "OK OK"},
		{"dishonest", `console.log("loaded"); let i=0; export function format(s) { return String(++i) }`, "loaded\n1 2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeFiles(t, map[string]string{
				"main.dang": `import JS
@js(module: "./format.mjs", pure: true)
let format(s: String!): String! { s.toUpper }
` + strings.Replace(profileApp, `text("ok")`, `text(format("ok"))`, 1),
				"format.mjs": tc.js,
			})
			ctx := ContextWithTarget(context.Background(), TargetWeb)
			mod, err := LoadDir(ctx, dir, LoadOptions{})
			require.NoError(t, err)
			defer mod.Close()
			v, _, err := mod.Eval(ctx, "", "app.html")
			require.NoError(t, err)
			require.Equal(t, "OK", Display(v))
			js, err := CompileJS(ctx, dir, JSOptions{Checked: (*CheckedModule).CheckWebApp})
			require.NoError(t, err)
			cmd := exec.Command(node)
			cmd.Stdin = strings.NewReader(js + "\nconsole.log(Dang.app.html, Dang.app.app.view.render)\n")
			out, err := cmd.CombinedOutput()
			require.NoError(t, err, string(out))
			require.Equal(t, tc.want, strings.TrimSpace(string(out)))
		})
	}
}
