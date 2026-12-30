package dang

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/vito/dang/v2/pkg/ioctx"
)

const unionBodySource = `"""
Says what happened.
"""
union Event {
  # Nothing yet.
  Idle
  Done { code: Int!; note: String }
}

let done: Event! = Done(0)
`

func parseUnionBodyFile(t *testing.T, source string) *FileBlock {
	t.Helper()
	parsed, err := ParseWithRecovery("events.dang", []byte(source), GlobalStore("filePath", "events.dang"))
	require.NoError(t, err)
	return parsed.(*FileBlock)
}

// expandUnionBodies spells out what the unions with bodies among forms stand
// for.
func expandUnionBodies(root Node) {
	root.Walk(func(n Node) bool {
		if u, ok := n.(*UnionDecl); ok {
			u.Declared = nil
		}
		return true
	})
}

// What reads a file's syntax finds the types of a union's body as ordinary
// declarations beside it.
func TestUnionBodyDeclaresSiblings(t *testing.T) {
	file := parseUnionBodyFile(t, unionBodySource)
	require.Len(t, file.Forms, 4)

	idle := file.Forms[0].(*ObjectDecl)
	require.Equal(t, "Idle", idle.Name.Name)
	require.Equal(t, PublicVisibility, idle.Visibility)
	require.Empty(t, idle.Value.Forms)
	require.Equal(t, &SourceLocation{
		Filename: "events.dang", Line: 6, Column: 3, Length: 4,
		End: &SourcePosition{Line: 6, Column: 7},
	}, idle.Loc)
	require.Equal(t, idle.Loc, idle.Name.Loc)

	done := file.Forms[1].(*ObjectDecl)
	require.Equal(t, "Done", done.Name.Name)
	require.Equal(t, 7, done.Loc.Line)
	require.Equal(t, 3, done.Loc.Column)
	require.Len(t, done.Value.Forms, 2)
	note := done.Value.Forms[1].(*FieldDecl)
	require.Equal(t, "note", note.Name.Name)
	require.Equal(t, PublicVisibility, note.Visibility)
	require.Equal(t, 22, note.Loc.Column)

	union := file.Forms[2].(*UnionDecl)
	require.Equal(t, "Says what happened.", union.DocString)
	require.Equal(t, []string{"Idle", "Done"}, union.ReferencedSymbols())
	require.Equal(t, []*ObjectDecl{idle, done}, union.Declared.Types)
	require.Same(t, idle, union.Declared.Types[0])
	require.Equal(t, 4, union.Loc.Line)
	require.Equal(t, 8, union.Loc.End.Line)

	// Each is visited once, and none is a reference.
	seen := map[Node]int{}
	file.Walk(func(n Node) bool {
		seen[n]++
		sym, ok := n.(*Symbol)
		require.False(t, ok && (sym.Name == "Idle"), "visited %v as a reference", n)
		return true
	})
	for n, times := range seen {
		require.Equal(t, 1, times, "%T", n)
	}
}

// Syntax read back from the cache keeps the types of a body the same nodes as
// the declarations beside the union.
func TestUnionBodyThroughSourceAPIs(t *testing.T) {
	dir := preparedSource(t, unionBodySource)
	ctx := WithSyntaxCache(context.Background(), NewSyntaxCache())
	for range 2 {
		file, err := ParseSourceFile(ctx, filepath.Join(dir, "main.dang"))
		require.NoError(t, err)
		require.Len(t, file.Forms, 4)
		for i, declared := range file.Forms[2].(*UnionDecl).Declared.Types {
			require.Same(t, file.Forms[i], declared)
		}
	}

	declared, err := DeclareDir(ctx, dir, false)
	require.NoError(t, err)
	program, err := PrepareDir(ctx, dir)
	require.NoError(t, err)
	evaluated, err := program.Evaluate(ctx)
	require.NoError(t, err)
	ran, err := RunDir(ctx, dir, false)
	require.NoError(t, err)
	for _, scope := range []ValueScope{declared, evaluated, ran} {
		for _, name := range []string{"Event", "Idle", "Done"} {
			require.True(t, scope.Has(name), name)
		}
	}
	done, found, err := evaluated.Lookup(ctx, "done")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, "Done!", done.(*Object).Type().String())
}

