package dang

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Khan/genqlient/graphql"
	"github.com/stretchr/testify/require"
	"github.com/vito/dang/v2/pkg/ioctx"
)

const queryTestSchema = `type Query {
  users(first: Int): [User!]!
  user(name: String!): User
  search(query: String!, status: Status): [Result!]!
}

type User {
  name: String!
  rating: Float!
  status: Status!
}

type Post {
  title: String!
}

union Result = User | Post

enum Status {
  UP
  DOWN
}
`

// A query block's Query, as both backends build it from a program: its
// document, its request, and its data decoded from a canned response.
const queryBlockProgram = `import Test

let who = "a \"b\" <c>"

# Reuse is named fragments: on the import's Query type, spread at the root
# of a block's selection, and on any other type, anywhere.
fragment People on Query {{ people: users(first: 2).{{ name, rating }} }}
fragment Named on User {{ name, status }}

let both = GraphQL.query {
  Test.{{
    ...People,
    one: user(name: who).{{ ...Named }},
    found: search(query: "z", status: Status.UP).{{ ... on User {{ who: name }}, ... on Post {{ title }} }}
  }}
}

let response = "{\"data\": {\"f0\": [{\"name\": \"ann\", \"rating\": 2}], \"f1\": {\"name\": \"bo\", \"status\": \"DOWN\"}, \"f2\": [{\"__typename\": \"User\", \"who\": \"cy\"}, {\"__typename\": \"Post\", \"title\": \"news\"}]}}"

pub doc: String! { both.document }

pub request: String! { both.request }

# The type of a fragment's data is the fragment's name.
let describe(u: Named!): String! { "${u.name} is ${toString(u.status)}" }

pub decoded: String! {
  let r = both.decode(response)
  let kinds = r.found.map { x =>
    case (x) {
      u: User! => "user ${u.who}"
      p: Post! => "post ${p.title}"
    }
  }
  let one = r.one
  let status = if (one == null) { "none" } else { describe(one) }
  "${r.people[0]!.name} ${toString(r.people[0]!.rating)}; ${status}; ${kinds.join(", ")}"
}

# A record of chains is a query too.
let chained = GraphQL.query { {{ first: user(name: "x").{{ name }}, all: users.{{ name }} }} }

pub chainedDoc: String! { chained.document }

pub failing: String! {
  let bad = "{\"data\": null, \"errors\": [{\"message\": \"nope\", \"path\": [\"f0\", 0], \"extensions\": {\"code\": \"NOPE\"}}]}"
  toString(both.decode(bad).people.length) rescue {
    e: GraphQLError! => "${e.message} at ${e.path.join(".")}: ${e.extensions}"
  }
}
`

const queryBlockWant = `query Query($v0: Int, $v1: String!, $v2: String!, $v3: Status) { f0: users(first: $v0) { name rating } f1: user(name: $v1) { name status } f2: search(query: $v2, status: $v3) { __typename ... on User { who: name } ... on Post { title } } }
{"api":"Test","query":"query Query($v0: Int, $v1: String!, $v2: String!, $v3: Status) { f0: users(first: $v0) { name rating } f1: user(name: $v1) { name status } f2: search(query: $v2, status: $v3) { __typename ... on User { who: name } ... on Post { title } } }","variables":{"v0":2,"v1":"a \"b\" \u003cc\u003e","v2":"z","v3":"UP"},"operationName":"Query"}
ann 2.0; bo is DOWN; user cy, post news
query Query($v0: String!) { f0: user(name: $v0) { name } f1: users { name } }
nope at f0.0: {"code":"NOPE"}`

// queryBlockFiles are the files of a script, main, importing Test.
func queryBlockFiles(main string) map[string]string {
	return map[string]string{
		"dang.toml":       "[imports.Test]\nschema = \"schema.graphqls\"\n",
		"schema.graphqls": queryTestSchema,
		"main.dang":       main,
	}
}

// webFiles are queryBlockFiles for a module declaring the web target, as
// one compiled to JS must (see ContextWithTarget).
func webFiles(main string) map[string]string {
	files := queryBlockFiles(main)
	files["dang.toml"] = "target = \"web\"\n\n" + files["dang.toml"]
	return files
}

// A query block is the same Query in both backends: the same document and
// variables, named fragments expanded in it, and the same data decoded from
// a response, GraphQL errors raised.
func TestQueryBlock(t *testing.T) {
	prints := "\nprint(doc)\nprint(request)\nprint(decoded)\nprint(chainedDoc)\nprint(failing)\n"
	dir := writeFiles(t, queryBlockFiles(queryBlockProgram+prints))
	var out bytes.Buffer
	ctx := ioctx.StdoutToContext(context.Background(), &out)
	require.NoError(t, RunFile(ctx, filepath.Join(dir, "main.dang"), false))
	require.Equal(t, queryBlockWant, strings.TrimSpace(out.String()))

	jsDir := writeFiles(t, webFiles(queryBlockProgram))
	js, err := CompileJS(context.Background(), filepath.Join(jsDir, "main.dang"), JSOptions{})
	require.NoError(t, err)
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	bundle := filepath.Join(jsDir, "main.js")
	require.NoError(t, os.WriteFile(bundle, []byte(js), 0o644))
	got, err := exec.Command(node, "-e", `const D = require(process.argv[1]);
for (const k of ["doc", "request", "decoded", "chainedDoc", "failing"]) console.log(typeof D[k] === "function" ? D[k]() : D[k]);`, bundle).CombinedOutput()
	require.NoError(t, err, string(got))
	require.Equal(t, queryBlockWant, strings.TrimSpace(string(got)))
}

