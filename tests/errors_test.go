package tests

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/Khan/genqlient/graphql"
	"github.com/dagger/testctx"
	"github.com/stretchr/testify/require"
	"github.com/vito/dang/v2/pkg/dang"
	"github.com/vito/dang/v2/pkg/ioctx"
	"github.com/vito/dang/v2/tests/gqlserver"
	"gotest.tools/v3/golden"
)

// TestErrorMessages tests that error messages match golden files
func (DangSuite) TestErrorMessages(ctx context.Context, t *testctx.T) {
	errorsDir := filepath.Join("errors")

	// Find all .dang files in the errors directory
	dangFiles, err := filepath.Glob(filepath.Join(errorsDir, "*.dang"))
	if err != nil {
		t.Fatalf("Failed to find .dang files: %v", err)
	}

	if len(dangFiles) == 0 {
		t.Fatal("No .dang test files found in tests/errors/")
	}

	testGraphQLServer, err := gqlserver.StartServer()
	require.NoError(t, err)
	t.Cleanup(func() { _ = testGraphQLServer.Stop() })

	client := graphql.NewClient(testGraphQLServer.QueryURL(), nil)

	for _, dangFile := range dangFiles {
		// Extract test name from filename
		testName := strings.TrimSuffix(filepath.Base(dangFile), ".dang")

		t.Run(testName, func(ctx context.Context, t *testctx.T) {
			output := runDangFile(ctx, t, client, dangFile)

			// Compare with golden file
			golden.Assert(t, output, testName+".golden")
		})
	}
}

// TestDirErrorMessages is TestErrorMessages for directory modules, each a
// directory of tests/errors with a dang.toml of its own: `dang check` rejects
// it, and running it reports the same error before anything runs.
func (DangSuite) TestDirErrorMessages(ctx context.Context, t *testctx.T) {
	manifests, err := filepath.Glob(filepath.Join("errors", "*", "dang.toml"))
	require.NoError(t, err)
	require.NotEmpty(t, manifests)

	for _, manifest := range manifests {
		dir := filepath.Dir(manifest)
		testName := filepath.Base(dir)
		t.Run(testName, func(ctx context.Context, t *testctx.T) {
			var out bytes.Buffer
			ctx = ioctx.StdoutToContext(ctx, &out)
			ctx = ioctx.StderrToContext(ctx, &out)

			checkErr := dang.CheckDir(ctx, dir)
			require.Error(t, checkErr)
			_, runErr := dang.RunDir(ctx, dir, false)
			require.EqualError(t, runErr, checkErr.Error())

			golden.Assert(t, out.String()+checkErr.Error()+"\n", testName+".golden")
		})
	}
}

// runDangFile runs a Dang file and captures combined stdout/stderr
func (DangSuite) TestRunDirControlFlowSourceErrors(ctx context.Context, t *testctx.T) {
	dir, err := os.MkdirTemp("", "dang-rundir-control-flow-*")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	path := filepath.Join(dir, "main.dang")
	err = os.WriteFile(path, []byte(`type Box {
  &saved(x: Int!): Int! = { x => x }

  store(&block(x: Int!): Int!): Box! {
    self.saved = block
    self
  }
}

makeReturner: Box! {
  Box.store { x =>
    return Box
  }
}

pub result = makeReturner.saved(1)
`), 0644)
	require.NoError(t, err)

	_, err = dang.RunDir(ctx, dir, false)
	require.Error(t, err)

	message := err.Error()
	require.Contains(t, message, "Error:")
	require.Contains(t, message, "cannot use `return`")
	require.Contains(t, message, "return Box")
	require.Contains(t, message, path)
}