// The language tests run the same with every union's body spelled out.
func TestUnionBodyMeansItsExpansion(t *testing.T) {
	source, err := os.ReadFile("../../tests/test_union_bodies.dang")
	require.NoError(t, err)
	file := parseUnionBodyFile(t, string(source))
	expandUnionBodies(file)
	expanded := Format(file)
	require.Contains(t, expanded, "type Idle {}")
	require.Contains(t, expanded, "union Event = Idle | DownloadProgress | BuildProgress | Log")
	require.NotContains(t, expanded, "union Event {")

	run := func(source string) string {
		var out bytes.Buffer
		_, err := RunDir(ioctx.StdoutToContext(context.Background(), &out), preparedSource(t, source), false)
		require.NoError(t, err)
		return out.String()
	}
	require.NotEmpty(t, run(expanded))
	require.Equal(t, run(expanded), run(string(source)))
}

// An alternative is written like a type without the word `type`, and is that type.
func TestUnionAlternativesAreTypes(t *testing.T) {
	for _, tt := range []struct {
		name, alternative string
		// The type it stands for, if it isn't "type " + alternative.
		declared string
	}{
		{"bare", "A", "type A {}"},
		{"empty braces", "A {}", ""},
		{"braces with a comment", "A {\n  # nothing yet\n}", ""},
		{"fields", "A { x: Int!; y: [String!] }", ""},
		{"docs", "\"\"\"\nDocs.\n\"\"\"\nA", "\"\"\"\nDocs.\n\"\"\"\ntype A {}"},
		{"directives", "@d\n@e(x: 1)\nA @f @g(y: \"z\") { x: Int! }", "@d\n@e(x: 1)\ntype A @f @g(y: \"z\") { x: Int! }"},
		{"a directive without braces", "A @d", "type A @d {}"},
		{"interfaces", "A implements B & C[Int!] { x: Int! }", ""},
		{"an interface without braces", "A implements B", "type A implements B {}"},
		{"braces on the next line", "A implements B @d\n{ x: Int! }", ""},
		{"field docs, directives and defaults", "A {\n  \"\"\"\n  Docs.\n  \"\"\"\n  @d\n  x: Int! = 1\n  y: Int! @e\n}", ""},
		{"private and computed fields", "A {\n  let x = 1\n  pub y: Int! { x }\n}", ""},
		{"methods", "A {\n  f[a: Ordered](x: a!, y: Int! = 2, &g(z: a!): a!): a! { g(x) }\n}", ""},
		{"block fields", "A { &f(x: Int!): Int! = { x => x } }", ""},
		{"a constructor and statics", "A {\n  x: Int!\n  self { let n = 1 }\n  new(y: Int!) {\n    self.x = y\n    self\n  }\n}", ""},
		{"types of its own", "A {\n  type B {}\n  union C { D; E { x: Int! } }\n}", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			declared := tt.declared
			if declared == "" {
				declared = "type " + tt.alternative
			}
			want := parseUnionBodyFile(t, declared).Forms[0].(*ObjectDecl)
			union := parseUnionBodyFile(t, "union U {\n  Before\n"+tt.alternative+"\n  After\n}")
			require.Len(t, union.Forms, 4)
			got := union.Forms[1].(*ObjectDecl)
			require.Equal(t, want.DocString, got.DocString)
			require.Len(t, got.Directives, len(want.Directives))
			require.Equal(t, want.Visibility, got.Visibility)
			require.Equal(t, Format(want), Format(got))
			for _, i := range []int{0, 2} {
				require.Empty(t, union.Forms[i].(*ObjectDecl).Directives)
			}
		})
	}

	// A directive on a line of its own is the next one's, though the one before
	// it has no braces.
	forms := parseUnionBodyFile(t, "union U {\n  A # one\n  @d\n  B\n}").Forms
	require.Empty(t, forms[0].(*ObjectDecl).Directives)
	require.Len(t, forms[1].(*ObjectDecl).Directives, 1)
}

