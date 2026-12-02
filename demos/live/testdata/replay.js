// Replays DOM events against a live app compiled to JS (dang build --target
// js), as the server replays them against its runtime, performing the
// commands it sends as the client does, with storage in memory: prints, as a
// JSON array, the view's HTML after each event and answer ("view ...") and
// each command performed ("cmd module.name args"), in order.
//
//   node replay.js app.js script.json
//
// script.json is {"storage": {key: value}, "events": [...]}.
const [bundle, scriptFile] = process.argv.slice(2);
const app = require(require("path").resolve(bundle));
const script = JSON.parse(require("fs").readFileSync(scriptFile, "utf8"));
const storage = new Map(Object.entries(script.storage || {}));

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
      case "dom.focus":
        break;
      default:
        throw new Error("unknown command " + JSON.stringify(cmd));
    }
  }
};
render();
for (const ev of script.events || []) {
  live = live.fire(ev.version, ev.path, ev.type, ev.value ?? "", ev.checked ?? false, ev.key ?? "");
  render();
}
process.stdout.write(JSON.stringify(log));
