// One child shown twice by its parent (Web's embedView), each place with messages of
// its own, in Chromium, Firefox and WebKit, on a static site and both hosts of dang
// serve. Run with playwright installed and dang on PATH.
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

// Same name and shape as the library's, even implementing its payload
// interface. Neither host should treat this as a Web embedding.
const mine = String.raw`import HTML
import Web

type Embedded[m] implements View[m] & EmbeddedContent[m] {
  inside: {{view: View[m]!}}!
  render: String! { "<u class=\"own\">own</u>" }
  map[b](&f(msg: m): b): View[b]! { raise "unexpected map" }
  handlerAt(path: [Int!]!, e: Event!): Handler[m] { raise "unexpected lookup" }
  live(path: [Int!]!, version: String): String! { raise "unexpected live HTML" }
}
`;

const app = `import HTML
import Mine
import Web

union KidMsg {
  Bump { n: Int! }
  Typed { value: String! }
  Went { to: String! }
}

type Kid implements Component[KidMsg!] {
  name: String!
  n: Int! = 0
  text: String! = "typed"

  update(msg: KidMsg!): Kid! {
    case (msg) {
      b: Bump! => {
        n += 1
        emit saveItem(name, toString(n)).discard
      }
      t: Typed! => { text = t.value }
      w: Went! => null
    }
    self
  }

  view: View[KidMsg!]! {
    li(key: name, class: "kid") {[
      button("bump", class: "bump", onClick: Bump(n)),
      button("none", class: "none"),
      Mine.Embedded({{view: button("not shown", onClick: Bump(n))}}),
      Web.Embedded,
      input(class: "field", value: text, onInput: { v => Typed(v) }),
      Element(
        "div",
        attrs: [Attr("class", "keys"), Attr("tabindex", "0")],
        on: [Handler("keydown", key: "ArrowLeft") { e => Went("left") }, Handler("keydown", key: "Escape") { e => Went("out") }],
        children: Int.range(0, 3).map { i => button("row " + toString(i), class: "row", onClick: Went(toString(i))) },
      ),
    ]}
  }
}

union Msg {
  Left { by: Int!; msg: KidMsg! }
  Right { by: Int!; msg: KidMsg! }
  By { by: Int! }
  Turn
}

let row(id: String!, n: Int!): View[KidMsg!]! {
  li(key: id, id: id) {[button(toString(n), onClick: Went(id))]}
}

type Row implements Component[KidMsg!] {
  id: String!
  n: Int!
  update(msg: KidMsg!): Row! { self }
  view: View[KidMsg!]! { row(id, n) }
}

type App implements Component[Msg!] {
  kid: Kid! = Kid("same")
  by: Int! = 1
  turned: Boolean! = false
  log: [String!]! = []

  update(msg: Msg!): App! {
    case (msg) {
      l: Left! => {
        log += ["left \${l.by} \${said(l.msg)}"]
        let by = l.by
        kid = kid.update(l.msg) handle { c: Cmd! => emit c.map { m => Left(by, m) } }
      }
      r: Right! => {
        log += ["right \${r.by} \${said(r.msg)}"]
        let by = r.by
        kid = kid.update(r.msg) handle { c: Cmd! => emit c.map { m => Right(by, m) } }
      }
      b: By! => { by = b.by }
      t: Turn! => { turned = !turned }
    }
    self
  }

  view: View[Msg!]! {
    let n = by
    let left: View[Msg!]! = ul(key: "left", id: "left") {[embedView(kid) { m => Left(n, m) }]}
    let right: View[Msg!]! = ul(key: "right", id: "right") {[embedView(kid) { m => Right(n, m) }]}
    let rows: [View[Msg!]!]! = [
      embedView(Row("a", kid.n)) { m => Left(n, m) },
      embedView(Row("b", kid.n)) { m => Right(n, m) },
    ]
    main {[
      Element("x-mark", attrs: [Attr("n", if (turned) { "turned" } else { "" })]),
      button("by", id: "by", onClick: By(by + 1)),
      button("turn", id: "turn", onClick: Turn),
      section { if (turned) { [right, left] } else { [left, right] } },
      output(log.join(", "), id: "log"),
      ul(id: "rows") { [li("head")] + (if (turned) { rows.reverse } else { rows }) },
    ]}
  }
}

let said(m: KidMsg!): String! {
  case (m) {
    b: Bump! => "bump \${b.n}"
    t: Typed! => "typed \${t.value}"
    w: Went! => "went \${w.to}"
  }
}

type At { msg: Msg! }

type Screen implements Component[At!] {
  child: App! = App
  update(msg: At!): Screen! {
    child = child.update(msg.msg) handle { c: Cmd! => emit c.map { m => At(m) } }
    self
  }
  view: View[At!]! { embedView(child) { m => At(m) } }
}

let app = start(Screen)
`;

