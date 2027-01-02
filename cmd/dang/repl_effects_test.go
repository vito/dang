package main

import (
	"context"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/vito/dang/v2/pkg/dang"
	"github.com/vito/dang/v2/pkg/hm"
)

// testReplSession drives entries through the REPL's inference and evaluation path
// against one persistent pair of scopes, like successive prompts.
type testReplSession struct {
	t          *testing.T
	typeScope  dang.TypeScope
	valueScope dang.ValueScope
}

func newTestReplSession(t *testing.T) *testReplSession {
	typeScope, valueScope := dang.BuildScopesFromImports("", nil)
	return &testReplSession{t: t, typeScope: typeScope, valueScope: valueScope}
}

// enter runs one entry, returning the last value or the type error.
func (s *testReplSession) enter(input string) (dang.Value, error) {
	s.t.Helper()
	parsed, err := dang.ParseWithRecovery("repl", []byte(input))
	require.NoError(s.t, err)
	forms := parsed.(*dang.FileBlock).Forms
	if _, err := inferReplForms(context.Background(), forms, s.typeScope, hm.NewSimpleFresher()); err != nil {
		return nil, err
	}
	var last dang.Value
	for _, node := range forms {
		last, err = dang.EvalNode(context.Background(), s.valueScope, node)
		require.NoError(s.t, err)
	}
	return last, nil
}

func TestReplReassignsTopLevelBindings(t *testing.T) {
	s := newTestReplSession(t)
	_, err := s.enter("let total = 0")
	require.NoError(t, err)
	_, err = s.enter("total = 5")
	require.NoError(t, err)
	_, err = s.enter("[1, 2].each { x => total += x }")
	require.NoError(t, err)
	v, err := s.enter("total")
	require.NoError(t, err)
	require.Equal(t, "8", dang.Repr(v))
}

// The REPL shows every form of an entry, so a command written at the
// prompt is shown, not dropped; one a block drops is refused as anywhere.
func TestReplShowsCommands(t *testing.T) {
	s := newTestReplSession(t)
	_, err := s.enter("import Web")
	require.NoError(t, err)
	v, err := s.enter("saveItem(\"k\", \"a\").discard\nsaveItem(\"k\", \"b\").discard")
	require.NoError(t, err)
	require.Contains(t, dang.Repr(v), "save")
	_, err = s.enter("[1].each { x => saveItem(\"k\", \"c\").discard }")
	require.ErrorContains(t, err, "this command is never performed: its value is dropped here")
}

func TestReplRejectsFunctionWritesToSessionBindings(t *testing.T) {
	s := newTestReplSession(t)
	_, err := s.enter("let count = 0")
	require.NoError(t, err)
	_, err = s.enter("bump: Int! { count += 1; count }")
	require.ErrorContains(t, err, "cannot assign to `count`: top-level bindings are immutable")
}

func TestReplChecksFieldPurity(t *testing.T) {
	s := newTestReplSession(t)
	_, err := s.enter("both(&block(x: Int!): Int!): Int! { let r = {{a: block(1), b: block(2)}}; r.a + r.b }")
	require.NoError(t, err)

	// The requirement inferred in an earlier entry is checked at a later
	// entry's call site.
	_, err = s.enter("run: Int! { let n = 0; both { x => n += x; n } }")
	require.ErrorContains(t, err, "`both` calls `block` inside {{ }}")

	v, err := s.enter("both { x => x * 10 }")
	require.NoError(t, err)
	require.Equal(t, "30", dang.Repr(v))

	_, err = s.enter("run2: Int! { let n = 0; {{a: if (true) { n += 1; n } else { 0 }}}.a }")
	require.ErrorContains(t, err, "{{ }} fields run concurrently; this assignment writes `n`")
}

