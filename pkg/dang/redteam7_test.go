package dang

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/vito/dang/v2/pkg/ioctx"
)

// Round 7 red-team probes of the must-use rule, the mutation-selection rule
// and opacity. Scripts run under the interpreter against a server that
// records what it is sent; web apps go through probeWeb (RunDir, LoadDir for
// the web target, CompileJS, then one dispatched message). Each asserts what
// happens at this commit; a comment says where that is a defect.

type r7Script struct {
	out, err string
	sent     []string
}

func r7RunScript(t *testing.T, main string) r7Script {
	t.Helper()
	rs := newRecordingServer(t)
	dir := writeFiles(t, map[string]string{
		"schema.graphqls": mutationSchema,
		"app/dang.toml":   "[imports.Test]\nschema = \"../schema.graphqls\"\nendpoint = \"" + rs.url + "\"\n",
		"app/main.dang":   "import Test\n" + main,
	})
	var out bytes.Buffer
	var res r7Script
	_, err := RunDir(ioctx.StdoutToContext(context.Background(), &out), filepath.Join(dir, "app"), false)
	res.out = strings.TrimSpace(out.String())
	if err != nil {
		res.err = firstError(ansiCodes.ReplaceAllString(err.Error(), ""))
	}
	res.sent = rs.documents()
	return res
}

// Holds: the mutation-selection rule. A Mutation field's object can't
// outlive its expression however it travels: through a generic identity, a
// parameter, a list, a record, an if, a block, a case, a default argument,
// a field default, a lazy top-level or method, an alias of Mutation or a
// reference to the field. Nothing is sent.
func TestRedteam7MutationSelectionHolds(t *testing.T) {
	const held = "reached through a mutation, which can't be held: each read of it would send the mutation again"
	for name, tc := range map[string]struct{ main, want string }{
		"held":             {"let u = Mutation.addUser(name: \"x\")\nprint(u.name)", held},
		"generic identity": {"let id[a](x: a): a { x }\nlet u = id(Mutation.addUser(name: \"x\"))\nprint(u.name)", held},
		"function arg":     {"let show(u: User!): String! { u.name + toString(u.status) }\nprint(show(Mutation.addUser(name: \"x\")))", held},
		"in a list":        {"let us = [Mutation.addUser(name: \"x\")]\nprint(us[0]!.name)", held},
		"in a record":      {"print({{u: Mutation.addUser(name: \"x\")}}.u.name)", held},
		"from an if":       {"print((if (true) { Mutation.addUser(name: \"x\") } else { Mutation.addUser(name: \"y\") }).name)", held},
		"from a block":     {"print([1].map { i => Mutation.addUser(name: \"x\") }[0]!.name)", held},
		"case":             {"print(case (Mutation.addUser(name: \"x\")) {\n  u: User! => u.name\n})", held},
		"default arg":      {"let f(u: User! = Mutation.addUser(name: \"x\")): String! { u.name }\nprint(f())", held},
		"field default":    {"type H {\n  pub u: User! = Mutation.addUser(name: \"x\")\n}\nprint(H.u.name)", held},
		"lazy top-level":   {"pub u: User! { Mutation.addUser(name: \"x\") }\nprint(u.name)", held},
		"method result":    {"type T {\n  pub u: User! { Mutation.addUser(name: \"x\") }\n}\nprint(T.u.name)", held},
		"asserted":         {"print(Mutation.rename(from: \"a\", to: \"b\")!.name)", "held before its data is selected"},
		"module alias":     {"let M = Mutation\nprint(M.addUser(name: \"x\").name)", "Mutation is the import's Mutation, which can't be held"},
		"reference":        {"let f = &Mutation.addUser\nprint(f(name: \"x\").name)", "Mutation.addUser is a mutation's field, which can't be held"},
		"block, unselected": {"print(GraphQL.send(GraphQL.mutation { Mutation.addUser(name: \"x\") }).name)", "addUser is a GraphQL object, not data"},
	} {
		t.Run(name, func(t *testing.T) {
			r := r7RunScript(t, tc.main)
			require.Contains(t, r.err, tc.want)
			require.Empty(t, r.sent)
		})
	}

	// Selected where it is called: sent once, read twice.
	r := r7RunScript(t, "let u = Mutation.addUser(name: \"x\").{{name, status}}\nprint(u.name)\nprint(u.status)")
	require.Empty(t, r.err)
	require.Equal(t, "ann\nUP", r.out)
	require.Len(t, r.sent, 1)
}

