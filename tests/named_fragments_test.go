package tests

import (
	"context"

	"github.com/dagger/testctx"
	"github.com/stretchr/testify/require"
)

// Named fragments are expanded at compile time: a selection spreading them
// sends one request, the very query its hand-expanded form sends. This needs
// Go to count the requests the test server receives.
func (DangSuite) TestNamedFragmentQueries(ctx context.Context, t *testctx.T) {
	run := func(t *testctx.T, source string) []string {
		return runRecordingQueries(ctx, t, source)
	}

	t.Run("sends the hand-expanded query, once", func(ctx context.Context, t *testctx.T) {
		spread := run(t, `
let pageSize = 2

fragment UserBits on User {{ name, handle: id }}
fragment Chain on User depth 3 {{ ...UserBits, manager.{{...Chain}} }}
fragment Recent on User {{
  posts(first: pageSize).{{posts.{{title, author.{{...UserBits}}}}}}
}}

let r = users.{{...Chain, ...Recent, status}}
assert { r[1].manager!.handle == ("User:1" :: ID!) }
`)
		byHand := run(t, `
let pageSize = 2

let r = users.{{
  name, handle: id,
  manager.{{name, handle: id, manager.{{name, handle: id}}}},
  posts(first: pageSize).{{posts.{{title, author.{{name, handle: id}}}}}},
  status
}}
assert { r[1].manager!.handle == ("User:1" :: ID!) }
`)
		require.Len(t, spread, 1)
		require.Equal(t, byHand, spread)
	})

	t.Run("spreads into inline fragments", func(ctx context.Context, t *testctx.T) {
		spread := run(t, `
fragment UserBits on User {{ name, handle: id }}
let hits = search(query: "John").{{
  ... on User {{ ...UserBits }}
  ... on Post {{ title }}
}}
assert { hits.length > 0 }
`)
		byHand := run(t, `
let hits = search(query: "John").{{
  ... on User {{ name, handle: id }}
  ... on Post {{ title }}
}}
assert { hits.length > 0 }
`)
		require.Len(t, spread, 1)
		require.Equal(t, byHand, spread)
	})

	t.Run("merges a field a spread selects too", func(ctx context.Context, t *testctx.T) {
		queries := run(t, `
fragment Boss on User {{ manager.{{name}} }}
let r = secondaryUser.{{...Boss, manager.{{id}}, name}}
assert { r.manager!.name == "John Doe" }
`)
		require.Equal(t, []string{
			`query Query {secondaryUser{manager{name id} name}}`,
		}, queries)
	})
}
