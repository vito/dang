\use-plugin{dang}

# Web apps {#web-apps}

> Meta: how to run a live app, not how to write one: the HTML and Live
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
search over GraphQL ([`demos/live`][live-demos]), and a GitHub dashboard
([`demos/ghdash`][ghdash]).

[live-demos]: https://github.com/vito/dang/tree/main/demos/live
[ghdash]: https://github.com/vito/dang/tree/main/demos/ghdash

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
  dashboard share their queries)

## The web target {#web-target}

A module that queries GraphQL from the web says so in its [#dang.toml]:

```toml
dang = "2.5"
target = "web"

[imports.GitHub]
schema = "github.graphqls"
endpoint = "https://api.github.com/graphql"
```

The target decides what GraphQL means in the module. A script, which
declares none, reads GraphQL as it runs: each read sends a request and waits
for it. Nothing in a browser can wait, so **on the web target a GraphQL
expression describes a query instead** (see [#graphql-on-the-web-target]),
which the app's host sends.

- the target is declared, never guessed: what a module imports or names
  (`Live`, `live`) decides nothing. A script may import `Live` to build a
  command or test a component, and keeps reading GraphQL where it likes
- `target` goes at the top level of `dang.toml`, above its first table: TOML
  reads a key below `[imports.GitHub]` as that import's, which Dang refuses
- a build has one target, its **root module's**: the one being run, served,
  built or opened in the editor. The modules it imports are checked for that
  target too, whatever their own `dang.toml` says (see [#query-library])
- everything a `dang.toml` declaring the web target governs is checked for
  it: a script in a directory under it, and the REPL started there, describe
  queries too, and can't send one. Keep the scripts that read GraphQL in a
  directory with a `dang.toml` of their own
- `dang <dir>` and the editor read the target from `dang.toml`. `dang serve`
  (either mode) and `dang build --target js|web` always build for the web, so
  an app that imports no GraphQL needs no `dang.toml` for it; one that does
  import GraphQL must declare the target, or those commands refuse it,
  saying so: otherwise the editor and `dang <dir>` would check the same code
  differently

```
Error: GitHub is a GraphQL import in a build for the web target (dang serve, dang build), which app/dang.toml doesn't declare: add `target = "web"` at its top level, so that `dang` and the editor check this GraphQL the way it is served
  --> app/main.dang:3:1
```

## GraphQL on the web target {#graphql-on-the-web-target}

On the web target a GraphQL expression is a **query block without the block**
(see [#query-blocks]): its type is `GraphQL.Query[T]`, `T` the data it
selects, and nothing is sent where it is evaluated. Live's `fetch` makes a
command of a query, which the host sends, every root field in one request,
answering with the response; `.map` makes the message of the data,
`.rescuing` of an error, and `.andThen` sends another query with what the
first brought:

```dang
import Live
import Test

fragment Greeting on Query {{ me: primaryUser.{{ name }} }}

type Greeted {
  text: String!
}

let greeting = Test.{{ ...Greeting }}   # GraphQL.Query[Greeting]!: nothing sent

let greet: Cmd[Greeted!]! {
  fetch(greeting).map { r => Greeted(r.me.name) }
}

# The same, with the block written: Live's query fetches what its block describes.
let greetAgain: Cmd[Greeted!]! {
  query { Test.{{ ...Greeting }} }.map { r => Greeted(r.me.name) }
}
```

The two are one `Query`: the same type, document and variables, in the
interpreter (`dang serve --server`) and compiled to JS alike.

The expression is the whole of it: from a root field of the import (by its
name, or off the import), through every field selected and called after it,
to the `.{{ }}` selection or the leaf that ends it. Its arguments are the
query's variables, evaluated where it is written.

```dang
users.{{ name }}                      # one query, of names
user(id: id).manager.{{ name }}       # one query, id its variable
Test.{{ all: users.{{ name }}, info: serverInfo.{{ version }} }}   # one query, two root fields
serverInfo.version                    # one query, of a String
users.{{ name }}.length               # the selection is the query: .length is selected on it
```

Using a query as its data is an ordinary type error, where it is used, with a
hint. It is the same error from everything that checks the module: `dang
<dir>`, the editor, `dang serve` in either mode, and `dang build`.

```
Error: field "map" not found in GraphQL.Query[[{name: String!}!]!]
  --> app/main.dang:10:13
     |
  10 |     names = users.{{name}}.map { u => u.name }
                   ^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^
     |
     = hint: on the web target this is a query, not its data: nothing is sent until a host fetches it, e.g. `emit fetch(...).map { data => ... }`
```

- a `GraphQL.Query` is a value like any other: bind it, return it from a function (`GraphQL.Query[Greeting]!`), keep it in a field, pass it to `fetch`
- an expression inside a query block is the block's, not a query of its own
- named fragments, the types they name and the data itself go anywhere; reuse a query's fields with a fragment on the import's `Query` type, as `Greeting` above, and name its data's type by it (`greet(g: Greeting!)`)
- interpolating a GraphQL expression (`"${serverInfo.version}"`) is an error too: a query has no text worth showing. So is testing a query for null (`user(id: id).{{ name }} != null`): it is the query, which never is, so test the data where it is fetched

### What can't be a query {#web-refused}

What a query block refuses, an expression is refused for, in terms of the
expression:

- **a GraphQL object can't be held**: `let u = user(id: id)`, a null check or a `case` on one, an object passed to a function. A query selects data: `on the web target a GraphQL object can't be held: select its fields, user(id: id).{{ ... }}`. A function taking one (`f(u: User!)`) can't select from it either: a query starts at a root field, and selects its data in the same expression
- **list methods on a list of GraphQL objects** (`users.map { … }`, `users.length`): select the elements' fields, and compute with the data where the query is fetched (`.map`)
- **an argument that queries** (`user(id: viewer.id).{{ name }}`): an argument is evaluated where the query is made, so fetch what it needs first and chain the query on it with `andThen`
- **`GraphQL.run`**, which sends a query and waits: `GraphQL.run is unavailable on the web target … Emit it with Live's fetch`
- **mutations**: a web app can't run a mutation yet
- an ID that Dang reads as an object (`@expectedType`), and a fragment selecting no fields (`... on User`), which is an object too

### A library for apps and scripts {#query-library}

A library a web app imports is checked for the web target, like the app:
all of it, used or not. A function of the library's that reads GraphQL and
computes with it, as a script's does, is a type error in the library there,
and the report says why it is checked so:

```
Error: `Users` (imported at app/main.dang:4) is checked for the web target: field "map" not found in GraphQL.Query[[{name: String!}!]!]
  --> users/users.dang:4:3
     |
   4 |   users.{{name}}.map { u => u.name }
         ^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^
     |
     = hint: on the web target this is a query, not its data: nothing is sent until a host fetches it, e.g. `emit fetch(...).map { data => ... }`
```

The other way round is said too: a library declaring the web target itself,
imported by a script, is checked as part of the script's build, where its
GraphQL runs (`` `Users` (imported at …) declares the web target, but is
checked for this build, which isn't for it: … ``).

A library for both exports its queries as data, in query blocks written out
(`GraphQL.query { … }`), which mean the same under every target. A top-level
one takes its type from its block; a function's return type names the data,
with a named fragment (or a record type, `GraphQL.Query[{{name:
String!}}]!`):

```dang
# users/users.dang
import Test

fragment Person on User {{ name }}

pub everyone = GraphQL.query { users.{{ ...Person }} }

pub userQuery(id: ID!): GraphQL.Query[Person]! {
  GraphQL.query { user(id: id).{{ ...Person }} }
}
```

An app sends one with Live's `fetch`, and a script with `GraphQL.run`, which
waits for the data:

```dang
# in an app's update
emit fetch(Users.userQuery(id)).map { u => Loaded(u!.name) }

# in a script
print(GraphQL.run(Users.everyone).map { u => u.name })
```

The host sends an app's queries with the app's own imports, whichever module
wrote them: the app's `dang.toml` declares the library's GraphQL import too,
under the same name, with the endpoint and credentials to use. A script's
`GraphQL.run` sends a query with the import of the module that wrote it.

### Who sends the queries {#web-graphql}

An app compiled to JS sends its queries through the server: the page posts a
query's request to `/graphql/<Import>`, and the server sends it on with the
endpoint and credentials the app's [#dang.toml] configures, which the browser
never sees. The proxy reaches the app's own imports (those its `dang.toml`
declares), takes only the queries the app describes, in query blocks or as
expressions (their documents are fixed when the app is compiled, their
arguments variables), and answers pages of its own origin only. Like any
server holding credentials, it still runs those queries, with whatever
arguments, for anything that reaches its port: mind who can reach it before
listening beyond `localhost`.

```sh
$ GITHUB_TOKEN=$(gh auth token) dang serve demos/ghdash
```

On the server (`--server`), queries are sent from where the runtime is, with
no proxy: the client asks the server to perform each query command, and no
code of the app's ever sends one itself.

## Static sites: `dang build --target web`

An app that queries no GraphQL needs no server at all:

```sh
$ dang build --target web demos/live/todo -o site
$ ls site
app.js  client.js  index.html  style.css
```

`index.html` loads the others by relative paths, so any static file server
can serve the directory, from any path. The build is a production one unless
`--dev` is given. An app querying GraphQL, itself or through a module it
imports, is refused, since its queries need `dang serve`'s proxy.
