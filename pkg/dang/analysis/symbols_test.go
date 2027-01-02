package analysis_test

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/vito/dang/v2/pkg/dang/analysis"
)

// at returns the 1-based position of the nth (0-based) occurrence of needle
// in text, offset by off characters into it.
func at(t *testing.T, text, needle string, nth, off int) analysis.Pos {
	t.Helper()
	rest := text
	base := 0
	for i := 0; ; i++ {
		idx := strings.Index(rest, needle)
		require.GreaterOrEqual(t, idx, 0, "no occurrence %d of %q", nth, needle)
		if i == nth {
			offset := base + idx + off
			line := strings.Count(text[:offset], "\n") + 1
			col := offset - strings.LastIndex(text[:offset], "\n")
			return analysis.Pos{Line: line, Column: col}
		}
		base += idx + len(needle)
		rest = rest[idx+len(needle):]
	}
}

const shadowSource = `let x = 1

"""
Doubles a number.
"""
double(x: Int!): Int! {
  x * 2
}

blocky: Int! {
  let y = x
  let x = 10
  y + x
}

pub total = double(x) + blocky
`

func analyzeShadow(t *testing.T, files map[string]string) *analysis.Analysis {
	t.Helper()
	a, err := analysis.Analyze(context.Background(), mapFS(files), ".", analysis.Options{})
	require.NoError(t, err)
	require.Empty(t, a.Diagnostics())
	return a
}

func TestInspectResolvesShadowedLocals(t *testing.T) {
	a := analyzeShadow(t, map[string]string{"main.dang": shadowSource})
	src := shadowSource

	// x in double's body is its parameter, not the top-level x.
	sym, err := a.Inspect("main.dang", at(t, src, "x * 2", 0, 0))
	require.NoError(t, err)
	require.Equal(t, "x", sym.Name)
	require.Equal(t, &analysis.Location{Path: "main.dang", Range: analysis.Range{
		Start: at(t, src, "x: Int!", 0, 0),
		End:   at(t, src, "x: Int!", 0, 1),
	}}, sym.Definition)
	require.Equal(t, "Int!", sym.Type)

	// In a block, a let shadows only after it: y = x is the top-level x...
	sym, err = a.Inspect("main.dang", at(t, src, "let y = x", 0, len("let y = ")))
	require.NoError(t, err)
	require.Equal(t, at(t, src, "let x = 1", 0, len("let ")), sym.Definition.Range.Start)

	// ...and y + x the block's.
	sym, err = a.Inspect("main.dang", at(t, src, "y + x", 0, len("y + ")))
	require.NoError(t, err)
	require.Equal(t, at(t, src, "let x = 10", 0, len("let ")), sym.Definition.Range.Start)

	// The argument in double(x) is the top-level x.
	sym, err = a.Inspect("main.dang", at(t, src, "double(x)", 0, len("double(")))
	require.NoError(t, err)
	require.Equal(t, at(t, src, "let x = 1", 0, len("let ")), sym.Definition.Range.Start)

	// A function's docs come with it.
	sym, err = a.Inspect("main.dang", at(t, src, "double(x)", 0, 0))
	require.NoError(t, err)
	require.Equal(t, analysis.KindFunction, sym.Kind)
	require.Equal(t, "Doubles a number.", sym.Doc)
}

func TestReferencesOfShadowedLocals(t *testing.T) {
	a := analyzeShadow(t, map[string]string{"main.dang": shadowSource})
	src := shadowSource

	topX := a.References("main.dang", at(t, src, "let x = 1", 0, len("let ")))
	require.Equal(t, []analysis.Pos{
		at(t, src, "let x = 1", 0, len("let ")),
		at(t, src, "let y = x", 0, len("let y = ")),
		at(t, src, "double(x)", 0, len("double(")),
	}, starts(topX))

	param := a.References("main.dang", at(t, src, "x * 2", 0, 0))
	require.Equal(t, []analysis.Pos{
		at(t, src, "x: Int!", 0, 0),
		at(t, src, "x * 2", 0, 0),
	}, starts(param))

	blockX := a.References("main.dang", at(t, src, "let x = 10", 0, len("let ")))
	require.Equal(t, []analysis.Pos{
		at(t, src, "let x = 10", 0, len("let ")),
		at(t, src, "y + x", 0, len("y + ")),
	}, starts(blockX))
}

