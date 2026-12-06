package live

// Round 6 and 7 reviews, r6-fresh (cold reader). These tests record what the
// tip does, as run: written at 397a212 and updated at round 7's a94de03,
// where round 6's defects are refused or accepted as they should be. The
// ones marked DEFECT pass because the defect is present, so fixing it fails
// the test that names it.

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

// Round 6 DEFECTS, fixed at round 7: toString and JSON.encode of a query
// are refused alike every way.
func TestR6QueryAsText(t *testing.T) {
	for _, app := range []string{"r6odd", "r6json"} {
		js, server, run := r6verdicts(t, appDir("../../pkg/live/testdata/"+app))
		if !strings.Contains(js, "a query is opaque") || js != server || js != run {
			t.Errorf("%s:\n js: %s\n server: %s\n dang <dir>: %s", app, js, server, run)
		}
	}
}

// Round 7: the app as round 6's changes 1 and 5 would have it written, with
// input constructors and no `:: Msg!` casts, checked and run three ways.
func TestR7Fresh(t *testing.T) {
	js, server, run := r6verdicts(t, appDir("../../pkg/live/testdata/r7fresh"))
	if js != "" || server != "" || run != "" {
		t.Fatalf("refused:\n js: %s\n server: %s\n dang <dir>: %s", js, server, run)
	}
	script := r6freshScript
	script.app = "../../pkg/live/testdata/r7fresh"
	r := r6agree(t, script)
	for _, l := range r.host.log {
		if strings.Contains(l, "graphql.mutation") {
			t.Log(l)
		}
	}
	contains(t, r.view(), `<h1>2 users</h1>`, `<p class="error">user not found</p>`, `Dr. Jane Smith (reports to John Doe)`)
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

	// Round 6's guessing refusals, accepted at round 7 (a94de03): an input
	// record types its fields by the input.
	{name: "input record, bare nulls", update: `emit send(Mutation.updateUser(id: msg :: ID!, input: {{name: msg :: String, email: null, age: null}}).{{name}}).map { u => msg }`},
	{name: "input record, non-null for nullable", update: `emit send(Mutation.updateUser(id: msg :: ID!, input: {{name: msg, email: null :: String, age: null :: Int}}).{{name}}).map { u => msg }`},
	{name: "input record, literal for nullable", update: `emit send(Mutation.createUser(input: {{name: msg, email: msg, age: 3}}).{{id}}).map { u => msg }`},
	{name: "input record, partial", update: `emit send(Mutation.updateUser(id: msg :: ID!, input: {{name: msg :: String}}).{{name}}).map { u => msg }`},
	// The fix is .map on the command; the message proposes a handle.
	{name: "command of the data emitted", update: `emit fetch(users.{{name}})`, want: "handle it, and emit it as a Cmd[String!]"},
	{name: "nullable data's field", update: `emit fetch(user(id: msg :: ID!).{{name}}).map { u => u.name }`, want: "this emits Cmd[String], but App.update (as Component[String!].update) may only emit Cmd[String!]"},
	// map then rescuing, emitted where the row wants Cmd[AB!].
	{name: "map then rescuing", top: "type A { s: String! }\ntype B { s: String! }\nunion AB = A | B", update: "let c: Cmd[AB!]! = fetch(serverInfo.version).map { v => A(v) }.rescuing { e => B(e.message) }\n    emit c.map { ab => msg }\n    names = []"},

	// Round 6's JS-only refusals, accepted everywhere at round 7.
	{name: "input constructor in a mutation", update: `emit send(Mutation.createUser(input: CreateUserInput(name: msg, email: msg)).{{id}}).map { u => msg }`},
	{name: "input constructor in a query", update: `emit fetch(sortedUsers(sort: UserSort(field: NAME, direction: ASC)).{{name}}).map { us => msg }`},
	{name: "bare enums in an input record", update: `emit fetch(sortedUsers(sort: {{field: NAME, direction: ASC}}).{{name}}).map { us => msg }`},

	// Round 6's accepted-and-wrong, refused at round 7.
	{name: "command built and dropped", update: `send(Mutation.deleteUser(id: msg :: ID!)).map { gone => msg }`, want: "this command is never performed: its value is dropped here"},
	{name: "mutation bound and dropped", update: `let m = Mutation.deleteUser(id: msg :: ID!)`, want: "this mutation is never sent: nothing reads `m`"},
	{name: "toString of a query", update: `names = [toString(serverInfo.version)]`, want: "cannot convert GraphQL.Query[String!]! to text: a query is opaque"},
	{name: "JSON.encode of a query", update: `names = [JSON.encode(users.{{name}})]`, want: "a query is opaque"},
	{name: "query equal to a query", update: `if (serverInfo.version == serverInfo.version) { names = [] }`, want: "cannot compare GraphQL.Query[String!]! with GraphQL.Query[String!]!: a query is opaque"},
	{name: "mutation as a query command", top: `let viaOp[r](o: GraphQL.Operation[r]!): Cmd[r]! { Cmd("graphql", "query", args: o.request).decoding { res => o.decode(res) } }`, update: `names = []`, want: "GraphQL.Operation"},
	{name: "hand-built graphql command", update: `emit Cmd("graphql", "query", args: {{}}).map { x => msg }`, want: "graphql"},

	// Round 7: a mutation's data selected where it is called.
	// DEFECT (round 7): the web target's held-object error comes first and
	// says to select fields, though `.id` is selected; the script target's
	// golden (held_mutation_asserted_nullable) says where the `!` goes.
	{name: "mutation field, bang then field", update: `emit send(Mutation.createUser(input: {{name: msg, email: msg}})!.id).map { u => msg }`, want: r6held + ": select its fields, createUser.{{ ... }}"},
	{name: "mutation field, field then bang", update: `emit send(Mutation.createUser(input: {{name: msg, email: msg}}).id!).map { u => msg }`},
	{name: "mutation held then selected", update: "let c = Mutation.createUser(input: {{name: msg, email: msg}})\n    emit send(c.{{id}}).map { u => msg }", want: r6held + ": select its fields, createUser.{{ ... }}"},
	{name: "mutation selected via helper", top: `let mk(n: String!): GraphQL.Mutation[ID!]! { Mutation.createUser(input: {{name: n, email: n}}).id }`, update: `emit send(mk(msg)).map { u => msg }`},
	{name: "input constructor missing a required field", update: `emit fetch(sortedUsers(sort: UserSort(field: NAME)).{{name}}).map { us => msg }`, want: `missing required argument: "direction"`},
}
