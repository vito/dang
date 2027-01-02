# Standard Library: Strings, Collections, JSON/YAML, Builtins

The built-in surface of Dang itself (everything here is available without any
`import`). Most functionality lives as **methods** on values — `"hi".toUpper`,
`users.length`, `"a,b".split(",")` — rather than global functions.

## Top-level functions
- `assert { Boolean! } -> Null` — runs the block; raises an `AssertionError` if it returns `false`. Block, not parens: `assert { x == 1 }`. Anything but a `Boolean!` is a compile error, a nullable `Boolean` too: test it (`flag == true`, `n != 0`, `!s.isEmpty`, `!xs.isEmpty`, `x != null`), and end a partial `case` with `else => false`. The failure message includes the source expression and sub-values: method receivers and arguments, comparison operands, and each operand of `and`/`or`/`!`, with the operands that decided the result broken down further (operands skipped by short-circuiting show as `(not evaluated)`). Those values come from re-evaluating the sub-expressions after the failure (an operand and then its receiver may each run again), so keep side effects out of assert blocks; anything that uses a name bound earlier in the block, or fails when re-evaluated, shows as `(unavailable)`.
- `assert(message: String! = null) { Boolean! } -> Null` — optional named `message`.
- `loop { ... } -> r` — Dang's only loop: calls the block repeatedly forever; exit via `break` (the loop yields the break value, non-null if the break value is), `return`, or `raise`. See control-flow.md.
- `Path(path: String!) -> Path!` — constructs a normalized Path from any String expression (see the [`Path!` scalar](#path-scalar) below).
- `URL(raw: String!) -> URL!` — validates a URL reference while preserving its original text; implemented in the Dang prelude (see the `URL!` section below).
- `SemVer(raw: String!) -> SemVer!` — validates a full semantic version and removes an optional leading `v` (see the `SemVer!` section below).
- `DateTime(raw: String!) -> DateTime!` — parses an RFC 3339 date-time into an instant, normalized to UTC (see the `DateTime!` section below).
- `LocalDateTime(dateTime: DateTime!, offsetMinutes: Int! = 0) -> LocalDateTime!` — a DateTime's calendar date and clock at a fixed UTC offset; usually written `t.local(offsetMinutes)` (see the `DateTime!` section below).
- `Regexp(pattern: String!) -> Regexp!` — compiles a pattern from any String expression; raises `invalid regexp "...": ...` when it doesn't compile (see `String!` regex methods below).
- `print(value: a) -> Null` — write a value to stdout (newline-terminated).
- `toString(value: a) -> String!` — pass strings, enum values, and custom scalar values (Path, Regexp, URL, ...) through as their bare string; render everything else as the Dang literal it would be written as (`toString(["a", "b"])` → `["a", "b"]`, `toString({{a: 1}})` → `{{a: 1}}`, `toString(["k": 1])` → `["k": 1]`, Decoded data → the literal of its data, a decoded object as a map literal with sorted keys; floats always read as floats, `1.0`; an enum value inside a collection is `Color.RED`; a record shows its data fields, `{{a: 1}}`; an object is a call to its type with its public data fields, `Toggle(id: 3, on: false)` (it shows the type and fields; with a custom `new` it may not rebuild the value; not methods, `let` fields, or the types declared and names imported in the type's body, though a field holding an enum's namespace shows it; `Add()` when it shows none), nested objects and lists likewise; a namespace (an import, `JSON`, `Random`, an enum's values) is `module JSON`; a GraphQL object is the lazy query it is, `<Container: container.from(address: …)>`, sending nothing and showing argument names but never their values; select `.id` for the ID). String interpolation, `List.join` and `print` render values the same way, except that interpolating a function is a compile error (`"${f}"`, `"${&f}"`; see syntax.md), while `toString(&f)` and `print(&f)` show it (`function([x])`). It is not an encoder: use `JSON.encode` for JSON.

`print` and `assert` return `null` — there is no `Void` type.

JSON/YAML/TOML conversions are **not** top-level functions — they live in the namespaces of the `JSON`/`YAML`/`TOML` scalars (`.encode` / `.decode`; see [JSON, YAML, and TOML](#json-yaml-and-toml) below). base64 lives on `String!` (`.toBase64` / `.fromBase64`).

## `String!` methods

- `.length -> Int!` — number of characters (Unicode code points, not bytes): `"héllo".length == 5`; `.isEmpty -> Boolean!`
- `.toUpper -> String!`, `.toLower -> String!`
- `.bytes -> [Int!]!` — raw bytes from 0 to 255 (UTF-8 for valid text): `"é".bytes == [195, 169]`; unlike `.length` and `.split("")`, this operates on bytes, not characters
- `String.fromBytes(bytes: [Int!]!) -> String!` — construct a string preserving every byte, including invalid UTF-8: `String.fromBytes([195, 169]) == "é"`; raises for integers outside 0–255; `String.fromBytes([]) == ""`
- `.toBase64 -> String!` — standard padded base64 of the string's bytes; `.fromBase64 -> String!` — decode standard padded base64 (raises on invalid input)
- `.contains(substring: String!) -> Boolean!`
- `.hasPrefix(prefix: String!) -> Boolean!`, `.hasSuffix(suffix: String!) -> Boolean!`
- `.trim(cutset: String!)`, `.trimLeft(cutset)`, `.trimRight(cutset)`, `.trimSpace`
- `.trimPrefix(prefix)`, `.trimSuffix(suffix)`
- `.padLeft(width: Int!, fill: String! = " ")`, `.padRight(width, fill)`, `.center(width, fill)` — padded with `fill` (a space by default; exactly one character, else it raises) to `width` characters (Unicode code points, like `.length`); no-op if already ≥ width; `center` puts an odd extra fill on the right. Zero-pad a number with `toString(n).padLeft(2, "0")` (not `.padLeft(2).replace(" ", "0")`)
- `.slice(start: Int!, end: Int = null) -> String!` — the characters (code points) from `start` up to but not including `end` (the end when null); a negative index counts from the end; indexes outside the string clamp to it, so it never raises: `"hello".slice(1, 3) == "el"`, `"hello".slice(-3) == "llo"`, `"hi".slice(5) == ""`
- `.split(separator: String!, limit: Int = 0) -> [String!]!` — empty separator splits into characters; `limit` caps parts (last keeps remainder)
- `.replace(old: String!, new: String!, count: Int = -1) -> String!` — `count = -1` replaces all; empty `old` inserts between characters
- `.truncate(length: Int!) -> String!` — at most `length` characters (code points, like `.length`); unchanged if already shorter; `length <= 0` yields `""`: `"hello world".truncate(5) == "hello"`
- `.toInt(base: Int = 10) -> Int!` — parse an integer in base 2–36 (letters either case), optional leading `+`/`-`; raises on anything else (no whitespace, `0x` prefix, or `_`) and on overflow: `"ff".toInt(base: 16) == 255`, `("x".toInt rescue 0)`. Prefer it to a hand-written digit table

Conversion: `toString(value)` (Dang-literal rendering of non-strings) or `value :: String!` (explicit cast where types align). A `::` cast never parses (`"42" :: Int!` is a type error); use `.toInt`.

### `String!` regex methods
Backtick templates auto-coerce to the `Regexp` scalar, so a pattern is usually `` `\d+` ``. Go `regexp/syntax` (RE2); named groups use `(?P<name>...)`.

The coercion is the literal rule (types.md): it happens where a template meets a `Regexp!` slot. A template **bound without a type** is a `String!`, so `` let re = `\d+`; s.containsMatch(re) `` is `cannot use String! as Regexp!` — annotate the binding (`` let re: Regexp! = `\d+` ``) or build it with `Regexp(...)`. `Regexp.escape(s: String!) -> String!` quotes metacharacters so arbitrary text matches literally: `Regexp(Regexp.escape(userInput))`. Text interpolated into a backtick pattern is spliced in as regex syntax, so escape it too: `` `^a${Regexp.escape(sep)}b$` ``.

- `.containsMatch(pattern: Regexp!) -> Boolean!`
- `.match(pattern: Regexp!) -> Match` — first match, or null
- `.matchAll(pattern: Regexp!) -> [Match!]!`
- `.replaceMatches(pattern: Regexp!, with: String!, count: Int = -1) -> String!` — `$0`/`$1`/`$name`/`${name}` backref expansion (a `"..."` replacement would interpolate `${name}`: write it `'${name}'`)
- `.rewriteMatches(pattern: Regexp!, count: Int = -1) { match => String! } -> String!`
- `.splitMatches(pattern: Regexp!, limit: Int = 0) -> [String!]!`

```dang
"call 555-1212".containsMatch(`\d+`)
"a1 b22".matchAll(`\d+`)
"555-1212".replaceMatches(`(?P<area>\d{3})-(?P<num>\d{4})`, with: "$area.$num")   # "555.1212"
"hello world".rewriteMatches(`\w+`) { m => m.string.toUpper }                     # "HELLO WORLD"
```

### `Match` object
- `.string -> String!` — whole matched substring
- `.start -> Int!`, `.end -> Int!` — byte offsets
- `.captures -> [String!]!` — positional groups (`captures[0]` is `$1`); unmatched optional groups surface as `""`
- `.named -> Map[String]!` — named groups by name (`m.named["area"]`); a key reads as null if that group didn't match, and is absent for an unknown name

## `Path!` scalar and methods {#path-scalar}

`Path` is a slash-separated path **scalar, normalized on construction**: every
way a Path comes to exist runs `path.Clean`-style normalization, so an
un-clean Path cannot exist (there is no `.clean`) and equality is semantic —
`Path("a//b/./c") == Path("a/b/c")`, and `Path("a//b") == "a/b"` (a string
literal converts to the Path, normalized). Path is
defined in Dang itself, using the scalar-body syntax — see types.md.

Ways in: the `Path(s)` constructor (any String expression); a string
*literal*/template in a `Path!`-typed slot (`let p: Path! = "src"`,
`build(src: Path! = "src")`, case-clause values); an explicit `s :: Path!`
cast; `JSON`/`YAML`/`TOML.decode` into a `Path!`-typed field. Way out: a Path
**degrades to `String!` automatically at value-handoff boundaries** (see
types.md, Coercion rules), plus `.string` for an explicit exit; interpolation
and `toString` yield the bare path string.

- `.name -> String!` — last element (`Path("/").name` is `"/"`, `Path(".").name` is `"."`)
- `.stem -> String!` — `name` minus extension
- `.extension -> String` — after the last dot in `name`, dot excluded; **null** when none; a leading dot alone (`.bashrc`) is not an extension
- `.parent -> Path!` — parent of `/` is `/`; of a bare name is `.`
- `.parts -> [String!]!` — segments, root excluded; `.` has no segments
- `.ascend { dir => ... } -> [Path!]!` — the path, then each ancestor up to the root (`Path("/usr/local")` → `[/usr/local, /usr, /]`); a relative path stops at its first segment (`a/b` → `[a/b, a]`), never `.`. Calls the block on each and returns the list; the block is **required** (`{ d => null }` just to get the list)
- `.descend { dir => ... } -> [Path!]!` — the mirror of `ascend`, root first (`[/, /usr, /usr/local]`); `Path(".")` yields `[.]`
- `.isAbsolute -> Boolean!`, `.isRoot -> Boolean!` (exactly `/`)
- `.join(other: Path!) -> Path!` — lexical concat + normalize; chain for multiple; literals coerce (`p.join("bin")`)
- `.relativeTo(base: Path!) -> Path` — **null** when not expressible (mixed abs/rel, or base escaping via `..`)
- `.contains(other: Path!) -> Boolean!` — inclusive lexical containment; mixed abs/rel is never containment
- `.matches(pattern: String!) -> Boolean!` — shell glob; raises on invalid pattern
- `.string -> String!` — the normalized string

A String *variable* does not auto-coerce into a `Path!` slot (the literal-only
rule applies to every scalar) — wrap it: `Path(dir)`. There is no `+` on
Paths; use `.join` or interpolation.

## `URL!` scalar

`URL(raw: String!) -> URL!` constructs a URL reference. Absolute, relative
(including `//host/path`), empty, and opaque references are accepted; this is
not a check that a URL is absolute or safe to fetch. Construction preserves
original text: `URL("https://foo:1234/bar") == "https://foo:1234/bar"`.
URL is implemented in the Dang-source prelude, like Path. Its `new()` hook
validates at runtime whenever a string becomes a URL, including literals in
`URL!`-typed slots, explicit casts, and codec decoding. Invalid values raise
recoverably; Dang-defined hooks are not executed during type checking.
String variables require `URL(s)` or a cast. Equality is textual, not semantic.
A schema's same-named scalar remains distinct: qualify it as `MyAPI.URL`.

### Components

- `.scheme -> String` — lowercase scheme without `:`, or null
- `.host -> String` — host with explicit port and IPv6 brackets, excluding credentials, or null
- `.hostname -> String` — host without port or IPv6 brackets, or null
- `.port -> Int` — explicit port as a number, or null; no default port is inferred
- `.path -> String!` — decoded path, excluding query and fragment; empty for opaque URLs such as `mailto:user@example.com`
- `.escapedPath -> String!` — escaped path, retaining distinctions such as `/a%2Fb` versus `/a/b`
- `.query -> Map[[String!]!]!` — decoded parameters, empty map when absent; repeated values retained in occurrence order
- `.rawQuery -> String` — query text without `?`; null when absent, `""` for a trailing `?`
- `.fragment -> String` — decoded fragment without `#`; null when absent, `""` for a trailing `#`
- `.isAbsolute -> Boolean!` — whether a scheme is present (not necessarily HTTP or a URL with a host)
- `.string -> String!` — original text, including spelling and escapes

For example, `URL("https://foo:1234/bar?tag=a&tag=b#part").port` is `1234`,
`.query["tag"]` is `["a", "b"]`, and `.fragment` is `"part"`.
Query parameters use form encoding: `+` means space, `%2B` means `+`, bare
`flag` means an empty value, and semicolons are ordinary data. Decoding errors
raise rather than returning a partial map. Use `.rawQuery` for non-form query
syntaxes. Construction checks URL syntax, not query parameter encoding;
malformed query escapes raise when reading `.query` or editing individual
parameters. Replacing the entire query with `.withQuery` does not decode the
old query, so it can replace malformed query text.
Ports must fit an Int when read; no network-port ceiling of 65535 is imposed.
Paths are strings, not filesystem `Path` values: repeated and trailing slashes
and encoded slashes can be significant.

### Building and editing

All helpers return a new `URL!`; the receiver is unchanged. Values are decoded
component data, not pre-escaped strings. Edits may reserialize spelling, but
preserve unrelated components; query edits may regroup repeated keys and
normalize query escaping.

- `.withScheme(scheme: String)` — set a scheme or clear with null
- `.withHostname(hostname: String)` — set a hostname (bare IPv6 accepted), preserving port and credentials; null clears the authority, including port and credentials
- `.withPort(port: Int)` — set a nonnegative explicit port on an existing host, or clear with null
- `.withPath(path: String!)` — replace a decoded path, escaping delimiters without filesystem normalization; with an authority, a nonempty path must start with `/`
- `.appendPath(segments: [String!]!)` — append decoded segments; `/` inside a segment is escaped, `.` and `..` are data rather than navigation; no path cleaning
- `.withQuery(query: Map[[String!]!])` — replace all parameters; null removes `?`, an empty map emits `?`; empty value lists emit no pairs
- `.withQueryParam(name: String!, value: String!)` — replace a parameter's values with one value
- `.withAddedQueryParam(name: String!, value: String!)` — append another value for a parameter
- `.withoutQueryParam(name: String!)` — remove all values for a parameter; removing the last parameter removes `?`
- `.withFragment(fragment: String)` — replace the decoded fragment; null removes `#`, `""` emits `#`
- `.resolve(reference: URL!)` — resolve a URL reference, including dot-segment navigation; a leading `/` replaces the path, `//host` replaces the authority, and an absolute URL replaces the base

```dang
let endpoint = URL("https://api.example.com")
  .appendPath(["users", "name/with/slashes"])
  .withQuery(["tag": ["a", "b"]])
  .withAddedQueryParam("tag", "c")
  .withFragment("details")
assert { endpoint.escapedPath == "/users/name%2Fwith%2Fslashes" }
assert { endpoint.query["tag"] == ["a", "b", "c"] }
```

To build entirely from components, start with `URL("").withScheme("https")`
and then `.withHostname(...)`. Invalid schemes/hostnames and negative ports
raise rather than injecting delimiters. Hierarchical path/authority edits on
opaque URLs raise rather than discarding their payload. Adding a scheme to a
nonempty relative path without a host also raises: root the path first with
`.withPath("/...")`, or rebuild from `URL("")` with scheme and hostname before
appending segments, so the path cannot silently become an opaque payload.
With a rootless relative base such as `docs/page`, relative resolution stays
rootless and retains excess leading `..` segments, so the result can later be
resolved against an origin. Reference resolution is not a containment or
same-origin check; do not use it to constrain an untrusted reference to a base
URL.

## `SemVer!` scalar

`SemVer(raw: String!)` accepts SemVer 2.0.0 with an optional single lowercase
`v` prefix, removed on construction. All three core numbers are required;
whitespace, leading zeros in core numbers or numeric prerelease identifiers,
and empty suffix identifiers are rejected. Build identifiers may contain
leading zeros. Invalid input raises at materialization (including literal
coercion, casts and codec decoding), like other Dang-defined scalar hooks.

- `.core -> SemVer!` — version with prerelease and build metadata removed
- `.major`, `.minor`, `.patch -> Int!` — numeric core components; reading one raises if it exceeds Int
- `.prerelease`, `.build -> String` — suffix text without its delimiter, or null when absent
- `.isPrerelease -> Boolean!` — whether there is a prerelease suffix
- `.string -> String!` — canonical text without the leading `v`
- `.compare(other: SemVer!) -> Int!` — SemVer precedence: -1, 0 or 1; ignores build metadata and handles arbitrarily long numeric identifiers
- `.sortKey -> [String!]!` — an opaque key for `.sortBy { version => version.sortKey }`; build metadata is excluded
- `.withPrerelease(prerelease: String)`, `.withBuild(build: String) -> SemVer!` — replace a suffix, or remove it with null; empty or invalid suffixes raise
- `.bumpMajor`, `.bumpMinor`, `.bumpPatch -> SemVer!` — increment that component once, reset lower components, and clear both suffixes; decimal carry does not overflow Int

Ordinary scalar equality compares canonical text, so distinct build metadata
remains unequal even when `.compare` returns 0. Ordinary scalar ordering and
`.sort` are textual, not SemVer precedence: use `.compare` or `.sortKey`.
Construction, comparison and bumping accept arbitrarily long decimal numbers;
only the Int-valued component getters impose Int's range. Use `.core` to drop
suffixes without incrementing (including graduating a prerelease to its core).

## `DateTime!` scalar

`DateTime(raw: String!)` parses an RFC 3339 date-time (GitHub's `DateTime`, ISO
8601's extended form): `2026-11-28T14:03:11Z`, with an offset
(`-05:00`, `+05:30`) or `Z`, optional fractional seconds, `T`/`t`/space
between date and time. Seconds and the offset are required; a date alone,
second 60, and offsets past `±23:59` are rejected. It is an **instant**,
normalized on construction to UTC text with milliseconds,
`2026-11-28T14:03:11.000Z` (what JS's `toISOString` writes): digits past
milliseconds are dropped, and years outside 0000–9999 raise. So equality,
`<`/`>`, `.sort` and `.sortBy { pr => pr.updatedAt }` follow the instant,
`DateTime("2026-11-28T09:03:11-05:00") == "2026-11-28T14:03:11Z"`, and
`toString`/interpolation/`JSON.encode` give the canonical text. Like any
Dang-defined scalar it materializes from literals in `DateTime!` slots,
`:: DateTime!` casts (also from a schema's own scalar:
`pr.updatedAt :: DateTime!`) and `JSON.decode` into `DateTime!` fields;
invalid text raises there (at runtime, literals too). Durations are plain
`Int!` milliseconds. Like `URL` and `Path`, the name is the prelude's even
where an import has a `DateTime` of its own (GitHub's schema declares
`scalar DateTime`): reach that one qualified, `GitHub.DateTime`; a
declaration of your own shadows it.

There is no "now": the current time is impure. A web app's component asks its host
for it with a command (see the std module Web's `now`); a script gets one from
whatever it talks to.

- `DateTime.fromUnixMs(ms: Int!) -> DateTime!` — the instant `ms` milliseconds after 1970-01-01T00:00:00Z (before it when negative); raises outside the range
- `DateTime.second`, `DateTime.minute`, `DateTime.hour`, `DateTime.day -> Int!` — durations in milliseconds (1000, 60000, 3600000, 86400000): `t.add(90 * DateTime.day)`
- `.unixMs -> Int!` — milliseconds since the epoch
- `.string -> String!` — the canonical UTC text
- `.add(ms: Int!) -> DateTime!` — later by `ms` (earlier when negative)
- `.since(earlier: DateTime!) -> Int!` — milliseconds from `earlier` to this time (negative if `earlier` is later)
- `.compare(other: DateTime!) -> Int!` — -1, 0 or 1 by instant
- `.relative(now: DateTime!) -> String!` — compact elapsed time from this time to `now`, rounded down: `45s`, `12m`, `3h`, `2d` (under 30 days), `4mo` (30-day months); a time after `now` is `0s`. Append `" ago"` yourself
- `.local(offsetMinutes: Int! = 0) -> LocalDateTime!` — the time on a clock `offsetMinutes` **ahead of** UTC (`-300` for UTC-5; RFC 3339's sign, the opposite of JS's `getTimezoneOffset()`). A fixed offset, not a time zone: no daylight-saving rules, so a time from the other side of a DST change (bucketed with today's offset) reads an hour off, and near midnight a day off

### `LocalDateTime` object

`LocalDateTime(dateTime, offsetMinutes)` (or `dateTime.local(offsetMinutes)`)
raises unless the offset is within ±23:59 and the local time within 0000–9999.

- `.dateTime -> DateTime!`, `.offsetMinutes -> Int!` — what it was made of
- `.year`, `.month` (1–12), `.day` (1–31), `.hour` (0–23), `.minute`, `.second`, `.millisecond -> Int!` — the local calendar date and clock
- `.weekday -> Int!` — 0 (Sunday) through 6 (Saturday), like Go's `time.Weekday` and JS's `getDay()`
- `.monthName`, `.weekdayName -> String!` — English names (`"November"`, `"Saturday"`); `.truncate(3)` abbreviates
- `.dayKey -> String!` — the local date as `YYYY-MM-DD`, a key for bucketing by local day: `times.groupBy { t => t.local(offset).dayKey }`
- `.string -> String!` — RFC 3339 at this offset (`2026-11-28T09:03:11-05:00`, `Z` at 0), milliseconds only when nonzero
- `.startOfDay -> LocalDateTime!` — local midnight of the same day

With a fixed offset, a local day is exactly `DateTime.day` long, so the last 90
local days are `[89, 88, ..., 0].map { i => now.add(-i * DateTime.day).local(offset).dayKey }`.

## `[T]!` methods (lists)

Dang's collection types are lists and string-keyed maps (see [`Map[T]!` methods](#map-methods) below); there are no sets. Block params shown as `x`/`i`.

### Construction / access
- literal `[1, 2, 3]`; trailing comma allowed (`[1, 2, 3,]`)
- empty `[]` takes its element type from context — no hint needed in a typed slot or argument (`E(args: [])`, `let xs: [Int!]! = []`, a field default), beside a typed operand (`xs ?? []`, `(m["k"] ?? []) + [1]`), as an `if`/`case` branch (`if (c) { ["a"] } else { [] }`), as a `reduce` initial (`.reduce([]) { ... }`), or as an untyped local the first later use pins (`let out = []; out += ["a"]`). An untyped `let` is **monomorphic**, so one empty binding can't serve two element types: `let e = []; e + [1]; e + ["a"]` → `cannot use [String!]! as [Int!]!` — annotate it (`let e: [Int!]! = []`) or use separate literals. `[] :: [Int!]!` still works but is rarely needed
- `Int.range(from: Int!, to: Int!) -> [Int!]!` — the integers from `from` up to but **not including** `to` (half-open, like `Random.int`), empty when `to <= from`: `Int.range(0, 3) == [0, 1, 2]`. Repeat something n times with `Int.range(0, n).map { i => ... }` rather than a `loop`/`break` with a counter
- concatenation `[1, 2] + [3, 4]` — the result holds the join of both element types, as one literal of both lists' elements would (`[Cat()] + [Dog()]` → `[Animal!]!`); an expected list type (annotation, parameter, declared result) reaches both operands like a literal's elements and `if` branches, so `let hs: [H[Msg!]!]! = [click(A)] + [click(B)]` and `(if (c) { [] } else { [icon(x)] }) + [text(s)]` in a `[View[Msg!]!]!` slot need no `::` cast. Elements with no common type (an invariant `H[A!]` and `H[B!]`) are an error suggesting the annotation that fits both
- `xs[0]` — element access; **out-of-bounds yields `null`** (result is `T`, not `T!`); chained `matrix[0][1]`
- `xs[i] = x`, `xs[i].done = true`, `xs[i] += 1`, `matrix[0][1] = x` — an **indexed write** rebinds `xs` to a copy with that element replaced, like a field path write (objects.md); a write through an index **out of range raises** (`cannot assign to xs[i]: index 5 is out of range (length 3)`) instead of reading null, so the element written is typed `T!` for a `[T!]!`
- `.length -> Int!`, `.isEmpty -> Boolean!`

### Transform / select / aggregate
- `.map { x, i => ... } -> [U]!`
- `.flatMap { x, i => [U]! } -> [U]!` — map, then concatenate the lists; replaces `.reduce([]) { all, x => all + x.items }`
- `.groupBy { x, i => String! } -> Map[[T]!]!` — group original elements by the block's string key, keeping first-seen key order and input order within each group; empty input gives `[:]`. Efficiently replaces repeated map updates and list concatenation: `["apple", "pear", "apricot"].groupBy { x => x.truncate(1) }` yields `["a": ["apple", "apricot"], "p": ["pear"]]`
- `.filter { x => Boolean! } -> [T]!`, `.reject { x => Boolean! } -> [T]!`
- `.find { x => Boolean! } -> T` — first element the block accepts, or **null** when none does (stops at the first match); prefer it over `.filter { ... }[0]`
- `.reduce(initial: U) { acc, x => ... } -> U` — `initial` positional or named `initial:`
- `.sum -> T` — adds up a list of `Int!` or `Float!` (`Int!` / `Float!` result); a member of `List[a: Numeric!]` only (as a user type's `extend type Bag[a: Numeric!]`, see objects.md "Extending a type"), so any other list, including nullable elements (`[Int]!`), is a compile error where `.sum` is written, and a list whose element type isn't settled yet is checked wherever it is learned. Empty: the zero of its element type, `0` or `0.0` — an empty list holds the element type inference gave it, however it got it (an annotation, `xs ?? []`, an `if` branch, a `reduce([])` accumulator, an argument to a generic call), and a list a generic body builds holds what the call was checked to make its type variables (the whole call's types, not the values passed: `pair(Cat(..), Dog(..))` builds an `[Animal!]!`), however the function was reached (a `&ref`, a block field, an interface). The zero is never guessed: a call that leaves a `Numeric` variable undecided — `[].sum`, `none[a: Numeric](): [a!]! { [] }` read as `none().sum`, an empty `[]` passed to `total[a: Numeric](xs: [a!]!): a!` — is a **compile error** (`cannot infer whether this call needs Int or Float; give the result or an argument a concrete numeric type`), wherever its type could still be learned (`let xs = []; xs.sum; xs += [1.5]` is fine); so is a generic method or interface implementation whose `Numeric` variable its callers can't decide. Fix with a typed result or argument (`let z: Float! = none().sum`). A body that never needs the zero (`count[a: Numeric](xs: [a!]!): Int! { xs.length }` called as `count([])`) is fine when the call names that function directly. A method's calls always need the type decided, whatever its body does, and so do a function value's, which may hold another function. Replaces `.reduce(0) { a, b => a + b }`
- `.uniq -> [T]!` — drop duplicates, keep first-occurrence order; uses Dang equality (works on nested lists)
- `.sort(descending: Boolean = false) -> [T]!`, `.sortBy(descending: Boolean = false) { x => key } -> [T]!` — **stable** (equal keys keep input order, also when descending); `sortBy` computes each key once. Orderable: `Int!`/`Float!` numerically, `String!` by bytes (`"B" < "a"`), `Boolean!` (`false` first), enums in **declaration order**, custom scalars by string form (numeric scalars numerically), lists lexicographically (prefix first), `{{ }}` records field by field in written order (records written in different field orders raise when compared) — use a list for a same-typed compound key (`[x.major, x.minor]`), a record for mixed types (`{{role: x.role, name: x.name}}`). Anything else — objects, nullable keys (`?? default` them), an unbounded generic `a` — is a **compile error** where the call is written: `sort` is a member of `List[a: Ordered!]` only, and `sortBy`, on any list, bounds its key by **`Ordered`** (the same bound a user function declares as `[a: Ordered]`, see types.md), so a receiver whose element type isn't settled yet (a `reduce([])` accumulator) or `&xs.sortBy` called later is checked wherever its type is learned
- `.max -> T`, `.min -> T` — the greatest / least element in sort's order (the first of equal ones), or **null for an empty list** (like `find`); members of `List[a: Ordered!]` like `sort`, so nullable elements are a compile error (`.compact` them first). Prefer it to `.sort.reverse[0]`: `xs.max ?? 0`
- `.maxBy { x => key } -> T`, `.minBy { x => key } -> T` — the element with the greatest / least key (keys bounded by `Ordered`, like `sortBy`'s; the block runs once per element), the first of equal ones; null for an empty list
- `.compact -> [T!]!` — drops the null elements of a `[T]`, so the result's elements are non-null: `[1, null, 2].compact == [1, 2]`. Replaces `.flatMap { x => if (x != null) { [x] } else { [] } }`
- `.reverse -> [T]!`
- `.each { x, i => ... } -> [T]!` — returns the original list (for chaining / side effects)
- `.any { x => Boolean! } -> Boolean!`, `.all { x => Boolean! } -> Boolean!`
- `.contains(element: T) -> Boolean!`
- `.indexOf(element: T) -> Int` — index of the first equal element (Dang equality), or **null** when absent (not `-1`)
- `.findIndex { x => Boolean! } -> Int` — index of the first element the block accepts, or **null** when none does; with an indexed write it is find-and-update: `let i = xs.findIndex { l => l.id == id }; if (i != null) { xs[i].page += 1 }` — not `find`, update a copy, then `xs = xs.map { … }` to put it back

### Slice
- `.takeFirst(count: Int = 1)`, `.takeLast(count: Int = 1)`, `.dropFirst(count: Int = 1)`, `.dropLast(count: Int = 1)`
- `.takeWhile { x => Boolean! }`, `.dropWhile { x => Boolean! }`

### Join
- `.join(separator: String!) -> String!` — works on any list; each element renders as `toString` renders it

### Nullable lists vs. lists of nullables
- `[T]` — list might be null; `[T]!` — non-null list, elements might be null; `[T!]!` — both non-null.
- List methods work on `[T]` (nullable) receivers; null propagates: `nullList.map { ... } == null`, `nullList.length == null`.

### Heterogeneous element inference
- `[Cat, Dog]` where both implement `Animal` → `[Animal!]` (common supertype/interface; first common one found).
- Mixing `null` widens elements to nullable.

## `Map[T]!` methods {#map-methods}

Maps are immutable, keyed by `String!` (only the value type is a parameter: `Map[Int!]!`), and keep **insertion order**. Block params are `key, value`.

### Construction / access
- literal `["a": 1, "b": 2]`; keys are any `String!` expression (`[name: true]`); a repeated key keeps its first position and last value
- empty `[:]` infers its value type from context exactly like `[]` (`E(ds: [:])`, `m ?? [:]`, `.reduce([:]) { acc, k, v => acc.with(k, v) }`); annotate only when one untyped binding must serve two value types
- `m["a"]` / `.get(key: String!) -> T` (nullable) — **missing key yields `null`**
- `.has(key: String!) -> Boolean!`
- `.length -> Int!`, `.isEmpty -> Boolean!`
- `.keys -> [String!]!`, `.values -> [T]!` — insertion order

### Update (each returns a new map)
- `m[k] = v` rebinds `m` to a copy with `k` set (added if missing, else in its place); `m[k] += 1`, `m[k].f = x` update the value at `k` and **raise when `k` is missing** (`cannot assign to m[k]: no key "x"`)
- `.with(key: String!, value: T) -> Map[T]!`, `.without(key: String!) -> Map[T]!`
- `.merge(other: Map[T]!) -> Map[T]!` — `other` wins on conflicts; there is no `+` on maps

### Iterate
- `.map { key, value => ... } -> Map[U]!` — transforms values, keeps keys
- `.each { key, value => ... } -> Map[T]!` — returns the original map
- `.reduce(initial: U) { acc, key, value => ... } -> U`

Equality ignores order (`["a": 1, "b": 2] == ["b": 2, "a": 1]`). `JSON.encode` emits a map as an object in insertion order (`sortKeys: true` sorts it). `JSON`/`YAML`/`TOML.decode` into a `Map[T]` type reads an object, materializing each value at `T`; decoded maps come back with **sorted** keys (document order is not kept).

## JSON, YAML, and TOML

Each format — `JSON`, `YAML`, `TOML` — is a builtin **scalar type** whose values are valid text in that format, and, as a value, the namespace of its static `encode` / `decode` methods (as a scalar's statics are, like `Regexp.escape`). Both are owned by Dang, so they work with **no `import`** (see [Builtin imports](#builtin-imports)). Untyped data is `Decoded` (below), whichever format decoded it. A schema's scalar of the same name (e.g. Dagger's `scalar JSON`) is a separate type: an ordinary schema scalar, reached qualified (`Dagger.JSON`); unqualified `JSON` stays the builtin, as a type and as a value.

### The `JSON!` / `YAML!` / `TOML!` scalars
- A value is text in its format, held as a string (`ScalarValue`), checked by the scalar's builtin `new()` hook wherever a string becomes one — a `::` cast, a literal at a typed boundary, decoding a string into it: `("{\"a\": 1}" :: JSON!)`, `let cfg: TOML! = "a = 1"`. Text that doesn't parse raises (`invalid JSON: unexpected EOF`, `invalid YAML: …`, `invalid TOML: …`, at its path inside a list or map); a string **literal** (quoted, or a template with no interpolations) is checked at compile time instead, like an enum literal (`("{" :: JSON!)`, `j == ""`, a `case` pattern `"[" =>` are compile errors); a computed string is validated when it converts, so `` j == `${s}` `` raises if `s` isn't JSON text. YAML must parse as YAML (a stream of any number of documents; `YAML.decode` reads a single one and raises `YAML.decode: the text holds more than one document, but only a single document decodes` for more), TOML as a document (a table). The text is kept as written (not reformatted).
- It degrades to `String!` like any custom scalar (`let s: String! = j`, `j :: String!`), so `JSON.decode(j)` takes one; `encode` always returns a `String!` (cast it, `JSON.encode(d) :: JSON!`, to get the scalar).
- An **explicit cast** converts between custom scalars, validating at the target: `j :: Dagger.JSON!`, `d :: JSON!` (a schema's JSON to the builtin), `blob :: JSON!`, through list/map wrappers too (`[Blob!]! :: [JSON!]!`), never dropping nullability. At a handoff (an argument, a return, a typed `let`) distinct scalars never mix: `cannot use Blob! as JSON!`.
- `JSON.encode(j)` writes a JSON value as the string it is (`"[1]"` → `"\"[1]\""`); decode it to embed its data.
- Values compare as scalars do: the same scalar and the same text (`"[1]"` ≠ `"[ 1 ]"`).

Parsing is **type-driven** — `JSON.decode` / `YAML.decode` / `TOML.decode` produce values of the *expected* type, which comes from a `::` cast, an annotation, or the parameter/return type at the call site:
```dang
let summary: Summary! = JSON.decode("""{"name": "test", "count": 42}""")
let status: Status! = JSON.decode("\"PASSED\"")
let s = JSON.decode(...) :: Status!
f(d: String!): Summary! { JSON.decode(d) }
let cfg: Settings! = TOML.decode("count = 1")   # TOML's top level is always a table
```
- Until it reaches an expected type, a decode result has the opaque type `Decoded`: it can be stored, passed, and returned, but `JSON.decode("1") + 1`, `JSON.decode("1") == 1`, `if (JSON.decode("true"))`, `.field` and `[i]` on it are type errors — cast first. Joins with typed values too: `(JSON.decode(s) :: Int!) rescue 0`.
- `Decoded` is a nameable Prelude type (a declaration named `Decoded` shadows it; an import never does), so data of unknown shape can be kept undecoded and walked a level at a time: `JSON.decode(s) :: Map[Decoded!]!` (or `[Decoded!]!`) materializes the outer object (or list) and leaves each value deferred; cast one later (`top["modules"]! :: [Map[Decoded!]!]!`, `v :: Int!`), or hand it to a typed parameter, which materializes it. A `Decoded!` field of a type keeps its data as it came (pass-through), and every encoder embeds Decoded data as the data it is, under its own keys (field directives belong to types; cast first to re-key). `Decoded!` holds null data too (a nullable cast reads it as `null`, `??` falls back past it, and `@FORMAT.field(omitNull:/omitEmpty:)` apply to a `Decoded!` field). Decoded data compares with Decoded data of the same shape (through lists, maps and records, or an empty literal of one), or with `null`, **as data**: key order, number spelling (`1.50` vs `1.5`, YAML's `-.5`) and the decoding format don't matter (`contains`/`uniq` too); comparing it with a typed value, or a union that only might be Decoded, stays an error.
- A later cast reads Decoded data the way its decode would have: with the **decoding format's** field names (`@YAML.field` for YAML data), and **strictly if the decode was strict** — `JSON.decode(s, strict: true) :: Map[Decoded!]!` makes every later cast of its values strict too.
- Works for primitives, lists, maps (`Map[T]`, from an object), records, custom types, enums.
- A type with no constructor is not a decode target: a namespace (`Random!`, an import's namespace such as `Lib!`) or a schema's object type (`Dagger.Container!`) is rejected at compile time wherever a decoded value must become one — a non-null target at the top, non-null list/map elements of a non-null list/map, or a required field: `cannot decode into Random: it has no constructor`, `cannot decode Holder.inner: its type Random has no constructor to decode into`. A nullable position (`:: Random`, `[Random]!`, a nullable or defaulted field) type-checks, and decodes when the data leaves it null or out; data there still fails at runtime (`constructor for Random not found`). Use `Decoded!` for data of any shape.
- Unknown/extra fields in the input are ignored, not errors. `decode` rejects trailing data after the first value.
- `decode(data, strict: true)` (all three formats; default `false`) rejects instead, like Go yaml.v3's `KnownFields(true)`: an input key that matches no field (or constructor parameter) of the target type/record → `<path>: field <key> not found` (`@FORMAT.field(name:)` renames count, so the declared name is unknown; an `@FORMAT.ignore` field reads no key, so its name is unknown too; `let` fields count, so encode output always decodes back; a type declared or name imported in the type's body is no field, so its name is unknown unless a field is mapped to it with `@FORMAT.field(name:)` — data saved by Dang 2.6.0 or earlier may hold such keys, so decode it without `strict`; `Map[T]` accepts any key, and so does a `Decoded` value: nothing inside it is checked against a type until it is cast, though its repeated keys still are). Every unknown key in the whole value is reported in one error, one line each (an object's own keys sorted, then its fields' in declaration order; list elements by index, map entries by key); any other decode error still stops at once. It also rejects a key repeated within one JSON object or YAML mapping (non-strict keeps the last) → `<Format>.decode: invalid <Format>: <path>: line N: field <key> already set`; TOML always rejects repeats. YAML `<<` merges are not repeats. **The two paths differ on purpose:** duplicates are found while parsing, so their path is the document's (`web`, `a.b`) with a line number; unknown keys are found while materializing at the type, so their path is the typed one shared with other decode errors (a map entry reads `["web"]`). The flag stays with a `Decoded` value until it materializes.
- YAML anchors/aliases and `<<` merge keys are resolved; a mapping's own keys beat merged ones, and earlier entries of `<<: [*a, *b]` beat later ones.
- Empty input differs by format: `JSON.decode("")` errors (invalid JSON); `YAML.decode("")` is `null` (an empty YAML document), so it won't materialize into a non-null record; `TOML.decode("")` is an empty table, so it fills declared defaults.

### Coercion during parsing
- Enum values decode from their string names (`"PASSED"` → `Status.PASSED`).
- Custom scalars decode from their string forms.
- **Which scalars accept non-string JSON** depends on who owns them. A scalar from an imported GraphQL **schema** (without a Dang body) accepts any JSON value and holds it as JSON text — decoding `{"a": [1]}` into a field typed with a schema's scalar works. **Dang-owned** scalars — `JSON`, `YAML`, `TOML`, `Path`, `Regexp`, and any `scalar` you declare — materialize **only from a string**: decoding a number into `scalar Foo` raises `expected string for scalar Foo, got number` (so a `JSON!` field decodes from a string holding JSON text, not from nested data). Model such a value as a record/`Map` of concrete types, as `Decoded`, or keep the raw text in a `String!`.
- Record/object fields fall back to declared defaults when absent (or explicitly `null` for a field with a default that isn't written as nullable, `x: a = held` included, except `Decoded!`, or an `a` that is one, which holds null data as it is); nullable fields absent from input decode to `null`.

### Scalars named `JSON`
- A `scalar JSON` you declare is an ordinary scalar that shadows the builtin in its module — type and value, so `JSON.encode`/`JSON.decode` and the `@JSON.field`/`@JSON.ignore` directives are then not found there (the error says the declaration shadows the builtin).
- A schema's `scalar JSON` (e.g. `Dagger.JSON`) is a plain schema scalar: servers disagree on its wire form, so its values stay as the server sends them (a string is held bare). Unqualified, `JSON` always names the builtin, as a type and as a value, since an import's unqualified names never override an import's namespace: with Dagger imported, `fnArgs: JSON!` is the builtin scalar. Convert with a cast either way: `j :: Dagger.JSON!`, `d :: JSON!` (validated), or hand data over as text: `JSON.encode(d) :: Dagger.JSON!`. A cast carries text: a schema scalar's value the server sent as data becomes its JSON text in `JSON!` (or any Dang-owned scalar), and a schema scalar cast from text is sent to the server as a string, whatever wire form the server's scalar takes. A server that sends its scalar as raw JSON on the wire has a string value held bare (`"plain"`, not `"\"plain\""`), so casting that value to `JSON!` fails validation while a number or object works; for such a server, encode the value instead: `JSON.encode(x) :: JSON!`.

### Serialization
- `JSON.encode(value) -> String!`, `YAML.encode(value)`, `TOML.encode(value)`. `JSON.encode` and `YAML.encode` keep keys in **declaration order** (below); `TOML.encode` emits them in **alphabetical** order. `TOML.encode` requires a table (record) at the top level and drops null fields (TOML has no null); JSON/YAML keep them. An object is encoded as its fields, `let` ones included: not its methods, nor the types declared and names imported in its type's body.
- `JSON.encode(value, indent: String! = "", escapeHTML: Boolean! = true, sortKeys: Boolean! = false)` — like Go's `json.Marshal` of structs: compact, `<`, `>`, `&` escaped as `\u003c`/`\u003e`/`\u0026`, a `type`'s fields in declaration order, a record's in the order it was built (a literal's as written — an annotation listing them differently doesn't reorder it — a selection's as selected, a decoded record's as its type lists them), a map's in insertion order, and `Decoded` data's keys sorted. `indent: "  "` pretty-prints one copy per nesting level (`json.MarshalIndent(v, "", indent)`; spaces/tabs only); `escapeHTML: false` writes `<>&` bare; `sortKeys: true` sorts the keys of **every** object, maps included. No trailing newline either way.
- `YAML.encode(value, sortKeys: Boolean! = false)` — same order as `JSON.encode` (declaration / as-built / insertion; `Decoded` data sorted), 4-space indent, `"<<"` keys quoted so they don't read back as merges; `sortKeys: true` sorts every mapping, as yaml.Marshal sorts keys (runs of digits compare as numbers, so `item2` before `item10`; `Decoded` data is sorted that way too), where `JSON.encode` sorts by bytes. `TOML.encode(value)` always sorts keys (and puts tables after plain keys, as TOML requires).
- `toString(value)` is not JSON: it renders Dang literals (see top-level builtins); encode with `JSON.encode`.

### Errors (all recoverable with `rescue`)
- invalid input → `<Format>.decode: invalid <Format>: ...` (e.g. `JSON.decode: invalid JSON: ...`, `YAML.decode: invalid YAML: ...`)
- missing required field → `<path>: missing required field`
- wrong type for field → raises
- invalid enum value → `<path>: invalid enum value "X" for <Enum>`
- with `strict: true`: unknown keys → one `<typed path>: field <key> not found` line per key, all in one error; repeated key → `<Format>.decode: invalid <Format>: <document path>: line N: field <key> already set`

## Builtin imports
`JSON`, `YAML`, `TOML`, `GraphQL`, `Random` and `UUID` are imports Dang provides every module automatically, below the module's own scope:
- **Qualified only**: `JSON.encode(x)`, `Random.int(min: 0, max: 6)`; there is no bare `encode`/`decode`/`int`.
- **Shadowable**: a declaration of the same name in the module shadows the builtin import there — `type JSON { … }`/`scalar JSON` as both type and value, `let Random = 3` as a value only (`Random!` as a type, `@JSON.field` directives, and a type's statics such as `JSON.encode` still reach the builtin).
- **Replaceable**: an import of the same name (`[imports.YAML]` + `import YAML`, or an auto-import named `YAML`) replaces the builtin import in the file importing it, as a type and as a value; other files still get the builtin.
- **Never overridden by an import**: an unqualified name of an explicit import (Dagger's `scalar JSON`, a module's `pub YAML`) never replaces one, as a type or as a value; reach the import's own qualified (`Dagger.JSON`, `Lib.YAML`).
- **Private to the module**: an import's namespace never re-exports them; `Test.YAML` and `Lib.YAML` are errors unless the schema or module itself defines a `YAML`.

## `Random` module
- `Random.int(min: Int!, max: Int!) -> Int!` — `min` inclusive, `max` exclusive (errors if `min >= max`)
- `Random.float -> Float!` — `[0.0, 1.0)`
- `Random.string -> String!` — cryptographically random base32, ≥128 bits entropy

## `UUID` module
- `UUID.v4 -> String!` — random UUID v4
- `UUID.v7 -> String!` — time-ordered UUID v7

## `GraphQL` module
GraphQL queries and mutations as data (see reference/graphql.md, "Query blocks" and "Mutation blocks").
- `GraphQL.Query[+t]` — a query of one GraphQL import, as data: `api`, `document`, `variables` (JSON), `request` (the JSON a host sends), `decode(response: String!): t` (raises a `GraphQLError` for an error in the response). A block whose value is declared one is a **query block**.
- `GraphQL.Mutation[+t]` — a mutation of one GraphQL import, as data, with the same members. A block whose value is declared one is a **mutation block**. A **different type** from `Query` on purpose: a query may be sent again (refetched, cached), a mutation is sent once by whoever performs it, so nothing that takes one accepts the other (`cannot use GraphQL.Mutation[…]! as GraphQL.Query[…]!: a mutation is not a query, …`).
- `GraphQL.query { … } -> GraphQL.Query[t]!` — the Query its query block describes: `GraphQL.query { Test.{{ users.{{name}} }} }`.
- `GraphQL.mutation { … } -> GraphQL.Mutation[t]!` — the Mutation its mutation block describes: `GraphQL.mutation { Mutation.deleteUser(id: x) }`, `GraphQL.mutation { Test.Mutation.createUser(input: i).{{id}} }`. Nothing is sent.
- `GraphQL.run(q: GraphQL.Query[t]!) -> t` — sends the query `q` from the interpreter, every root field in one request, and returns its data. A `Mutation` is refused (`… a mutation is sent once, by GraphQL.send or a host`).
- `GraphQL.send(m: GraphQL.Mutation[t]!) -> t` — sends the mutation `m` the same way. **One request per call**: sending a `Mutation` twice mutates twice. A `Query` is refused (`… a query is fetched, by GraphQL.run or a host`). No type is both a `Query` and a `Mutation`: a helper over one never takes the other.
- `run` and `send` are unavailable on the web target (`target = "web"`, and anything compiled to JS), where a host sends them: a web app fetches a query with Web's `fetch`/`query` and sends a mutation with Web's `send`/`mutate` (graphql.md "The web target").

## Error types
- `Error` — interface with `message: String!`
- `BasicError` — concrete type behind `raise "msg"`, and nothing else; implements `Error`
- `AssertionError` — a failed `assert` block (`message` carries the offending expression and sub-values)
- `RuntimeError` — interpreter faults: division by zero, failed non-null assertions/casts, invalid enum values
- `GraphQLError` — a GraphQL response reporting errors; adds `path: [String!]!` (failing field) and `extensions: String!` (extensions object as JSON text, `"{}"` when absent)
- `JSError` — from `import JS` (a std module, graphql.md "Standard modules"), not built in: a `@js` binding's JavaScript threw, or returned something its declared type rejects (graphql.md "JS bindings"): `.message`, and `.name`, the JS error's (`TypeError`, `RangeError`, …; `Error` for a thrown non-Error). A binding's Dang fallback can raise the same: `raise JSError(message: "bad date", name: "RangeError")`.
