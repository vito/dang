// Tests of the docs' live web apps (docs/js/playground.js) in Chromium, on the
// built site: `SITE=docs node --test tests/browser/apps.test.mjs`, with
// playwright installed. The Dagger check test.playground builds the site and
// runs them.
//
// What a test waits for is bounded (TIMEOUT), and what decides an order is
// held rather than slept on: the wasm, by its request, and a frame starting,
// by a stylesheet its view links, which holds client.js up until it comes.

import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { createServer } from "node:http";
import { extname, join, normalize } from "node:path";
import { after, afterEach, before, test } from "node:test";
import { chromium } from "playwright";

const SITE = process.env.SITE || "docs";
const TIMEOUT = 30_000;

// ── the site, and what tests hold ───────────────────────────────────────

const types = {
  ".html": "text/html", ".js": "text/javascript", ".css": "text/css",
  ".wasm": "application/wasm", ".json": "application/json",
};
let holds = new Map(); // name -> { asked, release }

// hold makes /hold/<name>.css wait: asked resolves once it is requested, and
// release answers it.
function hold(name) {
  const h = {};
  h.asked = new Promise((resolve) => (h.ask = resolve));
  h.released = new Promise((resolve) => (h.release = resolve));
  holds.set(`/hold/${name}.css`, h);
  return h;
}

const server = createServer(async (req, res) => {
  const path = normalize(new URL(req.url, "http://site").pathname);
  const held = holds.get(path);
  if (held) {
    held.ask();
    await held.released;
    res.writeHead(200, { "Content-Type": "text/css" }).end("");
    return;
  }
  try {
    const body = await readFile(join(SITE, path));
    res.writeHead(200, { "Content-Type": types[extname(path)] || "application/octet-stream" }).end(body);
  } catch {
    res.writeHead(404).end();
  }
});

let browser, site;
before(async () => {
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  site = `http://127.0.0.1:${server.address().port}`;
  browser = await chromium.launch();
});
after(async () => {
  await browser?.close();
  server.closeAllConnections();
  server.close();
});

let context;
afterEach(async () => {
  for (const h of holds.values()) h.release();
  holds = new Map();
  await context?.close();
});

// open opens a page of the site, recording what the page asks of the wasm:
// window.loads, each app load's demo, source and whether it loaded, and
// window.posts, each post handed over. window.beforeReady, if set, is run
// when Dang is ready, before the page hears of it.
async function open(path, options = {}) {
  context = await browser.newContext(options);
  context.setDefaultTimeout(TIMEOUT);
  const page = await context.newPage();
  page.errors = [];
  page.on("pageerror", (err) => page.errors.push(String(err)));
  await page.route(/^https?:\/\/(?!127\.0\.0\.1)/, (route) => route.abort());
  await page.addInitScript(() => {
    if (window !== top) return;
    window.loads = [];
    window.posts = [];
    const wrap = (name, record) => {
      let fn;
      Object.defineProperty(window, name, {
        configurable: true,
        get: () => fn && ((...args) => record(fn, ...args)),
        set: (f) => (fn = f),
      });
    };
    wrap("dangAppLoad", (fn, demo, source) => {
      const res = fn(demo, source);
      window.loads.push({ demo, source, ok: res.ok });
      return res;
    });
    wrap("dangAppPost", (fn, demo, url, body) => {
      window.posts.push({ demo, url });
      return fn(demo, url, body);
    });
    wrap("onDangReady", (fn) => {
      window.beforeReady?.();
      fn();
    });
  });
  await page.goto(`${site}/${path}`);
  return page;
}

// The tutorial's page has three apps, by their steps; the reference's one.
const COMPONENT = 0, QUERY = 1, MUTATION = 2;

