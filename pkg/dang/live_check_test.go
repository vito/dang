package dang

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/vito/dang/v2/pkg/ioctx"
)

// usersLibrary is a library over the Test import, shared by scripts and
// live apps: functions that read, and wait, for scripts; and queries as
// data, which an app fetches and a script runs.
const usersLibrary = `import Test

# For a script: it reads GraphQL where it is called, and waits.
pub listUsers: [String!]! {
  users.{{name}}.map { u => u.name }
}

pub firstUser: String! {
  shout(listUsers[0] ?? "nobody")
}

pub countNow: Int! {
  GraphQL.run(usersQuery).length
}

# For either: a query as data. A fragment names the data's type.
pub usersQuery = GraphQL.query { users.{{name}} }

fragment Named on User {{name, status}}

pub userQuery(name: String!): GraphQL.Query[Named]! {
  GraphQL.query { user(name: name).{{...Named}} }
}

pub shout(s: String!): String! {
  s.toUpper
}

interface Source {
  names: [String!]!
}

type Fixed implements Source {
  pub names: [String!]! { ["ann"] }
}

type Remote implements Source {
  pub names: [String!]! { listUsers }
}

type Config {
  pub title: String! = "users"

  pub heading: String! { shout(title) }
}

type Client {
  pub prefix: String! = ""

  pub one(name: String!): GraphQL.Query[Named]! { userQuery(prefix + name) }

  pub fetchNow: [String!]! { users.{{name}}.map { u => prefix + u.name } }
}
`

// liveFiles are the files of an app, in app, importing Test and the Users
// library, in users.
func liveFiles(app string) map[string]string {
	return liveFilesAt(app, "")
}

// liveFilesAt is liveFiles with Test served at endpoint, for the app and
// the library alike.
func liveFilesAt(app, endpoint string) map[string]string {
	test := "[imports.Test]\nschema = \"../schema.graphqls\"\n"
	if endpoint != "" {
		test += "endpoint = \"" + endpoint + "\"\n"
	}
	return map[string]string{
		"schema.graphqls":  queryTestSchema,
		"app/dang.toml":    test + "\n[imports.Users]\npath = \"../users\"\n",
		"app/main.dang":    app,
		"users/dang.toml":  test,
		"users/users.dang": usersLibrary,
	}
}

