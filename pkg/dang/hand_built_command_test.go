package dang

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// handBuilt is the error of a "graphql" command fetch or send didn't make.
const handBuilt = "is not a command fetch or send made: a GraphQL query is sent with Live's fetch, a mutation with send, never with a Cmd built by hand"

// dispatched is what the runtime of the web app in dir hands its host after
// step, a call on it written alike in Dang and JS (`dispatch("go")`): its
// commands and the request of command 1, or the error step raised. The
// interpreter runs it as dang serve --server does, and node runs it
// compiled to JS (js is "" without node).
func dispatched(t *testing.T, dir, step string) (interp, js string) {
	t.Helper()
	ctx := context.Background()
	mod, err := LoadDir(ContextWithTarget(ctx, TargetWeb), dir, LoadOptions{})
	require.NoError(t, err)
	defer mod.Close()
	interp = func() string {
		var out []string
		for _, src := range []string{"live." + step + ".commands", "live." + step + ".request(1)"} {
			val, _, err := mod.Eval(ctx, "", src)
			if err != nil {
				return "error: " + ansiCodes.ReplaceAllString(err.Error(), "")
			}
			if s, ok := val.(StringValue); ok {
				out = append(out, s.Val)
			} else {
				out = append(out, val.String())
			}
		}
		return strings.Join(out, "\n")
	}()

	node, err := exec.LookPath("node")
	if err != nil {
		return interp, ""
	}
	bundle, err := CompileJS(ctx, dir, JSOptions{})
	require.NoError(t, err)
	file := filepath.Join(t.TempDir(), "app.js")
	require.NoError(t, os.WriteFile(file, []byte(bundle), 0o644))
	got, err := exec.Command(node, "-e", `const D = require(process.argv[1]);
try {
  const r = D.live.`+step+`;
  console.log(r.commands + "\n" + r.request(1));
} catch (e) {
  console.log("error: " + e.message);
}`, file).CombinedOutput()
	require.NoError(t, err, string(got))
	return interp, strings.TrimSpace(string(got))
}

// A "graphql" command is made by Live's fetch or send, which hold the
// request a checked query or mutation made: the runtime refuses one built
// by hand, the same on both hosts, so that no host sends what no checker
// saw, nor reads such a command its own way. Before, the server host sent a
// mutation's request in a "query" command, and a document written as
// text, which the JS host's proxy refused; and a "mutation" command that
// took no answer was posted compiled to JS and never sent from the server.
// (Round 6: replay-redteam's TestRedteamWebHandBuiltCommands and
// TestRedteamHandwrittenMutationCommand, r6-fresh's "mutation as a query
// command", r4-pl.)
func TestHandBuiltGraphQLCommands(t *testing.T) {
	for name, tc := range map[string]struct{ update, rest, step string }{
		"a mutation's request as a query": {
			update: `emit Cmd("graphql", "query", args: Mutation.removeUser(name: msg).request).decoding { r => r }`,
		},
		"a document written as text": {
			update: `emit Cmd("graphql", "query", args: JSON.encode({{api: "Test", query: "mutation { removeUser(name: \"x\") }"}})).decoding { r => r }`,
		},
		"a mutation that takes no answer": {
			update: `emit Cmd("graphql", "mutation", args: Mutation.removeUser(name: msg).request)`,
		},
		"through a helper over Mutations": {
			update: `emit viaHelper(Mutation.removeUser(name: msg)).map { gone => msg }`,
			rest:   "\nlet viaHelper[r](m: GraphQL.Mutation[r]!): Cmd[r]! {\n  Cmd(\"graphql\", \"query\", args: m.request).decoding { res => m.decode(res) }\n}\n",
		},
		// Refused when the query's answer makes it.
		"chained on a query's answer": {
			update: `emit fetch(serverName).andThen { s => Cmd("graphql", "query", args: Mutation.removeUser(name: s).request).decoding { r => r } }`,
			step:   `dispatch("go").answer(1, "{\"data\": {\"f0\": \"srv\"}}")`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			files := targetFiles("web", liveApp(tc.update, "", tc.rest), queryLibrary, "")
			files["schema.graphqls"] = mutationSchema
			dir := filepath.Join(writeFiles(t, files), "app")
			require.Empty(t, checkEverywhere(t, dir))
			step := tc.step
			if step == "" {
				step = `dispatch("go")`
			}
			interp, js := dispatched(t, dir, step)
			require.Contains(t, interp, "error: ")
			require.Contains(t, interp, "graphql.")
			require.Contains(t, interp, handBuilt)
			if js != "" {
				require.Contains(t, js, "error: graphql.")
				require.Contains(t, js, handBuilt)
			}
		})
	}
}

// A command fetch made stays the query it was made of, whatever its public
// fields are set to after: both hosts are handed that query's request, and
// the runtime waits for its answer.
func TestFetchedCommandKeepsItsQuery(t *testing.T) {
	const query = `{"api":"Test","query":"query Query { f0: serverName }","variables":{},"operationName":"Query"}`
	update := `let c = fetch(serverName).map { s => s }
    c.args = Mutation.removeUser(name: msg).request
    c.name = "mutation"
    c.module = "storage"
    c.answers = false
    emit c`
	files := targetFiles("web", liveApp(update, "", ""), queryLibrary, "")
	files["schema.graphqls"] = mutationSchema
	dir := filepath.Join(writeFiles(t, files), "app")
	require.Empty(t, checkEverywhere(t, dir))
	interp, js := dispatched(t, dir, `dispatch("go")`)
	require.Equal(t, `[{"id":1,"module":"graphql","name":"query","args":"`+strings.ReplaceAll(query, `"`, `\"`)+`"}]`+"\n"+query, interp)
	if js != "" {
		require.Equal(t, interp, js)
	}
}

// What makes a command a query or a mutation is private to Live: an app
// can't read it, nor set it.
func TestCommandRequestIsLives(t *testing.T) {
	for name, update := range map[string]string{
		"set":  "let c = fetch(serverName)\n    c.request = Mutation.removeUser(name: msg).request\n    emit c",
		"read": "names = [fetch(serverName).request ?? \"\"]",
	} {
		t.Run(name, func(t *testing.T) {
			files := targetFiles("web", liveApp(update, "", ""), queryLibrary, "")
			files["schema.graphqls"] = mutationSchema
			verdict := checkEverywhere(t, filepath.Join(writeFiles(t, files), "app"))
			require.Contains(t, verdict, `"request" is a private member of Cmd and cannot be accessed from another module`)
		})
	}
}
