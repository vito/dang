package dang

// Where the live check (live_check.go) and the JS backend disagree about
// what a module defining `live` reaches. Not part of the suite: run.sh
// copies this file into pkg/dang and runs it. Each case asserts what
// happens today, so a fix shows up as a case to flip.
//
// The check's verdict is the interpreter's and the host loader's (RunDir,
// LoadDir). The backend's own verdict is CompileJS on the same program
// with `live` renamed, which the check then leaves alone; where that
// compiles, the test runs it under node to show it is the right program.

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const disagreeReads = `import Test

pub listUsers: [String!]! {
  users.{{name}}.map { u => u.name }
}
`

type disagreeCase struct {
	// lib is the library after disagreeReads; more are other files.
	lib  string
	more map[string]string
	// app is the app's code after its imports and `let live = true`: it
	// declares `pub describe: String!`.
	app string
	// checkAccepts and backendAccepts are today's verdicts; want is what
	// describe returns when the backend's output runs.
	checkAccepts, backendAccepts bool
	want                         string
	// backendSays is part of the backend's refusal.
	backendSays string
}

var disagreeCases = map[string]disagreeCase{
	// --- the check accepts, the JS build refuses ---

	// A pattern naming an interface compiles to an instanceof test of
	// every type in the build implementing it (namedTypeTest), so the
	// backend compiles Remote, which nothing constructs. The check notes
	// a use only of object and scalar types (noteTypeUses).
	"A1 a pattern on an interface": {
		lib: `
interface Source {
  names: [String!]!
}

type Fixed implements Source {
  pub names: [String!]! { ["ann"] }
}

type Remote implements Source {
  pub names: [String!]! { listUsers }
}

pub pick(fixed: Boolean!): Source {
  if (fixed) { Fixed() } else { null }
}
`,
		app: `
pub describe: String! {
  case (pick(true)) {
    s: Source! => "a source"
    else => "nothing"
  }
}
`,
		checkAccepts: true,
		backendSays:  "GraphQL outside a query block: code compiled to JS can't wait",
	},
	// The same for a union: its members' classes are compiled.
	"A2 a pattern on a union": {
		lib: `
type Fixed {
  pub names: [String!]! { ["ann"] }
}

type Remote {
  pub names: [String!]! { listUsers }
}

union Either = Fixed | Remote

pub pick(fixed: Boolean!): Either {
  if (fixed) { Fixed() } else { null }
}
`,
		app: `
pub describe: String! {
  case (pick(true)) {
    e: Either! => "one of them"
    else => "nothing"
  }
}
`,
		checkAccepts: true,
		backendSays:  "GraphQL outside a query block: code compiled to JS can't wait",
	},
	// A @js binding is a leaf to the check, but its wrapper decodes what
	// JS returns into the declared type, whose class the backend compiles
	// whole.
	"A3 a @js binding returning a type": {
		lib: `
import JS

type Item {
  pub label: String!

  pub owners: [String!]! { listUsers }
}

@js(module: "./item.mjs")
pub parse(s: String!): Item! { Item(s) }
`,
		more: map[string]string{"users/item.mjs": "export function parse(s) {\n  return { label: s };\n}\n"},
		app: `
pub describe: String! { parse("x").label }
`,
		checkAccepts: true,
		backendSays:  "GraphQL outside a query block: code compiled to JS can't wait",
	},

	// --- the check refuses, the JS build compiles and runs ---

	// A call through an interface reaches every type satisfying it. The
	// backend compiles a library's type where something refers to it, and
	// nothing refers to Remote.
	"B1 a call through an interface": {
		lib: `
interface Source {
  names: [String!]!
}

type Fixed implements Source {
  pub names: [String!]! { ["ann"] }
}

type Remote implements Source {
  pub names: [String!]! { listUsers }
}
`,
		app: `
let sourced(s: Source!): [String!]! {
  s.names
}

pub describe: String! { sourced(Fixed()).join(",") }
`,
		backendAccepts: true,
		want:           "ann",
	},
	// A type's statics are a declaration of their own to the backend,
	// compiled without the type's class where something reads one
	// (staticsOf). To the check, reading a static uses the type, all of
	// it.
	"B2 a static of a type with a method that reads": {
		lib: `
type Config {
  pub title: String! = "users"

  pub owners: [String!]! { listUsers }

  self {
    pub limit: Int! = 100
  }
}
`,
		app: `
pub describe: String! { toString(Config.limit) }
`,
		backendAccepts: true,
		want:           "100",
	},
	// A pattern uses the type it names: an instanceof test. The check
	// takes the types of its fields too, as decoding into it would.
	"B3 a pattern on a type holding another": {
		lib: `
type Remote {
  pub names: [String!]! { listUsers }
}

type Box {
  pub inner: Remote = null
  pub size: Int! = 1
}

pub box(full: Boolean!): Box {
  if (full) { Box() } else { null }
}
`,
		app: `
pub describe: String! {
  case (box(true)) {
    b: Box! => "a box of ${b.size}"
    else => "nothing"
  }
}
`,
		backendAccepts: true,
		want:           "a box of 1",
	},
}

