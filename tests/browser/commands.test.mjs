// Tests of a web app whose library ships JavaScript (demos/web/measure, using
// demos/layout) in Chromium, as `dang` builds and serves it: a static site below
// a path of a plain file server, a page of one's own loading the same files, and
// dang serve in either mode. Run with playwright installed and dang built:
//
//   DANG=bin/dang node --test tests/browser/commands.test.mjs
//
// The Dagger check test.commands does.

import assert from "node:assert/strict";
import { execFile, spawn } from "node:child_process";
import { mkdir, mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { createServer } from "node:http";
import { tmpdir } from "node:os";
import { extname, join, normalize } from "node:path";
import { createInterface } from "node:readline";
import { after, before, describe, test } from "node:test";
import { promisify } from "node:util";
import { chromium } from "playwright";

const DANG = process.env.DANG || "dang";
const APP = process.env.APP || "demos/web/measure";
const TIMEOUT = 30_000;

// ── the hosts ───────────────────────────────────────────────────────────

const types = { ".html": "text/html", ".js": "text/javascript", ".css": "text/css" };
let root; // What the file server serves, the site built in some/path/measure.
const files = createServer(async (req, res) => {
  const path = normalize(new URL(req.url, "http://site").pathname);
  try {
    const body = await readFile(join(root, path.endsWith("/") ? path + "index.html" : path));
    res.writeHead(200, { "Content-Type": types[extname(path) || ".html"] }).end(body);
  } catch {
    res.writeHead(404).end();
  }
});

// own is a page an app's author wrote, loading the site's files from where it
// put them, those of them scripts names, in order.
const own = (...scripts) => `<!DOCTYPE html>
<html>
<head><meta charset="utf-8"><title>Mine</title><link rel="stylesheet" href="measure/style.css"></head>
<body>
<header>my own page</header>
<main><div id="app"></div></main>
${scripts.map((s) => `<script src="measure/${s}"></script>`).join("\n")}
</body>
</html>
`;

const listen = (server) => new Promise((resolve) => server.listen(0, "127.0.0.1", () => resolve(server.address().port)));

// serve runs dang serve for app on a port that was free, returning where once it
// listens.
const serving = [];
async function serve(app, ...flags) {
  const free = createServer();
  const port = await listen(free);
  await new Promise((resolve) => free.close(resolve));
  const child = spawn(DANG, ["serve", "--addr", `127.0.0.1:${port}`, ...flags, app], { stdio: ["ignore", "pipe", "pipe"] });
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

// selected is an app whose host commands are fields of selections.
const selected = {
  "x.mjs": `let asked = 0;
export const mark = ({ text }) => { document.title += text; };
export const ask = () => ++asked;
`,
  "main.dang": `import HTML
import Web

type Go {}
type Got { n: Int! }
union Msg = Go | Got

type App implements Component[Msg!] {
  got: String! = "nothing"
  update(msg: Msg!): App! {
    case (msg) {
      g: Go! => {
        emit Web.{{c: hostNotify("./x.mjs", "mark", {{text: "+"}}, rendered: false)}}.c
        emit Web.{{hostCommand("./x.mjs", "ask", {{}}, decode: { r => Got(r :: Int!) })}}.hostCommand.attempt(onSuccess: { m => m }, onError: { e => raise e })
      }
      g: Got! => { got = "answer " + toString(g.n) }
    }
    self
  }
  view: View[Msg!]! { div {[button("go", onClick: Go), p(got)]} }
}

let app = start(App)
`,
};

// Only the final answer (or an error) sends a message. Both intervening
// commands should see edits the app hasn't heard about yet.
const chain = {
  "read.mjs": `window.calls = [];
export const wait = () => new Promise(resolve => {
  window.calls.push("wait");
  window.finish = () => resolve(true);
});
export const snapshot = ({ leg }) => {
  const value = document.querySelector("input").value + "/" + document.querySelector("details").open;
  window.calls.push(leg + ":" + value);
  if (window.fail) throw new Error("stopped");
  return value;
};
`,
  "main.dang": `import HTML
import Web
union Msg { Start; Read { value: String! }; Edit { value: String! } }

type App implements Component[Msg!] {
  answer: String! = "waiting"
  field: String! = "old"
  update(msg: Msg!): App! {
    case (msg) {
      s: Start! => {
        emit hostCommand("./read.mjs", "wait", {{}}) { r => r :: Boolean! }.andThen { _ =>
          hostCommand("./read.mjs", "snapshot", {{leg: "now"}}, rendered: false) { r => r :: String! }
        }.andThen { _ =>
          hostCommand("./read.mjs", "snapshot", {{leg: "shown"}}) { r => r :: String! }
        }.attempt(onSuccess: Read, onError: { e => Read(e.message) })
      }
      r: Read! => { answer = r.value }
      e: Edit! => { field = e.value }
    }
    self
  }
  view: View[Msg!]! {
    div {[input(value: field), details {[summary("fold")]}, p(answer), input(id: "edit", onInput: Edit)]}
  }
}
let app = start(App, init: Start)
`,
};

let browser;
const at = {};
before(async () => {
  root = await mkdtemp(join(tmpdir(), "commands-"));
  await promisify(execFile)(DANG, ["build", "--target", "web", APP, "-o", join(root, "some/path/measure")]);
  await writeFile(join(root, "some/path/own.html"), own("app.js", "commands.js", "client.js"));
  await writeFile(join(root, "some/path/without.html"), own("app.js", "client.js"));
  const site = `http://127.0.0.1:${await listen(files)}/some/path`;
  for (const [fixture, sources] of Object.entries({ selected, chain })) {
    const app = join(root, fixture);
    await mkdir(app);
    for (const [name, text] of Object.entries(sources)) await writeFile(join(app, name), text);
    await promisify(execFile)(DANG, ["build", "--target", "web", app, "-o", join(root, "some/path", fixture)]);
    at[`${fixture} static`] = `${site}/${fixture}/`;
    at[`${fixture} js`] = await serve(app);
    at[`${fixture} server`] = await serve(app, "--server");
  }
  Object.assign(at, {
    static: `${site}/measure/`,
    own: `${site}/own.html`,
    without: `${site}/without.html`,
    js: await serve(APP),
    server: await serve(APP, "--server"),
  });
  browser = await chromium.launch();
});
after(async () => {
  await browser?.close();
  for (const child of serving) child.kill();
  files.closeAllConnections();
  files.close();
  if (root) await rm(root, { recursive: true });
});

// ── what a test does with a page ────────────────────────────────────────

// open opens the app where the host named mode serves it, and closes it when
// the test ends. page.errors are what it reported, and page.posts what it sent.
// text is what the app shows first.
async function open(t, mode, text = "type something") {
  const context = await browser.newContext();
  t.after(() => context.close());
  context.setDefaultTimeout(TIMEOUT);
  const page = await context.newPage();
  page.errors = [];
  page.posts = [];
  page.on("pageerror", (err) => page.errors.push(String(err)));
  page.on("console", (m) => m.type() === "error" && !m.location().url.endsWith("/favicon.ico") && page.errors.push(m.text()));
  page.on("request", (r) => {
    assert.equal(new URL(r.url()).origin, new URL(at[mode]).origin, "the page reached elsewhere");
    if (r.method() === "POST") page.posts.push(new URL(r.url()).pathname);
  });
  await page.goto(at[mode]);
  await page.getByText(text).waitFor();
  return page;
}

const says = (page, text) => page.locator(".status", { hasText: text }).waitFor();
const input = (page) => page.getByPlaceholder("what to measure");
const boxWidth = (page) => page.locator("#box").evaluate((el) => el.getBoundingClientRect().width);

for (const mode of ["static", "own", "js", "server"]) {
  describe(mode, () => {
    test("measures what the page shows, with the library's JavaScript", async (t) => {
      const page = await open(t, mode);
      await input(page).pressSequentially("hello");
      await says(page, "5 letters, ");
      const said = Number(/, ([\d.]+) pixels/.exec(await page.locator(".status").textContent())[1]);
      assert.ok(said > 0);
      assert.equal(said, await boxWidth(page));
      assert.deepEqual(Object.keys(await page.evaluate(() => window.dangCommands)), ["js:Layout/layout.mjs"]);
      if (mode === "own") await page.getByText("my own page").waitFor();
      if (mode !== "server") assert.deepEqual(page.posts, [], "an app in the page sent something");
      assert.deepEqual(page.errors, []);
    });

    test("tells the app what it can't measure is gone", async (t) => {
      const page = await open(t, mode);
      await page.getByRole("button", { name: "take the box away" }).click();
      await says(page, "not measured: nothing matches #box");
      await page.getByRole("button", { name: "put it back" }).click();
      await says(page, "0 letters, 0.0 pixels");
      assert.deepEqual(page.errors, []);
    });

    // Whatever the page is behind by, a measurement is of the view it was asked
    // for in, or a later one: never of fewer letters than were typed by then.
    test("measures no view older than the edit it follows", async (t) => {
      const page = await open(t, mode);
      await input(page).fill("x");
      await says(page, "1 letters, ");
      const letter = await boxWidth(page);
      const said = await page.evaluate(async () => {
        const seen = new Set();
        const status = () => seen.add(document.querySelector(".status").textContent);
        new MutationObserver(status).observe(document.getElementById("app"), { childList: true, subtree: true, characterData: true });
        const input = document.querySelector("input");
        const type = (text) => {
          input.value = text;
          input.dispatchEvent(new InputEvent("input", { bubbles: true }));
        };
        for (let i = 2; i <= 40; i++) {
          type("x".repeat(i));
          // In bursts, for replies to come between them.
          if (i % 8 === 0) await new Promise((resolve) => setTimeout(resolve, 20));
        }
        while (!document.querySelector(".status").textContent.startsWith("40 ")) await new Promise((resolve) => setTimeout(resolve, 5));
        return [...seen];
      });
      for (const text of said) {
        const [, letters, pixels] = /^(\d+) letters, ([\d.]+) pixels$/.exec(text);
        assert.ok(pixels >= letters * letter - 1, `${text}, at ${letter} each`);
      }
      assert.deepEqual(page.errors, []);
    });

    test("goes on after Back", async (t) => {
      const page = await open(t, mode);
      await input(page).fill("before");
      await says(page, "6 letters, ");
      await page.goto(new URL(mode === "own" ? "measure/style.css" : "style.css", at[mode]).href);
      await page.goBack();
      await input(page).fill("afterwards");
      await says(page, "10 letters, ");
      assert.deepEqual(page.errors, []);
    });
  });
}

for (const mode of ["selected static", "selected js", "selected server"]) {
  test(`${mode}: performs commands made in selections, once each`, async (t) => {
    const page = await open(t, mode, "nothing");
    const title = await page.title();
    for (const n of [1, 2]) {
      await page.getByRole("button", { name: "go" }).click();
      await page.getByText(`answer ${n}`).waitFor();
      assert.equal(await page.title(), title + "+".repeat(n));
    }
    assert.deepEqual(page.errors, []);
  });
}

for (const mode of ["chain static", "chain js", "chain server"]) {
  for (const fail of [false, true]) {
    test(`${mode}: keeps edits until ${fail ? "a middle leg fails" : "the last leg answers"}`, async (t) => {
      const page = await open(t, mode, "waiting");
      const field = page.locator("input").first();
      await field.fill("edited");
      await page.evaluate((fail) => {
        window.fail = fail;
        document.querySelector("details").open = true;
        window.finish();
      }, fail);
      await page.waitForFunction(() => document.querySelector("p").textContent !== "waiting");
      const calls = ["wait", "now:edited/true"];
      if (!fail) calls.push("shown:edited/true");
      assert.deepEqual(await page.evaluate(() => window.calls), calls);
      assert.equal(await page.locator("p").textContent(), fail ? "stopped" : "edited/true");
      // The actual message reconciles the controls even though their model didn't change.
      assert.equal(await field.inputValue(), "old");
      assert.equal(await page.locator("details").evaluate((d) => d.open), false);
      assert.deepEqual(page.errors, []);
    });
  }
}

test("chain server: only the rendered leg waits for a queued edit", async (t) => {
  const page = await open(t, "chain server", "waiting");
  await page.route("**/answer?*", async (route) => {
    // Queue an edit while each continuation's answer is in flight.
    const { id } = route.request().postDataJSON();
    if (id <= 2) await page.fill("#edit", `edit${id}`);
    await route.continue();
  });
  await page.evaluate(() => window.finish());
  await page.waitForFunction(() => document.querySelector("p").textContent !== "waiting");
  assert.deepEqual(await page.evaluate(() => window.calls), ["wait", "now:old/false", "shown:edit2/false"]);
  assert.deepEqual(page.posts, ["/answer", "/event", "/answer", "/event", "/answer"]);
  assert.deepEqual(page.errors, []);
});

test("a page that doesn't load commands.js has the app told so", async (t) => {
  const page = await open(t, "without");
  await input(page).fill("x");
  await says(page, "not measured: this page has no function measure of js:Layout/layout.mjs");
  assert.deepEqual(page.errors, []);
});
