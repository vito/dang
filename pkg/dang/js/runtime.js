// ---- Dang JS runtime ----
// The prelude of every program the JS backend compiles (pkg/dang/jsgen.go).
// Values: numbers (Int and Float), strings (String and every scalar),
// booleans, null, arrays (lists, never mutated), Maps, plain objects
// (anonymous records), $Enum singletons, and instances of the classes the
// compiler emits per Dang type.

const $UNSET = Symbol("unset");
const $INIT = Symbol("initializing");

// ---- errors ----

// A raised Dang error: value is the Error object (a BasicError for `raise
// "msg"`). The JS Error gives it a stack.
class $Raised extends Error {
  constructor(value) {
    super(value != null && typeof value.message === "string" ? value.message : String(value));
    this.value = value;
  }
}
class $BasicError { constructor(message) { this.message = message; } }
class $RuntimeError { constructor(message) { this.message = message; } }
class $AssertionError { constructor(message) { this.message = message; } }
class $GraphQLError { constructor(message) { this.message = message; this.path = []; this.extensions = "{}"; } }
for (const [c, n] of [[$BasicError, "BasicError"], [$RuntimeError, "RuntimeError"], [$AssertionError, "AssertionError"], [$GraphQLError, "GraphQLError"]]) {
  c.prototype.$name = n;
  c.$fields = ["message"];
  c.$pub = ["message"];
  c.prototype.$clone = function () { return Object.assign(Object.create(Object.getPrototypeOf(this)), this); };
}

// Non-local control flow: a `return` from a block exits its function, and
// a `break` exits the call the block was passed to.
class $Return { constructor(fn, value) { this.fn = fn; this.value = value; } }
class $Break { constructor(id, value) { this.id = id; this.value = value; } }

function $catchBreak(id, f) {
  try {
    return f();
  } catch (e) {
    if (e instanceof $Break && e.id === id) return e.value;
    throw e;
  }
}

function $raise(v) {
  if (typeof v === "string") v = new $BasicError(v);
  throw new $Raised(v);
}

function $runtimeError(msg) {
  throw new $Raised(new $RuntimeError(msg));
}

function $unsupported(msg) {
  $runtimeError("not supported by the JS backend: " + msg);
}

// $rescued turns a caught JS exception into the Dang error value a rescue
// arm sees. Control flow passes through.
function $rescued(e) {
  if (e instanceof $Return || e instanceof $Break) throw e;
  if (e instanceof $Raised) return e.value;
  if (e instanceof RangeError && /call stack/.test(e.message)) return new $RuntimeError("stack overflow");
  return new $RuntimeError(e && e.message !== undefined ? e.message : String(e));
}

function $isError(x) {
  return x != null && typeof x === "object" && typeof x.message === "string";
}

function $nn(x) {
  if (x == null) $runtimeError("non-null assertion failed: value is null");
  return x;
}

function $assert(blk, msg, src, loc) {
  const v = blk();
  if (!$truthy(v)) {
    $raise(new $AssertionError(msg != null ? msg : "assertion failed: " + src + (loc ? " (" + loc + ")" : "")));
  }
  return null;
}

function $truthy(v) {
  if (v === true) return true;
  if (v == null || v === false) return false;
  if (typeof v === "number") return v !== 0;
  if (typeof v === "string") return v !== "";
  if (Array.isArray(v)) return v.length > 0;
  return true;
}

// ---- numbers ----
// Int is a JS number, exact up to 2^53; past that an Int operation raises
// rather than silently losing precision (Dang's Int is 64-bit).

function $int(n) {
  if (!Number.isSafeInteger(n)) $runtimeError("integer overflow: " + n + " is outside the JS backend's 53-bit Int range");
  return n;
}
function $imul(a, b) { return $int(a * b); }
function $idiv(a, b) {
  if (b === 0) $runtimeError("division by zero");
  return Math.trunc(a / b);
}
function $imod(a, b) {
  if (b === 0) $runtimeError("modulo by zero");
  return a % b;
}
function $fdiv(a, b) {
  if (b === 0) $runtimeError("division by zero");
  return a / b;
}
function $fmod(a, b) {
  if (b === 0) $runtimeError("modulo by zero");
  return a % b;
}

// ---- objects ----

// $meta records a class's Dang name, its stored fields (for equality), its
// public ones (for display), and which hold Floats ("f") or lists of Floats
// ("F"), which display as floats though the runtime can't tell them from
// Ints.
function $meta(C, name, fields, pub, floats) {
  C.prototype.$name = name;
  C.$fields = fields;
  C.$pub = pub;
  C.prototype.$floats = floats;
}

