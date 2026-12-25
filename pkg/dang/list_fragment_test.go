package dang

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Khan/genqlient/graphql"
	"github.com/stretchr/testify/require"
	"github.com/vito/dang/v2/pkg/ioctx"
)

// exchange is a request a scriptedClient expects, and the data it answers.
type exchange struct{ query, data string }

// scriptedClient answers the requests it expects, in order, and refuses any
// other. It counts them all.
type scriptedClient struct {
	left  []exchange
	count int
}

func (c *scriptedClient) MakeRequest(_ context.Context, req *graphql.Request, resp *graphql.Response) error {
	c.count++
	if len(c.left) == 0 || req.Query != "query Query "+c.left[0].query {
		return fmt.Errorf("unexpected request: %s", req.Query)
	}
	*resp.Data.(*json.RawMessage) = json.RawMessage(c.left[0].data)
	c.left = c.left[1:]
	return nil
}

// runScripted runs body with a schema imported as Test that client answers for,
// and returns what it prints.
func runScripted(t *testing.T, sdl, body string, client *scriptedClient) (string, error) {
	t.Helper()
	dir := writeFiles(t, map[string]string{
		"schema.graphqls": sdl,
		"main.dang":       "import Test\n\n" + body + "\n",
	})
	schema, err := SchemaFromSDLFile(filepath.Join(dir, "schema.graphqls"))
	require.NoError(t, err)
	var out bytes.Buffer
	ctx := ioctx.StdoutToContext(context.Background(), &out)
	ctx = ContextWithImportConfigs(ctx, ImportConfig{Name: "Test", Schema: schema, Client: client})
	err = RunFile(ctx, filepath.Join(dir, "main.dang"), false)
	return out.String(), err
}

// listFragmentSchemas are the same lists, with every, some or none of their
// members' types loadable by node(id:).
var listFragmentSchemas = func() map[string]string {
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
	const node = "node(id: ID!): Node"
	return map[string]string{
		"all loadable": fmt.Sprintf(query, node) + `
interface Node { id: ID! }
type User implements Node { id: ID!, name: String! }
type Post implements Node { id: ID!, title: String! }
`,
		"some loadable": fmt.Sprintf(query, node) + `
interface Node { id: ID! }
type User implements Node { id: ID!, name: String! }
type Post { id: ID!, title: String! }
`,
		"none loadable": fmt.Sprintf(query, "") + `
type User { id: ID!, name: String! }
type Post { id: ID!, title: String! }
`,
	}
}()

// A selection of inline fragments on a GraphQL list is one request, whatever
// can be loaded by ID, and its elements are data. This is a Go test for the
// requests, and for the lists the test server has no field for: empty ones, ones
// holding nulls or members no fragment is on, and malformed ones.
func TestListFragmentRequests(t *testing.T) {
	const (
		selected = `results.{{ ... on User {{ name }}, ... on Post {{ title }} }}`
		visit    = `.map { x => case (x) { u: User! => u.name, p: Post! => p.title, else => "else" } }`
		set      = `{__typename ... on User{name} ... on Post{title}}`
		request  = `{results` + set + `}`

		ann  = `{"__typename": "User", "name": "Ann"}`
		bo   = `{"__typename": "User", "name": "Bo"}`
		news = `{"__typename": "Post", "title": "News"}`
		page = `{"__typename": "Page"}`
	)
	results := func(elements string) string { return `{"results": [` + elements + `]}` }

	for name, tc := range map[string]struct {
		value         string
		request, data string
		want          string
	}{
		"in order":          {selected + visit, request, results(ann + "," + news + "," + bo), `["Ann", "News", "Bo"]`},
		"empty":             {selected + visit, request, results(""), `[]`},
		"unselected member": {selected + visit, request, results(page + "," + ann), `["else", "Ann"]`},
		"equality": {
			`{ let xs = ` + selected + `; [xs[0] == xs[1], xs[0] == xs[2], [xs[1]].contains(xs[0])] }`,
			request, results(ann + "," + bo + "," + ann), `[false, true, false]`,
		},
		"uniq":     {selected + `.uniq` + visit, request, results(ann + "," + bo + "," + ann), `["Ann", "Bo"]`},
		"encoding": {`JSON.encode(` + selected + `)`, request, results(ann + "," + news), `[{"name":"Ann"},{"title":"News"}]`},
		"null elements": {
			`(maybeResults.{{ ... on User {{ name }}, ... on Post {{ title }} }} ?? []).map { x => case (x) { null => "null", u: User! => u.name, p: Post! => p.title, else => "else" } }`,
			`{maybeResults` + set + `}`, `{"maybeResults": [null, ` + ann + `]}`, `["null", "Ann"]`,
		},
		"a null list": {
			`maybeResults.{{ ... on User {{ name }}, ... on Post {{ title }} }}`,
			`{maybeResults` + set + `}`, `{"maybeResults": null}`, `null`,
		},
		"off a null object": {`holder.` + selected, `{holder{results` + set + `}}`, `{"holder": null}`, `null`},
		"nested": {
			`holder.{{ ` + selected + ` }}!.results` + visit,
			`{holder{results` + set + `}}`, `{"holder": {"results": [` + bo + `]}}`, `["Bo"]`,
		},

		"a null not allowed": {selected, request, results(ann + ", null"), `results[1]: null is not allowed for Result!`},
		"no __typename":      {selected, request, results(`{"name": "Ann"}`), `results[0]: missing __typename`},
		"not a list":         {selected, request, `{"results": ` + ann + `}`, `results: expected array, got object`},
	} {
		for loaders, sdl := range listFragmentSchemas {
			t.Run(name+"/"+loaders, func(t *testing.T) {
				client := &scriptedClient{left: []exchange{{tc.request, tc.data}}}
				out, err := runScripted(t, sdl, "print({ toString("+tc.value+") } rescue { e: Error! => e.message })", client)
				require.NoError(t, err)
				require.Equal(t, tc.want+"\n", out)
				require.Equal(t, 1, client.count)
			})
		}
	}
}

