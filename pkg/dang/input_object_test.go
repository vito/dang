package dang

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// inputSchema has input objects: with required fields, nullable ones, a
// list, a Float, enums and a default.
const inputSchema = `type Query {
  users(sort: UserSort): [User!]!
}

type User {
  name: String!
}

type Mutation {
  createUser(input: CreateUserInput!): User!
  updateUser(id: ID!, input: UpdateUserInput!): User
}

input CreateUserInput {
  name: String!
  email: String!
  age: Int
  tags: [String!]
  score: Float
}

input UpdateUserInput {
  name: String
  email: String
  age: Int
  rating: Float
}

input UserSort {
  field: UserSortField!
  direction: SortDirection = ASC
}

enum UserSortField {
  NAME
  AGE
}

enum SortDirection {
  ASC
  DESC
}
`

// inputFiles are the files of a module, main, importing Test with
// inputSchema, declaring target (none if empty).
func inputFiles(target, main string) map[string]string {
	files := map[string]string{
		"dang.toml":       "[imports.Test]\nschema = \"schema.graphqls\"\n",
		"schema.graphqls": inputSchema,
		"main.dang":       main,
	}
	if target != "" {
		files["dang.toml"] = "target = \"" + target + "\"\n\n" + files["dang.toml"]
	}
	return files
}

// An input object is the same value in both backends, whether its
// constructor builds it or a record written where one is expected: a field
// left out is absent from the variables, and a field written null is sent
// as null.
func TestInputObjects(t *testing.T) {
	program := `import Test

let who = "ann"
let none: String = null

let vars[r](m: GraphQL.Mutation[r]!): String! { m.variables }

# The constructor: what isn't passed is left out, and null is sent.
pub omitted: String! { vars(GraphQL.mutation { Mutation.createUser(input: CreateUserInput(name: who, email: "e")).{{name}} }) }
pub nulled: String! { vars(GraphQL.mutation { Mutation.createUser(input: CreateUserInput(email: "e", name: who, age: null)).{{name}} }) }
pub nullable: String! { vars(GraphQL.mutation { Mutation.updateUser(id: "1", input: UpdateUserInput(email: none, rating: 2.0)).{{name}} }) }
pub qualified: String! { vars(GraphQL.mutation { Mutation.createUser(input: Test.CreateUserInput("cy", "e", tags: ["x"])).{{name}} }) }
pub empty: String! { vars(GraphQL.mutation { Mutation.updateUser(id: "1", input: UpdateUserInput).{{name}} }) }
pub held: String! {
  let make = CreateUserInput
  vars(GraphQL.mutation { Mutation.createUser(input: make(name: "dee", email: "e")).{{name}} })
}

# Enums, qualified or bare, and a field with a default left out.
pub sorted: String! { GraphQL.query { users(sort: UserSort(field: NAME)).{{name}} }.variables }
pub sortedBy: String! { GraphQL.query { users(sort: Test.UserSort(field: UserSortField.AGE, direction: DESC)).{{name}} }.variables }

# A record where an input is expected is one: its fields are the input's,
# a String! for a String, a bare null, a bare enum, the rest left out.
pub record: String! { vars(GraphQL.mutation { Mutation.updateUser(id: "1", input: {{name: who, age: null}}).{{name}} }) }
pub recordSorted: String! { GraphQL.query { users(sort: {{field: NAME, direction: DESC}}).{{name}} }.variables }
let renameInput(to: String!): UpdateUserInput! { {{name: to}} }
pub returned: String! { vars(GraphQL.mutation { Mutation.updateUser(id: "1", input: renameInput("bo")).{{name}} }) }
let typed: CreateUserInput! = {{email: "e", name: "n", tags: ["x"]}}
pub bound: String! { vars(GraphQL.mutation { Mutation.createUser(input: typed).{{name}} }) }

# Shown as the records they are.
pub shown: String! { "${toString(UpdateUserInput(email: none, rating: 2.0))} ${toString(renameInput("cy"))} ${toString(UpdateUserInput)}" }
pub shownHeld: String! {
  let make = CreateUserInput
  toString(make(name: "a", email: "b", score: 2.0))
}

# A field left out reads as null; a record and the constructor's input of
# the same fields are equal.
pub read: String! {
  let u = renameInput("a")
  "${toString(u.age)} ${toString(u.age == null)} ${toString(UpdateUserInput(name: "a").rating)}"
}
pub equal: String! {
  let u = renameInput("a")
  "${toString(u == UpdateUserInput(name: "a"))} ${toString([UpdateUserInput(name: "a")].contains(u))} ${toString(u == UpdateUserInput(name: "b"))}"
}

# An import's enum value, bound unqualified with no enum expected.
let n = NAME
pub bare: String! { "${toString(n)} ${toString(n == UserSortField.NAME)}" }
`
	want := `{"v0":{"name":"ann","email":"e"}}
{"v0":{"name":"ann","email":"e","age":null}}
{"v0":"1","v1":{"email":null,"rating":2}}
{"v0":{"name":"cy","email":"e","tags":["x"]}}
{"v0":"1","v1":{}}
{"v0":{"name":"dee","email":"e"}}
{"v0":{"field":"NAME"}}
{"v0":{"field":"AGE","direction":"DESC"}}
{"v0":"1","v1":{"name":"ann","age":null}}
{"v0":{"field":"NAME","direction":"DESC"}}
{"v0":"1","v1":{"name":"bo"}}
{"v0":{"name":"n","email":"e","tags":["x"]}}
{{email: null, rating: 2.0}} {{name: "cy"}} {{}}
{{name: "a", email: "b", score: 2.0}}
null true null
true true false
NAME true`
	exports := []string{"omitted", "nulled", "nullable", "qualified", "empty", "held", "sorted", "sortedBy", "record", "recordSorted", "returned", "bound", "shown", "shownHeld", "read", "equal", "bare"}

	ctx := context.Background()
	require.Equal(t, want, runMain(ctx, t, writeFiles(t, inputFiles("", program+printsOf(exports)))), "a script")
	require.Equal(t, want, runMain(ctx, t, writeFiles(t, inputFiles("web", program+printsOf(exports)))), "the interpreter on the web target")
	require.Equal(t, want, nodeExports(t, writeFiles(t, inputFiles("web", program)), JSOptions{}, exports...), "compiled to JS")
}

