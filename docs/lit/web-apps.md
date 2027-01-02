\use-plugin{dang}

# Web app reference {#web-apps}

> Meta: a reference for running web apps (the two commands, the two modes, and
> what each needs to be deployed) and for the patterns apps are written in, such
> as messages. Writing one step by step is [#write-a-web-app]'s; the HTML and Web
> modules have their own docs in their source.

A *web app* is a directory module whose components update and view
themselves Elm-style, with the standard modules `HTML` and `Web` (see
[#std-modules]; they need no `dang.toml`), and which defines `app`: the
runtime to serve, made by Web's `start`. This one runs in the page, beneath
its code, once you Run it: click it, then edit the code, and the app runs
again as you type (make it count by tens, or add a reset button).

```dang-app
import HTML
import Web

union Msg {
  Increment
  Decrement
}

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

### Inputs and effects

Put `target = "web"` at the top level of the app's `dang.toml` so `dang check`,
the editor and `dang <dir>` check the directory as the hosts do. Or use
`dang check --target web <dir>`. Both modes of `dang serve` and `dang build
--target web` always check for the web. The application check applies to a
web-target directory defining `app` of Web's `Runtime` type, not to a file
script, an ordinary Dang build or just importing `Web`.

Keep the changing world outside the app. Receive data in events, command
answers and subscriptions. For instance, instead of drawing a random ID in
`update`, describe a request for one with `hostCommand` and handle its answer
in another message (see [#web-http-app]). Describe requests in Dang; perform
them in the host. The checker refuses ambient randomness, printing and
reassignment of module bindings across **all** the Dang modules in the build,
including initialization, defaults and unused functions. Split an unrelated
script helper out of an imported directory to leave it out of the build.

A synchronous `@js` function needs an explicit promise, for example
`@js(module: "./format.mjs", pure: true)`. Use this only for deterministic
functions of their arguments. It trusts the foreign implementation alone, not
the Dang fallback, arguments, callbacks or conversions. DOM, storage and
clock reads belong in separate host adapters, not formatters. This isn't a
sandbox: a false promise, side effects when loading a module, or other scripts
running on the page can invalidate these assumptions. Checking ambient inputs
alone doesn't prove that commands aren't dropped or that a captured local
can't change. Nor does it make arbitrary JavaScript replayable.

The apps in these pages run in the page itself: Dang, compiled to
WebAssembly, runs each as `dang serve --server` would (see below), and the
GraphQL server the tutorial's apps query (`Demo`) too, and `client.js`
renders it in a frame. A browser's stack is small, so here an app's calls
nest at most 100 deep, where `dang serve --server` allows 10,000: recursion
past that fails with an error, and the app runs on.

More complete apps live in the repository: a todo list, counters, a clock, a
search over GraphQL, a box measured with a library's JavaScript, a list read and
added to over HTTP, one searched and sorted by its address, steps with an address
each ([`demos/web`][web-demos]), and a GitHub dashboard ([`demos/ghdash`][ghdash]).
[#write-a-web-app] builds one step by step.

[web-demos]: https://github.com/vito/dang/tree/main/demos/web
[ghdash]: https://github.com/vito/dang/tree/main/demos/ghdash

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

`Runtime(App)` is another spelling of `start(App)`. Both derive the tree from
the component's `view`. You can inspect `app`, `tree`, `version` and `past` on
a runtime, but can't pass it a tree or replace those fields: the next runtime
comes only from `dispatch` and the events, answers and signals the host
delivers. They are computed, so printing a runtime shows `Runtime()`, and
`JSON.encode` writes its private storage, whose names may change. Select what
you want to see instead: `print(r.{{app, tree, version}})`.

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
  is a mutation ever answered from what is kept (see [#web-mutations])

## Messages {#web-messages}

A component's messages are the types of one union, declared together. These are
the todo list's ([`demos/web/todo`][todo]):

[todo]: https://github.com/vito/dang/tree/main/demos/web/todo

```dang
union Msg {
  Draft { text: String! }
  Add
  Toggle { id: Int! }
  Remove { id: Int! }
  Show { filter: Filter! }
  ClearDone
  Load
  Loaded { saved: String }
}
```

Each is an ordinary type (see [#union-bodies]): `Add` is a message as it is, and
`Toggle(3)` makes one. `update` takes them apart with a `case` that has an arm for
each. Leave one out, with no `else`, and the app doesn't check.

**An edit is a message with what was typed.** `onInput: Draft` sends it, and its arm
sets the field:

```dang
d: Draft! => { draft = d.text }
```

**A child's message goes in one of its parent's.** In
[`demos/web/counters`][counters], `At` says which counter a message is for:

[counters]: https://github.com/vito/dang/tree/main/demos/web/counters

```dang
union Msg {
  At { index: Int!; msg: CounterMsg! }
  Name { text: String! }
  AddCounter
  Start
}
```

The parent wraps a counter's messages in `At` in two places: in its view, those the
counter's view sends, and in its `update`, those the counter's commands answer with:

```dang
# in view
embedView(c) { msg => At(i, msg) }

# in update
a: At! => { counters[a.index] = child(a.index, counters[a.index]!, a.msg) }

# what update calls
let child(i: Int!, c: Counter!, msg: CounterMsg!): Counter! emits Cmd[Msg!]! {
  c.update(msg) handle {
    cmd: Cmd! => emit cmd.map { m => At(i, m) }
  }
}
```

`embedView` shows the child's own view, just as it would appear alone. It adds
no element. When the child sends a message, the block for **that occurrence in
the view on screen** wraps it. The same counter can appear twice, with different
blocks, even when the two look alike.

Use the result as a `View`: place it, render it, or map its messages again. A
`case` looking for the child's root `Element` can now take `else`, and the printed
or JSON form can differ. To customize that element, pass data to the child or
put the view in an element of your own:
`div(class: "on") {[embedView(c) { msg => At(i, msg) }]}`.

**If you write your own views**, embedding no longer calls `map`, even on a view
deep inside the child component. For example:

```dang
type Hit { n: Int! }

type Lowered implements View[Hit!] {
  render: String! { "<b>own</b>" }
  map[b](&f(msg: Hit!): b): View[b]! { button("lowered", onClick: f(Hit(1))) }
}
```

Previously, embedding a component whose view was `Lowered` showed a clickable
button. Now it shows `<b>own</b>`, just as `render` says. For the button, map
the child's view directly: `child.view.map { h => h.n }`. Mapping the result
of `embedView` still shows the bold text.

In the counters example an index will do because counters are only ever added at
the end, so each keeps its place. In a list whose items can be removed or
reordered, an answer may come once they have moved, and its index would give it
to whichever item is there by then. Send an id instead, one that stays with its
item and is never reused, and look the item up when the message comes:

```dang
# in the union, with an id in each Counter
At { id: Int!; msg: CounterMsg! }

# in update; the view and child both wrap with c.id now, not i
a: At! => {
  counters = counters.map { c => if (c.id == a.id) { child(c, a.msg) } else { c } }
}
```

If the item is gone, none matches, and the message changes nothing. Give the rows a
`key` as well (see [#web-keys]), but that only keeps the page's elements with their
items: it doesn't say where a message goes.

**What several messages have in common goes after the `case`.** The todo list
saves its todos there, if the message changed them:

```dang
update(msg: Msg!): Todos! {
  let before = todos
  case (msg) {
    l: Load! => emit loadItem("todos").attempt(onSuccess: { v => Loaded(v) }, onError: { e => Loaded(null) })
    l: Loaded! => {
      if (l.saved != null) { todos = JSON.decode(l.saved) }
      return self
    }
    d: Draft! => { draft = d.text }
    r: Remove! => { todos = todos.reject { x => x.id == r.id } }
    # …
  }
  if (todos != before) {
    emit saveItem("todos", JSON.encode(todos)).discard
  }
  self
}
```

A new message whose arm assigns `todos`, as `Remove`'s does, and doesn't return is
saved with no more code, and typing saves nothing. A `return` in an arm skips what
follows the `case`. `Loaded` returns for that reason: it changes the todos too, but
what was just loaded is stored already.

**A message is a value,** so a test can send one, compare it and print it, with no
browser:

```dang
let typed = start(Todos).dispatch(Draft("milk"))
assert { typed.sent.isEmpty }
assert { typed.dispatch(Add).sent.map { s => s.cmd.name } == ["focus", "save"] }

print(Draft("milk"))   # Draft(text: "milk")
```

The browser never sends one. It sends events, and the answers to commands, which
the view's handlers and the commands' blocks make messages of.

Some things need no message of their own:

- **A long arm** can leave its work to a method that returns the changed component,
  and return that: `r: Retry! => return look`, in `demos/web/sightings`. Don't call
  it without the `return`: `look` would still send its request, but what it changed
  would be lost. Since `return` also skips what follows the `case`, don't use it
  where a shared save should run. There, assign what changed and let the arm end, as
  the todo list's `Remove` does. A method can still do the work, by returning the new
  value: `r: Remove! => { todos = without(r.id) }`.
- **Many fields edited alike** can share one message that says which,
  `Edit { field: Field!; text: String! }`, with `Field` an enum. Where the fields do
  different things, a message for each is easier to read.
- **A part with state of its own** can be a component, whose messages the parent
  only passes on.
- **A component with one message** needs no union: it is a `Component[Increment!]`.

To take messages declared elsewhere, or that several unions share, name them,
`union Msg = Saved | Failed`.

## Tasks and commands {#web-tasks}

A `Task[a]!` describes work that can fail. Making it sends nothing. Even a
mapped task is not a command: `update` emits a `Cmd[Msg!]!`, so first decide
what the answer means. For distinct messages, give `attempt` both builders:

```dang
# fetchUser: Task[User!]!, Loaded { user: User! }, Failed { error: Error! }
emit fetchUser.attempt(onSuccess: Loaded, onError: Failed)
```

For one message with either outcome, use `emit fetchUser.result(to: GotUser)`.
The builder takes a `Result[User!]!` from Web. `Ok` holds the value (even
`Ok(null)` for a nullable result); `Err` holds the original `Error!`, including
any fields of its own. Add a request number in the block to guard both outcomes
and clear the spinner in one place:

```dang
# in Msg: GotUser { id: Int!; outcome: Result[User!]! }
# in update:
l: Load! => {
  requestId += 1
  loading = true
  emit fetchUser.result { r => GotUser(requestId, r) }
}
g: GotUser! => {
  if (g.id != requestId) { return self }
  loading = false
  case (g.outcome) {
    ok: Ok[User!]! => { name = ok.value.name }
    err: Err! => { problem = err.error.message }
  }
}
```

**Put fallible transformations in the task.** `map` transforms a success;
`andThen` chooses another task from it, without a message in between. A failure
in decoding, a transform or either request goes to the same error handler:

```dang
emit fetchUser.map { user => transform(user) }.attempt(onSuccess: Loaded, onError: Failed)
```

The host calls just one message builder, **after** the outcome is known.
With `onSuccess: { user => Loaded(transform(user)) }` instead, a raised
`transform` is an application error. The host reports it, not a second call
to a builder. The same goes for `onError`, the block of `result`, and a
parent's later `Cmd.map`. A `rescue` around *making* the task can't catch a
failure *answering* it. Nor does a task guarantee delivery: unused work never
starts, a helper can lose a command, and a page can go away.

**If neither outcome needs a message**, say so with `discard`. The whole task
still runs, including decoding and dependent steps. Success is ignored and
failure reported once to the browser console, without the arguments or error
text. Neither causes an update or another render.

```dang
emit focus("#search").discard
emit saveItem("draft", text).attempt(
  onSuccess: { Saved },
  onError: { e => SaveFailed(e.message) },
)
```

`focus` waits for the view; it fails if the target is missing or can't take
focus. It and `saveItem` answer `true` on success. `loadItem` answers with the
stored string, or null if absent. Denied storage access and a full store are
failures. Use `attempt` or `result` to inspect the `HostError`, including its
`name`. Timers and the clock already make commands: `emit after(1000, Tick)`
and `emit now { at, offset => Ticked(at, offset) }`.

## The order things happen in {#web-order}

In both modes the runtime takes one input step at a time: a visitor's event,
the answer to a command, or a batch of [source signals](#web-subscriptions).

- **A step collects commands in emission order.** For a source batch the
  runtime first handles all its messages, including every mapping of a shared
  signal. It then hands the page the commands from all those updates together.
  The page starts the commands before taking the next input, except for those
  waiting for a view as described below. An answer the browser has at once
  (`loadItem`'s, `now`'s) waits behind the other commands of the step. So an
  update that emits a `loadItem` and then a `saveItem` has saved by the time
  it hears what was loaded.
- **A query or a timer holds nothing up.** Events that come while a request is
  on its way are handled, and shown, as they come. The answer is dispatched
  when it arrives, to the component as it is by then: check that it is still
  wanted, if a newer request may have replaced it. With `--server`, a page has
  at most four GraphQL requests on their way at once. Requests and running
  feed readers together have five slots, so with three readers only two
  requests can start. Others wait for a slot to open. The few connections a
  browser opens to one server (six, over HTTP/1.1) are shared by its tabs,
  so slow queries in several tabs can hold up their events.
- **A command on the page's elements waits for its view.** `focus`, and a
  library's own command unless it says otherwise (see [#web-host-commands]), is
  performed once the page shows the view it was emitted with, or a later one.
  With `--server`, a page behind on its events shows no view until it catches up:
  such a command waits meanwhile, in order with the others that wait, and the
  update's other commands go ahead of it.
- **An event goes to the view it was fired from,** even if others have followed,
  and never to another's handler. That holds for an event showing a view sets
  off, too: a field the visitor was editing may change as it is taken away, and
  its own `onChange` hears of it. In the browser, each event keeps its view
  while it waits, however many answers come ahead of it. With `--server`, the
  server keeps the view the page shows, any other it has an event from, and the
  one it last sent, so events that outrun the connection are all handled,
  however many.
- **No host sends an import a request again,** a query's or a mutation's. If
  its response is lost, or takes more than two minutes, its command is answered
  with an error, for `attempt` or `result` to handle: whether the import ran it isn't
  known.
- **With `--server`, a page outlasts a cut connection.** It posts again what got
  no reply, until it gets one, and the server handles each event, answer, query
  and mutation once however often it is posted. Events meanwhile wait in the
  page, in order, and are handled once it is back. They are lost with the page,
  if it is closed or reloaded first, and with its session, if the server has
  forgotten it or restarted.
- **With `--server`, one event or answer is at most 40 MiB as sent,** which has
  room for all a browser stores for a site (about 5 million characters), in one
  `loadItem`. A larger one, from a field say, is refused, and the error goes to
  the browser's console.
- **An error handling a message drops that message.** The component stays as it
  was, the error goes to the browser's console, and the next message is
  handled.

## Lists that change {#web-keys}

A page showing a new view keeps the elements it has and changes what differs,
so a field keeps its focus and its caret as the visitor types. It takes an
element for the one that was in its place. In a list, that may be another item's:
add a row above the one being edited, and the next key goes to the wrong row.
Give each item a `key`, which every tag takes:

```dang
ul { rows.map { r => li(key: toString(r.id)) { [field(r)] } } }
```

Now a row stays the same element wherever the list puts it, in both modes. A field
in it that is being edited keeps its focus, its caret and what is selected in it,
a link its focus, and an element what a library's JavaScript keeps on it. When
the row with the focus is removed, the next key goes to no other. What comes and
goes within a row, such as its links, needs keys of its own.

- **A key is what the item is, not where:** an id from the data, never its index.
  It is a `String`, any one, the empty one included. `null`, as when it is left
  out, is no key.
- **It is unique among siblings of one tag.** Another parent's children may have the
  same keys. For a component's view, put it on the element around it:
  `li(key: id) { [embedView(c) { … }] }`.
- **An element never becomes one of another key, or of none.** With another key or
  another tag it is a new element, and the old one goes, with the focus if it had
  it.
- **Siblings without a key, beside some that have one,** are matched in order with
  those of the same tag without one: a notice above the rows disturbs none. Where no
  sibling has a key, each is matched by its place, as before.
- **Siblings of one tag that repeat a key** are matched in order among themselves, the
  first with the first. Any update may then pass what one holds to another, so the
  browser's console warns at the first one of such a list, once a page.
- **It changes nothing else.** It is no `id`, isn't in what `render` returns, and an
  event still goes to the view it was fired from (see [#web-order]).

What a key doesn't keep:

- **What the view doesn't say.** Any update closes a `details` the visitor opened,
  and empties a field without a `value`, key or not. Hold in the component what has
  to last.
- **Text selected outside a field,** where the update changes it, or moves its row.
- **The scroll position of the page as rows come above,** in Safari, which has no
  scroll anchoring. Other browsers keep what is in sight where it is.
- **What an element loses by leaving the page,** in a browser without `moveBefore`,
  such as Safari. The row with the focus never moves; the others move around it,
  and a frame in one of those loads again.

## Reusing part of a view {#web-memoize}

If a page keeps showing the same long list while a visitor types, mark the
**call** that builds the list. Leave the editor and the changing end of the
list outside it. For example, in a component whose messages are strings:

```dang
import HTML
import Web

history(lines: [String!]!): View[String!]! {
  section { lines.map { line => button(line, onClick: line) } }
}

page(saved: [String!]!, live: [String!]!): View[String!]! {
  main {[
    history(saved) @memoize,
    history(live),
  ]}
}
```

Only the first call asks for reuse. Every button stays in the document, so
Find and selecting text work across the whole page. Clicking a button still
sends the message from the view in which it was clicked.

Write `@memoize` (or `@Web.memoize`) after the call on the same line. A
concrete method works too: `chapter.contents @memoize` if `contents` builds
the view, not if it just holds one. The result must be a non-null HTML
`View` or `Element`. The compiler **rejects** a mark it can't check. Start
with a fixed module function or a method on a concrete type. Pass all its
data explicitly: strings, numbers, booleans, lists or simple objects with
stored data fields. The checker understands literals, parameter and field
reads, HTML tags with children and message values, list `map` with an inline
block, and direct helpers it can check the same way.

The data and helpers can be recursive. For example, a paragraph in `history`
can hold parts that are themselves made of parts:

```dang
type Part { kind: String!; value: String!; kids: [Part!]! }

partView(part: Part!): View[String!]! {
  case (part.kind) {
    "strong" => strong { part.kids.map { child => partView(child) } }
    "em" => em { part.kids.map { child => partView(child) } }
    else => text(part.value)
  }
}
```

Keep the mark on the call that builds the saved section, not on each part.
The compiler checks every stored field and every helper, even when two
helpers call each other. It checks both sides of an `if`, and every test
and arm of a `case`, even ones the current data won't reach. It doesn't
prove termination or accept generic builders, parameter defaults, mutable
bindings, custom views, indirect calls, arbitrary callbacks or reads from
JavaScript. Leave the call unmarked when it needs more than that.

The receiver and arguments still run every time. While building a new view,
the compiled page can reuse a successful call from the last render at the
same site and position with the same inputs. A freshly built list or object
misses even with equal contents. Keep the list in state; don't rebuild it in
the argument. As elsewhere in Web, JavaScript must not mutate Dang-owned
values. The server and standalone scripts run the calls normally.

**Mark the stable part, not its changing parent.** Calls inside a marked
builder's body get no slots of their own, even when the outer call misses.
For example, with `page(saved, tail) @memoize`, every change to `tail`
rebuilds the saved list too. Leave `page(saved, tail)` unmarked and mark
only `history(saved) @memoize` as above.

In the browser console, `dangStats.updates.at(-1).memo` shows `hits` and
`misses` for the last event. `fitSkips` counts subtrees whose HTML didn't
need checking again and `patchSkips` those whose nodes didn't need a visit.
A hit needn't save either visit: a different parent, a form field or an
outside edit can require work on the page.

## JavaScript of a library's own {#web-host-commands}

Web can store, focus and tell the time. For what else a page can do, a
library ships JavaScript beside its Dang, and gives apps typed tasks or commands that
call it. This is experimental, and may change in any release.

```dang
# layout/layout.dang
import Web

type Bounds { x: Float!; y: Float!; width: Float!; height: Float! }

measure(selector: String!): Task[Bounds!]! {
  hostCommand("./layout.mjs", "measure", {{selector}}) { r => r :: Bounds! }
}
```

```js
// layout/layout.mjs
export function measure({ selector }) {
  const el = document.querySelector(selector);
  if (!el) throw new Error(`nothing matches ${selector}`);
  const { x, y, width, height } = el.getBoundingClientRect();
  return { x, y, width, height };
}
```

An app imports the library in its `dang.toml`, as any (see [#dang-imports]), and
emits its commands as it does Web's. There is no script to add, and nothing to
register:

```dang
emit Layout.measure("#box").attempt(onSuccess: Measured, onError: { e => Failed(e.message) })
```

The repository has this library ([`demos/layout`][layout]) and an app using it
(`demos/web/measure`).

[layout]: https://github.com/vito/dang/tree/main/demos/layout

- `hostCommand(module, name, args, rendered:) { answer => … }` describes a task calling the export
  `name` with `args`. What it returns, or its promise resolves to, goes to the
  block, which gives it a type: `r :: Bounds!` raises if it isn't one.
- `hostNotify(module, name, args, rendered:)` makes a command calling an export that answers
  nothing. If it fails, the browser's console says so.
- **If the export throws, the task fails** with a `HostError` that keeps the
  JavaScript error's `message` and `name`. An answer that isn't data or a page
  without the handler also gives a `HostError`.
- **Only data crosses, both ways**: null, booleans, finite numbers, strings,
  lists, and plain objects of them. An answer holding a function, an element or
  another class's instance is an error, never an object with something missing.
  `args` whose type has a function in it, or could, is refused when the app is
  checked. `args` is encoded as `JSON.encode` does, which includes an object's
  `let` fields: pass a record of what the export needs.
- **It is called once and answers once,** and is never called again to deliver an
  answer: with `--server`, a page whose answer was cut off posts the same answer
  again. A promise holds nothing up. One that never settles leaves its command
  pending, so a handler that may hang needs a timeout of its own. An answer for a
  component that is gone by then goes to its parent like any message.
- **By default it waits for its view** (`rendered: true`): it runs once the page
  shows the view it was emitted with, or a later one, whose elements may have
  changed. While a visitor types faster than a `--server` replies, that is once
  they pause. Pass `rendered: false` for what doesn't look at the page (a
  request, the clipboard), to have it go at once. `map`, `attempt` and `andThen`
  keep the setting, and each command of a chain has its own.

**A helper that calls a function that emits, without declaring `emits
Cmd[Msg!]!` itself, loses the command, and nothing says so** (see [#effects]).
Have helpers return the command instead, and emit it in `update`: `measuring:
Cmd[Msg!]! { Layout.measure("#box").result { r => GotBounds(r) } }`, then `emit measuring`. The
checker refuses a returned command that is dropped.

To test a component, play the page, with no browser: `start(app).dispatch(msg)`
holds the commands it `sent`, and `runtime.answer(id, hostReply({{…}}))` or
`runtime.answer(id, hostFailure("…"))` answers one. Assert that the commands you
expect are in `sent`.

### What is shipped {#web-host-modules}

The checker finds the JavaScript, by reading each call. `dang check`, `dang
serve` and `dang build` refuse, before anything runs and without running any of
it:

- a `module` or `name` that isn't a string literal, and `hostCommand`,
  `hostNotify` or `hostSource` used as a value: give apps a function that
  calls it instead
- a path that isn't to a file in the `.dang` file's own directory or below
  (`./layout.mjs`), symbolic links followed: no URL, package name or `..`
- a file that is missing, isn't valid JavaScript, or doesn't export `name`
- a module that isn't self-contained: `import`, `import(…)` whatever it loads,
  `export … from`, `export default` and a top-level `await` aren't supported.
  Bundle what it needs into one file first

The JavaScript is shipped as it is written, all in one script, so a browser that
lacks syntax one module uses runs none of them: write for the oldest you support.

Every call in the app and the modules it imports counts, directly or not, and
whether or not the app reaches it. Each file is included once and runs once
per page, when the first command or source reader uses it.

They go in one script, `commands.js`, which `dang serve` serves and `dang build
--target web` writes. A page of your own loads the site's scripts in this order,
after the element the app goes in:

```html
<link rel="stylesheet" href="site/style.css">
<div id="app"></div>
<script src="site/app.js"></script>
<script src="site/commands.js"></script>
<script src="site/client.js"></script>
```

An app that ships no such JavaScript has no `commands.js`. `dang build --target
js` refuses one that does, since it writes `app.js` alone, and so does Go's
`web.LoadApp`, which runs the apps in these pages: an embedder has no way yet to
be given the script.

**This is an inventory, not a sandbox.** `commands.js` names every export that a
command or reader can call, and the page looks nothing else up. But that
JavaScript runs in the page with all the page can do, also when the app runs with
`--server`: it can read what the visitor sees and types, use their cookies, and
send it anywhere. It can load more code too: `import(…)` is refused so that a
library ships what it needs, not to stop one that means to, by adding a script to
the page, say. Import a library that ships JavaScript only if you would load
its script.

**A command an app starts with runs again on Back.** `start(app, init: …)` emits
its commands each time the page loads. When a browser goes back to a page it
didn't keep in memory, it loads it again: compiled to JS, that is a new runtime,
which starts over. With `--server`, the browser may show the page as it first
got it, of the same visitor: its commands are performed again, and the answers to
those answered before are ignored. So don't write from `init`, or have the write
be one that can be repeated.

## Listening while a component wants it {#web-subscriptions}

A command answers once. For a continuing feed, implement `Subscribing[m]`
instead of `Component[m]`. It adds one field: `subscriptions: [Sub[m]!]!`.
Like `view`, it says what the component wants *now*, from state alone. The
web hosts flag a component with a list of `Sub`s called `subscriptions`
that forgot the opt-in.

Try [the live example](https://github.com/vito/dang/tree/main/demos/web/live):

```sh
dang serve demos/web/live
dang serve --server demos/web/live
dang build --target web demos/web/live -o site
```

Run either server, or serve `site` as static files. Switch threads: one
reply stops and another starts, while the activity feed keeps going. Both
are synthetic. `feed.mjs` reconstructs the last ten seconds from the clock;
`main.dang` keeps a cursor for activity and a generation and sequence for a
reply. Hide the page for half a minute to try catching up from a snapshot.

A library binds its reader just as it would a [host command](#web-host-commands):

```dang
pub events(path: String!, cursor: String): Sub[Signal!]! {
  hostSource("./feed.mjs", "events", {{path}}, resume: cursor)
}
```

The same literal names, data checks, packaging and trust rules apply.
A parent lists its children's subscriptions explicitly, mapping each to its
own message type, for example `child.subscriptions.map { s => s.map { m => At(id, m) } }`.
Return an empty list to listen to nothing. Neither a DOM node nor a command
owns the connection. No reader, timer or abort handle belongs in state.

The page calls `events(args, {from, signal, opened, push})` for **one attempt**,
even with `--server`. Pass the abort signal to the transport. Call `opened()`
once connected, then `if (!(await push(text, id))) return` for each complete
event. `text` is a string and `id` an optional string. Wait for room and stop
on abort; release any other resources in `finally`. Return `"ended"` for a
permanent end, or throw an error with `ended: true`. Other returns, throws
and rejections mean the connection was lost. Don't also reconnect in the
reader. Keep writes out of it: the page can run it again.

- At start and after each message, the runtime groups subscriptions by bound
  module, export and JSON arguments (keys sorted). A mapping change, reorder
  or cursor advance doesn't reconnect. Each signal goes to all subscribers
  at dispatch. Add a discriminator to the arguments for separate connections.
  Last removal aborts the attempt and retires its id. Even if the same feed
  is wanted again, late signals from the old attempt don't count.
- `SourceOpened.from` is the position the attempt started from. Give `resume`
  the last position **applied**, not merely received. `null` means unknown.
  Conflicting positions give the reader `null`, not the first subscriber's
  position. An increase in subscribers or a new conflict on an open feed
  sends everyone `SourceOpened(null)` without reopening it. A conflict that
  clears before dispatch doesn't trigger a refresh on its own. Check against
  a snapshot on null or a mismatch. Replacing one consumer with another at
  the same count isn't a detectable join; initialize a replacement from
  authoritative state or give it an independent key.
- `SourceEvent.data` and `.id` are the reader's text and id. Expect order
  within an attempt, not between feeds, and gaps or repeats across attempts.
  The app checks sequence numbers and generations, ignores duplicates and
  refreshes on gaps, log resets or malformed input with an ordinary command.
  Ignore late snapshot answers for an old selection or an older position.
  With `--server` treat **all** signals, including ids and positions, as
  visitor input, never evidence that a server authorized anything.
- `SourceLost` means retry after draining accepted signals, with jittered
  backoff starting around 250 ms and capped at 15 s. `SourceEnded` means
  no retry until removed and wanted anew. With `--server`, even a new page
  for the same visitor remembers the end. When another subscriber joins an
  ended feed, everyone hears the end again, not an opening. Fetch a
  snapshot if you need the final state. Neither signal replays commands. A batch
  may skip intermediate views, not commands. A message that raises is logged
  and skipped. Test the runtime without a browser with `r.live` and
  `r.deliver(id, hostSignals([SourceOpened(null)]))`.
- The current page queues up to 256 events per source, dispatching up to 64
  signals together. An overflowing producer is aborted; the page reports
  loss, drains and retries. Repeated overflow from the same position, a
  failed batch post or a batch whose view fails stops live updates with a
  reload notice. With `--server`, after four unanswered delivery attempts
  the page stops the readers and asks for the result with the same post key.
  It recovers any commands from the lost reply before continuing with queued
  input. Reloading before recovery loses that input. A lost response doesn't
  prove that a write didn't run.

The page closes connections on leaving or after ten seconds hidden. On
return it connects only wanted sources. A newly loaded `--server` document
asks the server for the current list before connecting, since Back can
restore old HTML. An active feed can keep a server session alive.
Currently three attempts can run per page; others wait for
room. **This isn't an origin limit.** Two visible tabs with three HTTP/1.1
streams each can exhaust a browser's six connections, blocking ordinary
requests and even `--server` input. Prefer HTTP/2. On HTTP/1.1 budget across
all tabs and other requests: for example, for two tabs use at most two
streams each and leave room for input and snapshots. If you can't bound
that, use a one-shot refresh instead. There is no cross-tab sharing.

## Requests of the page's origin {#web-http}

An app reads and writes JSON over HTTP with a library of that kind. The
repository has one, [`demos/http`][http], and an app using it,
[`demos/web/sightings`][sightings], with a service to try it with. Like what it
is built on, it is experimental. Copy its two files, `http.dang` and `http.mjs`,
beside your app, and import them:

[http]: https://github.com/vito/dang/tree/main/demos/http
[sightings]: https://github.com/vito/dang/tree/main/demos/web/sightings

```toml
[imports.HTTP]
path = "../http"
```

```dang
type Listing { sightings: [Sighting!]!; warnings: [String!]! }

# The path is fixed here, and what is typed only fills in the query.
let fetching(places: [String!]!): Task[Response!]! {
  HTTP.get("/api/sightings", query: ["place": places])
}

type BadStatus implements Error { message: String!; status: Int! }

let read(res: Response!): Listing! {
  if (res.status != 200) { raise BadStatus("the service answered ${res.status}", res.status) }
  JSON.decode(res.body)
}

# In update, with attempt one more than the last:
emit fetching(places).map { res => read(res) }.result { r => Read(attempt, r) }
```

- `HTTP.get(path, query:, timeoutMs:)` sends each value of `query`, encoded, a
  name's several in order. `HTTP.post(path, bodyJson:, timeoutMs:)` sends
  `bodyJson`, JSON text, as it is written (see below).
- **The page sends it, to its own origin,** with its cookies, also with
  `--server`: the server asks for nothing itself, and can add no credentials.
  `path` starts with `/`, wherever the app is, and has to be written as it is
  sent. Another host, a query, `..` or an encoded slash in it is an error. Fix it
  in a function, as above. For a value in the path, see below.
- **At most four requests are on their way at once, three of them reads** (see
  [#web-http-limit]). One more is refused, not kept for later.
- **The browser's cache neither answers it nor keeps it,** and no redirect is
  followed.

Where the path has a value in it, such as an id, have `appendPath` encode it, and
refuse the empty one yourself:

```dang
let item(id: String!): Task[Response!] {
  if (id == "") {
    null
  } else {
    HTTP.get(URL("/api/items").appendPath([id]).escapedPath)
  }
}
```

An `id` with a slash or a backslash, or that is `..`, is a `RequestError`, and goes
nowhere else. But an empty one makes `/api/items/`, which many services take for
the whole list: here `item` is null for it, and `update` has to say what then.

**Have the service send large ids as strings,** and declare them `String!`.
Compiled to JS, decoding a number past 2^53 as an `Int!` fails with an error that
nothing rescues (see [#js-contract]): the message is dropped, `attempt` hears
nothing of it, and the component goes on waiting. With `--server` the same number
is decoded, so trying it there doesn't show it.

`post` takes text, and refuses an object when the app is checked, so that what is
sent is written where it is sent. Give the app a function that takes what the
service needs, and encodes a record of it:

```dang
let posting(key: String!, species: String!, place: String!): Task[Response!]! {
  HTTP.post("/api/sightings", bodyJson: JSON.encode({{key, species, place}}))
}
```

What `JSON.encode` is given is still the app's to mind. Of an object it writes
every field, the private `let` ones too, and leaves out any function without a
word, at any depth: so name each field, of what is nested in it as well. The
library sees only the text, and can't tell what is missing from it.

What comes of a request is one of three things, which the app can tell apart:

| | In | Is |
|---|---|---|
| The service answered, whatever its status | `map` | a `Response`: `status`, `statusText` (empty over HTTP/2) and `body`, its text, `""` if it had none |
| No whole response came | `Err` | a `HostError`, whose `name` is `NetworkError` (none, or it was cut off), `TimeoutError` (not all of it within `timeoutMs`, 30 seconds unless given) or `RedirectError`. `RequestError` is a path or a timeout it doesn't take, a `bodyJson` that isn't JSON, or a page that is busy: nothing was sent, nor will be |
| The body isn't what it should be | `Err`, if `map` decodes it | an error of `JSON.decode`'s, no `HostError` (but see above for large numbers) |

So look at the status before decoding: a proxy's 502 is seldom JSON.

With `--server`, the page posts what came of it on to the server, up to the 40 MiB
of any answer (see [#web-order]). A larger response is lost there, and the app
hears nothing of it: ask for less at a time.

### How many at once {#web-http-limit}

A browser opens six connections to a server over HTTP/1.1, and keeps any request
past them waiting. Six slow reads would hold up a save, and with `--server` all
that the visitor does. So a page has at most four of this library's requests on
their way, and three of those at most are reads, which leaves one for a write when
reads hang.

**One more is refused at once,** with a `RequestError` that says the page is busy.
The library doesn't queue it, to go out after the visitor has given up on it, and
never tries it again. Show it as you do any failed request, with a way to
try again: `demos/web/sightings` does.

A request counts until its whole response is here, or it fails, or its time is up.
One the app no longer wants counts too, since it can't be cancelled: a visitor who
looks four times while the service hangs is told that the page is busy, until an
earlier read is done. Give reads a shorter `timeoutMs` if 30 seconds of that is too
long.

The limit is of this library in this page. It doesn't count:

- **GraphQL and feed readers**, which with `--server` share five slots (at
  most four GraphQL requests; see [#web-order]). Using this library too can
  fill all six connections.
- **Other tabs**, which share the browser's six, and other JavaScript of the page.
  A request may still wait in the browser for a connection then, on its way as far
  as the app can tell. It is sent when it gets one, though the visitor has stopped
  waiting, but not once its `timeoutMs` is up, which counts from the start.

### Reads and writes that hold up {#web-http-app}

The library sends a request, and says what came back. The rest is the app's, and
`demos/web/sightings` is one way to do it, in plain fields:

- **Number the reads, and take only the last one's answer,** failed or not.
  Matching what was asked for isn't enough: look at A, then B, then A, and two
  answers are A's. Nor can a component that is taken away and put back start
  over at 1, unless its parent numbers it too.
- **Keep the last list there was, and say what it is of,** through a read on its
  way or failed, apart from what is typed and not asked for yet.
- **Guard a write in `update`.** A second click can come from the view before
  the button was disabled.
- **Keep a write and the read after it apart,** in two commands. In one chain,
  one `onError` answers for both, and a list that doesn't load says that what
  was saved isn't.
- **Only the service's own word is a refusal,** or a `RequestError`, when nothing
  was sent. After a timeout, a lost response, a 500 or a body that can't be read,
  it may have saved it or not, or be about to. Say so, and read again. A read that
  doesn't show it proves nothing yet.
- **Start no write from `init`,** which runs again on Back.

**A timeout closes the request, and undoes nothing.** A command can't be cancelled
otherwise: a component that is gone, or stops waiting, only ignores the answer. A
page that is left closes its requests.

**A browser may send a POST twice by itself.** The library makes one request for
each command, and never another. But where a browser reuses a connection, and it
is cut before a response, it may send the request again without a word, as
Chromium does, and a page can't tell it not to. If saving twice matters, the
service has to notice: keep what comes with one key once. The app snapshots
what was typed, asks the page for a fresh key in a command, then posts only
if the answer still matches the pending submission. Edits in the meantime
stay in the draft. Saving the same draft again after an uncertain result
reuses the key; a different submission or another save after success gets
a new one.

### Serving the app and its service {#web-http-serving}

The app and its service share an origin, so one server answers for both. Build
the site, and serve it from any path of it (see [#web-host-modules] for a page of
your own, which loads `commands.js` too):

```sh
$ dang build --target web demos/web/sightings -o site
$ node demos/web/sightings/service.mjs site
```

`dang serve` serves only the app. To use it while you work, in either mode, put
your server in front, passing on what isn't the service's, with the `Host` it
expects: `node demos/web/sightings/service.mjs http://localhost:8080` does. Such a
server must choose where a request goes by its own settings, never by the request:
`service.mjs` passes on a path and query as they are, to that host alone, and
answers a request for anything else, a whole URL or `//host/…`, with a 400.

With `--server`, a page left while a request is on its way may come back, on Back,
to an app that still waits for it, since nothing told its runtime otherwise. Give
the visitor a way on: another read, or to stop waiting for a write.

## Addresses {#web-addresses}

**Links and forms are the browser's.** Nothing here handles them for you, or keeps
them from loading a page. So write them as on any site, `a(href: …)` and
`form(method: FormMethod.GET)`, and opening one in a tab, copying it, reloading,
Back and Forward work as they do anywhere. Each page loads the app's scripts again,
unless your server lets the browser cache them, which `dang serve` doesn't.

What an app needs then is where the page is, as it loads. The repository has
libraries for that, experimental as what they are built on. Copy the one you need
beside your app:

| | For | Listens | Example |
|---|---|---|---|
| [`demos/page`][page] | an app whose links and forms load pages | no | [`demos/web/logbook`][logbook] |
| [`demos/history`][history] | one that changes its address and stays | to Back and Forward, while its element is in the view | [`demos/web/steps`][steps] |

[page]: https://github.com/vito/dang/tree/main/demos/page
[history]: https://github.com/vito/dang/tree/main/demos/history
[logbook]: https://github.com/vito/dang/tree/main/demos/web/logbook
[steps]: https://github.com/vito/dang/tree/main/demos/web/steps

Take the first unless the page has something to lose by loading again, such as
what is typed in it. An app may use both: the logbook's menu sorts the rows it has,
and uses `demos/history` to put the order in the address. **What a control changes and
an address should bring back has to be in the address,** or a reload, a copied link
and Back show something else.

### Pages with an address {#web-page}

`Page.here` reads the address: its parameters, its fragment, and whether the
visitor is `returning`, by Back, Forward or a reload. Start with it, and ask for
what the address says once it answers. Use `fetching` and `read` from
[#web-http]. Each nonempty `place` in the address is a filter; with none,
the service returns all sightings:

```dang
union Msg {
  Start
  Arrived { here: Here! }
  Listed { listing: Listing! }
  Failed { message: String! }
}

type Search implements Component[Msg!] {
  here: Here = null
  status: String! = "Looking…"

  update(msg: Msg!): Search! {
    case (msg) {
      s: Start! => {
        emit Page.here.attempt(onSuccess: Arrived, onError: { e => Failed(e.message) })
      }
      a: Arrived! => {
        here = a.here
        let places = (a.here.query["place"] ?? []).map { p => p.trimSpace }.reject { p => p == "" }
        emit fetching(places).map { res => read(res) }.attempt(
          onSuccess: Listed,
          onError: { e => Failed(e.message) },
        )
      }
      l: Listed! => { status = "${l.listing.sightings.length} found" }
      f: Failed! => { status = f.message }
    }
    self
  }

  view: View[Msg!]! { p(status, role: "status") }
}

let app = start(Search, init: Start)
```

A form whose `method` is `GET` puts its fields in the address as it is sent, and
the app reads them on the page that loads. What is typed and not sent is in no
address, and goes when the page is left.

**A fragment names what isn't there yet,** when a list comes after the page has
loaded: the browser looked for it, and gave up. Emit `Page.reveal.attempt(...)`
with the view that has the list. It goes there once a load, unless the visitor
has scrolled by then, or is returning. If nothing has that id, tell the visitor:
handle the failure in `onError`, or with `Err` if using `Page.reveal.result`.

**On Back, a browser returns to where the visitor was as the page loads,** with the
list still to come. If the page is short then, that is at its top. So give the list
its space first:

```dang
let list: View[Msg!]! {
  if (rows != null) {
    ul { rows.map { r => li(r.name, key: r.id) } }
  } else {
    # Until the page says whether it returns, too: see below.
    let tall = here.returning ?? true
    div(style: if (tall) { "min-height: 10000000px" } else { null }) {[
      p(problem ?? "Looking…", role: "status", style: "position: sticky; top: 0"),
    ]}
  }
}
```

The browser goes to its own position in that, and the rows take its place around
the visitor. Nothing scrolls the page, so a visitor who scrolls meanwhile stays
where they went, and there is nothing kept in the history, and nothing to clean up.

- **Keep the space when the list fails to load,** with what went wrong and a way to
  try again in a `sticky` line, which is in sight wherever the visitor is. Leaving a
  page fails its requests, and a page that shrinks then loses its place.
- **Have it in the first view.** With `--server`, the browser may be done before the
  app hears that the visitor is `returning`. A new visitor sees a long scrollbar for
  that moment.
- **Drop it on any other load.** A page ten million pixels tall is no place to wait.
- **It returns to a position, not a row.** If rows were added above, others are there.
- **Firefox** makes nothing taller than about 8.9 million pixels, and may forget the
  position if the visitor leaves again the instant they are back.
- **Where a browser kept the page in memory,** it is as it was left, and nothing runs
  again.

With `--server`, a visitor who goes back may see the page as it first was for a
moment, until the server answers. What they click or type in it before then can be
lost. The app is the one they left, and may wait for what the page it was in took
with it: an answer to a request, or `focusLeaves`. So offer a way to try again while
a list is loading too, not only once it failed.

### Addresses within a page {#web-history}

`History.push` changes the page's address, and adds an entry for Back, without
loading anything. Then Back loads nothing either, so something must hear of it
for as long as the app runs, which no command does: a command answers once. What
does is an element, `follow`, whose events go to the app as a button's do:

```dang
type Steps implements Component[Msg!] {
  address: Address = null

  update(msg: Msg!): Steps! {
    case (msg) {
      s: Start! => { emit History.begin }
      n: Next! => { emit History.push("?step=2").attempt(onSuccess: Moved, onError: { e => Failed(e.message) }) }
      m: Moved! => { address = m.address }
      # …
    }
    self
  }

  view: View[Msg!]! {
    section {[
      History.follow(address) { a => Moved(a) },
      # …
    ]}
  }
}

let app = start(Steps, init: Start)
```

- **Show what the page says, never what was asked for.** The address changes when
  `push` succeeds. Handle failure in `onError` or `Err`: `push` can't go to another
  page or path, and the browser can refuse a change.
- **A second click can come before `push` answers,** with `--server`. Counted from
  what is shown, it asks for the same address again, and then one Back does nothing.
  Count from what was asked for last, as `demos/web/steps` does, or ignore it.
- **Every step is heard, in order,** also of several quick ones, over a slow
  connection, and after one the app failed on. When the app starts, and when it shows
  another address than the page has, it hears where the page is. So it may hear the
  same twice.
- **It listens while it is in the view.** Take it out, and it stops. Put it back,
  and it says where the page is if that has changed.
- **Back may not find its scroll position.** The browser goes there before the app
  shows the view that was left, and loses it if the one there is then is shorter:
  in every browser with `--server`, and in some compiled to JS. Where the position
  matters, use a link that loads the page.
- **`push` scrolls nowhere,** whatever the fragment. Once it succeeds, emit a
  command such as `Layout.bringIntoView("#notes").attempt(...)`.
- **Emit `begin` from the first message only,** which a page that is gone back to
  sends again.
- **Two entries with one address are the same to the app.** Put in the address what
  tells them apart.
- `replace` changes the address of the entry there is. Use it for what Back
  shouldn't stop at.
- An address has to work by itself too: it may be opened in another tab. As the
  path never changes, whatever serves the app needs no rule for it.

## Focus, keys and measurements {#web-input}

[`demos/layout`][layout] asks the page for what a view can't say, once it is there:
no delay to guess. Its answer is of that moment, and by the time the app hears of it,
the view may be another.

- `measure(selector)` and `viewport` say how big things are, and where.
  `bringIntoView(selector)` scrolls to an element, no further than it takes.
- `focusOn(selector)` moves the focus. Like Web's `focus`, it fails if it can't. It answers with the selector on success.
- `focusLeaves(selector)` waits for the focus to go elsewhere, once, to close what
  was opened.

**Name an element by what it is,** `#row-12`, never by where: if it is gone, that is
a `NotFoundError` for `onError` or `Err`, and no other is taken for it. **Number
what you ask for,** and ignore an answer to a question the app is no longer asking, such as
where a menu fits that has been closed. No element is ever an answer: the app gets
numbers and text.

**A key's handler is for keys the app takes from the browser.** `onKeydown` takes a
map from names to messages, and what is in it does nothing else: the page doesn't
scroll, the form isn't sent, no character is typed. So:

- Leave Tab, and letters, out. A key counts with Ctrl, Alt, Shift or Command held
  too, and its message doesn't say so.
- Leave Enter out of a map around a text field. While a word is being composed, as in
  Japanese, Enter ends that, and a message can't tell. Send a form's `onSubmit`
  instead, or let the form load its page.
- Use real `button`s and `a`s: what Enter and Space do on them, focus and names for
  screen readers come with them.
- **Keep where a menu is in the component,** and have the focus follow. With
  `--server`, keys can come faster than views: Enter should choose what the app is
  at, not what has the focus by then. Keys go to the view the page shows, so one that
  isn't in its map yet is the browser's.

`demos/web/logbook` has a menu like that, opened, moved in, chosen from and closed with
the keyboard, which goes above its button where there is no room below, and keeps
the pinned row in sight when it sorts the list.

A command answers once. Layout has no built-in subscriptions for a window
being resized, a pointer moving or a selection changing. Ask again when it
matters, as the menu does each time it opens, or use CSS. For continuing
updates, a library can use `hostSource` to install a listener that stops
on abort (see [#web-subscriptions]).

All of this works in both modes of `dang serve`, and in what `dang build --target web`
writes, whose `commands.js` has these libraries' JavaScript.

## The web target {#web-target}

A module that queries or mutates GraphQL from the web says so in its
[#dang.toml]:

```toml
dang = "2.5"
target = "web"

[imports.GitHub]
endpoint = "${GITHUB_GRAPHQL_URL:-https://api.github.com/graphql}"
authorization = "Bearer ${GITHUB_TOKEN}"
```

The target decides what GraphQL means in the module. A script, which
declares none, reads GraphQL as it runs: each read sends a request and waits
for it. Nothing in a browser can wait, so **on the web target a GraphQL
expression describes a query instead** (see [#graphql-on-the-web-target]),
or a mutation (see [#web-mutations]), which the app's host sends.

- the target is declared, never guessed: importing `Web` or declaring `app`
  doesn't select a target. A script may import `Web` to build a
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
- `dang <dir>`, `dang check <dir>` and the editor read the target from
  `dang.toml` (`dang check --target web|script <dir>` checks for another:
  see [#query-library]). `dang serve`
  (either mode) and `dang build --target js|web` always build for the web, so
  an app that imports no GraphQL needs no `dang.toml` for it; one that does
  import GraphQL must declare the target, or those commands refuse it,
  saying so: otherwise the editor and `dang <dir>` would check the same code
  differently
- what the JS backend lacks is refused on the web target by every command,
  not by `dang serve` alone: `YAML`'s and `TOML`'s `encode` and `decode`, an
  Int literal past 2^53, and an import held as a value (`let t = Test`;
  select from it instead)

```
Error: GitHub is a GraphQL import in a build for the web target (dang serve, dang build), which app/dang.toml doesn't declare: add `target = "web"` at its top level, so that `dang` and the editor check this GraphQL the way it is served
  --> app/main.dang:3:1
```

## GraphQL on the web target {#graphql-on-the-web-target}

On the web target a GraphQL expression is a **query block without the block**
(see [#query-blocks]): its type is `GraphQL.Query[T]`, `T` the data it
selects, and nothing is sent where it is evaluated. Web's `fetch` makes a
[task](#web-tasks) of a query, every root field in one request. Transform the
answer with `.map`, chain a second task with `.andThen`, then decide how the
command should answer:

```dang
import Test
import Web

fragment Greeting on Query {{ me: primaryUser.{{ name }} }}

type Greeted { text: String! }
type Failed { error: Error! }
union Msg = Greeted | Failed

let greeting = Test.{{ ...Greeting }}   # GraphQL.Query[Greeting]!: nothing sent

let greet: Cmd[Msg!]! {
  fetch(greeting).map { r => r.me.name }.attempt(onSuccess: Greeted, onError: Failed)
}

# The same, with the block written: Web's query fetches what its block describes.
let greetAgain: Cmd[Msg!]! {
  query { Test.{{ ...Greeting }} }.map { r => r.me.name }.attempt(onSuccess: Greeted, onError: Failed)
}
```

The two are one `Query`: the same type, document and variables, in the
interpreter (`dang serve --server`) and compiled to JS alike.

An `emit` in a component's `update` gives both blocks of `attempt` the
expected message type, so one can make `Greeted`, the other `Failed`. For a
local with two literal blocks and no such context, give the command its type:

```dang
let cmd: Cmd[Msg!]! = fetch(greeting).attempt(
  onSuccess: { g => Greeted(g.me.name) },
  onError: { e => Failed(e) },
)
```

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
     = hint: on the web target this is a query, not its data: nothing is sent until a host fetches it, e.g. `emit fetch(...).attempt(onSuccess: ..., onError: ...)`
```

The advice fits where the error is. A file that imports Web, as an app's
does, is told to emit the query with Web's `fetch`; one that doesn't, such
as a library's, can't, and is told to return the query or pass it on, for
the host to send, and where `fetch` comes from, for a component that hasn't
imported Web yet. A script in a directory below a web app's `dang.toml` is
checked for the web target too, which is rarely what its author meant, and
`dang <file>` and `dang check <file>` tell it so: give it a directory with a
`dang.toml` of its own, or check it with `dang check --target script`.

- a `GraphQL.Query` is a value like any other: bind it, return it from a function (`GraphQL.Query[Greeting]!`), keep it in a field, pass it to `fetch`. `==` compares what two request, `print` shows the document without its arguments' values, and `JSON.encode` writes the request with them, as in a script (see [#query-blocks])
- an expression inside a query block is the block's, not a query of its own
- named fragments, the types they name and the data itself go anywhere; reuse a query's fields with a fragment on the import's `Query` type, as `Greeting` above, and name its data's type by it (`greet(g: Greeting!)`)
- interpolating a GraphQL expression (`"${serverInfo.version}"`) is an error too: it would show the query, not the version. (A query held in a name interpolates as its document, as in a script.) So is testing a query for null (`user(id: id).{{ name }} != null`): it is the query, which never is, so test the data where it is fetched. `??` is no different: `user(id: id).name ?? "nobody"` goes in `.map`, on the data
- `rescue` around a GraphQL expression catches only what its arguments raise: nothing is sent there. The request fails where the host sends it, which the task's `.attempt` handles. Where the arguments can't fail, a warning says so: `this rescue can never fire: on the web target this only describes a query`

### What can't be a query {#web-refused}

What a query block refuses, an expression is refused for, in terms of the
expression:

- **a GraphQL object can't be held**: `let u = user(id: id)`, a null check or a `case` on one, an object passed to a function. A query selects data: `on the web target a GraphQL object can't be held: select its fields, user(id: id).{{ ... }}`. A function taking one (`f(u: User!)`) can't select from it either: a query starts at a root field, and selects its data in the same expression
- **list methods on a list of GraphQL objects** (`users.map { … }`, `users.length`): select the elements' fields, and compute with the data where the query is fetched (`.map`)
- **an argument that queries** (`user(id: viewer.id).{{ name }}`): an argument is evaluated where the query is made, so fetch what it needs first and chain the query on it with `andThen`
- **`GraphQL.run`** and **`GraphQL.send`**, which send a query or a mutation and wait, however they are reached (`GraphQL.{{run}}` too): `GraphQL.run is unavailable on the web target … Emit it with Web's fetch (a mutation with Web's send)`, `GraphQL.send is unavailable on the web target … Emit it with Web's send`, or in a file that doesn't import Web, `… Return the query, or pass it on, for the host to send (a web app imports Web and emits fetch(...).result { r => ... })`
- **a `!` in a query's expression** (`user(id: id)!.name`, `user(id: id).{{ name }}!`): there is no data yet to assert. Assert it where it is fetched, `fetch(user(id: id).{{ name }}).map { u => u!.name }.attempt(onSuccess: Loaded, onError: Failed)`. (In a mutation's expression a `!` is part of what is described: see [#web-mutations])
- an ID that Dang reads as an object (`@expectedType`), and a fragment selecting no fields (`... on User`), which is an object too

### Mutations {#web-mutations}

A GraphQL expression that starts at an import's `Mutation` is a **mutation
block without the block** (see [#mutation-blocks]), as one that starts at a
root field is a query block: its type is `GraphQL.Mutation[T]`, `T` the data
it selects, and it changes nothing where it is evaluated. Web's `send` makes
a task of a mutation, which the host performs, answering with the
response; `.map`, `.attempt` and `.andThen` work as they do for a query.

```dang
import Test
import Web

union Msg {
  Renamed { name: String! }
  Removed { id: ID! }
  Failed { reason: String! }
}

# A GraphQL.Mutation, of the renamed user's name: nothing is sent here.
let rename(id: ID!, to: String): GraphQL.Mutation[{{name: String!}}]! {
  Mutation.updateUser(id: id, input: UpdateUserInput(name: to)).{{ name }}
}

# What update emits for a click: one command, which the host sends once.
let renaming(id: ID!): Cmd[Msg!]! {
  send(rename(id, "Grace")).map { u => u!.name }.attempt(onSuccess: Renamed, onError: { e => Failed(e.message) })
}

# The same, with the block written: mutate makes a task of what its block describes.
let removing(id: ID!): Cmd[Msg!]! {
  mutate { Mutation.deleteUser(id: id) }.attempt(onSuccess: { gone => Removed(id) }, onError: { e => Failed(e.message) })
}
```

- the expression runs from `Mutation` (or `Test.Mutation`) through a field of it and whatever is selected after, to the `.{{ }}` selection or the leaf that ends it; a selection of several fields, `Mutation.{{ a: …, b: … }}`, is one request, which the server runs in order
- a `GraphQL.Mutation` is **not** a `GraphQL.Query`, though it has the same members: a query may be sent again (refetched, polled, served from a cache) and a mutation may not, so nothing that takes one takes the other. `fetch` and `query { }` refuse a mutation, `send` and `mutate { }` a query, when the app is checked: `cannot use GraphQL.Mutation[…]! as GraphQL.Query[r]!: a mutation is not a query, which may be sent again (refetched, cached): a mutation is sent once, by GraphQL.send or a host`
- used as its data, a mutation is the same type error a query is, with a hint of its own: `on the web target this is a mutation, not its data: nothing is sent until a host performs it, once, e.g. emit send(...).attempt(onSuccess: ..., onError: ...)`, where Web is imported
- a `!` asserts the step it is written on, as in a script (see [#graphql-mutations]), when the answer is decoded: `Mutation.f(x)!.age` raises for a null result and is `null` for a null `age`, `Mutation.f(x)!.age!` raises for either, and the error, which names the null's path, goes to `onError` or `Err`. The server has run the mutation by then, and nothing sends it again. `??` isn't part of the expression: use it on the data, in `.map`
- an argument can't read GraphQL itself: fetch what the mutation needs first, and chain it, `fetch(viewer.{{ id }}).andThen { v => send(Mutation.deleteUser(id: v.id)) }`. A query chains on a mutation the same way, to read what it changed
- an input object is sent as a variable, built with its constructor, `UpdateUserInput(name: to)`, or as a record written where the input is expected, `{{name: to}}`, whose fields are typed by the input's (a bare `null`, a bare enum value). A field left out is left out of the variable; a field written `null` is sent as null, which an API may read as "clear this field"
- a mutation, a query or a command whose value goes nowhere does nothing, so it is refused wherever it is written (see [#dropped-results]): a statement (`Mutation.deleteUser(id: id)` on a line of its own, which sends it in a script), the tail of an `if`, a `case` arm or a block used as one, the block of `each` or any function that ignores what its block gives, a `let` nothing in its block reads, and `send(...).attempt(...)` or `fetch(...).result { … }` without `emit`: `this mutation is never sent: its value is dropped here; on the web target a mutation only describes a change: send it, emit send(...).attempt(onSuccess: ..., onError: ...)` (in a file that doesn't import Web, `… return it, or pass it on, for the host to send (a web app imports Web and emits send(...).result { r => ... })`), `this command is never performed: … emit it`. Emit it, or return it to a caller that does

#### One request each {#one-request-each}

**The host sends a mutation command's request to the import once.** That is
a property of the hosts, which the app can't lose:

- a runtime hands its host each command once, with the step that emitted it, and the page performs it once: re-rendering a view performs nothing
- compiled to JS, the page posts the request to the proxy in one `fetch`, never tried again. A browser may post it again by itself, where it finds the connection cut; the post is keyed by the command, and the proxy answers one made again as the first, sending nothing. Two commands are two requests, alike as they may be: `--graphql-ttl` keeps no mutation's response. A page that goes away leaves its mutation to finish. Relaying one makes it forget what it keeps of that import's queries, so a query chained on a mutation reads what it wrote
- with `--server`, the client posts the command's id and the server sends the request the runtime holds for it. Asked for the same id again (by a page whose connection was cut before the reply, or one restored from the browser's cache), the server sends nothing: the command is answered already, or its request went and its answer failed, which is an error. A request that went has its answer dispatched even if the page left meanwhile, so the visitor's runtime knows what came of it. A client can't answer a mutation itself
- nothing in Web sends a request again, and nothing that refetches could be given a mutation: `fetch` takes no `Mutation`, and only tasks from `fetch` and `send` carry a valid GraphQL command. The runtime refuses a `graphql` command built by hand (`Cmd("graphql", "query", args: m.request)`), the same on both hosts, and a host sends the request `fetch` or `send` put in a command, whatever its `args` say
- no host retries a failed request. The only re-sending underneath is HTTP's own, of a request the import provably never received

What it does **not** cover:

- **a lost response.** If the import's response never arrives (the connection drops after the request left, or it takes minutes), the host answers the command with an error (`GraphQL request to Test failed: …`), which `attempt` or `result` sees, and can't know whether the mutation ran. Nothing retries it; an app that must know asks (a query chained after, or on the next load), or the API takes an idempotency key as an argument. With `--server` there is a second hop, from the page to the server: a page whose connection is cut asks again, by the command's id, until it has a reply, and the server answers from what it did
- **a command emitted twice.** A button clicked twice sends its message twice, and `update` emits two commands: two requests. Guard in `update`, by ignoring the message while one is pending, which only that one's own answer ends, not another request's that was out already ([#web-app-mutation] shows one way): disabling the button isn't enough, since a second click can arrive from the view before it was disabled. A mutation emitted when the app starts (`start(app, init: …)`) is emitted on every page load
- **`GraphQL.send` in a script**, which sends once per call: call it twice, and it mutates twice
- **several fields in one mutation**: the server runs them in order, and an error in a later one fails the whole response though the earlier ones ran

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
     = hint: on the web target this is a query, not its data: nothing is sent until a host fetches it, so return the query or pass it on, and compute with its data where it is fetched (a web app imports Web and emits `fetch(...).result { r => ... }`)
```

The other way round is said too: a library declaring the web target itself,
imported by a script, is checked as part of the script's build, where its
GraphQL runs (`` `Users` (imported at …) declares the web target, but is
checked for this build, which isn't for it: … ``).

A library's author needn't write an app to find out: `dang check --target
web <dir>` checks the library for the web target, and `dang check --target
script <dir>` for a script's build, whatever its `dang.toml` declares, which
stays as it is. `dang check` runs none of the module's queries or mutations,
though it may query an endpoint for its schema.

```
$ dang check --target web users
Error: field "map" not found in GraphQL.Query[[{name: String!}!]!]
  --> users/users.dang:4:3
```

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

An app sends one with Web's `fetch`, and a script with `GraphQL.run`, which
waits for the data:

```dang
# in an app's update
emit fetch(Users.userQuery(id)).map { u => u!.name }.attempt(onSuccess: Loaded, onError: Failed)

# in a script
print(GraphQL.run(Users.everyone).map { u => u.name })
```

The host sends an app's queries with the app's own imports, whichever module
wrote them: the app's `dang.toml` declares the library's GraphQL import too,
under the same name, with the endpoint and credentials to use. On the web
target, select from the import directly. Dang rejects a namespace passed as
a value here because the host can't tell which endpoint to use.

In a script, a bare root field or a field selected directly from an import
uses the import in scope where the operation was written. A script can also
select from a namespace passed as an argument or bound to a block local.
The operation captures that namespace's client when it's built, even if the
local changes before `GraphQL.run` or `GraphQL.send`. All root fields of one
operation must use the same receiver.

### Who sends the queries {#web-graphql}

An app compiled to JS sends its queries through the server: the page posts a
query's request to `/graphql/<Import>`, and the server sends it on with the
endpoint and credentials the app's [#dang.toml] configures, which the browser
never sees. The proxy reaches the app's own imports (those its `dang.toml`
declares), takes only the queries and mutations the app describes, in blocks
or as expressions (their documents are fixed when the app is compiled, their
arguments variables), and answers pages of its own origin only. Like any
server holding credentials, it still runs those queries and mutations, with
whatever arguments, for anything that reaches its port: mind who can reach it
before listening beyond `localhost`, the more so for an app that mutates.

The read-only [GitHub dashboard][ghdash] uses the configuration above.
Checking, building or serving it needs access to GitHub's GraphQL endpoint
for schema introspection. The token stays on the host. Set
`GITHUB_GRAPHQL_URL` only for a trusted alternative, since it receives the
same token. With the GitHub CLI signed in, run from the repository root:

```sh
$ GITHUB_TOKEN="$(gh auth token)" dang serve demos/ghdash
```

On the server (`--server`), queries and mutations are sent from where the
runtime is, with no proxy: the client asks the server to perform each such
command, by its id, and no code of the app's ever sends one itself.

### Modules that query {#web-graphql-modules}

A module the app imports may describe queries and mutations of its own, checked against the
schema its own `dang.toml` names. In a web app, the app's host sends them, to the
endpoint the *app's* `dang.toml` configures for that import: credentials are the
app's to give, never a library's. So the app declares every GraphQL import that
its modules use, or `dang serve` refuses it as it loads, in both modes:

```
Users queries Test, which app/dang.toml doesn't declare: add [imports.Test] with the endpoint to use
```

Any query or mutation written in a module counts, whether or not the app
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
can serve the directory, from any path. An app using a library with JavaScript of
its own has a `commands.js` too (see [#web-host-modules], also for loading these
from a page of your own). The build is a production one unless
`--dev` is given. An app that can send GraphQL, a query or a mutation, itself
or through a module it imports, is refused, since its requests need
`dang serve`'s proxy. A GraphQL import that nothing queries is fine, and so is
a module's query that the app never reaches: it isn't in the site.

## The JS backend's contract {#js-contract}

`dang serve` and `dang build` compile a module to JS; `dang` and
`dang serve --server` run it in the interpreter. The two keep to one rule:
**compiled to JS, a program gives the interpreter's answer, or fails
loudly.** It fails at build time, refused as above (see [#web-target]), or as
it runs, stopping with an error that names the JS backend. No `rescue`
catches that error: a rescue's answer would be another answer. A program that
gives another answer in JS, without failing, is a bug in the JS backend.

What it refuses to build, among what it can't compile yet:

- a GraphQL request the program would send itself, with `GraphQL.run` or
  `GraphQL.send`: on the web target GraphQL describes queries and mutations,
  which the host sends, and has the program decode the response
- a `case` or `rescue` pattern whose values JS can't tell from others that may
  reach it: `Int!` where a `Float!` may come too, both numbers in JS; `String!`,
  `ID!` or a custom scalar where another of them may; and one that takes only
  some instances of a generic type, such as `Box[Cat!]!` where a `Box[Animal!]!`
  may come, or `Failure[Int!]!` in a `rescue`, as an object's type arguments
  aren't there to check. Lists, maps and records are told apart by their types,
  as in the interpreter
- a GraphQL import in a block or a type's body, and an assignment through an
  import (`Util.count = 5`)
- reading a scalar declared in a type's body, or what an import there brings in,
  off a value of the type (`Report.answer`), except an imported enum, interface
  or union. An imported type's statics can be read through the type
  (`Report.LibPoint.origin`): as in the interpreter, that is an error until
  something has imported the module: making a `Report` does, and so does an
  import at the top level of any of the program's files, which loads it before
  the program's own code runs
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

The web suite's `tests/web/decoders` holds both to it.

The tests hold the backend to this: `tests/js_conformance.txt` lists every
`tests/test_*.dang` and `tests/test_*` directory module with how it runs in
JS, and `TestJSConformance` fails on one that gives another answer, on one the
build no longer refuses, or refuses for another reason, and on one the file
doesn't list. `hack/js-conformance` regenerates the file.

**One known exception**: what depends on Unicode's tables follows the version
the JS engine has, which may be newer than Go's. Code points and case pairs added
since match a regexp's `\p{…}` classes and case-insensitive letters, change with
`toUpper` and `toLower`, and show unescaped inside a list or record, only in JS.
