// ---- Dang JS runtime ----
// The prelude of every program the JS backend compiles (pkg/dang/jsgen.go).
// Values: numbers (Int and Float), strings (String and every scalar, but for
// the GraphQL ones whose value is something else, a $ScalarData),
// booleans, null, arrays (lists, never mutated), Maps, plain objects
// (anonymous records), $Enum singletons, and instances of the classes the
// compiler emits per Dang type.

const $UNSET = Symbol("unset");
const $INIT = Symbol("initializing");

// ---- errors ----

// A raised Dang error: value is the Error object (a BasicError for `raise
// "msg"`). The JS Error gives it a stack, and says where it was raised, if that
// is known, which the value doesn't.
class $Raised extends Error {
  constructor(value, where = "") {
    super((value != null && typeof value.message === "string" ? value.message : String(value)) + where);
    this.value = value;
  }
}
class $BasicError { constructor(message) { this.message = message; } }
class $RuntimeError { constructor(message) { this.message = message; } }
class $AssertionError { constructor(message) { this.message = message; } }
class $GraphQLError { constructor(message) { this.message = message; this.path = []; this.extensions = "{}"; } }
for (const [c, n] of [[$BasicError, "BasicError"], [$RuntimeError, "RuntimeError"], [$AssertionError, "AssertionError"], [$GraphQLError, "GraphQLError"]]) {
  c.prototype.$name = n;
  c.prototype.$class = c;
  c.$fields = ["message"];
  c.$pub = ["message"];
  c.prototype.$clone = function () { return Object.assign(Object.create(Object.getPrototypeOf(this)), this); };
}

// Non-local control flow: a `return` from a block exits its function, and
// a `break` exits the call the block was passed to. Each is keyed by a token
// made per call, so that recursion through the same code exits the right one.
class $Return { constructor(fn, value) { this.fn = fn; this.value = value; } }
class $Break { constructor(id, value) { this.id = id; this.value = value; } }

function $catchBreak(f) {
  const id = {};
  try {
    return f(id);
  } catch (e) {
    if (e instanceof $Break && e.id === id) return e.value;
    throw e;
  }
}

function $raise(v) {
  if (typeof v === "string") v = new $BasicError(v);
  throw new $Raised(v);
}

// ---- emit ----
// The emit handlers around the running code, innermost first: a linked list
// of handles ({take, next}, where take runs the clause that takes a value, if
// any) and functions ({row, next}, which let only what their row lists past).
// `handle` pushes and pops it around its operand (try/finally), so it follows
// the dynamic extent synchronously.
let $handlers = null;

function $handler(outer, take) { return { take, row: null, next: outer }; }
function $emitRow(outer, row) { return outer === null || row.length === 0 ? null : { take: null, row, next: outer }; }

// $emit gives v, emitted as the type key names, to the nearest handler taking
// it, whose clause runs with the handlers around its handle.
function $emit(key, v) {
  for (let h = $handlers; h !== null; h = h.next) {
    if (h.row !== null) {
      if (!h.row.includes(key)) break;
      continue;
    }
    const saved = $handlers;
    $handlers = h.next;
    try {
      if (h.take(key, v)) break;
    } finally {
      $handlers = saved;
    }
  }
  return null;
}

// $emitsHere is the block f, made here, run with the handlers here.
function $emitsHere(f) {
  const here = $handlers;
  return (...a) => {
    const saved = $handlers;
    $handlers = here;
    try {
      return f(...a);
    } finally {
      $handlers = saved;
    }
  };
}

// $unhandled runs f, which is written outside every handle.
function $unhandled(f) {
  const saved = $handlers;
  $handlers = null;
  try {
    return f();
  } finally {
    $handlers = saved;
  }
}

function $runtimeError(msg) {
  throw new $Raised(new $RuntimeError(msg));
}

// $Unsupported is where the JS backend can't give the interpreter's answer.
// No rescue catches it ($rescued rethrows it), so that a program stops
// rather than take a rescue's answer instead of the interpreter's.
class $Unsupported extends Error {}

function $unsupported(msg) {
  throw new $Unsupported("not supported by the JS backend: " + msg);
}

// $engineLimit reports whether e is the JS engine running out of what the
// interpreter has more of: call stack (Firefox's own InternalError says
// recursion; V8 has a regexp it first compiles there be a SyntaxError), or room
// in one string or list. It runs where the stack is short, so it uses no regexp.
function $engineLimit(e) {
  if (!(e instanceof Error)) return false;
  const syntax = e instanceof SyntaxError;
  if (!(syntax || e instanceof RangeError || e.name === "InternalError")) return false;
  const msg = String(e.message).toLowerCase();
  if (syntax) return msg.endsWith(": stack overflow") || msg.endsWith(": maximum call stack size exceeded");
  return msg.includes("call stack") || msg.includes("recursion") || msg.includes("invalid string length") ||
    msg.includes("invalid array length") || msg.includes("out of memory") ||
    msg.includes("allocation size overflow") || msg.includes("maximum string size");
}

function $gaveUp(e) { $unsupported("what the JS engine gave up on: " + e.message); }

// $run runs the program.
function $run(f) {
  try {
    return f();
  } catch (e) {
    if ($engineLimit(e)) $gaveUp(e);
    throw e;
  }
}

// $rescued turns a caught JS exception into the Dang error value a rescue
// arm sees. Control flow passes through.
function $rescued(e) {
  if (e instanceof $Return || e instanceof $Break || e instanceof $Unsupported) throw e;
  if (e instanceof $Raised) return e.value;
  if ($engineLimit(e)) $gaveUp(e);
  return new $RuntimeError(e && e.message !== undefined ? e.message : String(e));
}

function $isError(x) {
  return x != null && typeof x === "object" && typeof x.message === "string";
}

function $nn(x) {
  if (x == null) $runtimeError("non-null assertion failed: value is null");
  return x;
}

// $assert runs the block of an assert at loc, whose last form is expr, as the
// interpreter writes it, or "" if it has none. Called through a function value,
// it is told neither, and the block says what expr is (see $asserts).
function $assert(blk, msg, expr, loc) {
  if (!blk()) {
    if (expr === undefined) expr = $exprs.get(blk);
    let text = "Assertion failed" + (msg != null ? ": " + msg : "") + "\n";
    if (expr === "") text = "Empty assertion block";
    else if (expr !== undefined) text += "  Expression: " + expr + "\n";
    throw new $Raised(new $AssertionError(text), loc ? "\n  Location: " + loc : "");
  }
  return null;
}
const $exprs = new WeakMap();
function $asserts(blk, expr) { $exprs.set(blk, expr); return blk; }

// ---- numbers ----
// Int is a JS number, exact up to 2^53; past that an Int operation stops
// the program ($Unsupported) rather than silently losing precision (Dang's
// Int is 64-bit). It has no -0, which JS makes of 0 * -5 or -1 / 2: adding 0
// to that makes it 0, and leaves every other number alone.

function $int(n) {
  if (!Number.isSafeInteger(n)) throw new $Unsupported("integer overflow: " + n + " is outside the JS backend's 53-bit Int range");
  return n + 0;
}
// $intRange refuses an Int decoded from data that the interpreter holds and
// JS can't: unrescuable, like an Int operation's overflow.
function $intRange(path, s) {
  throw new $Unsupported($matErr(path, "integer " + s + " is outside the JS backend's 53-bit Int range"));
}
const $maxSafe = BigInt(Number.MAX_SAFE_INTEGER);
function $imul(a, b) { return $int(a * b); }
function $idiv(a, b) {
  if (b === 0) $runtimeError("division by zero");
  return Math.trunc(a / b) + 0;
}
function $imod(a, b) {
  if (b === 0) $runtimeError("modulo by zero");
  return (a % b) + 0;
}
function $fdiv(a, b) {
  if (b === 0) $runtimeError("division by zero");
  return a / b;
}
function $fmod(a, b) {
  if (b === 0) $runtimeError("modulo by zero");
  return a % b;
}

// Arithmetic on a Numeric type parameter's values: isInt is the argument
// saying which number it stands for in the call (true for Int, false for
// Float), undefined where the call couldn't say (through a function value).
// Where the answer depends on it and it's unknown, they raise: the runtime
// can't tell 7 from 7.0, and an Int's 0 is a Float's -0.0.
function $numUnknown() {
  $unsupported("telling whether a Numeric value is an Int or a Float, where its type isn't known");
}
function $nint(isInt, n) {
  if (isInt === false) return n;
  if (isInt === true) return $int(n);
  if (Number.isInteger(n) && !Number.isSafeInteger(n) || Object.is(n, -0)) $numUnknown();
  return n;
}
function $ndiv(isInt, a, b) {
  if (isInt === true) return $idiv(a, b);
  // A fraction is a Float's; an exact quotient is the same either way.
  if (isInt === false || b === 0 || !Number.isInteger(a) || !Number.isInteger(b)) return $fdiv(a, b);
  const q = a / b;
  if (Number.isInteger(q) && !Object.is(q, -0)) return q;
  $numUnknown();
}

// ---- objects ----

// $has reports whether o has k itself, not from JS's Object.prototype, whose
// names (constructor, toString) are ones a Dang field may have too.
function $has(o, k) { return Object.prototype.hasOwnProperty.call(o, k); }

// $meta records a class's Dang name, its stored fields (for equality), its
// public ones (for display), and the display shapes of those whose values
// the runtime can't tell how to show (see $reprAs): Floats, which it can't
// tell from Ints, lists or maps of them, and a type parameter's values.
function $meta(C, name, fields, pub, floats) {
  C.prototype.$name = name;
  // Not read as .constructor, which may be a field.
  C.prototype.$class = C;
  C.$fields = fields;
  C.$pub = pub;
  C.prototype.$floats = floats;
}

// $inst records on an instance of a generic type the types its type parameters
// stand for, and the display shapes of its fields where those decide them, over
// its class's: a function of the types ($shapes) where a write may change those
// (see $set). $copyInst copies them to a copy of it.
function $hide(o, k, v) {
  Object.defineProperty(o, k, { value: v, enumerable: false, writable: true, configurable: true });
  return o;
}
function $inst(o, types, floats) {
  $hide(o, "$targs", types);
  if (typeof floats === "function") {
    $hide(o, "$shapes", floats);
    floats = floats(...types);
  }
  return floats === undefined ? o : $hide(o, "$floats", floats);
}
function $copyInst(o, from) {
  if (from.$targs) $hide(o, "$targs", from.$targs);
  if (from.$shapes) $hide(o, "$shapes", from.$shapes);
  if ($has(from, "$floats")) $hide(o, "$floats", from.$floats);
}

// $looping marks a class of statics that may hold themselves, as those of a
// type whose self { } keeps `[self]` do: nothing else is there to be held before
// it is whole.
function $looping(C) { C.$looping = true; }

// $statics marks a class of statics, whose namespace shows as `module NAME`.
function $statics(C, name) { C.prototype.$nsName = name; }

// $loadedStatics is ns, the statics of the type owner, to read name of: nothing
// yet where no import of the type's module has run, or, for a type declared in
// another's body, none of the outer type has been made.
function $loadedStatics(ns, owner, name) {
  return ns ?? $runtimeError("static " + $quote(name) + " of " + owner + " is unavailable");
}

// $ready is v, the field name, as the statics of a type declared beside it read
// it: they are computed before the fields with computed defaults are.
function $ready(v, name) {
  return v === undefined ? $runtimeError($quote(name) + " is not set yet") : v;
}

// $receiver is the self that a method of such statics runs with: the namespace
// as another object, as the interpreter's is, by which it tells where a value
// that holds itself comes round (see $holdsItself). It reads what the namespace
// holds as it is, which may be still to come.
function $receiver(o) {
  const of = $has(o, "$of") ? o.$of : o;
  return $hide(Object.create(of), "$of", of);
}

// $self is the self that a method of o runs with where o may hold what doesn't
// equal itself (see $eq): another object, as the interpreter's always is.
function $self(o) {
  const c = o.$clone();
  return o.$made ? $hide(c, "$made", o.$made) : c;
}

// $recordType records on a record just made how its type is written, for
// $holdsItself, where one of its fields may lead to such statics.
function $recordType(rec, type) { return $hide(rec, "$type", type); }

// $floatFields records the display shapes of a record's fields, like $meta
// does for a class.
function $floatFields(rec, floats) {
  Object.defineProperty(rec, "$floats", { value: floats, enumerable: false, writable: true });
  return rec;
}

// $input is a GraphQL input type's constructor as a function value: a
// record of the fields it is passed, in the input's order (names), its
// type and Float fields marked as $floatFields does. A field not passed is absent,
// and one passed null is null.
function $input(names, floats) {
  return (...a) => {
    const o = {};
    names.forEach((k, i) => { if (a[i] !== undefined) o[k] = a[i]; });
    return $floatFields(o, floats);
  };
}

// $localClass links the class one evaluation of a local type declaration
// makes to the declaration's base class: type tests use the base, so that
// values of every evaluation match, and $eq compares them as one type.
function $localClass(C, base) {
  Object.setPrototypeOf(C.prototype, base.prototype);
  C.$base = base;
  return C;
}

// $withLocal runs f with the factories of local types set on their base
// classes, given as (base, factory) pairs: decoding into a local type builds
// it through the factory of the evaluation the decoding code sees.
function $withLocal(pairs, f) {
  const saved = [];
  for (let i = 0; i < pairs.length; i += 2) {
    saved.push(pairs[i].$new);
    pairs[i].$new = pairs[i + 1];
  }
  try {
    return f();
  } finally {
    for (let i = 0; i < pairs.length; i += 2) pairs[i].$new = saved[i / 2];
  }
}

// $fragment builds a class for the result of `... on T {{ fields }}`: an
// instance of T (so type tests match) holding just the selected fields.
function $fragment(C, keys, floats) {
  const N = function () {};
  N.prototype = Object.create(C.prototype);
  N.prototype.$class = N;
  N.prototype.$floats = floats;
  N.prototype.$clone = function () { return $own(new N(), this); };
  N.$fields = keys;
  N.$pub = keys;
  N.$fragment = true;
  return N;
}

// $field reads field k of a GraphQL input object, one left out as null.
function $field(o, k) { return $has(o, k) ? o[k] ?? null : null; }

// $own copies a record's fields onto o as its own, past any getter its
// prototype has for them.
function $own(o, rec) {
  for (const k of Object.keys(rec)) {
    Object.defineProperty(o, k, { value: rec[k], writable: true, enumerable: true, configurable: true });
  }
  return o;
}

// $frag applies inline fragments to a value, or to each element of a list:
// f maps a value to its fragment's result, or $NOFRAG. A non-null fragment
// (`... on T!`) raises instead of yielding null: miss names the fragments'
// types then, and nullMiss too if a null value raises (single values only).
const $NOFRAG = Symbol("nofrag");
function $frag(v, f, miss, nullMiss) {
  if (v == null) {
    if (nullMiss) $runtimeError("inline fragment type assertion failed: expected one of " + nullMiss + ", got null");
    return null;
  }
  const one = (x) => {
    if (x == null) $runtimeError("inline fragment selection requires an object value, got dang.NullValue");
    const r = f(x);
    if (r !== $NOFRAG) return r;
    if (miss) $runtimeError("inline fragment type assertion failed: expected one of " + miss + ", got " + x.$name);
    return null;
  };
  return Array.isArray(v) ? v.map(one) : one(v);
}

function $isRecord(x) {
  return x != null && typeof x === "object" && Object.getPrototypeOf(x) === Object.prototype;
}

// $hasFields reports whether record x has exactly the fields keys.
function $hasFields(x, keys) {
  const have = Object.keys(x);
  return have.length === keys.length && keys.every((k) => $has(x, k));
}

// ---- types ----
// Types at runtime, for what a value doesn't say (see jsgen_types.go). A type is
//   {k: "n", s, int}     one with a name: s is the display shape of its values
//                        (see $reprAs), and int whether it is Int (or Float)
//   {k: "!", t}          non-null t
//   {k: "l", t}, {k: "m", t}   a list, a map
//   {k: "r", n, ts}      a record: its fields' names, sorted, and their types
//   {k: "u", ts}         a union
// or $free, one nothing has decided, which stands for any; a type with $free
// in it says that (free). A type that isn't known here is undefined. A type
// that patterns name has fits, the named types whose values are of it, and
// test, whether a value is.

const $free = { k: "?", free: true };
function $tname(s, int) { return { k: "n", s, int }; }
function $tnn(t) {
  if (t === undefined || t.k === "!") return t;
  return t.$nn || (t.$nn = { k: "!", t, free: t.free });
}
function $tnull(t) { return t !== undefined && t.k === "!" ? t.t : t; }
function $tlist(t) {
  return t === undefined ? t : t.$l || (t.$l = { k: "l", t, free: t.free });
}
function $tmap(t) {
  return t === undefined ? t : t.$m || (t.$m = { k: "m", t, free: t.free });
}
function $trec(n, ts) { return ts.includes(undefined) ? undefined : { k: "r", n, ts, free: ts.some((t) => t.free) }; }
function $tunion(...ts) { return ts.includes(undefined) ? undefined : { k: "u", ts, free: ts.some((t) => t.free) }; }

