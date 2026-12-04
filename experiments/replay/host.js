// A mock of the suspend-and-replay host, driven against real compiled Dang:
// feasibility experiments for the proposal, not an implementation of it.
//
//   dang build --target js experiments/replay/app -o app.js
//   node experiments/replay/host.js app.js
//
// The app (app/main.dang) reads through IO.read and IO.mutate, @js bindings
// standing in for the proposal's $force(request): they answer from the
// step's journal, keyed by the ordinal of the effect and fingerprinted by
// its request, or throw a Suspend. step() is the host boundary: it performs
// the request, records the answer, and calls the same function again.
//
// The bundle is patched as text, the least the proposal needs of the
// runtime: $rescued (Dang's rescue) and $ffi (a @js call) let a Suspend
// through. Each scenario then says which further patch it runs with:
//   lazy=poison    the bundle as compiled
//   lazy=reset     a lazy top-level binding whose initializer suspended is
//                  unset again (jsgen.go's jsDeclLazy leaves it $INIT)
//   lazy=rollback  also unset the ones a suspended step initialized
//   random=journal Math.random answers from the journal
//   speculate=map  the runtime's map runs the elements after one that
//                  missed, and suspends on all their misses together
const fs = require("fs");

class Suspend {
  constructor(kind, req) {
    this.$suspend = true;
    this.kind = kind;
    this.req = req;
  }
}

// A replay that asked something else than the journal holds at an ordinal.
class Diverged extends Error {
  constructor(msg) {
    super(msg);
    this.$suspend = true;
    this.diverged = true;
  }
}

const source = fs.readFileSync(process.argv[2], "utf8");

function load(opts) {
  let js = source;
  const must = (from, to) => {
    if (!js.includes(from)) throw new Error("patch does not apply: " + from);
    js = js.replace(from, to);
  };
  must("function $rescued(e) {", "function $rescued(e) {\n  if (e && e.$suspend) throw e;");
  must(
    "if (e instanceof $Raised || e instanceof $Return || e instanceof $Break) throw e;\n    if (e instanceof Error) throw new $Raised($jsError(",
    "if (e instanceof $Raised || e instanceof $Return || e instanceof $Break || (e && e.$suspend)) throw e;\n    if (e instanceof Error) throw new $Raised($jsError(",
  );
  if (opts.lazy !== "poison") {
    // let x$v = $UNSET; function x() { if (x$v === $UNSET) { x$v = $INIT;
    // x$v = (() => { ... })(); } ... }
    js = js.replace(/(\w+\$\w+\$v) = \$INIT;\n(\s+)\1 = \(\(\) => \{/g, "$1 = $INIT;\n$2$1 = $lazy(() => { $1 = $UNSET; }, () => {");
    js = js.replace(/\}\)\(\);(\n\s+\} else if \(\w+\$\w+\$v === \$INIT\))/g, "});$1");
    js = js.replace(
      "// ---- compiled Dang ----",
      "function $lazy(unset, init) {\n  try {\n    const v = init();\n    globalThis.__host.initialized.push(unset);\n    return v;\n  } catch (e) {\n    unset();\n    throw e;\n  }\n}\n// ---- compiled Dang ----",
    );
  }
  if (opts.speculate === "map") {
    must(
      "    for (let i = 0; i < xs.length; i++) out[i] = f(xs[i], i);\n    return out;",
      "    let missed = null;\n    for (let i = 0; i < xs.length; i++) {\n      try {\n        out[i] = f(xs[i], i);\n      } catch (e) {\n        if (!(e && e.$suspend) || e.diverged) throw e;\n        (missed = missed || []).push(...(e.batch || [e]));\n      }\n    }\n    if (missed) throw { $suspend: true, batch: missed };\n    return out;",
    );
  }
  const host = (globalThis.__host = {
    opts,
    journal: [],
    cursor: 0,
    inStep: false,
    work: 0,
    performed: [],
    initialized: [],
    kept: null,
    force(kind, req) {
      if (!this.inStep) throw new Suspend(kind, req);
      const i = this.cursor++;
      const fp = kind + " " + req;
      if (i < this.journal.length) {
        const e = this.journal[i];
        if (e.fp !== fp) throw new Diverged(`replay diverged at effect #${i}: the journal holds "${e.fp}", the replay asked "${fp}"`);
        if (e.error) throw new Error(e.error);
        return e.value;
      }
      throw new Suspend(kind, req);
    },
  });
  const random = Math.random;
  if (opts.random === "journal") {
    Math.random = () => {
      if (!host.inStep) return random();
      const i = host.cursor++;
      if (i < host.journal.length) return host.journal[i].value;
      const value = random();
      host.journal.push({ fp: "random", value });
      return value;
    };
  }
  const app = new Function("module", js + "\nreturn Dang;")(undefined);
  return { app, host, restore: () => (Math.random = random) };
}

