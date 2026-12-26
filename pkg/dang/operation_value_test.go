package dang

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Printing, comparing and encoding a query or a mutation sends nothing, however
// often, and each run or send is one request. What is printed has no argument's
// value, unless it is an encoding or a member that was asked for. The expressions
// themselves are in tests/test_operation_values.dang; this reads what is printed
// and counts requests, which a program can't.
func TestOperationValuesPrinted(t *testing.T) {
	const (
		name   = `query Query($v0: String!) { f0: user(name: $v0) { name } }`
		remove = `mutation Mutation($v0: String!) { f0: removeUser(name: $v0) }`
	)
	client := &cannedClient{data: map[string]string{
		name:   `{"f0": {"name": "ann"}}`,
		remove: `{"f0": true}`,
	}}
	const program = `
type Batch {
  pub pending = []
  let last = null
  queue(name: String!): Batch! {
    self.pending += [GraphQL.query { user(name: name).{{ name }} }]
    self.last = GraphQL.mutation { Mutation.removeUser(name: name) }
    self
  }
}
let queries = ["SECRET", "bo"].map { name => GraphQL.query { user(name: name).{{ name }} } }
let m = GraphQL.mutation { Mutation.removeUser(name: "SECRET") }
let batch = Batch.queue("SECRET")
print(queries)
print(queries.join("\n"))
print(m)
print(batch)
print({ assert { queries[0] == queries[1] } } rescue { e: Error! => e.message })
print(batch == Batch.queue("SECRET"))
`
	const printed = `[<Test: ` + name + `>, <Test: ` + name + `>]
<Test: ` + name + `>
<Test: ` + name + `>
<Test: ` + remove + `>
Batch(pending: [<Test: ` + name + `>])
Assertion failed
  Expression: queries[0] == queries[1]
  Values:
    left: <Test: ` + name + `>
    right: <Test: ` + name + `>

true
`
	out, err := runScripted(t, mutationSchema, program, client)
	require.NoError(t, err)
	require.Equal(t, printed, out)

	out, err = runScripted(t, mutationSchema, program+"print(JSON.encode(m))\nprint(YAML.encode(batch))\n", client)
	require.NoError(t, err)
	require.Equal(t, printed+`{"api":"Test","query":"`+remove+`","variables":{"v0":"SECRET"},"operationName":"Mutation"}
pending:
    - api: Test
      query: '`+name+`'
      variables:
        v0: SECRET
      operationName: Query
last:
    api: Test
    query: '`+remove+`'
    variables:
        v0: SECRET
    operationName: Mutation
`, out)
	require.Empty(t, client.requests, "reading an operation sent one")

	out, err = runScripted(t, mutationSchema, program+"print(GraphQL.run(queries[0]!)!.name)\nprint(GraphQL.send(m))\nprint(GraphQL.send(m))\n", client)
	require.NoError(t, err)
	require.Equal(t, printed+"ann\ntrue\ntrue\n", out)
	var sent []string
	for _, req := range client.requests {
		sent = append(sent, req.Query)
	}
	require.Equal(t, []string{name, remove, remove}, sent)
	require.Equal(t, map[string]any{"v0": "SECRET"}, client.requests[0].Variables)
}

// A type may hold an ever larger instance of itself, which has no end of types to
// look through: showing, comparing and encoding a value depend on the value. It
// runs in a process of its own, killed if it doesn't end, since the checker can't
// be interrupted.
func TestNestedGenericReadsEnd(t *testing.T) {
	const program = `type Pair[a, b] {
  first: a
  second: b
}

type Perfect[a] {
  value: a
  next: Perfect[Pair[a, a]!] = null
}

let two = Perfect(1, Perfect(Pair(2, 3)))
print(toString(Perfect(1)))
print("${two} ${[two].join(",")}")
print(two)
print(two == Perfect(1, Perfect(Pair(2, 3))))
print(two == Perfect(1))
print(JSON.encode(two))
`
	const want = `Perfect(value: 1, next: null)
Perfect(value: 1, next: Perfect(value: Pair(first: 2, second: 3), next: null)) Perfect(value: 1, next: Perfect(value: Pair(first: 2, second: 3), next: null))
Perfect(value: 1, next: Perfect(value: Pair(first: 2, second: 3), next: null))
true
false
{"value":1,"next":{"value":{"first":2,"second":3},"next":null}}`

	const dirVar = "DANG_TEST_NESTED_GENERIC"
	if dir := os.Getenv(dirVar); dir != "" {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "out"), []byte(runMain(context.Background(), t, dir)), 0o600))
		return
	}
	dir := writeFiles(t, map[string]string{"main.dang": program})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestNestedGenericReadsEnd$")
	cmd.Env = append(os.Environ(), dirVar+"="+dir)
	log, err := cmd.CombinedOutput()
	require.NoError(t, ctx.Err(), "checking a type nested in itself didn't end")
	require.NoError(t, err, string(log))
	out, err := os.ReadFile(filepath.Join(dir, "out"))
	require.NoError(t, err)
	require.Equal(t, want, strings.TrimSpace(string(out)))
}