func runDangFile(ctx context.Context, t *testctx.T, client graphql.Client, dangFile string) string {
	// Create buffers to capture output
	var stdout, stderr bytes.Buffer

	// Set up context with captured stdout/stderr
	ctx = ioctx.StdoutToContext(ctx, &stdout)
	ctx = ioctx.StderrToContext(ctx, &stderr)

	// Native Dang modules (not GraphQL schemas), imported from source. Lib backs
	// the cross-module `let` visibility boundary; Util declares a type named
	// like one of Gadgets'.
	libDir, err := filepath.Abs("importlib")
	require.NoError(t, err)
	utilDir, err := filepath.Abs("importutil")
	require.NoError(t, err)
	// Enums backs ambiguous unqualified enum values (two of its enums share
	// value names).
	enumsDir, err := filepath.Abs("importenums")
	require.NoError(t, err)
	clashDir, err := filepath.Abs("importclash")
	require.NoError(t, err)

	configs := []dang.ImportConfig{
		dang.ImportConfig{
			Name:   "Test",
			Client: client,
		},
		dang.ImportConfig{
			Name:   "Other",
			Client: client, // Same client/schema, but different import name
		},
		dang.ImportConfig{
			Name:          "Lib",
			DangModuleDir: libDir,
		},
		dang.ImportConfig{
			Name:          "Util",
			DangModuleDir: utilDir,
		},
		dang.ImportConfig{
			Name:          "Enums",
			DangModuleDir: enumsDir,
		},
		dang.ImportConfig{
			Name:          "Clash",
			DangModuleDir: clashDir,
		},
	}
	// Modules whose enums share value names, and aliases sorting after
	// them, for imports in either order (`dang fmt` sorts imports).
	for _, native := range []struct{ name, dir string }{
		{"Kinds", "importkinds"},
		{"Levels", "importlevels"},
		{"ZKinds", "importkinds"},
		{"ZClash", "importclash"},
		// Generic types, and Gadgets' types named like Util's and View's.
		{"View", "importview"},
		{"Widgets", "importwidgets"},
		{"Gadgets", "importgadgets"},
		// A binding module of @js functions.
		{"Text", "importjs"},
		// A module failing its own check.
		{"Broken", "importbroken"},
		// A type declared over several files, with private members.
		{"Bags", "importbags"},
		// Modules each declaring a type Note.
		{"NotesA", "importnotesa"},
		{"NotesB", "importnotesb"},
	} {
		dir, err := filepath.Abs(native.dir)
		require.NoError(t, err)
		configs = append(configs, dang.ImportConfig{Name: native.name, DangModuleDir: dir})
	}
	ctx = dang.ContextWithImportConfigs(ctx, configs...)

	// Run the Dang file
	err = dang.RunFile(ctx, dangFile, false)
	require.Error(t, err, "Test expects an error, but did not error.")

	// Combine stdout and stderr output
	var combined bytes.Buffer
	combined.Write(stdout.Bytes())
	if err != nil {
		// Write error to stderr buffer, then add to combined output
		stderr.WriteString(err.Error() + "\n")
	}
	combined.Write(stderr.Bytes())

	// An error in an imported module names its file by absolute path:
	// relative to tests/, as the fixtures' own are.
	wd, err := os.Getwd()
	require.NoError(t, err)
	return strings.ReplaceAll(combined.String(), wd+string(filepath.Separator), "")
}

// The removed error forms (bare-binding catch-alls and legacy try/catch)
// deliberately still parse so the compiler can reject them with targeted
// diagnostics and `dang fmt` can rewrite them. That means they cannot live
// as fixtures under tests/errors/: the repo-wide `dang fmt` sweep would
// heal them into valid code. They run from a temp dir instead.
func (DangSuite) TestRescueMigrationDiagnostics(ctx context.Context, t *testctx.T) {
	tests := []struct {
		name     string
		version  string
		source   string
		wants    []string
		unwanted []string
		wantsErr bool
	}{
		{
			name: "bare binding catch-all",
			source: `let x = "value" rescue {
  err => "caught"
}
print(x)
`,
			wants: []string{
				"bare catch-all `err =>` is no longer supported",
				"err: Error! =>",
				"else =>",
			},
			wantsErr: true,
		},
		{
			name: "legacy try/catch",
			source: `let x = try {
  raise "boom"
} catch {
  err: Error => "caught: " + err.message
}
print(x)
`,
			wants: []string{
				"try/catch was replaced by postfix `rescue`",
				"dang fmt -w",
			},
			wantsErr: false,
		},
		{
			// The published go-sdk module's pattern: a legacy try/catch
			// whose catch-all uses the removed bare-binding form. Both
			// constructs warn, the binding is typed Error!, and the
			// program still runs.
			name: "legacy try/catch with bare catch-all",
			source: `let x = try {
  raise "boom"
} catch {
  err => "caught: " + err.message
}
print(x)
`,
			wants: []string{
				"try/catch was replaced by postfix `rescue`",
				"bare catch-all `err =>` is no longer supported",
			},
			wantsErr: false,
		},
		{
			// Before Dang 2.1, try/catch is the error handling syntax,
			// bare catch-alls included, so neither warns.
			name:    "try/catch in Dang 2.0",
			version: "2.0",
			source: `let x = try {
  raise "boom"
} catch {
  err => "caught: " + err.message
}
print(x)
`,
			unwanted: []string{
				"try/catch was replaced",
				"bare catch-all",
			},
			wantsErr: false,
		},
		{
			// A try/catch keeps its own rules: a union pattern with a
			// member that is never raised is accepted there.
			name: "try/catch union pattern with a non-error member",
			source: `type MiniError implements Error {
  message: String!
}
type Foo {
  x: Int! = 1
}
union Either = MiniError | Foo
let x = try { raise MiniError(message: "m") } catch {
  e: Either => "either"
  e: Error => "other"
}
assert { x == "either" }
`,
			unwanted: []string{"rescue pattern"},
			wantsErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(ctx context.Context, t *testctx.T) {
			dir, err := os.MkdirTemp("", "dang-rescue-migration")
			require.NoError(t, err)
			t.Cleanup(func() { _ = os.RemoveAll(dir) })

			path := filepath.Join(dir, "main.dang")
			require.NoError(t, os.WriteFile(path, []byte(tt.source), 0644))
			if tt.version != "" {
				require.NoError(t, os.WriteFile(filepath.Join(dir, "dang.toml"), []byte("dang = \""+tt.version+"\"\n"), 0644))
			}

			var stderr bytes.Buffer
			ctx = ioctx.StderrToContext(ctx, &stderr)

			err = dang.RunFile(ctx, path, false)
			if tt.wantsErr {
				require.Error(t, err)
				for _, want := range tt.wants {
					require.Contains(t, err.Error(), want)
				}
			} else {
				require.NoError(t, err)
				out := stderr.String()
				for _, want := range tt.wants {
					require.Contains(t, out, want)
				}
				for _, unwanted := range tt.unwanted {
					require.NotContains(t, out, unwanted)
				}
			}
		})
	}
}

