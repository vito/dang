package dang

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/vito/dang/v2/pkg/ioctx"
)

// webSchema is queryTestSchema with a leaf root field and a mutation.
const webSchema = queryTestSchema + `
extend type Query {
  serverName: String!
}

type Mutation {
  addUser(name: String!): User!
}
`

// readingLibrary is a library over the Test import written as a script is:
// its functions read GraphQL where they are called, and compute with it.
const readingLibrary = `import Test

pub listUsers: [String!]! {
  users.{{name}}.map { u => u.name }
}

pub shout(s: String!): String! {
  s.toUpper
}
`

// queryLibrary is a library for web apps and scripts alike: it exports
// queries as data, in query blocks, which an app fetches and a script runs.
const queryLibrary = `import Test

pub usersQuery = GraphQL.query { users.{{name}} }

fragment Named on User {{name, status}}

pub userQuery(name: String!): GraphQL.Query[Named]! {
  GraphQL.query { user(name: name).{{...Named}} }
}

pub shout(s: String!): String! {
  s.toUpper
}
`

// targetFiles are the files of a module in app, declaring target (none if
// empty), which imports Test, served at endpoint (unless empty), and the
// library in users, which imports Test too and declares no target.
func targetFiles(target, app, library, endpoint string) map[string]string {
	test := "[imports.Test]\nschema = \"../schema.graphqls\"\n"
	if endpoint != "" {
		test += "endpoint = \"" + endpoint + "\"\n"
	}
	config := test + "\n[imports.Users]\npath = \"../users\"\n"
	if target != "" {
		config = "target = \"" + target + "\"\n\n" + config
	}
	return map[string]string{
		"schema.graphqls":  webSchema,
		"app/dang.toml":    config,
		"app/main.dang":    app,
		"users/dang.toml":  test,
		"users/users.dang": library,
	}
}

// usersServer serves Test for as long as the test runs: two users, however
// they are asked for. It returns its endpoint and the count of the requests
// it got.
func usersServer(t *testing.T) (string, *atomic.Int64) {
	t.Helper()
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		var req struct{ Query string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(req.Query, "user(") {
			_, _ = io.WriteString(w, `{"data": {"f0": {"name": "ann", "status": "UP"}}}`)
			return
		}
		users := `[{"name": "ann"}, {"name": "bo"}]`
		_, _ = io.WriteString(w, `{"data": {"users": `+users+`, "f0": `+users+`}}`)
	}))
	t.Cleanup(server.Close)
	return server.URL, &requests
}

var ansiCodes = regexp.MustCompile("\x1b\\[[0-9;]*m")

// queryAsDataHint is the hint of a file that imports no Web, as a library
// doesn't (see webAdvice).
const queryAsDataHint = "hint: on the web target this is a query, not its data: nothing is sent until a host fetches it, so return the query or pass it on, and compute with its data where it is fetched (a web app imports Web and emits `fetch(...).result { r => ... }`)"

