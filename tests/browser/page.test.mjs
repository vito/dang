// Tests of the libraries for addresses, focus and measurements (demos/page,
// demos/history and demos/layout) and the apps using them (demos/web/logbook and
// demos/web/steps), in Chromium, Firefox and WebKit, as `dang` builds and serves
// them: a static site below a path, and dang serve in either mode, each with a
// service on its origin that answers when a test says so. Run with playwright
// installed and dang built:
//
//   DANG=bin/dang node --test tests/browser/page.test.mjs
//
// The Dagger check test.page does. BROWSERS and MODES pick some of them.

import assert from "node:assert/strict";
import { execFile, spawn } from "node:child_process";
import { mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { createServer } from "node:http";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { createInterface } from "node:readline";
import { after, before, describe, test } from "node:test";
import { promisify } from "node:util";
import * as playwright from "playwright";

const DANG = process.env.DANG || "dang";
const DEMOS = resolve(process.env.DEMOS || "demos");
const TIMEOUT = Number(process.env.TIMEOUT ?? 30_000);
const BROWSERS = (process.env.BROWSERS ?? "chromium,firefox,webkit").split(",");
const MODES = (process.env.MODES ?? "static,js,server").split(",");
const { site } = await import(join(DEMOS, "web/sightings/service.mjs"));

// ── the hosts ───────────────────────────────────────────────────────────

const listen = (server) => new Promise((resolve) => server.listen(0, "127.0.0.1", () => resolve(`http://127.0.0.1:${server.address().port}`)));
const serving = [];
const servers = [];

// serve runs dang serve for app on a port that was free, returning where once it
// listens.
async function serve(app, ...flags) {
  const free = createServer();
  const { host } = new URL(await listen(free));
  await new Promise((resolve) => free.close(resolve));
  const child = spawn(DANG, ["serve", "--addr", host, ...flags, app], { stdio: ["ignore", "pipe", "pipe"] });
  serving.push(child);
  let said = "";
  return new Promise((resolve, reject) => {
    for (const out of [child.stdout, child.stderr]) {
      createInterface({ input: out }).on("line", (line) => {
        said += line + "\n";
        const at = /serving .* on (http:\S+)/.exec(line);
        if (at) resolve(at[1]);
      });
    }
    child.on("error", reject);
    child.on("exit", (code) => reject(new Error(`dang serve exited with ${code}:\n${said}`)));
  });
}

// The rows there are, of different heights.
const PLACES = ["pond", "wood", "marsh"];
const ROWS = Array.from({ length: 250 }, (_, i) => ({ id: `b${i}`, species: `Bird ${(i * 389) % 250} ${"of a feather ".repeat((i * 7) % 12)}`.trim(), place: PLACES[i % 3] }));

// host is an origin serving what app does, a page with nothing on it at
// /elsewhere, and the rows, at once unless held is set. Then each request waits in
// asked, for the test to answer it or have it fail.
async function host(app) {
  const it = { held: false, rows: ROWS, asked: [], reads: 0, slow: 0 };
  it.reset = () => Object.assign(it, { held: false, rows: ROWS, asked: [], reads: 0, slow: 0 });
  const server = createServer(async (req, res) => {
    const url = new URL(req.url, "http://site");
    if (url.pathname === "/elsewhere") return res.writeHead(200, { "Content-Type": "text/html" }).end("<!DOCTYPE html><title>elsewhere</title><h1>elsewhere</h1>");
    if (url.pathname !== "/api/sightings") {
      // The app's own posts, as slow as a connection may be.
      if (req.method === "POST" && it.slow) await new Promise((resolve) => setTimeout(resolve, it.slow));
      return app(req, res);
    }
    it.reads++;
    const places = (it.places = url.searchParams.getAll("place"));
    const one = {
      places,
      answer: (rows = it.rows) =>
        res
          .writeHead(200, { "Content-Type": "application/json" })
          .end(JSON.stringify({ sightings: rows.filter((r) => !places.length || places.includes(r.place)), warnings: [] })),
      fail: () => res.writeHead(503).end(),
    };
    if (it.held) it.asked.push(one);
    else one.answer();
  });
  servers.push(server);
  it.url = await listen(server);
  return it;
}

// nav pushes addresses, and shows the one it is at, those it heard of, and those
// it answered. It fails on one with "bad" in it. Its follower can be taken away.
// ping lets a test know that what came before was handled.
const nav = {
  "dang.toml": `dang = "2.5"\n[imports.History]\npath = "${DEMOS}/history"\n`,
  "main.dang": `import HTML
import History
import Web

type Start {}
type Go { to: String! }
type Swap { to: String! }
type Went { address: Address! }
type Moved { address: Address! }
type Failed { why: String! }
type Toggle {}
type Ping {}
union Msg = Start | Go | Swap | Went | Moved | Failed | Toggle | Ping

type App implements Component[Msg!] {
  address: Address = null
  went: Int! = 0
  heard: [String!]! = []
  why: String! = ""
  following: Boolean! = true
  pings: Int! = 0

  update(msg: Msg!): App! {
    case (msg) {
      s: Start! => { emit History.begin }
      g: Go! => { emit History.push(g.to).attempt(onSuccess: Went, onError: { e => Failed(e.message) }) }
      s: Swap! => { emit History.replace(s.to).attempt(onSuccess: Went, onError: { e => Failed(e.message) }) }
      w: Went! => {
        address = w.address
        went += 1
      }
      m: Moved! => {
        if (m.address.text.contains("bad")) { raise "no view of \${m.address.text}" }
        address = m.address
        heard += [m.address.text]
      }
      f: Failed! => { why = f.why }
      t: Toggle! => { following = !following }
      p: Ping! => { pings += 1 }
    }
    self
  }

  view: View[Msg!]! {
    section {[
      if (following) { History.follow(address) { a => Moved(a) } } else { text("") },
      output(address.text ?? "nowhere", id: "at"),
      output(toString(went), id: "went"),
      output(JSON.encode(heard), id: "heard"),
      output(why, id: "why"),
      output(toString(pings), id: "pings"),
      input(id: "go", value: "", onInput: Go),
      input(id: "swap", value: "", onInput: Swap),
      button("ping", id: "ping", onClick: Ping),
      button("toggle", id: "toggle", onClick: Toggle),
      a("three", id: "link", href: "#three"),
      a("away", id: "away", href: "/elsewhere"),
    ]}
  }
}

let app = start(App, init: Start)
`,
};

// layout asks for what the selector typed names, and logs each answer with whether
// the app had moved on by then. grow and drop add and remove what is measured;
// race has it removed between two of the steps it takes.
const layout = {
  "dang.toml": `dang = "2.5"\n[imports.Layout]\npath = "${DEMOS}/layout"\n`,
  "main.dang": `import HTML
import Layout
import Web

type Named { selector: String! }
type Measure {}
type Reveal {}
type Focus {}
type Window {}
type Grow {}
type Drop {}
type Race {}
type Said { n: Int!; what: String! }
type Failed { n: Int!; name: String! }
union Msg = Named | Measure | Reveal | Focus | Window | Grow | Drop | Race | Said | Failed

type App implements Component[Msg!] {
  selector: String! = "#box"
  box: Boolean! = false
  n: Int! = 0
  log: [String!]! = []

  update(msg: Msg!): App! emits Cmd[Msg!]! {
    case (msg) {
      s: Named! => { selector = s.selector }
      m: Measure! => return ask(Layout.measure(selector).map { b => size(b) })
      r: Reveal! => return ask(Layout.bringIntoView(selector).map { b => size(b) })
      f: Focus! => return ask(Layout.focusOn(selector))
      w: Window! => return ask(Layout.viewport.map { v => "\${v.width} by \${v.height}, at \${v.scrollY}" })
      g: Grow! => {
        box = true
        return ask(Layout.measure("#box").map { b => size(b) })
      }
      d: Drop! => {
        box = false
        n += 1
      }
      r: Race! => {
        box = true
        emit Layout.viewport.attempt(onSuccess: { v => Drop }, onError: { e => Drop })
        return ask(Layout.viewport.andThen { v => Layout.measure("#box") }.map { b => size(b) })
      }
      s: Said! => { log += [if (s.n == n) { s.what } else { "late: \${s.what}" }] }
      f: Failed! => { log += [if (f.n == n) { f.name } else { "late: \${f.name}" }] }
    }
    self
  }

  let ask(cmd: Task[String!]!): App! emits Cmd[Msg!]! {
    n += 1
    let m = n
    emit cmd.map { what => Said(m, what) }.attempt(onSuccess: { value => value }, onError: { e =>
      case (e) {
        h: HostError! => Failed(m, h.name)
        else => Failed(m, e.message)
      }
    })
    self
  }

  view: View[Msg!]! {
    div {[
      output(JSON.encode(log), id: "log"),
      input(id: "selector", value: selector, onInput: Named),
      button("measure", id: "measure", onClick: Measure),
      button("reveal", id: "reveal", onClick: Reveal),
      button("focus", id: "focus", onClick: Focus),
      button("window", id: "window", onClick: Window),
      button("grow", id: "grow", onClick: Grow),
      button("drop", id: "drop", onClick: Drop),
      button("race", id: "race", onClick: Race),
      button("off", id: "off", disabled: true),
      button("away", id: "away", style: "display: none"),
      p("words", id: "words"),
      if (box) { div(id: "box", style: "width: 120px; height: 30px") {[]} } else { text("") },
      div(style: "height: 3000px") {[]},
      p("far", id: "far", style: "width: 50px; height: 20px; margin: 0"),
    ]}
  }
}

let size(b: Bounds!): String! { "\${b.width} by \${b.height}" }

let app = start(App)
`,
};

const at = {};
let root;
before(async () => {
  root = await mkdtemp(join(tmpdir(), "page-"));
  // An app's hosts: at.logbook.static and so on.
  const all = async (name, app) => {
    at[name] = {};
    const starts = {
      static: async () => {
        await promisify(execFile)(DANG, ["build", "--target", "web", app, "-o", join(root, name, "some/path/app")]);
        return [site(join(root, name)), "/some/path/app/"];
      },
      js: async () => [site(await serve(app)), "/"],
      server: async () => [site(await serve(app, "--server")), "/"],
    };
    for (const mode of MODES) {
      const [from, path] = await starts[mode]();
      const it = await host(from);
      at[name][mode] = Object.assign(it, { page: it.url + path });
    }
  };
  const write = async (name, files) => {
    const dir = join(root, `${name}-src`);
    await mkdir(dir);
    for (const [file, text] of Object.entries(files)) await writeFile(join(dir, file), text);
    return dir;
  };
  await all("nav", await write("nav", nav));
  await all("layout", await write("layout", layout));
  await all("steps", join(DEMOS, "web/steps"));
  await all("logbook", join(DEMOS, "web/logbook"));
});
after(async () => {
  for (const child of serving) child.kill();
  for (const server of servers) {
    server.closeAllConnections();
    server.close();
  }
  if (root) await rm(root, { recursive: true });
});

// ── what a test does with a page ────────────────────────────────────────

// inPage counts the window's listeners by their type, those a library adds: the
// client has none there.
const inPage = () => {
  window.listening = {};
  const { addEventListener: add, removeEventListener: remove } = EventTarget.prototype;
  const on = new Set();
  const count = (type) => (window.listening[type] = [...on].filter((l) => l.type === type).length);
  const find = (type, fn) => [...on].find((l) => l.type === type && l.fn === fn);
  EventTarget.prototype.addEventListener = function (type, fn, options) {
    if ((this ?? window) !== window) return add.call(this, type, fn, options);
    if (!find(type, fn)) on.add({ type, fn });
    count(type);
    add.call(window, type, fn, options);
    if (options?.once) add.call(window, type, () => (on.delete(find(type, fn)), count(type)), { once: true });
  };
  EventTarget.prototype.removeEventListener = function (type, fn, options) {
    if ((this ?? window) === window) {
      on.delete(find(type, fn));
      count(type);
    }
    remove.call(this ?? window, type, fn, options);
  };
};

const text = (page, id) => page.locator(`#${id}`).textContent();
const says = (page, id, what) => page.waitForFunction(([id, what]) => document.getElementById(id)?.textContent === what, [id, what]);
const frames = (page, n = 3) =>
  page.evaluate(async (n) => {
    for (; n; n--) await new Promise((resolve) => requestAnimationFrame(resolve));
  }, n);

for (const name of BROWSERS) {
  describe(name, () => {
    let browser;
    before(async () => (browser = await playwright[name].launch()));
    after(() => browser?.close());

    // open opens the app at it, at an address of it, closing it when the test
    // ends. page.errors are what it reported, but for the requests that fail, as
    // those cut off by leaving do: WebKit says access control did it.
    async function open(t, it, address = "", { held = false, rows = ROWS, ...options } = {}) {
      it.reset();
      Object.assign(it, { held, rows });
      const context = await browser.newContext(options);
      t.after(() => context.close());
      context.setDefaultTimeout(TIMEOUT);
      const page = await context.newPage();
      page.errors = [];
      const report = (what, from = "") => /favicon|Failed to load resource|due to access control checks/.test(from + what) || page.errors.push(what);
      page.on("pageerror", (err) => report(String(err)));
      page.on("console", (m) => m.type() === "error" && report(m.text(), m.location().url));
      await page.addInitScript(inPage);
      await page.goto(it.page + address);
      return page;
    }

    for (const mode of MODES) {
      describe(`history, ${mode}`, () => {
        const start = async (t, address = "") => {
          const page = await open(t, at.nav[mode], address);
          await says(page, "at", address);
          return page;
        };
        const go = async (page, to) => {
          const n = Number(await text(page, "went"));
          await page.fill("#go", to);
          await says(page, "went", String(n + 1));
        };
        // What came before a ping was handled by the time it shows, and what that
        // made the page do by the time the next does.
        const settle = async (page) => {
          for (let i = 0; i < 3; i++) {
            const n = Number(await text(page, "pings"));
            await page.click("#ping");
            await says(page, "pings", String(n + 1));
          }
        };
        const heard = async (page) => JSON.parse(await text(page, "heard"));
        const ends = async (page, address) => {
          await settle(page);
          assert.deepEqual(await page.evaluate(() => [location.search + location.hash, document.getElementById("at").textContent, listening.popstate]), [address, address, 1]);
        };
        // n steps, each asked for as the one before is heard of: as quick as the
        // browser takes them.
        const quickly = (page, n, by = -1) =>
          page.evaluate(
            ([n, by]) =>
              new Promise((resolve) => {
                window.onpopstate = () => {
                  if (n--) return history.go(by);
                  window.onpopstate = null;
                  resolve();
                };
                window.onpopstate();
              }),
            [n, by],
          );

        test("Back and Forward, one at a time", async (t) => {
          const page = await start(t);
          for (const to of ["?n=1", "?n=2#two"]) await go(page, to);
          const length = await page.evaluate(() => history.length);
          for (let i = 0; i < 3; i++) {
            await page.goBack();
            await says(page, "at", "?n=1");
            await page.goBack();
            await says(page, "at", "");
            await page.goForward();
            await says(page, "at", "?n=1");
            await page.goForward();
            await says(page, "at", "?n=2#two");
          }
          await ends(page, "?n=2#two");
          assert.equal(await page.evaluate(() => history.length), length);
          assert.deepEqual(page.errors, []);
        });

        for (const slow of mode === "server" ? [0, 100] : [0]) {
          test(`two, four and more quick steps are each heard, in order${slow ? ", behind a slow connection" : ""}`, async (t) => {
            const page = await start(t);
            for (const to of ["?n=1", "?n=2", "?#three", "?n=4"]) await go(page, to);
            at.nav[mode].slow = slow;
            const first = (await heard(page)).length;
            await quickly(page, 2);
            await ends(page, "?n=2");
            await quickly(page, 2, 1);
            await quickly(page, 4);
            await ends(page, "");
            assert.deepEqual((await heard(page)).slice(first), ["#three", "?n=2", "#three", "?n=4", "#three", "?n=2", "?n=1", ""]);
            assert.deepEqual(page.errors, []);
          });
        }

        test("goes on after an address the app fails on", async (t) => {
          const page = await start(t);
          await go(page, "#one");
          await go(page, "#bad");
          await go(page, "#two");
          await quickly(page, 1);
          await settle(page);
          assert.equal(await text(page, "at"), "#two");
          await quickly(page, 1);
          await ends(page, "#one");
          await quickly(page, 2, 1);
          await ends(page, "#two");
          assert.ok(page.errors.length && page.errors.every((e) => /no view of|500/.test(e)), page.errors.join("\n"));
        });

        // More views than the server keeps, so that the page it gets back, the
        // first there was, is one whose events the app no longer takes.
        for (const [what, views] of [["", 0], [", long after", 25]]) {
          for (const kind of ["#", "?"]) {
            test(`left for another page and returned to at ${kind}one${what}, then Back`, async (t) => {
              const page = await start(t);
              await go(page, `${kind}one`);
              await go(page, `${kind}two`);
              for (let i = 0; i < views; i++) {
                await page.click("#ping");
                await says(page, "pings", String(i + 1));
              }
              await page.goBack();
              await says(page, "at", `${kind}one`);
              await page.click("#away");
              await page.waitForURL("**/elsewhere");
              // At once, before the page can have said anything.
              await page.goBack({ waitUntil: "commit" });
              // With --server, it may first show its first view again.
              await says(page, "at", `${kind}one`);
              await ends(page, `${kind}one`);
              await quickly(page, 1);
              await ends(page, "");
              // What was after it went as the link was followed.
              await quickly(page, 1, 1);
              await ends(page, `${kind}one`);
              assert.deepEqual(page.errors, []);
            });
          }
        }

        test("follows links to fragments, and hears each entry of one address", async (t) => {
          const page = await start(t);
          await page.click("#link");
          await says(page, "at", "#three");
          await go(page, "?n=1");
          await go(page, "?n=1");
          const first = (await heard(page)).length;
          await quickly(page, 3);
          await ends(page, "");
          assert.deepEqual((await heard(page)).slice(first), ["?n=1", "#three", ""]);
          assert.deepEqual(page.errors, []);
        });

        test("listens while it is on the page, and no longer", async (t) => {
          const page = await start(t);
          await go(page, "#one");
          await go(page, "#two");
          for (let i = 0; i < 3; i++) {
            await page.click("#toggle");
            await page.waitForFunction(() => !document.querySelector("dang-address"));
            assert.equal(await page.evaluate(() => listening.popstate), 0);
            const before = await heard(page);
            await quickly(page, 1, i % 2 ? 1 : -1);
            await settle(page);
            assert.deepEqual(await heard(page), before);
            // Back in the view, it finds that the page is elsewhere.
            await page.click("#toggle");
            await ends(page, i % 2 ? "#two" : "#one");
          }
          assert.deepEqual(page.errors, []);
        });

        test("changes the query and the fragment, and nothing else", async (t) => {
          const page = await start(t, "?a=1#b");
          await page.evaluate(() => history.replaceState({ theirs: 1 }, ""));
          const [length, path] = await page.evaluate(() => [history.length, location.pathname]);
          await page.fill("#swap", "?q=a%26b+c&q=%zz");
          await says(page, "at", "?q=a%26b+c&q=%zz");
          assert.deepEqual(await page.evaluate(() => [history.length, history.state]), [length, { theirs: 1 }]);
          for (const to of ["/elsewhere", "//example.com/", "https://example.com/?a", "./other", "javascript:alert(1)", "http://["]) {
            for (const id of ["go", "swap"]) {
              await page.fill(`#${id}`, to);
              await page.waitForFunction((to) => document.getElementById("why").textContent.startsWith(`${to} isn't an address of this page`), to);
            }
          }
          await ends(page, "?q=a%26b+c&q=%zz");
          assert.deepEqual(await page.evaluate(() => [history.length, location.pathname]), [length, path]);
          await page.fill("#go", "?");
          await ends(page, "");
          assert.deepEqual(page.errors, []);
        });
      });

      test(`steps, ${mode}`, async (t) => {
        const it = at.steps[mode];
        const page = await open(t, it);
        const step = async (n, address) => {
          await says(page, "step", n ? `Step ${n}` : "There is no such step");
          assert.equal(page.url(), it.page + address);
        };
        await step(1, "");
        await page.getByLabel("Notes").fill("an owl");
        for (const n of [2, 3]) {
          await page.getByRole("button", { name: "Next" }).click();
          await step(n, `?step=${n}`);
          await page.waitForFunction(() => document.activeElement.id === "step");
        }
        await page.goBack();
        await step(2, "?step=2");
        await page.goBack();
        await step(1, "");
        await page.goForward();
        await step(2, "?step=2");
        assert.equal(await page.getByLabel("Notes").inputValue(), "an owl");
        await page.goto(`${it.page}?step=4`);
        await step(4, "?step=4");
        await page.getByRole("button", { name: "Start over" }).click();
        await step(1, "");
        for (const odd of ["?step=5", "?step=x", "?step=0"]) {
          await page.goto(it.page + odd);
          await step(0, odd);
        }
        // Two clicks are two steps, and two to go back, also when the second comes
        // before the page has answered the first.
        for (const slow of mode === "server" ? [0, 100] : [0]) {
          it.slow = slow;
          await page.goto(it.page);
          await step(1, "");
          await page.getByRole("button", { name: "Next" }).dblclick();
          await step(3, "?step=3");
          for (const [n, address] of [[2, "?step=2"], [1, ""]]) {
            await page.goBack();
            await step(n, address);
          }
        }
        assert.deepEqual(page.errors, []);
      });

      test(`layout, ${mode}`, async (t) => {
        const it = at.layout[mode];
        const page = await open(t, it, "", { viewport: { width: 640, height: 400 } });
        const log = async (n) => {
          await page.waitForFunction((n) => JSON.parse(document.getElementById("log").textContent).length >= n, n);
          return JSON.parse(await text(page, "log"));
        };
        let n = 0;
        const answers = async (id, selector) => {
          if (selector) await page.fill("#selector", selector);
          await page.click(`#${id}`);
          return (await log(++n)).at(-1);
        };
        // What isn't there, isn't something else, and what can't be focused isn't.
        assert.equal(await answers("measure", "#box"), "NotFoundError");
        assert.equal(await answers("reveal", "#box"), "NotFoundError");
        assert.equal(await answers("focus", "#box"), "NotFoundError");
        for (const id of ["off", "away", "words"]) assert.equal(await answers("focus", `#${id}`), "NotFocusableError");
        assert.equal(await answers("measure", "#away"), "0.0 by 0.0");
        assert.equal(await answers("focus", "#drop"), "#drop");
        assert.equal(await page.evaluate(() => document.activeElement.id), "drop");
        // Added by the very message that asks for its size.
        assert.equal(await answers("grow"), "120.0 by 30.0");
        await page.click("#drop");
        assert.equal(await answers("race"), "late: NotFoundError");
        // Removed at once. With the app in the page, each is answered before the
        // next click is handled; over a connection, after it.
        it.slow = mode === "server" ? 50 : 0;
        await page.evaluate(() => {
          for (let i = 0; i < 5; i++) for (const id of ["grow", "drop"]) document.getElementById(id).click();
        });
        n += 5;
        for (const said of (await log(n)).slice(-5)) assert.match(said, mode === "server" ? /^late: / : /^120/);
        it.slow = 0;
        assert.equal(await answers("measure", "#box"), "NotFoundError");
        // The window as it is, not as it was.
        const window = /^(\d+)\.0 by (\d+)\.0, at (\d+)\.\d+$/;
        const [, width, height, y] = window.exec(await answers("window"));
        assert.ok(width > 600 && width <= 640 && height === "400" && y === "0", `${width} by ${height}, at ${y}`);
        await page.setViewportSize({ width: 500, height: 300 });
        assert.equal(await answers("reveal", "#far"), "50.0 by 20.0");
        assert.ok(await page.evaluate(() => document.getElementById("far").getBoundingClientRect().bottom <= innerHeight + 1));
        await page.evaluate(() => document.getElementById("window").click());
        const now = window.exec((await log(++n)).at(-1));
        assert.ok(now[1] <= 500 && now[2] === "300" && now[3] > 2500, now[0]);
        assert.deepEqual(page.errors, []);
      });

      describe(`logbook, ${mode}`, () => {
        let it;
        before(() => (it = at.logbook[mode]));
        // With queued server events the view that finally renders can have
        // closed the menu already. Every discarded focus on a missing item
        // should then report exactly once, not dispatch another message.
        const trackFocus = (page) => {
          const missing = new Set();
          if (mode === "server") page.on("request", (r) => {
            const url = new URL(r.url());
            if (url.pathname !== "/answer") return;
            const { id, result } = r.postDataJSON();
            const error = JSON.parse(result)?.error;
            if (error?.name === "NotFoundError" && /^nothing matches #sort-(recorded|species|place)$/.test(error.message)) {
              missing.add(`${url.searchParams.get("visitor")}:${id}`);
            }
          });
          return async () => {
            for (const end = Date.now() + TIMEOUT; page.errors.length < missing.size && Date.now() < end;) await frames(page);
            assert.deepEqual(page.errors, Array(missing.size).fill("discarded task failed: js:Layout/layout.mjs.focusOn"));
          };
        };
        const listed = (page) => page.locator("#list li").first().waitFor();
        const start = async (t, address = "", options) => {
          const page = await open(t, it, address, options);
          await listed(page);
          return page;
        };
        // asked is the next request for rows, which a test holds.
        const asked = async () => {
          for (const end = Date.now() + TIMEOUT; !it.asked.length; ) {
            if (Date.now() > end) throw new Error("no rows were asked for");
            await new Promise((resolve) => setTimeout(resolve, 10));
          }
          return it.asked.shift();
        };
        const top = (page, id) => page.evaluate((id) => document.getElementById(id).getBoundingClientRect().top, id);
        const scrollY = (page) => page.evaluate(() => window.scrollY);
        const near = (a, b, what) => assert.ok(Math.abs(a - b) <= 1, `${what ?? "position"}: ${a}, not ${b}`);
        const ids = (page) => page.evaluate(() => [...document.querySelectorAll("#list li")].map((el) => el.id));

        // ── links and forms ──

        test("searches with a form, whose address finds the same again", async (t) => {
          const page = await start(t);
          await page.fill("[name=place]", "pond");
          await page.press("[name=place]", "Enter");
          await page.waitForURL("**/?place=pond&sort=recorded");
          await says(page, "shown", "Birds seen at pond, as recorded");
          await listed(page);
          assert.deepEqual(it.places, ["pond"]);
          // Odd names go there and back, also to a new visitor with the address.
          const odd = "a&b=c + é/#?%zz";
          await page.fill("[name=place]", odd);
          await page.getByRole("button", { name: "Look", exact: true }).click();
          await says(page, "shown", `Birds seen at ${odd}, as recorded`);
          const url = page.url();
          const other = await open(t, it, url.slice(it.page.length));
          await says(other, "shown", `Birds seen at ${odd}, as recorded`);
          assert.equal(await other.inputValue("[name=place]"), odd);
          assert.deepEqual(it.places, [odd]);
          await page.goBack();
          await says(page, "shown", "Birds seen at pond, as recorded");
          await page.goForward();
          await says(page, "shown", `Birds seen at ${odd}, as recorded`);
          // What the address doesn't say, or says wrong.
          const wrong = await start(t, "?sort=nope&place=wood&place=pond&place");
          await says(wrong, "shown", "Birds seen at wood, as recorded");
          for (const p of [page, other, wrong]) assert.deepEqual(p.errors, []);
        });

        test("leaves the ways to open a link to the browser", async (t) => {
          const page = await start(t);
          const link = page.locator("#sighting-b1 a").nth(1);
          const url = page.url();
          for (const how of [{ modifiers: ["ControlOrMeta"] }, { button: "middle" }]) {
            const opened = page.context().waitForEvent("page");
            await link.click(how);
            const tab = await opened;
            await tab.waitForURL("**/?place=wood&sort=recorded");
            await says(tab, "shown", "Birds seen at wood, as recorded");
            await tab.close();
            assert.equal(page.url(), url);
          }
          await link.click();
          await says(page, "shown", "Birds seen at wood, as recorded");
          await page.route("https://example.com/**", (route) => route.fulfill({ contentType: "text/html", body: "<h1>theirs</h1>" }));
          await page.click("text=Look it up");
          await page.waitForURL("https://example.com/birds");
          assert.deepEqual(page.errors, []);
        });

        test("goes to a row and back without loading anything", async (t) => {
          const page = await start(t);
          await page.evaluate(() => (window.same = true));
          await frames(page);
          const sent = [];
          // With --server, the page posts where it is.
          page.on("request", (r) => (mode === "server" && r.method() === "POST") || sent.push(r.url()));
          // One in sight, or the driver would scroll to it first.
          await page.locator("#sighting-b4 a").first().click();
          await page.waitForURL("**/#sighting-b4");
          await page.waitForFunction(() => document.getElementById("sighting-b4").getBoundingClientRect().top < 60);
          await page.goBack();
          await page.waitForFunction(() => scrollY === 0 && window.same);
          assert.deepEqual(sent, []);
          assert.deepEqual(page.errors, []);
        });

        // ── a fragment for what comes late ──

        // hold opens the app, and has what it asks for wait.
        const hold = async (t, address, options) => [await open(t, it, address, { ...options, held: true }), await asked()];

        test("goes to the row its address names once that is there, once", async (t) => {
          const [page, rows] = await hold(t, "#sighting-b120");
          assert.equal(await page.evaluate(() => listening.scroll), 1);
          rows.answer();
          await listed(page);
          await page.waitForFunction(() => scrollY > 0);
          const y = await top(page, "sighting-b120");
          assert.ok(y >= 0 && y < 60, `the row is at ${y}`);
          assert.equal(await page.evaluate(() => listening.scroll), 0);
          // Not again, as the list changes.
          await page.evaluate(() => scrollTo(0, 0));
          await page.getByRole("button", { name: "Look again" }).click();
          (await asked()).answer();
          await page.waitForFunction(() => !document.querySelector(".state").textContent.includes("Looking"));
          await frames(page);
          near(await scrollY(page), 0);
          assert.equal(await text(page, "notice"), "");
          assert.deepEqual(page.errors, []);
        });

        test("goes to that row also if the order was changed before it came", async (t) => {
          const [page, rows] = await hold(t, "#sighting-b120");
          const checkFocus = trackFocus(page);
          await sort(page).click();
          await page.click("#sort-species");
          await page.waitForURL("**/?sort=species#sighting-b120");
          rows.answer();
          await listed(page);
          await page.waitForFunction(() => scrollY > 0);
          const y = await top(page, "sighting-b120");
          assert.ok(y >= 0 && y < 60, `the row is at ${y}`);
          assert.equal(await text(page, "notice"), "");
          await checkFocus();
        });

        test("says so if the row its address names isn't there", async (t) => {
          const page = await start(t, "?place=wood#sighting-b0");
          await says(page, "notice", "The sighting this address names isn't here.");
          near(await scrollY(page), 0);
          assert.deepEqual(page.errors, []);
        });

        test("finds a row by its name encoded", async (t) => {
          const [page, rows] = await hold(t, `#${encodeURIComponent("sighting-é %41/b")}`);
          rows.answer([...ROWS, { id: "é %41/b", species: "Odd", place: "pond" }]);
          await page.waitForFunction(() => scrollY > 0);
          assert.ok((await page.locator("#list li").last().boundingBox()).y < 720);
          assert.equal(await text(page, "notice"), "");
        });

        test("leaves the visitor who scrolled before the row came", async (t) => {
          const [page, rows] = await hold(t, "#sighting-b120", { viewport: { width: 500, height: 150 } });
          await page.waitForFunction(() => document.getElementById("shown") && document.documentElement.scrollHeight > innerHeight + 40);
          // Until the page has said where it is, a tall one is still to come short.
          await page.waitForFunction(() => document.documentElement.scrollHeight < 5000);
          await page.mouse.move(100, 100);
          await page.mouse.wheel(0, 40);
          await page.waitForFunction(() => scrollY > 0 && listening.scroll === 0);
          await frames(page, 10);
          const y = await scrollY(page);
          rows.answer();
          await listed(page);
          await frames(page, 10);
          near(await scrollY(page), y);
          assert.equal(await text(page, "notice"), "");
        });

        // ── leaving and returning ──

        // deep scrolls the visitor to some way past a row, and is what to find
        // again: the row, and where it is.
        const deep = async (page, id, by = 7) => {
          await page.evaluate(([id, by]) => scrollBy(0, document.getElementById(id).getBoundingClientRect().top + by), [id, by]);
          await frames(page);
          return { id, top: await top(page, id), y: await scrollY(page) };
        };
        const elsewhere = async (page) => {
          await page.goto(`${it.url}/elsewhere`);
          await page.waitForSelector("text=elsewhere");
        };
        // back returns, by go, to a page whose rows are held.
        const back = async (page, go = "goBack") => {
          it.held = true;
          it.asked.length = 0;
          await page[go]({ waitUntil: "load" });
        };
        // shows answers what is asked until the rows are there. With --server, the
        // visitor is one the app knows, whose rows it may have kept.
        const shows = async (page) => {
          it.held = false;
          for (const one of it.asked.splice(0)) one.answer();
          await listed(page);
          await page.waitForFunction(() => !document.querySelector(".state").textContent.includes("Looking"));
          await frames(page);
        };
        const same = async (page, was) => {
          near(await scrollY(page), was.y, "scrolled to");
          near(await top(page, was.id), was.top, was.id);
          assert.equal(await page.evaluate(() => listening.scroll ?? 0), 0);
        };

        // The driver's own reload starts over at the top in some browsers.
        const reload = async (page) => {
          const loaded = page.waitForEvent("load");
          await page.evaluate(() => void setTimeout(() => location.reload()));
          await loaded;
        };

        test("has the order the menu gave it in its address", async (t) => {
          const page = await start(t, "?place=&sort=recorded&x=1");
          const checkFocus = trackFocus(page);
          const length = await page.evaluate(() => history.length);
          await sort(page).click();
          await page.click("#sort-species");
          await page.waitForURL("**/?place=&sort=species&x=1");
          assert.equal(await page.evaluate(() => history.length), length);
          const was = await deep(page, "sighting-b150");
          await elsewhere(page);
          await back(page);
          await shows(page);
          await says(page, "shown", "Birds seen anywhere, by species");
          await same(page, was);
          it.held = false;
          await reload(page);
          await shows(page);
          await says(page, "shown", "Birds seen anywhere, by species");
          await same(page, was);
          // A link to a row adds an entry, which keeps the order it had.
          await page.evaluate(() => scrollTo(0, 0));
          await page.locator("#list li a").first().click();
          await page.waitForURL("**/?place=&sort=species&x=1#sighting-*");
          const { hash } = new URL(page.url());
          await page.evaluate(() => scrollTo(0, 0));
          await sort(page).click();
          await page.click("#sort-place");
          await page.waitForURL(`**/?place=&sort=place&x=1${hash}`);
          await page.goBack();
          await says(page, "shown", "Birds seen anywhere, by species");
          assert.ok(page.url().endsWith("&sort=species&x=1"), page.url());
          await page.goForward();
          await says(page, "shown", "Birds seen anywhere, by place");
          await checkFocus();
        });

        test("left before any rows came, can still get them", async (t) => {
          const [page] = await hold(t, "?place=wood");
          await elsewhere(page);
          await back(page);
          await says(page, "shown", "Birds seen at wood, as recorded");
          it.held = false;
          await page.getByRole("button", { name: "Look again" }).click();
          await listed(page);
          assert.deepEqual(it.places, ["wood"]);
          assert.deepEqual(page.errors, []);
        });

        test("returns to where the visitor was, with the rows still to come", async (t) => {
          const page = await start(t, "?sort=species");
          const was = await deep(page, "sighting-b150");
          await elsewhere(page);
          const length = await page.evaluate(() => history.length);
          for (let i = 0; i < 3; i++) {
            await back(page);
            await page.waitForFunction((y) => Math.abs(scrollY - y) <= 1, was.y);
            if (mode !== "server") {
              assert.equal((await ids(page)).length, 0);
              // What it waits for is in sight there.
              assert.ok((await page.locator(".state").boundingBox()).y < 100);
            }
            await shows(page);
            await same(page, was);
            await page.goForward();
          }
          assert.equal(await page.evaluate(() => history.length), length);
          assert.deepEqual(page.errors, []);
        });

        test("returns to each entry of one address where that was", async (t) => {
          const page = await start(t, "?place=");
          const first = await deep(page, "sighting-b80");
          await elsewhere(page);
          await page.goto(`${it.page}?place=`);
          await listed(page);
          near(await scrollY(page), 0);
          const second = await deep(page, "sighting-b200", 11);
          await elsewhere(page);
          for (const [go, was] of [["goBack", second], ["goBack", null], ["goBack", first], ["goForward", null], ["goForward", second]]) {
            await back(page, go);
            if (!was) continue;
            await shows(page);
            await same(page, was);
          }
          assert.deepEqual(page.errors, []);
        });

        test("keeps the place through a reload, an error and another try", async (t) => {
          const page = await start(t);
          const was = await deep(page, "sighting-b150");
          it.held = true;
          await reload(page);
          (await asked()).fail();
          const said = page.locator(".state", { hasText: "Not listed: the service answered 503" });
          await said.waitFor();
          await page.waitForFunction((y) => Math.abs(scrollY - y) <= 1, was.y);
          const box = await said.boundingBox();
          assert.ok(box.y >= 0 && box.y < 100, `it says so at ${box.y}`);
          // From the keyboard, whose place is kept too.
          const again = page.getByRole("button", { name: "Look again" });
          const focused = () => again.evaluate((el) => el === document.activeElement);
          await again.focus();
          await page.keyboard.press("Enter");
          const rows = await asked();
          await page.locator(".state", { hasText: "Looking" }).waitFor();
          assert.equal(await focused(), true, "while looking");
          rows.answer();
          await shows(page);
          assert.equal(await focused(), true, "with the rows there");
          await same(page, was);
          assert.deepEqual(page.errors, []);
        });

        test("leaves the visitor who scrolls while the rows are to come", async (t) => {
          const page = await start(t);
          const was = await deep(page, "sighting-b150");
          await elsewhere(page);
          await back(page);
          await page.waitForFunction((y) => Math.abs(scrollY - y) <= 1, was.y);
          await page.mouse.move(100, 300);
          await page.mouse.wheel(0, -500);
          await page.waitForFunction((y) => scrollY < y - 400, was.y);
          await frames(page, 15);
          const y = await scrollY(page);
          await shows(page);
          near(await scrollY(page), y);
        });

        test("left again before the rows come, returns to where the visitor was", async (t) => {
          const page = await start(t);
          const was = await deep(page, "sighting-b150");
          await elsewhere(page);
          for (let i = 0; i < 2; i++) {
            await back(page);
            await page.waitForFunction((y) => Math.abs(scrollY - y) <= 1, was.y);
            // Firefox may forget a position it hasn't drawn yet, on any page.
            await frames(page);
            await page.goForward();
          }
          await back(page);
          await shows(page);
          await same(page, was);
          assert.deepEqual(page.errors, []);
        });

        // The drivers turn off the keeping of pages, and only Chromium's can be
        // asked for it back and still follow the page.
        if (name === "chromium") {
          test("a page the browser kept is as it was, and goes on", async (t) => {
            const keeping = await playwright.chromium.launch({ channel: "chromium", ignoreDefaultArgs: ["--disable-back-forward-cache"] });
            t.after(() => keeping.close());
            it.reset();
            const page = await keeping.newPage();
            page.setDefaultTimeout(TIMEOUT);
            await page.addInitScript(() => addEventListener("pageshow", (e) => (window.kept = e.persisted)));
            await page.goto(it.page);
            await listed(page);
            const was = await deep(page, "sighting-b150");
            const reads = it.reads;
            await elsewhere(page);
            // It doesn't load, which the driver would wait for.
            it.held = true;
            await page.goBack({ waitUntil: "commit" });
            await page.waitForFunction(() => window.kept);
            await frames(page);
            near(await scrollY(page), was.y);
            near(await top(page, was.id), was.top);
            assert.equal(it.reads, reads);
            await page.evaluate(() => scrollTo(0, 0));
            await sort(page).click();
            await page.click("#sort-species");
            await says(page, "shown", "Birds seen anywhere, by species");
          });
        }

        test("an ordinary load has no space for rows to come", async (t) => {
          const [page, rows] = await hold(t, "");
          await page.waitForFunction(() => document.documentElement.scrollHeight < 5000);
          rows.fail();
          await page.locator(".state", { hasText: "Not listed" }).waitFor();
          assert.ok(await page.evaluate(() => document.documentElement.scrollHeight < 5000));
        });

        // ── the menu ──

        // Few rows, for what isn't about them: with --server each view has all.
        const few = { rows: ROWS.slice(0, 40) };
        const sort = (page) => page.getByRole("button", { name: "Sort" });
        const focused = (page, id) => page.waitForFunction((id) => document.activeElement?.id === id, id);
        const closed = async (page) => {
          await page.locator("#sort-menu").waitFor({ state: "detached" });
          assert.equal(await sort(page).getAttribute("aria-expanded"), "false");
        };

        test("sorts from the keyboard alone", async (t) => {
          const page = await start(t, "", few);
          await page.focus("[name=place]");
          for (const id of ["", "sort-button"]) {
            await page.keyboard.press(name === "webkit" ? "Alt+Tab" : "Tab");
            if (id) await focused(page, id);
          }
          assert.equal(await sort(page).getAttribute("aria-haspopup"), "menu");
          assert.equal(await sort(page).getAttribute("aria-expanded"), "false");
          await page.keyboard.press("Enter");
          await focused(page, "sort-recorded");
          assert.equal(await sort(page).getAttribute("aria-expanded"), "true");
          const menu = page.getByRole("menu", { name: "Sort" });
          assert.deepEqual(await menu.getByRole("menuitemradio").evaluateAll((all) => all.map((el) => [el.textContent, el.getAttribute("aria-checked")])), [
            ["as recorded", "true"],
            ["by species", "false"],
            ["by place", "false"],
          ]);
          for (const [key, id] of [["ArrowDown", "species"], ["ArrowDown", "place"], ["ArrowDown", "recorded"], ["ArrowUp", "place"], ["Home", "recorded"], ["End", "place"], ["ArrowUp", "species"]]) {
            await page.keyboard.press(key);
            await focused(page, `sort-${id}`);
          }
          await page.keyboard.press("Escape");
          await focused(page, "sort-button");
          await closed(page);
          await says(page, "shown", "Birds seen anywhere, as recorded");
          // The arrows open it too, at either end.
          await page.keyboard.press("ArrowUp");
          await focused(page, "sort-place");
          await page.keyboard.press("Enter");
          await says(page, "shown", "Birds seen anywhere, by place");
          await focused(page, "sort-button");
          await closed(page);
          // Space is the browser's, which clicks what has the focus.
          await page.keyboard.press("ArrowDown");
          await focused(page, "sort-recorded");
          await page.keyboard.press("ArrowDown");
          await focused(page, "sort-species");
          await page.keyboard.press("Space");
          await says(page, "shown", "Birds seen anywhere, by species");
          await focused(page, "sort-button");
          await closed(page);
          assert.deepEqual(page.errors, []);
        });

        test("closes the menu as the focus leaves it, and lets it", async (t) => {
          const page = await start(t, "", few);
          for (let i = 0; i < 3; i++) {
            await sort(page).click();
            await focused(page, "sort-recorded");
            await page.keyboard.press(name === "webkit" ? "Alt+Tab" : "Tab");
            await closed(page);
            // On to what follows, not back to the button.
            await frames(page);
            assert.notEqual(await page.evaluate(() => document.activeElement.id), "sort-button");
            await sort(page).click();
            await focused(page, "sort-recorded");
            await page.locator("h1").click();
            await closed(page);
            await sort(page).click();
            await focused(page, "sort-recorded");
            await sort(page).click();
            await focused(page, "sort-button");
            await closed(page);
          }
          // Gone before the menu is there.
          it.slow = mode === "server" ? 50 : 0;
          await page.keyboard.press("ArrowDown");
          await page.keyboard.press(name === "webkit" ? "Alt+Tab" : "Tab");
          await page.waitForFunction(() => !document.getElementById("sort").contains(document.activeElement));
          await frames(page, 20);
          await closed(page);
          assert.equal(await page.evaluate(() => document.getElementById("sort").contains(document.activeElement)), false);
          assert.deepEqual(page.errors, []);
        });

        test("a menu left open with the page is closed on the return", async (t) => {
          const page = await start(t, "", few);
          await sort(page).click();
          await focused(page, "sort-recorded");
          await elsewhere(page);
          await back(page);
          await shows(page);
          await closed(page);
          await page.click("[name=place]");
          await page.keyboard.type("po");
          assert.equal(await page.inputValue("[name=place]"), "po");
          assert.deepEqual(page.errors, []);
        });

        test("takes keys as fast as they come, and none from the pointer", async (t) => {
          const page = await start(t, "", few);
          const checkFocus = trackFocus(page);
          it.slow = mode === "server" ? 100 : 0;
          await sort(page).focus();
          for (const [downs, label] of [[2, "by species"], [3, "by place"], [4, "as recorded"]]) {
            for (let i = 0; i < downs; i++) await page.keyboard.press("ArrowDown");
            await page.keyboard.press("Enter");
            await says(page, "shown", `Birds seen anywhere, ${label}`);
            await closed(page);
            await focused(page, "sort-button");
          }
          // Sorted, and opened again at that, before the address has it.
          for (const key of ["ArrowDown", "ArrowDown", "Enter", "Enter", "ArrowDown", "Enter"]) await page.keyboard.press(key);
          await page.waitForURL("**/?sort=place");
          await says(page, "shown", "Birds seen anywhere, by place");
          await closed(page);
          await focused(page, "sort-button");
          await page.keyboard.press("ArrowDown");
          await focused(page, "sort-recorded");
          for (const id of ["place", "species"]) await page.hover(`#sort-${id}`);
          await frames(page, 10);
          assert.equal(await page.evaluate(() => document.activeElement.id), "sort-recorded");
          await page.click("#sort-place");
          await says(page, "shown", "Birds seen anywhere, by place");
          await checkFocus();
        });

        test("puts the menu where the window has room, each time", async (t) => {
          const page = await start(t, "", { ...few, viewport: { width: 600, height: 700 } });
          const above = () =>
            page.evaluate(() => document.getElementById("sort-menu").getBoundingClientRect().bottom <= document.getElementById("sort-button").getBoundingClientRect().top + 1);
          const button = (await sort(page).boundingBox()).y;
          for (const [height, is] of [[700, false], [Math.ceil(button) + 40, true], [700, false]]) {
            await page.setViewportSize({ width: 600, height });
            await sort(page).press("ArrowDown");
            await focused(page, "sort-recorded");
            await page.waitForFunction((is) => document.getElementById("sort-menu").classList.contains("above") === is, is);
            await frames(page, 10);
            assert.equal(await above(), is, `in a window ${height} high`);
            await page.keyboard.press("Escape");
            await closed(page);
          }
          // Closed before the page can say where it fits.
          it.slow = mode === "server" ? 50 : 0;
          for (let i = 0; i < 5; i++) {
            await page.keyboard.press("ArrowDown");
            await page.keyboard.press("Escape");
          }
          await page.keyboard.press("ArrowDown");
          await focused(page, "sort-recorded");
          await frames(page, 10);
          await page.keyboard.press("Escape");
          await focused(page, "sort-button");
          await closed(page);
          assert.equal(await text(page, "notice"), "");
          assert.deepEqual(page.errors, []);
        });

        // ── the order of the rows ──

        test("keeps the pinned row in sight as the order changes", async (t) => {
          const page = await start(t, "", few);
          const checkFocus = trackFocus(page);
          const pin = page.locator("#sighting-b2").getByRole("button");
          const inSight = () =>
            page.waitForFunction(() => {
              const { top, bottom } = document.getElementById("sighting-b2").getBoundingClientRect();
              return top >= 0 && bottom <= innerHeight;
            });
          await pin.click();
          await page.waitForFunction(() => document.querySelector("#sighting-b2 button").getAttribute("aria-pressed") === "true");
          await page.evaluate(() => (window.row = document.getElementById("sighting-b2")));
          for (const [key, label] of [["species", "by species"], ["place", "by place"], ["recorded", "as recorded"]]) {
            await sort(page).click();
            await page.click(`#sort-${key}`);
            await says(page, "shown", `Birds seen anywhere, ${label}`);
            await inSight();
            assert.equal(await page.evaluate(() => window.row === document.getElementById("sighting-b2")), true);
          }
          const order = await ids(page);
          assert.deepEqual(order, few.rows.map((r) => `sighting-${r.id}`));
          // Gone from what the service has now.
          it.rows = few.rows.filter((r) => r.id !== "b2");
          await page.getByRole("button", { name: "Look again" }).click();
          await page.locator("#sighting-b2").waitFor({ state: "detached" });
          await sort(page).click();
          await page.click("#sort-species");
          await says(page, "notice", "The pinned sighting isn't in this list.");
          await checkFocus();
        });

        test("keeps the focus on a row's button as the row moves", async (t) => {
          const [page, rows] = await hold(t, "");
          rows.answer(ROWS.slice(0, 20));
          await listed(page);
          await page.getByRole("button", { name: "Look again" }).click();
          const next = await asked();
          await page.locator("#sighting-b2 button").focus();
          await page.keyboard.press("Enter");
          await page.waitForFunction(() => document.activeElement.getAttribute("aria-pressed") === "true");
          next.answer(ROWS.slice(0, 20).reverse());
          await page.waitForFunction(() => document.querySelector("#list li").id === "sighting-b19");
          await frames(page);
          assert.equal(await page.evaluate(() => document.activeElement.closest("li")?.id), "sighting-b2");
          assert.deepEqual(page.errors, []);
        });

        // Only Chromium's driver can compose.
        if (name === "chromium") {
          test("leaves the composing of a word to the browser", async (t) => {
            const page = await start(t);
            const keyboard = await page.context().newCDPSession(page);
            await page.focus("[name=place]");
            it.slow = mode === "server" ? 30 : 0;
            for (const text of ["k", "か", "かk", "かき"]) {
              await keyboard.send("Input.imeSetComposition", { text, selectionStart: text.length, selectionEnd: text.length });
              await frames(page, 5);
            }
            assert.equal(await page.inputValue("[name=place]"), "かき");
            await keyboard.send("Input.insertText", { text: "柿" });
            await frames(page, 10);
            assert.equal(await page.inputValue("[name=place]"), "柿");
            await page.keyboard.press("Enter");
            await says(page, "shown", "Birds seen at 柿, as recorded");
            assert.deepEqual(it.places, ["柿"]);
            assert.deepEqual(page.errors, []);
          });
        }
      });
    }
  });
}
