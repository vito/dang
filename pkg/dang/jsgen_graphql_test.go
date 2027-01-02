package dang

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/vito/dang/v2/pkg/ioctx"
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
  grid: [[Float!]!]!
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

let gridsQ = GraphQL.query { users.{{ grid }} }
pub gridsDoc: String! { gridsQ.document }
pub grids(response: String!): String! { toString(gridsQ.decode(response)) }

let hugeQ = GraphQL.query { big }
pub hugeDoc: String! { hugeQ.document }
pub huge(response: String!): Int! { hugeQ.decode(response) }
pub hugeRescued(response: String!): String! {
  toString(hugeQ.decode(response)) rescue { e: Error! => "rescued" }
}
pub hugeRescuedDoc: String! { hugeQ.document }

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
		"dang.toml":       "target = \"web\"\n\n[imports.Test]\nschema = \"schema.graphqls\"\n",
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
  "query Query { f0: users { grid } }": "{\"data\": {\"f0\": [{\"grid\": [[1, 2.5], [3]]}]}}",
  "query Query { f0: big }": "{\"data\": {\"f0\": 9007199254740993}}",
  "query Query($v0: String!) { f0: hello(name: $v0) }": "{\"data\": null, \"errors\": [{\"message\": \"nope\", \"path\": [\"f0\", 0], \"extensions\": {\"code\": \"NOPE\", \"a\": 1}}]}"
}`
	got := runGQLTestJS(t, gqlTestProgram, answers, "names", "both", "kinds", "grids", "huge", "hugeRescued", "failing")
	for _, want := range []string{
		`"names":["ann","bo"]`,
		`"both":"hi DOWN true"`,
		`"kinds":["user ann 2.0","post news"]`,
		// Floats display as floats however deep their lists nest.
		`"grids":"[{{grid: [[1.0, 2.5], [3.0]]}}]"`,
		`"huge":"raised: big: integer 9007199254740993 is outside the JS backend's 53-bit Int range"`,
		// The refusal is the JS backend's: no rescue catches it.
		`"hugeRescued":"raised: big: integer 9007199254740993 is outside the JS backend's 53-bit Int range"`,
		`"failing":"nope at f0.0: {\"a\":1,\"code\":\"NOPE\"}"`,
	} {
		require.Contains(t, got, want)
	}
}

// testdata/response_shape asserts what decoding makes of well and wrongly
// shaped responses. The interpreter runs the same program, as the script it is
// (TestResponseShape) and here for the web target, so a response is accepted,
// or refused in the same words, by both.
func TestJSResponseShape(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.CopyFS(dir, os.DirFS(filepath.Join("testdata", "response_shape"))))
	config, err := os.ReadFile(filepath.Join(dir, "dang.toml"))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "dang.toml"), append([]byte("target = \"web\"\n\n"), config...), 0o644))
	path := filepath.Join(dir, "main.dang")

	want := "every response decoded as its shape says\n"
	var out bytes.Buffer
	require.NoError(t, RunFile(ioctx.StdoutToContext(context.Background(), &out), path, false))
	require.Equal(t, want, out.String())
	require.Equal(t, want, runJS(t, path))
}

// runJS compiles the program at path to JS and runs it, returning what it
// prints.
func runJS(t *testing.T, path string) string {
	t.Helper()
	js, err := CompileJS(context.Background(), path, JSOptions{})
	require.NoError(t, err)
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	bundle := filepath.Join(t.TempDir(), "main.js")
	require.NoError(t, os.WriteFile(bundle, []byte(js), 0o644))
	out, err := exec.Command(node, bundle).CombinedOutput()
	require.NoError(t, err, string(out))
	return string(out)
}

// Imports of one name whose schemas are the same share their types, though
// each file was read by itself: an enum's value is equal to the same one of
// another module's import. One of a schema that differs isn't.
func TestJSSchemaIdentity(t *testing.T) {
	files := map[string]string{
		"dang.toml":           "target = \"web\"\n\n[imports.Test]\nschema = \"schema.graphqls\"\n\n[imports.Lib]\npath = \"lib\"\n",
		"schema.graphqls":     "type Query {\n  color: Color!\n}\n\nenum Color {\n  RED\n  BLUE\n}\n",
		"lib/dang.toml":       "[imports.Test]\nschema = \"schema.graphqls\"\n",
		"lib/schema.graphqls": "type Query {\n  color: Color!\n}\n\nenum Color {\n  RED\n  BLUE\n}\n",
		"lib/lib.dang": `import Test

