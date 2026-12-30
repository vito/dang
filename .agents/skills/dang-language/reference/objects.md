# Objects, Mutation/CoW, Fields, Functions, Blocks, Interfaces, Unions

## Fields: declaration and `let`

A **field** is a named, typed thing — value, function, or computed expression — declared in the current scope: top-level (across `.dang` files in a directory), type-level (inside a `type`/`interface`), or block-level (inside the nearest `{ }`). A field is recognized by its **shape**: a name followed by a type, an argument list, or a block body. `let` introduces a local field instead.

```dang
x: Int! = 42              # public, explicit Int!
y: Int! = 100             # explicit type with default
maybe: String = null      # nullable
let secret = "shhh"       # local to the file/type
z: Int!                   # declaration without value
```

- A field is **public** (exported — visible to importers and outside the type) when it declares a type, an arg list, or a block body. This is the default; a `type`'s members are public unless marked `let`.
- `let` — local/unexported. At **top level** it is *module*-scoped, not file-scoped: a directory is one module/scope, so a top-level `let` in one `.dang` file is visible (callable, referenceable) from every other file in the same directory — it just isn't part of the module's exported surface. At **type level** (instance or static) it is private to the *module* that declares the type: readable anywhere in that module — other types, other files in the directory, through `self`, any value of the type, or `Type.member` for a static — and refused across a module boundary. A `let` field may be untyped (`let x = 42`). (Use a top-level `let` helper in its own file to share private logic across a directory module without exporting it.)
- A field **without a value** (`name: Type`) acts as a required constructor parameter (in objects) or an unresolved declaration. A `let` required field with no default is *also* a required constructor param; a `let` field *with* a default is not.
- A public field always carries a type — there is no untyped public field. A bare `name = value` (no type, no `let`) is a **reassignment**, not a declaration (see below).
- Private fields with defaults are preferred over outer-scope bindings of the same name inside the type.

### Forward references (they work)
`.dang` files in a directory share one scope (like Go). Fields may forward-reference fields later in the same file, cross-reference sibling files, and types may forward-reference later types.
- A *direct* initializer cycle (`a: Int! = b`, `b: Int! = a`) is rejected statically: `circular module variable initializer: a -> b -> a`.
- A cycle hidden behind an auto-called function/constructor default is caught at runtime: `initialization cycle while evaluating variable "..."`.

### Reassignment vs. declaration
- A bare `name = value` mutates an existing field/local/arg. To declare a *new* field instead, give it a type (`total: Int! = 0`, public) or introduce it with `let` (`let total = 0`, local). `+=` for compound update.
- Type must stay assignable to the declared type.
- Assigning a block field (a field holding a function, see "Block fields") a bare function name *calls* it; use `&name` to assign the function itself. A **method** can't be assigned at all.
- Inside a `type`'s methods, bare `name = ...` resolves to the field when nothing shadows it; if a parameter/local shadows the name, **field** mutation requires `self.name = ...` (`name = name` there is an error: ``assigns name to itself, which does nothing: to set the field, write `self.name = name` ``). Assigning any name or path to itself (`x = x`, `a.b = a.b`) is that error; `x += x` isn't. The type body itself can't reassign fields (see "No field reassignment in the type body" under "Field defaults").
- Top-level bindings can be reassigned only by top-level statements (and blocks in them); functions, methods, `new()`, closures inside them, and declaration initializers can't write them, and only statements may read what statements write, apart from a declaration snapshotting it before every write (see "Compile-time rules" below).

## Functions

```dang
add(a: Int!, b: Int!): Int! { a + b }
```
- Name, params, return type, body. The **last expression is the result** — no `return` needed for the normal result.
- `return expr` is for *early* exit; unwinds through enclosing blocks/loops; valid in `new(...)` too. `return` outside any function → `return outside of function`.
- Separate forms with newlines or `;`.
- Generic: type variables in the signature (`first(xs: [a]!): a?`) are inferred per call. An optional type parameter list after the name declares them, with bounds: `largest[a: Ordered](xs: [a!]!): a?`, `total[a: Numeric](xs: [a!]!): a! { xs.sum }` (methods too). See types.md "Type variables".

### Zero-arity & auto-calling
```dang
motd: String! { "hello" }   # omit parens; it's a field with a function body
```
- Callers also omit parens: `motd`, not `motd()`.
- A zero-arity function/method **invokes on reference**, like a property. Same for GraphQL fields with no required args.
- `&name` suppresses invocation.