func TestLiveCheckDisagreesWithBuild(t *testing.T) {
	node, nodeErr := exec.LookPath("node")
	ctx := context.Background()
	for name, tc := range disagreeCases {
		t.Run(name, func(t *testing.T) {
			build := func(marker string) (string, error) {
				files := liveFiles("import Test\nimport Users\n\nlet " + marker + " = true\n" + tc.app)
				files["users/users.dang"] = disagreeReads + tc.lib
				for path, content := range tc.more {
					files[path] = content
				}
				dir := filepath.Join(writeFiles(t, files), "app")
				if marker == liveName {
					_, runErr := RunDir(ctx, dir, false)
					mod, loadErr := LoadDir(ctx, dir, LoadOptions{})
					if loadErr == nil {
						mod.Close()
					}
					if tc.checkAccepts {
						require.NoError(t, runErr, "the interpreter's check")
						require.NoError(t, loadErr, "the host's check")
					} else {
						require.ErrorContains(t, runErr, "this reaches GraphQL outside a query block")
						require.ErrorContains(t, loadErr, "this reaches GraphQL outside a query block")
						t.Logf("the check: %v", firstLine(runErr))
					}
				}
				return CompileJS(ctx, dir, JSOptions{})
			}

			// The app as written: what dang build says of it.
			_, liveErr := build(liveName)
			if tc.checkAccepts {
				// The check let it through; the backend's backstop didn't.
				require.ErrorContains(t, liveErr, tc.backendSays)
				require.NotContains(t, liveErr.Error(), "this reaches")
				t.Logf("dang build: %v", liveErr)
			}

			// The backend's own verdict, with no `live` to check.
			js, err := build("alive")
			if !tc.backendAccepts {
				require.ErrorContains(t, err, tc.backendSays)
				return
			}
			require.NoError(t, err, "the backend compiles it")
			require.NotContains(t, js, "listUsers", "the backend compiles nothing that reads")
			if nodeErr != nil {
				t.Skip("node is not installed")
			}
			bundle := filepath.Join(t.TempDir(), "app.js")
			require.NoError(t, os.WriteFile(bundle, []byte(js), 0o644))
			out, err := exec.Command(node, "-e", "process.stdout.write(require(process.argv[1]).describe())", bundle).CombinedOutput()
			require.NoError(t, err, string(out))
			require.Equal(t, tc.want, string(out))
		})
	}
}

// A script is a module too, and `let live = true` makes it a live app by
// DefinesLive, but only a directory's files are checked
// (InferDirectoryFiles): the interpreter runs a script that defines `live`
// and reads, and the build refuses it with the backend's message.
func TestLiveCheckSkipsScripts(t *testing.T) {
	ctx := context.Background()
	files := liveFiles("import Test\n\nlet live = true\n\nlet names: [String!]! {\n  users.{{name}}.map { u => u.name }\n}\n")
	script := filepath.Join(writeFiles(t, files), "app", "main.dang")
	require.NoError(t, RunFile(ctx, script, false))
	_, err := CompileJS(ctx, script, JSOptions{})
	require.ErrorContains(t, err, "GraphQL outside a query block: code compiled to JS can't wait")
	require.NotContains(t, err.Error(), "`live`")
}

func firstLine(err error) string {
	s := err.Error()
	if i := strings.Index(s, "\n"); i >= 0 {
		s = s[:i]
	}
	return s
}