// app is what a test does with the page's nth live app.
function app(page, n = 0) {
  const block = page.locator("[data-dang-app]").nth(n);
  const frame = block.frameLocator("iframe.is-live");
  return {
    block,
    frame,
    frames: block.locator("iframe"),
    editor: block.locator("textarea"),
    error: block.locator(".dang-playground-error"),
    log: block.locator(".dang-app-log"),
    pane: block.locator(".dang-app-pane"),
    state: block.locator(".dang-app-state"),
    run: () => block.locator(".dang-app-run").click(),
    reset: () => block.getByRole("button", { name: "Reset" }).click(),
    // says waits for the running app to show text.
    says: (text) => frame.locator("#app").getByText(text, { exact: true }).first().waitFor(),
    loads: () => page.evaluate((n) => window.loads.filter((l) => l.demo === n), n),
    posts: () => page.evaluate((n) => window.posts.filter((p) => p.demo === n), n),
    // loaded waits for the app's kth load.
    loaded: (k) => page.waitForFunction(([n, k]) => window.loads.filter((l) => l.demo === n).length >= k, [n, k]),
    names: () => frame.locator("li").allTextContents(),
    // add adds a user by the tutorial's form.
    async add(name) {
      await frame.locator("input").fill(name);
      await frame.locator("form").getByRole("button").click();
      await this.says(name);
    },
  };
}

// counter is an app showing label, and a count its one button adds to. Its
// view links the stylesheet held as holding, if any.
const counter = (label, holding) => `import HTML
import Web

type Up {}
union Msg = Up

type Counter implements Component[Msg!] {
  count: Int! = 0

  update(msg: Msg!): Counter! {
    count += 1
    self
  }

  view: View[Msg!]! {
    div {[
      ${holding ? `link(rel: "stylesheet", href: "${site}/hold/${holding}.css"),` : ""}
      p("${label}"),
      button("\${count}", onClick: Up),
    ]}
  }
}

let app = start(Counter)
`;

// adder is an app that adds a user named name as it starts.
const adder = (name) => `import Demo
import HTML
import Web

type Add {}
type Added { id: String! }
union Msg = Add | Added

type Adder implements Component[Msg!] {
  added: String! = "waiting"

  update(msg: Msg!): Adder! {
    case (msg) {
      a: Add! => {
        emit mutate {
          Mutation.createUser(input: CreateUserInput(name: "${name}", email: "x@example.com")).{{name}}
        }.attempt(onSuccess: { u => Added(u.name) }, onError: { e => raise e })
      }
      a: Added! => { added = "added " + a.id }
    }
    self
  }

  view: View[Msg!]! {
    p(added)
  }
}

let app = start(Adder, init: Add)
`;

// recursing is an app showing label, whose buttons recurse from their click:
// 50 calls deep, 1,000, and without end.
const recursing = (label) => `import HTML
import Web

type Deep { n: Int! }
type Forever {}
union Msg = Deep | Forever

let deep(n: Int!): Int! { if (n == 0) { 0 } else { 1 + deep(n - 1) } }
let forever(n: Int!): Int! { 1 + forever(n + 1) }

type Recursing implements Component[Msg!] {
  got: Int! = 0

  update(msg: Msg!): Recursing! {
    case (msg) {
      d: Deep! => { got += deep(d.n) }
      f: Forever! => { got = forever(0) }
    }
    self
  }

  view: View[Msg!]! {
    div {[
      p("${label}"),
      p("got \${got}"),
      button("50", onClick: Deep(50)),
      button("1000", onClick: Deep(1000)),
      button("forever", onClick: Forever),
    ]}
  }
}

let app = start(Recursing)
`;

// edited is source with each [text, replacement] made in turn. The text must be
// there once, so that no edit is left out as the page's app changes.
function edited(source, edits) {
  for (const [text, replacement] of edits) {
    assert.equal(source.split(text).length - 1, 1, `${JSON.stringify(text)} isn't once in:\n${source}`);
    source = source.replace(text, () => replacement);
  }
  return source;
}

const mutations = (text) => (text.match(/→ mutation/g) || []).length;