// On the web target a GraphQL expression outside a query block is one: the
// same Query as the block with the same body, of the same type, in both
// backends, and nothing is sent.
func TestImplicitQueryBlock(t *testing.T) {
	program := `import Test

let who = "ann"
let n = 2

fragment Named on User {{ name, status }}
fragment Called on User {{ name }}
fragment People on Query {{ people: users(first: n).{{ name }} }}

# A pair is one type: a GraphQL expression and the block of the same body.
let pair[d](implicit: GraphQL.Query[d]!, explicit: GraphQL.Query[d]!, response: String!): String! {
  let same = implicit.request == explicit.request and implicit.document == explicit.document
  let decoded = toString(implicit.decode(response)) == toString(explicit.decode(response))
  "${implicit.request}\n${toString(same)} ${toString(decoded)} ${toString(implicit.decode(response))}"
}

let selected: GraphQL.Query[[Called!]!]! = users(first: n).{{ ...Called }}
let block: GraphQL.Query[[Called!]!]! = GraphQL.query { users(first: n).{{ ...Called }} }

pub selection: String! {
  pair(selected, block, "{\"data\": {\"f0\": [{\"name\": \"ann\"}]}}")
}

pub leaf: String! {
  let implicit: GraphQL.Query[Status]! = user(name: who).status
  pair(implicit, GraphQL.query { user(name: who).status }, "{\"data\": {\"f0\": {\"status\": \"DOWN\"}}}")
}

pub qualified: String! {
  pair(Test.user(name: who).{{ name }}, GraphQL.query { Test.user(name: who).{{ name }} }, "{\"data\": {\"f0\": null}}")
}

pub roots: String! {
  pair(
    Test.{{ ...People, one: user(name: who).{{ ...Named }}, server: serverName }},
    GraphQL.query { Test.{{ ...People, one: user(name: who).{{ ...Named }}, server: serverName }} },
    "{\"data\": {\"f0\": [{\"name\": \"bo\"}], \"f1\": null, \"f2\": \"test\"}}",
  )
}

# Where it is written: in a function, its arguments the query's variables.
let named(name: String!): GraphQL.Query[Named]! { user(name: name).{{ ...Named }} }

pub called: String! { named("cy").variables }

# The expression ends at the selection: what follows is selected on its Query.
pub member: String! { users.{{ name }}.document }
`
	want := `{"api":"Test","query":"query Query($v0: Int) { f0: users(first: $v0) { name } }","variables":{"v0":2},"operationName":"Query"}
true true [{{name: "ann"}}]
{"api":"Test","query":"query Query($v0: String!) { f0: user(name: $v0) { status } }","variables":{"v0":"ann"},"operationName":"Query"}
true true DOWN
{"api":"Test","query":"query Query($v0: String!) { f0: user(name: $v0) { name } }","variables":{"v0":"ann"},"operationName":"Query"}
true true null
{"api":"Test","query":"query Query($v0: Int, $v1: String!) { f0: users(first: $v0) { name } f1: user(name: $v1) { name status } f2: serverName }","variables":{"v0":2,"v1":"ann"},"operationName":"Query"}
true true {{people: [{{name: "bo"}}], one: null, server: "test"}}
{"v0":"cy"}
query Query { f0: users { name } }`
	exports := []string{"selection", "leaf", "qualified", "roots", "called", "member"}
	prints := "\n"
	for _, name := range exports {
		prints += "print(" + name + ")\n"
	}

	// The interpreter, on the web target: it builds the queries, and sends
	// none.
	endpoint, requests := usersServer(t)
	files := webFiles(program + prints)
	files["schema.graphqls"] = webSchema
	files["dang.toml"] += "endpoint = \"" + endpoint + "\"\n"
	dir := writeFiles(t, files)
	var out bytes.Buffer
	ctx := ioctx.StdoutToContext(context.Background(), &out)
	require.NoError(t, RunFile(ctx, filepath.Join(dir, "main.dang"), false))
	require.Equal(t, want, strings.TrimSpace(out.String()))
	require.Zero(t, requests.Load(), "a GraphQL expression on the web target sent a request")

	// The JS backend: the same queries, each one of the documents the
	// host's proxy may relay.
	files = webFiles(program)
	files["schema.graphqls"] = webSchema
	jsDir := writeFiles(t, files)
	queries := &QueryManifest{}
	js, err := CompileJS(context.Background(), filepath.Join(jsDir, "main.dang"), JSOptions{Queries: queries})
	require.NoError(t, err)
	for _, document := range []string{
		"query Query($v0: Int) { f0: users(first: $v0) { name } }",
		"query Query($v0: String!) { f0: user(name: $v0) { status } }",
		"query Query($v0: String!) { f0: user(name: $v0) { name status } }",
		"query Query { f0: users { name } }",
	} {
		require.True(t, queries.Allows("Test", document), document)
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	bundle := filepath.Join(jsDir, "main.js")
	require.NoError(t, os.WriteFile(bundle, []byte(js), 0o644))
	args := append([]string{"-e", `const D = require(process.argv[1]);
for (const k of process.argv.slice(2)) console.log(typeof D[k] === "function" ? D[k]() : D[k]);`, bundle}, exports...)
	got, err := exec.Command(node, args...).CombinedOutput()
	require.NoError(t, err, string(got))
	require.Equal(t, want, strings.TrimSpace(string(got)))
}

// What a GraphQL expression's query decodes is of the type its block's is, an
// empty list's included: the expression's own type is a Query, not its data's.
func TestImplicitQueryDecodedType(t *testing.T) {
	dir := writeFiles(t, webFiles("import Test\n\npub implicit = users.{{name}}\npub block = GraphQL.query { users.{{name}} }\n"))
	m, err := LoadDir(context.Background(), dir, LoadOptions{})
	require.NoError(t, err)
	defer m.Close()
	for _, data := range []string{`[]`, `[{\"name\": \"ann\"}]`} {
		types := map[string]string{}
		for _, q := range []string{"implicit", "block"} {
			val, _, err := m.Eval(context.Background(), "", q+`.decode("{\"data\": {\"f0\": `+data+`}}")`)
			require.NoError(t, err)
			types[q] = val.Type().String()
		}
		require.Equal(t, "[{name: String!}!]!", types["implicit"], data)
		require.Equal(t, types["block"], types["implicit"], data)
	}
}

// A library imported by a script reads GraphQL through it. (Imported by a
// web-target module it is checked for the web target: tests/web,
// library_reads and library_declares_web.)
func TestLibraryInScripts(t *testing.T) {
	endpoint, requests := usersServer(t)
	script := "import Users\n\nprint(listUsers.join(\", \"))\nprint(Users.shout(\"done\"))\n"
	dir := filepath.Join(writeFiles(t, targetFiles("", script, readingLibrary, endpoint)), "app")
	var out bytes.Buffer
	_, err := RunDir(ioctx.StdoutToContext(context.Background(), &out), dir, false)
	require.NoError(t, err)
	require.Equal(t, "ann, bo\nDONE\n", out.String())
	require.EqualValues(t, 1, requests.Load())

	// The other way round: a library declaring the web target, whose
	// GraphQL is queries, is checked for a script's build, where it runs,
	// and says so.
	files := targetFiles("", "import Users\n\nprint(Users.shout(\"done\"))\n",
		"import Test\n\npub name(of: String!): GraphQL.Query[String]! {\n  user(name: of).name\n}\n\npub shout(s: String!): String! {\n  s.toUpper\n}\n", "")
	files["users/dang.toml"] = "target = \"web\"\n\n" + files["users/dang.toml"]
	_, err = RunDir(context.Background(), filepath.Join(writeFiles(t, files), "app"), false)
	require.Error(t, err)
	require.Contains(t, ansiCodes.ReplaceAllString(err.Error(), ""),
		"Error: `Users` (imported at app/main.dang:1) declares the web target, but is checked for this build, which isn't for it: return type mismatch: declared GraphQL.Query[String]!, inferred String\n")
}

// A library exporting queries as data, in query blocks, is for web apps
// (tests/web, query_library_app.dang) and scripts alike: a script sends
// them with GraphQL.run.
func TestQueryLibraryInScripts(t *testing.T) {
	endpoint, requests := usersServer(t)
	script := `import Users

print(GraphQL.run(Users.usersQuery).map { u => u.name }.join(", "))
print(GraphQL.run(userQuery("ann"))!.status)
`
	dir := filepath.Join(writeFiles(t, targetFiles("", script, queryLibrary, endpoint)), "app")
	var out bytes.Buffer
	_, err := RunDir(ioctx.StdoutToContext(context.Background(), &out), dir, false)
	require.NoError(t, err)
	require.Equal(t, "ann, bo\nUP\n", out.String())
	require.EqualValues(t, 2, requests.Load())
}

// The target is declared, not guessed: a module that declares none reads
// GraphQL as it runs, whatever it imports or names.
func TestTargetIsDeclared(t *testing.T) {
	const reads = "users.{{name}}.map { u => u.name }.join(\", \")"
	for name, script := range map[string]string{
		"a script importing Web": "import HTML\nimport Web\nimport Test\n\nlet c = saveItem(\"k\", \"v\").discard :: Cmd[String!]!\nprint(" + reads + ")\n",
		"a binding named app":    "import Test\n\nlet app = true\nprint(" + reads + ")\n",
		"a function named app":   "import Test\n\npub app: String! {\n  " + reads + "\n}\n\nprint(app)\n",
		"a library's reads":      "import Users\n\nprint(listUsers.join(\", \"))\n",
	} {
		t.Run(name, func(t *testing.T) {
			endpoint, requests := usersServer(t)
			dir := filepath.Join(writeFiles(t, targetFiles("", script, readingLibrary, endpoint)), "app")
			var out bytes.Buffer
			ctx := ioctx.StdoutToContext(context.Background(), &out)
			_, err := RunDir(ctx, dir, false)
			require.NoError(t, err)
			require.Equal(t, "ann, bo\n", out.String())
			require.EqualValues(t, 1, requests.Load())

			// A host loading it for no target in particular agrees.
			mod, err := LoadDir(ctx, dir, LoadOptions{})
			require.NoError(t, err)
			mod.Close()
		})
	}
}

// A host builds for the web whatever the module declares, so one that
// imports GraphQL must declare it: the commands that read the target from
// dang.toml would check its GraphQL differently. A module importing none
// needs no dang.toml.
func TestTargetUndeclared(t *testing.T) {
	host := ContextWithTarget(context.Background(), TargetWeb)
	check := func(t *testing.T, dir string) (run, load, js error) {
		t.Helper()
		_, run = RunDir(context.Background(), dir, false)
		mod, load := LoadDir(host, dir, LoadOptions{})
		if load == nil {
			mod.Close()
		}
		_, js = CompileJS(context.Background(), dir, JSOptions{})
		return run, load, js
	}

	// Imported and undeclared: the hosts refuse it, saying what to add,
	// where `dang <dir>` checks it as the script it declares itself.
	app := "import Test\n\npub names: [String!]! {\n  users.{{name}}.map { u => u.name }\n}\n"
	dir := writeFiles(t, queryBlockFiles(app))
	run, load, js := check(t, dir)
	require.NoError(t, run)
	for what, err := range map[string]error{"LoadDir": load, "CompileJS": js} {
		require.Error(t, err, what)
		msg := ansiCodes.ReplaceAllString(err.Error(), "")
		require.Contains(t, msg, "Error: Test is a GraphQL import in a build for the web target (dang serve, dang build), which "+filepath.Join(dir, "dang.toml")+" doesn't declare: add `target = \"web\"` at its top level, so that `dang` and the editor check this GraphQL the way it is served", what)
		require.Contains(t, msg, "main.dang:1:1", what)
		// It is the thing to fix first: nothing else is reported.
		require.NotContains(t, msg, "not found in GraphQL.Query", what)
	}
	require.Equal(t, load.Error(), js.Error())

	// In a library, too: its GraphQL is the build's.
	files := targetFiles("", "import Users\n\npub loud = shout(\"x\")\n", readingLibrary, "")
	_, load, js = check(t, filepath.Join(writeFiles(t, files), "app"))
	require.ErrorContains(t, load, "Test is a GraphQL import in a build for the web target")
	require.ErrorContains(t, load, "users.dang")
	require.Equal(t, load.Error(), js.Error())

	// And in a library a host got from a cache it keeps across builds,
	// compiled by an earlier one.
	files = targetFiles("", "import Users\n\npub loud = shout(\"x\")\n", queryLibrary, "")
	dir = filepath.Join(writeFiles(t, files), "app")
	kept := WithDangModuleCache(host, &sync.Map{})
	for range 2 {
		mod, err := LoadDir(kept, dir, LoadOptions{})
		if err == nil {
			mod.Close()
		}
		require.ErrorContains(t, err, "Test is a GraphQL import in a build for the web target")
	}

	// Declared: checked for the web by all three alike.
	dir = writeFiles(t, webFiles(app))
	run, load, js = check(t, dir)
	require.ErrorContains(t, run, `field "map" not found in GraphQL.Query`)
	require.Equal(t, run.Error(), load.Error())
	require.Equal(t, run.Error(), js.Error())

	// Nothing imported: no dang.toml needed, nor a target in one that
	// configures an import the module never writes.
	plain := "pub double(n: Int!): Int! {\n  n * 2\n}\n"
	for name, files := range map[string]map[string]string{
		"no dang.toml":      {"main.dang": plain},
		"an unused import":  queryBlockFiles(plain),
		"an empty dang.tml": {"main.dang": plain, "dang.toml": "dang = \"2.5\"\n"},
	} {
		run, load, js = check(t, writeFiles(t, files))
		require.NoError(t, run, name)
		require.NoError(t, load, name)
		require.NoError(t, js, name)
	}

	// A target that isn't one.
	files = queryBlockFiles(plain)
	files["dang.toml"] = "target = \"desktop\"\n"
	_, err := RunDir(context.Background(), writeFiles(t, files), false)
	require.ErrorContains(t, err, `unknown target "desktop": the target a module declares is "web", or none`)

	// A target written below an import's table is that import's to TOML,
	// and would be dropped.
	files = queryBlockFiles(plain)
	require.Contains(t, files["dang.toml"], "[imports.Test]")
	files["dang.toml"] = strings.TrimRight(files["dang.toml"], "\n") + "\ntarget = \"web\"\n"
	_, err = RunDir(context.Background(), writeFiles(t, files), false)
	require.ErrorContains(t, err, "`target` is set in [imports.Test], which TOML reads any key below as part of: the module's target goes at the top level, above the first table")
}

// A module may be checked for a target its dang.toml doesn't declare
// (dang check --target): a library's author sees what a build importing it for
// that target sees, and is asked to declare nothing.
func TestTargetOverridden(t *testing.T) {
	web := ContextOverridingTarget(context.Background(), TargetWeb)
	script := ContextOverridingTarget(context.Background(), "")
	verdict := func(ctx context.Context, dir string) string {
		t.Helper()
		err := CheckDir(ctx, dir)
		if err == nil {
			return ""
		}
		return ansiCodes.ReplaceAllString(err.Error(), "")
	}

	// A library written as a script is: fine as it declares itself, and an
	// error in its own source for the web.
	root := writeFiles(t, targetFiles("", "", readingLibrary, ""))
	library := filepath.Join(root, "users")
	require.Empty(t, verdict(context.Background(), library))
	got := verdict(web, library)
	require.Contains(t, got, "Error: field \"map\" not found in GraphQL.Query[[{name: String!}!]!]")
	require.Contains(t, got, "users/users.dang:4:3")
	require.Contains(t, got, queryAsDataHint)
	require.NotContains(t, got, "doesn't declare")
	require.NotContains(t, got, "is checked for the web target")

	// A library exporting queries in query blocks is for both.
	root = writeFiles(t, targetFiles("", "", queryLibrary, ""))
	library = filepath.Join(root, "users")
	require.Empty(t, verdict(web, library))
	require.Empty(t, verdict(script, library))

	// The other way round: a library declaring the web target, checked for
	// a script.
	files := targetFiles("", "", "import Test\n\npub name(of: String!): GraphQL.Query[String]! {\n  user(name: of).name\n}\n", "")
	files["users/dang.toml"] = "target = \"web\"\n\n" + files["users/dang.toml"]
	library = filepath.Join(writeFiles(t, files), "users")
	require.Empty(t, verdict(context.Background(), library))
	require.Empty(t, verdict(web, library))
	require.Contains(t, verdict(script, library), "Error: return type mismatch: declared GraphQL.Query[String]!, inferred String")

	// The modules a library imports are checked for the check's target too,
	// and say why.
	files = targetFiles("", "", readingLibrary, "")
	files["app/main.dang"] = "import Users\n\npub loud = shout(\"x\")\n"
	app := filepath.Join(writeFiles(t, files), "app")
	require.Empty(t, verdict(context.Background(), app))
	require.Contains(t, verdict(web, app), "Error: `Users` (imported at app/main.dang:1) is checked for the web target: field \"map\" not found")
	require.NotContains(t, verdict(web, app), "doesn't declare")
}

// A cache that outlives a build doesn't hand a library checked for one
// target to a build for another.
func TestTargetModuleCaches(t *testing.T) {
	root := writeFiles(t, targetFiles("", "import Users\n\npub loud = shout(\"x\")\n", readingLibrary, ""))
	script := filepath.Join(root, "app")
	// A web-target module importing the same library directory.
	web := filepath.Join(root, "web")
	require.NoError(t, os.MkdirAll(web, 0o755))
	config, err := os.ReadFile(filepath.Join(script, "dang.toml"))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(web, "dang.toml"), append([]byte("target = \"web\"\n\n"), config...), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(web, "main.dang"), []byte("import Users\n\npub loud = shout(\"x\")\n"), 0o644))

	ctx := WithStdModuleCache(WithDangModuleCache(context.Background(), &sync.Map{}), &sync.Map{})
	for range 2 {
		_, err = RunDir(ctx, script, false)
		require.NoError(t, err, "the library, checked for a script")
		_, err = RunDir(ctx, web, false)
		require.ErrorContains(t, err, "`Users` (imported at web/main.dang:1) is checked for the web target")
	}
}

