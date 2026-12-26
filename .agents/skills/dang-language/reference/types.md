# Types, Nullability, Flow-typing, Enums, Scalars

## Built-in types
- `Int!`, `Float!`, `String!`, `Boolean!`, `ID!`
- `[T]` and `[T]!` — lists
- `{{ ... }}` — records (always non-null)
- `Decoded` — decoded data not yet given a type (see stdlib.md)
- custom GraphQL scalars: `URL`, `Timestamp`, ...
- user-defined: `type`, `interface`, `union`, `enum`, `scalar`

## The `!` sigil (nullability)
- `T!` — non-null `T`; `T` (no bang) — nullable `T`.
- Assignability: `T!` satisfies `T`, but `T` does **not** satisfy `T!` (`null` can't init a `T!` slot).
- `!` is a postfix wrapper on a (possibly list) type: `[String!]!` = non-null list of non-null strings.
- Object/`type` literals are always non-null (no nullable-object form).
- `[T]` and `Int!` are unrelated — you can't assign `Int!` to `[Int]`.

### List nullability matrix
| written | meaning |
|---|---|
| `[T]` | nullable list of nullable T |
| `[T]!` | non-null list of nullable T |
| `[T!]` | nullable list of non-null T |
| `[T!]!` | non-null list of non-null T |

## Null propagation
- `nullable.field` is nullable even if `field: T!`.
- Chains short-circuit: `a.b.c` is null if any link is null.
- Function values can be null (a list element `fs[0]`, `&h.hook` off a nullable `h`, an `if` without `else`): not callable until checked (`if (f != null) { f(1) }`), asserted (`fs[0]!(1)`, the call form of `!`), or defaulted with `??`. `h.hook(1)` through a nullable `h` still propagates null.
- Operators do **not** propagate null: arithmetic (`+ - * / %`, incl. string/list `+`) and ordering (`< <= > >=`) need non-null operands, so `xs[0] + 1`, `m["k"] * 2`, `"hi " + maybeName` are type errors (`operator addition is not defined for nullable type Int: …`). Use `!`, `??`, or a null check. `==`/`!=` accept nullable operands.
- Recover via `??` or flow narrowing (below).

## Type variables
- single lowercase letters (`a`, `b`), used in generic signatures, inferred at call sites.
- Where a type is expected of a call (an argument, a typed `let`, a declared result, `emit`'s handler or row), it pins the variables its result holds as a generic type's arguments before the arguments and block are checked: `map[b](…): Cmd[b]!` where a `Cmd[Msg!]!` is expected maps to a `Msg!`. Through a chain too: a method returning its receiver's own type (`rescuing(…): Cmd[m]!` on `Cmd[m]`), whose parameters only take `m` from the caller (not `peek(&f(x: m): …)`, whose block gets one), passes what's expected of it on to its receiver, so `fetch(q).map { r => Loaded(r) }.rescuing { e => Failed(e.message) }` needs no `:: Msg!`.
- Opaque in the body: pass, return, `==`/`!=` only (`x * 2` on an `a` is a definition-time error) — unless bounded (below).
- **`x: a` vs `x: a = null`**: a bare `x: a` must be passed, in functions, methods, constructors, interface methods and builtins alike, whatever `a` has become: with `id(v: a): a`, `id()`, `toString()`, `[1, null].contains()` and `[1].reduce { acc, x => acc }` are `missing required argument: "v"` etc. (pass `null` if you mean it: `reduce(null) { ... }`), and a bare `id` or `xs.contains` is a reference to the function, not a call. So an implementation can't add one to an interface's method. `x: a = null` makes it optional, and takes an `a` or nothing: the body sees `x` as `a?` (check it, or `x!`; `opt(x: a = null): a { x }` is an error), and leaving it out or passing `null` says nothing of `a`, while an argument that may be null makes `a` its non-null form (`Close` from `if (open) { Close } else { null }` makes a `Close!`).
- **`x: a = held`** (a default that is an `a`; a method's, function's or constructor field's): callers see `a?` as for `= null`, since leaving it out or passing `null` selects the default; the body sees a plain `a`. `x: a! = held` is an `a?` to callers too, and an `a!` in the body. A default that may be null (`x: a = [y][5]`) leaves the body an `a?` if `a` is the function's own variable. Over the enclosing type's, as `take(x: t = [held][5])` in a `Box[t]`, it is an error, as it is for a field (`x: t = null` is fine in a method). So `&b.take` for `take(x: a = held): a` on a `Box[Int!]` is `(x: Int): Int!`, and `f = &b.take; f = &b.get` (which needs its `x: a`) is `cannot use (x: Int!): Int! as (x: Int): Int!`. Either function still joins (`[&b.take, &b.get]` takes an `Int!`), but an invariant type or record holding them doesn't: `[Held(&b.take), Held(&b.get)]` is `no common type between Held[(x: Int): Int!]! and Held[(x: Int!): Int!]!` unless declared `Held[+a]`.
- **Explicit type parameters** (optional): `name[a, k: Ordered](...)` right after a function or method's name, and on an interface member header (`interface Ranker { best[a: Ordered](x: a!, y: a!): a! }`; see objects.md variance for implementing one). Without a list, variables are implicit; with one, it must declare every variable of the signature, each once, and use every one it declares (`type variable b is not declared`, `type parameter b is not used`).
- **`Ordered` bound**: Ordered types are `Int!`, `Float!`, `String!`, `Boolean!`, enums (declaration order), custom scalars, and lists and `{{ }}` records of those (element by element) — exactly what `< <= > >=` compare and `.sort`/`.sortBy` order. Not objects, unions, decoded data or nullable types.
  - In the body, values of a bounded **`a!`** compare (`x < y`) and satisfy other bounds (call another `[k: Ordered]` function, `xs.sort` on `[a!]!`). A bare `a` may be null, so `<` refuses it; an unbounded `a` has no order (`declare it [a: Ordered]`).
  - The bound ignores nullability: `[a: Ordered](xs: [a!]!)` takes an `[Int!]!` (a is Int).
  - Checked at each call where the type is supplied: `mySortBy(people) { p => p }` → `cannot use Person! for k: Ordered` at the block. A type still unknown at the call (`mySort([])`, a `reduce([])` accumulator) keeps the bound and is checked wherever it is learned.
  - `Ordered` is a constraint, not a type: `x: Ordered!` is an error.
- **`Numeric` bound**: exactly `Int!` and `Float!`. Values of a bounded `a!` take `+ - * / %` and unary `-` (numeric `+` only: no string/list concatenation); `xs.sum` on `[a!]!` works. Result types: `a! op a!` and `a! op Int!` are `a!` (so `/` is Int division when a is Int), `a! op Float!` is `Float!`; two different Numeric parameters (`a! + b!`) are an error. A bare `a` may be null and is refused; arithmetic on an unbounded `a` says `declare it [a: Numeric]`. Checked at calls like Ordered (`mySum(["a"], "")` → `cannot use String! for a: Numeric`).
- Bounds combine with `&`: `[a: Ordered & Numeric]` compares and adds, also against number literals (`if (x < 0) { -x } else { x }`). Numeric doesn't imply Ordered.
- **Types declared in generic code** (`type T { item: a! }` in `f[a]`'s body; a type in `Box[t]`'s body or methods) are a different type for each choice of the type variables in scope, whether or not they mention one, and work normally within one call (or, for a generic type, in its own code on a `Box[t]`). Their values can't leave it:
  - not into a binding declared outside the function, however held (list, record, function over it): `cannot use T! here: T is declared in the scope of the type variable a, ...`;
  - not back out of a supertype declared outside: a value may be returned as an outer interface, but `case`/`rescue` patterns on the local type are refused there (`pattern T! can't be told apart from other T values: ...`); patterns on operands typed by the call's own types are fine;
  - in a generic type: a field can't hold one (`this field has one type for every t`), and a method taking/returning one, or the nested type's constructor, can't be used through an instance for other arguments or from outside (`cannot use "wrap" of a Box[Int!] here: ...`).
  - in a generic type (its body or methods, however deep), for now: no `self { }` statics on such a type and no body (methods, `new()`, statics) on such a scalar — `Inner can't have a self { } block: it is declared in the scope of Host's type parameter t, ... its statics would be shared by them all`. They are kept once per declared type, and every instance declares its own. A bare `scalar Tag`, an enum, and the generic type's own `self { }` are fine. Types in a generic *function* are not refused this way.
  - Fix: declare the type outside the generic code (with its own type parameter), or keep its values in locals of the call.
- **Variance of generic types** (`type`, `interface`, `union` parameters; never a function's): bare `a` is invariant (`Box[Cat!]` is no `Box[Animal!]`); `+a` covariant (`Handler[Add!]` is a `Handler[Msg!]`, and `[click(Add), click(Toggle(1))]` joins at `[Handler[Msg!]!]!`); `-a` contravariant. Every member must use the parameter its way as readers see it: a `+a` only produced (field types, method results, a block's argument), a `-a` only consumed; an invariant generic type's argument fits neither (`Box can't be covariant in a: member value: Ref[a]! holds it in ...`). A union's members must share its variance; an erased `case` pattern must take every argument the operand's variance allows.
  - **Sealed methods**: in a `type` (not an interface), a method that goes against the variance (`decoding(&f(e: Event!): m): Handler[m]!` in `Handler[+m]`) is allowed but **sealed**: it can't be assigned, from outside (`h.decoding = &g`) or inside (`self.decoding = …`, `decoding = …`) — `Handler.decoding is sealed: it takes an m, and Handler is covariant in m, ...`. Its body is the type's own code, parametric in `m`, and writes copy, so it can only build new values (`self.decode = &f; self`, where `decode(e: Event!): m` only produces and stays assignable). A field holding a function (`pub take = &helper.take`) is data and can't be sealed: still an error. An interface's members are never sealed (implementations are concrete), so a covariant interface can't consume its parameter at all.

```dang
mySortBy[a, k: Ordered](xs: [a!]!, &key(item: a!): k!): [a!]! {
  xs.sortBy { x => key(x) }
}
largest[a: Ordered](x: a!, y: a!): a! { if (x < y) { y } else { x } }
mySum[a: Numeric](xs: [a!]!, zero: a!): a! { xs.reduce(zero) { acc, x => acc + x } }
mean[a: Numeric](xs: [a!]!): Float! { xs.reduce(0.0) { acc, x => acc + x } / xs.length }
```

## Emits: `emit`, `handle`
- `emit v` hands `v` to the nearest dynamically enclosing handler for its type and **carries on** (unlike `raise`, it doesn't unwind); its value is `null`. `v` must be non-null and of a named type, not a list or record (`emit needs a value of a named type, got [Int!]!; wrap it in a type of its own, so handlers can tell it apart`). Where it goes pins its type arguments, like a declared result: `emit load("x") { r => Loaded(r) }` under a `Cmd[Msg!]` handler or row is a `Cmd[Msg!]`.
- `expr handle { x: T! => … }` runs a clause for each value of `T` that `expr` emits, synchronously, in the middle of the code that emitted; the result is `expr`'s value. One `handle` takes several types (one clause each); others pass on outward. A clause may write the enclosing code's locals — at each emit it takes, so writing one null ends a null check made before the emit (`` `x` is checked for null before something is emitted to a handle whose clause may set it to null … ``; an emit leaving a nested function through its row, or relayed by a clause, counts too, so re-check an enclosing local that is assigned anywhere, or bind it with `let`), and a clause can't rely on a check outside it that it undoes itself — `raise` (which unwinds, stopping at the first), or `emit` (to the handlers around the `handle`, not itself). It can't `return`, `break` or `continue` out of itself (``a handle clause runs in the middle of the code that emitted, which carries on afterwards, so it can't `return` ``). Postfix, at `rescue`'s precedence.
- **Rows are required**: a function or method that lets an emit out declares it on its signature, `f(n: Int!): Int! emits Log | Tick`; otherwise `` `f` emits Log here, but declares no emits: add `emits Log` to its signature, or handle it ``. Calls route the callee's row, instantiated for the call (`forward[m](c: Cmd[m]!): Int! emits Cmd[m]`). An emit reaching the top level is an error (`… which nothing handles: handle it …`). To handle an `emit` itself, parenthesize it: `(emit x) handle { … }`; `emit x handle { … }` handles what computing `x` emits. Errors qualify a type only where its bare name wouldn't mean it (`emits NotesB.Note`): write it as they do.
- A row holds **one type per type constructor** (`emits Cmd[A!] | Cmd[B!]` is an error): the constructor is the key handlers dispatch on at runtime, so `Cmd[A!]` and `Cmd[B!]` are told apart by the checker, not by the handler. The key is the declaration, not its name: two modules each declaring `type Note` give two keys (a handler for `A.Note!` takes none of `B.Note`'s emits, and `emits A.Note | B.Note` is fine).
- **Inherited from interface members**: an interface member declares what implementations may emit (`update(msg: m): Comp[m]! emits Cmd[m]`), so callers through the interface know what to handle. A method declaring no `emits` takes its member's row — a lookup, not inference, so the method emits it even when called on the concrete type. It is taken in the method's own type variables: `send[b](x: b!)` implementing `send[a](x: a!) emits Log[a!]` emits `Log[b!]` (one its signature doesn't determine, as when two of its variables stand for `a`, isn't inherited: declare it). A row's type variables are solved with the rest of the signature, so implementing `send(x: Int!) emits Log[Int!]` with `send[b](x: b!) emits Log[b]` is an error (`Impl.send emits Log[b] (here Log[Int]), but Out.send may only emit Log[Int!]`). A method's row, declared or inherited, must be part of every member it implements, in each interface (`Loud.run emits Log, but Step.run emits nothing: …; declare it there`); an interface extending another can't widen a member's row either. A type satisfying an interface structurally, without `implements`, is held to the same rule: `cannot use Loud! as Runner!: field "run": type (n: Int!): Int! emits Log doesn't fit (n: Int!): Int!`.
- **Variance**: rows are checked by assignability, so `Cmd[+m]` makes a `Cmd[At!]` fit `emits Cmd[Msg!]` (with `union Msg = At | …`); an invariant `Box[A!]` is no `Box[AB!]`. Two instances of one type a block emits join (`Cmd[At!]` and `Cmd[Reset!]` → `Cmd[PMsg!]`); types that don't join are an error. A wrong instance is reported with how to fix it: handle it and emit the row's type in its place — `emit x.map { … }` when the type has a `map` returning another instance of itself.
- **Open clauses**: `cmd: Cmd =>` leaves the type arguments to what the handled code emits, joined (here a `Cmd[CMsg!]`, so `cmd.decode(…)` is a `CMsg`). An error when it emits no `Cmd` (``… nothing to infer `c: Cmd`'s type arguments from; write them (`c: Cmd[…]! =>`), or drop the clause``) or ones that don't join (`… is ambiguous: write its type arguments`). Typical forwarding: `child.update(msg) handle { cmd: Cmd => emit cmd.map { m => At(i, m) } }`.
- **Blocks count against their enclosing function**: blocks declare no row; what a block emits is routed where it is passed, through the handlers around that call, against the function it's written in (`xs.each { x => check(x) }` in a function that `emits Invalid`). So a function can't call its own block parameter inside a `handle` of its own (`` `body` is called inside a handle in `quietly`, … ``), and a function value that emits can only be called or passed to be called — not stored, returned or put in a collection (`Button.onClick` storing a block that emits is an error: it would run outside any handler). One of several functions (`if (now) { &b.press } else { &b.onClick }`, a `case`, a list's elements, a variable or field another function is assigned to) counts as storing its block if any of them does, in either order. Nor can it be passed to an interface's method, or to a block parameter taking a block, which may store it (`` `onClick` is known here only by its signature, and may store `f`, so this block may run outside any handler here and must not emit … ``): handle inside the block.
- **No emits from defaults, `new()`, `{{ }}` or concurrent code**: a type's field defaults and statics run whenever its values are made (`Thing's field defaults and statics run whenever its values are made or used, outside any handler around this; handle it here`), an argument's default may not emit even what its function declares, `new()` can't declare a row, and `{{ }}` fields run concurrently (`{{ }} fields run concurrently, so nothing in a field may emit; handle it inside the field`). Handle inside instead: `{{ a: work(1) handle { l: Log! => null } }}`.

```dang
type Invalid implements Error {
  field: String!
  message: String!
}

check(field: String!, ok: Boolean!, message: String!): Boolean! emits Invalid {
  if (!ok) { emit Invalid(field, "${field} ${message}") }
  ok
}

validate(s: Signup!): Signup! emits Invalid {
  check("name", s.name != "", "is required")
  s.tags.each { t => check("tags", t == t.toLower, "must be lowercase") }
  s
}

let problems = {                                             # every problem, in order
  let found: [Invalid!]! = []
  validate(bad) handle { e: Invalid! => found += [e] }
  found
}
let strict = validate(s) handle { e: Invalid! => raise e }   # or stop at the first
```

## Type hints / casts: `::`
- `expr :: Type!` annotates an expression's type.
- Binds only a bare `Term` on the left — wrap compound exprs in parens: `(a + b) :: T!`.
- `::` is the explicit materialization/coercion boundary: `String` → custom scalar (`URL!`, `Timestamp!`, `JSON!`), enum (`"PASSED" :: Status!`), and `ID` coercions go here. The reverse degrade also works: `myUrl :: String!`, `p :: String!`. So do custom scalar → custom scalar casts, which turn the text into the target scalar through its `new()` hook (validated): `j :: Dagger.JSON!`, `d :: JSON!`, through list/map wrappers too (`[Blob!]! :: [JSON!]!`).
- Coercion source is limited: only **`String`** values and custom scalars coerce to custom scalars (enums only from `String`), and custom scalars back to `String`. `42 :: URL!` is rejected **statically** (`type hint mismatch: Int!, but hint expects URL!`).
- Enum casts of a string **literal** (quoted, or a template with no interpolations) are checked **statically**: `"NOPE" :: Status!`, `` s == `NOPE` `` → `"NOPE" is not a value of Status; expected one of …` (or `did you mean "PASSED"?` for a near miss like `"PASSD"`), in casts, comparisons, arguments, typed slots and `case` patterns alike. A computed `String` is checked at **runtime** (`s :: Status!` → `invalid enum value`), and raises there. A literal handed to a builtin scalar whose `new()` is Go-native (`Regexp`, `JSON`, `YAML`, `TOML`) is checked statically too: `"{" :: JSON!` → `invalid JSON: unexpected EOF`, at compile time; a scalar with a Dang `new()` validates its literals at runtime.
- Nullable → non-null casts are checked at **runtime**, rejecting null: `JSON.decode("null") :: String!` → `null is not allowed for String!`.

Two uses to keep distinct:
- type *hint* — narrowing/disambiguation, e.g. `[] :: [String!]!` pinning a type variable (rarely needed: empty literals usually infer from context — see stdlib.md).
- type *cast* — coercion, e.g. `myUrl :: URL!`. The runtime-assertion behavior for non-null casts is a footgun.

## Coercion rules
- Assignment / arguments: pure subtyping, **no** scalar coercion — a non-literal `String!` won't pass where `URL!` is expected (`cannot use String! as URL!`).
- **Exception 1 (refine)**: *literal* expressions (string/template literals, list literals of them, map literals whose values are) auto-coerce to compatible scalars at value-handoff boundaries (call args, typed slots, returns) — `fetchURL(url: "https://…")` and ``fetchURL(url: `https://${host}`)`` both work.
- **Exception 2 (degrade)**: a **custom scalar value** (Path, ID, URL, Regexp, JSON, schema scalars — every non-primitive scalar) auto-degrades to `String`/`String!` at the same value-handoff boundaries (call args, typed slots, returns, reassignment, `::`, case-clause values) — custom scalars are strings underneath. So `dir.file(p)` works where `file(path: String!)`. Any expression qualifies, not just literals — the mirror image of the literal rule. No transitivity: `Path!` still can't flow into `URL!` (`cannot use Path! as URL!`); only an explicit cast converts one custom scalar to another.
- `::` casts: explicit `String`/enum/`ID` coercion permitted, both directions for scalars, and custom scalar → custom scalar.
- List merges are pure — `String!` does not become `ID!` element-wise, and `[p, "b"]` is `no common type between Path! and String!` (degrade applies at boundaries, not merges).

## Flow-sensitive typing (null narrowing)

Narrowing applies to **bare symbols** (locals, and bare `self`-field references inside methods), and to **paths of stored fields from an immutable local**: `d.model`, `d.model.owner`, where `d` is a parameter, `let`, block parameter or `case` binding that nothing in its scope assigns (`d = …`, `d.x = …`, `d.n += 1`, nested closures included). Values are copied on write, so such a path reads the same each time.

```dang
if (x != null) { print("got " + x) }   # x is T! in the then-branch
if (x == null) { return "no value" }    # x is T! after the guard
if (x == null) { ... } else { ... }     # x is T! in the else
loop { if (x == null) { break }; x = x.next }   # x is T! after the guard
```

### Diverging constructs are narrowing-aware
- `return`, `raise`, `break`, `continue` all count as diverging.
- Code after a diverging guard sees the narrowed type for the rest of the enclosing scope.
- `else if` chains: the outer guard's falsy facts still apply afterward.
- Sequential guards accumulate, each narrowing independently in order.
- At script top level, a guard narrows the later top-level *statements* only: a declaration (`let`, function) may run before the guard (a `let` runs early when something above reads it), so `if (x == null) { raise … }; let y: Int! = x` is still an error.
- `case` clauses narrow like guards: after `null => …`, later clauses see a bare-name (or immutable-local path) operand as `T!`; in an operand-less `case`, later clauses see earlier conditions' falsy facts (`x == null => …` then `x` is `T!`), and each clause body its own condition's truthy facts. A clause matching a non-null value narrows the operand in its body.

### Compound conditions
- Guard with `or`: entering the diverging branch means *both* checks failed, so **both** narrow afterward:
  ```dang
  if (x == null or y == null) { raise "missing" }   # both x, y are T! after
  ```
- Compound `and` *inside a then-branch* narrows both operands in that branch:
  ```dang
  if (maybe != null and other != null) { maybe + other }   # both T! here
  ```
- The right operand of `and` sees the left's truthy narrowing, and of `or` the left's falsy one, so guards work inline: `x != null and x > 0`, `x == null or x > 0`.

### Reassigning a narrowed name
- A narrowed name may be assigned anything its declared type allows (`x = x.next`). A non-null value keeps it narrowed; a possibly-null one ends the narrowing until the next check.
- So do `self.x = v` (for the bare field `x`), calling a closure that assigns `x` null, and calling a block parameter (for anything declared outside the function taking it). Writes in the other branch of the same `if` or arm of the same `case`, in a branch that returns (or breaks/continues, for the rest of the loop body; not inside a `rescue` operand or a block passed to a Dang function, where a raise before the exit may be rescued), or in an uncalled nested function don't count.
- A field write evaluates its value before walking the target's path: in `x.n = v` (or `+=`), a value that may null `x` ends its narrowing for the write (compile error); compute the value into a local first, or assert `x!.n = v`.
- A block or nested function can't rely on an outer check of `x` if it may run again or later after `x` is set to null (the block assigns `x` null itself, or `x` is set to null after a nested function or stored block reading it is created): compile error. Check inside it, or bind the checked value to a local.

### Limitations (the surprising gaps)
- Narrowing is **intra-procedural** — calling a function doesn't carry narrowed types across.
- **`and`-guard does NOT narrow**: `if (x == null and y == null) { raise … }` tells us only that *at least one* is non-null afterward, so neither narrows.
- **Other field accesses don't narrow**: a null check on `h.val` narrows later `h.val` reads only as a path from an immutable local (above). Not when `h` is assigned anywhere in its scope, nor through a computed member or method (each read runs it again), a GraphQL object's field (each read may query), an interface-typed value's field, `self.x`, a top-level binding or a call. Workaround: bind to a local first — `let v = h.val; if (v == null) { … }`. Same for a computed member (`text: String { … }`) used by its bare name: each read calls it again.
- In an `else` after a `== null` guard, the variable is known *null* (not `T!`) — using it as non-null there errors.

### Type narrowing via `case`
```dang
case (animal) {
  c: Cat! => c.purr     # c is Cat!
  d: Dog! => d.bark     # d is Dog!
}
```
- `binding: TypeName! => …` binds the operand narrowed to the pattern type (the `!` is required; null matches no type pattern). The pattern may be any type that overlaps the operand's: lists, maps and records too (see control-flow.md).
- `rescue` typed clauses narrow the bound error the same way.
- Recovers a concrete value from a widened conditional: an `if`/`else` over divergent branches infers as a **union**, which `case` then narrows.
- An `if`/`else` where one branch is `null` infers **nullable**; divergent concrete branches widen to a common interface/supertype, or to a union when unrelated. Only *using* the result forces the union/narrowing.

## Enums

```dang
enum Color { RED GREEN BLUE }
```
- Members are bare `CAPS` identifiers separated by whitespace/newlines — **NOT commas** (`RED, GREEN` is a syntax error).
- Accessed as `Color.RED`. A bare `RED` is NOT in scope on its own (`let x = RED` → `"RED" not found`; imported enums' values are the exception, see graphql.md) — but **where a `Color` is expected** it is `Color.RED`: call/constructor/method and directive arguments (`paint(RED)`, `@cache(policy: NEVER)`), typed `let`/fields/defaults/reassignments (`let c: Color! = RED`), a declared result (`f(): Color! { RED }`, `return RED`), a block argument's result (`pick { RED }` with `pick(&f: Color!)`), a `::` hint (`RED :: Color!`), elements of an expected `[Color!]`, fields of an expected record (`let r: {{c: Color!}}! = {{c: RED}}`), either side of `==`/`!=`/`<` against a `Color`, and `case` value patterns on a `Color` operand (`RED => ...`, exhaustive too).
- A binding of the same name wins: a local, param, field, declaration, or an unambiguous import of a non-enum value. Builtins (`JSON`, `URL`) and another enum's imported value never do; where it doesn't fit an argument or typed binding, the error hints `did you mean Color.RED?`. Two enums sharing a value name are told apart by the expected type. A CAPS name the expected enum lacks → `"PURPLE" is not a value of Color; expected one of RED, GREEN, BLUE` (or `did you mean …` when close).
- `Color.values` → `[Color!]!` (a real list: `.length`, `.contains`, indexing).
- Equality compares by value; values of different enums / different members are not equal.

```dang
usersByStatus(status: Status.ACTIVE)
UserSort(field: UserSortField.NAME, direction: SortDirection.DESC)   # into input objects

case (c) {
  Color.RED => "stop"
  Color.GREEN => "go"  # every member named: exhaustive, String! (no else needed; a nullable c also needs `null =>`)
}

"RED" :: Color!      # validated coercion; a literal that isn't a value ("NOPE" :: Status!) is a compile error, a non-literal String is checked at runtime
```

## Custom scalars

```dang
scalar Email
scalar URL
```
- *Literal* expressions auto-coerce to a compatible scalar at value-handoff boundaries (call args, typed slots, list and map literals, returns) — including backtick templates with `${...}`.
- A *non-literal* String (a variable or `a + b`) does NOT auto-coerce — needs an explicit `::` cast: `fetchURL(url: myUrl :: URL!)`, `(base + domain) :: URL!`. Otherwise `cannot use String! as URL!`.
- List merging is pure/invariant: `["abc" :: ID!, "def"]` → `no common type between String! and ID!`.
- Runtime materialization supports `String -> custom scalar`, `custom scalar -> String` and, in an explicit `::` cast, `custom scalar -> custom scalar` (`42 :: URL!` is a type error).
- Scalars from GraphQL responses flow naturally; no cast needed.
- **Decoding** (`JSON`/`YAML`/`TOML.decode`) differs by owner: a scalar from an imported **schema** accepts any JSON value (object, array, number, ...) and holds it as JSON text; a **Dang-owned** scalar — `scalar Foo` you declare (with or without a body), `JSON`, `YAML`, `TOML`, `Path` and `Regexp` — accepts **only a string** (`expected string for scalar Foo, got array`). For data of any shape, use `Decoded`. Details in stdlib.md "Coercion during parsing".
- Values flow **out** freely: every custom scalar **degrades to `String` at value-handoff boundaries** (Coercion rules, Exception 2), and `toString`/interpolation yield the raw string. String *methods* still need a String receiver — degrade through a slot or cast first (`(u :: String!).toUpper`).
- Equality, list membership, records/lists all work between values of the same scalar. A string *literal* converts to the scalar (`urlValue == "https://…"`); a non-literal `String` needs a cast (`urlValue == (s :: URL!)` or `(urlValue :: String!) == s`).
- The `Path` scalar carries its own methods and normalizes on construction — see stdlib.md. It is declared with the scalar-body syntax below.
- `JSON`, `YAML` and `TOML` are builtin scalars of valid text in their format, validated on construction; as values they hold `encode`/`decode` (see stdlib.md). A schema's `scalar JSON` (e.g. `Dagger.JSON`) is an ordinary schema scalar, below, and a separate type; unqualified, `JSON` is the builtin.
- A scalar from a connected schema whose server returns a non-string value (a number, object, …) holds that value's JSON text, and sends it back as the same value.

### Scalar bodies: methods and the `new()` hook

A `scalar` declaration may carry a body of **methods** and at most one
**`new()` hook** — the string-refinement pattern (a scalar that normalizes/
validates its underlying string and offers behavior):

```dang
scalar Slug {
  new(raw: String!) {                # runs at EVERY materialization
    raw.trimSpace.toLower.replace(" ", "-")
  }
  words: [String!]! { (self :: String!).split("-") }
  first: String! { self.words[0] ?? "" }
}
```

- **`new(raw: String!)`** takes exactly one non-null String parameter and its
  body returns **`String!`** — the canonical underlying string; the runtime
  wraps it into the scalar. It runs at every way a value comes to exist:
  string literals in scalar-typed slots, `:: Slug!` casts, codec decode, and
  the derived constructor. A `raise` in the hook surfaces as a recoverable
  materialization error at the offending slot. `self` is unavailable inside
  `new()` (no value exists yet).
- Declaring `new()` makes the scalar's name callable as a **constructor
  function**: `Slug(anyStringExpr)` — the entry point for non-literal
  Strings, mirroring how `type` names double as constructors.
- **Members must be methods** (computed members or functions, `let` for
  private helpers) — stored fields are rejected; a scalar carries no state
  beyond its string. Inside a method, `self` is the non-null scalar; get the
  raw string via degrade (`let s: String! = self`) or `self :: String!`.
  Sibling methods are callable bare or via `self.`.
- Construction is total only if the hook never raises; equality is semantic
  when the hook normalizes (`Slug("A b") == Slug("a-b")`).

### `ID!`
- Its own scalar, not a `String` alias: `String!` does not unify with `ID!` (no implicit interop). But string *literals* still coerce into `ID!` slots (`idSlot: ID! = "abc"`).
- Scalar fields are **invariant** across interface implementation — `id: String!` does not satisfy `id: ID!` (see objects.md variance).
