// The JS side of app.dang's `lookup`: a read that waits without the compiled
// code knowing. The journal holds the answers of the run being replayed, by
// position; a read past its end isn't answered yet, so it unwinds the whole
// synchronous stack to the host (driver.js), which answers it and runs the
// same step again.
//
// The unwind is the runtime's $Break with an id no call catches: a binding
// module is inlined in the bundle, so it sees the runtime, and $Break already
// passes through `rescue`, $ffi and the handler stack's finally blocks. A real
// implementation would add a $Suspend beside $Return and $Break.
const journal = (globalThis.__dangJournal ??= { log: [], pos: 0 });

export function lookup(key) {
  if (journal.pos < journal.log.length) {
    const entry = journal.log[journal.pos++];
    if (entry.key !== key) throw new Error("replay diverged: asked " + key + ", journal has " + entry.key);
    return entry.value;
  }
  throw new $Break(-1, { key });
}
