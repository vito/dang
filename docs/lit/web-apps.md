\use-plugin{dang}

# Web apps {#web-apps}

> Meta: how to run a web app, not how to write one; the HTML and Web
> modules have their own docs in their source. Keep to the two commands, the
> two modes, and what each needs to be deployed.

A *web app* is a directory module whose components update and view
themselves Elm-style, with the standard modules `HTML` and `Web` (see
[#std-modules]; they need no `dang.toml`), and which defines `app`: the
runtime to serve, made by Web's `start`.

```dang
import HTML
import Web

type Increment {}
type Decrement {}
union Msg = Increment | Decrement

type Counter implements Component[Msg!] {
  count: Int! = 0

  update(msg: Msg!): Counter! {
    case (msg) {
      i: Increment! => { count += 1 }
      d: Decrement! => { count -= 1 }
    }
    self
  }

  view: View[Msg!]! {
    div(class: "counter") {[
      button("−", onClick: Decrement),
      span("${count}"),
      button("+", onClick: Increment),
    ]}
  }
}

let app = start(Counter)
```

More complete ones live in the repository: a todo list, counters, a clock, a
search over GraphQL ([`demos/web`][web-demos]).

[web-demos]: https://github.com/vito/dang/tree/main/demos/web

## Serving: `dang serve`

```sh
$ dang serve demos/web/todo
2026/12/03 18:54:28 compiled demos/web/todo to 134415 bytes of JS in 708ms
2026/12/03 18:54:28 serving demos/web/todo on http://localhost:8080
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

`app` must be a `Runtime` of the Web module, which `start` makes: `dang serve`,
with or without `--server`, and `dang build --target web` check its type with
the rest of the module, and refuse any other before anything is served or
written. `dang build --target js` compiles any module.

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

## The order things happen in {#web-order}

In both modes, a runtime takes one message at a time: a visitor's event, or the
answer to a command.

- **Commands go in the order they were emitted, all of an update's before the
  next message.** An answer the browser has at once (`loadItem`'s, `now`'s)
  waits behind the rest of its batch, and answers are dispatched in the order
  of their commands. So an update that emits a `loadItem` and then a `saveItem`
  has saved by the time it hears what was loaded.
- **A query or a timer holds nothing up.** Events that come while a request is
  on its way are handled, and shown, as they come. The answer is dispatched
  when it arrives, to the component as it is by then: check that it is still
  wanted, if a newer request may have replaced it. With `--server`, a page has
  at most four queries on their way at once, and later ones wait their turn. The
  few connections a browser opens to one server (six, over HTTP/1.1) are shared
  by its tabs, so slow queries in several tabs can hold up their events.
- **An event goes to the view it was fired from,** even if others have followed,
  and never to another's handler. That holds for an event showing a view sets
  off, too: a field the visitor was editing may change as it is taken away, and
  its own `onChange` hears of it. With `--server`, the server keeps the view the
  page shows, any other it has an event from, and the one it last sent, so events
  that outrun the connection are all handled, however many. Otherwise a runtime
  remembers the last 16 views, and ignores an event from further back. In the
  browser that takes more than 16 answers handled ahead of an event, as when an
  update emits 17 `loadItem`s and then a `focus` that takes the visitor out of a
  field they changed.
- **An import is sent a request once.** If its response is lost, or takes more
  than two minutes, its command is answered with an error, for `rescuing` to
  handle: whether the import ran it isn't known.
- **With `--server`, a page outlasts a cut connection.** It posts again what got
  no reply, until it gets one, and the server handles each event, answer and
  query once however often it is posted. Events meanwhile wait in the page, in
  order, and are handled once it is back. They are lost with the page, if it is
  closed or reloaded first, and with its session, if the server has forgotten it
  or restarted.
- **With `--server`, one event or answer is at most 40 MiB as sent,** which has
  room for all a browser stores for a site (about 5 million characters), in one
  `loadItem`. A larger one, from a field say, is refused, and the error goes to
  the browser's console.
- **An error handling a message drops that message.** The component stays as it
  was, the error goes to the browser's console, and the next message is
  handled.

## GraphQL from the browser {#web-graphql}

An app queries GraphQL with Web's commands: `fetch(q)` makes a command of a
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
$ dang serve demos/web/search
```

On the server (`--server`), queries are sent from where the runtime is, with
no proxy: the client asks the server to perform each query command, by its
id.

In both modes, only the host sends an app's GraphQL. Code that would send some
itself, as `Test.users.{{name}}` outside a query block or `GraphQL.run(q)` does,
is refused as the app loads: anywhere in the app, and in what it uses of the
modules it imports.

### Modules that query {#web-graphql-modules}

A module the app imports may hold query blocks of its own, checked against the
schema its own `dang.toml` names. In a web app, the app's host sends them, to the
endpoint the *app's* `dang.toml` configures for that import: credentials are the
app's to give, never a library's. So the app declares every GraphQL import that
its modules use, or `dang serve` refuses it as it loads, in both modes:

```
Users queries Test, which app/dang.toml doesn't declare: add [imports.Test] with the endpoint to use
```

Any query or mutation block written in a module counts, whether or not the app
calls the function it is in. An import with none needs no endpoint. Imports are
matched by name: if two modules each import an API they call `Test`, both are
sent to the app's `Test`, even if they meant different ones, so give those
different names.

## Static sites: `dang build --target web`

An app that queries no GraphQL needs no server at all:

```sh
$ dang build --target web demos/web/todo -o site
$ ls site
app.js  client.js  index.html  style.css
```

`index.html` loads the others by relative paths, so any static file server
can serve the directory, from any path. The build is a production one unless
`--dev` is given. An app that can send GraphQL, a query or a mutation, itself
or through a module it imports, is refused, since its requests need
`dang serve`'s proxy. A GraphQL import that nothing queries is fine, and so is
a module's query that the app never reaches: it isn't in the site.

## The JS backend's contract {#js-contract}

`dang serve` and `dang build` compile a module to JS; `dang` and
`dang serve --server` run it in the interpreter. The two keep to one rule:
**compiled to JS, a program gives the interpreter's answer, or fails
loudly.** It fails at build time, refused by the JS backend, or as it runs,
stopping with an error that names the JS backend. No `rescue` catches that
error: a rescue's answer would be another answer. A program that gives
another answer in JS, without failing, is a bug in the JS backend.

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