// A block parameter taking a block may be passed a function that keeps it, so
// the block must be able to stand on its own.
func TestReplChecksBlockParameterBlocks(t *testing.T) {
	s := newTestReplSession(t)
	_, err := s.enter("type Log { msg: String! }\nrun(&f: Int!): Int! { f + f }")
	require.NoError(t, err)

	_, err = s.enter("loud(&g(&h: Int!): Int!): Int! emits Log! { g { emit Log(\"a\"); 1 } }")
	require.ErrorContains(t, err, "`g` is a block parameter, which may keep what it's passed, so this block may run outside any handler here")

	_, err = s.enter("count(&g(&h: Int!): Int!): Int! { let n = 0; g { n += 1; n } }")
	require.ErrorContains(t, err, "`g` is a block parameter, which may keep what it's passed, so this block must not write outer state, but it writes `n`")

	_, err = s.enter("twice(&g(&h: Int!): Int!): Int! { let n = 2; g { n } }")
	require.NoError(t, err)
	v, err := s.enter("twice(g: &run)")
	require.NoError(t, err)
	require.Equal(t, "4", dang.Repr(v))
}

// An earlier entry's calls go by what a function did with its block then, so
// redefining it can't have it keep the block.
func TestReplRedefinitionKeepsBlock(t *testing.T) {
	s := newTestReplSession(t)
	_, err := s.enter("run(&f: Int!): Int! { f + f }\ntype Box { &kept: Int! = { 0 }; keep(&f: Int!): Int! { self.kept = &f; 0 } }")
	require.NoError(t, err)
	_, err = s.enter("early: Int! { run { return 7 } }")
	require.NoError(t, err)

	_, err = s.enter("run(&f: Int!): Int! { Box.keep { f } }")
	require.ErrorContains(t, err, "cannot redefine `run` so: `run` passes `f` to `keep`, where `Box.keep` captures `f`, but `early`, declared earlier, may pass it a block")

	_, err = s.enter("run(&f: Int!): Int! { f }")
	require.NoError(t, err)
	v, err := s.enter("early")
	require.NoError(t, err)
	require.Equal(t, "7", dang.Repr(v))
}

// Each entry infers with a new fresher, whose variables must still be none of
// those that earlier entries left behind.
func TestReplGenericCallsAcrossEntries(t *testing.T) {
	s := newTestReplSession(t)
	_, err := s.enter("f(v: b, w: [String!]!): Int! { w.length }")
	require.NoError(t, err)
	_, err = s.enter("let empty = []")
	require.NoError(t, err)
	v, err := s.enter("f(1, w: empty)")
	require.NoError(t, err)
	require.Equal(t, "0", dang.Repr(v))

	_, err = s.enter("let p = null\nlet ys = [null]")
	require.NoError(t, err)
	v, err = s.enter(`ys.reduce("") { acc, x => let n: Int! = x ?? 1; acc + "!" }`)
	require.NoError(t, err)
	require.Equal(t, `"!"`, dang.Repr(v))

	_, err = s.enter("nonez(x: Int! = 1): [z]! { [] }")
	require.NoError(t, err)
	v, err = s.enter("[p, nonez(1)]")
	require.NoError(t, err)
	require.Equal(t, "[null, []]", dang.Repr(v))
}

// Re-entering a binding redefines it as it was, though the new entry types it
// with variables of its own.
func TestReplRedefinesGenericBindings(t *testing.T) {
	s := newTestReplSession(t)
	for _, entry := range []string{
		"let xs = []", "let xs = []",
		"let p = null", "let p = null",
		"let u = if (true) { [] } else { 1 }", "let u = if (true) { [] } else { 1 }",
	} {
		_, err := s.enter(entry)
		require.NoError(t, err, entry)
	}
}

// A binding's type, pinned by a use in one entry, stays pinned in later ones,
// after the earlier entries' syntax is gone.
func TestReplKeepsPinnedBindingTypes(t *testing.T) {
	s := newTestReplSession(t)
	_, err := s.enter("let xs = []")
	require.NoError(t, err)
	_, err = s.enter("xs += [1]")
	require.NoError(t, err)
	runtime.GC()
	runtime.GC()
	_, err = s.enter("let strs: [String!]! = xs")
	require.ErrorContains(t, err, "cannot use [Int!]! as [String!]!")
	v, err := s.enter("xs")
	require.NoError(t, err)
	require.Equal(t, "[1]", dang.Repr(v))
}

