package dang

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/vito/dang/v2/pkg/hm"
)

// describeEval evaluates source in an empty module and describes the result
// with its inferred type.
func describeEval(t *testing.T, ctx context.Context, source string, opts DescribeOptions) string {
	t.Helper()
	m, err := LoadDir(ctx, t.TempDir(), LoadOptions{})
	require.NoError(t, err)
	t.Cleanup(m.Close)
	val, typ, err := m.Eval(ctx, "", source)
	require.NoError(t, err)
	return Describe(ctx, val, typ, opts)
}

func TestDescribeValues(t *testing.T) {
	ctx := context.Background()
	for _, example := range []struct {
		name   string
		source string
		opts   DescribeOptions
		want   string
	}{
		{"string", `"hello\nworld"`, DescribeOptions{}, `String! = "hello\nworld"`},
		{"int", `1 + 2`, DescribeOptions{}, `Int! = 3`},
		{"null", `let s: String = null
s`, DescribeOptions{}, `String = null`},
		{"list", `[1, 2, 3]`, DescribeOptions{}, `[Int!]! = [1, 2, 3]`},
		{"list cut", `[1, 2, 3, 4, 5]`, DescribeOptions{MaxItems: 2}, `[Int!]! = [1, 2, … (3 more)]`},
		{"empty list", `let xs: [Int!]! = []
xs`, DescribeOptions{}, `[Int!]! = []`},
		{"map", `["b": 1, "a": 2]`, DescribeOptions{}, `Map[Int!]! = ["b": 1, "a": 2]`},
		{"decoded", `JSON.decode("""{"b": [1, true], "a": "x", "n": null}""") :: Decoded!`, DescribeOptions{},
			`Decoded! = ["a": "x", "b": [1, true], "n": null]`},
		{"decoded number", `YAML.decode("-.5") :: Decoded!`, DescribeOptions{}, `Decoded! = -0.5`},
		{"map cut", `["b": 1, "a": 2, "c": 3]`, DescribeOptions{MaxItems: 1}, `Map[Int!]! = ["b": 1, … (2 more)]`},
		{"record", `{{name: "a", tags: ["x", "y"], inner: {{n: 1}}}}`, DescribeOptions{Width: -1},
			`{inner: {n: Int!}!, name: String!, tags: [String!]!}! = {{name: "a", tags: ["x", "y"], inner: {{n: 1}}}}`},
		{"depth", `[[[[1, 2]]]]`, DescribeOptions{MaxDepth: 2}, `[[[[Int!]!]!]!]! = [[[… 1 item]]]`},
		{"record depth", `{{a: {{b: {{c: 1}}}}}}`, DescribeOptions{MaxDepth: 2}, `{a: {b: {c: Int!}!}!}! = {{a: {{b: {{…}}}}}}`},
		{"string cut", `"abcdefghijklmnopqrstuvwxyz"`, DescribeOptions{MaxString: 8}, `String! = "abcdef"…(18 chars omitted)…"yz"`},
		{"function", `let inc(x: Int!): Int! { x + 1 }
&inc`, DescribeOptions{}, `(x: Int!): Int! = <function: (x: Int!): Int!>`},
	} {
		t.Run(example.name, func(t *testing.T) {
			require.Equal(t, example.want, describeEval(t, ctx, example.source, example.opts))
		})
	}
}

func TestDescribeObjects(t *testing.T) {
	ctx := context.Background()
	source := `type User {
  pub name: String!
  let secret: Int! = 3
  pub tags: [String!]! = []
  pub greet: String! { "hi " + name }
  pub shout(suffix: String!): String! { name + suffix }
}
User(name: "alice", tags: ["admin"])
`
	require.Equal(t, `User! = User(name: "alice", secret: 3, tags: ["admin"])`, describeEval(t, ctx, source, DescribeOptions{}))
	require.Equal(t, `User! = User(name: "alice", tags: ["admin"])`, describeEval(t, ctx, source, DescribeOptions{PublicOnly: true}))
	require.Equal(t, `User! = User(name: "alice", … (2 more))`, describeEval(t, ctx, source, DescribeOptions{MaxItems: 1}))
	listed := strings.Replace(source, `User(name: "alice", tags: ["admin"])`, `[User(name: "alice", tags: ["admin"])]`, 1)
	require.Equal(t, `[User!]! = [User(…)]`, describeEval(t, ctx, listed, DescribeOptions{MaxDepth: 1}))

	// A fieldless object is still a value of its type, as Repr shows it.
	require.Equal(t, `Empty! = Empty()`, describeEval(t, ctx, "type Empty {}\nEmpty", DescribeOptions{}))
}

