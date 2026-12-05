package dang

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

const (
	opaqueQuery    = "a query is opaque, a request rather than the data it would fetch"
	opaqueMutation = "a mutation is opaque, a request rather than the data it would answer with"
)

// A Query or a Mutation is opaque: nothing reads one as data, which would
// read its request (toString showed the record, == compared requests, and
// JSON.encode failed in the interpreter and encoded the record in JS). On
// the web target, from every command alike, with the query-as-data hint
// where the value is the operation itself. (Round 6: r6-fresh's
// TestR6QueryAsText, TestR6QueryAsJSON and its "toString of a query",
// "JSON.encode of a query", "query equal to a query"; r4-runtime's "val
// json", "val equal" and "val to js keys"; r4-pl's library case.)
func TestOperationsAreOpaque(t *testing.T) {
	for name, tc := range map[string]struct {
		update, rest, want string
		hint               bool
	}{
		"toString": {
			update: "names = [toString(serverName)]",
			want:   "cannot convert GraphQL.Query[String!]! to text: " + opaqueQuery,
			hint:   true,
		},
		"print": {
			update: "print(users.{{name}})",
			want:   "cannot print GraphQL.Query[[{name: String!}!]!]!: " + opaqueQuery,
			hint:   true,
		},
		"interpolated, held": {
			update: "let q = serverName\n    names = [\"on ${q}\"]",
			want:   "cannot interpolate GraphQL.Query[String!]!: it is a query, not the text it would fetch",
			hint:   true,
		},
		"JSON.encode": {
			update: "names = [JSON.encode(users.{{name}})]",
			want:   "cannot encode GraphQL.Query[[{name: String!}!]!]! as JSON: " + opaqueQuery,
			hint:   true,
		},
		"JSON.encode of a record holding one": {
			update: "names = [JSON.encode({{q: serverName, n: 1}})]",
			want:   "cannot encode {n: Int!, q: GraphQL.Query[String!]!}! as JSON: " + opaqueQuery,
		},
		"JSON.encode through an alias": {
			update: "let j = JSON\n    names = [j.encode([serverName])]",
			want:   "cannot encode [GraphQL.Query[String!]!]! as JSON: " + opaqueQuery,
		},
		"toString of a list": {
			update: "names = [toString([serverName])]",
			want:   "cannot convert [GraphQL.Query[String!]!]! to text: " + opaqueQuery,
		},
		"equal": {
			update: "if (serverName == serverName) { names = [] }",
			want:   "cannot compare GraphQL.Query[String!]! with GraphQL.Query[String!]!: " + opaqueQuery,
			hint:   true,
		},
		"unequal": {
			update: "if (user(name: \"a\").{{name}} != user(name: \"b\").{{name}}) { names = [] }",
			want:   "cannot compare GraphQL.Query[{name: String!}]! with GraphQL.Query[{name: String!}]!: " + opaqueQuery,
			hint:   true,
		},
		"lists of them equal": {
			update: "if ([serverName] == [serverName]) { names = [] }",
			want:   "cannot compare [GraphQL.Query[String!]!]! with [GraphQL.Query[String!]!]!: " + opaqueQuery,
		},
		"a mutation to text": {
			update: "names = [toString(Mutation.removeUser(name: msg))]",
			want:   "cannot convert GraphQL.Mutation[Boolean!]! to text: " + opaqueMutation,
			hint:   true,
		},
		"a mutation encoded": {
			update: "names = [JSON.encode(Mutation.removeUser(name: msg))]",
			want:   "cannot encode GraphQL.Mutation[Boolean!]! as JSON: " + opaqueMutation,
			hint:   true,
		},
		"JSON.encode of a declared type holding one": {
			update: "names = [JSON.encode(Holder(serverName))]",
			rest:   "\ntype Holder {\n  pub q: GraphQL.Query[String!]!\n}\n",
			want:   "cannot encode Holder! as JSON: " + opaqueQuery,
		},
		"a declared type holding one compared": {
			update: "if (Holder(serverName) == Holder(serverName)) { names = [] }",
			rest:   "\ntype Holder {\n  pub q: GraphQL.Query[String!]!\n}\n",
			want:   "cannot compare Holder! with Holder!: " + opaqueQuery,
		},
		"an Operation to text": {
			rest: "\nlet show(o: GraphQL.Operation[String!]!): String! { toString(o) }\n",
			want: "cannot convert GraphQL.Operation[String!]! to text: an operation is opaque, a request rather than the data it would answer with",
		},
	} {
		t.Run(name, func(t *testing.T) {
			files := targetFiles("web", liveApp(tc.update, "", tc.rest), queryLibrary, "")
			files["schema.graphqls"] = mutationSchema
			verdict := checkEverywhere(t, filepath.Join(writeFiles(t, files), "app"))
			require.Contains(t, verdict, "Error: "+tc.want+"\n")
			require.Contains(t, verdict, "app/main.dang")
			if tc.hint {
				require.Contains(t, verdict, "hint: on the web target this is a")
			} else {
				require.NotContains(t, verdict, "hint:")
			}
		})
	}
}

// What an operation holds is read through its members, which are text, and
// its data once decoded; a null test of a nullable one is no comparison of
// requests.
func TestOperationsAreOpaqueAccepts(t *testing.T) {
	for name, update := range map[string]string{
		"its request":       "names = [users.{{name}}.request, toString(serverName.document)]",
		"its data, decoded": "names = [toString(serverName.decode(msg))]",
		"its data, fetched": "emit fetch(serverName).map { s => toString(s) }",
		"its api compared":  "if (serverName.api == \"Test\") { names = [] }",
	} {
		t.Run(name, func(t *testing.T) {
			files := targetFiles("web", liveApp(update, "", ""), queryLibrary, "")
			require.Empty(t, checkEverywhere(t, filepath.Join(writeFiles(t, files), "app")))
		})
	}
}

// Off the web target, a query block's Query and a mutation block's Mutation
// are opaque the same way, and an optional one compares with null.
func TestOperationsAreOpaqueInScripts(t *testing.T) {
	for name, tc := range map[string]struct{ src, want string }{
		"toString": {
			"print(toString(GraphQL.query { users.{{name}} }))",
			"cannot convert GraphQL.Query[[{name: String!}!]!]! to text: " + opaqueQuery,
		},
		"interpolated": {
			"let q = GraphQL.query { serverName }\nprint(\"${q}\")",
			"cannot interpolate GraphQL.Query[String!]!: it is a query, not the text it would fetch",
		},
		"YAML.encode": {
			"print(YAML.encode(GraphQL.mutation { Mutation.removeUser(name: \"x\") }))",
			"cannot encode GraphQL.Mutation[Boolean!]! as YAML: " + opaqueMutation,
		},
		"compared": {
			"let q = GraphQL.query { serverName }\nprint(q == q)",
			"cannot compare GraphQL.Query[String!]! with GraphQL.Query[String!]!: " + opaqueQuery,
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := writeFiles(t, mutationFiles("", "import Test\n\n"+tc.src+"\n"))
			err := RunFile(context.Background(), filepath.Join(dir, "main.dang"), false)
			require.Error(t, err)
			require.Contains(t, ansiCodes.ReplaceAllString(err.Error(), ""), "Error: "+tc.want+"\n")
		})
	}

	dir := writeFiles(t, mutationFiles("", `import Test

let maybe(q: GraphQL.Query[String!] = null): String! {
  if (q == null) { "none" } else { q.document }
}

print(maybe())
`))
	require.Equal(t, "none", runMain(context.Background(), t, dir))
}
