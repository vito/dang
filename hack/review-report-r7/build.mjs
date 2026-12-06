// Builds dist/index.html: page.html with the twelve round-7 review files, the
// eleven round-6 review files and synthesis.json embedded as data.
// Run from this directory: node build.mjs
//
// It also checks the hand-written parts against the data, and fails on:
//   - a reviewer without a round-7 file, or a returning one without a round-6
//     file; a round-6 overall in a round-7 file that differs from the
//     reviewer's own round-6 file; files that disagree on the tip;
//   - a target, defect group, call pick, "lower" theme or ceiling that points
//     at a reviewer, rank or index that doesn't exist;
//   - a defect or a non-null call that no group or category covers;
//   - a raise, defect or follow-up without a valid track or status;
//   - a <q data-r="reviewer"> quote (in page.html or synthesis.json) that isn't
//     verbatim in that reviewer's round-7 file, or a <q data-r6="reviewer">
//     quote that isn't verbatim in its round-6 file;
//   - a data-snip reference that doesn't exist.
// Then it prints the computed scores, counts and tallies for cross-checking
// against the chief's synthesis.
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const dir = path.dirname(fileURLToPath(import.meta.url));
const read = (p) => fs.readFileSync(path.join(dir, p), "utf8");
const S = JSON.parse(read("synthesis.json"));
delete S._comment;
const ids = S.reviewers.map((m) => m.id);
const errors = [];
const need = (ok, msg) => { if (!ok) errors.push(msg); };
const load = (round, id) => { const p = `reviews/round${round}/${id}.json`; return fs.existsSync(path.join(dir, p)) ? JSON.parse(read(p)) : null; };
const R = ids.map((id) => load(7, id));
const R6 = ids.map((id) => load(6, id)).filter(Boolean);
const by = Object.fromEntries(R.filter(Boolean).map((r) => [r.reviewer, r]));
const by6 = Object.fromEntries(R6.map((r) => [r.reviewer, r]));

for (const id of ids) need(by[id], `no round-7 file for ${id}`);
if (errors.length) { console.error(errors.join("\n")); process.exit(1); }
need(new Set(R.map((r) => r.tip)).size === 1, "round-7 reviewers disagree on the tip");
need(new Set(R6.map((r) => r.tip)).size === 1, "round-6 reviewers disagree on the tip");
for (const id of ids) {
  const o = by[id].scores.overall;
  if (o.round6 == null) { need(!by6[id], `${id} has a round-6 file but no round-6 score in its round-7 file`); continue; }
  need(by6[id], `${id} has a round-6 score but no round-6 file`);
  need(by6[id]?.scores.overall.round6 === o.round6, `${id}: round-6 overall ${o.round6} in its round-7 file, ${by6[id]?.scores.overall.round6} in its round-6 file`);
}
const TRACKS = ["language", "web"], STATUSES = ["fixed", "partly", "open", "moot"];
for (const r of R) {
  for (const t of TRACKS) need(typeof r.scores.tracks?.[t] === "number", `${r.reviewer}: no ${t} track score`);
  r.raise.forEach((x) => need(TRACKS.includes(x.track), `${r.reviewer} rank ${x.rank}: track ${x.track}`));
  r.defects.forEach((d, i) => need(TRACKS.includes(d.track), `${r.reviewer} defect ${i}: track ${d.track}`));
  r.round6_followup.forEach((f, i) => need(STATUSES.includes(f.status), `${r.reviewer} follow-up ${i}: status ${f.status}`));
  need((r.scores.overall.round6 == null) === (r.round6_followup.length === 0), `${r.reviewer}: follow-up list and round-6 score disagree`);
}

// targets
const used = new Set();
const ref = (s) => { const i = s.lastIndexOf(":"); return [s.slice(0, i), +s.slice(i + 1)]; };
const checkSnip = (s, where) => { const [id, n] = ref(s); need(by[id]?.snippets[n], `${where}: no snippet ${s}`); };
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