// TestDangModuleImportCycle checks that native Dang import cycles are reported
// as a clean error rather than looping forever. A directory that must ERROR fits
// neither the golden harness (the cycle message embeds absolute module dirs) nor
// the language harness (an error there is a test failure), so — like
// TestRunDirControlFlowSourceErrors — it runs from a temp dir and asserts on the
// message. Cycle detection tracks the active compile path (a ctx stack); these
// cases exercise that stack at various depths.
func (DangSuite) TestDangModuleImportCycle(ctx context.Context, t *testctx.T) {
	// writeModule writes a module dir `name` that imports `alias` (bound to the
	// sibling directory `importDir` via a relative path).
	writeModule := func(root, name, alias, importDir string) {
		modDir := filepath.Join(root, name)
		require.NoError(t, os.MkdirAll(modDir, 0755))
		toml := "[imports." + alias + "]\npath = \"../" + importDir + "\"\n"
		require.NoError(t, os.WriteFile(filepath.Join(modDir, "dang.toml"), []byte(toml), 0644))
		src := "import " + alias + "\n\npub " + name + ": Int! = 1\n"
		require.NoError(t, os.WriteFile(filepath.Join(modDir, name+".dang"), []byte(src), 0644))
	}

	t.Run("two-node", func(ctx context.Context, t *testctx.T) {
		root := t.TempDir()
		writeModule(root, "a", "B", "b")
		writeModule(root, "b", "A", "a")

		_, err := dang.RunDir(ctx, filepath.Join(root, "a"), false)
		require.Error(t, err)
		require.Contains(t, err.Error(), "import cycle detected")
	})

	t.Run("three-node", func(ctx context.Context, t *testctx.T) {
		root := t.TempDir()
		writeModule(root, "a", "B", "b")
		writeModule(root, "b", "C", "c")
		writeModule(root, "c", "A", "a")

		_, err := dang.RunDir(ctx, filepath.Join(root, "a"), false)
		require.Error(t, err)
		require.Contains(t, err.Error(), "import cycle detected")
	})

	t.Run("self-import", func(ctx context.Context, t *testctx.T) {
		root := t.TempDir()
		modDir := filepath.Join(root, "a")
		require.NoError(t, os.MkdirAll(modDir, 0755))
		// A module that imports its own directory via ".".
		require.NoError(t, os.WriteFile(filepath.Join(modDir, "dang.toml"),
			[]byte("[imports.Me]\npath = \".\"\n"), 0644))
		require.NoError(t, os.WriteFile(filepath.Join(modDir, "a.dang"),
			[]byte("import Me\n\npub a: Int! = 1\n"), 0644))

		_, err := dang.RunDir(ctx, modDir, false)
		require.Error(t, err)
		require.Contains(t, err.Error(), "import cycle detected")
	})
}

