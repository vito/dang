// Script capabilities. Not linked into checked Web applications.
Object.assign($B, {
  Random: new $NS("Random", {
    int(min, max) {
      if (min >= max) $runtimeError("random.int: min (" + min + ") must be less than max (" + max + ")");
      return Math.min(min + Math.floor(Math.random() * (max - min)), max - 1);
    },
    float() { return Math.random(); },
    // Go's crypto/rand.Text: 26 base32 characters.
    string() {
      const a = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567";
      return Array.from($randomBytes(26), (x) => a[x % 32]).join("");
    },
  }),
  UUID: new $NS("UUID", {
    v4() {
      const b = $randomBytes(16);
      b[6] = (b[6] & 0x0f) | 0x40;
      b[8] = (b[8] & 0x3f) | 0x80;
      return $uuid(b);
    },
    // Time-ordered, as google/uuid's NewV7: the milliseconds, then a 12-bit
    // sequence that keeps IDs made in the same millisecond increasing.
    v7() {
      const b = $randomBytes(16);
      let now = Date.now() * 4096;
      if (now <= $lastV7) now = $lastV7 + 1;
      $lastV7 = now;
      let ms = Math.floor(now / 4096);
      const seq = now % 4096;
      for (let i = 5; i >= 0; i--) {
        b[i] = ms % 256;
        ms = Math.floor(ms / 256);
      }
      b[6] = 0x70 | (seq >> 8);
      b[7] = seq & 0xff;
      b[8] = (b[8] & 0x3f) | 0x80;
      return $uuid(b);
    },
  }),
});

let $lastV7 = 0;

function $randomBytes(n) {
  const b = new Uint8Array(n);
  if (typeof crypto !== "undefined" && crypto.getRandomValues) crypto.getRandomValues(b);
  else for (let i = 0; i < n; i++) b[i] = Math.floor(Math.random() * 256);
  return b;
}

function $uuid(b) {
  const h = Array.from(b, (x) => x.toString(16).padStart(2, "0")).join("");
  return h.slice(0, 8) + "-" + h.slice(8, 12) + "-" + h.slice(12, 16) + "-" + h.slice(16, 20) + "-" + h.slice(20);
}

// Under node, a line holding bytes of invalid UTF-8 (see $fromBytes) is
// written as those bytes, as Go prints them. Elsewhere, and for every other
// line, console.log.
const $loneByte = /[\udc80-\udcff]/u;
let $stdout = typeof process !== "undefined" && process.stdout && typeof Buffer !== "undefined"
  ? (s) => {
    if ($loneByte.test(s)) process.stdout.write(Buffer.from($toBytes(s + "\n")));
    else console.log(s);
  }
  : (s) => console.log(s);

// $print prints text the compiler already rendered for its static type.
function $print(s) {
  $stdout(s);
  return null;
}

$fn.print = (v, t) => $print($dispAs($shapeOf(t), v));
$rt.setStdout = (f) => { $stdout = f; };
