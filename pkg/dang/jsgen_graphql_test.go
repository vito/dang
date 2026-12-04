package dang

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const gqlTestSchema = `type Query {
  hello(name: String!, times: Int): String!
  users: [User!]!
  big: Int!
  status: Status!
  search(query: String!, status: Status): [Result!]!
}

type User {
  name: String!
  rating: Float!
  greet(prefix: String!): String!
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

// Each query is a pair of exports: <name>Doc, its document, and <name>, a
// function of the response making what the test prints.
const gqlTestProgram = `import Test

let namesQ = GraphQL.query { users.{{ name }} }
pub namesDoc: String! { namesQ.document }
pub names(response: String!): [String!]! {
  namesQ.decode(response).map { u => u.name }
}

let bothQ = GraphQL.query { {{ greeting: hello(name: "a \"b\"", times: 2), state: status }} }
pub bothDoc: String! { bothQ.document }
pub both(response: String!): String! {
  let r = bothQ.decode(response)
  "${r.greeting} ${toString(r.state)} ${r.state == Status.DOWN}"
}

let kindsQ = GraphQL.query {
  search(query: "x", status: Status.UP).{{
    ... on User {{ who: name, rating }}
    ... on Post {{ title }}
  }}
}
pub kindsDoc: String! { kindsQ.document }
pub kinds(response: String!): [String!]! {
  kindsQ.decode(response).map { r =>
    case (r) {
      u: User! => "user ${u.who} ${toString(u.rating)}"
      p: Post! => "post ${p.title}"
    }
  }
}

let hugeQ = GraphQL.query { big }
pub hugeDoc: String! { hugeQ.document }
pub huge(response: String!): Int! { hugeQ.decode(response) }

let failingQ = GraphQL.query { hello(name: "x") }
pub failingDoc: String! { failingQ.document }
pub failing(response: String!): String! {
  failingQ.decode(response) rescue {
    e: GraphQLError! => "${e.message} at ${e.path.join(".")}: ${e.extensions}"
  }
}
`

// The JS runner: answers each query from canned responses, keyed by its
// document, printing what each export made of its answer.
const gqlTestRunner = `const D = require(process.argv[1]);
const answers = JSON.parse(process.argv[2]);
const out = {};
for (const name of JSON.parse(process.argv[3])) {
  const doc = typeof D[name + "Doc"] === "function" ? D[name + "Doc"]() : D[name + "Doc"];
  try {
    if (!(doc in answers)) throw new Error("no answer for " + doc);
    out[name] = D[name](answers[doc]);
  } catch (e) {
    out[name] = "raised: " + (e.value ? e.value.message : e.message);
  }
}
console.log(JSON.stringify(out));
`

func runGQLTestJS(t *testing.T, program, answers string, names ...string) string {
	t.Helper()
	dir := writeFiles(t, map[string]string{
		"dang.toml":       "[imports.Test]\nschema = \"schema.graphqls\"\n",
		"schema.graphqls": gqlTestSchema,
		"main.dang":       program,
	})
	js, err := CompileJS(context.Background(), filepath.Join(dir, "main.dang"), JSOptions{})
	require.NoError(t, err)
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	bundle := filepath.Join(dir, "main.js")
	require.NoError(t, os.WriteFile(bundle, []byte(js), 0o644))
	list := `["` + strings.Join(names, `", "`) + `"]`
	out, err := exec.Command(node, "-e", gqlTestRunner, bundle, answers, list).CombinedOutput()
	require.NoError(t, err, string(out))
	return strings.TrimSpace(string(out))
}

// A query block's response materializes as Dang values in JS: records,
// lists, enums, fragments' types (matched by case), numbers past 2^53
// raising, and errors raised as GraphQLErrors.
func TestJSGraphQL(t *testing.T) {
	answers := `{
  "query Query { f0: users { name } }": "{\"data\": {\"f0\": [{\"name\": \"ann\"}, {\"name\": \"bo\"}]}}",
  "query Query($v0: String!, $v1: Int) { f0: hello(name: $v0, times: $v1) f1: status }": "{\"data\": {\"f0\": \"hi\", \"f1\": \"DOWN\"}}",
  "query Query($v0: String!, $v1: Status) { f0: search(query: $v0, status: $v1) { __typename ... on User { who: name rating } ... on Post { title } } }": "{\"data\": {\"f0\": [{\"__typename\": \"User\", \"who\": \"ann\", \"rating\": 2}, {\"__typename\": \"Post\", \"title\": \"news\"}]}}",
  "query Query { f0: big }": "{\"data\": {\"f0\": 9007199254740993}}",
  "query Query($v0: String!) { f0: hello(name: $v0) }": "{\"data\": null, \"errors\": [{\"message\": \"nope\", \"path\": [\"f0\", 0], \"extensions\": {\"code\": \"NOPE\", \"a\": 1}}]}"
}`
	got := runGQLTestJS(t, gqlTestProgram, answers, "names", "both", "kinds", "huge", "failing")
	for _, want := range []string{
		`"names":["ann","bo"]`,
		`"both":"hi DOWN true"`,
		`"kinds":["user ann 2.0","post news"]`,
		`integer 9007199254740993 is outside the JS backend's 53-bit Int range"`,
		`"failing":"nope at f0.0: {\"a\":1,\"code\":\"NOPE\"}"`,
	} {
		require.Contains(t, got, want)
	}
}

