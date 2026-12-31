package dang

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/vito/dang/v2/pkg/ioctx"
)

// What a program that makes HTML computes is tested in Dang, by
// tests/test_html_plans.dang, and what a page shows of it in browsers, by
// tests/browser/views.test.mjs. These need Go: they compile with the plans and
// without, and look at the JS itself and at the library's generator.

// planTestJS compiles the program for the web, with its HTML planned or not.
func planTestJS(t *testing.T, program string, ordinary bool) string {
	t.Helper()
	dir := writeFiles(t, map[string]string{"dang.toml": "target = \"web\"\n", "main.dang": program})
	js, err := CompileJS(context.Background(), filepath.Join(dir, "main.dang"), JSOptions{ordinaryHTML: ordinary})
	require.NoError(t, err)
	return js
}

func nodeOutput(t *testing.T, js string) string {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	bundle := filepath.Join(t.TempDir(), "main.js")
	require.NoError(t, os.WriteFile(bundle, []byte(js), 0o644))
	out, err := exec.Command(node, bundle).CombinedOutput()
	require.NoError(t, err, string(out))
	return string(out)
}

// A program does the same with its HTML planned, without, and interpreted: here
// one that asserts all that could tell, and prints the order of what it does.
func TestJSPlannedHTML(t *testing.T) {
	path := filepath.Join("..", "..", "tests", "test_html_plans.dang")
	program, err := os.ReadFile(path)
	require.NoError(t, err)

	var out bytes.Buffer
	require.NoError(t, RunFile(ioctx.StdoutToContext(context.Background(), &out), path, false))
	require.Contains(t, out.String(), "ok\n")

	planned, ordinary := planTestJS(t, string(program), false), planTestJS(t, string(program), true)
	require.Greater(t, strings.Count(planned, "new $View("), 30)
	require.NotContains(t, ordinary, "$View")
	require.Equal(t, out.String(), nodeOutput(t, ordinary))
	require.Equal(t, out.String(), nodeOutput(t, planned))
}

// planTestApp is an app with view as its component's view.
func planTestApp(view string) string {
	return `import HTML
import Web

type Go { n: Int! }

type App implements Component[Go!] {
  title: String! = "a"
  on: Boolean! = false
  items: [String!]! = []

  update(msg: Go!): App! { self }

  view: View[Go!]! {
` + view + `
  }
}

let app = start(App)
`
}

// unpadded is js without the arguments that a call leaves out, or its types.
func unpadded(js string) string {
	return regexp.MustCompile(`, \$T\d+\)`).ReplaceAllString(strings.ReplaceAll(strings.ReplaceAll(js, "void 0, ", ""), ", void 0", ""), ")")
}

// What views compile to: what is written out is in the plan, and what isn't is
// evaluated in its order, into slots that the plan's parts say the place of.
func TestJSHTMLPlans(t *testing.T) {
	for _, tc := range []struct {
		name, view string
		has        []string
		lacks      []string
	}{
		{
			name: "lists put together",
			view: `let badges: [View[Go!]!]! = if (on) { [strong("on")] } else { [] }
    let head = [span(title, class: title)] + badges
    div(dataset: ["on": title]) { head + [button("go", onClick: Go(1))] }`,
			has: []string{
				`{tag: "strong", key: null, make: (s) => m1$strong("on"), parts: []}`,
				`make: (s) => m1$div(s[0], () => [m1$span(s[2], s[1]), ...s[3], m1$button("go", s[4])])`,
				`parts: [["attrs", [], 0, ""], ["attr", [0], 1, "class"], ["text", [0], 2, ""], ["message", [[1, 3]], 4, ""], ["among", [], [[1, 3]], []]]`,
			},
		},
		{
			// Of the same tag and key: the page is to warn of them.
			name: "siblings of one key",
			view: `ul {[li(title, key: "k"), li("b", key: "k")]}`,
			has:  []string{`["among", [], [], [{tag: "li", key: "k"}, {tag: "li", key: "k"}]]`},
		},
		{
			name:  "siblings of their own keys",
			view:  `ul {[li(title, key: "k"), li("b", key: "l")]}`,
			has:   []string{`parts: [["text", [0], 0, ""]]`},
			lacks: []string{`["among"`},
		},
		{
			// Which element it is may change: it isn't at a place of the plan's.
			name: "a key that isn't written out",
			view: `ul {[li("a", key: title), li("b")]}`,
			has:  []string{`{tag: "li", key: 0, make: (s) => m1$li("a", s[0]), parts: []}`, `["among", [], [[0, 0]], []]`},
		},
		{
			name: "a list that is written to",
			view: `let items: [View[Go!]!]! = [li("a"), li(title)]
    items[0] = li("b")
    ul { items }`,
			has: []string{`let items = [`, `() => s[0]`, `["list", [], 0, ""]`},
		},
		{
			// It may repeat what another parameter writes.
			name: "attrs",
			view: `div(attrs: ["title": title]) {[b(title)]}`,
			// The b still is.
			has:   []string{`{tag: "b"`},
			lacks: []string{`{tag: "div"`},
		},
		{
			name:  "fields",
			view:  `input(value: title)`,
			lacks: []string{`new $View(`},
		},
		{
			// Passed nothing that would say so.
			name:  "fields and others that are never planned, bare",
			view:  `div {[select { items.map { v => option(v) } }, pre {[text(title)]}, input, textarea, style {[text(title)]}, video {[]}, audio]}`,
			has:   []string{`parts: [["list", [], 0, ""]]`},
			lacks: []string{`{tag: "style"`, `{tag: "select"`, `{tag: "pre"`, `{tag: "input"`, `{tag: "textarea"`, `{tag: "video"`, `{tag: "audio"`},
		},
		{
			name:  "keys that are handled",
			view:  `div(onKeydown: ["Enter": Go(1)]) {[b(title)]}`,
			has:   []string{`{tag: "b"`},
			lacks: []string{`{tag: "div"`},
		},
		{
			// Elsewhere in the program too: what a plan makes records none.
			name: "a pattern that needs types recorded",
			view: `div(title)
  }

  let kind(xs: [String]!): String! {
    case (xs) {
      s: [String!]! => "strings"
      else => "other"
    }`,
			lacks: []string{`new $View(`},
		},
		{
			name:  "a block that returns",
			view:  `div { if (on) { return br }; [b("x")] }`,
			has:   []string{`{tag: "br"`},
			lacks: []string{`{tag: "div"`},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			js := planTestJS(t, planTestApp(tc.view), false)
			got := unpadded(js)
			for _, has := range tc.has {
				require.Contains(t, got, has)
			}
			for _, lacks := range tc.lacks {
				require.NotContains(t, got, lacks)
			}
			nodeOutput(t, js)
		})
	}
}

