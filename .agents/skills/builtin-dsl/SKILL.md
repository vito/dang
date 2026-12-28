---
name: builtin-dsl
description: How to add or modify builtin functions and methods in `pkg/dang/stdlib.go`. Use when extending Dang's standard library.
---

# Builtin Function/Method DSL

Builtins are defined in a single place: the `registerStdlib()` function in
`pkg/dang/stdlib.go`. The DSL handles type registration, eval-env registration,
method dispatch, and default-value application — you only edit one file. The
exception is `List` and `Map`, whose methods are declared in Dang (below).

## Design principle: prefer methods over global functions

Avoid polluting the global namespace. Methods on types compose better with
autocomplete and chaining.

- `"hello".toUpper()` not `toUpper("hello")`
- `users.length` not `len(users)`
- `"a,b".split(",")` not `split("a,b", ",")`

Only add a global function when it doesn't naturally belong to one type
(`print`, `assert`).

A new global is not free even then. A program's own declarations shadow
builtins, so those keep working, but an **unqualified import never shadows a
builtin**: a module calling an imported `foo` unqualified would start calling
your builtin `foo` instead. Check the name against schemas Dang code commonly
imports unqualified (e.g. Dagger's root fields).

## Adding a global function

```go
Builtin("print").
    Doc("prints a value to stdout").
    Example(`print("hello, world")`).
    Params("value", TypeVar('a')).
    Returns(TypeVar('n')).
    Impl(func(ctx context.Context, args Args) (Value, error) {
        val, _ := args.Get("value")
        writer := ioctx.StdoutFromContext(ctx)
        fmt.Fprintln(writer, val.String())
        return NullValue{}, nil
    })
```

## Adding a method

```go
Method(StringType, "toUpper").
    Doc("converts a string to uppercase").
    Example(`"hello".toUpper`).
    Returns(NonNull(StringType)).
    Impl(func(ctx context.Context, self Value, args Args) (Value, error) {
        str := self.(StringValue).Val
        return ToValue(strings.ToUpper(str))
    })
```

Receiver types currently available: `StringType`, `IntType`, `BooleanType`.
Custom scalar receivers dispatch generically: `Select.Eval` has a
`ScalarValue` case that resolves builtin methods via
`GetMethodKey(v.ScalarType, name)` and then the type's Dang-defined methods,
so registering `Method(SomeScalarType, ...)` on a `ScalarValue`-backed scalar
needs no new dispatch code.

## Adding a List or Map method

Declare it in `pkg/dang/prelude/collections/list.dang` or `map.dang`, as a
method of any generic type is, with a docstring, an `@example` and the body
`{ native }`:

```dang
"""
returns the first element for which the predicate returns true, or null if none match
"""
@example(```dang
[1, 2, 3].find { x => x > 1 }
```)
find(&block(item: a): Boolean!): a? { native }
```

Then add its body to `listNatives` or `mapNatives` in `pkg/dang/stdlib.go`,
under the same name. It gives no types, only what it relies on: the parameters
it reads, how many values it passes its block, and `discardsBlock` if it never
reads what the block returns.

```go
"find": {block: 1, impl: func(ctx context.Context, self Value, args Args) (Value, error) {
```

The two are checked against each other when the prelude loads (`bindNatives`),
so a missing, renamed or extra one fails every test. A method for some receivers
only (`sort`, `sum`) goes in an `extend type List[a: Ordered!]`; don't test for
that in the body as well. The block is always `&block`, which is what tools show.
`native` isn't bound in programs: it is not a way to call Go.

## Consider self-hosting instead

Before writing a builtin in Go, consider whether it belongs in the
**Dang-source prelude** (`pkg/dang/prelude/*.dang`): stdlib expressible in
the core language (string/list manipulation, string-refinement scalars with
methods and a `new()` hook) lives there — `Path` is the model. Prelude
members document themselves with a prose docstring plus an `@example`
directive whose argument is a ```` ```dang ```` fenced template holding a
runnable snippet (enforced + evaluated by `TestPreludeExamples`), and the
docs reference renders them via the same card machinery. Go builtins remain
for anything needing Go (I/O, regexp engine, crypto/random).

## Examples are required

Every builtin must declare `.Example(...)`: a tiny, self-contained snippet of
Dang that evaluates to something illustrative. The stdlib reference renders it
as a pre-seeded, runnable REPL, and two tests enforce it
(`pkg/dang/stdlib_examples_test.go`): one fails if any builtin lacks an example,
the other parses + type-checks + evaluates every example so it can't drift from
the implementation. Keep examples runnable in the core language only (no GraphQL
imports), and write them as a reader would call the builtin — e.g.
`` `"a,b,c".split(",")` ``, `` `[1, 2, 3].map { x => x * 2 }` ``,
`` `Random.int(1, 7)` ``. A regex example needs a Go double-quoted string since
Dang regex literals use backticks: `` Example("\"abc123\".containsMatch(`\\d+`)") ``.

## Optional parameters with defaults

Include the default value after the type in `Params()`:

```go
Params(
    "separator", NonNull(StringType),
    "limit",     IntType, IntValue{Val: 0},  // optional, default 0
)
```

Without a default, callers may leave out a parameter of a nullable type
(`IntType`), but not one typed by a bare type variable (`TypeVar('a')`), even
where null fits the variable. An implementation still can't count on being
given it: a slot of type `(value: Int): String!` may hold `&toString`, and
calling the slot may leave `value` out. It always finds a value for every
parameter, though: the default, or else `NullValue{}`, never a nil `Value`.

## Type helpers

- `TypeVar(rune)` — type variable, e.g. `TypeVar('a')`, picked by each call
- `NonNull(t)` — non-null wrapper
- `ListOf(t)`, `MapOf(t)` — list and map types
- `ListElem(t)`, `MapElem(t)` — what a list or map type holds, and whether `t` is
  one. Lists and maps are `*Type`s: test for them before a `case *Type:`

## Args accessors

`args.Get(name) (Value, bool)`, `args.GetString`, `args.GetInt`, `args.GetBool`,
`args.GetList`, `args.Require` (panics on a name the builtin doesn't declare; an
argument left out is null or its default).

## `ToValue` — the single source of truth for Go→Dang

Use `ToValue(any) (Value, error)` to convert Go values. It's shared between
`stdlib.go`, `eval.go` (GraphQL result conversion), and `ast_expressions.go`
(GraphQL field values). If you need a new Go→Dang conversion, extend
`ToValue` rather than open-coding it.

Supported: `nil`, any `Value`, `string`, all int kinds (float truncates),
`bool`, `[]string`, `[]int`, `[]bool`, `[]any` (element type inferred).

## Workflow

1. Edit `pkg/dang/stdlib.go` inside `registerStdlib()`, or for `List` and `Map`,
   the declaration and its body.
2. Cover public behavior in `tests/test_*.dang`, with type errors in
   `tests/errors/*.dang`. Do not add `_test.go` wrappers around Dang snippets
   unless the test genuinely needs Go facilities (see the testing skill).
3. Run tests: `go test ./tests/ -run "TestDang/TestLanguage/your_test" -v`.
