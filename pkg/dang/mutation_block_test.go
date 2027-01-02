package dang

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Khan/genqlient/graphql"
	"github.com/stretchr/testify/require"
	"github.com/vektah/gqlparser/v2/gqlerror"
	"github.com/vito/dang/v2/pkg/ioctx"
)

// mutationSchema is webSchema with a mutation answering a leaf.
const mutationSchema = webSchema + `
extend type Mutation {
  removeUser(name: String!): Boolean!
  rename(from: String!, to: String!): User
}
`

// mutationFiles are queryBlockFiles with mutationSchema, for a module
// declaring target (none if empty).
func mutationFiles(target, main string) map[string]string {
	files := queryBlockFiles(main)
	if target != "" {
		files = webFiles(main)
	}
	files["schema.graphqls"] = mutationSchema
	return files
}

// runMain runs the script in dir with the interpreter, and returns what
// it printed.
func runMain(ctx context.Context, t *testing.T, dir string) string {
	t.Helper()
	var out bytes.Buffer
	require.NoError(t, RunFile(ioctx.StdoutToContext(ctx, &out), filepath.Join(dir, "main.dang"), false))
	return strings.TrimSpace(out.String())
}

// nodeExports compiles the module in dir to JS and prints its exports
// under node, returning what it printed, or skips the test without node.
func nodeExports(t *testing.T, dir string, opts JSOptions, exports ...string) string {
	t.Helper()
	js, err := CompileJS(context.Background(), filepath.Join(dir, "main.dang"), opts)
	require.NoError(t, err)
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	bundle := filepath.Join(dir, "main.js")
	require.NoError(t, os.WriteFile(bundle, []byte(js), 0o644))
	args := append([]string{"-e", `const D = require(process.argv[1]);
for (const k of process.argv.slice(2)) console.log(typeof D[k] === "function" ? D[k]() : D[k]);`, bundle}, exports...)
	got, err := exec.Command(node, args...).CombinedOutput()
	require.NoError(t, err, string(got))
	return strings.TrimSpace(string(got))
}

func printsOf(exports []string) string {
	prints := "\n"
	for _, name := range exports {
		prints += "print(" + name + ")\n"
	}
	return prints
}

