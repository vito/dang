package dang

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// A web app sends the mutations its GraphQL expressions describe, with
// Live's send: written as a block (mutate) or not, held in a binding,
// returned by a function, rescued, or chained with a query either way
// round. Every command accepts them.
func TestWebTargetMutations(t *testing.T) {
	for name, tc := range map[string]struct{ update, rest string }{
		"an expression sent": {
			update: "emit send(Mutation.addUser(name: msg).{{name}}).map { u => u.name }",
		},
		"a qualified expression sent": {
			update: "emit send(Test.Mutation.addUser(name: msg).name).map { name => name }",
		},
		"a mutation block": {
			update: "emit mutate { Mutation.addUser(name: msg).{{name}} }.map { u => u.name }",
		},
		"a mutation held": {
			update: "let m = Mutation.addUser(name: msg).{{name}}\n    emit send(m).map { u => u.name }",
		},
		"a function of a mutation": {
			update: "emit send(adding(msg)).map { u => u.name }",
			rest:   "\nlet adding(name: String!): GraphQL.Mutation[{{name: String!}}!]! {\n  Mutation.addUser(name: name).{{name}}\n}\n",
		},
		"a failure rescued": {
			update: "emit send(Mutation.addUser(name: msg).{{name}}).map { u => u.name }.rescuing { e => e.message }",
		},
		"chained on a query": {
			update: "emit fetch(user(name: msg).{{name}}).andThen { u =>\n      send(Mutation.addUser(name: u!.name).{{name}})\n    }.map { u => u.name }",
		},
		"a query chained on it": {
			update: "emit send(Mutation.addUser(name: msg).{{name}}).andThen { u =>\n      fetch(users.{{name}})\n    }.map { us => us[0]!.name }",
		},
	} {
		t.Run(name, func(t *testing.T) {
			files := targetFiles("web", liveApp(tc.update, "", tc.rest), queryLibrary, "")
			require.Empty(t, checkEverywhere(t, filepath.Join(writeFiles(t, files), "app")))
		})
	}
}

// Nothing of Live's that takes a query takes a mutation, so nothing that
// may send a query again can be handed one: fetch and query refuse a
// mutation, and send and mutate a query, when the app is checked, from
// every command alike. A mutation an app uses as its data gets the hint.
func TestWebTargetMutationMisused(t *testing.T) {
	for name, tc := range map[string]struct {
		update, view string
		want         string
		hint         bool
	}{
		"fetched": {
			update: "emit fetch(Mutation.addUser(name: msg).{{name}}).map { u => u.name }",
			want:   "cannot use GraphQL.Mutation[{name: String!}!]! as GraphQL.Query[r]!: a mutation is not a query, which may be sent again (refetched, cached): a mutation is sent once, by GraphQL.run or Live's send",
		},
		"a held mutation fetched": {
			update: "let m = GraphQL.mutation { Mutation.addUser(name: msg).{{name}} }\n    emit fetch(m).map { u => u.name }",
			want:   "cannot use GraphQL.Mutation[{name: String!}!]! as GraphQL.Query[r]!: a mutation is not a query",
		},
		"in a query block": {
			update: "emit query { Mutation.addUser(name: msg).{{name}} }.map { u => u.name }",
			want:   "a query block only queries: a mutation is described in a mutation block (GraphQL.mutation { ... }, or Live's mutate { ... }), which is sent once",
		},
		"a query sent": {
			update: "emit send(users.{{name}}).map { us => us[0]!.name }",
			want:   "cannot use GraphQL.Query[[{name: String!}!]!]! as GraphQL.Mutation[r]!: a query is not a mutation: a query is fetched, by GraphQL.run or Live's fetch",
		},
		"a query in a mutation block": {
			update: "emit mutate { users.{{name}} }.map { us => us[0]!.name }",
			want:   "a mutation block only mutates: users is a query's root field, not a field of the import's Mutation, and is described in a query block (GraphQL.query { ... }, or Live's query { ... })",
		},
		"computed with in update": {
			update: "names = [Mutation.addUser(name: msg).{{name}}.name]",
			want:   `field "name" not found in GraphQL.Mutation[{name: String!}!]`,
			hint:   true,
		},
		"assigned in update": {
			update: "names = Mutation.addUser(name: msg).{{name}}",
			want:   "cannot assign GraphQL.Mutation[{name: String!}!]! to [String!]!",
			hint:   true,
		},
		// What a script's update would do: there the statement sends it.
		"a statement in update": {
			update: "Mutation.addUser(name: msg).{{name}}",
			want:   "this mutation is never sent: on the web target the statement only describes it, and nothing performs what it describes",
			hint:   true,
		},
		"interpolated in view": {
			view: `p("added ${Mutation.addUser(name: "x").name}")`,
			want: "cannot interpolate GraphQL.Mutation[String!]!: it is a mutation, not the text it would answer with",
			hint: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			files := targetFiles("web", liveApp(tc.update, tc.view, ""), queryLibrary, "")
			verdict := checkEverywhere(t, filepath.Join(writeFiles(t, files), "app"))
			require.Contains(t, verdict, tc.want)
			require.Contains(t, verdict, "app/main.dang")
			if tc.hint {
				require.Contains(t, verdict, mutationAsDataHint)
			} else {
				require.NotContains(t, verdict, "hint:")
			}
		})
	}

	// The same of a script's, which describes them in blocks.
	for name, tc := range map[string]struct{ src, want string }{
		"a mutation fetched": {
			"let c = fetch(GraphQL.mutation { Mutation.addUser(name: \"x\").{{name}} })",
			"cannot use GraphQL.Mutation[{name: String!}!]! as GraphQL.Query[r]!: a mutation is not a query",
		},
		"a query sent": {
			"let c = send(GraphQL.query { users.{{name}} })",
			"cannot use GraphQL.Query[[{name: String!}!]!]! as GraphQL.Mutation[r]!: a query is not a mutation",
		},
	} {
		t.Run("a script: "+name, func(t *testing.T) {
			dir := writeFiles(t, mutationFiles("", "import Live\nimport Test\n\n"+tc.src+"\n"))
			err := RunFile(context.Background(), filepath.Join(dir, "main.dang"), false)
			require.ErrorContains(t, err, tc.want)
		})
	}
}