// writeTree writes files, by slash-separated path under root.
func writeTree(t *testctx.T, root string, files map[string]string) {
	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0755))
		require.NoError(t, os.WriteFile(path, []byte(content), 0644))
	}
}

// TestAmbiguousTypeRefs runs before and after formatting (the fixture sweep
// would sort the imports), including the declaration-only path used by tooling.
func (DangSuite) TestAmbiguousTypeRefs(ctx context.Context, t *testctx.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"dang.toml":    "[imports.Alpha]\npath = \"./a\"\n[imports.Beta]\npath = \"./b\"\n",
		"a/types.dang": "interface Shape { side: Int! }\ntype Box {}\ntype Bin {}\n",
		"b/types.dang": "interface Shape { edge: Int! }\ntype Box {}\ntype Bin {}\n",
	})
	const source = `import Beta
import Alpha

# Check the primary errors even with earlier readers of the invalid types.
type Reader {
  square(s: Square!): Int! { s.side }
  polygon(p: Polygon!): Int! { p.side }
  asSized(p: Polygon!): Sized! { p }
}
interface Sized { side: Int! }
type Square implements Shape & Sized { side: Int! = 3 }
interface Polygon implements Shape & Sized { side: Int! }
let sized: Sized! = Square
let describe(x: Shape!): Int! { 1 }

type Ok {}
union Result = Box | Ok
union Reverse = Ok | Box
union Parcel = Box | Ok | Bin
let success: Result! = Ok
let reversed: Reverse! = Ok
let parcel: Parcel! = Ok
`
	formatted, err := dang.FormatFile([]byte(source))
	require.NoError(t, err)
	require.Contains(t, formatted, "import Alpha\nimport Beta")
	checks := []func(context.Context, string, bool) (dang.ValueScope, error){dang.DeclareDir, dang.RunDir}
	for _, src := range []string{source, formatted} {
		writeTree(t, root, map[string]string{"main.dang": src})
		for _, check := range checks {
			_, err := check(ctx, root, false)
			require.Error(t, err)
			msg := err.Error()
			// A rejected clause publishes no partial links. Uses of those
			// types may fail too; count each primary diagnostic exactly once.
			require.Equal(t, 7, strings.Count(msg, "ambiguous reference"), msg)
			require.Equal(t, 3, strings.Count(msg, `ambiguous reference to "Shape": provided by imports [Alpha Beta]`), msg)
			require.Equal(t, 3, strings.Count(msg, `ambiguous reference to "Box": provided by imports [Alpha Beta]`), msg)
			require.Contains(t, msg, `ambiguous reference to "Bin": provided by imports [Alpha Beta]`)
			require.Equal(t, 1, strings.Count(msg, "qualify it:"), msg)
		}
	}

	// A nested type shadows both imports throughout the body, including
	// the signatures of methods that precede it.
	const method = "  use(b: Box!): Box! { b }\n"
	const nested = "  type Box {}\n"
	for _, body := range []string{method + nested, nested + method, "self {\n" + method + nested + "}\n"} {
		writeTree(t, root, map[string]string{"main.dang": "import Alpha\nimport Beta\ntype Square implements Shape {\n" + body + "}\n"})
		for _, check := range checks {
			_, err := check(ctx, root, false)
			require.ErrorContains(t, err, `ambiguous reference to "Shape"`)
			require.NotContains(t, err.Error(), "inference errors:")
		}
	}

	// A real typo should see the same suggestion at both phases.
	writeTree(t, root, map[string]string{"main.dang": `import Beta
import Alpha
type Square implements Shape {
  use(b: Innr!): Int! { 1 }
  type Inner {}
}
`})
	_, err = dang.RunDir(ctx, root, false)
	require.ErrorContains(t, err, `did you mean "Inner"?`)
	require.Equal(t, 1, strings.Count(err.Error(), `type "Innr" not found`))

	// A block's imports apply to its own nested declarations, not to
	// the enclosing header. Both implementations and members need them.
	for _, static := range []bool{false, true} {
		for _, imports := range []string{"import Alpha", "import Alpha\nimport Beta", "import Beta\nimport Alpha"} {
			body := imports + `
  type Square implements Shape { side: Int! = 3 }
  interface Polygon implements Shape { side: Int! }
  union Parcel = Box
  use(b: Alpha.Box!): Alpha.Box! { b }
`
			if static {
				body = "self {\n" + body + "}\n"
			}
			writeTree(t, root, map[string]string{"main.dang": "type Outer {\n" + body + "}\n"})
			_, err = dang.RunDir(ctx, root, false)
			if imports == "import Alpha" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, "3 inference errors:")
				require.Equal(t, 2, strings.Count(err.Error(), `ambiguous reference to "Shape": provided by imports [Alpha Beta]`))
				require.Equal(t, 1, strings.Count(err.Error(), `ambiguous reference to "Box": provided by imports [Alpha Beta]`))
			}
		}
	}

	// Keep distinct errors even when a nested signature repeats in the body.
	writeTree(t, root, map[string]string{"main.dang": `import Alpha
import Beta
type Outer {
  union U = Box
  use(b: Box!): Int! { 1 }
  bad: Int! { "oops" }
}
`})
	_, err = dang.RunDir(ctx, root, false)
	require.ErrorContains(t, err, "3 inference errors:")
	require.Equal(t, 2, strings.Count(err.Error(), `ambiguous reference to "Box"`))
	require.ErrorContains(t, err, "String!")

	// A bad reference alongside the ambiguity must still be diagnosed.
	writeTree(t, root, map[string]string{"main.dang": `import Alpha
import Beta
interface Polygon implements Shape & Missing { side: Nope! }
union Parcel = Box | Unknown
`})
	_, err = dang.RunDir(ctx, root, false)
	require.Error(t, err)
	msg := err.Error()
	require.Contains(t, msg, "5 inference errors:")
	require.Equal(t, 2, strings.Count(msg, "ambiguous reference"), msg)
	require.Contains(t, msg, "interface Missing not found")
	require.Contains(t, msg, `type "Nope" not found`)
	require.Contains(t, msg, "union member Unknown not found")

	// A clause whose names fail still has its type arguments checked,
	// though none of it is linked.
	for _, imports := range []string{"import Alpha\nimport Beta\n", "import Beta\nimport Alpha\n"} {
		writeTree(t, root, map[string]string{"main.dang": imports + `interface Check[t] {}
type Alt[a] { x: a }
type Square implements Check[Box] & Shape { side: Int! = 1 }
interface Polygon implements Check[Box] & Shape { side: Int! }
union Result[a] = Alt[Box] | Unknown
`})
		for _, check := range checks {
			_, err := check(ctx, root, false)
			require.Error(t, err)
			msg := err.Error()
			require.Contains(t, msg, "6 inference errors:")
			require.Equal(t, 3, strings.Count(msg, `ambiguous reference to "Box": provided by imports [Alpha Beta]; qualify it: Alpha.Box or Beta.Box`), msg)
			require.Equal(t, 2, strings.Count(msg, `ambiguous reference to "Shape": provided by imports [Alpha Beta]`), msg)
			require.Equal(t, 1, strings.Count(msg, "union member Unknown not found"), msg)
		}
	}
}