// A mutation block is the same Mutation in both backends: one document, a
// mutation, its arguments variables, named fragments expanded in it, and
// the same data decoded from a response, GraphQL errors raised. Nothing in
// it is sent.
func TestMutationBlock(t *testing.T) {
	program := `import Test

let who = "a \"b\" <c>"

fragment Named on User {{ name, status }}

let added = GraphQL.mutation { Mutation.addUser(name: who).{{ ...Named }} }

pub doc: String! { added.document }

pub request: String! { added.request }

pub decoded: String! {
  let u = added.decode("{\"data\": {\"f0\": {\"name\": \"ann\", \"status\": \"UP\"}}}")
  "${u.name} is ${toString(u.status)}"
}

# A record of chains is one mutation: the server runs its fields in order.
let both = GraphQL.mutation {
  {{
    renamed: Test.Mutation.rename(from: "bo", to: who).{{ name }},
    removed: Mutation.removeUser(name: "cy")
  }}
}

pub bothRequest: String! { both.request }

pub bothDecoded: String! {
  let r = both.decode("{\"data\": {\"f0\": null, \"f1\": true}}")
  "${toString(r.renamed == null)} ${toString(r.removed)}"
}

# So is a selection of the Mutation's fields.
let selected = GraphQL.mutation {
  Test.Mutation.{{ addUser(name: "dee").{{ name }}, gone: removeUser(name: "cy") }}
}

pub selectedDoc: String! { selected.document }

pub selectedDecoded: String! {
  let r = selected.decode("{\"data\": {\"f0\": {\"name\": \"dee\"}, \"f1\": false}}")
  "${r.addUser.name} ${toString(r.gone)}"
}

# A leaf.
pub leaf: String! { GraphQL.mutation { Mutation.removeUser(name: who) }.api }

pub failing: String! {
  let bad = "{\"data\": null, \"errors\": [{\"message\": \"taken\", \"path\": [\"f0\"], \"extensions\": {\"code\": \"TAKEN\"}}]}"
  added.decode(bad).name rescue {
    e: GraphQLError! => "${e.message} at ${e.path.join(".")}: ${e.extensions}"
  }
}
`
	want := `mutation Mutation($v0: String!) { f0: addUser(name: $v0) { name status } }
{"api":"Test","query":"mutation Mutation($v0: String!) { f0: addUser(name: $v0) { name status } }","variables":{"v0":"a \"b\" \u003cc\u003e"},"operationName":"Mutation"}
ann is UP
{"api":"Test","query":"mutation Mutation($v0: String!, $v1: String!, $v2: String!) { f0: rename(from: $v0, to: $v1) { name } f1: removeUser(name: $v2) }","variables":{"v0":"bo","v1":"a \"b\" \u003cc\u003e","v2":"cy"},"operationName":"Mutation"}
true true
mutation Mutation($v0: String!, $v1: String!) { f0: addUser(name: $v0) { name } f1: removeUser(name: $v1) }
dee false
Test
taken at f0: {"code":"TAKEN"}`
	exports := []string{"doc", "request", "decoded", "bothRequest", "bothDecoded", "selectedDoc", "selectedDecoded", "leaf", "failing"}

	// A script: the interpreter builds them, and sends none.
	endpoint, requests := usersServer(t)
	files := mutationFiles("", program+printsOf(exports))
	files["dang.toml"] += "endpoint = \"" + endpoint + "\"\n"
	require.Equal(t, want, runMain(context.Background(), t, writeFiles(t, files)))
	require.Zero(t, requests.Load(), "a mutation block sent a request")

	// The JS backend: the same, each document one the host's proxy relays.
	queries := &QueryManifest{}
	got := nodeExports(t, writeFiles(t, mutationFiles("web", program)), JSOptions{Queries: queries}, exports...)
	require.True(t, queries.Allows("Test", "mutation Mutation($v0: String!) { f0: addUser(name: $v0) { name status } }"))
	require.False(t, queries.Allows("Test", "mutation Mutation($v0: String!) { f0: addUser(name: $v0) { name } }"))
	require.Equal(t, want, got)
}