// usersServer serves Test for as long as the test runs, returning its
// endpoint: two users, however they are asked for.
func usersServer(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Query string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(req.Query, "user(") {
			_, _ = io.WriteString(w, `{"data": {"f0": {"name": "ann", "status": "UP"}}}`)
			return
		}
		users := `[{"name": "ann"}, {"name": "bo"}]`
		_, _ = io.WriteString(w, `{"data": {"users": `+users+`, "f0": `+users+`}}`)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// liveApp is a live app: a component whose update and view run the given
// statements, with rest declared beside it.
func liveApp(update, view, rest string) string {
	if view == "" {
		view = `p(names.join(", "))`
	}
	return `import HTML
import Live
import Test
import Users

type App implements Component[String!] {
  names: [String!]! = []

  update(msg: String!): App! {
    ` + update + `
    self
  }

  view: Node[String!]! {
    ` + view + `
  }
}

let live = start(App)
` + rest
}

// checkLiveEverywhere checks the app in dir as each command does: the
// interpreter running it, a host loading it to serve from the server, and
// the JS backend compiling it.
func checkLiveEverywhere(t *testing.T, dir string) map[string]error {
	t.Helper()
	ctx := context.Background()
	errs := map[string]error{}
	_, errs["RunDir"] = RunDir(ctx, dir, false)
	mod, err := LoadDir(ctx, dir, LoadOptions{})
	if err == nil {
		mod.Close()
	}
	errs["LoadDir"] = err
	_, errs["CompileJS"] = CompileJS(ctx, dir, JSOptions{})
	return errs
}

// What a module defining `live` may run can't wait for GraphQL: a read
// outside a query block that its code reaches, in a library too, is the
// same error from every command, at the app's end of the way there.
func TestLiveReachesGraphQL(t *testing.T) {
	const direct = "GraphQL outside a query block: this module's `live` is compiled to JS, or run by a host, where code can't wait for a response"
	const reaches = "this reaches GraphQL outside a query block ("
	const fix = "have the library return the query (GraphQL.query { ... }), which this module sends with Live's fetch and a script with GraphQL.run"
	for name, tc := range map[string]struct {
		update, view, rest string
		// want are parts of the one error; at is the source line it
		// points at.
		want []string
		at   string
	}{
		"a library function": {
			update: "names = Users.listUsers",
			want:   []string{reaches + "`App.update` → `Users.listUsers` (users/users.dang:4) → reads `users.{{…}}`)", fix},
			at:     "names = Users.listUsers",
		},
		"a library function calling another": {
			update: "names = [firstUser]",
			want:   []string{reaches + "`App.update` → `firstUser` (users/users.dang:8) → `listUsers` (users/users.dang:4) → reads `users.{{…}}`)"},
			at:     "names = [firstUser]",
		},
		"in view": {
			view: `p(Users.listUsers.join(", "))`,
			want: []string{reaches + "`App.view` → `Users.listUsers` (users/users.dang:4) → reads `users.{{…}}`)"},
			at:   `p(Users.listUsers.join(", "))`,
		},
		"a method": {
			update: "names = Client().fetchNow",
			want:   []string{reaches + "`App.update` → ", "`Client.fetchNow`", "reads `users.{{…}}`"},
			at:     "names = Client().fetchNow",
		},
		"a block passed to a builtin": {
			update: "names = names.map { n => n + Users.listUsers.join(\",\") }",
			want:   []string{reaches + "`App.update` → `Users.listUsers` (users/users.dang:4) → reads `users.{{…}}`)"},
			at:     "names = names.map",
		},
		"an interface member's implementation": {
			update: "names = sourced(Fixed())",
			rest:   "\nlet sourced(s: Source!): [String!]! {\n  s.names\n}\n",
			want:   []string{reaches + "`sourced` → `s.names` → `Remote.names` (users/users.dang:38) → `listUsers` (users/users.dang:4) → reads `users.{{…}}`)"},
			at:     "s.names",
		},
		"a function reference": {
			update: "let f = &Users.listUsers\n    names = f()",
			want:   []string{reaches + "`App.update` → `&Users.listUsers` (users/users.dang:4) → reads `users.{{…}}`)"},
			at:     "let f = &Users.listUsers",
		},
		"a stored callback": {
			update: "emit saveItem(\"k\", \"v\").map { m => Users.listUsers.join(m) }",
			want:   []string{reaches + "`App.update` → `Users.listUsers` (users/users.dang:4) → reads `users.{{…}}`)"},
			at:     "emit saveItem",
		},
		"a type's other method": {
			// A type is compiled whole.
			update: "emit fetch(Client().one(msg)).map { u => u!.name }",
			want:   []string{reaches + "`App.update` → `Client` (users/users.dang:47) → `Client.fetchNow`, compiled with `Client` (users/users.dang:52) → reads `users.{{…}}`)"},
			at:     "emit fetch(Client().one(msg))",
		},
		"in the app itself": {
			update: "names = users.{{name}}.map { u => u.name }",
			want:   []string{direct, "put this in a query block (query { ... })"},
			at:     "names = users.{{name}}.map",
		},
		"in the app's other code": {
			// All of the module is compiled, whatever `live` reaches.
			rest: "\nlet unused: [String!]! {\n  users.{{name}}.map { u => u.name }\n}\n",
			want: []string{direct},
			at:   "users.{{name}}.map",
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(writeFiles(t, liveFiles(liveApp(tc.update, tc.view, tc.rest))), "app")
			var first string
			for what, err := range checkLiveEverywhere(t, dir) {
				require.Error(t, err, what)
				for _, want := range tc.want {
					require.Contains(t, err.Error(), want, what)
				}
				// A normal source frame, at the app's end.
				require.Contains(t, err.Error(), "main.dang", what)
				require.Contains(t, err.Error(), tc.at, what)
				if first == "" {
					first = err.Error()
				}
				require.Equal(t, first, err.Error(), "%s reports another error", what)
			}
			t.Log(first)
		})
	}
}

