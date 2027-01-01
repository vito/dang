// Replays DOM events against a web app compiled to JS (dang build --target
// js), as the server replays them against its runtime, performing the
// commands it sends as the client does, with storage in memory: prints, as a
// JSON array, the view's HTML after each event and answer ("view ...") and
// each command performed ("cmd module.name args"), in order.
//
//   node replay.js app.js script.json
//
// script.json is {"storage": {key: value}, "events": [...], "graphql": url,
// "clock": ms}, url the host serving the app's GraphQL proxy
// (/graphql/<import>), which the app's queries are posted to. Time is fake,
// as in js_test.go's fakeHost: now answers with a clock starting at ms that
// only a "timer" event moves, firing the oldest timer armed, or a "clock"
// one, by its value, firing nothing.
const [bundle, scriptFile] = process.argv.slice(2);
const app = require(require("path").resolve(bundle));
const script = JSON.parse(require("fs").readFileSync(scriptFile, "utf8"));
const storage = new Map(Object.entries(script.storage || {}));
const fakeClockStart = 1795874591250; // 2026-11-28T14:03:11.250Z
const fakeClockOffset = -300;
let clock = script.clock || fakeClockStart;
const timers = [];

let runtime = app.app;
const log = [];
// The answers to the commands performed, waiting for the runtime to take
// them, as client.js queues them: each a function to the next runtime. A query
// answers in its turn, before anything after it.
const queue = [];
const step = () => {
  log.push("view " + runtime.html);
  for (const cmd of JSON.parse(runtime.commands)) {
    log.push("cmd " + cmd.module + "." + cmd.name + " " + cmd.args);
    const args = JSON.parse(cmd.args);
    switch (cmd.module + "." + cmd.name) {
      case "storage.load": {
        const result = JSON.stringify({ value: storage.has(args.key) ? storage.get(args.key) : null });
        queue.push((r) => r.answer(cmd.id, result));
        break;
      }
      case "storage.save":
        storage.set(args.key, args.value);
        // fall through
      case "dom.focus":
        queue.push((r) => r.answer(cmd.id, '{"value":true}'));
        break;
      case "time.now": {
        const result = JSON.stringify({ time: new Date(clock).toISOString(), offsetMinutes: fakeClockOffset });
        queue.push((r) => r.answer(cmd.id, result));
        break;
      }
      case "time.after":
        timers.push({ id: cmd.id, ms: args.ms });
        break;
      case "graphql.query":
      case "graphql.mutation":
        queue.push(async (r) => {
          // Posted to the host's proxy, as the client posts it, once.
          const res = await fetch(script.graphql + "/graphql/" + encodeURIComponent(args.api), {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: cmd.args,
          });
          const text = await res.text();
          if (!res.ok) throw new Error("graphql " + res.status + ": " + text);
          return r.answer(cmd.id, text);
        });
        break;

      default:
        throw new Error("unknown command " + JSON.stringify(cmd));
    }
  }
};
const render = async () => {
  step();
  while (queue.length) {
    runtime = await queue.shift()(runtime);
    step();
  }
};
(async () => {
  await render();
  for (const ev of script.events || []) {
    if (ev.type === "timer") {
      const timer = timers.shift();
      if (!timer) throw new Error("no timer to fire");
      clock += Math.max(0, timer.ms);
      runtime = runtime.answer(timer.id, "null");
      await render();
      continue;
    }
    if (ev.type === "clock") {
      clock += Number(ev.value);
      continue;
    }
    runtime = runtime.fire(ev.version, ev.path, ev.type, ev.value ?? "", ev.checked ?? false, ev.key ?? "");
    await render();
  }
  process.stdout.write(JSON.stringify(log));
})().catch((err) => {
  console.error(err);
  process.exit(1);
});