// On the web target a GraphQL expression that starts at an import's
// Mutation is a mutation block with no block written: the same Mutation as
// the block of the same body, of the same type, in both backends, and
// nothing is sent.
func TestImplicitMutationBlock(t *testing.T) {
	program := `import Test

let who = "ann"

fragment Named on User {{ name, status }}

# A pair is one type: a GraphQL expression and the block of the same body.
let pair[d](implicit: GraphQL.Mutation[d]!, explicit: GraphQL.Mutation[d]!, response: String!): String! {
  let same = implicit.request == explicit.request and implicit.document == explicit.document
  let decoded = toString(implicit.decode(response)) == toString(explicit.decode(response))
  "${implicit.request}\n${toString(same)} ${toString(decoded)} ${toString(implicit.decode(response))}"
}

let held: GraphQL.Mutation[Named]! = Mutation.addUser(name: who).{{ ...Named }}

pub selection: String! {
  pair(held, GraphQL.mutation { Mutation.addUser(name: who).{{ ...Named }} }, "{\"data\": {\"f0\": {\"name\": \"ann\", \"status\": \"UP\"}}}")
}

pub leaf: String! {
  let implicit: GraphQL.Mutation[Boolean!]! = Test.Mutation.removeUser(name: who)
  pair(implicit, GraphQL.mutation { Test.Mutation.removeUser(name: who) }, "{\"data\": {\"f0\": true}}")
}

pub fields: String! {
  pair(
    Mutation.{{ renamed: rename(from: who, to: "bo").{{ name }}, removeUser(name: who) }},
    GraphQL.mutation { Mutation.{{ renamed: rename(from: who, to: "bo").{{ name }}, removeUser(name: who) }} },
    "{\"data\": {\"f0\": null, \"f1\": false}}",
  )
}

# Where it is written: in a function, its arguments the mutation's variables.
let adding(name: String!): GraphQL.Mutation[{{name: String!}}]! { Mutation.addUser(name: name).{{ name }} }

pub called: String! { adding("cy").variables }

# The expression ends at the selection: what follows is selected on its Mutation.
pub member: String! { Mutation.addUser(name: "x").{{ name }}.document }
`
	want := `{"api":"Test","query":"mutation Mutation($v0: String!) { f0: addUser(name: $v0) { name status } }","variables":{"v0":"ann"},"operationName":"Mutation"}
true true {{name: "ann", status: Status.UP}}
{"api":"Test","query":"mutation Mutation($v0: String!) { f0: removeUser(name: $v0) }","variables":{"v0":"ann"},"operationName":"Mutation"}
true true true
{"api":"Test","query":"mutation Mutation($v0: String!, $v1: String!, $v2: String!) { f0: rename(from: $v0, to: $v1) { name } f1: removeUser(name: $v2) }","variables":{"v0":"ann","v1":"bo","v2":"ann"},"operationName":"Mutation"}
true true {{renamed: null, removeUser: false}}
{"v0":"cy"}
mutation Mutation($v0: String!) { f0: addUser(name: $v0) { name } }`
	exports := []string{"selection", "leaf", "fields", "called", "member"}

	// The interpreter, on the web target: it builds the mutations, and
	// sends none.
	endpoint, requests := usersServer(t)
	files := mutationFiles("web", program+printsOf(exports))
	files["dang.toml"] += "endpoint = \"" + endpoint + "\"\n"
	require.Equal(t, want, runMain(context.Background(), t, writeFiles(t, files)))
	require.Zero(t, requests.Load(), "a GraphQL expression on the web target sent a request")

	// The JS backend: the same mutations.
	queries := &QueryManifest{}
	got := nodeExports(t, writeFiles(t, mutationFiles("web", program)), JSOptions{Queries: queries}, exports...)
	require.True(t, queries.Allows("Test", "mutation Mutation($v0: String!) { f0: removeUser(name: $v0) }"))
	require.Equal(t, want, got)
}

// GraphQL.send sends a Mutation from the interpreter once, every field in
// one request, and returns its data; a second send is a second request,
// since each send is asked for.
func TestMutationBlockSend(t *testing.T) {
	schema, err := SchemaFromSDL(mutationSchema, "schema.graphqls")
	require.NoError(t, err)
	const document = `mutation Mutation($v0: String!, $v1: String!) { f0: addUser(name: $v0) { name } f1: removeUser(name: $v1) }`
	client := &cannedClient{data: map[string]string{
		document: `{"f0": {"name": "ann"}, "f1": true}`,
	}}
	ctx := ContextWithImportConfigs(context.Background(), ImportConfig{Name: "Test", Schema: schema, Client: client})
	dir := writeFiles(t, map[string]string{"main.dang": `import Test

let who = "ann"
let m = GraphQL.mutation {
  {{ added: Mutation.addUser(name: who).{{ name }}, removed: Test.Mutation.removeUser(name: "bo") }}
}
# Describing it sends nothing: reading its members doesn't either, nor
# does handing it on.
let api[r](m: GraphQL.Mutation[r]!): String! { m.api }
print(m.document.length > 0 and api(m) == "Test")
let r = GraphQL.send(m)
print("${r.added.name} ${toString(r.removed)}")
`})
	require.Equal(t, "true\nann true", runMain(ctx, t, dir))
	require.Len(t, client.requests, 1, "GraphQL.send sends a Mutation once")
	require.Equal(t, document, client.requests[0].Query)
	require.Equal(t, "Mutation", client.requests[0].OpName)
	require.Equal(t, map[string]any{"v0": "ann", "v1": "bo"}, client.requests[0].Variables)

	// Each send is one request more: nothing remembers a Mutation was sent.
	client.requests = nil
	dir = writeFiles(t, map[string]string{"main.dang": `import Test

let m = GraphQL.mutation {
  {{ added: Mutation.addUser(name: "ann").{{ name }}, removed: Mutation.removeUser(name: "bo") }}
}
GraphQL.send(m)
GraphQL.send(m)
`})
	runMain(ctx, t, dir)
	require.Len(t, client.requests, 2)

	// A GraphQL error raises, and the request isn't sent again for it.
	failing := &failingClient{}
	ctx = ContextWithImportConfigs(context.Background(), ImportConfig{Name: "Test", Schema: schema, Client: failing})
	dir = writeFiles(t, map[string]string{"main.dang": `import Test

let outcome = toString(GraphQL.send(GraphQL.mutation { Mutation.removeUser(name: "bo") })) rescue {
  e: GraphQLError! => "failed: ${e.message}"
}
print(outcome)
`})
	require.Equal(t, "failed: no such user", runMain(ctx, t, dir))
	require.Equal(t, 1, failing.requests)

	// An import with a schema and no endpoint has nothing to send it with.
	dir = writeFiles(t, mutationFiles("", "import Test\n\nprint(GraphQL.send(GraphQL.mutation { Mutation.removeUser(name: \"x\") }))\n"))
	err = RunFile(context.Background(), filepath.Join(dir, "main.dang"), false)
	require.ErrorContains(t, err, "the GraphQL import Test has no endpoint to send the mutation to")
}

