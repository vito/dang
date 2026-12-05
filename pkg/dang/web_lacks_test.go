package dang

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// What the JS backend lacks is refused on the web target where the module
// is checked, by every command in the same words, rather than by the JS
// build alone after `dang <dir>` and `dang serve --server` took it. (Round
// 6: replay-redteam's TestRedteamWebHostsDisagree, r4-runtime's "js yaml",
// "js toml static", "js big literal" and "js from yaml", r4-pl and
// replay-redteam's import held in a local.)
func TestWebTargetLacksJS(t *testing.T) {
	const (
		noYAML = "YAML is unavailable on the web target: compiled to JS, there is no YAML encoding or decoding yet"
		noTOML = "TOML is unavailable on the web target: compiled to JS, there is no TOML encoding or decoding yet"
		noRun  = "GraphQL.run is unavailable on the web target: it sends a query from where the program runs and waits for the response"
		noSend = "GraphQL.send is unavailable on the web target: it sends a mutation from where the program runs and waits for the response"
	)
	for name, tc := range map[string]struct{ update, rest, want string }{
		"YAML.decode": {
			update: "names = YAML.decode(msg) :: [String!]!",
			want:   noYAML,
		},
		"YAML.encode": {
			update: "names = [YAML.encode({{a: 1}})]",
			want:   noYAML,
		},
		"TOML.decode": {
			update: "names = [toString(TOML.decode(msg) :: {{a: Int!}}!)]",
			want:   noTOML,
		},
		"YAML held": {
			update: "let y = YAML",
			want:   noYAML,
		},
		"fromYAML": {
			update: "names = fromYAML(msg) :: [String!]!",
			want:   noYAML,
		},
		"YAML's encode selected": {
			update: "let y = YAML.{{encode}}",
			want:   noYAML,
		},
		"an Int literal past 2^53": {
			update: "names = [toString(9007199254740993)]",
			want:   "Int literal 9007199254740993 is outside the web target's 53-bit Int range: compiled to JS, an Int is a number, exact to ±2^53",
		},
		"the largest Int literal": {
			update: "names = [toString(9223372036854775807)]",
			want:   "Int literal 9223372036854775807 is outside the web target's 53-bit Int range",
		},
		"a GraphQL import held": {
			update: "let t = Test\n    emit fetch(t.users.{{name}}).map { us => us[0]!.name }",
			want:   "Test is an import, which on the web target can't be held as a value: select from it where it is used, Test.<name>",
		},
		"a Dang module held": {
			update: "let u = Users\n    names = [u.shout(msg)]",
			want:   "Users is an import, which on the web target can't be held as a value: select from it where it is used, Users.<name>",
		},
		// GraphQL.run reached through a `{{ }}` selection, which sent and
		// waited in the interpreter (r4-pl).
		"run through a selection": {
			update: "let r = GraphQL.{{run}}\n    names = r.run(users.{{name}}).map { u => u.name }",
			want:   noRun,
		},
		"run through a selection, aliased": {
			update: "let g = GraphQL.{{go: run}}",
			want:   noRun,
		},
		"run through a held GraphQL's selection": {
			update: "let g = GraphQL\n    let r = g.{{run}}",
			want:   noRun,
		},
		// GraphQL.send, which sends a mutation and waits, the same.
		"send": {
			update: "names = [GraphQL.send(GraphQL.mutation { Mutation.addUser(name: msg).{{name}} }).name]",
			want:   noSend,
		},
		"send through a selection": {
			update: "let s = GraphQL.{{send}}\n    names = [s.send(GraphQL.mutation { Mutation.addUser(name: msg).{{name}} }).name]",
			want:   noSend,
		},
		"send through a selection, aliased": {
			update: "let g = GraphQL.{{run: send}}",
			want:   noSend,
		},
		"send through a held GraphQL's selection": {
			update: "let g = GraphQL\n    let s = g.{{send}}",
			want:   noSend,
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

// What the JS backend has is not refused: the largest Int it holds, JSON,
// an import selected from, the builtin imports it has, held, and YAML's
// and TOML's literals and directives.
func TestWebTargetLacksJSAccepts(t *testing.T) {
	for name, tc := range map[string]struct{ update, rest string }{
		"the largest Int it holds":   {update: "names = [toString(9007199254740991), toString(-9007199254740991)]"},
		"JSON":                       {update: "names = [JSON.encode(names)]"},
		"imports selected from":      {update: "emit fetch(Test.users.{{name}}).map { us => Users.shout(us[0]!.name) }"},
		"a builtin import held":      {update: "let j = JSON\n    names = [j.encode(names)]"},
		"GraphQL selected from":      {update: "emit fetch(GraphQL.query { users.{{name}} }).map { us => us[0]!.name }"},
		"an import in a query block": {update: "emit query { Test.{{ all: users.{{name}} }} }.map { r => r.all[0]!.name }"},
		"a YAML literal":             {update: "let doc: YAML! = \"a: 1\"\n    names = [toString(doc)]"},
		"YAML's directives":          {rest: "\ntype Saved {\n  name: String!\n  pub note @YAML.ignore @TOML.ignore = \"x\"\n}\n"},
	} {
		t.Run(name, func(t *testing.T) {
			files := targetFiles("web", liveApp(tc.update, "", tc.rest), queryLibrary, "")
			require.Empty(t, checkEverywhere(t, filepath.Join(writeFiles(t, files), "app")))
		})
	}
}

// Off the web target the interpreter does all of it, as before.
func TestWebTargetLacksJSScripts(t *testing.T) {
	dir := writeFiles(t, mutationFiles("", `import Test

let t = Test
let r = GraphQL.{{run, send}}
print(YAML.encode({{a: 1}}))
print(9223372036854775807)
print(GraphQL.query { serverName }.document)
`))
	require.Equal(t, "a: 1\n9223372036854775807\nquery Query { f0: serverName }", runMain(context.Background(), t, dir))
}