// Code a module defining `live` can't reach isn't checked, and queries as
// data are fine anywhere: the library's reading functions go unused.
func TestLiveAcceptsUnreached(t *testing.T) {
	for name, tc := range map[string]struct{ update, view, rest string }{
		"the library unused": {},
		"a library function that doesn't read": {
			update: "names = [shout(msg)]",
		},
		"a library's queries": {
			update: "emit fetch(Users.usersQuery).map { us => us[0]!.name }\n    emit fetch(userQuery(msg)).map { u => u!.name }",
		},
		"a query block": {
			update: "emit query { users.{{name}} }.map { us => us[0]!.name }",
		},
		"an interface nothing reading satisfies": {
			update: "names = [titled(Config())]",
			rest:   "\ninterface Titled {\n  heading: String!\n}\n\nlet titled(t: Titled!): String! {\n  t.heading\n}\n",
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(writeFiles(t, liveFiles(liveApp(tc.update, tc.view, tc.rest))), "app")
			for what, err := range checkLiveEverywhere(t, dir) {
				require.NoError(t, err, what)
			}
		})
	}
}

// GraphQL.run waits too: a module defining `live` may not reach it, and is
// told to fetch.
func TestLiveReachesGraphQLRun(t *testing.T) {
	for name, tc := range map[string]struct {
		update string
		want   []string
	}{
		"in the app": {
			update: "names = GraphQL.run(Users.usersQuery).map { u => u.name }",
			want:   []string{"GraphQL.run sends a query and waits for its data, but this module's `live` is compiled to JS, or run by a host, where code can't wait: fetch the query with Live's fetch"},
		},
		"in a library": {
			update: "names = [toString(Users.countNow)]",
			want:   []string{"this reaches GraphQL.run (`App.update` → `Users.countNow` (users/users.dang:12) → calls `GraphQL.run`)", "fetch that with Live's fetch"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(writeFiles(t, liveFiles(liveApp(tc.update, "", ""))), "app")
			for what, err := range checkLiveEverywhere(t, dir) {
				require.Error(t, err, what)
				for _, want := range tc.want {
					require.Contains(t, err.Error(), want, what)
				}
			}
		})
	}
}

// A module's top-level code runs when something loads it. A library's
// declaration that reads GraphQL is reached where the app reads it, and not
// otherwise; its statements run when it is imported, and the JS backend
// compiles all of a module with statements, so then all of it is reached.
func TestLiveReachesTopLevel(t *testing.T) {
	const cached = "import Test\n\npub cached = users.{{name}}.map { u => u.name }\n\npub fine = \"fine\"\n"
	const loud = "import Test\n\npub namesNow: [String!]! {\n  users.{{name}}.map { u => u.name }\n}\n\npub fine = \"fine\"\n\nprint(\"loaded\")\n"
	for name, tc := range map[string]struct {
		library, update string
		want, at        string
	}{
		"a declaration read": {
			library: cached,
			update:  "names = Users.cached",
			want:    "this reaches GraphQL outside a query block (`App.update` → `Users.cached` (users/users.dang:3) → reads `users.{{…}}`)",
			at:      "names = Users.cached",
		},
		"a declaration read by its name alone": {
			library: cached,
			update:  "names = cached",
			want:    "this reaches GraphQL outside a query block (`App.update` → `cached` (users/users.dang:3) → reads `users.{{…}}`)",
			at:      "names = cached",
		},
		"a declaration unread": {
			library: cached,
			update:  "names = [fine]",
		},
		"statements": {
			library: loud,
			update:  "names = [fine]",
			want:    "this reaches GraphQL outside a query block (the top level of `Users` → `namesNow`, compiled with `Users`, which has top-level statements (users/users.dang:3) → reads `users.{{…}}`)",
			at:      "import Users",
		},
	} {
		t.Run(name, func(t *testing.T) {
			// Loading the library runs its top level, which reads.
			files := liveFilesAt(liveApp(tc.update, "", ""), usersServer(t))
			files["users/users.dang"] = tc.library
			dir := filepath.Join(writeFiles(t, files), "app")
			for what, err := range checkLiveEverywhere(t, dir) {
				if tc.want == "" {
					require.NoError(t, err, what)
					continue
				}
				require.Error(t, err, what)
				require.Contains(t, err.Error(), tc.want, what)
				require.Contains(t, err.Error(), tc.at, what)
			}
		})
	}

	// The backend's own verdict on the module with statements, compiled
	// for a program that is no live app: it compiles all of it.
	files := liveFiles("import Users\n\npub greeting = fine\n")
	files["users/users.dang"] = loud
	dir := filepath.Join(writeFiles(t, files), "app")
	_, err := CompileJS(context.Background(), dir, JSOptions{})
	require.ErrorContains(t, err, "users.dang:4:9: GraphQL outside a query block: code compiled to JS can't wait")
}