func TestCustomMutationRoot(t *testing.T) {
	const sdl = `schema { query: RootQuery mutation: RootMutation }
type RootQuery { name: String! }
type RootMutation { update: Boolean! }
enum Status { ACTIVE SUSPENDED }`
	schema, err := SchemaFromSDL(sdl, "schema.graphqls")
	require.NoError(t, err)
	const doc = `mutation Mutation { f0: update }`
	client := &cannedClient{data: map[string]string{doc: `{"f0":true}`}}
	ctx := ContextWithImportConfigs(context.Background(), ImportConfig{Name: "Test", Schema: schema, Client: client})
	dir := writeFiles(t, map[string]string{"main.dang": `
f: String! { import Test; toString(ACTIVE) }
print(f)`})
	require.Equal(t, "ACTIVE", runMain(ctx, t, dir))
	require.Empty(t, client.requests)

	const queries = `let q = GraphQL.query { name }
let m = GraphQL.mutation { RootMutation.update }
let qualified = GraphQL.mutation { Test.RootMutation.{{update}} }
print(q.document)
print(m.document)
print(qualified.document)`
	const docs = "query Query { f0: name }\n" + doc + "\n" + doc
	dir = writeFiles(t, map[string]string{"main.dang": "f: Boolean! { import Test\n" + queries + `
  GraphQL.send(qualified).update
}
print(f)`})
	require.Equal(t, docs+"\ntrue", runMain(ctx, t, dir))
	require.Len(t, client.requests, 1)
	require.Equal(t, "Mutation", client.requests[0].OpName)
	require.Equal(t, doc, client.requests[0].Query)

	// JS describes the operation; sending and block-scoped GraphQL imports are interpreter-only.
	files := webFiles("import Test\n" + queries)
	files["schema.graphqls"] = sdl
	require.Equal(t, docs+"\n", runJS(t, filepath.Join(writeFiles(t, files), "main.dang")))
}

// GraphQL.run sends a Query and GraphQL.send a Mutation, and neither takes
// the other's: each mismatch names the one to use. Nothing else is sent,
// and no type stands for either.
func TestRunAndSendTakeTheirOwn(t *testing.T) {
	for name, tc := range map[string]struct{ src, want string }{
		"a mutation run": {
			"print(GraphQL.run(GraphQL.mutation { Mutation.removeUser(name: \"x\") }))",
			"cannot use GraphQL.Mutation[Boolean!]! as GraphQL.Query[r]!: a mutation is not a query, which may be sent again (refetched, cached): a mutation is sent once, by GraphQL.send or a host",
		},
		"a query sent": {
			"print(GraphQL.send(GraphQL.query { serverName }))",
			"cannot use GraphQL.Query[String!]! as GraphQL.Mutation[r]!: a query is not a mutation: a query is fetched, by GraphQL.run or a host",
		},
		"a mutation run, held": {
			"let m = GraphQL.mutation { Mutation.removeUser(name: \"x\") }\nprint(GraphQL.run(m))",
			"a mutation is sent once, by GraphQL.send",
		},
		"text run": {
			"print(GraphQL.run(\"query { serverName }\"))",
			"cannot use String! as GraphQL.Query[r]!",
		},
		"text sent": {
			"print(GraphQL.send(\"mutation { removeUser }\"))",
			"cannot use String! as GraphQL.Mutation[r]!",
		},
		// A helper over both can't be written: a parameter over either
		// is one of them.
		"no Operation": {
			"let api[r](op: GraphQL.Operation[r]!): String! { op.api }",
			`type "Operation" not found in GraphQL`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := writeFiles(t, mutationFiles("", "import Test\n\n"+tc.src+"\n"))
			err := RunFile(context.Background(), filepath.Join(dir, "main.dang"), false)
			require.ErrorContains(t, err, tc.want)
		})
	}
}

