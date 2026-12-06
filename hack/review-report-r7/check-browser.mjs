// Loads dist/index.html in headless Chromium (Playwright) at laptop and phone
// widths and reports script errors, horizontal overflow, and tables that need
// to scroll. It also loads the page the way gistpreview does (document.write
// into a loaded page) and checks the tables still render.
// Run in a Playwright image: npm install playwright@<image version> && node check-browser.mjs
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";
import { chromium } from "playwright";

const dir = path.dirname(fileURLToPath(import.meta.url));
const file = path.join(dir, "dist/index.html");
const html = fs.readFileSync(file, "utf8");
const browser = await chromium.launch();
const problems = [];
const SCORES = 14, CARDS = 12;

const measure = () => {
  const q = (s) => document.querySelectorAll(s).length;
  const wide = [...document.querySelectorAll(".tablewrap")].filter((w) => w.scrollWidth > w.clientWidth + 1)
    .map((w) => (w.querySelector("table").id || w.closest("[id]")?.id || "?") + " " + w.scrollWidth + ">" + w.clientWidth);
  const pres = [...document.querySelectorAll("pre")].filter((p) => p.offsetParent && p.scrollWidth > p.clientWidth + 1).length;
  const closed = document.documentElement.scrollWidth - window.innerWidth;
  for (const d of document.querySelectorAll("details")) d.open = true;
  return {
    overflowX: closed,
    height: document.documentElement.scrollHeight,
    rows: { scores: q("#scores tr"), areas: q("#areas tr"), tracks: q("#tracktable tr"), followup: q("#fugrid tr"), targets: q("#ttable tr"), grid: q("#tgrid tr"), calls: q("#cgrid tr"), cards: q("#cards .rc") },
    wideTables: wide.length, wide: wide.slice(0, 6), presThatScroll: pres,
    sticksOut: [...document.querySelectorAll("main *")].filter((e) => e.getBoundingClientRect().right > window.innerWidth + 1 && !e.closest(".tablewrap, pre"))
      .slice(0, 4).map((e) => e.tagName + "." + e.className + "#" + e.id + " " + e.textContent.slice(0, 40)),
    overflowXOpen: document.documentElement.scrollWidth - window.innerWidth,
    emptyFills: [...document.querySelectorAll("[data-v], [data-t], [data-snip]")].filter((e) => !e.textContent.trim()).length,
    dotsOutside: [...document.querySelectorAll("#scores .dot")].filter((d) => { const r = d.getBoundingClientRect(), t = d.closest(".trk").getBoundingClientRect(); return r.left < t.left - 14 || r.right > t.right + 14; }).length,
  };
};

for (const [w, h, scheme] of [[1280, 800, "light"], [1440, 900, "dark"], [1024, 768, "light"], [768, 1024, "light"], [390, 844, "light"]]) {
  const page = await browser.newPage({ viewport: { width: w, height: h }, colorScheme: scheme });
  const errs = [];
  page.on("pageerror", (e) => errs.push("pageerror: " + e.message));
  page.on("console", (m) => { if (m.type() === "error") errs.push("console: " + m.text()); });
  page.on("request", (r) => { if (!r.url().startsWith("file:")) errs.push("network request: " + r.url()); });
  await page.goto(pathToFileURL(file).href);
  const m = await page.evaluate(measure);
  console.log(`${w}x${h} ${scheme}:`, JSON.stringify(m));
  if (errs.length) problems.push(...errs.map((e) => `${w}: ${e}`));
  if (m.overflowX > 0 || m.overflowXOpen > 0) problems.push(`${w}: page overflows horizontally by ${Math.max(m.overflowX, m.overflowXOpen)}px`);
  if (m.emptyFills || m.dotsOutside) problems.push(`${w}: ${m.emptyFills} empty fills, ${m.dotsOutside} dots outside their track`);
  if (m.rows.scores !== SCORES || m.rows.cards !== CARDS) problems.push(`${w}: tables not populated`);
  await page.close();
}

// gistpreview: the host page is loaded, then the gist's HTML is written into it.
{
  const page = await browser.newPage({ viewport: { width: 1280, height: 800 } });
  const errs = [];
  page.on("pageerror", (e) => errs.push(e.message));
  await page.goto("about:blank");
  await page.evaluate((h) => { document.write(h); }, html);
  const m = await page.evaluate(() => ({ scores: document.querySelectorAll("#scores tr").length, cards: document.querySelectorAll("#cards .rc").length, snips: document.querySelectorAll("figure.snip").length }));
  console.log("document.write (as gistpreview loads it):", JSON.stringify(m), errs.length ? errs : "no errors");
  if (errs.length || m.scores !== SCORES || m.cards !== CARDS) problems.push("document.write route failed");
}
await browser.close();
if (problems.length) { console.error("PROBLEMS:\n" + problems.join("\n")); process.exit(1); }
console.log("ok");