// A binding's variable bound to another entry's (a block call's here) keeps
// that one alive, so it can still be pinned after the entry is gone.
func TestReplKeepsLinkedWeakVariables(t *testing.T) {
	s := newTestReplSession(t)
	_, err := s.enter("let xs = []")
	require.NoError(t, err)
	_, err = s.enter("[[]].each { y => let z = y + xs }")
	require.NoError(t, err)
	runtime.GC()
	runtime.GC()
	runtime.GC()
	_, err = s.enter("xs += [1]")
	require.NoError(t, err)
	_, err = s.enter(`xs += ["s"]`)
	require.ErrorContains(t, err, "cannot use [String!]! as [Int!]!")
}

// A call's block pins what an earlier entry left unknown to what the call's
// arguments settled on, the same as within one entry.
func TestReplBlockPinsEarlierEntries(t *testing.T) {
	const decls = "type Box[a] { value: a }\n" +
		"let box: Box[String]! = Box(\"ok\")\n" +
		"seen[a](b: Box[a]!, x: a!, &d(v: a): a): a { d(x) }"
	for _, entries := range [][]string{
		{"let log = []", `seen(box, "hi") { v => log += [v]; null }`, "log += [null]", "log"},
		{"let r = {{xs: []}}", `seen(box, "hi") { v => r.xs += [v]; null }`, "r.xs += [null]", "r.xs"},
	} {
		for _, entries := range [][]string{entries, {strings.Join(entries, "\n")}} {
			s := newTestReplSession(t)
			_, err := s.enter(decls)
			require.NoError(t, err)
			var last string
			for _, entry := range entries {
				v, err := s.enter(entry)
				require.NoError(t, err, entry)
				last = dang.Repr(v)
			}
			require.Equal(t, `["hi", null]`, last)
		}
	}

	// Without the wider box, it is a list of Strings that are there.
	s := newTestReplSession(t)
	for _, entry := range []string{decls, "let log = []", `seen(Box("ok"), "hi") { v => log += [v]; v }`} {
		_, err := s.enter(entry)
		require.NoError(t, err, entry)
	}
	_, err := s.enter("log += [null]")
	require.ErrorContains(t, err, "as [String!]!")
}

// An entry that fails to check leaves nothing it declared behind: later
// entries don't see its names, failed or not, as declared.
func TestReplFailedEntryDeclaresNothing(t *testing.T) {
	s := newTestReplSession(t)
	_, err := s.enter("let c = nope")
	require.ErrorContains(t, err, `"nope" not found`)
	_, err = s.enter("c + 1")
	require.ErrorContains(t, err, `"c" not found`)

	_, err = s.enter("let ok = 1\nlet bad = nope")
	require.ErrorContains(t, err, `"nope" not found`)
	_, err = s.enter("ok")
	require.ErrorContains(t, err, `"ok" not found`)

	_, err = s.enter("type Q { pub a: Int! = nope }")
	require.ErrorContains(t, err, `"nope" not found`)
	_, err = s.enter("Q")
	require.ErrorContains(t, err, `"Q" not found`)

	// A redefinition that fails keeps the old definition, though the rest of
	// its entry sees the new one fail.
	_, err = s.enter("let n = 1")
	require.NoError(t, err)
	_, err = s.enter("let n = nope\nlet m = n.foo")
	require.ErrorContains(t, err, `"nope" not found`)
	require.NotContains(t, err.Error(), `"foo"`)
	v, err := s.enter("n + 1")
	require.NoError(t, err)
	require.Equal(t, "2", dang.Repr(v))

	_, err = s.enter("type R { pub a: Int! = 1 }")
	require.NoError(t, err)
	_, err = s.enter("type R { pub a: Int! = nope\n pub b: String! = \"x\" }")
	require.ErrorContains(t, err, `"nope" not found`)
	_, err = s.enter("R.b")
	require.ErrorContains(t, err, `field "b" not found`)
	v, err = s.enter("R.a")
	require.NoError(t, err)
	require.Equal(t, "1", dang.Repr(v))
}

