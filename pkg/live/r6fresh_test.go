package live

// Round 6 review, r6-fresh (cold reader). These tests record what the tip
// (397a212) does, as run: they pass there, and the ones marked DEFECT pass
// because the defect is present, so fixing it fails the test that names it.

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/vito/dang/v2/pkg/dang"
)

// r6freshApp is testdata/r6fresh, by its path from demos/live (see appDir):
// the app a cold reader wrote from docs/lit/web-apps.md, a roster that reads
// the users in one query, adds, renames and removes them, and guards against
// a second write while one is pending.
const r6freshApp = "../../pkg/live/testdata/r6fresh"

var ansi = regexp.MustCompile("\x1b\\[[0-9;]*m")

func plain(s string) string { return ansi.ReplaceAllString(s, "") }

// r6verdicts is what each way of checking the app in dir says of it: the
// host compiling it to JS, the host loading it on the server, and `dang
// <dir>`.
func r6verdicts(t *testing.T, dir string) (js, server, run string) {
	t.Helper()
	js, server = hostErrors(t, dir)
	if _, err := dang.RunDir(context.Background(), dir, false); err != nil {
		run = err.Error()
	}
	return plain(js), plain(server), plain(run)
}

// The app checks the same every way.
func TestR6FreshVerdict(t *testing.T) {
	js, server, run := r6verdicts(t, appDir(r6freshApp))
	if js != "" || server != "" || run != "" {
		t.Errorf("refused:\n js: %s\n server: %s\n dang <dir>: %s", js, server, run)
	}
}

var r6freshScript = jsScript{app: r6freshApp, events: []jsEvent{
	// Version 1 is the roster loaded. Type a name, submit, promote the
	// second user, remove the third, and remove them again from the view
	// that still showed them.
	{Version: 1, Path: "1.0", Type: "input", Value: "Ada"},
	{Version: 2, Path: "1", Type: "submit"},
	{Version: 4, Path: "3.1.1", Type: "click"},
	{Version: 6, Path: "3.2.2", Type: "click"},
	{Version: 6, Path: "3.2.2", Type: "click"},
}}

// Both hosts run the app alike: the same views and commands, one request
// for each command.
func TestR6Fresh(t *testing.T) {
	r := r6agree(t, r6freshScript)
	contains(t, r.view(), `<h1>2 users</h1>`, `<p class="error">user not found</p>`, `Dr. Jane Smith (reports to John Doe)`)
	if total := r.requests.total(); total != 8 {
		t.Errorf("the server sent %d requests, want 8", total)
	}
	if n := len(r.requests.sentMutations()); n != 4 {
		t.Errorf("the server sent %d mutations, want 4", n)
	}
}

// DEFECT: toString of a query passes the checker on the web target (where
// interpolating one is refused), and shows the query's record in the page.
func TestR6QueryAsText(t *testing.T) {
	r := r6agree(t, jsScript{app: "../../pkg/live/testdata/r6odd"})
	contains(t, r.view(),
		`<li>{{api: "Test", document: "query Query { f0: serverInfo { version } }"`,
		`<li>{{api: "Test", document: "mutation Mutation($v0: ID!) { f0: deleteUser(id: $v0) }"`,
	)
}

// DEFECT: JSON.encode of a query passes the checker on the web target, and
// the hosts then disagree when it runs: compiled to JS it encodes the
// query's record, and on the server the event fails naming a Go type.
func TestR6QueryAsJSON(t *testing.T) {
	script := jsScript{app: "../../pkg/live/testdata/r6json", events: []jsEvent{{Version: 0, Path: "0", Type: "click"}}}
	if js, server, run := r6verdicts(t, appDir(script.app)); js != "" || server != "" || run != "" {
		t.Fatalf("refused:\n js: %s\n server: %s\n dang <dir>: %s", js, server, run)
	}
	r := startServer(t, script)
	_, _, err := r.v.handle(r.ctx, r.mod, fireSrc(script.events[0]))
	if err == nil || !strings.Contains(err.Error(), "JSON.encode: json: unsupported type: func(context.Context, dang.ValueScope") {
		t.Errorf("on the server: got %v, want the encoding error", err)
	}
	node, lookErr := exec.LookPath("node")
	if lookErr != nil {
		t.Skip("node is not installed")
	}
	log, _ := jsRun(t, node, script)
	contains(t, strings.Join(log, "\n"), `<li>{"api":"Test","document":"query Query { f0: users { name } }"`)
}

// r6agree drives script on the server and compiled to JS, requiring the two
// to log the same.
func r6agree(t *testing.T, script jsScript) *serverRun {
	t.Helper()
	r := serverRunOf(t, script)
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	got, requests := jsRun(t, node, script)
	if requests.total() != r.requests.total() {
		t.Errorf("JS sent %d requests, the server %d", requests.total(), r.requests.total())
	}
	want := r.host.log
	if len(got) != len(want) {
		t.Errorf("got %d entries, want %d", len(got), len(want))
	}
	for i := range min(len(got), len(want)) {
		if got[i] != want[i] {
			t.Errorf("entry %d differs:\n server: %s\n     js: %s", i, want[i], got[i])
		}
	}
	return r
}

