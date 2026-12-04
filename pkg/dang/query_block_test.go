package dang

import (
	"bytes"
	"context"
	"encoding/json"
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

func queryBlockFiles(main string) map[string]string {
	return map[string]string{
		"dang.toml":       "[imports.Test]\nschema = \"schema.graphqls\"\n",
		"schema.graphqls": queryTestSchema,
		"main.dang":       main,
	}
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

	jsDir := writeFiles(t, queryBlockFiles(queryBlockProgram))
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

	jsDir := writeFiles(t, queryBlockFiles(program))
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

	jsDir := writeFiles(t, queryBlockFiles(program))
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

// Live's andThen chains on a chained command too: each answer makes the
// next command, the last one's the message.
func TestQueryBlockAndThenChains(t *testing.T) {
	program := `import Live
import Test

let c = query { users.{{ name }} }.andThen { a =>
  query { user(name: a[0]!.name).{{ name }} }
}.andThen { u =>
  query { users(first: 1).{{ name }} }.map { us => "${u!.name}: ${toString(us.length)}" }
}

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
}.rescuing { e => "rescued: ${e.message}" }.andThen { s =>
  query { users(first: 1).{{ name }} }.map { us => s }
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
			src := "import Test\n\nlet who = \"x\"\n\nlet held = users\n\npub q = GraphQL.query {\n  " + tc.body + "\n}\n"
			dir := writeFiles(t, queryBlockFiles(src))
			err := RunFile(context.Background(), filepath.Join(dir, "main.dang"), false)
			require.ErrorContains(t, err, tc.want)
			_, err = CompileJS(context.Background(), filepath.Join(dir, "main.dang"), JSOptions{})
			require.ErrorContains(t, err, tc.want)
		})
	}
}

// A component's update and view are @nonblocking, so they run GraphQL only
// in query blocks: anywhere else blocks, a check error whichever backend runs
// it. Fragments, the types of the data and the data itself are anywhere, and
// a program's other code queries as any script does.
func TestQueryBlockNonblocking(t *testing.T) {
	head := "import HTML\nimport Live\nimport Test\n\nfragment Named on User {{ name }}\n\n"
	component := func(stmt string) string {
		return head + "type App implements Component[String!] {\n  n: Int! = 0\n\n  update(msg: String!): App! {\n    " + stmt + "\n    self\n  }\n\n  view: Node[String!]! { p(\"x\") }\n}\n"
	}
	ok := component("emit query { users.{{ ...Named }} }.map { us => nameOf(us[0]!) }") +
		"\nlet nameOf(u: Named!): String! { u.name }\n\n# A script queries anywhere.\nlet f(n: String!): String! { user(name: n).{{name}}!.name }\n"
	dir := writeFiles(t, queryBlockFiles(ok))
	require.NoError(t, RunFile(context.Background(), filepath.Join(dir, "main.dang"), false))

	for name, tc := range map[string]struct{ stmt, want string }{
		"a root field":     {"let us = users.{{ name }}", "runs a `.{{ }}` selection on GraphQL; put it in a query block"},
		"a qualified one":  {"let us = Test.users.{{ name }}", "runs a `.{{ }}` selection on GraphQL; put it in a query block"},
		"a root selection": {"let us = Test.{{ users.{{ name }} }}", "runs a `.{{ }}` selection on GraphQL; put it in a query block"},
		"a leaf":           {"let s: String = user(name: \"x\").name", "reads `name` from GraphQL; put it in a query block"},
		"GraphQL.run":      {"let us = GraphQL.run(GraphQL.query { users.{{ name }} })", "calls `GraphQL.run`, which blocks; send the query as a command, with Live's query"},
		"a sleep":          {"Time.sleep(10)", "calls `Time.sleep`, which blocks; use `after(ms, msg)`"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := writeFiles(t, queryBlockFiles(component(tc.stmt)))
			err := RunFile(context.Background(), filepath.Join(dir, "main.dang"), false)
			require.ErrorContains(t, err, "`App.update` is @nonblocking (Component), but it blocks here")
			require.ErrorContains(t, err, tc.want)
			_, err = CompileJS(context.Background(), filepath.Join(dir, "main.dang"), JSOptions{})
			require.ErrorContains(t, err, tc.want)
		})
	}
}

// A library a component calls is checked with it: what blocks in the
// library blocks the component, at check time, not only compiled to JS.
func TestQueryBlockNonblockingThroughLibrary(t *testing.T) {
	files := queryBlockFiles("import HTML\nimport Live\nimport Lib\n\ntype App implements Component[String!] {\n  n: String! = \"\"\n\n  update(msg: String!): App! {\n    n = Lib.nameOf(msg)\n    self\n  }\n\n  view: Node[String!]! { p(n) }\n}\n")
	files["dang.toml"] += "\n[imports.Lib]\npath = \"./lib\"\n"
	files["lib/dang.toml"] = "[imports.Test]\nschema = \"../schema.graphqls\"\n"
	files["lib/lib.dang"] = "import Test\n\npub nameOf(n: String!): String! { shout(user(name: n).{{name}}!.name) }\n\nlet shout(s: String!): String! { s.toUpper }\n"
	dir := writeFiles(t, files)
	err := RunFile(context.Background(), filepath.Join(dir, "main.dang"), false)
	require.ErrorContains(t, err, "`App.update` is @nonblocking (Component), but it blocks here: it calls `nameOf`, which runs a `.{{ }}` selection on GraphQL (lib.dang:3)")
}