// A mutation block holds a selection from the import's Mutation, and a
// query block one from its root fields: each names the other where it
// finds its fields. (The same on the web target: tests/web,
// mutation_block_*.dang and query_block_*.dang.)
func TestMutationBlockRefused(t *testing.T) {
	const queryInMutation = " is a query's root field, not a field of the import's Mutation, and is described in a query block (GraphQL.query { ... })"
	const mutationInQuery = "a query block only queries: a mutation is described in a mutation block (GraphQL.mutation { ... }), which is sent once"
	for name, tc := range map[string]struct{ src, want string }{
		"a query field in a mutation block": {
			"pub m = GraphQL.mutation { users.{{name}} }",
			"a mutation block only mutates: users" + queryInMutation,
		},
		"a qualified query field in a mutation block": {
			"pub m = GraphQL.mutation { Test.serverName }",
			"a mutation block only mutates: Test.serverName" + queryInMutation,
		},
		"the import's root fields in a mutation block": {
			"pub m = GraphQL.mutation { Test.{{ users.{{name}} }} }",
			"a mutation block only mutates: a field of Test.{{ ... }}" + queryInMutation,
		},
		"a query field beside a mutation": {
			"pub m = GraphQL.mutation { {{ gone: Mutation.removeUser(name: \"x\"), left: users.{{name}} }} }",
			"a mutation block only mutates: users" + queryInMutation,
		},
		"a mutation in a query block": {
			"pub q = GraphQL.query { Mutation.addUser(name: \"x\").{{name}} }",
			mutationInQuery,
		},
		"the Mutation's fields in a query block": {
			"pub q = GraphQL.query { Test.Mutation.{{ addUser(name: \"x\").{{name}} }} }",
			mutationInQuery,
		},
		"a mutation beside a query field": {
			"pub q = GraphQL.query { {{ left: users.{{name}}, gone: Mutation.removeUser(name: \"x\") }} }",
			mutationInQuery,
		},
		"a block declared a Query": {
			"let doc[r](&q: GraphQL.Query[r]!): String! { q.document }\npub d = doc { Mutation.removeUser(name: \"x\") }",
			mutationInQuery,
		},
		"statements": {
			"pub m = GraphQL.mutation {\n  let n = \"x\"\n  Mutation.removeUser(name: n)\n}",
			"a mutation block holds one selection, not statements",
		},
		"computing with the data": {
			"pub m = GraphQL.mutation { Mutation.addUser(name: \"x\").{{name}}.name }",
			"a mutation block only describes what to change, and .name computes with the data",
		},
		"an object without a selection": {
			"pub m = GraphQL.mutation { Mutation.addUser(name: \"x\") }",
			"addUser is a GraphQL object, not data: select its fields, Mutation.addUser(name: \"x\").{{ ... }}",
		},
		"the Mutation itself": {
			"pub m = GraphQL.mutation { Mutation }",
			"Mutation is a GraphQL object, not data: select its fields, Mutation.{{ ... }}",
		},
		"an assertion": {
			"pub m = GraphQL.mutation { Mutation.rename(from: \"a\", to: \"b\")!.{{name}} }",
			"a mutation block describes a request, and a `!` in it asserts nothing: assert the data where it is read, `GraphQL.send(...).field!`",
		},
		"an argument reading GraphQL": {
			"pub m = GraphQL.mutation { Mutation.addUser(name: serverName).{{name}} }",
			"an argument is evaluated where the mutation is made, so it can't read GraphQL itself: fetch what it needs in a query of its own first, and pass the data",
		},
		// A Mutation is no Query, nor a Query a Mutation, whatever made
		// them: nothing that takes one accepts the other.
		"a mutation declared a Query": {
			"pub q: GraphQL.Query[Boolean!]! = GraphQL.mutation { Mutation.removeUser(name: \"x\") }",
			"cannot use GraphQL.Mutation[Boolean!]! as GraphQL.Query[Boolean!]!: a mutation is not a query, which may be sent again (refetched, cached): a mutation is sent once, by GraphQL.send or a host",
		},
		"a mutation passed as a Query": {
			"let doc[r](q: GraphQL.Query[r]!): String! { q.document }\npub d = doc(GraphQL.mutation { Mutation.removeUser(name: \"x\") })",
			"cannot use GraphQL.Mutation[Boolean!]! as GraphQL.Query[r]!: a mutation is not a query",
		},
		"a query declared a Mutation": {
			"pub m: GraphQL.Mutation[String!]! = GraphQL.query { serverName }",
			"cannot use GraphQL.Query[String!]! as GraphQL.Mutation[String!]!: a query is not a mutation: a query is fetched, by GraphQL.run or a host",
		},
		"a query passed as a Mutation": {
			"let doc[r](m: GraphQL.Mutation[r]!): String! { m.document }\npub d = doc(GraphQL.query { serverName })",
			"cannot use GraphQL.Query[String!]! as GraphQL.Mutation[r]!: a query is not a mutation",
		},
	} {
		t.Run(name, func(t *testing.T) {
			src := "import Test\n\n" + tc.src + "\n"
			dir := writeFiles(t, mutationFiles("", src))
			err := RunFile(context.Background(), filepath.Join(dir, "main.dang"), false)
			require.ErrorContains(t, err, tc.want)
		})
	}
}

