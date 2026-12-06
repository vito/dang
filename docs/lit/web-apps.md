\use-plugin{dang}

# Web apps {#web-apps}

> Meta: how to run a live app, not how to write one; the HTML and Live
> modules have their own docs in their source. Keep to the two commands, the
> two modes, and what each needs to be deployed.

A *live app* is a directory module whose components update and view
themselves Elm-style, with the standard modules `HTML` and `Live` (see
[#std-modules]; they need no `dang.toml`), and which defines `live`: the
runtime to serve, made by Live's `start`.

```dang
import HTML
import Live

type Increment {
}

type Decrement {
}

union Msg = Increment | Decrement

type Counter implements Component[Msg!] {
  count: Int! = 0

  update(msg: Msg!): Counter! {
    case (msg) {
      i: Increment! => { count += 1 }
      d: Decrement! => { count = count - 1 }
    }
    self
  }

  view: Node[Msg!]! {
    div(class: "counter") {[
      button("−", on: [onClick(Decrement)]),
      span("${count}"),
      button("+", on: [onClick(Increment)]),
    ]}
  }
}

let live = start(Counter)
```

More complete ones live in the repository: a todo list, counters, a clock, a
search over GraphQL ([`demos/live`][live-demos]).

[live-demos]: https://github.com/vito/dang/tree/main/demos/live

## Serving: `dang serve`

```sh
$ dang serve demos/live/todo
2026/12/03 18:54:28 compiled demos/live/todo to 134415 bytes of JS in 708ms
2026/12/03 18:54:28 serving demos/live/todo on http://localhost:8080
```

By default the app is compiled to JavaScript (as by `dang build --target js`)
and runs in the browser: the page loads it as `app.js`, beside `client.js`,
the script that fires the page's DOM events on it, renders its views, and
performs its commands (storage, focus, timers). An event never leaves the
page.

With `--server`, each visitor's runtime runs on the server instead,
LiveView-style: the browser posts each event, and the server answers with the
new view, which the client morphs into the page. The server keeps a runtime
per page load, forgetting one idle for an hour, and the one idle longest
beyond a thousand; a forgotten page says its session expired, and starts over
when reloaded.

The page is styled with the directory's `style.css`, if it has one, or a
default.

Flags:

- `--addr <host:port>` — address to listen on (default `localhost:8080`, only
  reachable from this machine; `:8080` listens on every interface). On a
  loopback address, the server answers only requests naming that address as
  their `Host`, refusing DNS-rebinding pages: a reverse proxy in front of it
  must send that `Host` (nginx's default), or the server listen elsewhere.
- `--server` — run each visitor's runtime on the server
- `--dev` — a development build: values handed to `@js` bindings are
  deep-frozen, so a binding mutating its input throws, and the server logs
  every event it handles. Builds are production ones by default.
- `--graphql-ttl <duration>` — how long the GraphQL proxy keeps a query's
  response, for every page asking the same (e.g. `30s`: tabs polling one
  dashboard share their queries). A mutation's response is never kept, nor
  is a mutation ever answered from what is kept

## GraphQL from the browser {#web-graphql}

An app queries GraphQL with Live's commands: `fetch(q)` makes a command of a
query block's `GraphQL.Query` (see [#query-blocks]), and `query { … }` of the
block it is given, which the host sends, answering with the response.

An app compiled to JS sends its queries through the server: the page posts a
query's request to `/graphql/<Import>`, and the server sends it on with the
endpoint and credentials the app's [#dang.toml] configures, which the browser
never sees. The proxy reaches the app's own imports (those its `dang.toml`
declares), takes only the queries the app's blocks describe (their documents
are fixed when the app is compiled, their arguments variables), and answers
pages of its own origin only. Like any server holding credentials, it still
runs those queries, with whatever arguments, for anything that reaches its
port: mind who can reach it before listening beyond `localhost`.

```sh
$ dang serve demos/live/search
```

On the server (`--server`), queries are sent from where the runtime is, with
no proxy: the client asks the server to perform each query command, by its
id, and no code of the app's ever sends one itself.

## Static sites: `dang build --target web`

An app that queries no GraphQL needs no server at all:

```sh
$ dang build --target web demos/live/todo -o site
$ ls site
app.js  client.js  index.html  style.css
```

`index.html` loads the others by relative paths, so any static file server
can serve the directory, from any path. The build is a production one unless
`--dev` is given. An app querying or mutating GraphQL, itself or through a
module it imports, is refused, since its requests need `dang serve`'s proxy.

## The JS backend's contract {#js-contract}

`dang serve` and `dang build` compile a module to JS; `dang` and
`dang serve --server` run it in the interpreter. The two keep to one rule:
**compiled to JS, a program gives the interpreter's answer, or fails
loudly.** It fails at build time, refused by the JS backend, or as it runs,
stopping with an error that names the JS backend. No `rescue` catches that
error: a rescue's answer would be another answer. A program that gives
another answer in JS, without failing, is a bug in the JS backend.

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
  (`count: expected int, got string`) or a value that isn't a list where the
  schema says one is. Down a chain like `maybe.best.title`, a nullable field
  answering null makes the data null.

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