// A fragment's name is the type of what spreading it selects, narrowed by
// a case or holding narrowed unions of its own, in both backends.
func TestQueryBlockFragmentTypes(t *testing.T) {
	program := `import Test

fragment Named on User {{ name, status }}
fragment Hits on Query {{ search(query: "z").{{ ... on User {{ name }}, ... on Post {{ title }} }} }}

let describe(u: Named!): String! { "${u.name} is ${toString(u.status)}" }
let count(h: Hits!): Int! { h.search.length }

let q = GraphQL.query {
  {{
    found: search(query: "z").{{ ... on User {{ ...Named }}, ... on Post {{ title }} }},
    hits: Test.{{ ...Hits }}
  }}
}

let response = "{\"data\": {\"f0\": [{\"__typename\": \"User\", \"name\": \"ann\", \"status\": \"UP\"}, {\"__typename\": \"Post\", \"title\": \"news\"}], \"f1\": [{\"__typename\": \"Post\", \"title\": \"x\"}]}}"

pub out: String! {
  let r = q.decode(response)
  let found = r.found.map { x =>
    case (x) {
      u: User! => describe(u)
      p: Post! => p.title
    }
  }
  "${found.join(", ")}; ${toString(count(r.hits))}"
}
`
	want := "ann is UP, news; 1"
	dir := writeFiles(t, queryBlockFiles(program+"\nprint(out)\n"))
	var out bytes.Buffer
	ctx := ioctx.StdoutToContext(context.Background(), &out)
	require.NoError(t, RunFile(ctx, filepath.Join(dir, "main.dang"), false))
	require.Equal(t, want, strings.TrimSpace(out.String()))

	jsDir := writeFiles(t, webFiles(program))
	js, err := CompileJS(context.Background(), filepath.Join(jsDir, "main.dang"), JSOptions{})
	require.NoError(t, err)
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	bundle := filepath.Join(jsDir, "main.js")
	require.NoError(t, os.WriteFile(bundle, []byte(js), 0o644))
	got, err := exec.Command(node, "-e", `const D = require(process.argv[1]); console.log(typeof D.out === "function" ? D.out() : D.out);`, bundle).CombinedOutput()
	require.NoError(t, err, string(got))
	require.Equal(t, want, strings.TrimSpace(string(got)))
}

// A fragment's name is a projection of its condition's type only: another
// type's data with the same fields isn't one.
func TestQueryBlockFragmentCondition(t *testing.T) {
	program := `import Test

fragment UserName on User {{ name }}

let who(u: UserName!): String! { u.name }

let q = GraphQL.query { search(query: "z").{{ ... on User {{ name }}, ... on Post {{ name: title }} }} }

pub out: [String!]! {
  q.decode("{\"data\": {\"f0\": []}}").map { x =>
    case (x) {
      u: User! => who(u)
      p: Post! => who(p)
    }
  }
}
`
	dir := writeFiles(t, queryBlockFiles(program))
	err := RunFile(context.Background(), filepath.Join(dir, "main.dang"), false)
	require.ErrorContains(t, err, "cannot use Test.Post! as UserName!")
}

// A chain to a leaf through a nullable field is null when the field is, in
// both backends.
func TestQueryBlockNullChain(t *testing.T) {
	program := `import Test

let q = GraphQL.query { user(name: "x").status }

pub out: String! { toString(q.decode("{\"data\": {\"f0\": null}}")) }
`
	dir := writeFiles(t, queryBlockFiles(program+"\nprint(out)\n"))
	var out bytes.Buffer
	ctx := ioctx.StdoutToContext(context.Background(), &out)
	require.NoError(t, RunFile(ctx, filepath.Join(dir, "main.dang"), false))
	require.Equal(t, "null", strings.TrimSpace(out.String()))

	jsDir := writeFiles(t, webFiles(program))
	js, err := CompileJS(context.Background(), filepath.Join(jsDir, "main.dang"), JSOptions{})
	require.NoError(t, err)
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	bundle := filepath.Join(jsDir, "main.js")
	require.NoError(t, os.WriteFile(bundle, []byte(js), 0o644))
	got, err := exec.Command(node, "-e", `const D = require(process.argv[1]); console.log(typeof D.out === "function" ? D.out() : D.out);`, bundle).CombinedOutput()
	require.NoError(t, err, string(got))
	require.Equal(t, "null", strings.TrimSpace(string(got)))
}