// $floatFields marks a record's Float fields, like $meta does for a class.
function $floatFields(rec, floats) {
  Object.defineProperty(rec, "$floats", { value: floats, enumerable: false, writable: true });
  return rec;
}

function $reprField(v, k, floats) {
  const x = v[k];
  if (floats) {
    if (floats[k] === "f") return $dispFloat(x);
    if (floats[k] === "F") return $dispFloats(x);
  }
  return $repr(x);
}

function $isRecord(x) {
  return x != null && typeof x === "object" && Object.getPrototypeOf(x) === Object.prototype;
}

// $set is a copy-on-write field write: the object with k set to v.
function $set(o, k, v) {
  if (o == null) $runtimeError("cannot set " + k + " on null");
  let c;
  if (typeof o.$clone === "function") c = o.$clone();
  else {
    c = Object.assign({}, o);
    if (o.$floats) $floatFields(c, o.$floats);
  }
  c[k] = v;
  return c;
}

function $call0(f) { return f == null ? null : f(); }

function $bind(o, k) { return (...a) => o[k](...a); }
function $bindBuiltin(f, r) { return (...a) => f(r, ...a); }

// ---- enums ----

class $Enum {
  constructor(ns, name, index) { this.$enum = ns; this.name = name; this.index = index; }
  toString() { return this.name; }
}

function $enum(name, names) {
  const ns = { $name: name };
  const values = names.map((n, i) => (ns[n] = new $Enum(ns, n, i)));
  ns.values = values;
  return ns;
}

// ---- equality and ordering ----

function $eq(a, b) {
  if (a === b) return true;
  if (a == null || b == null) return a == b;
  if (typeof a !== "object" || typeof b !== "object") return false;
  if (Array.isArray(a)) {
    if (!Array.isArray(b) || a.length !== b.length) return false;
    for (let i = 0; i < a.length; i++) if (!$eq(a[i], b[i])) return false;
    return true;
  }
  if (a instanceof Map) {
    if (!(b instanceof Map) || a.size !== b.size) return false;
    for (const [k, v] of a) {
      if (!b.has(k) || !$eq(v, b.get(k))) return false;
    }
    return true;
  }
  const pa = Object.getPrototypeOf(a);
  if (pa !== Object.getPrototypeOf(b)) return false;
  if (pa === Object.prototype) {
    const ka = Object.keys(a), kb = Object.keys(b);
    if (ka.length !== kb.length) return false;
    for (const k of ka) {
      if (typeof a[k] === "function") continue;
      if (!(k in b) || !$eq(a[k], b[k])) return false;
    }
    return true;
  }
  if (a instanceof $Enum) return false;
  const fields = a.constructor.$fields;
  if (!fields) return false;
  for (const f of fields) if (!$eq(a[f], b[f])) return false;
  return true;
}

// $strcmp compares strings by code point, as Go compares UTF-8 bytes.
function $strcmp(a, b) {
  if (a === b) return 0;
  const n = Math.min(a.length, b.length);
  for (let i = 0; i < n; i++) {
    const x = a.charCodeAt(i), y = b.charCodeAt(i);
    if (x !== y) {
      const sx = x >= 0xd800 && x <= 0xdfff, sy = y >= 0xd800 && y <= 0xdfff;
      if (sx !== sy) return sx ? 1 : -1;
      return x < y ? -1 : 1;
    }
  }
  return a.length < b.length ? -1 : a.length > b.length ? 1 : 0;
}

function $cmp(a, b) {
  if (a === b) return 0;
  if (a == null) return -1;
  if (b == null) return 1;
  switch (typeof a) {
    case "number": return a < b ? -1 : a > b ? 1 : 0;
    case "string": return $strcmp(a, b);
    case "boolean": return a ? 1 : -1;
  }
  if (a instanceof $Enum) return a.index - b.index;
  if (Array.isArray(a)) {
    const n = Math.min(a.length, b.length);
    for (let i = 0; i < n; i++) {
      const c = $cmp(a[i], b[i]);
      if (c !== 0) return c;
    }
    return a.length - b.length;
  }
  let fields;
  if ($isRecord(a)) {
    // Records order field by field as written; with no order both agree
    // on, they don't order at all.
    fields = Object.keys(a).filter((k) => typeof a[k] !== "function");
    const other = Object.keys(b).filter((k) => typeof b[k] !== "function");
    if (fields.join(",") !== other.join(",")) {
      $runtimeError("cannot order records written with their fields in different orders ({{" + fields.join(", ") + "}} and {{" + other.join(", ") + "}}): write every record key's fields in one order");
    }
  } else {
    fields = a.constructor.$fields || [];
  }
  for (const f of fields) {
    const c = $cmp(a[f], b[f]);
    if (c !== 0) return c;
  }
  return 0;
}