### Arguments
- Named: `greet(name: "Alice")`. Positional: `greet("Alice")`.
- **Mixed**: positional first, then named. `add(10, b: 20)` ✓; `add(a: 10, 20)` ✗ → `positional arguments must come before named arguments` (same rule for directive applications).
- **Defaults**: `name: String! = "world"`. A default may reference *earlier parameters* in the same list (the param shadows any outer binding). In a free function it may reference enclosing scope; in a method it may reference fields of the same type. A nullable arg passed `null` falls back to its default; a nullable arg with no default stays `null`. Same rules for `new(...)` params, except that their defaults follow the field-default rule (see "Field defaults").
- **Non-null with a default is nullable to the caller, non-null in the body.** A `T! = default` param is *optional* to callers — they may omit it, pass `null`, or pass a nullable `T` — and every such case falls back to the default; meanwhile the body sees a plain `T!`, so no null checks/assertions are needed. This is the idiomatic way to "excise null at the boundary": prefer `path: String! = ""` (or any sentinel default) over `path: String` + downstream null handling.

### Function references: `&fn`
- `&` yields the function itself without calling it: `&greet`, `&user.greet`.
- Needed to assign to a block field, pass as an arg, etc. Re-reads its closure each call. A captured ref must still satisfy the target's block-parameter signature.
- A function value (`&fn`, a constructor like `Draft`, a method ref) passed or stored where another function type is expected must take as many parameters and accept everything that type's callers pass, **position by position** (parameters contravariant, result covariant). It **takes on that type's parameter names by position**, as a block does, so callers naming arguments by the target's signature reach the parameter in the same position: `onInput: Draft` means `onInput: { v => Draft(v) }`, and `h.hook = &wave` works whatever `wave` calls its parameter. One rule for blocks and function values: a parameter named like none of the slot's binds by position; one named like a *different* parameter of the slot is an error (`(to:, from:)` for `(from:, to:)`: `function parameter "to" takes the signature's "from"; "to" is a different parameter of the signature, so say which is which with a block, ...`; a block `{ to, from => ... }` gets the same message as `block parameter "to" ...`). A wrong type or count is reported per parameter: `cannot use (n: Int!): Count! as (value: String!): Count!: its parameter n takes Int!, but is given String! (passed as value)`.
- A method ref is **lexically bound**: wherever it is stored or called from (even another object's methods), it runs against the `self` where the ref was written, never the caller's.
- Inside a method, `&helper` and `&self.helper` read `self` **when called**, so they see field writes the method makes after taking the ref (`let f = &helper; n += 5; f(1)` sees the new `n`). A ref through any other receiver (`&r.helper`, with `let r = self` or any other value) holds that value: values are immutable, so later writes (which fork `self`, or rebind `r`) don't reach it.
- A function that writes outer state (a nested function writing the enclosing method's locals or `self`) or emits can only be **called**: referring to it, `&f` or a bare `f` that isn't called, is a compile error even as an argument passed straight to a call. Call it in a block instead (`xs.each { x => bump(x) }`). Refs to named functions and methods that don't emit can go anywhere (see "Compile-time rules"). A field default can't take a ref to the type's own methods at all (see "Field defaults").

### Nested functions
- Functions declared inside method (or `new()`) bodies are **closures, like blocks**: names resolve lexically (the method's args and locals shadow fields inside them, just as in the method body), and they share the method's `self`, so field writes inside them (bare or `self.`) accumulate into the method's fork. That makes them usable as inline helpers:
  ```dang
  type Counter {
    n: Int! = 0
    run: [Int!]! { let bump: Int! { n += 1; n }; let a = bump; let b = bump; [a, b, n] }
  }
  Counter.run == [1, 2, 2]   # Counter.n is still 0
  ```
- Contrast sibling methods (`bump` declared on the type): each call forks `self` independently, so the changes surface only through a returned `self`.
- A nested function that writes the method's state (like `bump` above) can't escape the method, and calling it inside a `{{ }}` field is a compile error.

## Blocks (the "lambda of Dang")

```dang
{ x => x + 1 }            # one param
{ item, index => ... }    # multiple params, comma-separated, before =>
{ 42 }                    # no =>; a block expression evaluating to its last form
```
- Body is a form sequence (newline/`;` separated); last form is the result.
- Blocks are the iteration protocol, the lambda-equivalent, AND the body of conditionals/loops.

### Block arguments to functions
A block parameter is declared with the `&` sigil; its type is a function type:
```dang
twice(&body: Int!): Int! { body + body }          # zero-arg block returning Int!
myFun(&block(x: Int!): String!): String! { block(42) }   # block taking args
do(&yield: b): b { yield * 2 }                    # arg type can be a type variable
```
- A function/constructor/method may declare **several** block parameters, all passed **by name** (positions skip them) as a block literal, a `&fn` ref or a constructor, which take on the parameter's names by position: `field("x", check: { v => v.length > 1 }, format: &shout)`, `input(value: d, onInput: Draft)`. The **last** block parameter, wherever it is in the list (`dang fmt` moves it to the end), is the *trailing* block: it may also be passed after the call (`f(...) { ... }`), as positional arguments go to the parameters in order, so `input(value: d) { v => Draft(v) }` and `input(value: d, onInput: { v => Draft(v) })` are the same call. Passing it both ways is an error. The others are **named block parameters**, passed by name only. A block literal by name is typed by its parameter's signature exactly like a trailing block (no annotations, `_` works, same `return`/`break`/purity/`emits` rules; `break` leaves the call). By name, a block parameter that may be null also takes `null`, the same as leaving it out. `key: { ... }` without params is a block only for a block parameter (an expression run in place otherwise); `{ x => ... }` is only ever an argument for a block parameter — there are no standalone function literals (`let f = { x => ... }` and `{{f: { x => ... }}}` are errors).
- A block parameter may have a **default block**, making it optional: `div(class: String = null, &children: [Node!]! = { [] }): Node!`, `twice(n: Int!, &f(x: Int!): Int! = { x => x * 2 })`. Omitting the block gives the body the default, created at call time like an argument default: it sees the args (and a method's `self`) as passed, not the body's later writes to them, nor the block param itself; no `return`/`break`; can't write outer state. It runs whenever the body calls the param (zero, one or many times). Inside the body the param is always callable. Types print it as `&block: (): [Node!]! = …`.
- Any block parameter may instead default to **`null`** (`&onInput(value: String!): m = null`): optional, and the body sees a nullable function to check (`if (onInput != null) { onInput(v) }`).
- Callers pass a trailing brace block:
```dang
twice { 21 }                  # ⇒ 42
list.map { x => x * 2 }
withArg("Number: ") { x => toString(x) }   # args then block
list.each { item, index => ... }
```
- A block whose body ignores its params can omit `param =>`: `[1,2,3].map { "whee" }`, `numbers.filter { true }`.

### Scoping
- A block is a lexical scope; `let` declares a fresh local that shadows an outer field; mutating the local leaves the outer untouched.
- Reassignment **without** a shadowing `let` mutates the enclosing field — across nested blocks too. `+=` works on the outer field from inside a block.
- Hoisting: a mutation inside a `loop` block is visible after the loop in the same scope.
- Closures inside a method/constructor share `self` across iterations, so `source.each { item => self.items += [item] }` accumulates.
- A block that writes outer state can be passed to a function that only calls it, never to one that captures it, a function value or an interface's method; inside a `{{ }}` field it can't write outside the field at all (see "Compile-time rules").

### Control-flow handoff
- `return` inside a block unwinds the enclosing **function**, not just the block.
- `break value` / `continue value` work inside `.each`, `.map`, `loop`, and user-defined block-arg calls. `break value` becomes the loop/call result; bare `break` yields `null`. `continue value` flows into `.map`'s result (bare → `null`, e.g. `[null]`); in `.each`/`loop` it just advances.
- `break`/`continue` target the **innermost** block-taking call. An ordinary nested function declared inside a block does NOT inherit the break/continue target → `... outside of block-taking call`.
- A block passed to a function that captures its block param, to a function value or to an interface's method may outlive the call, so non-local `return`/`break` in it is a **compile error**: `` ... so this block may outlive this call and cannot use `return` `` (a `break` targeting a `loop` inside the block is fine).

## Objects (`type`)

A `type` declares both a **type** and its **prototype constructor**.

```dang
type Person {
  name: String!
  age: Int! = 0
  greet: String! { "hi, I'm " + name }   # zero-arg method / computed field
}
```
- Members are fields or methods, read the same way (name + a type, `= default`, and/or `{ body }`, optionally prefixed with `let`). **Methods are code the type defines and can't be assigned; fields are data each value has.** A field holding a function is a block field, `&name(args): T` (below).
- A typed member is readable outside the type (the default); `let` makes a member (instance or static) private to the module declaring the type: reachable anywhere in that module, refused from code that imports it.

### Constructor parameters
Whether a member is a constructor param depends on having **NO default**, not on visibility:
- `x: T!` (no default) → required positional param
- `x: T! = d` → optional param (default `d`)
- `let x: T!` (no default) → required positional param too
- `let x: T! = d` → NOT a param; the default is used
- `&f(x: T!): U` (block field) → a block param, by the same rules
- members with a `{ body }` are never constructor params

### Implicit constructor
- One positional param per non-default field, in **declaration order** (not required-first). A defaulted field may precede a required one; positional args still line up by declaration order.
- Also callable with named args. Field defaults are the constructor's parameter defaults, so a default may reference sibling fields (`combined: String! = prefix + "_" + suffix`; `Computed("hello").combined` sees the passed `prefix`). Passing `null` selects the default, as in a function call (`P(null).n` is 3 for `n: Int! = 3`; `E(3, null).value` is 3 for `value: a = y`), except for a field written as nullable (`n: Int = 3`) or that is a `Decoded!`, which holds the null.

```dang
Person("Alice", age: 30)
Person(name: "Alice")
```

### Block fields: stored callbacks
```dang
type Handler[m] {
  event: String!
  &decode(e: Event!): m                  # required
  &fail(why: String!): m = null          # optional: check `fail != null` before calling
  &label(x: Int!): String! = { x => toString(x) }   # default block
}
Handler("click", decode: { e => Clicked(e.x, e.y) })   # or decode: &onClick
```
- Declared like a block parameter, in a `type` body only (not interfaces, whose member is a plain method header, which a block field can implement; nor top level). It is a block param of the implicit constructor: by name, or after the call for the **last** one declared; never by position. `let` works as for other fields.
- Called and referred to like a method (`h.decode(e)`, bare `decode(e)` inside, `&h.decode`), assigned like a field, copy-on-write: `self.decode = f` (a block param) or `h.decode = &other`. There is no `h.decode = { e => ... }`.
- `= null` makes the callback optional; its result stays an `m`. One with **no parameters** is called by its bare name, null checks included, so `if (onClose != null) { onClose }` runs it twice (an optional block parameter too): write `onClose ?? x` or `let r = onClose`. `&onClose != null` asks whether it's there without calling it, also where the callback may return null; it doesn't narrow (`onClose!` after it). `= { ... }` runs under the field-default rule: other fields as built, no `self`/methods.
- What it holds is **kept**, so a block passed for it must stand on its own, trailing or not (`` `Handler` keeps `decode` in a field, so this block must not write outer state, but it writes `n` ``).
- One function of one type, fixed by the declaration: its type variables must be the type's parameters; no type params of its own, no `emits`, no `{ body }` without `=`. A function each call picks types for has to be a method.
- Printing, encoding and `==` skip it; a type with a required one can't be decoded.

### Methods can't be assigned
`x.m = &f`, `self.m = f` and bare `m = f` are errors, whatever the signatures, through an interface too: `` cannot assign to h.decode: decode is a method of Handler, whose code is the same for every value; to have each value hold a function of its own, declare a block field, `&decode(e: Event!): m` ``. Before v2.6 this was how callbacks were stored. To migrate, turn the assigned method into a block field (placeholder body → required; real body → default block, which sees no `self` and can't call a block the callback takes: for that, `= null` and keep the body in a method), and pass the function to the constructor.

### Field defaults (and `new()` param defaults): only values
Field defaults (`x: T = expr`, `let x = expr`) and `new()`'s parameter defaults are the same kind of code — without an explicit `new()`, field defaults *are* the constructor's param defaults. Both run **while the object is being built**, so one rule covers both: a default sees the values that exist when it runs (other fields, earlier params, the enclosing scope) and **nothing that needs the finished object: not `self`, the type's methods, or its computed fields** — anywhere inside it, blocks and nested functions included. Order:
1. Field defaults, in any order (a default may name a field declared after it). With an explicit `new()`, a field without a default has no value yet, so defaults can't read it.
2. `new()`'s param defaults: see the fields as the defaults left them, plus earlier params (which shadow fields). `new(k: Int! = level)` reads the field even if a top-level `level` exists.
3. `new()`'s body, with `self`.

Errors:
- `` field defaults can't use `read`, a method of Gauge: they run while the object is being built, so they only see the other fields' values; use a computed field or new() `` (same shape for `self` and computed fields).
- `` field defaults can't use `bonus`: it has no default, so only Gauge's new() sets it, after the defaults run; use it in new() or a computed field ``.
- `` new()'s parameter defaults can't use `self`: they run before new()'s body, so they only see the fields' values; use it in new()'s body ``.
- **No field reassignment in the type body** (bare, `+=`, or in a default's block; locals declared in a default are fine): `` fields can't be reassigned in a type body, which runs while the object is being built; give `level` a different default, or set it in new() ``. A `self { }` block can't reassign its statics either.
- A type declared in another type's body is part of that body: it can't use (or reassign) the outer type's methods, computed fields or `new()`-only fields, even from its methods.

So a closure created in a default captures values and can be stored anywhere (`let held = Box.store { x => level + x }`); neither `new()` nor later writes reach it. To use the finished object, write a computed field (`reader: Box! { Box.store { x => read(x) } }`), a method, or `new()`.

Not defaults in this sense: method argument defaults (`f(k: Int! = n)`, evaluated at call time against the receiver), and statics (`self { }` members are evaluated once, immutable, and may use other statics and `self`).

### Zero-arg auto-construction
- A type whose constructor needs nothing constructs on bare reference: `let p = Person` ≡ `Person()`.
- A bare reference to a function requiring a **block argument** is an error (`function requires a block argument`) — same as calling it without a block. Use `&name` to reference it without calling. A function whose args are all optional and whose block has a default auto-calls (`div`).

### Explicit constructor: `new`
```dang
type Greeter {
  greeting: String!
  new(name: String!) {
    self.greeting = "hello, " + name
    self
  }
}
```
- `new(args) { body }` or `new { body }` (no parens when no args). No visibility keyword, no return-type annotation (both errors: `'new' is a constructor, not a method`). Only valid inside a `type` body.
- Overrides the implicit constructor (fields no longer auto-become params; `new`'s arg list defines the signature).
- Constructor args are *local* bindings, distinct from fields even when same-named: `foo = foo + 10` rebinds the arg, does NOT touch `self.foo`; shadows same-named fields; NOT visible in method bodies (only in `new`). Its parameter defaults are scoped like field defaults (see "Field defaults").
- Must return the constructed type (`self`, or a method chain returning it) — last expression must be `Foo!`. Returning another type → `new() must return Wrong!, got String!`; returning `null` errors.
- May chain other methods (propagating their forked `self`); self-field mutation inside a loop accumulates into one fork. Can accept block args: `new(&condition: Boolean!) { ... }`.

### `self`
- Bound during constructor, method, and computed-field execution; not in field defaults (see "Field defaults").
- Bare names resolve against the receiver first: bare `name` reads `self.name`; bare `incrBy(1)` calls `self.incrBy(1)`.
- Field **reads** never need `self.`. For **assignment**: bare `a += 1` / `value = v` forks `self` and sets the field; `self.field = ...` is the explicit form, required only to disambiguate from a same-named local/arg.
- `self` is the value returned by chainable methods.

### Computed fields
```dang
fullName: String! { firstName + " " + lastName }
```
- A member with a type and a body but no arg list — a zero-arg function evaluated on `self` each access (no call parens). Recomputes against the current receiver.
- A defaulted-value member (`computedField: String! = config.name + "_computed"`) is computed once at construction; a `{ body }` computed field is re-evaluated per access.

### Extending a type
```dang
type Bag[+a] { let items: [a]! }

extend type Bag[a] { count: Int! { items.length } }              # every bag
extend type Bag[a: Numeric!] { sum: a { items.sum } }            # bags of a non-null Numeric
extend type Bag[String!] { joined: String! { items.join(" ") } } # a Bag[String!], or what fits one
```
- Adds **methods and computed fields** to a type of the **same module** (`extend type User { … }` for a plain one), from any file and in any order, both at the module's top level. Never to an imported type, a GraphQL type or a built-in. Stored fields, `&` block fields, `new`, `implements`, statics and nested types belong in the original declaration.
- The members are as if written in the original: they see its private fields, and a client sees them wherever it sees the type, whatever it imports. Names in the body resolve through the extension's own file's imports.
- **One declaration per member name** across the type and all its extensions, even ones for disjoint instances.
- Requirements go on the type's own parameters, under the type's own names (types.md "Non-null parameters"); the original's bounds and variance stay. In `Bag[a: Numeric!]` the body knows `a` is a non-null Numeric.
- `Bag[Pet!]` is checked like a parameter of that type: a covariant `Bag[Cat!]!` has its members too, with their signatures as written for `Bag[Pet!]`.
- The **static type** of the receiver decides, never what it holds: `Bag([1, null]).sum` is an error, and so is `bag.sum` in a function generic over a plain `[a]`. `&bag.sum` is held to the same.
- Members of some instances only don't satisfy an interface the type implements.
- In the REPL, declare a type and its extensions in the same entry.

### Equality (`==` / `!=`)
- **Anonymous records** (`{{…}}` literals and `.{{…}}` selections) compare by **value**: equal when they have the same fields and every field is equal. `{{a: 1}} == {{a: 1}}` is `true`; `{{a: 1}} == {{a: 2}}` is `false`; records of different shapes (`{{a: 1}} == {{a: 1, b: 2}}`) don't type-check. Nested records recurse.
- **Named-type objects** compare by **type identity, then stored fields**: equal only when both sides are the same named type *and* every data field is equal. `Rabbit("x") == Rabbit("x")` is `true`; `Rabbit("x") == Rabbit("y")` is `false`. Distinct named types (`Rabbit == Hare`), or a named object and an anonymous record, don't type-check against each other.
- **Computed members are ignored** — a `{ body }` field is behavior, not stored state (re-evaluated per access), so it never participates in equality.
- **GraphQL object handles** compare by **reference identity** (the query that produced them), not structurally — see `graphql.md`. A `.{{ }}` selection, though, materializes an anonymous record and compares by value.

## Mutation and copy-on-write

**Immutable, copy-on-write, checked.** Values never change: a write rebinds a name in the writer's own scope, to a new value or an updated copy. Names are lexical (blocks, nested functions and `&refs` use the variables and `self` where they were written). The compiler rejects any write that could leak out of the scope that owns it.

```dang
type Foo {
  a: Int!
  incr: Foo! { a += 1; self }
}
Foo(42).incr.a == 43          # original Foo(42) untouched
```

- `self.field = value` forks the receiver, substitutes the field, and subsequent `self` references see the fork. The forked instance is what the method returns (typically `self`). Methods that mutate `self` **must return `self`** to surface the updated copy.
- **Fork-per-call**: two calls on the same receiver don't compound — each forks from the original, not the previous result:
  ```dang
  let c1 = Counter(0)
  let c2 = c1.incr     # 1
  let c3 = c1.incr     # 1, and c1.value still 0
  ```
- **Within a method, mutations accumulate inside one fork**: `source.each { item => self.items += [item] }; self` builds up a single forked value. Return type is the concrete type name (`Builder!`) — there is no `Self` keyword.
- **Nested field assignment** `self.a.b.c = x` clones every link on the path, leaving the original tree untouched. Compound forms (`data.a.b.c += 10`) work. Supported but expensive — avoid deep nesting.
- **Indexed writes** take part in a path too: `xs[i] = x`, `self.rows[i].done = true`, `m[k] += 1`, `grid[r][c] = x` copy the list or map along with the objects. Through an index out of range, or a map key that is missing (except for a plain `m[k] = v`, which adds it), the write **raises** rather than reading null. Find-and-update is `let i = xs.findIndex { … }; if (i != null) { xs[i].n += 1 }`.
- Every link of the path must be a non-null stored field: a nullable link is a compile error (`cannot assign to a.maybe.x: a.maybe may be null; assert it with !…`). Assert it to write through it: `a.maybe!.x = 4` raises `non-null assertion failed` if `a.maybe` is null. A computed `{ }` member has nothing to store into, so writing through one is a compile error too.
- **Bare reassignment vs. field mutation**: name resolution at the write site decides the target. A local/arg in scope → `x = value` rebinds it, no fork. A field (not shadowed) → bare `x = value` forks `self`. `self.x = value` always forks and sets the field.
- No CoW for pure functions (no `self`). Chaining is the natural pattern: `Counter(0).incr.incr.incr.value == 3`.

### Compile-time rules
A write must stay in the scope that owns it. Four rules (all compile errors) enforce that:

1. **Top-level bindings are immutable once initialized.** Top-level *statements* and blocks inside them (`let total = 0; xs.each { x => total += x }`) may still reassign them; that's package initialization, and keeps scripts and the REPL working. Functions, methods, `new()`, type bodies and closures inside them can't write a top-level binding, path writes included (`shared.x = …`):
   `` cannot assign to `count`: top-level bindings are immutable once initialized; use a local `let`, a field, or return the new value ``.
   So functions and methods have **no side effects** beyond their own CoW `self`: return the new value instead.
   **Declaration initializers write only locals** either: `let x = …` runs where it is written, or earlier on a read from above, maybe from concurrent `{{ }}` fields, so `let a = { total += 1; 1 }` is `` cannot assign to `total` in `a`'s initializer: … ``. Build the value in a local and return it (`let doubled = { let out = []; xs.each { x => out += [x * 2] }; out }`, `xs.reduce(0) { … }`).
   **Statement-written state stays in statements.** A declaration may run before the statements above it (when something reads it first), so a top-level binding any top-level statement writes (`sum += x`, `box.n = 5` writes `box`) may be read only by statements and blocks in them — not by a declaration (`let avg = sum / 3`: `` `avg`'s initializer reads `sum`, which a top-level statement writes … ``) nor by a function, method or type body (`readSum: Int! { sum }`), which may run while declarations initialize. Pass the value as an argument: `double(sum)`. In a directory module the statement-written set spans every file; in the REPL and literate docs, one entry. One exception, a **snapshot**: a declaration may read such a binding directly in its initializer (not in a block argument, `{{ }}` field or function) when the read comes before every write, in the same file — `let before = ws; ws = ws.withNewFile(…); [before, ws]` — and sees the value from before the writes.
   **Statics** (members in a type's `self { }` block) are immutable once initialized too, from everywhere — top-level script code included: `` cannot assign to `Counter.count`: static members are immutable once initialized; a static method's writes to `self` stay in that call's copy ``.
2. **A block can use the context of its caller; a captured function must be able to stand on its own**: write nothing declared outside it, emit nothing unhandled (types.md "Effects"), and use no non-local `return`/`break`. Reading outer state, own locals and own `self` copy are fine.
   - **Referring to a function captures it**, whatever is done with it, with or without `&`: `let f = &bump`, `[&bump]`, `each(xs, f: &bump)`, `self.cb = f`. Error at the reference: `` Cannot capture `bump`: it writes to `n` outside the function. Call `bump` directly instead. ``, or for one that emits: `` Cannot capture `loud`: it emits `Log` and could run after the handler is gone. Call `loud` directly or capture a function that handles `Log` itself. `` To pass it to a call that only calls its block, call it in one there: `xs.each { x => bump(x) }`.
   - **A function capturing its block param** (`self.cb = f`, `inner(f: f)`, a kept wrapper calling it) needs such a block; the error is at the caller's block: `` `Host.store` captures `cb`, so this block must not write outer state, but it writes `n` ``. Calling the param doesn't capture it: `inner { x => f(x) }` passes on what `inner` needs.
   - **Function values make no promise about their blocks.** What a function does with its block is known only where a declared function or method (or builtin) is called itself. A block passed through a value (`let on = &b.press; on { … }`, a field holding a function, a list element, an `if`), an interface's method or a block param must stand on its own: `` `on` is a function value, which may keep what it's passed, so this block must not write outer state, but it writes `n`; call the function itself, not through `on` ``.
3. **`{{ }}` fields can't write outside themselves**, because fields run concurrently. Inside a field it's an error to write a binding declared outside the field — including the enclosing method's locals or `self` (each field has a private copy, so the write would be silently discarded): `` {{ }} fields run concurrently; this assignment writes `total`, which is declared outside the field ``; to call a closure created outside the field that writes anything (`` {{ }} fields run concurrently; `bump` writes `n` ``); or to call a block param whose block isn't pure (reported at the caller's block: `` `Acc.both` calls `block` inside {{ }}, whose fields run concurrently, so this block must not write outer state, but it writes `total` ``). State declared inside the field is fine, and so are method calls returning updated copies — fields communicate by producing values:
   ```dang
   {{ a: acc.bump.total, b: acc.bump.bump.total }}   # each field forks acc independently
   ```
4. **Defaults see only values.** Field defaults and `new()` param defaults run while the object is being built: no `self`, methods, computed fields, or field reassignment (see "Field defaults" above).

Named functions, methods, and stored callbacks are always pure under rules 1–2, so they're free to call from any field.

## Interfaces and unions

Map 1:1 to their GraphQL counterparts. The interface/union type itself is also a runtime value (`Named != null`) — its namespace, not an instance: it can't be passed for one and no type pattern matches it (likewise an enum's or custom scalar's name is its namespace, and an enum *value* has no members: `Color.RED.GREEN` is an error). Both discriminate with `case` (see control-flow.md) and, for GraphQL values, with inline fragments (see graphql.md).

### Interfaces
```dang
interface Named { name: String! }
type Person implements Named { name: String!; age: Int! }
type Book implements Named & Serializable { ... }   # implements A & B for multiple
```
- A type implementing an interface must provide all interface fields. A method field also satisfies an interface field.
- Missing field → `object X is missing \`f(): T\`, required by interface I`. Incompatible type → `field "f": type ... is not compatible with interface type ...`.
- A `let` member can't implement a public interface field (anyone holding the interface reads it); nor can a child interface redeclare a parent's public field with `let`.
- Interface inheritance: `interface User implements Named { email: String! }` — the child must re-declare (cover) every parent field with compatible types. A child-interface value widens to the parent (and lists: `[User!]!` → `[Named!]!`).
- **Interfaces declared in Dang are structural** (the way to write an interface across schemas): any object, interface or union whose members all have the interface's fields — public, with types fitting by the variance rules below — is a value of it, with or without `implements`, including types from imported GraphQL schemas (Dagger's `Error` is an `Error`). Type patterns on the interface match such values too. Mismatch → `cannot use X! as I!: missing field "f"` / `field "f" is private (\`let\`) ...` / `field "f": type ... doesn't fit ...`. `implements` adds a declaration-site check and a supertype for good (it pins field types; a list of different declared implementations merges to the interface). Structural conformance pins nothing, and a type with only the shape doesn't merge with another to the interface (branches widen to a union, as ever): `[(a :: I!), b]`.
- **Interfaces a GraphQL schema declares stay nominal**: only the types the schema says implement them.

### Variance (interface implementation)
- **Return types** covariant (may be more specific): interface `getData: String` (nullable) can be implemented as `getData: String!`. Weakening is rejected: `return type String is not compatible with interface return type String! (covariance required)`.
- **Argument types** contravariant (may be more general): accept nullable where the interface wants non-null. Extra *optional* args allowed (nullable or defaulted; an extra `y: a` is required, `y: a = null` isn't).
- **Block arguments** too: the impl's block parameter must accept any block the interface's callers pass, with the same parameter names (conformance stays name-based; only function *values* take on a slot's names). An impl block param with a default satisfies a required (or absent) interface block; a required impl block param doesn't satisfy an interface block with a default (`object requires a block argument ... but the interface's block is optional; give it a default block`). The same holds for `&refs` and structural checks. An interface's default (block or argument) only marks the parameter optional; it is never checked or run — the implementation's runs.
- **Bounds** (type parameters, see types.md): an interface method header may declare them (`best[a: Ordered](x: a!, y: a!): a!`), and callers through the interface are checked against them like any generic call. The impl declares the same bounds or fewer (an unbounded `best(x: a!, y: a!): a!` takes the Ordered values callers pass); one the interface doesn't declare is an error: `the implementation bounds a by Numeric, but the interface's callers may pass any Ordered type for a!`. An impl must also take every type the interface's callers may pick for its type variables (declared or implicit), checked across all arguments, the block and the return type together: a concrete `best(x: String!, ...)` for `best(x: a!, ...)` (`type String! doesn't fit interface type a! for every type the interface's callers pick`), one `a` for the interface's `a` and `b` (`type a! doesn't fit interface type b! ...`), or a concrete return for an `a!` return (`return type String! doesn't fit interface return type a! ...`) is an error. The same whole-signature check applies to an interface method with no type variables: one impl variable for an `Int!` and a `String!` argument is `type c! (here Int!) doesn't fit interface type String!`. A return more specific than the interface's (`a!` for `a`) is fine, and the impl's letters don't need to match the interface's. A field holding a function (`pub apply = &ident`) holds one instantiation of it, so it can't implement a generic member. A member without arguments, read like a field, can't have type variables, declared or not.
- **List elements** covariant in nullability and type: `[String!]` satisfies `[String]`; `[Dog!]` satisfies `[Animal!]`.
- **Scalar fields** invariant: `id: String!` does not satisfy `id: ID!`.

### Unions
```dang
union Msg {                # declares its members: the default for a family of types
  Draft { text: String! }
  Add
}
union Pet = Cat | Dog      # names types that exist already, or are generic
```
- **A body declares the members too**: `union Event { Started; Log { message: String! } }` is exactly `type Started {}`, `type Log { message: String! }` and `union Event = Started | Log`. They are sibling types, not nested: construct with `Started` and `Log("hi")` (never `Event.Log`), match with `l: Log! =>`, reuse in another union. Use it for types that belong to the union; use `=` for types that exist already or are generic. The two don't mix.
  - A member is a type without the word `type`: docstring, directives, `implements`, then braces holding whatever a type's may (fields, defaults, `let`, methods, block fields, `self`, `new`, nested types), or no braces (`Started` and `Started {}` are the same). Up to its braces it stays on one line.
  - The body itself holds only members, separated by newlines or `;`: no `type` keyword, no fields or methods of the union (`a union has no fields or methods of its own: …`). Neither the union nor a member takes type parameters. A name always declares a **new** type, so it can't be that of another type or value declared in the same scope (across the module's files, at the top level): `Circle is already declared (line 3), and union Shape declares a new type Circle here: …`. A builtin's, an imported or an outer scope's name is shadowed, as by any `type`, and a directive `@done` doesn't collide with a member `done`.
- Members must be **object types** (no scalars/interfaces/enums) → `union member X must be an object type, got enum`. Flat unions only.
- Members must exist. A `case` pattern on a union must overlap it — a member, the union itself, or an interface or union a member belongs to; any other type → `type X is not a member of union Pet`.
- A `case` with type patterns covering every member is exhaustive (no `else` needed, non-null result; a nullable operand also needs `null =>`); missing members still type-checks, but an unmatched value yields `null`, so the result type is nullable. Add `else => ...` to keep it non-null.

### Comparison
| | what it is | members | discriminate with |
|---|---|---|---|
| interface | shared field contract | types that *implement* it | `case` type patterns, inline fragments |
| union | closed set of object types | object types only, listed or declared in its body | `case` type patterns, inline fragments |
| enum | closed set of named constants | bare identifiers (`RED`) | `case` value patterns |