// Selecting the namespace imported into a type body must keep the
// mutation marker. A lazy result would send the create again on each read.
func TestMemberMutation(t *testing.T) {
	for _, root := range []string{"Mutation", "RootMutation"} {
		t.Run(root, func(t *testing.T) {
			schema, err := SchemaFromSDL(`schema { query: Query mutation: `+root+` }
type Query { hello: String! }
type `+root+` { create(name: String!): User! }
type User { id: String! name: String! }`, "api.graphqls")
			require.NoError(t, err)
			client := &scriptClient{handle: func(context.Context, string) (any, error) {
				return map[string]any{"create": map[string]any{"id": "1", "name": "A"}}, nil
			}}
			ctx := ContextWithImportConfigs(context.Background(), ImportConfig{Name: "Test", Schema: schema, Client: client})
			program := func(body string) string {
				src := `type T { import Test; add: String! { ` + strings.ReplaceAll(body, "ROOT", root) + ` } }; print(T.add)`
				return writeFiles(t, map[string]string{"main.dang": src})
			}
			for _, body := range []string{
				`let u = self.ROOT.create(name: "A"); u.id + u.name`,
				`let u = T.ROOT.create(name: "A"); u.id + u.name`,
				`let t = self; let u = t.ROOT.create(name: "A"); u.id`,
				`let m = self.ROOT; m.create(name: "A").id`,
				`let make = &self.ROOT.create; make("A").id`,
				`let r = self.ROOT.{{create(name: "A")}}; r.create.id`,
				`let r = self.{{ROOT}}; r.ROOT.create(name: "A").id`,
			} {
				err := RunFile(ctx, filepath.Join(program(body), "main.dang"), false)
				require.ErrorContains(t, err, "can't be held", body)
				require.Empty(t, client.sent(), body)
			}
			for _, src := range []string{
				`type T { self { import Test } }; let u = T.ROOT.create(name: "A"); print(u.id)`,
				`type T[a] { import Test; x: a }; let u = T(1).ROOT.create(name: "A"); print(u.id)`,
				`type T[a] { import Test; x: a }; let r = T(1).{{ROOT}}; print(r.ROOT.create(name: "A").id)`,
			} {
				dir := writeFiles(t, map[string]string{"main.dang": strings.ReplaceAll(src, "ROOT", root)})
				err := RunFile(ctx, filepath.Join(dir, "main.dang"), false)
				require.ErrorContains(t, err, "can't be held", src)
				require.Empty(t, client.sent(), src)
			}
			ordinary := `type User { name: String! }
type Factory { create(name: String!): User! { User(name) } }
type T { ROOT: Factory! = Factory; add: String! { let u = self.ROOT.create("A"); u.name + u.name } }
print(T.add)`
			dir := writeFiles(t, map[string]string{"main.dang": strings.ReplaceAll(ordinary, "ROOT", root)})
			require.Equal(t, "AA", runMain(ctx, t, dir))
			require.Empty(t, client.sent())
			dir = program(`let u = self.ROOT.create(name: "A").{{id, name}}; u.id + u.name`)
			require.Equal(t, "1A", runMain(ctx, t, dir))
			require.Len(t, client.sent(), 1)
			require.True(t, strings.HasPrefix(client.sent()[0], "mutation"))
			dir = program(`self.ROOT.{{create(name: "A").{{id, name}}}}.create.name`)
			require.Equal(t, "A", runMain(ctx, t, dir))
			require.Len(t, client.sent(), 2)
		})
	}
}

