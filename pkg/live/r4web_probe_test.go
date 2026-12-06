package live

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/vito/dang/v2/pkg/dang"
)

// Round-6 probes from the web-developer seat (r4-web): the errors a web
// developer hits first when writing data fetching and mutations on the web
// target. Each case is an `update` body in a small app; the test logs what
// each way of checking it says. It asserts nothing: it is a probe.

func r4App(t *testing.T, config, decls, update, view string) string {
	t.Helper()
	schema, err := filepath.Abs(filepath.Join("..", "..", "tests", "gqlserver", "schema.graphqls"))
	if err != nil {
		t.Fatal(err)
	}
	if view == "" {
		view = `p(names.join(", "))`
	}
	dir := t.TempDir()
	files := map[string]string{
		"dang.toml": config + fmt.Sprintf("\n[imports.Test]\nschema = %q\n", schema),
		"main.dang": `import HTML
import Live
import Test

type Go {
}

type Loaded {
  names: [String!]!
}

type Failed {
  reason: String!
}

union Msg = Go | Loaded | Failed
` + decls + `
type App implements Component[Msg!] {
  names: [String!]! = []
  id: ID! = "User:1"
  draft: String! = ""
  error: String = null

  update(msg: Msg!): App! {
    case (msg) {
      g: Go! => {
        ` + update + `
      }
      l: Loaded! => { names = l.names }
      f: Failed! => { error = f.reason }
    }
    self
  }

  view: Node[Msg!]! { ` + view + ` }
}

let live = start(App)
`,
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

type r4Case struct {
	decls, update, view string
	config              string
}

func TestR4WebFirstErrors(t *testing.T) {
	cases := map[string]r4Case{
		"00 ok: fetch and map": {
			update: `emit fetch(users.{{name}}).map { us => Loaded(us.map { u => u.name }) }`,
		},
		"01 query used as data": {
			update: `names = users.{{name}}.map { u => u.name }`,
		},
		"02 query in view": {
			view: `p(serverInfo.version)`,
		},
		"03 query interpolated in view": {
			view: "p(\"v${serverInfo.version}\")",
		},
		"04 mutation as a statement": {
			update: `Mutation.deleteUser(id: id)`,
		},
		"05 fetch of a mutation": {
			update: `emit fetch(Mutation.deleteUser(id: id)).map { ok => Loaded([]) }`,
		},
		"06 send of a query": {
			update: `emit send(users.{{name}}).map { us => Loaded([]) }`,
		},
		"07 command built, not emitted": {
			update: `fetch(users.{{name}}).map { us => Loaded(us.map { u => u.name }) }`,
		},
		"08 input constructor": {
			update: `emit send(Mutation.createUser(input: CreateUserInput(name: draft, email: "a@b.c")).{{id}}).map { u => Loaded([u.id]) }`,
		},
		"09 input record, nullable field left out": {
			update: `emit send(Mutation.createUser(input: {{name: draft, email: "a@b.c"}}).{{id}}).map { u => Loaded([u.id]) }`,
		},
		"10 input record, bare null": {
			update: `emit send(Mutation.createUser(input: {{name: draft, email: "a@b.c", age: null}}).{{id}}).map { u => Loaded([u.id]) }`,
		},
		"11 update input, one field": {
			update: `emit send(Mutation.updateUser(id: id, input: {{name: draft}}).{{name}}).map { u => Loaded([u!.name]) }`,
		},
		"12 update input, non-null string for nullable": {
			update: `emit send(Mutation.updateUser(id: id, input: {{name: draft, email: null :: String, age: null :: Int}}).{{name}}).map { u => Loaded([u!.name]) }`,
		},
		"13 map then rescuing, no cast": {
			update: `emit fetch(users.{{name}}).map { us => Loaded(us.map { u => u.name }) }.rescuing { e => Failed(e.message) }`,
		},
		"14 held object": {
			update: `let u = user(id: id)
        emit fetch(u.{{name}}).map { x => Loaded([x!.name]) }`,
		},
		"15 null check on a query": {
			update: `if (user(id: id).{{name}} != null) { names = ["found"] }`,
		},
		"16 GraphQL.run": {
			update: `names = GraphQL.run(GraphQL.query { users.{{name}} }).map { u => u.name }`,
		},
		"17 argument that queries": {
			update: `emit fetch(user(id: primaryUser.id).{{name}}).map { x => Loaded([x!.name]) }`,
		},
		"18 mutation then refetch": {
			update: `emit send(Mutation.deleteUser(id: id)).andThen { ok => fetch(users.{{name}}) }.map { us => Loaded(us.map { u => u.name }) }`,
		},
		"19 mutation and query in one request": {
			update: `emit mutate { {{gone: Mutation.deleteUser(id: id), rest: users.{{name}}}} }.map { r => Loaded(r.rest.map { u => u.name }) }`,
		},
		"20 two commands at once": {
			update: `emit fetch(users.{{name}}).map { us => Loaded(us.map { u => u.name }) }
        emit fetch(serverInfo.version).map { v => Loaded([v]) }`,
		},
		"21 union result of a mutation": {
			update: `emit send(Mutation.touchResult(id: id).{{ ... on User {{ name }}, ... on Post {{ title }} }}).map { r =>
          case (r) {
            u: User! => Loaded([u.name])
            p: Post! => Loaded([p.title])
          }
        }`,
		},
		"22 fragment on Mutation": {
			decls: "\nfragment Gone on Mutation {{ gone: deleteUser(id: \"User:2\") }}\n",
			update: `emit mutate { Test.Mutation.{{ ...Gone }} }.map { r => Loaded([toString(r.gone)]) }`,
		},
		"23 query typed helper, return type left out": {
			decls:  "\nlet byId(id: ID!) { user(id: id).{{name}} }\n",
			update: `emit fetch(byId(id)).map { x => Loaded([x!.name]) }`,
		},
		"24 enum argument and input of enums": {
			update: `emit fetch(sortedUsers(sort: {{field: UserSortField.NAME, direction: SortDirection.ASC}}).{{name}}).map { us => Loaded(us.map { u => u.name }) }`,
		},
		"25 no target declared": {
			config: " ",
			update: `emit fetch(users.{{name}}).map { us => Loaded(us.map { u => u.name }) }`,
		},
		"26 forgot fetch: emit a query": {
			update: `emit users.{{name}}`,
		},
		"27 query compared / stored in a field of data type": {
			update: `names = [serverInfo.version]`,
		},
		"28 mutation as data": {
			update: `names = [Mutation.createUser(input: {{name: draft, email: "a@b.c", age: null :: Int}}).{{name}}.name]`,
		},
		"30 mutation statement, not last": {
			update: `Mutation.deleteUser(id: id)
        names = []`,
		},
		"31 send built, not emitted, not last": {
			update: `send(Mutation.deleteUser(id: id))
        names = []`,
		},
		"32 query statement, not last": {
			update: `users.{{name}}
        names = []`,
		},
		"33 map cast then rescuing": {
			update: `emit fetch(users.{{name}}).map { us => Loaded(us.map { u => u.name }) :: Msg! }.rescuing { e => Failed(e.message) }`,
		},
		"34 update input, String! cast to String": {
			update: `emit send(Mutation.updateUser(id: id, input: {{name: draft :: String, email: null :: String, age: null :: Int}}).{{name}}).map { u => Loaded([u!.name]) }`,
		},
		"35 send andThen fetch, map, rescuing": {
			update: `emit send(Mutation.deleteUser(id: id)).andThen { ok => fetch(users.{{name}}) }.map { us => Loaded(us.map { u => u.name }) :: Msg! }.rescuing { e => Failed(e.message) }`,
		},
		"36 optional args: left out, null, non-null for nullable": {
			update: `emit fetch({{a: posts(limit: 5).{{title}}, b: posts(authorId: null, limit: 5).{{title}}, c: posts(authorId: id).{{title}}}}).map { r => Loaded(r.a.map { p => p.title }) }`,
		},
		"37 input record from a helper typed by the input": {
			decls: "\nlet patch(name: String!): UpdateUserInput! {\n  {{name: name :: String, email: null :: String, age: null :: Int}}\n}\n",
			update: `emit send(Mutation.updateUser(id: id, input: patch(draft)).{{name}}).map { u => Loaded([u!.name]) }`,
		},
		"38 input record in a local": {
			update: `let input = {{name: draft :: String, email: null :: String, age: null :: Int}}
        emit send(Mutation.updateUser(id: id, input: input).{{name}}).map { u => Loaded([u!.name]) }`,
		},
		"39 mutation last in a nested if": {
			update: `if (draft != "") { Mutation.deleteUser(id: id) }
        names = []`,
		},
		"40 view fetches: handler given a command": {
			view: `button("load", on: [onClick(fetch(users.{{name}}).map { us => Loaded([]) })])`,
		},
		"41 query bound, typed by a fragment, reused": {
			decls:  "\nfragment Row on User {{ id, name }}\n\nlet everyone: GraphQL.Query[[Row!]!]! { users.{{ ...Row }} }\n",
			update: `emit fetch(everyone).map { us => Loaded(us.map { u => u.name }) }`,
		},
		"42 query helper return type inferred from a bare let": {
			decls:  "\nlet everyone = users.{{ name }}\n",
			update: `emit fetch(everyone).map { us => Loaded(us.map { u => u.name }) }`,
		},
		"29 list of objects mapped": {
			update: `emit fetch(users.map { u => u.name }).map { ns => Loaded(ns) }`,
		},
	}
	names := make([]string, 0, len(cases))
	for name := range cases {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		tc := cases[name]
		if (name < r4From || name >= r4To) && !strings.HasPrefix(name, "25") {
			continue
		}
		t.Run(name, func(t *testing.T) {
			config := tc.config
			if config == "" {
				config = "target = \"web\"\n"
			}
			dir := r4App(t, config, tc.decls, tc.update, tc.view)
			js, server := hostErrors(t, dir)
			_, runErr := dang.RunDir(context.Background(), dir, false)
			run := ""
			if runErr != nil {
				run = runErr.Error()
			}
			if js == "" && server == "" && run == "" {
				r4Report(t, "ACCEPTED by all three")
				return
			}
			r4Report(t, "JS:\n%s", js)
			if server != js {
				r4Report(t, "SERVER DIFFERS:\n%s", server)
			}
			if run != js {
				r4Report(t, "dang <dir> DIFFERS:\n%s", run)
			}
		})
	}
}

// r4Loud makes the probes report as failures, so that a check run prints
// what they found; committed false, so they pass.
const r4Loud = false

// r4From and r4To bound the cases run, by name: a loud run prints about ten
// cases before the report is cut short.
const (
	r4From = "00"
	r4To   = "99"
)

var r4ANSI = regexp.MustCompile("\x1b\\[[0-9;]*m")

func r4Report(t *testing.T, format string, args ...any) {
	t.Helper()
	msg := r4ANSI.ReplaceAllString(fmt.Sprintf(format, args...), "")
	msg = strings.ReplaceAll(msg, t.TempDir(), "")
	if r4Loud {
		t.Error(msg)
	} else {
		t.Log(msg)
	}
}
