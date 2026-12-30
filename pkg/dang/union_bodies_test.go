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

func TestUnionBodyMistakes(t *testing.T) {
	const (
		alternatives = "a union's body only declares its alternatives"
		fields       = "an alternative in a union's body only has fields"
	)
	for _, tt := range []struct {
		name, source string
		want         string
		line, col    int
	}{
		{"empty body", "union E {}", "union E declares no alternatives", 1, 9},
		{"only a comment", "union E {\n  # later\n}", "union E declares no alternatives", 1, 9},
		{"empty fields", "union E { A {} }", "A has no fields: write just its name", 1, 13},
		{"type parameters", "union E[a] { A { x: a } }", "can't have type parameters", 1, 7},
		{"type keyword", "union E { type A {} }", "leave out `type`", 1, 11},
		{"other declarations", "union E {\n  A\n  enum B { C }\n}", alternatives, 3, 3},
		{"a value", "union E {\n  A\n  let b = 1\n}", alternatives, 3, 3},
		{"a field", "union E { a: Int! }", alternatives, 1, 11},
		{"a method", "union E {\n  A\n  f(x: Int!): Int! { x }\n}", alternatives, 3, 3},
		{"a constructor", "union E {\n  A\n  new { self }\n}", alternatives, 3, 3},
		{"statics", "union E {\n  A\n  self { x: Int! }\n}", alternatives, 3, 3},
		{"an expression", "union E {\n  A\n  1 + 2\n}", alternatives, 3, 3},
		{"a call", "union E { A(1) }", "write `Name { field: Type }`", 1, 11},
		{"existing types", "union E { A | B }", "`|` doesn't separate", 1, 11},
		{"a leading bar", "union E {\n  | A\n  | B\n}", "`|` doesn't separate", 2, 3},
		{"an equals sign", "union E { = A }", alternatives, 1, 11},
		{"another module's type", "union E { Lib.A }", alternatives, 1, 11},
		{"a non-null type", "union E { A! }", alternatives, 1, 11},
		{"commas", "union E { A, B }", "a comma doesn't separate a union's alternatives", 1, 12},
		{"nothing between them", "union E { A B }", "put each on its own line", 1, 11},
		{"nothing after fields", "union E { A { x: Int! } B }", "put each on its own line", 1, 11},
		{"a generic alternative", "union E { A[a] { x: a } }", "type parameters or arguments", 1, 11},
		{"an interface", "union E { A implements B { x: Int! } }", alternatives, 1, 11},
		{"a docstring", "union E {\n  \"\"\"\n  Hi.\n  \"\"\"\n  A\n}", "can't have a docstring", 2, 3},
		{"a directive before", "union E { @d A }", "can't have directives", 1, 11},
		{"a directive after", "union E { A @d }", "can't have directives", 1, 11},
		{"a field's default", "union E { A { x: Int! = 1 } }", "can't have a default", 1, 15},
		{"a field's docstring", "union E {\n  A {\n    \"\"\"\n    Hi.\n    \"\"\"\n    x: Int!\n  }\n}", "can't have a docstring", 3, 5},
		{"a field's directive", "union E { A { x: Int! @d } }", "can't have directives", 1, 15},
		{"a private field", "union E { A { let x: Int! } }", "leave out `let`", 1, 15},
		{"a public field", "union E { A { x: Int!; pub y: Int! } }", "leave out `pub`", 1, 24},
		{"a field without a type", "union E { A { x } }", "field x needs a type", 1, 15},
		{"a computed field", "union E { A { x: Int! { 1 } } }", fields, 1, 15},
		{"a record field", "union E { A { x: {{ y: Int! }}! = 1 } }", "can't have a default", 1, 15},
		{"a method among fields", "union E { A { f(x: Int!): Int! { x } } }", fields, 1, 15},
		{"a block field", "union E { A { &f: Int! } }", fields, 1, 15},
		{"a nested type", "union E { A { type B {} } }", fields, 1, 15},
		{"a field's commas", "union E { A { x: Int!, y: Int! } }", "a comma doesn't separate fields", 1, 22},
		{"nested in a type", "type T {\n  union E { A(1) }\n}", "write `Name { field: Type }`", 2, 13},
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

	// Ones the file ends in are reported like any other unclosed brace, not
	// for what they hold.
	for _, source := range []string{
		"union E {", "union E {\n  A", "union E {\n  A {", "union E {\n  A {\n    x: Int!\n", "union E {\n  A { x: Int! }\n",
	} {
		_, err := ParseWithRecovery("bad.dang", []byte(source))
		require.ErrorContains(t, err, "syntax error")
		require.NotContains(t, err.Error(), alternatives, source)
		require.NotContains(t, err.Error(), fields, source)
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
