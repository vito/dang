\use-plugin{dang}
\literate-fences

# Generics and variance {#generics}

A function, a method, or a `type`, `interface` or `union` can take type
parameters: single lowercase letters standing for types that each use
picks. The checker infers them where it can. A generic type's parameter may
also declare a variance, which decides when one instance of the type fits
another.

> The examples on this page are live: they share one Dang environment, so
> later snippets use earlier definitions. Each result is computed and baked
> in by the docs build — edit a snippet and hit Run ▶ to replay the page in
> your browser. Blocks that show an error are *supposed* to fail: the build
> verifies the failure the same way it verifies the results.

## Type variables {#type-variables}

A single lowercase letter (`a`, `b`) in a signature is a type variable. It
stands for whatever type the caller passes, and is inferred at each call:

```dang
pair(x: a): [a]! { [x, x] }

[pair(1), pair(2)]
```

```dang
pair("hi")
```

A type variable is opaque. The function can pass the value along, return
it, or compare it with `==` and `!=`, but nothing else:

```dang-failure
doubled(x: a): a { x * 2 }
```

Use a concrete type (here `Int!`) if the body needs to operate on the value,
or bound the type variable: by `Ordered` to compare values, by `Numeric` to
do arithmetic on them.

### An `a`, or nothing {#optional-type-variable}

A parameter `x: a` takes an `a`, so a call must pass it. It may pass `null`,
where `a` may be null, but it can't leave `x` out:

```dang-failure
pair()
```