// defects: every one in exactly one group
const covered = {};
for (const d of S.defects) {
  for (const [id, idxs] of Object.entries(d.members)) {
    for (const i of idxs) {
      need(by[id]?.defects[i], `defect group ${d.id}: ${id} has no defect ${i}`);
      covered[`${id}#${i}`] = (covered[`${id}#${i}`] || 0) + 1;
    }
  }
  const [id, n] = ref(d.show);
  need(d.members[id]?.includes(n), `defect group ${d.id}: show ${d.show} is not a member`);
}
for (const r of R) r.defects.forEach((_, i) => need(covered[`${r.reviewer}#${i}`] === 1, `defect ${r.reviewer}#${i} is in ${covered[`${r.reviewer}#${i}`] || 0} groups`));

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

// quotes and snippet references, in the page and in the synthesis's prose
let html = read("page.html");
const prose = html + "\n" + JSON.stringify(S);
const unent = (s) => s.replace(/\\"/g, '"').replace(/&quot;/g, '"').replace(/&lt;/g, "<").replace(/&gt;/g, ">").replace(/&amp;/g, "&");
const strings = (v, out = []) => {
  if (typeof v === "string") out.push(v);
  else if (v && typeof v === "object") for (const x of Object.values(v)) strings(x, out);
  return out;
};
let quotes = 0;
for (const m of prose.matchAll(/<q data-r(6?)=\\?"([^"\\]+)\\?">([\s\S]*?)<\/q>/g)) {
  quotes++;
  const src = m[1] ? by6 : by, text = unent(m[3]);
  need(src[m[2]] && strings(src[m[2]]).some((s) => s.includes(text)), `quote not verbatim in ${m[2]}'s round-${m[1] ? 6 : 7} file: ${text}`);
}
for (const m of prose.matchAll(/data-snip=\\?"([^"\\]+)\\?"/g)) checkSnip(m[1], "page");

if (errors.length) {
  console.error(errors.join("\n"));
  process.exit(1);
}

// Embedded in <script type="application/json">: "<" is escaped so no "</script>"
// or "<!--" can end or confuse the element.
const embed = (o) => JSON.stringify(o).replace(/</g, "\\u003c");
html = html.replace("/*REVIEWS*/", () => embed(R)).replace("/*REVIEWS6*/", () => embed(R6)).replace("/*SYNTHESIS*/", () => embed(S));
fs.mkdirSync(path.join(dir, "dist"), { recursive: true });
fs.writeFileSync(path.join(dir, "dist/index.html"), html);

// Report, for cross-checking against results/outside-review-round7.
const mean = (xs) => (xs.reduce((a, b) => a + b, 0) / xs.length).toFixed(2);
const label = (id) => S.reviewers.find((m) => m.id === id).label;
console.log(`dist/index.html: ${Buffer.byteLength(html)} bytes; ${quotes} quotes verified verbatim`);
console.log("\nscores (r4 r5 r6 r7 | language web | ceiling r6 -> r7):");
for (const r of R) {
  const o = r.scores.overall, o6 = by6[r.reviewer]?.scores.overall || {};
  console.log(`  ${r.reviewer.padEnd(15)} ${o6.round4 ?? "-"} ${o6.round5 ?? "-"} ${o.round6 ?? "-"} ${o.round7} | ${r.scores.tracks.language} ${r.scores.tracks.web} | ${by6[r.reviewer]?.ceiling.score ?? "-"} -> ${r.ceiling.score}`);
}
const ret = R.filter((r) => r.scores.overall.round6 != null);
console.log(`  mean r6 (n=${ret.length}): ${mean(ret.map((r) => r.scores.overall.round6))}; mean r7 all (n=${R.length}): ${mean(R.map((r) => r.scores.overall.round7))}; returning: ${mean(ret.map((r) => r.scores.overall.round7))}`);
for (const t of TRACKS) { const xs = R.map((r) => r.scores.tracks[t]); console.log(`  ${t} track: mean ${mean(xs)}, min ${Math.min(...xs)}, max ${Math.max(...xs)}, at 7+ ${xs.filter((x) => x >= 7).length}`); }
console.log(`  moved up ${ret.filter((r) => r.scores.overall.round7 > r.scores.overall.round6).length}, same ${ret.filter((r) => r.scores.overall.round7 === r.scores.overall.round6).length}, down ${ret.filter((r) => r.scores.overall.round7 < r.scores.overall.round6).length}`);
console.log(`  ceiling mean r7: ${mean(R.map((r) => r.ceiling.score))}`);
console.log("\narea means r6 -> r7:");
for (const a of ["language", "graphql", "js-backend", "live-host", "docs", "landability"]) {
  const xs = R.map((r) => r.scores.areas[a]).filter((x) => x != null), ys = R6.map((r) => r.scores.areas[a]).filter((x) => x != null);
  console.log(`  ${a.padEnd(12)} ${mean(ys)} (n=${ys.length}) -> ${mean(xs)} (n=${xs.length})`);
}
console.log("\nround-6 follow-up:");
for (const r of ret) { const c = {}; r.round6_followup.forEach((f) => { c[f.status] = (c[f.status] || 0) + 1; }); console.log(`  ${r.reviewer.padEnd(15)} ${STATUSES.map((s) => `${s} ${c[s] || 0}`).join(", ")}`); }
{ const c = {}; ret.forEach((r) => r.round6_followup.forEach((f) => { c[f.status] = (c[f.status] || 0) + 1; })); console.log(`  total: ${STATUSES.map((s) => `${s} ${c[s] || 0}`).join(", ")}`); }
console.log("\ntargets (listed by; first-ranked by; defect only; best overall_after):");
const tsorted = S.targets.map((t, i) => ({ t, i, n: Object.keys(t.members).length })).sort((a, b) => b.n - a.n || a.i - b.i);
for (const { t, n } of tsorted) {
  const rows = Object.entries(t.members).map(([id, ks]) => [id, Math.max(...ks.map((k) => by[id].raise.find((x) => x.rank === k).overall_after)), Math.min(...ks)]);
  const only = t.defect ? Object.keys(S.defects.find((d) => d.id === t.defect).members).filter((id) => !t.members[id]) : [];
  console.log(`  ${t.id.padEnd(11)} ${n}  #1 by ${rows.filter((r) => r[2] === 1).length}  defect-only: ${only.map(label).join(", ") || "-"}  ${rows.sort((a, b) => b[1] - a[1]).map(([id, v, k]) => `${label(id)} #${k} ${v}`).join(", ")}`);
}
console.log("\nsingle-reviewer changes:", R.reduce((n, r) => n + r.raise.filter((x) => !used.has(`${r.reviewer}#${x.rank}`)).length, 0), "of", R.reduce((n, r) => n + r.raise.length, 0));
console.log("\ndefect groups (reviewers; reports):");
for (const d of S.defects) console.log(`  ${d.id.padEnd(10)} ${Object.keys(d.members).length}; ${Object.values(d.members).flat().length}`);
console.log(`  defects by track: ${TRACKS.map((t) => `${t} ${R.reduce((n, r) => n + r.defects.filter((d) => d.track === t).length, 0)}`).join(", ")}`);
console.log("\nopen calls:");
for (const c of S.calls.order) {
  const n = {};
  for (const id of ids) { const p = S.calls.picks[id][c]; const k = p ? p[0] : "no view"; (n[k] ||= []).push(label(id)); }
  console.log(`  ${c}: ` + Object.entries(n).map(([k, v]) => `${k} ${v.length}${v.length < 7 ? " (" + v.join(", ") + ")" : ""}`).join("; "));
}
console.log("\nwould lower:");
for (const g of S.lower) console.log(`  ${Object.keys(g.members).length}  ${g.title}`);
console.log("\nceilings:");
for (const c of S.ceilings) console.log(`  ${c.members.length}  ${c.title}`);
