// The JS side of the Text binding module (text.dang): what
// `dang build --target js` calls instead of the Dang bodies.

export function slug(s) {
  return s.toLowerCase().split(" ").join("-");
}

export const plural = (n, word) => `${n} ${word}${n === 1 ? "" : "s"}`;

// Which keys the point arrived with: a null field is left out.
export function pointKeys(p) {
  return Object.keys(p).join(",");
}

// What a missing (null) argument looks like in JS.
export function argKind(v) {
  return typeof v;
}

const days = ["MON", "TUE", "WED"];

export function weekday(n) {
  return days[n];
}

function nextDay(d) {
  return days[(days.indexOf(d) + 1) % days.length];
}

export { nextDay as next };

export function point(x, y) {
  return { x, y, extra: "ignored" };
}

export function tally(words) {
  const counts = {};
  for (const w of words) counts[w] = (counts[w] || 0) + 1;
  return counts;
}

export function mapAll(xs, f) {
  return xs.map((x) => f(x));
}

export function fail(message) {
  throw new RangeError(message);
}

export function throwValue() {
  throw 42;
}

export function missing() {
  return undefined;
}

export function huge() {
  return 2 ** 53;
}

export function badDay() {
  return "SUN";
}

export async function later() {
  return "soon";
}

// A result whose field throws when it's read.
export function trap() {
  return {
    x: 1,
    get y() {
      throw new RangeError("no y");
    },
  };
}

export function promises() {
  return { done: [Promise.resolve(1)] };
}

// A slot whose x and size are null, one with neither, one as it came, and its
// keys.
export function emptySlot() {
  return { x: null, y: 1, size: null };
}

export function newSlot() {
  return { y: 1 };
}

export function sameSlot(s) {
  return s;
}

export function slotKeys(s) {
  return Object.keys(s).join(",");
}

export function sameData(d) {
  return d;
}

// Takes a callback's error itself.
export function orZero(f) {
  try {
    return f(1);
  } catch {
    return 0;
  }
}

// JS has a negative zero, which no Int is.
export function negate(n) {
  return -n;
}

// Text that looks like this module's own syntax stays as it is.
export function snippet(n) {
  return `// sample.mjs
export const sample = ${n}
export { sample as default }
`;
}

export function now() {
  return new Date().toTimeString().slice(0, 8);
}

// Sorts its argument in place: fine on a copy, a TypeError on a frozen one
// (dang build --dev).
export function sortInPlace(xs) {
  xs.sort((a, b) => a - b);
  return xs;
}
