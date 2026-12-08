package dang

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/dagger/otel-go/oteltestctx"
	"github.com/dagger/testctx"
	"github.com/stretchr/testify/require"
)

func TestMain(m *testing.M) {
	os.Exit(oteltestctx.Main(m))
}

// Both repros from #198 need source-line-based layout to catch up with wrapping.
var formatConvergenceCases = []struct{ name, source, want string }{
	{
		"method body with record and another form",
		`type A {
  total: Int! = 0

  m2: Int! { {{a: 1, b: 2, c: 3, d: 4, e: 5, f: 6, g: 7, h: 8, i: 9, j: 10, k: 11}}; total }
}
`,
		`type A {
  total: Int! = 0

  m2: Int! {
    {{a: 1, b: 2, c: 3, d: 4, e: 5, f: 6, g: 7, h: 8, i: 9, j: 10, k: 11}}
    total
  }
}
`,
	},
	{
		"list of long records",
		`let cases = [
  {{name: "first case with a long enough name", expected: "an error message that pushes the record past the width"}},
  {{name: "second case with a long enough name", expected: "another error message that pushes the record past the width"}},
]
print(cases.length)
`,
		`let cases = [
  {{
    name: "first case with a long enough name",
    expected: "an error message that pushes the record past the width"
  }},
  {{
    name: "second case with a long enough name",
    expected: "another error message that pushes the record past the width"
  }},
]
print(cases.length)
`,
	},
}

func TestFormatConvergence(t *testing.T) {
	for _, tc := range formatConvergenceCases {
		t.Run(tc.name, func(t *testing.T) {
			for _, version := range []Version{Version2_1, Version2_5} {
				got, err := FormatFileWithVersion([]byte(tc.source), version)
				require.NoError(t, err)
				require.Equal(t, tc.want, got)
				again, err := FormatFileWithVersion([]byte(got), version)
				require.NoError(t, err)
				require.Equal(t, got, again)
			}
		})
	}
	t.Run("deeply nested bodies converge", func(t *testing.T) {
		source := "let x = " + strings.Repeat("{ ", 20) +
			"{{a: 1, b: 2, c: 3, d: 4, e: 5, f: 6, g: 7, h: 8, i: 9, j: 10, k: 11}}" +
			strings.Repeat("; 1 }", 20) + "\n"
		got, err := FormatFile([]byte(source))
		require.NoError(t, err)
		again, err := FormatFile([]byte(got))
		require.NoError(t, err)
		require.Equal(t, got, again)
	})
	t.Run("nofmt stays verbatim while other forms settle", func(t *testing.T) {
		kept := "let kept   = {{a:1,b:2}} # nofmt\n"
		got, err := FormatFile([]byte(kept + formatConvergenceCases[1].source))
		require.NoError(t, err)
		require.Equal(t, kept+formatConvergenceCases[1].want, got)
	})
}

var noFmtCommentCases = []struct{ name, source string }{
	{"interior standalone comment", "# nofmt\nlet x = {\n # keep this explanation\n 1\n}\n"},
	{"opening directive and interior trailing comment", "let x = { # nofmt\n # keep this explanation\n 1 # keep this too\n}\n"},
	{"closing directive", "# nofmt\nlet x = {\n # keep this explanation\n 1\n} # nofmt\n"},
	{"comments outside the copied span", "# before\n# nofmt\nlet x = {\n # keep this explanation\n 1\n} # closing comment\n\n# after\n"},
	{"nested form", "let x = {\n  # nofmt\n  let y = {\n   # nested explanation\n   1 # nested trailing\n  }\n  y\n}\n"},
	{"enclosed comments", "# nofmt\nlet xs = [\n {{\n  # record explanation\n  a: 1 # field trailing\n }}, # element trailing\n]\n"},
}

func TestFormatNoFmtComments(t *testing.T) {
	for _, tc := range noFmtCommentCases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := FormatFile([]byte(tc.source))
			require.NoError(t, err)
			require.Equal(t, tc.source, got)
			again, err := FormatFile([]byte(got))
			require.NoError(t, err)
			require.Equal(t, got, again)
		})
	}
}

func TestFormatNoFmtExpressionComments(t *testing.T) {
	for _, closing := range []string{"# nofmt closing", "# outside"} {
		t.Run(closing, func(t *testing.T) {
			source := []byte("# nofmt preceding\n{{\n # interior\n a: 1 # trailing\n}} " + closing + "\n")
			parsed, comments, err := ParseWithComments("nofmt.dang", source)
			require.NoError(t, err)
			file := parsed.(*FileBlock)
			f := &Formatter{
				source:          source,
				comments:        extractComments(source, comments, file),
				commentMap:      comments,
				emittedComments: make(map[int]bool),
			}
			// Exercise the expression path directly, not handleNoFmtForm.
			f.formatNode(file.Forms[0])
			require.True(t, f.emittedComments[3])
			require.True(t, f.emittedComments[4])
			require.False(t, f.emittedComments[1])
			require.False(t, f.emittedComments[5])
			f.emitRemainingComments()
			for _, text := range comments {
				require.Equal(t, 1, strings.Count(f.buf.String(), text), text)
			}
		})
	}
}

var noFmtBoundaryCases = []struct{ name, source, want string }{
	{
		"chained argument",
		"print(\n foo\n .bar(1)\n .baz(2) # nofmt\n)\n",
		"print(\n  foo\n    .bar(1)\n    .baz(2), # nofmt\n)\n",
	},
	{
		"chained record field",
		"let x = {{\n a: foo\n .bar(1)\n .baz(2), # nofmt\n b: 1\n}}\n",
		"let x = {{\n  a: foo\n    .bar(1)\n    .baz(2), # nofmt\n\n  b: 1\n}}\n",
	},
	{
		"selected argument",
		"print(\n foo\n .bar\n .baz # nofmt\n)\n",
		"print(\n  foo\n    .bar\n    .baz, # nofmt\n)\n",
	},
	{
		"literal list element",
		"let xs = [\n  \"\"\"\n   abc\n  \"\"\" # nofmt\n]\n",
		"let xs = [\n  \"\"\"\n    abc\n  \"\"\", # nofmt\n]\n",
	},
	{
		"quoted literal",
		"let x = \"\"\"\n abc\n\"\"\" # nofmt\n",
		"let x = \"\"\"\n  abc\n\"\"\" # nofmt\n",
	},
	{
		"backtick literal",
		"let x = ```\n abc\n``` # nofmt\n",
		"let x = ```\n  abc\n``` # nofmt\n",
	},
}

func TestFormatNoFmtBoundaries(t *testing.T) {
	for _, tc := range noFmtBoundaryCases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := FormatFile([]byte(tc.source))
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
			again, err := FormatFile([]byte(got))
			require.NoError(t, err)
			require.Equal(t, got, again)
			original, err := Parse("original.dang", []byte(tc.source))
			require.NoError(t, err)
			formatted, err := Parse("formatted.dang", []byte(got))
			require.NoError(t, err)
			_, differs := firstASTDifference(original.(Node), formatted.(Node))
			require.False(t, differs, "formatting must keep the original meaning")
		})
	}
}

func chainCommentParentCases() []struct{ name, source, following string } {
	var cases []struct{ name, source, following string }
	for _, chain := range []struct{ name, source string }{
		{"call", "foo\n .bar(1)\n .baz(2)"},
		{"select", "foo\n .bar\n .baz"},
		{"dot apply", "foo\n .{ _ + 1 }\n .{ _ + 2 }"},
	} {
		for _, parent := range []struct{ name, before, after, following string }{
			{"rescue", "let x = foo rescue {\n err: MyError! => ", " else => 0\n}\nprint(x)\n", "else =>"},
			{"case", "let x = case (value) {\n 0 => ", " else => 0\n}\nprint(x)\n", "else =>"},
			{"grouped receiver", "let x = (", ")[0]\nprint(x)\n", ")[0]"},
			{"index operand", "let x = values[(", ")]\nprint(x)\n", ")]"},
			{"unary operand", "let x = -(", ")\nprint(x)\n", "print(x)"},
			{"conditional body", "let x = if (true) {\n ", "} else { 0 }\nprint(x)\n", "else"},
			{"return", "f: Int! {\n return ", " 0\n}\nprint(1)\n", "print(1)"},
		} {
			for _, comment := range []string{"# KEEP", "# nofmt KEEP"} {
				cases = append(cases, struct{ name, source, following string }{
					parent.name + "/" + chain.name + "/" + comment,
					parent.before + chain.source + " " + comment + "\n" + parent.after,
					parent.following,
				})
			}
		}
	}
	for _, parent := range []struct{ name, before, after, following string }{
		{"copied rescue literal", "let x = foo rescue {\n err: MyError! => ", " else => 0\n}\nprint(x)\n", "else =>"},
		{"copied grouped literal", "let x = (", ")[0]\nprint(x)\n", ")[0]"},
	} {
		cases = append(cases, struct{ name, source, following string }{
			parent.name,
			parent.before + "\"\"\"\n abc\n\"\"\" # nofmt KEEP\n" + parent.after,
			parent.following,
		})
	}
	for _, fence := range []string{"\"\"\"", "'''", "```"} {
		for _, comment := range []string{"# KEEP", "# nofmt KEEP"} {
			cases = append(cases, struct{ name, source, following string }{
				"binary left literal/" + fence + "/" + comment,
				"let x = " + fence + "\n abc\n" + fence + " " + comment + "\n + \"def\"\nprint(x)\n",
				"+ \"def\"",
			})
		}
	}
	for _, chain := range []struct{ name, source string }{
		{"call", "foo\n .bar(1)"},
		{"select", "foo\n .bar"},
		{"dot apply", "foo\n .{ _ + 1 }"},
	} {
		for _, suffix := range []string{" + 2", "!", "[0]", " rescue 0", " ?? 0"} {
			cases = append(cases, struct{ name, source, following string }{
				"same-line suffix/" + chain.name + "/" + suffix,
				"let x = " + chain.source + suffix + " # KEEP\nprint(x)\n",
				"print(x)",
			})
		}
	}
	for _, chain := range []struct{ name, source string }{
		{"call", "foo\n .bar(1).baz(2)"},
		{"select", "foo\n .bar.baz"},
		{"dot apply", "foo\n .{ _ + 1 }.{ _ + 2 }"},
	} {
		for _, parent := range []struct{ name, before, after string }{
			{"rescue suffix", "let x = ", " rescue 0\nprint(x)\n"},
			{"condition", "let x = if (", ") { 1 } else { 0 }\nprint(x)\n"},
			{"case condition", "let x = case (", ") { else => 0 }\nprint(x)\n"},
			{"grouped index", "let x = (", ")[0]\nprint(x)\n"},
			{"asserted immediate call", "let x = (", ")!()\nprint(x)\n"},
			{"selection suffix", "let x = ", " .{{field}}\nprint(x)\n"},
			{"binary suffix", "let x = ", " + 2\nprint(x)\n"},
		} {
			for _, comment := range []string{"# KEEP", "# nofmt KEEP"} {
				cases = append(cases, struct{ name, source, following string }{
					"next-line suffix/" + parent.name + "/" + chain.name + "/" + comment,
					parent.before + chain.source + " " + comment + "\n" + parent.after,
					"print(x)",
				})
			}
		}
	}
	for _, fence := range []string{"\"\"\"", "'''", "```"} {
		for _, comment := range []string{"# KEEP", "# nofmt KEEP"} {
			for _, prefix := range []string{"", "enabled\n and "} {
				cases = append(cases, struct{ name, source, following string }{
					"logical operand/" + fence + "/" + comment + "/" + prefix,
					"let x = " + prefix + "actual == " + fence + "\n expected\n" + fence + " " + comment + "\n and enabled\nprint(x)\n",
					"print(x)",
				})
			}
		}
	}
	cases = append(cases, struct{ name, source, following string }{
		"unicode chain with same-line elements",
		"let x = foo\n .bar(\"café\").baz(2) + 2 # KEEP\nprint(x)\n",
		"print(x)",
	})
	cases = append(cases, struct{ name, source, following string }{
		"nested same-line comma owners",
		"print(\n foo(\n  bar\n .baz(1)) # KEEP\n)\nprint(2)\n",
		"print(2)",
	})
	return cases
}