// TestAmbiguousQualifiedRefs checks a qualifier naming a type whose body
// imports two providers of a name: it names that scope, not a provider, so
// the name is as ambiguous there as unqualified within the body, in type
// and value position, whatever the imports' order. So is a type name that
// owns a static selected from it (`Box.which`), bare or qualified.
func (DangSuite) TestAmbiguousQualifiedRefs(ctx context.Context, t *testctx.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"dang.toml":      "[imports.Alpha]\npath = \"./a\"\n[imports.Beta]\npath = \"./b\"\n[imports.Left]\npath = \"./left\"\n",
		"a/types.dang":   "type Box {\n  value: Int! = 1\n  self {\n    which: Int! { 1 }\n  }\n}\n",
		"b/types.dang":   "type Box {\n  value: Int! = 2\n  self {\n    which: Int! { 2 }\n  }\n}\n",
		"left/dang.toml": "[imports.Alpha]\npath = \"../a\"\n",
		"left/left.dang": "import Alpha\n\npub getBox: Box! { Box }\n",
	})
	const ambiguous = `type Namespace {
  import Beta
  import Alpha
}

type Statics {
  self {
    import Beta
    import Alpha
  }
}

type Client {
  item: Namespace.Box!
}

type Reader {
  get(b: Namespace.Box!): Int! { b.value }
}

let box = Namespace.Box
let made = Namespace.Box().value
let static = Statics.Box
let which = Namespace.Box.which
`
	// An explicit provider, a single one or a declaration of the body's
	// own resolve as before.
	const valid = `type Namespace {
  import Beta
  import Alpha
}

type One { import Beta }

type Local {
  import Beta
  import Alpha
  type Box {
    value: Int! = 3
    self {
      which: Int! { 3 }
    }
  }
}

type Reader {
  alpha(b: Namespace.Alpha.Box!): Int! { b.value }
  beta(b: Namespace.Beta.Box!): Int! { b.value }
  one(b: One.Box!): Int! { b.value }
  local(b: Local.Box!): Int! { b.value }
}

print(Reader.alpha(Namespace.Alpha.Box))
print(Reader.beta(Namespace.Beta.Box))
print(Reader.one(One.Box))
print(Reader.local(Local.Box))
print(Namespace.Alpha.Box.which)
print(Namespace.Beta.Box.which)
print(One.Box.which)
print(Local.Box.which)
`
	// Both orders, and formatted (which leaves a body's imports in place
	// and must keep a qualifier whole).
	sources := func(src string) []string {
		reversed := strings.ReplaceAll(src, "import Beta\n", "import Gamma\n")
		reversed = strings.ReplaceAll(reversed, "import Alpha\n", "import Beta\n")
		reversed = strings.ReplaceAll(reversed, "import Gamma\n", "import Alpha\n")
		require.Contains(t, reversed, "import Alpha\n  import Beta")
		all := []string{src, reversed}
		for _, s := range []string{src, reversed} {
			formatted, err := dang.FormatFile([]byte(s))
			require.NoError(t, err)
			all = append(all, formatted)
		}
		return all
	}
	for _, src := range sources(ambiguous) {
		writeTree(t, root, map[string]string{"main.dang": src})
		_, err := dang.DeclareDir(ctx, root, false)
		require.Error(t, err)
		// Both annotations, though no body or value is checked.
		const annotation = `ambiguous reference to "Box" in Namespace: provided by imports [Alpha Beta]; qualify it: Namespace.Alpha.Box or Namespace.Beta.Box`
		require.Equal(t, 2, strings.Count(err.Error(), annotation), err.Error())
		_, err = dang.RunDir(ctx, root, false)
		require.Error(t, err)
		msg := err.Error()
		require.Equal(t, 2, strings.Count(msg, annotation), msg)
		// And each value read, with no qualification to suggest, including
		// the owner of a static, which neither import's static answers.
		require.Equal(t, 5, strings.Count(msg, `ambiguous reference to "Box" in Namespace: provided by imports [Alpha Beta]`), msg)
		require.Equal(t, 1, strings.Count(msg, `ambiguous reference to "Box" in Statics: provided by imports [Alpha Beta]`), msg)
		require.NotContains(t, msg, `"which"`)
	}
	for _, src := range sources(valid) {
		writeTree(t, root, map[string]string{"main.dang": src})
		_, err := dang.DeclareDir(ctx, root, false)
		require.NoError(t, err)
		var stdout bytes.Buffer
		_, err = dang.RunDir(ioctx.StdoutToContext(ctx, &stdout), root, false)
		require.NoError(t, err)
		require.Equal(t, "1\n2\n2\n3\n1\n2\n2\n3\n", stdout.String())
	}

	// A bare type name two imports provide is as ambiguous as the owner of
	// a static: the imports' order mustn't pick the static that runs.
	run := func(t *testctx.T, src string) (string, []error) {
		path := filepath.Join(root, "main.dang")
		require.NoError(t, os.WriteFile(path, []byte(src), 0644))
		var errs []error
		var dirOut, fileOut bytes.Buffer
		_, err := dang.RunDir(ioctx.StdoutToContext(ctx, &dirOut), root, false)
		errs = append(errs, err)
		err = dang.RunFile(ioctx.StdoutToContext(ctx, &fileOut), path, false)
		errs = append(errs, err)
		require.Equal(t, dirOut.String(), fileOut.String())
		return dirOut.String(), errs
	}
	bare := func(body string) []string {
		var all []string
		for _, imports := range []string{"import Alpha\nimport Beta\n", "import Beta\nimport Alpha\n"} {
			src := imports + "\n" + body
			formatted, err := dang.FormatFile([]byte(src))
			require.NoError(t, err)
			require.Contains(t, formatted, "import Alpha\nimport Beta\n")
			all = append(all, src, formatted)
		}
		return all
	}
	for _, src := range bare("print(Box.which)\nlet w: Int! = Box.which\n") {
		_, errs := run(t, src)
		for _, err := range errs {
			require.Error(t, err)
			msg := err.Error()
			require.Equal(t, 2, strings.Count(msg, `ambiguous reference to "Box": provided by imports [Alpha Beta]`), msg)
			require.NotContains(t, msg, `"which"`)
		}
	}
	// In a sequential block, the second import must not retroactively
	// change an earlier helper, or silently pick either type after it.
	for _, order := range [][2]string{{"Alpha", "Beta"}, {"Beta", "Alpha"}} {
		prefix := "f: Int! { import " + order[0] + "; let early: Int! { Box.which }; import " + order[1] + "; "
		for _, body := range []string{"Box.which", "let b: Box = null; 0"} {
			_, errs := run(t, prefix+body+" }\nprint(f)\n")
			_, jsErr := dang.CompileJS(ctx, root, dang.JSOptions{})
			for _, err := range append(errs, jsErr) {
				require.ErrorContains(t, err, `ambiguous reference to "Box": provided by imports [Alpha Beta]`)
			}
		}
		out, errs := run(t, prefix+"early + "+order[1]+".Box.which }\nprint(f)\n")
		for _, err := range errs {
			require.NoError(t, err)
		}
		require.Equal(t, "3\n", out)
	}
	// Each provider, qualified, still answers with its own static.
	for _, src := range bare("print(Alpha.Box.which)\nprint(Beta.Box.which)\n") {
		out, errs := run(t, src)
		for _, err := range errs {
			require.NoError(t, err)
		}
		require.Equal(t, "1\n2\n", out)
	}
	// So does a declaration shadowing both.
	for _, src := range bare("type Box {\n  self {\n    which: Int! { 3 }\n  }\n}\n\nprint(Box.which)\n") {
		out, errs := run(t, src)
		for _, err := range errs {
			require.NoError(t, err)
		}
		require.Equal(t, "3\n", out)
	}
	// One import, and a diamond whose two paths reach one declaration.
	for _, c := range [][2]string{
		{"import Beta\n\nprint(Box.which)\n", "2\n"},
		{"import Alpha\nimport Left\n\nlet b: Box! = Left.getBox\nprint(Box.which)\nprint(b.value)\n", "1\n1\n"},
	} {
		out, errs := run(t, c[0])
		for _, err := range errs {
			require.NoError(t, err)
		}
		require.Equal(t, c[1], out)
	}
}

