package analysis_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/vito/dang/v2/pkg/dang"
	"github.com/vito/dang/v2/pkg/dang/analysis"
)

// TestPitfalls checks each pitfall (see dang.Pitfall) end to end: source in,
// rendered diagnostics out, as a CLI or a tool shows them. A row with no want
// is a negative case: code that looks like a pitfall that none of its
// diagnostics may call one. It must have no diagnostics at all unless it's
// marked invalid.
func TestPitfalls(t *testing.T) {
	// A file importing no Live is told to hand a query or a mutation on, for
	// the host to send; one importing Live, to emit it with Live's fetch or
	// send.
	const queryAsData = "  hint: on the web target this is a query, not its data: nothing is sent until a host fetches it, so return the query or pass it on, and compute with its data where it is fetched (a Live app imports Live and emits `fetch(...)`)\n" +
		"  docs: https://danglang.org/web-apps#graphql-on-the-web-target\n"
	const mutationAsData = "  hint: on the web target this is a mutation, not its data: nothing is sent until a host performs it, once, so return the mutation or pass it on, and use its data where it is sent (a Live app imports Live and emits `send(...)`)\n" +
		"  docs: https://danglang.org/web-apps#web-mutations\n"
	const queryAsDataWithLive = "  hint: on the web target this is a query, not its data: nothing is sent until a host fetches it, e.g. `emit fetch(...).map { data => ... }`\n" +
		"  docs: https://danglang.org/web-apps#graphql-on-the-web-target\n"
	const mutationAsDataWithLive = "  hint: on the web target this is a mutation, not its data: nothing is sent until a host performs it, once, e.g. `emit send(...).map { data => ... }`\n" +
		"  docs: https://danglang.org/web-apps#web-mutations\n"
	const heldMutation = "  hint: select the data where the mutation is called, `Mutation.f(...).{{ ... }}` or `.id`, or describe it and send it once, `GraphQL.send(GraphQL.mutation { ... })`\n" +
		"  docs: https://danglang.org/interop#graphql-mutations\n"
	for _, tt := range []struct {
		name    string
		src     string
		version dang.Version
		want    string
		invalid bool
		// imports gives the source the Test import, and web checks it for
		// the web target too.
		imports, web bool
	}{
		// line-comment
		{
			name: "line comment after code",
			src:  "let x = 1 // one\n",
			want: "main.dang:1:11: error: syntax error: `//` is not a comment\n" +
				"  hint: comments start with `#`\n" +
				"  docs: https://danglang.org/syntax#comments\n",
		},
		{
			name: "line comment on its own line",
			src:  "// one\nlet x = 1\n",
			want: "main.dang:1:1: error: syntax error: `//` is not a comment\n" +
				"  hint: comments start with `#`\n" +
				"  docs: https://danglang.org/syntax#comments\n",
		},
		{name: "slashes in a string", src: "let url = \"http://example.com\"\nprint(url)\n"},
		{name: "slashes in an interpolating string", src: "let host = \"example.com\"\nprint(\"https://${host}/x // y\")\n"},
		{name: "slashes in a verbatim string", src: "print('https://${HOST} // y')\nprint('''\n  // z\n''')\n"},
		{name: "slashes in a comment", src: "let x = 1 # see http://example.com\n"},
		{
			name: "line comment after an interpolating string",
			src:  "let host = \"example.com\"\nlet url = \"https://${host}\" // the URL\n",
			want: "main.dang:2:29: error: syntax error: `//` is not a comment\n" +
				"  hint: comments start with `#`\n" +
				"  docs: https://danglang.org/syntax#comments\n",
		},
		{name: "spaced division", src: "let x = 1 / / 2\n", invalid: true},
		// Python's floor division, not a comment.
		{name: "floor division", src: "let n = 10\nlet half = n // 2\n", invalid: true},
		{name: "floor division in an expression", src: "let n = 10\nprint(n // 2 + 1)\n", invalid: true},
		{name: "floor division by a name", src: "let total = 10\nlet count = 2\nlet avg = total // count\n", invalid: true},
		{name: "floor division and a comment", src: "let n = 10\nlet half = n // 2 # halve it\n", invalid: true},
		{
			name: "one-word line comment",
			src:  "let x = 1 // TODO\n",
			want: "main.dang:1:11: error: syntax error: `//` is not a comment\n" +
				"  hint: comments start with `#`\n" +
				"  docs: https://danglang.org/syntax#comments\n",
		},
		{
			// It fails at the second slash, continuing the line before.
			name: "commented-out code on its own line",
			src:  "let x = 1\n// print(x)\n",
			want: "main.dang:2:1: error: syntax error: `//` is not a comment\n" +
				"  hint: comments start with `#`\n" +
				"  docs: https://danglang.org/syntax#comments\n",
		},

		// logical-operators
		{
			name: "&&",
			src:  "let a = true\nlet b = a && false\n",
			want: "main.dang:2:11: error: syntax error: `&&` is not an operator\n" +
				"  hint: the logical operators are the keywords `and` and `or` (and `!` to negate)\n" +
				"  docs: https://danglang.org/operators#logical\n",
		},
		{
			name: "||",
			src:  "let ok = true || false\n",
			want: "main.dang:1:15: error: syntax error: `||` is not an operator\n" +
				"  hint: the logical operators are the keywords `and` and `or` (and `!` to negate)\n" +
				"  docs: https://danglang.org/operators#logical\n",
		},
		{name: "and/or", src: "let a = true\nprint(a and !false or false)\n"},
		{name: "&& in a string", src: "let s = \"a && b\"\nprint(s)\n"},
		{name: "&& in strings that interpolate", src: "let a = \"x\"\nprint(\"${a} && b\")\nprint(`${a} && b`)\nprint('${a} && b')\n"},
		{
			// An interpolation is code.
			name: "&& in an interpolation",
			src:  "let a = true\nprint(\"${a && a}\")\n",
			want: "main.dang:2:12: error: syntax error: `&&` is not an operator\n" +
				"  hint: the logical operators are the keywords `and` and `or` (and `!` to negate)\n" +
				"  docs: https://danglang.org/operators#logical\n",
		},
		{
			// A leading `&&` parses as `&(&false)`.
			name: "&& starting a line",
			src:  "let a = true\nlet ok = a\n  && false\n",
			want: "main.dang:3:3: error: & requires a function, got Boolean!\n" +
				"  hint: the logical operators are the keywords `and` and `or` (and `!` to negate)\n" +
				"  docs: https://danglang.org/operators#logical\n",
		},
		{name: "& reference", src: "f(x: Int!): Int! { x }\nlet g = &f\nprint(g(1))\n"},
		{name: "& of a non-function", src: "let a = 1\nlet g = &a\n", invalid: true},

		// loop-keywords
		{
			name: "for-in loop",
			src:  "for x in [1, 2] {\n  print(x)\n}\n",
			want: "main.dang:1:1: error: syntax error: Dang has no `for` loop\n" +
				"  hint: iterate with `xs.each { x => ... }`, or repeat with `loop { ... }` and `break`\n" +
				"  docs: https://danglang.org/control-flow#loop\n",
		},
		{
			name: "while loop",
			src:  "let i = 0\nwhile (i < 3) {\n  i += 1\n}\n",
			want: "main.dang:2:1: error: syntax error: Dang has no `while` loop\n" +
				"  hint: iterate with `xs.each { x => ... }`, or repeat with `loop { ... }` and `break`\n" +
				"  docs: https://danglang.org/control-flow#loop\n",
		},
		{
			// `for { ... }` parses as a call of a function named for.
			name: "for that parses as a call",
			src:  "for {\n  break\n}\n",
			want: "main.dang:1:1: error: \"for\" not found\n" +
				"  hint: iterate with `xs.each { x => ... }`, or repeat with `loop { ... }` and `break`\n" +
				"  docs: https://danglang.org/control-flow#loop\n",
		},
		{
			name: "while that parses as a call",
			src:  "while(true) {\n  break\n}\n",
			want: "main.dang:1:1: error: \"while\" not found\n" +
				"  hint: iterate with `xs.each { x => ... }`, or repeat with `loop { ... }` and `break`\n" +
				"  docs: https://danglang.org/control-flow#loop\n",
		},
		{name: "each and loop", src: "[1, 2].each { x => print(x) }\nloop { break }\n"},
		{name: "for as a name", src: "let for = 1\nprint(for)\n"},
		{name: "other undefined name", src: "forEach { break }\n", invalid: true},
		{
			// Before 2.1, `for (cond) { ... }` is a loop.
			name:    "for loop in Dang 2.0",
			version: dang.Version2_0,
			src:     "for (x in [1]) {\n}\n",
			invalid: true,
		},

		// single-brace-record
		{
			name: "single-brace record",
			src:  "let p = { name: \"a\", age: 1 }\n",
			want: "main.dang:1:9: error: syntax error: a record literal needs double braces\n" +
				"  hint: record literals use double braces: `{{ name: value }}`; `{ ... }` is a block\n" +
				"  docs: https://danglang.org/syntax#record-literals\n",
		},
		{
			name: "single-brace record argument",
			src:  "print({\n  name: \"a\"\n})\n",
			want: "main.dang:1:7: error: syntax error: a record literal needs double braces\n" +
				"  hint: record literals use double braces: `{{ name: value }}`; `{ ... }` is a block\n" +
				"  docs: https://danglang.org/syntax#record-literals\n",
		},
		{
			// The parser fails inside `true`, past a type variable `t`.
			name: "single-brace record of a keyword",
			src:  "let p = { ok: true }\n",
			want: "main.dang:1:9: error: syntax error: a record literal needs double braces\n" +
				"  hint: record literals use double braces: `{{ name: value }}`; `{ ... }` is a block\n" +
				"  docs: https://danglang.org/syntax#record-literals\n",
		},
		{
			name: "single-brace record of a name",
			src:  "let name = \"a\"\nlet p = { name: name }\n",
			want: "main.dang:2:9: error: syntax error: a record literal needs double braces\n" +
				"  hint: record literals use double braces: `{{ name: value }}`; `{ ... }` is a block\n" +
				"  docs: https://danglang.org/syntax#record-literals\n",
		},
		{name: "double-brace record", src: "let p = {{ name: \"a\", age: 1 }}\nprint(p.name)\n"},
		{name: "field without a type in a type body", src: "type Foo {\n  name: \"a\"\n}\n", invalid: true},
		{
			// The mistake is the type: `int` for `Int!`.
			name:    "declaration with a lowercase type in a block",
			src:     "let v = {\n  count: int = 1\n  count\n}\nprint(v)\n",
			invalid: true,
		},
		{
			name: "single-brace record of an interpolating string",
			src:  "let n = \"Ada\"\nlet p = { name: \"hi ${n}\" }\n",
			want: "main.dang:2:9: error: syntax error: a record literal needs double braces\n" +
				"  hint: record literals use double braces: `{{ name: value }}`; `{ ... }` is a block\n" +
				"  docs: https://danglang.org/syntax#record-literals\n",
		},
		{name: "braces in strings", src: "let name = \"Ada\"\nprint(\"{ name: ${name} }\")\nprint('{ name: x }')\n"},

		// interpolating strings
		{name: "loop words in strings", src: "let x = 1\nprint(\"for ${x} in xs, while ${x}\")\n"},
		{
			// It has a hint of its own: write it as text.
			name:    "undefined name in an interpolation",
			src:     "print(\"${while}\")\n",
			invalid: true,
		},
		{name: "a record in an interpolation", src: "print(\"${ {{ a: 1 }}.a }\")\n"},

		// truthiness
		{
			name: "list condition",
			src:  "let xs = [1]\nif (xs) { print(\"some\") }\n",
			want: "main.dang:2:5: error: condition must be Boolean!, got [Int!]!\n" +
				"  hint: there is no truthiness: test explicitly, e.g. `x != null` or `!xs.isEmpty`\n" +
				"  docs: https://danglang.org/control-flow#if-else\n",
		},
		{
			name: "logical operand",
			src:  "let n = 1\nprint(n and true)\n",
			want: "main.dang:2:7: error: logical 'and' left operand must be Boolean!, got Int!\n" +
				"  hint: there is no truthiness: test explicitly, e.g. `x != null` or `!xs.isEmpty`\n" +
				"  docs: https://danglang.org/control-flow#if-else\n",
		},
		{
			name: "negated string",
			src:  "let s = \"x\"\nprint(!s)\n",
			want: "main.dang:2:7: error: the operand of ! must be Boolean!, got String!\n" +
				"  hint: there is no truthiness: test explicitly, e.g. `x != null` or `!xs.isEmpty`\n" +
				"  docs: https://danglang.org/control-flow#if-else\n",
		},
		{name: "explicit test", src: "let xs = [1]\nif (!xs.isEmpty) { print(\"some\") }\n"},
		{
			// A nullable Boolean has advice of its own.
			name:    "nullable Boolean condition",
			src:     "let b: Boolean = null\nif (b) { print(\"yes\") }\n",
			invalid: true,
		},
		{
			// Decoded data needs a type, not a test.
			name:    "Decoded condition",
			src:     "let ok = YAML.decode(\"true\")\nif (ok) { print(\"yes\") }\n",
			invalid: true,
		},
		{
			// A function needs a call, not a test.
			name:    "function condition",
			src:     "positive(x: Int!): Boolean! { x > 0 }\nif (&positive) { print(\"yes\") }\n",
			invalid: true,
		},

		// query-as-data: on the web target, where a GraphQL expression is
		// the query it describes.
		{
			name: "a query computed with",
			web:  true,
			src:  "import Test\n\npub names = users.{{name}}.map { u => u.name }\n",
			want: "main.dang:3:13: error: field \"map\" not found in GraphQL.Query[[{name: String!}!]!]\n" + queryAsData,
		},
		{
			name: "a query computed with, beside Live",
			web:  true,
			src:  "import Live\nimport Test\n\npub names = users.{{name}}.map { u => u.name }\n",
			want: "main.dang:4:13: error: field \"map\" not found in GraphQL.Query[[{name: String!}!]!]\n" + queryAsDataWithLive,
		},
		{
			name: "a held query's data, beside Live",
			web:  true,
			src:  "import Live\nimport Test\n\nlet q = GraphQL.query { users.{{name}} }\npub first = q[0]\n",
			want: "main.dang:5:13: error: cannot index non-collection type GraphQL.Query[[{name: String!}!]!]!\n" + queryAsDataWithLive,
		},
		{
			name: "a query where its data is declared",
			web:  true,
			src:  "import Test\n\npub version: String! {\n  serverInfo.version\n}\n",
			want: "main.dang:3:22: error: return type mismatch: declared String!, inferred GraphQL.Query[String!]!\n" + queryAsData,
		},
		{
			name: "a held query's data",
			web:  true,
			src:  "import Test\n\nlet q = GraphQL.query { users.{{name}} }\npub first = q[0]\n",
			want: "main.dang:4:13: error: cannot index non-collection type GraphQL.Query[[{name: String!}!]!]!\n" + queryAsData,
		},
		{
			// Not truthiness: there is nothing here to test yet.
			name: "a query as a condition",
			web:  true,
			src:  "import Test\n\nif (serverInfo.totalUsers > 0) { print(\"some\") }\n",
			want: "main.dang:3:5: error: operator greater_than is not defined between types GraphQL.Query[Int!]! and Int!\n" + queryAsData,
		},
		{
			name: "a query interpolated",
			web:  true,
			src:  "import Test\n\npub banner = \"v${serverInfo.version}\"\n",
			want: "main.dang:3:18: error: cannot interpolate GraphQL.Query[String!]!: it is a query, not the text it would fetch\n" + queryAsData,
		},
		{
			// The test meant is of the data: of the query it is always the
			// same.
			name: "a query tested for null",
			web:  true,
			src:  "import Test\n\npub found = user(id: \"1\").{{name}} != null\n",
			want: "main.dang:3:13: error: cannot compare GraphQL.Query[{name: String!}]! with null: it is a query, which never is, not the data it would fetch\n" + queryAsData,
		},
		{
			name: "a held query tested for null",
			web:  true,
			src:  "import Test\n\nlet q = GraphQL.query { user(id: \"1\").{{name}} }\npub missing = null == q\n",
			want: "main.dang:4:15: error: cannot compare GraphQL.Query[{name: String!}]! with null: it is a query, which never is, not the data it would fetch\n" + queryAsData,
		},
		// A query used as a query, of the wrong data: no data was wanted.
		{
			name:    "a query of other data declared",
			web:     true,
			src:     "import Test\n\npub total: GraphQL.Query[Int!]! {\n  serverInfo.version\n}\n",
			invalid: true,
		},
		{
			name:    "a query of other data passed",
			web:     true,
			src:     "import Test\n\nlet count(q: GraphQL.Query[Int!]!): String! {\n  q.document\n}\n\npub doc = count(serverInfo.version)\n",
			invalid: true,
		},
		{
			name:    "a query's member misspelled",
			web:     true,
			src:     "import Test\n\npub doc = users.{{name}}.documnt\n",
			invalid: true,
		},
		// A held query is opaque, as an expression is.
		{
			name: "a held query interpolated",
			web:  true,
			src:  "import Test\n\nlet q = GraphQL.query { users.{{name}} }\npub text = \"${q}\"\n",
			want: "main.dang:4:15: error: cannot interpolate GraphQL.Query[[{name: String!}!]!]!: it is a query, not the text it would fetch\n" + queryAsData,
		},
		{
			name: "a query to text",
			web:  true,
			src:  "import Test\n\npub text = toString(serverInfo.version)\n",
			want: "main.dang:3:21: error: cannot convert GraphQL.Query[String!]! to text: a query is opaque, a request rather than the data it would fetch\n" + queryAsData,
		},
		{name: "a query fetched", web: true, src: "import Live\nimport Test\n\npub load = fetch(users.{{name}}).map { us => us.length }\n"},
		{name: "a query's own members", web: true, src: "import Test\n\npub doc = users.{{name}}.document\n"},
		// A script reads: the same code is its data.
		{name: "a script's read", imports: true, src: "import Test\n\npub names: [String!]! {\n  users.{{name}}.map { u => u.name }\n}\n"},
		{
			// Off the web target a query is still no list, and no pitfall.
			name:    "a script's query",
			imports: true,
			src:     "import Test\n\nlet q = GraphQL.query { users.{{name}} }\npub first = q[0]\n",
			invalid: true,
		},
		{
			// Not a query at all: an object can't be held.
			name:    "a held object",
			web:     true,
			src:     "import Test\n\npub info = serverInfo\n",
			invalid: true,
		},

		// mutation-as-data: on the web target a GraphQL expression that
		// starts at the import's Mutation is the mutation it describes.
		{
			name: "a mutation compared",
			web:  true,
			src:  "import Test\n\npub gone = Mutation.deleteUser(id: \"User:1\") == true\n",
			want: "main.dang:3:12: error: cannot compare GraphQL.Mutation[Boolean!]! with Boolean!: they are unrelated types\n" + mutationAsData,
		},
		{
			name: "a mutation compared, beside Live",
			web:  true,
			src:  "import Live\nimport Test\n\npub gone = Mutation.deleteUser(id: \"User:1\") == true\n",
			want: "main.dang:4:12: error: cannot compare GraphQL.Mutation[Boolean!]! with Boolean!: they are unrelated types\n" + mutationAsDataWithLive,
		},
		{
			name: "a mutation where its data is declared",
			web:  true,
			src:  "import Test\n\npub gone: Boolean! {\n  Mutation.deleteUser(id: \"User:1\")\n}\n",
			want: "main.dang:3:20: error: return type mismatch: declared Boolean!, inferred GraphQL.Mutation[Boolean!]!\n" + mutationAsData,
		},
		{
			name: "a mutation's data selected from",
			web:  true,
			src:  "import Test\n\npub node = Mutation.touchNode(id: \"User:1\").{{id}}.id\n",
			want: "main.dang:3:12: error: field \"id\" not found in GraphQL.Mutation[{id: ID!}!]\n" + mutationAsData,
		},
		{
			name: "a mutation interpolated",
			web:  true,
			src:  "import Test\n\npub said = \"gone: ${Mutation.deleteUser(id: \"User:1\")}\"\n",
			want: "main.dang:3:21: error: cannot interpolate GraphQL.Mutation[Boolean!]!: it is a mutation, not the text it would answer with\n" + mutationAsData,
		},
		// A mutation used as a query: a query was wanted, not data.
		{
			name:    "a mutation fetched",
			web:     true,
			src:     "import Live\nimport Test\n\npub load = fetch(Mutation.deleteUser(id: \"User:1\"))\n",
			invalid: true,
		},
		{
			name:    "a mutation in a query block",
			web:     true,
			src:     "import Test\n\npub q = GraphQL.query { Mutation.deleteUser(id: \"User:1\") }\n",
			invalid: true,
		},
		{name: "a mutation sent", web: true, src: "import Live\nimport Test\n\npub gone = send(Mutation.deleteUser(id: \"User:1\")).map { ok => ok }\n"},
		{name: "a mutation's own members", web: true, src: "import Test\n\npub doc = Mutation.deleteUser(id: \"User:1\").document\n"},
		// A script's mutation runs, and a mutation block describes one on
		// every target.
		{name: "a script's mutation", imports: true, src: "import Test\n\npub gone: Boolean! {\n  Mutation.deleteUser(id: \"User:1\")\n}\n"},
		{name: "a script's mutation block", imports: true, src: "import Test\n\npub gone = GraphQL.mutation { Mutation.deleteUser(id: \"User:1\") }\n"},

		// held-mutation: a script selects a mutation's data where it calls
		// it.
		{
			name:    "a mutation's object held",
			imports: true,
			src:     "import Test\n\npub touched = Mutation.touchNode(id: \"User:1\")\n",
			want:    "main.dang:3:15: error: Mutation.touchNode(id: \"User:1\") is a Test.Node! reached through a mutation, which can't be held: each read of it would send the mutation again\n" + heldMutation,
		},
		{
			name:    "a mutation's object selected without its fields",
			imports: true,
			src:     "import Test\n\npub r = Mutation.{{ touched: touchNode(id: \"User:1\") }}\n",
			want:    "main.dang:3:21: error: touched is a Test.Node!, selected without its fields: a GraphQL object reached through a mutation can't be held, as each read of it would send the mutation again\n" + heldMutation,
		},
		{name: "a mutation's leaf", imports: true, src: "import Test\n\npub id = Mutation.touchNode(id: \"User:1\").id\n"},
		{name: "a mutation's data selected", imports: true, src: "import Test\n\npub node = Mutation.touchNode(id: \"User:1\").{{ id }}\n"},
		{name: "a query's object held", imports: true, src: "import Test\n\npub user = primaryUser\n"},
		{
			// The web target refuses any object held, mutation or not.
			name:    "a web mutation's object held",
			web:     true,
			src:     "import Test\n\npub touched = Mutation.touchNode(id: \"User:1\")\n",
			invalid: true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			src := mapFS(map[string]string{"main.dang": tt.src})
			opts := analysis.Options{Version: tt.version}
			if tt.web || tt.imports {
				schema, err := dang.SchemaFromSDLFile(filepath.Join("..", "..", "..", "tests", "gqlserver", "schema.graphqls"))
				require.NoError(t, err)
				opts.ImportConfigs = []dang.ImportConfig{{Name: "Test", Schema: schema}}
			}
			if tt.web {
				opts.Target = dang.TargetWeb
			}
			a, err := analysis.Analyze(context.Background(), src, ".", opts)
			require.NoError(t, err)
			diags := a.Diagnostics()
			rendered := analysis.Render(diags, analysis.RenderOptions{})
			if tt.want == "" {
				if !tt.invalid {
					require.Empty(t, diags, "valid code:\n%s", rendered)
					return
				}
				require.NotEmpty(t, diags, "invalid code")
				for _, d := range diags {
					require.Empty(t, d.Pitfall, "not a pitfall:\n%s", rendered)
				}
				return
			}
			require.Equal(t, tt.want, rendered)
		})
	}
}
