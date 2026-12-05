package dang

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

// Probes of the web target (implicit_query.go) from the red team's side:
// programs it accepts, loaded as `dang serve --server` loads them, with what
// their update sent while it ran, and programs it refuses. Each asserts
// what happens at this commit; a comment says where that is a defect.

// recordingServer serves Test, recording the documents it is sent.
type recordingServer struct {
	mu   sync.Mutex
	sent []string
	url  string
}

func newRecordingServer(t *testing.T) *recordingServer {
	t.Helper()
	rs := &recordingServer{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Query string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		rs.mu.Lock()
		rs.sent = append(rs.sent, req.Query)
		rs.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		user := `{"name": "ann", "status": "UP", "rating": 1}`
		switch {
		case strings.Contains(req.Query, "serverName"):
			_, _ = io.WriteString(w, `{"data": {"serverName": "srv", "f0": "srv"}}`)
		case strings.Contains(req.Query, "removeUser"):
			_, _ = io.WriteString(w, `{"data": {"removeUser": true, "f0": true}}`)
		case strings.Contains(req.Query, "addUser"), strings.Contains(req.Query, "user("):
			_, _ = io.WriteString(w, `{"data": {"addUser": `+user+`, "user": `+user+`, "f0": `+user+`}}`)
		default:
			_, _ = io.WriteString(w, `{"data": {"users": [`+user+`], "f0": [`+user+`]}}`)
		}
	}))
	t.Cleanup(server.Close)
	rs.url = server.URL
	return rs
}

func (rs *recordingServer) documents() []string {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	return append([]string(nil), rs.sent...)
}

// webProbe is what the commands made of a web-target app, and what serving
// it from the server did.
type webProbe struct {
	// verdicts are the errors of RunDir, LoadDir (for the web target, as
	// dang serve --server loads it) and CompileJS, without colors: "" for
	// an app accepted.
	verdicts map[string]string
	// sent are the documents the import was sent while one message was
	// dispatched to the runtime, and commands what the runtime then asked
	// its host to perform, if the loader took the app.
	sent     []string
	commands string
	// request is live.request(1) after it: what the server would send for
	// the first command, or "" if it would send nothing.
	request string
	// failed is the error dispatching raised, if any.
	failed string
}

func (p webProbe) accepted() bool {
	for _, v := range p.verdicts {
		if v != "" {
			return false
		}
	}
	return true
}

// probeWeb checks the app of update, view and rest (see liveApp) for the web
// target with each command and, if the loader takes it, dispatches a message
// to its runtime as the server host does.
func probeWeb(t *testing.T, update, view, rest string) webProbe {
	t.Helper()
	rs := newRecordingServer(t)
	files := targetFiles("web", liveApp(update, view, rest), queryLibrary, rs.url)
	files["schema.graphqls"] = mutationSchema
	dir := filepath.Join(writeFiles(t, files), "app")

	ctx := context.Background()
	p := webProbe{verdicts: map[string]string{}}
	text := func(err error) string {
		if err == nil {
			return ""
		}
		return ansiCodes.ReplaceAllString(err.Error(), "")
	}
	_, err := RunDir(ctx, dir, false)
	p.verdicts["RunDir"] = text(err)
	_, err = CompileJS(ctx, dir, JSOptions{})
	p.verdicts["CompileJS"] = text(err)
	mod, err := LoadDir(ContextWithTarget(ctx, TargetWeb), dir, LoadOptions{})
	p.verdicts["LoadDir"] = text(err)
	if err != nil {
		return p
	}
	defer mod.Close()
	before := len(rs.documents())
	session, err := mod.NewSession(ctx)
	require.NoError(t, err)
	for _, src := range []string{`live.dispatch("go")`, `live.dispatch("go").commands`, `live.dispatch("go").request(1)`} {
		snippet, err := session.Check(ctx, "", src)
		if err != nil {
			p.failed = text(err)
			break
		}
		val, err := snippet.Eval(ctx)
		if err != nil {
			p.failed = text(err)
			break
		}
		if s, ok := val.(StringValue); ok {
			if strings.HasSuffix(src, ".commands") {
				p.commands = s.Val
			} else {
				p.request = s.Val
			}
		}
	}
	p.sent = rs.documents()[before:]
	return p
}