// A library's component is run by Live's runtime, through the Component
// interface: what its update reads is reached where the app starts it.
func TestLiveReachesThroughRuntime(t *testing.T) {
	files := liveFiles(`import Live
import Users

let live = start(Board)
`)
	files["users/users.dang"] = `import HTML
import Live
import Test

type Board implements Component[String!] {
  names: [String!]! = []

  update(msg: String!): Board! {
    names = users.{{name}}.map { u => u.name }
    self
  }

  view: Node[String!]! { p(names.join(", ")) }
}
`
	dir := filepath.Join(writeFiles(t, files), "app")
	for what, err := range checkLiveEverywhere(t, dir) {
		require.Error(t, err, what)
		require.Contains(t, err.Error(), "this reaches GraphQL outside a query block (`live` → ", what)
		require.Contains(t, err.Error(), "`Board.update`", what)
		require.Contains(t, err.Error(), "(users/users.dang:8) → reads `users.{{…}}`)", what)
		require.Contains(t, err.Error(), "let live = start(Board)", what)
		t.Log(err)
	}
}

// Compiled to JS, using a type takes the type, whose code is compiled
// together, whether or not any of it is called: reading a static, matching
// a value against it, decoding into it.
func TestLiveReachesTypeUses(t *testing.T) {
	const library = `import Test

type Loader {
  self {
    pub cached: [String!]! = users.{{name}}.map { u => u.name }
  }
}

interface Source {
  names: [String!]!
}

type Remote implements Source {
  pub names: [String!]! { users.{{name}}.map { u => u.name } }
}

type Local implements Source {
  pub names: [String!]! { ["local"] }
}

type Saved {
  pub label: String! = ""

  pub reload: [String!]! { users.{{name}}.map { u => u.name } }
}
`
	const reaches = "this reaches GraphQL outside a query block ("
	for name, tc := range map[string]struct{ update, rest, want, at string }{
		"a static read": {
			update: "names = Loader.cached",
			want:   reaches + "`App.update` → `Loader` (users/users.dang:3) → reads `users.{{…}}`)",
			at:     "names = Loader.cached",
		},
		"a type pattern": {
			update: "names = [kind(Local())]",
			rest:   "\nlet kind(s: Source!): String! {\n  case (s) {\n    r: Remote! => \"remote\"\n    else => \"other\"\n  }\n}\n",
			want:   reaches + "`kind` → `Remote.names`, compiled with `Remote` (users/users.dang:14) → reads `users.{{…}}`)",
			at:     "r: Remote! =>",
		},
		"a cast decoding into it": {
			update: "names = [(JSON.decode(msg) :: Saved!).label]",
			want:   reaches + "`App.update` → `Saved.reload`, compiled with `Saved` (users/users.dang:24) → reads `users.{{…}}`)",
			at:     "names = [(JSON.decode(msg) :: Saved!).label]",
		},
	} {
		t.Run(name, func(t *testing.T) {
			// Loading the library makes its statics, which read.
			files := liveFilesAt(liveApp(tc.update, "", tc.rest), usersServer(t))
			files["users/users.dang"] = library
			dir := filepath.Join(writeFiles(t, files), "app")
			for what, err := range checkLiveEverywhere(t, dir) {
				require.Error(t, err, what)
				require.Contains(t, err.Error(), tc.want, what)
				require.Contains(t, err.Error(), tc.at, what)
			}
		})
	}
}