// ---- display ----

function $dispFloat(f) {
  if (f == null) return "null";
  if (!Number.isFinite(f)) return Number.isNaN(f) ? "NaN" : f > 0 ? "+Inf" : "-Inf";
  if (Object.is(f, -0)) return "-0.0";
  const abs = Math.abs(f);
  if (abs !== 0 && (abs < 1e-6 || abs >= 1e21)) {
    // Go's 'e' format: at least two exponent digits.
    return f.toExponential().replace(/e([+-])(\d)$/, "e$10$2");
  }
  const s = String(f);
  return s.includes(".") ? s : s + ".0";
}

function $dispFloats(xs) {
  return xs == null ? "null" : "[" + xs.map($dispFloat).join(", ") + "]";
}

// $disp renders a value as toString and interpolation do.
function $disp(v) {
  if (typeof v === "string") return v;
  if (v instanceof $Enum) return v.name;
  return $repr(v);
}

// $quote quotes a string as Go's strconv.Quote does, with `${` escaped as
// Dang's Repr does. Go's notion of printable is approximated: controls, DEL,
// C1 controls and the non-graphic spaces/format characters are escaped.
const $goEscapes = { 7: "\\a", 8: "\\b", 9: "\\t", 10: "\\n", 11: "\\v", 12: "\\f", 13: "\\r", 34: '\\"', 92: "\\\\" };
const $nonPrint = /[\u00a0\u00ad\u1680\u2000-\u200f\u2028-\u202f\u205f-\u206f\u3000\ufeff]/;
function $quote(s) {
  let out = '"';
  let prev = "";
  for (const ch of s) {
    const c = ch.codePointAt(0);
    if ($goEscapes[c]) out += $goEscapes[c];
    else if (c < 0x20 || (c >= 0x7f && c <= 0x9f)) out += "\\x" + c.toString(16).padStart(2, "0");
    else if (c >= 0xdc80 && c <= 0xdcff) out += "\\x" + (c - 0xdc00).toString(16); // a byte of invalid UTF-8 (see $fromBytes)
    else if ($nonPrint.test(ch)) out += "\\u" + c.toString(16).padStart(4, "0");
    else if (ch === "{" && prev === "$") out = out.slice(0, -1) + "\\${";
    else out += ch;
    prev = ch;
  }
  return out + '"';
}

function $repr(v) {
  if (v === null || v === undefined) return "null";
  switch (typeof v) {
    case "string": return $quote(v);
    case "number": return Number.isInteger(v) ? String(v) : $dispFloat(v);
    case "boolean": return String(v);
    case "function": return "<function>";
  }
  if (Array.isArray(v)) return "[" + v.map($repr).join(", ") + "]";
  if (v instanceof Map) {
    if (v.size === 0) return "[:]";
    return "[" + [...v].map(([k, x]) => $quote(k) + ": " + $repr(x)).join(", ") + "]";
  }
  if (v instanceof $Enum) return v.$enum.$name + "." + v.name;
  if ($isRecord(v)) {
    return "{{" + Object.keys(v).filter((k) => typeof v[k] !== "function").map((k) => k + ": " + $reprField(v, k, v.$floats)).join(", ") + "}}";
  }
  const C = v.constructor;
  if (C && C.$fields) {
    if (C.$fields.length === 0) return v.$name;
    return "{{" + C.$pub.map((k) => k + ": " + $reprField(v, k, v.$floats)).join(", ") + "}}";
  }
  return String(v);
}

// ---- collections ----

function $at(xs, i) {
  if (xs == null) return null;
  const v = xs[i];
  return v === undefined ? null : v;
}

function $mget(m, k) {
  if (m == null) return null;
  const v = m.get(k);
  return v === undefined ? null : v;
}

function $cat(a, b) { return a.concat(b); }

// $sel applies a {{ }} selection: to each element of a list, nothing to
// null.
function $sel(v, f) {
  if (v == null) return null;
  if (Array.isArray(v)) return v.map((x) => $sel(x, f));
  return f(v);
}