// firstError is the first "Error:" line of a verdict.
func firstError(verdict string) string {
	for _, line := range strings.Split(verdict, "\n") {
		if msg, ok := strings.CutPrefix(strings.TrimSpace(line), "Error: "); ok {
			return msg
		}
	}
	return strings.TrimSpace(verdict)
}

// Holds: nothing the web target accepts sends a request while a component
// updates on the server. Each of these is taken by every command, and its
// update, run by the interpreter as dang serve --server runs it, reaches
// the import with nothing: what it describes is the command the host is
// handed.
func TestRedteamWebSendsNothingWhileUpdating(t *testing.T) {
	for name, tc := range map[string]struct {
		update, view, rest string
		// command is what the first command handed to the host holds.
		command string
	}{
		"grouped": {
			update:  "emit fetch((user(name: msg)).{{name}}).map { u => u!.name }",
			command: `query Query($v0: String!) { f0: user(name: $v0) { name } }`,
		},
		"queries in a list": {
			update:  "let qs = [users.{{name}}, users(first: 1).{{name}}]\n    emit fetch(qs[0]!).map { us => us[0]!.name }",
			command: `query Query { f0: users { name } }`,
		},
		"a record of root fields": {
			update:  "emit fetch(Test.{{a: users.{{name}}, b: serverName}}).map { r => r.b }",
			command: `query Query { f0: users { name } f1: serverName }`,
		},
		"a mutation of two root fields": {
			update:  "emit send(Mutation.{{a: removeUser(name: msg), b: removeUser(name: \"y\")}}).map { r => msg }",
			command: `mutation Mutation($v0: String!, $v1: String!) { f0: removeUser(name: $v0) f1: removeUser(name: $v1) }`,
		},
		"an annotated query": {
			update:  "let q: GraphQL.Query[String!]! = serverName\n    emit fetch(q).map { s => s }",
			command: `query Query { f0: serverName }`,
		},
		"a query from an if": {
			update:  "emit fetch(if (msg == \"\") { serverName } else { serverName }).map { s => s }",
			command: `query Query { f0: serverName }`,
		},
		"a query as a default argument": {
			update:  "emit load()",
			rest:    "\nlet load(q: GraphQL.Query[String!]! = serverName): Cmd[String!]! {\n  fetch(q).map { s => s }\n}\n",
			command: `query Query { f0: serverName }`,
		},
		"a query chained on data": {
			update:  "emit fetch(serverName).andThen { s => fetch(user(name: s).{{name}}) }.map { u => u!.name }",
			command: `query Query { f0: serverName }`,
		},
		"a query defaulted": {
			update:  "let q = serverName ?? serverName\n    emit fetch(q).map { s => s }",
			command: `query Query { f0: serverName }`,
		},
		"a query in view": {
			view: "p(toString(users.{{name}}.document))",
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := probeWeb(t, tc.update, tc.view, tc.rest)
			require.True(t, p.accepted(), "%v", p.verdicts)
			require.Empty(t, p.failed)
			require.Empty(t, p.sent, "the update sent requests")
			if tc.command == "" {
				require.Equal(t, "[]", p.commands)
				return
			}
			require.Contains(t, p.request, `"query":"`+tc.command+`"`)
		})
	}
}