func TestReferencesAcrossFiles(t *testing.T) {
	a := analyzeShadow(t, map[string]string{
		"defs.dang": "pub greeting = \"hi\"\n",
		"main.dang": "pub loud = greeting.toUpper\n\nshadowed(greeting: String!): String! { greeting }\n",
	})

	sym, err := a.Inspect("main.dang", analysis.Pos{Line: 1, Column: len("pub loud = ") + 1})
	require.NoError(t, err)
	require.Equal(t, "defs.dang", sym.Definition.Path)

	refs := a.References("defs.dang", analysis.Pos{Line: 1, Column: len("pub ") + 1})
	require.Len(t, refs, 2, "the parameter of the same name isn't a reference: %v", refs)
	require.Equal(t, "defs.dang", refs[0].Path)
	require.Equal(t, "main.dang", refs[1].Path)
}

func TestInspectMembersAndBuiltins(t *testing.T) {
	src := `type Person {
  """
  The name.
  """
  name: String!
}

pub p = Person(name: "a")
pub n = p.name
pub up = n.toUpper
pub s = toString(1)
`
	a := analyzeShadow(t, map[string]string{"main.dang": src})

	// A field of a type declared in the Source.
	sym, err := a.Inspect("main.dang", at(t, src, "p.name", 0, 2))
	require.NoError(t, err)
	require.Equal(t, "name", sym.Name)
	require.Equal(t, "The name.", sym.Doc)
	require.Equal(t, at(t, src, "name: String!", 0, 0), sym.Definition.Range.Start)

	// A builtin method.
	sym, err = a.Inspect("main.dang", at(t, src, "n.toUpper", 0, 2))
	require.NoError(t, err)
	require.Nil(t, sym.Definition)
	require.NotNil(t, sym.Member)
	require.True(t, sym.Member.Builtin)
	require.NotEmpty(t, sym.Doc)

	// A builtin function.
	sym, err = a.Inspect("main.dang", at(t, src, "toString(1)", 0, 0))
	require.NoError(t, err)
	require.Nil(t, sym.Definition)
	require.Equal(t, `toString(["a": [1, 2]])`, sym.Member.Example)
	require.Nil(t, a.References("main.dang", at(t, src, "toString(1)", 0, 0)))

	// Nothing.
	_, err = a.Inspect("main.dang", analysis.Pos{Line: 6, Column: 1})
	require.Error(t, err)
}

func TestClauseBindingsShadow(t *testing.T) {
	src := `let err = "outer"

pub msg = (raise "boom") rescue {
  err: Error! => err.message
}

pub other = err
`
	a := analyzeShadow(t, map[string]string{"main.dang": src})

	sym, err := a.Inspect("main.dang", at(t, src, "err.message", 0, 0))
	require.NoError(t, err)
	require.Equal(t, at(t, src, "err: Error", 0, 0), sym.Definition.Range.Start)

	require.Equal(t, []analysis.Pos{
		at(t, src, "let err", 0, len("let ")),
		at(t, src, "= err\n", 0, len("= ")),
	}, starts(a.References("main.dang", at(t, src, "let err", 0, len("let ")))))

	require.Equal(t, []analysis.Pos{
		at(t, src, "err: Error", 0, 0),
		at(t, src, "err.message", 0, 0),
	}, starts(a.References("main.dang", at(t, src, "err.message", 0, 0))))
}

func TestHandleClauseBindingsShadow(t *testing.T) {
	src := `type Log {
  msg: String!
}

type Tick {
  n: Int!
}

let l = "outer"

let work: Int! emits Log! | Tick! {
  emit Log("a")
  emit Tick(1)
  1
}

let run: Int! {
  work handle {
    l: Log! => {
      print(l.msg)
    }
    t: Tick! => print(l)
  }
}

print(l)
`
	a := analyzeShadow(t, map[string]string{"main.dang": src})

	sym, err := a.Inspect("main.dang", at(t, src, "l.msg", 0, 0))
	require.NoError(t, err)
	require.Equal(t, at(t, src, "l: Log", 0, 0), sym.Definition.Range.Start)

	require.Equal(t, []analysis.Pos{
		at(t, src, "l: Log", 0, 0),
		at(t, src, "l.msg", 0, 0),
	}, starts(a.References("main.dang", at(t, src, "l.msg", 0, 0))))

	// The other clause, and the code around the handle, read the outer one.
	require.Equal(t, []analysis.Pos{
		at(t, src, "let l =", 0, len("let ")),
		at(t, src, "print(l)", 0, len("print(")),
		at(t, src, "print(l)", 1, len("print(")),
	}, starts(a.References("main.dang", at(t, src, "let l =", 0, len("let ")))))
}

