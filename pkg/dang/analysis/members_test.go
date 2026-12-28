package analysis_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/vito/dang/v2/pkg/dang"
	"github.com/vito/dang/v2/pkg/dang/analysis"
)

// testScope analyzes main.dang (importing the test GraphQL schema as Test)
// and returns the scope its top level sees.
func testScope(t *testing.T, source string) dang.TypeScope {
	t.Helper()
	schema, err := dang.SchemaFromSDLFile(filepath.Join("..", "..", "..", "tests", "gqlserver", "schema.graphqls"))
	require.NoError(t, err)
	a, err := analysis.Analyze(context.Background(), mapFS(map[string]string{"main.dang": source}), ".", analysis.Options{
		ImportConfigs: []dang.ImportConfig{{Name: "Test", Schema: schema}},
	})
	require.NoError(t, err)
	require.Empty(t, a.Diagnostics())
	return a.FileScope("main.dang")
}

const membersSource = `import Test

"""
A person.
"""
type Person {
  """
  The person's name.
  """
  name: String!

  let secret: String! = "shh"

  """
  Greets someone.
  """
  greet(greeting: String! = "hi"): String! {
    greeting + ", " + name
  }

  self {
    """
    Nobody in particular.
    """
    nobody: Person! { Person(name: "nobody") }
  }
}

"""
Adds two numbers.
"""
pub add(x: Int!, y: Int!): Int! { x + y }

let helper = 1

pub people = [Person(name: "a")]
`

func member(t *testing.T, list *analysis.MemberList, name string) analysis.Member {
	t.Helper()
	for _, m := range list.Members {
		if m.Name == name {
			return m
		}
	}
	t.Fatalf("no member %q in %s", name, names(list.Members))
	return analysis.Member{}
}

func names(members []analysis.Member) []string {
	var ns []string
	for _, m := range members {
		ns = append(ns, m.Name)
	}
	return ns
}

func TestMembersOfAString(t *testing.T) {
	ctx := context.Background()
	scope := testScope(t, membersSource)

	list, err := analysis.Members(ctx, scope, `"a,b"`)
	require.NoError(t, err)
	require.Equal(t, "String!", list.Type)

	split := member(t, list, "split")
	require.Equal(t, analysis.KindFunction, split.Kind)
	require.Equal(t, "String", split.Receiver)
	require.True(t, split.Builtin)
	require.NotEmpty(t, split.Doc)
	require.Equal(t, `"a,b,c".split(",")`, split.Example)
	require.Equal(t, "String.split", split.Qualified())
}

func TestMembersOfAList(t *testing.T) {
	ctx := context.Background()
	scope := testScope(t, membersSource)

	list, err := analysis.Members(ctx, scope, `["a"]`)
	require.NoError(t, err)
	require.Equal(t, "[String!]!", list.Type)

	reduce := member(t, list, "reduce")
	require.Equal(t, "List", reduce.Receiver)
	require.Equal(t, "reduce(initial: b) { acc: b, item: a => b }: b", reduce.Signature())
	require.Equal(t, `[1, 2, 3, 4].reduce(0) { acc, x => acc + x }`, reduce.Example)

	dropFirst := member(t, list, "dropFirst")
	require.Equal(t, "dropFirst(count: Int = 1): [a]!", dropFirst.Signature())
	require.Empty(t, dropFirst.TypeParams, "unbounded variables need no list")

	sum := member(t, list, "sum")
	require.Empty(t, sum.TypeParams)
	require.Equal(t, "List[a: Numeric!]", sum.Requires)
	require.Equal(t, "sum: a", sum.Signature())
	require.Equal(t, "List[a: Numeric!].sum: a", sum.QualifiedSignature())
	require.Equal(t, "(): a", sum.Detail())

	sort := member(t, list, "sort")
	require.Equal(t, "List[a: Ordered!].sort(descending: Boolean = false): [a]!", sort.QualifiedSignature())

	sortBy := member(t, list, "sortBy")
	require.Equal(t, "sortBy[a, k: Ordered](descending: Boolean = false) { item: a => k! }: [a]!", sortBy.Signature())

	_, err = analysis.Doc(ctx, scope, "List.nope")
	require.ErrorContains(t, err, `no member "nope"`)

	// The same members, by the type's name.
	byName, err := analysis.Members(ctx, scope, "List")
	require.NoError(t, err)
	require.Equal(t, names(list.Members), names(byName.Members))
}