// Holds: what would have run GraphQL while an update ran is refused, by
// every command in the same words: GraphQL nested in an argument (a block,
// an if, a template), in a fragment's argument, a mutation in a query's
// argument, an object held by any other node, and GraphQL.run however it is
// reached.
func TestRedteamWebRefuses(t *testing.T) {
	const (
		argQueries = "an argument is evaluated where the query is made, so it can't query GraphQL itself"
		argMutates = "an argument is evaluated where the mutation is made, so it can't read GraphQL itself"
		held       = "on the web target a GraphQL object can't be held: select its fields, "
		noRun      = "GraphQL.run is unavailable on the web target"
	)
	for name, tc := range map[string]struct{ update, rest, want string }{
		"an argument in a block":            {update: "emit fetch(user(name: [1].map { i => serverName }[0]!).{{name}}).map { u => u!.name }", want: argQueries},
		"an argument in an if":              {update: "emit fetch(user(name: if (msg == \"\") { serverName } else { msg }).{{name}}).map { u => u!.name }", want: argQueries},
		"an argument interpolated":          {update: "emit fetch(user(name: \"${serverName}\").{{name}}).map { u => u!.name }", want: argQueries},
		"a query block's argument":          {update: "emit query { user(name: [1].map { i => serverName }[0]!).{{name}} }.map { u => u!.name }", want: argQueries},
		"a mutation's argument":             {update: "emit send(Mutation.addUser(name: [1].map { i => serverName }[0]!).{{name}}).map { u => u.name }", want: argMutates},
		"a mutation in a query's argument":  {update: "emit fetch(user(name: [1].map { i => Mutation.addUser(name: msg).name }[0]!).{{name}}).map { u => u!.name }", want: argQueries},
		"a fragment's argument":             {update: "emit fetch(Test.{{...One}}).map { r => r.one!.name }", rest: "\nfragment One on Query {{one: user(name: serverName).{{name}}}}\n", want: "cannot use GraphQL.Query[String!]! as String!"},
		"a fragment's argument in a block":  {update: "emit fetch(Test.{{...One}}).map { r => r.one!.name }", rest: "\nfragment One on Query {{one: user(name: [1].map { i => serverName }[0]!).{{name}}}}\n", want: "cannot use GraphQL.Query[String!]! as String!"},
		"a mutation in a fragment argument": {update: "emit fetch(Test.{{...One}}).map { r => r.one!.name }", rest: "\nfragment One on Query {{one: user(name: [1].map { i => Mutation.addUser(name: \"x\").name }[0]!).{{name}}}}\n", want: "cannot use GraphQL.Mutation[String!]! as String!"},
		"an object asserted":                {update: "let u = user(name: msg)!", want: held},
		"an object asserted, then a leaf":   {update: "emit fetch(user(name: msg)!.name).map { n => n }", want: held},
		"an object in a list":               {update: "let xs = [user(name: msg)]", want: held},
		"an object in a record":             {update: "let r = {{u: user(name: msg)}}", want: held},
		"an object from an if":              {update: "let u = if (msg == \"\") { user(name: msg) } else { null }", want: held},
		"an object to toString":             {update: "names = [toString(user(name: msg))]", want: held},
		"an object defaulted":               {update: "let u = user(name: msg) ?? null", want: held},
		"an object from a block":            {update: "let us = [1].map { i => user(name: msg) }", want: held},
		"objects compared":                  {update: "let same = user(name: \"a\") == user(name: \"b\")", want: held},
		"an object printed":                 {update: "print(user(name: msg))", want: held},
		"an object returned":                {rest: "\nlet who(n: String!): User {\n  user(name: n)\n}\n", want: held},
		"an object as a field's default":    {rest: "\ntype Holder {\n  u: User = user(name: \"x\")\n}\n", want: held},
		"a root field referenced":           {update: "let f = &user\n    emit fetch(f(name: msg).{{name}}).map { u => u!.name }", want: held},
		"run through an alias":              {update: "let g = GraphQL\n    names = g.run(GraphQL.query { users.{{name}} }).map { u => u.name }", want: noRun},
		"run as a function value":           {update: "let r = &GraphQL.run\n    names = [toString(r)]", want: noRun},
		"a mutation fetched":                {update: "emit fetch(Mutation.removeUser(name: msg)).map { ok => msg }", want: "cannot use GraphQL.Mutation[Boolean!]! as GraphQL.Query[r]!: a mutation is not a query"},
		// Refused, though it describes one query of a non-null user: the
		// planner has no `!`.
		"an object asserted, then selected": {update: "emit fetch(user(name: msg)!.{{name}}).map { u => u.name }", want: held},
	} {
		t.Run(name, func(t *testing.T) {
			p := probeWeb(t, tc.update, "", tc.rest)
			require.Contains(t, firstError(p.verdicts["RunDir"]), tc.want)
			require.Equal(t, p.verdicts["RunDir"], p.verdicts["LoadDir"], "the interpreter and the server host disagree")
			require.Equal(t, p.verdicts["RunDir"], p.verdicts["CompileJS"], "the interpreter and the JS backend disagree")
			require.Empty(t, p.sent)
		})
	}
}

