\use-plugin{dang}

# Web apps {#web-apps}

> Meta: how a module runs in the browser. Keep to the command and the JS
> backend's contract.

`dang build --target js` compiles a type-checked module, and the native Dang
modules it imports, to a single JavaScript file, which assigns the module's
public declarations to a global (`Dang` by default). The JS backend is
experimental: constructs it can't compile yet are reported, and with
`--allow-unsupported` compiled to raise when reached.

## The JS backend's contract {#js-contract}

`dang build` compiles a module to JS; `dang` runs it in the interpreter. The
two keep to one rule: **compiled to JS, a program gives the interpreter's
answer, or fails loudly.** It fails at build time, refused by the JS
backend, or as it runs, stopping with an error that names the JS backend.
No `rescue` catches that error: a rescue's answer would be another answer. A
program that gives another answer in JS, without failing, is a bug in the JS
backend.

What it refuses to build, among what it can't compile yet:

- a GraphQL request the program would send itself: a selection outside a query
  or mutation block, `GraphQL.run` and `GraphQL.send`. The host sends what the
  blocks describe, and has it decode the response
- a `case` or `rescue` pattern whose values JS can't tell from others that may
  reach it: `Int!` where a `Float!` may come too, both numbers in JS; `String!`,
  `ID!` or a custom scalar where another of them may; and one that takes only
  some instances of a generic type, such as `Box[Cat!]!` where a `Box[Animal!]!`
  may come, or `Failure[Int!]!` in a `rescue`, as an object's type arguments
  aren't there to check. Lists, maps and records are told apart by their types,
  as in the interpreter
- a GraphQL import in a block or a type's body, and an assignment through an
  import (`Util.count = 5`)
- a `@js` binding that emits: JavaScript has no way to
- YAML's and TOML's encoding and decoding, an Int literal past 2^53, and a
  member named `__proto__`

Where it stops as it runs:

- an Int past 2^53, which JS numbers can't hold exactly, whether computed,
  read by `toInt` or decoded from JSON or a GraphQL response
- recursion deeper than the JS engine's stack, which may hold fewer calls than
  the 10,000 the interpreter allows: a few thousand, through a block such as
  `map`'s. The JS backend's error is for code that runs as the program loads:
  in an exported function the host calls, one nothing in the program catches
  may reach the host as the engine's own, such as `RangeError: Maximum call
  stack size exceeded`
- comparing a GraphQL scalar whose value came as something other than a string,
  such as the number `42`, with the string `"42"`, inside a list or record or as
  a value of a union, where nothing says whether that is the scalar's or a
  String
- encoding a type's statics that hold themselves through an ordinary object, as
  `self { let boxed = Box(self) }` does, where the error the interpreter raises
  may name either. Through lists, maps and records alone, it is that error
- displaying a whole number whose type says it may be an Int or a Float, as in
  `toString(if (x) { 2 } else { 2.0 })`, or in a list that may be of either. In
  a generic function, so does one beside a value whose type the call leaves
  open: `if (x == null) { 0 } else { x }`, called with a bare `null`. Elsewhere
  a Float shows its `.0` wherever it goes
- a regexp JS can't match as RE2 does: case-insensitivity that changes after
  the pattern's start (`a(?i)b`); `\b`, or a negated class of letters inside
  brackets, case-insensitively; a repetition of what can match empty
  (`(|a)*`); a repeated group with a capture some repetitions skip
  (`(?:(a)|b)*`); or anything JS rejects. Otherwise a pattern is translated
  to JS's syntax as RE2 reads it (`\s`, `.`, `(?m)`, `(?U)`, `\p{Greek}`,
  POSIX classes, `\Q…\E`); one RE2 rejects raises the error the interpreter
  does; and matches, replacements (`$1x` names group `1x`), splits and empty
  matches follow Go's rules

Where a GraphQL response breaks the schema the code was checked against in
one of these ways, both decode it the same way. A schema grows, so what it
adds is taken; a null where it promised none is the server breaking its word,
so it raises:

- a union or interface member no inline fragment is on (a reviewer kind
  GitHub added, say) is a value no type pattern matches, which `case … else`
  takes; a `case` without an `else` raises `no case matched`
- an enum value the schema lacks is a value of the enum all the same, equal
  to none of the others, and ordered after them
- a null, or a field left out, where the schema allows none raises an error
  naming where it is: `users[1].name: null is not allowed for String!`; so
  does a value of the wrong kind, such as a string where an Int is due
  (`count: expected int, got string`), a value that isn't a list where the
  schema says one is, or a list where it says an object is
  (`user: expected object, got array`). Down a chain like `maybe.best.title`,
  a nullable field answering null makes the data null, and one answering
  anything else but an object raises.

The tests hold the backend to this: `tests/js_conformance.txt` lists every
`tests/test_*.dang` and `tests/test_*` directory module with how it runs in
JS, and `TestJSConformance` fails on one that gives another answer, on one the
build no longer refuses, or refuses for another reason, and on one the file
doesn't list. `hack/js-conformance` regenerates the file.

**One known exception**: what depends on Unicode's tables follows the version
the JS engine has, which may be newer than Go's. Code points and case pairs added
since match a regexp's `\p{…}` classes and case-insensitive letters, change with
`toUpper` and `toLower`, and show unescaped inside a list or record, only in JS.