func TestFormatChainCommentParents(t *testing.T) {
	for _, tc := range chainCommentParentCases() {
		t.Run(tc.name, func(t *testing.T) {
			got, err := FormatFile([]byte(tc.source))
			require.NoError(t, err)
			require.Equal(t, 1, strings.Count(got, "KEEP"))
			require.Less(t, strings.Index(got, "KEEP"), strings.Index(got, tc.following))
			again, err := FormatFile([]byte(got))
			require.NoError(t, err)
			require.Equal(t, got, again)
			original, err := Parse("original.dang", []byte(tc.source))
			require.NoError(t, err)
			formatted, err := Parse("formatted.dang", []byte(got))
			require.NoError(t, err)
			_, differs := firstASTDifference(original.(Node), formatted.(Node))
			require.False(t, differs)
		})
	}
}

func TestFormatChainSourceBoundaries(t *testing.T) {
	for _, middle := range []string{".bar(1)", ".bar", ".{ _ + 1 }"} {
		t.Run(middle, func(t *testing.T) {
			source := "let x = foo # root\n " + middle + " # middle\n .baz + 2 # end\nprint(x)\n"
			want := "let x = foo # root\n  " + middle + " # middle\n  .baz + 2 # end\nprint(x)\n"
			got, err := FormatFile([]byte(source))
			require.NoError(t, err)
			require.Equal(t, want, got)
			// Trailing-dot notation moves only the dots, not their comments.
			source = "let x = foo. # root\n " + strings.TrimPrefix(middle, ".") + ". # middle\n baz + 2 # end\nprint(x)\n"
			got, err = FormatFile([]byte(source))
			require.NoError(t, err)
			require.Equal(t, want, got)
		})
	}
}

func TestFormatTrailingCommentWrites(t *testing.T) {
	for _, newline := range []bool{false, true} {
		f := &Formatter{
			indent:          1,
			comments:        []Comment{{Line: 1, Text: "# comment", IsTrailing: true}},
			emittedComments: make(map[int]bool),
		}
		f.write("value")
		f.emitTrailingComment(1)
		f.write(" ")
		f.write("\t")
		if newline {
			f.newline()
			f.writeIndent()
		}
		f.write("+ 1")
		require.Equal(t, "value # comment\n  + 1", trimTrailingWhitespace(f.buf.String()))
	}
	t.Run("nl clears the comment state", func(t *testing.T) {
		f := &Formatter{commentMap: map[int]string{1: "# comment"}, emittedComments: make(map[int]bool)}
		f.write("value")
		f.nl(1)
		f.write("next")
		require.Equal(t, "value # comment\nnext", f.buf.String())
	})
	t.Run("literal contents are not comment emission", func(t *testing.T) {
		f := &Formatter{}
		f.write("\"# literal\"")
		f.write("[0]")
		require.Equal(t, "\"# literal\"[0]", f.buf.String())
	})
}

func TestFormatFixedPoint(t *testing.T) {
	for _, tc := range []struct {
		name    string
		outputs []string
		want    string
		err     string
	}{
		{"already stable", []string{"a"}, "a", ""},
		{"settles", []string{"b", "c", "c"}, "c", ""},
		{"cycle to input", []string{"b", "a"}, "", "cycle detected after 2 passes"},
		{"cycle after prefix", []string{"b", "c", "b"}, "", "cycle detected after 3 passes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			got, err := formatFixedPoint("a", func(source string) (string, error) {
				if calls == 0 {
					require.Equal(t, "a", source)
				} else {
					require.Equal(t, tc.outputs[calls-1], source)
				}
				require.Less(t, calls, len(tc.outputs))
				out := tc.outputs[calls]
				calls++
				return out, nil
			})
			if tc.err == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.err)
			}
			require.Equal(t, tc.want, got)
			require.Equal(t, len(tc.outputs), calls)
		})
	}
	t.Run("converges on last permitted pass", func(t *testing.T) {
		calls := 0
		got, err := formatFixedPoint("a", func(source string) (string, error) {
			calls++
			if calls == maxFormatPasses {
				return source, nil
			}
			return source + "x", nil
		})
		require.NoError(t, err)
		require.Equal(t, "a"+strings.Repeat("x", maxFormatPasses-1), got)
		require.Equal(t, maxFormatPasses, calls)
	})
	t.Run("pass limit", func(t *testing.T) {
		calls := 0
		got, err := formatFixedPoint("a", func(source string) (string, error) {
			calls++
			return source + "x", nil
		})
		require.ErrorContains(t, err, "did not converge after")
		require.Empty(t, got)
		require.Equal(t, maxFormatPasses, calls)
	})
	t.Run("error on later pass", func(t *testing.T) {
		failure := errors.New("cannot parse intermediate output")
		calls := 0
		got, err := formatFixedPoint("a", func(source string) (string, error) {
			calls++
			if calls == 1 {
				return "b", nil
			}
			return "", failure
		})
		require.ErrorIs(t, err, failure)
		require.Empty(t, got)
		require.Equal(t, 2, calls)
	})
}

type FormatSuite struct{}

func TestFormat(tT *testing.T) {
	testctx.New(tT,
		oteltestctx.WithTracing[*testing.T](),
	).RunTests(FormatSuite{})
}

func (FormatSuite) TestChainFormatting(ctx context.Context, t *testctx.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name: "chain with multiline block stays on one line",
			input: `pub x = foo.map { a =>
  body
}`,
			expected: `pub x = foo.map { a =>
  body
}
`,
		},
		{
			name: "multiline chain preserves line breaks",
			input: `pub x = foo
  .bar
  .baz`,
			expected: `pub x = foo
  .bar
  .baz
`,
		},
		{
			name:  "single-line chain stays single-line",
			input: `pub x = foo.bar.baz`,
			expected: `pub x = foo.bar.baz
`,
		},
		{
			name: "field access in chain arg is not split",
			input: `pub x = foo.
  withExec(["is-semver", version], expect: ReturnType.ANY).
  exitCode`,
			expected: `pub x = foo
  .withExec(["is-semver", version], expect: ReturnType.ANY)
  .exitCode
`,
		},
		{
			name: "nested multiline block args stay on one line",
			input: `doubled_nested: [[Int!]!]! = nested.map { inner =>
  inner.map { x => x * 2 }
}`,
			expected: `doubled_nested: [[Int!]!]! = nested.map { inner =>
  inner.map { x => x * 2 }
}
`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(ctx context.Context, t *testctx.T) {
			result, err := FormatFile([]byte(tt.input))
			require.NoError(t, err)
			require.Equal(t, tt.expected, result)
		})
	}
}

func (FormatSuite) TestDotBlockChainFormatting(ctx context.Context, t *testctx.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:  "single-line dot-block chain stays single-line",
			input: `pub x = 3.{ _ + 1 }.{ _ * 10 }`,
			expected: `pub x = 3.{ _ + 1 }.{ _ * 10 }
`,
		},
		{
			name: "multiline dot-block body splits the whole chain",
			input: `pub x = Container("app").{ mountCache(_, "/registry", "regCache") }.{
  prepareToolchain(
    _,
    "x86_64",
  )
}.withEnvVariable("CARGO_TARGET_DIR", "/work/target").{
  mountCache(
    _,
    "/target",
    "tgtCache",
  )
}`,
			expected: `pub x = Container("app")
  .{ mountCache(_, "/registry", "regCache") }
  .{
    prepareToolchain(
      _,
      "x86_64",
    )
  }
  .withEnvVariable("CARGO_TARGET_DIR", "/work/target")
  .{
    mountCache(
      _,
      "/target",
      "tgtCache",
    )
  }
`,
		},
		{
			name: "dot-block on next line splits the chain",
			input: `pub x = foo
  .{ bar(_) }
  .baz`,
			expected: `pub x = foo
  .{ bar(_) }
  .baz
`,
		},
		{
			name: "regular block arg chain keeps closing brace attached",
			input: `pub x = foo.store { x =>
  x + 10
}.get(5)`,
			expected: `pub x = foo.store { x =>
  x + 10
}.get(5)
`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(ctx context.Context, t *testctx.T) {
			result, err := FormatFile([]byte(tt.input))
			require.NoError(t, err)
			require.Equal(t, tt.expected, result)
		})
	}
}

func (FormatSuite) TestVisibilityFormatting(ctx context.Context, t *testctx.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "pub stripped from typed field",
			input:    "pub x: Int! = 1",
			expected: "x: Int! = 1\n",
		},
		{
			name:     "pub stripped from type-only field",
			input:    "type T {\n  pub x: Int!\n}",
			expected: "type T {\n  x: Int!\n}\n",
		},
		{
			name:     "pub stripped from method",
			input:    "type T {\n  pub greet: String! { \"hi\" }\n}",
			expected: "type T {\n  greet: String! { \"hi\" }\n}\n",
		},
		{
			name:     "pub stripped from method with args",
			input:    "type T {\n  pub add(x: Int!): Int! { x }\n}",
			expected: "type T {\n  add(x: Int!): Int! { x }\n}\n",
		},
		{
			// The bare name = value form has no type annotation, so dropping the
			// keyword would re-parse as a reassignment. pub must be preserved.
			name:     "pub kept on value-only field",
			input:    "pub x = 1",
			expected: "pub x = 1\n",
		},
		{
			name:     "let preserved as private marker",
			input:    "type T {\n  let secret: String! = \"x\"\n}",
			expected: "type T {\n  let secret: String! = \"x\"\n}\n",
		},
		{
			// `= { ... }` is a default evaluated once; dropping the `=` would
			// turn it into a computed field, evaluated on every read.
			name:     "typed block default keeps its =",
			input:    "type T {\n  n: Int! = 1\n  let a: Int! = { n + 1 }\n}",
			expected: "type T {\n  n: Int! = 1\n\n  let a: Int! = { n + 1 }\n}\n",
		},
		{
			name:     "typed multi-line block default keeps its =",
			input:    "type T {\n  let a: Int! = {\n    let x = 1\n    x + 1\n  }\n}",
			expected: "type T {\n  let a: Int! = {\n    let x = 1\n    x + 1\n  }\n}\n",
		},
		{
			name:     "computed field stays computed",
			input:    "type T {\n  let a: Int! { 2 }\n}",
			expected: "type T {\n  let a: Int! { 2 }\n}\n",
		},
		{
			// A body-less signature keeps its block parameter's `&` syntax.
			name:     "interface method block param",
			input:    "interface I {\n  visit(x: Int!, &f(a: Int!): String!): String!\n  run(&g: Int!): Int!\n}",
			expected: "interface I {\n  visit(x: Int!, &f(a: Int!): String!): String!\n  run(&g: Int!): Int!\n}\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(ctx context.Context, t *testctx.T) {
			result, err := FormatFile([]byte(tt.input))
			require.NoError(t, err)
			require.Equal(t, tt.expected, result)
		})
	}
}