// TestDangModuleRunsOncePerBuild checks that a module directory imported by
// several modules of a build, here the program and a library it imports, is
// one instance: its top-level code runs once.
func (DangSuite) TestDangModuleRunsOncePerBuild(ctx context.Context, t *testctx.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"leaf/leaf.dang": "print(\"leaf loaded\")\n\npub n: Int! = 1\n",
		"lib/dang.toml":  "[imports.Leaf]\npath = \"../leaf\"\n",
		"lib/lib.dang":   "import Leaf\n\npub m: Int! = Leaf.n + 1\n",
		"main/dang.toml": "[imports.Leaf]\npath = \"../leaf\"\n\n[imports.Lib]\npath = \"../lib\"\n",
		"main/main.dang": "import Leaf\nimport Lib\n\nassert { Leaf.n + Lib.m == 3 }\n",
	})

	var stdout bytes.Buffer
	ctx = ioctx.StdoutToContext(ctx, &stdout)
	_, err := dang.RunDir(ctx, filepath.Join(root, "main"), false)
	require.NoError(t, err)
	require.Equal(t, 1, strings.Count(stdout.String(), "leaf loaded"), stdout.String())
}

// All providers in the inner block count, even when only the second
// InputType enum declares CHECKBOX and a non-enum arrives last.
func (DangSuite) TestBlockEnumProviders(ctx context.Context, t *testctx.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"dang.toml":        "[imports.Enums]\npath = \"./enums\"\n[imports.Clash]\npath = \"./clash\"\n",
		"enums/types.dang": "enum InputType { TEXT EMAIL }\n",
		"clash/types.dang": "type InputType { name: String! }\n",
	})
	for _, order := range []string{
		"Enums HTML Clash", "HTML Enums Clash", "Clash Enums HTML",
		"Clash HTML Enums", "Enums Clash HTML", "HTML Clash Enums",
	} {
		imports := "import " + strings.ReplaceAll(order, " ", "; import ")
		for _, outer := range []string{"import Enums", "type InputType { x: Int! }"} {
			src := "f: String! { " + outer + "; let x = { " + imports + "; toString(CHECKBOX) }; x }\nprint(f)\n"
			writeTree(t, root, map[string]string{"main.dang": src})
			_, err := dang.RunDir(ctx, root, false)
			_, jsErr := dang.CompileJS(ctx, root, dang.JSOptions{})
			for _, err := range []error{err, jsErr} {
				require.ErrorContains(t, err, `ambiguous reference to "CHECKBOX": provided by imports [Clash HTML.InputType]`, src)
			}
		}
	}
}