// ---- strings ----
// Dang strings count Unicode code points (Go runes); JS strings are UTF-16,
// so every length and index goes through these.

function $cpLen(s) {
  let n = s.length;
  for (let i = 0; i < s.length; i++) {
    const c = s.charCodeAt(i);
    if (c >= 0xd800 && c <= 0xdbff && i + 1 < s.length) {
      const d = s.charCodeAt(i + 1);
      if (d >= 0xdc00 && d <= 0xdfff) { n--; i++; }
    }
  }
  return n;
}

const $utf8 = typeof TextEncoder !== "undefined" ? new TextEncoder() : null;

// Go strings are bytes, and may hold invalid UTF-8. $fromBytes decodes
// UTF-8 as Go does, a rune at a time, keeping each byte that isn't part of
// a valid rune as a lone surrogate (U+DC80-U+DCFF, which valid UTF-8 never
// decodes to); $toBytes encodes those back, so bytes round-trip.
function $fromBytes(bytes) {
  let out = "";
  const n = bytes.length;
  for (let i = 0; i < n; ) {
    const b = bytes[i];
    let size = 0, cp = 0, lo = 0x80, hi = 0xbf;
    if (b < 0x80) { out += String.fromCharCode(b); i++; continue; }
    if (b >= 0xc2 && b <= 0xdf) { size = 2; cp = b & 0x1f; }
    else if (b >= 0xe0 && b <= 0xef) {
      size = 3; cp = b & 0x0f;
      if (b === 0xe0) lo = 0xa0;
      if (b === 0xed) hi = 0x9f;
    } else if (b >= 0xf0 && b <= 0xf4) {
      size = 4; cp = b & 0x07;
      if (b === 0xf0) lo = 0x90;
      if (b === 0xf4) hi = 0x8f;
    }
    let ok = size > 0 && i + size <= n;
    for (let k = 1; ok && k < size; k++) {
      const c = bytes[i + k];
      if (c < (k === 1 ? lo : 0x80) || c > (k === 1 ? hi : 0xbf)) ok = false;
      else cp = (cp << 6) | (c & 0x3f);
    }
    if (!ok) { out += String.fromCharCode(0xdc00 + b); i++; continue; }
    out += String.fromCodePoint(cp);
    i += size;
  }
  return out;
}

function $toBytes(s) {
  const out = [];
  for (const ch of s) {
    const c = ch.codePointAt(0);
    if (c < 0x80) out.push(c);
    else if (c >= 0xdc80 && c <= 0xdcff) out.push(c - 0xdc00);
    else if (c < 0x800) out.push(0xc0 | (c >> 6), 0x80 | (c & 63));
    else if (c >= 0xd800 && c <= 0xdfff) out.push(0xef, 0xbf, 0xbd);
    else if (c < 0x10000) out.push(0xe0 | (c >> 12), 0x80 | ((c >> 6) & 63), 0x80 | (c & 63));
    else out.push(0xf0 | (c >> 18), 0x80 | ((c >> 12) & 63), 0x80 | ((c >> 6) & 63), 0x80 | (c & 63));
  }
  return out;
}

function $isSpace(cp) {
  // Go's unicode.IsSpace.
  return cp === 0x20 || (cp >= 0x09 && cp <= 0x0d) || cp === 0x85 || cp === 0xa0 || cp === 0x1680 ||
    (cp >= 0x2000 && cp <= 0x200a) || cp === 0x2028 || cp === 0x2029 || cp === 0x202f || cp === 0x205f || cp === 0x3000;
}

function $trimBy(s, pred, left, right) {
  const cps = Array.from(s);
  let i = 0, j = cps.length;
  if (left) while (i < j && pred(cps[i].codePointAt(0))) i++;
  if (right) while (j > i && pred(cps[j - 1].codePointAt(0))) j--;
  return cps.slice(i, j).join("");
}

function $cutset(set) {
  const cps = new Set(Array.from(set).map((c) => c.codePointAt(0)));
  return (cp) => cps.has(cp);
}

function $mapRunes(s, f) {
  // Fast path: ASCII maps one to one.
  if (/^[\x00-\x7f]*$/.test(s)) return f(s);
  let out = "";
  for (const ch of s) {
    const m = f(ch);
    out += m.length === ch.length || [...m].length === 1 ? m : ch;
  }
  return out;
}

function $pad(n) { return n > 0 ? " ".repeat(n) : ""; }