// $isInt says whether a Numeric type parameter that stands for t stands for
// Int, rather than Float, and $shapeOf is the display shape of t's values.
function $isInt(t) { return t === undefined ? t : t.k === "!" ? $isInt(t.t) : t.int; }
function $shapeOf(t) {
  if (t === undefined || t.free) return "?";
  switch (t.k) {
    case "!": return $shapeOf(t.t);
    case "l":
    case "m": {
      const s = $shapeOf(t.t);
      return s === 0 ? 0 : [t.k, s];
    }
    case "r": {
      const s = {};
      t.n.forEach((k, i) => { s[k] = $shapeOf(t.ts[i]); });
      return s;
    }
    case "u": return $unionShape(t.ts);
  }
  return t.s;
}
// $unionShape is that of values each of one of the types ts, told apart by
// kind, as the compiler's unionShape.
function $unionShape(ts) {
  const lists = [], maps = [], objects = [];
  let ints = false, floats = false, known = true;
  const add = (t) => {
    t = $tnull(t);
    if (t === undefined || t.free) known = false;
    else if (t.k === "u") t.ts.forEach(add);
    else if (t.k === "l") lists.push(t.t);
    else if (t.k === "m") maps.push(t.t);
    else if (t.int === undefined) objects.push(t);
    else if (t.int) ints = true;
    else floats = true;
  };
  ts.forEach(add);
  if (!known) return "?";
  const of = (k, ts) => {
    const s = ts.length ? $unionShape(ts) : 0;
    return s === 0 ? 0 : [k, s];
  };
  return ["u", ints && floats ? "?" : floats ? "f" : 0, of("l", lists), of("m", maps), objects.length === 1 ? $shapeOf(objects[0]) : 0];
}

// $targ is what the type parameter i of o's type stands for, and $view is o as
// a value of the instance of its type with other arguments, which it is too: a
// copy, for its methods to see, that keeps what o was made with ($made). One of
// types that is undefined is what o was made with.
function $targ(o, i) { return o.$targs && o.$targs[i]; }
function $view(o, types) {
  const have = o.$targs || [], made = o.$made || have;
  const want = types ? types.map((t, i) => (t === undefined ? made[i] : t)) : made;
  if (want.every((t, i) => t === have[i])) return o;
  return $hide($hide(o.$clone(), "$targs", want), "$made", made);
}

// $through is f of o, a read of a member of o through an interface. table has,
// for each generic type whose values it may be, what a method of its runs with
// where the interface says, and what a list or map it returns records, both
// made of what o was made with and of the types s of the code reading it (see
// ifaceRead in jsgen_types.go).
function $through(o, table, s, f) {
  if (o == null) return f(o);
  const entry = table.find((e) => o instanceof e[0]);
  if (!entry) return f(o);
  const made = o.$made || o.$targs || [];
  const v = f($view(o, entry[1] && entry[1](made, s)));
  if (!entry[2]) return v;
  const t = entry[2](made, s);
  return typeof v === "function" ? $adapt(v, (g) => (...a) => $retype(g(...a), t)) : $retype(v, t);
}
// $keepNN is t, which says nothing of null, non-null if what it is read of is.
function $keepNN(made, t) { return made === undefined ? made : made.k === "!" ? $tnn(t) : t; }

// $as records on a list, map or record just made the type it is of ($ty), and
// $retype gives a list or map, and those in it, the type of where it is handed
// off. One of a type that isn't decided keeps its own.
function $as(v, t) {
  return v == null || t === undefined || t.free ? v : $hide(v, "$ty", t);
}
function $retype(v, t) {
  if (v == null || t === undefined) return v;
  if (t.k === "!") return $retype(v, t.t);
  if (t.k === "l" && Array.isArray(v)) {
    if (v.$ty === t) return v;
    return $as($keep($nests(t.t) ? v.map((x) => $retype(x, t.t)) : v.slice(), v), t);
  }
  if (t.k === "m" && v instanceof Map) {
    if (v.$ty === t) return v;
    const m = new Map(v);
    if ($nests(t.t)) for (const [k, x] of v) m.set(k, $retype(x, t.t));
    return $as($keep(m, v), t);
  }
  return v;
}
function $nests(t) { return t.k === "!" ? $nests(t.t) : t.k === "l" || t.k === "m"; }
// $keep gives a list or map made of another's elements its type.
function $keep(v, from) { return from.$ty ? $hide(v, "$ty", from.$ty) : v; }

// $is reports whether v is a value of type t, which a pattern names: a list,
// map or record by the type it recorded, or, where that isn't decided, by what
// it holds.
function $is(v, t) {
  if (v == null) return false;
  switch (t.k) {
    case "!": return $is(v, t.t);
    case "u": return t.ts.some((o) => $is(v, o));
    case "l": return Array.isArray(v) && $holds(v.$ty && v.$ty.t, t.t, () => v.every((x) => $inhabits(x, t.t)));
    case "m": return v instanceof Map && $holds(v.$ty && v.$ty.t, t.t, () => [...v.values()].every((x) => $inhabits(x, t.t)));
    case "r":
      return $isRecord(v) && $hasFields(v, t.n) &&
        t.n.every((k, i) => $holds(v.$ty && v.$ty.ts[i], t.ts[i], () => $inhabits(v[k], t.ts[i])));
  }
  return t.test(v);
}
function $inhabits(v, t) { return v == null ? t.k !== "!" : $is(v, t); }
function $holds(have, want, elementwise) {
  return have === undefined || have.free ? elementwise() : $fits(have, want);
}

// $fits reports whether every value of type h is one of w.
function $fits(h, w) {
  if (h.k === "u") return h.ts.every((o) => $fits(o, w));
  if (w.k === "u") return w.ts.some((o) => $fits(h, o));
  if (h.k === "!" && $tnull(h).k === "u") return $tnull(h).ts.every((o) => $fits($tnn(o), w));
  if (w.k === "!") {
    if (h.k !== "!") return false;
    if (w.t.k === "u") return w.t.ts.some((o) => $fits(h, $tnn(o)));
  }
  h = $tnull(h);
  w = $tnull(w);
  if (h.k !== w.k) return false;
  switch (h.k) {
    case "l":
    case "m":
      return $fits(h.t, w.t);
    case "r":
      return h.n.length === w.n.length && h.n.every((k, i) => k === w.n[i] && $fits(h.ts[i], w.ts[i]));
  }
  return h === w || w.fits !== undefined && w.fits.has(h);
}

// $join is the element type of a list or map holding what ones of a and b do:
// the one the other fits, or else either's; an empty one's doesn't count.
function $join(a, aEmpty, b, bEmpty) {
  if (aEmpty) return bEmpty ? a : b;
  if (bEmpty) return a;
  if (a === undefined || b === undefined || a.free || b.free) return $free;
  return $fits(a, b) ? b : $fits(b, a) ? a : $tunion(a, b);
}
// $elemOf is the element type a list or map recorded.
const $elemOf = (xs) => xs.$ty && xs.$ty.t;
// $wrote is the type that v, of static type t, brings to a list or map it is
// written into.
function $wrote(v, t) {
  if (v == null) return $free;
  if (typeof v === "object" && !(v instanceof $Enum) && !(v instanceof $ScalarData)) return $tnn(v.$ty);
  if ($tnull(t) === undefined || $tnull(t).k !== "u") return $tnn(t);
  const of = $tnull(t).ts.find((o) => {
    if ($tnull(o).test === undefined) $unsupported("telling which type of a union a value is of");
    return $is(v, o);
  });
  return of && $tnn(of);
}

// $set is a copy-on-write field write: the object with k set to v. types are
// the arguments of the instance it is written as, where that may not be the one
// it was made as.
function $set(o, k, v, types) {
  if (o == null) $runtimeError("cannot set " + k + " on null");
  let c;
  if (typeof o.$clone === "function") c = o.$clone();
  else {
    c = Object.assign({}, o);
    if (o.$floats) $floatFields(c, o.$floats);
    if (o.$ty) $hide(c, "$ty", o.$ty);
    if (o.$type) $recordType(c, o.$type);
  }
  c[k] = v;
  if (types) {
    types = types.map((t, i) => (t === undefined ? $targ(o, i) : t));
    $hide(c, "$targs", types);
    if (c.$shapes) $hide(c, "$floats", c.$shapes(...types));
  }
  return c;
}

function $call0(f, ...types) { return f == null ? null : f(...types); }

// $bind is o's method k as a function value, and $bindBuiltin a builtin's: f of
// r, taking width arguments, then types. $bindGeneric is one passed them by the
// call (see $poly), and $bindTyped is f, whose results record the type t.
function $bind(o, k) { return (...a) => o[k](...a); }
function $bindBuiltin(f, r, width, ...types) {
  return (...a) => {
    a.length = width;
    return f(r, ...a, ...types);
  };
}
function $bindGeneric(f, r) { return (...a) => f(r, ...a); }
function $bindTyped(t, f) { return (...a) => $as(f(...a), t); }

// $adapt is the function f as another type, which wrap makes of it: with its
// parameters in another order, or passing it what its type variables are.
function $adapt(f, wrap) {
  if (f == null) return f;
  const g = wrap(f);
  if ($fnNames.has(f)) $fnNames.set(g, $fnNames.get(f));
  if ($exprs.has(f)) $asserts(g, $exprs.get(f));
  return g;
}

// $poly is f, a generic function taking width arguments and then what its type
// variables stand for, as a function value: a call of one passes its site
// instead, which table reads them by (see valueSite in jsgen_types.go).
function $poly(f, width, table) {
  return $adapt(f, (f) => (...a) => {
    const site = a[width];
    a.length = width;
    return f(...a, ...$types(table, site));
  });
}
function $types(table, site) {
  if (site === undefined) return [];
  const types = table[typeof site === "number" ? site : site[0]];
  return typeof types === "function" ? types(site) : types || [];
}

// $fnNames holds how functions show, for those that may be shown: $named says
// it of f, unless it is known already, $relabel gives f the parameter names it
// is handed off with, and $readFn is f read out of an object's field (bound), or
// a record's.
const $fnNames = new WeakMap();
function $named(f, name) {
  if (typeof f === "function" && name !== undefined && !$fnNames.has(f)) $fnNames.set(f, name);
  return f;
}
function $relabel(f, names) {
  const have = $fnNames.get(f);
  if (have === undefined) return f;
  const g = (...a) => f(...a);
  if ($exprs.has(f)) $asserts(g, $exprs.get(f));
  $fnNames.set(g, have.replace(/\[(.*)\]/, (_, ps) => "[" + ps.split(" ").map((p) => ($has(names, p) ? names[p] : p)).join(" ") + "]"));
  return g;
}
function $readFn(f, name, bound) {
  $named(f, name);
  const have = $fnNames.get(f);
  if (!bound || have === undefined || !have.startsWith("function(")) return f;
  return $named((...a) => f(...a), "bound_method(" + have + ")");
}
// $ifaceFn is f, the member k of o, read through an interface: a method of its
// class ($fns), or the function a block field holds.
function $ifaceFn(f, o, k) {
  if (!$has(o, k)) return $named(f, "bound_method(" + o.$fns[k] + ")");
  const have = $fnNames.get($readFn(o[k], undefined, true));
  return have === undefined ? f : $named(f, have);
}

// ---- enums ----

class $Enum {
  constructor(ns, name, index) { this.$enum = ns; this.name = name; this.index = index; }
  toString() { return this.name; }
}

// An enum's namespace holds its values; it shows as "module NAME" (see $NS).
function $enum(name, names) {
  const ns = new $NS(name);
  const values = names.map((n, i) => (ns[n] = new $Enum(ns, n, i)));
  ns.values = values;
  return ns;
}

// $enumValue is the value of enum ns named name. A GraphQL response may hold
// one the schema the code was checked against lacks, as the schema grows:
// it is a value of the enum all the same, made once, so that it equals
// itself, and orders after the others (see $cmp), as in the interpreter.
const $enumExtras = new WeakMap();
function $enumValue(ns, name) {
  const v = $has(ns, name) ? ns[name] : undefined;
  if (v instanceof $Enum) return v;
  let extra = $enumExtras.get(ns);
  if (!extra) $enumExtras.set(ns, (extra = new Map()));
  if (!extra.has(name)) extra.set(name, new $Enum(ns, name, -1));
  return extra.get(name);
}

// ---- GraphQL scalars ----

// $ScalarData is a value of a schema's scalar that isn't a string, such as a
// number: raw is the data, and text its JSON, which it reads as where a String
// is due. It shows, orders and encodes as the data it is, as in the interpreter
// (ScalarValue.Encoded).
class $ScalarData {
  constructor(raw) {
    this.raw = raw;
    this.text = $renderJSON(raw, true, true, "", 0);
  }
  toString() { return this.text; }
}

// $text is a scalar's text, where a String or another scalar is due.
function $text(v) { return v instanceof $ScalarData ? v.text : v; }

// $scalarEq compares two values of a schema's scalar, either of which may be
// null: one that is a string isn't the data its text spells.
function $scalarEq(a, b) {
  if (a instanceof $ScalarData && b instanceof $ScalarData) return a.text === b.text;
  return a == null ? b == null : a === b;
}

// ---- equality and ordering ----

// No function equals any, itself included, nor does NaN, so a list or map that
// holds one isn't equal to itself. An object or a record is, whatever it holds;
// but a method's self is another object than the one it was called on ($self,
// $receiver), so that one is compared by what it holds.
//
// Statics may hold themselves (see $looping), and all else is immutable, so met
// has the pairs of those compared so far: one met again counts as equal, as the
// first difference anywhere ends the comparison.
function $eq(a, b, met) {
  if (a === b && (typeof a !== "object" || a === null || a instanceof $Enum)) return typeof a !== "function";
  // Decoded data holding null equals null.
  if (a instanceof $Decoded && a.raw === null) a = null;
  if (b instanceof $Decoded && b.raw === null) b = null;
  if (a == null || b == null) return a == b;
  if (a instanceof $ScalarData || b instanceof $ScalarData) {
    // The string is a String, which it equals, or a value of the scalar, which
    // it doesn't: compared here, inside a list or as a type variable's value,
    // nothing says.
    if ((typeof a === "string" || typeof b === "string") && $text(a) === $text(b)) {
      $unsupported("comparing a GraphQL scalar the server sent as a value other than a string, " + $text(a) + ", with the string of its text, where its type doesn't say which kind of string");
    }
    return $scalarEq(a, b);
  }
  if (typeof a !== "object" || typeof b !== "object") return false;
  if (a instanceof $Decoded || b instanceof $Decoded) {
    return a instanceof $Decoded && b instanceof $Decoded && $dataKey(a.raw) === $dataKey(b.raw);
  }
  if (Array.isArray(a)) {
    if (!Array.isArray(b) || a.length !== b.length) return false;
    for (let i = 0; i < a.length; i++) if (!$eq(a[i], b[i], met)) return false;
    return true;
  }
  if (a instanceof Map) {
    if (!(b instanceof Map) || a.size !== b.size) return false;
    for (const [k, v] of a) {
      if (!b.has(k) || !$eq(v, b.get(k), met)) return false;
    }
    return true;
  }
  if (a === b) return true;
  const pa = Object.getPrototypeOf(a), pb = Object.getPrototypeOf(b);
  if (pa !== pb && !(pa.$class && pb.$class && (pa.$class === pb.$class || pa.$class.$base && pa.$class.$base === pb.$class.$base))) return false;
  if (pa === Object.prototype) {
    const ka = Object.keys(a), kb = Object.keys(b);
    if (ka.length !== kb.length) return false;
    for (const k of ka) {
      if (typeof a[k] === "function") continue;
      if (!$has(b, k) || !$eq(a[k], b[k], met)) return false;
    }
    return true;
  }
  if (a instanceof $Enum) return false;
  const C = a.$class, fields = C && C.$fields;
  if (!fields) return a === b;
  if (C.$looping) {
    met = met || new Map();
    if (!met.has(a)) met.set(a, new Set());
    if (met.get(a).has(b)) return true;
    met.get(a).add(b);
  }
  for (const f of fields) if (!$eq(a[f], b[f], met)) return false;
  return true;
}