// r6probe is a line of a web app's update (see hostApp: its message is a
// String!, and it has names, a [String!]!), with top-level declarations if
// any, and what checking the app says.
type r6probe struct {
	name, top, update string
	// want is in the verdict; empty, the app is accepted.
	want string
	// jsOnly says only the host compiling to JS refuses it (with want):
	// the server host and `dang <dir>` accept it. A DEFECT, each one.
	jsOnly bool
}

// What the web target accepts and refuses, as a newcomer writing a first app
// meets it. Every way of checking gives the one verdict, but for jsOnly.
func TestR6Probes(t *testing.T) {
	for _, tc := range r6probes {
		t.Run(tc.name, func(t *testing.T) {
			dir := hostApp(t, "target = \"web\"\n", tc.update)
			main := filepath.Join(dir, "main.dang")
			src, err := os.ReadFile(main)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(main, []byte(strings.Replace(string(src), "type App implements", tc.top+"\n\ntype App implements", 1)), 0o644); err != nil {
				t.Fatal(err)
			}
			js, server, run := r6verdicts(t, dir)
			switch {
			case tc.jsOnly:
				if !strings.Contains(js, tc.want) || server != "" || run != "" {
					t.Errorf("want only JS to refuse it with %q:\n js: %s\n server: %s\n dang <dir>: %s", tc.want, js, server, run)
				}
				return
			case tc.want == "":
				if js != "" {
					t.Errorf("refused:\n%s", js)
				}
			case !strings.Contains(js, tc.want):
				t.Errorf("missing %q in:\n%s", tc.want, js)
			}
			if js != server || js != run {
				t.Errorf("the verdicts differ:\n js: %s\n server: %s\n dang <dir>: %s", js, server, run)
			}
		})
	}
}

const (
	r6held  = "on the web target a GraphQL object can't be held"
	r6exact = "a record's fields and their types must match the input's exactly, nullability included"
)