// The outside world: every request answers with its own text, but "fails".
function perform(host, kind, req) {
  host.performed.push(kind + " " + req);
  if (req === "fails") return { error: "the server said no" };
  return { value: "<" + req + ">" };
}

// step runs f, a call into the app, as one step: on a Suspend it performs
// the request and runs f again, from the top.
function step(host, f) {
  host.journal = [];
  host.performed = [];
  host.work = 0;
  let runs = 0;
  for (;;) {
    if (++runs > 200) throw new Error("no end to the replays");
    host.cursor = 0;
    host.inStep = true;
    const before = host.initialized.length;
    try {
      const value = f();
      return { value, runs };
    } catch (e) {
      if (!(e && e.$suspend) || e.diverged) throw e;
      if (host.opts.lazy === "rollback") {
        for (const unset of host.initialized.splice(before)) unset();
      }
      // A batch's requests go out together, journaled in the order missed.
      for (const s of e.batch || [e]) {
        host.journal.push({ fp: s.kind + " " + s.req, ...perform(host, s.kind, s.req) });
      }
    } finally {
      host.inStep = false;
    }
  }
}

function report(name, opts, run) {
  const { app, host, restore } = load(opts);
  const flags = Object.entries(opts).map(([k, v]) => k + "=" + v).join(" ");
  console.log("\n== " + name + " [" + flags + "]");
  try {
    run(app, host, (label, f) => {
      try {
        const { value, runs } = step(host, f);
        const requests = host.performed.length;
        console.log(`${label}: runs=${runs} requests=${requests} work=${host.work}`);
        return value;
      } catch (e) {
        console.log(`${label}: FAILED: ${e && e.message !== undefined ? e.message : JSON.stringify(e)}`);
        return null;
      }
    });
  } finally {
    restore();
  }
}

const fixed = { lazy: "rollback" };

// 1. The first host entry is no method call: client.js reads Dang.live, a
// lazy top-level binding, whose initializer runs update(Begin).
report("the app's first read, in update(Begin)", { lazy: "poison" }, (app, host, run) => {
  run("Dang.live", () => app.live);
});
report("the app's first read, in update(Begin)", { lazy: "reset" }, (app, host, run) => {
  const live = run("Dang.live", () => app.live);
  console.log("log:", JSON.stringify(live.app.log));
});

// 2. A lazy top-level binding first read in a step that reads again.
for (const lazy of ["reset", "rollback"]) {
  report("a lazy top-level binding, then a read", { lazy }, (app, host, run) => {
    let live = run("Dang.live", () => app.live);
    const next = run("dispatch(Lazy)", () => live.dispatch(app.Lazy()));
    if (next) console.log("log:", JSON.stringify(next.app.log));
  });
}

// 3. Cost: sequential pages, and a map of reads.
report("sequential pages (ghdash's load as direct reads)", fixed, (app, host, run) => {
  let live = run("Dang.live", () => app.live);
  for (const n of [1, 4, 8, 16, 32]) {
    run(`dispatch(Pages(${n}))`, () => live.dispatch(app.Pages(n)));
  }
  const t0 = process.hrtime.bigint();
  run("dispatch(Pages(100))", () => live.dispatch(app.Pages(100)));
  console.log(`  ${Number(process.hrtime.bigint() - t0) / 1e6}ms of CPU for it, the requests answered at once`);
});
report("a map of reads", fixed, (app, host, run) => {
  let live = run("Dang.live", () => app.live);
  for (const n of [5, 20, 100]) {
    run(`dispatch(Fan(${n}))`, () => live.dispatch(app.Fan(n)));
  }
});

