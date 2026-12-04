// Unwind-and-replay: runs compiled Dang that waits, in direct style, on a
// host that can't block (a browser's main thread), with the compiler's
// output unchanged: no async functions, no generators, no marker.
//
//   node driver.js program <bundle.js>   a script: replays the whole program
//   node driver.js host <bundle.js>      a live app: replays one dispatch
//
// A read whose answer isn't journaled throws out of the synchronous run (see
// wait.mjs). The host answers it (here, a timer standing for fetch), appends
// the answer to the journal, and runs the same step again from the start:
// the reads before it answer from the journal, so the run gets one read
// further each time. That is sound because a step is a pure function of an
// immutable value: `live.fire(...)` either returns the next runtime or
// throws, and nothing of a run that threw is kept. What a step does besides
// (printing, here) is journaled the same way, so it happens once.
const path = require("path");
const [mode, bundleArg] = process.argv.slice(2);
const bundle = path.resolve(bundleArg);

const journal = (globalThis.__dangJournal = { log: [], pos: 0 });
const stats = { runs: 0, waits: 0 };

// The host's side of a read: asynchronous, like fetch.
const answer = (req) =>
  new Promise((resolve) => setTimeout(() => resolve({ key: req.key, value: "<" + req.key + ">" }), 1));

// suspended reports the read a run stopped at, if that's why it threw.
const suspended = (e) => (e && e.constructor && e.constructor.name === "$Break" && e.id === -1 ? e.value : null);

// replay runs step until it completes, answering one read per run.
async function replay(step) {
  journal.log = [];
  for (;;) {
    journal.pos = 0;
    stats.runs++;
    try {
      return step();
    } catch (e) {
      const req = suspended(e);
      if (!req) throw e;
      stats.waits++;
      journal.log.push(await answer(req));
    }
  }
}

async function program() {
  // The whole script is the step: each run loads it afresh. What it printed
  // in earlier runs isn't printed again.
  const log = console.log;
  let printed = 0;
  await replay(() => {
    let n = 0;
    console.log = (s) => {
      if (n++ >= printed) {
        printed++;
        log(s);
      }
    };
    delete require.cache[bundle];
    require(bundle);
  });
  console.log = log;
}

async function host() {
  // As pkg/live/client.js drives the runtime, with the events queued behind
  // a dispatch that waits, as the server's runtime queues them.
  // The first view waits too. Each run loads the bundle afresh: a lazy
  // top-level binding whose initializer throws stays "initializing" (the
  // compiled code never resets it), so a second read of Dang.live would
  // raise "cycle initializing live" instead of running it again.
  let live = await replay(() => {
    delete require.cache[bundle];
    return require(bundle).live;
  });
  const show = async () => {
    console.log(await replay(() => live.html));
  };
  await show();
  const events = [
    [0, "0", "click"],
    [1, "1", "click"],
    [2, "0", "click"],
  ];
  for (const [version, at, type] of events) {
    // One dispatch: the update and the view it renders, which must agree.
    const [next, html] = await replay(() => {
      const l = live.fire(version, at, type, "", false, "");
      return [l, l.html];
    });
    live = next;
    console.log(html);
    console.log(live.commands);
  }
}

(mode === "program" ? program() : host())
  .then(() => console.error(`${mode}: ${stats.runs} runs for ${stats.waits} waits`))
  .catch((e) => {
    console.error(e);
    process.exit(1);
  });