// Std modules are one module for every target (see loadStdModule): none
// calls GraphQL.run or GraphQL.send, the things in them a target could
// change, and a cache of them serves builds for both.
func TestStdModulesHaveOneTarget(t *testing.T) {
	require.NoError(t, fs.WalkDir(stdFS, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".dang") {
			return err
		}
		source, err := fs.ReadFile(stdFS, path)
		require.NoError(t, err)
		require.NotContains(t, string(source), "GraphQL.run", "%s: a std module is shared by builds for every target", path)
		require.NotContains(t, string(source), "GraphQL.send", "%s: a std module is shared by builds for every target", path)
		return nil
	}))

	endpoint, _ := usersServer(t)
	script := "import HTML\nimport Web\nimport Test\n\nlet c = fetch(GraphQL.query { users.{{name}} })\nprint(users.{{name}}.length)\n"
	app := "import HTML\nimport Web\nimport Test\n\npub update(msg: String!): String! emits Cmd[String!]! {\n  emit fetch(users.{{name}}).map { us => us[0]!.name }.attempt(onSuccess: { s => s }, onError: { e => e.message })\n  msg\n}\n"
	ctx := WithStdModuleCache(context.Background(), &sync.Map{})
	for range 2 {
		var out bytes.Buffer
		_, err := RunDir(ioctx.StdoutToContext(ctx, &out), filepath.Join(writeFiles(t, targetFiles("", script, queryLibrary, endpoint)), "app"), false)
		require.NoError(t, err)
		require.Equal(t, "2\n", out.String())
		_, err = RunDir(ctx, filepath.Join(writeFiles(t, targetFiles("web", app, queryLibrary, endpoint)), "app"), false)
		require.NoError(t, err)
	}
}
