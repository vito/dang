---
name: dang-language
description: Dang language reference for writing, editing, and reviewing `.dang` code — syntax, types/nullability, prototype objects, copy-on-write mutation, control flow, errors, GraphQL interop, stdlib, and CLI. Use when authoring or reviewing `.dang` files or Dang modules, or any time precise Dang language behavior matters.
---

# Dang Language Reference

**Audience: people writing Dang.** This skill is for *using* the language —
authoring `.dang` scripts and modules and calling GraphQL APIs (including
Dagger) with it. It is not about developing the Dang compiler itself; for that,
see the contributor skills (`builtin-dsl`, `dang-internals`, `editor-syntaxes`,
`language-versions`, `testing`).

Dang is a statically typed scripting language whose types and root functions
come from a **GraphQL schema**. Hindley-Milner inference; type annotations are
usually optional. `T` is nullable, `T!` is non-null.

## Mental model (read this first)

Four ideas the rest of the language hangs on:

- **Schema-driven types** — `import`ing a schema makes every type and root
  `Query`/`Mutation` field part of the language. The "standard library" is
  whatever schema you connect (Dagger, GitHub, your own API).
- **Prototype objects** — `type Foo` declares both a type *and* its constructor
  function. Methods and fields are indistinguishable in syntax.
- **Immutable, copy-on-write, checked** — values never change. Methods that
  look mutating work on their own **copy** of the receiver and must `return
  self` to surface it: `Foo(42).incr.a == 43`, original untouched. Names are
  lexical: blocks, nested functions and `&refs` use the variables and `self`
  where they were written. The compiler rejects any write that could leak out
  of the scope that owns it: functions, methods and top-level declarations'
  initializers can't write top-level bindings, only top-level statements read
  what top-level statements write (bar a declaration's snapshot taken before
  every write), nothing can write statics, closures that
  write their scope can't be stored or returned, `{{ }}` fields can't write
  outside themselves, and defaults (field defaults, `new()` param defaults)
  see only values, never `self` or methods. See `reference/objects.md`.
- **Null tracking** — `String` ≠ `String!` in the type system, with
  flow-sensitive narrowing so you rarely write casts.

## Distinctive features (what surprises newcomers)

- **Optional parens** for zero-arg calls — a field and a zero-arg method read
  the same (`obj.greet`, not `obj.greet()`); zero-arg functions/constructors
  *auto-call* on bare reference. Use `&name` to get the function without calling.
- **No `return` for the normal result** — the last expression is the value.
  `return` is for *early* exit only.
- **No truthiness** — `if` conditions must be `Boolean!`.
- **Everything is an expression** — `if`, `case`, `loop`, `rescue` all yield values.
- **Multi-field selection** — `user.{{name, posts.{{title}}}}` becomes one GraphQL
  query (lazy; sent when forced). Fields can be aliased (`user.{{full: name}}`). It
  is the same `{{ }}` construct as a record literal; every `{{ }}` evaluates its
  fields concurrently, so a field can't write state declared outside it.
  **Named fragments** reuse a selection body: `fragment Bits on User {{name}}`,
  spread as `user.{{...Bits, age}}`, expanded at compile time (still one query).
- **GraphQL means what the module's target says** — by default it runs as it
  reads (above), and a query block (`GraphQL.query { … }`) or a mutation block
  describes one as data, for `GraphQL.run`/`GraphQL.send` to send. In a module whose `dang.toml` declares `target = "web"` (a web
  app, or a library for them), a GraphQL expression *describes* a query
  instead: `users.{{name}}` is a `GraphQL.Query[…]`, nothing is sent, and its
  host fetches it (`emit fetch(users.{{name}}).result { r => GotUsers(r) }`). One that
  starts at `Mutation` describes a **mutation**, a `GraphQL.Mutation[…]` (a
  different type: never refetched), which the host sends **once** per command
  (`emit send(Mutation.deleteUser(id: x)).result { r => Deleted(r) }`). Using one as
  its data is a type error; a GraphQL object can't be held; `GraphQL.run` and
  `GraphQL.send` are unavailable. Imported modules are checked for the
  importing build's target.
  Web requests are `Task`s: use `.attempt(onSuccess: Loaded, onError: Failed)`,
  `.result` or `.discard` to get an emittable `Cmd`.
  A query, mutation or `Cmd` whose value goes nowhere (a statement, a `let`
  nothing in its block reads, `send(...).discard` without `emit`) is an error, on
  every target.
  See `reference/graphql.md`, "The web target".
- **`#` comments, no `//`**; docstrings are real `"""..."""` strings before a
  declaration. Record literals use **double braces** `{{ ... }}`.
- **Strings: the delimiter decides** — `"..."`/`"""..."""` process escapes and
  interpolate `${...}`; `'...'`/`'''...'''` are verbatim; backticks are raw
  with `${...}`. Quotes are for text, backticks for code. Shell-ish text that
  keeps `${VAR}` goes in single quotes (`'${GOBIN}:${PATH}'`, `'''sh`). Before
  Dang 2.5, `"..."` doesn't interpolate and `"""` is raw. See
  `reference/syntax.md`.
- **No `for`/`while` keyword** — iterate with `xs.each { x => ... }`, count with
  `Int.range(0, n).map { i => ... }`; repeat-until-`break` is the `loop { ... }` builtin.
- **Directives** (`@deprecated`) are typed declarations, not comment pragmas.
- **Errors are for errors**, not control flow or expected absence (use `null`).

## Quick syntax