// A local's views are repeated in each plan that reads it, so one of many is a
// list like any other: what is compiled doesn't double with each.
func TestJSHTMLPlansStaySmall(t *testing.T) {
	view := "let a0 = [b(title), i(title)]\n"
	last := "a0"
	for _, next := range []string{"a1", "a2", "a3", "a4", "a5", "a6", "a7", "a8", "a9", "a10", "a11", "a12"} {
		view += "    let " + next + " = " + last + " + " + last + "\n"
		last = next
	}
	view += "    div { " + last + " }"
	planned, ordinary := planTestJS(t, planTestApp(view), false), planTestJS(t, planTestApp(view), true)
	require.Less(t, len(planned)-len(ordinary), 100_000)
	require.Contains(t, planned, "new $View(")
	nodeOutput(t, planned)
}

// Without Web no page shows what a program makes, so nothing of it is planned.
func TestJSHTMLWithoutWeb(t *testing.T) {
	program := "import HTML\nlet show(s: String!): String! { div(s) {[b(s)]}.render }\nprint(show(\"x\"))\n"
	js := planTestJS(t, program, false)
	require.Equal(t, planTestJS(t, program, true), js)
	require.NotContains(t, js, "$View")
	require.NotContains(t, js, "$rt.views =")
	require.Equal(t, "<div>x<b>x</b></div>\n", nodeOutput(t, js))
}

// generateHTML is what the HTML library's generator makes of its spec.
func generateHTML(t *testing.T, spec string) (string, error) {
	t.Helper()
	gen, err := os.ReadFile("std/html/gen/gen.dang")
	require.NoError(t, err)
	dir := writeFiles(t, map[string]string{"gen.dang": string(gen), "spec.dang": spec})
	var out bytes.Buffer
	if _, err := RunDir(ioctx.StdoutToContext(context.Background(), &out), dir, false); err != nil {
		return "", err
	}
	return FormatFile(out.Bytes())
}

// The library's tag functions, and what the compiler reads of them, are what the
// generator makes of the spec now.
func TestHTMLElementsGenerated(t *testing.T) {
	spec, err := os.ReadFile("std/html/gen/spec.dang")
	require.NoError(t, err)
	want, err := generateHTML(t, string(spec))
	require.NoError(t, err)
	got, err := os.ReadFile("std/html/elements.dang")
	require.NoError(t, err)
	require.True(t, want == string(got), "elements.dang is stale: run the commands at the top of std/html/gen/gen.dang")

	// What dataset or aria writes is theirs alone: an update may write one entry
	// of the map, and mustn't have it stand for another parameter's.
	for _, name := range []string{"aria-label", "data-state"} {
		clash := strings.Replace(string(spec), `str("title")`, `str("title"), str("`+name+`")`, 1)
		require.NotEqual(t, string(spec), clash)
		_, err := generateHTML(t, clash)
		require.ErrorContains(t, err, name+" is an attribute that dataset or aria writes")
	}
}