// Web's andThen chains on a chained command too: each answer makes the
// next command, the last one's the message.
func TestQueryBlockAndThenChains(t *testing.T) {
	program := `import Web
import Test

let c = query { users.{{ name }} }.andThen { a =>
  query { user(name: a[0]!.name).{{ name }} }
}.andThen { u =>
  query { users(first: 1).{{ name }} }.map { us => "${u!.name}: ${toString(us.length)}" }
}.attempt(onSuccess: { s => s }, onError: { e => e.message })

let r1 = "{\"data\": {\"f0\": [{\"name\": \"ann\"}]}}"
let r2 = "{\"data\": {\"f0\": {\"name\": \"ann\"}}}"
let r3 = "{\"data\": {\"f0\": [{\"name\": \"bo\"}]}}"

let second = c.next(r1)
let third = second.next(r2)
print(second.args)
print(third.args)
print(third.respond(r3))

# A chain's rescuing makes its error a message, which andThen follows.
let rescued = query { users.{{ name }} }.andThen { a =>
  query { user(name: a[0]!.name).{{ name }} }.map { u => "found" }
}.attempt(onSuccess: { s => s }, onError: { e => "rescued: ${e.message}" }).andThen { s =>
  query { users(first: 1).{{ name }} }.map { us => s }.attempt(onSuccess: { s => s }, onError: { e => e.message })
}
let bad = "{\"data\": null, \"errors\": [{\"message\": \"nope\"}]}"
print(rescued.next(bad).respond(r3))
`
	dir := writeFiles(t, queryBlockFiles(program))
	var out bytes.Buffer
	ctx := ioctx.StdoutToContext(context.Background(), &out)
	require.NoError(t, RunFile(ctx, filepath.Join(dir, "main.dang"), false))
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	require.Len(t, lines, 4)
	require.Contains(t, lines[0], `user(name: $v0)`)
	require.Contains(t, lines[0], `"variables":{"v0":"ann"}`)
	require.Contains(t, lines[1], `users(first: $v0)`)
	require.Equal(t, "ann: 1", lines[2])
	require.Equal(t, "rescued: nope", lines[3])
}

// cannedClient answers each query with the data canned for its document,
// recording the requests.
type cannedClient struct {
	mu       sync.Mutex
	data     map[string]string
	requests []*graphql.Request
}

func (c *cannedClient) MakeRequest(ctx context.Context, req *graphql.Request, resp *graphql.Response) error {
	c.mu.Lock()
	c.requests = append(c.requests, req)
	c.mu.Unlock()
	*resp.Data.(*json.RawMessage) = json.RawMessage(c.data[req.Query])
	return nil
}

// GraphQL.run sends a Query from the interpreter, every root field in one
// request, and returns its data.
func TestQueryBlockRun(t *testing.T) {
	schema, err := SchemaFromSDL(queryTestSchema, "schema.graphqls")
	require.NoError(t, err)
	client := &cannedClient{data: map[string]string{
		`query Query($v0: Int, $v1: String!) { f0: users(first: $v0) { name } f1: user(name: $v1) { status } }`: `{"f0": [{"name": "ann"}, {"name": "bo"}], "f1": {"status": "UP"}}`,
	}}
	ctx := ContextWithImportConfigs(context.Background(), ImportConfig{Name: "Test", Schema: schema, Client: client})
	var out bytes.Buffer
	ctx = ioctx.StdoutToContext(ctx, &out)
	dir := writeFiles(t, map[string]string{"main.dang": `import Test

let n = 2
let r = GraphQL.run(GraphQL.query {
  Test.{{ users(first: n).{{ name }}, ann: user(name: "ann").{{ status }} }}
})
print(r.users.map { u => u.name }.join(", "))
print(r.ann!.status)
`})
	require.NoError(t, RunFile(ctx, filepath.Join(dir, "main.dang"), false))
	require.Equal(t, "ann, bo\nUP\n", out.String())
	require.Len(t, client.requests, 1)
	require.Equal(t, map[string]any{"v0": json.Number("2"), "v1": "ann"}, client.requests[0].Variables)

	// An import with a schema and no endpoint has nothing to send it with.
	dir = writeFiles(t, queryBlockFiles("import Test\n\nprint(GraphQL.run(GraphQL.query { users.{{ name }} }))\n"))
	err = RunFile(context.Background(), filepath.Join(dir, "main.dang"), false)
	require.ErrorContains(t, err, "the GraphQL import Test has no endpoint to send the query to")
}