```dang
x: Int! = 42                     # public binding (a type makes it public)
let secret = "hidden"            # private to file/type
add(a: Int!, b: Int!): Int! { a + b }   # function; last expr is result
motd: String! { "hi" }           # zero-arg method/computed field (no parens)

type Counter {
  value: Int!                    # no default -> required constructor param
  incr: Counter! { value += 1; self }   # forks self, returns the copy
}
assert { Counter(0).incr.incr.value == 2 }

[1, 2, 3].map { x => x * 2 }     # block arg (Ruby-style), trailing braces
if (v != null) { v } else { "?" }   # v narrowed to T! in the then-branch
```

## Idioms

- `xs.find { x => ... }` (nullable) — not `xs.filter { ... }[0]`.
- `xs.indexOf(x)` (nullable), `xs.flatMap { x => x.items }`, `s.toInt(base: 16)` — not hand-rolled index loops, `reduce([])` flattening or digit tables.
- `xs.max ?? 0`, `xs.compact`, `Int.range(0, n).map { i => ... }`, `toString(n).padLeft(2, "0")` — not `.sort.reverse[0]`, a null-dropping `flatMap`, a counting `loop`, or `.padLeft(2).replace(" ", "0")`.
- `m.values` / `m.keys` — not `m.keys.map { k => m[k] }`.
- Bare `[]` / `[:]` — they infer from context (args, `??`, branches, `reduce`); no typed "empty" constants.
- Interpolation `"${a} (${i})"` — not `a + " (" + toString(i) + ")"`.
- `!x` — not `x == false`.
- Annotate scalar-typed bindings of literals: `` let re: Regexp! = `\d+` `` (an untyped one is `String!`).
- Parenthesize an `if`/`case` used as an operand: `a + (if (c) { x } else { y })`.

## Where to look (routing)

Load the reference file that matches the question:

| File | Covers |
|---|---|
| `reference/syntax.md` | file layout, comments, identifiers, keywords (and `$name` to use one as a name), docstrings, **literals** (numbers/strings/lists/records), **operators** + precedence, **gotchas**, the PEG **grammar** |
| `reference/types.md` | built-in types, the `!` nullability sigil, list nullability matrix, null propagation, **type variables** & explicit type parameters (`[a, k: Ordered]`, the **`Ordered`** and **`Numeric`** bounds), **emits rows** (`emit`, `handle`, `f(): T emits A!`: what a function lets out, what stops at it, inheritance from interface members, variance, clauses as `case` patterns), `::` type hints/casts, coercion rules, **flow-sensitive narrowing** (and its gaps), **enums**, **custom scalars** (incl. which ones decode from non-string JSON) |
| `reference/objects.md` | **fields** & `let`, **functions** & `&fn` refs, **blocks** & control-flow handoff, **`type` objects** & constructors (`new`), `self`, computed fields, **`extend type`**, **mutation / copy-on-write** and its compile-time rules (immutable top-level bindings and statics, closures that write their scope can't escape, `{{ }}` fields can't write outside themselves, defaults see only values), **interfaces** & **unions** + variance |
| `reference/control-flow.md` | `if`/`else`, `case` (value + type patterns), `loop`, `break`/`continue`/`return`, **errors** (`raise`, the postfix `rescue` operator, the `Error` interface, when to raise vs. return null) |
| `reference/stdlib.md` | top-level builtins (`assert`/`print`/`loop`/`toString`/`Path`/`Regexp`), **`String!` methods** (incl. regex/`Match`, base64, `truncate`, `slice`, `padLeft(w, "0")`, `toInt`), **`Path` scalar + methods**, **list `[T]!` methods** (incl. `find`, `indexOf`, `flatMap`, `sum`, `max`/`maxBy`, `compact`, `Int.range`), **`Map[T]!` methods**, empty-literal inference, **`JSON`/`YAML`/`TOML` codec scalars** (validated text; `encode`/`decode`), `Random`, `UUID`, error types |
| `reference/graphql.md` | **GraphQL interop** (selection, inline fragments, **named fragments** (`fragment … on … {{ }}`, `...Name`, `depth`), laziness/forcing, mutations), **query blocks** (`GraphQL.Query`), **mutation blocks** (`GraphQL.Mutation`, sent once) and **the web target** (`target = "web"` in `dang.toml`: a GraphQL expression is a query or a mutation, nothing is sent; libraries for apps and scripts), **modules** & directory modules, **`dang.toml`**, `import`, **standard modules** (`import HTML`/`Web`/`JS`, no `dang.toml` needed), shadowing, **directives** (incl. `@js` from `import JS`) |
| `reference/cli.md` | the `dang` CLI, `dang fmt`, `dang build`/`dang serve` (live web apps), the REPL and its `:` commands, exit codes, LSP/editor integration |

When writing non-trivial `.dang` code, the most load-bearing files are
`objects.md` (CoW mutation is the #1 source of confusion) and `types.md`
(nullability + coercion). For Dagger-module specifics, see the separate
`dang-dagger-modules` skill.

## Testing your code

`assert { expr }` is built in — no framework needed. The block must return a
`Boolean!`, as an `if` condition must: there is no truthiness. If it returns
`false`, `assert` raises an `AssertionError` (with the source expression and
sub-values in the message). Drop assertions straight into a script:

```dang
assert { Counter(0).incr.value == 1 }
assert(message: "must be positive") { x > 0 }
assert { maybeEnabled == true }   # a nullable Boolean
assert { count != 0 }             # not `assert { count }`; count: Int!
assert { !name.isEmpty and !items.isEmpty }   # name: String!, items: [T]!
assert { user != null }
```

Those `count`, `name` and `items` tests assume non-null values. For nullable
ones, make null fail too: `null != 0` is true, and `!(name.isEmpty ?? false)`
also passes for null.

```dang
assert { (count ?? 0) != 0 }
assert { !(name ?? "").isEmpty }
assert { items != null and !items.isEmpty }
```