// What a record can't be where an input is expected, and an input made
// elsewhere as a record, are errors that name the field, the same from
// every command.
func TestInputObjectsRefused(t *testing.T) {
	const elsewhere = "; a record is checked as the input only where it is written as one, so write it there, or with "
	for name, tc := range map[string]struct{ src, want string }{
		"a required field left out": {
			`pub m = Mutation.createUser(input: {{name: "a"}}).{{name}}`,
			`missing field "email", which Test.CreateUserInput requires`,
		},
		"a field the input hasn't": {
			`pub m = Mutation.createUser(input: {{name: "a", email: "b", nmae: "c"}}).{{name}}`,
			`Test.CreateUserInput has no field "nmae"`,
		},
		"a field of another type": {
			`pub m = Mutation.createUser(input: {{name: 3, email: "b"}}).{{name}}`,
			`field "name": cannot use Int! as String!`,
		},
		"a nested input's field": {
			`pub q = users(sort: {{field: "NAME", direction: 1}}).{{name}}`,
			`field "direction": cannot use Int! as Test.SortDirection`,
		},
		"a record made elsewhere, of another type": {
			"let r = {{name: \"a\"}}\npub m = Mutation.updateUser(id: \"1\", input: r).{{name}}",
			`cannot use {name: String!}! as Test.UpdateUserInput!: its field "name" is String!, the input's String` + elsewhere + "UpdateUserInput(...)",
		},
		"a record made elsewhere, short a field": {
			"let r = {{name: \"a\", email: \"b\", age: null :: Int}}\npub m = Mutation.createUser(input: r).{{name}}",
			`cannot use {age: Int, email: String!, name: String!}! as Test.CreateUserInput!: it has no field "tags"` + elsewhere + "CreateUserInput(...)",
		},
	} {
		t.Run(name, func(t *testing.T) {
			verdict := checkEverywhere(t, writeFiles(t, inputFiles("web", "import Test\n\n"+tc.src+"\n")))
			require.Contains(t, verdict, "Error: "+tc.want)
		})
	}
}