// A block captures the client of its checked import, not a namespace or
// root that happens to be visible by name when the operation is sent.
func TestBlockImportClients(t *testing.T) {
	const hello = `query Query { f0: hello }`
	const greet = `query Query($v0: String!) { f0: greet(name: $v0) }`
	const update = `mutation Mutation($v0: String!) { f0: update(name: $v0) }`
	const schemaWithArgs = `type Query { greet(name: String!): String! }
type Mutation { update(name: String!): String! }`
	for _, tc := range []struct {
		name, schema, body, document string
	}{
		{"shadowed namespace", `type Query { hello: String! }`, `
			let make(backup: Int!): GraphQL.Query[String!]! { GraphQL.query { hello } }
			let q = make(1)
			q.api + ":" + GraphQL.run(q)`, hello},
		{"qualified with shadowed root", schemaWithArgs, `
			let greet = 1
			let q = GraphQL.query { backup.greet(name: "Ada") }
			q.api + ":" + GraphQL.run(q)`, greet},
		{"nested and repeated", schemaWithArgs, `
			let q = {
			  import backup
			  let make(backup: Int!): GraphQL.Query[String!]! { GraphQL.query { greet(name: "Ada") } }
			  import backup
			  make(1)
			}
			q.api + ":" + GraphQL.run(q)`, greet},
		{"delayed mutation", schemaWithArgs, `
			let make(backup: Int!): GraphQL.Mutation[String!]! { GraphQL.mutation { Mutation.update(name: "Ada") } }
			let m = make(1)
			m.api + ":" + GraphQL.send(m)`, update},
	} {
		t.Run(tc.name, func(t *testing.T) {
			schema, err := SchemaFromSDL(tc.schema, "api.graphqls")
			require.NoError(t, err)
			primary := &cannedClient{data: map[string]string{tc.document: `{"f0":"primary"}`}}
			backup := &cannedClient{data: map[string]string{tc.document: `{"f0":"backup"}`}}
			ctxFor := func(client graphql.Client) context.Context {
				return ContextWithImportConfigs(context.Background(),
					ImportConfig{Name: "primary", Schema: schema, Client: primary},
					ImportConfig{Name: "backup", Schema: schema, Client: client})
			}
			dir := writeFiles(t, map[string]string{"main.dang": `import primary
f: String! { import backup
` + tc.body + `
}
print(f)`})
			require.Equal(t, "backup:backup", runMain(ctxFor(backup), t, dir))
			require.Empty(t, primary.requests)
			require.Len(t, backup.requests, 1)
			req := backup.requests[0]
			require.Equal(t, tc.document, req.Query)
			if tc.document == update {
				require.Equal(t, "Mutation", req.OpName)
			} else {
				require.Equal(t, "Query", req.OpName)
			}
			if tc.document == hello {
				require.Empty(t, req.Variables)
			} else {
				require.Equal(t, map[string]any{"v0": "Ada"}, req.Variables)
			}
			err = RunFile(ctxFor(nil), filepath.Join(dir, "main.dang"), false)
			require.ErrorContains(t, err, "the GraphQL import backup has no endpoint")
			require.Empty(t, primary.requests)
		})
	}
}

// Two modules share the type Api, never the endpoint of a namespace value.
func TestOperationReceivers(t *testing.T) {
	const sdl = `schema { query: Query mutation: RootMutation }
type Query { hello: String! }
type RootMutation { create(name: String!): String! update: String! }`
	type request struct {
		path          string
		Query         string
		OperationName string
		Variables     map[string]any
	}
	var mu sync.Mutex
	var sent []request
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req := request{path: r.URL.Path}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		mu.Lock()
		sent = append(sent, req)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"data":{"hello":%[1]q,"f0":%[1]q,"f1":%[1]q}}`, r.URL.Path)
	}))
	t.Cleanup(server.Close)
	api := func(path string) string {
		return "[imports.Api]\nschema = \"api.graphqls\"\nendpoint = \"" + server.URL + path + "\"\n"
	}
	program := func(body string) string {
		return writeFiles(t, map[string]string{
			"dang.toml":        api("/app") + "[imports.Lib]\npath = \"lib\"\n",
			"lib/dang.toml":    api("/lib"),
			"api.graphqls":     sdl,
			"lib/api.graphqls": sdl,
			"lib/lib.dang":     "import Api\npub remote = Api\n",
			"main.dang":        "import Api\n" + body,
		})
	}
	ctx := context.Background()
	dir := program(`import Lib