func (FormatSuite) TestUnicodeSourcePreservation(ctx context.Context, t *testctx.T) {
	tests := []struct {
		name  string
		input string
	}{
		{
			name:  "template containing multibyte characters",
			input: "let x = `é — 😀 ${name}` + `!`",
		},
		{
			name:  "template after multibyte characters",
			input: "let x = `publish — ` + `the lease is required (${oldHead}).`",
		},
		{
			name:  "template after unicode string",
			input: "let x = \"é😀\" + `hello ${name}`",
		},
		{
			name:  "multiline template followed by unicode template",
			input: "let x = ```\nhello ${name}\n``` + `世界 ${name}`",
		},
		{
			name:  "triple quoted string after unicode",
			input: "let x = \"é\" + \"\"\"世界\"\"\"",
		},
		{
			name:  "nofmt preserves unicode node",
			input: "#nofmt\nlet x=\"é — 😀\" + foo.bar()\nlet y = 1",
		},
		{
			name:  "nofmt preserves multiline unicode node",
			input: "#nofmt\nlet x=foo(\n  \"世界😀\")\nlet y = 1",
		},
		{
			name:  "trailing nofmt preserves unicode node",
			input: "let x=\"é — 😀\" + foo.bar() #nofmt",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(ctx context.Context, t *testctx.T) {
			formatted, err := FormatFile([]byte(tt.input))
			require.NoError(t, err)
			require.Equal(t, tt.input+"\n", formatted)

			again, err := FormatFile([]byte(formatted))
			require.NoError(t, err, "formatted source must still parse")
			require.Equal(t, formatted, again, "formatting must be idempotent")
		})
	}
}

func (FormatSuite) TestTemplateFormatting(ctx context.Context, t *testctx.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "single-line literal",
			input:    "pub x = `hello world`",
			expected: "pub x = `hello world`\n",
		},
		{
			name:     "single-line with interpolation",
			input:    "pub name = \"Ada\"\npub x = `hello ${name}!`",
			expected: "pub name = \"Ada\"\npub x = `hello ${name}!`\n",
		},
		{
			name: "single-line interpolation comment is preserved",
			input: "pub name = \"Ada\"\npub greeting = `hello ${ # keep the explanation\n" +
				"  name\n}`",
			expected: "pub name = \"Ada\"\npub greeting = `hello ${ # keep the explanation\n" +
				"  name\n}`\n",
		},
		{
			name:     "lone dollar stays literal",
			input:    "pub x = `issue $5`",
			expected: "pub x = `issue $5`\n",
		},
		{
			name:     "escaped dollar braces stays literal",
			input:    "pub x = `issue \\${foo}`",
			expected: "pub x = `issue \\${foo}`\n",
		},
		{
			name:     "backslash stays literal",
			input:    "pub x = `\\d+`",
			expected: "pub x = `\\d+`\n",
		},
		{
			name:     "literal dollar-brace via escape",
			input:    `pub x = ` + "`prefix \\${name} suffix`",
			expected: `pub x = ` + "`prefix \\${name} suffix`\n",
		},
		{
			name: "multi-line flush content stays flush",
			input: "pub x = ```\n" +
				"hello\n" +
				"```",
			expected: "pub x = ```\n" +
				"hello\n" +
				"```\n",
		},
		{
			name: "multi-line indented content keeps one step indent, closing flush",
			input: "pub x = ```\n" +
				"  indented\n" +
				"  body\n" +
				"  ```",
			expected: "pub x = ```\n" +
				"  indented\n" +
				"  body\n" +
				"```\n",
		},
		{
			name: "multi-line content above outer scope gets one step indent, closing at outer scope",
			input: "type Foo {\n" +
				"\tpub x = ```\n" +
				"\t\tindented\n" +
				"\t\tbody\n" +
				"\t\t```\n" +
				"}",
			expected: "type Foo {\n" +
				"  pub x = ```\n" +
				"    indented\n" +
				"    body\n" +
				"  ```\n" +
				"}\n",
		},
		{
			name: "multi-line flush content stays flush when nested",
			input: "type Foo {\n" +
				"\tpub x = ```\n" +
				"\tflush\n" +
				"\t```\n" +
				"}",
			expected: "type Foo {\n" +
				"  pub x = ```\n" +
				"  flush\n" +
				"  ```\n" +
				"}\n",
		},
		{
			name: "multi-line with lang tag",
			input: "pub x = ```go\n" +
				"  func main() {}\n" +
				"  ```",
			expected: "pub x = ```go\n" +
				"  func main() {}\n" +
				"```\n",
		},
		{
			name: "multi-line with interpolation",
			input: "pub who = \"world\"\n" +
				"pub x = ```\n" +
				"  hello ${who}!\n" +
				"  ```",
			expected: "pub who = \"world\"\n" +
				"pub x = ```\n" +
				"  hello ${who}!\n" +
				"```\n",
		},
		{
			name: "multi-line interpolation comment is preserved",
			input: "pub who = \"world\"\n" +
				"pub x = ```\n" +
				"  hello ${ # who to greet\n" +
				"    who\n" +
				"  }!\n" +
				"  ```",
			expected: "pub who = \"world\"\n" +
				"pub x = ```\n" +
				"  hello ${ # who to greet\n" +
				"    who\n" +
				"  }!\n" +
				"```\n",
		},
		{
			name: "multi-line fence bumping preserved",
			input: "pub x = ````\n" +
				"```go\n" +
				"func main() {}\n" +
				"```\n" +
				"````",
			expected: "pub x = ````\n" +
				"```go\n" +
				"func main() {}\n" +
				"```\n" +
				"````\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(ctx context.Context, t *testctx.T) {
			result, err := FormatFile([]byte(tt.input))
			require.NoError(t, err)
			require.Equal(t, tt.expected, result)
		})
	}
}

func (FormatSuite) TestBlankLines(ctx context.Context, t *testctx.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name: "no blank lines between simple assignments",
			input: `pub x = 1
pub y = 2
pub z = 3`,
			expected: `pub x = 1
pub y = 2
pub z = 3
`,
		},
		{
			name: "no blank lines between asserts",
			input: `assert { x == 1 }
assert { y == 2 }`,
			expected: `assert { x == 1 }
assert { y == 2 }
`,
		},
		{
			name: "blank lines around function definitions",
			input: `pub x = 1
foo: Int! { 42 }
pub y = 2`,
			expected: `pub x = 1

foo: Int! { 42 }

pub y = 2
`,
		},
		{
			name: "preserves user-added blank lines",
			input: `pub x = 1

pub y = 2`,
			expected: `pub x = 1

pub y = 2
`,
		},
		{
			name: "blank line between comment and code preserved",
			input: `# comment

pub x = 1`,
			expected: `# comment

pub x = 1
`,
		},
		{
			name: "comment hugging code stays hugging",
			input: `# comment
pub x = 1`,
			expected: `# comment
pub x = 1
`,
		},
		{
			name: "blank lines before closing brace are removed",
			input: `pub foo: String {
  let x = 1

  x

}`,
			expected: `foo: String {
  let x = 1

  x
}
`,
		},
		{
			name: "blank lines before nested closing braces are removed",
			input: `pub bar: String {
  let y = 2

  if (y) {
    y

  }

}`,
			expected: `bar: String {
  let y = 2

  if (y) {
    y
  }
}
`,
		},
		{
			name: "blank lines before closing bracket are removed",
			input: `pub items = [
  1,
  2,

]`,
			expected: `pub items = [
  1,
  2,
]
`,
		},
		{
			name: "blank line before comment kept, blank before brace removed",
			input: `pub foo: String {
  x

  # tail

}`,
			expected: `foo: String {
  x

  # tail
}
`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(ctx context.Context, t *testctx.T) {
			result, err := FormatFile([]byte(tt.input))
			require.NoError(t, err)
			require.Equal(t, tt.expected, result)
		})
	}
}

// A type's body is laid out like any block: empty is `{}`, and written on
// one line it stays there. A one-line declaration, like a bare scalar or a
// union, keeps the blank lines written around it.
func (FormatSuite) TestOneLineTypes(ctx context.Context, t *testctx.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "empty body",
			input:    "type Add {\n}\n",
			expected: "type Add {}\n",
		},
		{
			name:     "one-line body stays",
			input:    "type Show { filter: Filter!; n: Int! = 3 } # trailing\n",
			expected: "type Show { filter: Filter!; n: Int! = 3 } # trailing\n",
		},
		{
			name:     "multi-line body stays",
			input:    "type Show {\n  filter: Filter!\n}\n",
			expected: "type Show {\n  filter: Filter!\n}\n",
		},
		{
			name:     "empty body with a comment stays open",
			input:    "type Later {\n  # nothing yet\n}\nunion U = Later\n",
			expected: "type Later {\n  # nothing yet\n}\n\nunion U = Later\n",
		},
		{
			name:     "empty interface with a comment stays open",
			input:    "interface Later {\n  # nothing yet\n}\nlet x = 1\n",
			expected: "interface Later {\n  # nothing yet\n}\n\nlet x = 1\n",
		},
		{
			name:     "one-line body too long expands",
			input:    "type MinePage { repo: String!; login: String!; prs: [PR!]!; total: Int!; next: String }\n",
			expected: "type MinePage {\n  repo: String!\n  login: String!\n  prs: [PR!]!\n  total: Int!\n  next: String\n}\n",
		},
		{
			name:     "prefix directive spans lines",
			input:    "type A {}\n@deprecated\ntype B {}\ntype C {}\n",
			expected: "type A {}\n\n@deprecated\ntype B {}\n\ntype C {}\n",
		},
		{
			name:     "comment above a one-line type adds no blank line",
			input:    "type Add { id: Int! }\n# Toggle flips.\ntype Toggle { id: Int! }\npub y = 1\n# about B\ntype B { y: Int! }\n",
			expected: "type Add { id: Int! }\n# Toggle flips.\ntype Toggle { id: Int! }\npub y = 1\n# about B\ntype B { y: Int! }\n",
		},
		{
			name: "one-line declarations keep their spacing",
			input: `type Add {}
type Toggle { id: Int! }
union Msg = Add | Toggle
interface Named {}
type Big {
  a: Int!
}
"""
Documented.
"""
type Doc {}
`,
			expected: `type Add {}
type Toggle { id: Int! }
union Msg = Add | Toggle
interface Named {}

type Big {
  a: Int!
}

"""
Documented.
"""
type Doc {}
`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(ctx context.Context, t *testctx.T) {
			result, err := FormatFile([]byte(tt.input))
			require.NoError(t, err)
			require.Equal(t, tt.expected, result)
			again, err := FormatFile([]byte(result))
			require.NoError(t, err)
			require.Equal(t, result, again)
		})
	}
}

