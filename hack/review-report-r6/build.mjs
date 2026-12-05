// Builds dist/index.html: page.html with the eleven review files and
// synthesis.json embedded as data. Run from this directory: node build.mjs
//
// It also checks the hand-written parts against the data, and fails on:
//   - a target, defect group, call pick or "lower" theme that points at a
//     reviewer, rank or index that doesn't exist;
//   - a defect or a non-null call that no group or category covers;
//   - a <q data-r="reviewer"> quote that isn't verbatim in that reviewer's file;
//   - a data-snip reference that doesn't exist.
// Then it prints the computed scores, counts and tallies for cross-checking.
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const dir = path.dirname(fileURLToPath(import.meta.url));
const read = (p) => fs.readFileSync(path.join(dir, p), "utf8");
const S = JSON.parse(read("synthesis.json"));
delete S._comment;
const R = S.reviewers.map((m) => JSON.parse(read(`reviews/${m.id}.json`)));
const by = Object.fromEntries(R.map((r) => [r.reviewer, r]));
const ids = S.reviewers.map((m) => m.id);
const errors = [];
const need = (ok, msg) => { if (!ok) errors.push(msg); };

for (const m of S.reviewers) need(by[m.id], `no review file for ${m.id}`);
need(new Set(R.map((r) => r.tip)).size === 1, "reviewers disagree on the tip");

// targets
const used = new Set();
for (const t of S.targets) {
  for (const [id, ranks] of Object.entries(t.members)) {
    need(by[id], `target ${t.id}: unknown reviewer ${id}`);
    for (const k of ranks) {
      need(by[id]?.raise.some((x) => x.rank === k), `target ${t.id}: ${id} has no rank ${k}`);
      used.add(`${id}#${k}`);
    }
  }
  if (t.defect) need(S.defects.some((d) => d.id === t.defect), `target ${t.id}: unknown defect group ${t.defect}`);
  for (const s of t.snips || []) checkSnip(s, `target ${t.id}`);
}
function checkSnip(s, where) {
  const i = s.lastIndexOf(":"), id = s.slice(0, i), n = +s.slice(i + 1);
  need(by[id]?.snippets[n], `${where}: no snippet ${s}`);
}

// defects: every one in at least one group
const covered = new Set();
for (const d of S.defects) {
  for (const [id, idxs] of Object.entries(d.members)) {
    for (const i of idxs) {
      need(by[id]?.defects[i], `defect group ${d.id}: ${id} has no defect ${i}`);
      covered.add(`${id}#${i}`);
    }
  }
  const i = d.show.lastIndexOf(":"), id = d.show.slice(0, i), n = +d.show.slice(i + 1);
  need(d.members[id]?.includes(n), `defect group ${d.id}: show ${d.show} is not a member`);
}
for (const r of R) r.defects.forEach((_, i) => need(covered.has(`${r.reviewer}#${i}`), `defect ${r.reviewer}#${i} is in no group`));

// calls
for (const id of ids) {
  for (const c of S.calls.order) {
    const own = by[id].calls[c], p = S.calls.picks[id]?.[c];
    need(!!own === !!p, `call ${c}: ${id} pick and classification disagree on null`);
    if (p) need(S.calls.defs[c].cats[p[0]], `call ${c}: ${id} has unknown category ${p[0]}`);
  }
}

// lower themes, ceilings
for (const g of S.lower) for (const [id, i] of Object.entries(g.members)) need(by[id]?.lower[i] != null, `lower "${g.title}": ${id} has no item ${i}`);
for (const c of S.ceilings) for (const id of c.members) need(by[id], `ceiling ${c.id}: unknown reviewer ${id}`);

