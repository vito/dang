
// ---- checked Web calls ----
// Only the page owns a cache. A direct call (including one of the runtime's
// methods from a script) runs as usual. Enter a frame only for the runtime's
// construction of the new view, not for its updates or command processing.
let $memoStep = null;
let $memoFrame = null;

$rt.memo = () => {
  let last, pending;
  return {
    counts: null,
    take(input, runtime) {
      this.counts = { hits: 0, misses: 0, fitSkips: 0, patchSkips: 0 };
      pending = null;
      const step = $memoStep, frame = $memoFrame;
      $memoStep = { counts: this.counts, previous: last?.tree === runtime.tree ? last : null };
      $memoFrame = null;
      try {
        const next = input(runtime);
        const built = $memoStep.built;
        if (built && built.tree === next?.tree) pending = built;
        else if (next?.tree === runtime.tree) pending = $memoStep.previous;
        return next;
      } finally {
        $memoStep = step;
        $memoFrame = frame;
      }
    },
    has(v) { return pending?.roots.has(v); },
    commit() { last = pending; pending = null; },
    discard() { pending = null; },
  };
};

function $memoView(make) {
  const step = $memoStep;
  // A nested runtime renders eagerly, without borrowing this one's slots.
  const outer = $memoFrame;
  $memoStep = null;
  $memoFrame = step && { counts: step.counts, slots: [], roots: new WeakSet(), previous: step.previous?.slots };
  try {
    const tree = make();
    if (step) step.built = { tree, slots: $memoFrame.slots, roots: $memoFrame.roots };
    return tree;
  } finally {
    $memoFrame = outer;
    $memoStep = step;
  }
}

// The occurrence is a lookup hint, never evidence. The callee and every
// argument, including any reified types, have been evaluated already.
function $memoCall(site, build, ...args) {
  const frame = $memoFrame;
  if (!frame) return build(...args);
  const i = frame.slots.push(null) - 1;
  const old = frame.previous?.[i];
  if (old?.site === site && old.build === build && old.args.length === args.length && args.every((a, j) => Object.is(a, old.args[j]))) {
    frame.counts.hits++;
    frame.slots[i] = old;
    frame.roots.add(old.view);
    return old.view;
  }
  // Don't count calls inside a miss: a hit wouldn't run them. A rescued
  // exception leaves the slot empty rather than shifting later calls.
  $memoFrame = null;
  try {
    frame.counts.misses++;
    const view = build(...args);
    frame.slots[i] = { site, build, args, view };
    frame.roots.add(view);
    return view;
  } finally {
    $memoFrame = frame;
  }
}
