package dang

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/Khan/genqlient/graphql"
	"github.com/stretchr/testify/require"
	"github.com/vito/dang/v2/pkg/ioctx"
)

// exchange is a request a scriptedClient expects, and the data it answers.
type exchange struct{ query, data string }

// scriptedClient answers the requests it expects, in order, and refuses any
// other.
type scriptedClient struct{ left []exchange }

func (c *scriptedClient) MakeRequest(_ context.Context, req *graphql.Request, resp *graphql.Response) error {
	if len(c.left) == 0 || req.Query != "query Query "+c.left[0].query {
		return fmt.Errorf("unexpected request: %s", req.Query)
	}
	*resp.Data.(*json.RawMessage) = json.RawMessage(c.left[0].data)
	c.left = c.left[1:]
	return nil
}

// Lazy inline fragments on a list narrow each element to a value of its own,
// not to one of the whole list. This is a Go test for the requests, and for the
// lists the test server has no field for: empty ones, ones holding nulls or
// members no fragment is on, malformed ones, and ones of types without IDs.
// tests/test_lazy_inline_fragment_graphql.dang runs them against that server.
func TestLazyListElements(t *testing.T) {
	const query = `
type Query {
  results: [Result!]!
  maybeResults: [Result]
  holder: Holder
  %s
}

type Holder { results: [Result!]! }

union Result = User | Post | Page
type Page { url: String! }
`
	loadable := fmt.Sprintf(query, "node(id: ID!): Node") + `
interface Node { id: ID! }
type User implements Node { id: ID!, name: String! }
type Post implements Node { id: ID!, title: String!, author: User! }
`
	// Only User can be loaded: node(id:) doesn't return a Post.
	usersLoadable := fmt.Sprintf(query, "node(id: ID!): Node") + `
interface Node { id: ID! }
type User implements Node { id: ID!, name: String! }
type Post { id: ID!, title: String! }
`
	noLoader := fmt.Sprintf(query, "") + `
type User { id: ID!, name: String! }
type Post { id: ID!, title: String! }
`
	stringIDs := fmt.Sprintf(query, "node(id: ID!): Result") + `
type User { id: String!, name: String! }
type Post { id: String!, title: String! }
`

	const (
		narrow  = `results.{{ ... on User, ... on Post }}`
		visit   = `.map { x => case (x) { u: User! => toString(u.{{ name }}), p: Post! => p.title, else => "else" } }`
		match   = `.map { x => case (x) { u: User! => "user", p: Post! => "post", else => "else" } }`
		request = `{results{__typename ... on User { id } ... on Post { id }}}`
		annReq  = `{node(id:"ann"){... on User{name}}}`
		boReq   = `{node(id:"bo"){... on User{name}}}`
		newsReq = `{node(id:"news"){... on Post{title}}}`

		ann  = `{"__typename": "User", "id": "ann"}`
		bo   = `{"__typename": "User", "id": "bo"}`
		news = `{"__typename": "Post", "id": "news"}`
		page = `{"__typename": "Page"}`

		annData  = `{"node": {"name": "Ann"}}`
		boData   = `{"node": {"name": "Bo"}}`
		newsData = `{"node": {"title": "News"}}`
	)
	results := func(elements string) string { return `{"results": [` + elements + `]}` }

	for name, tc := range map[string]struct {
		schema, value string
		exchanges     []exchange
		want          string
	}{
		"two of one type": {loadable, narrow + visit, []exchange{
			{request, results(ann + "," + bo)}, {annReq, annData}, {boReq, boData},
		}, `["{{name: \"Ann\"}}", "{{name: \"Bo\"}}"]`},
		"a user, then a post": {loadable, narrow + visit, []exchange{
			{request, results(ann + "," + news)}, {annReq, annData}, {newsReq, newsData},
		}, `["{{name: \"Ann\"}}", "News"]`},
		"a post, then a user": {loadable, narrow + visit, []exchange{
			{request, results(news + "," + ann)}, {newsReq, newsData}, {annReq, annData},
		}, `["News", "{{name: \"Ann\"}}"]`},
		"through an element's own object": {loadable, narrow + `.map { x => case (x) { p: Post! => p.author.name, else => "else" } }`, []exchange{
			{request, results(news)}, {`{node(id:"news"){... on Post{author{name}}}}`, `{"node": {"author": {"name": "Ann"}}}`},
		}, `["Ann"]`},
		"an ID it knows": {loadable, `JSON.encode(` + narrow + `)`, []exchange{
			{request, results(ann + "," + news)},
		}, `["ann","news"]`},
		"empty": {loadable, narrow + visit, []exchange{{request, results("")}}, `[]`},
		"unmatched members": {loadable, narrow + visit, []exchange{
			{request, results(page + "," + ann)}, {annReq, annData},
		}, `["else", "{{name: \"Ann\"}}"]`},
		"unmatched and asserted": {loadable, `results.{{ ... on User!, ... on Post! }}`, []exchange{
			{request, results(ann + "," + page)},
		}, `inline fragment type assertion failed: expected one of User, Post, got Page`},
		"null elements": {loadable, `(maybeResults.{{ ... on User!, ... on Post! }} ?? []).map { x => case (x) { null => "null", u: User! => u.name, p: Post! => p.title } }`, []exchange{
			{`{maybeResults{__typename ... on User { id } ... on Post { id }}}`, `{"maybeResults": [null, ` + ann + `]}`}, {annReq, annData},
		}, `["null", "Ann"]`},
		"a null list": {loadable, `maybeResults.{{ ... on User, ... on Post }}`, []exchange{
			{`{maybeResults{__typename ... on User { id } ... on Post { id }}}`, `{"maybeResults": null}`},
		}, `null`},
		"off a null object": {loadable, `holder.` + narrow, []exchange{
			{`{holder{results{__typename ... on User { id } ... on Post { id }}}}`, `{"holder": null}`},
		}, `null`},

		"a null not allowed": {loadable, narrow, []exchange{
			{request, results(ann + ", null")},
		}, `GraphQL lazy inline fragments list: expected object in array, got <nil>`},
		"no __typename": {loadable, narrow, []exchange{
			{request, results(`{"id": "ann"}`)},
		}, `GraphQL lazy inline fragments list: missing __typename in element`},
		"not a list": {loadable, narrow, []exchange{
			{request, `{"results": ` + ann + `}`},
		}, `GraphQL lazy inline fragments list: expected array, got map[string]interface {}`},
		"no id": {loadable, narrow, []exchange{
			{request, results(ann + `, {"__typename": "User"}`)},
		}, `results[1].id: expected string for ID, got null`},

		// An element that can't be loaded says its type, and nothing else (see
		// tests/errors/lazy_list_element_unloadable).
		"types without a loader": {noLoader, narrow + match, []exchange{
			{`{results{__typename}}`, results(ann + "," + page + "," + news)},
		}, `["user", "else", "post"]`},
		"types with String ids": {stringIDs, narrow + match, []exchange{
			{`{results{__typename}}`, results(news + "," + ann)},
		}, `["post", "user"]`},
		"one type of two": {usersLoadable, narrow + `.map { x => case (x) { u: User! => u.name, p: Post! => "post", else => "else" } }`, []exchange{
			{`{results{__typename ... on User { id }}}`, results(ann + "," + news + "," + bo)}, {annReq, annData}, {boReq, boData},
		}, `["Ann", "post", "Bo"]`},
	} {
		t.Run(name, func(t *testing.T) {
			dir := writeFiles(t, map[string]string{
				"schema.graphqls": tc.schema,
				"main.dang":       "import Test\n\nprint({ toString(" + tc.value + ") } rescue { e: Error! => e.message })\n",
			})
			schema, err := SchemaFromSDLFile(filepath.Join(dir, "schema.graphqls"))
			require.NoError(t, err)
			client := &scriptedClient{left: tc.exchanges}
			var out bytes.Buffer
			ctx := ioctx.StdoutToContext(context.Background(), &out)
			ctx = ContextWithImportConfigs(ctx, ImportConfig{Name: "Test", Schema: schema, Client: client})
			require.NoError(t, RunFile(ctx, filepath.Join(dir, "main.dang"), false))
			require.Equal(t, tc.want+"\n", out.String())
			require.Empty(t, client.left, "requests not made")
		})
	}
}