read(Api: Api!): String! { Api.hello + ":" + GraphQL.run(GraphQL.query { Api.hello }) }
make(service: Api!): GraphQL.Mutation[String!]! {
  let alias = service
  let m = GraphQL.mutation { alias.RootMutation.create(name: "Ada") }
  alias = Api
  m
}
update: String! { import Lib; GraphQL.send(GraphQL.mutation { Lib.remote.RootMutation.update }) }
print(read(Lib.remote))
print(read(Api))
print(GraphQL.send(make(Lib.remote)))
print(GraphQL.send(make(Api)))
print(update)
print(GraphQL.run(GraphQL.query { Lib.remote.{{hello}} }).hello)`)
	require.Equal(t, "/lib:/lib\n/app:/app\n/lib\n/app\n/lib\n/lib", runMain(ctx, t, dir))
	mu.Lock()
	got := sent
	sent = nil
	mu.Unlock()
	require.Len(t, got, 8)
	for i, path := range []string{"/lib", "/lib", "/app", "/app", "/lib", "/app", "/lib", "/lib"} {
		require.Equal(t, path, got[i].path, "request %d: %s", i, got[i].Query)
	}
	for _, req := range got[4:6] {
		require.Equal(t, "Mutation", req.OperationName)
		require.Equal(t, `mutation Mutation($v0: String!) { f0: create(name: $v0) }`, req.Query)
		require.Equal(t, map[string]any{"v0": "Ada"}, req.Variables)
	}
	require.Equal(t, `mutation Mutation { f0: update }`, got[6].Query)

	for _, src := range []string{
		`GraphQL.query { {{ a: Api.hello, b: Lib.remote.hello }} }`,
		`GraphQL.query { {{ a: Lib.remote.hello, b: Api.hello }} }`,
		`GraphQL.query { {{ a: Lib.remote.hello, b: hello }} }`,
		`GraphQL.mutation { {{ a: RootMutation.update, b: Lib.remote.RootMutation.update }} }`,
	} {
		dir := program("import Lib\nlet q = " + src + "\nprint(q.document)")
		err := RunFile(ctx, filepath.Join(dir, "main.dang"), false)
		require.ErrorContains(t, err, "same GraphQL receiver")
	}
	for _, src := range []string{
		`choose: Api! { Lib.remote }; let q = GraphQL.query { choose.hello }; print(GraphQL.run(q))`,
		`let q = GraphQL.query { later.hello }; print(GraphQL.run(q)); let later = Lib.remote`,
	} {
		dir := program("import Lib\n" + src)
		err := RunFile(ctx, filepath.Join(dir, "main.dang"), false)
		require.ErrorContains(t, err, "cannot determine the receiver", src)
	}
	for _, src := range []string{
		`Api = Lib.remote`,
		`f: String! { import Api; hello = &Lib.remote.hello; GraphQL.run(GraphQL.query { hello }) }; print(f)`,
		`type T { import Api; f: String! { self.Api = Lib.remote; Api.hello } }; print(T.f)`,
	} {
		dir := program("import Lib\n" + src)
		err := RunFile(ctx, filepath.Join(dir, "main.dang"), false)
		require.ErrorContains(t, err, "GraphQL imports and root fields are read-only", src)
	}
	dir = program(`f: String! {
  import Api
  import Api
  GraphQL.query { {{a: Api.hello, b: hello}} }.document
}
print(f)`)
	require.Equal(t, "query Query { f0: hello f1: hello }", runMain(ctx, t, dir))
	mu.Lock()
	defer mu.Unlock()
	require.Empty(t, sent)
}

// The Web host identifies an import statically. A parameter's type does
// not tell it which deployment the caller will pass.
func TestWebOperationReceivers(t *testing.T) {
	for _, expr := range []string{
		`api.users.{{name}}`, `GraphQL.query { api.users.{{name}} }`,
		`api.Mutation.removeUser(name: "A")`, `GraphQL.mutation { api.Mutation.removeUser(name: "A") }`,
	} {
		dir := writeFiles(t, mutationFiles("web", `import Test
probe(api: Test!): String! { let op = `+expr+`; op.document }`))
		path := filepath.Join(dir, "main.dang")
		ctx := context.Background()
		require.ErrorContains(t, RunFile(ctx, path, false), "must select from the GraphQL import directly", expr)
		_, err := CompileJS(ctx, path, JSOptions{})
		require.ErrorContains(t, err, "must select from the GraphQL import directly", expr)
	}
}

// The namespace needed to send from a method isn't a data field.
func TestTypeBodyImportClient(t *testing.T) {
	schema, err := SchemaFromSDL(`type Query { hello: String! }`, "api.graphqls")
	require.NoError(t, err)
	client := &cannedClient{data: map[string]string{`query Query { f0: hello }`: `{"f0":"ok"}`}}
	ctx := ContextWithImportConfigs(context.Background(), ImportConfig{Name: "Api", Schema: schema, Client: client})
	dir := writeFiles(t, map[string]string{"main.dang": `type T {
  import Api
  n: Int! = 1
  ask: String! { GraphQL.run(GraphQL.query { hello }) }
}
print(JSON.encode(T))
print(T.ask)`})
	require.Equal(t, "{\"n\":1}\nok", runMain(ctx, t, dir))
	require.Len(t, client.requests, 1)
}

// Reusing one checked plan (and its schema types) must not reuse its
// first client's namespace, or retain a client from preparation.
func TestPreparedBlockImportClients(t *testing.T) {
	schema, err := SchemaFromSDL(`type Query { hello: String! }`, "api.graphqls")
	require.NoError(t, err)
	ctxFor := func(client graphql.Client) context.Context {
		return ContextWithImportConfigs(context.Background(), ImportConfig{Name: "Api", Schema: schema, Client: client})
	}
	dir := preparedSource(t, `