// The body of a @js binding is the interpreter's fallback: compiled to JS,
// a call runs the JavaScript it binds, so what the body does is no concern
// of a live app's. A binding is how one does what the JS backend can't.
func TestLiveBindingsAreLeaves(t *testing.T) {
	files := liveFiles("import Codec\n" + liveApp("names = Codec.parse(msg)", "", ""))
	files["app/dang.toml"] += "\n[imports.Codec]\npath = \"../codec\"\n"
	files["codec/codec.dang"] = `import JS

@js(module: "./codec.mjs")
pub parse(s: String!): [String!]! {
  YAML.decode(s) :: [String!]!
}
`
	files["codec/codec.mjs"] = "export function parse(s) { return s.split(\",\"); }\n"
	dir := filepath.Join(writeFiles(t, files), "app")
	for what, err := range checkLiveEverywhere(t, dir) {
		require.NoError(t, err, what)
	}
}

// The JS backend's other limits are the checker's too, for a module
// defining `live`, where the backend lists them itself: YAML and TOML
// statics. A program that defines no `live` uses them freely, interpreted.
func TestLiveReachesUnsupported(t *testing.T) {
	for name, tc := range map[string]struct{ app, want string }{
		"in the app": {
			app:  liveApp("names = YAML.decode(msg) :: [String!]!", "", ""),
			want: "YAML encoding and decoding are not supported by the JS backend yet, and this module is compiled to JS: it defines `live`",
		},
		"reached": {
			app:  liveApp("names = parsed(msg)", "", "\nlet parsed(s: String!): [String!]! {\n  Users.parse(s)\n}\n"),
			want: "this reaches code the JS backend can't compile (`parsed` → `Users.parse` (users/users.dang:1) → uses `TOML.decode`): TOML encoding and decoding are not supported by the JS backend yet",
		},
	} {
		t.Run(name, func(t *testing.T) {
			files := liveFiles(tc.app)
			files["users/users.dang"] = "pub parse(s: String!): [String!]! {\n  TOML.decode(s) :: [String!]!\n}\n"
			dir := filepath.Join(writeFiles(t, files), "app")
			for what, err := range checkLiveEverywhere(t, dir) {
				require.Error(t, err, what)
				require.Contains(t, err.Error(), tc.want, what)
			}
		})
	}

	files := liveFiles("import Users\n\npub parsed = Users.parse(\"a = 1\") rescue {\n  e: Error! => [e.message]\n}\n")
	files["users/users.dang"] = "pub parse(s: String!): [String!]! {\n  TOML.decode(s) :: [String!]!\n}\n"
	_, err := RunDir(context.Background(), filepath.Join(writeFiles(t, files), "app"), false)
	require.NoError(t, err)
}

// A program that defines no `live` is no live app, whatever it imports: a
// script builds commands, tests a component and reads GraphQL where it
// likes, and sends a library's queries with GraphQL.run.
func TestLiveScriptsReadAnywhere(t *testing.T) {
	script := `import HTML
import Live
import Test
import Users

type Counter implements Component[String!] {
  seen: [String!]! = []

  update(msg: String!): Counter! {
    seen += [msg]
    emit saveItem("seen", msg)
    self
  }

  view: Node[String!]! { p(seen.join(", ")) }
}

# A component, tested: not served.
let rt = start(Counter).dispatch("hi")
print(rt.html)
print(rt.sent.length)

# A command, built.
let c = fetch(Users.usersQuery).map { us => us.length }
print(c.name)

# GraphQL, read at the top level, and through the library.
print(users.{{name}}.map { u => u.name }.join(", "))
print(Users.firstUser)
print(GraphQL.run(Users.usersQuery).length)
print(GraphQL.run(userQuery("ann"))!.status)
print(Users.countNow)
`
	dir := filepath.Join(writeFiles(t, liveFilesAt(script, usersServer(t))), "app")
	var out bytes.Buffer
	_, err := RunDir(ioctx.StdoutToContext(context.Background(), &out), dir, false)
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	require.Equal(t, []string{"query", "ann, bo", "ANN", "2", "UP", "2"}, lines[len(lines)-6:], out.String())
	require.Contains(t, out.String(), "hi")
}
