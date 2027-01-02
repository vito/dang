// Tests of what a page keeps of a list whose items have keys as it changes, in
// Chromium, Firefox and WebKit, as `dang` builds and serves the app: a static
// site, and dang serve in either mode. Run with playwright installed and dang
// built:
//
//   DANG=bin/dang node --test tests/browser/keys.test.mjs
//
// The Dagger check test.keys does.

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

// A list of fields, changed by what is typed in #do as if it came from
// elsewhere. Its first six keys are ones that could be mistaken: for none, for
// null, for two words, for markup, for another with a space, and for the tag's.
// A second list has the same keys, and so has one of disclosures. A row has
// links, with keys, after what may be a status, without. #choice and #radios
// have the choices there are, with keys, and the one picked. #twins, once there,
// has rows of one key. #state is what the page should show, and #last the last
// event a row handled.
const app = `import HTML
import Web

type Do { line: String! }
type Edit { id: Int!; text: String! }
type Pick { id: Int! }
union Msg = Do | Edit | Pick

type Row {
  id: Int!
  key: String = null
  draft: String! = ""
  tag: String! = "LI"
}

let keys: [String!]! = ["", "null", "a b", "<b class=\\"x\\">&amp;'", "a  b", "LI"]

let made(id: Int!): Row! { Row(id, key: keys[id - 1] ?? "row " + toString(id)) }

type App implements Component[Msg!] {
  rows: [Row!]! = Int.range(1, 7).map { id => made(id) }
  nextId: Int! = 7
  notice: Boolean! = false
  status: Boolean! = false
  links: [String!]! = ["one", "two", "three"]
  last: String! = ""
  choices: [String!]! = ["0", "1"]
  picked: String! = "0"
  grouped: Boolean! = false
  twins: [String!]! = []

  update(msg: Msg!): App! {
    case (msg) {
      e: Edit! => {
        rows = rows.map { r =>
          if (r.id == e.id) { r.draft = e.text }
          r
        }
        last = "edit " + toString(e.id) + " " + e.text
      }
      p: Pick! => { last = "pick " + toString(p.id) }
      d: Do! => {
        let words = d.line.split(":")
        let id = if (words.length > 1) { words[1]!.toInt } else { 0 }
        case (words[0]!) {
          "nothing" => null
          "insert" => {
            rows = rows.takeFirst(id) + [made(nextId)] + rows.dropFirst(id)
            nextId += 1
          }
          "remove" => { rows = rows.reject { r => r.id == id } }
          "choose" => {
            choices = words[1]!.split("")
            picked = words[2]!
            grouped = words.length > 3
          }
          "twins" => { twins = words[1]!.split("") }
          "drop" => { rows = rows.dropFirst(id) }
          "status" => { status = !status }
          "unlink" => { links = links.takeFirst(id) + links.dropFirst(id + 1) }
          "relink" => { links = links.map { l, i => if (i == id) { "other" } else { l } } }
          "rotate" => { rows = rows.takeLast(1) + rows.dropLast(1) }
          "reverse" => { rows = rows.reverse }
          "notice" => { notice = !notice }
          "retag" => { rows = changed(id) { r => r.tag = if (r.tag == "LI") { "DIV" } else { "LI" }; r } }
          "rekey" => { rows = changed(id) { r => r.key = "another"; r } }
          "unkey" => { rows = changed(id) { r => r.key = null; r } }
          "same" => { rows = rows.map { r => r.key = "same"; r } }
          "restore" => { rows = rows.map { r => r.key = made(r.id).key; r } }
          else => raise "unknown: " + d.line
        }
      }
    }
    self
  }

  let changed(id: Int!, &to(r: Row!): Row!): [Row!]! {
    rows.map { r => if (r.id == id) { to(r) } else { r } }
  }

  view: View[Msg!]! {
    main {[
      input(id: "do", value: "", onInput: { v => Do(v) }),
      output(last, id: "last"),
      output(JSON.encode(rows), id: "state"),
      ul(id: "rows") {
        (if (notice) { [li("no key", class: "notice") :: View[Msg!]!] } else { [] })
          + rows.map { r => row(r, status, links) }
      },
      ol(id: "others") { rows.map { r => li(toString(r.id), key: r.key) } },
      section(id: "why") {
        rows.map { r =>
          details(key: r.key, dataset: ["id": toString(r.id)]) {[summary("why"), p("because")]}
        }
      },
      select(id: "choice") {
        if (grouped) {
          let first = low(choices[0]!)
          [first, !first].map { l =>
            optgroup(key: toString(l), label: toString(l)) { options(choices.filter { c => low(c) == l }) }
          }
        } else {
          options(choices)
        }
      },
      form(id: "radios") {
        choices.map { c => input(key: c, type: RADIO, name: "choice", value: c, checked: c == picked) }
      },
      if (twins.isEmpty) {
        p("no twins")
      } else {
        ul(id: "twins") { twins.map { t => li(key: "twin") { [input(value: t)] } } }
      },
    ]}
  }

  let low(c: String!): Boolean! { c.toInt < 3 }

  let options(of: [String!]!): [View[Msg!]!]! {
    of.map { c => option("choice " + c, key: c, value: c, selected: c == picked) }
  }
}

let row(r: Row!, status: Boolean!, links: [String!]!): View[Msg!]! {
  let parts: [View[Msg!]!]! = [
    span("row " + toString(r.id)),
    input(class: "draft", value: r.draft, onInput: { v => Edit(r.id, v) }),
    button("pick", class: "pick", onClick: Pick(r.id)),
    Element("x-tally"),
    nav {
      (if (status) { [span("late") :: View[Msg!]!] } else { [] })
        + links.map { l => a(l, key: l, href: "#" + l) }
    },
  ]
  let at = ["id": toString(r.id)]
  if (r.tag == "LI") {
    li(key: r.key, dataset: at) { parts }
  } else {
    div(key: r.key, dataset: at) { parts }
  }
}

let app = start(App)
`;

