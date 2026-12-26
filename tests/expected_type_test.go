package tests

import (
	"context"

	"github.com/Khan/genqlient/graphql"
	"github.com/dagger/testctx"
	"github.com/stretchr/testify/require"
	"github.com/vito/dang/v2/pkg/dang"
	"github.com/vito/dang/v2/pkg/ioctx"
	"github.com/vito/dang/v2/tests/gqlserver"
)

func (DangSuite) TestExpectedTypeDirectivesFromIntrospection(ctx context.Context, t *testctx.T) {
	// Use a client-only import instead of tests/dang.toml's SDL-backed import so
	// Dang has to introspect the live server. This exercises the test server's
	// extended introspection path for applied directives such as @expectedType.
	testGraphQLServer, err := gqlserver.StartServer()
	require.NoError(t, err)
	t.Cleanup(func() { _ = testGraphQLServer.Stop() })

	client := graphql.NewClient(testGraphQLServer.QueryURL(), nil)
	ctx = ioctx.StdoutToContext(ctx, NewTWriter(t))
	ctx = dang.ContextWithImportConfigs(ctx, dang.ImportConfig{
		Name:   "Test",
		Client: client,
		// The test server implements Dagger's extended introspection, which
		// exposes applied directives such as @expectedType.
		Dagger: true,
	})

	require.NoError(t, dang.RunFile(ctx, "test_expected_type.dang", false))
}

// A GraphQL handle is passed for an @expectedType ID by an ordinary call, which
// fetches its ID. A query or mutation block takes only data, IDs included, so
// making and reading one sends nothing, and running it sends one request.
func (DangSuite) TestHandleAndBlockArgumentQueries(ctx context.Context, t *testctx.T) {
	queries := runRecordingQueries(ctx, t, `
let id: ID! = "User:1"
let q = GraphQL.query { user(id: id).{{name}} }
let m = GraphQL.mutation { Mutation.updateUser(id: id, input: UpdateUserInput(age: 30)).{{age}} }
assert { q.variables == "{\"v0\":\"User:1\"}" }
assert { q.request.contains(q.document) }
assert { m.variables == "{\"v0\":\"User:1\",\"v1\":{\"age\":30}}" }

let john = primaryUser
assert { userName(user: john) == "John Doe" }

assert { GraphQL.run(q)!.name == "John Doe" }
assert { GraphQL.send(m)!.age == 30 }
`)
	require.Equal(t, []string{
		`query Query {primaryUser{id}}`,
		`query Query {userName(user:"User:1")}`,
		`query Query($v0: ID!) { f0: user(id: $v0) { name } }`,
		`mutation Mutation($v0: ID!, $v1: UpdateUserInput!) { f0: updateUser(id: $v0, input: $v1) { age } }`,
	}, queries)

	// An argument is evaluated where the block is, so what it calls runs then,
	// once, whatever it fetches: the block's own operation isn't sent.
	queries = runRecordingQueries(ctx, t, `
let idOf(u: User!): ID! { u.id }
let john = primaryUser
let q = GraphQL.query { user(id: idOf(john)).{{name}} }
assert { q.variables == "{\"v0\":\"User:1\"}" }
assert { q.document != "" }
`)
	require.Equal(t, []string{`query Query {primaryUser{id}}`}, queries)
}
