\use-plugin{dang}
\literate-fences

# Effects: `emit` and `handle` {#effects}

`raise` stops a computation to report a failure (see [#errors]). `emit`
reports something and carries on: `emit v` hands `v` to the nearest
enclosing handler that takes it, which runs right there, in the middle of the
emitting code, and then that code continues. Listening is optional: with
nobody to take it, the value is dropped. A function's `emits` tells its caller
what can come out of it, so nothing is heard that no signature mentions.

Use it for what a function reports on the side while it computes its result:
every problem a validation finds, progress and log lines, or the commands a
web app's components ask their host to perform (see [#effects-in-web-apps]).

> **Provisional.** Effects are new in v2.6 and not settled yet: rows on block
> parameters and the rules for clauses may change in a later release.

> The examples on this page are live: they share one Dang environment, so
> later snippets use earlier definitions. Each result is computed and baked
> in by the docs build — edit a snippet and hit Run ▶ to replay the page in
> your browser. Blocks that show an error are *supposed* to fail: the build
> verifies the failure the same way it verifies the results.

## Emitting a value

`work` emits two log messages and returns a number. Its caller prints each
message as it arrives, without changing the result:

```dang
type Log {
  msg: String!
}

work(n: Int!): Int! emits Log! {
  emit Log(`start ${n}`)
  let doubled = n * 2
  emit Log(`done ${n}`)
  doubled
}

work(3) handle { l: Log! => print(l.msg) }
```

A caller that isn't interested just calls it:

```dang
work(3)
```

`emit`'s own value is `null`. What it emits must be a non-null value of a
named type: handlers match values by their type, so give each kind of thing
emitted a type of its own, which can hold any data:

```dang-failure
emit ["start", "done"]
```

## Declaring what comes out with `emits`

What a function may emit to its caller is its *row*, written after its result
type: `emits Log!`, or `emits Tick! | Log!` for several. An `emit` in a
function that no handler there takes must be declared:

```dang-failure
quietWork(n: Int!): Int! {
  emit Log(`working on ${n}`)
  n
}
```

An `emit` outside any function has no caller to hear of it, so one no handler
takes is an error too.

A row is a permission, not a promise: the function may emit any number of
those, or none. Rows are declared, never inferred from the body, but a method
declaring none takes the row of the interface member it implements (see
[#effects-in-web-apps]). A method's
row must fit that of every member it implements, so calls through the interface
and on the type itself hear the same. A method more general than its member may
not say what a type in that row is: with `send(x: a!, y: a!): Int! emits
Log[a!]!` implemented by `send(x: b!, y: c!): Int!`, it could be a `Log[b!]!` or
a `Log[c!]!`. Emitting or calling what emits a `Log` there is an error until it
is handled or the method declares a row.

### What a call emits stops unless it's declared

A function answers for what it emits, not for what everything it calls might.
When a call in it emits something that nothing in the function handles, its own
row decides: if it lists the type, the value goes on to the caller, as it is;
if not, it stops there. That's no error, and there is nothing to write for it:

```dang
type Progress {
  name: String!
}

download(name: String!): Int! emits Progress! {
  emit Progress(name)
  name.length
}

fetchData(name: String!): Int! { download(name) }

fetchLoudly(name: String!): Int! emits Progress! { download(name) }

{
  fetchData("quiet")
  fetchLoudly("loud")
} handle { p: Progress! => print(p.name) }
```

So `download` can start reporting progress without a change to `fetchData`, and
no handler further out can start hearing from inside `fetchData` unless
`fetchData` says so. The cost is that an ordinary function in between silently
stops what you meant to deliver: when an emission goes missing, look for the
function on its way that doesn't declare it.

A row lists types by their declaration, not their name: two modules each
declaring `type Note` declare two types. Of a generic type it lists one
instance, and what a call emits of that type must fit it, by variance (see
[#declared-variance]): of a `Cmd[m]` that only gives an `m`, a `Cmd[At!]!` goes
out through `emits Cmd[Msg!]!` when `At` is a member of `Msg`. One that doesn't
fit is an error rather than dropped, since the function did say it emits
`Cmd`s:

```dang-failure
type Box[a] {
  item: a
}

boxed(n: Int!): Int! emits Box[Int!]! {
  emit Box(n)
  n
}

text(n: Int!): Int! emits Box[String!]! { boxed(n) }
```

An interface or union in a row is a type like the others: a call's
`DownloadProgress!` doesn't go out through `emits Progress!` because it has
`Progress`'s fields. Emit it as one, `emit (p :: Progress!)`.

## Handling with `handle`

`expr handle { x: T! => … }` runs its clause for each `T!` that
`expr` emits, synchronously, and its value is `expr`'s. A clause runs where
the `handle` is written, so it can read and write the enclosing code's
locals:

```dang
report(n: Int!): String! {
  let lines: [String!]! = []
  let result = work(n) handle {
    l: Log! => lines += [l.msg]
  }
  `${result}: ${lines.join(", ")}`
}

report(5)
```

One `handle` can have several clauses. What none of them takes goes on outward,
to the handlers around it, and then to the function's row; what one takes goes
no further:

```dang
type Tick {
  n: Int!
}

both(n: Int!): Int! emits Tick! | Log! {
  emit Tick(n)
  work(n)
}

both(1) handle {
  t: Tick! => print(`tick ${t.n}`)
} handle {
  l: Log! => print(l.msg)
}
```

Clauses are the type patterns of a `case` (see [#interfaces-unions]), and match
the same way: the first that takes the value runs, so put specific ones before
broad ones. A type takes its own values, an interface those with its fields,
declared or not, and a union its members':

```dang
interface Percent {
  percent: Int!
}

type Download {
  percent: Int!
  url: String!
}

type Build {
  percent: Int!
}

deploy: Int! emits Download! | Build! {
  emit Download(50, "dang.dev")
  emit Build(100)
  1
}

deploy handle {
  d: Download! => print(`${d.url}: ${d.percent}%`)
  p: Percent! => print(`${p.percent}%`)
}
```

Unlike a `case`, a `handle` needn't cover everything, and has no `else`. A
clause that can never run is an error, as when the handled code calls only
functions that don't say they emit its type:

```dang-failure
fetchData("x") handle { p: Progress! => print(p.name) }
```

A pattern on a generic type may leave out its arguments, here as in a `case`:
`cmd: Cmd! => …` has those of what the handled code emits. This takes a type
that says them: where it doesn't, or says two that don't go together, the
pattern is an error. Unlike a `case`, a `handle` has one clause for all of a
generic type's instances (see [#generic-patterns]).

`handle` is postfix, at `rescue`'s precedence (see [#errors]), and the two
chain. After an `emit` it belongs to the value: `emit x handle { … }` handles
what computing `x` emits, and then emits it. To handle the emit itself, write
`(emit x) handle { … }`.

### What a clause can do

A clause's value is dropped. Besides writing locals, a clause can:

- `emit`, to the handlers around the `handle` (not to itself): the same value
  again, or another in its place. The function's row covers it like any
  `emit`;
- `raise`, which unwinds from the `emit` that ran it, out through the
  emitting code. That stops it at the first value, where `emit` alone never
  does. A `rescue` in the emitting code, around the `emit`, catches it too.

So one validation serves both callers that want every problem and callers
that want to stop at the first:

```dang
type Invalid implements Error {
  field: String!
  message: String!
}

check(field: String!, ok: Boolean!, message: String!): Boolean! emits Invalid! {
  if (!ok) {
    emit Invalid(field, `${field} ${message}`)
  }
  ok
}

validate(name: String!, age: Int!): String! emits Invalid! {
  check("name", name != "", "is required")
  check("age", age >= 13, "must be at least 13")
  name
}

let every = {
  let messages: [String!]! = []
  validate("", 9) handle { e: Invalid! => messages += [e.message] }
  messages
}

let first = validate("", 9) handle {
  e: Invalid! => raise e
} rescue {
  e: Invalid! => e.message
}

{{ every, first }}
```

A clause runs in the middle of the code that emitted, which carries on
afterwards, so it can't `return`, `break` or `continue` out of itself:

```dang-failure
firstProblem(name: String!, age: Int!): String {
  validate(name, age) handle {
    e: Invalid! => return e.message
  }
  null
}
```

For the same reason, a clause that sets a local to `null` ends a null check
made on it before an emit, and the checker says so where the checked local
is used. An emit that leaves a nested function through its row may run such a
clause of any caller's, so a check that function makes on an enclosing local
that is assigned anywhere doesn't hold past the emit: check again after it, or
bind the checked value with `let`.

## Emitting from blocks

Blocks declare no row, and aren't a stop on the way: what a block emits, or
calls that emits, is the function's it is written in. It goes to the handlers
around the call it's passed to, whatever the function called has handlers or a
row for:

```dang
validateTags(tags: [String!]!): Boolean! emits Invalid! {
  tags.each { t => check("tags", t == t.toLower, `must be lowercase: ${t}`) }
  true
}

validateTags(["ok", "Loud"]) handle { e: Invalid! => print(e.message) }
```

That holds only while the call runs. **A block can use the context of its
caller; a captured function must be able to stand on its own.** Using a
function as a value, rather than calling it, captures it: it could then run
after its handlers are gone, so it can't emit, whatever is around it, even
passed straight to a call. Call it in a block instead:

```dang-failure
[1, 2].each { n => work(n) } handle { l: Log! => print(l.msg) }
let later = &work
```

The same goes for a block passed to a function that captures it, and for what
is around the block besides handlers: it can't write that, or `return` out of
it (see [#impure-closures]). `press` below only calls its block, and `onClick`
keeps it:

```dang
type Button {
  &click(n: Int!): Int! = { n => n }

  press(&f(n: Int!): Int!): Int! { f(1) }

  onClick(&f(n: Int!): Int!): Button! {
    self.click = &f
    self
  }
}

let button = Button
button.press { n => work(n) } handle { l: Log! => print(l.msg) }
```

```dang-failure
button.onClick { n => work(n) } handle { l: Log! => print(l.msg) }
```

Only calling a declared function itself tells what it does with its block. A
function value could be any function, and so could an interface's method, or a
block parameter that takes a block itself, so what they are passed must be able
to stand on its own. A block handling what it emits is:

```dang
let on = &button.press
on { n => work(n) handle { l: Log! => print(l.msg) } }
```

```dang-failure
on { n => work(n) } handle { l: Log! => print(l.msg) }
```

What a block emits never reaches the function it's passed to, so a `handle`
around calling a block parameter has nothing to take:

```dang-failure
quietly(&body: Int!): Int! {
  body handle {
    l: Log! => null
  }
}
```

Nothing may emit, itself or by what it calls, in a type's field defaults, which
run whenever its values are made, in an argument's default, which no row
covers, or in a `{{ }}` field, which runs concurrently with the others (see
[#concurrent-fields]). Handle it there instead:

```dang
{{
  a: work(1) handle { l: Log! => null },
  b: work(2) handle { l: Log! => null },
}}
```

## In web apps {#effects-in-web-apps}

A web app's components (see [#web-apps]) emit their effects. Web's
`Component[m]` declares `update(msg: m): Component[m]! emits Cmd[m]!`: a
`Cmd[m]` is a command for the host to perform, such as storing a value,
which can send a message of type `m` or discard the outcome (see [#web-tasks]). A method implementing an
interface member that declares a row takes that row when it declares none,
so `update` here may emit `Cmd[Increment!]`:

```dang
import HTML
import Web

type Increment {
}

type Counter implements Component[Increment!] {
  count: Int! = 0

  update(msg: Increment!): Counter! {
    count += 1
    emit saveItem("count", `${count}`).discard
    self
  }

  view: View[Increment!]! { p("clicked ${count} times", onClick: Increment) }
}

start(Counter, init: Increment).sent.map { s => s.cmd.args }
```

A `Cmd[m]` only gives an `m`, so it is covariant (see [#declared-variance]): a
`Cmd[Saved!]!` may go where a `Cmd[Msg!]!` is declared, when `Saved` is a member
of the union `Msg`. A parent component's `update` may only emit commands for
its own messages, so a child's commands are an error there, with a hint:

```dang-failure
type At {
  i: Int!
  msg: Increment!
}

type Careless implements Component[At!] {
  kids: [Counter!]! = [Counter, Counter]

  update(msg: At!): Careless! {
    kids = kids.map { k, i => if (i == msg.i) { k.update(msg.msg) } else { k } }
    self
  }

  view: View[At!]! { div { kids.map { k, i => embedView(k) { m => At(i, m) } } } }
}
```

The parent handles them and emits each as its own, with `Cmd`'s `map`. A
clause type written without type arguments, `cmd: Cmd!`, takes them from what
the handled code emits, here a `Cmd[Increment!]`:

```dang
type At {
  i: Int!
  msg: Increment!
}

type Pair implements Component[At!] {
  kids: [Counter!]! = [Counter, Counter]

  update(msg: At!): Pair! {
    kids = kids.map { k, i =>
      if (i == msg.i) {
        k.update(msg.msg) handle {
          cmd: Cmd! => emit cmd.map { m => At(i, m) }
        }
      } else {
        k
      }
    }
    self
  }

  view: View[At!]! { div { kids.map { k, i => embedView(k) { m => At(i, m) } } } }
}

start(Pair, init: At(1, Increment)).sent.length
```

The runtime that `start` makes handles what the app's `update` emits, and
hands the commands to its host. An interface member's row also bounds its
implementations: a method's row, declared or taken, must fit the row of every
member it implements.

## Current limits

- a clause can't `return`, `break` or `continue` out of itself (a `loop`
  inside it can `break`)
- a block parameter can't declare a row, so a function can't handle what its
  block emits
- a block passed to an interface's method or a function value can't emit,
  whatever the function called does with it
- a block field can't declare a row, so the function it holds can't emit
- what is emitted finds its handler by its type constructor, so a row or a
  `handle` takes one type for each: `emits Cmd[A!]! | Cmd[B!]!` is an error (`emits
  A.Note! | B.Note!`, two modules' types of one name, is not)
- nothing may emit past a field default, an argument's default or a `{{ }}`
  field, and a type's or scalar's `new()`, which can't declare a row, may not
  let out an `emit` of its own (what it calls emits stops there)
- nothing warns of an emission that stops at a function in between