const $S = {
  split(s, sep, limit) {
    if (limit == null) limit = 0;
    let parts;
    if (sep === "") {
      parts = Array.from(s);
      if (limit > 0 && parts.length >= limit) parts = parts.slice(0, limit - 1).concat([parts.slice(limit - 1).join("")]);
      return parts;
    }
    parts = s.split(sep);
    if (limit > 0 && parts.length > limit) parts = parts.slice(0, limit - 1).concat([parts.slice(limit - 1).join(sep)]);
    return parts;
  },
  // Per code point, as Go maps runes: a character whose JS mapping is
  // several characters (ß → SS) stays as it is.
  toUpper(s) { return $mapRunes(s, (c) => c.toUpperCase()); },
  toLower(s) { return $mapRunes(s, (c) => c.toLowerCase()); },
  bytes(s) { return $toBytes(s); },
  // String.fromBytes, a static.
  fromBytes(bytes) {
    for (let i = 0; i < bytes.length; i++) {
      const n = bytes[i];
      if (n < 0 || n > 255) $runtimeError("fromBytes: byte at index " + i + " must be between 0 and 255, got " + n);
    }
    return $fromBytes(bytes);
  },
  toBase64(s) {
    let bin = "";
    for (const b of $toBytes(s)) bin += String.fromCharCode(b);
    return btoa(bin);
  },
  fromBase64(s) {
    let bin;
    try { bin = atob(s); } catch (e) { $runtimeError("fromBase64: invalid base64"); }
    return $fromBytes(Array.from(bin, (c) => c.charCodeAt(0)));
  },
  toInt(s, base) {
    if (base == null) base = 10;
    if (base < 2 || base > 36) $runtimeError("toInt: base must be between 2 and 36, got " + base);
    const m = /^([+-]?)([0-9a-zA-Z]+)$/.exec(s);
    const digits = "0123456789abcdefghijklmnopqrstuvwxyz".slice(0, base);
    if (!m || ![...m[2].toLowerCase()].every((c) => digits.includes(c))) {
      $runtimeError("toInt: " + $quote(s) + " is not a base-" + base + " integer");
    }
    const n = parseInt(m[1] + m[2], base);
    if (!Number.isSafeInteger(n)) $runtimeError("toInt: " + $quote(s) + " is out of range for Int");
    return n;
  },
  trimPrefix(s, p) { return p !== "" && s.startsWith(p) ? s.slice(p.length) : s; },
  trimSuffix(s, p) { return p !== "" && s.endsWith(p) ? s.slice(0, s.length - p.length) : s; },
  trimSpace(s) { return $trimBy(s, $isSpace, true, true); },
  trim(s, set) { return $trimBy(s, $cutset(set), true, true); },
  trimLeft(s, set) { return $trimBy(s, $cutset(set), true, false); },
  trimRight(s, set) { return $trimBy(s, $cutset(set), false, true); },
  hasPrefix(s, p) { return s.startsWith(p); },
  hasSuffix(s, p) { return s.endsWith(p); },
  contains(s, sub) { return s.includes(sub); },
  replace(s, old, nw, count) {
    if (count == null) count = -1;
    if (count === 0 || old === nw) return s;
    if (old === "") {
      // Go inserts new before each rune, and at the end.
      const cps = Array.from(s);
      let out = "", n = 0;
      for (let i = 0; i <= cps.length; i++) {
        if (count < 0 || n < count) { out += nw; n++; }
        if (i < cps.length) out += cps[i];
      }
      return out;
    }
    if (count < 0) return s.split(old).join(nw);
    let out = "", i = 0;
    for (let n = 0; n < count; n++) {
      const j = s.indexOf(old, i);
      if (j < 0) break;
      out += s.slice(i, j) + nw;
      i = j + old.length;
    }
    return out + s.slice(i);
  },
  padRight(s, w) { return s + $pad(w - $cpLen(s)); },
  padLeft(s, w) { return $pad(w - $cpLen(s)) + s; },
  center(s, w) {
    const total = w - $cpLen(s);
    if (total <= 0) return s;
    const left = Math.floor(total / 2);
    return $pad(left) + s + $pad(total - left);
  },
  truncate(s, n) {
    if (n <= 0) return "";
    const cps = Array.from(s);
    return cps.length <= n ? s : cps.slice(0, n).join("");
  },
  length(s) { return $cpLen(s); },
  isEmpty(s) { return s === ""; },
  containsMatch(s, re) { return $re(re).test(s); },
  match(s, re) {
    const r = $re(re, "g");
    r.lastIndex = 0;
    const m = r.exec(s);
    return m ? $match(s, m) : null;
  },
  matchAll(s, re) {
    return Array.from(s.matchAll($re(re, "g")), (m) => $match(s, m));
  },
  replaceMatches(s, re, tpl, count) {
    if (count == null) count = -1;
    // Go's $1, ${1}, $name expansion; JS uses $<name> for names.
    const jsTpl = tpl.replace(/\$\$|\$\{(\w+)\}|\$(\w+)/g, (all, braced, bare) => {
      if (all === "$$") return "$$";
      const name = braced || bare;
      return /^\d+$/.test(name) ? (name === "0" ? "$&" : "$" + name) : "$<" + name + ">";
    });
    if (count < 0) return s.replace($re(re, "g"), jsTpl);
    let n = 0;
    return s.replace($re(re, "g"), (...args) => (n++ < count ? args[0].replace(new RegExp($re(re).source, $re(re).flags), jsTpl) : args[0]));
  },
  rewriteMatches(s, re, count, f) {
    if (count == null) count = -1;
    let n = 0;
    return s.replace($re(re, "g"), (...args) => {
      if (count >= 0 && n >= count) return args[0];
      n++;
      const groups = typeof args[args.length - 1] === "object" ? args[args.length - 1] : undefined;
      const offset = groups ? args[args.length - 3] : args[args.length - 2];
      const m = args.slice(0, groups ? args.length - 3 : args.length - 2);
      m.index = offset;
      m.groups = groups;
      return f($match(s, m));
    });
  },
  splitMatches(s, re, limit) {
    if (limit == null || limit <= 0) limit = -1;
    const parts = [];
    const r = $re(re, "g");
    let last = 0, m;
    while ((limit < 0 || parts.length < limit - 1) && (m = r.exec(s)) !== null) {
      if (m[0] === "" ) {
        if (m.index >= s.length) break;
        if (m.index === 0 && last === 0) { r.lastIndex++; continue; }
      }
      parts.push(s.slice(last, m.index));
      last = m.index + m[0].length;
      if (m[0] === "") r.lastIndex++;
    }
    parts.push(s.slice(last));
    return parts;
  },
};