func (FormatSuite) TestStringFormatting(ctx context.Context, t *testctx.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "single-quoted string stays single-quoted",
			input:    `pub x = "hello world"`,
			expected: "pub x = \"hello world\"\n",
		},
		{
			name:     "long single-quoted string stays single-quoted",
			input:    `pub x = "this is a very long string that should not be converted to triple quotes"`,
			expected: "pub x = \"this is a very long string that should not be converted to triple quotes\"\n",
		},
		{
			name: "triple-quoted flush content stays flush",
			input: `pub x = """
hello
world
"""`,
			expected: "pub x = \"\"\"\nhello\nworld\n\"\"\"\n",
		},
		{
			name: "triple-quoted indented content keeps one step indent, closing flush",
			input: `pub x = """
  indented
  body
  """`,
			expected: "pub x = \"\"\"\n  indented\n  body\n\"\"\"\n",
		},
		{
			name: "triple-quoted content above outer scope gets one step indent, closing at outer scope",
			input: "type Foo {\n" +
				"\tpub x = \"\"\"\n" +
				"\t\tindented\n" +
				"\t\tbody\n" +
				"\t\t\"\"\"\n" +
				"}",
			expected: "type Foo {\n" +
				"  pub x = \"\"\"\n" +
				"    indented\n" +
				"    body\n" +
				"  \"\"\"\n" +
				"}\n",
		},
		{
			name: "triple-quoted with empty lines has no trailing whitespace",
			input: `type Foo {
	pub x = """
	First paragraph.

	Second paragraph.
	"""
}`,
			expected: "type Foo {\n  pub x = \"\"\"\n  First paragraph.\n\n  Second paragraph.\n  \"\"\"\n}\n",
		},
		{
			name:     "triple-quoted inline stays inline",
			input:    `pub x = """hello"""`,
			expected: "pub x = \"\"\"hello\"\"\"\n",
		},
		{
			name:     "text before the closing fence keeps its indent",
			input:    "pub x = \"\"\"\n    first\n    last\"\"\"",
			expected: "pub x = \"\"\"\n  first\n  last\"\"\"\n",
		},
		{
			name:     "template text before the closing fence keeps its indent",
			input:    "pub x = ```\n    first\n    ${1}```",
			expected: "pub x = ```\n  first\n  ${1}```\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(ctx context.Context, t *testctx.T) {
			result, err := FormatFile([]byte(tt.input))
			require.NoError(t, err)
			require.Equal(t, tt.expected, result)
		})
	}
}

func (FormatSuite) TestFloatFormatting(ctx context.Context, t *testctx.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "preserves decimal notation",
			input:    `pub x = 3.14159`,
			expected: "pub x = 3.14159\n",
		},
		{
			name:     "preserves scientific notation",
			input:    `pub x = 1.5e10`,
			expected: "pub x = 1.5e10\n",
		},
		{
			name:     "preserves negative exponent",
			input:    `pub x = 1.0e-5`,
			expected: "pub x = 1.0e-5\n",
		},
		{
			name:     "preserves trailing zero",
			input:    `pub x = 42.0`,
			expected: "pub x = 42.0\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(ctx context.Context, t *testctx.T) {
			result, err := FormatFile([]byte(tt.input))
			require.NoError(t, err)
			require.Equal(t, tt.expected, result)
		})
	}
}

func (FormatSuite) TestUnaryMinusFormatting(ctx context.Context, t *testctx.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "negative int literal",
			input:    `pub x = -5`,
			expected: "pub x = -5\n",
		},
		{
			name:     "negative float literal",
			input:    `pub x = -3.14`,
			expected: "pub x = -3.14\n",
		},
		{
			name:     "negation of identifier",
			input:    `pub x = -y`,
			expected: "pub x = -y\n",
		},
		{
			name:     "negation of parenthesized expression",
			input:    `pub x = -(a + b)`,
			expected: "pub x = -(a + b)\n",
		},
		{
			name:     "subtraction of negative literal",
			input:    `pub x = a - -1`,
			expected: "pub x = a - -1\n",
		},
		{
			name:     "list of negative literals",
			input:    `pub x = [-1, -2, -3]`,
			expected: "pub x = [-1, -2, -3]\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(ctx context.Context, t *testctx.T) {
			result, err := FormatFile([]byte(tt.input))
			require.NoError(t, err)
			require.Equal(t, tt.expected, result)
		})
	}
}

func (FormatSuite) TestEmptyCallFormatting(ctx context.Context, t *testctx.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "constructor",
			input:    `pub x = P()`,
			expected: "pub x = P\n",
		},
		{
			name:     "inline constructor calls",
			input:    `pub x = [P(), constructors.p(), constructors[0]()]`,
			expected: "pub x = [P, constructors.p, constructors[0]]\n",
		},
		{
			name:     "lowercase alias",
			input:    `pub x = make()`,
			expected: "pub x = make\n",
		},
		{
			name:     "chain root",
			input:    "pub x = P()\n  .runners\n  .length",
			expected: "pub x = P\n  .runners\n  .length\n",
		},
		{
			name:     "chain element",
			input:    "pub x = constructors\n  .p()\n  .runners.length",
			expected: "pub x = constructors\n  .p\n  .runners\n  .length\n",
		},
		{
			name:     "reference operand keeps its call",
			input:    `pub x = &factory()`,
			expected: "pub x = &factory()\n",
		},
		{
			name:     "grouped reference operand keeps its call",
			input:    `pub x = &(factory())`,
			expected: "pub x = &(factory())\n",
		},
		{
			name:     "reference still elides receiver calls",
			input:    `pub x = &factory().f()`,
			expected: "pub x = &factory.f()\n",
		},
		{
			name:     "multiline reference keeps only its operand call",
			input:    "pub x = &factory()\n  .f()",
			expected: "pub x = &factory\n  .f()\n",
		},
		{
			name:     "asserted callee keeps its operand call",
			input:    `pub x = factory()!()`,
			expected: "pub x = factory()!()\n",
		},
		{
			name:     "bare autocall stays bare",
			input:    `pub x = P`,
			expected: "pub x = P\n",
		},
		{
			name:     "block argument already makes call explicit",
			input:    `pub x = make() { 1 }`,
			expected: "pub x = make { 1 }\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(ctx context.Context, t *testctx.T) {
			result, err := FormatFile([]byte(tt.input))
			require.NoError(t, err)
			require.Equal(t, tt.expected, result)
			again, err := FormatFile([]byte(result))
			require.NoError(t, err)
			require.Equal(t, result, again)
		})
	}
}

// Nullable fields without defaults are optional for both explicit calls and
// auto-calling. Check that eliding () keeps evaluation, including fallback paths.
func TestFormatConstructorCalls(t *testing.T) {
	const source = `type Q {
  n: Int! = 1
}

type P {
  runners: [String!]! = []
  coverage: Q
}

let maybe: P = null
let make = &P
print((maybe ?? P()).runners.length)
print((if (false) { maybe! } else { P() }).runners.length)
print(make().runners.length)
print(P()
  .runners
  .length)
`
	original, err := evalWithContext(t, t.Context(), source)
	require.NoError(t, err)
	require.Equal(t, "0\n0\n0\n0\n", original)

	for _, version := range []Version{Version2_1, CurrentVersion} {
		formatted, err := FormatFileWithVersion([]byte(source), version)
		require.NoError(t, err)
		require.NotContains(t, formatted, "P()")
		require.NotContains(t, formatted, "make()")
		actual, err := evalWithContext(t, t.Context(), formatted)
		require.NoError(t, err)
		require.Equal(t, original, actual)
	}

	// Force a syntax-changing migration so it cannot just return the input.
	migrated, err := MigrateSource("constructor.dang", []byte(source+"let text = \"${HOME}\"\n"), Version2_1, Version2_5)
	require.NoError(t, err)
	require.NotContains(t, migrated, "P()")
	actual, err := evalWithContext(t, t.Context(), migrated)
	require.NoError(t, err)
	require.Equal(t, original, actual)
}

// `f!()` calls the asserted function; `f!` asserts what auto-calling `f`
// returns, so the formatter must keep the empty parentheses.
func (FormatSuite) TestNonNullAssertCallFormatting(ctx context.Context, t *testctx.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "asserted call without arguments",
			input:    `pub x = fs[0]!()`,
			expected: "pub x = fs[0]!()\n",
		},
		{
			name:     "asserted call with arguments",
			input:    `pub x = fs[0]!(x: 1)`,
			expected: "pub x = fs[0]!(x: 1)\n",
		},
		{
			name:     "assertion without a call",
			input:    `pub x = fs[0]!`,
			expected: "pub x = fs[0]!\n",
		},
		{
			name:     "asserted call inline",
			input:    `pub x = [fs[0]!(), g!()]`,
			expected: "pub x = [fs[0]!(), g!()]\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(ctx context.Context, t *testctx.T) {
			result, err := FormatFile([]byte(tt.input))
			require.NoError(t, err)
			require.Equal(t, tt.expected, result)
		})
	}
}

func (FormatSuite) TestBlockArgFormatting(ctx context.Context, t *testctx.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "single-line block arg stays single-line",
			input:    `pub x = foo.map { x => x * 2 }`,
			expected: "pub x = foo.map { x => x * 2 }\n",
		},
		{
			name: "multiline block arg keeps chain on one line",
			input: `pub x = foo.map { x =>
  x * 2
}`,
			expected: `pub x = foo.map { x =>
  x * 2
}
`,
		},
		{
			name:     "no empty parens before block arg",
			input:    `pub x = foo.map { x => x }`,
			expected: "pub x = foo.map { x => x }\n",
		},
		{
			name: "list hugging the braces stays hugged",
			input: `pub x = p {[
  a
  b
]}`,
			expected: `pub x = p {[
  a,
  b,
]}
`,
		},
		{
			name: "hugged lists nest and keep comments and same-line elements",
			input: `pub x = div(class: "x") {[
  h1("hi"), h2("there") # same line
  ul {[
    li("one"),
  ]},
  # before p
  p("end"),
]}`,
			expected: `pub x = div(class: "x") {[
  h1("hi"), h2("there"), # same line
  ul {[
    li("one"),
  ]},
  # before p
  p("end"),
]}
`,
		},
		{
			name: "list with space inside the braces is a block's form",
			input: `pub x = p { [
  a,
] }`,
			expected: `pub x = p {
  [
    a,
  ]
}
`,
		},
		{
			name: "list hugging only the opening brace is a block's form",
			input: `pub x = p {[
  a,
]
}`,
			expected: `pub x = p {
  [
    a,
  ]
}
`,
		},
		{
			name: "hugged list with its elements on one line stays hugged",
			input: `pub x = div {[
  h1("hi"), h2("there")
]}`,
			expected: `pub x = div {[
  h1("hi"), h2("there"),
]}
`,
		},
		{
			name: "comments after a hugged list's last element stay inside",
			input: `pub x = div {[
  ul {[
    li(1),
    # li(2),
  ]},
  p("end"),
  # p("more"),
]}`,
			expected: `pub x = div {[
  ul {[
    li(1),
    # li(2),
  ]},
  p("end"),
  # p("more"),
]}
`,
		},
		{
			name:     "one-line hugged list keeps its usual spacing",
			input:    `pub x = p {[a, b]}`,
			expected: "pub x = p { [a, b] }\n",
		},
		{
			name: "block with params doesn't hug",
			input: `pub x = xs.map { x => [
  x,
] }`,
			expected: `pub x = xs.map { x =>
  [
    x,
  ]
}
`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(ctx context.Context, t *testctx.T) {
			result, err := FormatFile([]byte(tt.input))
			require.NoError(t, err)
			require.Equal(t, tt.expected, result)
			again, err := FormatFile([]byte(result))
			require.NoError(t, err)
			require.Equal(t, result, again)
		})
	}
}

