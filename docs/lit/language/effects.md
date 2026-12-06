\use-plugin{dang}
\literate-fences

# Effects: `emit`, `handle` and `collect` {#effects}

`raise` stops a computation to report a failure (see [#errors]). `emit`
reports something and carries on: `emit v` hands `v` to the nearest
enclosing handler for its type, which runs right there, in the middle of the
emitting code, and then that code continues. A handler is a `handle`, which
runs a clause for each value, or a `collect`, which gathers the values into a
list. What a function lets out without handling it, it declares on its
signature with `emits`, so every emit is known to reach a handler.

Use it for what a function reports on the side while it computes its result:
every problem a validation finds, progress and log lines, or the commands a
live app's components ask their host to perform (see [#effects-in-live-apps]).

> **Provisional.** Effects are new in v2.6 and not settled yet: rows on block
> parameters, how handlers match values, and the rules for clauses may change
> in a later release.

> The examples on this page are live: they share one Dang environment, so
> later snippets use earlier definitions. Each result is computed and baked
> in by the docs build — edit a snippet and hit Run ▶ to replay the page in
> your browser. Blocks that show an error are *supposed* to fail: the build
> verifies the failure the same way it verifies the results.

## Emitting and collecting

`collect T! { body }` runs `body` and is the `[T!]!` of the values of `T` it
emits, in order; the body's own value is dropped:

```dang
type Log {
  msg: String!
}

work(n: Int!): Int! emits Log {
  emit Log(`start ${n}`)
  let doubled = n * 2
  emit Log(`done ${n}`)
  doubled
}

collect Log! { work(3) }.map { l => l.msg }
```

`emit`'s own value is `null`. What it emits must be a non-null value of a
named type: handlers match values by their type, so give each kind of thing
emitted a type of its own:

```dang-failure
collect Log! { emit ["start", "done"] }
```

A type is its declaration, not its name: two modules each declaring `type
Note` declare two types, and a handler for one takes none of the other's.

## Declaring rows with `emits`

What a function may emit without handling it is its *row*, written after its
result type: `emits Log`, or `emits Tick | Log` for several. Rows are
declared, never inferred from the body (a method can also take its row from
the interface member it implements: see [#effects-in-live-apps]). A function
that lets an emit out without declaring it is an error at the emit, which
names the declaration to add:

```dang-failure
quietWork(n: Int!): Int! {
  emit Log(`working on ${n}`)
  n
}
```

A call passes the callee's row on, so a function calling `work` declares
`emits Log` too, or handles the `Log`s. An emit that nothing handles is an
error where it gets out:

```dang-failure
work(1)
```

Every check is made on the spot, at the emit or the call, against the nearest
handler or declared row around it.

## Handling with `handle`

`expr handle { x: T! => … }` runs its clause for each value of `T` that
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

One `handle` takes several types, a clause each. Types it has no clause for
go on outward, to the next handler for them; of two handlers for the same
type, the innermost takes it:

```dang
type Tick {
  n: Int!
}

both(n: Int!): Int! emits Tick | Log {
  emit Tick(n)
  work(n)
}

collect Log! {
  both(1) handle {
    t: Tick! => print(`tick ${t.n}`)
  }
}.length
```

`handle` is postfix, at `rescue`'s precedence (see [#errors]), and the two
chain.

### What a clause can do

A clause's value is dropped. Besides writing locals, a clause can:

- `emit`, to the handlers around the `handle` (not to itself), say to
  relay a value as another type;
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

check(field: String!, ok: Boolean!, message: String!): Boolean! emits Invalid {
  if (!ok) {
    emit Invalid(field, `${field} ${message}`)
  }
  ok
}

validate(name: String!, age: Int!): String! emits Invalid {
  check("name", name != "", "is required")
  check("age", age >= 13, "must be at least 13")
  name
}

let every = collect Invalid! { validate("", 9) }.map { e => e.message }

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
is used.

## Emitting from blocks

A block declares no row of its own. Unless the parameter it's passed for
declares one (see below), what a block emits counts against the function it
is written in, and goes to the handlers around the call it's passed to:

```dang
validateTags(tags: [String!]!): Boolean! emits Invalid {
  tags.each { t => check("tags", t == t.toLower, `must be lowercase: ${t}`) }
  true
}

collect Invalid! { validateTags(["ok", "Loud"]) }.map { e => e.message }
```

That holds only while the call runs. A block that emits can only be called, or
passed to be called; it can't be stored, returned or put in a collection,
where it could run after its handlers are gone. The same goes for a block
passed to a function that stores it (see [#impure-closures]):

```dang-failure
type Button {
  click: Int! { 0 }

  onClick(&f: Int!): Button! {
    self.click = &f
    self
  }
}

collect Log! { Button.onClick { work(1) } }
```

A block parameter without a row can't be handled by its function either:
calling it inside a `handle` of its own is an error, since that `handle`
would take the values before the caller's handlers:

```dang-failure
quietly(&body: Int!): Int! {
  body handle {
    l: Log! => null
  }
}
```

### Rows in function types

A function's declared row is part of its type, and so is one declared on a
block parameter: `&f(x: T): U emits Log`. A block passed for such a
parameter may emit only that row, and its emits go wherever it is called,
not to the handlers around the call it's passed to. So it can be stored, as
a function with a declared row can (`&work`): whoever calls it handles the
row, and a function type fits another only where that one declares the row
too.

```dang
type Later {
  run: Int! emits Log { 0 }

  doing(&f: Int! emits Log): Later! {
    self.run = &f
    self
  }
}

let later = Later.doing { work(2) }
collect Log! { later.run }.map { l => l.msg }
```

The function holding such a parameter can handle what it emits:

```dang
quietly(&body: Int! emits Log): Int! {
  body handle {
    l: Log! => null
  }
}

quietly { work(4) }
```

Nothing may emit past a type's field defaults, which run whenever its values
are made, or a `{{ }}` field, which runs concurrently with the others (see
[#concurrent-fields]). Handle inside the field instead:

```dang
let logs = {{
  a: collect Log! { work(1) },
  b: collect Log! { work(2) },
}}

[logs.a.length, logs.b.length]
```

## In live apps {#effects-in-live-apps}

A live app's components (see [#web-apps]) emit their effects. Live's
`Component[m]` declares `update(msg: m): Component[m]! emits Cmd[m]`: a
`Cmd[m]` is a command for the host to perform, such as storing a value,
whose answer comes back as a message of type `m`. A method implementing an
interface member that declares a row takes that row when it declares none,
so `update` here may emit `Cmd[Increment!]`:

```dang
import HTML
import Live

type Increment {
}

type Counter implements Component[Increment!] {
  count: Int! = 0

  update(msg: Increment!): Counter! {
    count += 1
    emit saveItem("count", `${count}`)
    self
  }

  view: Node[Increment!]! { button(`${count}`, on: [onClick(Increment)]) }
}

collect Cmd[Increment!]! { Counter.update(Increment) }.map { c => c.args }
```

A row's type arguments are checked by assignability, so `Cmd`'s `+m`
(covariant, see [#declared-variance]) lets a `Cmd[Saved!]` go where a
`Cmd[Msg!]` is declared, when `Saved` is a member of the union `Msg`. A parent
component's `update` may only emit commands for its own messages, so a child's
commands are an error there, with a hint:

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

  view: Node[At!]! { div { kids.map { k, i => embedView(k) { m => At(i, m) } } } }
}
```

The parent handles them and emits each as its own, with `Cmd`'s `map`. A
clause type written without type arguments, `cmd: Cmd`, takes them from what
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
          cmd: Cmd => emit cmd.map { m => At(i, m) }
        }
      } else {
        k
      }
    }
    self
  }

  view: Node[At!]! { div { kids.map { k, i => embedView(k) { m => At(i, m) } } } }
}

collect Cmd[At!]! { Pair.update(At(1, Increment)) }.length
```

The runtime that `start` makes handles what the app's `update` emits, and
hands the commands to its host. An interface member's row also bounds its
implementations: a method's row, declared or taken, must fit the row of every
member it implements.

## Current limits

- a clause can't `return`, `break` or `continue` out of itself (a `loop`
  inside it can `break`)
- handlers match a value by its type constructor, not its type arguments, so
  a row or a `handle` takes one type per type constructor: `emits Cmd[A!] |
  Cmd[B!]` is an error (`emits A.Note | B.Note`, two modules' types of one
  name, is not)
- nothing may emit past a field default or a `{{ }}` field
