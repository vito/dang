// Loads dist/index.html in jsdom with its scripts running and checks that
// nothing threw and that the rendered tables are populated.
// Run from this directory, after build.mjs: npm install jsdom && node check.mjs
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { JSDOM, VirtualConsole } from "jsdom";

const dir = path.dirname(fileURLToPath(import.meta.url));
const html = fs.readFileSync(path.join(dir, "dist/index.html"), "utf8");
const problems = [], cssNotes = [];
const vc = new VirtualConsole();
vc.on("jsdomError", (e) => (/Could not parse CSS/.test(e.message) ? cssNotes : problems).push("jsdomError: " + e.message));
vc.on("error", (e) => problems.push("console.error: " + e));
const dom = new JSDOM(html, { runScripts: "dangerously", virtualConsole: vc });
const doc = dom.window.document;
const count = (sel) => doc.querySelectorAll(sel).length;

const expectRows = { "#who": 12, "#scores": 13, "#areas": 13, "#ttable": 13, "#tgrid": 14, "#cgrid": 13, "#ceil": 13 };
for (const [sel, n] of Object.entries(expectRows)) {
  const got = count(sel + " tr");
  if (got !== n) problems.push(`${sel}: ${got} rows, expected ${n}`);
}
const atLeast = { "#top4 .card": 4, "#traj .track": 8, "#tdetail h3": 12, "#tdetail figure.snip": 10, "#singles-big tr": 3, "#singles-all tr": 20,
  "#cdetail details": 7, "#creversals p": 2, "#dlist .card": 10, "#lower details": 12, "#cards .rc": 11, "#scores .dot.r6": 11, "#scores .dot.cl": 11 };
for (const [sel, n] of Object.entries(atLeast)) {
  const got = count(sel);
  if (got < n) problems.push(`${sel}: ${got}, expected at least ${n}`);
}
for (const el of doc.querySelectorAll("[data-v], [data-t], [data-snip], #tgrid-note, #singles-sum")) {
  if (!el.textContent.trim()) problems.push(`empty: ${el.outerHTML.slice(0, 60)}`);
}
for (const a of doc.querySelectorAll('a[href^="#"]')) {
  if (!doc.getElementById(a.getAttribute("href").slice(1))) problems.push(`dead anchor ${a.getAttribute("href")}`);
}
// Rendered output only: the embedded data and the reviewers' own prose may say "undefined".
for (const s of doc.querySelectorAll("script")) s.remove();
const out = doc.body.innerHTML;
for (const bad of [/>\s*undefined\s*</, /undefined(→|%|px|<\/b>|<\/sup>)/, /(→|#|>)undefined/, /\bNaN\b/, /\[object Object\]/]) if (bad.test(out)) problems.push(`rendered output matches ${bad}`);
const css = doc.querySelector("style").textContent;
const ext = [...doc.querySelectorAll("link[href], img, iframe")].length + (/src=/.test(html.split("<script")[0]) ? 1 : 0) + (/@import|url\(/.test(css) ? 1 : 0);
if (ext) problems.push("page references an external resource");

console.log(`bytes: ${Buffer.byteLength(html)}`);
console.log(`rows: scores ${count("#scores tr")}, areas ${count("#areas tr")}, targets ${count("#ttable tr")}, grid ${count("#tgrid tr")}, calls ${count("#cgrid tr")}`);
console.log(`cards ${count("#cards .rc")}, defect groups ${count("#dlist .card")}, code blocks ${count("figure.snip")}, labels ${count("figure.snip .lab")}`);
console.log("headline:", [...doc.querySelectorAll(".kpi")].map((k) => k.textContent.replace(/\s+/g, " ").trim()).join(" | "));
console.log("grid note:", doc.getElementById("tgrid-note").textContent);
console.log("tally row:", [...doc.querySelectorAll("#cgrid tr:last-child td")].map((td) => td.textContent).join(" | "));
if (cssNotes.length) console.log(`note: jsdom could not parse the stylesheet (${cssNotes.length}); its CSS parser predates color-mix, browsers are fine`);
if (problems.length) { console.error("PROBLEMS:\n" + problems.join("\n")); process.exit(1); }
console.log("ok: no script errors, tables populated");
