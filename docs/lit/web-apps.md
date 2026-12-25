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

Where the JS backend stops as it runs:

- an Int past 2^53, which JS numbers can't hold exactly, whether computed or
  decoded from JSON or a GraphQL response
- arithmetic or display that depends on whether a `[a: Numeric]` value is an
  Int or a Float, in a generic function called through a function value or
  an interface (called directly, it's told which)
- displaying a number whose type is a type variable's where JS can't tell
  what that stands for: in a generic function called through a function
  value or an interface (`toString` and `print` taken as function values,
  `&toString`, among them), in a generic type's own code, or of a generic
  type's instance made where its type wasn't known (decoded, or made by a
  local type). Elsewhere a value displays by its static type, so a Float
  shows its `.0` (`[[1.0], [2.0]]`) however deep it is in lists, maps,
  records and objects, and through a generic function called directly or a
  generic type's instance (`Box(1.0)`), wherever that goes
- a `case` whose operand or arms may be two types whose values are all
  strings in JS, such as `String!` and `ID!`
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
JS, and `TestJSConformance` fails on one that gives another answer, or that
the file doesn't list. The ones that don't compile to JS, or that query the
test GraphQL server, aren't run. `hack/js-conformance` regenerates the file.

**Known exceptions**, not yet fixed, are JS numbers and lists knowing less
than the interpreter's values:

- a list or map a builtin made (`filter`, `map`, `with`, decoding, …) or a
  generic function built, and a record, match a `case` pattern by what they
  hold, not by the types the interpreter records for them
- an integral Float matches `Int!` in a `case`
- a regexp's `\p{…}` classes and case-insensitive matching follow the
  Unicode version of the JS engine, which may be newer than Go's: code
  points and case pairs added since match only in JS