// $strcmp compares strings by code point, as Go compares UTF-8 bytes. Where
// a byte of invalid UTF-8 (see $fromBytes) differs, the rest compares as
// bytes.
function $strcmp(a, b) {
  if (a === b) return 0;
  const n = Math.min(a.length, b.length);
  for (let i = 0; i < n; i++) {
    const x = a.charCodeAt(i), y = b.charCodeAt(i);
    if (x !== y) {
      const paired = i > 0 && a.charCodeAt(i - 1) >= 0xd800 && a.charCodeAt(i - 1) <= 0xdbff;
      if (!paired && ((x >= 0xdc80 && x <= 0xdcff) || (y >= 0xdc80 && y <= 0xdcff))) {
        const p = $toBytes(a.slice(i)), q = $toBytes(b.slice(i));
        const m = Math.min(p.length, q.length);
        for (let k = 0; k < m; k++) if (p[k] !== q[k]) return p[k] < q[k] ? -1 : 1;
        return p.length < q.length ? -1 : p.length > q.length ? 1 : 0;
      }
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
  if (a instanceof $ScalarData || b instanceof $ScalarData) {
    // Two that are numbers, a timestamp or a BigInt, order as numbers.
    const x = a instanceof $ScalarData && $rat(a.text, 1e6), y = b instanceof $ScalarData && $rat(b.text, 1e6);
    if (!x || !y) return $strcmp($text(a), $text(b));
    const l = x.n * y.d, r = y.n * x.d;
    return l < r ? -1 : l > r ? 1 : 0;
  }
  switch (typeof a) {
    case "number": return a < b ? -1 : a > b ? 1 : 0;
    case "string": return $strcmp(a, b);
    case "boolean": return a ? 1 : -1;
  }
  if (a instanceof $Enum) {
    // A value the enum doesn't declare (see $enumValue) orders after those
    // it does, by name.
    if (a.index < 0 && b.index < 0) return $strcmp(a.name, b.name);
    return (a.index < 0 ? Infinity : a.index) - (b.index < 0 ? Infinity : b.index);
  }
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
    fields = (a.$class && a.$class.$fields) || [];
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

// $disp renders a value as toString and interpolation do.
function $disp(v) {
  return $dispAs(0, v);
}

// $dispAs is $disp for a value of the display shape s (see $reprAs).
function $dispAs(s, v) {
  if (typeof v === "string") return v;
  if (v instanceof $Enum) return v.name;
  if (v instanceof $ScalarData) return v.text;
  return $reprAs(s, v);
}

// $quote quotes a string as Go's strconv.Quote does, with `${` escaped as
// Dang's Repr does: what Go calls printable, letters, marks, numbers,
// punctuation, symbols and the ASCII space, is written as it is.
const $goEscapes = { 7: "\\a", 8: "\\b", 9: "\\t", 10: "\\n", 11: "\\v", 12: "\\f", 13: "\\r", 34: '\\"', 92: "\\\\" };
const $printable = /[\p{L}\p{M}\p{N}\p{P}\p{S}]/u;
function $quote(s, plain) {
  let out = '"';
  let prev = "";
  for (const ch of s) {
    const c = ch.codePointAt(0);
    if ($goEscapes[c]) out += $goEscapes[c];
    else if (c < 0x20 || c === 0x7f) out += "\\x" + c.toString(16).padStart(2, "0");
    else if (c >= 0xdc80 && c <= 0xdcff) out += "\\x" + (c - 0xdc00).toString(16); // a byte of invalid UTF-8 (see $fromBytes)
    else if (c > 0x7f && !$printable.test(ch)) out += c < 0x10000 ? "\\u" + c.toString(16).padStart(4, "0") : "\\U" + c.toString(16).padStart(8, "0");
    else if (ch === "{" && prev === "$" && !plain) out = out.slice(0, -1) + "\\${";
    else out += ch;
    prev = ch;
  }
  return out + '"';
}

// $goQuote is Go's strconv.Quote (%q), without Dang's `${` escape.
function $goQuote(s) { return $quote(s, true); }

function $repr(v) {
  return $reprAs(0, v);
}

// $reprAs renders a value of the display shape s, which the compiler builds
// from the value's static type (see jsgen_display.go), saying what the
// runtime can't tell: whether a number holding an integer is an Int or a
// Float. A shape is
//   0             the value as it is: a number is an Int; a record, or a
//                 class instance (as a call to its type), shows its fields
//                 by the shapes it carries ($floatFields, $meta)
//   "f"           a Float
//   ["l", s]      a list of values of shape s; ["m", s] a map of them
//   {k: s, ...}   a record or class instance, its field k shown as s
//   ["u", n, l, m, o]   a union: a number of shape n, a list of l, a map of m
//                 or anything else of o
//   "?" (or undefined) a value of a type not known here, such as a type
//                 parameter's in a generic function called through a
//                 function value: a number holding an integer stops the
//                 program, as either answer may be wrong.
function $reprAs(s, v) {
  if (v === null || v === undefined) return "null";
  if (Array.isArray(s) && s[0] === "u") s = typeof v === "number" ? s[1] : Array.isArray(v) ? s[2] : v instanceof Map ? s[3] : s[4];
  switch (typeof v) {
    case "string": return $quote(v);
    case "number":
      if (s === "f" || !Number.isInteger(v)) return $dispFloat(v);
      if (s === "?" || s === undefined) $dispUnknown();
      return String(v);
    case "boolean": return String(v);
    case "function":
      if (!$fnNames.has(v)) $unsupported("showing a block or function written where nothing names it");
      return $fnNames.get(v);
  }
  const unknown = s === "?" || s === undefined;
  if (Array.isArray(v)) {
    const e = unknown ? "?" : Array.isArray(s) && s[0] === "l" ? s[1] : 0;
    return "[" + v.map((x) => $reprAs(e, x)).join(", ") + "]";
  }
  if (v instanceof $Decoded) return $dataRepr(v.raw);
  if (v instanceof $ScalarData) return $dataReprOf(v.raw);
  if (v instanceof Map) {
    if (v.size === 0) return "[:]";
    const e = unknown ? "?" : Array.isArray(s) && s[0] === "m" ? s[1] : 0;
    return "[" + [...v].map(([k, x]) => $quote(k) + ": " + $reprAs(e, x)).join(", ") + "]";
  }
  if (v instanceof $Enum) return v.$enum.$nsName + "." + v.name;
  if (v.$nsName !== undefined) return "module " + v.$nsName;
  if (v instanceof $Operation) return "<" + v.api + ": " + v.document + ">";
  const fs = s !== null && typeof s === "object" && !Array.isArray(s) ? s : null;
  if ($isRecord(v)) {
    const fields = Object.keys(v).filter((k) => typeof v[k] !== "function").map((k) => k + ": " + $reprField(v, k, fs)).join(", ");
    // A GraphQL input object is a record here, but shows as the call to its
    // type, as the interpreter shows it: the shapes it carries name the type.
    if (v.$floats && v.$floats.$n) return v.$floats.$n + "(" + fields + ")";
    return "{{" + fields + "}}";
  }
  const C = v.$class;
  if (C && C.$fields) {
    // An instance is the call to its type that builds it, `Point(x: 1)`, or
    // `Add()` with no fields shown; a fragment's projection holds only the
    // fields it selected, so it is the record it is.
    const fields = C.$pub.filter((k) => typeof v[k] !== "function").map((k) => k + ": " + $reprField(v, k, fs)).join(", ");
    if (C.$fragment) return "{{" + fields + "}}";
    return v.$name + "(" + fields + ")";
  }
  return String(v);
}

// $reprField renders field k of a record or class instance v: as the shape
// its type's says (fs), else as the shape v carries for it.
function $reprField(v, k, fs) {
  const own = v.$floats;
  const s = fs && $has(fs, k) ? fs[k] : own && $has(own, k) ? own[k] : 0;
  return $reprAs(s, v[k]);
}

function $dispUnknown() {
  $unsupported("displaying a number that may be an Int or a Float, where its type doesn't say which");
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

// $getAt reads the element a write goes through (`xs[i].a = v`, `m[k] +=
// v`): one that isn't there raises, as in the interpreter (see
// indexOutOfRange and missingKey). target is how the write is written.
function $getAt(xs, i, target) {
  if (xs instanceof Map) {
    if (!xs.has(i)) $runtimeError("cannot assign to " + target + ": no key " + $goQuote(i));
    return xs.get(i);
  }
  if (i < 0 || i >= xs.length) {
    $runtimeError("cannot assign to " + target + ": index " + i + " is out of range (length " + xs.length + ")");
  }
  return xs[i];
}

// $setAt is a copy-on-write element write: list xs with element i set to v,
// or map xs with key i set to v, which adds a missing key. v, of static type t,
// may not fit the type of xs, so the copy is of one that both do.
function $setAt(xs, i, v, target, t) {
  if (xs instanceof Map) {
    const c = new Map(xs);
    c.set(i, v);
    return $as(c, $tmap($join($elemOf(xs), xs.size === 0, $wrote(v, t), false)));
  }
  if (i < 0 || i >= xs.length) $getAt(xs, i, target);
  const c = xs.slice();
  c[i] = v;
  return $as(c, $tlist($join($elemOf(xs), false, $wrote(v, t), false)));
}

function $cat(a, b) {
  return $as(a.concat(b), $tlist($join($elemOf(a), a.length === 0, $elemOf(b), b.length === 0)));
}

// $sel applies a {{ }} selection: to each element of a list, nothing to
// null.
function $sel(v, f, t) {
  if (v == null) return null;
  if (Array.isArray(v)) return $as(v.map((x) => $sel(x, f, t && $tnull(t).t)), t && $tnull(t));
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

// $fuse is s, strings put together: where the bytes of one character were kept
// apart in them, it has that character, as Go's strings, which are bytes, do.
function $fuse(s) {
  return /[\udc80-\udcff]{2}/.test(s) ? $fromBytes($toBytes(s)) : s;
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

// $rune is a code point as Go's []rune and strings.Map see it: a byte of
// invalid UTF-8 (see $fromBytes) is U+FFFD.
function $rune(ch) {
  const c = ch.charCodeAt(0);
  return c >= 0xdc80 && c <= 0xdcff ? "\ufffd" : ch;
}

function $mapRunes(s, f) {
  // Fast path: ASCII maps one to one.
  if (/^[\x00-\x7f]*$/.test(s)) return f(s);
  let out = "";
  for (let ch of s) {
    ch = $rune(ch);
    const m = f(ch);
    out += m.length === ch.length || [...m].length === 1 ? m : ch;
  }
  return out;
}

// $iotaUpper is the capital of c, a small Greek letter with an iota under it.
function $iotaUpper(c) {
  const cp = c.codePointAt(0);
  if (cp < 0x1f80 || cp > 0x1ff3) return "";
  if (cp < 0x1fb0 && cp % 16 < 8) return String.fromCharCode(cp + 8);
  return cp === 0x1fb3 || cp === 0x1fc3 || cp === 0x1ff3 ? String.fromCharCode(cp + 9) : "";
}

// $padBy pads s to w code points with fill, one character, left(total) of
// the padding on the left.
function $padBy(name, s, w, fill, left) {
  if (fill == null) fill = " ";
  if ($cpLen(fill) !== 1) $runtimeError(name + ": fill must be a single character, got " + $goQuote(fill));
  const total = w - $cpLen(s);
  if (total <= 0) return s;
  const l = left(total);
  return $fuse(fill.repeat(l) + s + fill.repeat(total - l));
}

// $base64Bad is the byte of src that Go's base64 decoder reports as the one
// it stops at, or -1 where it decodes: it takes line breaks anywhere, and no
// other space, and requires the padding, which atob doesn't.
function $base64Bad(src) {
  const n = src.length;
  let i = 0;
  const skip = () => { while (i < n && (src[i] === 10 || src[i] === 13)) i++; };
  for (;;) {
    for (let j = 0; j < 4; j++) {
      skip();
      if (i === n) return j === 0 ? -1 : n - j;
      const c = src[i++];
      if (c >= 65 && c <= 90 || c >= 97 && c <= 122 || c >= 48 && c <= 57 || c === 43 || c === 47) continue;
      if (c !== 61 || j < 2) return i - 1;
      if (j === 2) {
        skip();
        if (i === n) return n;
        if (src[i] !== 61) return i - 1;
        i++;
      }
      skip();
      return i < n ? i : -1;
    }
  }
}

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
  // several characters (ß → SS) stays as it is, but for the few that Unicode
  // maps to one as well, as Go does: İ → i, and a Greek vowel with an iota
  // under it (ᾳ → ᾼ).
  toUpper(s) { return $mapRunes(s, (c) => $iotaUpper(c) || c.toUpperCase()); },
  toLower(s) { return $mapRunes(s, (c) => (c === "\u0130" ? "i" : c.toLowerCase())); },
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
    const src = $toBytes(s), bad = $base64Bad(src);
    if (bad >= 0) $runtimeError("fromBase64: illegal base64 data at input byte " + bad);
    return $fromBytes(Array.from(atob(s.replace(/[\r\n]/g, "")), (c) => c.charCodeAt(0)));
  },
  toInt(s, base) {
    if (base == null) base = 10;
    if (base < 2 || base > 36) $runtimeError("toInt: base must be between 2 and 36, got " + base);
    const m = /^([+-]?)([0-9a-zA-Z]+)$/.exec(s);
    const digits = "0123456789abcdefghijklmnopqrstuvwxyz".slice(0, base);
    if (!m || ![...m[2].toLowerCase()].every((c) => digits.includes(c))) {
      $runtimeError("toInt: " + $quote(s) + " is not a base-" + base + " integer");
    }
    // No Int has more than 64 digits, in base 2.
    let n = 0n;
    const ds = m[2].toLowerCase().replace(/^0+/, "");
    if (ds.length <= 64) for (const c of ds) n = n * BigInt(base) + BigInt(digits.indexOf(c));
    if (m[1] === "-") n = -n;
    if (ds.length > 64 || !$isInt64(n)) $runtimeError("toInt: " + $quote(s) + " is out of range for Int");
    if (n > $maxSafe || n < -$maxSafe) throw new $Unsupported("toInt: " + $quote(s) + " is outside the JS backend's 53-bit Int range");
    return Number(n);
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
      return $fuse(out);
    }
    if (count < 0) return $fuse(s.split(old).join(nw));
    let out = "", i = 0;
    for (let n = 0; n < count; n++) {
      const j = s.indexOf(old, i);
      if (j < 0) break;
      out += s.slice(i, j) + nw;
      i = j + old.length;
    }
    return $fuse(out + s.slice(i));
  },
  padRight(s, w, fill) { return $padBy("padRight", s, w, fill, () => 0); },
  padLeft(s, w, fill) { return $padBy("padLeft", s, w, fill, (total) => total); },
  center(s, w, fill) { return $padBy("center", s, w, fill, (total) => Math.floor(total / 2)); },
  // By code points, as length counts; negative indexes count from the end.
  slice(s, start, end) {
    const cps = Array.from(s);
    const n = cps.length;
    const clamp = (i) => Math.min(Math.max(i < 0 ? i + n : i, 0), n);
    const from = clamp(start);
    const to = end == null ? n : clamp(end);
    return from >= to ? "" : cps.slice(from, to).map($rune).join("");
  },
  truncate(s, n) {
    if (n <= 0) return "";
    const cps = Array.from(s);
    return cps.length <= n ? s : cps.slice(0, n).map($rune).join("");
  },
  length(s) { return $cpLen(s); },
  isEmpty(s) { return s === ""; },
  containsMatch(s, re) { return $re(re).test(s); },
  match(s, re) {
    const r = $re(re, "g");
    r.lastIndex = 0;
    const m = r.exec(s);
    return m ? $match(s, m, r.$names) : null;
  },
  matchAll(s, re) {
    const r = $re(re, "g");
    return $reAll(s, r, -1).map((m) => $match(s, m, r.$names));
  },
  replaceMatches(s, re, tpl, count) {
    if (count == null) count = -1;
    const r = $re(re, "g");
    if (count < 0) return $fuse($reReplaceAll(s, r, (m) => $reExpand(tpl, m, r.$names)));
    let out = "", last = 0;
    for (const m of $reAll(s, r, count)) {
      out += s.slice(last, m.index) + $reExpand(tpl, m, r.$names);
      last = m.index + m[0].length;
    }
    return $fuse(out + s.slice(last));
  },
  rewriteMatches(s, re, count, f) {
    if (count == null) count = -1;
    const r = $re(re, "g");
    // Every match is found before the block runs, as in Go: the block may
    // use the same pattern.
    const all = $reAll(s, r, -1);
    let out = "", last = 0;
    for (let i = 0; i < all.length && (count < 0 || i < count); i++) {
      const m = all[i];
      out += s.slice(last, m.index) + f($match(s, m, r.$names));
      last = m.index + m[0].length;
    }
    return $fuse(out + s.slice(last));
  },
  // Go's regexp.Split.
  splitMatches(s, re, limit) {
    if (limit == null || limit <= 0) limit = -1;
    const r = $re(re, "g");
    if (re.length > 0 && s.length === 0) return [""];
    const parts = [];
    let beg = 0, end = 0;
    for (const m of $reAll(s, r, limit)) {
      if (limit > 0 && parts.length === limit - 1) break;
      end = m.index;
      if (m.index + m[0].length !== 0) parts.push(s.slice(beg, end));
      beg = m.index + m[0].length;
    }
    if (end !== s.length) parts.push(s.slice(beg));
    return parts;
  },
};

// $byteOffset is the UTF-8 offset of a UTF-16 index, as Go reports
// match positions.
function $byteOffset(s, i) {
  return $utf8.encode(s.slice(0, i)).length;
}

// $match is a Match of m, a match of a pattern whose capturing groups are
// named as names says (see $reTranslate).
function $match(s, m, names) {
  const named = new Map();
  // A name two groups share is the last one's, as in Go.
  for (let i = 1; i < names.length; i++) {
    if (names[i] !== null) named.set(names[i], m[i] === undefined ? null : m[i]);
  }
  return {
    string: m[0],
    start: $byteOffset(s, m.index),
    end: $byteOffset(s, m.index + m[0].length),
    captures: m.slice(1).map((c) => (c === undefined ? "" : c)),
    named,
  };
}

// $cpWidth is the UTF-16 width of the code point at i, which Go's matching
// steps over as one rune.
function $cpWidth(s, i) {
  const c = s.charCodeAt(i);
  return c >= 0xd800 && c <= 0xdbff && i + 1 < s.length && (s.charCodeAt(i + 1) & 0xfc00) === 0xdc00 ? 2 : 1;
}

// $reAll is Go's iteration over successive matches (regexp's allMatches),
// at most n of them unless n < 0: an empty match right after the previous
// match is skipped, and the search moves on a rune past an empty match.
function $reAll(s, r, n) {
  const out = [];
  let pos = 0, prevEnd = -1;
  while ((n < 0 || out.length < n) && pos <= s.length) {
    r.lastIndex = pos;
    const m = r.exec(s);
    if (m === null) break;
    const end = m.index + m[0].length;
    let accept = true;
    if (end === pos) {
      if (m.index === prevEnd) accept = false;
      pos += pos < s.length ? $cpWidth(s, pos) : 1;
    } else {
      pos = end;
    }
    prevEnd = end;
    if (accept) out.push(m);
  }
  return out;
}

// $reReplaceAll is Go's regexp.ReplaceAllString with repl making each
// replacement: an empty match right after a match isn't replaced.
function $reReplaceAll(s, r, repl) {
  let out = "", lastEnd = 0, pos = 0;
  while (pos <= s.length) {
    r.lastIndex = pos;
    const m = r.exec(s);
    if (m === null) break;
    const a0 = m.index, a1 = a0 + m[0].length;
    out += s.slice(lastEnd, a0);
    if (a1 > lastEnd || a0 === 0) out += repl(m);
    lastEnd = a1;
    const width = pos < s.length ? $cpWidth(s, pos) : 0;
    if (pos + width > a1) pos += width;
    else if (pos + 1 > a1) pos++;
    else pos = a1;
  }
  return out + s.slice(lastEnd);
}

// $reExpand is Go's Regexp.Expand of template tpl for match m: $name or
// ${name} is the longest name of letters, digits and _, a group's number or
// name; one that isn't a group's, or didn't take part, is empty; $$ is $,
// and a $ starting no name is itself.
function $reExpand(tpl, m, names) {
  let out = "", i = 0;
  for (;;) {
    const j = tpl.indexOf("$", i);
    if (j < 0) break;
    out += tpl.slice(i, j);
    i = j + 1;
    if (tpl[i] === "$") {
      out += "$";
      i++;
      continue;
    }
    let k = i, brace = false;
    if (tpl[k] === "{") {
      brace = true;
      k++;
    }
    const word = /^[\p{L}\p{Nd}_]+/u.exec(tpl.slice(k));
    if (!word || (brace && tpl[k + word[0].length] !== "}")) {
      out += "$";
      continue;
    }
    const name = word[0];
    i = k + name.length + (brace ? 1 : 0);
    let num = /^[0-9]+$/.test(name) && !(name[0] === "0" && name.length > 1) && name.length <= 8 ? Number(name) : -1;
    if (num >= 0) {
      if (num < m.length && m[num] !== undefined) out += m[num];
      continue;
    }
    for (let g = 1; g < names.length; g++) {
      if (names[g] === name && m[g] !== undefined) {
        out += m[g];
        break;
      }
    }
  }
  return out + tpl.slice(i);
}

// $re compiles a Go (RE2) pattern to a JS RegExp (see $reTranslate),
// cached; its $names name its capturing groups.
const $reCache = new Map();
function $re(src, extra = "") {
  const key = src + "\u0000" + extra;
  let r = $reCache.get(key);
  if (r) {
    r.lastIndex = 0;
    return r;
  }
  const t = $reTranslate(src);
  try {
    r = new RegExp(t.source, t.flags + extra);
  } catch (e) {
    $reRefuse(src, "JS reads it as no regexp (" + e.message + ")");
  }
  r.$names = t.names;
  $reCache.set(key, r);
  return r;
}

function $reRefuse(src, why) {
  $unsupported("the regexp " + $goQuote(src) + ": " + why);
}

// The POSIX classes, as ASCII ranges.
const $rePosix = {
  alnum: [[0x30, 0x39], [0x41, 0x5a], [0x61, 0x7a]],
  alpha: [[0x41, 0x5a], [0x61, 0x7a]],
  ascii: [[0x00, 0x7f]],
  blank: [[0x09, 0x09], [0x20, 0x20]],
  cntrl: [[0x00, 0x1f], [0x7f, 0x7f]],
  digit: [[0x30, 0x39]],
  graph: [[0x21, 0x7e]],
  lower: [[0x61, 0x7a]],
  print: [[0x20, 0x7e]],
  punct: [[0x21, 0x2f], [0x3a, 0x40], [0x5b, 0x60], [0x7b, 0x7e]],
  space: [[0x09, 0x0d], [0x20, 0x20]],
  upper: [[0x41, 0x5a]],
  word: [[0x30, 0x39], [0x41, 0x5a], [0x5f, 0x5f], [0x61, 0x7a]],
  xdigit: [[0x30, 0x39], [0x41, 0x46], [0x61, 0x66]],
};
// \s in RE2: [\t\n\f\r ], not JS's Unicode spaces.
const $reSpace = [[0x09, 0x0a], [0x0c, 0x0d], [0x20, 0x20]];

function $reRanges(ranges, negate) {
  if (negate) {
    const out = [];
    let next = 0;
    for (const [lo, hi] of ranges) {
      if (lo > next) out.push([next, lo - 1]);
      next = hi + 1;
    }
    if (next <= 0x10ffff) out.push([next, 0x10ffff]);
    ranges = out;
  }
  return ranges.map(([lo, hi]) => (lo === hi ? $reChar(lo) : $reChar(lo) + "-" + $reChar(hi))).join("");
}

function $reChar(c) {
  return "\\u{" + c.toString(16) + "}";
}

// The \p names Go's regexp takes: its Unicode categories (c), scripts (s)
// and category aliases (a), which the compiler fills in from Go's unicode
// package. What a name matches is the JS engine's Unicode's, which may be
// newer than Go's.
const $reUnicodeNames = null;
let $reCategories, $reScripts, $reAliases;
function $reUnicode() {
  if (!$reCategories) {
    const u = $reUnicodeNames || { c: [], s: [], a: {} };
    $reCategories = new Set(u.c);
    $reScripts = new Set(u.s);
    $reAliases = new Map(Object.entries(u.a).map(([k, v]) => [$reCanonicalName(k), v]));
  }
}

// $reCanonicalName is how Go's regexp reads a \p name: separators (_ - and
// space) dropped, a leading capital, the rest lowercase.
function $reCanonicalName(name) {
  let out = "", first = true;
  for (const ch of name) {
    if (ch === "_" || ch === "-" || ch === " ") continue;
    if (first) {
      out += ch >= "a" && ch <= "z" ? ch.toUpperCase() : ch;
      first = false;
    } else {
      out += ch >= "A" && ch <= "Z" ? ch.toLowerCase() : ch;
    }
  }
  return out;
}

// $reTranslate translates an RE2 pattern (Go's regexp syntax) to the source
// and flags of a JS RegExp (with the u flag) that matches exactly the same,
// and the names of its capturing groups (names[i] for group i, null when
// unnamed). A pattern RE2 rejects raises the error a rescue catches, as in
// the interpreter (worded like Go's, near enough); one RE2 takes that it
// can't translate exactly it refuses with the JS backend's error, which no
// rescue catches:
//   - `.` is [^\n] (JS's also leaves out \r, U+2028 and U+2029); \s is
//     [\t\n\f\r ] (JS's takes Unicode spaces); ^ and $ under (?m) look for
//     \n only (JS's m flag takes \r too), so JS's m flag is never set;
//   - \A and \z are JS's ^ and $; \Q…\E is quoted; \pN, \p{Greek} and
//     \p{^Greek} are JS's \p{N}, \p{Script=Greek} and \P{Script=Greek}, for
//     the names Go takes, spelled as loosely as Go takes them;
//   - POSIX classes, negated ones too, are ranges; (?U) swaps greediness;
//   - (?P<name>…) is a plain group: JS names must be identifiers;
//   - case-insensitivity can't change after the start (JS's i flag is the
//     whole pattern's), and JS folds what RE2 doesn't in \b and in a
//     negated class inside brackets;
//   - JS backtracks where RE2 doesn't: a repetition of what can match empty
//     may match otherwise, and each repetition of a group forgets the
//     captures the last one took, which RE2 keeps when one skips them, so
//     neither is translated.
function $reTranslate(src) {
  // A refusal waits for the whole pattern to parse: RE2 may reject it.
  let refusal = null;
  const refuse = (why) => {
    if (refusal === null) refusal = why;
  };
  // What RE2 rejects: Go's code, and the text it names.
  const bad = (code, what) => $runtimeError("invalid regexp " + $goQuote(src) + ": error parsing regexp: " + code + ": `" + what + "`");
  $reUnicode();
  const cps = Array.from(src);
  const n = cps.length;
  let i = 0;
  const names = [null];
  let out = "";
  let f = { i: false, m: false, s: false, U: false };
  // Flags: (?flags) and (?flags:, from i, returning the new flags and
  // whether it opens a group.
  const flagGroup = (from) => {
    let j = from, neg = false, nf = Object.assign({}, f);
    const malformed = () => bad("invalid or unsupported Perl syntax", cps.slice(from - 2, j + 1).join(""));
    for (; j < n; j++) {
      const c = cps[j];
      if (c === "-") {
        if (neg) malformed();
        neg = true;
      } else if (c === "i" || c === "m" || c === "s" || c === "U") {
        nf[c] = !neg;
      } else if (c === ")" || c === ":") {
        if (cps[j - 1] === "-") malformed();
        return { nf, end: j, opens: c === ":" };
      } else {
        malformed();
      }
    }
    bad("invalid or unsupported Perl syntax", cps.slice(from - 2).join(""));
  };
  // A leading run of flag groups sets the JS flags.
  while (cps[i] === "(" && cps[i + 1] === "?" && /[imsU-]/.test(cps[i + 2] || "")) {
    const g = flagGroup(i + 2);
    if (g.opens) break;
    f = g.nf;
    i = g.end + 1;
  }
  const ignoreCase = f.i;
  const isOct = (c) => c !== undefined && c >= "0" && c <= "7";
  const isHex = (c) => c !== undefined && /[0-9A-Fa-f]/.test(c);
  // An escape's code point (a literal), or null if it isn't one; j is just
  // past the backslash; returns [code, next].
  const escapedChar = (j) => {
    const c = cps[j];
    if (c === undefined) bad("trailing backslash at end of expression", "");
    const simple = { a: 7, f: 12, t: 9, n: 10, r: 13, v: 11 };
    if (simple[c] !== undefined) return [simple[c], j + 1];
    if (isOct(c) && (c === "0" || isOct(cps[j + 1]))) {
      let k = j, v = 0;
      while (k < j + 3 && isOct(cps[k])) v = v * 8 + Number(cps[k++]);
      return [v, k];
    }
    if (c === "x") {
      if (cps[j + 1] === "{") {
        let k = j + 2, h = "";
        while (isHex(cps[k])) h += cps[k++];
        if (cps[k] !== "}" || h === "" || parseInt(h, 16) > 0x10ffff) bad("invalid escape sequence", "\\" + cps.slice(j, k + 1).join(""));
        return [parseInt(h, 16), k + 1];
      }
      if (isHex(cps[j + 1]) && isHex(cps[j + 2])) return [parseInt(cps[j + 1] + cps[j + 2], 16), j + 3];
      bad("invalid escape sequence", "\\" + cps.slice(j, j + 3).join(""));
    }
    // Any other ASCII but a letter or digit is itself.
    if (c.codePointAt(0) < 0x80 && !/[0-9A-Za-z]/.test(c)) return [c.codePointAt(0), j + 1];
    return null;
  };
  // A \p or \P class at j (just past the backslash): [JS class body
  // inside brackets, negated], next.
  const unicodeClass = (j) => {
    let neg = cps[j] === "P";
    let name, k;
    if (cps[j + 1] === "{") {
      k = j + 2;
      name = "";
      while (k < n && cps[k] !== "}") name += cps[k++];
      if (k >= n) bad("invalid character class range", "\\" + cps.slice(j).join(""));
      k++;
    } else {
      if (cps[j + 1] === undefined) bad("invalid character class range", "\\" + cps[j]);
      name = cps[j + 1];
      k = j + 2;
    }
    const written = "\\" + cps.slice(j, k).join("");
    if (name.startsWith("^")) {
      neg = !neg;
      name = name.slice(1);
    }
    // As Go's unicodeTable looks a name up.
    const canon = $reCanonicalName(name);
    let body;
    if (canon === "Any") body = "\\u{0}-\\u{10ffff}";
    else if (canon === "Assigned") {
      body = "\\p{Cn}";
      neg = !neg;
    } else if (canon === "Ascii") body = "\\u{0}-\\u{7f}";
    else if (canon === "Lc") body = "\\p{LC}";
    else if ($reCategories.has(canon)) body = "\\p{" + canon + "}";
    else if ($reScripts.has(canon)) body = "\\p{Script=" + canon + "}";
    else if ($reAliases.has(canon)) body = "\\p{" + $reAliases.get(canon) + "}";
    else bad("invalid character class range", written);
    return [body, neg, k];
  };
  const literal = (code) => {
    const ch = String.fromCodePoint(code);
    return /[\^$\\.*+?()[\]{}|\/]/.test(ch) ? "\\" + ch : code < 0x20 || code === 0x7f ? $reChar(code) : ch;
  };
  // A character class at i (on its [): the JS class.
  const charClass = () => {
    let j = i + 1;
    let neg = false;
    if (cps[j] === "^") {
      neg = true;
      j++;
    }
    const items = [];
    let first = true;
    const single = () => {
      // One character of a range: [code, next], or null.
      if (cps[j] === "\\") {
        const e = escapedChar(j + 1);
        return e;
      }
      return [cps[j].codePointAt(0), j + 1];
    };
    // Where the :] closing a POSIX class at j is, or -1: a [: without one
    // later in the pattern is two characters, as in Go.
    const posixEnd = () => {
      if (!(cps[j] === "[" && cps[j + 1] === ":" && j + 2 < n)) return -1;
      for (let k = j + 2; k + 1 < n; k++) if (cps[k] === ":" && cps[k + 1] === "]") return k;
      return -1;
    };
    for (;;) {
      if (j >= n) bad("missing closing ]", cps.slice(i).join(""));
      const c = cps[j];
      if (c === "]" && !first) break;
      first = false;
      const k = posixEnd();
      if (k >= 0) {
        const body = cps.slice(j + 2, k).join("");
        const pneg = body.startsWith("^");
        const name = pneg ? body.slice(1) : body;
        const cls = $has($rePosix, name) ? $rePosix[name] : undefined;
        if (cls === undefined) bad("invalid character class range", cps.slice(j, k + 2).join(""));
        if (pneg && ignoreCase && !["blank", "cntrl", "digit", "punct", "space"].includes(name)) {
          // JS would fold what the class leaves out (ſ is s, K is k).
          refuse("a negated POSIX class of letters, case-insensitively");
        }
        items.push($reRanges(cls, pneg));
        j = k + 2;
        continue;
      }
      if (c === "\\") {
        const e = cps[j + 1];
        if (e === "d" || e === "D" || e === "w" || e === "W") {
          items.push("\\" + e);
          j += 2;
          continue;
        }
        if (e === "s" || e === "S") {
          items.push($reRanges($reSpace, e === "S"));
          j += 2;
          continue;
        }
        if (e === "p" || e === "P") {
          const [body, pneg, k] = unicodeClass(j + 1);
          if (pneg) {
            // JS can't take a complement inside brackets but by \P{…},
            // which it folds case-insensitively before complementing,
            // where RE2 folds after.
            if (ignoreCase) refuse("a negated Unicode class inside brackets, case-insensitively");
            if (body.startsWith("\\u")) refuse("a negated \\p{Any} or \\p{ASCII} inside brackets");
          }
          items.push(pneg ? body.replace(/\\p\{/g, "\\P{") : body);
          j = k;
          continue;
        }
      }
      const lo = single();
      if (lo === null) bad("invalid escape sequence", cps.slice(j, j + 2).join(""));
      j = lo[1];
      if (cps[j] === "-" && cps[j + 1] !== "]" && j + 1 < n) {
        j++;
        const hi = single();
        if (hi === null) bad("invalid escape sequence", cps.slice(j, j + 2).join(""));
        if (hi[0] < lo[0]) bad("invalid character class range", String.fromCodePoint(lo[0]) + "-" + String.fromCodePoint(hi[0]));
        j = hi[1];
        items.push($reChar(lo[0]) + "-" + $reChar(hi[0]));
      } else {
        items.push($reChar(lo[0]));
      }
    }
    i = j + 1;
    return "[" + (neg ? "^" : "") + items.join("") + "]";
  };
  // A repetition at i: its JS, or null if what's at i isn't one.
  const repetition = () => {
    const c = cps[i];
    let op, j = i + 1, min, max;
    if (c === "*" || c === "+" || c === "?") op = c;
    else if (c === "{") {
      const m = /^\{([0-9]+)(,([0-9]*))?\}/.exec(cps.slice(i).join(""));
      // A count with a leading zero makes { a literal, as in Go.
      if (!m || [m[1], m[3] || ""].some((d) => d.length > 1 && d[0] === "0")) return null;
      const lo = Number(m[1]), hi = m[3] === undefined || m[3] === "" ? null : Number(m[3]);
      if (lo > 1000 || (hi !== null && (hi > 1000 || hi < lo))) bad("invalid repeat count", m[0]);
      op = m[0];
      min = lo;
      max = m[2] === undefined ? lo : hi === null ? Infinity : hi;
      j = i + m[0].length;
    } else return null;
    if (c === "*") [min, max] = [0, Infinity];
    if (c === "+") [min, max] = [1, Infinity];
    if (c === "?") [min, max] = [0, 1];
    let lazy = false;
    if (cps[j] === "?") {
      lazy = true;
      j++;
    }
    if (f.U) lazy = !lazy;
    const written = cps.slice(i, j).join("");
    i = j;
    return { js: op + (lazy ? "?" : ""), min, max, written };
  };
  // The groups open, innermost last, the first the pattern's own: what a
  // repetition of one needs to know of it. caps counts the capturing
  // groups in it; unstable says one of them may take no part in a
  // repetition of it that matches (in an alternative, or repeated from
  // zero times), whose capture RE2 keeps from an earlier one and JS
  // forgets; nullable says it can match empty. nodes are its atoms' {n,m}
  // repetitions, as trees (rep: the counts, subs: those inside), for Go's
  // limit on nested counts.
  const frame = (capture) => ({ f, capture, caps: 0, unstable: false, alt: false, seqNullable: true, altNullable: false, nodes: [] });
  const frames = [frame(false)];
  const cur = () => frames[frames.length - 1];
  // The last atom, which a repetition would repeat: null after an
  // assertion (assert), a group's start, a | or the pattern's start.
  let last = null, assert = false;
  const flush = () => {
    if (last) {
      cur().seqNullable = cur().seqNullable && last.nullable;
      cur().nodes.push(last.node);
    }
    last = null;
    assert = false;
  };
  const atom = (nullable, group, node) => {
    flush();
    last = { nullable, group: group || null, node: node || { rep: null, subs: [] } };
  };
  const assertion = () => {
    flush();
    assert = true;
  };
  const open = (capture) => {
    flush();
    frames.push(frame(capture));
  };
  // Go's repeatIsValid: n copies at most of what is innermost.
  const repeatIsValid = (node, n) => {
    if (node.rep) {
      let m = node.rep.max === Infinity ? -1 : node.rep.max;
      if (m === 0) return true;
      if (m < 0) m = node.rep.min;
      if (m > n) return false;
      if (m > 0) n = Math.floor(n / m);
    }
    return node.subs.every((s) => repeatIsValid(s, n));
  };
  while (i < n) {
    const c = cps[i];
    if (c === "*" || c === "+" || c === "?" || c === "{") {
      const save = i;
      const rep = repetition();
      if (rep === null) {
        i = save + 1;
        out += "\\{";
        atom(false);
        continue;
      }
      if (last === null) {
        if (!assert) bad("missing argument to repetition operator", rep.written);
        refuse("a repeated assertion");
        out += rep.js;
        continue;
      }
      if (/^[*+?{]/.test(cps[i] || "")) {
        const at = i;
        const again = repetition();
        if (again !== null) bad("invalid nested repetition operator", rep.written + again.written);
        i = at;
      }
      const brace = cps[save] === "{";
      const node = { rep: brace ? rep : null, subs: [last.node] };
      if (brace && (rep.min >= 2 || (rep.max >= 2 && rep.max !== Infinity)) && !repeatIsValid(node, 1000)) {
        bad("invalid repeat count", rep.written);
      }
      if (last.nullable) refuse("a repetition of what can match empty, which JS matches otherwise");
      const g = last.group;
      if (g && rep.max > 1 && g.unstable) refuse("a repeated group with a capture some repetitions skip, which JS forgets");
      if (g && rep.min === 0 && (g.caps > 0 || g.capture)) cur().unstable = true;
      out += rep.js;
      last = { nullable: rep.min === 0, group: null, node };
      flush();
      continue;
    }
    switch (c) {
      case "\\": {
        const e = cps[i + 1];
        if (e === "Q") {
          let k = i + 2;
          while (k < n && !(cps[k] === "\\" && cps[k + 1] === "E")) {
            out += literal(cps[k++].codePointAt(0));
            atom(false);
          }
          i = k < n ? k + 2 : k;
          continue;
        }
        if (e === "A" || e === "z") {
          out += e === "A" ? "^" : "$";
          i += 2;
          assertion();
          continue;
        }
        if (e === "b" || e === "B") {
          // RE2's word boundaries are ASCII's; JS's, case-insensitively,
          // take ſ and K for s and k, as does every JS class then.
          if (ignoreCase) refuse("\\" + e + " case-insensitively");
          out += "\\" + e;
          i += 2;
          assertion();
          continue;
        }
        if (e === "d" || e === "D" || e === "w" || e === "W") {
          out += "\\" + e;
          i += 2;
        } else if (e === "s" || e === "S") {
          out += "[" + $reRanges($reSpace, e === "S") + "]";
          i += 2;
        } else if (e === "p" || e === "P") {
          const [body, neg, k] = unicodeClass(i + 1);
          out += "[" + (neg ? "^" : "") + body + "]";
          i = k;
        } else {
          const lit = escapedChar(i + 1);
          if (lit === null) bad("invalid escape sequence", "\\" + e);
          out += literal(lit[0]);
          i = lit[1];
        }
        atom(false);
        continue;
      }
      case ".":
        out += f.s ? "[^]" : "[^\\n]";
        i++;
        atom(false);
        continue;
      case "^":
        out += f.m ? "(?<![^\\n])" : "^";
        i++;
        assertion();
        continue;
      case "$":
        out += f.m ? "(?![^\\n])" : "$";
        i++;
        assertion();
        continue;
      case "[":
        out += charClass();
        atom(false);
        continue;
      case "|": {
        flush();
        const fr = cur();
        fr.alt = true;
        fr.altNullable = fr.altNullable || fr.seqNullable;
        fr.seqNullable = true;
        out += "|";
        i++;
        continue;
      }
      case "(": {
        if (cps[i + 1] === "?") {
          // As Go's parsePerlFlags reads it: (?P<name> or (?<name> (a
          // lookbehind too, as a bad name), else flags.
          const withP = n - i > 4 && cps[i + 2] === "P" && cps[i + 3] === "<";
          if (withP || (n - i > 3 && cps[i + 2] === "<")) {
            const from = i + (withP ? 4 : 3);
            let k = from;
            while (k < n && cps[k] !== ">") k++;
            if (k >= n) bad("invalid named capture", cps.slice(i).join(""));
            const name = cps.slice(from, k).join("");
            if (!/^[A-Za-z0-9_]+$/.test(name)) bad("invalid named capture", cps.slice(i, k + 1).join(""));
            names.push(name);
            open(true);
            out += "(";
            i = k + 1;
            continue;
          }
          const g = flagGroup(i + 2);
          if (g.nf.i !== ignoreCase) refuse("case-insensitivity that changes after the start");
          if (g.opens) {
            open(false);
            out += "(?:";
          } else {
            flush();
          }
          f = g.nf;
          i = g.end + 1;
          continue;
        }
        names.push(null);
        open(true);
        out += "(";
        i++;
        continue;
      }
      case ")": {
        flush();
        if (frames.length === 1) bad("unexpected )", src);
        const g = frames.pop();
        if (g.alt && g.caps > 0) g.unstable = true;
        const parent = cur();
        parent.caps += g.caps + (g.capture ? 1 : 0);
        parent.unstable = parent.unstable || g.unstable;
        f = g.f;
        out += ")";
        i++;
        atom(g.altNullable || g.seqNullable, g, { rep: null, subs: g.nodes });
        continue;
      }
      default:
        out += literal(c.codePointAt(0));
        i++;
        atom(false);
        continue;
    }
  }
  if (frames.length > 1) bad("missing closing )", src);
  if (refusal !== null) $reRefuse(src, refusal);
  return { source: out, flags: "u" + (ignoreCase ? "i" : ""), names };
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
  findIndex(xs, f) {
    for (let i = 0; i < xs.length; i++) if (f(xs[i])) return i;
    return null;
  },
  flatMap(xs, f, t) {
    const out = [];
    for (let i = 0; i < xs.length; i++) {
      const r = f(xs[i], i);
      for (const y of r) out.push(y);
    }
    return $as(out, $tlist(t));
  },
  groupBy(xs, f) {
    const m = new Map();
    for (let i = 0; i < xs.length; i++) {
      const k = f(xs[i], i);
      const g = m.get(k);
      if (g) g.push(xs[i]);
      else m.set(k, $keep([xs[i]], xs));
    }
    return $as(m, $tmap($tnn(xs.$ty)));
  },
  uniq(xs) {
    const out = [];
    for (const x of xs) if (!out.some((y) => $eq(x, y))) out.push(x);
    return $keep(out, xs);
  },
  sort(xs, desc) {
    const out = $ordering("sort", () => xs.slice().sort($cmp));
    return $keep(desc ? $L.reverseStable(out) : out, xs);
  },
  sortBy(xs, desc, f) {
    const keyed = xs.map((x) => [f(x), x]);
    $ordering("sortBy", () => keyed.sort((a, b) => (desc ? $cmp(b[0], a[0]) : $cmp(a[0], b[0]))));
    return $keep(keyed.map((p) => p[1]), xs);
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
  max(xs) { return $L.$extreme("max", xs, xs, true); },
  min(xs) { return $L.$extreme("min", xs, xs, false); },
  maxBy(xs, f) { return $L.$extreme("maxBy", xs, xs.map((x) => f(x)), true); },
  minBy(xs, f) { return $L.$extreme("minBy", xs, xs.map((x) => f(x)), false); },
  // $extreme is the first element with the greatest (or least) key, or
  // null for none, as sort would put it first.
  $extreme(name, xs, keys, greatest) {
    if (xs.length === 0) return null;
    let best = 0;
    $ordering(name, () => {
      for (let i = 1; i < xs.length; i++) {
        const c = $cmp(keys[i], keys[best]);
        if (greatest ? c > 0 : c < 0) best = i;
      }
    });
    return xs[best];
  },
  compact(xs) { return $as(xs.filter((x) => x !== null && x !== undefined), $tlist($tnn($elemOf(xs)))); },
  // isInt says which numbers they are, as for $nint. Ints add up exactly, even
  // past what JS holds on the way to a sum it does.
  sum(xs, isInt) {
    let t = 0;
    for (const x of xs) t += x;
    if (isInt === false || Number.isSafeInteger(t) && xs.every(Number.isSafeInteger) && xs.length < 2) return t;
    if (!xs.every(Number.isInteger)) return t;
    let exact = 0n, safe = true;
    for (const x of xs) {
      exact += BigInt(x);
      if (exact < -(2n ** 63n) || exact >= 2n ** 63n) $unsupported("an Int sum past 64 bits");
      safe = safe && exact >= -$maxSafe && exact <= $maxSafe;
    }
    if (safe) return t;
    if (isInt === undefined) $numUnknown();
    return $int(Number(exact));
  },
  reverse(xs) { return $keep(xs.slice().reverse(), xs); },
  reject(xs, f) { return $keep(xs.filter((x) => !f(x)), xs); },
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
  map(xs, f, t) {
    const out = new Array(xs.length);
    for (let i = 0; i < xs.length; i++) out[i] = f(xs[i], i);
    return $as(out, $tlist(t));
  },
  filter(xs, f) { return $keep(xs.filter((x) => f(x)), xs); },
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
  dropLast(xs, n) { if (n == null) n = 1; return $keep(xs.slice(0, Math.max(xs.length - Math.max(n, 0), 0)), xs); },
  dropFirst(xs, n) { if (n == null) n = 1; return $keep(xs.slice(Math.max(n, 0)), xs); },
  takeFirst(xs, n) { if (n == null) n = 1; return $keep(xs.slice(0, Math.max(n, 0)), xs); },
  takeLast(xs, n) { if (n == null) n = 1; return $keep(xs.slice(Math.max(xs.length - Math.max(n, 0), 0)), xs); },
  takeWhile(xs, f) {
    const out = [];
    for (const x of xs) {
      if (!f(x)) break;
      out.push(x);
    }
    return $keep(out, xs);
  },
  dropWhile(xs, f) {
    let i = 0;
    while (i < xs.length && f(xs[i])) i++;
    return $keep(xs.slice(i), xs);
  },
  join(xs, sep) { return $fuse(xs.map($disp).join(sep)); },
  // joinAs joins elements of the display shape s (see $reprAs).
  joinAs(xs, sep, s) { return $fuse(xs.map((x) => $dispAs(s, x)).join(sep)); },
};

// ---- maps ----

const $M = {
  get(m, k) { return $mget(m, k); },
  has(m, k) { return m.has(k); },
  with(m, k, v, t) {
    const c = new Map(m);
    c.set(k, v);
    return $as(c, $tmap($join($elemOf(m), m.size === 0, $wrote(v, t), false)));
  },
  without(m, k) { const c = new Map(m); c.delete(k); return $keep(c, m); },
  merge(m, o) {
    const c = new Map(m);
    for (const [k, v] of o) c.set(k, v);
    return $as(c, $tmap($join($elemOf(m), m.size === 0, $elemOf(o), o.size === 0)));
  },
  keys(m) { return [...m.keys()]; },
  values(m) { return $as([...m.values()], $tlist($elemOf(m))); },
  length(m) { return m.size; },
  isEmpty(m) { return m.size === 0; },
  each(m, f) { for (const [k, v] of m) f(k, v); return m; },
  reduce(m, init, f) { let acc = init; for (const [k, v] of m) acc = f(acc, k, v); return acc; },
  map(m, f, t) { const c = new Map(); for (const [k, v] of m) c.set(k, f(k, v)); return $as(c, $tmap(t)); },
};

// ---- other builtins ----

// $NS is a namespace, which shows as "module NAME": a builtin one (JSON,
// Random), an enum's values, or an interface's or union's name. The name isn't
// one of its members, which are what encodes.
class $NS {
  constructor(name, members) { $hide(Object.assign(this, members), "$nsName", name); }
}

const $B = {
  String: $S,
  List: $L,
  Map: $M,
  Int: {
    // Int.range, a static: from up to but not including to.
    range(from, to) {
      const out = [];
      for (let i = from; i < to; i++) out.push(i);
      return out;
    },
  },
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
  JSON: new $NS("JSON", {
    encode(v, indent, escapeHTML, sortKeys) { return $jsonEncode("JSON.encode", v, indent, escapeHTML, sortKeys); },
    decode(data, strict) { return $jsonDecodeValue("JSON.decode", data, strict); },
  }),
  // GraphQL.query: the Query its query block builds (see $gqQuery), and
  // GraphQL.mutation: the Mutation its mutation block builds.
  GraphQL: new $NS("GraphQL", {
    query(f) { return f(); },
    mutation(f) { return f(); },
  }),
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
};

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

// ---- data: encoding, decoding, Decoded ----
// Decoded data (a $Decoded) holds the neutral tree a format decoded: null,
// booleans, strings, $Num (a number as the format spelled it), arrays and
// Maps (objects, whose keys have no order: they render sorted). Naming is the
// decoding format ("JSON"), whose field directives a later cast reads keys
// by; strict rejects keys no field reads. Encoding builds the same tree from
// a value, with $DataObj for objects that keep their entries' order.

class $DataError { constructor(message) { this.message = message; } }

const $jsonNumRe = /^-?(?:0|[1-9]\d*)(?:\.\d+)?(?:[eE][+-]?\d+)?$/;

// $rat reads a decimal number as a reduced fraction {n, d} of BigInts, as
// Go's big.Rat.SetString does, or null: for one whose exponent is past max too.
function $rat(s, max = 10000) {
  const m = /^([+-]?)(\d*)(?:\.(\d*))?(?:[eE]([+-]?\d+))?$/.exec(s);
  if (!m || (m[2] === "" && (m[3] || "") === "")) return null;
  const frac = m[3] || "";
  const exp = Number(m[4] || 0) - frac.length;
  if (Math.abs(exp) > max) return null;
  let n = BigInt((m[1] === "-" ? "-" : "") + ((m[2] + frac).replace(/^0+(?=\d)/, "") || "0"));
  let d = 1n;
  if (exp >= 0) n *= 10n ** BigInt(exp);
  else d = 10n ** BigInt(-exp);
  let a = n < 0n ? -n : n, b = d;
  while (b) [a, b] = [b, a % b];
  if (a > 1n) { n /= a; d /= a; }
  return { n, d };
}

// $numInt is a number as an Int, or undefined when it is not integral or out
// of range.
function $numInt(s) {
  const r = $rat(s);
  if (!r || r.d !== 1n || r.n > BigInt(Number.MAX_SAFE_INTEGER) || r.n < -BigInt(Number.MAX_SAFE_INTEGER)) return undefined;
  return Number(r.n);
}

// $matInt is a number that data at path spells s as an Int, or raises what the
// interpreter does. One that is an Int there and that JS can't hold stops the
// program.
function $matInt(s, path) {
  const n = $numInt(s);
  if (n !== undefined) return n;
  const r = $rat(s);
  // $rat gives up on huge exponents: a number too big even for a Float is an
  // integer all the same.
  if (r ? r.d === 1n : Math.abs(Number(s)) === Infinity) {
    if (r && $isInt64(r.n)) $intRange(path, s);
    $runtimeError($matErr(path, "integer " + s + " is out of range for Int"));
  }
  $runtimeError($matErr(path, "expected integral number for Int, got " + $goQuote(s)));
}
function $isInt64(n) { return n >= -(2n ** 63n) && n < 2n ** 63n; }

// $numFloat is Go's strconv.ParseFloat: a number, or undefined on error.
function $numFloat(s) {
  if (/^[+-]?(?:\d+\.?\d*|\.\d+)(?:[eE][+-]?\d+)?$/.test(s)) {
    const f = Number(s);
    return Number.isFinite(f) ? f : undefined;
  }
  const w = /^([+-]?)(inf|infinity|nan)$/i.exec(s);
  if (w) return w[2].toLowerCase() === "nan" ? NaN : w[1] === "-" ? -Infinity : Infinity;
  return undefined;
}

// $goG is Go's strconv.FormatFloat(f, 'g', -1, 64).
function $goG(f) {
  if (f === 0) return Object.is(f, -0) ? "-0" : "0";
  const [m, e] = f.toExponential().split("e");
  const exp = Number(e);
  if (exp < -4 || exp >= 6) return m + "e" + (exp < 0 ? "-" : "+") + String(Math.abs(exp)).padStart(2, "0");
  return String(f);
}

class $Num { constructor(s) { this.s = s; } }

// $canonNum spells a decoded number as JSON would: as written when that is
// JSON, else as the value an Int or a Float reads.
function $canonNum(s) {
  if ($jsonNumRe.test(s)) return s;
  const r = $rat(s);
  if (r && r.d === 1n && $isInt64(r.n)) return r.n.toString();
  const f = $numFloat(s);
  if (f === undefined || !Number.isFinite(f)) throw new $DataError("number " + s + " has no finite value");
  return $goG(f);
}

function $canonData(raw) {
  if (raw instanceof $Num) return new $Num($canonNum(raw.s));
  if (Array.isArray(raw)) return raw.map($canonData);
  if (raw instanceof Map) {
    const m = new Map();
    for (const [k, v] of raw) m.set(k, $canonData(v));
    return m;
  }
  return raw;
}

// $dataKey renders data so equal data renders the same: keys sorted,
// numbers by value (an inexact one, like .inf, by its spelling).
function $dataKey(raw) {
  if (raw === null) return "null";
  if (raw instanceof $Num) {
    const s = raw.s, i = s.search(/[eE]/);
    if (i >= 0) {
      const exp = Number(s.slice(i + 1));
      if (!Number.isInteger(exp) || Math.abs(exp) > 1000) return "#" + s;
    }
    const r = $rat(s);
    if (!r) return "#" + s;
    return r.d === 1n ? r.n.toString() : r.n + "/" + r.d;
  }
  if (typeof raw === "string") return $goQuote(raw);
  if (Array.isArray(raw)) return "[" + raw.map($dataKey).join(",") + "]";
  if (raw instanceof Map) {
    return "{" + [...raw.keys()].sort($strcmp).map((k) => $goQuote(k) + ":" + $dataKey(raw.get(k))).join(",") + "}";
  }
  return String(raw);
}

// $dataRepr writes data as the Dang literal of the same data.
function $dataRepr(raw) {
  try {
    raw = $canonData(raw);
  } catch (e) {
    if (!(e instanceof $DataError)) throw e;
  }
  return $dataReprOf(raw);
}

function $dataReprOf(raw) {
  if (raw === null) return "null";
  if (typeof raw === "string") return $quote(raw);
  if (raw instanceof $Num) return raw.s;
  if (Array.isArray(raw)) return "[" + raw.map($dataReprOf).join(", ") + "]";
  if (raw instanceof Map) {
    if (raw.size === 0) return "[:]";
    return "[" + [...raw.keys()].sort($strcmp).map((k) => $quote(k) + ": " + $dataReprOf(raw.get(k))).join(", ") + "]";
  }
  return String(raw);
}

function $dataKind(raw) {
  if (raw === null) return "null";
  if (typeof raw === "string") return "string";
  if (typeof raw === "boolean") return "boolean";
  if (raw instanceof $Num) return "number";
  if (Array.isArray(raw)) return "array";
  return "object";
}

// ---- encoding ----

class $DataObj { constructor(entries) { this.entries = entries; } }

// $encodeData converts a value to a data tree, naming fields with the
// format's field directives ($codec, per class). within are the objects around
// it, outermost first.
function $encodeData(v, naming, within = new Set()) {
  if (v === null || v === undefined) return null;
  switch (typeof v) {
    case "string":
    case "boolean":
      return v;
    case "function":
      throw new $DataError("cannot marshal function value");
    case "number":
      if (!Number.isFinite(v)) throw new $DataError((Number.isNaN(v) ? "NaN" : v > 0 ? "+Inf" : "-Inf") + " is not a finite number");
      return new $Num(Object.is(v, -0) ? "-0" : String(v));
  }
  if (v instanceof $Decoded) return $canonData(v.raw);
  if (Array.isArray(v)) return v.map((x) => $encodeData(x, naming, within));
  if (v instanceof Map) return new $DataObj([...v].map(([k, x]) => [k, $encodeData(x, naming, within)]));
  if (v instanceof $Enum) return v.name;
  if (v instanceof $ScalarData) return v.raw;
  if (v instanceof $Operation) return v.$data;
  if (within.has(v)) $holdsItself(v, [...within]);
  within.add(v);
  const C = v.$class;
  const record = $isRecord(v);
  const codec = !record && C && C.$codec && C.$codec[naming];
  const entries = [];
  for (const k of record || !C || !C.$fields ? Object.keys(v) : C.$fields) {
    const x = v[k];
    if (typeof x === "function") continue;
    const o = codec && $has(codec, k) ? codec[k] : undefined;
    if (o) {
      if (o.ignore) continue;
      if (o.omitNull && (x == null || (x instanceof $Decoded && x.raw === null))) continue;
      if (o.omitEmpty && $isEmpty(x)) continue;
    }
    entries.push([o && o.key ? o.key : k, $encodeData(x, naming, within)]);
  }
  within.delete(v);
  return new $DataObj(entries);
}

// $holdsItself raises the error of encoding v inside of itself, the last of the
// objects within. It names the first one the interpreter comes back to, which
// is v, or, if v is the self of a method and so not the one held, what v leads
// to. Only statics have a self of their own here (see $receiver): where an
// instance's would make a difference, it stops the program.
function $holdsItself(v, within) {
  const name = (o) => {
    if (o.$class) return o.$name;
    if (!o.$type) $unsupported("naming the type of a record that contains itself, where it isn't known");
    return o.$type;
  };
  const next = within[within.indexOf(v) + 1] || v;
  if (v.$class && !v.$class.$looping && name(next) !== name(v)) {
    $unsupported("telling which of a " + name(v) + " and what it holds contains itself");
  }
  throw new $DataError("cannot encode " + name(v) + ": it contains itself");
}

// $isEmpty is omitEmpty's test, Go's: null, "", 0, false, an empty list or
// map, and Decoded data holding one of those.
function $isEmpty(x) {
  if (x == null || x === "" || x === 0 || x === false) return true;
  if (Array.isArray(x)) return x.length === 0;
  if (x instanceof Map) return x.size === 0;
  if (x instanceof $Decoded) {
    const r = x.raw;
    if (r === null || r === "" || r === false) return true;
    if (r instanceof $Num) return $numFloat(r.s) === 0;
    if (Array.isArray(r)) return r.length === 0;
    if (r instanceof Map) return r.size === 0;
  }
  return false;
}

// $dataEntries are an object node's entries: in order, or sorted with
// sortKeys; decoded data's always sorted. Keys sort by UTF-8 bytes.
function $dataEntries(n, sortKeys) {
  if (n instanceof $DataObj) return sortKeys ? n.entries.slice().sort((a, b) => $strcmp(a[0], b[0])) : n.entries;
  return [...n.keys()].sort($strcmp).map((k) => [k, n.get(k)]);
}

// $jsonStr writes a string as Go's encoding/json does.
function $jsonStr(s, html) {
  let out = '"', start = 0;
  for (let i = 0; i < s.length; i++) {
    const c = s.charCodeAt(i);
    let esc;
    if (c === 0x22) esc = '\\"';
    else if (c === 0x5c) esc = "\\\\";
    else if (c < 0x20) {
      esc = { 8: "\\b", 9: "\\t", 10: "\\n", 12: "\\f", 13: "\\r" }[c] || "\\u00" + c.toString(16).padStart(2, "0");
    } else if (html && (c === 0x3c || c === 0x3e || c === 0x26)) esc = "\\u00" + c.toString(16);
    else if (c === 0x2028 || c === 0x2029) esc = "\\u" + c.toString(16);
    else if (c >= 0xd800 && c <= 0xdfff) {
      const d = s.charCodeAt(i + 1);
      if (c <= 0xdbff && d >= 0xdc00 && d <= 0xdfff) { i++; continue; }
      esc = "\\ufffd";
    } else continue;
    out += s.slice(start, i) + esc;
    start = i + 1;
  }
  return out + s.slice(start) + '"';
}

function $renderJSON(n, sortKeys, html, ind, depth) {
  if (n === null) return "null";
  if (typeof n === "string") return $jsonStr(n, html);
  if (typeof n === "boolean") return String(n);
  if (n instanceof $Num) return n.s;
  let open = "[", close = "]", parts;
  if (Array.isArray(n)) parts = n.map((x) => $renderJSON(x, sortKeys, html, ind, depth + 1));
  else {
    open = "{";
    close = "}";
    parts = $dataEntries(n, sortKeys).map(([k, v]) => $jsonStr(k, html) + (ind ? ": " : ":") + $renderJSON(v, sortKeys, html, ind, depth + 1));
  }
  if (parts.length === 0) return open + close;
  if (!ind) return open + parts.join(",") + close;
  const pad = "\n" + ind.repeat(depth + 1);
  return open + pad + parts.join("," + pad) + "\n" + ind.repeat(depth) + close;
}

function $jsonEncode(fn, v, indent, escapeHTML, sortKeys) {
  if (indent == null) indent = "";
  if (/[^ \t]/.test(indent)) $runtimeError(fn + ": indent must contain only spaces and tabs, got " + $goQuote(indent));
  try {
    return $renderJSON($encodeData(v, "JSON"), !!sortKeys, escapeHTML !== false, indent, 0);
  } catch (e) {
    if (e instanceof $DataError) $runtimeError(fn + ": " + e.message);
    throw e;
  }
}

// ---- JSON decoding ----
// A port of what Go's json.Decoder accepts and the errors it reports.

function $jsonWS(s, i) {
  for (; i < s.length; i++) {
    const c = s.charCodeAt(i);
    if (c !== 32 && c !== 9 && c !== 10 && c !== 13) break;
  }
  return i;
}

// $quoteChar names the character at i as Go's JSON scanner does: the first
// byte of its UTF-8 encoding, quoted.
function $quoteChar(s, i) {
  const ch = String.fromCodePoint(s.codePointAt(i));
  if (ch === "'") return "'\\''";
  if (ch === '"') return "'\"'";
  if (ch.codePointAt(0) >= 0x80) return "'" + String.fromCharCode($utf8.encode(ch)[0]) + "'";
  return "'" + $goQuote(ch).slice(1, -1) + "'";
}

function $jsonBad(p, ctx) {
  if (p.i >= p.s.length) throw new $DataError("unexpected EOF");
  throw new $DataError("invalid character " + $quoteChar(p.s, p.i) + " " + ctx);
}

function $isDigit(c) { return c !== undefined && c >= "0" && c <= "9"; }

function $jsonValue(p, path) {
  const s = p.s;
  const c = s[p.i];
  if (c === "{") {
    const m = new Map();
    const seen = p.strict ? new Set() : null;
    p.i = $jsonWS(s, p.i + 1);
    if (s[p.i] === "}") { p.i++; return m; }
    for (;;) {
      if (s[p.i] !== '"') $jsonBad(p, "looking for beginning of object key string");
      const k = $jsonString(p);
      if (seen) {
        if (seen.has(k) && !p.dup) {
          const line = 1 + (s.slice(0, p.i).match(/\n/g) || []).length;
          p.dup = $matErr(path, "line " + line + ": field " + k + " already set");
        }
        seen.add(k);
      }
      p.i = $jsonWS(s, p.i);
      if (s[p.i] !== ":") $jsonBad(p, "after object key");
      p.i = $jsonWS(s, p.i + 1);
      m.set(k, $jsonValue(p, $joinField(path, k)));
      p.i = $jsonWS(s, p.i);
      if (s[p.i] === ",") { p.i = $jsonWS(s, p.i + 1); continue; }
      if (s[p.i] === "}") { p.i++; return m; }
      $jsonBad(p, "after object key:value pair");
    }
  }
  if (c === "[") {
    const a = [];
    p.i = $jsonWS(s, p.i + 1);
    if (s[p.i] === "]") { p.i++; return a; }
    for (;;) {
      a.push($jsonValue(p, $joinIndex(path, a.length)));
      p.i = $jsonWS(s, p.i);
      if (s[p.i] === ",") { p.i = $jsonWS(s, p.i + 1); continue; }
      if (s[p.i] === "]") { p.i++; return a; }
      $jsonBad(p, "after array element");
    }
  }
  if (c === '"') return $jsonString(p);
  if (c === "-" || $isDigit(c)) {
    const start = p.i;
    if (s[p.i] === "-") {
      p.i++;
      if (!$isDigit(s[p.i])) $jsonBad(p, "in numeric literal");
    }
    if (s[p.i] === "0") p.i++;
    else while ($isDigit(s[p.i])) p.i++;
    if (s[p.i] === ".") {
      p.i++;
      if (!$isDigit(s[p.i])) $jsonBad(p, "after decimal point in numeric literal");
      while ($isDigit(s[p.i])) p.i++;
    }
    if (s[p.i] === "e" || s[p.i] === "E") {
      p.i++;
      if (s[p.i] === "+" || s[p.i] === "-") p.i++;
      if (!$isDigit(s[p.i])) $jsonBad(p, "in exponent of numeric literal");
      while ($isDigit(s[p.i])) p.i++;
    }
    return new $Num(s.slice(start, p.i));
  }
  for (const [lit, v] of [["true", true], ["false", false], ["null", null]]) {
    if (c !== lit[0]) continue;
    p.i++;
    for (let j = 1; j < lit.length; j++, p.i++) {
      if (s[p.i] !== lit[j]) $jsonBad(p, "in literal " + lit + " (expecting " + $quoteChar(lit, j) + ")");
    }
    return v;
  }
  $jsonBad(p, "looking for beginning of value");
}

function $jsonHex4(p, j) {
  for (let k = 0; k < 4; k++) {
    if (!/[0-9a-fA-F]/.test(p.s[j + k] || "")) {
      p.i = j + k;
      $jsonBad(p, "in \\u hexadecimal character escape");
    }
  }
  return parseInt(p.s.slice(j, j + 4), 16);
}

const $jsonEscapes = { '"': '"', "\\": "\\", "/": "/", b: "\b", f: "\f", n: "\n", r: "\r", t: "\t" };

function $jsonString(p) {
  const s = p.s;
  let i = p.i + 1, start = i, out = "";
  for (;;) {
    if (i >= s.length) {
      p.i = i;
      throw new $DataError("unexpected EOF");
    }
    const c = s.charCodeAt(i);
    if (c === 0x22) {
      p.i = i + 1;
      return out + s.slice(start, i);
    }
    if (c < 0x20) {
      p.i = i;
      $jsonBad(p, "in string literal");
    }
    if (c !== 0x5c) {
      i++;
      continue;
    }
    out += s.slice(start, i);
    const e = s[i + 1];
    if ($jsonEscapes[e] !== undefined) {
      out += $jsonEscapes[e];
      i += 2;
    } else if (e === "u") {
      let r = $jsonHex4(p, i + 2);
      i += 6;
      if (r >= 0xd800 && r <= 0xdfff) {
        // A surrogate pair combines; any other surrogate is U+FFFD.
        let lo = -1;
        if (r <= 0xdbff && s[i] === "\\" && s[i + 1] === "u" && /^[0-9a-fA-F]{4}$/.test(s.slice(i + 2, i + 6))) {
          lo = parseInt(s.slice(i + 2, i + 6), 16);
        }
        if (lo >= 0xdc00 && lo <= 0xdfff) {
          out += String.fromCharCode(r, lo);
          i += 6;
        } else out += "\ufffd";
      } else out += String.fromCharCode(r);
    } else {
      p.i = i + 1;
      $jsonBad(p, "in string escape code");
    }
    start = i;
  }
}

// $jsonDecode parses JSON text into data, as decodeJSON does; strict also
// rejects an object repeating a key.
function $jsonDecode(s, strict) {
  const p = { s, i: $jsonWS(s, 0), strict: !!strict, dup: null };
  let v;
  try {
    if (p.i >= s.length) throw new $DataError("EOF");
    v = $jsonValue(p, "");
    p.i = $jsonWS(s, p.i);
    if (p.i < s.length) {
      p.strict = false;
      $jsonValue(p, "");
      throw new $DataError("trailing data");
    }
  } catch (e) {
    if (e instanceof $DataError) throw new $DataError("invalid JSON: " + e.message);
    throw e;
  }
  if (p.dup) throw new $DataError("invalid JSON: " + p.dup);
  return v;
}

function $jsonDecodeValue(fn, data, strict) {
  try {
    return new $Decoded($jsonDecode(data, strict), "JSON", !!strict);
  } catch (e) {
    if (e instanceof $DataError) $runtimeError(fn + ": " + e.message);
    throw e;
  }
}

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
    // Translating it raises what RE2 rejects (see $reTranslate).
    $re(s);
    return s;
  },
  JSON(s) {
    try {
      $jsonDecode(s, false);
    } catch (e) {
      if (e instanceof $DataError) $runtimeError(e.message);
      throw e;
    }
    return s;
  },
};

// ---- materializing Decoded data ----
// Coerce nodes the compiler wraps a value in call $mat with a descriptor of
// the target type, an index into $D (filled in by the compiled program):
//   {k: "nn", t, nm}           non-null t
//   {k: "dec"} / {k: "tv"}     Decoded, a type variable: kept as data
//   {k: "str" | "int" | "float" | "bool"}
//   {k: "list", t} / {k: "map", t}
//   {k: "enum", e, nm}         e is the enum's namespace
//   {k: "scalar", nm, h}       h is its new() hook, if any
//   {k: "rec", f: [[name, t]], fl}             a record (fl: $floatFields)
//                              these three with y, the type they record
//   {k: "obj", nm, mk, p: [{n, t, d, nd, k}], kn}
//                              a type: its factory, its constructor's
//                              parameters (d: has a default, nd: null takes
//                              the default, dn: null is Decoded data that
//                              the factory must not take for a missing one,
//                              k: key per format, null when ignored; or b: a
//                              block, which no data is), and the keys a
//                              strict decode knows, per format
//   {k: "union", o: [t], nm} / {k: "none", nm}

const $D = [];
function $dsc(i) {
  let d = $D[i];
  if (typeof d === "function") d = $D[i] = d();
  return d;
}

function $joinField(p, f) { return p === "" || p === "$" ? f : p + "." + f; }
function $joinIndex(p, i) { return p === "" || p === "$" ? "[" + i + "]" : p + "[" + i + "]"; }
function $joinKey(p, k) { return (p === "$" ? "" : p) + "[" + $goQuote(k) + "]"; }
function $matErr(p, msg) { return p === "" || p === "$" ? msg : p + ": " + msg; }

class $Decoded {
  constructor(raw, naming, strict) { this.raw = raw; this.naming = naming; this.strict = strict; }
}

// $nullData is Decoded data holding null.
function $nullData() { return new $Decoded(null, "JSON", false); }

// $dn reads Decoded data holding null as null, for ?? and null checks.
function $dn(v) { return v instanceof $Decoded && v.raw === null ? null : v; }

function $hook(d, s, path) {
  return $hookAt(d.h, s, path === "$" ? "" : path);
}

// $mat materializes a value at a typed boundary: Decoded data becomes the
// target type, a string an enum value or a scalar its hook accepts, and
// lists and maps of those convert element by element.
function $mat(v, t, path) {
  const d = $dsc(t);
  if (v === null || v === undefined) {
    if (d.k === "nn") $runtimeError($matErr(path, "null is not allowed for " + d.nm));
    return null;
  }
  if (v instanceof $Decoded) return $matDecoded(v, t, path);
  const b = d.k === "nn" ? $dsc(d.t) : d;
  if (typeof v === "string") {
    if (b.k === "enum") {
      const x = $has(b.e, v) ? b.e[v] : undefined;
      if (!(x instanceof $Enum)) $runtimeError($matErr(path, "invalid enum value " + $goQuote(v) + " for " + b.nm));
      return x;
    }
    if (b.k === "scalar" && b.h) return $hook(b, v, path);
    return v;
  }
  if (v instanceof $ScalarData) return b.k === "str" ? v.text : v;
  if (Array.isArray(v)) return b.k === "list" ? $as($keep(v.map((x, i) => $mat(x, b.t, $joinIndex(path, i))), v), b.y) : v;
  if (v instanceof Map) {
    if (b.k !== "map") return v;
    const m = new Map();
    for (const [k, x] of v) m.set(k, $mat(x, b.t, $joinKey(path, k)));
    return $as($keep(m, v), b.y);
  }
  return v;
}

function $matDecoded(v, t, path) {
  if (!v.strict) return $matRaw(v.raw, t, path, v.naming, null);
  const s = { unknown: [], parent: null };
  const out = $matRaw(v.raw, t, path, v.naming, s);
  if (s.unknown.length) $runtimeError(s.unknown.join("\n"));
  return out;
}

// A strict decode collects the keys no field reads, reported together.
function $noteUnknown(s, obj, known, path) {
  const ks = new Set(known);
  for (const k of [...obj.keys()].filter((k) => !ks.has(k)).sort($strcmp)) {
    s.unknown.push($matErr(path, "field " + k + " not found"));
  }
}

function $strictFailed(s) {
  for (; s; s = s.parent) if (s.unknown.length) return true;
  return false;
}

function $matRaw(raw, t, path, naming, strict) {
  const d = $dsc(t);
  const fail = (msg) => $runtimeError($matErr(path, msg));
  if (d.k === "nn") {
    if (raw === null) {
      if ($dsc(d.t).k === "dec") return new $Decoded(null, naming, !!strict);
      fail("null is not allowed for " + d.nm);
    }
    return $matRaw(raw, d.t, path, naming, strict);
  }
  if (raw === null) return null;
  switch (d.k) {
    case "dec":
    case "tv":
      return new $Decoded(raw, naming, !!strict);
    case "union": {
      let lastErr = null, found = false, fallback, fallbackStrict;
      for (const o of d.o) {
        const attempt = strict ? { unknown: [], parent: strict } : null;
        let val;
        try {
          val = $matRaw(raw, o, path, naming, attempt);
        } catch (e) {
          if (!(e instanceof $Raised)) throw e;
          lastErr = e;
          continue;
        }
        if (!attempt || attempt.unknown.length === 0) return val;
        if (!found) {
          found = true;
          fallback = val;
          fallbackStrict = attempt;
        }
      }
      if (found) {
        strict.unknown.push(...fallbackStrict.unknown);
        return fallback;
      }
      if (lastErr) fail("cannot materialize decoded data as " + d.nm);
      return new $Decoded(raw, naming, !!strict);
    }
    case "str":
      if (typeof raw !== "string") fail("expected string, got " + $dataKind(raw));
      return raw;
    case "int": {
      if (!(raw instanceof $Num)) fail("expected int, got " + $dataKind(raw));
      return $matInt(raw.s, path);
    }
    case "float": {
      if (!(raw instanceof $Num)) fail("expected number, got " + $dataKind(raw));
      const f = $numFloat(raw.s);
      if (f === undefined || !Number.isFinite(f)) fail("invalid number " + $goQuote(raw.s));
      return f;
    }
    case "bool":
      if (typeof raw !== "boolean") fail("expected boolean, got " + $dataKind(raw));
      return raw;
    case "list":
      if (!Array.isArray(raw)) fail("expected array, got " + $dataKind(raw));
      return $as(raw.map((x, i) => $matRaw(x, d.t, $joinIndex(path, i), naming, strict)), d.y);
    case "map": {
      if (!(raw instanceof Map)) fail("expected object, got " + $dataKind(raw));
      const m = new Map();
      for (const k of [...raw.keys()].sort($strcmp)) m.set(k, $matRaw(raw.get(k), d.t, $joinKey(path, k), naming, strict));
      return $as(m, d.y);
    }
    case "enum": {
      if (typeof raw !== "string") fail("expected string for enum " + d.nm + ", got " + $dataKind(raw));
      const x = $has(d.e, raw) ? d.e[raw] : undefined;
      if (!(x instanceof $Enum)) fail("invalid enum value " + $goQuote(raw) + " for " + d.nm);
      return x;
    }
    case "scalar":
      if (typeof raw !== "string" && d.any) return new $ScalarData(raw);
      if (typeof raw !== "string") fail("expected string for scalar " + d.nm + ", got " + $dataKind(raw));
      return d.h ? $hook(d, raw, path) : raw;
    case "rec": {
      if (!(raw instanceof Map)) fail("expected object" + (d.nm ? " for " + d.nm : "") + ", got " + $dataKind(raw));
      if (strict) $noteUnknown(strict, raw, d.f.map((f) => f[0]), path);
      const o = {};
      for (const [n, ft] of d.f) {
        const fp = $joinField(path, n);
        if (raw.has(n)) o[n] = $matRaw(raw.get(n), ft, fp, naming, strict);
        else if ($dsc(ft).k !== "nn") o[n] = null;
        else $runtimeError($matErr(fp, "missing required field"));
      }
      return $as(d.fl ? $floatFields(o, d.fl) : o, d.y);
    }
    case "obj": {
      if (!(raw instanceof Map)) fail("expected object for " + d.nm + ", got " + $dataKind(raw));
      if (strict) $noteUnknown(strict, raw, d.kn[naming] || [], path);
      const args = new Array(d.p.length);
      d.p.forEach((p, i) => {
        const fp = $joinField(path, p.n);
        if (p.b) {
          if (!p.d) $runtimeError($matErr(fp, "missing required block"));
          args[i] = undefined;
          return;
        }
        const key = p.k ? p.k[naming] : p.n;
        if (key != null && raw.has(key)) {
          const x = raw.get(key);
          if (!(x === null && p.nd)) {
            args[i] = $matRaw(x, p.t, fp, naming, strict);
            if (x === null && p.dn) args[i] = new $Decoded(null, naming, !!strict);
            return;
          }
        }
        if (p.d) args[i] = undefined;
        else if ($dsc(p.t).k !== "nn") args[i] = null;
        else $runtimeError($matErr(fp, "missing required field"));
      });
      // The decode will raise its unknown keys: don't run the constructor.
      if ($strictFailed(strict)) return null;
      return d.y ? d.mk(...args, ...d.y) : d.mk(...args);
    }
  }
  fail("cannot materialize decoded data as " + d.nm);
}

// $dmatch reports whether Decoded data has the shape of a `case` arm's type,
// looking only at the data (decodedShapeMatches).
function $dmatch(v, t, nullable) {
  if (!(v instanceof $Decoded) || (nullable && v.raw === null)) return false;
  return $shape(v.raw, t, v.naming, v.strict);
}

function $shape(raw, t, naming, strict) {
  const d = $dsc(t);
  if (d.k === "nn") {
    if ($dsc(d.t).k === "dec") return true;
    return raw !== null && $shape(raw, d.t, naming, strict);
  }
  if (raw === null) return true;
  switch (d.k) {
    case "dec":
    case "tv":
      return true;
    case "str":
      return typeof raw === "string";
    case "int": {
      if (!(raw instanceof $Num)) return false;
      if ($numInt(raw.s) !== undefined) return true;
      // An Int the interpreter holds and JS can't: it would match.
      const r = $rat(raw.s);
      if (r && r.d === 1n && $isInt64(r.n)) $intRange("", raw.s);
      return false;
    }
    case "float": {
      if (!(raw instanceof $Num)) return false;
      const f = $numFloat(raw.s);
      return f !== undefined && Number.isFinite(f);
    }
    case "bool":
      return typeof raw === "boolean";
    case "list":
      return Array.isArray(raw) && raw.every((x) => $shape(x, d.t, naming, strict));
    case "map":
      return raw instanceof Map && [...raw.values()].every((x) => $shape(x, d.t, naming, strict));
    case "enum":
      return typeof raw === "string" && $has(d.e, raw) && d.e[raw] instanceof $Enum;
    case "scalar":
      return typeof raw === "string" || !!d.any;
    case "rec":
    case "obj": {
      if (!(raw instanceof Map)) return false;
      const params = d.k === "rec" ? d.f.map(([n, t]) => ({ n, t })) : d.p;
      const known = new Set(d.k === "rec" ? params.map((p) => p.n) : d.kn[naming] || []);
      for (const p of params) {
        if (p.b) {
          // No data is a function.
          if (!p.d) return false;
          continue;
        }
        const key = p.k ? p.k[naming] : p.n;
        let found = key != null && raw.has(key);
        const x = found ? raw.get(key) : undefined;
        if (found && x === null && p.nd) found = false;
        if (!found) {
          if ($dsc(p.t).k === "nn" && !p.d) return false;
          continue;
        }
        if (!$shape(x, p.t, naming, strict)) return false;
      }
      if (strict) for (const k of raw.keys()) if (!known.has(k)) return false;
      return true;
    }
  }
  return false;
}

// ---- JS interop: @js bindings ----
// A binding's wrapper (see jsgen_ffi.go) converts its arguments to plain JS
// values ($toArg), calls the export under $ffi, which turns what JS throws
// into a Dang JSError, and checks and decodes the result by the declared
// type ($fromJS). Function-typed parameters are wrapped the other way round
// ($ffiFn). Values cross by copy: JS never holds a Dang value, nor Dang a JS
// one.

// $JSError makes std JS's JSError, given message and name; programs
// with bindings set it. $ffiDev (dang build --dev) deep-freezes what JS
// receives, so a binding mutating its input throws.
let $JSError = null;
let $ffiDev = false;

function $jsError(message, name, cause) {
  const e = $JSError(message, name);
  if (cause !== undefined) Object.defineProperty(e, "cause", { value: cause, configurable: true, writable: true });
  return e;
}

function $jsString(v) {
  try {
    return String(v);
  } catch (_) {
    return Object.prototype.toString.call(v);
  }
}

// $ffiCall is the innermost call into JS running ($ffi). Its stop is what Dang
// code under it threw that no rescue may take ($ffiDang), if any.
let $ffiCall = null;

// $ffiRoom, called with $ffiPad, overflows the stack where it has less left than
// that takes. Before JS code runs, that is Dang's overflow, which stops the
// program. After, JS could catch it on its way into a callback, with nothing
// here to see it.
const $ffiPad = new Array(1024).fill(null);
function $ffiRoom() {}

// $ffi calls f, JS code, with args, converted already: a JS throw raises a
// JSError holding the thrown value as its cause, while a Dang error (or
// return or break) that a Dang callback raised passes through unchanged. What
// stops the program does so however f ends, as f may have caught it. There is
// room here to tell what that is, as there may not have been in $ffiDang.
function $ffi(f, ...args) {
  $ffiRoom(...$ffiPad);
  const outer = $ffiCall, call = $ffiCall = { stop: null };
  try {
    const v = f(...args);
    if (call.stop) throw call.stop;
    return v;
  } catch (e) {
    if (call.stop) {
      if ($engineLimit(call.stop)) $gaveUp(call.stop);
      throw call.stop;
    }
    if (e instanceof $Raised || e instanceof $Return || e instanceof $Break || e instanceof $Unsupported) throw e;
    if (e instanceof Error) throw new $Raised($jsError($jsString(e.message), $jsString(e.name), e));
    throw new $Raised($jsError($jsString(e), "Error", e));
  } finally {
    $ffiCall = outer;
  }
}

// $ffiDang is f, Dang code, to run under $ffi: what it throws is a Dang
// error, or the JS engine giving up on it, but nothing JS code threw. All but
// a Dang error stops the call, which runs no more Dang code. The stack may be
// exhausted, so what f throws is noted as a stop first, and stays one unless
// telling that it isn't succeeds.
function $ffiDang(f) {
  return (...args) => {
    const call = $ffiCall;
    if (call !== null && call.stop !== null) throw call.stop;
    try {
      return f(...args);
    } catch (e) {
      if (call !== null) call.stop = e;
      const raised = e instanceof $Raised ? e : new $Raised($rescued(e));
      if (call !== null) call.stop = null;
      throw raised;
    }
  };
}

function $defProp(o, k, v) {
  Object.defineProperty(o, k, { value: v, enumerable: true, writable: true, configurable: true });
}

// $toJSv converts a Dang value to plain JS data: an object to a plain object
// of its public fields, leaving out null ones, but for those it would come back
// from JS without as another value ($nulls: their default isn't null); an enum
// value to its name; a scalar to its text; a list to an array; a map to a plain
// object; Decoded data to what JSON.parse would give, null data to null. Null
// stays null in lists and maps.
function $toJSv(v) {
  if (v === null || v === undefined) return null;
  switch (typeof v) {
    case "string":
    case "number":
    case "boolean":
    case "function":
      return v;
  }
  if (v instanceof $Enum) return v.name;
  if (v instanceof $ScalarData) return v.text;
  if (v instanceof $Decoded) return $rawToJS(v.raw);
  if (Array.isArray(v)) return v.map($toJSv);
  const o = {};
  if (v instanceof Map) {
    for (const [k, x] of v) $defProp(o, k, $toJSv(x));
    return o;
  }
  const rec = $isRecord(v), nulls = !rec && v.$class.$nulls || [];
  for (const k of rec ? Object.keys(v) : v.$class.$pub) {
    if (v[k] != null || nulls.includes(k)) $defProp(o, k, $toJSv(v[k]));
  }
  return o;
}

function $rawToJS(raw) {
  if (raw instanceof $Num) return Number(raw.s);
  if (Array.isArray(raw)) return raw.map($rawToJS);
  if (raw instanceof Map) {
    const o = {};
    for (const [k, x] of raw) $defProp(o, k, $rawToJS(x));
    return o;
  }
  return raw;
}

function $deepFreeze(v) {
  if (v !== null && typeof v === "object" && !Object.isFrozen(v)) {
    Object.freeze(v);
    for (const k of Object.keys(v)) $deepFreeze(v[k]);
  }
  return v;
}

// $toJS is what JS receives for a Dang value: a callback's result.
function $toJS(v) {
  const r = $toJSv(v);
  return $ffiDev ? $deepFreeze(r) : r;
}

// $toArg is what JS receives for an argument: a null one is undefined, as
// if left out.
function $toArg(v) {
  return v == null ? undefined : $toJS(v);
}

// $ffiFn wraps a Dang function passed to JS: its arguments are checked and
// decoded by the descriptors ts (named names), and its result converted.
function $ffiFn(f, where, ts, names) {
  if (f == null) return undefined;
  return $ffiDang((...a) =>
    $toJS(f(...ts.map((t, i) => $fromJS(a[i], t, where + " with " + names[i] + " =")))));
}

function $jsDescribe(v) {
  if (v === undefined) return "undefined";
  if (v === null) return "null";
  switch (typeof v) {
    case "string":
      return JSON.stringify(v);
    case "number":
    case "boolean":
      return String(v);
    case "bigint":
      return String(v) + "n";
    case "function":
      return "a function";
    case "symbol":
      return "a symbol";
  }
  if ($isThenable(v)) return "a Promise";
  return Array.isArray(v) ? "an array" : "an object";
}

function $isThenable(v) {
  return v !== null && (typeof v === "object" || typeof v === "function") && typeof v.then === "function";
}

function $jsTypeName(t) {
  const d = $dsc(t);
  switch (d.k) {
    case "str":
      return "String";
    case "int":
      return "Int";
    case "float":
      return "Float";
    case "bool":
      return "Boolean";
    case "dec":
      return "Decoded";
    case "list":
      return "[" + $jsTypeName(d.t) + "]";
    case "map":
      return "Map[" + $jsTypeName(d.t) + "]";
    case "rec":
      return "{{" + d.f.map(([n, ft]) => n + ": " + $jsTypeName(ft)).join(", ") + "}}";
  }
  return d.nm || d.k;
}

function $isJSObject(v) {
  return v !== null && typeof v === "object" && !Array.isArray(v);
}

// $jsField reads field k of an object JS gave: its own, or a class's getter,
// but not what every object has (constructor, toString), which isn't data.
function $jsField(o, k) {
  if ($has(o, k)) return o[k];
  return k === "constructor" || k in Object.prototype && o[k] === Object.prototype[k] ? undefined : o[k];
}

// $fromJS checks a value JS gave against the declared type, descriptor t (see
// $mat), decoding it into fresh Dang values; where says what gave it, for
// the JSError raised when it doesn't fit. Reading v may run JS code (a
// getter, a proxy), whose throw is a JSError too.
function $fromJS(v, t, where) {
  return $ffi(() => {
    try {
      return $fromJSAt(v, t, where, "", null);
    } catch (e) {
      if ($engineLimit(e)) $gaveUp(e);
      throw e;
    }
  });
}

function $fromJSAt(v, t, where, path, nm) {
  const d = $dsc(t);
  const fail = (why) => {
    $raise($jsError(where + " " + $jsDescribe(v) + (path ? " at " + path : "") + " for " + (nm || $jsTypeName(t)) + (why ? ": " + why : ""), "TypeError"));
  };
  if (d.k === "nn") {
    if (v === null && $dsc(d.t).k === "dec") return $nullData();
    if (v === null || v === undefined) fail();
    return $fromJSAt(v, d.t, where, path, d.nm);
  }
  if (v === null || v === undefined) return null;
  // A Promise is no value of any type: async JS isn't supported yet.
  if ($isThenable(v)) fail("async JS isn't supported");
  switch (d.k) {
    case "str":
      if (typeof v !== "string") fail();
      return v;
    case "int":
      if (typeof v !== "number" || !Number.isInteger(v)) fail();
      if (!Number.isSafeInteger(v)) fail("outside the JS backend's 53-bit Int range");
      return $int(v);
    case "float":
      if (typeof v !== "number") fail();
      return v;
    case "bool":
      if (typeof v !== "boolean") fail();
      return v;
    case "enum": {
      const x = typeof v === "string" && $has(d.e, v) ? d.e[v] : undefined;
      if (!(x instanceof $Enum)) fail();
      return x;
    }
    case "scalar":
      if (typeof v !== "string") fail();
      if (!d.h) return v;
      try {
        return d.h(v);
      } catch (e) {
        fail($rescued(e).message);
      }
      break;
    case "list":
      if (!Array.isArray(v)) fail();
      return $as(Array.from(v, (x, i) => $fromJSAt(x, d.t, where, $joinIndex(path, i), null)), d.y);
    case "map": {
      const m = new Map();
      if (v instanceof Map) {
        const keys = [...v.keys()];
        if (!keys.every((k) => typeof k === "string")) fail("a key isn't a string");
        for (const k of keys.sort($strcmp)) m.set(k, $fromJSAt(v.get(k), d.t, where, $joinKey(path, k), null));
        return $as(m, d.y);
      }
      if (!$isJSObject(v)) fail();
      for (const k of Object.keys(v).sort($strcmp)) m.set(k, $fromJSAt(v[k], d.t, where, $joinKey(path, k), null));
      return $as(m, d.y);
    }
    case "rec": {
      if (!$isJSObject(v)) fail();
      const o = {};
      for (const [n, ft] of d.f) $defProp(o, n, $fromJSAt($jsField(v, n), ft, where, $joinField(path, n), null));
      return $as(d.fl ? $floatFields(o, d.fl) : o, d.y);
    }
    case "obj": {
      if (!$isJSObject(v)) fail();
      const args = d.p.map((p) => {
        // A block takes its default: jsgen refuses a type that needs one.
        if (p.b) return undefined;
        const x = $jsField(v, p.n);
        // As when decoding ($matRaw), a null is null, not a field left out.
        if (x === undefined ? p.d : x === null && p.nd) return undefined;
        if (x === null && p.dn) return $nullData();
        return $fromJSAt(x, p.t, where, $joinField(path, p.n), null);
      });
      return $ffiDang(d.mk)(...args, ...(d.y || []));
    }
    case "dec":
      return new $Decoded($jsToRaw(v, fail), "JSON", false);
  }
  fail("not a type JS values can have");
}

// $jsToRaw turns JS data into Decoded's raw form (see $jsonValue).
function $jsToRaw(v, fail) {
  if (v === null || v === undefined) return null;
  switch (typeof v) {
    case "string":
    case "boolean":
      return v;
    case "number":
      if (!Number.isFinite(v)) fail();
      return new $Num(String(v));
  }
  if ($isThenable(v)) fail("it holds a Promise, and async JS isn't supported");
  if (Array.isArray(v)) return v.map((x) => $jsToRaw(x, fail));
  if (!$isJSObject(v)) fail();
  const m = new Map();
  for (const k of Object.keys(v)) m.set(k, $jsToRaw(v[k], fail));
  return m;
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

// $prop reads a member through an interface that declares it as a value:
// an implementation may provide it as a method whose parameters all have
// defaults, or a block field, which the read calls.
function $prop(o, k) {
  const v = o[k];
  return typeof v === "function" ? v.call(o) : v;
}

// ---- GraphQL ----
// GraphQL runs only in query blocks (see jsgen_query.go), whose Queries a
// host sends: a block's decoder materializes the response's data by specs
// the compiler writes for its types:
//   "i" Int, "f" Float, "s" String, ID and string scalars, "b" Boolean,
//   "j" another scalar (a string, or else a $ScalarData), ["e", ns] an enum, ["l", s, t] a list,
//   ["!", s, type] non-null, of the schema's type,
//   ["r", [[key, s], ...], floats, t] a record of the selected fields,
//   ["u", {Type: [class, fields, floats]}, fields, floats] an abstract
//   type's inline fragments: the class of __typename's fragment holding its
//   fields (and the common ones), else a record of the common ones.
// t is the type a list or record records (see $as), in a program that asks.
// Numbers keep their JSON text until they materialize, so an Int past 2^53
// raises instead of rounding. Decoding agrees with the interpreter's where a
// response breaks the schema the code was checked against: a field left out
// is null, and a null where the schema allows none raises, as does a list or
// an object where the spec, which alone says where they are, has none; an enum
// value the schema lacks is a value of the enum all the same, and a union
// member no fragment is on a record matching no type pattern.

function $gqMat(raw, s, path) {
  if (s[0] === "!") {
    if (raw == null) $runtimeError($matErr(path, "null is not allowed for " + s[2]));
    return $gqMat(raw, s[1], path);
  }
  if (raw == null) return null;
  const fail = (msg) => $runtimeError($matErr(path, msg));
  if (typeof s === "string") {
    switch (s) {
      case "i": {
        if (!(raw instanceof $Num)) fail("expected int, got " + $dataKind(raw));
        return $matInt(raw.s, path);
      }
      case "f": {
        if (!(raw instanceof $Num)) fail("expected number, got " + $dataKind(raw));
        const f = $numFloat(raw.s);
        if (f === undefined || !Number.isFinite(f)) fail("invalid number " + $goQuote(raw.s));
        return f;
      }
      case "s":
        if (typeof raw !== "string") fail("expected string, got " + $dataKind(raw));
        return raw;
      case "b":
        if (typeof raw !== "boolean") fail("expected boolean, got " + $dataKind(raw));
        return raw;
      case "j":
        return typeof raw === "string" ? raw : new $ScalarData(raw);
    }
  }
  switch (s[0]) {
    case "e":
      if (typeof raw !== "string") fail("expected string for enum " + s[1].$nsName + ", got " + $dataKind(raw));
      return $enumValue(s[1], raw);
    case "l":
      if (!Array.isArray(raw)) fail("expected array, got " + $dataKind(raw));
      return $as(raw.map((x, i) => $gqMat(x, s[1], $joinIndex(path, i))), s[2]);
    case "r":
      return $as($gqRec(raw, s[1], s[2], path), s[3]);
    case "u": {
      if (!(raw instanceof Map)) fail("expected object, got " + $dataKind(raw));
      const t = raw.get("__typename");
      if (typeof t !== "string") fail("missing __typename");
      const frag = $has(s[1], t) ? s[1][t] : null;
      if (!frag) return $gqRec(raw, s[2], s[3], path);
      return $own(new frag[0](), $gqRec(raw, frag[1], null, path));
    }
  }
  fail("cannot materialize GraphQL data");
}

function $gqRec(raw, fields, floats, path) {
  if (!(raw instanceof Map)) $runtimeError($matErr(path, "expected object, got " + $dataKind(raw)));
  const o = {};
  for (const [k, fs] of fields) o[k] = $gqMat(raw.has(k) ? raw.get(k) : null, fs, $joinField(path, k));
  return floats ? $floatFields(o, floats) : o;
}

// ---- Query blocks ----
// A query block (see jsgen_query.go) builds a GraphQL.Query: api is the
// import it queries, document its query, values its variables' values
// (JSON-encoded here), and shape how its data is made of the response's
// (see queryShapeJS). Nothing is sent: a host sends the request, and decode
// reads the response it answers with.
function $gqQuery(api, document, values, shape) {
  return new $Query("Query", api, document, values, shape);
}

// A mutation block builds a GraphQL.Mutation the same way: its document is
// a mutation, named Mutation. It is as inert as a Query: a host sends it,
// once.
function $gqMutation(api, document, values, shape) {
  return new $Mutation("Mutation", api, document, values, shape);
}

// $Operation is what both are. As in the interpreter, one shows as its document,
// without its arguments, encodes as its request ($data), and equals another
// with the same API, document and variables ($fields).
class $Operation {
  constructor(name, api, document, values, shape) {
    const variables = "{" + values.map((v, i) => '"v' + i + '":' + $jsonEncode("GraphQL argument", v)).join(",") + "}";
    this.api = api;
    this.document = document;
    this.variables = variables;
    this.request = '{"api":' + $jsonStr(api, true) + ',"query":' + $jsonStr(document, true) + ',"variables":' + variables + ',"operationName":"' + name + '"}';
    this.decode = (response) => $gqShape(shape, $gqData(response));
    $hide(this, "$data", new $DataObj([
      ["api", api],
      ["query", document],
      ["variables", new $DataObj(values.map((v, i) => ["v" + i, $encodeData(v, "JSON")]))],
      ["operationName", name],
    ]));
  }
}
$Operation.prototype.$class = $Operation;
$Operation.$fields = ["api", "document", "variables"];
class $Query extends $Operation {}
class $Mutation extends $Operation {}

// $gqShape makes a shape's data of a response's data.
function $gqShape(shape, data) {
  if (shape[0] === "root") {
    const [, i, keys, spec, path, steps] = shape;
    let v = data.has("f" + i) ? data.get("f" + i) : null;
    for (let j = 0; j < keys.length; j++) {
      // A field of the chain answered null: the data is null if its type
      // allows it, as the shape's type does then. Anything else there is an
      // object.
      const [at, nonNull] = steps[j];
      if (v == null && nonNull) $runtimeError($matErr(at, "null is not allowed for " + nonNull));
      if (v == null) return null;
      if (!(v instanceof Map)) $runtimeError($matErr(at, "expected object, got " + $dataKind(v)));
      v = v.has(keys[j]) ? v.get(keys[j]) : null;
    }
    return $gqMat(v, spec, path);
  }
  const o = {};
  for (const [k, s] of shape[1]) o[k] = $gqShape(s, data);
  return $as(shape[2] ? $floatFields(o, shape[2]) : o, shape[3]);
}

// $gqData is a response's data, its first GraphQL error raised.
function $gqData(response) {
  let raw;
  try {
    raw = $jsonDecode(response, false);
  } catch (e) {
    if (e instanceof $DataError) $runtimeError("GraphQL response: " + e.message);
    throw e;
  }
  if (!(raw instanceof Map)) $runtimeError("GraphQL response is not an object");
  const errs = raw.get("errors");
  if (Array.isArray(errs) && errs.length > 0) {
    const first = errs[0] instanceof Map ? errs[0] : new Map();
    const e = new $GraphQLError(typeof first.get("message") === "string" ? first.get("message") : "GraphQL error");
    const p = first.get("path");
    if (Array.isArray(p)) e.path = p.map((s) => (s instanceof $Num ? s.s : String(s)));
    const ext = first.get("extensions");
    if (ext instanceof Map && ext.size > 0) e.extensions = $renderJSON(ext, true, true, "", 0);
    throw new $Raised(e);
  }
  const data = raw.get("data");
  if (!(data instanceof Map)) $runtimeError("GraphQL response has no data");
  return data;
}

const $fn = {
  // Called through a function value, with the value's type (the compiler
  // displays a direct call's argument by it).
  print(v, t) { $stdout($dispAs($shapeOf(t), v)); return null; },
  toString(v, t) { return $dispAs($shapeOf(t), v); },
  loop(f) { for (;;) f(); },
  assert(msg, f) { return $assert(f, msg); },
  // The deprecated predecessors of JSON.encode and JSON.decode.
  toJSON(v) { return $jsonEncode("toJSON", v); },
  fromJSON(data) { return $jsonDecodeValue("fromJSON", data, false); },
};

// $rt is what hosts reach the runtime through.
const $rt = {
  disp: $disp,
  repr: $repr,
  eq: $eq,
  Raised: $Raised,
  setStdout(f) { $stdout = f; },
};