// The types and imports of a type's body are no fields of its values, but a
// namespace is described by what it binds, wherever it is held.
func TestDescribeNestedTypes(t *testing.T) {
	ctx := context.Background()
	const kind = `Kind {ONE: ONE, values: [ONE]}`
	for _, example := range []struct {
		name   string
		source string
		opts   DescribeOptions
		want   string
	}{
		{"union", "type T { union S { Off }; x: Int! = 1 }\nT", DescribeOptions{}, `T! = T(x: 1)`},
		{"union of types", "type T {\n type Off {}\n union S = Off\n x: Int! = 1\n}\nT", DescribeOptions{}, `T! = T(x: 1)`},
		{"enum", "type T { enum Kind { ONE }; x: Int! = 1 }\nT", DescribeOptions{}, `T! = T(x: 1)`},
		{"interface", "type T { interface N { n: Int! }; x: Int! = 1 }\nT", DescribeOptions{}, `T! = T(x: 1)`},
		{"scalar", "type T { scalar Id; x: Int! = 1 }\nT", DescribeOptions{}, `T! = T(x: 1)`},
		{"public only", "type T { enum Kind { ONE }; x: Int! = 1; let y = 2 }\nT", DescribeOptions{PublicOnly: true}, `T! = T(x: 1)`},
		{"not counted", "type T { enum Kind { ONE }; x: Int! = 1; let y = 2 }\nT", DescribeOptions{MaxItems: 1}, `T! = T(x: 1, … (1 more))`},
		{"generic", "type Box[a] { enum Kind { ONE }; item: a }\n[Box(1)]", DescribeOptions{}, `[Box[Int!]!]! = [Box(item: 1)]`},
		{"fields", "union S { Off; On { n: Int! } }\nenum Kind { ONE }\ntype T { enum Kind { TWO }; s: S! = On(3); let kind = Kind.TWO }\nT", DescribeOptions{},
			`T! = T(s: On(n: 3), kind: TWO)`},
		{"field holding a namespace", "enum Kind { ONE }\ntype T { union S { Off }; let kinds = Kind }\nT", DescribeOptions{},
			`T! = T(kinds: ` + kind + `)`},
		{"selection", "type T { enum Kind { ONE }; x: Int! = 1 }\nT.{{Kind, x}}", DescribeOptions{Width: -1},
			`{Kind: Kind!, x: Int!}! = {{Kind: ` + kind + `, x: 1}}`},
		{"nested type", "type T { enum Kind { ONE }; x: Int! = 1 }\nT.Kind", DescribeOptions{}, `Kind! = ` + kind},
	} {
		t.Run(example.name, func(t *testing.T) {
			require.Equal(t, example.want, describeEval(t, ctx, example.source, example.opts))
		})
	}

	// A type's statics, a module's scope and an import are namespaces.
	dir := writeModule(t, map[string]string{
		"dang.toml": "[imports.Lib]\npath = \"./lib\"\n",
		"main.dang": `type T {
  import Lib
  x: Int! = 1
  self {
    enum Kind { ONE }
    q: Int! = 2
  }
}
enum Top { ONE }
`,
	})
	require.NoError(t, os.Mkdir(filepath.Join(dir, "lib"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "lib", "lib.dang"), []byte("enum Shade { DARK }\nanswer: Int! = 42\n"), 0o600))
	m, err := LoadDir(ctx, dir, LoadOptions{})
	require.NoError(t, err)
	t.Cleanup(m.Close)
	val, typ, err := m.Eval(ctx, "", "T")
	require.NoError(t, err)
	require.Equal(t, `T! = T(x: 1)`, Describe(ctx, val, typ, DescribeOptions{}))
	statics := val.(*Object).Mod.(*Type).Statics()
	require.Equal(t, `T! = T {Kind: `+kind+`, q: 2}`, Describe(ctx, statics, nil, DescribeOptions{}))
	require.Contains(t, Describe(ctx, m.ValueEnv, nil, DescribeOptions{}), "Top: Top {ONE: ONE, values: [ONE]}")
	val, _, err = m.Eval(ctx, "", "import Lib\nLib")
	require.NoError(t, err)
	require.Contains(t, Describe(ctx, val, nil, DescribeOptions{}), "Shade: Shade {DARK: DARK, values: [DARK]}")
}

