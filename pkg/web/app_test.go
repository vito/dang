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
// named app in it.
func writeApp(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range files {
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

pub names: Cmd[[String!]!]! {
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
      l: Load! => { emit Users.names.map { ns => Loaded(ns) } }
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
			files: with(usersFiles, "users/main.dang", "import Test\nimport Web\n\npub names: Cmd[[String!]!]! { loadItem(\"names\") { v => [] } }\n"),
		},
		"unused by the app": {
			files: with(usersFiles, "app/dang.toml", noEndpoint, "app/main.dang", "import Test\n"+counterApp+"let app = start(Counter)\n"),
		},
		"queried by the app": {
			files: with(usersFiles, "app/dang.toml", noEndpoint, "app/main.dang", "import Test\n"+counterApp+"let q = GraphQL.query { users.{{name}} }\nlet app = start(Counter)\n"),
			want:  []string{"the app queries Test, which ", " declares without an endpoint"},
		},
		// Reached through another library.
		"a library's library": {
			files: with(usersFiles,
				"team/dang.toml", usersPath,
				"team/main.dang", "import Users\nimport Web\n\npub names: Cmd[[String!]!]! { Users.names }\n",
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
	return strings.Replace(usersFiles["app/main.dang"], "emit Users.names.map { ns => Loaded(ns) }", load, 1)
}

// Only its host sends an app's GraphQL. Code that would send some itself, the
// app's or a library's, by the library's own client, is refused as the app
// loads: on the server where the JS backend refuses it, so not in what the app
// never reaches of a library.
func TestSendsGraphQLItself(t *testing.T) {
	const direct = "\npub now: [{{name: String!}}!]! {\n  Test.users.{{name}}\n}\n"
	configured := with(usersFiles, "app/dang.toml", usersFiles["app/dang.toml"]+testImport)
	users := func(src string) string { return usersFiles["users/main.dang"] + src }
	reached := sendsApp("names = Users.now.map { u => u.name }")
	for name, tc := range map[string]struct {
		files map[string]string
		// at is where the server says it is, "" for an app accepted.
		at string
	}{
		"a library's, reached":   {with(configured, "users/main.dang", users(direct), "app/main.dang", reached), filepath.Join("users", "main.dang") + ":13:14"},
		"a library's, unreached": {with(configured, "users/main.dang", users(direct)), ""},
		"a library's GraphQL.run": {
			with(configured, "users/main.dang", users(strings.Replace(direct, "Test.users.{{name}}", "GraphQL.run(GraphQL.query { users.{{name}} })", 1)), "app/main.dang", reached),
			filepath.Join("users", "main.dang") + ":13:3",
		},
		// Loading the library runs it.
		"a library's top level": {with(configured, "users/main.dang", users("\nlet all = Test.users.{{name}}\n")), filepath.Join("users", "main.dang") + ":12:22"},
		"its own, uncalled":     {with(configured, "app/main.dang", "import Test\n"+usersFiles["app/main.dang"]+"let all: Int! { users.{{name}}.length }\n"), filepath.Join("app", "main.dang")},
	} {
		t.Run(name, func(t *testing.T) {
			dir := writeApp(t, tc.files)
			server, js := commands["serve --server"](t, dir), commands["serve"](t, dir)
			if tc.at == "" {
				if server != nil || js != nil {
					t.Fatalf("on the server: %v\nin JS: %v\nwant both to accept it", server, js)
				}
				return
			}
			refuses(t, server, tc.at, "a web app doesn't send GraphQL itself", "query block")
			refuses(t, js, "main.dang:", "GraphQL")
		})
	}
}

// What the check as the app loads can't see still sends nothing: here, what is
// passed to a function the JS backend refuses, whose arguments its compiler,
// which does the looking, never gets to.
func TestSendsGraphQLUnseen(t *testing.T) {
	var requests atomic.Int64
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_, _ = w.Write([]byte(`{"data": {"users": [{"name": "ann"}]}}`))
	}))
	t.Cleanup(api.Close)
	config := strings.Replace(testImport, "http://127.0.0.1:1/query", api.URL, 1)
	for name, body := range map[string]string{
		"a selection": "Test.users.{{name}}",
		"GraphQL.run": "GraphQL.run(GraphQL.query { users.{{name}} })",
	} {
		t.Run(name, func(t *testing.T) {
			dir := writeApp(t, with(usersFiles,
				"users/dang.toml", config,
				"users/main.dang", "import Test\n\npub now: String! {\n  YAML.encode("+body+")\n}\n",
				"app/dang.toml", usersFiles["app/dang.toml"]+config,
				"app/main.dang", sendsApp("names = [Users.now]"),
			))
			host, err := NewHost(context.Background(), dir, Options{Server: true, Logf: t.Logf})
			if err != nil {
				t.Fatalf("seen as the app loads, so this tests nothing: %v", err)
			}
			t.Cleanup(host.Close)
			rec := httptest.NewRecorder()
			host.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
			if rec.Code != http.StatusInternalServerError {
				t.Errorf("the page: %d %s, want its error", rec.Code, rec.Body)
			}
			contains(t, rec.Body.String(), "a web app doesn't send GraphQL itself")
		})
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
				"app/main.dang", "import JS\n"+counterApp+"@js(module: \"./look.js\", only: true)\npub look(n: Int!): String! { raise \"JS only\" }\nlet app = start(Counter)\n",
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
