package dang

import (
	"bytes"
	"context"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/vito/dang/v2/pkg/ioctx"
)

// runScript runs dir's main.dang with RunFile, under cache (fresh if nil),
// and returns what it printed.
func runScript(t *testing.T, dir string, cache *sync.Map) string {
	t.Helper()
	var out bytes.Buffer
	ctx := ioctx.StdoutToContext(context.Background(), &out)
	if cache != nil {
		ctx = WithDangModuleCache(ctx, cache)
	}
	require.NoError(t, RunFile(ctx, filepath.Join(dir, "main.dang"), false))
	return out.String()
}

// stdLoaded returns the std modules in a Dang-module cache, by stdFS dir.
func stdLoaded(cache *sync.Map) []string {
	var dirs []string
	for _, dir := range stdModules {
		if _, ok := cache.Load(stdModuleKey{dir}); ok {
			dirs = append(dirs, dir)
		}
	}
	return dirs
}

// A script with no dang.toml imports a std module by its name.
func TestStdModuleImport(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"main.dang": "import HTML\n\nprint(p(\"a < b\", class: \"x\").render)\n",
	})
	require.Equal(t, "<p class=\"x\">a &lt; b</p>\n", runScript(t, dir, nil))
}

// A dang.toml import of a std module's name binds the name instead.
func TestStdModuleOverride(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"dang.toml":        "[imports.HTML]\npath = \"./myhtml\"\n",
		"myhtml/html.dang": "pub p(s: String!): String! {\n  \"mine: \" + s\n}\n",
		"main.dang":        "import HTML\n\nprint(p(\"hi\"))\n",
	})
	require.Equal(t, "mine: hi\n", runScript(t, dir, nil))
}

// HTML's View and a schema's Node share a file, whichever is imported first,
// while a name both declare still has to be qualified.
func TestStdViewBesideSchema(t *testing.T) {
	const body = `
let row(n: Node!): View[String!]! { li(toString(n.id)) }
let same(n: API.Node!): HTML.View[String!]! { row(n) }
let page: View[String!]! = ul { [p("a")] }

print(page.render)
`
	for _, imports := range []string{"import HTML\nimport API\n", "import API\nimport HTML\n"} {
		files := map[string]string{
			"dang.toml":    "[imports.API]\nschema = \"./api.graphqls\"\n",
			"api.graphqls": "type Query { node: Node }\ninterface Node { id: ID! }\n",
			"main.dang":    imports + body,
		}
		require.Equal(t, "<ul><p>a</p></ul>\n", runScript(t, writeFiles(t, files), nil), imports)

		files["api.graphqls"] += "type View { id: ID! }\n"
		err := RunFile(context.Background(), filepath.Join(writeFiles(t, files), "main.dang"), false)
		require.ErrorContains(t, err, `ambiguous reference to "View"`, imports)
		require.ErrorContains(t, err, "HTML.View", imports)
		require.ErrorContains(t, err, "API.View", imports)
	}
}

// The app and Web import one HTML: the View the app's view makes is the View
// Web's Component wants. So does a program compiled to JS, which emits HTML
// once.
const stdDiamondProgram = `import HTML
import Web

type Hi {
}

type App implements Component[Hi!] {
  update(msg: Hi!): App! { self }

  view: View[Hi!]! { p("hi", onClick: Hi) }
}

print(start(App()).tree.render)
`

func TestStdModuleDiamond(t *testing.T) {
	dir := writeFiles(t, map[string]string{"main.dang": stdDiamondProgram})
	cache := &sync.Map{}
	require.Equal(t, "<p>hi</p>\n", runScript(t, dir, cache))
	// Web imports HTML: each was loaded once, into the build's cache.
	require.ElementsMatch(t, []string{"std/html", "std/web"}, stdLoaded(cache))

	js, err := CompileJS(context.Background(), filepath.Join(dir, "main.dang"), JSOptions{})
	require.NoError(t, err)
	require.Len(t, regexp.MustCompile(`class m\d+\$Element\b`).FindAllString(js, -1), 1, "HTML's Element emitted once")
}

// A std module is loaded only when imported.
func TestStdModuleLazy(t *testing.T) {
	dir := writeFiles(t, map[string]string{"main.dang": "print(1)\n"})
	cache := &sync.Map{}
	runScript(t, dir, cache)
	require.Empty(t, stdLoaded(cache))

	dir = writeFiles(t, map[string]string{"main.dang": "import HTML\n\nprint(br.render)\n"})
	cache = &sync.Map{}
	require.Equal(t, "<br>\n", runScript(t, dir, cache))
	require.Equal(t, []string{"std/html"}, stdLoaded(cache))
}

// Builds that don't share a cache still parse each std source once per
// process: the second build copies the first one's syntax.
func TestStdModuleParsedOnce(t *testing.T) {
	dir := writeFiles(t, map[string]string{"main.dang": "import HTML\n\nprint(br.render)\n"})
	require.Equal(t, "<br>\n", runScript(t, dir, nil))
	before := stdSyntaxCache.Stats()
	require.Equal(t, "<br>\n", runScript(t, dir, nil))
	after := stdSyntaxCache.Stats()
	require.Equal(t, before.Misses, after.Misses, "no std source parsed again")
	require.Greater(t, after.Hits, before.Hits)
}

// An error raised in a std module's code shows the module's embedded source.
func TestStdModuleErrorSource(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"main.dang": "import HTML\n\nprint(Attr(\"a b\").render)\n",
	})
	err := RunFile(context.Background(), filepath.Join(dir, "main.dang"), false)
	require.Error(t, err)
	msg := err.Error()
	require.Contains(t, msg, `invalid attribute name "a b"`)
	require.True(t, strings.Contains(msg, "std/html/node.dang"), msg)
}