make: GraphQL.Query[String!]! {
  import Api
  let describe: GraphQL.Query[String!]! {
    type Api { n: Int! }
    GraphQL.query { hello }
  }
  describe
}
viaParameter: GraphQL.Query[String!]! {
  import Api
  let describe(service: Api!): GraphQL.Query[String!]! { GraphQL.query { service.hello } }
  describe(Api)
}
result: String! = GraphQL.run(make) + ":" + GraphQL.run(viaParameter)`)
	program, err := PrepareDir(ctxFor(nil), dir)
	require.NoError(t, err)
	for _, marker := range []string{"first", "second"} {
		client := &cannedClient{data: map[string]string{`query Query { f0: hello }`: `{"f0":"` + marker + `"}`}}
		ctx := ctxFor(client)
		values, err := program.Evaluate(ctx)
		require.NoError(t, err)
		result, ok, err := values.Lookup(ctx, "result")
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, marker+":"+marker, result.(StringValue).Val)
		require.Len(t, client.requests, 2)
	}
}

// Encoding a GraphQL handle as a variable would fetch its ID, so a block
// refuses one as an argument when it is checked, and an input object that may
// hold one: nothing runs or is sent. The expressions refused are in tests/errors,
// graphql_block_handle_argument and graphql_block_input_handle; this counts
// requests, which a program can't.
func TestBlockHandleArgumentSendsNothing(t *testing.T) {
	const program = `print("ran")
let u = me
let us = [u]
let captured = Letter(greeting: Greeting(user: u, text: "hi"))
type Local implements Node {
  pub id: ID! = "x"
  pub owner: User! = me
}
let last = null
let seen = []
let inputs = []
[1, 2].each { i =>
  let q = GraphQL.%s
  print(q.request)
  last = u
  seen += [u]
  inputs += [captured]
}
`
	for _, block := range []string{
		"query { greeting(user: u) }",
		"query { greetings(users: us) }",
		"mutation { Mutation.greet(user: u) }",
		"mutation { Mutation.greetAll(users: us) }",
		// Bindings that hold no handle until the second time around.
		"query { maybeGreeting(user: last) }",
		"query { greetings(users: seen) }",
		"mutation { Mutation.maybeGreet(user: last) }",
		"mutation { Mutation.greetAll(users: seen) }",
		"query { letters(inputs: inputs) }",
		"mutation { Mutation.sendAll(inputs: inputs) }",
		// A program's object is no ID, and encoding it reads its fields.
		"query { label(node: Local) }",
		"mutation { Mutation.touch(node: Local) }",
		// A handle in an input.
		"query { letter(input: captured) }",
		"query { letter(input: Letter(greeting: Greeting(user: me, text: \"hi\"))) }",
		"query { letter(input: {{greeting: {{user: u, text: \"hi\"}}}}) }",
		"query { letters(inputs: [captured]) }",
		"mutation { Mutation.send(input: captured) }",
		"mutation { Mutation.send(input: {{greeting: {{user: u, text: \"hi\"}}}}) }",
		"mutation { Mutation.sendAll(inputs: [captured]) }",
	} {
		t.Run(block, func(t *testing.T) {
			client := &scriptedClient{}
			out, err := runScripted(t, handleArgumentSchema, fmt.Sprintf(program, block), client)
			require.ErrorContains(t, err, "block's arguments must be data, ")
			require.Empty(t, out, "the program ran")
			require.Zero(t, client.count, "describing a request sent one")
		})
	}
}

const handleArgumentSchema = `
directive @expectedType(name: String!) on ARGUMENT_DEFINITION | INPUT_FIELD_DEFINITION
type Query {
  me: User!
  greeting(user: ID! @expectedType(name: "User")): String!
  maybeGreeting(user: ID @expectedType(name: "User")): String!
  greetings(users: [ID!]! @expectedType(name: "User")): [String!]!
  label(node: ID! @expectedType(name: "Node")): String!
  letter(input: Letter!): String!
  letters(inputs: [Letter!]!): String!
  note(input: Note!): String!
}
type Mutation {
  greet(user: ID! @expectedType(name: "User")): String!
  maybeGreet(user: ID @expectedType(name: "User")): String!
  greetAll(users: [ID!]! @expectedType(name: "User")): [String!]!
  touch(node: ID! @expectedType(name: "Node")): String!
  send(input: Letter!): String!
  sendAll(inputs: [Letter!]!): String!
  annotate(input: Note!): String!
}
interface Node { id: ID! }
type User implements Node { id: ID! }
input Letter { reply: Letter, greeting: Greeting! }
input Greeting { user: ID @expectedType(name: "User"), text: String! }
input Note { text: String!, author: ID, replies: [Note!] }
`

// A query field imported into a type body is still a direct GraphQL
// read, whether selected by name, by a call or in a native projection.
func TestOperationArgumentMemberReads(t *testing.T) {
	const sdl = `schema { query: Query mutation: RootMutation }
