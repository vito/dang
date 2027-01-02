\use-plugin{dang}
\literate-fences

# Generics and variance {#generics}

A function, a method, or a `type`, `interface` or `union` can take type
parameters: single lowercase letters standing for types that each use
picks. The checker infers them where it can. What a generic type does with a
parameter decides when one instance of the type fits another.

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

To take or return null whatever `a` is, write `a?`: an `a`, or null.

```dang
opt(x: a? = null): a? { x }

[opt(1), opt(null), opt]
```

Only that one use may be null. Every other `a` is still what the caller picks,
so here the result is an `Int!` even though the first argument may be null:

```dang
orElse(x: a?, y: a): a { x ?? y }

let missing: Int = null
let filled: Int! = orElse(missing, 4)

[filled, orElse(1, 4)]
```

```dang-failure
let unfilled: Int! = orElse(1, null)
```

It goes wherever an `a` does, inside other types too:

```dang
compacted(xs: [a?]!): [a!]! { xs.compact }

search(xs: [a]!, &pred(x: a): Boolean!): a? {
  xs.each { x => if (pred(x)) { return x } }
  null
}

let present: [Int!]! = compacted([1, missing, 3])
[search(present) { x => x > 1 }, search(present) { x => x > 3 }]
```

The body has to check an `a?` before using it as an `a`:

```dang-failure
unchecked(x: a?): a { x }
```

Like any nullable parameter, an `a?` may be left out, with or without a
default. Doing that, or passing `null`, says nothing of `a`, and an argument
that may be null makes `a` what it is when it isn't null. Only a type variable
takes the `?`: any other type is nullable as written, so write `Int`, not
`Int?`.