// A separate build: the list pattern requires recorded types, so it can't
// share the app above's plans. One value can render differently depending
// on which View[m] it is read through.
const typed = `import HTML
import Web

union Msg { A; B }

type Probe[m] implements View[m] {
  value: m
  render: String! {
    case (if (true) { [value] } else { [A] }) {
      xs: [A!]! => "<b>A</b>"
      else => "<b>other</b>"
    }
  }
  map[b](&f(msg: m): b): View[b]! { raw(render) }
}

type Show[m] implements Component[m] {
  shown: View[m]!
  view: View[m]! { shown }
  update(msg: m): Show[m]! { self }
}

let mapped(v: View[Int!]!): View[Msg!]! {
  let cv: ChildView[Int!, Int!]! = ChildView(v) { n => n }
  cv.map { n => A }
}

type Page implements Component[Msg!] {
  nested: Boolean! = false
  invalid: Boolean! = false
  update(msg: Msg!): Page! {
    if (msg == A) { invalid = true } else { nested = !nested }
    self
  }
  view: View[Msg!]! {
    let narrow: Probe[A!]! = Probe(A)
    let wide: View[Msg!]! = narrow
    let child: View[Int!]! = embedView(Show(div { [wide] })) { m => 1 }
    let inner: View[Int!]! = embedView(Show(narrow)) { a => 2 }
    let css = mapped(if (invalid) { span("bad") } else { text("p > i { color: red }") })
    let more = mapped(raw("p > b { color: blue }"))
    let mixed: View[Msg!]! = main {[
      button("toggle", id: "toggle", onClick: B),
      button("invalid", id: "invalid", onClick: A),
      HTML.style { [css] },
      HTML.style { [more] },
      HTML.style { [embedView(Show(css)) { m => m }, embedView(Show(more)) { m => m }] },
      wide,
      embedView(Show(wide)) { m => m },
      embedView(Show(child)) { i => B },
      Element("x-box", children: [embedView(Show(inner)) { i => B }, wide]),
    ]}
    # Force the whole-page HTML fallback too, inside a root embedding.
    if (nested) {
      embedView(Show(Element("x-page", children: [mixed]))) { m => m }
    } else { mixed }
  }
}

let app = start(Page)
`;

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
const serving = [];
async function serve(dir, ...flags) {
  const free = createServer();
  const port = await listen(free);
  await new Promise((resolve) => free.close(resolve));
  const child = spawn("dang", ["serve", "--addr", `127.0.0.1:${port}`, ...flags, dir], { stdio: ["ignore", "pipe", "pipe"] });
  serving.push(child);
  return new Promise((resolve, reject) => {
    for (const out of [child.stdout, child.stderr]) createInterface({ input: out }).on("line", (line) => {
      const at = /serving .* on (http:\S+)/.exec(line);
      if (at) resolve(at[1] + "/");
    });
    child.on("exit", (code) => reject(new Error(`dang serve exited with ${code}`)));
  });
}
const at = {};
before(async () => {
  root = await mkdtemp(join(tmpdir(), "embed-"));
  const dir = join(root, "app");
  await mkdir(dir);
  await mkdir(join(root, "mine"));
  await writeFile(join(root, "mine", "main.dang"), mine);
  await writeFile(join(dir, "dang.toml"), '[imports.Mine]\npath = "../mine"\n');
  await writeFile(join(dir, "main.dang"), app);
  await promisify(execFile)("dang", ["build", "--target", "web", dir, "-o", join(root, "site")]);
  const probe = join(root, "typed");
  await mkdir(probe);
  await writeFile(join(probe, "main.dang"), typed);
  await promisify(execFile)("dang", ["build", "--target", "web", probe, "-o", join(root, "site", "typed")]);
  const site = `http://127.0.0.1:${await listen(files)}/`;
  at.app = { static: site, js: await serve(dir), server: await serve(dir, "--server") };
  at.typed = { static: site + "typed/", js: await serve(probe), server: await serve(probe, "--server") };
});
after(async () => {
  for (const child of serving) child.kill();
  files.closeAllConnections();
  files.close();
  await rm(root, { recursive: true });
});

