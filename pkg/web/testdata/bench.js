// Measures a web app compiled to JS without a browser: how long the bundle
// takes to load and render its first view, and how long one update (fire,
// then html) takes, as the page's script does it.
//
//   node bench.js todo.js todo
//   node bench.js counters.js counters
const [bundle, app] = process.argv.slice(2);
const path = require("path").resolve(bundle);

const t0 = process.hrtime.bigint();
const App = require(path);
let runtime = App.app;
let html = runtime.html;
const startup = Number(process.hrtime.bigint() - t0) / 1e6;

const fire = (ev) => {
  runtime = runtime.fire(ev.version, ev.path, ev.type, ev.value ?? "", ev.checked ?? false, ev.key ?? "");
  return runtime.html;
};
const v = () => runtime.version;

// time runs n updates built by make(i), returning microseconds per update.
const time = (n, make) => {
  const t = process.hrtime.bigint();
  for (let i = 0; i < n; i++) html = fire(make(i));
  return Number(process.hrtime.bigint() - t) / 1e3 / n;
};

const result = { app, startupMs: +startup.toFixed(2) };
if (app === "todo") {
  result.typeEmptyUs = +time(2000, (i) => ({ version: v(), path: "1.0", type: "input", value: "draft " + i })).toFixed(1);
  for (let i = 0; i < 100; i++) {
    fire({ version: v(), path: "1.0", type: "input", value: "todo " + i });
    fire({ version: v(), path: "1", type: "submit" });
  }
  result.toggle100Us = +time(2000, (i) => ({ version: v(), path: "2." + (i % 100) + ".0", type: "change", checked: true })).toFixed(1);
  // Split one update into its parts.
  let tf = 0n, th = 0n;
  for (let i = 0; i < 2000; i++) {
    const a = process.hrtime.bigint();
    const before = v();
    runtime = runtime.fire(before, "2." + (i % 100) + ".0", "change", "", true, "");
    if (v() !== before + 1) throw new Error("toggle wasn't handled");
    const b = process.hrtime.bigint();
    html = runtime.html;
    th += process.hrtime.bigint() - b;
    tf += b - a;
  }
  result.toggle100FireUs = +(Number(tf) / 1e3 / 2000).toFixed(1);
  result.toggle100HtmlUs = +(Number(th) / 1e3 / 2000).toFixed(1);
  result.type100Us = +time(2000, (i) => ({ version: v(), path: "1.0", type: "input", value: "draft " + i })).toFixed(1);
} else {
  result.clickUs = +time(5000, (i) => ({ version: v(), path: "1." + (i % 2) + ".0.2", type: "click" })).toFixed(1);
}
result.htmlBytes = html.length;
console.log(JSON.stringify(result));
