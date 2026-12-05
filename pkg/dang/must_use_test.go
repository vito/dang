package dang

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

const (
	webMutationDropped = "this mutation is never sent: its value is dropped here; on the web target a mutation only describes a change: send it, `emit send(...).map { data => ... }`"
	webQueryDropped    = "this query is never fetched: its value is dropped here; on the web target a query only describes a read: fetch it, `emit fetch(...).map { data => ... }`"
	commandDropped     = "this command is never performed: its value is dropped here; a command does nothing until it is emitted: `emit` it"
)

// A query, a mutation or a command whose value goes nowhere does nothing,
// so it is refused wherever it is written, by every command alike: a
// statement, the tail of a branch or a block whose value goes nowhere, a
// block whose result each drops, a local nothing reads, and Live's send and
// fetch without emit. (Round 6's probes: replay-redteam's
// TestRedteamWebDiscardedMutations, r4-web's 04/07/30/31/32/39, r5-fresh's
// C1-C6, r6-fresh's "command built and dropped" and "mutation bound and
// dropped", each accepted before.)
func TestMustUseOnTheWebTarget(t *testing.T) {
	for name, tc := range map[string]struct{ update, rest, want string }{
		"a statement": {
			update: "Mutation.addUser(name: msg).{{name}}",
			want:   webMutationDropped,
		},
		"a statement, grouped": {
			update: "(Mutation.addUser(name: msg).{{name}})",
			want:   webMutationDropped,
		},
		"in an if": {
			update: "if (msg != \"\") { Mutation.addUser(name: msg).{{name}} }",
			want:   webMutationDropped,
		},
		"in an else": {
			update: "if (msg == \"\") { names = [] } else { Mutation.addUser(name: msg).{{name}} }",
			want:   webMutationDropped,
		},
		"in an else if": {
			update: "if (msg == \"\") { names = [] } else if (msg == \"x\") { Mutation.addUser(name: msg).{{name}} }",
			want:   webMutationDropped,
		},
		"in a case arm": {
			update: "case (msg) {\n      \"add\" => Mutation.addUser(name: msg).{{name}}\n      else => { names = [] }\n    }",
			want:   webMutationDropped,
		},
		"in a nested block": {
			update: "if (msg != \"\") {\n      if (msg != \"x\") { Mutation.addUser(name: msg).{{name}} }\n    }",
			want:   webMutationDropped,
		},
		"in each": {
			update: "names.each { n => Mutation.addUser(name: n).{{name}} }",
			want:   webMutationDropped,
		},
		"bound and unused": {
			update: "let added = Mutation.addUser(name: msg).{{name}}",
			want:   "this mutation is never sent: nothing reads `added`; on the web target a mutation only describes a change",
		},
		"a helper's, dropped": {
			update: "adding(msg)",
			rest:   "\nlet adding(name: String!): GraphQL.Mutation[{{name: String!}}!]! {\n  Mutation.addUser(name: name).{{name}}\n}\n",
			want:   webMutationDropped,
		},
		"a module's last statement": {
			rest: "\nMutation.addUser(name: \"x\").{{name}}\n",
			want: webMutationDropped,
		},
		"a query statement": {
			update: "users.{{name}}",
			want:   webQueryDropped,
		},
		"a query in each": {
			update: "names.each { n => user(name: n).{{name}} }",
			want:   webQueryDropped,
		},
		"send without emit": {
			update: "send(Mutation.addUser(name: msg).{{name}})",
			want:   commandDropped,
		},
		"send and map without emit": {
			update: "send(Mutation.addUser(name: msg).{{name}}).map { u => u.name }",
			want:   commandDropped,
		},
		"fetch without emit": {
			update: "fetch(users.{{name}}).map { us => us[0]!.name }",
			want:   commandDropped,
		},
		"a command bound and unused": {
			update: "let c = fetch(users.{{name}}).map { us => us[0]!.name }",
			want:   "this command is never performed: nothing reads `c`; a command does nothing until it is emitted: `emit` it",
		},
		"a command in an if": {
			update: "if (msg != \"\") { send(Mutation.addUser(name: msg).{{name}}).map { u => u.name } }",
			want:   commandDropped,
		},
	} {
		t.Run(name, func(t *testing.T) {
			files := targetFiles("web", liveApp(tc.update, "", tc.rest), queryLibrary, "")
			verdict := checkEverywhere(t, filepath.Join(writeFiles(t, files), "app"))
			require.Contains(t, verdict, "Error: "+tc.want)
			require.Contains(t, verdict, "app/main.dang")
		})
	}
}

