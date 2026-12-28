\use-plugin{dang}
\literate-fences

# Objects (`type`) {#objects}

> Meta: lead with "a `type` declares both a type and its prototype constructor." That's the unusual thing. Cross-link to [#mutation] — don't try to explain CoW here.

A `type` declaration makes two things: a type, and a constructor function
of the same name.

> The examples on this page are live: they share one Dang environment, so
> later snippets use earlier definitions. Each result is computed and baked
> in by the docs build — edit a snippet and hit Run ▶ to replay the page in
> your browser. Blocks that show an error are *supposed* to fail: the build
> verifies the failure the same way it verifies the results.

## Declaration

```dang
type Person {
  name: String!
  age: Int! = 0

  greet: String! {
    "hi, I'm " + name
  }
}

Person("Alice").greet
```

- declares a type `Person` and a constructor function `Person`
- members are fields or methods, read the same way (`name` + optional `: Type`, `= default`, or `{ body }`); `let` makes a member private
- a method is code the type defines, the same for every value; a field is data each value has its own of. A field that holds a function is a *block field*, `&name(args): Type` (see [#block-fields])

## Public vs. private members

- a bare member is **public** — readable from outside the type; public is the default for a `type`
- `let` — private to the declaring **module**: readable by any type or method in the same module, rejected across a module boundary (see [#modules])
- `pub` is still accepted as an explicit public marker, but it is redundant and `dang fmt` removes it (see [#fields])

`let` privacy is module-scoped, not type-scoped, so another type in the
same module can read a `let` member:

```dang
type Account { let secret: String! = "hunter2" }
type Vault { unlock(a: Account!): String! { a.secret } }

Vault.unlock(Account)
```

Whether a member is a **constructor parameter** depends on whether it has a
default, not on its visibility:

- `x: T!` (no default) → required positional param
- `x: T! = d` → optional param (default `d`)
- `let x: T!` (no default) → required positional param too
- `let x: T! = d` → NOT a param; the default is used
- `&f(x: T!): U` (a block field) → a block parameter, by the same rules (see [#block-fields])
- method/computed members (have a `{ body }`) are never constructor params

## Implicit constructor

Without a `new`, the constructor takes the parameters listed above, in
**declaration order**. It can be called with positional
arguments, named ones, or both:

```dang
[Person("Alice", age: 30).age, Person(name: "Bob").age, Person("Cy", 41).age]
```

Declaration order means a defaulted field can come before a required one,
and positional arguments still line up with the declarations. Here the first
positional argument goes to `label`:

```dang
type Ticket {
  label: String! = "general"
  let seat: Int!
  show: String! { `${label} #${seat}` }
}

Ticket("vip", 12).show
```

```dang-failure
Ticket(12)
```

Name the argument to skip the defaulted field: `Ticket(seat: 12)`.

Field defaults are the constructor's parameter defaults, so a default may use
other fields. They run while the object is built, so they see only values,
not `self` or methods (see [#field-defaults]):

```dang
type Slot {
  prefix: String!
  suffix: String! = "end"
  combined: String! = prefix + "_" + suffix
}

Slot("start").combined
```

Passing `null` for a field with a default selects the default too, as it does
for a function's argument (see [#functions]), unless the field is written as
nullable, and so can hold the null:

```dang
type Retry {
  times: Int! = 3
  delay: Int = 10
}

let retry = Retry(times: null, delay: null)

[retry.times, retry.delay]
```

## Zero-arg auto-construction

Functions and constructors auto-call on bare reference when every parameter
is nullable or has a default, and no block argument is required. (An `x: a`
typed by a type variable doesn't count as nullable; see
[#optional-type-variable].) `Settings` is therefore the same as
`Settings()`:

```dang
type Settings {
  verbose: Boolean! = false
  label: String
}

let settings = Settings
settings.verbose
```

A bare reference to a function that requires a **block argument** is an
error, the same as calling it without a block (a block parameter with a
default isn't required; see [#default-blocks]). Use `&name` to reference it
without calling it:

```dang
twice(&body: Int!): Int! { body + body }
```

```dang-failure
let doubled = twice
```

## Explicit constructor: `new`

```dang
type Greeter {
  greeting: String!

  new(name: String!) {
    self.greeting = "hello, " + name
    self
  }
}

Greeter("Ada").greeting
```

- declared as `new(args) { body }` or `new { body }` (no parens when no args)
- overrides the implicit constructor (the type's fields no longer auto-become params; `new`'s arg list defines the signature)
- `new`'s parameter defaults follow the same rule as field defaults, and run after them (see [#field-defaults])
- may end by chaining other methods, which propagate their forked `self`, e.g. `self.withSuffix("!")`
- self-field mutation inside a loop accumulates into one fork
- can accept block args: `new(&condition: Boolean!) { ... }`; a block param uses `&name`, and may have a default block (`&condition: Boolean! = { true }`), created after the parameter defaults and seeing the parameters and fields as they are then; it runs whenever the body calls the parameter

`new` takes no `pub` and no return type, and is only valid inside a `type`
body:

```dang-failure
type Gadget {
  size: Int! = 1
  new(): Gadget! { self }
}
```

Constructor arguments are *local* bindings, separate from fields even when
they share a name. Reassigning `text` here rebinds the argument; the field
is written with `self.text =`. The arguments are visible only in `new`, not
in methods:

```dang
type Shout {
  text: String!

  new(text: String!) {
    text = text.toUpper
    self.text = text + "!"
    self
  }
}

Shout("hey").text
```

The body must return the constructed type (`self`, or a method chain that
returns it). Returning another type, or `null`, is an error:

```dang-failure
type Broken {
  size: Int! = 1
  new { "not a Broken" }
}
```

A constructor can end with a method chain, and its field writes add up, even
inside a loop:

```dang
type Counter {
  value: Int! = 0
  bump: Counter! { value += 1; self }

  new(times: Int!) {
    [1, 2, 3].each { i => if (i <= times) { value += 1 } }
    self.bump
  }
}

Counter(2).value
```

## `self`

- bound in `new`'s body, methods, and computed fields; not in defaults, which run before the object is finished (see [#field-defaults])
- bare names inside a method resolve against the current receiver first: bare `name` reads `self.name`, bare `incrBy(1)` calls `self.incrBy(1)`
- field **reads** never need `self.`; for **assignment**, both forms work:
  - bare `a += 1` / `value = v` on a field forks `self` and sets the field
  - `self.field = ...` is the explicit form; required only to disambiguate from a same-named local/arg
  - bare assignment binds a *local/arg* when the name is one in scope (shadowing); otherwise targets the field
- assigning a field forks the receiver (see [#mutation])
- `self` is the value returned by chainable methods (the final `self` returns the accumulated fork)

## Computed fields

A member with a type and a body but no argument list is a computed field. It
reads like a plain field (`obj.full`, no parentheses) and runs again on every
access, against the current receiver. A member with a default value, by
contrast, is computed once, when the object is built:

```dang
type FullName {
  first: String!
  last: String!
  full: String! { first + " " + last }       # every access
  original: String! = first + " " + last     # once, at construction
}

let author = FullName("Ada", "Lovelace")
author.first = "Augusta"

[author.full, author.original]
```

## Block fields {#block-fields}

A method is code its type defines, so it runs the same code for every value.
When each value should bring a function of its own, a callback or a decoder
say, that function is data: declare a field for it. A **block field** is
written like a block parameter, with `&` before its name:

```dang
type Event { x: Int!; y: Int! }
type Clicked { x: Int!; y: Int! }

type Handler[m] {
  event: String!
  &decode(e: Event!): m
}

let onClick = Handler("click") { e => Clicked(e.x, e.y) }

onClick.decode(Event(3, 4)).x
```

It is a block parameter of the implicit constructor, so it's passed as any
other is (see [#named-block-params]): after the call when it's the last one, or
by name, as a block or a function reference. Its parameters need no
annotations, and positional arguments skip it:

```dang
clicked(e: Event!): Clicked! { Clicked(e.x, e.y) }

[
  Handler("click", decode: &clicked),
  Handler("click", decode: { e => Clicked(e.x, e.y) }),
].map { h => h.decode(Event(1, 2)).y }
```

Without a default it is required, like any field:

```dang-failure
Handler("click")
```

Its default may be a block, or `null` for a callback that needn't be there,
which has to be checked before it's called:

```dang
type Job[m] {
  name: String!
  &decode(result: String!): m
  &fail(why: String!): m = null
  &label: String! = { `job ${name}` }

  finish(result: String): m {
    if (result != null) {
      decode(result)
    } else if (fail != null) {
      fail(`${label} gave nothing`)
    } else {
      raise `${label} failed`
    }
  }
}

let count = Job("count", decode: { r => r.length }, fail: { why => 0 - why.length })

[count.finish("four"), count.finish(null)]
```

`= null` says the callback may be missing. What it returns is still an `m`,
never null for it.

One with no parameters is called whenever its name is read, as any such
function is, and checking the name for null reads it. `if (onClose != null) {
onClose }` would run the callback twice. Read it once, with `??` or into a
local. To ask only whether there is a callback, whose result may itself be null,
check a reference to it, which doesn't call it:

```dang
type Door {
  &onClose: String! = null

  close: String! { onClose ?? "closed quietly" }
  silent: Boolean! { &onClose == null }
}

let creaky = Door { "creak" }

[creaky.close, Door.close, `${creaky.silent}`]
```

A default block runs under the rule for every default (see [#field-defaults]): it
sees the other fields as the object was built, and not `self` or methods. As
with other fields, a `let` block field with a default isn't a parameter.

Otherwise it is read, called and referred to as a method is
(`h.decode(e)`, `&h.decode`, or `decode(e)` in the type's own code), and
assigned as a field is, copying the object. What's assigned is a function by
reference, `h.decode = &clicked`, or a block parameter, as `f` here:

```dang
type Mouse {
  &moved(e: Event!): Int! = { e => e.x }

  onMove(&f(e: Event!): Int!): Mouse! {
    self.moved = f
    self
  }
}

let mouse = Mouse
let vertical = mouse.onMove { e => e.y }

[mouse.moved(Event(3, 4)), vertical.moved(Event(3, 4))]
```

The object keeps the function, to call at any time, so the function must be
able to stand on its own, even when it's written as the constructor's
trailing block: it can read what's around it, but not write it, `return` out
of it, or emit (see [#impure-closures]).

```dang-failure
clicks: Int! {
  let n = 0
  Handler("click") { e => n += 1; n }
  n
}
```

A block field holds one function, of one type. That type is fixed where the
field is declared, by the type's parameters, so it can't have type parameters
of its own, nor an `emits`. A function whose callers pick its types is a
method:

```dang-failure
type Picker {
  &pick(x: b!, y: b!): b!
}
```

### Methods are fixed {#fixed-methods}

A method can't be assigned, in the type's own code or from outside:

```dang-failure
type Parser {
  parse(text: String!): Int! { text.length }
}

zero(text: String!): Int! { 0 }

let parser = Parser
parser.parse = &zero
```

Calls of a method can therefore count on what its declaration says: what it
does with a block it's passed, and that it works for every choice of the
type's parameters (see [#variance-methods]).

Before v2.6 a method could be assigned, and so doubled as a field holding a
function. To move such code over, declare what gets assigned as a block field,
and leave the rest as methods. The error names the field to declare. Then look
at what it changes:

- **A placeholder body goes away.** `decode(e: Event!): m { raise "unset" }`,
  there to be assigned over, becomes `&decode(e: Event!): m`, and the
  constructor asks for it. A body that is a real default becomes a default
  block: `&decode(e: Event!): m = { e => … }`.
- **The constructor gains a block parameter.** Pass the function there rather
  than assigning it afterwards. With several, a trailing block is for the one
  declared last. A `let` block field with a default stays out of the
  constructor.
- **A default block is not a method body.** It sees the fields as the object
  was built, and no `self` or methods. If the body read fields written later or
  called other methods, keep it as a method that calls the block field when
  there is one.
- **A default block can't call a block it's passed.** For `&each(&f(n: Int!):
  Int!): Int!`, a block has no way to name `f`. Make the default `null` and keep
  the old body in a method, called when `each` is null.
- **Some methods have no equivalent:** one with type parameters of its own, and
  one that `emits`. Hold a value of an interface with such a method instead.
- **Printing, encoding and `==` skip block fields**, as they do methods. A type
  with a required one can't be decoded.

## Extending a type {#extend-type}

`extend type` adds methods and computed fields to a type declared in the same
module. It may come before the type, or be in another file, so a long type can
be written in parts:

```dang
type Invoice {
  let lines: [Int!]!
}

extend type Invoice {
  total: Int! { lines.sum }
  summary: String! { `${lines.length} lines, ${total} in all` }
}

Invoice([20, 5]).summary
```

What it adds belongs to the type like the rest: it can use private members,
the type's own code can use it, and so can anyone with a value of the type,
whatever they import. The extension's code uses the imports of the file it is
in.

What a value holds, how it's made and which interfaces it implements are all
said where the type is declared. An extension can't declare fields, block
fields, `new`, `implements`, statics or types:

```dang-failure
type Parcel {
  weight: Int!
}

extend type Parcel {
  stamped: Boolean! = false
}
```

Only the module declaring a type can extend it, and only at its top level, not
in a function. For an imported or built-in type, write a function that takes
one:

```dang-failure
extend type List[a] {
  second: a? { self[1] }
}
```

An extension of a generic type can be for some of its instances only, such as
bags of numbers. See [#conditional-members].

## Static members {#static-members}


A `self { }` block declares statics. They live on the type itself, reached
as `Type.member`, never on an instance:

```dang
type Color {
  r: Int! = 0
  g: Int! = 0
  b: Int! = 0

  luminance: Int! { (r + g + b) / 3 }        # an instance member

  self {
    white: Color! { Color(r: 255, g: 255, b: 255) }   # a factory method
    fromGray(v: Int!): Color! { Color(r: v, g: v, b: v) }
    grayMid: Color! { fromGray(128) }                 # a static calling a sibling static
    let scale = 2                                      # a private (let) static helper
    doubled(v: Int!): Int! { v * scale }
  }
}

[Color.white.luminance, Color.fromGray(10).r, Color.grayMid.g, Color.doubled(7)]
```

Instances don't have the statics, and a bare all-default type still
auto-constructs, so `Color.luminance` reads an instance member:

```dang
[Color(r: 3, g: 6, b: 9).luminance, Color.luminance]
```

```dang-failure
Color(r: 1).white
```

Static stored fields hold singleton values on the type:

```dang
type Config {
  host: String! = "localhost"

  self {
    limit: Int! = 100
    default: Config! = Config    # a static holding a constructed instance
  }
}

Config.limit
```

```dang
Config.default.host
```

Statics are immutable, from everywhere (see [#top-level-bindings]):

```dang-failure
Config.limit = 5
```

A scalar may also carry a `self { }` block, including static *stored*
fields, even though a scalar can't have instance stored fields (see
[#scalar-bodies]).

## Implements

```dang
interface Named { name: String! }
interface Identifiable { id: String! }

type Member implements Named & Identifiable {
  name: String!
  id: String!
}

describe(n: Named!): String! { `named ${n.name}` }

describe(Member("Ada", "m1"))
```

- see [#interfaces-unions]

## Forward references

- methods can reference types and fields defined later in the same file
- references also resolve across files in a directory module, order-independently
- defaults can reference sibling fields, including ones declared after them

```dang
type Order {
  total: Int! = price * quantity   # declared before the fields it uses
  price: Int! = 5
  quantity: Int! = 2
  receipt: Receipt! { Receipt(total) }
}

type Receipt { amount: Int! }

Order.receipt.amount
```

> Meta: user-defined `type`s and imported GraphQL **input** types share the same `Type(args)` construction syntax. Schema input types are constructed exactly like local types: `CreateUserInput(name: "Alice", email: "...")` passed as `Mutation.createUser(input: ...)`. See [#interop].