// Docs and directives reach what reads declarations, as a type's do.
func TestUnionAlternativeDocs(t *testing.T) {
	const members = "\"\"\"\nHas happened.\n\"\"\"\n%sDone @tag(name: \"end\") {\n" +
		"  \"\"\"\n  What it returned.\n  \"\"\"\n  code: Int! @tag(name: \"code\") = 0\n}\n"
	const directive = "directive @tag(name: String!) on OBJECT | FIELD_DEFINITION\n"
	for _, source := range []string{
		directive + strings.Replace(members, "%s", "type ", 1) + "union Event = Done\n",
		directive + "union Event {\n" + strings.Replace(members, "%s", "", 1) + "}\n",
	} {
		scope, err := DeclareDir(context.Background(), preparedSource(t, source), false)
		require.NoError(t, err)
		val, ok, err := scope.Lookup(context.Background(), "Done")
		require.NoError(t, err)
		require.True(t, ok)
		done := val.(*ConstructorFunction).ObjectType
		doc, ok := done.GetDocString("code")
		require.True(t, ok)
		require.Equal(t, "What it returned.", doc)
		require.Equal(t, "Has happened.", done.GetTypeDocString())
		require.Len(t, done.GetDirectives("code"), 1)
	}
}

func TestUnionBodyMistakes(t *testing.T) {
	const (
		alternatives = "a union's body only declares its alternatives"
		members      = "a union has no fields or methods of its own"
		apart        = "put each alternative on its own line"
	)
	for _, tt := range []struct {
		name, source string
		want         string
		line, col    int
	}{
		{"empty body", "union E {}", "union E declares no alternatives", 1, 9},
		{"only a comment", "union E {\n  # later\n}", "union E declares no alternatives", 1, 9},
		{"type parameters", "union E[a] { A { x: a } }", "can't have type parameters", 1, 7},
		{"type keyword", "union E { type A {} }", "leave out `type`", 1, 11},
		{"type keyword after docs", "union E {\n  \"\"\"\n  Hi.\n  \"\"\"\n  @d\n  type A {}\n}", "leave out `type`", 6, 3},
		{"other declarations", "union E {\n  A\n  enum B { C }\n}", alternatives, 3, 3},
		{"a value", "union E {\n  A\n  let b = 1\n}", members, 3, 3},
		{"a field", "union E { a: Int! }", members, 1, 11},
		{"a method", "union E {\n  A\n  f(x: Int!): Int! { x }\n}", members, 3, 3},
		{"a generic method", "union E {\n  A\n  f[a](x: a): a { x }\n}", members, 3, 3},
		{"a computed field", "union E {\n  A { x: Int! }\n  f: Int! { 1 }\n}", members, 3, 3},
		{"a block field", "union E {\n  A\n  &f: Int!\n}", members, 3, 3},
		{"a constructor", "union E {\n  A\n  new { self }\n}", alternatives, 3, 3},
		{"a constructor with arguments", "union E {\n  A\n  new(x: Int!) { self }\n}", alternatives, 3, 3},
		{"statics", "union E {\n  A\n  self { x: Int! }\n}", alternatives, 3, 3},
		{"an expression", "union E {\n  A\n  1 + 2\n}", alternatives, 3, 3},
		{"a call", "union E { A(1) }", "write `Name { field: Type }`", 1, 11},
		{"existing types", "union E { A | B }", "`|` doesn't separate", 1, 11},
		{"an existing type after fields", "union E { A { x: Int! } | B }", "`|` doesn't separate", 1, 25},
		{"a leading bar", "union E {\n  | A\n  | B\n}", "`|` doesn't separate", 2, 3},
		{"an equals sign", "union E { = A }", alternatives, 1, 11},
		{"another module's type", "union E { Lib.A }", alternatives, 1, 11},
		{"a non-null type", "union E { A! }", alternatives, 1, 11},
		{"commas", "union E { A, B }", "a comma doesn't separate a union's alternatives", 1, 12},
		{"nothing between them", "union E { A B }", apart, 1, 11},
		{"nothing after fields", "union E { A { x: Int! } B }", apart, 1, 25},
		{"nothing after a method", "union E {\n  A {\n    f: Int! { 1 }\n  } B\n}", apart, 4, 5},
		{"a generic alternative", "union E { A[a] { x: a } }", "type parameters or arguments", 1, 11},
		{"docs of nothing", "union E {\n  A\n  \"\"\"\n  Hi.\n  \"\"\"\n}", "no alternative follows", 6, 1},
		{"nested in a type", "type T {\n  union E { A(1) }\n}", "write `Name { field: Type }`", 2, 13},
		{"nested in an alternative", "union E {\n  A {\n    union F { type B {} }\n  }\n}", "leave out `type`", 3, 15},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseWithRecovery("bad.dang", []byte(tt.source))
			var located *SourceError
			require.ErrorAs(t, err, &located)
			require.ErrorContains(t, err, tt.want)
			require.Equal(t, tt.line, located.Location.Line, err)
			require.Equal(t, tt.col, located.Location.Column, err)
		})
	}

	// What is wrong before an alternative's braces is reported there, as it is
	// for a type.
	for _, tt := range []struct {
		alternative, want string
		line, col         int
	}{
		{"A @JSON.field(name: ) { x: Int! }", "unexpected ':'", 3, 21},
		{"A @d(x: )", "unexpected ':'", 3, 9},
		{"A implements B @d(x: ) {}", "unexpected ':'", 3, 22},
		{"@d(x: )\n  A {}", "unexpected ':'", 3, 7},
		{"@d(x: ) A", "unexpected ':'", 3, 7},
		{"\"\"\"\n  Docs.\n  \"\"\"\n  A @d(x: ) {}", "unexpected ':'", 6, 9},
		{"A @ { x: Int! }", "unexpected '@'", 3, 5},
		{"A implements { x: Int! }", "expected a name", 3, 15},
		{"A implements B & { x: Int! }", "unexpected '&'", 3, 18},
		{"A implements B C {}", "unexpected 'C'", 3, 18},
	} {
		_, err := ParseWithRecovery("bad.dang", []byte("union E {\n  Z\n  "+tt.alternative+"\n  Y\n}"))
		var located *SourceError
		require.ErrorAs(t, err, &located, tt.alternative)
		require.ErrorContains(t, err, tt.want)
		require.Equal(t, tt.line, located.Location.Line, err)
		require.Equal(t, tt.col, located.Location.Column, err)
	}

	// What is wrong within an alternative's braces, or a brace the file ends
	// without, isn't put down to the union.
	for _, source := range []string{
		"union E {", "union E {\n  A", "union E {\n  A {", "union E {\n  A {\n    x: Int!\n", "union E {\n  A { x: Int! }\n",
		"union E {\n  A {\n    x Int!\n  }\n  B\n}",
		"union E {\n  A {\n    f: Int! { 1 + }\n  }\n}",
		"union E {\n  A { x: Int!, y: Int! }\n}",
	} {
		_, err := ParseWithRecovery("bad.dang", []byte(source))
		require.ErrorContains(t, err, "syntax error")
		for _, msg := range []string{alternatives, members, apart} {
			require.NotContains(t, err.Error(), msg, source)
		}
	}
}