func (FormatSuite) TestConstructorBlockParamFormatting(ctx context.Context, t *testctx.T) {
	input := `type Loop {
  new(&condition(x: Int!): Boolean!) {
    self
  }
}`
	expected := `type Loop {
  new(&condition(x: Int!): Boolean!) {
    self
  }
}
`

	result, err := FormatFile([]byte(input))
	require.NoError(t, err)
	require.Equal(t, expected, result)
}

func (FormatSuite) TestDefaultBlockFormatting(ctx context.Context, t *testctx.T) {
	input := `div(class: String = null, &children(): [Int!]! ={[]}): Int! { 1 }

twice(n: Int!, &f(x: Int!): Int! = {x=>x*2}): Int! { f(n) }

interface Wraps {
  wrap(&body(): Int!   =   { 0 }): Int!
}

type Loop {
  new(&condition(x: Int!): Boolean! = { x => true }) {
    self
  }
}`
	expected := `div(class: String = null, &children: [Int!]! = { [] }): Int! { 1 }

twice(n: Int!, &f(x: Int!): Int! = { x => x * 2 }): Int! { f(n) }

interface Wraps {
  wrap(&body: Int! = { 0 }): Int!
}

type Loop {
  new(&condition(x: Int!): Boolean! = { x => true }) {
    self
  }
}
`

	result, err := FormatFile([]byte(input))
	require.NoError(t, err)
	require.Equal(t, expected, result)
}

func (FormatSuite) TestTypeParamFormatting(ctx context.Context, t *testctx.T) {
	input := `sortBy[a,k:Ordered](xs: [a!]!, &key(item: a!): k!): [a!]! { xs }

type Box {
  let  first[ b : Ordered & Ordered ]: [b!]! { [] }
}`
	expected := `sortBy[a, k: Ordered](xs: [a!]!, &key(item: a!): k!): [a!]! { xs }

type Box {
  let first[b: Ordered & Ordered]: [b!]! { [] }
}
`

	result, err := FormatFile([]byte(input))
	require.NoError(t, err)
	require.Equal(t, expected, result)
}

func (FormatSuite) TestFunctionRefFormatting(ctx context.Context, t *testctx.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "symbol",
			input:    `pub x = &foo`,
			expected: "pub x = &foo\n",
		},
		{
			name:     "field selection",
			input:    `pub y = &self.foo`,
			expected: "pub y = &self.foo\n",
		},
		{
			name: "constructor assignment",
			input: `type DeferredCondition {
  let condition: Boolean! { true }

  new(&condition: Boolean!) {
    self.condition = &condition
    self
  }
}`,
			expected: `type DeferredCondition {
  let condition: Boolean! { true }

  new(&condition: Boolean!) {
    self.condition = &condition
    self
  }
}
`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(ctx context.Context, t *testctx.T) {
			result, err := FormatFile([]byte(tt.input))
			require.NoError(t, err)
			require.Equal(t, tt.expected, result)
		})
	}
}

func (FormatSuite) TestParameterDocstrings(ctx context.Context, t *testctx.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name: "parameter docstrings force multiline and stay with params",
			input: `readFile(
	"""
	Relative path within the workspace
	"""
	filePath: String!,
	"""
	Line offset to start reading from
	"""
	offset: Int! = 0
): String! {
	filePath
}`,
			expected: `readFile(
  """
  Relative path within the workspace
  """
  filePath: String!,
  """
  Line offset to start reading from
  """
  offset: Int! = 0,
): String! {
  filePath
}
`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(ctx context.Context, t *testctx.T) {
			result, err := FormatFile([]byte(tt.input))
			require.NoError(t, err)
			require.Equal(t, tt.expected, result)
		})
	}
}

func (FormatSuite) TestIndentation(ctx context.Context, t *testctx.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name: "uses two spaces for indentation",
			input: `type Foo {
  x: Int!
}`,
			expected: `type Foo {
  x: Int!
}
`,
		},
		{
			name: "nested indentation",
			input: `type Foo {
  bar: Int! {
    42
  }
}`,
			expected: `type Foo {
  bar: Int! {
    42
  }
}
`,
		},
		{
			name: "nested enum closing brace stays indented",
			input: `check: Void {
  enum Outcome {
    PASSED
    FAILED
  }
  null
}`,
			expected: `check: Void {
  enum Outcome {
    PASSED
    FAILED
  }
  null
}
`,
		},
		{
			name: "nested type declarations keep source order",
			input: `check: Void {
  type ParseResultChild {
    name: String!
  }
  type ParseResult {
    children: [ParseResultChild!]
  }
  null
}`,
			expected: `check: Void {
  type ParseResultChild {
    name: String!
  }
  type ParseResult {
    children: [ParseResultChild!]
  }
  null
}
`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(ctx context.Context, t *testctx.T) {
			result, err := FormatFile([]byte(tt.input))
			require.NoError(t, err)
			require.Equal(t, tt.expected, result)
		})
	}
}

func (FormatSuite) TestCommentsInLists(ctx context.Context, t *testctx.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name: "comment before list element stays inside list",
			input: `pub x = [
	# comment inside list
	"a",
	"b"
]`,
			expected: `pub x = [
  # comment inside list
  "a",
  "b",
]
`,
		},
		{
			name: "trailing comment on list element",
			input: `pub x = [
	"a", # trailing comment
	"b"
]`,
			expected: `pub x = [
  "a", # trailing comment
  "b",
]
`,
		},
		{
			name: "comment after the last element stays inside the list",
			input: `pub x = [
  "a",
  # "b",
]
pub y = 1`,
			expected: `pub x = [
  "a",
  # "b",
]
pub y = 1
`,
		},
		{
			name: "multi-line element adds no blank line after it",
			input: `pub x = [
  f(
    1,
  ),
  g(2),

  h(
    3,
  ),
  # c
  i(4),
]`,
			expected: `pub x = [
  f(
    1,
  ),
  g(2),

  h(
    3,
  ),
  # c
  i(4),
]
`,
		},
		{
			name: "comment in directive list arg",
			input: `source: Directory! @ignorePatterns(patterns: [
	# TODO: respecting .gitignore would be nice
	"Session.vim"
	"dang"
])`,
			expected: `source: Directory! @ignorePatterns(patterns: [
  # TODO: respecting .gitignore would be nice
  "Session.vim",
  "dang",
])
`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(ctx context.Context, t *testctx.T) {
			result, err := FormatFile([]byte(tt.input))
			require.NoError(t, err)
			require.Equal(t, tt.expected, result)
		})
	}
}

func (FormatSuite) TestCommentsInCallArgs(ctx context.Context, t *testctx.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name: "standalone comment stays between multiline call args",
			input: `pub x = foo.search(
	pattern: "a",
	# pattern: ` + "`a`" + `,
	globs: ["b"],
)`,
			expected: `pub x = foo.search(
  pattern: "a",
  # pattern: ` + "`a`" + `,
  globs: ["b"],
)
`,
		},
		{
			name: "trailing comment stays on multiline call arg",
			input: `pub x = foo(
	a: 1, # comment on a
	b: 2,
)`,
			expected: `pub x = foo(
  a: 1, # comment on a
  b: 2,
)
`,
		},
		{
			name: "comment before single chained call arg keeps args multiline",
			input: `pub x = foo
  .bar(
    # comment on arg
    a
  )`,
			expected: `pub x = foo
  .bar(
    # comment on arg
    a,
  )
`,
		},
		{
			name: "trailing comment on chained call opening paren stays before args",
			input: `pub x = foo
  .bar( # opening comment
    a
  )`,
			expected: `pub x = foo
  .bar( # opening comment
    a,
  )
`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(ctx context.Context, t *testctx.T) {
			result, err := FormatFile([]byte(tt.input))
			require.NoError(t, err)
			require.Equal(t, tt.expected, result)

			result2, err := FormatFile([]byte(result))
			require.NoError(t, err)
			require.Equal(t, tt.expected, result2, "formatting should be idempotent")
		})
	}
}

func (FormatSuite) TestTrailingCommentsInChains(ctx context.Context, t *testctx.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name: "trailing comment preserved on chain element",
			input: `pub x = foo.
	bar(a). # comment on bar
	baz`,
			expected: `pub x = foo
  .bar(a) # comment on bar
  .baz
`,
		},
		{
			name: "multiple trailing comments in chain",
			input: `pub x = foo.
	bar. # first comment
	baz. # second comment
	qux`,
			expected: `pub x = foo
  .bar # first comment
  .baz # second comment
  .qux
`,
		},
		{
			name: "trailing comment on last chain element",
			input: `pub x = foo.
	bar.
	baz # final comment`,
			expected: `pub x = foo
  .bar
  .baz # final comment
`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(ctx context.Context, t *testctx.T) {
			result, err := FormatFile([]byte(tt.input))
			require.NoError(t, err)
			require.Equal(t, tt.expected, result)
		})
	}
}

func (FormatSuite) TestStandaloneCommentsInChains(ctx context.Context, t *testctx.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name: "comment before first chain element",
			input: `pub x = container
  # set the image
  .from("alpine")
  .imageRef`,
			expected: `pub x = container
  # set the image
  .from("alpine")
  .imageRef
`,
		},
		{
			name: "comment before middle chain element",
			input: `pub x = container
  .from("alpine")
  # get the ref
  .imageRef`,
			expected: `pub x = container
  .from("alpine")
  # get the ref
  .imageRef
`,
		},
		{
			name: "multiple comments before a chain element",
			input: `pub x = container
  # first comment
  # second comment
  .from("alpine")
  .imageRef`,
			expected: `pub x = container
  # first comment
  # second comment
  .from("alpine")
  .imageRef
`,
		},
		{
			name: "comments before each chain element",
			input: `pub x = container
  # comment on from
  .from("alpine")
  # comment on imageRef
  .imageRef`,
			expected: `pub x = container
  # comment on from
  .from("alpine")
  # comment on imageRef
  .imageRef
`,
		},
		{
			name: "mixed standalone and trailing comments in chain",
			input: `pub x = container
  # standalone before from
  .from("alpine") # trailing on from
  # standalone before imageRef
  .imageRef`,
			expected: `pub x = container
  # standalone before from
  .from("alpine") # trailing on from
  # standalone before imageRef
  .imageRef
`,
		},
		{
			name: "comment in select-only chain",
			input: `pub x = foo
  # comment
  .bar
  .baz`,
			expected: `pub x = foo
  # comment
  .bar
  .baz
`,
		},
		{
			name: "idempotent after formatting",
			input: `pub x = container
  # set the image
  .from("alpine")
  # another comment
  .imageRef`,
			expected: `pub x = container
  # set the image
  .from("alpine")
  # another comment
  .imageRef
`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(ctx context.Context, t *testctx.T) {
			result, err := FormatFile([]byte(tt.input))
			require.NoError(t, err)
			require.Equal(t, tt.expected, result)

			// Verify idempotency: formatting the output again should produce the same result
			result2, err := FormatFile([]byte(result))
			require.NoError(t, err)
			require.Equal(t, tt.expected, result2, "formatting should be idempotent")
		})
	}
}

