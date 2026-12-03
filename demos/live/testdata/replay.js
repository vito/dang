// Replays DOM events against a live app compiled to JS (dang build --target
// js), as the server replays them against its runtime: prints the view's
// HTML after each, as a JSON array whose first element is the initial view.
//
//   node replay.js app.js events.json
const [bundle, eventsFile] = process.argv.slice(2);
const app = require(require("path").resolve(bundle));
const events = JSON.parse(require("fs").readFileSync(eventsFile, "utf8"));

let live = app.live;
const views = [live.html];
for (const ev of events) {
  live = live.fire(ev.version, ev.path, ev.type, ev.value ?? "", ev.checked ?? false, ev.key ?? "");
  views.push(live.html);
}
process.stdout.write(JSON.stringify(views));