pub shade: Color! = Color.RED
pub kind(c: Color!): String! {
  case (c) {
    Color.RED => "red"
    else => "other"
  }
}
`,
		"main.dang": `import Test
import Lib

let q = GraphQL.query { color }
let red = q.decode("""{"data": {"f0": "RED"}}""")
print([Lib.shade == Color.RED, Lib.shade == Color.BLUE, Lib.shade == red])
print([Lib.kind(Color.RED), Lib.kind(red), Lib.kind(Color.BLUE)])
print([Lib.shade, red, Color.BLUE])
`,
	}
	want := "[true, false, true]\n[\"red\", \"red\", \"other\"]\n[Color.RED, Color.RED, Color.BLUE]\n"
	path := filepath.Join(writeFiles(t, files), "main.dang")
	var out bytes.Buffer
	require.NoError(t, RunFile(ioctx.StdoutToContext(context.Background(), &out), path, false))
	require.Equal(t, want, out.String())
	require.Equal(t, want, runJS(t, path))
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

// A file's imports are its own, a GraphQL import's names too: a sibling
// file's import declaring Status doesn't hide the schema's enum from a file
// importing only the schema.
func TestJSGraphQLImportsPerFile(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"dang.toml":          "target = \"web\"\n\n[imports.Test]\nschema = \"schema.graphqls\"\n\n[imports.Native]\npath = \"native\"\n",
		"schema.graphqls":    gqlTestSchema,
		"native/native.dang": "pub Status: String! = \"native\"\n",
		"a.dang":             "import Test\n\npub state: String! = toString(Status.DOWN)\n",
		"b.dang":             "import Native\n\npub native: String! = Status\n",
	})
	js, err := CompileJS(context.Background(), dir, JSOptions{})
	require.NoError(t, err)
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	bundle := filepath.Join(dir, "main.js")
	require.NoError(t, os.WriteFile(bundle, []byte(js), 0o644))
	out, err := exec.Command(node, "-e", `const D = require(process.argv[1]); console.log(D.state, D.native)`, bundle).CombinedOutput()
	require.NoError(t, err, string(out))
	require.Equal(t, "DOWN native", strings.TrimSpace(string(out)))
}

// Nothing compiled to JS runs GraphQL: outside a query block too, a GraphQL
// expression is the query it describes (see implicit_query.go), so code
// computing with it as a script would doesn't check, and never reaches the
// backend's own refusal.
func TestJSGraphQLOutsideQueryBlock(t *testing.T) {
	for name, tc := range map[string]struct{ src, want string }{
		"a root leaf":       {"pub n: Int! {\n  big\n}\n", "GraphQL.Query[Int!]!"},
		"a selection":       {"pub n: Int! {\n  users.{{name}}.length\n}\n", `field "length" not found in GraphQL.Query[[{name: String!}!]!]`},
		"a root selection":  {"pub n: Int! {\n  Test.{{ big }}.big\n}\n", `field "big" not found in GraphQL.Query[{big: Int!}!]`},
		"a qualified field": {"pub n: Int! {\n  Test.big\n}\n", "GraphQL.Query[Int!]!"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := writeFiles(t, map[string]string{
				"dang.toml":       "target = \"web\"\n\n[imports.Test]\nschema = \"schema.graphqls\"\n",
				"schema.graphqls": gqlTestSchema,
				"main.dang":       "import Test\n\n" + tc.src,
			})
			_, err := CompileJS(context.Background(), filepath.Join(dir, "main.dang"), JSOptions{})
			require.ErrorContains(t, err, tc.want)
			require.ErrorContains(t, err, "on the web target this is a query, not its data")
			require.NotContains(t, err.Error(), errGraphQLNotCompiled.Error())
		})
	}

	// The same expressions as the queries they are.
	program := "import Test\n\npub hugeDoc: String! { big.document }\npub huge(response: String!): Int! { Test.big.decode(response) }\n\n" +
		"pub peopleDoc: String! { users.{{name}}.document }\npub people(response: String!): [String!]! {\n  users.{{name}}.decode(response).map { u => u.name }\n}\n"
	answers := `{
  "query Query { f0: big }": "{\"data\": {\"f0\": 7}}",
  "query Query { f0: users { name } }": "{\"data\": {\"f0\": [{\"name\": \"ann\"}]}}"
}`
	got := runGQLTestJS(t, program, answers, "huge", "people")
	require.Contains(t, got, `"huge":7`)
	require.Contains(t, got, `"people":["ann"]`)
}
