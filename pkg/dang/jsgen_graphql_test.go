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

const gqlTestProgram = `import JS
import Test

pub names: [String!]! @async {
  users.{{ name }}.map { u => u.name }
}

pub both: String! @async {
  let r = {{ greeting: hello(name: "a \"b\"", times: 2), state: status }}
  "${r.greeting} ${toString(r.state)} ${r.state == Status.DOWN}"
}

pub kinds: [String!]! @async {
  search(query: "x", status: Status.UP).{{
    ... on User {{ who: name, rating }}
    ... on Post {{ title }}
  }}.map { r =>
    case (r) {
      u: User! => "user ${u.who} ${toString(u.rating)}"
      p: Post! => "post ${p.title}"
    }
  }
}

pub huge: Int! @async { big }

pub failing: String! @async {
  hello(name: "x") rescue {
    e: GraphQLError! => "${e.message} at ${e.path.join(".")}: ${e.extensions}"
  }
}
`

// The JS runner: answers each query from canned responses, keyed by the
// query's text, printing the queries posted and what each export made.
const gqlTestRunner = `const D = require(process.argv[1]);
const answers = JSON.parse(process.argv[2]);
const posted = [];
D.$rt.graphql.post = async (imp, body) => {
  const { query, operationName } = JSON.parse(body);
  // Servers like GitHub's refuse an operationName of "", which a proxy
  // relaying an anonymous operation sends: the operation is named.
  if (operationName !== "Query") throw new Error("operationName " + JSON.stringify(operationName));
  posted.push(imp + " " + query);
  if (!(query in answers)) throw new Error("no answer for " + query);
  return answers[query];
};
(async () => {
  const out = {};
  for (const name of ["names", "both", "kinds", "huge", "failing"]) {
    try {
      out[name] = await D[name]();
    } catch (e) {
      out[name] = "raised: " + (e.value ? e.value.message : e.message);
    }
  }
  console.log(JSON.stringify({ posted, out }));
})();
`

// GraphQL in @async code compiles to queries posted through the runtime's
// $gq, whose responses materialize as Dang values: records, lists, enums,
// fragments' types (matched by case), numbers past 2^53 raising, and errors
// raised as GraphQLErrors.
func TestJSGraphQL(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"dang.toml":       "[imports.Test]\nschema = \"schema.graphqls\"\n",
		"schema.graphqls": gqlTestSchema,
		"main.dang":       gqlTestProgram,
	})
	js, err := CompileJS(context.Background(), filepath.Join(dir, "main.dang"), JSOptions{})
	require.NoError(t, err)

	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	bundle := filepath.Join(dir, "main.js")
	require.NoError(t, os.WriteFile(bundle, []byte(js), 0o644))
	answers := `{
  "query Query { users { name } }": "{\"data\": {\"users\": [{\"name\": \"ann\"}, {\"name\": \"bo\"}]}}",
  "query Query { hello(name: \"a \\\"b\\\"\", times: 2) }": "{\"data\": {\"hello\": \"hi\"}}",
  "query Query { status }": "{\"data\": {\"status\": \"DOWN\"}}",
  "query Query { search(query: \"x\", status: UP) { __typename ... on User { who: name rating } ... on Post { title } } }": "{\"data\": {\"search\": [{\"__typename\": \"User\", \"who\": \"ann\", \"rating\": 2}, {\"__typename\": \"Post\", \"title\": \"news\"}]}}",
  "query Query { big }": "{\"data\": {\"big\": 9007199254740993}}",
  "query Query { hello(name: \"x\") }": "{\"data\": null, \"errors\": [{\"message\": \"nope\", \"path\": [\"hello\", 0], \"extensions\": {\"code\": \"NOPE\", \"a\": 1}}]}"
}`
	out, err := exec.Command(node, "-e", gqlTestRunner, bundle, answers).CombinedOutput()
	require.NoError(t, err, string(out))
	got := strings.TrimSpace(string(out))
	for _, want := range []string{
		`"names":["ann","bo"]`,
		`"both":"hi DOWN true"`,
		`"kinds":["user ann 2.0","post news"]`,
		`"huge":"raised: big: integer 9007199254740993 is outside the JS backend's 53-bit Int range"`,
		`"failing":"nope at hello.0: {\"a\":1,\"code\":\"NOPE\"}"`,
	} {
		require.Contains(t, got, want)
	}
	// The record's two fields query at once.
	require.Contains(t, js, "= await $gqAll([")
}

// Named fragments expand at compile time, so the JS backend sends the
// hand-expanded queries, with a fragment's arguments read where it is
// declared, whatever the spread's scope names alike.
func TestJSGraphQLNamedFragments(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"dang.toml":       "[imports.Test]\nschema = \"schema.graphqls\"\n",
		"schema.graphqls": gqlTestSchema,
		"main.dang": `import JS
import Test

let prefix = "hey"

fragment Person on User {{who: name, hi: greet(prefix: prefix)}}
fragment Hit on Result {{
  ... on User {{...Person, rating}}
  ... on Post {{title}}
}}

pub people: [String!]! @async {
  let prefix = "shadowed"
  users.{{...Person, name}}.map { u => "${u.who} ${u.hi}" }
}

pub hits: [String!]! @async {
  search(query: "x").{{...Hit}}.map { r =>
    case (r) {
      u: User! => "user ${u.hi}"
      p: Post! => "post ${p.title}"
    }
  }
}
`,
	})
	js, err := CompileJS(context.Background(), filepath.Join(dir, "main.dang"), JSOptions{})
	require.NoError(t, err)

	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	bundle := filepath.Join(dir, "main.js")
	require.NoError(t, os.WriteFile(bundle, []byte(js), 0o644))
	runner := strings.Replace(gqlTestRunner, `["names", "both", "kinds", "huge", "failing"]`, `["people", "hits"]`, 1)
	answers := `{
  "query Query { users { who: name hi: greet(prefix: \"hey\") name } }": "{\"data\": {\"users\": [{\"who\": \"ann\", \"hi\": \"hey ann\", \"name\": \"ann\"}]}}",
  "query Query { search(query: \"x\") { __typename ... on User { who: name hi: greet(prefix: \"hey\") rating } ... on Post { title } } }": "{\"data\": {\"search\": [{\"__typename\": \"User\", \"who\": \"ann\", \"hi\": \"hey ann\", \"rating\": 2}, {\"__typename\": \"Post\", \"title\": \"news\"}]}}"
}`
	out, err := exec.Command(node, "-e", runner, bundle, answers).CombinedOutput()
	require.NoError(t, err, string(out))
	got := strings.TrimSpace(string(out))
	for _, want := range []string{
		`"people":["ann hey ann"]`,
		`"hits":["user hey ann","post news"]`,
	} {
		require.Contains(t, got, want)
	}
}

// GraphQL runs only in @async code under JS.
func TestJSGraphQLNotAsync(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"dang.toml":       "[imports.Test]\nschema = \"schema.graphqls\"\n",
		"schema.graphqls": gqlTestSchema,
		"main.dang":       "import Test\n\npub n: Int! {\n  big\n}\n",
	})
	_, err := CompileJS(context.Background(), filepath.Join(dir, "main.dang"), JSOptions{})
	require.ErrorContains(t, err, "GraphQL runs only in @async code under the JS backend")
}