// $byteOffset is the UTF-8 offset of a UTF-16 index, as Go reports
// match positions.
function $byteOffset(s, i) {
  return $utf8.encode(s.slice(0, i)).length;
}

function $match(s, m) {
  const named = new Map();
  if (m.groups) for (const k of Object.keys(m.groups)) named.set(k, m.groups[k] === undefined ? null : m.groups[k]);
  return {
    string: m[0],
    start: $byteOffset(s, m.index),
    end: $byteOffset(s, m.index + m[0].length),
    captures: m.slice(1).map((c) => (c === undefined ? "" : c)),
    named,
  };
}

// $re compiles a Go (RE2) pattern to a JS RegExp, cached. Covers the
// syntax that differs: (?P<name>), leading flag groups, \A \z, \Q..\E,
// POSIX classes, \pL.
const $reCache = new Map();
function $re(src, extra = "") {
  const key = src + "\u0000" + extra;
  let r = $reCache.get(key);
  if (r) {
    r.lastIndex = 0;
    return r;
  }
  let flags = "u" + extra;
  let p = src;
  const lead = /^\(\?([imsU]+)\)/.exec(p);
  if (lead) {
    p = p.slice(lead[0].length);
    for (const f of lead[1]) if (f !== "U" && !flags.includes(f)) flags += f;
  }
  p = p
    .replace(/\\Q(.*?)(\\E|$)/g, (_, lit) => lit.replace(/[.*+?^${}()|[\]\\\/-]/g, "\\$&"))
    .replace(/\(\?P</g, "(?<")
    .replace(/\\A/g, "^")
    .replace(/\\z/g, "$")
    .replace(/\\p([A-Z])/g, "\\p{$1}")
    .replace(/\\P([A-Z])/g, "\\P{$1}")
    .replace(/\[:(\^?)(\w+):\]/g, (all, neg, cls) => {
      const classes = {
        alpha: "a-zA-Z", digit: "0-9", alnum: "a-zA-Z0-9", upper: "A-Z", lower: "a-z",
        space: "\\t\\n\\v\\f\\r ", xdigit: "0-9A-Fa-f", punct: "!-\\/:-@\\[-`{-~", word: "\\w",
        blank: " \\t", cntrl: "\\x00-\\x1f\\x7f", print: " -~", graph: "!-~", ascii: "\\x00-\\x7f",
      };
      return classes[cls] !== undefined && !neg ? classes[cls] : all;
    });
  try {
    r = new RegExp(p, flags);
  } catch (e) {
    try {
      r = new RegExp(p, flags.replace("u", ""));
    } catch (e2) {
      $runtimeError("invalid regexp " + $quote(src) + ": " + e2.message);
    }
  }
  $reCache.set(key, r);
  return r;
}

// ---- lists ----

// $ordering runs a sort, naming the method in a failure to order its
// elements, as the interpreter does.
function $ordering(name, f) {
  try {
    return f();
  } catch (e) {
    if (e instanceof $Raised && e.value instanceof $RuntimeError) $runtimeError(name + ": " + e.value.message);
    throw e;
  }
}

const $L = {
  contains(xs, x) { return xs.some((y) => $eq(x, y)); },
  indexOf(xs, x) {
    const i = xs.findIndex((y) => $eq(x, y));
    return i < 0 ? null : i;
  },
  flatMap(xs, f) {
    const out = [];
    for (let i = 0; i < xs.length; i++) {
      const r = f(xs[i], i);
      for (const y of r) out.push(y);
    }
    return out;
  },
  groupBy(xs, f) {
    const m = new Map();
    for (let i = 0; i < xs.length; i++) {
      const k = f(xs[i], i);
      const g = m.get(k);
      if (g) g.push(xs[i]);
      else m.set(k, [xs[i]]);
    }
    return m;
  },
  uniq(xs) {
    const out = [];
    for (const x of xs) if (!out.some((y) => $eq(x, y))) out.push(x);
    return out;
  },
  sort(xs, desc) {
    const out = $ordering("sort", () => xs.slice().sort($cmp));
    return desc ? $L.reverseStable(out) : out;
  },
  sortBy(xs, desc, f) {
    const keyed = xs.map((x) => [f(x), x]);
    $ordering("sortBy", () => keyed.sort((a, b) => (desc ? $cmp(b[0], a[0]) : $cmp(a[0], b[0]))));
    return keyed.map((p) => p[1]);
  },
  // reverseStable reverses a sorted list keeping equal elements in order.
  reverseStable(sorted) {
    const out = [];
    let i = sorted.length;
    while (i > 0) {
      let j = i - 1;
      while (j > 0 && $cmp(sorted[j - 1], sorted[i - 1]) === 0) j--;
      for (let k = j; k < i; k++) out.push(sorted[k]);
      i = j;
    }
    return out;
  },
  sum(xs) {
    let t = 0;
    for (const x of xs) t += x;
    return t;
  },
  reverse(xs) { return xs.slice().reverse(); },
  reject(xs, f) { return xs.filter((x) => !f(x)); },
  each(xs, f) {
    for (let i = 0; i < xs.length; i++) f(xs[i], i);
    return xs;
  },
  any(xs, f) {
    for (const x of xs) if (f(x)) return true;
    return false;
  },
  all(xs, f) {
    for (const x of xs) if (!f(x)) return false;
    return true;
  },
  map(xs, f) {
    const out = new Array(xs.length);
    for (let i = 0; i < xs.length; i++) out[i] = f(xs[i], i);
    return out;
  },
  filter(xs, f) { return xs.filter((x) => f(x)); },
  find(xs, f) {
    for (const x of xs) if (f(x)) return x;
    return null;
  },
  length(xs) { return xs.length; },
  isEmpty(xs) { return xs.length === 0; },
  reduce(xs, init, f) {
    let acc = init;
    for (const x of xs) acc = f(acc, x);
    return acc;
  },
  dropLast(xs, n) { if (n == null) n = 1; return xs.slice(0, Math.max(xs.length - Math.max(n, 0), 0)); },
  dropFirst(xs, n) { if (n == null) n = 1; return xs.slice(Math.max(n, 0)); },
  takeFirst(xs, n) { if (n == null) n = 1; return xs.slice(0, Math.max(n, 0)); },
  takeLast(xs, n) { if (n == null) n = 1; return xs.slice(Math.max(xs.length - Math.max(n, 0), 0)); },
  takeWhile(xs, f) {
    const out = [];
    for (const x of xs) {
      if (!f(x)) break;
      out.push(x);
    }
    return out;
  },
  dropWhile(xs, f) {
    let i = 0;
    while (i < xs.length && f(xs[i])) i++;
    return xs.slice(i);
  },
  join(xs, sep) { return xs.map($disp).join(sep); },
  joinFloats(xs, sep) { return xs.map($dispFloat).join(sep); },
};

// ---- maps ----

const $M = {
  get(m, k) { return $mget(m, k); },
  has(m, k) { return m.has(k); },
  with(m, k, v) { const c = new Map(m); c.set(k, v); return c; },
  without(m, k) { const c = new Map(m); c.delete(k); return c; },
  merge(m, o) { const c = new Map(m); for (const [k, v] of o) c.set(k, v); return c; },
  keys(m) { return [...m.keys()]; },
  values(m) { return [...m.values()]; },
  length(m) { return m.size; },
  isEmpty(m) { return m.size === 0; },
  each(m, f) { for (const [k, v] of m) f(k, v); return m; },
  reduce(m, init, f) { let acc = init; for (const [k, v] of m) acc = f(acc, k, v); return acc; },
  map(m, f) { const c = new Map(); for (const [k, v] of m) c.set(k, f(k, v)); return c; },
};

// ---- other builtins ----

const $B = {
  String: $S,
  List: $L,
  Map: $M,
  Match: {
    string(m) { return m.string; },
    start(m) { return m.start; },
    end(m) { return m.end; },
    captures(m) { return m.captures; },
    named(m) { return m.named; },
  },
  Regexp: {
    escape(s) { return s.replace(/[\\.+*?()|[\]{}^$]/g, "\\$&"); },
  },
  JSON: {
    encode(v) { return JSON.stringify($toData(v)); },
  },
  Random: {
    int(min, max) { return min + Math.floor(Math.random() * (max - min + 1)); },
    float() { return Math.random(); },
  },
  UUID: {
    v4() { return crypto.randomUUID(); },
  },
};

// $hookAt runs a scalar's new() hook where a String materializes as the
// scalar: a failure is a runtime error naming the path it happened at.
function $hookAt(hook, raw, path) {
  try {
    return hook(raw);
  } catch (e) {
    const msg = $rescued(e).message;
    $runtimeError(path ? path + ": " + msg : msg);
  }
}

// $hooks are builtin scalars' new() hooks: the raw string to the scalar's
// canonical one, raising when it is not one.
const $hooks = {
  Regexp(s) {
    // JS accepts lookarounds and backreferences, which RE2 rejects.
    let inClass = false;
    for (let i = 0; i < s.length; i++) {
      const c = s[i];
      if (c === "\\") {
        if (/[1-9]/.test(s[i + 1] || "")) {
          $runtimeError("invalid regexp " + $quote(s) + ": error parsing regexp: invalid escape sequence: `\\" + s[i + 1] + "`");
        }
        i++;
      } else if (inClass) {
        if (c === "]") inClass = false;
      } else if (c === "[") {
        inClass = true;
        if (s[i + 1] === "]") i++;
      } else if (c === "(") {
        const m = /^\(\?(=|!|<=|<!)/.exec(s.slice(i));
        if (m) $runtimeError("invalid regexp " + $quote(s) + ": error parsing regexp: invalid or unsupported Perl syntax: `" + m[0] + "`");
      }
    }
    $re(s);
    return s;
  },
};

function $toData(v) {
  if (v == null || typeof v !== "object") return v;
  if (Array.isArray(v)) return v.map($toData);
  if (v instanceof Map) {
    const o = {};
    for (const [k, x] of v) o[k] = $toData(x);
    return o;
  }
  if (v instanceof $Enum) return v.name;
  const o = {};
  const keys = $isRecord(v) ? Object.keys(v) : v.constructor.$pub || [];
  for (const k of keys) if (typeof v[k] !== "function") o[k] = $toData(v[k]);
  return o;
}

let $stdout = (s) => console.log(s);

// $print prints text the compiler already rendered for its static type.
function $print(s) {
  $stdout(s);
  return null;
}

// $prop reads a member through an interface that declares it as a value:
// an implementation may provide it as a method whose parameters all have
// defaults, which the read calls.
function $prop(o, k) {
  const v = o[k];
  if (typeof v === "function" && !(o.constructor.$fields || []).includes(k) && !Object.prototype.hasOwnProperty.call(o, k)) {
    return v.call(o);
  }
  return v;
}

const $fn = {
  print(v) { $stdout($disp(v)); return null; },
  toString(v) { return $disp(v); },
  loop(f) { for (;;) f(); },
};

// $rt is what hosts reach the runtime through.
const $rt = {
  disp: $disp,
  repr: $repr,
  eq: $eq,
  Raised: $Raised,
  setStdout(f) { $stdout = f; },
};