type Query { hello: String! echo(name: String!): String! }
type RootMutation { create(name: String!): User! }
type User { id: String! }`
	schema, err := SchemaFromSDL(sdl, "api.graphqls")
	require.NoError(t, err)
	client := &scriptClient{handle: func(context.Context, string) (any, error) {
		return map[string]any{"hello": "unexpected", "echo": "unexpected"}, nil
	}}
	ctx := ContextWithImportConfigs(context.Background(), ImportConfig{Name: "Api", Schema: schema, Client: client})
	for _, op := range []string{
		`GraphQL.query { echo(name: ARG) }`,
		`GraphQL.mutation { RootMutation.create(name: ARG).id }`,
	} {
		for _, arg := range []string{
			`self.hello`, `T.hello`, `self.echo(name: "A")`,
			`self.{{hello}}.hello`, `T.{{alias: hello}}.alias`,
			`self.{{echo(name: "A")}}.echo`, `self.{{...Greeting}}.hello`,
			`Wrapper.{{inner.{{hello}}}}.inner.hello`, `Statics.hello`,
		} {
			src := `type T {
  import Api
  describe: String! { ` + strings.ReplaceAll(op, "ARG", arg) + `.document }
}
type Wrapper { inner: T! = T }
type Statics { self { import Api } }
fragment Greeting on T {{hello}}
print(T.describe)`
			dir := writeFiles(t, map[string]string{"main.dang": src})
			err := RunFile(ctx, filepath.Join(dir, "main.dang"), false)
			require.Empty(t, client.sent(), src)
			require.ErrorContains(t, err, "an argument is evaluated where the", src)
		}
	}

	// A same-named data field isn't a root. Selecting it sends nothing;
	// sending the resulting mutation issues just one request.
	const doc = `mutation Mutation($v0: String!) { f0: create(name: $v0) { id } }`
	answer := &cannedClient{data: map[string]string{doc: `{"f0":{"id":"created"}}`}}
	ctx = ContextWithImportConfigs(context.Background(), ImportConfig{Name: "Api", Schema: schema, Client: answer})
	dir := writeFiles(t, map[string]string{"main.dang": `type T {
  import Api
  hello: String! = "Ada"
  add: String! {
    let m = GraphQL.mutation { RootMutation.create(name: self.{{hello}}.hello).id }
    GraphQL.send(m)
  }
}
print(T.add)`})
	require.Equal(t, "created", runMain(ctx, t, dir))
	require.Len(t, answer.requests, 1)
	require.Equal(t, doc, answer.requests[0].Query)
	require.Equal(t, map[string]any{"v0": "Ada"}, answer.requests[0].Variables)
}

// Describing an operation must not execute another one through the arguments
// of a native selection, including fields contributed by a named fragment.
func TestOperationExpandedArguments(t *testing.T) {
	schema, err := SchemaFromSDL(`schema { query: Query mutation: RootMutation }
type Query { hello: String! echo(name: String!): String! }
type RootMutation { create(name: String!): User! }
type User { id: String! }`, "api.graphqls")
	require.NoError(t, err)
	const pre = `import Api
type T { import Api }
type P { say(n: String!): String! { n } }
type Wrapper { inner: P! = P }
`
	for _, op := range []struct{ name, expr, execute, doc, reply string }{
		{"query", `GraphQL.query { echo(name: ARG) }`, "run", `query Query($v0: String!) { f0: echo(name: $v0) }`, `{"f0":"Ada"}`},
		{"mutation", `GraphQL.mutation { RootMutation.create(name: ARG).id }`, "send", `mutation Mutation($v0: String!) { f0: create(name: $v0) { id } }`, `{"f0":{"id":"created"}}`},
	} {
		for name, read := range map[string]string{"query": `T.hello`, "mutation": `RootMutation.create(name: "Joe").id`} {
			for form, arg := range map[string]string{
				"inline": `P.{{say(` + read + `)}}.say`,
				"spread": `P.{{...Args}}.say`,
				"nested": `Wrapper.{{inner.{{...More}}}}.inner.say`,
			} {
				t.Run(op.name+"/"+name+"/"+form, func(t *testing.T) {
					src := pre
					if form != "inline" {
						src += `fragment Args on P {{say(` + read + `)}}
fragment More on P {{...Args}}
`
					}
					src += `print(` + strings.Replace(op.expr, "ARG", arg, 1) + `.document)`
					path := filepath.Join(writeFiles(t, map[string]string{"main.dang": src}), "main.dang")
					client := &scriptClient{handle: func(context.Context, string) (any, error) {
						return map[string]any{"hello": "read", "create": map[string]string{"id": "written"}}, nil
					}}
					ctx := ContextWithImportConfigs(context.Background(), ImportConfig{Name: "Api", Schema: schema, Client: client})
					for _, target := range []Target{"", TargetWeb} {
						err := RunFile(ContextOverridingTarget(ctx, target), path, false)
						require.Empty(t, client.sent(), "target %q", target)
						want := "an argument is evaluated where the " + op.name
						if target == TargetWeb && name == "mutation" && form != "inline" {
							// Already refused at the fragment declaration on Web.
							want = "cannot use GraphQL.Mutation[String!]! as String!"
						}
						require.ErrorContains(t, err, want, "target %q", target)
						if target == TargetWeb {
							_, err = CompileJS(ctx, path, JSOptions{})
							require.ErrorContains(t, err, want)
							require.Empty(t, client.sent())
						}
					}
				})
			}
		}
		t.Run(op.name+"/data", func(t *testing.T) {
			client := &cannedClient{data: map[string]string{op.doc: op.reply}}
			ctx := ContextWithImportConfigs(context.Background(), ImportConfig{Name: "Api", Schema: schema, Client: client})
			src := pre + `type Data { hello: String! = "Ada" }
