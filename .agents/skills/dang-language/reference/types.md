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
- **`a?`** is an `a` or null, whatever `a` is, at that one use; every other `a` stays what the caller picks, and `a!` its non-null form. `opt(x: a? = null): a? { x }`; `orElse(x: a?, y: a): a { x ?? y }` gives an `Int!` for `orElse(maybeInt, 4)`. Goes wherever an `a` does (`[a?]!`, `Map[a?]`, `{{v: a?}}`, block parameters, fields, locals, `implements Src[a?]`). The body checks it before using it as an `a` (`f(x: a?): a { x }` is an error). `x: a?` may be left out with or without `= null`, like `x: Int`. An `Int` for it makes `a` an `Int!`, which a block then has to give: with `orCompute(x: a?, &other: a): a`, `orCompute(maybeInt) { null }` is an error. Only a type variable takes it: `Int?`, `[a]?` and `a?!` are syntax errors.
- **A signature writing `a!`** makes its bare `a` nullable, in the body and for callers (`keepIf(x: a!, k: Boolean!): a { if (k) { x } }` gives an `Int` for an `Int!`), **unless** `a` is also what a list, map or other generic type holds, in any form (`[a]`, `[a!]`, `Map[a]`, `Box[a]`), or is bare in a record's field. Then `a` is exactly what that holds: `add(xs: [a]!, x: a!): [a]!` of `([1], 2)` is an `[Int!]!`, and a result that may be null must say `a?`: `pick(xs: [a]!, x: a!): a { xs[0] }` is an error, `: a?` is right.
- **An `Int!` for an `a!` makes `a` an `Int!`** unless another argument says that it may be null (a typed `[Int]!`, a `[1, null]`, an `Int` or `null` for a plain `a`, a function reference that may return null). An empty literal says nothing: `add([], 3)` is an `[Int!]!`, so `add([], 3).sum` is 3, `[1, 2].reduce([]) { acc, x => add(acc, x) }` is an `[Int!]!`, and `single[a](x: a!): Box[a]!` of `1` is a `Box[Int!]!`. To add nulls later, start from a nullable type: `let xs = add([] :: [Int]!, 2); xs += [null]`. Not a block: with `pair[a](x: a!, &d: a): [a]!`, `pair(1) { null }` is an error; declare `&d: a?` and `[a?]!`, or pass a function reference. A signature with only `a!` and bare `a` (`keepIf`, above) still gives an `Int`.
- **A saved generic function has one type for all its calls** (`let f = &add`), decided by its first call, by the rules above: `f([], 3)`, `f(x: 3, xs: [1])` and `add([1], 3)` are all `[Int!]!`. The type expected of that call's result counts too: an invariant one is taken as it is (`let c: Cell[Int]! = mk(1)`), and one letting what the result holds be null says that `a` may be where the arguments leave that open, so after `let xs: [Int]! = f([], 3)`, `f(xs, 4)` is fine (and a block of that first call gets an `Int`). An `Int!` or `Int` for a result `a!` says nothing. An event expected counts too, for each variable it is invariant in: for a method `tell(x: a!): Cell[a!]! emits Exact[a]!`, a `Cell[Int!]!` leaves open whether `a` may be null, and `emits Exact[Int]!` says that it may. It says nothing of one it is covariant in: for `set(key: k!, value: v!): [v]! emits Put[k, v]!` with a `Put[=k, +v]`, a Cat put where `Put[String!, Pet!]!` is handled still gives a `[Cat!]!`. One it is contravariant in counts only where the event takes nulls (`Logger[Pet]!`, not `Logger[Pet!]!`). Two annotations that let nothing be null can still leave `a` nullable: an interface or union the result is taken as (`let s: Src[Int!]! = b.held(1)`, where `held` gives a `Held[a!]!`), and an invariant type for a call taking a block (`let c: Cell[Int!]! = q(1) { v => [v] }`). Leave the call's own binding unannotated there, and annotate a second one (`let h = b.held(1); let s: Src[Int!]! = h`). Nor does the annotation reach a first call nested in another's arguments or a block: write `let xs: [Int]! = f(f([] :: [Int]!, 1), 2)`, `ys.reduce([] :: [Int]!) { acc, x => f(acc, x) }`. Later calls must fit it, through another name for it too (`let g = &f`), and a call nested in another's arguments goes before the outer one. So `f([], 3)` then `f([], "s")` or `f([null], 4)` is an error: take another `&add`. The same goes for what an empty generic value holds: `Bag([]).add(1)`, with `add(x: t!)`, is a `Bag[Int!]!`.
- **`x: a` vs `x: a = null`**: a bare `x: a` must be passed, in functions, methods, constructors, interface methods and builtins alike, whatever `a` has become: with `id(v: a): a`, `id()`, `toString()`, `[1, null].contains()` and `[1].reduce { acc, x => acc }` are `missing required argument: "v"` etc. (pass `null` if you mean it: `reduce(null) { ... }`), and a bare `id` or `xs.contains` is a reference to the function, not a call. So an implementation can't add one to an interface's method. `x: a = null` makes it optional, and takes an `a` or nothing: the body sees `x` as `a?` (check it, or `x!`; `opt(x: a = null): a { x }` is an error), and leaving it out or passing `null` says nothing of `a`, while an argument that may be null makes `a` its non-null form (`Close` from `if (open) { Close } else { null }` makes a `Close!`).
- **`x: a = held`** (a default that is an `a`; a method's, function's or constructor field's): callers see `a?` as for `= null`, since leaving it out or passing `null` selects the default; the body sees a plain `a`. `x: a! = held` is an `a?` to callers too, and an `a!` in the body. A default that may be null (`x: a = [y][5]`) leaves the body an `a?` if `a` is the function's own variable. Over the enclosing type's, as `take(x: t = [held][5])` in a `Box[t]`, it is an error, as it is for a field (`x: t = null` is fine in a method). So `&b.take` for `take(x: a = held): a` on a `Box[Int!]` is `(x: Int): Int!`, and `f = &b.take; f = &b.get` (which needs its `x: a`) is `cannot use (x: Int!): Int! as (x: Int): Int!`. Either function still joins (`[&b.take, &b.get]` takes an `Int!`), and so does a type covariant in what it holds (`type Held[a] { value: a }`), but an invariant type or a record holding them doesn't: `[{{f: &b.take}}, {{f: &b.get}}]` is `no common type between {f: (x: Int): Int!}! and {f: (x: Int!): Int!}!`.
- **Explicit type parameters** (optional): `name[a, k: Ordered](...)` right after a function or method's name, and on an interface member header (`interface Ranker { best[a: Ordered](x: a!, y: a!): a! }`; see objects.md variance for implementing one). Without a list, variables are implicit; with one, it must declare every variable of the signature, each once, and use every one it declares (`type variable b is not declared`, `type parameter b is not used`).
- **`Ordered` bound**: Ordered types are `Int!`, `Float!`, `String!`, `Boolean!`, enums (declaration order), custom scalars, and lists and `{{ }}` records of those (element by element) — exactly what `< <= > >=` compare and `.sort`/`.sortBy` order. Not objects, unions, decoded data or nullable types.
  - In the body, values of a bounded **`a!`** compare (`x < y`) and satisfy other bounds (call another `[k: Ordered]` function, `xs.sort` on `[a!]!`). A bare `a` may be null, so `<` refuses it; an unbounded `a` has no order (`declare it [a: Ordered]`).
  - The bound ignores nullability: `[a: Ordered](xs: [a!]!)` takes an `[Int!]!` (a is Int).
  - Checked at each call where the type is supplied: `mySortBy(people) { p => p }` → `cannot use Person! for k: Ordered` at the block. A type still unknown at the call (`mySort([])`, a `reduce([])` accumulator) keeps the bound and is checked wherever it is learned.
  - `Ordered` is a constraint, not a type: `x: Ordered!` is an error.
- **`Numeric` bound**: exactly `Int!` and `Float!`. Values of a bounded `a!` take `+ - * / %` and unary `-` (numeric `+` only: no string/list concatenation); `xs.sum` on `[a!]!` works. Result types: `a! op a!` and `a! op Int!` are `a!` (so `/` is Int division when a is Int), `a! op Float!` is `Float!`; two different Numeric parameters (`a! + b!`) are an error. A bare `a` may be null and is refused; arithmetic on an unbounded `a` says `declare it [a: Numeric]`. Checked at calls like Ordered (`mySum(["a"], "")` → `cannot use String! for a: Numeric`).
- Bounds combine with `&`: `[a: Ordered & Numeric]` compares and adds, also against number literals (`if (x < 0) { -x } else { x }`). Numeric doesn't imply Ordered.
- **Non-null parameters**: `[a!]`, `[a: Ordered!]` ask for a type that isn't nullable, on functions, types, interfaces, unions and extensions. In the body `a` is then known non-null, and `a?` is what may be null: `largest[a: Ordered!](xs: [a]!): a? { xs.max }`, `type Full[a!] { value: a }`. It is a requirement, not a conversion: `largest([1, null])` and `Full[String]` are errors (`.compact` the list, write `Full[String!]`), and a generic caller has to ask for as much (`forward[a](x: a): a { identity(x) }` is an error, `[a!]` is right). An `a!` at one use (`x: a!`) under a plain `[a]` says nothing of `a` elsewhere.
- **Members of some instances**: `extend type Bag[a: Numeric!] { sum: a { items.sum } }` puts `sum` on the bags that qualify and leaves `Bag[a]` open to anything (objects.md "Extending a type"). `List`'s own `sort`/`min`/`max` are for `List[a: Ordered!]` and `sum` for `List[a: Numeric!]`.
- **Types declared in generic code** (`type T { item: a! }` in `f[a]`'s body; a type in `Box[t]`'s body or methods) are a different type for each choice of the type variables in scope, whether or not they mention one, and work normally within one call (or, for a generic type, in its own code on a `Box[t]`). Their values can't leave it:
  - not into a binding declared outside the function, however held (list, record, function over it): `cannot use T! here: T is declared in the scope of the type variable a, ...`;
  - not back out of a supertype declared outside: a value may be returned as an outer interface, but `case`/`rescue` patterns on the local type are refused there (`pattern T! can't be told apart from other T values: ...`); patterns on operands typed by the call's own types are fine;
  - in a generic type: a field can't hold one (`this field has one type for every t`), and a method taking/returning one, or the nested type's constructor, can't be used through an instance for other arguments or from outside (`cannot use "wrap" of a Box[Int!] here: ...`).
  - in a generic type (its body or methods, however deep), for now: no `self { }` statics on such a type and no body (methods, `new()`, statics) on such a scalar — `Inner can't have a self { } block: it is declared in the scope of Host's type parameter t, ... its statics would be shared by them all`. They are kept once per declared type, and every instance declares its own. A bare `scalar Tag`, an enum, and the generic type's own `self { }` are fine. Types in a generic *function* are not refused this way.
  - Fix: declare the type outside the generic code (with its own type parameter), or keep its values in locals of the call.
- **Variance of generic types** (`type`, `interface`, `union` parameters; never a function's) is **inferred from the declaration**; write a plain `a` and no marks. `type Box[a] { value: a }` only gives an `a`, so is covariant: `Box[Cat!]` is a `Box[Animal!]`, and `[Box(cat), Box(dog)]` is a `[Box[Animal!]!]!`. `type Logger[a] { &log(x: a): String! }` only takes one, so is contravariant: a `Logger[Animal!]` is a `Logger[Cat!]`. One doing both (`value: a` with `&validate(x: a): Boolean!`) is invariant, and an error says why: ``its type argument a is Cat!, not Animal!, and must match exactly: Cell is invariant in a (`value` produces it and `validate` consumes it)``.
  - **What counts**: a type's fields (private ones too, and ones typed by their initializers; not computed ones, `first: a { … }`, which are methods), its **block fields** (each value's own function: `&decode(e: Event!): m` gives an `m`, `&show(msg: m): String!` takes one), the generic interfaces it implements, and all of an *interface's* members, methods and `emits` included. A union varies as its members do, and is invariant if they disagree. A parameter passed to another generic type goes by that type's variance.
  - **A `type`'s own methods don't count**: `put(x: a): Box[a]! { Box(x) }` leaves `Box` covariant, since a method can't be replaced, so what runs is the type's own code, parametric in `a`, which only builds new values. Writing a field through a wider view is fine too (a copy).
  - **Invariant for want of evidence**: a parameter only methods use, or nothing does (mark it `+a` or `-a`), a field typed by a `[]` or by something only known once bodies are checked, whether or not it has to do with the parameter (`let notes = []`: annotate it), any initializer-typed field of a type declared in another type (annotate it), a field of a type declared in the generic type's body.
  - **Marks are optional promises**: `+a` / `-a` behave as the same variance inferred, but a change that breaks one is an error in the type (`Printer can't be covariant in m: field show(msg: m): String! consumes it, ...`) instead of at its uses. Worth it on a library's public types: adding even a private field can change what is inferred.
  - **`=a` pins a parameter invariant**, whatever the type holds: `type Box[=a] { value: a }` relates only equal arguments, and so does whatever holds or implements it. It restricts rather than promises, so nothing is checked. Mostly for an interface matched on: with `interface Reader[=a] { get: a }`, `case (r) { m: Mut[Pet!]! => m.accept(pet) … }` on a `Reader[Pet!]!` takes every `Mut` there is, for an invariant `Mut[a]`, where the unmarked, covariant one may hold a `Mut[Cat!]`, which goes to `else`. Leave a type unmarked otherwise. Pinning a union (`union R[=a] = Box[a] | Empty`) relates one `R` to another only at the same argument, but doesn't pin its members: a union takes what its members take, so a `Box[Cat!]!` is an `R[Pet!]!` where `Box` is covariant, while an `R[Cat!]!` isn't. A list literal checks each element against the expected `R[Pet!]!`; a map literal of several entries, `if` and `case` join first (`Box[Cat!]` and `Empty` as an `R[Cat!]`, which is refused): hint the value, `cats :: Box[Pet!]!`.
  - **A list or `if` joins at the generic type**, not an interface it implements: `let row = [Button(Save), Button(null)]` is a `[Button[Save]!]!`, so `row += [Label("hi")]` is an error. Annotate it: `let row: [View!]! = …`.
  - A `handle` clause, or a pattern without its arguments, must take every argument the operand's variance allows: on a covariant `Source[Animal!]`, `c: Const! =>` needs `Const` to be covariant too. A `case` or `rescue` arm that writes them (`c: Const[Animal!]! =>`) takes the ones that are that.
  - **Lists and maps are generic types**, `List[a]` (written `[a]`) and `Map[a]`, covariant, and go by all of this: `[Cat!]!` is an `[Animal!]!`, a call's list argument is exact first, `l: List! =>` / `m: Map! =>` infer their argument. Bare `List` or `Map` is an error where a type is expected (`type List takes type arguments: write List[a]`), and neither can be implemented, emitted or constructed. A declaration named `List` or `Map` shadows the builtin, with arguments or without; an *import's* never does, so beside a schema's `scalar Map` write `Api.Map` for that one (bare `Map!` is an error saying so). `[a]` is always the builtin list.
  - In a call, a generic argument says exactly what a variable is as long as the other arguments fit that, and only the variables that don't fit widen: `fromBox[a](x: a!, b: Box[a]!): [a]!` of `("hi", Box("ok"))` is a `[String!]!`, `keep[b](c: Box[b]!, v: b!): Box[b]!` of a `Box[Cat!]!` and a `Cat!` stays a `Box[Cat!]!`. Of several types that would do, it is the narrowest an argument produces: `logged[a](b: Box[a]!, l: Logger[a]!): [a]!` of a `Box[Cat!]!` and a `Logger[Animal!]!` is a `[Cat!]!`. The order named arguments are passed in doesn't matter. **Blocks come after the arguments and never widen what those settled on**, they only decide what is left (the `b` of a `map`): with `orElse[a](b: Box[a]!, x: a!, &d: a): a`, `orElse(Box("ok"), "hi") { null }` is an error (`a is String! here, from argument "b"; to allow that, pass "b" as a Box[String]!`), and `let box: Box[String]! = Box("ok")` then `orElse(box, "hi") { null }` is fine. A function reference has types of its own, so counts as an argument and may widen: `d: &giveNull` (`giveNull: String { null }`) is accepted where `d: { giveNull }` isn't. A type expected of the call still pins first, so its block gets the wider type: with `build[a](v: a, &f(x: a): String!): Box[a]!`, `let p: Box[Pet!]! = build(cat) { c => c.meow }` is an error (`c` is a `Pet!`); bind the call to an unannotated `let` first.

```dang
mySortBy[a, k: Ordered](xs: [a!]!, &key(item: a!): k!): [a!]! {
  xs.sortBy { x => key(x) }
}
largest[a: Ordered](x: a!, y: a!): a! { if (x < y) { y } else { x } }
mySum[a: Numeric](xs: [a!]!, zero: a!): a! { xs.reduce(zero) { acc, x => acc + x } }
mean[a: Numeric](xs: [a!]!): Float! { xs.reduce(0.0) { acc, x => acc + x } / xs.length }
```

## Emits: `emit`, `handle`
- `emit v` hands `v` to the nearest enclosing handler that takes it and **carries on** (unlike `raise`, it doesn't unwind); its value is `null`. With no handler it does nothing. `v` must be non-null and of a named type, not a list, record or `t!` (`emit needs a value of a named type, got [Int!]!; wrap it in a type of its own, so handlers can tell it apart`). Where it goes pins its type arguments, like a declared result: `emit load("x") { r => Loaded(r) }` under a `Cmd[Msg!]!` handler or row is a `Cmd[Msg!]!`.
- `expr handle { x: T! => … }` runs a clause for each `T!` that `expr` emits, synchronously, in the middle of the code that emitted; the result is `expr`'s value. A clause may write the enclosing code's locals — at each emit it may take, so writing one null ends a null check made before the emit (`` `x` is checked for null before something is emitted to a handle whose clause may set it to null … ``; an emit leaving a nested function through its row, or relayed by a clause, counts too, so re-check an enclosing local that is assigned anywhere, or bind it with `let`), and a clause can't rely on a check outside it that it undoes itself — `raise` (which unwinds, stopping at the first), or `emit` (to the handlers around the `handle`, not itself). It can't `return`, `break` or `continue` out of itself (``a handle clause runs in the middle of the code that emitted, which carries on afterwards, so it can't `return` ``). Postfix, at `rescue`'s precedence. To handle an `emit` itself, parenthesize it: `(emit x) handle { … }`; `emit x handle { … }` handles what computing `x` emits.
- **Clauses are `case` type patterns**, `!` included: tried in order, the first that takes the value runs and consumes it; what none takes goes on outward. So `p: Progress! =>` with `interface Progress { percent: Int! }` takes anything with that field, declared or not, and a union its members: put specific clauses first. A `handle` needn't be exhaustive and has no `else`. A clause nothing can reach is an error: covered by an earlier one, or of a type the handled code doesn't emit (``the handled code emits nothing here, so the clause `l: Log!` never runs: what a function calls emits goes no further unless the function declares it …``). `cmd: Cmd! =>` infers its arguments (control-flow.md "Type patterns").
- **`emits` says what comes out of a function, not what everything it calls may do**: `f(n: Int!): Int! emits Log! | Tick!` (non-null, or ``emits: what is emitted is never null: write `emits Log!` ``). A permission, not a promise.
  - An `emit` written in a function, or in its handlers' clauses, that no handler there takes must be declared: `` `f` emits Log here, but declares no emits: add `emits Log!` to its signature, or handle it ``. At the top level it must be handled.
  - What a **call** emits and nothing in the function handles goes on out only if the function's row lists its type, unchanged and once; otherwise it **stops there, silently**. No error, no `handle` to write, no handler further out hears it. So when an emission goes missing, look for the function in between without the row: a `Cmd` a helper emits is lost in an `update` that calls it through an undeclared helper.
  - The family listed is the type's declaration (not its name or fields; two modules' `Note`s are two), and within it the value must fit, by variance: a covariant `Cmd[m]` lets a `Cmd[At!]!` out through `emits Cmd[Msg!]!` (`union Msg { At { … }; … }`), but a `Cmd[CounterMsg!]!` there is an **error**, not dropped: `child.update(msg) handle { cmd: Cmd! => emit cmd.map { m => At(i, m) } }`. A row listing an interface or union lets out only what is emitted *as* that: `emit (d :: Progress!)`.
  - A row holds **one type per type constructor** (`emits Cmd[A!]! | Cmd[B!]!` is an error; `emits A.Note! | B.Note!` is fine). Rows are instantiated for the call (`forward[m](c: Cmd[m]!): Int! emits Cmd[m]!`). Errors qualify a type only where its bare name wouldn't mean it (`emits NotesB.Note!`): write it as they do.
- **Inherited from interface members**: an interface member declares what implementations may emit (`update(msg: m): Comp[m]! emits Cmd[m]!`), so callers through the interface know what to expect. A method declaring no `emits` takes its member's row — a lookup, not inference, so the method emits it even when called on the concrete type. It is taken in the method's own type variables: `send[b](x: b!)` implementing `send[a](x: a!) emits Log[a!]!` emits `Log[b!]!` (one its signature doesn't determine, as when two of its variables stand for `a`, isn't inherited; the rest of the row is. Letting it out, by an `emit` or a call, is an error rather than stopping there: ``note emits Log[b!], but Impl.send declares no emits, and can't inherit the Log[a!] of Out.send, …: declare a row that fits Out.send's (`emits Log[b!]! | Tick!`), or handle it``). A row's type variables are solved with the rest of the signature, so implementing `send(x: Int!) emits Log[Int!]!` with `send[b](x: b!) emits Log[b]!` is an error (`Impl.send emits Log[b] (here Log[Int]), but Out.send may only emit Log[Int!]`). A method's row, declared or inherited, must be part of every member it implements, in each interface (`Loud.run emits Log, but Step.run emits nothing: …; declare it there`); an interface extending another can't widen a member's row either. A type satisfying an interface structurally, without `implements`, is held to the same rule: `cannot use Loud! as Runner!: field "run": type (n: Int!): Int! emits Log! doesn't fit (n: Int!): Int!`.
- **Blocks aren't a stop**: they declare no row; what a block emits, or calls that emits, is the function's it is written in, by way of the handlers around the call it's passed to (`xs.each { x => check(x) }` in a function that `emits Invalid!`). The function called never hears it: a `handle` around calling a block parameter has nothing to take. A function that emits can only be called, never referred to (`let f = &work`, `each(xs, f: &work)`), even under a handler: call it in a block (`xs.each { x => work(x) }`). A block passed to a function capturing it (`Button.onClick` keeping it in a field), to a function value (`let on = &b.press; on { … }`), an interface's method or a block parameter can't emit either (`` `on` is a function value, which may keep what it's passed, so this block may run outside any handler here and must not emit … ``): handle inside the block, or call the function itself. See objects.md "Compile-time rules".
- **No emits from defaults or `{{ }}`**, calls included: a type's field defaults and statics run whenever its values are made (`Thing's field defaults and statics run whenever its values are made or used, outside any handler around this; handle it here`), an argument's default may not emit even what its function declares, and `{{ }}` fields run concurrently (`{{ }} fields run concurrently, so nothing in a field may emit; handle it inside the field`). Handle inside instead: `{{ a: work(1) handle { l: Log! => null } }}`. `new()`, a type's or a scalar's, can't declare a row: an `emit` in it must be handled there, and what its calls emit stops at it. A top-level `let`'s value emits to nobody, whoever reads it first.

```dang
type Invalid implements Error {
  field: String!
  message: String!
}

check(field: String!, ok: Boolean!, message: String!): Boolean! emits Invalid! {
  if (!ok) { emit Invalid(field, "${field} ${message}") }
  ok
}

validate(s: Signup!): Signup! emits Invalid! {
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
- **Other field accesses don't narrow**: a null check on `h.val` narrows later `h.val` reads only as a path from an immutable local (above). Not when `h` is assigned anywhere in its scope, nor through a computed member or method (each read runs it again), a GraphQL object's field (each read may query), an interface-typed value's field, an optional block field (`if (j.fail != null) { j.fail("x") }` is `cannot call j.fail: it may be null`; use `let f = &j.fail; if (f != null) { f("x") }`, or `j.fail!("x")`), `self.x`, a top-level binding or a call. Workaround: bind to a local first — `let v = h.val; if (v == null) { … }`. Same for a computed member (`text: String { … }`) used by its bare name: each read calls it again.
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
