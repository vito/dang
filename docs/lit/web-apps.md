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

A component fetches GraphQL with Live's `query`, whose block is a query block
(see [#query-blocks]): it describes the query, and `query` makes a command of
it, which the host sends, every root field in one request, answering with the
response. `.map` makes the message of the
data, `.rescuing` of an error, and `.andThen` sends another query with what
the first brought:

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

A component's `update` and `view` are `@nonblocking` (see [#blocking]): its
host runs them, maybe in a browser, and they may not wait on the world. A
query run outside a query block waits for its answer, so it is an error there
when the app is checked (`dang check`, the editor, and either way of serving
it), with the functions it goes through, in this module or a library it
imports: `` `App.update` is @nonblocking (Component), but it blocks here: it
calls `loadName`, which reads `name` from GraphQL (lib.dang:3); put it in a
query block and compute with the data in .map ``. So is `Time.sleep`, whose
hint is Live's `after(ms, msg)`, a command the host answers once `ms` have
passed. Building a chain, named fragments, the types they name and the data
itself go anywhere; the rest of the program, like any script or Dagger module,
queries wherever it likes, interpreted. Compiled to JS (the default for `dang
serve`), nothing may block at all, reachable from a component or not.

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