// DEFECT (must-use stops at the value's own type). A Query, Mutation or Cmd
// whose value goes nowhere is refused; one inside a list or a record that
// goes nowhere, one a `map` makes, one a handle clause takes and drops, or
// one collected and only counted is accepted by every command, sends
// nothing and hands the host nothing. In a script the same holds for
// mutation blocks.
func TestRedteam7MustUseEscapes(t *testing.T) {
	for name, main := range map[string]string{
		"list statement":    "[GraphQL.mutation { Mutation.removeUser(name: \"x\") }]\nprint(\"done\")",
		"list, bound":       "let ms = [GraphQL.mutation { Mutation.removeUser(name: \"x\") }]\nprint(\"done\")",
		"map statement":     "[\"a\", \"b\"].map { n => GraphQL.mutation { Mutation.removeUser(name: n) } }\nprint(\"done\")",
		"record, bound":     "let r = {{m: GraphQL.mutation { Mutation.removeUser(name: \"x\") }}}\nprint(\"done\")",
		"ignored by helper": "let ignore[a](x: a): Int! { 1 }\nprint(ignore(GraphQL.mutation { Mutation.removeUser(name: \"x\") }))",
	} {
		t.Run("script/"+name, func(t *testing.T) {
			r := r7RunScript(t, main)
			require.Empty(t, r.err)
			require.Empty(t, r.sent)
		})
	}
	// The bare statement, for contrast.
	r := r7RunScript(t, "GraphQL.mutation { Mutation.removeUser(name: \"x\") }\nprint(\"done\")")
	require.Contains(t, r.err, "this mutation is never sent")

	const child = `
type Child implements Component[String!] {
  update(msg: String!): Child! {
    emit send(Mutation.removeUser(name: msg)).map { ok => msg }
    self
  }

  view: Node[String!]! { p("c") }
}
`
	for name, tc := range map[string]struct{ update, rest string }{
		"map statement":         {update: "names.map { n => Mutation.removeUser(name: n) }"},
		"list statement":        {update: "[Mutation.removeUser(name: msg)]"},
		"commands, bound":       {update: "let cs = [send(Mutation.removeUser(name: msg))]"},
		"mapped commands":       {update: "let cs = names.map { n => send(Mutation.removeUser(name: n)) }"},
		"command in a record":   {update: "let r = {{c: send(Mutation.removeUser(name: msg))}}"},
		"handled and dropped":   {update: "Child.update(msg) handle {\n      cmd: Cmd => null\n    }", rest: child},
		"collected and counted": {update: "names = [toString(collect Cmd[String!]! { Child.update(msg) }.length)]", rest: child},
		"collected, bound":      {update: "let cs = collect Cmd[String!]! { Child.update(msg) }", rest: child},
	} {
		t.Run("web/"+name, func(t *testing.T) {
			p := probeWeb(t, tc.update, "", tc.rest)
			require.True(t, p.accepted(), "%v", p.verdicts)
			require.Empty(t, p.failed)
			require.Empty(t, p.sent)
			require.Equal(t, "[]", p.commands, "the mutation is never handed to the host")
		})
	}
	// Overwritten before it is read: the first mutation goes nowhere, and
	// only the second is handed to the host.
	over := probeWeb(t, "let m = Mutation.removeUser(name: \"a\")\n    m = Mutation.removeUser(name: msg)\n    emit send(m).map { ok => msg }", "", "")
	require.True(t, over.accepted(), "%v", over.verdicts)
	require.Contains(t, over.commands, `"variables\":{\"v0\":\"go\"}`)
	require.NotContains(t, over.commands, `\"v0\":\"a\"`)

	// Relayed, the child's mutation is a command, for contrast.
	p := probeWeb(t, "Child.update(msg) handle {\n      cmd: Cmd => emit cmd\n    }", "", child)
	require.Contains(t, p.commands, `"name":"mutation"`)
}

// DEFECT (opacity stops at a type variable). toString, interpolation and ==
// on a Query are refused where its type says Query; written once for any
// a, they take it, in scripts and on the web target alike (both backends
// agree: tests/web/redteam_opaque_generic.dang).
func TestRedteam7OpacityThroughGenerics(t *testing.T) {
	shown := r7RunScript(t, "let show[a](x: a): String! { toString(x) }\nprint(show(GraphQL.query { serverName }))")
	require.Empty(t, shown.err)
	require.Contains(t, shown.out, `document: "query Query { f0: serverName }"`)

	same := r7RunScript(t, "let same[a](x: a, y: a): Boolean! { x == y }\nprint(same(GraphQL.query { serverName }, GraphQL.query { serverName }))")
	require.Empty(t, same.err)
	require.Equal(t, "true", same.out)

	contains := r7RunScript(t, "let q = GraphQL.query { serverName }\nprint([q].contains(q))")
	require.Empty(t, contains.err)
	require.Equal(t, "true", contains.out)

	// JSON through a type variable isn't refused at check time either; the
	// interpreter fails on the Go value inside.
	encoded := r7RunScript(t, "let enc[a](x: a): String! { JSON.encode(x) }\nprint(enc(GraphQL.mutation { Mutation.removeUser(name: \"x\") }))")
	require.Contains(t, encoded.err, "json: unsupported type: func(")

	// Where the type is concrete, refused.
	boxed := r7RunScript(t, "type Box[a] {\n  pub v: a\n}\nprint(toString(Box(GraphQL.query { serverName })))")
	require.Contains(t, boxed.err, "a query is opaque")

	web := probeWeb(t, "names = [show(serverName)]", "", "\nlet show[a](x: a): String! { toString(x) }\n")
	require.True(t, web.accepted(), "%v", web.verdicts)
}
