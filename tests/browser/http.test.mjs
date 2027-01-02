// Tests of a library that sends HTTP requests (demos/http) and an app using it
// (demos/web/sightings) in Chromium, as `dang` builds and serves them: a static
// site below a path, a page of one's own loading the same files, and dang serve
// in either mode, each with a service on its origin that the tests hold up, cut
// off, and count the requests and commits of. Run with playwright installed and
// dang built:
//
//   DANG=bin/dang node --test tests/browser/http.test.mjs
//
// The Dagger check test.http does.

import assert from "node:assert/strict";
import { execFile, spawn } from "node:child_process";
import { mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { createServer, request } from "node:http";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { createInterface } from "node:readline";
import { after, before, describe, test } from "node:test";
import { promisify } from "node:util";
import { chromium } from "playwright";

const DANG = process.env.DANG || "dang";
const DEMOS = resolve(process.env.DEMOS || "demos");
const TIMEOUT = 30_000;
const { both, service, site, text } = await import(join(DEMOS, "web/sightings/service.mjs"));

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

// host is an origin serving what app does, and under /api/ a service the test is
// in charge of:
//
// - sends are the requests that reached it, open how many of them it has yet to
//   be done with, most the most that ever was, and commits what its POSTs added
// - reading and posting say what to do with the next GETs and POSTs, instead of
//   answering at once: each is called with work, which has the service do it and
//   gives its answer, reply, which sends one, and res. always, if set, says it of
//   every request
// - fresh has each request make a connection of its own. Where one it used before
//   is cut without a response, Chromium sends the request again itself
// - cuts are the paths of the app's own posts whose next reply is cut off, though
//   they were handled
async function host(app) {
  const it = {};
  it.reset = () => {
    const { kept, respond } = service();
    const had = kept.length;
    Object.assign(it, { sends: [], open: 0, most: 0, reading: [], posting: [], always: null, fresh: false, cuts: [], kept, respond, commits: () => kept.slice(had) });
  };
  it.reset();
  const server = createServer(async (req, res) => {
    const url = new URL(req.url, "http://site");
    if (it.fresh) res.setHeader("Connection", "close");
    if (!url.pathname.startsWith("/api/")) {
      const cut = it.cuts.indexOf(url.pathname);
      if (cut < 0) return app(req, res);
      it.cuts.splice(cut, 1);
      res.writeHead = () => res;
      res.write = () => true;
      res.end = () => res.destroy();
      return app(req, res);
    }
    const { respond } = it;
    const type = req.headers["content-type"];
    const send = { method: req.method, url: req.url, type, accept: req.headers.accept, body: "", cut: false };
    it.sends.push(send);
    it.most = Math.max(it.most, ++it.open);
    res.on("close", () => {
      send.cut = !res.writableFinished;
      if (it.sends.includes(send)) it.open--;
    });
    send.body = await text(req);
    const work = () => respond(req.method, url.pathname, url.searchParams, type, send.body);
    const reply = ([status, body]) => {
      if (typeof body !== "string") body = JSON.stringify(body);
      if (!res.destroyed) res.writeHead(status, { "Content-Type": "application/json" }).end(body);
    };
    const plan = it.always ?? (send.method === "GET" ? it.reading : it.posting).shift() ?? (() => reply(work()));
    await plan({ work, reply, res });
  });
  servers.push(server);
  it.url = await listen(server);
  it.posts = () => it.sends.filter((s) => s.method === "POST");
  it.reads = () => it.sends.filter((s) => s.method === "GET");
  return it;
}

// hold is a plan that waits: here once the request is, let go by go, which has
// then do the rest.
function hold(then = ({ work, reply }) => reply(work())) {
  const held = {};
  held.here = new Promise((resolve) => {
    held.plan = async (asked) => {
      resolve();
      await new Promise((go) => (held.go = go));
      await then(asked);
    };
  });
  return held;
}

// ── apps ────────────────────────────────────────────────────────────────

// lab sends the request its input holds, and shows what came of each, in order.
const lab = {
  "dang.toml": `[imports.HTTP]\npath = "${DEMOS}/http"\n`,
  "main.dang": `import HTML
import HTTP
import Web

type Ask {
  n: Int!
  method: String! = "GET"
  path: String! = "/api/x"
  query: Map[[String!]!]! = [:]
  bodyJson: String! = "{}"
  # A note to post instead, its title.
  note: String = null
  timeoutMs: Int! = 20000
  # What to get instead, by its id, as the docs say to.
  id: String = null
  # What the answer's id is decoded as, if at all.
  idAs: String! = ""
}
let item(id: String!): Task[Response!] {
  if (id == "") { null } else { HTTP.get(URL("/api/x").appendPath([id]).escapedPath) }
}
type Numbered { id: Int! }
type Named { id: String! }
let told(res: Response!, idAs: String!): String! {
  case (idAs) {
    "Int" => {
      let r: Numbered! = JSON.decode(res.body)
      "number \${r.id}"
    }
    "String" => {
      let r: Named! = JSON.decode(res.body)
      "string \${r.id}"
    }
    else => JSON.encode(res)
  }
}
type Do { text: String! }
type Got { n: Int!; text: String! }
union Msg = Do | Got

# What the service is to know of a note is its title, spots and tags.
type Spot { x: Int!; y: Float! }
type Note {
  title: String!
  spots: [Spot!]! = [Spot(1, 2.5), Spot(-3, 0.0)]
  tags: [String!]! = ["a \\"b\\"", ""]
  let secret: String! = "s3cret"
  unrelated: Int! = 7
  &label(n: Int!): String! = { n => "no \${n}" }
}
let noting(note: Note!): Task[Response!]! {
  let spots = note.spots.map { s => {{x: s.x, y: s.y}} }
  HTTP.post("/api/x", bodyJson: JSON.encode({{title: note.title, in: {{spots, tags: note.tags}}}}))
}

type Lab implements Component[Msg!] {
  rows: [String!]! = []
  update(msg: Msg!): Lab! {
    case (msg) {
      d: Do! => {
        let ask: Ask! = JSON.decode(d.text)
        let id = ask.id
        let note = ask.note
        let request: Task[Response!] = if (note != null) {
          noting(Note(note))
        } else if (id != null) {
          item(id)
        } else if (ask.method == "GET") {
          HTTP.get(ask.path, query: ask.query, timeoutMs: ask.timeoutMs)
        } else {
          HTTP.post(ask.path, bodyJson: ask.bodyJson, timeoutMs: ask.timeoutMs)
        }
        if (request == null) {
          rows += ["\${ask.n} no id"]
          return self
        }
        emit request.map { r => Got(ask.n, told(r, ask.idAs)) }.attempt(onSuccess: { value => value }, onError: { e =>
          case (e) {
            h: HostError! => Got(ask.n, "\${h.name}: \${h.message}")
            else => Got(ask.n, "not the host's: \${e.message}")
          }
        })
      }
      g: Got! => { rows += ["\${g.n} \${g.text}"] }
    }
    self
  }
  view: View[Msg!]! { div {[input(onChange: Do), ul { rows.map { r => li(r) } }]} }
}

let app = start(Lab)
`,
};

// mounts shows the sightings app as a child, taken away and put back. Each mount
// has a number, since the child's own attempts start over.
const mounts = {
  "dang.toml": `[imports.Birds]\npath = "${DEMOS}/web/sightings"\n`,
  "main.dang": `import Birds
import HTML
import Web

type Open {}
type Close {}
type At { mount: Int!; msg: Birds.Msg! }
union Msg = Open | Close | At

type App implements Component[Msg!] {
  mount: Int! = 0
  child: Birds.Sightings = null
  update(msg: Msg!): App! {
    case (msg) {
      o: Open! => {
        mount += 1
        return tell(Birds.Sightings, Birds.Look)
      }
      c: Close! => { child = null }
      a: At! => {
        let c = child
        if (c != null and a.mount == mount) { return tell(c, a.msg) }
      }
    }
    self
  }
  let tell(c: Birds.Sightings!, msg: Birds.Msg!): App! emits Cmd[Msg!]! {
    let n = mount
    child = c.update(msg) handle { cmd: Cmd! => emit cmd.map { m => At(n, m) } }
    self
  }
  view: View[Msg!]! {
    let c = child
    let n = mount
    div {[
      button("open", onClick: Open),
      button("close", onClick: Close),
      if (c == null) { p("closed") } else { embedView(c) { m => At(n, m) } },
    ]}
  }
}

let app = start(App)
`,
};

const own = `<!DOCTYPE html>
<html>
<head><meta charset="utf-8"><title>Mine</title></head>
<body>
<header>my own page</header>
<main><div id="app"></div></main>
<script src="app/app.js"></script>
<script src="app/commands.js"></script>
<script src="app/client.js"></script>
</body>
</html>
`;

let browser, root, elsewhere;
const at = {};
before(async () => {
  root = await mkdtemp(join(tmpdir(), "http-"));
  // Four hosts of app: at.static and so on.
  const all = async (name, app) => {
    const out = join(root, name, "some/path");
    await mkdir(out, { recursive: true });
    await promisify(execFile)(DANG, ["build", "--target", "web", app, "-o", join(out, "app")]);
    await writeFile(join(out, "own.html"), own);
    at[name] = {};
    const files = site(join(root, name));
    for (const [mode, from, path] of [
      ["static", files, "/some/path/app/"],
      ["own", files, "/some/path/own.html"],
      ["js", site(await serve(app)), "/"],
      ["server", site(await serve(app, "--server")), "/"],
    ]) {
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
  await all("sightings", join(DEMOS, "web/sightings"));
  await all("lab", await write("lab", lab));
  await all("spinner", await write("spinner", {
    "dang.toml": lab["dang.toml"],
    "main.dang": `import HTML
import HTTP
import Web

let work(name: String!): Task[Boolean!]! {
  case (name) {
    "focus" => focus("#target")
    "missing" => focus("#missing")
    "save" => saveItem("draft", "private value")
    "denied" => saveItem("denied", "private value")
    "read" => loadItem("absent").map { value => value == null }
    "blocked" => loadItem("blocked").map { value => value == null }
    "chain" => HTTP.get("/api/user").andThen { res =>
      if (res.status != 200) { raise "first stage" }
      saveItem("stage", res.body).map { saved => raise "private value" }
    }
    else => raise "unknown task"
  }
}

let failed(e: Error!): String! {
  case (e) {
    h: HostError! => h.name
    else => e.message
  }
}

type App implements Component[String!] {
  loading: Boolean! = false
  clicks: Int! = 0
  answers: Int! = 0
  answer: String! = ""
  started: Boolean! = false
  update(msg: String!): App! {
    case (msg) {
      "load" => {
        loading = true
        emit HTTP.get("/api/user").map { res =>
          if (res.status != 200) { raise "bad status" }
          res.body
        }.attempt(onSuccess: { s => "done" }, onError: &failed)
      }
      "click" => { clicks += 1 }
      "500" => { emit HTTP.get("/api/user").discard }
      "builder" => {
        emit HTTP.get("/api/user").map { res =>
          if (res.status != 200) { raise "status" }
          res.body
        }.result { r =>
          case (r) {
            ok: Ok[String!]! => raise "broken Ok builder"
            err: Err! => raise "broken Err builder"
          }
        }
      }
      else => {
        let parts = msg.split(":")
        if (parts.length == 2) {
          started = true
          let task = work(parts[1]!)
          if (parts[0] == "handle") {
            emit task.attempt(onSuccess: { ok => if (ok) { "ok" } else { "unexpected" } }, onError: &failed)
          } else {
            let child: Cmd[Int!]! = task.discard
            emit child.map { n => raise "parent mapper ran" }
            emit saveItem("later", "performed").discard
          }
        } else {
          loading = false
          answers += 1
          answer = msg
        }
      }
    }
    self
  }
  view: View[String!]! {
    div {[
      button("load", onClick: "load"), button("click", onClick: "click"),
      input(id: "action", onChange: { v => v }),
      if (started) { input(id: "target", value: "") } else { p("waiting") },
      p("loading=\${loading} clicks=\${clicks} answers=\${answers} \${answer}", class: "state"),
    ]}
  }
}
let app = start(App)
`,
  }));
  await all("mounts", await write("mounts", mounts));
  elsewhere = await host((req, res) => res.end("elsewhere"));
  browser = await chromium.launch();
});
after(async () => {
  await browser?.close();
  for (const child of serving) child.kill();
  for (const server of servers) {
    server.closeAllConnections();
    server.close();
  }
  if (root) await rm(root, { recursive: true });
});

// ── what a test does with a page ────────────────────────────────────────

// open opens the app at it, forgetting what was sent before, and closes it when
// the test ends. page.errors are what it reported, but for what Chromium says of
// a request that fails, and page.asked the methods of the requests it made of the
// service, each once however often the browser sends it.
async function open(t, it, fresh = false) {
  it.reset();
  it.fresh = fresh;
  elsewhere.reset();
  const context = await browser.newContext();
  t.after(() => context.close());
  context.setDefaultTimeout(TIMEOUT);
  const page = await context.newPage();
  page.errors = [];
  page.on("pageerror", (err) => page.errors.push(String(err)));
  page.on("console", (m) => m.type() === "error" && !m.text().startsWith("Failed to load resource") && page.errors.push(m.text()));
  page.asked = [];
  page.on("request", (r) => {
    const { origin, pathname } = new URL(r.url());
    // Chromium tells of the request a redirect would make, without making it.
    if (r.redirectedFrom()) return;
    if (origin !== it.url) page.errors.push(`it reached ${r.url()}`);
    if (pathname.startsWith("/api/")) page.asked.push(r.method());
  });
  await page.goto(it.page);
  return page;
}

// until waits for ok to be, in the test's own process.
async function until(ok, what) {
  for (const end = Date.now() + TIMEOUT; !ok(); ) {
    if (Date.now() > end) assert.fail(`never ${what}`);
    await new Promise((resolve) => setTimeout(resolve, 5));
  }
}

// settle waits for the page to have handled what came: long enough for an answer
// there, and for its post to a server.
const settle = (page) => page.waitForTimeout(300);

const field = (page, name) => page.locator(`input[name="${name}"]`);
const press = (page, name) => page.getByRole("button", { name, exact: true }).click();
const says = (page, where, text) => page.locator(`.${where}`, { hasText: text }).waitFor();
const reads = async (page, where) => (await page.locator(`.${where}`).allTextContents()).join("|");
const rows = (page) => page.locator("li").allTextContents();
const has = (page, row) => page.locator("li", { hasText: row }).waitFor();
const look = async (page, places) => {
  await field(page, "places").fill(places);
  await press(page, "Look");
};
const draft = async (page, species, place) => {
  await field(page, "species").fill(species);
  await field(page, "place").fill(place);
};

const HERON = "Heron, pond";
const OWL = "Owl, wood";
const listing = (...species) => [200, { sightings: species.map((s, i) => ({ id: `x${i}`, species: s, place: "pond" })), warnings: [] }];

for (const mode of ["static", "own", "js", "server"]) {
  test(`spinner, ${mode}`, async (t) => {
    const it = at.spinner[mode];
    const page = await open(t, it);
    it.reading.push(({ reply }) => reply([500, "oops"]));
    await press(page, "load");
    await says(page, "state", "loading=false clicks=0 answers=1 bad status");
    await press(page, "click");
    await says(page, "state", "loading=false clicks=1 answers=1 bad status");
    assert.deepEqual(page.errors, []);
    assert.deepEqual(page.asked, ["GET"]);
  });

  const act = (page, action) => page.locator("#action").evaluate((el, action) => {
    el.value = action;
    el.dispatchEvent(new Event("change", { bubbles: true }));
  }, action);

  test(`handled and discarded tasks, ${mode}`, async (t) => {
    const it = at.spinner[mode];
    const page = await open(t, it);
    await page.evaluate(() => {
      const read = Storage.prototype.getItem;
      Storage.prototype.getItem = function (key) {
        if (key === "blocked") throw new DOMException("denied", "SecurityError");
        return read.call(this, key);
      };
      const write = Storage.prototype.setItem;
      window.writes = [];
      Storage.prototype.setItem = function (key, value) {
        writes.push(key);
        if (key === "denied") throw new DOMException(value, "QuotaExceededError");
        write.call(this, key, value);
        // A spurious render on completion would erase this uncommitted edit.
        if (key === "later") document.querySelector("#target").value = "editing";
      };
    });
    const tasks = { focus: "ok", missing: "NotFoundError", read: "ok", blocked: "SecurityError", save: "ok", denied: "QuotaExceededError" };
    const failures = { missing: "dom.focus", blocked: "storage.load", denied: "storage.save", chain: "storage.save" };
    let answers = 0;
    for (const [name, outcome] of Object.entries(tasks)) {
      await act(page, "handle:" + name);
      await says(page, "state", `answers=${++answers} ${outcome}`);
      if (name === "focus") assert.equal(await page.evaluate(() => document.activeElement.id), "target");
      if (name === "save") assert.equal(await page.evaluate(() => localStorage.draft), "private value");
    }
    assert.deepEqual(page.errors, []);
    const version = () => page.locator("[data-version]").first().getAttribute("data-version");
    assert.equal(Number(await version()), 2 * answers);
    it.reading.push(({ reply }) => reply([200, "private body"]));
    for (const name of [...Object.keys(tasks), "chain"]) {
      const before = Number(await version());
      await page.locator("#action").focus();
      await act(page, "discard:" + name);
      await page.waitForFunction((v) => Number(document.querySelector("[data-version]").dataset.version) > v, before);
      await settle(page);
      assert.equal(await version(), String(before + 1));
      assert.equal(await page.locator("#target").inputValue(), "editing");
      if (name === "focus") assert.equal(await page.evaluate(() => document.activeElement.id), "target");
      const op = failures[name];
      assert.deepEqual(page.errors.splice(0), op ? [`discarded task failed: ${op}`] : []);
    }
    assert.deepEqual(await page.evaluate(() => writes), [
      "draft", "denied", // handled
      "later", "later", "later", "later", // discarded focus and read
      "draft", "later", "denied", "later", // discarded saves
      "later", "stage", // discarded chain
    ]);
    assert.equal(await page.evaluate(() => localStorage.stage), "private body");
    assert.deepEqual(page.asked, ["GET"]);
    await says(page, "state", `answers=${answers} QuotaExceededError`);
  });

  test(`discard a response; report broken result builders once, ${mode}`, async (t) => {
    const it = at.spinner[mode];
    const page = await open(t, it);
    it.reading.push(({ reply }) => reply([500, "oops"]));
    await act(page, "500");
    await until(() => it.reads().length === 1, "discarded GET");
    await settle(page);
    assert.deepEqual(page.errors, []);
    it.reading.push(({ reply }) => reply([500, "private body"]));
    await act(page, "discard:chain");
    await until(() => page.errors.length, "reported first stage failure");
    assert.deepEqual(page.errors.splice(0), ["discarded task failed: js:HTTP/http.mjs.get"]);
    assert.equal(await page.evaluate(() => localStorage.getItem("stage")), null);
    for (const [code, outcome] of [[200, "Ok"], [500, "Err"]]) {
      it.reading.push(({ reply }) => reply([code, "answer"]));
      await act(page, "builder");
      await until(() => page.errors.length, "reported builder error");
      await settle(page);
      assert.equal(page.errors.length, 1);
      assert.match(page.errors.pop(), new RegExp(`broken ${outcome} builder`));
    }
    await press(page, "click");
    await says(page, "state", "clicks=1 answers=0");
    assert.deepEqual(page.asked, ["GET", "GET", "GET", "GET"]);
  });

  describe(`sightings, ${mode}`, () => {
    const app = async (t, fresh) => {
      const it = at.sightings[mode];
      const page = await open(t, it, fresh);
      await has(page, HERON);
      return [page, it];
    };

    test("reads with a filter, and writes JSON", async (t) => {
      const [page, it] = await app(t);
      await says(page, "warning", "nobody has been to the marsh");
      await look(page, "pond, wood");
      await says(page, "listing", "Seen at pond, wood");
      assert.deepEqual(await rows(page), [HERON, OWL]);
      assert.equal(await page.locator(".warning").count(), 0);
      await draft(page, 'Coot "é" & <b>', "pond");
      await press(page, "Save");
      await says(page, "outcome", 'Saved Coot "é" & <b> as b3.');
      await has(page, 'Coot "é" & <b>, pond');
      assert.equal(await field(page, "species").inputValue(), "");
      const [first, filtered, post, again, ...more] = it.sends;
      assert.equal(first.url, "/api/sightings");
      assert.equal(filtered.url, "/api/sightings?place=pond&place=wood");
      assert.equal(filtered.accept, "application/json");
      assert.equal(post.url, "/api/sightings");
      assert.equal(post.type, "application/json");
      const { key, ...sent } = JSON.parse(post.body);
      assert.match(key, /^[0-9a-f-]{36}$/);
      assert.deepEqual(sent, { species: 'Coot "é" & <b>', place: "pond" });
      assert.equal(again.url, filtered.url);
      assert.deepEqual(more, []);
      if (mode === "own") await page.getByText("my own page").waitFor();
      assert.deepEqual(page.errors, []);
    });

    test("shows the last read asked for, whichever answers last", async (t) => {
      const [page, it] = await app(t);
      const [a, b, again] = [hold(({ reply }) => reply(listing("Old"))), hold(), hold(({ reply }) => reply(listing("New")))];
      it.reading = [a.plan, b.plan, again.plan];
      await look(page, "pond");
      await look(page, "wood");
      await look(page, "pond");
      await Promise.all([a.here, b.here, again.here]);
      // What is typed meanwhile stays, and the list says what it is of.
      await field(page, "places").fill("pond, marsh");
      await says(page, "listing", "Seen anywhere");
      b.go();
      await settle(page);
      await says(page, "listing", "Seen anywhere");
      again.go();
      await says(page, "listing", "Seen at pond");
      await says(page, "looked", "Press Look for birds at pond, marsh.");
      a.go();
      await settle(page);
      assert.deepEqual(await rows(page), ["New, pond"]);
      assert.equal(await field(page, "places").inputValue(), "pond, marsh");
      assert.equal(it.reads().length, 4);
      assert.deepEqual(page.errors, []);
    });

    test("keeps the list through a read that fails, and tries again", async (t) => {
      const [page, it] = await app(t);
      const slow = hold(({ reply }) => reply([500, "too late"]));
      it.reading = [({ reply }) => reply([503, "<p>down</p>"]), slow.plan];
      await look(page, "pond");
      await says(page, "problem", "the service answered 503 Service Unavailable");
      await says(page, "listing", "Seen anywhere");
      assert.deepEqual(await rows(page), [HERON, OWL]);
      // The next is slow, and asking again overtakes it: its failure is late.
      await press(page, "Try again");
      await slow.here;
      await press(page, "Look");
      await says(page, "listing", "Seen at pond");
      slow.go();
      await settle(page);
      assert.equal(await page.locator(".problem").count(), 0);
      assert.deepEqual(await rows(page), [HERON]);
      for (const [plan, why] of [
        [({ res }) => res.destroy(), "GET /api/sightings: no response"],
        [({ reply }) => reply([200, "<html>"]), "can't be read"],
        [({ reply }) => reply([200, ""]), "can't be read"],
        [({ reply }) => reply([200, { sightings: [{ id: "x" }], warnings: [] }]), "species: missing required field"],
      ]) {
        it.always = plan;
        await press(page, "Look");
        await says(page, "problem", why);
        assert.deepEqual(await rows(page), [HERON]);
      }
      assert.deepEqual(page.errors, []);
    });

    test("sends one submission of two clicks, and keeps what is typed since", async (t) => {
      const [page, it] = await app(t);
      const slow = hold();
      it.posting = [slow.plan];
      await draft(page, "Coot", "pond");
      await page.evaluate(() => {
        const form = document.querySelector("form.add");
        for (let i = 0; i < 3; i++) form.requestSubmit();
      });
      await slow.here;
      await says(page, "outcome", "Saving Coot…");
      assert.ok(await page.getByRole("button", { name: "Save", exact: true }).isDisabled());
      await field(page, "species").fill("Cootlet");
      slow.go();
      await says(page, "outcome", "Saved Coot as b3.");
      await has(page, "Coot, pond");
      await settle(page);
      assert.equal(await field(page, "species").inputValue(), "Cootlet");
      assert.equal(it.posts().length, 1);
      assert.deepEqual(it.commits().map((s) => s.species), ["Coot"]);
      assert.deepEqual(page.errors, []);
    });

    test("keeps a save saved when the read after it fails", async (t) => {
      const [page, it] = await app(t);
      it.reading = [({ reply }) => reply([503, ""])];
      await draft(page, "Coot", "pond");
      await press(page, "Save");
      await says(page, "problem", "503");
      assert.equal(await reads(page, "outcome"), "Saved Coot as b3.");
      await press(page, "Try again");
      await has(page, "Coot, pond");
      assert.equal(await reads(page, "outcome"), "Saved Coot as b3.");
      assert.equal(it.posts().length, 1);
      assert.equal(it.commits().length, 1);
    });

    test("drops a read from before a save, though it asked for the same", async (t) => {
      const [page, it] = await app(t);
      const old = hold(({ reply }) => reply(listing("Before")));
      it.reading = [old.plan];
      await press(page, "Look");
      await old.here;
      await draft(page, "Coot", "pond");
      await press(page, "Save");
      await has(page, "Coot, pond");
      old.go();
      await settle(page);
      assert.deepEqual(await rows(page), [HERON, OWL, "Coot, pond"]);
    });

    test("tells a refusal from what it can't know", async (t) => {
      const [page, it] = await app(t);
      await draft(page, "Coot", "");
      await press(page, "Save");
      await says(page, "outcome", "Not saved: a sighting needs a place.");
      assert.equal(await field(page, "species").inputValue(), "Coot");
      await settle(page);
      assert.equal(it.reads().length, 1, "a refusal changes nothing to read");
      assert.equal(it.commits().length, 0);
      for (const [n, plan, why] of [
        [1, ({ work, reply }) => (work(), reply([500, { reason: "no" }])), "the service answered 500"],
        [2, ({ work, reply }) => (work(), reply([201, "made it"])), "can't be read"],
        [3, ({ work, reply }) => (work(), reply([422, "<p>proxy</p>"])), "can't be read"],
        [4, ({ work, res }) => (work(), res.writeHead(201), res.write('{"id'), setTimeout(() => res.destroy(), 50)), "the response, a 201, was cut off"],
      ]) {
        it.posting = [plan];
        await draft(page, `Coot ${n}`, "pond");
        await press(page, "Save");
        await says(page, "outcome", `Coot ${n} may be saved or not: `);
        await says(page, "outcome", why);
        await has(page, `Coot ${n}, pond`);
        assert.equal(it.posts().length, n + 1);
        assert.equal(it.commits().length, n);
      }
      assert.deepEqual(page.errors, []);
    });

    test("reads what became of a save it heard nothing of", async (t) => {
      const [page, it] = await app(t, true);
      it.posting = [({ work, res }) => (work(), res.destroy())];
      await draft(page, "Coot", "pond");
      await press(page, "Save");
      await says(page, "outcome", "Coot may be saved or not: POST /api/sightings: no response.");
      await has(page, "Coot, pond");
      await settle(page);
      assert.equal(it.posts().length, 1);
      assert.equal(it.commits().length, 1);
      assert.equal(it.reads().length, 2);
    });

    // The page asks once, and can't keep the browser from sending it again: its
    // key has the service know it.
    test("saves once what the browser sends twice", async (t) => {
      const [page, it] = await app(t);
      it.posting = [({ work, res }) => (work(), res.destroy())];
      await draft(page, "Coot", "pond");
      await press(page, "Save");
      await says(page, "outcome", "Saved Coot as b3.");
      await has(page, "Coot, pond");
      assert.deepEqual(page.asked, ["GET", "POST", "GET"]);
      assert.equal(it.posts().length, 2, "Chromium no longer sends it again: the docs say it may");
      assert.equal(it.posts()[1].body, it.posts()[0].body);
      assert.equal(it.commits().length, 1);
      // Another save is another, alike as it may be.
      await draft(page, "Coot", "pond");
      await press(page, "Save");
      await says(page, "outcome", "Saved Coot as b4.");
      assert.equal(it.commits().length, 2);
    });

    test("takes no sight of a late save for its failure", async (t) => {
      const [page, it] = await app(t);
      let save;
      it.posting = [({ work, res }) => ((save = work), res.writeHead(201), res.write(" "), setTimeout(() => res.destroy(), 50))];
      await draft(page, "Coot", "pond");
      await press(page, "Save");
      await says(page, "outcome", "Coot may be saved or not");
      await until(() => it.reads().length === 2, "read again");
      await settle(page);
      assert.deepEqual(await rows(page), [HERON, OWL]);
      await says(page, "outcome", "Coot may be saved or not");
      save();
      await press(page, "Look");
      await has(page, "Coot, pond");
      assert.equal(it.posts().length, 1);
    });

    test("stops waiting for a save without undoing it", async (t) => {
      const [page, it] = await app(t);
      const slow = hold();
      it.posting = [slow.plan];
      await draft(page, "Coot", "pond");
      await press(page, "Save");
      await slow.here;
      await press(page, "Stop waiting");
      await says(page, "outcome", "Coot may be saved or not: you stopped waiting.");
      await until(() => it.reads().length === 2, "read again");
      slow.go();
      await says(page, "outcome", "Saved Coot as b3.");
      await has(page, "Coot, pond");
      assert.equal(it.posts()[0].cut, false);
      assert.equal(it.posts().length, 1);
      assert.equal(it.commits().length, 1);
    });

    test("goes on while reads hang, and once they don't", async (t) => {
      const [page, it] = await app(t);
      const held = [];
      const stuck = () => {
        const slow = hold();
        held.push(slow);
        return slow.plan;
      };
      it.reading = Array.from({ length: 12 }, stuck);
      const BUSY = "not sent, as the page is busy waiting for other requests";
      // Well before anything that hangs is given up.
      const began = Date.now();
      for (const places of ["a", "b", "c", "d", "e", "pond"]) await look(page, places);
      await says(page, "problem", `GET /api/sightings: ${BUSY}`);
      assert.deepEqual(await rows(page), [HERON, OWL]);
      await until(() => it.reads().length === 4, "sent three");
      // The visitor types, and saves.
      await field(page, "places").fill("wood");
      await says(page, "looked", "Press Look for birds at wood.");
      const save = hold();
      it.posting = [save.plan];
      await draft(page, "Coot", "pond");
      await press(page, "Save");
      await save.here;
      assert.equal(it.open, 4);
      await press(page, "Stop waiting");
      await says(page, "outcome", "Coot may be saved or not: you stopped waiting.");
      // With that one hanging too, another isn't sent, now or later.
      await draft(page, "Rail", "pond");
      await press(page, "Save");
      await says(page, "outcome", `Not saved: POST /api/sightings: ${BUSY}.`);
      assert.equal(await field(page, "species").inputValue(), "Rail");
      save.go();
      await until(() => it.commits().length === 1, "saved it");
      await until(() => it.open === 3, "answered");
      await press(page, "Save");
      await says(page, "outcome", "Saved Rail as b4.");
      await says(page, "problem", BUSY);
      assert.ok(Date.now() - began < 15_000, "it waited for what hangs");
      assert.deepEqual([it.reads().length, it.posts().length, it.commits().length, it.most], [4, 2, 2, 4]);
      // One that is answered makes room, though what it says is out of date.
      it.reading = [];
      held[0].go();
      await until(() => it.open === 2, "answered");
      await settle(page);
      assert.deepEqual(await rows(page), [HERON, OWL]);
      await press(page, "Try again");
      await has(page, "Rail, pond");
      await says(page, "listing", "Seen at pond");
      held[1].go();
      held[2].go();
      await until(() => it.open === 0, "answered");
      await settle(page);
      assert.deepEqual(await rows(page), [HERON, "Coot, pond", "Rail, pond"]);
      assert.deepEqual(page.asked, ["GET", "GET", "GET", "GET", "POST", "POST", "GET"]);
      assert.equal(it.most, 4);
      assert.deepEqual(page.errors, []);
    });

    test("writes nothing again on Back or reload", async (t) => {
      const [page, it] = await app(t);
      await draft(page, "Coot", "pond");
      await press(page, "Save");
      await has(page, "Coot, pond");
      const away = new URL("/api/elsewhere", it.url).href;
      for (const go of [() => page.goto(away).then(() => page.goBack()), () => page.reload(), () => page.goto(away).then(() => page.goBack())]) {
        await go();
        await field(page, "places").waitFor();
        await press(page, "Look");
        await has(page, "Coot, pond");
      }
      // Nor one that waits as the page is left.
      const slow = hold();
      it.posting = [slow.plan];
      await draft(page, "Rail", "pond");
      await press(page, "Save");
      await slow.here;
      await page.goto(away);
      await until(() => it.posts()[1].cut, "closed the request");
      slow.go();
      await until(() => it.commits().length === 2, "saved it");
      await page.goBack();
      await field(page, "places").waitFor();
      await settle(page);
      // A runtime on the server is the one that was, and may wait still for what
      // the page left never heard.
      assert.doesNotMatch(await reads(page, "outcome"), /^(Saved|Not saved)/);
      const stop = page.getByRole("button", { name: "Stop waiting" });
      if (await stop.isVisible()) await stop.click();
      await press(page, "Look");
      await has(page, "Rail, pond");
      assert.equal(it.posts().length, 2);
      assert.equal(it.commits().length, 2);
      await draft(page, "Wren", "pond");
      await press(page, "Save");
      await says(page, "outcome", "Saved Wren as b5.");
      assert.equal(it.posts().length, 3);
    });
  });

  describe(`mounts, ${mode}`, () => {
    test("ignores what a component gone had asked, also once it is back", async (t) => {
      const it = at.mounts[mode];
      const page = await open(t, it);
      const [first, save, second] = [hold(({ reply }) => reply(listing("Old"))), hold(), hold()];
      it.reading = [first.plan, second.plan];
      it.posting = [save.plan];
      await press(page, "open");
      await first.here;
      await draft(page, "Coot", "pond");
      await press(page, "Save");
      await save.here;
      await press(page, "close");
      await page.getByText("closed").waitFor();
      // The new one's first read is its attempt 1, as the old one's was.
      await press(page, "open");
      await second.here;
      first.go();
      save.go();
      await settle(page);
      await page.getByText("Nothing read yet.").waitFor();
      assert.equal(await reads(page, "outcome"), "");
      assert.ok(it.sends.every((s) => !s.cut), "it closed a request");
      assert.equal(it.commits().length, 1);
      second.go();
      await has(page, "Coot, pond");
      assert.equal(it.sends.length, 3);
      assert.deepEqual(page.errors, []);
    });
  });

  describe(`requests, ${mode}`, () => {
    // ask has the page send requests, one after another, and gives what came of
    // them: what is decoded from an answer, or the error's text.
    let page, it, n;
    const start = async (t) => {
      it = at.lab[mode];
      page = await open(t, it);
      await page.locator("input").waitFor();
      n = 0;
    };
    const send = async (request) => {
      const text = JSON.stringify({ ...request, n: ++n });
      await page.locator("input").evaluate((el, text) => {
        el.value = text;
        el.dispatchEvent(new Event("change", { bubbles: true }));
      }, text);
      return n;
    };
    const came = async (n) => {
      await page.locator("li").nth(n - 1).waitFor();
      const [, at, said] = /^(\d+) (.*)$/s.exec((await rows(page))[n - 1]);
      assert.equal(Number(at), n);
      return said.startsWith("{") ? JSON.parse(said) : said;
    };
    const ask = async (request) => came(await send(request));

    test("sends each value of a query as it is", async (t) => {
      await start(t);
      it.always = ({ reply }) => reply([200, "ok"]);
      const query = { q: ["a b", "a+b&c=d#e?f/../g", "é☂", "", "a b", "%41"], "100%": ["//evil.example/"], 2: ["two"], 1: ["one"], "": ["x"] };
      await ask({ path: "/api/x%20y", query });
      const [{ url }] = it.sends;
      assert.match(url, /^\/api\/x%20y\?/);
      const got = {};
      for (const [k, v] of new URL(url, "http://site").searchParams) (got[k] ??= []).push(v);
      assert.deepEqual(got, query);
      await ask({ path: "/api/x", query: { none: [] } });
      assert.equal(it.sends[1].url, "/api/x");
    });

    test("sends nothing to a path that isn't one of its origin's", async (t) => {
      await start(t);
      for (const path of [
        "//evil.example/api", "/\\evil.example/api", "\\\\evil.example", "/\t/evil.example", `${it.url}/api/x`, "https://evil.example/api", "http:/api/x",
        "javascript:alert(1)", "", "api/x", "./api/x", "?x", "/api/../admin", "/api/..", "/api/./x", "/api/%2e%2E/admin", "/api/..%2fadmin", "/api/..%5Cadmin",
        "/api\\x", "/api/x?y=z", "/api/x?", "/api/x#y", "/api/x y", "/api/é", " /api/x", "/api/x\n",
      ]) {
        for (const method of ["GET", "POST"]) assert.match(await ask({ method, path }), /^RequestError: the path must be/, path);
      }
      for (const timeoutMs of [0, -1, 2 ** 31]) assert.match(await ask({ timeoutMs }), /^RequestError: timeoutMs must be/);
      assert.deepEqual(it.sends, []);
    });

    test("sends a value in a path as it is, or not at all", async (t) => {
      await start(t);
      const ids = ["7", "a b", "é☂", "50%", "%2e%2e", "a?b=c#d", "a&b=c+d;e:f@g,h", `!$'()*"<>[]{}|^\`~`, "...", "a..b"];
      for (const id of ids) {
        assert.equal((await ask({ id })).status, 404, id);
        const { url } = it.sends.at(-1);
        assert.ok(url.startsWith("/api/x/"), url);
        assert.equal(decodeURIComponent(url.slice("/api/x/".length)), id);
      }
      for (const id of ["..", ".", "../y", "a/b", "/", "a\\b"]) assert.match(await ask({ id }), /^RequestError: /, id);
      // It would be the path of all of them, "/api/x/".
      assert.equal(await ask({ id: "" }), "no id");
      assert.equal(it.sends.length, ids.length);
    });

    // Compiled to JS, a number past 2^53 stops the update that decodes it, past
    // any rescuing: the docs say to send such an id as a string.
    test("takes a large id as a string", async (t) => {
      await start(t);
      const id = "9007199254740993";
      it.always = ({ reply }) => reply([200, `{"id": "${id}"}`]);
      assert.equal(await ask({ idAs: "String" }), `string ${id}`);
      assert.match(await ask({ idAs: "Int" }), /^not the host's: /);
      it.always = ({ reply }) => reply([200, `{"id": ${id}}`]);
      if (mode === "server") {
        assert.equal(await ask({ idAs: "Int" }), `number ${id}`);
        assert.deepEqual(page.errors, []);
        return;
      }
      await send({ idAs: "Int" });
      await until(() => page.errors.length > 0, "said what stopped it");
      await settle(page);
      assert.equal((await rows(page)).length, 2);
      assert.equal(page.errors.length, 1);
      assert.match(page.errors[0], /JS backend/);
    });

    test("sends no more than four at once, and gives each place back", async (t) => {
      await start(t);
      // Each connection is one request's, so that Chromium sends none twice.
      it.fresh = true;
      const came = (n) => page.locator("li", { hasText: new RegExp(`^${n} `) }).textContent();
      const busy = async (method) => assert.equal(await came(await send({ method })), `${n} RequestError: ${method} /api/x: not sent, as the page is busy waiting for other requests`);
      let sent = 0;
      // round has four on their way at once, asks for more, and ends each by end.
      const round = async (methods, timeoutMs, said, end) => {
        const all = [];
        it.always = ({ res }) => all.push(res);
        const ns = [];
        for (const method of methods.slice(0, 3)) ns.push(await send({ method, timeoutMs }));
        // Three reads leave room for a write alone.
        if (methods.slice(0, 3).every((m) => m === "GET")) await busy("GET");
        ns.push(await send({ method: methods[3], timeoutMs }));
        sent += 4;
        await until(() => all.length === 4, "sent four");
        await busy("GET");
        await busy("POST");
        // What isn't sent for another reason takes no place, nor gives one.
        assert.match(await came(await send({ path: "/api/../x" })), /RequestError: the path/);
        assert.match(await came(await send({ method: "POST", bodyJson: "{" })), /RequestError: bodyJson/);
        await busy("POST");
        assert.equal(it.open, 4);
        for (const res of all) end(res);
        for (const n of ns) assert.match(await came(n), said);
        await until(() => it.open === 0, "closed its requests");
        assert.equal(it.sends.length, sent);
      };
      const mixed = ["GET", "GET", "GET", "POST"];
      const writes = ["POST", "POST", "POST", "POST"];
      const partly = (res, status = 200, headers = {}) => (res.writeHead(status, headers), res.write("{"));
      for (const methods of [mixed, writes]) {
        await round(methods, 20000, /"status":200/, (res) => res.writeHead(200).end());
        await round(methods, 20000, /"status":500/, (res) => res.writeHead(500).end("no"));
        await round(methods, 20000, /NetworkError: .*no response/, (res) => res.destroy());
        await round(methods, 20000, /NetworkError: .*was cut off/, (res) => (partly(res), setTimeout(() => res.destroy(), 50)));
        // One whose body never ends, as those that take too long.
        await round(methods, 20000, /RedirectError/, (res) => partly(res, 302, { Location: "/api/there" }));
        await round(methods, 2000, /TimeoutError/, () => {});
        await round(methods, 2000, /TimeoutError/, (res) => partly(res));
      }
      // Nothing that was refused is sent once there is room.
      it.always = ({ reply }) => reply([200, "last"]);
      assert.match(await came(await send({})), /last/);
      await settle(page);
      assert.equal(it.sends.length, sent + 1);
      assert.equal(page.asked.length, sent + 1);
      assert.equal(it.most, 4);
      assert.deepEqual(page.errors, []);
    });

    // With --server, what is typed would wait too.
    if (mode !== "server") {
      test("sends nothing that waited for a connection till its time was up", async (t) => {
        await start(t);
        const all = [];
        it.always = ({ res }) => all.push(res);
        await page.evaluate(() => void Array.from({ length: 6 }, (_, i) => fetch(`/api/other?${i}`)));
        await until(() => all.length === 6, "took all six connections");
        assert.match(await ask({ method: "POST", timeoutMs: 500 }), /^TimeoutError/);
        await send({ method: "POST" });
        await settle(page);
        assert.equal(it.posts().length, 0);
        it.always = ({ reply }) => reply([200, "ok"]);
        for (const res of all) res.end();
        assert.equal((await came(n)).body, "ok");
        await settle(page);
        assert.equal(it.posts().length, 1);
      });
    }

    test("answers with any response, and its body as text", async (t) => {
      await start(t);
      for (const [status, statusText, body] of [
        [200, "OK", ""],
        [204, "No Content", ""],
        [200, "Fine By Me", '{"a": [1, "é"]}'],
        [400, "Bad Request", "plain text"],
        [404, "Not Found", '{"reason": "gone"}'],
        [500, "Internal Server Error", "<h1>\u0001 not JSON"],
        [503, "Service Unavailable", ""],
      ]) {
        for (const method of ["GET", "POST"]) {
          it.always = ({ res }) => res.writeHead(status, statusText, { "Content-Type": "text/plain" }).end(body);
          assert.deepEqual(await ask({ method }), { status, statusText, body });
        }
      }
    });

    test("posts JSON text as it is written", async (t) => {
      await start(t);
      it.always = ({ reply }) => reply([200, ""]);
      const texts = [
        ' {"b" : 1.50, "a": 12345678901234567890, "b": 1e999,\n\t"c": "\\u00e9é</script>\u2028\\/"}\n', '[ ]', '"text"', '"{\\"a\\":1}"', "-0.0", "null",
      ];
      for (const [n, bodyJson] of texts.entries()) {
        await ask({ method: "POST", bodyJson });
        assert.equal(it.sends.length, n + 1);
        assert.equal(it.sends[n].body, bodyJson);
        assert.equal(it.sends[n].type, "application/json");
      }
    });

    test("sends nothing that isn't JSON, and says none of it", async (t) => {
      await start(t);
      for (const bodyJson of ["", " ", "s3cret", "{", '{"a": 1,}', "{'a': 1}", '{"a": 1} {}', "NaN", "undefined", "\ufeff{}", '"a\nb"', "Note(title: 1)"]) {
        assert.equal(await ask({ method: "POST", bodyJson }), "RequestError: bodyJson must be JSON text", bodyJson);
      }
      await settle(page);
      assert.deepEqual(it.sends, []);
      assert.deepEqual(page.asked, []);
      assert.deepEqual(page.errors, []);
    });

    test("sends of an object what its app says to, once", async (t) => {
      await start(t);
      it.always = ({ reply }) => reply([201, ""]);
      assert.equal((await ask({ note: 'A "note"' })).status, 201);
      await settle(page);
      assert.equal(it.sends.length, 1);
      assert.deepEqual(JSON.parse(it.sends[0].body), { title: 'A "note"', in: { spots: [{ x: 1, y: 2.5 }, { x: -3, y: 0 }], tags: ['a "b"', ""] } });
    });

    test("follows no redirect", async (t) => {
      await start(t);
      for (const to of ["/api/there", `${elsewhere.url}/api/there`]) {
        for (const status of [302, 303, 307]) {
          for (const method of ["GET", "POST"]) {
            it.always = ({ res }) => res.writeHead(status, { Location: to }).end();
            assert.equal(await ask({ method }), `RedirectError: ${method} /api/x: redirected, which isn't followed`);
          }
        }
      }
      assert.equal(it.sends.length, 12);
      assert.deepEqual(elsewhere.sends, []);
    });

    test("tells no response from an empty one", async (t) => {
      await start(t);
      it.always = ({ res }) => res.destroy();
      for (const method of ["GET", "POST"]) assert.equal(await ask({ method }), `NetworkError: ${method} /api/x: no response`);
      it.always = ({ res }) => (res.writeHead(200), res.write("{"), setTimeout(() => res.destroy(), 50));
      assert.equal(await ask({}), "NetworkError: GET /api/x: the response, a 200, was cut off");
      await page.context().setOffline(true);
      if (mode !== "server") assert.equal(await ask({ method: "POST" }), "NetworkError: POST /api/x: no response");
    });

    test("closes a request that takes too long, its body too", async (t) => {
      await start(t);
      const responses = [];
      let trickle;
      for (const [method, plan] of [
        ["GET", ({ res }) => responses.push(res)],
        ["POST", ({ res }) => responses.push(res)],
        ["GET", ({ res }) => (responses.push(res), res.writeHead(200), (trickle = setInterval(() => res.write(" "), 20)))],
      ]) {
        it.always = plan;
        const began = Date.now();
        assert.equal(await ask({ method, timeoutMs: 400, query: method === "GET" ? { secret: ["s3cret"] } : {} }), `TimeoutError: ${method} /api/x: no whole response within 400 ms`);
        assert.ok(Date.now() - began >= 390);
        await until(() => it.sends.at(-1).cut, "closed the request");
      }
      clearInterval(trickle);
      for (const res of responses) res.end("late");
      // Closing a request undoes nothing, nor stops what is yet to be done.
      let work;
      it.always = (asked) => ({ work } = asked);
      assert.match(await ask({ method: "POST", path: "/api/sightings", timeoutMs: 100, bodyJson: '{"key": "k", "species": "Coot", "place": "pond"}' }), /^TimeoutError/);
      await until(() => it.sends.at(-1).cut, "closed the request");
      assert.equal(it.commits().length, 0);
      work();
      assert.equal(it.commits().length, 1);
      // One that answers in time isn't cut, nor heard of twice, when its time is up.
      it.always = ({ reply }) => reply([200, "quick"]);
      assert.equal((await ask({ timeoutMs: 1000 })).body, "quick");
      await page.waitForTimeout(1200);
      assert.equal((await rows(page)).length, 5);
      assert.equal(it.sends.length, 5);
      assert.deepEqual(page.errors, []);
    });
  });
}

// What the app's service is asked for itself, with no browser to tidy it first.
test("the service passes requests on to the app's host alone", async (t) => {
  const asks = (to) => {
    const it = { got: [] };
    it.server = createServer(async (req, res) => {
      it.got.push({ method: req.method, url: req.url, host: req.headers.host, body: await text(req) });
      res.writeHead(202, { "X-From": to }).end(to);
    });
    servers.push(it.server);
    return it;
  };
  const [upstream, other] = [asks("upstream"), asks("other")];
  upstream.url = await listen(upstream.server);
  other.url = await listen(other.server);
  const front = both(upstream.url);
  servers.push(front);
  const { hostname, port } = new URL(await listen(front));
  const ask = (path, method = "GET", body) =>
    new Promise((resolve, reject) => {
      const req = request({ hostname, port, path, method }, async (res) => resolve([res.statusCode, res.headers["x-from"], await text(res)]));
      req.on("error", reject).end(body);
    });

  const { host } = new URL(upstream.url);
  const fine = ["/", "/?", "/app.js", "/a%20b/%C3%A9?q=a+b&q=%2F..%2F&u=http://x.example/y?z", "/a//b?//x", "/event?visitor=1"];
  for (const url of fine) assert.deepEqual(await ask(url), [202, "upstream", "upstream"], url);
  assert.deepEqual(upstream.got, fine.map((url) => ({ method: "GET", url, host, body: "" })));
  assert.deepEqual(await ask("/event?visitor=1", "POST", "typed"), [202, "upstream", "upstream"]);
  assert.deepEqual(upstream.got.pop(), { method: "POST", url: "/event?visitor=1", host, body: "typed" });

  const there = new URL(other.url).host;
  const odd = [
    `http://${there}/`, `http://${there}/app.js?x`, `HTTP://${there}/`, `http:/${there}/`, `http:${there}`, `https://${there}/`, `//${there}/`, `//${there}`, `///${there}/`,
    `/\\${there}/`, `\\\\${there}/`, `@${there}/`, `//user@${there}/`, `http://${host}@${there}/`, `${upstream.url}/app.js`, "http://site/app.js", "//site/app.js", "http://[/", "*",
    "/a/../b", "/..", "/./a", "/a/%2e%2E/b", "/a\\b", "/a#b", "/a?b#c", "/api/../app.js", `//${there}/api/sightings`,
  ];
  const had = upstream.got.length;
  for (const method of ["GET", "POST"]) for (const url of odd) assert.equal((await ask(url, method))[0], 400, url);
  assert.equal(upstream.got.length, had);
  assert.deepEqual(other.got, []);
  // The service's own, and what comes after, are as they were.
  assert.equal((await ask("/api/sightings?place=pond"))[0], 200);
  assert.equal(upstream.got.length, had);

  for (const from of [`${upstream.url}/app/`, `${upstream.url}/?x`, `http://user@${host}`, `https://${host}`]) assert.throws(() => both(from), /must be http:/, from);
});

test("a page that posts an answer again sends no request again", async (t) => {
  const it = at.sightings.server;
  const page = await open(t, it);
  await has(page, HERON);
  await draft(page, "Coot", "pond");
  it.cuts = ["/answer", "/answer"];
  await press(page, "Save");
  await says(page, "outcome", "Saved Coot as b3.");
  await has(page, "Coot, pond");
  assert.deepEqual(it.cuts, []);
  assert.equal(it.posts().length, 1);
  assert.equal(it.reads().length, 2);
  assert.equal(it.commits().length, 1);
});
