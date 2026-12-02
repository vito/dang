// Replays DOM events against a live app compiled to JS (dang build --target
// js), as the server replays them against its runtime, performing the
// commands it issues as js_test.go's fakeHost does: storage in memory, from
// the run's, and nothing to focus. A reply is delivered before the next
// event. Prints JSON: the view's HTML after each event and reply (the
// initial view first), and the calls made.
//
//   node replay.js app.js run.json
const [bundle, runFile] = process.argv.slice(2);
const app = require(require("path").resolve(bundle));
const { storage, events } = JSON.parse(require("fs").readFileSync(runFile, "utf8"));

const log = [];
const effects = {
  "live/storage": {
    load: (key) => (key in storage ? JSON.parse(storage[key]) : null),
    save: (key, value) => {
      storage[key] = JSON.stringify(value);
    },
  },
  "live/dom": { focus: () => {} },
};

let live = app.live;
const views = [live.html];
const drain = (requests) => {
  for (const req of JSON.parse(requests)) {
    log.push(`${req.module}.${req.name}${req.args}`);
    const result = effects[req.module][req.name](...JSON.parse(req.args));
    if (!req.replies) continue;
    live = live.reply(req.id, JSON.stringify(result ?? null));
    views.push(live.html);
    drain(live.requests);
  }
};
drain(live.requests);
for (const ev of events) {
  live = live.fire(ev.version, ev.path, ev.type, ev.value ?? "", ev.checked ?? false, ev.key ?? "");
  views.push(live.html);
  drain(live.requests);
}
process.stdout.write(JSON.stringify({ views, log }));