func TestReferencesOfMembers(t *testing.T) {
	src := `type Person {
  name: String!

  greet: String! { "hi " + name }
}

pub p = Person(name: "a")
pub n = p.name
`
	a := analyzeShadow(t, map[string]string{"main.dang": src})

	want := []analysis.Pos{
		at(t, src, "name: String!", 0, 0),
		at(t, src, "+ name", 0, len("+ ")),
		at(t, src, "p.name", 0, len("p.")),
	}
	require.Equal(t, want, starts(a.References("main.dang", at(t, src, "name: String!", 0, 0))))
	require.Equal(t, want, starts(a.References("main.dang", at(t, src, "p.name", 0, len("p.")))))
}

func TestExtensionMembers(t *testing.T) {
	ctx := context.Background()
	bag := `type Bag[a] {
  let items: [a]!

  count: Int! { items.length }
}
`
	sums := `extend type Bag[a: Numeric!] {
  """
  Adds them up.
  """
  sum: a { items.sum }

  twice: a { sum + sum }

  second: a? { items[1] }

  let hidden: Int! { count }
}

extend type Bag[String!] {
  lengths: [Int!]! { items.map { s => s.length } }
}
`
	main := `pub ints = Bag([1, 2])
pub words = Bag(["a"])
pub total = ints.sum
`
	a := analyzeShadow(t, map[string]string{"bag.dang": bag, "sums.dang": sums, "main.dang": main})

	// Uses of a member lead to the extension declaring it, and it to them.
	decl := at(t, sums, "sum: a", 0, 0)
	uses := []analysis.Pos{
		at(t, main, "ints.sum", 0, len("ints.")),
		at(t, sums, "sum + sum", 0, 0),
		at(t, sums, "sum + sum", 0, len("sum + ")),
	}
	refs := append([]analysis.Pos{decl}, uses...)
	require.Equal(t, refs, starts(a.References("sums.dang", decl)))
	require.Equal(t, refs, starts(a.References("main.dang", uses[0])))
	for _, use := range []struct {
		path string
		pos  analysis.Pos
	}{{"main.dang", uses[0]}, {"sums.dang", uses[1]}} {
		sym, err := a.Inspect(use.path, use.pos)
		require.NoError(t, err)
		require.Equal(t, "Adds them up.", sym.Doc)
		require.Equal(t, "sums.dang", sym.Definition.Path)
		require.Equal(t, decl, sym.Definition.Range.Start)
		if use.path == "main.dang" {
			require.Equal(t, "Bag[a: Numeric!]", sym.Member.Requires)
		}
	}

	// The type's private storage is one name in its file and the extension's.
	require.Len(t, a.References("bag.dang", at(t, bag, "items", 0, 0)), 5)

	// A value offers the members its type has.
	scope := a.FileScope("main.dang")
	list, err := analysis.Members(ctx, scope, "ints")
	require.NoError(t, err)
	require.Equal(t, []string{"count", "second", "sum", "twice"}, names(list.Members))
	require.Equal(t, "Bag[a: Numeric!].sum: Int!", member(t, list, "sum").QualifiedSignature())
	require.Equal(t, "Bag[a: Numeric!].second: Int", member(t, list, "second").QualifiedSignature())
	require.Empty(t, member(t, list, "count").Requires)

	list, err = analysis.Members(ctx, scope, "words")
	require.NoError(t, err)
	require.Equal(t, []string{"count", "lengths"}, names(list.Members))
	require.Equal(t, "Bag[String!].lengths: [Int!]!", member(t, list, "lengths").QualifiedSignature())

	// The type itself has them all, with what each asks for. What an
	// extension of `[a: Numeric!]` writes `a` is known not to be null.
	list, err = analysis.Members(ctx, scope, "Bag")
	require.NoError(t, err)
	require.Equal(t, []string{"count", "lengths", "second", "sum", "twice"}, names(list.Members))
	require.Equal(t, "Bag[a: Numeric!].sum: a!", member(t, list, "sum").QualifiedSignature())
	require.Equal(t, "Bag[a: Numeric!].second: a?", member(t, list, "second").QualifiedSignature())

	for input, want := range map[string][]string{
		"ints.s":  {"second", "sum"},
		"words.s": nil,
		"words.l": {"lengths"},
	} {
		got := analysis.Complete(ctx, scope, input, analysis.Pos{Line: 1, Column: len(input) + 1})
		require.Equal(t, want, labels(got.Items), input)
	}
}