func TestMembersOfAMap(t *testing.T) {
	ctx := context.Background()
	scope := testScope(t, membersSource)

	list, err := analysis.Members(ctx, scope, `["a": 1]`)
	require.NoError(t, err)
	require.Equal(t, "Map[Int!]!", list.Type)
	keys := member(t, list, "keys")
	require.Equal(t, "Map", keys.Receiver)
	require.True(t, keys.Builtin)
	require.NotEmpty(t, keys.Doc)

	byName, err := analysis.Members(ctx, scope, "Map")
	require.NoError(t, err)
	require.Equal(t, names(list.Members), names(byName.Members))
}

func TestMembersOfAUserType(t *testing.T) {
	ctx := context.Background()
	scope := testScope(t, membersSource)

	list, err := analysis.Members(ctx, scope, `Person(name: "a")`)
	require.NoError(t, err)
	require.Equal(t, "Person!", list.Type)
	require.Equal(t, []string{"greet", "name"}, names(list.Members), "private members are left out")

	greet := member(t, list, "greet")
	require.Equal(t, analysis.KindFunction, greet.Kind)
	require.Equal(t, "Greets someone.", greet.Doc)
	// An argument with a default is optional, so its type is nullable.
	require.Equal(t, "greet(greeting: String): String!", greet.Signature())

	name := member(t, list, "name")
	require.Equal(t, analysis.KindValue, name.Kind)
	require.Equal(t, "name: String!", name.Signature())
	require.Equal(t, "The person's name.", name.Doc)

	// By the type's name.
	byName, err := analysis.Members(ctx, scope, "Person")
	require.NoError(t, err)
	require.Equal(t, "Person", byName.Type)
	require.Contains(t, names(byName.Members), "greet")

	// A list of them has list methods; its elements, Person's.
	people, err := analysis.Members(ctx, scope, "people")
	require.NoError(t, err)
	require.Contains(t, names(people.Members), "map")
}

func TestMembersOfASchemaType(t *testing.T) {
	ctx := context.Background()
	scope := testScope(t, membersSource)

	list, err := analysis.Members(ctx, scope, "Test.serverInfo")
	require.NoError(t, err)
	require.Equal(t, "Test.ServerInfo!", list.Type)
	version := member(t, list, "version")
	require.Equal(t, "Test.ServerInfo", version.Receiver)
	require.Equal(t, analysis.KindFunction, version.Kind)

	byName, err := analysis.Members(ctx, scope, "Test.ServerInfo")
	require.NoError(t, err)
	require.Equal(t, names(list.Members), names(byName.Members))

	doc, err := analysis.Doc(ctx, scope, "Test.ServerInfo.version")
	require.NoError(t, err)
	require.Equal(t, "version", doc.Name)

	// The import's namespace lists its fields and types.
	ns, err := analysis.Members(ctx, scope, "Test")
	require.NoError(t, err)
	require.Contains(t, names(ns.Members), "serverInfo")
	require.Contains(t, names(ns.Members), "ServerInfo")
}