// A failed implements clause must not add links to earlier types.
// Inline fragments look up the implementer by name; a stale Square would
// give the corrected Square's label the type of the rejected declaration.
func TestReplFailedEntryRollsBackImplementers(t *testing.T) {
	// Every name may resolve and a type argument still fail: the clause
	// is checked whole, arguments too, before any of it is linked.
	for clause, want := range map[string]string{
		"Missing & Sized":       "interface Missing not found",
		"Sized & Missing":       "interface Missing not found",
		"Sized & Show[Missing]": `type "Missing" not found`,
		"Show[Missing] & Sized": `type "Missing" not found`,
	} {
		t.Run(clause, func(t *testing.T) {
			checkRejectedImplementer(t, clause, want)
		})
	}
}

func checkRejectedImplementer(t *testing.T, clause, want string) {
	s := newTestReplSession(t)
	_, err := s.enter("interface Sized { side: Int! }\ninterface Show[t] {}")
	require.NoError(t, err)
	_, err = s.enter("type Square implements " + clause + " { side: Int! = 1; label: Int! = 2 }")
	require.ErrorContains(t, err, want)
	_, err = s.enter(`type Square implements Sized { side: Int! = 1; label: String! = "ok" }`)
	require.NoError(t, err)
	_, err = s.enter("let s: Sized! = Square")
	require.NoError(t, err)
	_, err = s.enter("let n: Int! = s.{{... on Square!}}.label")
	require.ErrorContains(t, err, "cannot use String! as Int!")
	v, err := s.enter(`let text: String! = s.{{... on Square!}}.label; text`)
	require.NoError(t, err)
	require.Equal(t, `"ok"`, dang.Repr(v))

	// A failed extension must leave exactly the successful implementer.
	_, err = s.enter("interface Polygon implements " + clause + " { side: Int! }")
	require.ErrorContains(t, err, want)
	sized, _ := s.typeScope.NamedType("Sized")
	square, _ := s.typeScope.NamedType("Square")
	impls := sized.(*dang.Type).GetImplementers()
	require.Len(t, impls, 1)
	require.Same(t, square, impls[0])
}

func TestReplFailedEntryRollsBackWeakBindings(t *testing.T) {
	for union, want := range map[string]string{
		"union Pet = Missing | Cat | Dog":       "union member Missing not found",
		"union Pet = Cat | Dog | Left[Missing]": `type "Missing" not found`,
	} {
		t.Run(union, func(t *testing.T) {
			checkRejectedUnion(t, union, want)
		})
	}
}

func checkRejectedUnion(t *testing.T, union, want string) {
	s := newTestReplSession(t)
	_, err := s.enter("type Cat {}\ntype Dog {}\ntype Left[a] { x: a }")
	require.NoError(t, err)
	_, err = s.enter("let xs = []\nlet rows = []\nlet pinned = []")
	require.NoError(t, err)
	// The outer list type and the Int binding are committed. Only the
	// inner element of rows and the element of xs are still undecided.
	_, err = s.enter("rows += [[]]\npinned += [1]")
	require.NoError(t, err)
	// Keep an instance of the old Bag across a redefinition. Its field
	// must not be pinned to a rejected Pet either.
	_, err = s.enter("type Bag { pub pets = []; new() { self } }\nlet bag = Bag")
	require.NoError(t, err)
	_, err = s.enter("type Bag { x: Int! = 123 }")
	require.NoError(t, err)
	_, err = s.enter(union + "\nxs += [Cat, Dog]\nrows += [[Cat, Dog]]\nbag.pets += [Cat, Dog]")
	require.ErrorContains(t, err, want)
	// The invalid union is not even a temporary common type.
	require.ErrorContains(t, err, "no common type")
	_, err = s.enter("[Cat, Dog]")
	require.ErrorContains(t, err, "no common type")

	// Neither element type may retain the rejected Pet. The retry pins
	// them to Cat, not the new Pet either.
	_, err = s.enter("union Pet = Cat | Dog\nxs += [Cat]\nrows += [[Cat]]\nbag.pets += [Cat]")
	require.NoError(t, err)
	v, err := s.enter("let old: [Cat!]! = bag.pets\nold.length")
	require.NoError(t, err)
	require.Equal(t, "1", dang.Repr(v))
	v, err = s.enter("let cats: [Cat!]! = xs\ncats.length")
	require.NoError(t, err)
	require.Equal(t, "1", dang.Repr(v))
	_, err = s.enter("xs += [Dog]")
	require.ErrorContains(t, err, "cannot use [Dog!]! as [Cat!]!")
	_, err = s.enter("rows += [[Dog]]")
	require.ErrorContains(t, err, "cannot use [[Dog!]!]! as [[Cat!]!]!")
	_, err = s.enter(`pinned += ["s"]`)
	require.ErrorContains(t, err, "cannot use [String!]! as [Int!]!")
}