// Speculation: collecting the misses of a map's elements. One read per
// element journals in order; two don't, under ordinals.
report("a map of reads, misses collected", { ...fixed, speculate: "map" }, (app, host, run) => {
  let live = run("Dang.live", () => app.live);
  run("dispatch(Fan(100))", () => live.dispatch(app.Fan(100)));
  run("dispatch(Fan2(3))", () => live.dispatch(app.Fan2(3)));
});

// Events queued behind a step: the page keeps showing the view the step
// began with, so the events typed meanwhile all name its version, and the
// runtime remembers 16 views (component.dang's remembered).
report("20 input events queued behind one step", fixed, (app, host, run) => {
  let live = run("Dang.live", () => app.live);
  const html = live.html;
  const version = Number(/data-version="(\d+)"/.exec(html)[1]);
  const path = /<input[^>]*data-path="([^"]*)"/.exec(html)[1];
  live = run("dispatch(Pages(8)), the step in flight", () => live.dispatch(app.Pages(8)));
  for (let k = 1; k <= 20; k++) live = live.fire(version, path, "input", "x".repeat(k), false, "");
  console.log(`typed 20 characters; the app's text holds ${live.app.text.length}`);
});

// 4. Exactly once: mutations around a rescued raise and a rescued failing
// read; commands emitted around a read.
report("mutations, rescues and a failing read", fixed, (app, host, run) => {
  let live = run("Dang.live", () => app.live);
  const next = run("dispatch(Mut)", () => live.dispatch(app.Mut()));
  console.log("performed:", JSON.stringify(host.performed));
  console.log("log:", JSON.stringify(next.app.log));
});
report("commands emitted around a read, and a read in view", fixed, (app, host, run) => {
  let live = run("Dang.live", () => app.live);
  live = run("dispatch(Emit)", () => live.dispatch(app.Emit()));
  console.log("commands:", live.commands, "nextId:", live.nextId);
  console.log("html:", live.html);
  for (let i = 0; i < 3; i++) {
    live = run("dispatch(Noop)", () => live.dispatch(app.Noop()));
    console.log("  performed:", JSON.stringify(host.performed));
  }
});

// 5. Determinism: Random, with and without the journal's help.
for (const random of ["plain", "journal"]) {
  report("Random before a read", { ...fixed, random }, (app, host, run) => {
    let live = run("Dang.live", () => app.live);
    const next = run("dispatch(Rand)", () => live.dispatch(app.Rand()));
    if (next) console.log("log:", JSON.stringify(next.app.log), "performed:", JSON.stringify(host.performed));
  });
}

// 6. @js bindings: state the journal doesn't see, JS that catches, JS that
// keeps a callback.
report("a stateful @js binding", fixed, (app, host, run) => {
  let live = run("Dang.live", () => app.live);
  const next = run("dispatch(Tick)", () => live.dispatch(app.Tick()));
  console.log("log:", JSON.stringify(next.app.log), "(the binding was called once per run)");
});
report("a @js binding that catches what its callback throws", fixed, (app, host, run) => {
  let live = run("Dang.live", () => app.live);
  const next = run("dispatch(Safe)", () => live.dispatch(app.Safe()));
  console.log("log:", JSON.stringify(next.app.log), "performed:", JSON.stringify(host.performed));
});
report("a @js binding that keeps its callback", fixed, (app, host, run) => {
  let live = run("Dang.live", () => app.live);
  run("dispatch(Keep)", () => live.dispatch(app.Keep()));
  try {
    console.log("later, from JS:", host.kept("z"));
  } catch (e) {
    console.log("later, from JS: threw", e instanceof Suspend ? `Suspend(${e.kind} ${e.req}) with no step to catch it` : e);
  }
});
