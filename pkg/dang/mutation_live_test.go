package dang

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// Nothing of Live's that takes a query takes a mutation, so nothing that
// may send a query again can be handed one: fetch and query refuse a
// mutation, and send and mutate a query. A web app's cases are in tests/web
// (mutation_misused_*.dang); a script's, which describes them in blocks,
// are the same.
func TestScriptMutationMisused(t *testing.T) {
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
		t.Run(name, func(t *testing.T) {
			dir := writeFiles(t, mutationFiles("", "import Live\nimport Test\n\n"+tc.src+"\n"))
			err := RunFile(context.Background(), filepath.Join(dir, "main.dang"), false)
			require.ErrorContains(t, err, tc.want)
		})
	}
}