func TestReplFailedEntryRollsBackUnionMembership(t *testing.T) {
	s := newTestReplSession(t)
	s.typeScope.AddObject("Box", dang.NewType("Box", dang.ObjectKind))
	s.typeScope.SetTypeOrigin("Box", dang.ImportedBindingOrigin("Alpha", false).AddImportProvider("Beta"))
	_, err := s.enter("type Cat {}\ntype Dog {}")
	require.NoError(t, err)
	// A field, not exposed in the constructor, can also be pinned.
	_, err = s.enter("type Bag { pub pets = []; new() { self } }\nlet bag = Bag")
	require.NoError(t, err)
	_, err = s.enter("union Pet = Box | Cat | Dog\nlet pet: Pet! = Cat\nbag.pets += [Cat, Dog]")
	require.ErrorContains(t, err, `ambiguous reference to "Box"`)
	require.ErrorContains(t, err, "no common type")
	_, err = s.enter("[Cat, Dog]")
	require.ErrorContains(t, err, "no common type")
	_, err = s.enter("union Pet = Cat | Dog\nbag.pets += [Cat, Dog]")
	require.NoError(t, err)
	_, err = s.enter("union Other = Cat | Box | Dog")
	require.ErrorContains(t, err, `ambiguous reference to "Box"`)
	_, err = s.enter("let pets: [Pet!]! = [Cat, Dog]")
	require.NoError(t, err)
	// So does one whose only bad reference is a member's type argument,
	// and the earlier union keeps its members.
	_, err = s.enter("type Left[a] { x: a }\ntype Right[a] { x: a }")
	require.NoError(t, err)
	_, err = s.enter("union Other = Cat | Dog | Left[Missing]")
	require.ErrorContains(t, err, `type "Missing" not found`)
	pet, _ := s.typeScope.NamedType("Pet")
	for _, name := range []string{"Cat", "Dog"} {
		member, _ := s.typeScope.NamedType(name)
		unions := member.(*dang.Type).GetUnions()
		require.Len(t, unions, 1, name)
		require.Same(t, pet, unions[0], name)
	}
	_, err = s.enter("let again: [Pet!]! = [Cat, Dog]")
	require.NoError(t, err)

	// A generic union records the relationship as a generic supertype.
	_, err = s.enter("union Either[a] = Box | Left[a] | Right[a]")
	require.ErrorContains(t, err, `ambiguous reference to "Box"`)
	_, err = s.enter("[Left(1), Right(2)]")
	require.ErrorContains(t, err, "no common type")
	_, err = s.enter("union Either[a] = Left[a] | Right[a]")
	require.NoError(t, err)
	_, err = s.enter("[Left(1), Right(2)]")
	require.NoError(t, err)
}