func TestMembersOfTheScope(t *testing.T) {
	ctx := context.Background()
	scope := testScope(t, membersSource)

	list, err := analysis.Members(ctx, scope, "")
	require.NoError(t, err)
	require.Empty(t, list.Type)

	add := member(t, list, "add")
	require.Equal(t, analysis.KindFunction, add.Kind)
	require.Equal(t, "Adds two numbers.", add.Doc)
	require.False(t, add.Builtin)

	helper := member(t, list, "helper")
	require.Equal(t, analysis.KindValue, helper.Kind, "the scope's private declarations are listed")

	// A type's name is bound to its constructor, which leads to the type.
	person := member(t, list, "Person")
	require.Equal(t, analysis.KindFunction, person.Kind)
	require.NotNil(t, person.Scope)
	require.Equal(t, "Person", person.Scope.Name())

	test := member(t, list, "Test")
	require.Equal(t, analysis.KindType, test.Kind)
	require.NotNil(t, test.Scope)

	printFn := member(t, list, "print")
	require.True(t, printFn.Builtin)
	require.Equal(t, `print("hello, world")`, printFn.Example)

	toJSON := member(t, list, "toJSON")
	require.NotEmpty(t, toJSON.Deprecated)
	require.Equal(t, "JSON.encode", toJSON.Replacement)

	for _, m := range list.Members {
		require.False(t, dang.IsInternalName(m.Name), "internal name %s listed", m.Name)
	}
}

func TestMembersOfThePreludeDecodedType(t *testing.T) {
	ctx := context.Background()
	scope := testScope(t, membersSource)

	// Decoded is a Prelude type that is not a module, so no NamedTypes
	// lists it; the scope's members and lookups still do.
	list, err := analysis.Members(ctx, scope, "")
	require.NoError(t, err)
	decoded := member(t, list, "Decoded")
	require.Equal(t, analysis.KindType, decoded.Kind)
	require.True(t, decoded.TypeOnly)
	require.NotEmpty(t, decoded.Doc)

	looked, ok := analysis.Lookup(scope, "Decoded")
	require.True(t, ok)
	require.Equal(t, "Decoded", looked.Type)

	byName, err := analysis.Members(ctx, scope, "Decoded")
	require.NoError(t, err)
	require.Equal(t, "Decoded", byName.Type)
	require.Empty(t, byName.Members, "decoded data is read at a type first")

	// An import's namespace holds only what its schema defines.
	_, err = analysis.Doc(ctx, scope, "Test.Decoded")
	require.Error(t, err)
}

func TestDeclarationShadowsPreludeDecodedType(t *testing.T) {
	scope := testScope(t, `type Decoded { raw: String! }`)

	looked, ok := analysis.Lookup(scope, "Decoded")
	require.True(t, ok)
	require.NotNil(t, looked.Scope, "the declared type, not the Prelude's")
}

func TestPreludeDecodedTypeBesideShadowedPreludeTypes(t *testing.T) {
	// A module declaring its own Error still sees the Prelude's Decoded.
	scope := testScope(t, `type Error { id: String! = "x" }

pub keep(d: Decoded!): Decoded! { d }
`)

	looked, ok := analysis.Lookup(scope, "Decoded")
	require.True(t, ok)
	require.Equal(t, "Decoded", looked.Type)
}

func TestDocOfStatics(t *testing.T) {
	ctx := context.Background()
	scope := testScope(t, membersSource)

	// JSON is a scalar whose name holds its statics, like Regexp: encode is
	// one, documented by its builtin definition.
	encode, err := analysis.Doc(ctx, scope, "JSON.encode")
	require.NoError(t, err)
	require.True(t, encode.Builtin)
	require.True(t, encode.Static)
	require.NotEmpty(t, encode.Doc, "a builtin's docs come from its definition")
	require.NotEmpty(t, encode.Example)

	// Random is a namespace: int is its member.
	random, err := analysis.Doc(ctx, scope, "Random.int")
	require.NoError(t, err)
	require.NotEmpty(t, random.Doc)
	require.False(t, random.Static)

	escape, err := analysis.Doc(ctx, scope, "Regexp.escape")
	require.NoError(t, err)
	require.True(t, escape.Static)
	require.NotEmpty(t, escape.Doc)

	// A self { } block's statics, though the type's name is bound to its
	// constructor.
	nobody, err := analysis.Doc(ctx, scope, "Person.nobody")
	require.NoError(t, err)
	require.True(t, nobody.Static)
	require.Equal(t, "Nobody in particular.", nobody.Doc)
	require.Equal(t, "Person.nobody", analysis.Search(scope, "nobody", 1)[0].Qualified())
}