// `union` stays a name where a union isn't declared.
func TestUnionStaysAName(t *testing.T) {
	for _, source := range []string{
		"let union = 1\nunion\nEvent { 1 }",
		"let union = 1\nunion + 1",
		"union { 1 }",
		"union(a) { x => x }",
		"f(union: Msg { 1 })",
	} {
		file := parseUnionBodyFile(t, source)
		file.Walk(func(n Node) bool {
			_, declared := n.(*UnionDecl)
			require.False(t, declared, source)
			return true
		})
	}
}

func TestUnionBodyMigrates(t *testing.T) {
	const source = "union Event {\n  # Nothing.\n  Idle\n  Done { code: Int! }\n}\n"
	for _, from := range []Version{Version1_0, Version2_0} {
		migrated, err := MigrateSource("main.dang", []byte(source), from, CurrentVersion)
		require.NoError(t, err)
		require.Equal(t, source, migrated)
	}
}

// A comment around an opening brace below the name of what it opens is kept,
// though the brace moves up.
func TestFormatLowerBraceComments(t *testing.T) {
	for _, tt := range []struct{ input, expected string }{
		{"union U {\n  A\n  { # b\n  }\n}", "union U {\n  A {\n    # b\n  }\n}\n"},
		{"union U {\n  A\n  { # b\n    # c\n  } # d\n  B\n}", "union U {\n  A {\n    # b\n    # c\n  } # d\n\n  B\n}\n"},
		{"union U {\n  A # a\n  # b\n  {}\n}", "union U {\n  A { # a\n    # b\n  }\n}\n"},
		{"union U\n{ # a\n  A\n}", "union U {\n  # a\n  A\n}\n"},
		{"scalar S\n{ # open\n}", "scalar S {\n  # open\n}\n"},
		{"scalar S # a\n# b\n{ # c\n  # d\n}", "scalar S { # a\n  # b\n  # c\n  # d\n}\n"},
		{"scalar S\n{ # a\n  x: Int! { 1 }\n}", "scalar S {\n  # a\n  x: Int! { 1 }\n}\n"},
		{"type T {\n  type A\n  { # a\n  }\n  scalar S\n  { # b\n  }\n}", "type T {\n  type A {\n    # a\n  }\n\n  scalar S {\n    # b\n  }\n}\n"},
		{"interface I\n{ # a\n}", "interface I {\n  # a\n}\n"},
		{"type A\n  @d # a\n{ # b\n  x: Int!\n}", "type A @d {\n  # a\n  # b\n  x: Int!\n}\n"},
		{"enum E\n{ # a\n  A\n  B\n}", "enum E {\n  # a\n  A\n  B\n}\n"},
	} {
		formatted, err := FormatFile([]byte(tt.input))
		require.NoError(t, err)
		require.Equal(t, tt.expected, formatted)
		again, err := FormatFile([]byte(formatted))
		require.NoError(t, err)
		require.Equal(t, formatted, again)
	}
}

