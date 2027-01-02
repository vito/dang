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

// Exercise the page's publication boundary without having to make a Dang
// function impure to count calls, or corrupt its type descriptors.
func TestJSViewMemoFrames(t *testing.T) {
	nodeOutput(t, "const $rt = {};\n"+jsMemo+`
const assert = require("node:assert/strict");
const page = $rt.memo(), other = $rt.memo();
const build = (value) => ({value});
const type = {};
const call = (value, fn = build, t = type) => $memoCall(1, fn, value, t);
const draw = (page, r, make) => page.take(() => ({tree: $memoView(make)}), r);
const pair = () => [call(0), call(0)];
const first = draw(page, {}, pair);
page.commit();
const [a, b] = first.tree;
assert.notEqual(a, b);
assert.notEqual(call(0), a);
assert.notEqual(draw(other, first, pair).tree[0], a);
other.commit();
assert.notEqual(draw(page, {}, pair).tree[0], a);
page.discard();
assert.notEqual(draw(page, first, () => call(-0)).tree, a);
page.discard();
assert.notEqual(draw(page, first, () => call(0, build, {})).tree, a);
page.discard();
assert.notEqual(draw(page, first, () => call(0, x => build(x))).tree, a);
page.discard();
assert.throws(() => draw(page, first, () => { call(1); throw Error("view"); }), /view/);
const again = draw(page, first, () => {
  assert.notEqual($memoView(() => call(0)), a);
  assert.notEqual(draw(other, first, pair).tree[0], a);
  return pair();
});
assert.equal(again.tree[0], a);
assert.equal(again.tree[1], b);
assert.ok(page.has(a));
page.commit();
const rescued = draw(page, again, () => {
  assert.throws(() => call(1, () => { throw Error("part"); }), /part/);
  return call(0);
});
assert.equal(rescued.tree, b);
page.commit();
const removed = draw(page, rescued, () => []);
page.commit();
const back = draw(page, removed, pair);
assert.notEqual(back.tree[1], b);
page.commit();

// Whether the parent misses or hits, the next sibling keeps its slot.
const parent = tail => [call(0), tail];
const nested = tail => () => [$memoCall(2, parent, tail), call(0)];
const before = draw(page, back, nested(1));
page.commit();
const miss = draw(page, before, nested(2));
assert.notEqual(miss.tree[0][0], before.tree[0][0]);
assert.equal(miss.tree[1], before.tree[1]);
assert.equal(page.counts.misses, 1);
assert.equal(page.counts.hits, 1);
page.commit();
const hit = draw(page, miss, nested(2));
assert.equal(hit.tree[0], miss.tree[0]);
assert.equal(hit.tree[1], miss.tree[1]);
assert.equal(page.counts.hits, 2);
`)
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

// Only the browser representation can tell whether embedding copied an
// element or forced a plan. Keep the input around so the test can check
// identity and count exactly which plans were forced, without rendering.
func TestJSEmbeddedPlans(t *testing.T) {
	const program = `import HTML
import Web

type Leaf implements Component[Int!] {
  tree: View[Int!]!
  update(msg: Int!): Leaf! { self }
  view: View[Int!]! { tree }
}

type Middle implements Component[String!] {
  leaf: Leaf!
  update(msg: String!): Middle! { self }
  view: View[String!]! {
    embedView(leaf) { n =>
      print("inner")
      toString(n)
    }
  }
}

type Page implements Component[Int!] {
  middle: Middle!
  got: Int! = 0
  update(msg: Int!): Page! { got = msg; self }
  view: View[Int!]! {
    embedView(middle) { s =>
      print("outer")
      s.toInt + 1
    }
  }
}

let grid(width: Int!, depth: Int!, density: Int!): Runtime[Int!]! {
  let rows: [View[Int!]!]! = Int.range(0, width).map { i =>
    let handlers: [Handler[Int!]!]! = Int.range(0, density).map { j =>
      Handler("click" + toString(j)) { e =>
        print("decode")
        i + j
      }
    }
    let cell: View[Int!]! = Element("button", on: handlers)
    Int.range(0, depth).reduce(cell) { inner, j => div(id: toString(j)) { [inner] } }
  }
  start(Page(Middle(Leaf(Element("section", key: "grid", children: rows)))))
}
`
	const exercise = `
const assert = require("node:assert/strict");
const { Element } = Dang.$rt.views;
const sample = Dang.grid(1, 1, 1).app.middle.leaf.tree;
const Handler = sample.children[0].children[0].on[0].constructor;
const map = Handler.prototype.map;
let mapped;
Handler.prototype.map = function (...args) { mapped++; return map.apply(this, args); };
Element.prototype.map = () => assert.fail("embedding copied an element");
for (const [width, depth, density] of [[1, 1, 1], [32, 6, 8], [64, 2, 0]]) {
  mapped = 0;
  const r = Dang.grid(width, depth, density);
  assert.equal(mapped, 0);
  const input = r.app.middle.leaf.tree;
  const target = width - 1;
  const path = [target, ...Array(depth).fill(0)].join(".");
  const fire = type => r.fire(0, path, type, "", false, "");
  const check = (runtime, sent) => {
    assert.equal(runtime.tree.inside.view.inside.view, input);
    if (!planned) return;
    input.children.forEach((row, i) => {
      for (let j = 0; j < depth; j++) {
        assert.ok(row.$plan);
        assert.equal(row.$whole !== null, sent && i === target);
        row = row.$slots.find(Array.isArray)[0];
      }
    });
  };
  check(r, false);
  const next = fire("click" + (density - 1));
  assert.equal(next.version, density ? 1 : 0);
  assert.equal(next.app.got, density ? target + density : 0);
  check(next, true);
  assert.equal(mapped, density ? 2 : 0);
  mapped = 0;
  assert.equal(fire("nothing").version, 0);
  assert.equal(mapped, 0);
}
`
	// A plan is the unit of materialization. Reading children makes all
	// the buttons written into this one plan, but only one handler is
	// decoded and mapped through the two embeddings.
	inline := `
let inline = start(Page(Middle(Leaf(div {[
  ` + strings.Repeat(`button("other", onClick: 0), `, 32) + `button("last", onClick: 32)
]}))))
`
	const click = `
mapped = 0;
const r = Dang.inline;
const tree = r.app.middle.leaf.tree;
assert.equal(tree.$whole, null);
assert.equal(mapped, 0);
const { make } = tree.$plan;
const decoded = [];
tree.$plan.make = slots => {
  const el = make(slots);
  assert.equal(el.children.length, 33);
  el.children.forEach((button, i) => {
    const h = button.on[0];
    const decode = h.decode;
    h.decode = e => { decoded.push(i); return decode(e); };
  });
  return el;
};
assert.equal(r.fire(0, "32", "click", "", false, "").app.got, 33);
assert.deepEqual(decoded, [32]);
assert.equal(mapped, 2);
`
	want := strings.Repeat("decode\ninner\nouter\n", 2)
	require.Equal(t, want+"inner\nouter\n", nodeOutput(t, planTestJS(t, program+inline, false)+"\nconst planned = true;"+exercise+click))
	require.Equal(t, want, nodeOutput(t, planTestJS(t, program, true)+"\nconst planned = false;"+exercise))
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