// Three rows fill the list's box: it scrolls.
const style = `#rows { height: 120px; overflow: auto; padding: 0; margin: 0 }
#rows > * { height: 40px; box-sizing: border-box }
#rows nav { display: inline }
#state, #others { display: none }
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
before(async () => {
  root = await mkdtemp(join(tmpdir(), "keys-"));
  const dir = join(root, "app");
  await mkdir(dir);
  await writeFile(join(dir, "main.dang"), app);
  await writeFile(join(dir, "style.css"), style);
  await promisify(execFile)(DANG, ["build", "--target", "web", dir, "-o", join(root, "site")]);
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

// inPage is the page's side: a widget with state of its own; what was clicked,
// or activated by a key, and in which row; and change, which has the app do line
// and waits for the view it makes.
const inPage = () => {
  customElements.define("x-tally", class extends HTMLElement {
    count = 0;
    constructor() {
      super();
      this.onclick = () => this.count++;
    }
  });
  window.activated = [];
  document.addEventListener("click", ({ target }) => activated.push(`${target.textContent} of ${target.closest("[data-id]")?.dataset.id}`));
  window.version = () => Number(document.querySelector("#app > *").dataset.version);
  window.post = (line) => {
    const el = document.getElementById("do");
    el.value = line;
    el.dispatchEvent(new Event("input", { bubbles: true }));
  };
  window.until = async (n) => {
    for (const end = Date.now() + 20_000; version() < n; await new Promise((r) => setTimeout(r, 0))) {
      if (Date.now() > end) throw new Error(`the page never showed view ${n}`);
    }
  };
  window.change = async (line) => {
    const n = version() + 1;
    post(line);
    await until(n);
  };
};

const row = (id) => `#rows [data-id="${id}"]`;
const change = (page, line) => page.evaluate((line) => window.change(line), line);
const last = (page) => page.locator("#last").textContent();

// edit is a visitor in row id: its widget clicked three times, "hello" typed in
// its field, and "el" selected.
async function edit(page, id) {
  for (let i = 0; i < 3; i++) await page.locator(`${row(id)} x-tally`).evaluate((el) => el.click());
  await page.focus(`${row(id)} .draft`);
  await page.keyboard.type("hello");
  await page.locator("#last", { hasText: `edit ${id} hello` }).waitFor();
  await page.evaluate(() => {
    window.field = document.activeElement;
    field.setSelectionRange(1, 3);
  });
}

// editing is what became of them.
const editing = (page) =>
  page.evaluate(() => {
    const el = document.activeElement;
    if (!el.matches(".draft")) return null;
    return {
      row: Number(el.parentElement.dataset.id),
      same: el === window.field,
      draft: el.value,
      selected: [el.selectionStart, el.selectionEnd],
      counts: [...document.querySelectorAll("x-tally")].filter((t) => t.count).map((t) => [Number(t.parentElement.dataset.id), t.count]),
    };
  });