// DEFECT (the statement rule is one statement wide). A mutation written as
// a bare statement is refused: "this mutation is never sent". The same
// mutation one step away from a bare statement is accepted by every
// command, describes a mutation, and is dropped: nothing is sent, nothing
// is emitted, nothing says so. The script idiom `ids.each { id =>
// Mutation.delete(id: id) }` is among them, and so is Live's own send
// without emit.
func TestRedteamWebDiscardedMutations(t *testing.T) {
	bare := probeWeb(t, "Mutation.removeUser(name: msg)", "", "")
	require.Contains(t, firstError(bare.verdicts["RunDir"]), "this mutation is never sent")

	for name, update := range map[string]string{
		"in an if":           "if (msg != \"\") { Mutation.removeUser(name: msg) }",
		"in each":            "names.each { n => Mutation.removeUser(name: n) }",
		"bound and unused":   "let gone = Mutation.removeUser(name: msg)",
		"send without emit":  "send(Mutation.removeUser(name: msg))",
		"fetch without emit": "fetch(users.{{name}})",
	} {
		t.Run(name, func(t *testing.T) {
			p := probeWeb(t, update, "", "")
			require.True(t, p.accepted(), "%v", p.verdicts)
			require.Empty(t, p.failed)
			require.Empty(t, p.sent)
			require.Equal(t, "[]", p.commands, "nothing is handed to the host either")
		})
	}
}

// DEFECT (one verdict). Two programs the interpreter and the server host
// take, and run, that the JS backend refuses with its own message: the
// hosts of one app disagree. YAML is the round 5 case, which the reach
// check caught and nothing does now; an import held in a local describes
// its query on the server and is "module Test used as a value" compiled.
func TestRedteamWebHostsDisagree(t *testing.T) {
	for name, tc := range map[string]struct{ update, js string }{
		"YAML":           {"names = YAML.decode(msg) :: [String!]!", "YAML encoding and decoding are not supported by the JS backend yet"},
		"an import held": {"let t = Test\n    emit fetch(t.users.{{name}}).map { us => us[0]!.name }", "module Test used as a value"},
	} {
		t.Run(name, func(t *testing.T) {
			p := probeWeb(t, tc.update, "", "")
			require.Empty(t, p.verdicts["RunDir"])
			require.Empty(t, p.verdicts["LoadDir"])
			require.Contains(t, p.verdicts["CompileJS"], "js: unsupported")
			require.Contains(t, p.verdicts["CompileJS"], tc.js)
			// Neither sends anything while it updates, at least.
			require.Empty(t, p.sent)
		})
	}
}

// DEFECT (Cmd is a public constructor, and the hosts read it differently).
// Live's fetch and send are how a query or a mutation becomes a command,
// and the types keep the two apart; but a command is plain data anyone can
// build. Built by hand:
//
//   - a mutation's request in a "query" command is one the server host
//     will send (live.request answers with it), as a query;
//   - so is a document written by hand, which no compiler saw and the JS
//     host's proxy has no entry for (see pkg/live's probe);
//   - a mutation command that takes no answer is handed to the host, which
//     compiled to JS posts it, while the server host is told there is
//     nothing to send (live.request is null): it never goes.
func TestRedteamWebHandBuiltCommands(t *testing.T) {
	const removal = `mutation Mutation($v0: String!) { f0: removeUser(name: $v0) }`

	asQuery := probeWeb(t, "emit Cmd(\"graphql\", \"query\", args: Mutation.removeUser(name: msg).request).decoding { r => r }", "", "")
	require.True(t, asQuery.accepted(), "%v", asQuery.verdicts)
	require.Contains(t, asQuery.commands, `"module":"graphql","name":"query"`)
	require.Contains(t, asQuery.request, `"query":"`+removal+`"`)

	handwritten := probeWeb(t, "emit Cmd(\"graphql\", \"query\", args: JSON.encode({{api: \"Test\", query: \"mutation { removeUser(name: \\\"x\\\") }\"}})).decoding { r => r }", "", "")
	require.True(t, handwritten.accepted(), "%v", handwritten.verdicts)
	require.Contains(t, handwritten.request, `mutation { removeUser(name: \"x\") }`)

	undecoded := probeWeb(t, "emit Cmd(\"graphql\", \"mutation\", args: Mutation.removeUser(name: msg).request)", "", "")
	require.True(t, undecoded.accepted(), "%v", undecoded.verdicts)
	require.Contains(t, undecoded.commands, `"module":"graphql","name":"mutation"`)
	require.Empty(t, undecoded.request, "the server host is told to send it")
}