That's decided by the signature, not by what `a` turns out to be: on a
`[Int]!`, `.contains()` is as much an error as on an `[Int!]!`, though `null`
would do for its `element: a`. Having a required parameter, a bare `pair` or
`xs.contains` is a reference to the function, not a call of it (see
[#fields-functions]).

A parameter `x: a = null` instead takes an `a`, or nothing: leaving it out,
or passing `null`, says nothing of `a`, and an argument that may be null
makes `a` what it is when it isn't null. The body sees `x` as possibly null,
so it checks it before using it as an `a`:

```dang
listed(x: a = null): [a]! { if (x == null) { [] } else { [x!] } }

let none: [Int!]! = listed
[none, listed(1)]
```

Returning `x` itself as an `a` is an error: a caller leaving it out may pick
a non-null `a`.

```dang-failure
opt(x: a = null): a { x }
```

Where it needs an `a`, the body falls back on one it has. In a method, that
may be a value of its generic type's own parameter:

```dang
type Countdown[t] {
  held: t

  again(n: Int!, v: t = null): t {
    if (n > 0) { again(n: n - 1) } else { v ?? held }
  }
}

Countdown(1).again(3)
```

A parameter with a default that is an `a`, `x: a = held`, takes an `a` or
nothing from its callers just the same. But as leaving it out, or passing
`null`, selects the default, the body sees `x` as an `a`:

```dang
type Shelf[t] {
  held: t

  take(x: t = held): t { x }

  get(x: t): t { x }
}

let shelf = Shelf(3)
let nobody: Int = null

[shelf.take, shelf.take(nobody), shelf.take(5)]
```

So `&shelf.take` is an `(x: Int): Int!`, where `&shelf.get` is an
`(x: Int!): Int!`. A function that needs its argument can't replace one whose
callers may leave it out:

```dang-failure
let swapped = &shelf.take
swapped = &shelf.get
```

The same goes for a generic type's constructor, where a field is declared
`x: a = y`.

A signature that writes `a!` somewhere has `a!` for the non-null values, so
its bare `a` may be null, for the caller and in the body alike. The body may
then produce null where an `a` is wanted, and callers get a possibly-null
result:

```dang
firstOf(xs: [a!]!): a { if (xs.length > 0) { xs[0] } else { null } }

[firstOf([1]), firstOf([] :: [Int!]!)]
```

Otherwise a bare `a` may be a non-null type, and nothing possibly null is an
`a`, however it was built:

```dang-failure
withNull(x: a): [a]! { if (x != null) { [x, null] } else { [x] } }
```

That includes a signature that writes `a!` but also uses `a` where it must
be exactly the type the caller picks: in a generic type's arguments, in any
form (`Wrap[a]`, `Wrap[a!]`), or bare anywhere in a `{{ }}` record's fields
(`{{v: a}}`, `{{vs: [a]!}}`; a field written `a!` still writes `a!`). There
`a` may be non-null, so nothing possibly null is an `a`:

```dang-failure
type Wrap[a] {
  value: a
}

firstOr(xs: [a!]!, w: Wrap[a]!): a {
  if (xs.length > 0) { xs[0] } else { null }
}
```

This holds across an interface too: an implementation whose signature
writes `b!` (even in an extra optional parameter) only implements an
interface method that writes its variable non-null as well.

### Type parameters, `Ordered` and `Numeric` {#type-params}

A function or method may list its type parameters after its name. Without
the list they are implicit, as above; with it, the list must declare every
type variable the signature uses, each once, and use every one it declares:

```dang
second[a, b](x: a!, y: b!): b! { y }

second(1, "two")
```

A parameter may be bounded by `Ordered`, the types whose values have an
order: `Int!`, `Float!`, `String!`, `Boolean!`, enums (in declaration order),
custom scalars, and lists and `{{ }}` records of those, compared element by
element. These are exactly what `<`, `>`, `<=` and `>=` compare and what
`.sort` and `.sortBy` order (see [#collections]). In the body, values of a
bounded `a!` compare, and the function can pass them on to another
`Ordered`-bounded one:

```dang
insert[a: Ordered](xs: [a!]!, x: a!): [a!]! {
  xs.takeWhile { y => y <= x } + [x] + xs.dropWhile { y => y <= x }
}

insertionSort[a: Ordered](xs: [a!]!): [a!]! {
  xs.reduce([]) { acc, x => insert(acc, x) }
}

{{ints: insertionSort([3, 1, 2]), lists: insertionSort([[2], [1, 9]])}}
```

The bound is on the type, not its nullability: `a: Ordered` stands for `T`
or `T!` for any Ordered `T!`, so write `a!` for the values you compare. A
bare `a` may be null, and `<` refuses it.

Each call checks the bound where the type is supplied, so a key with no
order is an error at the block returning it:

```dang
mySortBy[a, k: Ordered](xs: [a!]!, &key(item: a!): k!): [a!]! {
  xs.sortBy { x => key(x) }
}

type Point {
  x: Int!
}
```

```dang
mySortBy([Point(2), Point(1)]) { p => p.x }.map { p => p.x }
```

```dang-failure
mySortBy([Point(2), Point(1)]) { p => p }
```

A call that leaves the type unknown (`insertionSort([])`) keeps the bound on
it until something learns the type, and checks it there. Inside a generic
body, an unbounded type variable has no order, and comparing its values is an
error that says to declare the bound:

```dang-failure
smaller[a](x: a!, y: a!): a! {
  if (x < y) { x } else { y }
}
```

`Ordered` is a constraint, not a type: `x: Ordered!` is an error.

The other bound is `Numeric`: the number types, `Int!` and `Float!`. Values
of a `Numeric`-bounded `a!` take `+`, `-`, `*`, `/`, `%` and unary `-`, so
you can write your own folds:

```dang
mySum[a: Numeric](xs: [a!]!, zero: a!): a! {
  xs.reduce(zero) { acc, x => acc + x }
}

{{ints: mySum([1, 2, 3], 0), floats: mySum([0.5, 0.25], 0.0)}}
```

The result follows the numbers, as it does without a type variable: `a!`
with `a!` or with an `Int!` is `a!` (Int with Int stays Int, so `/` divides
Ints), and anything with a `Float!` is `Float!`:

```dang
mean[a: Numeric](xs: [a!]!): Float! {
  xs.reduce(0.0) { acc, x => acc + x } / xs.length
}

mean([1, 2])
```

Only the numeric `+` applies — a `Numeric` value doesn't concatenate with a
string — and two different `Numeric` parameters don't mix, since one might
be an Int and the other a Float. An unbounded variable's arithmetic is an
error that says to declare the bound:

```dang-failure
plus[a](x: a!, y: a!): a! { x + y }
```

Bounds combine with `&`: `[a: Ordered & Numeric]` both compares and adds,
and compares with number literals the way it adds with them:

```dang
abs[a: Ordered & Numeric](x: a!): a! {
  if (x < 0) { -x } else { x }
}

{{int: abs(-3), float: abs(-2.5)}}
```

`.sum` on lists is bounded by `Numeric` (see [#collections]).

## Generic types {#generic-types}

A `type` takes type parameters in brackets after its name. Its fields and
methods use them, and a method may add type parameters of its own, picked
per call:

```dang
type Box[a] {
  value: a

  map[b](&fn(value: a): b): Box[b]! { Box(fn(value)) }
}

let one = Box(1)

[one.value, one.map { n => n * 10 }.value]
```

The constructor infers the type arguments from what it's given: `one` is a
`Box[Int!]!`. To pick them yourself, annotate where the value goes:

```dang
let nothing: Box[Int]! = Box(null)

nothing.value
```

Written as a type, a generic type always takes its arguments, as many as it
declares:

```dang-failure
showBox(b: Box!): String! { toString(b.value) }
```

A type's parameters take bounds as a function's do (see [#type-params]),
and its members may then use them:

```dang
type Ranked[a: Ordered] {
  value: a!

  above(other: a!): Boolean! { value > other }
}

Ranked("b").above("a")
```

A type's parameters aren't in scope in its statics (`self { … }`): a
static's type variables are its own.

## Types declared in generic code {#generic-local-types}

A type declared in a generic function's body may use the function's type
variables. It is then a different type for each choice of them, as if it
took them as parameters of its own, and within one call it works like any
other type:

```dang
labelled[a](xs: [a!]!): [String!]! {
  type Numbered {
    n: Int!
    item: a!

    label: String! { `${n}: ${item}` }
  }
  let rows = []
  xs.each { x => rows += [Numbered(rows.length + 1, x)] }
  rows.map { r => r.label }
}

[labelled(["a", "b"]), labelled([1.5])]
```

Its values belong to the call that made them. A binding declared outside the
function can't hold one, however it is held (in a list, a record, a function
taking it), since another call, with another `a`, would read it as its own:

```dang-failure
remember: Int! {
  let seen = []
  keep[a](x: a!): Int! {
    type Seen {
      item: a!
    }
    seen += [Seen(x)]
    seen.length
  }
  keep(1) + keep("s")
}
```

A value can still leave its call as an interface declared outside the
function: returned as one, say. (A union declared outside can't list the
type, which is only in scope in the function.) It can't be matched back,
though. A `case` or `rescue` pattern on the function's own type is refused
where the operand's type is declared outside it, since an earlier call may
have left one of its values there, and a value doesn't carry the call that
made it.

The same goes for a type declared in a generic type's body or methods: it is
a different type for each choice of the generic type's parameters. The
generic type's own code may use it freely, on its own instance: a `Box[t]`,
in `Box`'s methods. An instance for other arguments reads its members' types
for those arguments (`[t!]!` is a `Box[Int!]`'s `[Int!]!`), which a type
declared inside doesn't show, so:

- a field of the generic type can't hold one;
- a method that takes or returns one can't be used through an instance for
  other arguments, or from outside the generic type at all.

All of this holds whether or not the type's fields mention a type variable:
its methods may use the call's values all the same.

For now, a type declared in a generic type can't have statics (a `self { … }`
block), and a scalar declared in one can't have a body. Those are kept once
for the declared type, where each instance of the generic type declares its
own, so one instance would read what another stored:

```dang-failure
type Vault[t] {
  held: t!

  type Slot {
    self {
      pub first = held
    }
  }

  first: t! { Slot.first }
}
```

Declare such a type outside the generic one, or make what it shares members
of the generic type. The generic type's own statics are fine: they belong to
its name, not to an instance.

## Inference, and when to annotate {#generic-inference}

A call infers its type arguments from its arguments. Where a type is
expected of the call — a typed `let`, a parameter, a declared result, an
element of a list, a field of a record or an arm of an `if` or `case` that
has one, a `::` hint —
it pins the arguments first. That is how calls building different members of
a union all make one type. Here `Note` is invariant (see
[#declared-variance]), so a `Note[Add!]` is no `Note[Msg!]`, and the
annotation is what makes both calls build a `Note[Msg!]`:

```dang
type Add {
  amount: Int! = 1
}

type Toggle {
  index: Int!
}

union Msg = Add | Toggle

type Note[m] {
  msg: m
}

note[m](msg: m): Note[m]! { Note(msg) }

let notes: [Note[Msg!]!]! = [note(Add), note(Toggle(1))]

notes.length
```

An unannotated `let` is typed by its initializer alone, so the same list
pulled out into a local has no type for its elements to share:

```dang-failure
let loose = [note(Add), note(Toggle(1))]
```

Annotate where a value starts out, too, when nothing else tells its type.
An empty list has none of its own, so a `reduce` starting from `[]` can't
read its elements' fields yet; write `reduce([] :: [T!]!)`.

For message types like `Note`, declaring the parameter covariant (next)
makes `loose` fine as it is: a `Note[Add!]` built on its own would then be a
`Note[Msg!]` too.

## Variance {#declared-variance}

A type parameter is *invariant* unless it says otherwise: two instances of a
generic type fit each other only when their type arguments are the same.
A note made on its own is a `Note[Add!]`, and stays one:

```dang-failure
let added = note(Add)
let general: Note[Msg!]! = added
```

That's often too strict for message types, where a value built for one
message should fit wherever the union is expected. Mark the parameter `+`
to make it *covariant*: a `Cmd[Add!]` is then a `Cmd[Msg!]`, as an `Add!`
is a `Msg!`. Here a command carries a decoder turning a host's result into
a message:

```dang
type Cmd[+m] {
  name: String!

  decode(result: String!): m { raise "${name} has no answer" }

  decoding(&f(result: String!): m): Cmd[m]! {
    self.decode = &f
    self
  }
}

ask[m](name: String!, &f(result: String!): m): Cmd[m]! {
  Cmd(name).decoding { r => f(r) }
}

let adding = ask("add") { r => Add(r.length) }
let general: Cmd[Msg!]! = adding

let cmds = [adding, ask("toggle") { r => Toggle(0) }]
cmds.map { c => c.name }
```

Covariant instances join where their arguments do: `cmds` is a
`[Cmd[Msg!]!]!`, with no annotation. Nullability varies too: a
`Cmd[Add!]` is a `Cmd[Add]`. The reverse doesn't hold:

```dang-failure
let back: Cmd[Add!]! = general
```

Functions are type arguments like any other. `&shelf.take`, which has a
default for its argument, and `&shelf.get`, which needs one, have different
types (see [#optional-type-variable]), so an invariant type holding one has no
type in common with one holding the other:

```dang-failure
type Pinned[a] {
  value: a
}

[Pinned(&shelf.take), Pinned(&shelf.get)]
```

With a `+a`, the two join as the functions do, at a function that needs its
argument:

```dang
type Holds[+a] {
  value: a
}

[Holds(&shelf.take), Holds(&shelf.get)].map { h => h.value(5) }
```

A parameter marked `-` is *contravariant*, the other way round: a
`Logger[Msg!]`, which logs any message, is a `Logger[Add!]`:

```dang
type Logger[-m] {
  prefix: String!

  log(msgs: [m!]!): String! { "${prefix}: ${msgs.length} messages" }
}

let anyLogger: Logger[Msg!]! = Logger("app")
let addLogger: Logger[Add!]! = anyLogger

addLogger.log([Add, Add])
```

A type may mix them (`type Step[+s, m]`). `type`, `interface` and `union`
parameters take a variance; a function's don't, since they are picked per
call.

### What the checker enforces {#variance-rules}

A declared variance is checked against every member as its readers see it.
A `+a` may only be produced: in field types, method results, and the
arguments of a block a method takes. A `-a` may only be consumed: in
arguments, and in a block argument's result. A generic type holding the
parameter passes it on with its own variance, and an invariant one fits
neither:

```dang-failure
type Outbox[-m] {
  last: m
}
```

```dang-failure
type Feed[+m] {
  latest: Note[m]!
}
```

Writing a field doesn't count against covariance: a write makes a copy at
the writer's static type (see [#copy-on-write]), which no one holding the
narrower instance sees. So `general.name = "x"` is fine, and so is `decoding`
writing `decode` on its copy of `self`.

### Sealed methods {#sealed-methods}

`decoding` takes an `m` (as its block's result), against `Cmd`'s
covariance. In a `type` that is allowed, but the method is *sealed*: it can't
be reassigned, from outside or from the type's own code. The method as
declared is safe: it is written for every `m`, and only builds a new value.
A replacement could be written for `Cmd[Add!]` alone, and then be handed a
block making a `Toggle` through the same value seen as a `Cmd[Msg!]`:

```dang-failure
let rewired = {
  let c: Cmd[Msg!]! = adding
  let other(&f(result: String!): Msg!): Cmd[Msg!]! { Cmd("other") }
  c.decoding = &other
  c
}
```

`decode` only produces an `m`, so it stays assignable. The rule mirrors for
`-a`: a method producing it is sealed. A field holding a function value is
data, not the type's own code, so it can't be sealed: a field that goes
against the variance is an error. So is any member of an interface that
does, since its implementations are what run:

```dang-failure
interface Source[+a] {
  get: a
  put(x: a): Source[a]!
}
```

Types that declare no variance seal nothing.

## Generic interfaces and unions {#generic-interfaces}

An interface takes type parameters as a type does. An implementation
implements one instance of it, for its own parameters or for concrete
types:

```dang
interface Container[a] {
  item: a
}

type Crate[a] implements Container[a] {
  item: a
}

type IntCrate implements Container[Int!] {
  item: Int!
}

let crates: [Container[Int!]!]! = [Crate(1), IntCrate(2)]

crates.map { c => c.item }
```

An `implements` clause doesn't introduce type variables. Even inside a
function with parameter `a`, use `type Local[t] implements Container[t]`,
not `type Local implements Container[a]`: a value can outlive the call,
so `Local` alone can't determine which `a` it implements.

An implemented interface must also respect the implementer's declared
variance. With the invariant `Container[a]` above, `Crate[+a]` couldn't
implement `Container[a]`: widening a `Crate` would give the same value
two different `Container` arguments. This rule applies even to empty
interfaces.

A union's generic members take the union's own parameters as their
arguments (`Some[a]`, not `Some[Int!]`):

```dang
type Some[a] {
  value: a
}

type None {
}

union Maybe[a] = Some[a] | None

orElse[a](m: Maybe[a!]!, default: a!): a! {
  case (m) {
    s: Some[a!]! => s.value
    n: None! => default
  }
}

[orElse(Some(3), 0), orElse(None, 0)]
```

A union declaring a variance needs members that share it: in `union
Maybe[+a]`, `Some` must be covariant in its parameter too.

### Generic members

An interface method can declare type parameters after its name, with
bounds, as a function does (see [#type-params]). Callers through the
interface pick its types within those bounds:

```dang
interface Ranker {
  best[a: Ordered](x: a!, y: a!): a!
}

type Highest implements Ranker {
  best[a: Ordered](x: a!, y: a!): a! {
    if (x < y) { y } else { x }
  }
}

pickBest(r: Ranker!): String! { r.best("ant", "bee") }

pickBest(Highest)
```

An implementation declares the same bounds, or fewer: a method that takes
any `a` takes the `Ordered` values the interface's callers pass. A bound the
interface doesn't declare is an error, since its callers may pass types
without it:

```dang-failure
type Total implements Ranker {
  best[a: Ordered & Numeric](x: a!, y: a!): a! { x + y }
}
```

So is an implementation that takes less than every type the callers may
pick, with or without a type parameter list: a concrete type where the
interface has a type variable, or one variable where it has two:

```dang-failure
type Initial implements Ranker {
  best(x: String!, y: String!): String! { x }
}
```

The same goes for a function assigned to a generic method: every call of the
method picks its types, whatever function it holds by then, so the function
must take them all.

```dang-failure
shout(x: String!, y: String!): String! { x + "!" }

quiet: Highest! {
  let h = Highest
  h.best = &shout
  h
}
```

A reference to a generic function or method takes them all. A function held
in a local, or returned by a call, doesn't: it is one function of one type,
decided once for all its calls. To put a generic method back, keep the
object it came from and assign its method:

```dang
lowest[a: Ordered](x: a!, y: a!): a! {
  if (x < y) { x } else { y }
}

restored: String! {
  let h = Highest
  let before = h
  h.best = &lowest
  h.best = &before.best
  h.best("ant", "bee")
}

restored
```

```dang-failure
swapped: Highest! {
  let h = Highest
  let saved = &h.best
  h.best = &lowest
  h.best = &saved
  h
}
```

A member without arguments is read like a field, so it can't have type
variables, declared or not.

## Patterns on generic types {#generic-patterns}

Type arguments are erased: at runtime a `Crate` doesn't know what its `a`
is. So a pattern on a generic type, in a `case` or a `handle` clause (see
[#effects]), has the arguments the operand's type says it has, and the checker
refuses one it can't decide:

```dang
describe(c: Container[Int!]!): String! {
  case (c) {
    b: Crate[Int!]! => `crate of ${b.item}`
    i: IntCrate! => `int crate of ${i.item}`
    else => "something else"
  }
}

[describe(Crate(1)), describe(IntCrate(2))]
```

It may leave them out where the operand's type says them: `b: Crate! => …` is
the same pattern above, and `b.item` an `Int!`. They're inferred, not a
wildcard, so where the operand may hold crates of two types that nothing
joins, or doesn't say, that is an error as well.

```dang-failure
pick(flag: Boolean!): Int! {
  let v = if (flag) { Box(1) } else { Box("s") }
  case (v) {
    b: Box[Int!]! => b.value + 1
    else => 0
  }
}
```

The same goes for a generic type named inside a list, map or record
pattern, checked against what the operand's lists, maps and records hold:

```dang-failure
pickAll(flag: Boolean!): Int! {
  let v = if (flag) { [Box(1)] } else { [Box("s")] }
  case (v) {
    bs: [Box[Int!]!]! => 1
    else => 0
  }
}
```

A pattern on a generic interface is also refused while the operand may be
of another interface, as a type can implement both without the operand's
type saying for which arguments. Match that interface in an earlier arm
first; if it is generic too, no pattern tells the two apart.

Variance doesn't let a pattern pick out a narrower instance. A `Cmd[Msg!]`
may hold a `Cmd[Add!]`, but nothing at runtime says so:

```dang-failure
kind(c: Cmd[Msg!]!): String! {
  case (c) {
    a: Cmd[Add!]! => "add"
    else => "other"
  }
}
```

Match what the value holds instead (`case (c.decode(r))`). Variance also
limits which implementations a pattern may name. A `Source[Animal!]` of a
covariant `interface Source[+a]` may hold a `Const[Cat!]`, so the pattern
`c: Const[Animal!]!` is only allowed if `Const` is covariant in `a` too;
otherwise the error says to make it so.
