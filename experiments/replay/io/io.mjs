// The JS side of io.dang: every effect goes to the mock host (../host.js).

export function read(req) {
  return globalThis.__host.force("read", req);
}

export function mutate(req) {
  return globalThis.__host.force("mutate", req);
}

export function work(n) {
  globalThis.__host.work += n;
  return n;
}

let ticks = 0;

export function tick() {
  return ++ticks;
}

export function safeMap(xs, f) {
  return xs.map((x) => {
    try {
      return f(x);
    } catch (e) {
      return "?";
    }
  });
}

export function keep(f) {
  globalThis.__host.kept = f;
  return 0;
}