// page: quotes and snippet references
let html = read("page.html");
const unent = (s) => s.replace(/&quot;/g, '"').replace(/&lt;/g, "<").replace(/&gt;/g, ">").replace(/&amp;/g, "&");
const strings = (v, out = []) => {
  if (typeof v === "string") out.push(v);
  else if (v && typeof v === "object") for (const x of Object.values(v)) strings(x, out);
  return out;
};
let quotes = 0;
for (const m of html.matchAll(/<q data-r="([^"]+)">([\s\S]*?)<\/q>/g)) {
  quotes++;
  const text = unent(m[2]);
  need(by[m[1]] && strings(by[m[1]]).some((s) => s.includes(text)), `quote not verbatim in ${m[1]}: ${text}`);
}
for (const m of html.matchAll(/data-snip="([^"]+)"/g)) checkSnip(m[1], "page");

if (errors.length) {
  console.error(errors.join("\n"));
  process.exit(1);
}

// Embedded in <script type="application/json">: "<" is escaped so no "</script>"
// or "<!--" can end or confuse the element.
const embed = (o) => JSON.stringify(o).replace(/</g, "\\u003c");
html = html.replace("/*REVIEWS*/", () => embed(R)).replace("/*SYNTHESIS*/", () => embed(S));
fs.mkdirSync(path.join(dir, "dist"), { recursive: true });
fs.writeFileSync(path.join(dir, "dist/index.html"), html);

// Report, for cross-checking against results/outside-review-round6.
const mean = (xs) => (xs.reduce((a, b) => a + b, 0) / xs.length).toFixed(2);
const label = (id) => S.reviewers.find((m) => m.id === id).label;
console.log(`dist/index.html: ${Buffer.byteLength(html)} bytes; ${quotes} quotes verified verbatim`);
console.log("\nscores (r4 r5 r6 ceiling):");
for (const r of R) { const o = r.scores.overall; console.log(`  ${r.reviewer.padEnd(15)} ${o.round4 ?? "-"} ${o.round5 ?? "-"} ${o.round6} ${r.ceiling.score}`); }
for (const k of ["round4", "round5", "round6"]) { const xs = R.map((r) => r.scores.overall[k]).filter((x) => x != null); console.log(`  mean ${k}: ${mean(xs)} (n=${xs.length})`); }
console.log("\narea means:");
for (const a of ["language", "graphql", "live-host", "js-backend", "docs", "landability"]) { const xs = R.map((r) => r.scores.areas[a]).filter((x) => x != null); console.log(`  ${a.padEnd(12)} ${mean(xs)} (n=${xs.length})`); }
console.log("\ntargets (listed by; best overall_after):");
for (const t of S.targets) {
  const rows = Object.entries(t.members).map(([id, ks]) => [id, Math.max(...ks.map((k) => by[id].raise.find((x) => x.rank === k).overall_after))]);
  const found = t.defect ? Object.keys(S.defects.find((d) => d.id === t.defect).members).length : "-";
  console.log(`  ${t.id.padEnd(12)} ${rows.length}  defect found by ${found}  ${rows.sort((a, b) => b[1] - a[1]).map(([id, v]) => `${label(id)} ${v}`).join(", ")}`);
}
console.log("\nsingle-reviewer changes:", R.reduce((n, r) => n + r.raise.filter((x) => !used.has(`${r.reviewer}#${x.rank}`)).length, 0), "of", R.reduce((n, r) => n + r.raise.length, 0));
console.log("\ndefect groups (reviewers; reports):");
for (const d of S.defects) console.log(`  ${d.id.padEnd(12)} ${Object.keys(d.members).length}; ${Object.values(d.members).flat().length}`);
console.log("\nopen calls:");
for (const c of S.calls.order) {
  const n = {};
  for (const id of ids) { const p = S.calls.picks[id][c]; const k = p ? p[0] : "no view"; (n[k] ||= []).push(label(id)); }
  console.log(`  ${c}: ` + Object.entries(n).map(([k, v]) => `${k} ${v.length}${v.length < 6 ? " (" + v.join(", ") + ")" : ""}`).join("; "));
}
console.log("\nwould lower:");
for (const g of S.lower) console.log(`  ${Object.keys(g.members).length}  ${g.title}`);
