package dang

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// What a command is expected to be reaches through its chain: a method
// returning its receiver's own type (Cmd.rescuing) is expected to be called
// on that type, so where a Cmd[Msg!] is expected, map makes a Msg! and
// rescuing's block may make any message, with no `:: Msg!`. Emitted from
// update (the type its row has) or returned as a declared Cmd[Msg!]!, in
// every command alike.
func TestExpectedTypeThroughChains(t *testing.T) {
	for name, tc := range map[string]struct{ update, rest string }{
		"emitted": {
			update: "emit fetch(users.{{name}}).map { us => Loaded(us.length) }.rescuing { e => Failed(e.message) }",
		},
		"a mutation emitted": {
			update: "emit send(Mutation.addUser(name: \"x\").{{name}}).map { u => Loaded(1) }.rescuing { e => Failed(e.message) }",
		},
		"rescued twice": {
			update: "emit query { users.{{name}} }.map { us => Loaded(us.length) }.rescuing { e => Failed(e.message) }.rescuing { e => Failed(\"again\") }",
		},
		"chained, then rescued": {
			update: "emit fetch(users.{{name}}).andThen { us => fetch(users.{{name}}).map { more => Loaded(more.length) } }.rescuing { e => Failed(e.message) }",
		},
		"returned": {
			update: "emit loading",
			rest:   "\nlet loading: Cmd[Msg!]! {\n  fetch(users.{{name}}).map { us => Loaded(us.length) }.rescuing { e => Failed(e.message) }\n}\n",
		},
	} {
		t.Run(name, func(t *testing.T) {
			files := targetFiles("web", msgApp(tc.update, tc.rest), queryLibrary, "")
			require.Empty(t, checkEverywhere(t, filepath.Join(writeFiles(t, files), "app")))
		})
	}

	// Only a method returning its receiver's type passes the type on: map
	// makes another type, so the chain before it is what it is.
	t.Run("not through map", func(t *testing.T) {
		files := targetFiles("web", msgApp("emit fetch(users.{{name}}).rescuing { e => Failed(e.message) }.map { us => Loaded(1) }", ""), queryLibrary, "")
		verdict := checkEverywhere(t, filepath.Join(writeFiles(t, files), "app"))
		require.Contains(t, verdict, "Failed!")
	})
}

// msgApp is a live app whose messages are a union, Msg, and whose update
// runs the given statements, with rest declared beside it.
func msgApp(update, rest string) string {
	return `import HTML
import Live
import Test
import Users

type Load {
}

type Loaded {
  count: Int!
}

type Failed {
  message: String!
}

union Msg = Load | Loaded | Failed

type App implements Component[Msg!] {
  count: Int! = 0

  update(msg: Msg!): App! {
    case (msg) {
      l: Load! => {
        ` + update + `
      }
      l: Loaded! => { count = l.count }
      f: Failed! => { count = -1 }
    }
    self
  }

  view: Node[Msg!]! {
    p(toString(count))
  }
}

let live = start(App, init: Load)
` + rest
}