func TestFormatUnionBodies(t *testing.T) {
	for _, tt := range []struct{ name, input, expected string }{
		{
			name:     "one line stays",
			input:    "union   E  {A;B{x:Int!;y:[String!]};  C }",
			expected: "union E { A; B { x: Int!; y: [String!] }; C }\n",
		},
		{
			name:  "one line too long breaks",
			input: "union Event { Started; Progress { percent: Int!; url: String! }; Finished { code: Int! } }",
			expected: "union Event {\n  Started\n  Progress { percent: Int!; url: String! }\n" +
				"  Finished { code: Int! }\n}\n",
		},
		{
			name: "lines, groups and comments",
			input: `"""
Docs.
"""
union E { # opens
  # first

  # about A
  A # after A


  B {x: Int!} # after B
  # before C
  C {   # opens C
    x: Int! # after x

    # before y
    y: String

    # last in C
  } # closes C

  # last
} # closes
let a = 1`,
			expected: `"""
Docs.
"""
union E { # opens
  # first

  # about A
  A # after A

  B { x: Int! } # after B

  # before C
  C { # opens C
    x: Int! # after x

    # before y
    y: String

    # last in C
  } # closes C

  # last
} # closes

let a = 1
`,
		},
		{
			name:     "nofmt",
			input:    "union E {\n  A   { x:Int! } # nofmt\n  B   { x:Int! }\n  # nofmt\n  C   {\n  x:Int! }\n}\n",
			expected: "union E {\n  A   { x:Int! } # nofmt\n  B { x: Int! }\n\n  # nofmt\n  C   {\n  x:Int! }\n}\n",
		},
		{
			name: "whatever a type may have",
			input: `union E {
  """
  Docs.
  """
  A   # after A
  @d
  B implements  I&J  @e(x:1) {x:Int!=1;let y=2}
  # about C
  C {}
  D   @f
  @g("a")   F { }
  G {
    # only
  }
  H {
    """
    Docs.
    """
    x: Int!
    f(y:Int!):Int! {y}
    union K {L;M{z:Int!=1}}
  }
}`,
			expected: `union E {
  """
  Docs.
  """
  A # after A

  @d
  B implements I & J @e(x: 1) { x: Int! = 1; let y = 2 }

  # about C
  C {}
  D @f
  F @g("a") {}

  G {
    # only
  }

  H {
    """
    Docs.
    """
    x: Int!

    f(y: Int!): Int! { y }

    union K { L; M { z: Int! = 1 } }
  }
}
`,
		},
		{
			name:     "methods on one line",
			input:    "union E { A { f: Int! {1} }; B {}; C @d }",
			expected: "union E { A { f: Int! { 1 } }; B {}; C @d }\n",
		},
		{
			name:     "docs on one line",
			input:    "union E { \"\"\"Docs.\"\"\" A; B }",
			expected: "union E {\n  \"\"\"\n  Docs.\n  \"\"\"\n  A\n\n  B\n}\n",
		},
		{
			name: "docs of other nested declarations",
			input: "type T {\n  \"\"\"\n  Docs.\n  \"\"\"\n  type B {}\n\n" +
				"  \"\"\"\n  Docs.\n  \"\"\"\n  union U = B\n}\n",
			expected: "type T {\n  \"\"\"\n  Docs.\n  \"\"\"\n  type B {}\n\n" +
				"  \"\"\"\n  Docs.\n  \"\"\"\n  union U = B\n}\n",
		},
		{
			name:     "names spelled like keywords",
			input:    "union $if { $self; $new { $pub: Int!; $rescue: Int } }",
			expected: "union $if { $self; $new { $pub: Int!; $rescue: Int } }\n",
		},
		{
			name:     "in a type",
			input:    "type T {\n  union E { A;B }\n  union F {\n  C\n  }\n  x: E!\n}",
			expected: "type T {\n  union E { A; B }\n\n  union F {\n    C\n  }\n\n  x: E!\n}\n",
		},
		{
			name:     "in blocks",
			input:    "let f = {\n  union E { A }\n  1\n}\ng { x =>\n  union F { B }\n  x\n}\nh { union G { C } }",
			expected: "let f = {\n  union E { A }\n  1\n}\ng { x =>\n  union F { B }\n  x\n}\nh { union G { C } }\n",
		},
		{
			name:     "braces on another line",
			input:    "union E # one\n{ # two\n  A\n  # three\n  { # four\n    x: Int!\n  }\n}\n",
			expected: "union E { # one\n  # two\n  A {\n    # three\n    # four\n    x: Int!\n  }\n}\n",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			formatted, err := FormatFile([]byte(tt.input))
			require.NoError(t, err)
			require.Equal(t, tt.expected, formatted)
			again, err := FormatFile([]byte(formatted))
			require.NoError(t, err)
			require.Equal(t, formatted, again)

			// It is the same program.
			expanded := func(source string) string {
				file := parseUnionBodyFile(t, source)
				expandUnionBodies(file)
				return strings.ReplaceAll(Format(file), "\n\n", "\n")
			}
			require.Equal(t, expanded(tt.input), expanded(formatted))
		})
	}
}
