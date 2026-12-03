// Drives a live demo in a browser and measures it, whether the app runs on
// the server (dang serve --server) or compiled to JS in the page (dang
// serve):
//
//   dang serve demos/live/todo &
//   node e2e.js http://localhost:8080 todo
//
// (todo, counters, ghdash, or search, which queries tests/gqlserver.) ghdash
// expects the fake GitHub's data: serve it with demos/live/fakegithub/serve,
// and point the app at it (GITHUB_GRAPHQL_URL=http://localhost:8081/graphql
// GITHUB_TOKEN=fake-token).
//
// Prints JSON: startup timings and per-update latencies (event dispatched to
// DOM updated). Needs playwright (npm i playwright@1.49.0).
const { chromium } = require("playwright");
const [base, app] = process.argv.slice(2);

const assert = (cond, msg) => {
  if (!cond) throw new Error("assertion failed: " + msg);
};

// measure dispatches n events built by make(i) and resolves with each one's
// latency until the page's DOM changed.
const measure = (page, n, make) =>
  page.evaluate(
    async ({ n, make }) => {
      const root = document.getElementById("app");
      const fire = new Function("i", make);
      const times = [];
      for (let i = 0; i < n; i++) {
        const changed = new Promise((resolve) => {
          const mo = new MutationObserver(() => {
            mo.disconnect();
            resolve();
          });
          mo.observe(root, { subtree: true, childList: true, characterData: true, attributes: true });
        });
        const t0 = performance.now();
        fire(i);
        await changed;
        times.push(performance.now() - t0);
      }
      return times;
    },
    { n, make },
  );

const summarize = (xs) => {
  const s = [...xs].sort((a, b) => a - b);
  const at = (q) => s[Math.min(s.length - 1, Math.floor(q * s.length))];
  return { n: s.length, median: +at(0.5).toFixed(3), p90: +at(0.9).toFixed(3), max: +s[s.length - 1].toFixed(3) };
};