func (FormatSuite) TestDocstringFormatting(ctx context.Context, t *testctx.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name: "no trailing whitespace on empty lines in docstrings",
			input: `type Foo {
	"""
	Doc line 1

	Doc line 2
	"""
	x: Int!
}`,
			// Empty line in docstring should have no trailing whitespace
			// No extra blank line after opening brace when docstring follows
			expected: "type Foo {\n  \"\"\"\n  Doc line 1\n\n  Doc line 2\n  \"\"\"\n  x: Int!\n}\n",
		},
		{
			name: "single blank line between functions with docstrings",
			input: `type Foo {
	"""
	Doc for a
	"""
	a: Int! { 1 }

	"""
	Doc for b
	"""
	b: Int! { 2 }
}`,
			// No extra blank line after opening brace when docstring follows
			// Blank line between function definitions is preserved
			expected: `type Foo {
  """
  Doc for a
  """
  a: Int! { 1 }

  """
  Doc for b
  """
  b: Int! { 2 }
}
`,
		},
		{
			name: "blank line between section comment and docstring",
			input: `type Foo {
  # ---- section ----

  """
  Docs for foo.
  """
  foo: String! { "foo" }
}`,
			expected: `type Foo {
  # ---- section ----

  """
  Docs for foo.
  """
  foo: String! { "foo" }
}
`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(ctx context.Context, t *testctx.T) {
			result, err := FormatFile([]byte(tt.input))
			require.NoError(t, err)
			require.Equal(t, tt.expected, result)
		})
	}
}

func (FormatSuite) TestNoExtraBlankLinesAtBlockStart(ctx context.Context, t *testctx.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name: "no blank line after opening brace with multiline args",
			input: `dev(
	source: Directory!,
	module: Module
): LLM! {
	let e = env.withWorkspace(source)
	e
}`,
			// Multiline args are preserved, with trailing comma
			expected: `dev(
  source: Directory!,
  module: Module,
): LLM! {
  let e = env.withWorkspace(source)
  e
}
`,
		},
		{
			name: "no blank line at start of simple function body",
			input: `foo: Int! {
	42
}`,
			expected: `foo: Int! {
  42
}
`,
		},
		{
			name: "no blank line after opening paren with prefix directive",
			input: `@cache(policy: FunctionCachePolicy.Never)
go(
	ws: Workspace!,
): Changeset! {
	ws
}`,
			expected: `@cache(policy: FunctionCachePolicy.Never)
go(
  ws: Workspace!,
): Changeset! {
  ws
}
`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(ctx context.Context, t *testctx.T) {
			result, err := FormatFile([]byte(tt.input))
			require.NoError(t, err)
			require.Equal(t, tt.expected, result)
		})
	}
}

func (FormatSuite) TestPreserveSameLineElements(ctx context.Context, t *testctx.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name: "list elements on same line stay together",
			input: `pub x = ["sh", "-c", """
	hello
	"""]`,
			// Body indented one step deeper than the opening fence's scope;
			// closing fence sits at the scope of the opening fence.
			expected: "pub x = [\"sh\", \"-c\", \"\"\"\n  hello\n\"\"\"]\n",
		},
		{
			name: "list in chain call stays on one line even when chain splits",
			input: `x: String! {
	base
		.withExec(["sh", "-c", """
			echo hello
			"""])
		.directory(".")
}`,
			// Chain gets split, list elements stay together; body indented
			// one step deeper than the opening fence's scope; closing fence
			// sits at the scope of the opening fence.
			expected: "x: String! {\n  base\n    .withExec([\"sh\", \"-c\", \"\"\"\n      echo hello\n    \"\"\"])\n    .directory(\".\")\n}\n",
		},
		{
			name: "method args not split by multiline receiver",
			input: `let strs = [
  "hello",
  "world",
  "!",
].join("\n")`,
			expected: `let strs = [
  "hello",
  "world",
  "!",
].join("\n")
`,
		},
		{
			name:  "args on same line stay together",
			input: `pub x = foo(a, b, c)`,
			expected: `pub x = foo(a, b, c)
`,
		},
		{
			name: "multiple args past column 80 are split",
			input: `testBase: Void @check {
  testSkip(skip: ["TestProvision", "TestTelemetry", "TestModule"], pkg: "./...", race: true)
}`,
			expected: `testBase: Void @check {
  testSkip(
    skip: ["TestProvision", "TestTelemetry", "TestModule"],
    pkg: "./...",
    race: true,
  )
}
`,
		},
		{
			name:  "short multi-arg calls stay on one line",
			input: `pub x = foo(a: 1, b: 2)`,
			expected: `pub x = foo(a: 1, b: 2)
`,
		},
		{
			name: "args on different lines stay on different lines",
			input: `pub x = foo(
	a,
	b,
	c
)`,
			expected: `pub x = foo(
  a,
  b,
  c,
)
`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(ctx context.Context, t *testctx.T) {
			result, err := FormatFile([]byte(tt.input))
			require.NoError(t, err)
			require.Equal(t, tt.expected, result)
		})
	}
}

func (FormatSuite) TestNoFmtDirective(ctx context.Context, t *testctx.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name: "prefix nofmt preserves single node",
			input: `#nofmt
pub x = foo.bar( 1 )
pub y = foo.bar( 1 )`,
			expected: `#nofmt
pub x = foo.bar( 1 )
pub y = foo.bar(1)
`,
		},
		{
			name: "trailing nofmt preserves single node",
			input: `pub x = foo.bar( 1 ) #nofmt
pub y = foo.bar( 1 )`,
			expected: `pub x = foo.bar( 1 ) #nofmt
pub y = foo.bar(1)
`,
		},
		{
			name: "nofmt with explanation",
			input: `#nofmt testing syntax equivalence
pub x = foo.bar()`,
			expected: `#nofmt testing syntax equivalence
pub x = foo.bar()
`,
		},
		{
			name: "without nofmt file is formatted",
			input: `# regular comment
pub x = foo.bar( 1 )`,
			expected: `# regular comment
pub x = foo.bar(1)
`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(ctx context.Context, t *testctx.T) {
			result, err := FormatFile([]byte(tt.input))
			require.NoError(t, err)
			require.Equal(t, tt.expected, result)
		})
	}
}

func (FormatSuite) TestGroupedExpressions(ctx context.Context, t *testctx.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "grouped arithmetic is preserved",
			input:    `let x = (a + b) * c`,
			expected: "let x = (a + b) * c\n",
		},
		{
			name:     "grouped symbol is preserved",
			input:    `let x = (foo)`,
			expected: "let x = (foo)\n",
		},
		{
			name:     "grouped receiver is preserved",
			input:    `let x = (foo).bar`,
			expected: "let x = (foo).bar\n",
		},
		{
			name:     "grouped chain receiver is preserved",
			input:    `let x = (foo.bar).baz`,
			expected: "let x = (foo.bar).baz\n",
		},
		{
			name:     "zero-arg calls still elided",
			input:    `let x = foo.bar()`,
			expected: "let x = foo.bar\n",
		},
		{
			name:     "zero-arg chain calls still elided",
			input:    `let x = foo().bar().baz`,
			expected: "let x = foo.bar.baz\n",
		},
		{
			name:     "nested grouped preserved",
			input:    `let x = ((a))`,
			expected: "let x = ((a))\n",
		},
		{
			name: "multiline grouped is indented",
			input: `let x = (
foo
)`,
			expected: "let x = (\n  foo\n)\n",
		},
		{
			name: "multiline grouped with expression",
			input: `let x = (
a + b
)`,
			expected: "let x = (\n  a + b\n)\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(ctx context.Context, t *testctx.T) {
			result, err := FormatFile([]byte(tt.input))
			require.NoError(t, err)
			require.Equal(t, tt.expected, result)
		})
	}
}

func (FormatSuite) TestLogicalOpFormatting(ctx context.Context, t *testctx.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "single-line and stays single-line",
			input:    `let x = a and b`,
			expected: "let x = a and b\n",
		},
		{
			name:     "single-line or stays single-line",
			input:    `let x = a or b`,
			expected: "let x = a or b\n",
		},
		{
			name: "multiline and splits with leading operator",
			input: `let x = a
  and b`,
			expected: `let x = a
  and b
`,
		},
		{
			name: "multiline or splits with leading operator",
			input: `let x = a
  or b`,
			expected: `let x = a
  or b
`,
		},
		{
			name: "chained multiline and",
			input: `let x = a
  and b
  and c`,
			expected: `let x = a
  and b
  and c
`,
		},
		{
			name: "chained multiline or",
			input: `let x = a
  or b
  or c`,
			expected: `let x = a
  or b
  or c
`,
		},
		{
			name:     "chained single-line and stays single-line",
			input:    `let x = a and b and c`,
			expected: "let x = a and b and c\n",
		},
		{
			name: "multiline and with complex operands",
			input: `let x = foo.bar == 1
  and baz.qux == 2`,
			expected: `let x = foo.bar == 1
  and baz.qux == 2
`,
		},
		{
			name: "multiline and inside if condition",
			input: `if (a
  and b) {
  x
}`,
			expected: `if (a
  and b) {
  x
}
`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(ctx context.Context, t *testctx.T) {
			result, err := FormatFile([]byte(tt.input))
			require.NoError(t, err)
			require.Equal(t, tt.expected, result)

			// Verify idempotency
			result2, err := FormatFile([]byte(result))
			require.NoError(t, err)
			require.Equal(t, tt.expected, result2, "formatting should be idempotent")
		})
	}
}

func (FormatSuite) TestBinaryOpFormatting(ctx context.Context, t *testctx.T) {
	input := `let runnerHost = "docker-image://" + image
  + "?container=" + name
  + "&volume=" + name
  + "&cleanup=false"`
	expected := `let runnerHost = "docker-image://" + image
  + "?container=" + name
  + "&volume=" + name
  + "&cleanup=false"
`

	result, err := FormatFile([]byte(input))
	require.NoError(t, err)
	require.Equal(t, expected, result)

	result2, err := FormatFile([]byte(result))
	require.NoError(t, err)
	require.Equal(t, expected, result2, "formatting should be idempotent")
}

func (FormatSuite) TestMultilineAssignmentFormatting(ctx context.Context, t *testctx.T) {
	input := "let prereleaseIdentifier =\n  `([0-9A-Za-z-]*[A-Za-z-][0-9A-Za-z-]*|0|[1-9][0-9]*)`"
	expected := input + "\n"

	result, err := FormatFile([]byte(input))
	require.NoError(t, err)
	require.Equal(t, expected, result)

	result2, err := FormatFile([]byte(result))
	require.NoError(t, err)
	require.Equal(t, expected, result2, "formatting should be idempotent")

	chainInput := `let ran = runner
  .withExec(["dagger"])`
	chainExpected := chainInput + "\n"
	chainResult, err := FormatFile([]byte(chainInput))
	require.NoError(t, err)
	require.Equal(t, chainExpected, chainResult)
}