// ── the apps as the pages have them ─────────────────────────────────────

test("each page's apps show and say what they start as, without JavaScript", async () => {
  const page = await open("write-a-web-app.html", { javaScriptEnabled: false });
  for (const n of [COMPONENT, QUERY, MUTATION]) {
    const block = page.locator("[data-dang-app]").nth(n);
    assert.match(await block.locator("pre").first().textContent(), /let app = start\(People/);
    await block.frameLocator("iframe").getByRole("button", { name: "Add" }).waitFor();
  }
});

test("a counter runs, is edited, and is put back", async () => {
  const page = await open("web-apps.html");
  const a = app(page);
  const source = await a.editor.inputValue();
  await a.run();
  await a.says("0");
  await a.frame.getByRole("button", { name: "+" }).click();
  await a.says("1");

  await a.editor.fill(source.replace("count += 1", "count += 10"));
  await a.loaded(2);
  await a.says("0");
  await a.frame.getByRole("button", { name: "+" }).click();
  await a.says("10");

  // An edit that doesn't check says why, and leaves the last one running.
  await a.editor.fill(source.replace("count += 1", 'count += "ten"'));
  await a.error.waitFor();
  assert.match(await a.error.textContent(), /^Type error: .*main\.dang/s);
  assert.equal(await a.pane.evaluate((el) => el.classList.contains("is-stale")), true);
  await a.frame.getByRole("button", { name: "+" }).click();
  await a.says("20");

  await a.editor.fill(source.replace("count += 1", "count += 5"));
  await a.loaded(4);
  await a.error.waitFor({ state: "detached" });
  await a.says("0");
  await a.frame.getByRole("button", { name: "+" }).click();
  await a.says("5");

  await a.reset();
  await a.says("0");
  assert.equal(await a.editor.inputValue(), source);
  assert.equal(await a.frames.count(), 1);
  assert.deepEqual(page.errors, []);
});

test("a frame is as tall as its app", async () => {
  const page = await open("write-a-web-app.html");
  const a = app(page, COMPONENT);
  await a.run();
  await a.frame.locator("input").waitFor();
  const heights = async () => [
    (await a.frames.boundingBox()).height,
    await a.frame.locator("body").evaluate((el) => Math.ceil(el.getBoundingClientRect().height)),
  ];
  const [before] = await heights();
  for (const name of ["Ada", "Grace", "Edsger"]) await a.add(name);
  await page.waitForFunction(
    ([el, h]) => el.getBoundingClientRect().height > h, [await a.frames.elementHandle(), before]);
  const [frame, body] = await heights();
  assert.ok(Math.abs(frame - body) <= 1, `the frame is ${frame}px tall, its page ${body}px`);
});

test("the tutorial's apps query and add to a server of their own", async () => {
  const page = await open("write-a-web-app.html");
  const query = app(page, QUERY), mutation = app(page, MUTATION);
  await query.block.scrollIntoViewIfNeeded();
  await query.run();
  await query.says("John Doe");
  assert.match(await query.log.textContent(), /→ query/);

  await mutation.block.scrollIntoViewIfNeeded();
  await mutation.says("John Doe");
  await mutation.add("Ada");
  assert.equal(mutations(await mutation.log.textContent()), 1);

  // An edit keeps the server's data; Reset starts it over.
  await mutation.editor.fill((await mutation.editor.inputValue()).replace('"Name"', '"Who?"'));
  await mutation.loaded(2);
  await mutation.frame.getByPlaceholder("Who?").waitFor();
  await mutation.says("Ada");
  await query.editor.fill((await query.editor.inputValue()) + "\n");
  await query.loaded(2);
  await query.says("John Doe");
  assert.ok(!(await query.names()).includes("Ada"), "one app's server has the other's user");
  await mutation.reset();
  await mutation.frame.getByPlaceholder("Name").waitFor();
  await mutation.says("John Doe");
  assert.ok(!(await mutation.names()).includes("Ada"), "Reset kept a user");
});

test("an app's storage is its own, whatever it holds, until Reset", async () => {
  const page = await open("write-a-web-app.html");
  const stored = '<!--<script>"&</script>';
  const saving = `import HTML
import Web

type Save {}
type Load {}
type Loaded { text: String! }
union Msg = Save | Load | Loaded

type Saver implements Component[Msg!] {
  text: String! = "?"

  update(msg: Msg!): Saver! {
    case (msg) {
      s: Save! => { emit saveItem("text", ${JSON.stringify(stored)}).discard }
      l: Load! => { emit loadItem("text").attempt(onSuccess: { v => Loaded(v ?? "nothing") }, onError: { e => raise e }) }
      l: Loaded! => { text = l.text }
    }
    self
  }

  view: View[Msg!]! {
    div {[p(text), button("save", onClick: Save), button("load", onClick: Load)]}
  }
}

let app = start(Saver, init: Load)
`;
  const a = app(page, COMPONENT), b = app(page, QUERY);
  await a.editor.fill(saving);
  await a.says("nothing");
  await a.frame.getByRole("button", { name: "save" }).click();
  await page.waitForFunction(() => localStorage.length === 1);
  await a.editor.fill(saving + "# again\n");
  await a.loaded(2);
  await a.says(stored);
  await b.block.scrollIntoViewIfNeeded();
  await b.editor.fill(saving);
  await b.says("nothing");
  assert.deepEqual(await page.evaluate(() => Object.entries(localStorage)),
    [["dang-app:/write-a-web-app.html:0:text", stored]]);
  await a.reset();
  await a.frame.locator("form").waitFor();
  assert.equal(await page.evaluate(() => localStorage.length), 0);
});

test("a step that fails says so until one goes well", async () => {
  const page = await open("web-apps.html");
  const a = app(page);
  await a.editor.fill(counter("divides").replace("count += 1", "count += 1\n    if (count == 1) { raise \"no ones\" }"));
  await a.says("divides");
  await a.frame.getByRole("button").click();
  await a.error.waitFor();
  assert.match(await a.error.textContent(), /^Runtime error: .*no ones/s);
  assert.equal((await a.loads()).length, 1);
});

// Overflowing the browser's stack would end the wasm every app runs in.
for (const button of ["1000", "forever"]) {
  test(`a click that recurses too deep fails alone: ${button}`, async () => {
    const page = await open("write-a-web-app.html");
    await page.evaluate(() => (window.samePage = true));
    const a = app(page, COMPONENT), other = app(page, MUTATION);
    const click = (name) => a.frame.getByRole("button", { name, exact: true }).click();
    const fails = async () => {
      await click(button);
      await a.error.waitFor();
      assert.match(await a.error.textContent(), /^Runtime error: .*exceeded maximum call depth/s);
    };
    await other.block.scrollIntoViewIfNeeded();
    await other.run();
    await other.says("John Doe");
    await other.add("Ada");

    await a.block.scrollIntoViewIfNeeded();
    await a.editor.fill(recursing("first"));
    await a.says("first");
    await fails();
    await click("50");
    await a.says("got 50");
    await a.error.waitFor({ state: "detached" });

    await fails();
    await a.editor.fill(recursing("second"));
    await a.says("second");
    await a.error.waitFor({ state: "detached" });
    await click("50");
    await a.says("got 50");

    await fails();
    await a.reset();
    await a.frame.locator("form").waitFor();
    await a.add("Grace");

    await other.block.scrollIntoViewIfNeeded();
    assert.ok((await other.names()).includes("Ada"));
    await other.add("Edsger");
    assert.equal((await other.loads()).length, 1);
    assert.equal(await page.evaluate(() => window.samePage), true, "the page was reloaded");
    assert.deepEqual(page.errors, []);
  });
}

test("what an app prints before it fails to start is shown", async () => {
  const page = await open("web-apps.html");
  const a = app(page);
  await a.editor.fill(counter("prints").replace("    div {[",
    '    print("reached here")\n    if (true) { raise "no view" }\n    div {['));
  await a.error.waitFor();
  assert.match(await a.error.textContent(), /^Runtime error: .*no view/s);
  assert.match(await a.log.textContent(), /reached here/);
  await a.editor.fill(counter("goes well"));
  await a.says("goes well");
  assert.equal(await a.log.textContent(), "");
});

test("an app takes the focus only while the reader is in it", async () => {
  const page = await open("write-a-web-app.html");
  const a = app(page, COMPONENT);
  // It focuses its input as it starts, and again a while later.
  const source = edited(await a.editor.inputValue(), [
    ["  Add\n}\n", "  Add\n  Later\n}\n"],
    ['emit focus("input").discard\n', 'emit focus("input").discard\n        emit after(400, Later)\n'],
    ["a: Add! =>", 'l: Later! => { emit focus("input").discard }\n      a: Add! =>'],
    ["start(People)", "start(People, init: Add)"],
    ['placeholder: "Name"', 'placeholder: "Name", autofocus: true'],
  ]);
  const answers = async () => (await a.posts()).filter((p) => p.url.startsWith("/answer")).length;
  const writing = () => page.evaluate(() => document.activeElement.localName);
  await a.editor.fill(source);
  await a.frame.locator("input").waitFor();
  await a.editor.press("Control+End");
  await page.keyboard.type("# one");
  const before = await answers();
  await a.loaded(2);
  await a.frame.locator("input").waitFor();
  while (await answers() < before + 1) await page.waitForTimeout(50);
  await page.waitForTimeout(700);
  assert.equal(await writing(), "textarea");
  await page.keyboard.type(" two");
  assert.ok((await a.editor.inputValue()).endsWith("# one two"), "what was typed went elsewhere");
  await a.loaded(3);
  await page.waitForTimeout(700);

  // In the app, it goes where the app puts it.
  await a.add("Ada");
  await a.frame.locator("input:focus").waitFor();
  await page.keyboard.type("Grace");
  assert.equal(await a.frame.locator("input").inputValue(), "Grace");
  assert.equal(await writing(), "iframe");
});

// ── starting ────────────────────────────────────────────────────────────

test("edits made while Dang loads run once, as they are when it has", async () => {
  const page = await open("write-a-web-app.html");
  let release;
  const released = new Promise((resolve) => (release = resolve));
  await page.route("**/dang.wasm.gz", async (route) => {
    await released;
    await route.continue();
  });
  const a = app(page, MUTATION);
  await a.run();
  await a.editor.fill(adder("Early"));
  await a.editor.press("Control+Enter");
  await page.waitForTimeout(500); // past the pause an edit waits
  await a.editor.fill(adder("Later"));
  // The last edit comes just as Dang is ready, its pause still running.
  await page.evaluate(([n, source]) => {
    window.beforeReady = () => {
      const editor = document.querySelectorAll("[data-dang-app]")[n].querySelector("textarea");
      editor.value = source;
      editor.dispatchEvent(new Event("input"));
    };
  }, [MUTATION, adder("Latest")]);
  release();
  await a.says("added Latest");
  await page.waitForTimeout(500);
  assert.deepEqual((await a.loads()).map((l) => l.source), [adder("Latest")]);
  assert.equal((await a.posts()).filter((p) => p.url.startsWith("/perform")).length, 1);
  assert.equal(mutations(await a.log.textContent()), 1);

  await a.editor.fill(adder("Next"));
  await a.says("added Next");
  assert.equal((await a.loads()).length, 2);
  assert.equal(await a.frames.count(), 1);
});

test("Reset while Dang loads runs the page's code, once", async () => {
  const page = await open("web-apps.html");
  const a = app(page);
  const source = await a.editor.inputValue();
  await page.evaluate(() => {
    window.beforeReady = () => {
      // Once Dang is there, but before the app has loaded.
      setTimeout(() => document.querySelector("[data-dang-app] .dang-app-bar button").click(), 5);
    };
  });
  await a.editor.fill(counter("edited"));
  await a.says("0");
  await page.waitForTimeout(500);
  assert.deepEqual((await a.loads()).map((l) => l.source), [source]);
  assert.equal(await a.frames.count(), 1);
});

test("an app that failed to get Dang can be run again", async () => {
  const page = await open("web-apps.html");
  const a = app(page);
  await page.route("**/dang.wasm.gz", (route) => route.abort());
  await a.run();
  await a.state.getByText(/^Failed to load/).waitFor();
  await page.unroute("**/dang.wasm.gz");
  await a.run();
  await a.says("0");
});

// ── replacing one version with the next ─────────────────────────────────

for (const [first, then] of [["B", "C"], ["C", "B"]]) {
  test(`of two versions starting, only the later shows: ${first} ready before ${then}`, async () => {
    const page = await open("web-apps.html");
    const a = app(page);
    await a.editor.fill(counter("version A"));
    await a.says("version A");
    const held = { B: hold("b"), C: hold("c") };
    await a.editor.fill(counter("version B", "b"));
    await held.B.asked;
    await a.editor.fill(counter("version C", "c"));
    await held.C.asked;
    // A is there until C is, though it is C that runs.
    await a.says("version A");
    const before = (await a.posts()).length;
    await a.frame.getByRole("button").click();

    held[first].release();
    if (first === "B") {
      await page.waitForTimeout(300);
      await a.says("version A");
    } else {
      await a.says("version C");
    }
    held[then].release();
    await a.says("version C");
    await page.waitForTimeout(300);
    assert.equal(await a.frames.count(), 1, "one frame is left");
    assert.equal((await a.posts()).length, before, "A or B posted to C");

    await a.frame.getByRole("button").click();
    await a.says("1");
    await a.editor.fill(counter("version D"));
    await a.says("version D");
    assert.equal(await a.frames.count(), 1);
  });
}

test("an edit that fails while a version starts leaves that one to run", async () => {
  const page = await open("web-apps.html");
  const a = app(page);
  await a.editor.fill(counter("version A"));
  await a.says("version A");
  const b = hold("b");
  await a.editor.fill(counter("version B", "b"));
  await b.asked;
  await a.editor.fill(counter("version C") + "let bad: Int! = app\n");
  await a.error.waitFor();
  await a.says("version A");
  b.release();
  await a.says("version B");
  await a.frame.getByRole("button").click();
  await a.says("1");
  assert.equal(await a.frames.count(), 1);
  await a.error.waitFor();
});

test("Reset while a version starts drops it, and leaves other apps alone", async () => {
  const page = await open("write-a-web-app.html");
  const a = app(page, COMPONENT), other = app(page, MUTATION);
  await other.block.scrollIntoViewIfNeeded();
  await other.run();
  await other.says("John Doe");
  await other.add("Ada");
  const frame = await other.frames.elementHandle();

  await a.block.scrollIntoViewIfNeeded();
  await a.editor.fill(counter("version A"));
  await a.says("version A");
  const b = hold("b");
  await a.editor.fill(counter("version B", "b"));
  await b.asked;
  // An edit still in its pause is dropped too.
  await a.editor.fill(counter("version C"));
  await a.reset();
  await a.frame.locator("form").waitFor();
  b.release();
  await page.waitForTimeout(500);
  assert.equal(await a.frames.count(), 1);
  await a.add("Grace");
  assert.ok((await a.loads()).every((l) => !l.source.includes("version C")), "the edit dropped was loaded");

  assert.equal((await other.loads()).length, 1);
  assert.ok(await frame.evaluate((el) => el.isConnected), "the other app's frame was replaced");
  assert.ok((await other.names()).includes("Ada"));
  await other.add("Edsger");
  assert.deepEqual(page.errors, []);
});