// Named fragments expand at compile time, so a query block's document is
// the hand-expanded one, with a fragment's arguments read where it is
// declared, whatever the spread's scope names alike.
func TestJSGraphQLNamedFragments(t *testing.T) {
	program := `import Test

let prefix = "hey"

fragment Person on User {{who: name, hi: greet(prefix: prefix)}}
fragment Hit on Result {{
  ... on User {{...Person, rating}}
  ... on Post {{title}}
}}
fragment Everyone on Query {{ people: users.{{...Person, name}} }}

pub peopleDoc: String! {
  let prefix = "shadowed"
  GraphQL.query { Test.{{ ...Everyone }} }.document
}
pub people(response: String!): [String!]! {
  let prefix = "shadowed"
  let q = GraphQL.query { Test.{{ ...Everyone }} }
  q.decode(response).people.map { u => "${u.who} ${u.hi} ${q.variables}" }
}

let hitsQ = GraphQL.query { search(query: "x").{{...Hit}} }
pub hitsDoc: String! { hitsQ.document }
pub hits(response: String!): [String!]! {
  hitsQ.decode(response).map { r =>
    case (r) {
      u: User! => "user ${u.hi}"
      p: Post! => "post ${p.title}"
    }
  }
}
`
	answers := `{
  "query Query($v0: String!) { f0: users { who: name hi: greet(prefix: $v0) name } }": "{\"data\": {\"f0\": [{\"who\": \"ann\", \"hi\": \"hey ann\", \"name\": \"ann\"}]}}",
  "query Query($v0: String!, $v1: String!) { f0: search(query: $v0) { __typename ... on User { who: name hi: greet(prefix: $v1) rating } ... on Post { title } } }": "{\"data\": {\"f0\": [{\"__typename\": \"User\", \"who\": \"ann\", \"hi\": \"hey ann\", \"rating\": 2}, {\"__typename\": \"Post\", \"title\": \"news\"}]}}"
}`
	got := runGQLTestJS(t, program, answers, "people", "hits")
	for _, want := range []string{
		`"people":["ann hey ann {\"v0\":\"hey\"}"]`,
		`"hits":["user hey ann","post news"]`,
	} {
		require.Contains(t, got, want)
	}
}

// GraphQL runs only in query blocks under JS: running a query blocks, which
// nothing compiled to JS may (blocks.go), and the backend can't build a
// chain either.
func TestJSGraphQLOutsideQueryBlock(t *testing.T) {
	for name, c := range map[string]struct{ src, want string }{
		"a root leaf":       {"pub n: Int! {\n  big\n}\n", "compiled to JS, this program can't block, but this reads `big` from GraphQL; put it in a query block"},
		"a selection":       {"pub n: Int! {\n  users.{{name}}.length\n}\n", "this runs a `.{{ }}` selection on GraphQL; put it in a query block"},
		"a root selection":  {"pub n: Int! {\n  Test.{{ big }}.big\n}\n", "this runs a `.{{ }}` selection on GraphQL; put it in a query block"},
		"a qualified field": {"pub n: Int! {\n  Test.big\n}\n", "this reads `big` from GraphQL; put it in a query block"},
		"a chain":           {"pub n: Int! {\n  let u = users\n  1\n}\n", "GraphQL outside a query block"},
		"a sleep":           {"pub n: Int! {\n  Time.sleep(1)\n  1\n}\n", "this calls `Time.sleep`, which blocks; use `after(ms, msg)`"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := writeFiles(t, map[string]string{
				"dang.toml":       "[imports.Test]\nschema = \"schema.graphqls\"\n",
				"schema.graphqls": gqlTestSchema,
				"main.dang":       "import Test\n\n" + c.src,
			})
			_, err := CompileJS(context.Background(), filepath.Join(dir, "main.dang"), JSOptions{})
			require.ErrorContains(t, err, c.want)
		})
	}
}
