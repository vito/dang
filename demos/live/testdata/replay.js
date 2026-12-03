// Replays DOM events against a live app compiled to JS (dang build --target
// js), as the server replays them against its runtime, performing the
// commands it sends as the client does, with storage in memory: prints, as a
// JSON array, the view's HTML after each event and answer ("view ...") and
// each command performed ("cmd module.name args"), in order.
//
//   node replay.js app.js script.json
//
// script.json is {"storage": {key: value}, "events": [...]}. Time is fake,
// as in js_test.go's fakeHost: now answers with a clock that only a "timer"
// event moves, firing the oldest timer armed.
const [bundle, scriptFile] = process.argv.slice(2);
const app = require(require("path").resolve(bundle));
const script = JSON.parse(require("fs").readFileSync(scriptFile, "utf8"));
const storage = new Map(Object.entries(script.storage || {}));
const fakeClockStart = 1795874591250; // 2026-11-28T14:03:11.250Z
const fakeClockOffset = -300;
let clock = fakeClockStart;
const timers = [];

let live = app.live;
const log = [];
const render = () => {
  log.push("view " + live.html);
  for (const cmd of JSON.parse(live.commands)) {
    log.push("cmd " + cmd.module + "." + cmd.name + " " + cmd.args);
    const args = JSON.parse(cmd.args);
    switch (cmd.module + "." + cmd.name) {
      case "storage.load":
        live = live.answer(cmd.id, JSON.stringify(storage.has(args.key) ? storage.get(args.key) : null));
        render();
        break;
      case "storage.save":
        storage.set(args.key, args.value);
        break;
      case "time.now":
        live = live.answer(cmd.id, JSON.stringify({ time: new Date(clock).toISOString(), offsetMinutes: fakeClockOffset }));
        render();
        break;
      case "time.after":
        timers.push({ id: cmd.id, ms: args.ms });
        break;
      case "dom.focus":
        break;
      default:
        throw new Error("unknown command " + JSON.stringify(cmd));
    }
  }
};
render();
for (const ev of script.events || []) {
  if (ev.type === "timer") {
    const timer = timers.shift();
    if (!timer) throw new Error("no timer to fire");
    clock += Math.max(0, timer.ms);
    live = live.answer(timer.id, "null");
    render();
    continue;
  }
  live = live.fire(ev.version, ev.path, ev.type, ev.value ?? "", ev.checked ?? false, ev.key ?? "");
  render();
}
process.stdout.write(JSON.stringify(log));