// While a redefinition waits for a type's body to be inferred, what reads it
// in the same entry isn't checked against the binding it replaces.
func TestReplDeferredRedefinitions(t *testing.T) {
	const reader = "type Reader { size: Int! { width } }\n"
	for _, tc := range []struct {
		name, before, entry, wantErr string
	}{
		{
			name:    "earlier binding",
			before:  "let limit = 10",
			entry:   reader + "type Config { pub value = 1.5 + 1.5 }\nlet limit = Config.value\nlet width = limit + 1",
			wantErr: "annotate it (`width: Float! = ...`)",
		},
		{
			name:    "earlier binding of another type",
			before:  "let limit = 10",
			entry:   reader + "type Config { pub value = \"a\" + \"b\" }\nlet limit = Config.value\nlet width = limit + 1",
			wantErr: "operator addition is not defined between types String! and Int!",
		},
		{
			name:    "builtin",
			before:  "null",
			entry:   "inc(value: Int!): Int! { value + 1 }\ntype Reader { size: String! { width } }\ntype Config { pub value = 1.5 + 1.5 }\nlet toString = if (Config.value > 1.0) { &inc } else { &inc }\nlet width = toString(1)",
			wantErr: "annotate it (`width: Int! = ...`)",
		},
		{
			name:    "read by a type body",
			before:  "let limit = 10",
			entry:   "type Reader { size: Int! { limit } }\ntype Config { pub value = 1.5 + 1.5 }\nlet limit = Config.value",
			wantErr: "annotate it (`limit: Float! = ...`)",
		},
		{
			name:    "read by a constructor's default",
			before:  "let limit = 10",
			entry:   "type Reader { pub size = limit }\ntype Config { pub value = 1.5 + 1.5 }\nlet limit = Config.value",
			wantErr: "annotate it (`limit: Float! = ...`)",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestReplSession(t)
			_, err := s.enter(tc.before)
			require.NoError(t, err)
			_, err = s.enter(tc.entry)
			require.ErrorContains(t, err, tc.wantErr)

			// The failed entry leaves nothing pending.
			v, err := s.enter("toString(1)")
			require.NoError(t, err)
			require.Equal(t, `"1"`, dang.Repr(v))
			if tc.before != "null" {
				v, err = s.enter("limit + 1")
				require.NoError(t, err)
				require.Equal(t, "11", dang.Repr(v))
			}
		})
	}

	// The annotations it asks for let the entry in.
	s := newTestReplSession(t)
	_, err := s.enter("let limit = 10")
	require.NoError(t, err)
	_, err = s.enter("type Reader { size: Float! { width } }\ntype Config { pub value = 1.5 + 1.5 }\nlet limit = Config.value\nlet width: Float! = limit + 1")
	require.NoError(t, err)
	v, err := s.enter("Reader.size")
	require.NoError(t, err)
	require.Equal(t, "4.0", dang.Repr(v))
}

func TestReplExtendsTypes(t *testing.T) {
	s := newTestReplSession(t)
	mustEnter := func(input string) dang.Value {
		t.Helper()
		v, err := s.enter(input)
		require.NoError(t, err)
		return v
	}

	// A type is extended in the entry that declares it, in any order.
	mustEnter("extend type Bag[a: Numeric!] { sum: a { items.sum } }\ntype Bag[a] { let items: [a]! }")
	require.Equal(t, "3", dang.Repr(mustEnter("Bag([1, 2]).sum")))
	_, err := s.enter(`Bag(["a"]).sum`)
	require.ErrorContains(t, err, `"sum" is declared for Bag[a: Numeric!], which Bag[String!] is not`)

	// Values of it may already be about, so it can't be from a later one.
	_, err = s.enter("extend type Bag[a] { count: Int! { items.length } }")
	require.Error(t, err)
	_, err = s.enter("Bag([1, 2]).count")
	require.ErrorContains(t, err, `field "count" not found`)

	// An entry that fails leaves the type and its members as they were.
	_, err = s.enter("type Bag[a] { let items: [a]! }\nextend type Bag[a] { count: String! { items.length } }")
	require.Error(t, err)
	require.Equal(t, "3", dang.Repr(mustEnter("Bag([1, 2]).sum")))
	_, err = s.enter("Bag([1, 2]).count")
	require.ErrorContains(t, err, `field "count" not found`)

	// Declared again, it has the members of its new extensions only.
	mustEnter("let old = Bag([1, 2])")
	mustEnter("type Bag[a] { let items: [a]! }\nextend type Bag[a] { count: Int! { items.length } }")
	require.Equal(t, "2", dang.Repr(mustEnter("Bag([1, 2]).count")))
	_, err = s.enter("Bag([1, 2]).sum")
	require.ErrorContains(t, err, `field "sum" not found`)
	require.Equal(t, "3", dang.Repr(mustEnter("old.sum")))
}