// What uses its value is accepted: emitted, returned, bound and read,
// assigned, emitted from a branch or from each, or a branch's value used.
func TestMustUseAccepts(t *testing.T) {
	for name, tc := range map[string]struct{ update, rest string }{
		"emitted": {
			update: "emit send(Mutation.addUser(name: msg).{{name}}).map { u => u.name }",
		},
		"bound, then emitted": {
			update: "let c = send(Mutation.addUser(name: msg).{{name}}).map { u => u.name }\n    emit c",
		},
		"emitted in an if": {
			update: "if (msg != \"\") { emit send(Mutation.addUser(name: msg).{{name}}).map { u => u.name } }",
		},
		"emitted in each": {
			update: "names.each { n => emit send(Mutation.addUser(name: n).{{name}}).map { u => u.name } }",
		},
		"a branch's value emitted": {
			update: "emit if (msg == \"\") { fetch(users.{{name}}).map { us => msg } } else { send(Mutation.addUser(name: msg).{{name}}).map { u => u.name } }",
		},
		"returned by a helper": {
			update: "emit adding(msg)",
			rest:   "\nlet adding(name: String!): Cmd[String!]! {\n  if (name == \"\") {\n    fetch(users.{{name}}).map { us => name }\n  } else {\n    send(Mutation.addUser(name: name).{{name}}).map { u => u.name }\n  }\n}\n",
		},
		// each's value, the list, is dropped: it is a list of commands, but
		// each emitted them. A list is never refused, so neither is
		// `names.map { ... }` dropping its commands.
		"mapped and emitted": {
			update: "names.map { n => send(Mutation.addUser(name: n).{{name}}).map { u => u.name } }.each { c => emit c }",
		},
		"a module's query bound": {
			rest: "\nlet everyone = users.{{name}}\n",
		},
	} {
		t.Run(name, func(t *testing.T) {
			files := targetFiles("web", liveApp(tc.update, "", tc.rest), queryLibrary, "")
			require.Empty(t, checkEverywhere(t, filepath.Join(writeFiles(t, files), "app")))
		})
	}
}

// Off the web target the rule is the same: a script's query and mutation
// blocks only describe, and a dropped one does nothing. Its ordinary
// GraphQL runs where it is written, a statement included.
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
		"rescued": {
			src:  "pub add(n: String!): String! {\n  GraphQL.mutation { Mutation.addUser(name: n).{{name}} } rescue null\n  n\n}",
			want: "this mutation is never sent: its value is dropped here",
		},
		"a rescue clause's": {
			src:  "pub add(n: String!): String! {\n  { raise \"no\" } rescue { e: Error! => GraphQL.mutation { Mutation.addUser(name: e.message).{{name}} } }\n  n\n}",
			want: "this mutation is never sent: its value is dropped here",
		},
		"a command not emitted in collect": {
			src:  "import Live\n\npub cmds = collect Cmd[String!]! {\n  emit saveItem(\"k\", \"a\")\n  saveItem(\"k\", \"b\")\n}",
			want: commandDropped,
		},
		"a command forwarded without emit": {
			src: `import Live

type Child {
  n: Int! = 0
  update(msg: String!): Child! emits Cmd[String!] {
    emit saveItem("k", msg)
    self
  }
}

pub forward(c: Child!): Child! emits Cmd[String!] {
  c.update("x") handle {
    cmd: Cmd => cmd.map { m => m }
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
		"a let returned": "import Live\n\nlet mk(): Cmd[String!]! {\n  let c = saveItem(\"k\", \"v\")\n}\n\nprint(mk().name)",
		"a rescue bound": "let q = GraphQL.query { users.{{name}} } rescue null\nprint(toString(q != null))",
	} {
		t.Run(name, func(t *testing.T) {
			dir := writeFiles(t, mutationFiles("", "import Test\n\n"+src+"\n"))
			require.NoError(t, RunFile(context.Background(), filepath.Join(dir, "main.dang"), false))
		})
	}

	// A callee reading the block's result keeps its own error: sortBy's
	// key is Ordered, which a command isn't.
	dir := writeFiles(t, mutationFiles("", "import Live\nimport Test\n\nlet sorted = [\"a\"].sortBy { s => saveItem(s, \"v\") }\n"))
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