func TestDocOfDeclarations(t *testing.T) {
	ctx := context.Background()
	scope := testScope(t, membersSource)

	add, err := analysis.Doc(ctx, scope, "add")
	require.NoError(t, err)
	require.Equal(t, "add(x: Int!, y: Int!): Int!", add.Signature())

	person, err := analysis.Doc(ctx, scope, "Person")
	require.NoError(t, err)
	require.Equal(t, "A person.", person.Doc)

	greet, err := analysis.Doc(ctx, scope, "Person.greet")
	require.NoError(t, err)
	require.Equal(t, "Person", greet.Receiver)

	_, err = analysis.Doc(ctx, scope, "nope")
	require.ErrorContains(t, err, `"nope" not found`)

	_, err = analysis.Doc(ctx, scope, "nope.x")
	require.ErrorContains(t, err, `"nope" not found`)
}

func TestSearch(t *testing.T) {
	scope := testScope(t, membersSource)

	results := analysis.Search(scope, "base64", 5)
	require.NotEmpty(t, results)
	require.Equal(t, "String", results[0].Receiver)
	require.Contains(t, results[0].Name, "Base64")

	results = analysis.Search(scope, "accumulator", 10)
	require.Contains(t, qualified(results), "List.reduce")

	results = analysis.Search(scope, "greets someone", 10)
	require.Equal(t, []string{"Person.greet"}, qualified(results))

	// Imported types are qualified by their shortest name: the file imports
	// Test's names unqualified too.
	results = analysis.Search(scope, "version", 10)
	require.Contains(t, qualified(results), "ServerInfo.version")

	// A member reachable by several names is found once, by the shortest.
	results = analysis.Search(scope, "featured", 10)
	require.Contains(t, qualified(results), "featured")
	require.NotContains(t, qualified(results), "Query.featured")
	require.NotContains(t, qualified(results), "Test.featured")

	require.Len(t, analysis.Search(scope, "a", 3), 3)
}

func qualified(members []analysis.Member) []string {
	var qs []string
	for _, m := range members {
		qs = append(qs, m.Qualified())
	}
	return qs
}

func TestMembersSerialize(t *testing.T) {
	ctx := context.Background()
	scope := testScope(t, membersSource)

	reduce, err := analysis.Doc(ctx, scope, "List.reduce")
	require.NoError(t, err)
	out, err := json.Marshal(reduce)
	require.NoError(t, err)
	require.JSONEq(t, `{
		"name": "reduce",
		"receiver": "List",
		"kind": "function",
		"builtin": true,
		"args": [{"name": "initial", "type": "b"}],
		"block": {"args": [{"name": "acc", "type": "b"}, {"name": "item", "type": "a"}], "type": "b"},
		"type": "b",
		"doc": "reduces the list to a single value using an accumulator function",
		"example": "[1, 2, 3, 4].reduce(0) { acc, x => acc + x }"
	}`, string(out))

	sum, err := analysis.Doc(ctx, scope, "List.sum")
	require.NoError(t, err)
	out, err = json.Marshal(sum)
	require.NoError(t, err)
	var fields map[string]any
	require.NoError(t, json.Unmarshal(out, &fields))
	require.Equal(t, "List[a: Numeric!]", fields["requires"])
	require.Equal(t, "a", fields["type"])
}

func TestMembersShowDeclaredBounds(t *testing.T) {
	ctx := context.Background()
	scope := testScope(t, membersSource+`
pub larger[k: Ordered](x: k!, y: k!): k! {
  if (x < y) { y } else { x }
}
`)

	larger, err := analysis.Doc(ctx, scope, "larger")
	require.NoError(t, err)
	require.Equal(t, "[k: Ordered]", larger.TypeParams)
	require.Equal(t, "larger[k: Ordered](x: k!, y: k!): k!", larger.Signature())

	// An expression's type shows the bounds it leaves open.
	list, err := analysis.Members(ctx, scope, "[].sum")
	require.NoError(t, err)
	require.Contains(t, list.Type, "Numeric")

	// So does one whose bounded variables are in a record's fields.
	list, err = analysis.Members(ctx, scope, "[{{s: [].sum, o: [].sort}}]")
	require.NoError(t, err)
	require.Contains(t, list.Type, "Numeric")
	require.Contains(t, list.Type, "Ordered")
}