// A live app's mutation command holds the Mutation's request, for its host
// to send, and makes its message of the response; the runtime gives a host
// the request of a pending one (Runtime.request) as it does a query's, and
// nothing in the app sends anything.
func TestLiveMutationCommand(t *testing.T) {
	endpoint, requests := usersServer(t)
	app := liveApp(`if (msg == "add") {
      emit send(Mutation.addUser(name: msg).{{name}}).map { u => "added ${u.name}" }.rescuing { e => "failed: ${e.message}" }
    } else {
      names += [msg]
    }`, "", "")
	dir := filepath.Join(writeFiles(t, targetFiles("web", app, queryLibrary, endpoint)), "app")
	require.Empty(t, checkEverywhere(t, dir))
	mod, err := LoadDir(ContextWithTarget(context.Background(), TargetWeb), dir, LoadOptions{})
	require.NoError(t, err)
	defer mod.Close()
	eval := func(src string) string {
		t.Helper()
		val, _, err := mod.Eval(context.Background(), "", src)
		require.NoError(t, err, src)
		if s, ok := val.(StringValue); ok {
			return s.Val
		}
		return val.String()
	}
	const answered = `live.dispatch("add").answer(1, "{\"data\": {\"f0\": {\"name\": \"ann\"}}}")`
	const request = `{"api":"Test","query":"mutation Mutation($v0: String!) { f0: addUser(name: $v0) { name } }","variables":{"v0":"add"},"operationName":"Mutation"}`
	require.Equal(t, `[{"id":1,"module":"graphql","name":"mutation","args":"{\"api\":\"Test\",\"query\":\"mutation Mutation($v0: String!) { f0: addUser(name: $v0) { name } }\",\"variables\":{\"v0\":\"add\"},\"operationName\":\"Mutation\"}"}]`,
		eval(`live.dispatch("add").commands`))
	// Pending, its request is the host's to read; answered, it is gone,
	// and a second answer changes nothing and sends nothing.
	require.Equal(t, request, eval(`live.dispatch("add").request(1)`))
	require.Equal(t, "null", eval(answered+`.request(1)`))
	require.Contains(t, eval(answered+`.html`), ">added ann</p>")
	again := answered + `.answer(1, "{\"data\": {\"f0\": {\"name\": \"bo\"}}}")`
	require.Contains(t, eval(again+`.html`), ">added ann</p>")
	require.Equal(t, "[]", eval(again+`.commands`))
	require.Contains(t, eval(`live.dispatch("add").answer(1, "{\"data\": null, \"errors\": [{\"message\": \"taken\"}]}").html`), ">failed: taken</p>")
	require.Zero(t, requests.Load(), "the app sent a mutation itself")
}
