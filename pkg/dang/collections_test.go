package dang

import (
	"context"
	"io"
	"runtime"
	"testing"
	"time"
	"weak"

	"github.com/stretchr/testify/require"
	"github.com/vito/dang/v2/pkg/hm"
	"github.com/vito/dang/v2/pkg/ioctx"
)

// buildLocal infers src, which declares a type Local, in a scope of its own,
// evaluates it if it is valid, and returns that type.
func buildLocal(t *testing.T, src string) (*Type, error) {
	t.Helper()
	ctx := ioctx.StdoutToContext(context.Background(), io.Discard)
	typeScope, valueScope := BuildScopesFromImports("", nil)
	parsed, err := ParseWithRecovery("collections_test", []byte(src))
	require.NoError(t, err)
	forms := parsed.(*FileBlock).Forms
	_, inferErr := InferFormsWithPhases(ctx, forms, typeScope, hm.NewSimpleFresher())
	if inferErr == nil {
		for _, form := range forms {
			_, err := EvalNode(ctx, valueScope, form)
			require.NoError(t, err)
		}
	}
	local, found := typeScope.NamedType("Local")
	require.True(t, found)
	return local.(*Type), inferErr
}

// The generic types of the Prelude and of the builtin imports outlive every
// program, which instantiate them with types of their own: List must not keep
// the Local of a program that is gone.
func TestProcessWideGenericsRetainNoArguments(t *testing.T) {
	const uses = `
type Local {
  n: Int!

  all: [Local!]! { [self] }
}

type Box[a] {
  value: a
}

let locals: [Local!]! = [Local(1)]
let byName: Map[[Local!]!]! = ["a": locals].map { k, v => v.filter { l => l.n > 0 } }
let boxed: Box[Map[Local!]!]! = Box(["b": Local(2)])
let sorted = locals.sortBy { l => l.n }
let kind = case (byName) {
  m: Map[[Local!]!]! => m.length
}
let query: GraphQL.Query[Local!] = null
let either = if (sorted.length > 0) { [Box(Local(3))] } else { [Box("s")] }
let made = case (either) {
  b: [Box[Local!]!]! => b.length
  else => 0
}
`
	for _, tc := range []struct {
		name  string
		src   string
		fails bool
	}{
		{name: "build", src: uses},
		{name: "failed build", src: uses + "\nlet bad: [Local!]! = boxed.value\n", fails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gone []weak.Pointer[Type]
			for range 3 {
				local, err := buildLocal(t, tc.src)
				require.Equal(t, tc.fails, err != nil, "%v", err)
				gone = append(gone, weak.Make(local))
			}
			require.Eventually(t, func() bool {
				runtime.GC()
				for _, p := range gone {
					if p.Value() != nil {
						return false
					}
				}
				return true
			}, 5*time.Second, 10*time.Millisecond, "a type is still held after its program")
			for _, origin := range []*Type{ListTypeModule, MapTypeModule, GraphQLQueryType, GraphQLMutationType} {
				require.Nil(t, origin.instances, "%s interns its instances", origin.Named)
			}
		})
	}
}

// Two programs' types of one name are distinct, and so are lists of them.
func TestCollectionsOfSameNamedTypes(t *testing.T) {
	const src = "type Local { n: Int! }\nlet locals = [Local(1)]\n"
	first, err := buildLocal(t, src)
	require.NoError(t, err)
	second, err := buildLocal(t, src)
	require.NoError(t, err)

	for _, of := range []func(hm.Type) hm.Type{ListOf, MapOf} {
		require.Equal(t, of(NonNull(first)).String(), of(NonNull(second)).String())
		require.True(t, of(NonNull(first)).Eq(of(NonNull(first))))
		require.False(t, of(NonNull(first)).Eq(of(NonNull(second))))
		_, err = hm.Assignable(of(NonNull(first)), of(NonNull(first)))
		require.NoError(t, err)
		_, err = hm.Assignable(of(NonNull(first)), of(NonNull(second)))
		require.Error(t, err)
	}
}

// ListElem and MapElem tell collections apart from each other, and from a
// program's own types of the same names, whether written non-null or not.
func TestCollectionElems(t *testing.T) {
	str := NonNull(StringType)
	own := NewType("List", ObjectKind)
	own.typeParams = []hm.TypeVariable{hm.Rigid(hm.Freshen('a'))}

	for _, tc := range []struct {
		typ        hm.Type
		list, vals hm.Type
	}{
		{typ: ListOf(str), list: str},
		{typ: NonNull(ListOf(StringType)), list: StringType},
		{typ: MapOf(str), vals: str},
		{typ: NonNull(MapOf(ListOf(str))), vals: ListOf(str)},
		{typ: ListTypeModule},
		{typ: MapTypeModule},
		{typ: own.Instantiate([]hm.Type{str})},
		{typ: GraphQLListType{Type: str}},
		{typ: str},
	} {
		elem, ok := ListElem(tc.typ)
		require.Equal(t, tc.list != nil, ok, "%s", tc.typ)
		if ok {
			require.True(t, tc.list.Eq(elem), "%s holds %s", tc.typ, elem)
		}
		val, ok := MapElem(tc.typ)
		require.Equal(t, tc.vals != nil, ok, "%s", tc.typ)
		if ok {
			require.True(t, tc.vals.Eq(val), "%s holds %s", tc.typ, val)
		}
	}
}

// A collection's members complete with the types they have for what it holds. A
// method that only some have completes for those, and says what it needs where
// what the collection holds isn't known.
func TestMembersOfCollections(t *testing.T) {
	member := func(typ hm.Type, name string) string {
		for _, c := range MembersOf(typ, name) {
			if c.Label == name {
				return c.Detail
			}
		}
		return ""
	}
	strs := NonNull(ListOf(NonNull(StringType)))
	require.Contains(t, member(strs, "contains"), "element: String!")
	require.Contains(t, member(strs, "reverse"), "[String!]!")
	require.Equal(t, "(): String", member(strs, "max"))
	require.Empty(t, member(strs, "sum"))
	require.Empty(t, member(NonNull(ListOf(IntType)), "sum"))
	require.Equal(t, "(): Int!", member(NonNull(ListOf(NonNull(IntType))), "sum"))
	require.Equal(t, "(): a (on List[a: Numeric!])", member(NonNull(ListOf(TypeVar('b'))), "sum"))
	require.Contains(t, member(MapOf(strs), "with"), "value: [String!]!")
	require.Empty(t, member(MapOf(strs), "contains"))
	require.Empty(t, member(ListOf(strs), "with"))
}