const inPage = () => {
  window.heard = () => {};
  customElements.define("x-mark", class extends HTMLElement {
    static observedAttributes = ["n"];
    attributeChangedCallback(name, was, is) { if (this.isConnected && was !== is) heard(); }
  });
  window.saved = [];
  const { setItem } = Storage.prototype;
  Storage.prototype.setItem = function (key, value) { saved.push(value); setItem.call(this, key, value); };
};

for (const name of ["chromium", "firefox", "webkit"]) describe(name, () => {
  let browser;
  before(async () => (browser = await playwright[name].launch()));
  after(() => browser?.close());
  for (const mode of ["static", "js", "server"]) describe(mode, () => {
    async function open(t, which = "app") {
      const context = await browser.newContext();
      t.after(() => context.close());
      context.setDefaultTimeout(30_000);
      const page = await context.newPage();
      page.errors = [];
      page.on("pageerror", (err) => page.errors.push(String(err)));
      await page.addInitScript(inPage);
      await page.goto(at[which][mode]);
      await page.locator(which === "app" ? "#by" : "#toggle").waitFor();
      return page;
    }
    const logs = (page, want) => page.waitForFunction((want) => document.getElementById("log").textContent === want, want.join(", "));
    const shows = (page, n) => page.waitForFunction((n) => Number(document.querySelector("#app > *").dataset.version) >= n, n);

    test("custom views render with their enclosing message type", async (t) => {
      const page = await open(t, "typed");
      for (const version of [0, 1, 2]) {
        if (version) await page.click("#toggle");
        await shows(page, version);
        assert.deepEqual(await page.locator("#app b").allTextContents(), ["other", "other", "other", "A", "other"]);
      }
      assert.deepEqual(page.errors, []);
    });

    for (const fallback of [false, true]) {
      test(`style accepts mapped text and raw, not elements (${fallback ? "fallback" : "direct"})`, async (t) => {
        const page = await open(t, "typed");
        const text = "p > i { color: red }";
        const raw = "p > b { color: blue }";
        const styles = [text, raw, text + raw];
        if (fallback) {
          await page.click("#toggle");
          await shows(page, 1);
        } else if (mode !== "server") {
          const html = await page.evaluate(() => Dang.app.html);
          assert.ok(html.includes(styles.map((s) => `<style>${s}</style>`).join("")));
        }
        assert.deepEqual(await page.locator("#app style").allTextContents(), styles);
        assert.deepEqual(page.errors, []);
        const error = mode === "server" ? page.waitForResponse("**/event?*") : page.waitForEvent("pageerror");
        await page.click("#invalid");
        const err = await error;
        assert.match(mode === "server" ? await err.text() : String(err), /<style> holds only text, not elements/);
        assert.deepEqual(await page.locator("#app style").allTextContents(), styles);
      });
    }

    const delayEvents = (page) => page.route("**/event?*", async (route) => {
      await new Promise((resolve) => setTimeout(resolve, 100));
      await route.continue();
    });

    test("each sends its own, to the parent as it is now", async (t) => {
      const page = await open(t);
      await delayEvents(page);
      // A click doesn't wait for the server to show the next version.
      const clicks = ["#left .bump", "#right .bump", "#by", "#left .bump", "#turn", "#left .bump", "#right .row >> nth=2"];
      for (const [i, selector] of clicks.entries()) {
        await page.click(selector);
        await shows(page, i + 1);
      }
      await logs(page, ["left 1 bump 0", "right 1 bump 1", "left 2 bump 2", "left 2 bump 3", "right 2 went 2"]);
      // What it emitted was performed, once each.
      assert.deepEqual(await page.evaluate(() => saved), ["1", "2", "3", "4"]);
      assert.deepEqual(page.errors, []);
    });

    test("only what the parent makes of it changing writes nothing of it, and keys move it whole", async (t) => {
      const page = await open(t);
      await page.evaluate(() => {
        const field = document.querySelector("#right .field");
        field.focus();
        field.setSelectionRange(1, 3);
        window.was = [...document.querySelectorAll("#left *, #right *")];
        window.writes = [];
        new MutationObserver((records) => writes.push(...records.map((r) => r.target.className + " " + r.attributeName))).observe(document.querySelector("section"), { subtree: true, childList: true, attributes: true, characterData: true });
        document.getElementById("by").dispatchEvent(new MouseEvent("click", { bubbles: true }));
      });
      await shows(page, 1);
      const here = () => page.evaluate(() => {
        const field = document.querySelector("#right .field");
        return [document.activeElement === field, field.selectionStart, field.selectionEnd, [...document.querySelectorAll("#left *, #right *")].filter((n) => !was.includes(n)).length];
      });
      assert.deepEqual(await page.evaluate(() => writes), []);
      assert.deepEqual(await here(), [true, 1, 3, 0]);
      await page.evaluate(() => document.getElementById("turn").dispatchEvent(new MouseEvent("click", { bubbles: true })));
      await shows(page, 2);
      assert.deepEqual(await page.evaluate(() => [...document.querySelectorAll("section > *")].map((n) => n.id)), ["right", "left"]);
      assert.deepEqual(await here(), [true, 1, 3, 0]);
      await page.keyboard.type("X");
      await logs(page, ["right 2 typed tXed"]);
      assert.equal(await page.inputValue("#left .field"), "tXed");
      assert.deepEqual(page.errors, []);
    });

    test("the embedded rows keep their keys and update by plan", async (t) => {
      const page = await open(t);
      await page.evaluate((server) => {
        window.first = document.getElementById("a");
        if (server) return;
        const plan = Dang.row("a", 0).$plan;
        const { make } = plan;
        window.made = 0;
        plan.make = (slots) => (made++, make(slots));
      }, mode === "server");
      await page.click("#by");
      await shows(page, 1);
      await page.click("#left .bump");
      await shows(page, 2);
      assert.equal(await page.textContent("#a button"), "1");
      if (mode !== "server") assert.equal(await page.evaluate(() => made), 0);
      await page.click("#turn");
      await shows(page, 3);
      assert.ok(await page.evaluate(() => document.querySelector("#rows > :last-child") === first));
      await page.click("#a button");
      await logs(page, ["left 2 bump 0", "left 2 went a"]);
      assert.deepEqual(page.errors, []);
    });

    test("keys are the child's to take, and what nothing takes sends nothing", async (t) => {
      const page = await open(t);
      assert.deepEqual(await page.locator(".own").allTextContents(), ["own", "own"]);
      await page.click("#left .none");
      await page.focus("#right .keys");
      for (const key of ["a", "ArrowLeft", "ArrowRight", "Escape"]) await page.keyboard.press(key);
      await page.click("#left .none");
      await logs(page, ["right 1 went left", "right 1 went out"]);
      assert.equal(await page.evaluate(() => Number(document.querySelector("#app > *").dataset.version)), 2);
      assert.deepEqual(page.errors, []);
    });

    test("an event of an earlier view is what it was there", async (t) => {
      const page = await open(t);
      await delayEvents(page);
      await page.evaluate(() => {
        const click = (el) => el.dispatchEvent(new MouseEvent("click", { bubbles: true }));
        // In the page a view is shown at once: these are made while the next one is.
        window.heard = () => { heard = () => {}; click(document.querySelector("#left .bump")); click(document.querySelector("#right .bump")); };
        click(document.getElementById("turn"));
      });
      await logs(page, ["left 1 bump 0", "right 1 bump 0"]);
      // A server hears of these after it made two views that the page has yet to show.
      await page.evaluate(() => {
        const click = (sel) => document.querySelector(sel).dispatchEvent(new MouseEvent("click", { bubbles: true }));
        click("#by"); click("#turn"); click("#left .bump"); click("#right .bump");
      });
      const by = mode === "server" ? 1 : 2;
      const seen = mode === "server" ? [2, 2] : [2, 3];
      await logs(page, ["left 1 bump 0", "right 1 bump 0", `left ${by} bump ${seen[0]}`, `right ${by} bump ${seen[1]}`]);
      await page.click("#left .bump");
      await logs(page, ["left 1 bump 0", "right 1 bump 0", `left ${by} bump ${seen[0]}`, `right ${by} bump ${seen[1]}`, "left 2 bump 4"]);
      assert.deepEqual(await page.evaluate(() => saved), ["1", "2", "3", "4", "5"]);
      assert.deepEqual(page.errors, []);
    });
  });
});
