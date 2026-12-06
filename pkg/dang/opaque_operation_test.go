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
// read its request. The web target's cases are in tests/web
// (opaque_*.dang). Off the web target, a query block's Query and a mutation
// block's Mutation are opaque the same way, and an optional one compares
// with null.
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