// TestSharedModuleNamedPerImport checks that a module imported under two
// names, by different modules, is named in messages as the import being
// checked names it, whichever import loaded it first.
func (DangSuite) TestSharedModuleNamedPerImport(ctx context.Context, t *testctx.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"leaf/leaf.dang": "let secret: Int! = 1\n\npub n: Int! = secret\n",
		"lib/dang.toml":  "[imports.L]\npath = \"../leaf\"\n",
		"lib/lib.dang":   "import L\n\npub m: Int! = L.n\n",
		"main/dang.toml": "[imports.Leaf]\npath = \"../leaf\"\n\n[imports.Lib]\npath = \"../lib\"\n",
		// Lib, first, loads the leaf as L.
		"main/main.dang": "import Lib\nimport Leaf\n\nlet s = Leaf.secret\nlet x = Leaf.nope\n",
	})

	_, err := dang.RunDir(ctx, filepath.Join(root, "main"), false)
	require.Error(t, err)
	require.Contains(t, err.Error(), `"secret" is private to module Leaf`)
	require.Contains(t, err.Error(), `field "nope" not found in Leaf`)
	require.NotContains(t, err.Error(), "module L ")
}

// TestSchemaImportsShareTypesByContent checks that two modules importing a
// schema under one name share its types when the schemas are the same (here
// two copies of one file), and are told apart when they differ.
func (DangSuite) TestSchemaImportsShareTypesByContent(ctx context.Context, t *testctx.T) {
	const sdl = "type Query {\n  user: User!\n}\n\ntype User {\n  name: String!\n}\n"
	write := func(t *testctx.T, libSDL string) string {
		root := t.TempDir()
		writeTree(t, root, map[string]string{
			"main/schema.graphqls": sdl,
			"main/dang.toml":       "[imports.Test]\nschema = \"./schema.graphqls\"\n\n[imports.Lib]\npath = \"../lib\"\n",
			"main/main.dang":       "import Lib\nimport Test\n\npub greet(u: Test.User!): String! { Lib.greet(u) }\n",
			"lib/schema.graphqls":  libSDL,
			"lib/dang.toml":        "[imports.Test]\nschema = \"./schema.graphqls\"\n",
			"lib/lib.dang":         "import Test\n\npub greet(u: Test.User!): String! { \"hi \" + u.name }\n",
		})
		return filepath.Join(root, "main")
	}

	t.Run("same schema", func(ctx context.Context, t *testctx.T) {
		_, err := dang.RunDir(ctx, write(t, sdl), false)
		require.NoError(t, err)
	})

	t.Run("different schemas", func(ctx context.Context, t *testctx.T) {
		_, err := dang.RunDir(ctx, write(t, sdl+"\ntype Extra {\n  x: Int\n}\n"), false)
		require.Error(t, err)
		require.Contains(t, err.Error(), "the two User types come from different schemas imported as Test")
	})
}

