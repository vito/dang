package dang

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// embedderCall calls a method on an object rebuilt from its stored fields, as
// Dagger's SDK does for each function call: bind the fields, evaluate the
// type's body in the scope of its file, then select the method.
func embedderCall(t *testing.T, ctx context.Context, env ValueScope, typeName string, fields map[string]Value, method string) Value {
	t.Helper()
	val, found := requireEvalGet(t, env, typeName)
	require.True(t, found)
	ctor := val.(*ConstructorFunction)

	obj := NewObject(ctor.ObjectType)
	for name, v := range fields {
		obj.Bind(name, v, PrivateVisibility)
	}
	body := CreateOverlayValueScope(obj, ctor.Closure)
	body.EnterSelf(obj)
	_, err := EvaluateFormsWithPhases(ctx, ctor.ObjectBodyForms, body)
	require.NoError(t, err)

	fn, err := (&Select{Receiver: &ValueNode{Val: obj}, Field: &Symbol{Name: method}}).Eval(ctx, body)
	require.NoError(t, err)
	result, err := (&FunCall{Fun: &ValueNode{Val: fn}}).Eval(ctx, body)
	require.NoError(t, err)
	return result
}

// publicFields lists the public members of a type's body, as Dagger's SDK does
// to register a type's functions.
func publicFields(ctor *ConstructorFunction) []string {
	var names []string
	for _, form := range ctor.ObjectBodyForms {
		if field, ok := form.(*FieldDecl); ok && field.Visibility >= PublicVisibility {
			names = append(names, field.Name.Name)
		}
	}
	return names
}

// An embedder that reads a type's ObjectBodyForms has its extensions' members
// too: moving a method to another file changes nothing for it.
func TestExtensionsForEmbedders(t *testing.T) {
	// The extensions come before the types in file order, and after.
	for _, extensions := range []string{"a_more.dang", "z_more.dang"} {
		t.Run(extensions, func(t *testing.T) {
			ctx := context.Background()
			dir := writeFiles(t, map[string]string{
				"dang.toml":    "[imports.Lib]\npath = \"./lib\"\n",
				"lib/lib.dang": "greet(name: String!): String! { \"Hi, \" + name }\n",
				"main.dang": `
type Mod {
  let name: String!

  hello: String! { greeting + mark }

  let mark: String! = "!"
}

type Bag[a] {
  let items: [a]!
}

extend type Bag[a] {
  count: Int! { items.length }
}
`,
				extensions: `
import Lib

extend type Mod {
  greeting: String! { Lib.greet(name) }

  excited: String! { hello + mark }

  let secret: String! { name }
}

extend type Bag[a: Numeric!] {
  sum: a { items.sum }

  average: a { sum / items.length }
}
`,
			})

			t.Run("types", func(t *testing.T) {
				env, err := DeclareDir(ctx, dir, false)
				require.NoError(t, err)
				val, _ := requireEvalGet(t, env, "Mod")
				mod := val.(*ConstructorFunction)
				names := publicFields(mod)
				require.Equal(t, []string{"hello", "greeting", "excited"}, names)
				for _, name := range names {
					_, found := mod.ObjectType.LocalSchemeOf(name)
					require.True(t, found, name)
				}

				// What only some bags have isn't listed as every bag's.
				val, _ = requireEvalGet(t, env, "Bag")
				bag := val.(*ConstructorFunction)
				require.Equal(t, []string{"count"}, publicFields(bag))

				// The arguments of a member's directives are read in its file.
				for name, imports := range map[string]bool{"hello": false, "greeting": true} {
					_, found := requireEvalGet(t, mod.MemberScope(name), "Lib")
					require.Equal(t, imports, found, name)
				}
				_, found := requireEvalGet(t, bag.MemberScope("sum"), "Lib")
				require.True(t, found)
			})

			t.Run("calls", func(t *testing.T) {
				env, err := RunDir(ctx, dir, false)
				require.NoError(t, err)
				ann := map[string]Value{"name": StringValue{Val: "Ann"}}
				for method, want := range map[string]string{
					"hello":    "Hi, Ann!",
					"greeting": "Hi, Ann",
					"excited":  "Hi, Ann!!",
				} {
					require.Equal(t, StringValue{Val: want}, embedderCall(t, ctx, env, "Mod", ann, method), method)
				}

				bag := map[string]Value{"items": ListValue{
					Elements: []Value{IntValue{Val: 2}, IntValue{Val: 4}},
					ElemType: NonNull(IntType),
				}}
				require.Equal(t, IntValue{Val: 2}, embedderCall(t, ctx, env, "Bag", bag, "count"))
				require.Equal(t, IntValue{Val: 3}, embedderCall(t, ctx, env, "Bag", bag, "average"))
			})
		})
	}
}
