\use-plugin{dang}
\literate-fences

# Collections {#collections}

> Meta: two collections today — lists and string-keyed maps. Don't sketch a future (no sets yet). Big API surface; group by intent (construct / index / transform / select / aggregate / slice).

Dang has two collection types: **lists** (`[a]`) and string-keyed **maps**
(`Map[a]`). Both are immutable — every operation that "changes" a collection
returns a new one — and both carry a single element type, so a `[Int!]` holds
only `Int!`s and a `Map[String!]` only `String!` values.

> The examples on this page are live: they share one Dang environment, so
> later snippets use earlier definitions. Each result is computed and baked
> in by the docs build — edit a snippet and hit Run ▶ to replay the page in
> your browser. Blocks that show an error are *supposed* to fail: the build
> verifies the failure the same way it verifies the results.

## Lists

A list is comma-separated values in square brackets:

```dang
["apple", "banana", "cherry"]
```

Its type is `[String!]!` — a non-null list of non-null strings. `[a]` is
shorthand for `List[a]`, and the two spellings are interchangeable in
annotations (see [#collection-types]). We'll reuse a couple of lists below, so bind them now (a block
ending in a declaration prints nothing — it's just setup):

```dang
let fruits = ["apple", "banana", "cherry"]
let nums = [1, 2, 3, 4]
```

`+` concatenates two lists; it's associative and works with empties:

```dang
[1, 2] + nums
```

Lists of different element types concatenate to a list of the type a single
literal of both lists' elements would hold (`[cat] + [dog]` is an
`[Animal!]!` when both implement `Animal`). Where a list type is expected — an
annotation, a parameter, a declared result — it reaches both operands, as it
reaches a literal's elements and an `if`'s branches, so
`let hs: [Handler[Msg!]!]! = [click(Add)] + extra` needs no cast.

An empty literal takes its element type from context — an annotation, as
here, or its surroundings and later uses (see [#syntax]):

```dang
let none: [Int!]! = []
none.isEmpty
```

### Indexing

`xs[i]` reads the element at a zero-based index. An out-of-bounds index
yields `null`, so the result type is `T`, not `T!`:

```dang
fruits[0]
```

```dang
fruits[99]
```

The index must be an `Int!` — anything else is a compile error:

```dang-failure
fruits["first"]
```

Indexing chains, so a list of lists reads positionally:

```dang
[[1, 2], [3, 4]][1][0]
```

`xs[i] = x` (and `xs[i] += 1`, `xs[i].field = x`) rebinds `xs` to a copy
with that element replaced. There is no element out of bounds to write, so
there the write raises instead (see [#mutation]):

```dang
let picks = [1, 2, 3]
picks[0] = 10
picks
```

### Length and emptiness

```dang
[nums.length, fruits.length]
```

```dang
[nums.isEmpty, none.isEmpty]
```

> Strings have `.length` and `.isEmpty` too, counting characters (see
> [#strings]).

### Transforming

`.map` applies a block to every element, returning a new list (see
[#blocks] for the block forms — `_` is the implicit parameter):

```dang
nums.map { _ * 2 }
```

The block can take the index as a second parameter:

```dang
fruits.map { fruit, i => `${i}: ${fruit}` }
```

`.filter` keeps the elements a predicate accepts; `.reject` is its inverse:

```dang
[nums.filter { _ % 2 == 0 }, nums.reject { _ % 2 == 0 }]
```

`.compact` drops the nulls, so a `[Int]!` becomes a `[Int!]!`:

```dang
let maybeNums: [Int]! = [1, null, 3]
maybeNums.compact.sum
```

`Int.range(from, to)` counts from `from` up to, not including, `to` — a list
like any other, so `Int.range(0, n).map { ... }` does something n times:

```dang
Int.range(0, 4).map { i => "#${i}" }
```

`.flatMap` is `.map` for a block that returns a list: it concatenates the
lists into one, flattening a level as it goes:

```dang
fruits.flatMap { fruit => [fruit, fruit.toUpper] }
```

`.reduce` folds the list down to a single value, threading an accumulator from
a seed (positional, or named `initial:`) through each element:

```dang
nums.reduce(0) { acc, x => acc + x }
```

`.sum` is that fold, for a list of numbers (`Int!` or `Float!`):

```dang
{{ints: nums.sum, floats: [0.5, 0.25].sum}}
```

Only a `List[a: Numeric!]` has it (see [#conditional-members]), so on any other
list, even one whose numbers may be null, it is a compile error:

```dang-failure
[1, null, 3].sum
```

An empty list sums to the zero of its element type: `0` for `Int!`, `0.0` for
`Float!`. An empty `[]` takes on the element type inference gives it however
it gets it, from an annotation or from around it:

```dang
let maybeFloats: [Float!] = null
((maybeFloats ?? []).sum + 1) / 2
```

A list built in a generic function (see [#type-params]) holds what the call
makes its type variables: the types the whole call was checked at, whichever
values happen to be passed. Which zero an empty sum starts from is never
guessed, so a call that leaves a `Numeric` variable undecided is a compile
error; give its result or one of its arguments a type:

```dang-failure
[].sum
```

`.uniq` drops duplicates, keeping first-occurrence order. It uses Dang
equality, so it works on nested lists too:

```dang
[1, 1, 2, 3, 3, 1].uniq
```

### Sorting

`.sort` returns the list in ascending order, and `.sortBy` orders it by a key
the block computes for each element. Both are stable — elements that compare
equal keep their original order — and take `descending: true` to flip the
order (still stable). `.reverse` just reverses the list:

```dang
[[3, 1, 2].sort, [3, 1, 2].sort(descending: true), [3, 1, 2].reverse]
```

`"banana"` and `"cherry"` tie on length, so they stay in their original order:

```dang
fruits.sortBy(descending: true) { _.length }
```

Numbers sort numerically, strings by their bytes (so `"B"` before `"a"`),
`false` before `true`, enum values in the order they're declared, and custom
scalars by their string form (numerically, for a scalar whose value is a
number). Lists compare element by element, a prefix
first, and `{{ }}` records field by field in the order they're written (so
records being compared must write their fields in one order) — so a
compound key is a list when its parts share a type, and a record when they
don't:

```dang
let people = [
  {{name: "Ann", age: 40}},
  {{name: "Bob", age: 31}},
  {{name: "Al", age: 40}},
]
people.sortBy { {{age: _.age, name: _.name}} }.map { _.name }
```

A key without an order — an object, or a value that may be null — is a
compile error where `.sort` or `.sortBy` is called, rather than a surprise
at runtime:

```dang-failure
[{{name: "Cy", age: null :: Int}}].sortBy { _.age }
```

The orderable types are the `Ordered` ones, which a function of your own can
require too (`[a: Ordered]`, see [#type-params]), as can the methods of a type
of your own (see [#conditional-members]); `<` and the other ordering
operators compare them the same way. A list whose element type isn't settled
yet (a `reduce` accumulator starting from `[]`), or a `.sortBy` taken as a
value (`&xs.sortBy`) and called later, is checked wherever its type is
learned.

`.max` and `.min` pick the greatest and least element in that order, and
`.maxBy` / `.minBy` the element with the greatest or least key, the first of
equal ones as a sort would put first. An empty list has none, so each gives
`null`, like `.find`:

```dang
{{max: [3, 1, 2].max, min: nums.min, longest: fruits.maxBy { _.length }, none: ([] :: [Int!]!).max}}
```

### Iterating

`.each` runs a block for its side effects and returns the original list, so
calls keep chaining. Like `.map`, it can take the index:

```dang
fruits.each { fruit, i => print(`${i} = ${fruit}`) }
```

### Asking questions

`.any` and `.all` test a predicate across the list; `.contains` tests for a
specific value:

```dang
[nums.any { _ > 3 }, nums.all { _ > 0 }, fruits.contains("banana")]
```

`.indexOf` finds where a value is, or gives `null` when it isn't there:

```dang
[fruits.indexOf("banana"), fruits.indexOf("kiwi")]
```

`.findIndex` finds where the first element a predicate accepts is, the index
to update it at:

```dang
[fruits.findIndex { _.length > 5 }, fruits.findIndex { _ == "kiwi" }]
```

### Slicing

`.takeFirst` / `.takeLast` keep elements from an end, `.dropFirst` /
`.dropLast` discard them. Each takes an optional count (default 1):

```dang
[nums.takeFirst(2), nums.dropLast]
```

`.takeWhile` / `.dropWhile` cut at the first element that fails a predicate:

```dang
[1, 2, 3, 10, 1].takeWhile { _ < 5 }
```

### Joining

`.join` concatenates the elements into a `String!` with a separator;
non-string elements are stringified:

```dang
nums.join(" + ")
```

## Maps

Maps are immutable, string-keyed collections with a homogeneous value type.
Keys are always `String!`; only the value type is parameterized. A literal
pairs keys with values:

```dang
let roles = ["alice": "admin", "bob": "user"]
roles
```

The value type is inferred (`Map[String!]` here), written `Map[a]` — there is
no `[a]`-style shorthand for maps. Keys may be any `String!` expression, not
just literals. The empty map is `[:]`, distinct from the empty list `[]`, and
like an empty list it takes its value type from context:

```dang
let counts: Map[Int!]! = [:]
counts.isEmpty
```

### Indexing and lookup

`m["key"]` reads a value; a missing key yields `null`, so the result is `T`,
not `T!`. `.get` is the method form of the same lookup:

```dang
[roles["alice"], roles.get("carol")]
```

`.has` tests for a key:

```dang
roles.has("dave")
```

`.keys` and `.values` return lists in insertion order, and `.length` counts
the entries:

```dang
[roles.keys, roles.values]
```

### Deriving new maps

Maps are immutable, so these return a *new* map and leave the original
untouched. `.with` sets a key (replacing in place if present, keeping its
position), `.without` removes one, and `.merge` combines two — the argument's
values winning on conflicts:

```dang
roles.with("carol", "admin")
```

```dang
roles.merge(["bob": "owner", "dave": "guest"])
```

A map's value type is fixed, so a `.with` of the wrong type is a compile
error:

```dang-failure
["a": 1].with("b", "two")
```

`m[k] = v` rebinds `m` to the map `.with` returns; `m[k] += 1` and
`m[k].field = x` update a key's value, raising when it is missing:

```dang
let tally = ["a": 1]
tally["a"] += 1
tally["b"] = 1
tally
```

### Transforming and iterating

`.map` transforms the values and preserves the keys, and its block receives
both; `.each` iterates in insertion order and returns the original map:

```dang
roles.map { name, role => role.toUpper }
```

Two maps are equal when they hold the same entries, regardless of insertion
order:

```dang
["a": 1, "b": 2] == ["b": 2, "a": 1]
```

## Nullable elements and nullable collections

The `!` sigil (see [#nullability]) sits in two independent places on a list
type — the list itself, and its elements:

| written | meaning |
|---|---|
| `[T]` | nullable list of nullable T |
| `[T]!` | non-null list of nullable T |
| `[T!]` | nullable list of non-null T |
| `[T!]!` | non-null list of non-null T |

A list whose elements may be null is the common case for parsed or
fetched data. Indexing such a list gives a nullable element, which `??` (see
[#operators]) or a `.map` can recover:

```dang
let scores = [10, null, 30]
scores.map { _ ?? 0 }
```

When the *list itself* is null, methods short-circuit and return `null`
rather than raising — `.length`, `.map`, and the rest all yield `null`, the
same way null propagates through field access:

```dang
let missing = null :: [Int!]
missing.map { _ + 1 }
```

## Heterogeneous elements

A list literal whose elements differ in type infers their nearest common
type. `Cat` and `Dog` here both implement `Animal` (see
[#interfaces-unions]), so the list is an `[Animal!]` — and only the shared
`Animal` surface is available on its elements:

```dang
interface Animal { name: String! }
type Cat implements Animal { name: String! }
type Dog implements Animal { name: String! }

[Cat(name: "Whiskers"), Dog(name: "Rex")].map { _.name }
```

Mixing `null` in widens the elements to nullable; elements with no common
type at all are rejected:

```dang-failure
[1, "two"]
```

## List and Map as types {#collection-types}

`List` and `Map` are generic types like the ones you declare (see
[#generic-types]), except that a literal makes their values, not a
constructor. Written as a type, each takes its one argument:

```dang-failure
size(xs: List!): Int! { xs.length }
```

Both are covariant (see [#declared-variance]): a collection never changes, so
a list of `Cat!`s is a list of `Animal!`s. Adding a `Dog` through the wider type
makes a new map, and leaves the one of cats as it was:

```dang
let cats: Map[Cat!]! = ["whiskers": Cat(name: "Whiskers")]
let animals: Map[Animal!]! = cats

[animals.with("rex", Dog(name: "Rex")).keys, cats.keys]
```

A pattern may leave the argument out where the operand's type says what it is,
as for any generic type (see [#generic-patterns]). `l` is a `[Int!]!` here:

```dang
total(xs: [Int!]): Int! {
  case (xs) {
    l: List! => l.sum
    null => 0
  }
}

[total([1, 2]), total(null)]
```

A type of your own named `List` or `Map` takes the name over, as it would any
other. An import's doesn't: beside a schema with a `scalar Map`, `Map[a]` is
still the built-in map, and the schema's is written with the import's name,
`Api.Map`. `[a]` is the built-in list either way.

> Meta: many list operations are mirrored on strings (`split`, `contains`, etc.) and readers will look both places — see [#strings]. Block-taking list methods relate to [#blocks]; full signatures live in [#stdlib]; element/list nullability follows [#nullability].
