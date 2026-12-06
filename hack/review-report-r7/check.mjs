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

// header row(s) + 12 reviewers + summary rows; targets: header + one per target
const S = JSON.parse(doc.getElementById("synthesis").textContent);
const expectRows = { "#who": 13, "#scores": 14, "#areas": 15, "#tracktable": 15, "#trackwork": 15, "#fugrid": 14, "#ttable": 1 + S.targets.length, "#tgrid": 15, "#cgrid": 14, "#ceil": 14 };
for (const [sel, n] of Object.entries(expectRows)) {
  const got = count(sel + " tr");
  if (got !== n) problems.push(`${sel}: ${got} rows, expected ${n}`);
}
const atLeast = { "#top4 .card": 4, "#tdetail h3": S.targets.length, "#tdetail figure.snip": 20, "#singles-all tr": 20, "#cdetail details": 7, "#dlist .card": S.defects.length,
  "#lower details": S.lower.length, "#cards .rc": 12, "#scores .dot.r7": 12, "#scores .dot.r6": 11, "#scores .dot.cl": 12, "#fudetail details": 11, "#tgrid td b": 40 };
for (const [sel, n] of Object.entries(atLeast)) {
  const got = count(sel);
  if (got < n) problems.push(`${sel}: ${got}, expected at least ${n}`);
}
for (const el of doc.querySelectorAll("[data-v], [data-t], [data-snip], #tgrid-note, #singles-sum, #track-note, #fu-note, #c-note")) {
  if (!el.textContent.trim()) problems.push(`empty: ${el.outerHTML.slice(0, 60)}`);
}
for (const a of doc.querySelectorAll('a[href^="#"]')) {
  if (!doc.getElementById(a.getAttribute("href").slice(1))) problems.push(`dead anchor ${a.getAttribute("href")}`);
}
const idsSeen = {};
for (const el of doc.querySelectorAll("[id]")) { if (idsSeen[el.id]) problems.push(`duplicate id ${el.id}`); idsSeen[el.id] = 1; }
// Rendered output only: the embedded data and the reviewers' own prose may say "undefined".
for (const s of doc.querySelectorAll("script")) s.remove();
const out = doc.body.innerHTML;
for (const bad of [/>\s*undefined\s*</, /undefined(→|%|px|<\/b>|<\/sup>)/, /(→|#|>)undefined/, /\bNaN\b/, /\[object Object\]/, /Infinity/]) if (bad.test(out)) problems.push(`rendered output matches ${bad}`);
const css = doc.querySelector("style").textContent;
const ext = [...doc.querySelectorAll("link[href], img, iframe")].length + (/src=/.test(html.split("<script")[0]) ? 1 : 0) + (/@import|url\(/.test(css) ? 1 : 0);
if (ext) problems.push("page references an external resource");

const text = (id) => doc.getElementById(id).textContent.replace(/\s+/g, " ").trim();
console.log(`bytes: ${Buffer.byteLength(html)}`);
console.log(`rows: scores ${count("#scores tr")}, areas ${count("#areas tr")}, tracks ${count("#tracktable tr")}, follow-up ${count("#fugrid tr")}, targets ${count("#ttable tr")}, grid ${count("#tgrid tr")}, calls ${count("#cgrid tr")}`);
console.log(`cards ${count("#cards .rc")}, defect groups ${count("#dlist .card")}, code blocks ${count("figure.snip")}, labels ${count("figure.snip .lab")}`);
console.log("headline:", [...doc.querySelectorAll(".kpi")].map((k) => k.textContent.replace(/\s+/g, " ").trim()).join(" | "));
for (const id of ["track-note", "fu-note", "tgrid-note", "c-note"]) console.log(`${id}:`, text(id));
console.log("targets:", [...doc.querySelectorAll("#ttable tr")].slice(1).map((tr) => tr.children[1].querySelector("b").textContent + " " + tr.children[2].textContent).join(" | "));
console.log("tally row:", [...doc.querySelectorAll("#cgrid tr:last-child td")].map((td) => td.textContent).join(" | "));
if (cssNotes.length) console.log(`note: jsdom could not parse the stylesheet (${cssNotes.length}); its CSS parser predates color-mix, browsers are fine`);
if (problems.length) { console.error("PROBLEMS:\n" + problems.join("\n")); process.exit(1); }
console.log("ok: no script errors, tables populated");
