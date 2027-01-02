package dang

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

const commandDropped = "this command is never performed: its value is dropped here; a command does nothing until it is emitted: `emit` it"

// A query, a mutation or a command whose value goes nowhere does nothing,
// so it is refused wherever it is written. The web target's cases are in
// tests/web (must_use_*.dang). Off the web target the rule is the same: a
// script's query and mutation blocks only describe, and a dropped one does
// nothing. Its ordinary GraphQL runs where it is written, a statement
// included.
func TestMustUseInScripts(t *testing.T) {
	for name, tc := range map[string]struct{ src, want string }{
		"a mutation block statement": {
			src:  "GraphQL.mutation { Mutation.addUser(name: \"x\").{{name}} }\nprint(\"added\")",
			want: "this mutation is never sent: its value is dropped here; a mutation block only describes a change: send it, `GraphQL.send(...)`",
		},
		"a query block statement": {
			src:  "GraphQL.query { users.{{name}} }\nprint(\"read\")",
			want: "this query is never fetched: its value is dropped here; a query block only describes a read: run it, `GraphQL.run(...)`",
		},
		"the last statement": {
			src:  "print(\"added\")\nGraphQL.mutation { Mutation.addUser(name: \"x\").{{name}} }",
			want: "this mutation is never sent: its value is dropped here",
		},
		"in each": {
			src:  "[\"a\", \"b\"].each { n => GraphQL.mutation { Mutation.addUser(name: n).{{name}} } }",
			want: "this mutation is never sent: its value is dropped here",
		},
		"bound in a function and unused": {
			src:  "pub add(n: String!): String! {\n  let m = GraphQL.mutation { Mutation.addUser(name: n).{{name}} }\n  n\n}",
			want: "this mutation is never sent: nothing reads `m`",
		},
		"unused under an inner let of its name": {
			src:  "pub add(n: String!): String! {\n  let m = GraphQL.mutation { Mutation.removeUser(name: \"x\") }\n  if (true) { let m = \"inner\"; print(m) }\n  n\n}",
			want: "this mutation is never sent: nothing reads `m`",
		},
		"a query unused under an inner let of its name": {
			src:  "pub add(n: String!): String! {\n  let q = GraphQL.query { users.{{name}} }\n  if (true) { let q = \"inner\"; print(q) }\n  n\n}",
			want: "this query is never fetched: nothing reads `q`",
		},
		"rescued": {
			src:  "pub add(n: String!): String! {\n  GraphQL.mutation { Mutation.addUser(name: n).{{name}} } rescue null\n  n\n}",
			want: "this mutation is never sent: its value is dropped here",
		},
		"a branch in a dropped handle operand": {
			src:  "type Tick { n: Int! }\n{ emit Tick(1); if (true) { GraphQL.query { users.{{name}} } } else { 0 } } handle { t: Tick! => {} }",
			want: "this query is never fetched: its value is dropped here",
		},
		"a rescue clause's": {
			src:  "pub add(n: String!): String! {\n  { raise \"no\" } rescue { e: Error! => GraphQL.mutation { Mutation.addUser(name: e.message).{{name}} } }\n  n\n}",
			want: "this mutation is never sent: its value is dropped here",
		},
		"a command not emitted before another command": {
			src:  "import Web\n\npub save: Int! emits Cmd[String!]! {\n  saveItem(\"k\", \"a\").discard\n  emit saveItem(\"k\", \"b\").discard\n  1\n}",
			want: commandDropped,
		},
		"a command or a query": {
			src:  "import Web\n\nif (true) { saveItem(\"k\", \"b\").discard } else { GraphQL.query { users.{{name}} } }\nprint(\"done\")",
			want: "this command is never performed: its value is dropped here",
		},
		"a command forwarded without emit": {
			src: `import Web

type Child {
  n: Int! = 0
  update(msg: String!): Child! emits Cmd[String!]! {
    emit saveItem("k", msg).discard
    self
  }
}

pub forward(c: Child!): Child! emits Cmd[String!]! {
  c.update("x") handle {
    cmd: Cmd! => cmd.map { m => m }
  }
}`,
			want: commandDropped,
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := writeFiles(t, mutationFiles("", "import Test\n\n"+tc.src+"\n"))
			err := RunFile(context.Background(), filepath.Join(dir, "main.dang"), false)
			require.Error(t, err)
			require.Contains(t, ansiCodes.ReplaceAllString(err.Error(), ""), "Error: "+tc.want)
		})
	}
}

// What uses a script's query, mutation or command is accepted: a `let`
// that is a block's value is returned, and a rescue's value bound.
func TestMustUseInScriptsAccepts(t *testing.T) {
	for name, src := range map[string]string{
		"a handle bound": "type Tick { n: Int! }\nlet q = { emit Tick(1); GraphQL.query { users.{{name}} } } handle { t: Tick! => {} }\nprint(toString(q != null))",
		"a let returned": "let mk(): GraphQL.Query[[{{name: String!}}!]!]! {\n  let q = GraphQL.query { users.{{name}} }\n}\n\nprint(toString(mk() != null))",
		"a command let returned": "import Web\n\nlet mk(): Cmd[String!]! {\n  let c = saveItem(\"k\", \"v\").discard\n}\n\nprint(mk().name)",
		"a rescue bound": "let q = GraphQL.query { users.{{name}} } rescue null\nprint(toString(q != null))",
	} {
		t.Run(name, func(t *testing.T) {
			dir := writeFiles(t, mutationFiles("", "import Test\n\n"+src+"\n"))
			require.NoError(t, RunFile(context.Background(), filepath.Join(dir, "main.dang"), false))
		})
	}

	// A callee reading the block's result keeps its own error: sortBy's
	// key is Ordered, which a command isn't.
	dir := writeFiles(t, mutationFiles("", "import Web\nimport Test\n\nlet sorted = [\"a\"].sortBy { s => saveItem(s, \"v\").discard }\n"))
	err := RunFile(context.Background(), filepath.Join(dir, "main.dang"), false)
	require.Error(t, err)
	require.NotContains(t, err.Error(), "never performed")
}

// An interactive entry's last form is its result, which is shown: a
// session (a REPL, a host's snippet) may end with a query or a mutation.
// What comes before it is a statement as anywhere.
func TestMustUseEntryResult(t *testing.T) {
	ctx := context.Background()
	for name, target := range map[string]string{"a script": "", "the web target": "web"} {
		t.Run(name, func(t *testing.T) {
			dir := writeFiles(t, mutationFiles(target, "import Test\n\npub n = 1\n"))
			mod, err := LoadDir(ctx, dir, LoadOptions{})
			require.NoError(t, err)
			defer mod.Close()
			session, err := mod.NewSession(ctx)
			require.NoError(t, err)

			snippet, err := session.Check(ctx, "", "import Test\n\nGraphQL.mutation { Mutation.addUser(name: \"x\").{{name}} }")
			require.NoError(t, err)
			require.Contains(t, snippet.Type.String(), "GraphQL.Mutation")

			_, err = session.Check(ctx, "", "import Test\n\nGraphQL.mutation { Mutation.addUser(name: \"x\").{{name}} }\nn")
			require.ErrorContains(t, err, "this mutation is never sent: its value is dropped here")
		})
	}
}
