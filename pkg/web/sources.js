// Included in commands.js only for programs using hostSource. Connections
// belong to this page on both hosts. Only the runtime knows the subscribers,
// their mappings and the position they've actually applied.
var dangConnect = (handlerFor, reason, deliver, failed, requests) => {
  const limit = 3, capacity = 256, batchSize = 64, grace = 10000, retry = 250;
  const all = new Map();
  let running = 0;
  let hidden, away = false, asleep = false, closed = false;

  // At most one turn queued or being handled per source. Yield between
  // batches, including on the compiled host. Never start another attempt
  // while a batch or even its last loss notification is outstanding.
  const schedule = (src) => {
    if (src.taking || asleep || !src.queue.length) return;
    src.taking = true;
    src.flush = setTimeout(() => {
      src.flush = null;
      // Fix the prefix when the turn joins the input queue. Signals
      // arriving later must not jump ahead of an intervening input.
      const count = Math.min(batchSize, src.queue.length);
      const take = () => {
        if (!all.has(src.id)) return null;
        // Independent snapshot answers may have converged while we
        // waited. Don't turn that transient split into another refresh.
        const signals = src.queue.splice(0, count).filter((s) => s.kind !== "conflict" || src.want.conflict);
        return signals.length ? { id: src.id, signals: JSON.stringify(signals) } : null;
      };
      deliver(take, () => {
        if (!all.has(src.id)) return;
        src.taking = false;
        if (src.queue.length < capacity / 2) release(src, true);
        schedule(src);
        fill();
      });
    }, 0);
  };
  const enqueue = (src, signal) => {
    src.queue.push(signal);
    schedule(src);
  };
  const release = (src, more) => {
    src.resumeReader?.(more);
    src.resumeReader = src.room = null;
  };
  const stop = (src) => {
    clearTimeout(src.timer);
    src.timer = null;
    const was = src.attempt;
    src.attempt = null;
    release(src, false);
    if (was) {
      running--;
      was.abort();
      // Give queued requests any slots still free after reconciliation,
      // including on suspension, terminal end or teardown.
      if (requests) Promise.resolve().then(requests.sendQueries);
    }
  };
  const discard = (src) => {
    all.delete(src.id);
    clearTimeout(src.flush);
    src.queue.length = 0;
    stop(src);
  };
  const lost = (src, data) => {
    if (!src.down) enqueue(src, { kind: "lost", data });
    src.down = true;
  };
  const connect = (src) => {
    const attempt = (src.attempt = new AbortController());
    running++;
    const current = () => src.attempt === attempt;
    const { module, name, args, resume: from } = src.want;
    src.open = false;
    const finish = (ended, why) => {
      if (!current()) return;
      stop(src);
      if (ended) {
        src.ended = { kind: "ended", data: why };
        enqueue(src, src.ended);
      } else {
        lost(src, why);
        src.timer = setTimeout(() => {
          src.timer = null;
          fill();
        }, Math.min(15000, src.wait * (0.75 + Math.random() / 2)));
        src.wait = Math.min(15000, 2 * src.wait);
      }
      fill();
    };
    const opened = () => {
      if (!current() || src.open) return;
      src.open = true;
      src.down = false;
      enqueue(src, { kind: "opened", from: src.unknown || src.want.conflict ? null : from });
      src.unknown = false;
    };
    const push = (data, id = null) => {
      if (!current()) return false;
      if (!src.open || typeof data !== "string" || (id !== null && typeof id !== "string")) {
        finish(true, "call opened(), then push text and an optional string id");
        return false;
      }
      if (src.queue.length >= capacity) {
        // An unpaced reader. Drain and reconnect, but don't loop forever
        // replaying the same overflowing prefix without making progress.
        if (src.overflow === from) {
          failed();
          return false;
        }
        src.overflow = from;
        finish(false, "source queue overflow");
        return false;
      }
      src.wait = retry;
      enqueue(src, { kind: "event", data, id });
      if (src.queue.length < capacity / 2) return true;
      return (src.room ??= new Promise((resolve) => (src.resumeReader = resolve)));
    };
    // Run outside reconciliation: even a synchronous throw or push doesn't
    // reenter the queue or connect something since removed.
    Promise.resolve().then(async () => {
      if (!current()) return;
      try {
        const handler = handlerFor(module, name);
        const result = await handler(JSON.parse(args), { from, signal: attempt.signal, opened, push });
        finish(result === "ended", result === "ended" ? "the source is over" : "the connection closed");
      } catch (err) {
        let ended = false;
        try {
          ended = err?.ended === true;
        } catch {
          // Even the property read may throw.
        }
        finish(ended, reason(err).message);
      }
    });
  };
  const fill = () => {
    if (asleep || closed) return;
    const available = requests ? Math.min(limit, requests.slots()) : limit;
    for (const src of all.values()) {
      if (running >= available) break;
      if (!src.attempt && !src.timer && !src.ended && !src.taking && !src.queue.length) connect(src);
    }
  };
  const wanted = (live) => {
    if (closed) return;
    const ids = new Set(live.map((w) => w.id));
    for (const src of all.values()) if (!ids.has(src.id)) discard(src);
    for (const want of live) {
      let src = all.get(want.id);
      if (!src) {
        src = { id: want.id, want, queue: [], wait: retry };
        all.set(want.id, src);
      }
      // Back can create a fresh page for a visitor whose feed ended.
      // Restore the terminal state before filling any connection slots.
      const restored = want.ended && !src.ended;
      if (restored) {
        stop(src);
        src.ended = want.ended;
      }
      const joined = want.joins !== src.want.joins;
      const conflict = want.conflict && !src.want.conflict;
      src.want = want;
      if (src.ended) {
        // Report the end to later joins without reconnecting. A pending
        // end or one dispatched after the join already covers it.
        if ((joined || restored) && want.joins !== want.endedThrough && !src.queue.includes(src.ended)) enqueue(src, src.ended);
      } else if (joined || conflict) {
        // Recheck without churning a shared connection. If still connecting,
        // invalidate its advertised position, not the actual attempt.
        if (src.attempt && src.open) {
          enqueue(src, joined ? { kind: "opened", from: null } : { kind: "conflict" });
        } else if (joined) src.unknown = true;
      }
    }
    fill();
  };

  const suspend = () => {
    asleep = true;
    for (const src of all.values()) {
      if (src.flush != null) {
        clearTimeout(src.flush);
        src.flush = null;
        src.taking = false;
      }
      if (!away && src.attempt) lost(src, "page hidden");
      stop(src);
    }
  };
  const visibility = () => {
    clearTimeout(hidden);
    if (away) return;
    if (document.visibilityState === "hidden") {
      hidden = setTimeout(suspend, grace);
    } else if (asleep) {
      asleep = false;
      for (const src of all.values()) schedule(src);
      fill();
    }
  };
  const hide = (ev) => {
    if (!ev.persisted) return close();
    away = true;
    clearTimeout(hidden);
    suspend();
  };
  const show = () => {
    away = false;
    visibility();
  };
  const close = () => {
    closed = true;
    clearTimeout(hidden);
    document.removeEventListener("visibilitychange", visibility);
    window.removeEventListener("pagehide", hide);
    window.removeEventListener("pageshow", show);
    for (const src of all.values()) discard(src);
  };
  document.addEventListener("visibilitychange", visibility);
  window.addEventListener("pagehide", hide);
  window.addEventListener("pageshow", show);
  visibility();
  return { wanted, close, get running() { return running; } };
};
