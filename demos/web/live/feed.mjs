// Two synthetic logs, reconstructed from the clock so that even while a
// page is away there's activity to catch up on. A thread starts a new reply
// every ten seconds. Its index starts over in each generation.
// A server visitor's cursor can outlive this document. Count seconds from
// the Unix epoch, not from when the page loaded.
const now = () => Math.floor(Date.now() / 1000);
const entry = (topic, n) => {
  if (topic === "activity") return { generation: 0, seq: n, text: `event ${n}` };
  const seq = ((n - 1) % 10) + 1;
  return { generation: Math.ceil(n / 10), seq, text: topic.repeat(seq) };
};

export function snapshot({ topic }) {
  return entry(topic, now());
}

export async function events({ topic }, { from, signal, opened, push }) {
  let last = now();
  if (from !== null) {
    const [generation, seq] = from.split(":").map(Number);
    last = generation ? 10 * (generation - 1) + seq : seq;
  }
  opened();
  while (!signal.aborted) {
    const end = now();
    // Our log only holds ten entries. Ask for a fresh snapshot on a gap.
    if (end - last > 10) {
      if (!(await push("reset"))) return;
      last = end;
    }
    while (last < end) {
      if (!(await push(JSON.stringify(entry(topic, ++last))))) return;
    }
    await new Promise((resolve) => {
      const done = () => {
        clearTimeout(timer);
        signal.removeEventListener("abort", done);
        resolve();
      };
      const timer = setTimeout(done, 500);
      signal.addEventListener("abort", done);
    });
  }
}