func TestScopeAtSeesLocals(t *testing.T) {
	a := analyzeShadow(t, map[string]string{"main.dang": shadowSource})

	scope := a.ScopeAt("main.dang", at(t, shadowSource, "y + x", 0, 0))
	require.NotNil(t, scope)
	_, ok := scope.SchemeOf("y")
	require.True(t, ok, "a block's locals are in scope inside it")

	list, err := analysis.Members(context.Background(), scope, "y")
	require.NoError(t, err)
	require.Equal(t, "Int!", list.Type)

	top := a.ScopeAt("main.dang", analysis.Pos{Line: 1, Column: 1})
	_, ok = top.SchemeOf("y")
	require.False(t, ok)
}

func TestScopeAtSuccessiveLocals(t *testing.T) {
	src := `f: Int! {
  let x = "text"
  let read: String! { x }
  let x = x.length
  x
}`
	a := analyzeShadow(t, map[string]string{"main.dang": src})
	for i, want := range []string{"String!", "String!", "Int!"} {
		scope := a.ScopeAt("main.dang", at(t, src, " x", []int{1, 3, 4}[i], 1))
		list, err := analysis.Members(context.Background(), scope, "x")
		require.NoError(t, err)
		require.Equal(t, want, list.Type)
	}
}

func starts(locs []analysis.Location) []analysis.Pos {
	var ps []analysis.Pos
	for _, l := range locs {
		ps = append(ps, l.Range.Start)
	}
	return ps
}

// A type declared in a union's body is declared where it is written there.
func TestUnionBodySymbols(t *testing.T) {
	src := `union Event {
  Idle
  Done { code: Int! }
}

code(d: Done!): Int! { d.code }

let events: [Event!]! = [Idle, Done(1)]
`
	other := "pub more = [Done(2).code, code(Done(3))]\n"
	a := analyzeShadow(t, map[string]string{"events.dang": src, "main.dang": other})

	for _, pos := range []analysis.Pos{
		at(t, src, "Done {", 0, 0),
		at(t, src, "Done(1)", 0, 0),
	} {
		sym, err := a.Inspect("events.dang", pos)
		require.NoError(t, err)
		require.Equal(t, analysis.KindType, sym.Kind)
		require.Equal(t, &analysis.Location{Path: "events.dang", Range: analysis.Range{
			Start: at(t, src, "Done {", 0, 0),
			End:   at(t, src, "Done {", 0, len("Done")),
		}}, sym.Definition)
	}
	// The declaration, once, then each use.
	require.Equal(t, []analysis.Pos{
		at(t, src, "Done {", 0, 0),
		at(t, src, "Done(1)", 0, 0),
		at(t, other, "Done(2)", 0, 0),
		at(t, other, "Done(3)", 0, 0),
	}, starts(a.References("events.dang", at(t, src, "Done {", 0, 1))))
	require.Equal(t, []analysis.Pos{
		at(t, src, "Idle", 0, 0),
		at(t, src, "Idle", 1, 0),
	}, starts(a.References("events.dang", at(t, src, "Idle", 0, 0))))
	require.Equal(t, []analysis.Pos{
		at(t, src, "code: Int!", 0, 0),
		at(t, src, "d.code", 0, len("d.")),
		at(t, other, ".code", 0, 1),
	}, starts(a.References("events.dang", at(t, src, "code: Int!", 0, 0))))
}

func TestInspectBlockFields(t *testing.T) {
	src := `type Handler {
  """Reads the message."""
  &decode(e: String!): Int! = { e => e.length }

  run(e: String!): Int! { decode(e) }
}

pub total: Int! {
  let h = Handler() { e => 1 }
  h.decode("x") + h.run("y")
}
`
	a := analyzeShadow(t, map[string]string{"main.dang": src})
	decl := at(t, src, "&decode", 0, 1)

	// Its declaration, a bare call in a method and a selection are one name.
	for _, pos := range []analysis.Pos{decl, at(t, src, "decode(e)", 0, 0), at(t, src, "h.decode", 0, 2)} {
		sym, err := a.Inspect("main.dang", pos)
		require.NoError(t, err)
		require.Equal(t, analysis.KindFunction, sym.Kind)
		require.Equal(t, "Reads the message.", sym.Doc)
		require.Equal(t, decl, sym.Definition.Range.Start)
	}
	require.Equal(t, []analysis.Pos{
		decl,
		at(t, src, "decode(e)", 0, 0),
		at(t, src, "h.decode", 0, 2),
	}, starts(a.References("main.dang", decl)))

	// The default block's parameter is its own.
	param, err := a.Inspect("main.dang", at(t, src, "e.length", 0, 0))
	require.NoError(t, err)
	require.Equal(t, at(t, src, "e => e.length", 0, 0), param.Definition.Range.Start)
}
