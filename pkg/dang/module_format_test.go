package dang

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/vito/dang/v2/pkg/hm"
	"github.com/vito/dang/v2/pkg/introspection"
)

func TestFormatPublicTypeShapePreservesTypeFieldOrder(t *testing.T) {
	mod := NewType("Thing", ObjectKind)
	mod.Add("zeta", hm.NewScheme(nil, hm.NonNullType{Type: StringType}))
	mod.SetVisibility("zeta", PublicVisibility)
	mod.Add("alpha", hm.NewScheme(nil, hm.NonNullType{Type: IntType}))
	mod.SetVisibility("alpha", PublicVisibility)

	require.Equal(t, "type Thing {\n  zeta: String!\n  alpha: Int!\n}", FormatPublicTypeShape(mod))
}

func TestFormatPublicTypeShapePreservesGraphQLFieldOrder(t *testing.T) {
	schema := &introspection.Schema{
		Types: introspection.Types{
			{
				Kind: introspection.TypeKindScalar,
				Name: "String",
			},
			{
				Kind: introspection.TypeKindObject,
				Name: "Thing",
				Fields: []*introspection.Field{
					{
						Name: "second",
						TypeRef: &introspection.TypeRef{
							Kind: introspection.TypeKindNonNull,
							OfType: &introspection.TypeRef{
								Kind: introspection.TypeKindScalar,
								Name: "String",
							},
						},
					},
					{
						Name: "first",
						TypeRef: &introspection.TypeRef{
							Kind: introspection.TypeKindNonNull,
							OfType: &introspection.TypeRef{
								Kind: introspection.TypeKindScalar,
								Name: "String",
							},
						},
					},
				},
			},
			{
				Kind: introspection.TypeKindObject,
				Name: "Query",
			},
		},
	}
	schema.QueryType.Name = "Query"

	env := requireTypeScopeFromSchema(t, "Test", schema)
	thing, found := env.NamedType("Thing")
	require.True(t, found)
	thingMod, ok := thing.(*Type)
	require.True(t, ok)

	require.Equal(t, "type Thing {\n  second: String!\n  first: String!\n}", FormatPublicTypeShape(thingMod))
}

func TestFormatPublicTypeShapeShowsBlockFields(t *testing.T) {
	typeScope, valueScope := BuildScopesFromImports("", nil)
	runProgram(t, typeScope, valueScope, `type Handler[m] {
  event: String!
  &decode(e: String!, n: Int! = 1): m
  &fail(why: String!): m = null
  let &secret: m = null
  run(e: String!): m { decode(e) }
}`)
	handler, ok := typeScope.NamedType("Handler")
	require.True(t, ok)
	require.Equal(t, `type Handler[+m] {
  event: String!
  &decode(e: String!, n: Int): m
  &fail(why: String!): m = null
  run(e: String!): m
}`, FormatPublicTypeShape(handler.(*Type)))
}