const kept = (id) => ({ row: id, same: true, draft: "hello", selected: [1, 3], counts: [[id, 3]] });

// typed types an X, and returns the last event a row handled once any it made
// would have been.
async function typed(page) {
  await page.keyboard.type("X");
  await change(page, "nothing");
  return last(page);
}

for (const name of (process.env.BROWSERS ?? "chromium,firefox,webkit").split(",")) {
  describe(name, () => {
    let browser;
    before(async () => (browser = await playwright[name].launch()));
    after(() => browser?.close());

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
      await page.locator(row(6)).waitFor();
      return page;
    }

    for (const mode of ["static", "js", "server"]) {
      describe(mode, () => {
        for (const [what, line] of Object.entries({
          "a row comes before it": "insert:0",
          "a row before it goes": "remove:1",
          "a row after it goes": "remove:5",
          "the last row comes first": "rotate",
          "the rows are reversed": "reverse",
          "a sibling without a key comes": "notice",
          "another row's tag changes": "retag:2",
          "another row loses its key": "unkey:2",
        })) {
          test(`a field being edited stays its row's when ${what}`, async (t) => {
            const page = await open(t, mode);
            await edit(page, 3);
            await change(page, line);
            assert.deepEqual(await editing(page), kept(3));
            assert.equal(await typed(page), "edit 3 hXlo");
            // And back, where that is the way back.
            await change(page, line === "insert:0" ? "remove:7" : /remove|unkey/.test(line) ? "nothing" : line);
            const now = await editing(page);
            assert.deepEqual([now.row, now.same, now.draft, now.counts], [3, true, "hXlo", [[3, 3]]]);
            assert.deepEqual([page.errors, page.warnings], [[], []]);
          });
        }

        test("each key is its own, whatever is in it", async (t) => {
          for (const id of [1, 2, 4, 5, 6]) {
            const page = await open(t, mode);
            await edit(page, id);
            await change(page, "reverse");
            assert.deepEqual(await editing(page), kept(id));
            await change(page, `remove:${id === 1 ? 2 : id - 1}`);
            assert.deepEqual(await editing(page), kept(id));
            assert.equal(await typed(page), `edit ${id} hXlo`);
            assert.deepEqual([page.errors, page.warnings], [[], []]);
          }
        });

        // Where the element edited is the view's no more, no other takes what
        // is typed next, or has its draft or its widget.
        for (const [what, line] of Object.entries({
          "its row goes": "remove:3",
          "its row's key changes": "rekey:3",
          "its row loses its key": "unkey:3",
          "its row's tag changes": "retag:3",
        })) {
          test(`no field takes the next key when ${what}`, async (t) => {
            const page = await open(t, mode);
            await edit(page, 3);
            await change(page, line);
            assert.equal(await editing(page), null);
            assert.equal(await page.evaluate(() => window.field.isConnected), false);
            assert.equal(await typed(page), "edit 3 hello");
            const drafts = await page.locator("#rows .draft").evaluateAll((els) => els.map((el) => [el.parentElement.dataset.id, el.value]).filter(([, v]) => v));
            assert.deepEqual(drafts, line === "remove:3" ? [] : [["3", "hello"]]);
            assert.deepEqual(await page.evaluate(() => [...document.querySelectorAll("x-tally")].filter((el) => el.count).length), 0);
            assert.deepEqual([page.errors, page.warnings], [[], []]);
          });
        }

        // Enter activates what has the focus, with no word from the app: a
        // disclosure, or a link among what comes and goes within a row. Where
        // that is gone, it activates nothing in its place.
        const why = (id) => `#why [data-id="${id}"] summary`;
        const two = (id) => `${row(id)} a:text-is("two")`;
        for (const [line, focus, activates] of [
          ["drop:3", why(5), "why of 5"],
          ["reverse", why(2), "why of 2"],
          ["rotate", why(6), "why of 6"],
          ["remove:3", why(3), null],
          ["rekey:3", why(3), null],
          ["drop:3", two(5), "two of 5"],
          ["reverse", two(2), "two of 2"],
          ["status", two(3), "two of 3"],
          ["unlink:0", two(3), "two of 3"],
          ["relink:0", two(3), "two of 3"],
          ["remove:3", two(3), null],
          ["unlink:1", two(3), null],
          ["relink:1", two(3), null],
        ]) {
          test(`Enter on ${focus} activates ${activates ?? "nothing"} after ${line}`, async (t) => {
            const page = await open(t, mode);
            await page.focus(focus);
            await change(page, line);
            await page.keyboard.press("Enter");
            const got = await page.evaluate(() => ({
              activated,
              open: [...document.querySelectorAll("details[open]")].map((el) => el.dataset.id),
              hash: location.hash,
            }));
            const [what, id] = activates?.split(" of ") ?? [];
            assert.deepEqual(got, {
              activated: activates ? [activates] : [],
              open: what === "why" ? [id] : [],
              hash: what === "two" ? "#two" : "",
            });
            assert.deepEqual([page.errors, page.warnings], [[], []]);
          });
        }

        test("a click goes to the row it was on, two views later", async (t) => {
          const page = await open(t, mode);
          // Served, both changes are on their way as the click is made.
          await page.route("**/event?*", async (route) => {
            await new Promise((resolve) => setTimeout(resolve, 100));
            await route.continue();
          });
          await page.evaluate(async (row) => {
            const button = document.querySelector(row + " .pick");
            const n = version() + 3;
            post("insert:0");
            post("reverse");
            button.click();
            await until(n);
          }, row(3));
          assert.equal(await last(page), "pick 3");
          await page.locator(`${row(2)} .pick`).click();
          await page.locator("#last", { hasText: "pick 2" }).waitFor();
          assert.deepEqual(page.errors, []);
        });

        // WebKit has no scroll anchoring for the browser to do it with.
        test("the rows in sight stay put when one comes above them", { skip: name === "webkit" }, async (t) => {
          const page = await open(t, mode);
          const top = () => page.locator(row(3)).evaluate((el) => el.getBoundingClientRect().top - el.parentElement.getBoundingClientRect().top);
          const frames = () => page.evaluate(async () => {
            for (let i = 0; i < 3; i++) await new Promise((resolve) => requestAnimationFrame(resolve));
          });
          await page.locator("#rows").evaluate((el) => (el.scrollTop = 85));
          await frames();
          const was = await top();
          await change(page, "insert:0");
          await frames();
          assert.ok(Math.abs((await top()) - was) < 2, `it moved from ${was} to ${await top()}`);
        });

        test("rows of one key are told apart by their order, and it says so once", async (t) => {
          const page = await open(t, mode);
          await change(page, "same");
          for (const line of ["insert:1", "remove:2", "reverse", "notice", "rotate", "remove:1"]) {
            await change(page, line);
            const [shown, state] = await page.evaluate(() => [
              [...document.querySelectorAll("#rows [data-id]")].map((el) => Number(el.dataset.id)),
              JSON.parse(document.getElementById("state").textContent).map((r) => r.id),
            ]);
            assert.deepEqual(shown, state, line);
          }
          await page.locator(`${row(5)} .pick`).click();
          await page.locator("#last", { hasText: "pick 5" }).waitFor();
          assert.equal(page.warnings.length, 1);
          assert.match(page.warnings[0], /several sibling <li> have the key "same"/);
          assert.deepEqual(page.errors, []);
        });

        // Also where the keys are one after another as they were, or there are
        // no two of one any more.
        for (const [line, focused] of [["twins:21", "2"], ["twins:12", "1"], ["twins:2", "2"]]) {
          test(`rows that came with one key are told of at their first update, ${line}`, async (t) => {
            const page = await open(t, mode);
            await change(page, "twins:12");
            await page.locator("#twins input").first().focus();
            assert.deepEqual(page.warnings, []);
            await change(page, line);
            assert.equal(await page.evaluate(() => document.activeElement.value), focused);
            await change(page, "nothing");
            assert.equal(page.warnings.length, 1);
            assert.match(page.warnings[0], /several sibling <li> have the key "twin"/);
            assert.deepEqual(page.errors, []);
          });
        }

        // The page's select and radio buttons hold what those of its HTML,
        // parsed afresh, do.
        test("a choice is the view's, whatever its options were before", async (t) => {
          const page = await open(t, mode);
          await change(page, "choose:234:3");
          assert.equal(await page.locator("#choice").inputValue(), "3");
          const wrong = await page.evaluate(async () => {
            let seed = 11;
            const rand = (n) => (seed = (seed * 48271) % 2147483647) % n;
            const select = document.getElementById("choice");
            const radios = document.getElementById("radios");
            const held = (select, radios) => JSON.stringify([
              [...select.options].map((o) => [o.value, o.selected]),
              [...radios.elements].map((r) => [r.value, r.checked]),
            ]);
            const wrong = [];
            for (let i = 0; i < 200; i++) {
              // The visitor may have chosen another meanwhile.
              if (rand(2)) select.selectedIndex = rand(select.options.length);
              if (rand(2)) radios.elements[rand(radios.elements.length)].checked = true;
              const all = [..."012345"].map((c) => [rand(1000), c]).sort((a, b) => a[0] - b[0]).map(([, c]) => c);
              const choices = all.slice(rand(6)).join("");
              // One that isn't there picks none.
              const line = `choose:${choices}:${rand(4) ? choices[rand(choices.length)] : 9}${rand(3) ? "" : ":grouped"}`;
              await change(line);
              const fresh = document.createElement("div");
              fresh.innerHTML = select.outerHTML + radios.outerHTML;
              const [is, should] = [held(select, radios), held(...fresh.children)];
              if (is !== should) wrong.push(`${i} ${line}: ${is}, not ${should}`);
            }
            return wrong;
          });
          assert.deepEqual(wrong, []);
          assert.deepEqual([page.errors, page.warnings], [[], []]);
        });

        // Whatever changes, in whatever order, the page is the view, an
        // element stays the one of its tag and key, and one with the focus
        // keeps it for as long as it is there.
        test("400 changes at random", async (t) => {
          const page = await open(t, mode);
          const wrong = await page.evaluate(async () => {
            let seed = 7;
            const rand = (n) => (seed = (seed * 48271) % 2147483647) % n;
            const list = document.getElementById("rows");
            const state = () => JSON.parse(document.getElementById("state").textContent);
            const name = (r) => (r.key === null ? null : r.tag + " " + r.key);
            const elements = () => new Map([...list.querySelectorAll("[data-id]")].map((el) => [Number(el.dataset.id), el]));
            const any = () => state()[rand(state().length)]?.id ?? 0;
            const lines = [
              () => "insert:" + rand(state().length + 1), () => "insert:0", () => "remove:" + any(), () => "rotate", () => "reverse",
              () => "notice", () => "retag:" + any(), () => "rekey:" + any(), () => "unkey:" + any(), () => "same", () => "restore", () => "restore",
            ];
            const wrong = [];
            for (let i = 0; i < 400; i++) {
              const line = lines[rand(lines.length)]();
              if (rand(3) === 0) elements().get(any())?.querySelector(".draft").focus();
              const before = state();
              const were = elements();
              const focused = document.activeElement;
              await change(line);
              const now = state();
              const are = elements();
              const say = (what) => wrong.push(`${i} ${line}: ${what}`);

              const shown = [...list.children].filter((el) => !el.matches(".notice"));
              const path = (el) => "3." + [...list.children].indexOf(el);
              const show = (r) => JSON.stringify([r.id, r.key, r.tag, r.draft]);
              if (shown.map((el) => show({ id: Number(el.dataset.id), key: el.getAttribute("data-dang-key"), tag: el.tagName, draft: el.querySelector(".draft").value })).join() !== now.map(show).join()) say("the rows aren't the view's");
              if ([...document.querySelectorAll("#others li")].map((el) => el.textContent).join() !== now.map((r) => r.id).join()) say("the other list isn't the view's");
              if (shown.some((el) => el.querySelector(".pick").dataset.path !== path(el) + ".2")) say("a path isn't the view's");

              const unique = (rows) => new Set(rows.map(name)).size === rows.length;
              if (unique(before) && unique(now)) {
                for (const r of now) {
                  const was = before.find((b) => b.id === r.id);
                  const stays = was && r.key !== null && name(was) === name(r);
                  if (stays && are.get(r.id) !== were.get(r.id)) say(`row ${r.id} is another element`);
                  if (stays && were.get(r.id).contains(focused) && document.activeElement !== focused) say(`row ${r.id} lost the focus`);
                }
                const keys = new Map(before.filter((b) => b.key !== null).map((b) => [were.get(b.id), name(b)]));
                for (const r of now) if (keys.has(are.get(r.id)) && keys.get(are.get(r.id)) !== name(r)) say(`row ${r.id} is what was another's element`);
              }
              if (now.length && rand(4) === 0) {
                const id = any();
                const n = version() + 1;
                are.get(id).querySelector(".pick").click();
                await until(n);
                const last = document.getElementById("last").textContent;
                if (last !== "pick " + id) say(`a click on ${id} did ${last}`);
              }
            }
            return wrong;
          });
          assert.deepEqual(wrong, []);
          assert.deepEqual(page.errors, []);
        });
      });
    }
  });
}