func (FormatSuite) TestImportFormatting(ctx context.Context, t *testctx.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name: "imports are sorted alphabetically",
			input: `import Zebra
import Alpha
import Middle

pub x = 1`,
			expected: `import Alpha
import Middle
import Zebra

pub x = 1
`,
		},
		{
			name: "blank line after imports before non-import",
			input: `import Foo
pub x = 1`,
			expected: `import Foo

pub x = 1
`,
		},
		{
			name: "no extra blank lines between imports",
			input: `import Foo

import Bar`,
			expected: `import Bar
import Foo
`,
		},
		{
			name:  "single import with no following code",
			input: `import Foo`,
			expected: `import Foo
`,
		},
		{
			name: "already sorted imports unchanged",
			input: `import Alpha
import Beta

pub x = 1`,
			expected: `import Alpha
import Beta

pub x = 1
`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(ctx context.Context, t *testctx.T) {
			result, err := FormatFile([]byte(tt.input))
			require.NoError(t, err)
			require.Equal(t, tt.expected, result)
		})
	}
}

func (FormatSuite) TestCommentsInBlockArgs(ctx context.Context, t *testctx.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name: "comment inside multiline block arg stays inside",
			input: `pub x = items.each { item =>
  # process item
  handle(item)
}`,
			expected: `pub x = items.each { item =>
  # process item
  handle(item)
}
`,
		},
		{
			name: "multiple comments inside multiline block arg",
			input: `pub x = items.each { item =>
  # first comment
  a(item)
  # second comment
  b(item)
}`,
			expected: `pub x = items.each { item =>
  # first comment
  a(item)
  # second comment
  b(item)
}
`,
		},
		{
			name: "comment inside block arg without params",
			input: `pub x = foo.bar {
  # a comment
  baz
}`,
			expected: `pub x = foo.bar {
  # a comment
  baz
}
`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(ctx context.Context, t *testctx.T) {
			result, err := FormatFile([]byte(tt.input))
			require.NoError(t, err)
			require.Equal(t, tt.expected, result)

			// Verify idempotency
			result2, err := FormatFile([]byte(result))
			require.NoError(t, err)
			require.Equal(t, tt.expected, result2, "formatting should be idempotent")
		})
	}
}

func (FormatSuite) TestCommentsInCase(ctx context.Context, t *testctx.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name: "comment before the closing brace stays inside",
			input: `let x = case (n) {
  1 => "one"
  2 => "two" # two
  # end of clauses
}
let y = 1`,
			expected: `let x = case (n) {
  1 => "one"
  2 => "two" # two
  # end of clauses
}
let y = 1
`,
		},
		{
			name: "no blank line after a multi-line clause",
			input: `let x = case (n) {
  0 => 1
  1 => {
    2
  }
  else => 3
}`,
			expected: `let x = case (n) {
  0 => 1
  1 => {
    2
  }
  else => 3
}
`,
		},
		{
			name: "a blank line after a multi-line clause is kept",
			input: `let x = case (n) {
  1 => {
    2
  }

  else => 3
}`,
			expected: `let x = case (n) {
  1 => {
    2
  }

  else => 3
}
`,
		},
		{
			name: "a trailing comment after a multi-line clause is kept",
			input: `let x = case (n) {
  1 => {
    2
  } # done
  else => 3
}`,
			expected: `let x = case (n) {
  1 => {
    2
  } # done
  else => 3
}
`,
		},
		{
			name:  "a one-line block arg holding a case breaks",
			input: `let x = [1].map { x => case (x) { 1 => "a" } }`,
			expected: `let x = [1].map { x =>
  case (x) {
    1 => "a"
  }
}
`,
		},
		{
			name:  "a one-line argless block arg holding a case breaks",
			input: `loop { case (n) { 1 => break } }`,
			expected: `loop {
  case (n) {
    1 => break
  }
}
`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(ctx context.Context, t *testctx.T) {
			result, err := FormatFile([]byte(tt.input))
			require.NoError(t, err)
			require.Equal(t, tt.expected, result)

			// Verify idempotency
			result2, err := FormatFile([]byte(result))
			require.NoError(t, err)
			require.Equal(t, tt.expected, result2, "formatting should be idempotent")
		})
	}
}

func (FormatSuite) TestNestedOneLineBlocksFormatQuickly(ctx context.Context, t *testctx.T) {
	// Each one-line block arg and paren group trial-renders its body to see
	// whether it stays on one line; trials within trials would double the
	// time at every level, making this take minutes.
	for name, wrap := range map[string]func(string) string{
		"block args in parens": func(e string) string { return "a.m { x => (" + e + ") }" },
		"block args in call args": func(e string) string {
			return "f(a: 1, b: xs.map { x => " + e + " })"
		},
		"parens in call args": func(e string) string { return "f(a: 1, b: (" + e + "))" },
	} {
		t.Run(name, func(ctx context.Context, t *testctx.T) {
			expr := "x"
			for range 20 {
				expr = wrap(expr)
			}
			src := "let r = " + expr + "\n"
			start := time.Now()
			_, err := FormatFile([]byte(src))
			require.NoError(t, err)
			require.Less(t, time.Since(start), 5*time.Second)
		})
	}
}

func (FormatSuite) TestMultilineDirectives(ctx context.Context, t *testctx.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name: "multiline suffix directives are preserved",
			input: `workspace: Directory!
  @defaultPath(path: "/")
  @ignorePatterns(patterns: [
    "*",
    "!sdk/elixir"
  ])`,
			expected: `workspace: Directory!
  @defaultPath(path: "/")
  @ignorePatterns(patterns: [
    "*",
    "!sdk/elixir",
  ])
`,
		},
		{
			name:  "single-line suffix directives stay on one line",
			input: `workspace: Directory! @defaultPath(path: "/")`,
			expected: `workspace: Directory! @defaultPath(path: "/")
`,
		},
		{
			name:  "multiple suffix directives on same line stay on one line",
			input: `x: Int! @foo @bar`,
			expected: `x: Int! @foo @bar
`,
		},
		{
			name: "multiline directives inside type body",
			input: `type Foo {
  workspace: Directory!
    @defaultPath(path: "/")
    @ignorePatterns(patterns: [
      "*",
      "!sdk/elixir"
    ])
}`,
			expected: `type Foo {
  workspace: Directory!
    @defaultPath(path: "/")
    @ignorePatterns(patterns: [
      "*",
      "!sdk/elixir",
    ])
}
`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(ctx context.Context, t *testctx.T) {
			result, err := FormatFile([]byte(tt.input))
			require.NoError(t, err)
			require.Equal(t, tt.expected, result)
		})
	}
}

// An interface member is a signature with no body, written from its type
// rather than from a function declaration: its parameters keep their
// directives all the same.
func (FormatSuite) TestInterfaceMemberParamDirectives(ctx context.Context, t *testctx.T) {
	decl := "directive @tag(name: String! = \"\") on ARGUMENT_DEFINITION\n\n"
	tests := []struct {
		name  string
		input string
	}{
		{
			name:  "on a parameter",
			input: "interface Thing {\n  go(x: Int! @tag): Int!\n}\n",
		},
		{
			name:  "with arguments, and several",
			input: "interface Thing {\n  go(x: Int! @tag(name: \"a\") @tag, y: Int!): Int!\n}\n",
		},
		{
			name:  "beside a block parameter",
			input: "interface Thing {\n  go(x: Int! @tag, &f(y: Int!): Int! = { y => y }): Int!\n}\n",
		},
		{
			name:  "before a parameter",
			input: "interface Thing {\n  go(@tag x: Int!): Int!\n}\n",
		},
		{
			name:  "same as on a method",
			input: "type Thing {\n  go(@tag x: Int! @tag, &f(y: Int!): Int!): Int! { x }\n}\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(ctx context.Context, t *testctx.T) {
			result, err := FormatFile([]byte(decl + tt.input))
			require.NoError(t, err)
			require.Equal(t, decl+tt.input, result)
		})
	}
}

// An interface member's parameters are written as a method's are: whatever a
// parameter carries is kept where it was written, and the list is laid out
// the same way, in the member and in the method that implements it.
func (FormatSuite) TestInterfaceMemberParams(ctx context.Context, t *testctx.T) {
	decl := "directive @tag(name: String! = \"\") on ARGUMENT_DEFINITION | FIELD_DEFINITION\n\n"
	long := "aLongParameterName: String!, anotherLongParameterName: String!, andAThird: Int!"
	tests := []struct {
		name string
		// what is between the parentheses, and what follows them
		params, rest string
		// the same two as they are formatted, when not as written
		expectedParams, expectedRest string
	}{
		{
			name:   "a default",
			params: "x: Int! = 1, y: String! = \"a\"",
		},
		{
			name:   "a default after a directive",
			params: "x: Int! @tag = 1",
		},
		{
			name:   "a doc string",
			params: "\n    \"\"\"\n    How far to go.\n    \"\"\"\n    x: Int!,\n    y: Int!,\n  ",
		},
		{
			name:   "a doc string on a block parameter",
			params: "\n    x: Int!,\n    \"\"\"\n    Called at each step.\n    \"\"\"\n    &f(y: Int!): Int!,\n  ",
		},
		{
			name:   "a comment above a parameter",
			params: "\n    # how far\n    x: Int!,\n    y: Int!,\n  ",
		},
		{
			name:   "a comment above a lone block parameter",
			params: "\n    # each step\n    &f(y: Int!): Int!,\n  ",
		},
		{
			name:   "a comment after a parameter",
			params: "\n    x: Int!, # how far\n    y: Int! = 2, # how wide\n  ",
		},
		{
			name:           "a comment after the only parameter",
			params:         "x: Int! # how far\n  ",
			expectedParams: "\n    x: Int!, # how far\n  ",
		},
		{
			name:   "a comment after the opening parenthesis",
			params: " # how to go\n    x: Int!,\n  ",
		},
		{
			name:   "a comment after the last parameter",
			params: "\n    x: Int!,\n    # y: Int!,\n  ",
		},
		{
			name:           "a comment after the last parameter of a list on one line",
			params:         "x: Int!, y: Int!\n    # z: Int!,\n  ",
			expectedParams: "\n    x: Int!,\n    y: Int!,\n    # z: Int!,\n  ",
		},
		{
			name:   "comments in a block's own parameters",
			params: "\n    &f(\n      x: Int!, # how far\n      # y: Int!,\n    ): Int!, # each step\n  ",
		},
		{
			name:   "a parameter on several lines before another",
			params: "\n    x: [Int!]! = [\n      1,\n      2,\n    ],\n    y: Int!,\n  ",
		},
		{
			name:   "a list written over several lines",
			params: "\n    x: Int!,\n    y: Int!,\n  ",
		},
		{
			name:           "a list too long for one line",
			params:         long,
			expectedParams: "\n    aLongParameterName: String!,\n    anotherLongParameterName: String!,\n    andAThird: Int!,\n  ",
		},
		{
			// The names and types alone would fit on the line.
			name:           "a list too long for one line with its directives",
			params:         "first: String! @tag(name: \"the first one\"), second: String! @tag(name: \"the second one\")",
			expectedParams: "\n    first: String! @tag(name: \"the first one\"),\n    second: String! @tag(name: \"the second one\"),\n  ",
		},
		{
			name:           "a list too long for one line with directives before its names",
			params:         "@tag(name: \"the first one\") first: String!, @tag(name: \"the second one\") second: String!",
			expectedParams: "\n    @tag(name: \"the first one\") first: String!,\n    @tag(name: \"the second one\") second: String!,\n  ",
		},
		{
			name:           "a block's own list too long for one line with its directives",
			params:         "&each(first: String! @tag(name: \"the first one\"), second: String! @tag(name: \"the second\")): Int!",
			expectedParams: "\n    &each(\n      first: String! @tag(name: \"the first one\"),\n      second: String! @tag(name: \"the second\"),\n    ): Int!,\n  ",
		},
		{
			name:   "a list that fits on one line with its directives",
			params: "first: String! @tag(name: \"one\"), second: String! @tag(name: \"two\")",
		},
		{
			name:   "a directive after a list on several lines",
			params: "\n    x: Int!,\n    y: Int!,\n  ",
			rest:   " @tag",
		},
		{
			name:   "a block's own parameters",
			params: "&f(x: Int! @tag = 1, @tag y: Int!): Int!",
		},
		{
			name:   "a block's own block parameter",
			params: "&f(x: Int!, &g(y: Int!): Int!): Int!",
		},
		{
			// The block parameter isn't a positional one: it goes last.
			name:           "a block parameter written first",
			params:         "&f(y: Int!): Int!, x: Int!",
			expectedParams: "x: Int!, &f(y: Int!): Int!",
		},
		{
			name:   "a block's own parameters over several lines",
			params: "\n    &f(\n      # which\n      x: Int!,\n      \"\"\"\n      How many.\n      \"\"\"\n      y: Int! = 2,\n    ): Int!,\n  ",
		},
	}

	for _, tt := range tests {
		expectedParams, expectedRest := tt.params, tt.rest
		if tt.expectedParams != "" {
			expectedParams = tt.expectedParams
		}
		if tt.expectedRest != "" {
			expectedRest = tt.expectedRest
		}
		for _, form := range []struct{ name, head, tail string }{
			{"an interface member", "interface Thing {\n  go(", "\n}\n"},
			{"a method", "type Thing {\n  go(", " { 1 }\n}\n"},
		} {
			t.Run(tt.name+" in "+form.name, func(ctx context.Context, t *testctx.T) {
				input := decl + form.head + tt.params + "): Int!" + tt.rest + form.tail
				expected := decl + form.head + expectedParams + "): Int!" + expectedRest + form.tail
				result, err := FormatFile([]byte(input))
				require.NoError(t, err)
				require.Equal(t, expected, result)
			})
		}
	}
}