func TestDescribeLayout(t *testing.T) {
	ctx := context.Background()
	got := describeEval(t, ctx, `[{{name: "alpha", value: 1}}, {{name: "beta", value: 2}}, {{name: "gamma", value: 3}}]`, DescribeOptions{Width: 40})
	require.Equal(t, `[{name: String!, value: Int!}!]! = [
  {{name: "alpha", value: 1}},
  {{name: "beta", value: 2}},
  {{name: "gamma", value: 3}},
]`, got)

	long := Describe(ctx, StringValue{Val: strings.Repeat("x", 100)}, nil, DescribeOptions{MaxString: -1, MaxBytes: 20})
	require.Equal(t, "String! = \"xxxxxxxxx\n… (output truncated: 92 more bytes)", long)
}

func TestDescribeDeterministic(t *testing.T) {
	ctx := context.Background()
	source := `{{z: ["q": 1, "b": 2, "m": 3], a: [{{y: 1, x: 2}}]}}`
	first := describeEval(t, ctx, source, DescribeOptions{})
	for range 20 {
		require.Equal(t, first, describeEval(t, ctx, source, DescribeOptions{}))
	}
}

func TestDescribeLazyGraphQL(t *testing.T) {
	ctx, client := fakeGraphQLContext(t, true)
	m, err := LoadDir(ctx, t.TempDir(), LoadOptions{})
	require.NoError(t, err)
	defer m.Close()

	val, typ, err := m.Eval(ctx, "", `container.from(address: "alpine").withEnv(value: "b", name: "A")`)
	require.NoError(t, err)
	require.Zero(t, client.count(), "evaluating the chain ran a query")

	lazy := Describe(ctx, val, typ, DescribeOptions{})
	require.Equal(t, `Test.Container! = <Container: container.from(address: …).withEnv(name: …, value: …)>
(not evaluated; select a field such as .sync or .stdout to run it)`, lazy)
	require.Zero(t, client.count(), "describing a lazy value ran a query")
	require.Equal(t, lazy, Describe(ctx, val, typ, DescribeOptions{}))

	// Nested, the handle says what type it is.
	val, typ, err = m.Eval(ctx, "", `{{c: container.from(address: "alpine"), n: 1}}`)
	require.NoError(t, err)
	require.Equal(t, `{c: Test.Container!, n: Int!}! = {{c: <Container: container.from(address: …)>, n: 1}}`,
		Describe(ctx, val, typ, DescribeOptions{Width: -1}))
	require.Zero(t, client.count())

	// Forcing is explicit, and a failing field doesn't hide the others.
	// Neither the plaintext nor the Void field is selected.
	val, typ, err = m.Eval(ctx, "", `container.from(address: "alpine")`)
	require.NoError(t, err)
	require.Equal(t, `Test.Container! = Container {
  stdout: "hi\n",
  exitCode: <error: no command has been set>,
}`,
		Describe(ctx, val, typ, DescribeOptions{Force: true}))
	require.Equal(t, 2, client.count())
}

// TestDescribeAssignedGraphQL checks that a snippet ending in an assignment
// to a binding from before it leaves out the "not evaluated" hint, since the
// assignment was the point, while the binding it stored, handles selected
// off it, assignments to the snippet's own locals, and assignments that
// merely happen inside a function keep it.
func TestDescribeAssignedGraphQL(t *testing.T) {
	ctx, client := fakeGraphQLContext(t, true)
	m, err := LoadDir(ctx, t.TempDir(), LoadOptions{})
	require.NoError(t, err)
	defer m.Close()

	// describe runs setup as a snippet of a fresh session, as a caller
	// binding names for the next snippet would, then describes source run
	// as the next one.
	describe := func(setup, source string) string {
		t.Helper()
		s, err := m.NewSession(ctx)
		require.NoError(t, err)
		run := func(source string) (Value, hm.Type) {
			t.Helper()
			snippet, err := s.Check(ctx, "", source)
			require.NoError(t, err)
			val, err := snippet.Eval(ctx)
			require.NoError(t, err)
			return val, snippet.Type
		}
		run(setup)
		val, typ := run(source)
		return Describe(ctx, val, typ, DescribeOptions{})
	}
	const decl = `let c = container.from(address: "alpine")`
	const handle = `<Container: container.from(address: …).withEnv(name: …, value: …)>`
	const hint = "\n(not evaluated; select a field such as .sync or .stdout to run it)"

	// The assignment's result: no hint.
	require.Equal(t, `Test.Container! = `+handle,
		describe(decl, `c = c.withEnv(name: "A", value: "b")`))

	// The variable read back afterwards still has it.
	require.Equal(t, `Test.Container! = `+handle+hint,
		describe(decl, `c = c.withEnv(name: "A", value: "b")
c`))

	// So does a handle selected off the assignment's result.
	require.Equal(t, `Test.Container! = <Container: container.from(address: …).withEnv(name: …, value: …).withEnv(name: …, value: …)>`+hint,
		describe(decl, `(if (true) { c = c.withEnv(name: "A", value: "b") } else { c }).withEnv(name: "B", value: "c")`))

	// And an assignment to the snippet's own local, which runs nothing.
	require.Equal(t, `Test.Container! = `+handle+hint,
		describe(`1`, decl+`
c = c.withEnv(name: "A", value: "b")`))

	// And a call whose body ends in an assignment: the snippet assigns
	// nothing.
	require.Equal(t, `Test.Container! = `+handle+hint,
		describe(`let f(c: Test.Container!): Test.Container! { c = c.withEnv(name: "A", value: "b") }`,
			`f(container.from(address: "alpine"))`))

	// List handles too.
	require.Equal(t, `GraphQL[Test.Container!]! = <[Container]: containers>`,
		describe(`let cs = containers`, `cs = containers`))

	require.Zero(t, client.count())
}

