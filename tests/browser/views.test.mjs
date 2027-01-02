// Tests of how a page comes to show each view of an app, in Chromium, Firefox and
// WebKit, as `dang` builds and serves it: a static site, and dang serve in either
// mode. Whatever the view was before, and whatever scripts did to the page
// meanwhile, it is what the parser makes of the view's HTML. Run with playwright
// installed and dang built:
//
//   DANG=bin/dang node --test tests/browser/views.test.mjs
//
// The Dagger check test.views does.

import assert from "node:assert/strict";
import { execFile, spawn } from "node:child_process";
import { mkdir, mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { createServer } from "node:http";
import { tmpdir } from "node:os";
import { extname, join, normalize } from "node:path";
import { createInterface } from "node:readline";
import { after, before, describe, test } from "node:test";
import { promisify } from "node:util";
import * as playwright from "playwright";

const DANG = process.env.DANG || "dang";
const TIMEOUT = 30_000;

// What is typed in #do is the state to be in, as JSON, and scene says which view
// that is shown as. Each is saved too: a command that the update sends.
const app = `import HTML
import Web

type Do { line: String! }
type Pick { n: Int! }
type Tick { left: Int! }
type Typed { value: String! }
type Loaded {}
type Report { what: String!; from: Int! }
union Msg = Do | Pick | Tick | Typed | Loaded | Report

# A view, written out: of the kind of an element, a text, markup, or an app's own.
type Node {
  kind: String! = "element"
  tag: String! = ""
  text: String! = ""
  attrs: [[String!]!]! = []
  key: String = null
  void: Boolean! = false
  rawText: Boolean! = false
  kids: [Node!]! = []
}

type State {
  scene: String! = "card"
  title: String! = "Dang"
  label: String = "new"
  cls: String = null
  flag: Boolean! = false
  open: Boolean! = false
  send: Boolean! = true
  n: Int! = 0
  ticks: Int! = 0
  items: [String!]! = []
  data: Map[String!]! = [:]
  aria: Map[String!]! = [:]
  tree: [Node!]! = []
}

# An app's own views, of the names and the fields that the library's have.
type Own {
  type Text implements View[Msg!] {
    value: String!
    render: String! { "<i>own " + value + "</i>" }
    map[b](&f(msg: Msg!): b): View[b]! { raw(render) }
  }

  type Element implements View[Msg!] {
    tag: String!
    attrs: [String!]! = []
    on: [String!]! = []
    children: [String!]! = []
    key: String = null
    render: String! { "<b>own " + tag + "</b>" }
    map[b](&f(msg: Msg!): b): View[b]! { raw(render) }
  }

  text(value: String!): View[Msg!]! { Text(value) }
  element(tag: String!): View[Msg!]! { Element(tag) }
}

let made(n: Node!): View[Msg!]! {
  case (n.kind) {
    "text" => text(n.text)
    "raw" => raw(n.text)
    "own" => Own.text(n.text)
    else => Element(
      n.tag,
      attrs: n.attrs.map { a => Attr(a[0]!, a[1]) },
      children: n.kids.map { k => made(k) },
      void: n.void,
      rawText: n.rawText,
      key: n.key,
    )
  }
}

type App implements Component[Msg!] {
  state: State! = State
  picked: Int! = -1

  update(msg: Msg!): App! {
    case (msg) {
      d: Do! => {
        state = JSON.decode(d.line) :: State!
        emit saveItem("title", state.title).discard
        if (state.ticks > 0) { emit after(0, Tick(state.ticks)) }
        if (state.scene == "connecting") {
          Int.range(0, 20).each { i => emit loadItem("K").attempt(onSuccess: { v => Loaded }, onError: { e => raise e }) }
        }
      }
      l: Loaded! => { state.n += 1 }
      r: Report! => { state.items += ["\${r.what} from \${r.from} at \${state.n}"] }
      p: Pick! => { picked = p.n }
      t: Tick! => {
        state.title = "tick " + toString(t.left)
        state.n = t.left
        if (t.left > 1) { emit after(0, Tick(t.left - 1)) }
      }
      t: Typed! => null
    }
    self
  }

  view: View[Msg!]! {
    main {[
      input(id: "do", value: "", onInput: { v => Do(v) }),
      output(toString(picked), id: "picked"),
      case (state.scene) {
        "card" => card
        "maps" => maps
        "marks" => marks
        "amid" => amid
        "bars" => bars
        "bars, by no plan" => bars.map { m => m }
        "holes" => holes
        "own" => own
        "pair" => pair
        "joined" => joined
        "moved" => moved
        "texts" => texts
        "bare" => bare
        "ranks" => ranks
        "ranks, by no plan" => ranks.map { m => m }
        "handed" => handed
        "connecting" => connecting
        "levels" => section(id: "scene") { [levels(state.n)] }
        "thread" => ul(id: "scene") { [thread(state.n)] }
        else => div(id: "tree") { state.tree.map { n => made(n) } }
      },
    ]}
  }

  # Lists put together: what comes after one is at a place that depends on it.
  let card: View[Msg!]! {
    let badges: [View[Msg!]!]! = if (state.flag) { [strong(state.label)] } else { [] }
    let head = [span(state.title, id: "title", class: state.cls)] + badges
    section(id: "scene", title: state.label) {
      head
        + state.items.map { i => li(i, key: i, onClick: Pick(i.length)) }
        + [
          button("pick", id: "pick", onClick: if (state.send) { Pick(state.n) } else { null }),
          p(hidden: state.flag) {[text(state.title), b("!"), text(state.label ?? "none")]},
          details(id: "more", open: state.open) {[summary("more"), em(state.title)]},
          input(id: "field", value: state.title, onInput: { v => Typed(v) }),
        ]
    }
  }

  # Attributes by a map, beside those of the element's own.
  let maps: View[Msg!]! {
    section(id: "scene") {[
      div(id: "both", title: state.title, role: state.label, dataset: state.data, aria: state.aria),
      ul(dataset: ["n": toString(state.n), "fixed": "yes"]) {[li(state.title, aria: ["label": state.title])]},
    ]}
  }

  # A page's own elements, that hear of what is written, before and among others.
  let marks: View[Msg!]! {
    let mark: View[Msg!]! = Element("x-mark", attrs: [Attr("n", toString(state.n))])
    section(id: "scene") {[
      p(state.title, id: "before", class: state.cls, title: state.title),
      div {[mark, span(state.title, id: "beside")]},
      ul { [1, 2].map { i => li(state.title, title: toString(i)) } },
      p(state.title, id: "after", class: state.cls, title: state.title),
      button("pick", id: "pick", onClick: Pick(state.n)),
    ]}
  }

  # Rows with keys, each with an element of a page's own.
  let ranks: View[Msg!]! {
    let frame: [View[Msg!]!]! = if (state.open) { [Element("iframe")] } else { [] }
    ul(id: "scene") {
      state.items.map { i =>
        li(key: i, id: "row-" + i) {
          [Element("x-mark", attrs: [Attr("n", toString(state.n))]), button(i, id: "pick-" + i, onClick: Pick(i.length))] + frame
        }
      }
    }
  }

  # The same in every view, but for a mark in a list, and what events send.
  let amid: View[Msg!]! {
    let marks: [View[Msg!]!]! = [1].map { i =>
      div {[Element("x-mark", attrs: [Attr("n", toString(state.n))]), em("beside", id: "beside")]}
    }
    let early = [-state.n].map { n => button("early", id: "early", onClick: Pick(n)) }
    let more: [View[Msg!]!]! = if (state.flag) { [i("more")] } else { [] }
    section(id: "scene") {
      early + marks + [
        p("later", id: "after", title: "fixed") {[b("!")]},
        button("pick", id: "pick", disabled: false, onClick: Pick(state.n)),
        p {[input(id: "field", value: "held", onInput: { v => Typed(v) })]},
        ul(id: "rows") { ["a", "b"].map { i => li(key: i, id: "row-" + i) {[b(i)]} } },
      ] + more
    }
  }

  # A menu with a mark, and a bar that another button comes to, the first: after
  # the menu, or before it.
  let bars: View[Msg!]! {
    let new: [View[Msg!]!]! = if (state.flag) { [button("new", id: "new", onClick: Pick(3))] } else { [] }
    let menu: View[Msg!]! = div {[
      Element("x-mark", attrs: [Attr("n", toString(state.n))]),
      em("beside", id: "beside"),
      div(id: "slot") {[button("other", id: "other", onClick: Pick(4))]},
    ]}
    let bar: View[Msg!]! = div {[div(id: "bar") {
      new + [
        button("save", id: "save", onClick: Pick(1)),
        button("delete", id: "delete", onClick: Pick(2)),
        input(id: "field", value: "held", onInput: { v => Typed(v) }),
      ]
    }, ul(id: "rows") { state.items.map { i => li(key: i, id: "row-" + i) {[button(i, id: "pick-" + i, onClick: Pick(i.length))]} } }]}
    section(id: "scene") { if (state.open) { [bar, menu] } else { [menu, bar] } }
  }

  # The first answer replaces the field, on its own or with its parent.
  let connecting: View[Msg!]! {
    let n = state.n
    let field: View[Msg!]! = if (n == 0) {
      input(onChange: { v => Report("name " + v, n) })
    } else {
      Element("x-picker", on: [Handler("change") { e => Report("color " + e.value, n) }])
    }
    # A retained element also gets an incoming path when its sibling goes.
    let before: [View[Msg!]!]! = if (n == 0) { [field] } else { [] }
    section(onClick: Report("section", n)) {[
      if (!state.flag) { field } else if (n == 0) { div {[field]} } else { span {[field]} },
      div { before + [Element("x-moving", key: "stay", on: [Handler("change") { e => Report("moved", n) }])] },
      output(state.items.join(", "), id: "reports"),
    ]}
  }

  # Buttons that come to take a click, or leave it to what they are in.
  let handed: View[Msg!]! {
    let one: View[Msg!]! = case (state.label) {
      "markup" => raw("<button id=\\"one\\">one</button>")
      else => button("one", id: "one", onClick: if (state.send) { Pick(1) } else { null })
    }
    section(id: "scene", onClick: Pick(9)) {[
      Element("x-mark", attrs: [Attr("n", toString(state.n))]),
      div {[one, button("two", id: "two", onClick: if (state.flag) { Pick(2) } else { null })]},
    ]}
  }

  # One in each of n elements in one another, with what is the same after it.
  let levels(n: Int!): View[Msg!]! {
    let inner: [View[Msg!]!]! = if (n > 0) { [levels(n - 1)] } else { [] }
    div {
      [Element("x-mark", attrs: [Attr("n", state.title)]) :: View[Msg!]!] + inner + [em("after", class: "after", title: "fixed")]
    }
  }

  # Anything, where an element of a plan holds it.
  let holes: View[Msg!]! {
    let kids = state.tree.map { n => made(n) }
    section(id: "scene", class: state.cls) {[
      p(state.title) { kids },
      ul { [li(state.title) :: View[Msg!]!] + kids + [li("last")] },
      table {[tbody {[tr {[td(state.label), td { kids }]}]}]},
      a(href: "#x") {[text(state.title), span { kids }, text(state.title)]},
    ]}
  }

  # Siblings of one key, written out, and in lists put together.
  let pair: View[Msg!]! {
    ul(id: "scene") {[li(state.title, key: "k"), li("other", key: "k")]}
  }

  let joined: View[Msg!]! {
    let more: [View[Msg!]!]! = if (state.flag) { [li("more", key: "k")] } else { [] }
    ul(id: "scene") { [li(state.title, key: "k")] + more }
  }

  # What the parser puts elsewhere than it is written, with what may be written.
  let moved: View[Msg!]! {
    section(id: "scene", title: state.label) {[
      p(state.title, class: state.cls) {[div(state.title), text(state.title)]},
      a(href: "#x") {[a(state.title, href: "#y"), b(state.title)]},
      table {[tr {[td(state.title)]}]},
      p(state.title),
    ]}
  }

  # Texts beside one another, which are one of the page's, and a key that may be
  # another in the next view.
  let texts: View[Msg!]! {
    section(id: "scene") {[
      p(id: "two") {[text(state.title), text(state.label ?? ""), b(state.title)]},
      p(state.title, id: "after") {[text(state.label ?? ""), b("!")]},
      ul {[li(state.title, key: state.label, id: "keyed"), li("last")]},
    ]}
  }

  # Tags that hold more than a view says, or less, passed nothing but what they
  # are to hold: a form hears for its fields.
  let bare: View[Msg!]! {
    let choices = ["a", "b", "c"].map { v => option(v, value: v, selected: v == state.title) }
    section(id: "scene") {[
      form(onChange: { v => Typed(v) }) {[select { choices }]},
      p {[select { choices }, input, textarea]},
      pre {[text(state.label ?? ""), b("!")]},
      p(state.title),
    ]}
  }

  # Replies to replies, n deep, each after what may be no element of the page's as
  # it is written: a plan of one that holds that is of no use.
  let thread(n: Int!): View[Msg!]! {
    let icon: View[Msg!]! = case (state.label) {
      "text" => text("* ")
      "markup" => raw("<i>*</i>")
      "open" => raw("<i>*")
      "svg" => Element("svg", attrs: [Attr("viewBox", "0 0 1 1")])
      "own" => Own.text("*")
      "moved" => p {[div("*")]}
      else => i("*")
    }
    li {[icon, b(state.title), ul { if (n > 0) { [thread(n - 1)] } else { [] } }]}
  }

  let own: View[Msg!]! {
    section(id: "scene", title: state.label) {[
      Own.text(state.title),
      p {[Own.element(state.title), text("&"), raw("&amp;<u>" + state.title + "</u>")]},
      span(state.title),
    ]}
  }
}

let app = start(App)
`;

// ── the hosts ───────────────────────────────────────────────────────────

const types = { ".html": "text/html", ".js": "text/javascript", ".css": "text/css" };
let root;
const files = createServer(async (req, res) => {
  const path = normalize(new URL(req.url, "http://site").pathname);
  try {
    const body = await readFile(join(root, "site", path.endsWith("/") ? path + "index.html" : path));
    res.writeHead(200, { "Content-Type": types[extname(path) || ".html"] }).end(body);
  } catch {
    res.writeHead(404).end();
  }
});

const listen = (server) => new Promise((resolve) => server.listen(0, "127.0.0.1", () => resolve(server.address().port)));

// serve runs dang serve for the app in dir on a port that was free, returning
// where once it listens.
const serving = [];
async function serve(dir, ...flags) {
  const free = createServer();
  const port = await listen(free);
  await new Promise((resolve) => free.close(resolve));
  const child = spawn(DANG, ["serve", "--addr", `127.0.0.1:${port}`, ...flags, dir], { stdio: ["ignore", "pipe", "pipe"] });
  serving.push(child);
  let said = "";
  return new Promise((resolve, reject) => {
    for (const out of [child.stdout, child.stderr]) {
      createInterface({ input: out }).on("line", (line) => {
        said += line + "\n";
        const at = /serving .* on (http:\S+)/.exec(line);
        if (at) resolve(at[1] + "/");
      });
    }
    child.on("error", reject);
    child.on("exit", (code) => reject(new Error(`dang serve exited with ${code}:\n${said}`)));
  });
}

const at = {};
let compiled; // The app as JS, for its HTML where the page doesn't run it.
before(async () => {
  root = await mkdtemp(join(tmpdir(), "views-"));
  const dir = join(root, "app");
  await mkdir(dir);
  await writeFile(join(dir, "main.dang"), app);
  await promisify(execFile)(DANG, ["build", "--target", "web", dir, "-o", join(root, "site")]);
  compiled = await readFile(join(root, "site", "app.js"), "utf8");
  const history = await readFile("pkg/web/testdata/history/main.dang", "utf8");
  for (const size of [50, 1000]) {
    const program = size === 50 ? history.replace("1, 501", "1, 26").replace("501, 1001", "26, 51") : history;
    for (const variant of ["history", "eager"]) {
      const dir = `${variant}-${size}`;
      const src = join(root, dir);
      await mkdir(src);
      await writeFile(join(src, "main.dang"), variant === "history" ? program : program.replaceAll(/ @(Web\.)?memoize/g, ""));
      await promisify(execFile)(DANG, ["build", "--target", "web", src, "-o", join(root, "site", dir)]);
    }
  }
  Object.assign(at, {
    static: `http://127.0.0.1:${await listen(files)}/`,
    js: await serve(dir),
    server: await serve(dir, "--server"),
  });
});
after(async () => {
  for (const child of serving) child.kill();
  files.closeAllConnections();
  files.close();
  if (root) await rm(root, { recursive: true });
});

// ── what a test does with a page ────────────────────────────────────────

// inPage is the page's side. show has the app be in a state, and waits for its
// view; other is the same app, told the same, whose HTML the page is held to; and
// wrong says how the page isn't that, but for how many views there were.
const inPage = () => {
  // It says what is written to it, to whatever a test has heard be.
  window.heard = () => {};
  window.parted = () => {}; // And that it went.
  customElements.define("x-mark", class extends HTMLElement {
    static observedAttributes = ["n"];
    disconnectedCallback() {
      parted(this);
    }
    attributeChangedCallback(name, was, is) {
      if (this.isConnected && was !== is) heard(this, is);
    }
  });
  // What the commands saved, each time they did.
  window.saved = [];
  const { setItem } = Storage.prototype;
  Storage.prototype.setItem = function (key, value) {
    saved.push(value);
    setItem.call(this, key, value);
  };
  window.version = () => Number(document.querySelector("#app > *").dataset.version);
  window.until = async (n) => {
    for (const end = Date.now() + 20_000; version() < n; await new Promise((r) => setTimeout(r, 0))) {
      if (Date.now() > end) throw new Error(`the page never showed view ${n}`);
    }
  };
  window.settled = () => new Promise((r) => setTimeout(r, 0));
  window.state = {};
  window.show = async (change = {}) => {
    Object.assign(state, change);
    const line = JSON.stringify(state);
    other = other.fire(other.version, "0", "input", line, false, "");
    const n = version() + 1;
    const el = document.getElementById("do");
    el.value = line;
    el.dispatchEvent(new Event("input", { bubbles: true }));
    await until(n);
  };
  window.wrong = () => {
    const should = document.createElement("template");
    should.innerHTML = other.html;
    const is = document.createElement("template");
    is.content.append(...[...document.getElementById("app").childNodes].map((n) => n.cloneNode(true)));
    for (const { content } of [should, is]) content.firstElementChild.removeAttribute("data-version");
    if (should.content.isEqualNode(is.content)) return null;
    // Where, for whoever reads it.
    const first = (a, b) => {
      if (!a || !b || a.nodeName !== b.nodeName || a.childNodes.length !== b.childNodes.length || !a.cloneNode().isEqualNode(b.cloneNode())) return [a, b];
      for (let i = 0; i < a.childNodes.length; i++) if (!a.childNodes[i].isEqualNode(b.childNodes[i])) return first(a.childNodes[i], b.childNodes[i]);
      return [a, b];
    };
    const [a, b] = first(is.content, should.content).map((n) => n?.outerHTML ?? n?.nodeValue ?? [...(n?.childNodes ?? [])].map((c) => c.outerHTML ?? c.nodeValue).join(""));
    return `it is ${a}, not ${b}`;
  };
};

const text = (page, selector) => page.locator(selector).textContent();

for (const name of (process.env.BROWSERS ?? "chromium,firefox,webkit").split(",")) {
  describe(name, () => {
    let browser;
    before(async () => (browser = await playwright[name].launch()));
    after(() => browser?.close());

    // Count actual calls in the built scripts, not time or just slot hits.
    // Keep the instrumentation on this page only, out of the shipped loops.
    if (name === "chromium") test("warm updates don't walk saved prose", async (t) => {
      const page = await browser.newPage();
      t.after(() => page.close());
      await page.route("**/*.js", async (route) => {
        const response = await route.fetch();
        const body = (await response.text())
          .replace(/function \w+\$(showLine|showPart)\([^)]*\) \{/g, "$& if (window.visits) visits.$1++;")
          .replace(/const (sortOf|lookAt|patch) = \([^)]*\) => \{/g, "$& if (window.visits) visits.$1++;");
        await route.fulfill({ response, body });
      });
      const small = {};
      for (const size of [50, 1000]) {
        let eager;
        for (const variant of ["eager", "history"]) {
          await page.goto(`${at.static}${variant}-${size}/`);
          assert.equal(await page.locator("article").count(), size);
          const counts = await page.evaluate(() => {
            const main = document.querySelector("main");
            const stream = () => main.children[2].click();
            const input = main.querySelector("input");
            const count = (send) => {
              window.visits = { showLine: 0, showPart: 0, sortOf: 0, lookAt: 0, patch: 0 };
              send();
              return { ...visits, memo: dangStats.updates.at(-1).memo };
            };
            stream(); // prime both slots
            const tail = count(stream);
            const edit = count(() => {
              input.value = "New writer";
              input.dispatchEvent(new Event("input", { bubbles: true }));
            });
            const save = count(() => main.children[4].click());
            return { tail, edit, save };
          });
          t.diagnostic(`${variant}, ${size} saved + live: ${JSON.stringify(counts)}`);
          if (variant === "eager") eager = counts;
          for (const [event, visits] of Object.entries(counts)) {
            const changed = event === "save";
            const built = variant === "eager" ? size : changed ? size / 2 : 0;
            assert.equal(visits.showLine, built);
            assert.equal(visits.showPart, 13 * built);
            if (variant === "history") {
              const hits = changed ? 1 : 2;
              assert.deepEqual(visits.memo, { hits, misses: 2 - hits, fitSkips: hits, patchSkips: hits });
            }
            for (const visit of ["sortOf", "lookAt", "patch"]) {
              const key = `${event}-${visit}`;
              if (variant === "eager") assert.ok(visits[visit] >= size, key);
              else if (changed) {
                // The two runs have the same shape: only half of the
                // eager work above the fixed cost remains on a save.
                const fixed = counts.edit[visit];
                assert.equal(visits[visit] - fixed, (eager.save[visit] - fixed) / 2, key);
              } else if (size === 50) small[key] = visits[visit];
              else assert.equal(visits[visit], small[key], key);
            }
          }
        }
      }
    });

    test("the full history remains searchable, selectable and live", async (t) => {
      const page = await browser.newPage();
      t.after(() => page.close());
      const errors = [];
      page.on("pageerror", (err) => errors.push(String(err)));
      let eager;
      for (const variant of ["eager", "history"]) {
        await page.goto(`${at.static}${variant}-1000/`);
        const rows = page.locator("article");
        assert.equal(await rows.count(), 1000);
        const result = await page.evaluate(() => {
          const main = document.querySelector("main");
          const stream = () => main.children[2].click();
          const lines = document.querySelectorAll("article p");
          stream();
          const selection = getSelection();
          selection.setBaseAndExtent(lines[0].firstChild, 0, lines[999].firstChild, 11);
          stream();
          const selected = selection.toString();
          selection.removeAllRanges();
          // Ask the browser to find the last entry and search backwards to
          // the first, not just whether the text is in the DOM.
          const find = (s, back) => window.find(s, false, back, true) && selection.toString() === s;
          const found = typeof window.find === "function" && find("Entry 1000.", false) && find("Entry 1.", true);
          selection.removeAllRanges();
          const input = main.querySelector("input");
          input.focus();
          input.value = "Correction";
          input.setSelectionRange(2, 4);
          input.dispatchEvent(new Event("input", { bubbles: true }));
          const kept = document.activeElement === input && input.selectionStart === 2 && input.selectionEnd === 4;
          const clean = dangStats.updates.at(-1).memo;
          lines[0].firstChild.nodeValue = "changed from outside";
          lines[999].setAttribute("title", "stray");
          stream();
          const repaired = lines[0].textContent.startsWith("Entry 1.") && !lines[999].hasAttribute("title");
          const dirty = dangStats.updates.at(-1).memo;
          main.children[4].click();
          const saved = dangStats.updates.at(-1).memo;
          return { found, kept, repaired, clean, dirty, saved,
            selection: selected.startsWith("Entry 1.") && selected.includes("Entry 500.") && selected.endsWith("Entry 1000.") };
        });
        assert.ok(result.selection && result.kept && result.repaired, JSON.stringify(result));
        if (name === "chromium") assert.ok(result.found);
        if (variant === "history") {
          assert.deepEqual(result.clean, { hits: 2, misses: 0, fitSkips: 2, patchSkips: 2 });
          assert.deepEqual(result.dirty, { hits: 2, misses: 0, fitSkips: 2, patchSkips: 0 });
          assert.deepEqual(result.saved, { hits: 1, misses: 1, fitSkips: 1, patchSkips: 1 });
        }
        assert.ok((await rows.first().locator("p").textContent()).startsWith("Revised. "));
        assert.equal(await rows.last().locator("p em strong").textContent(), "Seed log");
        assert.equal(await rows.last().locator("pre code").textContent(), "plot <1000>");
        assert.equal(await rows.last().locator("ul li").textContent(), "Water lightly.");
        await rows.first().locator("button").click();
        assert.equal(await text(page, "main > p:last-child"), "3: Correction");
        const editor = page.locator("main > input");
        await editor.press("End");
        await page.keyboard.insertText("!");
        await page.getByRole("button", { name: "Save", exact: true }).click();
        await rows.first().locator("button").click();
        assert.equal(await text(page, "main > p:last-child"), "3: Correction!");
        await page.locator("main > div > button").press("Enter");
        assert.equal(await text(page, "main > p:last-child"), "3: Page 3");
        await rows.last().locator("a").click();
        await page.waitForURL("**/#notes");
        const shown = await page.locator("main").innerHTML();
        if (variant === "eager") eager = shown;
        else assert.ok(shown === eager, "the two histories differ");
      }
      assert.deepEqual(errors, []);
    });

    async function open(t, mode) {
      const context = await browser.newContext();
      t.after(() => context.close());
      context.setDefaultTimeout(TIMEOUT);
      const page = await context.newPage();
      page.errors = [];
      page.warnings = [];
      page.on("pageerror", (err) => page.errors.push(String(err)));
      page.on("console", (m) => {
        if (m.type() === "error" && !/favicon\.ico/.test(m.location().url + m.text())) page.errors.push(m.text());
        if (m.type() === "warning" && /have the key/.test(m.text())) page.warnings.push(m.text());
      });
      await page.addInitScript(inPage);
      await page.goto(at[mode]);
      await page.locator("#pick").waitFor();
      if (mode === "server") await page.addScriptTag({ content: compiled });
      await page.evaluate(() => (window.other = Dang.app));
      return page;
    }

    // shown shows each state in turn, holding the page to its view.
    const shown = async (page, ...states) => {
      for (const state of states) {
        const wrong = await page.evaluate(async (state) => {
          await show(state);
          return wrong();
        }, state);
        assert.equal(wrong, null, JSON.stringify(state));
      }
    };

    for (const mode of ["static", "js", "server"]) {
      describe(mode, () => {
        test("a view of lists put together, as they come and go", async (t) => {
          const page = await open(t, mode);
          await shown(
            page,
            {}, { title: "Dang & <co>" }, { cls: "big" }, { cls: null }, { cls: "" }, { label: null }, { label: "" }, { label: "hot" },
            { flag: true }, { label: "cold" }, { items: ["a"] }, { items: ["bb", "a"], n: 3 }, { items: ["a", "ccc", "bb"], flag: false },
            { items: ["a", "ccc", "bb"], title: "" }, { title: "two\r\nlines" }, { title: "nul \0" }, { title: "back" }, { open: true }, { open: false },
            { items: [], flag: true }, { send: false }, { send: true, flag: false },
          );
          assert.deepEqual([page.errors, page.warnings], [[], []]);
        });

        test("a click does what the view says now, wherever it is by now", async (t) => {
          const page = await open(t, mode);
          // Only what it sends differs; then only where it is; then both.
          for (const [change, picks] of [[{ n: 5 }, 5], [{ flag: true }, 5], [{ items: ["a", "bb"] }, 5], [{ n: 6, flag: false }, 6], [{ n: 7, send: false }, 6], [{ send: true }, 7]]) {
            await shown(page, change);
            await page.evaluate(() => {
              const { path } = document.getElementById("pick").dataset;
              if (path) other = other.fire(other.version, path, "click", "", false, "");
            });
            await page.locator("#pick").click();
            await page.locator("#picked", { hasText: new RegExp(`^${picks}$`) }).waitFor();
          }
          assert.deepEqual(page.errors, []);
        });

        // By the view that was shown as it was made: the handler may be gone.
        test("a click from a view gone by finds its handler there", async (t) => {
          const page = await open(t, mode);
          await page.route("**/event?*", async (route) => {
            await new Promise((resolve) => setTimeout(resolve, 100));
            await route.continue();
          });
          await page.evaluate(async () => {
            await show({ n: 1, items: ["a", "bb", "ccc"] });
            const n = version() + 2;
            const [el, row] = [document.getElementById("do"), document.querySelectorAll("#scene li")[2]];
            el.value = JSON.stringify({ ...state, items: ["dddd", "ccc"] });
            el.dispatchEvent(new Event("input", { bubbles: true }));
            row.click();
            await until(n);
          });
          assert.equal(await text(page, "#picked"), "3");
          assert.deepEqual(page.errors, []);
        });

        for (const nested of [false, true]) {
          test(`a connecting field${nested ? " in a new subtree" : ""} and its retained ancestor take events from their own views`, async (t) => {
            const page = await open(t, mode);
            const reports = await page.evaluate(async (flag) => {
              customElements.define("x-picker", class extends HTMLElement {
                connectedCallback() {
                  this.value = "blue";
                  this.dispatchEvent(new Event("change", { bubbles: true }));
                  this.click(); // Taken by the section, still showing the previous view.
                }
              });
              customElements.define("x-moving", class extends HTMLElement {
                static observedAttributes = ["data-path"];
                attributeChangedCallback(name, was, is) {
                  if (was !== null && was !== is) this.dispatchEvent(new Event("change", { bubbles: true }));
                }
              });
              const end = version() + 1 + 20 + 3;
              await show({ scene: "connecting", flag });
              await until(end);
              return document.getElementById("reports").textContent;
            }, nested);
            assert.equal(reports, "color blue from 1 at 20, section from 0 at 20, moved from 1 at 20");
            assert.deepEqual(page.errors, []);
          });
        }

        test("a field holds what the view says, whatever was typed", async (t) => {
          const page = await open(t, mode);
          await page.focus("#field");
          await page.keyboard.type("more");
          await shown(page, {}, { label: "other" });
          assert.deepEqual(await page.evaluate(() => [document.querySelector("#field").value, document.activeElement.id]), ["Dang", "field"]);
          await page.keyboard.type("!");
          await shown(page, { title: "other" });
          assert.deepEqual(await page.evaluate(() => [document.querySelector("#field").value, document.activeElement.id]), ["other", "field"]);
          assert.deepEqual(page.errors, []);
        });

        test("a view that the parser moves parts of", async (t) => {
          const page = await open(t, mode);
          await shown(page, { scene: "moved" }, { title: "two" }, { cls: "c", label: "l" }, { title: "three", cls: null }, {});
          assert.deepEqual([page.errors, page.warnings], [[], []]);
        });

        test("texts beside one another", async (t) => {
          const page = await open(t, mode);
          await shown(page, { scene: "texts" }, { title: "two" }, { label: "" }, { title: "three" }, { title: "" }, { label: "l" }, { title: "four", label: null });
          assert.deepEqual([page.errors, page.warnings], [[], []]);
        });

        // What a visitor does to a field changes no attribute, for the browser to
        // tell of.
        test("fields that are passed nothing hold what the view says", async (t) => {
          const page = await open(t, mode);
          await shown(page, { scene: "bare", title: "a" });
          for (const title of ["c", "b", "b", "a"]) {
            const got = await page.evaluate(async (title) => {
              for (const el of document.querySelectorAll("#scene select")) el.value = "b";
              for (const el of document.querySelectorAll("#scene :is(input, textarea)")) el.value = "typed";
              await show({ title });
              return [wrong(), ...[...document.querySelectorAll("#scene :is(select, input, textarea)")].map((el) => el.value)];
            }, title);
            assert.deepEqual(got, [null, title, title, "", ""]);
          }
          // A pre drops the newline it starts with.
          await shown(page, { label: "\ntwo" }, { label: "\nthree" }, { label: "\n\nfour" }, { label: "five" });
          assert.deepEqual(page.errors, []);
        });

        test("an element is another once its key is, where it is written out too", async (t) => {
          const page = await open(t, mode);
          await shown(page, { scene: "texts", label: "a" });
          for (const [change, stays] of [[{ title: "two" }, true], [{ label: "b" }, false], [{ title: "three" }, true], [{ label: null }, false]]) {
            const got = await page.evaluate(async (change) => {
              const was = document.getElementById("keyed");
              await show(change);
              return [was === document.getElementById("keyed"), wrong()];
            }, change);
            assert.deepEqual(got, [stays, null], JSON.stringify(change));
          }
          assert.deepEqual([page.errors, page.warnings], [[], []]);
        });

        test("siblings of one key are told of, once", async (t) => {
          for (const scene of ["pair", "joined"]) {
            const page = await open(t, mode);
            await shown(page, { scene, flag: true }, { title: "two" }, { title: "three" });
            assert.equal(page.warnings.length, 1);
            assert.match(page.warnings[0], /several sibling <li> have the key "k"/);
            assert.deepEqual(page.errors, []);
          }
        });

        test("maps of attributes", async (t) => {
          const page = await open(t, mode);
          await shown(
            page,
            { scene: "maps" }, { data: { a: "1", b: "2" }, aria: { label: "x", live: "off" } }, { data: { a: "1", b: "3" } }, { data: { a: "9", b: "3" }, aria: { label: "y", live: "off" } },
            // Other keys, or as many in another order.
            { data: { b: "3", a: "9" } }, { data: { b: "4", a: "9" } }, { data: { b: "4", c: "9" } }, { data: { b: "4" } }, { data: {} }, { data: { b: "4", c: "9" } },
            // Two that name one attribute: the last holds.
            { data: { fooBar: "1", "foo-bar": "2" } }, { data: { fooBar: "3", "foo-bar": "2" } }, { data: { fooBar: "3", "foo-bar": "4" } }, { data: { "foo-bar": "4", fooBar: "3" } }, { data: { "foo-bar": "4", fooBar: "5" } },
            { aria: { label: "x", LABEL: "y" } }, { aria: { label: "z", LABEL: "y" } }, { aria: { label: "z", LABEL: "w" } }, { aria: { label: "z" } }, { aria: { label: "v" } },
            // Beside what the parser alone can write, or what is the client's own.
            { data: { "é": "1" } }, { data: { "é": "2" } }, { data: { path: "9", version: "8", on: "x" } }, { data: { path: "7", version: "8", on: "x" } }, { data: { dangKey: "k" } }, { data: { dangKey: "l" } },
            { data: { a: "quote \" & <b>" }, aria: {} }, { data: { a: "a\r\nb" } }, { data: { a: "nul \0" } }, { data: { a: "" } }, { title: "last", label: null, n: 4 }, { label: "note" },
          );
          assert.deepEqual([page.errors, page.warnings], [[], []]);
        });

        // An error leaves the page as it was, and the app: the next is of that.
        test("a map that names no attribute is refused, by the library", async (t) => {
          const page = await open(t, mode);
          await shown(page, { scene: "maps", data: { a: "1" } });
          const said = page.waitForEvent(mode === "server" ? "console" : "pageerror");
          await page.evaluate(() => {
            const el = document.getElementById("do");
            el.value = JSON.stringify({ ...state, data: { "a b": "1" } });
            el.dispatchEvent(new Event("input", { bubbles: true }));
          });
          const err = await said;
          assert.match(mode === "server" ? err.text() : String(err), mode === "server" ? /./ : /invalid attribute name "data-a b"/);
          assert.equal(await page.evaluate(() => document.getElementById("both").dataset.a), "1");
          await shown(page, { data: { a: "2" } });
        });

        test("an app's own views are what they say, whatever they are called", async (t) => {
          const page = await open(t, mode);
          await shown(page, { scene: "own" }, { title: "two" }, { label: "z" }, { title: "<s>three</s>" });
          assert.deepEqual(await page.locator("#scene > i, #scene b").allTextContents(), ["own three", "own three"]);
          assert.deepEqual(page.errors, []);
        });

        // ── what others do to the page ──────────────────────────────────
        // A script's change is gone by the next view, though that says the same
        // as the one before.
        for (const [what, change] of Object.entries({
          "an attribute": () => (document.getElementById("title").className = "theirs"),
          "an attribute, twice, and back": () => {
            const el = document.getElementById("title");
            el.className = "theirs";
            el.className = "big";
            el.lang = "fr";
          },
          "an attribute of the element's that the view has none of": () => document.getElementById("scene").setAttribute("data-x", "1"),
          "one it has taken away": () => document.getElementById("scene").removeAttribute("title"),
          "a text": () => (document.querySelector("#scene p").firstChild.nodeValue = "theirs"),
          "all that an element holds": () => (document.querySelector("#scene p").textContent = "theirs"),
          "an element taken away": () => document.querySelector("#scene p b").remove(),
          "an element put in": () => document.querySelector("#scene").prepend(document.createElement("hr")),
          "one put in the place of another": () => document.querySelector("#title").replaceWith(document.createElement("hr")),
          "two that changed places": () => document.querySelector("#scene").append(document.querySelector("#title")),
          "a disclosure opened": () => document.querySelector("#more summary").click(),
          "a field's value": () => (document.getElementById("field").value = "theirs"),
          "where an event goes": () => (document.getElementById("pick").dataset.path = "0"),
          "a part changed while it was out of the page": async () => {
            const el = document.querySelector("#scene p");
            const next = el.nextSibling;
            el.remove();
            await settled();
            el.firstChild.nodeValue = "theirs";
            el.lastChild.nodeValue = "theirs";
            el.lang = "fr";
            await settled();
            next.before(el);
            await settled();
          },
          "all of it changed while it was out of the page": async () => {
            const el = document.getElementById("scene");
            const [parent, next] = [el.parentNode, el.nextSibling];
            el.remove();
            await settled();
            document.adoptNode(el);
            el.querySelector("p").lang = "fr";
            el.querySelector("#title").firstChild.nodeValue = "theirs";
            await settled();
            parent.insertBefore(el, next);
          },
        })) {
          for (const waits of [false, true]) {
            test(`${what}, by a script, ${waits ? "a while" : "just"} before a view`, async (t) => {
              const page = await open(t, mode);
              await shown(page, { cls: "big", title: "one" });
              const wrong = await page.evaluate(`(async () => {
                await (${change})();
                if (${waits}) await settled();
                await show();
                return wrong();
              })()`);
              assert.equal(wrong, null);
              assert.equal(await page.evaluate(() => document.getElementById("field").value), "one");
              assert.equal(await page.evaluate(() => document.getElementById("more").open), false);
              // And as the view changes, once it is as it was.
              await shown(page, { title: "two" }, { cls: null, flag: true });
              assert.deepEqual(page.errors, []);
            });
          }
        }

        // What a page's own element does as it hears of a change: the page is in
        // the middle of the view. The next, the same, has it right at the latest,
        // and the command that came with the view was performed.
        for (const [what, hears] of Object.entries({
          "writes what was written": (el, is) => is === "1" && el.setAttribute("n", is),
          "writes something else": (el, is) => is === "1" && el.setAttribute("n", "theirs"),
          "writes an attribute of what came before": () => (document.getElementById("before").className = "theirs"),
          "writes one of what comes after": () => (document.getElementById("after").className = "theirs"),
          "writes what the view will, after": () => (document.getElementById("after").title = "two"),
          "writes a text that came before, and after": () => {
            for (const id of ["before", "beside", "after"]) document.getElementById(id).firstChild.nodeValue = "theirs";
          },
          "takes away what came before": () => document.getElementById("before")?.remove(),
          "takes away what comes after": () => document.getElementById("after")?.remove(),
          "takes away what is beside it": () => document.getElementById("beside")?.remove(),
          "takes itself away": (el) => el.remove(),
          "empties what comes after": () => (document.getElementById("after").textContent = ""),
          "moves what comes after": () => document.getElementById("scene").prepend(document.getElementById("after")),
          "takes all of it away, and puts it back": () => {
            const scene = document.getElementById("scene");
            const parent = scene.parentNode;
            scene.remove();
            scene.querySelector("#before").lang = "fr";
            parent.append(scene);
          },
        })) {
          test(`an element that, told of a change, ${what}`, async (t) => {
            const page = await open(t, mode);
            await shown(page, { scene: "marks", title: "one", n: 0, cls: "a" });
            const wrong = await page.evaluate(`(async () => {
              heard = ${hears};
              await show({ title: "two", n: 1, cls: "b" });
              heard = () => {};
              await show();
              return wrong();
            })()`);
            assert.equal(wrong, null);
            assert.equal(await page.evaluate(() => localStorage.getItem("title")), "two");
            await shown(page, { title: "three", n: 2 }, { title: "four", cls: null });
            await page.locator("#pick").click();
            await page.locator("#picked", { hasText: "2" }).waitFor();
            assert.deepEqual(page.errors, []);
          });
        }

        // Rows that are to change places, and may not be where they were by then:
        // they are in their order all the same, in this view, and the command that
        // came with it is performed, once.
        const reversed = ["dddd", "ccc", "bb", "a"];
        for (const [what, { hears, items = reversed, now = items, focus = "pick-bb" }] of Object.entries({
          "takes away one that is to move": { hears: () => document.getElementById("row-a").remove() },
          "takes away the one that was to stay": { hears: () => document.getElementById("row-bb").remove(), focus: "" },
          "takes them all away": { hears: () => document.querySelectorAll("#scene > li").forEach((el) => el.remove()), focus: "" },
          "moves one": { hears: () => document.getElementById("scene").append(document.getElementById("row-dddd")) },
          "has one elsewhere on the page": { hears: () => document.body.append(document.getElementById("row-a")) },
          "has one out of the page, in another element": { hears: () => document.createElement("ul").append(document.getElementById("row-a"), document.getElementById("row-ccc")) },
          "takes the list away": { hears: () => document.getElementById("scene").remove(), now: null, focus: "" },
          // Those beside it are put before what is there.
          "takes itself away as it comes": { hears: (el) => el.parentNode.id === "row-eeeee" && (el.parentNode.remove(), true), items: ["dddd", "eeeee", "ccc", "bb", "a"], now: reversed },
        })) {
          test(`rows that change places, as an element in one, told of a change, ${what}`, async (t) => {
            const page = await open(t, mode);
            await shown(page, { scene: "ranks", items: ["a", "bb", "ccc", "dddd"], n: 0, title: "one" }, {}, {});
            const got = await page.evaluate(`(async () => {
              const rows = () => document.getElementById("scene") && [...document.querySelectorAll("#scene > li > button")].map((el) => el.textContent);
              const before = new Map(rows().map((i) => [i, document.getElementById("row-" + i)]));
              document.getElementById("pick-bb").focus();
              let done = false;
              heard = (el) => {
                if (!done) done = (${hears})(el) !== false;
              };
              saved.length = 0;
              await show({ items: ${JSON.stringify(items)}, n: 1, title: "two" });
              heard = () => {};
              const now = [rows(), document.activeElement.id, [...saved]];
              await settled();
              const then = rows();
              const same = (then ?? []).every((i) => before.get(i) === document.getElementById("row-" + i));
              await show();
              return { now, then, same, next: [wrong(), rows()], saved };
            })()`);
            assert.deepEqual(got, { now: [now, focus, ["two"]], then: now, same: true, next: [null, items], saved: ["two", "two"] });
            for (const i of ["a", "dddd"]) {
              await page.locator("#pick-" + i).click();
              await page.locator("#picked", { hasText: new RegExp(`^${i.length}$`) }).waitFor();
            }
            assert.deepEqual(page.errors, []);
          });
        }

        // There is then no order to have them in, in this view: but what came with it is
        // performed all the same, and the next view has it right.
        test("rows that change places, as an element in one has them all in another", async (t) => {
          const page = await open(t, mode);
          await shown(page, { scene: "ranks", items: ["a", "bb", "ccc", "dddd"], n: 0, title: "one" }, {}, {});
          const got = await page.evaluate(`(async () => {
            let done = false;
            heard = () => {
              if (done) return;
              done = true;
              const [list, row] = ["scene", "row-a"].map((id) => document.getElementById(id));
              const [within, next] = [list.parentNode, list.nextSibling];
              row.remove();
              within.insertBefore(row, next);
              row.append(list);
            };
            saved.length = 0;
            await show({ items: ${JSON.stringify(reversed)}, n: 1, title: "two" });
            heard = () => {};
            const now = [...saved];
            await settled();
            await show();
            return { now, next: wrong(), rows: [...document.querySelectorAll("#scene > li > button")].map((el) => el.textContent) };
          })()`);
          assert.deepEqual(got, { now: ["two"], next: null, rows: reversed });
          assert.deepEqual(page.errors, []);
        });

        // Where the browser can move one with all it has, a row that was taken away
        // is no reason not to, for the others.
        test("rows that change places keep their frames, but for one taken away", async (t) => {
          const page = await open(t, mode);
          await shown(page, { scene: "ranks", items: ["a", "bb", "ccc", "dddd"], open: true, n: 0 }, {});
          const got = await page.evaluate(async (items) => {
            const frames = () => items.map((i) => document.querySelector("#row-" + i + " iframe").contentWindow);
            for (const frame of frames()) frame.was = true;
            document.getElementById("pick-bb").focus();
            heard = () => {
              heard = () => {};
              document.getElementById("row-a").remove();
            };
            await show({ items, n: 1 });
            return [frames().map((frame) => frame.was === true), "moveBefore" in Element.prototype, wrong()];
          }, reversed);
          assert.deepEqual(got, [[got[1], got[1], true, false], got[1], null]);
          assert.deepEqual(page.errors, []);
        });

        // What comes after such an element is right in the same view, though that
        // says the same of it as the one before: there may be no next. So is where
        // events go, of what comes before it too.
        for (const [what, hears] of Object.entries({
          "writes a text": () => (document.getElementById("after").firstChild.nodeValue = "theirs"),
          "writes a text beside it": () => (document.getElementById("beside").textContent = "theirs"),
          "writes an attribute": () => (document.getElementById("after").title = "theirs"),
          "adds an attribute": () => (document.getElementById("after").lang = "fr"),
          "takes an attribute away": () => document.getElementById("after").removeAttribute("title"),
          "disables a button": () => (document.getElementById("pick").disabled = true),
          "empties an element": () => (document.getElementById("after").textContent = ""),
          "has a child in the place of another": () => document.querySelector("#after b").replaceWith(document.createElement("hr")),
          "types in a field": () => (document.getElementById("field").value = "theirs"),
          "writes in a row": () => (document.querySelector("#row-b b").textContent = "theirs"),
          "takes a row away": () => document.getElementById("row-a").remove(),
          "moves a row": () => document.getElementById("rows").append(document.getElementById("row-a")),
          "has events go elsewhere": () => (document.getElementById("pick").dataset.path = document.getElementById("early").dataset.path),
          "has events go nowhere": () => document.getElementById("pick").removeAttribute("data-on"),
          "has events before it go elsewhere": () => (document.getElementById("early").dataset.path = document.getElementById("pick").dataset.path),
          "has events before it go nowhere": () => document.getElementById("early").removeAttribute("data-on"),
        })) {
          test(`an element that, told of a change, ${what}: right in the same view`, async (t) => {
            const page = await open(t, mode);
            // Twice more: what another scene was is compared in full. The last has one
            // child more, so what holds them is, and they are by their plans.
            await shown(page, { scene: "amid", n: 0, title: "one" }, {}, {});
            for (const change of [{ n: 1, title: "two" }, { n: 2, title: "three", flag: true }]) {
              const got = await page.evaluate(`(async () => {
                const ids = ["early", "beside", "after", "pick", "field", "rows", "row-b"];
                const were = ids.map((id) => document.getElementById(id));
                const field = document.getElementById("field");
                field.focus();
                field.setSelectionRange(1, 3);
                let calls = 0;
                heard = () => { calls++; (${hears})(); };
                saved.length = 0;
                await show(${JSON.stringify(change)});
                heard = () => {};
                const now = wrong();
                await settled();
                return {
                  now, then: wrong(), value: field.value, calls, saved: [...saved], focused: document.activeElement === field,
                  // A browser puts the caret at the end of a value it is given.
                  selected: ${what === "types in a field"} || [field.selectionStart, field.selectionEnd].join() === "1,3",
                  others: ids.filter((id, i) => document.getElementById(id) !== were[i]),
                };
              })()`);
              assert.deepEqual(got, { now: null, then: null, value: "held", calls: 1, saved: [change.title], focused: true, selected: true, others: [] });
              for (const [id, picks] of [["pick", change.n], ["early", -change.n]]) {
                await page.locator("#" + id).click();
                await page.locator("#picked", { hasText: new RegExp(`^${picks}$`) }).waitFor();
                await page.evaluate((id) => (other = other.fire(other.version, document.getElementById(id).dataset.path, "click", "", false, "")), id);
              }
              await page.evaluate(() => show());
              assert.equal(await page.evaluate(() => wrong()), null);
            }
            assert.deepEqual(page.errors, []);
          });
        }

        // That an element takes no events is said of it too: it may be the one that was
        // to take another's, or have had what a script took away.
        const strip = () => ["data-on", "data-path"].forEach((name) => document.getElementById("one").removeAttribute(name));
        for (const [what, { was, change, hears, picks }] of Object.entries({
          "takes away the one before one that comes to take a click": { was: { send: false, flag: false }, change: { flag: true }, hears: () => document.getElementById("one").remove(), picks: [9, 2] },
          "takes away one that takes it, as the next comes to": { was: { send: true, flag: false }, change: { send: false, flag: true }, hears: () => document.getElementById("one").remove(), picks: [9, 2] },
          "has one take none, as the view does": { was: { send: true, flag: true }, change: { send: false }, hears: () => document.getElementById("one").removeAttribute("data-on"), picks: [9, 2] },
          "has one take none, that is to be markup": { was: { send: true, flag: true }, change: { label: "markup" }, hears: strip, picks: [9, 2] },
          "has one take none, that takes it yet": { was: { send: true, flag: false }, change: {}, hears: strip, picks: [1, 9] },
          "has one that takes none take it": { was: { send: false, flag: true }, change: {}, hears: () => Object.assign(document.getElementById("one").dataset, document.getElementById("two").dataset), picks: [9, 2] },
        })) {
          test(`an element that, told of a change, ${what}: clicks go where the view says`, async (t) => {
            const page = await open(t, mode);
            await shown(page, { scene: "handed", label: "button", n: 0, ...was }, {}, {});
            const wrong = await page.evaluate(`(async () => {
              heard = () => { heard = () => {}; (${hears})(); };
              await show(${JSON.stringify({ n: 1, ...change })});
              return wrong();
            })()`);
            assert.equal(wrong, null);
            for (const [i, id] of ["one", "two"].entries()) {
              await page.evaluate(() => (document.getElementById("picked").textContent = ""));
              await page.locator("#" + id).click();
              await page.locator("#picked", { hasText: new RegExp(`^${picks[i]}$`) }).waitFor();
            }
            assert.deepEqual(page.errors, []);
          });
        }

        // Where things are once it is done says nothing of what came after what then.
        for (const [what, moves] of Object.entries({
          "goes to the end of the view": (el) => document.getElementById("scene").append(el),
          "goes elsewhere on the page": (el) => document.body.append(el),
          "has what holds it go to the end": (el) => document.getElementById("scene").append(el.parentNode),
          "has that go to the start": () => document.getElementById("scene").prepend(document.getElementById("after")),
        })) {
          for (const first of [true, false]) {
            test(`an element that, told of a change, writes after it and ${what}, ${first ? "first" : "last"}: that is right in the same view`, async (t) => {
              const page = await open(t, mode);
              await shown(page, { scene: "amid", n: 0 }, {}, {});
              const got = await page.evaluate(`(async () => {
                const ids = ["early", "after", "pick", "field"];
                const were = ids.map((id) => document.getElementById(id));
                document.getElementById("field").focus();
                heard = (el) => {
                  heard = () => {};
                  if (${first}) (${moves})(el);
                  document.getElementById("after").title = "theirs";
                  document.getElementById("after").firstChild.nodeValue = "theirs";
                  // Alone where it is what moves: this one would have that right too.
                  if (${what !== "has that go to the start"}) document.getElementById("pick").disabled = true;
                  if (!${first}) (${moves})(el);
                };
                await show({ n: 1 });
                const [after, pick] = ["after", "pick"].map((id) => document.getElementById(id));
                const now = [after.title, after.firstChild.nodeValue, pick.disabled, document.activeElement.id, ids.filter((id, i) => document.getElementById(id) !== were[i])];
                await show();
                return [now, wrong()];
              })()`);
              assert.deepEqual(got, [["fixed", "later", false, "field", []], null]);
              assert.deepEqual(page.errors, []);
            });
          }
        }

        // A control that a script has somewhere else is there to be used all the same,
        // and once: what it is put into isn't to take it out of the page, nor what it
        // was in to have another. What holds both may be of no plan (flag: one child
        // more), and not be compared again.
        const holder = `document.getElementById("beside").parentNode`;
        for (const [what, moves] of Object.entries({
          "into what holds it, and goes to the end": `${holder}.append(pick); document.getElementById("scene").append(el)`,
          "into what holds it, before all": `${holder}.prepend(pick)`,
          "into what holds it, and goes away": `${holder}.append(pick); el.remove()`,
          "into what holds it, and writes there": `${holder}.append(pick); document.getElementById("beside").textContent = "theirs"`,
          "to where it is itself, and goes where that was": `const at = pick.nextSibling; el.before(pick); at.before(el)`,
        })) {
          for (const flag of [false, true]) {
            for (const disables of [false, true]) {
              test(`an element that, told of a change, has a button go ${what}${disables ? ", disabled" : ""}${flag ? ", as another child comes" : ""}: it is there, once, for a click`, async (t) => {
                const page = await open(t, mode);
                await shown(page, { scene: "amid", n: 0, title: "one" }, {}, {});
                const got = await page.evaluate(`(async () => {
                  const ids = ["early", "beside", "after", "pick", "field", "rows"];
                  const were = ids.map((id) => document.getElementById(id));
                  const field = document.getElementById("field");
                  field.focus();
                  field.setSelectionRange(1, 3);
                  let calls = 0;
                  heard = (el) => {
                    calls++;
                    const pick = document.getElementById("pick");
                    if (${disables}) pick.disabled = true;
                    ${moves};
                  };
                  saved.length = 0;
                  await show({ n: 1, title: "two", flag: ${flag} });
                  heard = () => {};
                  await settled();
                  return {
                    picks: document.querySelectorAll("#pick").length, calls, saved: [...saved], beside: document.getElementById("beside").textContent,
                    others: ids.filter((id, i) => document.getElementById(id) !== were[i]),
                    focus: [document.activeElement === field, field.selectionStart, field.selectionEnd],
                  };
                })()`);
                assert.deepEqual(got, { picks: 1, calls: 1, saved: ["two"], beside: "beside", others: [], focus: [true, 1, 3] });
                await page.locator("#pick").click();
                await page.locator("#picked", { hasText: /^1$/ }).waitFor();
                await page.evaluate(() => (other = other.fire(other.version, document.getElementById("pick").dataset.path, "click", "", false, "")));
                await page.evaluate(() => show());
                assert.equal(await page.evaluate(() => wrong()), null);
                await page.locator("#early").click();
                await page.locator("#picked", { hasText: /^-1$/ }).waitFor();
                assert.deepEqual(page.errors, []);
              });
            }
          }
        }

        // So it is where what it was in has another child come or go, and is gone through
        // for that, be it after that or before: it is back in its place by then, the same
        // one, and those beside it are too. A server's HTML is gone through once, and has
        // one that went from what comes before be there again in the next view.
        if (mode !== "server") {
          const scenes = {
            ...Object.fromEntries(["", ", by no plan"].flatMap((how) => [false, true].flatMap((open) => [false, true].map((flag) =>
              [`a button ${flag ? "comes" : "goes"} ${open ? "before" : "after"} it${how}`, { scene: "bars" + how, open, flag: [!flag, flag], ids: ["beside", "slot", "other", "bar"] }])))),
            "nothing comes": { scene: "amid", flag: [false, false] },
            "another child comes": { scene: "amid", flag: [false, true] },
            "another child goes": { scene: "amid", flag: [true, false] },
          };
          const into = (id, to) => `${to}.append(document.getElementById("${id}"));`;
          const slot = `document.getElementById("slot")`;
          const [theirs, gone] = [`document.getElementById("beside").textContent = "theirs";`, "el.remove();"];
          const moves = {
            bars: {
              "has a button go into a menu": into("save", slot),
              "has a button go before one in a menu": `${slot}.prepend(document.getElementById("save"));`,
              "has two buttons go into a menu": into("save", slot) + into("delete", slot),
              "has a button go beside it": into("save", "el.parentNode") + theirs,
              "has a button go into a menu, and goes away": into("save", slot) + gone,
              "has a button go into it, and goes away": into("save", "el") + gone,
              "has what holds a button go into a menu": into("bar", slot),
            },
            amid: {
              "has a field go beside it": into("field", holder) + theirs,
              "has a row go beside it": into("row-a", holder) + theirs,
              "has a button go beside it": into("pick", holder) + theirs,
              "has what comes next go into it, and goes away": into("after", "el") + gone,
              "has a button go into it, and goes away": into("pick", "el") + gone,
            },
          };
          for (const [when, { scene, open: first = false, flag, ids = ["early", "beside", "after", "pick", "field", "rows", "row-a", "row-b"] }] of Object.entries(scenes)) {
            for (const [what, does] of Object.entries(moves[scene.slice(0, 4)])) {
              // What comes and goes among those gone through just then waits for the next
              // view: where there is a plan, that is if it has another child.
              if (scene === "amid" && flag[0] !== flag[1] && does.endsWith(gone)) continue;
              if (scene.endsWith("no plan") && does.endsWith(gone)) continue;
              test(`an element that, told of a change, ${what}, as ${when}: each is in its place, once, and clicks go where the view says`, async (t) => {
                const page = await open(t, mode);
                await shown(page, { scene, n: 0, title: "one", open: first, flag: flag[0] }, {}, {});
                // It has the focus no more: nor has one in a bar, where another is in the
                // place of each by then, with no script too.
                const moved = scene !== "amid" || does.includes(`"field"`);
                const got = await page.evaluate(`(async () => {
                  const ids = ${JSON.stringify(ids)};
                  const were = ids.map((id) => document.getElementById(id));
                  const field = document.getElementById("field");
                  field.focus();
                  field.setSelectionRange(1, 3);
                  let calls = 0;
                  heard = (el) => {
                    calls++;
                    ${does}
                  };
                  saved.length = 0;
                  await show({ n: 1, title: "two", flag: ${flag[1]} });
                  heard = () => {};
                  return {
                    calls, saved: [...saved], wrong: wrong(), others: ids.filter((id, i) => document.getElementById(id) !== were[i]),
                    focus: ${moved} || [document.activeElement === field, field.selectionStart, field.selectionEnd],
                  };
                })()`);
                assert.deepEqual(got, { calls: 1, saved: ["two"], wrong: null, others: [], focus: moved || [true, 1, 3] });
                for (const [id, n] of scene === "amid" ? [["pick", 1], ["early", -1]] : [["save", 1], ["delete", 2], ["other", 4]]) {
                  await page.locator("#" + id).click();
                  await page.locator("#picked", { hasText: new RegExp(`^${n}$`) }).waitFor();
                }
                assert.deepEqual(page.errors, []);
              });
            }
          }
        }

        // And it goes with the row that it was in, if that does in this view.
        if (mode !== "server") {
          for (const scene of ["bars", "bars, by no plan"]) {
            for (const [how, now] of Object.entries({ "": ["a", "ccc"], ", and others change places": ["ccc", "dddd", "a"] })) {
              for (const into of ["slot", "scene", "row-a", "row-ccc"]) {
                test(`an element that, told of a change, has a button of a row go into ${into}, as that row goes${how}: ${scene}`, async (t) => {
                  const page = await open(t, mode);
                  await shown(page, { scene, n: 0, items: ["a", "bb", "ccc"] }, {}, {});
                  const got = await page.evaluate(`(async () => {
                    heard = () => document.getElementById("${into}").append(document.getElementById("pick-bb"));
                    await show({ n: 1, items: ${JSON.stringify(now)} });
                    heard = () => {};
                    return [wrong(), document.querySelectorAll("#pick-bb").length];
                  })()`);
                  assert.deepEqual(got, [null, 0]);
                  await page.locator("#pick-ccc").click();
                  await page.locator("#picked", { hasText: /^3$/ }).waitFor();
                  assert.deepEqual(page.errors, []);
                });
              }
            }
          }
        }

        // What was put in in this view isn't gone through again: what an element that
        // goes does to it may stay, but not for longer than the next view.
        for (const scene of ["bars", "bars, by no plan"]) {
          for (const [what, does] of Object.entries({
            "disables a button": "save.disabled = true;",
            "has a button go after others": "save.parentNode.append(save);",
            "has a button go elsewhere": `document.getElementById("slot").append(save);`,
            "writes a text": `save.textContent = "theirs";`,
          })) {
            test(`an element that, as it goes, ${what} that came in its place: the next view has that right, ${scene}`, async (t) => {
              const page = await open(t, mode);
              await shown(page, { scene, n: 0, items: ["a"], open: false }, {}, {});
              const got = await page.evaluate(`(async () => {
                let calls = 0;
                parted = () => {
                  if (calls++) return;
                  const save = document.getElementById("save");
                  ${does}
                  // What comes after has it all compared once more.
                  document.getElementById("pick-a").disabled = true;
                };
                await show({ open: true });
                parted = () => {};
                await show();
                return [calls > 0, wrong()];
              })()`);
              assert.deepEqual(got, [true, null]);
              for (const [id, n] of [["save", 1], ["delete", 2], ["pick-a", 1], ["other", 4]]) {
                await page.locator("#" + id).click();
                await page.locator("#picked", { hasText: new RegExp(`^${n}$`) }).waitFor();
              }
              assert.deepEqual(page.errors, []);
            });
          }
        }

        // Two that each have the same button go elsewhere, once: the second may do so
        // after it was had back, and is not undone in this view. The button is there,
        // once, and does what the view says, be it at another place in that by now; and
        // is in its own in the next. If its row goes, so does it.
        if (mode !== "server") {
          for (const scene of ["ranks", "ranks, by no plan"]) {
            for (const [how, { was, now }] of Object.entries({
              "as it was": { was: ["a", "bb", "ccc"], now: ["a", "bb", "ccc"] },
              "after one that goes": { was: ["dddd", "a", "bb", "ccc"], now: ["a", "bb", "ccc"] },
              "as they change places": { was: ["a", "bb", "ccc"], now: ["ccc", "bb", "a"] },
              "that goes": { was: ["a", "bb", "ccc"], now: ["a", "ccc"] },
            })) {
              for (const movers of [["a", "ccc"], ["a", "bb"], ["bb", "ccc"]]) {
                if (!now.includes("bb") && movers.includes("bb")) continue;
                for (const into of ["row-a", "row-ccc", "scene"]) {
                  test(`elements in rows ${movers.join(" and ")} that, told of a change, each have the button of a row ${how} go into ${into}, ${scene}`, async (t) => {
                    const page = await open(t, mode);
                    await shown(page, { scene, items: was, n: 0, title: "one" }, {}, {});
                    const got = await page.evaluate(`(async () => {
                      const movers = ${JSON.stringify(movers)}.map((i) => document.querySelector("#row-" + i + " x-mark"));
                      const pick = document.getElementById("pick-bb");
                      let calls = 0;
                      heard = (el) => {
                        calls++;
                        if (movers.includes(el)) document.getElementById("${into}").append(pick);
                      };
                      saved.length = 0;
                      await show({ items: ${JSON.stringify(now)}, n: 1, title: "two" });
                      heard = () => {};
                      return { calls, saved: [...saved], picks: document.querySelectorAll("#pick-bb").length };
                    })()`);
                    assert.deepEqual(got, { calls: now.length, saved: ["two"], picks: now.includes("bb") ? 1 : 0 });
                    // That one first: a click is a view more.
                    for (const i of [...now].sort((a, b) => (b === "bb") - (a === "bb"))) {
                      await page.locator("#pick-" + i).click();
                      await page.locator("#picked", { hasText: new RegExp(`^${i.length}$`) }).waitFor();
                    }
                    const rows = await page.evaluate(() => [...document.querySelectorAll("#scene > *")].map((li) => [li.id, [...li.children].map((el) => el.id)]));
                    assert.deepEqual(rows, now.map((i) => ["row-" + i, ["", "pick-" + i]]));
                    assert.deepEqual(page.errors, []);
                  });
                }
              }
            }
          }

          // What a script made is in no view: had in one element and then put in another,
          // it is there for no longer than the next, be what it is in compared for that
          // and then once more, for what holds that and lacks a button.
          for (const flag of [false, true]) {
            test(`an element that, told of a change, puts one it made beside it, and has a button go into another, as another child ${flag ? "comes" : "goes"}: the next view has that right`, async (t) => {
              const page = await open(t, mode);
              await shown(page, { scene: "amid", n: 0, flag: !flag }, {}, {});
              const got = await page.evaluate(async (flag) => {
                heard = (el) => {
                  const made = document.createElement("hr");
                  el.append(made);
                  el.parentNode.append(made);
                  document.getElementById("after").append(document.getElementById("pick"));
                };
                await show({ n: 1, flag });
                heard = () => {};
                const picks = document.querySelectorAll("#scene > #pick").length;
                await show();
                return [picks, wrong()];
              }, flag);
              assert.deepEqual(got, [1, null]);
              assert.deepEqual(page.errors, []);
            });
          }

          // One of a row that stays may go too, while a script has hold of it.
          test("elements in rows that each have what another row had go into one, as the view drops it", async (t) => {
            const page = await open(t, mode);
            await shown(page, { scene: "ranks", items: ["a", "bb", "ccc"], open: true, n: 0 }, {}, {});
            const got = await page.evaluate(async () => {
              const movers = ["a", "ccc"].map((i) => document.querySelector(`#row-${i} x-mark`));
              const frame = document.querySelector("#row-bb iframe");
              heard = (el) => movers.includes(el) && document.getElementById("row-a").append(frame);
              await show({ open: false, n: 1 });
              heard = () => {};
              return [frame.isConnected, wrong()];
            });
            assert.deepEqual(got, [false, null]);
            assert.deepEqual(page.errors, []);
          });

          // What an element has in its shadow root is its own. One of the view's that it
          // puts there is had back, but for one that it puts there after that: the next
          // view has another, and that one sends nothing.
          for (const [times, movers] of Object.entries({ once: ["a"], twice: ["a", "ccc"] })) {
            test(`elements in rows that have the button of another go into a shadow root, ${times}`, async (t) => {
              const page = await open(t, mode);
              await shown(page, { scene: "ranks", items: ["a", "bb", "ccc"], n: 0 }, {}, {});
              const got = await page.evaluate(async (movers) => {
                const marks = movers.map((i) => document.querySelector(`#row-${i} x-mark`));
                const root = marks[0].attachShadow({ mode: "open" });
                root.innerHTML = "<b>own</b>";
                const pick = document.getElementById("pick-bb");
                heard = (el) => marks.includes(el) && root.append(pick);
                const is = () => [wrong() === null, document.querySelectorAll("#pick-bb").length, root.innerHTML.replace(/ data-path="[^"]*"/, "")];
                await show({ n: 1 });
                heard = () => {};
                const now = is();
                await show();
                const next = is();
                pick.click();
                await settled();
                return { now, next, picked: document.getElementById("picked").textContent };
              }, movers);
              const kept = `<b>own</b><button id="pick-bb" data-on="click">bb</button>`;
              assert.deepEqual(got, times === "once"
                ? { now: [true, 1, "<b>own</b>"], next: [true, 1, "<b>own</b>"], picked: "2" }
                : { now: [false, 0, kept], next: [true, 1, kept], picked: "-1" });
              assert.deepEqual(page.errors, []);
            });
          }
        }

        // One that does so each time it hears: put back, it is the same one, and is told
        // of nothing that it was told of. So it isn't gone again, nor is what it wrote
        // there again.
        for (const [what, goes] of Object.entries({
          "elsewhere on the page": "document.body.append(el)",
          "to the end of the view": `document.getElementById("scene").append(el)`,
          "away": "el.remove()",
        })) {
          for (const again of [false, true]) {
            for (const flag of [false, true]) {
              test(`an element that, each time it is told of a change, writes beside it${again ? ", and that it was," : ""} and goes ${what}${flag ? ", as another child comes" : ""}`, async (t) => {
                const page = await open(t, mode);
                await shown(page, { scene: "amid", n: 0 }, {}, {});
                const got = await page.evaluate(`(async () => {
                  const ids = ["early", "beside", "after", "pick", "field", "rows"];
                  const were = ids.map((id) => document.getElementById(id));
                  document.getElementById("field").focus();
                  let calls = 0;
                  heard = (el, is) => {
                    if (++calls > 100) return;
                    document.getElementById("beside").textContent = "theirs";
                    if (${again} && is !== "theirs") el.setAttribute("n", "theirs");
                    ${goes};
                  };
                  await show({ n: 1, flag: ${flag} });
                  const now = document.getElementById("beside").textContent;
                  await settled();
                  const marks = document.querySelectorAll("x-mark").length;
                  const then = { now, then: document.getElementById("beside").textContent, calls, marks, focus: document.activeElement.id, others: ids.filter((id, i) => document.getElementById(id) !== were[i]) };
                  heard = () => {};
                  await show();
                  return { ...then, next: wrong() };
                })()`);
                const { calls, marks, ...rest } = got;
                assert.deepEqual(rest, { now: "beside", then: "beside", focus: "field", others: [], next: null });
                assert.ok(calls <= (again ? 6 : 1), calls + " calls");
                if (mode !== "server") assert.equal(marks, 1);
                assert.deepEqual(page.errors, []);
              });
            }
          }
        }

        // Having that right is no reason for those beside one that took itself away to
        // be made anew, one with the focus among them.
        test("an element that, told of a change, writes a text after it, and takes itself away", async (t) => {
          const page = await open(t, mode);
          await shown(page, { scene: "marks", title: "one", n: 0 }, {}, {});
          const got = await page.evaluate(async () => {
            const ids = ["before", "beside", "after", "pick"];
            const were = ids.map((id) => document.getElementById(id));
            document.getElementById("pick").focus();
            heard = (el) => {
              heard = () => {};
              document.getElementById("after").firstChild.nodeValue = "theirs";
              el.remove();
            };
            await show({ n: 1 });
            return [ids.filter((id, i) => document.getElementById(id) !== were[i]), document.activeElement.id, document.getElementById("after").textContent];
          });
          assert.deepEqual(got, [[], "pick", "one"]);
          await shown(page, {});
          assert.deepEqual(page.errors, []);
        });

        // One that writes what it hears of hears of that too, and each has that again
        // where an element it is in is compared once more: not where that one is too,
        // and so on, which would be twice as often for each.
        test("elements in one another that write what they are told of, and what comes after them", async (t) => {
          const page = await open(t, mode);
          const counts = [];
          for (const n of [1, 8, 16]) {
            await shown(page, { scene: "levels", n, title: "one" }, {}, {});
            const [calls, afters, wrong] = await page.evaluate(async () => {
              let calls = 0;
              heard = (el, is) => {
                if (++calls > 10_000) return;
                for (const at of [el.parentNode, el.parentNode.parentNode]) at.lastChild.title = "theirs " + calls;
                if (is !== "theirs") el.setAttribute("n", "theirs");
              };
              await show({ title: "two" });
              heard = () => {};
              const afters = [...new Set([...document.querySelectorAll("#scene .after")].map((el) => el.title))];
              await show();
              return [calls, afters, window.wrong()];
            });
            assert.deepEqual([afters, wrong], [["fixed"], null]);
            counts.push(calls);
          }
          assert.ok(counts[2] < 3 * counts[1], `${counts} calls for 1, 8 and 16`);
          assert.deepEqual(page.errors, []);
        });

        // The page as the parser makes it, of anything, whatever that was before.
        for (const scene of ["tree", "holes"]) {
          test(`200 views at random, ${scene}`, async (t) => {
            const page = await open(t, mode);
            const wrongs = await page.evaluate(async (scene) => {
              let seed = 3;
              const rand = (n) => (seed = (seed * 48271) % 2147483647) % n;
              const pick = (of) => of[rand(of.length)];
              const texts = ["a", "b ", " ", "", "\n", "\nx", "x\r", "\r\ny", "&", "&amp", "<", "é", "nul\0", "\0"];
              const markup = ["<u>m</u>", "<p>m", "</p>", "<li>m", "a &am", "&lt", "<b", "<!-- c -->", "<svg><g/></svg>", "<table><tr><td>m</table>", "<i>m</i><i>n</i>", "", "<form>", "</div>", "<b>m"];
              const names = ["class", "title", "data-a", "CLASS", "Title", "lang", "preserveAlpha", "is", "data-path", "@click", "x:y"];
              const tags = [
                "div", "div", "span", "span", "p", "p", "b", "i", "a", "button", "ul", "li", "li", "dl", "dt", "dd", "h1", "h2", "pre", "form", "section",
                "table", "tbody", "tr", "td", "select", "option", "optgroup", "textarea", "style", "svg", "g", "x-own", "blah", "br", "img", "hr", "nobr", "label", "details", "summary",
              ];
              const voids = ["br", "img", "hr"];
              const element = (deep) => {
                const tag = pick(tags);
                const n = { tag, attrs: [...Array(rand(3))].map(() => [pick(names), pick(texts)]) };
                if (rand(4) === 0) n.key = pick(["a", "b", "c", "k\r"]);
                if (voids.includes(tag)) return { ...n, void: true };
                if (tag === "style") return { ...n, rawText: true, kids: [{ kind: "text", text: pick(["a{}", "<b>", "\nb{}", ""]) }] };
                n.kids = deep > 4 ? [] : some(deep + 1, tag);
                return n;
              };
              // Mostly what may be there, so that some of it is as it should be.
              const inside = { ul: ["li"], table: ["tbody"], tbody: ["tr"], tr: ["td"], select: ["option", "optgroup"], optgroup: ["option"], dl: ["dt", "dd"] };
              const some = (deep, tag) =>
                [...Array(rand(4))].map(() => {
                  if (inside[tag] && rand(5)) return { ...element(9), tag: pick(inside[tag]), void: false, rawText: false, kids: deep > 4 ? [] : some(deep + 1, inside[tag][0]) };
                  if (["option", "textarea"].includes(tag) && rand(5)) return { kind: "text", text: pick(texts) };
                  const n = rand(12);
                  return n < 4 ? { kind: "text", text: pick(texts) } : n < 5 ? { kind: "raw", text: pick(markup) } : n < 6 ? { kind: "own", text: pick(["a", "b"]) } : element(deep);
                });
              const wrongs = [];
              let tree = [];
              for (let i = 0; i < 200; i++) {
                // All of it anew, some of it, or none.
                const how = rand(4);
                if (how === 0) tree = some(0);
                else if (how === 1) tree = [...tree.slice(rand(tree.length + 1)), ...some(1)].slice(0, 6);
                else if (how === 2 && tree.length) tree = tree.map((n) => (rand(2) ? n : { ...n, text: pick(texts), attrs: n.attrs && [...n.attrs].reverse() }));
                await show({ scene, tree, title: pick(texts), label: pick(["x", "y", null]), cls: pick(["c", "d", null]) });
                const is = wrong();
                if (is !== null) wrongs.push(`${i} of ${JSON.stringify(tree)}: ${is}`);
                if (wrongs.length > 3) break;
              }
              return wrongs;
            }, scene);
            assert.deepEqual(wrongs, []);
            assert.deepEqual(page.errors, []);
          });
        }

        for (const label of ["text", "markup", "open", "svg", "own", "moved", "none"]) {
          test(`elements in one another, each with ${label} beside`, async (t) => {
            const page = await open(t, mode);
            await shown(page, { scene: "thread", label, n: 3 }, { title: "two" }, { n: 5 }, { title: "three", n: 2 }, { n: 0 });
            assert.deepEqual(page.errors, []);
            if (mode === "server") return;
            // Twice as deep is twice as much to look at, or so, however that ends:
            // counted by how often it is asked what an element is.
            const [half, all] = await page.evaluate(async () => {
              const { Element } = Dang.$rt.views;
              let asked = 0;
              Object.defineProperty(Element.prototype, "$class", { get: () => (asked++, Element) });
              const counts = [];
              for (const n of [8, 16]) {
                await show({ n, title: "deep" });
                asked = 0;
                await show({ title: "deeper" });
                counts.push(asked);
              }
              return counts;
            });
            assert.ok(half > 0 && all < 3 * half, `${half} for 8, ${all} for 16`);
          });
        }

        // ── the plans ───────────────────────────────────────────────────
        // That one was of use shows in nothing but this: no element was made to
        // find what a view changed. An event looks for its handler in the view it
        // came from, which makes that; a timer's message has none.
        if (mode !== "server") {
          for (const scene of ["card", "maps", "marks", "texts"]) {
            test(`views of a plan are compared by their values alone, ${scene}`, async (t) => {
              const page = await open(t, mode);
              const got = await page.evaluate(async (scene) => {
                await show({ scene, items: ["a", "bb"], flag: true, data: { a: "1" }, aria: { label: "x" } });
                const plans = new Set();
                const find = (v) => {
                  if (v.$plan) {
                    plans.add(v.$plan);
                    for (const s of v.$slots) if (Array.isArray(s)) s.forEach(find);
                  }
                };
                // Of the same plan as those that the page's runtime makes.
                find(other.tree);
                let made = 0;
                for (const plan of plans) {
                  const { make } = plan;
                  plan.make = (slots) => (made++, make(slots));
                }
                const el = document.getElementById("do");
                const n = version() + 21;
                el.value = JSON.stringify({ ...state, ticks: 20 });
                el.dispatchEvent(new Event("input", { bubbles: true }));
                await until(n - 20);
                const before = made;
                const writes = [];
                const watching = new MutationObserver((records) => writes.push(...records));
                watching.observe(document.getElementById("app"), { subtree: true, childList: true, attributes: true, characterData: true });
                await until(n);
                return {
                  planned: plans.size > 0,
                  made: made - before,
                  moved: writes.filter((r) => r.type === "childList").length,
                  shown: document.getElementById("scene").textContent.includes("tick 1"),
                };
              }, scene);
              assert.deepEqual(got, { planned: true, made: 0, moved: 0, shown: true });
              assert.deepEqual(page.errors, []);
            });
          }
        }
      });
    }
  });
}