// Redefining a declaration in a later entry rebinds it: calls run the new
// body, as the checker types them.
func TestReplRedefinitions(t *testing.T) {
	s := newTestReplSession(t)
	mustEnter := func(input string) dang.Value {
		t.Helper()
		v, err := s.enter(input)
		require.NoError(t, err)
		return v
	}

	mustEnter("double(x: Int!): Int! { x * 2 }")
	require.Equal(t, "8", dang.Repr(mustEnter("double(4)")))
	mustEnter("double(count: Int): Int { count }")
	require.Equal(t, "4", dang.Repr(mustEnter("double(4)")))

	mustEnter("let n = 1")
	mustEnter("let n = 2")
	require.Equal(t, "2", dang.Repr(mustEnter("n")))
	mustEnter(`let n = "two"`)
	require.Equal(t, `"two"`, dang.Repr(mustEnter("n")))
	// An entry runs one form at a time, so what it redefines is still the old
	// binding, or the builtin, until then.
	mustEnter(`let n = n + "!"`)
	require.Equal(t, `"two!"`, dang.Repr(mustEnter("n")))
	mustEnter("let toString = toString(1)")
	require.Equal(t, `"1"`, dang.Repr(mustEnter("toString")))

	// So does an initializer that has to wait for a type's body.
	mustEnter("let sum = 10")
	mustEnter("type Config { pub value = 1.5 + 1.5; pub other: Int! { late } }\nlet late = 1 + 1\nlet sum = Config.value + sum")
	require.Equal(t, "13.0", dang.Repr(mustEnter("sum")))

	mustEnter("type P { x: Int! = 1; get: Int! { x } }")
	require.Equal(t, "1", dang.Repr(mustEnter("P.get")))
	mustEnter(`type P { y: String! = "y"; get: String! { y + "!" } }`)
	require.Equal(t, `"y!"`, dang.Repr(mustEnter("P.get")))
	require.Equal(t, `"y"`, dang.Repr(mustEnter("P.y")))
	_, err := s.enter("P.x")
	require.ErrorContains(t, err, `field "x" not found`)

	// Earlier functions call the new definition too, so it must fit where
	// the old one did, unless they are redefined along with it.
	mustEnter("half(x: Int!): Int! { x / 2 }")
	mustEnter("quarter(x: Int!): Int! { half(half(x)) }")
	_, err = s.enter("half(x: Int!): Int { null }")
	require.ErrorContains(t, err, "redefining `half` changes its type from (x: Int!): Int! to (x: Int!): Int, but `quarter`, declared earlier, still uses it")
	require.Equal(t, "2", dang.Repr(mustEnter("quarter(8)")))
	mustEnter("half(x: Int!): Int! { x / 2 + 1 }")
	require.Equal(t, "3", dang.Repr(mustEnter("quarter(8)")))
	mustEnter("half(x: Int!): Int { null }\nquarter(x: Int!): Int { x }")
	require.Equal(t, "8", dang.Repr(mustEnter("quarter(8)")))

	mustEnter("type Box { v: Int! = 1 }")
	mustEnter("unbox: Int! { Box.v }")
	_, err = s.enter(`type Box { w: String! = "w" }`)
	require.ErrorContains(t, err, "redefining type `Box` would leave `unbox` using the old one")
	require.Equal(t, "1", dang.Repr(mustEnter("unbox")))
}