// A query is described as it is printed, without the values of its arguments,
// and forcing sends none.
func TestDescribeOperations(t *testing.T) {
	ctx, client := fakeGraphQLContext(t, true)
	m, err := LoadDir(ctx, t.TempDir(), LoadOptions{})
	require.NoError(t, err)
	defer m.Close()

	val, typ, err := m.Eval(ctx, "", `let q = GraphQL.query { container.from(address: "SECRET").stdout }
[{{q: q}}]`)
	require.NoError(t, err)
	for _, opts := range []DescribeOptions{{Width: -1}, {Width: -1, PublicOnly: true}, {Width: -1, Force: true}} {
		require.Equal(t, `[{q: GraphQL.Query[String!]!}!]! = [{{q: <Test: query Query($v0: String!) { f0: container { from(address: $v0) { stdout } } }>}}]`,
			Describe(ctx, val, typ, opts))
	}
	require.Equal(t, `[{q: GraphQL.Query[String!]!}!]! = [{{q: <Test: query…(69 chars omitted)…} }>}}]`,
		Describe(ctx, val, typ, DescribeOptions{Width: -1, MaxString: 16}))
	require.Zero(t, client.count())
}

// A mutation's object result can't be held, so an entry can't show one
// (forcing it would send the mutation again): it is refused before it runs.
func TestDescribeNeverForcesMutations(t *testing.T) {
	ctx, client := fakeGraphQLContext(t, true)
	m, err := LoadDir(ctx, t.TempDir(), LoadOptions{})
	require.NoError(t, err)
	defer m.Close()

	_, _, err = m.Eval(ctx, "", `Mutation.createContainer(name: "a")`)
	require.Error(t, err)
	require.Equal(t, PitfallHeldMutation, PitfallOf(err))
	require.Zero(t, client.count())
}

func TestDescribeLazyGraphQLList(t *testing.T) {
	ctx, client := fakeGraphQLContext(t, true)
	m, err := LoadDir(ctx, t.TempDir(), LoadOptions{})
	require.NoError(t, err)
	defer m.Close()

	val, typ, err := m.Eval(ctx, "", `containers`)
	require.NoError(t, err)
	require.Equal(t, `GraphQL[Test.Container!]! = <[Container]: containers>
(not evaluated; select fields with .{{…}} to run it)`, Describe(ctx, val, typ, DescribeOptions{}))
	require.Zero(t, client.count())

	require.Equal(t, `GraphQL[Test.Container!]! = [
  Container {stdout: "hi\n", exitCode: 0},
  Container {stdout: "hi\n", exitCode: 0},
]`, Describe(ctx, val, typ, DescribeOptions{Force: true}))
	require.Equal(t, 2, client.count())
}

func TestDescribeWithoutType(t *testing.T) {
	ctx := context.Background()
	require.Equal(t, "null", Describe(ctx, NullValue{}, nil, DescribeOptions{}))
	require.Equal(t, `[String!]! = ["a"]`, Describe(ctx, ListValue{
		Elements: []Value{StringValue{Val: "a"}},
		ElemType: hm.NonNullType{Type: StringType},
	}, nil, DescribeOptions{}))
}