(async () => {
  const browser = await chromium.launch();
  const page = await browser.newPage();
  const errors = [];
  page.on("pageerror", (e) => errors.push(String(e)));
  page.on("console", (m) => m.type() === "error" && errors.push(m.text()));

  const result = { app };
  // Startup: a cold load, then warm loads (the browser caches nothing
  // between them but the HTTP connection).
  const loads = [];
  for (let i = 0; i < 6; i++) {
    await page.goto(base, { waitUntil: "load" });
    await page.waitForSelector("#app section");
    if (app === "search") {
      // Its first queries answered, so that leaving cancels none.
      await page.waitForSelector(".posts li");
    } else if (app === "ghdash") {
      // Its data loaded: two pages of open PRs, then the merge history.
      await page.waitForSelector(".histogram-day");
    }
    loads.push(
      await page.evaluate(() => {
        const nav = performance.getEntriesByType("navigation")[0];
        const appjs = performance.getEntriesByType("resource").find((r) => r.name.endsWith("/app.js"));
        return {
          domContentLoaded: nav.domContentLoadedEventEnd,
          load: nav.loadEventEnd,
          rendered: window.dangStats ? window.dangStats.ready : nav.domContentLoadedEventEnd,
          firstRender: window.dangStats ? window.dangStats.start : null,
          htmlBytes: nav.transferSize,
          appBytes: appjs ? appjs.transferSize : 0,
        };
      }),
    );
  }
  result.startup = { cold: loads[0], warmRenderedMedian: summarize(loads.slice(1).map((l) => l.rendered)).median };

  if (app === "todo") {
    // The flow a person would go through.
    await page.fill(".new-todo", "buy milk");
    await page.press(".new-todo", "Enter");
    await page.waitForSelector("label:text-is('buy milk')");
    await page.fill(".new-todo", "walk the dog");
    await page.press(".new-todo", "Enter");
    await page.waitForSelector("label:text-is('walk the dog')");
    assert((await page.inputValue(".new-todo")) === "", "draft cleared");
    await page.click("li:has-text('buy milk') input[type=checkbox]");
    await page.waitForSelector("li.done:has-text('buy milk')");
    assert((await page.textContent("footer span")) === "1 item left", "1 item left");
    await page.click("nav button:text-is('active')");
    await page.waitForFunction(() => document.querySelectorAll(".todo-list li").length === 1);
    await page.click("nav button:text-is('done')");
    await page.waitForSelector(".todo-list li.done");
    await page.click("nav button:text-is('all')");
    await page.waitForFunction(() => document.querySelectorAll(".todo-list li").length === 2);
    await page.dblclick("label:text-is('walk the dog')");
    await page.waitForSelector("li.done:has-text('walk the dog')");
    await page.click("button:text-is('Clear done')");
    await page.waitForFunction(() => document.querySelectorAll(".todo-list li").length === 0);
    await page.fill(".new-todo", "x");
    await page.press(".new-todo", "Enter");
    await page.waitForSelector("label:text-is('x')");
    // The × shows on hover.
    await page.hover("li:has-text('x')");
    await page.dblclick("li:has-text('x') button.destroy");
    await page.waitForFunction(() => document.querySelectorAll(".todo-list li").length === 0);
    result.flow = "ok";

    // Per-update latency: typing into an empty list, then toggling in a
    // list of 100.
    result.typeEmpty = summarize(
      await measure(page, 200, `const el = document.querySelector(".new-todo"); el.value = "draft " + i; el.dispatchEvent(new Event("input", { bubbles: true }));`),
    );
    // Wait for each todo: on the server, events typed faster than it
    // answers leave the page's view behind, and once it is more versions
    // behind than the runtime remembers, its events are dropped.
    const addStart = Date.now();
    for (let i = 0; i < 100; i++) {
      await page.fill(".new-todo", "todo " + i);
      await page.press(".new-todo", "Enter");
      await page.waitForFunction((n) => document.querySelectorAll(".todo-list li").length === n, i + 1, { timeout: 60000 });
    }
    result.add100Ms = Date.now() - addStart;
    result.toggle100 = summarize(
      await measure(page, 200, `document.querySelectorAll(".todo-list input[type=checkbox]")[i % 100].click();`),
    );
    result.type100 = summarize(
      await measure(page, 200, `const el = document.querySelector(".new-todo"); el.value = "draft " + i; el.dispatchEvent(new Event("input", { bubbles: true }));`),
    );
  } else if (app === "ghdash") {
    const count = () => page.textContent("#mine-card h2 .count");
    assert((await count()) === "· 27", "27 open PRs");
    // A stack's refresh button reloads its repository; the refresh button
    // everything.
    await page.click(".stack-refresh >> nth=0");
    await page.waitForSelector(".stack-refresh:not([disabled]) >> nth=0");
    assert((await count()) === "· 27", "27 open PRs after a repository's refresh");
    await page.click("#refresh-btn");
    await page.waitForSelector("#refresh-btn:not([disabled])");
    assert((await count()) === "· 27", "27 open PRs after a refresh");
    await page.click(".tile[data-filter=attention]");
    await page.waitForSelector(".tile.active[data-filter=attention]");
    assert((await count()) === "· 8", "8 need attention");
    await page.click(".tile[data-filter=attention]");
    await page.waitForSelector(".tile.active[data-filter=all]");
    await page.fill("#q", "dang js");
    await page.waitForFunction(() => document.querySelector("#mine-card h2 .count").textContent === "· 4");
    await page.fill("#q", "");
    await page.waitForFunction(() => document.querySelector("#mine-card h2 .count").textContent === "· 27");
    // Clicking a row shows its details; clicking them doesn't hide them,
    // and clicking its link doesn't either.
    // (The version moves on anyway: the clock ticks every second.)
    const row = ".pr[data-key='dagger/dagger#11482']";
    await page.click(`${row} .num`);
    await page.waitForSelector(`${row} .details`);
    await page.click(`${row} .details .k`);
    await page.evaluate((row) => document.querySelector(`${row} a.title`).addEventListener("click", (e) => e.preventDefault()), row);
    await page.click(`${row} a.title`);
    await page.waitForTimeout(1500);
    assert((await page.$(`${row} .details`)) !== null, "clicking the details or the link keeps them shown");
    await page.click(`${row} .num`);
    await page.waitForFunction(() => !document.querySelector(".pr[data-key='dagger/dagger#11482'] .details"));
    await page.uncheck("#show-merged");
    await page.waitForSelector("#merged-card[hidden]", { state: "attached" });
    await page.check("#show-merged");
    await page.waitForSelector("#merged-card:not([hidden])");
    result.flow = "ok";

    // Per-update latency: expanding and collapsing a row, toggling a tile,
    // and typing a search.
    result.expand = summarize(
      await measure(page, 100, `document.querySelector(".pr[data-key='dagger/dagger#11482'] .num").click();`),
    );
    result.tile = summarize(await measure(page, 100, `document.querySelector(".tile[data-filter=ready]").click();`));
    result.search = summarize(
      await measure(page, 100, `const el = document.querySelector("#q"); el.value = ["dang", "js", ""][i % 3]; el.dispatchEvent(new Event("input", { bubbles: true }));`),
    );
  } else if (app === "search") {
    // Queries: on the server, or posted to the host's proxy from the page.
    await page.waitForSelector("h1:text-is('John Doe on 1.0.0')");
    await page.waitForSelector(".posts li:text-is('First Post')");
    await page.fill("form input", "o");
    await page.press("form input", "Enter");
    await page.waitForSelector("p:text-is('7 found')");
    assert((await page.textContent(".hits li:nth-child(3)")) === "post: Second Post by Jane Smith", "a post found");
    await page.click("button:text-is('Break')");
    await page.waitForSelector("p.error:text-is('Failed: this field always fails')");
    await page.click("button:text-is('More')");
    await page.waitForFunction(() => document.querySelectorAll(".posts li").length === 2);
    result.flow = "ok";
  } else {
    await page.click("li:nth-child(1) button:text-is('+')");
    await page.waitForSelector("span:text-is('apples: 1')");
    await page.fill("form input", "plums");
    await page.press("form input", "Enter");
    await page.waitForSelector("span:text-is('plums: 0')");
    await page.click("li:nth-child(3) button:text-is('−')");
    await page.waitForSelector("p:text-is('Total: 0')");
    result.flow = "ok";
    result.click = summarize(
      await measure(page, 300, `document.querySelectorAll("li button")[(i % 3) * 2 + 1].click();`),
    );
  }
  result.inPage = await page.evaluate(() => {
    if (!window.dangStats) return null;
    const u = window.dangStats.updates;
    if (u.length === 0) return { updates: 0 };
    const med = (k) => {
      const s = u.map((x) => x[k]).sort((a, b) => a - b);
      return +s[Math.floor(s.length / 2)].toFixed(3);
    };
    return { updates: u.length, fireMedian: med("fire"), htmlMedian: med("html"), morphMedian: med("morph") };
  });
  result.errors = errors;
  console.log(JSON.stringify(result, null, 1));
  await browser.close();
})().catch((e) => {
  console.error(e);
  process.exit(1);
});