// A script's ordinary mutations run as they always did, read as they go:
// only a mutation block describes one instead.
func TestScriptMutationsStillRun(t *testing.T) {
	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Query string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		requests = append(requests, req.Query)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data": {"addUser": {"name": "ann"}, "f0": {"name": "bo"}}}`)
	}))
	t.Cleanup(server.Close)
	files := mutationFiles("", `import Test

let described = GraphQL.mutation { Mutation.addUser(name: "bo").{{name}} }
print(Mutation.addUser(name: "ann").{{name}}.name)
print(GraphQL.send(described).name)
`)
	files["dang.toml"] += "endpoint = \"" + server.URL + "\"\n"
	require.Equal(t, "ann\nbo", runMain(context.Background(), t, writeFiles(t, files)))
	require.Len(t, requests, 2)
	require.True(t, strings.HasPrefix(requests[0], "mutation"), requests[0])
	require.Equal(t, `mutation Mutation($v0: String!) { f0: addUser(name: $v0) { name } }`, requests[1])
}

// A `!` in a mutation's chain asserts the object it is written on, in the one
// request that the chain sends, which raises at the `!` when the mutation
// answers null.
func TestMutationAssertedInChain(t *testing.T) {
	answer := `{"data": {"rename": {"name": "bo", "status": "UP"}}}`
	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Query string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		requests = append(requests, req.Query)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(server.Close)
	run := func(main string) (string, error) {
		requests = nil
		files := mutationFiles("", "import Test\n\n"+main)
		files["dang.toml"] += "endpoint = \"" + server.URL + "\"\n"
		dir := writeFiles(t, files)
		var out bytes.Buffer
		err := RunFile(ioctx.StdoutToContext(context.Background(), &out), filepath.Join(dir, "main.dang"), false)
		return strings.TrimSpace(out.String()), err
	}

	out, err := run(`let n: String! = Mutation.rename(from: "a", to: "b")!.name
let u = Mutation.rename(from: "a", to: "b")!.{{name, status}}
print(n)
print(u.name)
print(Mutation.rename(from: "a", to: "b")!.name.length)
let after: String! = Mutation.rename(from: "a", to: "b").{{name}}!.name
print(after)
`)
	require.NoError(t, err)
	require.Equal(t, "bo\nbo\n2\nbo", out)
	// One request each, the selection in it.
	require.Len(t, requests, 4)
	for i, sel := range []string{"{name}", "{name status}", "{name}", "{name}"} {
		require.True(t, strings.HasPrefix(requests[i], "mutation Mutation {rename("), requests[i])
		require.True(t, strings.HasSuffix(requests[i], sel+"}"), requests[i])
	}

	answer = `{"data": {"rename": null}}`
	for _, main := range []string{
		`print(Mutation.rename(from: "a", to: "b")!.name)`,
		`print(Mutation.rename(from: "a", to: "b")!.{{name}}.name)`,
		`print((Mutation.rename(from: "a", to: "b")!.{{name}}).name)`,
		`print((Mutation.rename(from: "a", to: "b")!).name)`,
		`print((Mutation.rename(from: "a", to: "b")!).{{name}}.name)`,
	} {
		_, err := run(main + "\n")
		require.ErrorContains(t, err, "non-null assertion failed: value is null")
		require.Len(t, requests, 1, main)
	}

	// What is selected off the object asserted is typed as the schema has it,
	// so a server answering null there breaks the schema.
	answer = `{"data": {"rename": {"name": null}}}`
	for _, main := range []string{
		`let n: String! = Mutation.rename(from: "a", to: "b")!.name`,
		`let n: String! = Mutation.rename(from: "a", to: "b")!.{{name}}.name`,
	} {
		_, err := run(main + "\n")
		require.ErrorContains(t, err, "name: null is not allowed for String!")
		require.Len(t, requests, 1, main)
	}
}