// An inline fragment selecting no fields on a GraphQL list is refused before
// anything is sent, whatever can be loaded by ID. tests/errors shows where the
// error is; this is a Go test for the requests, and for the braces `dang fmt`
// drops.
func TestListFragmentsSelectFields(t *testing.T) {
	const typeOnly = `.map { x => case (x) { u: User! => "user", p: Post! => "post", else => "else" } }`
	for name, tc := range map[string]struct{ value, arm string }{
		"single":       {`results.{{ ... on User }}`, "User"},
		"asserted":     {`results.{{ ... on User! }}`, "User"},
		"type only":    {`results.{{ ... on User, ... on Post }}` + typeOnly, "User"},
		"beside one":   {`results.{{ ... on User {{ name }}, ... on Post }}`, "Post"},
		"empty braces": {`results.{{ ... on User {{ }}, ... on Post {{ title }} }}`, "User"},
		"twice":        {`results.{{ ... on User {{ name }}, ... on User }}`, "User"},
		"rescued":      {`{ results.{{ ... on Post }} } rescue { e: Error! => null }`, "Post"},
		"nullable":     {`maybeResults.{{ ... on User }}`, "User"},
		"off a field":  {`holder.results.{{ ... on Post! }}`, "Post"},
		"nested":       {`holder.{{ results.{{ ... on User }} }}`, "User"},
	} {
		for loaders, sdl := range listFragmentSchemas {
			t.Run(name+"/"+loaders, func(t *testing.T) {
				client := &scriptedClient{}
				_, err := runScripted(t, sdl, "print("+tc.value+")", client)
				require.ErrorContains(t, err, "`... on "+tc.arm+"` selects no fields on a GraphQL list")
				require.Zero(t, client.count)
			})
		}
	}
}

// A list selected in a named fragment's body is wrong there, whatever spreads
// it, and only there. This is a Go test as the test server has no object with
// such a list.
func TestListFragmentInNamedFragment(t *testing.T) {
	client := &scriptedClient{}
	_, err := runScripted(t, listFragmentSchemas["all loadable"], `fragment H on Holder {{ results.{{ ... on User }} }}
print(holder.{{ ...H }})
print(holder.{{ ...H }})`, client)
	require.Error(t, err)
	require.Equal(t, 1, strings.Count(err.Error(), "selects no fields on a GraphQL list"), err.Error())
	require.NotContains(t, err.Error(), "fragment H:")
	require.Zero(t, client.count)
}

// One object still narrows without selecting: a request for its type, then one
// for what is read off it.
func TestObjectFragmentNarrows(t *testing.T) {
	const typeReq = `{node(id:"ann"){__typename}}`
	for name, tc := range map[string]struct {
		value     string
		exchanges []exchange
		want      string
	}{
		"matched": {`node(id: "ann").{{ ... on User }}.name`, []exchange{
			{typeReq, `{"node": {"__typename": "User"}}`},
			{`{node(id:"ann"){... on User{name}}}`, `{"node": {"name": "Ann"}}`},
		}, `Ann`},
		"asserted": {`node(id: "ann").{{ ... on User! }}.name`, []exchange{
			{typeReq, `{"node": {"__typename": "User"}}`},
			{`{node(id:"ann"){... on User{name}}}`, `{"node": {"name": "Ann"}}`},
		}, `Ann`},
		"unmatched": {`node(id: "ann").{{ ... on Post }} == null`, []exchange{
			{typeReq, `{"node": {"__typename": "User"}}`},
		}, `true`},
		"mismatched": {`node(id: "ann").{{ ... on Post! }}.title`, []exchange{
			{typeReq, `{"node": {"__typename": "User"}}`},
		}, `inline fragment type assertion failed: expected one of Post, got User`},
		"null": {`node(id: "ann").{{ ... on Post! }}.title`, []exchange{
			{typeReq, `{"node": null}`},
		}, `inline fragment type assertion failed: expected one of Post, got null`},
	} {
		t.Run(name, func(t *testing.T) {
			client := &scriptedClient{left: tc.exchanges}
			out, err := runScripted(t, listFragmentSchemas["all loadable"], "print({ toString("+tc.value+") } rescue { e: Error! => e.message })", client)
			require.NoError(t, err)
			require.Equal(t, tc.want+"\n", out)
			require.Empty(t, client.left, "requests not made")
		})
	}
}