func TestMembersShowOptionalBlock(t *testing.T) {
	ctx := context.Background()
	scope := testScope(t, membersSource+`
pub twice(n: Int!, &f(x: Int!): Int! = { x => x * 2 }): Int! { f(n) }
`)

	twice, err := analysis.Doc(ctx, scope, "twice")
	require.NoError(t, err)
	require.True(t, twice.Block.Optional)
	require.Equal(t, "twice(n: Int!) { x: Int! => Int! } = …: Int!", twice.Signature())
	require.Equal(t, "(n: Int!, &block: (x: Int!): Int! = …): Int!", twice.Detail())
}

func TestMembersShowNamedBlockParams(t *testing.T) {
	ctx := context.Background()
	scope := testScope(t, membersSource+`
pub field(label: String!, &onChange(value: String!): String! = null, &check(v: Int!): Boolean!, &render: String! = { label }): String! { render }
`)

	field, err := analysis.Doc(ctx, scope, "field")
	require.NoError(t, err)
	require.Len(t, field.Args, 3)
	require.NotNil(t, field.Args[1].Block)
	require.True(t, field.Args[1].Block.Optional)
	require.False(t, field.Args[2].Block.Optional)
	require.Equal(t, "field(label: String!, &onChange(value: String!): String! = …, &check(v: Int!): Boolean!) { => String! } = …: String!", field.Signature())
}

func TestMembersShowInterfaceHeaderBounds(t *testing.T) {
	ctx := context.Background()
	scope := testScope(t, membersSource+`
interface Ranker {
  best[a: Ordered](x: a!, y: a!): a!
  rankBy[a, k: Ordered](xs: [a!]!, &key(item: a!): k!): [a!]!
}
`)

	best, err := analysis.Doc(ctx, scope, "Ranker.best")
	require.NoError(t, err)
	require.Equal(t, "[a: Ordered]", best.TypeParams)
	require.Equal(t, "best[a: Ordered](x: a!, y: a!): a!", best.Signature())

	rankBy, err := analysis.Doc(ctx, scope, "Ranker.rankBy")
	require.NoError(t, err)
	require.Equal(t, "[a, k: Ordered]", rankBy.TypeParams)
	require.Equal(t, "[a, k: Ordered](xs: [a!]!, &block: (item: a!): k!): [a!]!", rankBy.Detail())
}

func TestMembersShowBlockFields(t *testing.T) {
	ctx := context.Background()
	scope := testScope(t, membersSource+`
type Handler[m] {
  """Reads the message."""
  &decode(e: String!): m
  &fail(why: String!): m = null
  &idle: Int! = { 0 }

  run(e: String!): m { decode(e) }
}

pub handler: Handler[Int!]! = Handler(decode: { e => e.length })
`)

	decode, err := analysis.Doc(ctx, scope, "handler.decode")
	require.NoError(t, err)
	require.Equal(t, analysis.KindFunction, decode.Kind)
	require.Equal(t, "&decode(e: String!): Int!", decode.Signature())
	require.Equal(t, "Reads the message.", decode.Doc)

	fail, err := analysis.Doc(ctx, scope, "handler.fail")
	require.NoError(t, err)
	require.Equal(t, "&fail(why: String!): Int! = null", fail.Signature())

	idle, err := analysis.Doc(ctx, scope, "handler.idle")
	require.NoError(t, err)
	require.Equal(t, "&idle: Int!", idle.Signature())

	// A method is not one.
	run, err := analysis.Doc(ctx, scope, "handler.run")
	require.NoError(t, err)
	require.Nil(t, run.Callback)
	require.Equal(t, "run(e: String!): Int!", run.Signature())

	// The constructor takes them as blocks, the last one trailing.
	ctor, err := analysis.Doc(ctx, scope, "Handler")
	require.NoError(t, err)
	require.Equal(t, "Handler(&decode(e: String!): m, &fail(why: String!): m = …) { => Int! } = …: Handler[m]!", ctor.Signature())
}
