package dang

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Khan/genqlient/graphql"
	"github.com/stretchr/testify/require"
	"github.com/vito/dang/v2/pkg/ioctx"
)

// testdata/response_shape asserts what decoding makes of well and wrongly
// shaped responses. It isn't among tests/ because each backend runs it, from a
// test in its own layer: this one is the interpreter's.
func TestResponseShape(t *testing.T) {
	var out bytes.Buffer
	ctx := ioctx.StdoutToContext(context.Background(), &out)
	require.NoError(t, RunFile(ctx, filepath.Join("testdata", "response_shape", "main.dang"), false))
	require.Equal(t, "every response decoded as its shape says\n", out.String())
}

// answeringClient answers every request with the same data. The test server
// can't break its own schema, so a wrongly shaped response needs a host that
// makes one up.
type answeringClient string

func (c answeringClient) MakeRequest(_ context.Context, _ *graphql.Request, resp *graphql.Response) error {
	*resp.Data.(*json.RawMessage) = json.RawMessage(c)
	return nil
}

// A selection a script runs is held to its shape as a query block's is.
func TestRunSelectionShape(t *testing.T) {
	schema, err := SchemaFromSDLFile(filepath.Join("testdata", "response_shape", "schema.graphqls"))
	require.NoError(t, err)
	for name, tc := range map[string]struct{ selection, data, want string }{
		"object":                 {`user(name: "x").{{ name }}`, `{"user": {"name": "ann"}}`, `{{name: "ann"}}`},
		"null":                   {`user(name: "x").{{ name }}`, `{"user": null}`, `null`},
		"array for an object":    {`user(name: "x").{{ name }}`, `{"user": [{"name": "ann"}]}`, `user: expected object, got array`},
		"empty array":            {`user(name: "x").{{ name }}`, `{"user": []}`, `user: expected object, got array`},
		"object for a list":      {`users.{{ name }}`, `{"users": {"name": "ann"}}`, `users: expected array, got object`},
		"list":                   {`users.{{ name }}`, `{"users": []}`, `[]`},
		"null for a list":        {`users.{{ name }}`, `{"users": null}`, `users: null is not allowed for [User!]!`},
		"list off a null object": {`user(name: "x").friends.{{ name }}`, `{"user": null}`, `null`},
		"nested list":            {`teams.{{ name }}`, `{"teams": [[{"name": "ann"}], [null]]}`, `teams[1][0]: null is not allowed for User!`},
		"fragment":               {`result.{{ ... on User {{ name }} }}`, `{"result": []}`, `result: expected object, got array`},
		"fragments in a list":    {`results.{{ ... on User {{ name }} }}`, `{"results": [[]]}`, `results[0]: expected object, got array`},
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			ctx := ioctx.StdoutToContext(context.Background(), &out)
			ctx = ContextWithImportConfigs(ctx, ImportConfig{Name: "Test", Schema: schema, Client: answeringClient(tc.data)})
			dir := writeFiles(t, map[string]string{"main.dang": "import Test\n\nprint({ toString(" + tc.selection + ") } rescue { e: Error! => e.message })\n"})
			require.NoError(t, RunFile(ctx, filepath.Join(dir, "main.dang"), false))
			require.Equal(t, tc.want+"\n", out.String())
		})
	}
}

// testdata/list_selection asserts that each list a selection makes records the
// element type the checker gave it, however deep it is among Dang's lists and
// GraphQL's. The test server has neither empty nor malformed lists to offer, so
// response.json answers every request.
func TestListSelection(t *testing.T) {
	dir := filepath.Join("testdata", "list_selection")
	schema, err := SchemaFromSDLFile(filepath.Join(dir, "schema.graphqls"))
	require.NoError(t, err)
	data, err := os.ReadFile(filepath.Join(dir, "response.json"))
	require.NoError(t, err)
	var out bytes.Buffer
	ctx := ioctx.StdoutToContext(context.Background(), &out)
	ctx = ContextWithImportConfigs(ctx, ImportConfig{Name: "Test", Schema: schema, Client: answeringClient(data)})
	require.NoError(t, RunFile(ctx, filepath.Join(dir, "main.dang"), false))
	require.Equal(t, "every list recorded its own element type\n", out.String())
}

// A selection from a nested list is typed as the nested list it decodes to.
func TestNestedListSelectionType(t *testing.T) {
	files := queryBlockFiles(`import Test

let q = GraphQL.query { looseTeams.{{ name }} }
let decoded = q.decode('{"data": {"f0": [null, [null, {"name": "ann"}]]}}')
let teams: [[{{name: String!}}]] = decoded
let names: [[String]!]! = (teams ?? []).map { team => (team ?? []).map { u => u.name } }
print(names)
`)
	files["schema.graphqls"] = "type Query {\n  looseTeams: [[User]]\n}\n\ntype User {\n  name: String!\n}\n"
	dir := writeFiles(t, files)
	var out bytes.Buffer
	ctx := ioctx.StdoutToContext(context.Background(), &out)
	require.NoError(t, RunFile(ctx, filepath.Join(dir, "main.dang"), false))
	require.Equal(t, "[[], [null, \"ann\"]]\n", out.String())
}
