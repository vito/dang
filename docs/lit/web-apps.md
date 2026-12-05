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

## GraphQL from the browser {#web-graphql}

A live app fetches GraphQL with Live's `query`, whose block is a query block
(see [#query-blocks]): it describes the query, and `query` makes a command of
it, which the host sends, every root field in one request, answering with the
response. `.map` makes the message of the data, `.rescuing` of an error, and
`.andThen` sends another query with what the first brought:

```dang
import Live
import Test

fragment Greeting on Query {{ me: primaryUser.{{ name }} }}

type Greeted {
  text: String!
}

let greet: Cmd[Greeted!]! {
  query { Test.{{ ...Greeting }} }.map { r => Greeted(r.me.name) }
}
```

Reuse a query's fields with a named fragment on the import's `Query` type,
as `Greeting` above: spread it in any query block, and name its data's type
by it (`greet(g: Greeting!)`).

An app compiled to JS sends its queries through the server: the page posts a
query's request to `/graphql/<Import>`, and the server sends it on with the
endpoint and credentials the app's [#dang.toml] configures, which the browser
never sees. The proxy reaches the app's own imports (those its `dang.toml`
declares), takes only the queries the app's query blocks make (their
documents are fixed when the app is compiled, their arguments variables), and
answers pages of its own origin only. Like any server holding credentials, it
still runs those queries, with whatever arguments, for anything that reaches
its port: mind who can reach it before listening beyond `localhost`.

```sh
$ GITHUB_TOKEN=$(gh auth token) dang serve demos/ghdash
```

On the server (`--server`), queries are sent from where the runtime is, with
no proxy.

### What an app can't run {#web-waiting}

Anywhere else, a GraphQL read sends a request and waits for the response,
and a live app's code can't wait: compiled to JS it runs in the page, and on
the server one event at a time. So a module that defines `live` may not reach
a read outside a query block (a leaf, a `.{{ }}` selection, a chain off a
root field, a mutation), nor `GraphQL.run`, in its own code or in a module it
imports. That is a type error, the same one from everything that checks the
module: running the directory (`dang <dir>`), serving it either way, `dang
build --target js` and `--target web`, and the editor. It is reported at the
app's end of the way to the read, which it spells out:

```
Error: this reaches GraphQL outside a query block (`App.update` → `Users.listUsers` (users/users.dang:4) → reads `users.{{…}}`), but this module's `live` is compiled to JS, or run by a host, where code can't wait for a response: fetch it in a query block (query { ... }) and compute with the data in .map, or, for a library shared with scripts, have the library return the query (GraphQL.query { ... }), which this module sends with Live's fetch and a script with GraphQL.run
  --> app/main.dang:9:13
     |
   8 |   update(msg: String!): App! {
   9 |     names = Users.listUsers
                   ^^^^^^^^^^^^^^^
```

- what makes a module a live app is defining `live`, not importing `Live`: a script imports `Live` to build a command or to test a component, and reads GraphQL where it likes
- all of the module's own code is checked, in every file of its directory, whatever `live` gets to: all of it is compiled to JS. A read there is reported where it is: `GraphQL outside a query block: … put this in a query block (query { ... }) …`
- of the modules it imports, what its code can reach is checked: a function it calls (itself or through a method, a block, a function reference, a stored callback, or an interface, whose every implementation counts), a top-level declaration it reads, all of a type it uses (calls a method of, constructs, reads a static of, matches against, casts decoded data to), and a module's top-level statements, which run when it is imported (with them, all of that module is compiled). A library's other functions are left alone, so one library can serve apps and scripts
- a function bound to JavaScript with `@js` is what its JavaScript does: its body, the interpreter's fallback, isn't compiled, nor checked
- named fragments, the types they name and the data itself go anywhere
- the `YAML` and `TOML` namespaces' functions (`YAML.decode`, `TOML.encode`, …), which the JS backend lacks, are reported the same way
- anything else the JS backend can't compile is its own to report, when the app is compiled, as is a read in a program that defines no `live`: `GraphQL outside a query block: code compiled to JS can't wait for a response, …`

### A library for apps and scripts {#query-library}

A library that scripts and apps share exports its queries as data, a
`GraphQL.Query` each (see [#query-blocks]), instead of (or beside) functions
that read. A top-level one takes its type from its block; a function's return
type names the data, with a named fragment (or a record type,
`GraphQL.Query[{{name: String!}}]!`):

```dang
# users/users.dang
import Test

fragment Person on User {{ name }}

pub everyone = GraphQL.query { users.{{ ...Person }} }

pub userQuery(id: ID!): GraphQL.Query[Person]! {
  GraphQL.query { user(id: id).{{ ...Person }} }
}
```

An app sends one with Live's `fetch`, which makes a command of a query as
`query` does of a block, and a script with `GraphQL.run`, which waits for the
data:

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