// The comments of a parameter list stay in it, and what follows the list
// stays where it was: no comment moves past the closing parenthesis, and no
// blank line appears after it.
func (FormatSuite) TestParamListCommentsAmongMembers(ctx context.Context, t *testctx.T) {
	tests := []struct {
		name  string
		input string
	}{
		{
			name: "interface members",
			input: `interface Thing {
  go(
    x: Int!,
  ): Int!
  stop: Int!

  """
  Doc.
  """
  wait(
    x: Int!,
    # y: Int!,
  ): Int! # done
  # then
  rest(x: Int!): Int!
}
`,
		},
		{
			name: "methods and a constructor",
			input: `type Thing {
  go(
    x: Int!,
  ): Int! {
    x
  }

  wait(
    x: Int!,
    # y: Int!,
  ): Int! { # done
    # then
    x
  }

  new(
    x: Int!, # how far
    # y: Int!,
  ) {
    self
  }
}
`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(ctx context.Context, t *testctx.T) {
			result, err := FormatFile([]byte(tt.input))
			require.NoError(t, err)
			require.Equal(t, tt.input, result)
		})
	}
}

// A directive declaration's parameters are laid out as a function's are:
// written below the opening parenthesis, they stay below it, with the
// comments above them.
func (FormatSuite) TestDirectiveDeclParams(ctx context.Context, t *testctx.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "on the declaration's line",
			input:    "directive @d(a: Int!, b: Int!) on FIELD_DEFINITION\n",
			expected: "directive @d(a: Int!, b: Int!) on FIELD_DEFINITION\n",
		},
		{
			name:     "on the declaration's line, below its doc string",
			input:    "\"\"\"\nWhat it marks.\n\"\"\"\ndirective @d(a: Int!, b: Int!) on FIELD_DEFINITION\n",
			expected: "\"\"\"\nWhat it marks.\n\"\"\"\ndirective @d(a: Int!, b: Int!) on FIELD_DEFINITION\n",
		},
		{
			name:     "sharing the line below",
			input:    "directive @d(\n  a: Int!, b: Int!\n) on FIELD_DEFINITION\n",
			expected: "directive @d(\n  a: Int!,\n  b: Int!,\n) on FIELD_DEFINITION\n",
		},
		{
			name:     "one on the line below",
			input:    "directive @d(\n  a: Int!\n) on FIELD_DEFINITION\n",
			expected: "directive @d(\n  a: Int!,\n) on FIELD_DEFINITION\n",
		},
		{
			name:     "a comment above parameters sharing a line",
			input:    "directive @d(\n  # which and how many\n  a: Int!, b: Int!\n) on FIELD_DEFINITION\n",
			expected: "directive @d(\n  # which and how many\n  a: Int!,\n  b: Int!,\n) on FIELD_DEFINITION\n",
		},
		{
			name:     "a comment after the opening parenthesis",
			input:    "directive @d( # which and how many\n  a: Int!, b: Int!\n) on FIELD_DEFINITION\n",
			expected: "directive @d( # which and how many\n  a: Int!,\n  b: Int!,\n) on FIELD_DEFINITION\n",
		},
		{
			name:     "comments around parameters a line each",
			input:    "directive @d(\n  # which\n  a: Int!, # how many\n  b: Int!,\n  # c: Int!,\n) on FIELD_DEFINITION\n",
			expected: "directive @d(\n  # which\n  a: Int!, # how many\n  b: Int!,\n  # c: Int!,\n) on FIELD_DEFINITION\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(ctx context.Context, t *testctx.T) {
			result, err := FormatFile([]byte(tt.input))
			require.NoError(t, err)
			require.Equal(t, tt.expected, result)
			again, err := FormatFile([]byte(result))
			require.NoError(t, err)
			require.Equal(t, result, again)
		})
	}
}

// A body's brace is written after its signature. A comment ending the
// signature, when the brace was on a line below it, follows the brace then:
// it isn't dropped, and what is written formats to itself.
func (FormatSuite) TestCommentBeforeBodyBrace(ctx context.Context, t *testctx.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "a method",
			input:    "type Thing {\n  wait(x: Int!, y: Int!): Int! # why\n  {\n    1\n  }\n}\n",
			expected: "type Thing {\n  wait(x: Int!, y: Int!): Int! { # why\n    1\n  }\n}\n",
		},
		{
			name:     "a function",
			input:    "wait(x: Int!): Int! # why\n{\n  1\n}\n",
			expected: "wait(x: Int!): Int! { # why\n  1\n}\n",
		},
		{
			name:     "a computed field",
			input:    "type Thing {\n  a: Int! # why\n  {\n    1\n  }\n}\n",
			expected: "type Thing {\n  a: Int! { # why\n    1\n  }\n}\n",
		},
		{
			name:     "a constructor",
			input:    "type Thing {\n  new(x: Int!) # why\n  {\n    self\n  }\n}\n",
			expected: "type Thing {\n  new(x: Int!) { # why\n    self\n  }\n}\n",
		},
		{
			name:     "a constructor without parameters",
			input:    "type Thing {\n  new # why\n  {\n    self\n  }\n}\n",
			expected: "type Thing {\n  new { # why\n    self\n  }\n}\n",
		},
		{
			name:     "after parameters on several lines",
			input:    "wait(\n  x: Int!, # how long\n): Int! # why\n{\n  1\n}\n",
			expected: "wait(\n  x: Int!, # how long\n): Int! { # why\n  1\n}\n",
		},
		{
			// The line has room for one comment: the brace's own goes below.
			name:     "the brace has a comment too",
			input:    "wait(x: Int!): Int! # why\n{ # how\n  1\n}\n",
			expected: "wait(x: Int!): Int! { # why\n  # how\n  1\n}\n",
		},
		{
			name:     "comments between the two keep their order",
			input:    "wait(x: Int!): Int! # why\n# and\n{ # how\n  1\n}\n",
			expected: "wait(x: Int!): Int! { # why\n  # and\n  # how\n  1\n}\n",
		},
		{
			name:     "a body holding only a comment",
			input:    "wait(x: Int!): Int! # why\n{\n  # nothing yet\n}\n",
			expected: "wait(x: Int!): Int! { # why\n  # nothing yet\n}\n",
		},
		{
			name:     "a body on one line",
			input:    "wait(x: Int!): Int! # why\n{ 1 }\n",
			expected: "wait(x: Int!): Int! { 1 } # why\n",
		},
		{
			name:     "the next declaration keeps its own",
			input:    "wait(x: Int!): Int! # why\n{\n  1\n}\n\nnext(x: Int!): Int! { # how\n  1\n}\n",
			expected: "wait(x: Int!): Int! { # why\n  1\n}\n\nnext(x: Int!): Int! { # how\n  1\n}\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(ctx context.Context, t *testctx.T) {
			result, err := FormatFile([]byte(tt.input))
			require.NoError(t, err)
			require.Equal(t, tt.expected, result)
			again, err := FormatFile([]byte(result))
			require.NoError(t, err)
			require.Equal(t, result, again)
		})
	}
}

func (FormatSuite) TestLegacyTryCatchMigration(ctx context.Context, t *testctx.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name: "single-expression body unwraps to postfix",
			input: `let x = try {
  risky
} catch {
  e: BasicError => e.message
}`,
			expected: `let x = risky rescue {
  e: BasicError! => e.message
}
`,
		},
		{
			name: "bare binding becomes typed catch-all when read",
			input: `let x = try {
  risky
} catch {
  err => err.message
}`,
			expected: `let x = risky rescue {
  err: Error! => err.message
}
`,
		},
		{
			name: "unused bare binding collapses to fallback form",
			input: `let x = try {
  risky
} catch {
  err => ""
}`,
			expected: `let x = risky rescue ""
`,
		},
		{
			name: "unused binding with null fallback",
			input: `let x = try {
  risky
} catch {
  err => null
}`,
			expected: `let x = risky rescue null
`,
		},
		{
			name: "unused binding with block expr keeps clause form",
			input: `let x = try {
  risky
} catch {
  err => { a; b }
}`,
			expected: `let x = risky rescue {
  err: Error! => { a; b }
}
`,
		},
		{
			name: "multi-form body keeps its block",
			input: `let x = try {
  let y = risky
  raise y
} catch {
  err => ""
}`,
			expected: `let x = {
  let y = risky
  raise y
} rescue ""
`,
		},
		{
			name: "default-expr body keeps its block",
			input: `let x = try {
  risky ?? "missing"
} catch {
  err => err.message
}`,
			expected: `let x = {
  risky ?? "missing"
} rescue {
  err: Error! => err.message
}
`,
		},
		{
			name: "raise body keeps its block",
			input: `let x = try {
  raise "boom"
} catch {
  err => ""
}`,
			expected: `let x = {
  raise "boom"
} rescue ""
`,
		},
		{
			name: "zero-clause handler is dropped",
			input: `let x = try {
  risky
} catch { }`,
			expected: `let x = risky
`,
		},
		{
			name: "multiple clauses keep clause form",
			input: `let x = try {
  risky
} catch {
  v: ValidationError => v.field
  err => ""
}`,
			expected: `let x = risky rescue {
  v: ValidationError! => v.field
  err: Error! => ""
}
`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(ctx context.Context, t *testctx.T) {
			result, err := FormatFile([]byte(tt.input))
			require.NoError(t, err)
			require.Equal(t, tt.expected, result)
		})
	}
}