var r6probes = []r6probe{
	// Reads and writes that work.
	{name: "fetch", update: `emit fetch(primaryUser.{{name}}).map { u => u.name }`},
	{name: "null check on fetched data", update: `emit fetch(user(id: msg :: ID!).{{name}}).map { u => if (u == null) { "none" } else { u.name } }`},
	{name: "enum argument", update: `emit fetch(usersByStatus(status: ACTIVE).{{name}}).map { us => msg }`},
	{name: "conditional query", update: `emit fetch(if (msg == "") { users.{{name}} } else { usersByStatus(status: ACTIVE).{{name}} }).map { us => msg }`},
	{name: "generic helper over queries", top: `let twice[r](q: GraphQL.Query[r]!): Cmd[r]! { fetch(q).andThen { x => fetch(q) } }`, update: `emit twice(serverInfo.version)`},
	{name: "top-level query", top: `let everyone = users.{{name}}`, update: `emit fetch(everyone).map { us => msg }`},
	{name: "several mutation fields", update: `emit send(Test.Mutation.{{a: deleteUser(id: msg :: ID!), b: deleteUser(id: "User:2")}}).map { r => msg }`},
	{name: "fragment on Mutation", top: `fragment Wipe on Mutation {{ gone: deleteUser(id: "User:2") }}`, update: `emit send(Test.Mutation.{{ ...Wipe }}).map { r => msg }`},
	{name: "mutation then message", update: `emit send(Mutation.deleteUser(id: msg :: ID!)).map { gone => if (gone) { "gone" } else { "still here" } }.rescuing { e => e.message }`},
	{name: "polling", update: `emit after(1000, msg)`},
	{name: "input from a function", top: `let renameInput(to: String!): UpdateUserInput! { {{name: to :: String, email: null :: String, age: null :: Int}} }`, update: `emit send(Mutation.updateUser(id: "User:1", input: renameInput(msg)).{{name}}).map { u => msg }`},
	{name: "qualified enums in an input record", update: `emit fetch(sortedUsers(sort: {{field: UserSortField.NAME, direction: SortDirection.ASC}}).{{name}}).map { us => msg }`},

	// Refusals that say what to do.
	{name: "object held", update: "let u = primaryUser\n    emit fetch(u.{{name}}).map { u => u.name }", want: r6held + ": select its fields, primaryUser.{{ ... }}"},
	{name: "objects fetched", update: `emit fetch(users).map { us => msg }`, want: r6held},
	{name: "mutation's object unselected", update: `emit send(Mutation.createUser(input: {{name: msg, email: msg, age: null :: Int}})).map { u => msg }`, want: r6held + ": select its fields, createUser.{{ ... }}"},
	{name: "object parameter", top: `let nameOf(u: User!): GraphQL.Query[String!]! { u.name }`, update: `names = []`, want: "a GraphQL object can't be held, and u holds one"},
	{name: "argument that queries", update: `emit fetch(user(id: primaryUser.id).{{name}}).map { u => msg }`, want: "an argument is evaluated where the query is made, so it can't query GraphQL itself"},
	{name: "statement mutation", update: `Mutation.deleteUser(id: msg :: ID!)`, want: "this mutation is never sent"},
	{name: "query in a view", top: `let banner: Node[String!]! { p(serverInfo.version) }`, update: `names = []`, want: "hint: on the web target this is a query, not its data"},
	{name: "query compared with data", update: `if (serverInfo.version == "1.0.0") { names = [] }`, want: "cannot compare GraphQL.Query[String!]! with String!"},
	{name: "query interpolated", update: `names = ["v${serverInfo.version}"]`, want: "cannot interpolate GraphQL.Query[String!]!: it is a query, not the text it would fetch"},
	{name: "query sent", update: `emit send(users.{{name}}).map { us => msg }`, want: "a query is not a mutation"},
	{name: "GraphQL.run", update: `names = [GraphQL.run(GraphQL.query { serverInfo.version })]`, want: "GraphQL.run is unavailable on the web target"},
	{name: "root field named like a tag", update: `emit fetch(search(query: msg).{{ ... on User {{ name }}, ... on Post {{ title }} }}).map { hits => msg }`, want: `ambiguous reference to "search": provided by imports [HTML Test]`},

	// Refusals that left a newcomer guessing.
	// The record printed is the input's own shape: bare nulls are the
	// mismatch (they want `null :: String`), which nothing says.
	{name: "input record, bare nulls", update: `emit send(Mutation.updateUser(id: msg :: ID!, input: {{name: msg :: String, email: null, age: null}}).{{name}}).map { u => msg }`, want: "cannot use {age: Int, email: String, name: String}! as Test.UpdateUserInput!: " + r6exact},
	// A String! isn't taken for an input's String, nor 3 for its Int, and
	// the field at fault isn't named.
	{name: "input record, non-null for nullable", update: `emit send(Mutation.updateUser(id: msg :: ID!, input: {{name: msg, email: null :: String, age: null :: Int}}).{{name}}).map { u => msg }`, want: "cannot use {age: Int, email: String, name: String!}! as Test.UpdateUserInput!: " + r6exact},
	{name: "input record, literal for nullable", update: `emit send(Mutation.createUser(input: {{name: msg, email: msg, age: 3}}).{{id}}).map { u => msg }`, want: "cannot use {age: Int!, email: String!, name: String!}! as Test.CreateUserInput!: " + r6exact},
	{name: "input record, partial", update: `emit send(Mutation.updateUser(id: msg :: ID!, input: {{name: msg :: String}}).{{name}}).map { u => msg }`, want: `missing field "email"`},
	// The fix is .map on the command; the message proposes a handle.
	{name: "command of the data emitted", update: `emit fetch(users.{{name}})`, want: "handle it, and emit it as a Cmd[String!]"},
	{name: "nullable data's field", update: `emit fetch(user(id: msg :: ID!).{{name}}).map { u => u.name }`, want: "this emits Cmd[String], but App.update (as Component[String!].update) may only emit Cmd[String!]"},
	// map then rescuing needs the first widened by hand (`:: AB!`).
	{name: "map then rescuing", top: "type A { s: String! }\ntype B { s: String! }\nunion AB = A | B", update: "let c: Cmd[AB!]! = fetch(serverInfo.version).map { v => A(v) }.rescuing { e => B(e.message) }\n    names = []", want: "block argument body has type B! but expected type A!"},

	// DEFECT: accepted by the checker, the server host and `dang <dir>`,
	// refused by the host compiling to JS, in the backend's words.
	{name: "input constructor in a mutation", update: `emit send(Mutation.createUser(input: CreateUserInput(name: msg, email: msg)).{{id}}).map { u => msg }`, want: `unresolved name "CreateUserInput"`, jsOnly: true},
	{name: "input constructor in a query", update: `emit fetch(sortedUsers(sort: UserSort(field: NAME, direction: ASC)).{{name}}).map { us => msg }`, want: `unresolved name "UserSort"`, jsOnly: true},
	{name: "bare enums in an input record", update: `emit fetch(sortedUsers(sort: {{field: NAME, direction: ASC}}).{{name}}).map { us => msg }`, want: `unresolved name "NAME"`, jsOnly: true},

	// DEFECT: accepted, and never sent or wrong where it runs.
	{name: "command built and dropped", update: `send(Mutation.deleteUser(id: msg :: ID!)).map { gone => msg }`},
	{name: "mutation bound and dropped", update: `let m = Mutation.deleteUser(id: msg :: ID!)`},
	{name: "toString of a query", update: `names = [toString(serverInfo.version)]`},
	{name: "JSON.encode of a query", update: `names = [JSON.encode(users.{{name}})]`},
	{name: "query equal to a query", update: `if (serverInfo.version == serverInfo.version) { names = [] }`},

	// A mutation reaches a query command through Operation and Cmd, both
	// public: "the types forbid it" holds for fetch and send only.
	{name: "mutation as a query command", top: `let viaOp[r](o: GraphQL.Operation[r]!): Cmd[r]! { Cmd("graphql", "query", args: o.request).decoding { res => o.decode(res) } }`, update: `emit viaOp(Mutation.deleteUser(id: "User:2")).map { gone => msg }`},
}