// An ID that Dang reads as an object ends the mutation, and a `!` before or
// after it asserts that ID: a null one raises, once the mutation has run, and
// nothing is loaded.
func TestMutationAssertedAtID(t *testing.T) {
	schema, err := SchemaFromSDL(`directive @expectedType(name: String!) on FIELD_DEFINITION

type Query { node(id: ID!): Node }
type Mutation { rename(to: String!): User }
interface Node { id: ID! }
type User implements Node { id: ID!, sync: ID! @expectedType(name: "User"), age: Int }
`, "schema.graphqls")
	require.NoError(t, err)
	run := func(expr, renamed string) (string, []*graphql.Request, error) {
		client := &cannedClient{data: map[string]string{
			`mutation Mutation {rename(to:"b"){sync}}`:          `{"rename": ` + renamed + `}`,
			`query Query {node(id:"User:1"){... on User{age}}}`: `{"node": {"age": null}}`,
		}}
		var out bytes.Buffer
		ctx := ContextWithImportConfigs(ioctx.StdoutToContext(context.Background(), &out), ImportConfig{Name: "Test", Schema: schema, Client: client})
		dir := writeFiles(t, map[string]string{"main.dang": "import Test\n\nprint(" + expr + ")\n"})
		err := RunFile(ctx, filepath.Join(dir, "main.dang"), false)
		return strings.TrimSpace(out.String()), client.requests, err
	}

	for _, expr := range []string{
		`Mutation.rename(to: "b").sync!.age ?? 0`,
		`Mutation.rename(to: "b")!.sync.age ?? 0`,
		`Mutation.rename(to: "b")!.sync!.age ?? 0`,
	} {
		// It is the user's age that is null, and what `??` replaces.
		out, requests, err := run(expr, `{"sync": "User:1"}`)
		require.NoError(t, err, expr)
		require.Equal(t, "0", out, expr)
		require.Len(t, requests, 2, expr)

		_, requests, err = run(expr, "null")
		require.ErrorContains(t, err, "non-null assertion failed: value is null", expr)
		require.Len(t, requests, 1, expr)
	}

	// Without a `!`, nothing is loaded either, and what is read is null.
	out, requests, err := run(`Mutation.rename(to: "b").sync.age ?? 0`, "null")
	require.NoError(t, err)
	require.Equal(t, "0", out)
	require.Len(t, requests, 1)
}

// failingClient answers every request with a GraphQL error, counting them.
type failingClient struct{ requests int }

func (c *failingClient) MakeRequest(ctx context.Context, req *graphql.Request, resp *graphql.Response) error {
	c.requests++
	*resp.Data.(*json.RawMessage) = json.RawMessage("null")
	resp.Errors = gqlerror.List{{Message: "no such user"}}
	return resp.Errors
}