// TestSameNamedModulesTwinMessage checks that two different module
// directories imported under one name, by different modules, are told apart
// by directory when their same-named types meet.
func (DangSuite) TestSameNamedModulesTwinMessage(ctx context.Context, t *testctx.T) {
	root := t.TempDir()
	boxes := "type Box[a] {\n  v: a\n}\n\npub box: Box[Int!]! { Box(1) }\n"
	writeTree(t, root, map[string]string{
		"one/boxes.dang": boxes,
		"two/boxes.dang": boxes,
		"lib/dang.toml":  "[imports.Boxes]\npath = \"../two\"\n",
		"lib/lib.dang":   "import Boxes\n\npub box: Boxes.Box[Int!]! { Boxes.box }\n",
		"main/dang.toml": "[imports.Boxes]\npath = \"../one\"\n\n[imports.Lib]\npath = \"../lib\"\n",
		"main/main.dang": "import Boxes\nimport Lib\n\nlet b: Boxes.Box[Int!]! = Lib.box\n",
	})

	_, err := dang.RunDir(ctx, filepath.Join(root, "main"), false)
	require.Error(t, err)
	require.Contains(t, err.Error(), "Box from Boxes at "+filepath.Join(root, "two"))
	require.Contains(t, err.Error(), "Box from Boxes at "+filepath.Join(root, "one"))
}
