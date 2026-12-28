package dang

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/vito/dang/v2/pkg/hm"
)

const instancePets = `
interface Container[a] {
  item: a
}

type Box[a] implements Container[a] {
  item: a

  filled(x: a): Box[a]! { self.item = x; self }
}

type Words implements Container[String!] {
  item: String!
}
`

// hostBox is a Box a host built, which doesn't say what it was made as.
func hostBox(t *testing.T, scope ValueScope, item Value) *Object {
	t.Helper()
	ctor, found, err := scope.Lookup(t.Context(), "Box")
	require.NoError(t, err)
	require.True(t, found)
	obj := NewObject(ctor.(*ConstructorFunction).ObjectType)
	obj.Bind("item", item, PublicVisibility)
	return obj
}

// A value that doesn't say which instance it was made as is of none an arm has
// to ask for, whatever it holds. Where the arms cover the operand, it goes to
// the only one that could be for it, and to none if there are several.
func TestPatternsOnHostMadeInstances(t *testing.T) {
	for _, tc := range []struct {
		name, src string
		want      string
		fails     string
	}{
		{
			name: "else",
			src: `
let b: Box[Int]! = Box(1)
case (b) {
  n: Box[Int!]! => "Int!"
  else => "else"
}
`,
			want: "else",
		},
		{
			name: "later arm by origin",
			src: `
let b: Box[Int]! = Box(1)
case (b) {
  n: Box[Int!]! => "Int!"
  n: Box[Int]! => "Int"
}
`,
			want: "Int",
		},
		{
			name: "only arm",
			src: `
let b = if (true) { Box(1) } else { Words("s") }
case (b) {
  n: Container[Int!]! => "Int!"
  w: Words! => "words"
}
`,
			want: "Int!",
		},
		{
			name: "several arms",
			src: `
let b = if (true) { Box(1) } else { Box("s") }
case (b) {
  n: Box[Int!]! => "Int!"
  s: Box[String!]! => "String!"
}
`,
			fails: "Box",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, scope, node := prepareScopeChainProgram(t, instancePets+tc.src)

			// One made in Dang says, for contrast.
			_, err := EvalNode(ctx, scope, node)
			require.NoError(t, err)

			scope.Bind("b", hostBox(t, scope, IntValue{Val: 1}), PrivateVisibility)
			got, err := EvalNode(ctx, scope, node)
			if tc.fails != "" {
				require.ErrorContains(t, err, tc.fails)
				return
			}
			require.NoError(t, err)
			require.Equal(t, StringValue{Val: tc.want}, got)
		})
	}
}

// A host says what the value it builds is by giving the instance for its type.
func TestHostMadeInstanceOfAType(t *testing.T) {
	ctx, scope, node := prepareScopeChainProgram(t, instancePets+`
let b: Box[Int]! = Box(1)
[
  case (b) {
    n: Box[Int!]! => "Int!"
    n: Box[Int]! => "Int"
    else => "neither"
  },
  case (b.filled(null)) {
    n: Box[Int!]! => "Int!"
    else => "Int"
  },
]
`)
	generic := hostBox(t, scope, NullValue{}).Mod.(*Type)
	for _, tc := range []struct {
		arg  hm.Type
		want string
	}{
		{arg: NonNull(IntType), want: "Int!"},
		{arg: IntType, want: "Int"},
	} {
		obj := NewObject(generic.Instantiate([]hm.Type{tc.arg}))
		require.Same(t, generic, obj.Mod)
		obj.Bind("item", IntValue{Val: 1}, PublicVisibility)
		ctor, _, err := scope.Lookup(ctx, "Box")
		require.NoError(t, err)
		body := CreateOverlayValueScope(obj, ctor.(*ConstructorFunction).Closure)
		body.EnterSelf(obj)
		_, err = EvaluateFormsWithPhases(ctx, ctor.(*ConstructorFunction).ObjectBodyForms, body)
		require.NoError(t, err)
		scope.Bind("b", obj, PrivateVisibility)

		got, err := EvalNode(ctx, scope, node)
		require.NoError(t, err)
		require.True(t, valuesEqual(obj, hostBox(t, scope, IntValue{Val: 1})))
		require.Equal(t, []Value{StringValue{Val: tc.want}, StringValue{Val: "Int"}}, got.(ListValue).Elements)
	}
}

// One that doesn't say which instance it is says no more for a method having
// written its own fields, where an interface shows the method a wider type than
// the host meant.
func TestHostMadeInstanceWritingItself(t *testing.T) {
	ctx, scope, node := prepareScopeChainProgram(t, `
interface Source[+a] {
  next: Source[a]!
}

type Box[=a] implements Source[a] {
  item: a
  turns: Int! = 0

  next: Source[a]! { turns += 1; self }
}

let b: Source[Int]! = Box(1)
case (b.next) {
  n: Box[Int]! => "Int"
  else => "else"
}
`)
	got, err := EvalNode(ctx, scope, node)
	require.NoError(t, err)
	require.Equal(t, StringValue{Val: "Int"}, got)

	ctor, _, err := scope.Lookup(ctx, "Box")
	require.NoError(t, err)
	obj := hostBox(t, scope, IntValue{Val: 1})
	body := CreateOverlayValueScope(obj, ctor.(*ConstructorFunction).Closure)
	body.EnterSelf(obj)
	_, err = EvaluateFormsWithPhases(ctx, ctor.(*ConstructorFunction).ObjectBodyForms, body)
	require.NoError(t, err)
	scope.Bind("b", obj, PrivateVisibility)
	got, err = EvalNode(ctx, scope, node)
	require.NoError(t, err)
	require.Equal(t, StringValue{Val: "else"}, got)
}

// What a value was made as shows in nothing but matching.
func TestInstanceIsNoPartOfTheValue(t *testing.T) {
	ctx, scope, node := prepareScopeChainProgram(t, instancePets+`
let wide: Box[Int]! = Box(1)
[Box(1), wide]
`)
	val, err := EvalNode(ctx, scope, node)
	require.NoError(t, err)
	boxes := val.(ListValue).Elements
	narrow, wide := boxes[0].(*Object), boxes[1].(*Object)
	require.Equal(t, "Box[Int!]", narrow.inst.String())
	require.Equal(t, "Box[Int]", wide.inst.String())

	host := hostBox(t, scope, IntValue{Val: 1})
	for _, other := range []*Object{wide, host} {
		require.True(t, valuesEqual(narrow, other))
		require.Equal(t, narrow.Type(), other.Type())
		require.Equal(t, narrow.String(), other.String())
	}
}

// Running code makes no more instances of its types than there are types for
// them to be of.
func TestRunningKeepsInstancesShared(t *testing.T) {
	ctx, scope, node := prepareScopeChainProgram(t, instancePets+`
refill[a](b: Box[a]!, x: a): Box[a]! {
  b.item = x
  b.filled(x)
}

{{
  n: refill(Box(1), 2),
  nested: refill(Box([Box(1)]), []),
  open: refill(Box(null), "s"),
}}
`)
	ctor, _, err := scope.Lookup(ctx, "Box")
	require.NoError(t, err)
	count := func() int {
		n := 0
		for _, insts := range ctor.(*ConstructorFunction).ObjectType.instances.byKey {
			n += len(insts)
		}
		return n
	}
	_, err = EvalNode(ctx, scope, node)
	require.NoError(t, err)
	after := count()
	for range 20 {
		_, err = EvalNode(ctx, scope, node)
		require.NoError(t, err)
	}
	require.Equal(t, after, count())
}