fragment Args on P {{say(Data.hello)}}
fragment More on P {{...Args}}
let op = ` + strings.Replace(op.expr, "ARG", `Wrapper.{{inner.{{...More}}}}.inner.say`, 1) + "\n"
			dir := writeFiles(t, map[string]string{"main.dang": src + `print(op.document)`})
			for _, target := range []Target{"", TargetWeb} {
				require.Equal(t, op.doc, runMain(ContextOverridingTarget(ctx, target), t, dir))
				require.Empty(t, client.requests)
			}
			dir = writeFiles(t, map[string]string{"main.dang": src + `print(GraphQL.` + op.execute + `(op))`})
			runMain(ctx, t, dir)
			require.Len(t, client.requests, 1)
			require.Equal(t, map[string]any{"v0": "Ada"}, client.requests[0].Variables)
		})
	}
}

// What a block does take, an input of data and a literal null or [], is
// described without a request and sent in one, and an ordinary call takes an
// input holding a handle, whose ID it fetches.
func TestBlockDataArgumentRequests(t *testing.T) {
	const (
		note     = `query Query($v0: Note!) { f0: note(input: $v0) }`
		annotate = `mutation Mutation($v0: Note!) { f0: annotate(input: $v0) }`
		none     = `query Query($v0: ID, $v1: [ID!]!) { f0: maybeGreeting(user: $v0) f1: greetings(users: $v1) }`
		me       = `query Query {me{id}}`
		letter   = `query Query {letter(input:{greeting:{text:"hi",user:"User:1"}})}`
	)
	client := &cannedClient{data: map[string]string{
		note:     `{"f0": "noted"}`,
		annotate: `{"f0": "annotated"}`,
		none:     `{"f0": "nobody", "f1": []}`,
		me:       `{"me": {"id": "User:1"}}`,
		letter:   `{"letter": "sent"}`,
	}}
	const describe = `
let hi = Note(text: "hi", author: "User:1", replies: [Note(text: "yes")])
let q = GraphQL.query { note(input: hi) }
let m = GraphQL.mutation { Mutation.annotate(input: {{text: "hi"}}) }
let none = GraphQL.query { {{a: maybeGreeting(user: null), b: greetings(users: [])}} }
print(q.variables)
print(m.variables)
print(none.variables)
`
	const described = `{"v0":{"text":"hi","author":"User:1","replies":[{"text":"yes"}]}}
{"v0":{"text":"hi"}}
{"v0":null,"v1":[]}
`
	out, err := runScripted(t, handleArgumentSchema, describe, client)
	require.NoError(t, err)
	require.Equal(t, described, out)
	require.Empty(t, client.requests, "describing a request sent one")

	out, err = runScripted(t, handleArgumentSchema, describe+`
print(GraphQL.run(q))
print(GraphQL.send(m))
print(GraphQL.run(none).a)
print(letter(input: Letter(greeting: Greeting(user: me, text: "hi"))))
`, client)
	var sent []string
	for _, req := range client.requests {
		sent = append(sent, req.Query)
	}
	require.Equal(t, []string{note, annotate, none, me, letter}, sent)
	require.NoError(t, err)
	require.Equal(t, described+"noted\nannotated\nnobody\nsent\n", out)
}

// A query block holds a selection, and the checker says so, for both
// backends alike.
func TestQueryBlockRefused(t *testing.T) {
	for name, tc := range map[string]struct{ body, want string }{
		"computing with the data": {
			"users.{{name}}.length",
			"a query block only describes what to fetch, and .length computes with the data",
		},
		"computing a record field": {
			"{{ n: \"${who}!\" }}",
			"a query block only describes what to fetch",
		},
		"statements": {
			"let n = \"x\"\n  users.{{name}}",
			"a query block holds one selection, not statements",
		},
		"an object without a selection": {
			"{{ us: users }}",
			"users is a GraphQL object, not data: select its fields",
		},
		"a local GraphQL value": {
			"held.{{name}}",
			"held is not a root field of a GraphQL import",
		},
		"an argument querying GraphQL": {
			"user(name: users.{{name}}[0]!.name).{{status}}",
			"an argument is evaluated where the query is made, so it can't query GraphQL itself",
		},
	} {
		t.Run(name, func(t *testing.T) {
			// A script holds a GraphQL object; on the web target that is
			// refused before the block is (see tests/web/refused_held_list.dang).
			held := "let held = users\n\n"
			src := "import Test\n\nlet who = \"x\"\n\n%spub q = GraphQL.query {\n  " + tc.body + "\n}\n"
			dir := writeFiles(t, queryBlockFiles(fmt.Sprintf(src, held)))
			err := RunFile(context.Background(), filepath.Join(dir, "main.dang"), false)
			require.ErrorContains(t, err, tc.want)
			if strings.Contains(tc.body, "held") {
				return
			}
			dir = writeFiles(t, webFiles(fmt.Sprintf(src, "")))
			err = RunFile(context.Background(), filepath.Join(dir, "main.dang"), false)
			require.ErrorContains(t, err, tc.want)
			_, err = CompileJS(context.Background(), filepath.Join(dir, "main.dang"), JSOptions{})
			require.ErrorContains(t, err, tc.want)
		})
	}
}