A block is checked against what the arguments made of `a` (see
[#variance-calls]). `missing` makes this one an `Int!`, so the block has to give
one:

```dang
orCompute(x: a?, &other: a): a { x ?? other }

orCompute(missing) { 4 }
```

```dang-failure
orCompute(missing) { null }
```

A parameter `x: a = null` takes an `a?` as well, so the body has the same check
to make:

```dang
listed(x: a = null): [a]! { if (x == null) { [] } else { [x!] } }

let none: [Int!]! = listed
[none, listed(1)]
```

Returning `x` itself as an `a` is an error: a caller leaving it out may pick
a non-null `a`. `opt` above can, as its result is an `a?`.

```dang-failure
optional(x: a = null): a { x }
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
keepIf(x: a!, keep: Boolean!): a { if (keep) { x } }

[keepIf(1, true), keepIf(1, false)]
```

With `a?` for the result, `keepIf` could take an `a` instead, and leave `a` to
the caller.

Otherwise a bare `a` may be a non-null type, and nothing possibly null is an
`a`, however it was built:

```dang-failure
withNull(x: a): [a]! { if (x != null) { [x, null] } else { [x] } }
```

That includes a signature that writes `a!` but also uses `a` where it must
be exactly the type the caller picks: as what a list, a map or any other generic
type holds, in any form (`[a]`, `[a!]`, `Wrap[a]`), or bare anywhere in a `{{ }}`
record's fields (`{{v: a}}`; a field written `a!` still writes `a!`, and one
written `a?` makes no difference). There `a` may be non-null, so nothing
possibly null is an `a`:

```dang-failure
firstOr(xs: [a]!, other: a!): a { xs[0] }
```

Write `a?` for a result that may be null:

```dang
firstOf(xs: [a]!): a? { xs[0] }

[firstOf([1]), firstOf([] :: [Int!]!)]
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

### Requiring a type that isn't nullable {#non-null-params}

Declared `a!`, a type parameter only stands for types that aren't nullable.
The body can then use any `a` as non-null:

```dang
identity[a!](x: a): a { x }

identity("hi").length
```

```dang-failure
identity(missing)
```

It goes with a bound as well. `[a: Ordered]` lets a caller pick an `Int`, and
`[a: Ordered!]` only an `Int!`. What may still be null is an `a?`:

```dang
largest[a: Ordered!](xs: [a]!): a? { xs.max }

[largest([2, 7, 3]), largest([] :: [Int!]!)]
```

```dang-failure
largest([2, null])
```

This asks something of the type; it doesn't change it. A caller that has
nulls gets rid of them first, as in `largest([2, null].compact)`, and a generic
one needs to ask for as much of its own parameter:

```dang-failure
forward[a](x: a): a { identity(x) }
```

Where a signature declares `[a]` and writes `x: a!`, on the other hand, only
that argument can't be null, and `a` may still be a nullable type.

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

So does `!`, which every instance then has to satisfy (see
[#non-null-params]):

```dang
type Full[a!] {
  value: a
}

Full("four").value.length
```

```dang-failure
let half: Full[String] = null
```

A bound here limits what the type can hold at all. To leave that open and
only offer some methods where the argument allows them, see
[#conditional-members].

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
a union all make one type. Here a `Button` holds a message and a function
taking one, so a `Button[Add!]` is no `Button[Msg!]` (see
[#declared-variance]), and the annotation is what makes both calls build a
`Button[Msg!]`:

```dang
type Add {
  amount: Int! = 1
}

type Toggle {
  index: Int!
}

union Msg = Add | Toggle

type Button[m] {
  msg: m
  &label(msg: m): String!
}

button[m](msg: m): Button[m]! { Button(msg) { _ => "press" } }

let buttons: [Button[Msg!]!]! = [button(Add), button(Toggle(1))]

buttons.length
```

An unannotated `let` is typed by its initializer alone, so the same list
pulled out into a local has no type for its elements to share:

```dang-failure
let loose = [button(Add), button(Toggle(1))]
```

Annotate where a value starts out, too, when nothing else tells its type.
An empty list has none of its own, so a `reduce` starting from `[]` can't
read its elements' fields yet; write `reduce([] :: [T!]!)`.

Were a `Button` only to hold its message, `loose` would be fine as it is,
which is what the next section is about.

## Variance {#declared-variance}

An `Add!` is a `Msg!`. Whether a `Note[Add!]` is a `Note[Msg!]` too depends
on what a `Note` does with its message, which the checker reads off its
declaration. There is nothing to mark. A `Note` only holds one, so it is:

```dang
type Note[m] {
  msg: m
}

let added: Note[Add!]! = Note(Add)
let anyNote: Note[Msg!]! = added

let notes = [added, Note(Toggle(1))]
notes.length
```

`Note` is *covariant*: it goes the way of its argument. Two of them have a
common type where their arguments do, so `notes` is a `[Note[Msg!]!]!` with no
annotation. Nullability varies too: a `Note[Add!]` is a `Note[Add]`. The
reverse doesn't hold, as a `Msg!` may be a `Toggle!`:

```dang-failure
let back: Note[Add!]! = anyNote
```

A list or an `if` of two instances is typed as the generic type, then, not as an
interface it implements. Annotate one that is to take other implementations
later:

```dang
interface Row {
  label: String!
}

type Chip[m] implements Row {
  label: String!
  msg: m
}

type Divider implements Row {
  label: String!
}

let rows = {
  let row: [Row!]! = [Chip("save", Add), Chip("none", null)]
  row += [Divider("or")]
  row
}

rows.map { r => r.label }
```

```dang-failure
let chips = {
  let row = [Chip("save", Add), Chip("none", null)]
  row += [Divider("or")]
  row
}
```

A function that gives an `m` counts as holding one. Here a command carries a
decoder turning a host's result into a message, a block field (see
[#block-fields]), and a command for one message fits where one for any is
expected (Web's own `Cmd[m]` is emitted this way, see
[#effects-in-web-apps]):

```dang
type Cmd[m] {
  name: String!
  &decode(result: String!): m
}

let adding = Cmd("add") { r => Add(r.length) }
let general: Cmd[Msg!]! = adding

let cmds = [adding, Cmd("toggle") { r => Toggle(0) }]
cmds.map { c => c.name }
```

A type that only takes its `m` goes the other way round, and is
*contravariant*. A logger of any message logs an `Add!`:

```dang
type Logger[m] {
  &log(msg: m): String!
}

let anyLogger: Logger[Msg!]! = Logger { msg => "a message" }
let addLogger: Logger[Add!]! = anyLogger

addLogger.log(Add)
```

```dang-failure
let countAdds: Logger[Add!]! = Logger { add => `+${add.amount}` }
let countAny: Logger[Msg!]! = countAdds
```

One that does both is *invariant*: it fits only where its very own type is
expected. A `Button[Add!]` seen as a `Button[Msg!]` could be asked to label a
`Toggle!`, and its function only knows about `Add`s. The error says what
gets in the way:

```dang-failure
let addButton: Button[Add!]! = button(Add)
let anyButton: Button[Msg!]! = addButton
```

Each parameter varies on its own, and one passed on to another generic type
varies as that type does: a type holding a `[Logger[m]!]!` takes an `m`, and
one holding a `Button[m]!` is invariant.

Functions are type arguments like any other. `&shelf.take`, which has a
default for its argument, and `&shelf.get`, which needs one, have different
types (see [#optional-type-variable]). Where the type holding them is
covariant, the two join as the functions do, at a function that needs its
argument:

```dang
type Holds[a] {
  value: a
}

[Holds(&shelf.take), Holds(&shelf.get)].map { h => h.value(5) }
```

### What counts {#variance-rules}

A type varies with what its values are made of:

- **its fields**, private ones too. A field typed by its initializer counts as
  the type that gives. Where that isn't known until the type's code is checked,
  the type is invariant in all of its parameters, and the error suggests
  annotating the field. That goes for a `let seen = []`, and for any field
  typed by its initializer in a type declared inside another one.
- **its block fields**, whose function is each value's own: giving an `m`
  counts as holding one, and taking one as taking one.
- **the interfaces it implements**, each for its arguments.

A union varies as its members do. An interface varies with all of its
members, methods included, since its implementations are what run; what one
`emits` counts as given.

Writing a field doesn't count: a write makes a copy at the writer's static
type (see [#copy-on-write]), which no one holding the narrower value sees. So
assigning `general.decode` a function making any `Msg!` leaves `adding` as it
was:

```dang
toggling(result: String!): Msg! { Toggle(result.length) }

let rewired = {
  let c = general
  c.decode = &toggling
  c
}

[rewired.decode("abc"), adding.decode("abc")]
```

### Methods don't count {#variance-methods}

A `type`'s own methods have no say in how it varies, and nor do its computed
fields (`first: a { … }`), which are methods without arguments. `put` takes an
`a`, and `Tray` is covariant all the same:

```dang
type Tray[a] {
  item: a
  put(x: a): Tray[a]! { Tray(x) }
}

let addTray = Tray(Add)
let msgTray: Tray[Msg!]! = addTray

[msgTray.put(Toggle(1)).item, addTray.item]
```

A method is written for every `a` and can't be replaced (see
[#fixed-methods]), so what runs is always that code, which knows nothing of
the `a` the tray was made with. It can only make a new value of what it's
given, and `addTray` still holds an `Add`.

A parameter that only methods mention, or that nothing does, could go
either way, and the checker doesn't pick: the type is invariant until it is
marked (below).

### In a call {#variance-calls}

A generic argument says exactly what a type variable is, as long as the call's
other arguments fit that:

```dang
keep[a](note: Note[a]!, other: a!): Note[a]! { note }

let kept: Note[Add!]! = keep(added, Add(2))
kept.msg.amount
```

Where they don't, it widens, but only the variables they are about, and no
further than the arguments allow. This `a` is a `Msg!`, as an `Add!` and a
`Toggle!` both are:

```dang
let widest = keep(added, Toggle(1))
let anyKept: Note[Msg!]! = widest
```

Where several types would do, it is the narrowest that an argument gives. A
`Note[Add!]` and a `Logger[Msg!]` both fit an `Add!` and a `Msg!`, and the note
holds an `Add!`. The order of the arguments makes no difference:

```dang
logged[a](note: Note[a]!, logger: Logger[a]!): [a]! {
  logger.log(note.msg)
  [note.msg]
}

let once: [Add!]! = logged(added, anyLogger)
let again = logged(logger: anyLogger, note: added)

again.map { add => add.amount }
```

Lists and maps are generic types too (see [#collection-types]), so all of this
goes for them. Here `a` is an `Int!`, so the result can be summed:

```dang
append[a](xs: [a]!, x: a!): [a]! { xs + [x] }

append([1, 2], 3).sum
```

An `Int!` for an `a!` leaves open whether `a` may be null: an `Int` and an
`Int!` would both take it. Unless another argument says that it may be, `a` is
an `Int!`. An empty list says nothing of what it holds, so this is an `[Int!]!`
too:

```dang
append([], 3).sum
```

A type that takes null does say so, even if there are no nulls to be seen. Give
the list one if you mean to add a null later:

```dang
let gaps = append([] :: [Int]!, 3)
gaps += [null]
gaps.length
```

```dang-failure
let noGaps = append([], 3)
noGaps += [null]
```

A function saved in a binding has one type for all its calls. The first call
decides it by the same rules, from all its arguments, and later calls have to
fit:

```dang
let addInt = &append
let ints = addInt(x: 3, xs: [])

addInt(ints, 4).sum
```

```dang-failure
addInt([], "five")
```

As those calls share the type, what is expected of the first one's result counts
as well: if the arguments leave open whether `a` may be null, it may when the
result is to hold nulls.

```dang
let addMaybe = &append
let maybes: [Int]! = addMaybe([], 3)

addMaybe(maybes, 4).length
```

Expecting a type that lets nothing be null mostly leaves `a` as it is. In two
cases it can still make `a` nullable: where the result is expected as an
interface or a union it belongs to, and where an invariant type is expected of a
call that takes a block. Annotate a second binding there, not the call's own:

```dang
type Slot[=a] {
  value: a
}

fill[a](x: a!, &next(x: a): [a]!): Slot[a!]! { Slot(next(x)[0] ?? x) }

let fillInt = &fill
let filled = fillInt(1) { n => [n] }
let slot: Slot[Int!]! = filled

fillInt(slot.value) { n => [n + 1] }.value
```

A call in another call's arguments comes first, though the type is expected of
the outer one. Start that one from a list that takes nulls:

```dang
let addNested = &append
let nested: [Int]! = addNested(addNested([] :: [Int]!, 1), 2)

addNested(nested, 3).length
```

Blocks come after the arguments. They are checked against what those settled on,
and only decide the variables that no argument did, such as what a `map`
returns. A `Note[Add!]` makes this `a` an `Add!`, so its block has to give one:

```dang
swap[a](note: Note[a]!, &with: a): a { with }

swap(added) { Add(3) }
```

```dang-failure
swap(added) { null }
```

The same goes for an `a!`. If a block may give null whatever it is passed, have
its signature say so with an `a?`:

```dang
pair[a](x: a!, &other: a): [a]! { [x, other] }
pairMaybe[a](x: a!, &other: a?): [a?]! { [x, other] }

pairMaybe(1) { null }.length + pair(1) { 2 }.length
```

```dang-failure
pair(1) { null }
```

To let a block give more, or write more to its parameter, pass an argument that
says so:

```dang
let addOrNone: Note[Add]! = added

swap(addOrNone) { null }
```

That is for a block, whose types come from the call. A function passed by
reference for a block parameter has its own, and is one more argument for the
others to fit, so it may widen `a`:

```dang
noAdd: Add { null }

swap(added, with: &noAdd)
```

```dang-failure
swap(added, with: { noAdd })
```

A type expected of the call still comes first (see [#generic-inference]), even
where the arguments would make something narrower that fits it. A block then
gets the wider type:

```dang
noting[m](msg: m, &say(msg: m): String!): Note[m]! {
  say(msg)
  Note(msg)
}

let narrow = noting(Add) { add => `+${add.amount}` }
let widened: Note[Msg!]! = narrow
```

```dang-failure
let direct: Note[Msg!]! = noting(Add) { add => `+${add.amount}` }
```

### Changing a type {#variance-evolution}

What a type holds is part of what it promises, so changing it can change
which programs that use it are accepted. Say a library has:

```
type Audit[m] {
  &log(msg: m): String!
}
```

It is contravariant. Were it to remember what it logged, in a private
`let seen: [m]! = []`, it would give out an `m` as well as take one, and
become invariant: an `Audit[Msg!]` no longer stands in for an `Audit[Add!]`,
which would then hold messages that aren't `Add`s. If `log` were a method
instead, what is seen would be all that counts, and the type covariant.

Adding, removing or changing a field that mentions a parameter may do this,
even a private one. So may adding one that doesn't, if its type isn't written
and isn't known yet: a `let notes = []` makes the type invariant whatever it
is for, until it is annotated (see [#variance-rules]). Changing a method's
signature doesn't, nor its code, other than in an interface.

### Marking a parameter {#variance-marks}

To have users of a type rely on how it varies, mark the parameter: `+m` for
covariant, `-m` for contravariant. A type marked so varies just as an unmarked
one would. The mark is a promise, checked against what the type is made of,
so a change that breaks it is an error in the type rather than for whoever
uses it:

```dang-failure
type Audit[-m] {
  let seen: [m]! = []
  &log(msg: m): String!
}
```

```dang-failure
type Panel[+m] {
  submit: Button[m]!
}
```

It also settles what the checker leaves open. `Printer`'s parameter is only
in a method, so nothing says which way it goes but the mark:

```dang
type Printer[-m] {
  prefix: String!
  print(msgs: [m!]!): String! { "${prefix}: ${msgs.length} messages" }
}

let anyPrinter: Printer[Msg!]! = Printer("app")
let addPrinter: Printer[Add!]! = anyPrinter

addPrinter.print([Add, Add])
```

An interface's mark binds its members, methods included:

```dang-failure
interface Source[+a] {
  get: a
  put(x: a): Source[a]!
}
```

`type`, `interface` and `union` parameters vary; a function's don't, since
they are picked per call.

### Keeping a type from varying {#variance-pin}

`=m` declares a parameter invariant. It isn't a promise about what the type
holds, so there is nothing to check: the type only fits where its very own
argument is expected, whatever is later added to or taken from it.

```dang
type Ticket[=m] {
  about: m
}

let addTicket: Ticket[Add!]! = Ticket(Add)
addTicket.about.amount
```

```dang-failure
let anyTicket: Ticket[Msg!]! = addTicket
```

What holds a `Ticket[m]`, or implements an interface marked so, is invariant
with it. That makes the type fit fewer places, so leave it unmarked unless you
need what the mark tells. Mostly, that is for an interface whose
implementations are told apart. This one only gives an `a`, but an
implementation may take one too:

```dang
interface Reader[=a] {
  get: a
}

type Mut[a] implements Reader[a] {
  get: a
  &accept(x: a): String!
}

offer(r: Reader[Msg!]!, msg: Msg!): String! {
  case (r) {
    m: Mut[Msg!]! => m.accept(msg)
    else => "read only"
  }
}

offer(Mut(Add) { msg => "accepted" }, Toggle(1))
```

Unmarked, `Reader` would be covariant, and a `Reader[Msg!]` could be a
`Mut[Add!]`, which doesn't accept a `Toggle!`. The arm would leave that one to
`else` (see [#generic-patterns]), and call a value read only that isn't.

Pinning a union keeps one `Reply` from standing in for another, but doesn't pin
its members. A union takes whatever its members take, here a `Note[Msg!]`,
which a `Note[Add!]` is:

```dang
type Silence {}

union Reply[=m] = Note[m] | Silence

let reply: Reply[Msg!]! = added

case (reply) {
  n: Note[Msg!]! => n.msg
  s: Silence! => null
}
```

```dang-failure
let addReply: Reply[Add!]! = added
let anyReply: Reply[Msg!]! = addReply
```

A list literal's elements are each checked against the union expected of them. The
values of a map with several entries and the branches of an `if` or a `case`
aren't: they are given a type of their own first, here a `Reply[Add!]`, which a
pinned union doesn't take for a `Reply[Msg!]`. Hint what doesn't have the
expected argument:

```dang
let replies: [Reply[Msg!]!]! = [added, Silence]
let byName: Map[Reply[Msg!]!]! = [
  "added": added :: Note[Msg!]!,
  "silence": Silence,
]

replies.length + byName.length
```

```dang-failure
let unhinted: Map[Reply[Msg!]!]! = ["added": added, "silence": Silence]
```

Matching stays safe: an arm for a `Note[Msg!]` takes a `Note[Add!]` too, and
knows no more of the message than that it is a `Msg!`. To have a `Reply[Msg!]`
only hold a `Note[Msg!]`, pin `Note` as well.

## Members of some instances {#conditional-members}

`extend type` adds methods and computed fields to a type declared in the same
module (see [#extend-type]). For a generic type, it can ask more of the type's
parameters than the type does. Only the instances that satisfy it have what
it adds:

```dang
type Bag[a] {
  let items: [a]!

  add(item: a): Bag[a]! { Bag(items + [item]) }
}

extend type Bag[a] {
  count: Int! { items.length }
}

extend type Bag[a: Ordered!] {
  sort: Bag[a]! { Bag(items.sort) }
  max: a? { items.max }
}

extend type Bag[a: Numeric!] {
  sum: a { items.sum }
}

extend type Bag[String!] {
  lengths: [Int!]! { items.map { s => s.length } }
}

let scores = Bag([3, 1, 2])
{{count: scores.count, max: scores.max, sum: scores.sum}}
```

```dang
let words = Bag(["to", "be"])
{{count: words.count, max: words.max, lengths: words.lengths}}
```

```dang-failure
words.sum
```

An extension of `Bag[a]` is for every bag. `Bag[a: Numeric!]` names the type's
own parameters, in order, with what it asks of each: bounds, `!`, or both. The
`a` in its code is the bag's own, known to be what was asked. `Bag[String!]`
is one instance (see [#instance-extensions]).

The type of a value says which members it has, not what it holds. An empty bag
of numbers has a sum, and one whose type allows null has none, whether or not
there is a null in it:

```dang
let noScores: Bag[Float!]! = Bag([])
noScores.sum
```

```dang-failure
let maybeScores: Bag[Int]! = scores
maybeScores.sum
```

Generic code has what its own parameters allow:

```dang
total[a: Numeric!](bag: Bag[a]!): a { bag.sum }

total(scores)
```

```dang-failure
totalOfAny[a](bag: Bag[a]!): a { bag.sum }
```

This is how the standard library's own methods work: `.sort`, `.min` and
`.max` belong to a `List[a: Ordered!]`, and `.sum` to a `List[a: Numeric!]`,
where any list has `.map` (see [#collections]).

A type and its extensions declare a member once, whatever each asks for. A
second one is an error, not an overload:

```dang-failure
type Pile[a] {
  items: [a]!
}

extend type Pile[String!] {
  summary: String! { items.join(", ") }
}

extend type Pile[Int!] {
  summary: String! { `${items.length} numbers` }
}
```

Nor does a member of some instances implement an interface, which all of the
type's instances do.

### Extending one instance {#instance-extensions}

What `extend type Bag[String!]` adds is on every bag that can be used as a
`Bag[String!]`, as if it were passed to a parameter of that type. Where the
type is covariant (see [#declared-variance]), that takes in narrower ones. An
`Inbox[Add!]` is an `Inbox[Msg!]`:

```dang
type Inbox[m] {
  msgs: [m]!
}

extend type Inbox[Msg!] {
  toggled: Inbox[Msg!]! { Inbox(msgs + [Toggle(1)]) }
}

let adds = Inbox([Add])
[adds.toggled.msgs.length, adds.msgs.length]
```

The extension's code sees an `Inbox[Msg!]`, and that is what its signatures
say. It added a `Toggle`, so the result is no longer an `Inbox[Add!]`:

```dang-failure
let stillAdds: Inbox[Add!]! = adds.toggled
```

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

Both `Container` and `Crate` only give an `a`, so a `Crate[Add!]` is a
`Crate[Msg!]`, and a `Container[Msg!]` as well. An implemented interface
counts toward how its implementer varies (see [#variance-rules]): were
`Container` to take an `a` too, in a method, a `Crate` would be invariant with
it, and marking it `Crate[+a]` an error.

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

`Maybe` is covariant because `Some` is. A union is invariant where its members
don't agree, and one marked `Maybe[+a]` needs each of them to be covariant too.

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

Only a method can be called at types its callers pick. A block field holds one
function, of one type, so it can't implement `best`, nor name a type variable
that isn't its type's (see [#block-fields]).

A member without arguments is read like a field, so it can't have type
variables, declared or not.

## Patterns on generic types {#generic-patterns}

A value of a generic type keeps the type arguments it was made with, so an arm
of a `case` or a `rescue` can take one instance and leave the others:

```dang
kind(b: Box[Msg!]!): String! {
  case (b) {
    a: Box[Add!]! => `add ${a.value.amount}`
    else => "message"
  }
}

let addBox = Box(Add(2))
let toggleBox = Box(Toggle(1))

[kind(addBox), kind(toggleBox)]
```

What counts is the type it was made as, never what it happens to hold. Where a
type is expected of the call, that is the type it makes: here each `Box(…)` is
made as a `Box[Msg!]`, whatever its message.

```dang
let msgBox: Box[Msg!]! = Box(Add)

[kind(msgBox), kind(Box(Add))]
```

Giving a value that exists already a wider type makes nothing, so it stays
what it was. Writing to it through that type makes a copy (see
[#copy-on-write]), and the copy is of the type it was written through:

```dang
let wider: Box[Msg!]! = addBox

let rewritten = {
  let b = wider
  b.value = Add(3)
  b
}

[kind(wider), kind(rewritten), kind(addBox)]
```

Lists and maps differ here: they are taken for what they were last typed as
(see [#control-flow]).

The operand needn't be of the generic type itself. An interface that says
nothing of an implementation's arguments will do, as will an error of any type:

```dang
type Refused[a] implements Error {
  message: String!
  reason: a
}

refuse(code: Int!): String! {
  if (code > 0) { raise Refused("refused", code) }
  raise Refused("refused", "no code")
}

why(code: Int!): String! {
  refuse(code) rescue {
    r: Refused[Int!]! => `code ${r.reason}`
    r: Refused[String!]! => r.reason
    else => "unknown"
  }
}

[why(7), why(0)]
```

Arms cover a generic type as they do any other. With one for each instance the
operand may be, no `else` is needed:

```dang
pick(flag: Boolean!): Int! {
  let v = if (flag) { Box(1) } else { Box("s") }
  case (v) {
    n: Box[Int!]! => n.value + 1
    s: Box[String!]! => s.value.length
  }
}

[pick(true), pick(false)]
```

The same goes for a generic type named inside a list, map or record pattern:

```dang
pickAll(flag: Boolean!): String! {
  let v = if (flag) { [Box(1)] } else { [Box("s")] }
  case (v) {
    bs: [Box[Int!]!]! => "numbers"
    else => "others"
  }
}

[pickAll(true), pickAll(false)]
```

An arm takes what is a value of its type, so a pattern on a type that varies
takes its narrower instances too, and one on an invariant type only its own. A
`Socket` below is invariant, but the `Container` it implements isn't, so a
`Container[Msg!]` may be a `Socket[Add!]`, which accepts no `Toggle!`. The arm
leaves that one to `else`:

```dang
type Socket[a] implements Container[a] {
  item: a
  &accepts(x: a): Boolean!
}

accepts(c: Container[Msg!]!, msg: Msg!): Boolean! {
  case (c) {
    s: Socket[Msg!]! => s.accepts(msg)
    else => false
  }
}

let anySocket = Socket(Add :: Msg!) { msg => true }
let addSocket = Socket(Add) { add => add.amount > 0 }

[accepts(anySocket, Toggle(1)), accepts(addSocket, Toggle(1))]
```

### Leaving out the arguments

A pattern may leave its arguments out where the operand's type says what they
are:

```dang
describe(c: Container[Int!]!): String! {
  case (c) {
    b: Crate! => `crate of ${b.item + 1}`
    i: IntCrate! => `int crate of ${i.item}`
    else => "something else"
  }
}

[describe(Crate(1)), describe(IntCrate(2))]
```

They're inferred, not a wildcard: `b` is a `Crate[Int!]!`, as any crate that is a
`Container[Int!]` is. Where the operand may hold crates of two types that nothing
joins, or doesn't say what they hold, write the arguments:

```dang-failure
unwritten(e: Error!): String! {
  case (e) {
    r: Refused! => r.message
    else => "unknown"
  }
}
```

A type may implement an interface for its `a?`. Then a `Container[Int]` may
hold a `Drawer[Int]` or a `Drawer[Int!]`. A `Drawer` is covariant, so the
nullable one takes both, and is what `d: Drawer!` stands for:

```dang
type Drawer[a] implements Container[a?] {
  inside: a

  item: a? { inside }
}

look(c: Container[Int]!): Int! {
  case (c) {
    d: Drawer! => d.inside ?? 0
    else => -1
  }
}

[look(Drawer(1)), look(Drawer(null))]
```

One that implements it for its `a!` leaves the same unsaid, unless the
parameter is declared `a!` itself (see [#non-null-params]).

### In a `handle`

The clauses of a `handle` (see [#effects]) look the same, but don't tell
instances apart. What is emitted goes to the one clause a handler has for its
generic type, as an `emits` lists that type once. So a clause has to take
every instance the handled code may emit, and is an error if it doesn't. Match
the rest inside it, with a `case`.
