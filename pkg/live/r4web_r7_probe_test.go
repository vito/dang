package live

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/vito/dang/v2/pkg/dang"
)

// Round-7 probes from the web-developer seat (r4-web): what the round-7
// changes (held mutations, indexed writes, must-use, type-name clashes)
// look like from an app's update and view. Like the round-6 probes, it
// reports what each way of checking says and asserts nothing.

const r4r7Main = `%s

type Go {
}

type Loaded {
  names: [String!]!
}

type Failed {
  reason: String!
}

union Msg = Go | Loaded | Failed
%s
type App implements Component[Msg!] {
  names: [String!]! = ["a"]
  id: ID! = "User:1"
  draft: String! = ""
  error: String = null

  update(msg: Msg!): App! {
    case (msg) {
      g: Go! => {
        %s
      }
      l: Loaded! => { names = l.names }
      f: Failed! => { error = f.reason }
    }
    self
  }

  withDraft(s: String!): App! {
    draft = s
    self
  }

  view: %s { %s }
}

let live = start(App)
`

type r4r7Case struct {
	imports, decls, update, viewType, view string
}

func TestR4WebRound7(t *testing.T) {
	schema, err := filepath.Abs(filepath.Join("..", "..", "tests", "gqlserver", "schema.graphqls"))
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]r4r7Case{
		"a1 schema imported before HTML, Node in view": {
			imports: "import Test\nimport HTML\nimport Live",
		},
		"b1 mutation held in a local, then sent": {
			update: `let m = Mutation.createUser(input: CreateUserInput(name: draft, email: "a@b.c")).{{id}}
        emit send(m).map { u => Loaded([u.id]) }`,
		},
		"b2 mutation from a typed helper": {
			decls:  "\nlet create(n: String!): GraphQL.Mutation[{{id: ID!}}!]! { Mutation.createUser(input: CreateUserInput(name: n, email: \"a@b.c\")).{{id}} }\n",
			update: `emit send(create(draft)).map { u => Loaded([u.id]) }`,
		},
		"b3 mutation from an untyped helper": {
			decls:  "\nlet create(n: String!) { Mutation.createUser(input: CreateUserInput(name: n, email: \"a@b.c\")).{{id}} }\n",
			update: `emit send(create(draft)).map { u => Loaded([u.id]) }`,
		},
		"b4 nullable mutation result with bang": {
			update: `emit send(Mutation.updateUser(id: id, input: UpdateUserInput(name: draft))!.{{name}}).map { u => Loaded([u.name]) }`,
		},
		"c1 indexed write in update": {
			update: `names[0] = draft`,
		},
		"c2 indexed compound write in update": {
			update: `names[0] += "!"`,
		},
		"d1 emit one of two commands": {
			update: `emit if (draft == "") {
          fetch(users.{{name}}).map { us => Loaded(us.map { u => u.name }) }
        } else {
          send(Mutation.deleteUser(id: id)).map { ok => Failed("gone") }
        }`,
		},
		"e1 self-returning method as a statement": {
			update: `withDraft("x")`,
		},
		"e2 self-returning method, last, then names": {
			update: `withDraft("x")
        names = [draft]`,
		},
		"f1 onClick given a command": {
			view: `button("load", on: [onClick(fetch(users.{{name}}).map { us => Loaded([]) })])`,
		},
		"f2 fetch of a record of queries": {
			update: `emit fetch({{a: posts(limit: 5).{{title}}, b: users.{{name}}}}).map { r => Loaded(r.b.map { u => u.name }) }`,
		},
		"f3 fetch of a query block of a record": {
			update: `emit query { {{a: posts(limit: 5).{{title}}, b: users.{{name}}}} }.map { r => Loaded(r.b.map { u => u.name }) }`,
		},
		"f4 query in a list": {
			update: `names = [serverInfo.version]`,
		},
	}
	names := make([]string, 0, len(cases))
	for name := range cases {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		tc := cases[name]
		if name < r7From || name >= r7To {
			continue
		}
		t.Run(name, func(t *testing.T) {
			if tc.imports == "" {
				tc.imports = "import HTML\nimport Live\nimport Test"
			}
			if tc.update == "" {
				tc.update = "names = []"
			}
			if tc.viewType == "" {
				tc.viewType = "Node[Msg!]!"
			}
			if tc.view == "" {
				tc.view = `p(names.join(", "))`
			}
			dir := t.TempDir()
			files := map[string]string{
				"dang.toml": fmt.Sprintf("target = \"web\"\n\n[imports.Test]\nschema = %q\n", schema),
				"main.dang": fmt.Sprintf(r4r7Main, tc.imports, tc.decls, tc.update, tc.viewType, tc.view),
			}
			for name, content := range files {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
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
			if strings.TrimSpace(run) != strings.TrimSpace(js) {
				r4Report(t, "dang <dir> DIFFERS:\n%s", run)
			}
		})
	}
}

const (
	r7From = "a"
	r7To   = "z"
)
