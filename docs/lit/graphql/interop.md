\use-plugin{dang}
\literate-fences

# GraphQL interop {#interop}

> Meta: this is the page that justifies the language. Lead with "schema-as-stdlib" — when you `import Dagger`, every type and root function in the schema becomes part of the language. Import wiring (`dang.toml`, `import`) lives in [#modules]; type machinery in [#nullability]; record/object access in [#objects].

> The examples on this page are live: they share one Dang environment, so
> later snippets use earlier definitions. Each result is computed and baked
> in by the docs build — edit a snippet and hit Run ▶ to replay the page in
> your browser. Blocks that show an error are *supposed* to fail: the build
> verifies the failure the same way it verifies the results.
>
> They run against `Demo`, a small GraphQL schema bundled with the docs and
> served in-process. Each request it receives is printed as `→ query …`, so
> you can see exactly what a snippet sends.

## Schema-as-stdlib

- every imported schema's types are first-class Dang types
- root `Query` and `Mutation` fields become callable functions
- enum and input types map directly
- custom scalars become Dang scalars

```dang
import Demo

hello(name: "Dang")
```

## Calling a field

Arguments are named as in the schema, or positional in the schema's order:

```dang
posts(authorId: "User:2", limit: 1).{{ title }}.map { _.title }
```

```dang
posts(null, 2).{{ title }}.map { _.title }
```

A field with no required arguments is called without parentheses:

```dang
serverInfo.version
```

## Multi-field selection

A selection reads several fields in one GraphQL query:

```dang
let ada = user(id: "User:1").{{ name, emails }}

ada.emails
```

- multi-field selection and record literals are the **same construct**: the double braces `{{ }}`, the same anonymous structural type, and the same concurrent evaluation. A selection `recv.{{ name }}` is a record literal whose fields are read off `recv` — `{{ name: recv.name }}`
- desugars to a single GraphQL query — the headline feature
- `{{ }}` **always evaluates its fields concurrently**, failing fast on the first error (see [#syntax]): over a GraphQL receiver that is the single batched query above, over a plain object it is parallel Dang evaluation, and over a list it runs the elements in parallel
- so fields produce values rather than write shared state: writing a binding declared outside a field, or calling a closure from outside it that writes, is a compile error (see [#concurrent-fields])
- a record literal is `{{ }}` with no receiver, so it has the same parallelism: `{{ users: users.{{ name }}, posts: posts.{{ title }} }}` sends both queries at once
- nested selections work to arbitrary depth

A field may be **aliased** to rename it in the result, GraphQL-style: the
alias goes before the colon. A bare field is shorthand for aliasing it to
itself, so `user.{{ name }}` means `user.{{ name: name }}`, exactly as `{{
name }}` is shorthand for `{{ name: name }}` in a record literal (see
[#objects]):

```dang
user(id: "User:1").{{ fullName: name }}.fullName
```

Aliases are sent as real GraphQL aliases, so the **same field** can be
selected more than once with different arguments. Nested fields take
arguments like any call:

```dang
let pages = user(id: "User:1").{{
  earliest: posts(first: 1).{{ posts.{{ title }} }}
  latest: posts(last: 1).{{ posts.{{ title }} }}
}}

[pages.earliest.posts[0]!.title, pages.latest.posts[0]!.title]
```

A selection on a nullable receiver **short-circuits**: if the receiver is
`null`, the selection is `null` (not an error), and its type is nullable.
`maybeUser` returns `null` for an unknown ID:

```dang
maybeUser(id: "User:99").{{ name }}
```

The result is a record holding only what you selected. Reading a field you
didn't select is a *compile* error, even after a `case` narrows the type:

```dang-failure
user(id: "User:1").{{ name }}.emails
```

`.{{ }}` selection is navigation (it reads fields), so it short-circuits on
null; the single-brace dot-block `.{ }` is block *application*, so it passes
the receiver — null included — into the block. Same `.`-brace surface,
different jobs; see [#blocks]'s [#dot-block].

## Inline fragments

An inline fragment selects fields by concrete type, on unions and
interfaces ([#interfaces-unions]). Fragments are separated by newlines or
commas, and the result narrows in `case`:

```dang
let hit = node(id: "Post:1").{{
  ... on User {{ name }}
  ... on Post {{ title }}
}}

case (hit) {
  u: User! => `user ${u.name}`
  p: Post! => `post ${p.title}`
}
```

- the field set is delimited by the same double braces as any other selection: `... on User {{ name, email }}`
- selects different field sets per concrete type; applies to a single value or to a list (maps over elements)
- type conditions resolve against the receiver's (GraphQL) schema, not a local type that shadows the name
- the type name may be module-qualified, matching an imported type: `... on Dagger.Editor` (or `... on Dagger.Editor!`)
- can nest: `... on Post {{ title, author.{{name}} }}`, and selections-of-selections `edges.{{ node.{{ ... on User {{ ... }} }} }}`

### Lazy inline fragments

The lazy form `... on Post` (no field block) narrows the value to that type
without selecting anything. You can keep chaining off the result:

```dang
node(id: "Post:1").{{ ... on Post }}.title
```

A narrowing that doesn't match is `null`, and so is one on a `null` value:

```dang
node(id: "Post:1").{{ ... on User }} == null
```

The non-null form `... on User!` asserts and unwraps instead. A mismatch, or
a `null` value, is a runtime error:

```dang-failure
node(id: "Post:1").{{ ... on User! }}.name
```

- multiple lazy fragments, comma- or newline-separated, narrow a union: `node(id: x).{{ ... on User, ... on Post }}`
- on a value already known to be of a concrete type (a checked nullable field, a `case` binding), a narrowing is matched without a request
- works on lists of Dang values too (`pets.{{ ... on Cat, ... on Dog }}`), and on data already selected

A **GraphQL list** can't be narrowed this way. It is one query of all its
elements, not a handle on any one of them, so each fragment on it must select
fields, even if you only want to match or count the types:

```dang-failure
nodes.{{ ... on User, ... on Post }}
```

Select what you need in the fragments. That is one request for the whole
list, and `case` then matches each element's type:

```dang
nodes.{{
  ... on User {{ name }}
  ... on Post {{ title }}
}}.map { n =>
  case (n) {
    u: User! => u.name
    p: Post! => p.title
  }
}
```

## Named fragments {#named-fragments}

A **named fragment** declares a selection body once, to spread into any
selection with `...Name`, as in GraphQL:

```dang
fragment UserBits on User {{ name, handle: id }}

users.{{ ...UserBits, age }}
```

- a spread stands for the fields of the fragment, written in its place. It is **expanded at compile time**, so a selection spreading fragments still sends one query, the one you'd get writing the fields out (the `→ query` line above). No GraphQL `fragment` is sent
- a spread goes anywhere a field may: beside fields, in nested selections, in other fragments' bodies, and in inline fragments' (`... on User {{ ...UserBits }}`)
- the values selected from must satisfy the fragment's **type condition**: be of the type, implement it (an interface) or be one of its members (a union). Narrowing stays explicit: a fragment on `User` doesn't spread on a `Node`; spread it in `... on User {{ ...UserBits }}`
- **arguments are the declaration's**: the names a fragment's field arguments read are the ones in scope where it is declared, like a function body's, not where it is spread
- fragments work on Dang values too, with the same results
- a fragment is declared at the top level, where it is hoisted like a type and can be used before its declaration, or in a block, where it is local like a local type. An imported module's fragments spread as `...Lib.Name`

The fragment's name is also a **type**: the record it selects, as a
structural alias, so a function over selected data doesn't spell the record
out:

```dang
let handleOf(u: UserBits!): String! { `${u.name} is ${u.handle}` }

users.{{ ...UserBits }}.map { u => handleOf(u) }
```

It stands for what spreading the fragment selects wherever that lands, a
member a `case` narrowed out of an inline fragment's union included
(`case (hit) { u: User! => handleOf(u) }` after `... on User {{ ...UserBits
}}`).

Fields that land under one key **merge**, as a GraphQL server merges them:
the same field with the same arguments is selected once, with its nested
selections merged. Anything else under one key is a compile error, in any
selection; alias one of the fields apart:

```dang-failure
primaryUser.{{ name, name: id }}
```

### Recursive fragments {#recursive-fragments}

A fragment may spread itself, through its fields, with a **depth**: the most
times its body appears along any path. Past it, the self-spread selects
nothing, and a field left with nothing to select is dropped. The record type
is that finite unrolling:

```dang
fragment Chain on User depth 3 {{ name, manager.{{ ...Chain }} }}

secondaryUser.{{ ...Chain }}
```

A self-spread without a depth, a depth on a fragment that doesn't spread
itself, fragments spreading each other in a cycle, and an expansion past
5,000 fields are compile errors. So is a fragment spread again in one of its
own fields' arguments, directly or through other fragments: no depth bounds
that.

## Queries as data {#query-blocks}

A selection runs its query where it is evaluated. A **query block** only
describes one: a block whose value is declared a `GraphQL.Query[t]` (the
builtin import `GraphQL`), like the one `GraphQL.query` takes. Its body is a
selection from an import's root fields, typed as the data it selects; the
block's value is a `GraphQL.Query` of that data, which nothing has sent yet:

```dang
fragment Greeting on Query {{ me: primaryUser.{{ name }} }}

let q = GraphQL.query {
  Demo.{{ ...Greeting, users.{{ name }} }}
}

q.document
```

- the body is a **selection from an import**, `Demo.{{ ... }}`, whose fields are the import's root fields, and where named fragments on its `Query` type spread; a **chain** from a root field to a selection or a leaf, `user(id: x).{{ name }}`; or a **record** of those
- every root field is a field of **one document**, aliased `f0`, `f1`, …, so the query is one request
- arguments are ordinary expressions, evaluated when the block is, and sent as **variables**: the document is the same every time. One written to read GraphQL, `user(id: held.id)`, is a compile error, but what it calls isn't looked into: a function of yours that fetches (`user(id: idOf(held))`) sends its own request when the block is evaluated, before the query is
- arguments are **data**, not GraphQL objects: a field whose `ID` argument the schema reads as an object (`@expectedType`) takes one in an ordinary call, which fetches its ID, but not in a block. Nor does a block take an input object whose type has such a field, at any depth, even one left out or null: the schema's parameter decides, not the value. All it takes for either is an argument written as `null` or `[]`, not a local holding one
- arguments are evaluated **before there is a response**, so none can read a field of the block's record: in `{{ id: ..., posts: posts(authorId: id) }}`, `id` is a compile error, even with an `id` outside the block. Rename the field to mean that one. A field's own name is the outer one, as in any record: `{{ id: user(id: id).id }}`
- a root field is what the **name is bound to**: a parameter, local or field named like one, `primaryUser: User!`, is an object of yours, which a block doesn't select from. Write the root field as `Demo.primaryUser` there
- it only describes: computing with the data in it (`users.{{ name }}.length`), statements, and an object without a selection are compile errors, in every backend
- a `GraphQL.Query` holds its `api` (the import), `document`, `variables` (JSON), the `request` a host sends, and `decode(response)`, which makes its data of a response, raising a `GraphQLError` for an error in it. They describe one request together, so they are read-only: `q.variables = ...` is a compile error, while assigning another query to `q` isn't

`GraphQL.run` sends one, from the interpreter, and returns its data:

```dang
GraphQL.run(q).users.map { u => u.name }
```

A query is a value as any other. Collect some, look at them, compare them:
nothing is sent until one is run.

```dang
let ids: [ID!]! = ["User:1", "User:2"]

let batch = ids.map { id =>
  GraphQL.query { user(id: id).{{ name }} }
}

print(batch.join("\n"))
```

A query's text (`print`, `toString`, interpolation, `List.join`, the REPL) is
its API and its document, on its own or in whatever holds it. Its arguments
are the document's variables, and their values are **never shown**, since any
of them could be a secret. So two queries can look the same and differ. `==`
compares what is requested: two are equal when they have the same API,
document and variables, whoever built them:

```dang
let again = GraphQL.query { user(id: "User:1").{{ name }} }

[batch[0] == again, batch[0] == batch[1], batch.contains(again)]
```

It is the document as written that counts, not what a server would make of it:
the same fields in another order are another query.

**Encoding** one is asking for all of it. `JSON.encode`, `YAML.encode` and
`TOML.encode` write the request a host sends, the object its `request` has,
**with the variables' values**:

```dang
JSON.encode({{ note: "nightly", query: again }})
```

That goes for whatever holds a query, too: encoding the object writes the
arguments that printing it leaves out. `batch.map { _.document }` has none of
them.

A web app can't wait for a response, so it never runs a query itself: its
host sends them. In a module declaring `target = "web"` every GraphQL
expression is a query block, written or not (`users.{{ name }}` there is a
`GraphQL.Query`, and sends nothing), which Web's `fetch` makes a task
of, or, when it starts at `Mutation`, a mutation block ([#mutation-blocks]);
`GraphQL.run` and `GraphQL.send` are unavailable. See
[#graphql-on-the-web-target].

## Lists of objects

A selection on a list **distributes over its elements**. This is the shape
GraphQL itself produces: `users.{{ name }}` mirrors the response of `{
users { name } }`, a list of records:

```dang
users.{{ name }} == [{{ name: "John Doe" }}, {{ name: "Jane Smith" }}]
```

The result records compare by **value** ([#operators]), as above. The result
is an ordinary list: index it, or chain list methods (see [#collections]):

```dang
users.{{ name }}.map { _.name }
```

Nested selections distribute the same way, giving each record its own list:

```dang
users.{{ name, posts.{{ posts.{{ title }} }} }}.map { u => `${u.name}: ${u.posts.posts.length}` }
```

`.{{ … }}` and `.field` do different jobs on a list: `.{{ … }}` reaches
**into** each element, while `.field` looks for a list method. List methods
like `.length` and `.map` aren't available on a list of GraphQL objects
until you select the fields you need:

```dang-failure
users.length
```

```dang
users.{{ id }}.length
```

The same goes for a list of an interface or union, like `nodes`. None of them
is a Dang list, so one can't be declared as `[Node!]!`, or passed where that is
expected, either. Pass what you select from it:

```dang-failure
let all: [Node!]! = nodes
```

```dang
let countIDs(xs: [{{ id: ID! }}!]!): Int! { xs.length }

countIDs(nodes.{{ id }})
```

## Mutations {#graphql-mutations}

- root `Mutation` fields are functions like queries
- the result is whatever the schema declares
- a mutation's **data is selected where it is called**: an expression that starts at `Mutation` ends in data

A GraphQL object is lazy: every read of one runs a query built on its chain
(see the laziness note below). Off a query, that only costs a request; off
a mutation, each read would send the mutation again. So a mutation's
result is never held as an object: the expression that calls it selects
everything it needs, a leaf or a `.{{ }}` selection, which sends it exactly
once. Demo's `touchNode` changes nothing, so it's safe to watch:

```dang
Mutation.touchNode(id: "User:1").{{ id }}.id
```

Holding the object instead is a compile error, on every target: binding it
with `let`, passing it as an argument, returning it, storing it in a list or
a record, matching it with `case`, or showing it:

```dang-failure
let touched = Mutation.touchNode(id: "User:1")
```

- what a selection off a mutation selects is data all the way down: a field of an object type needs a selection of its own (`.{{ id, author.{{ name }} }}`), and an interface or union result selects each type's fields with inline fragments (`.{{ ... on User {{ name }}, ... on Post {{ title }} }}`), which `case` then matches
- the same holds for a selection of the `Mutation`'s fields, `Demo.Mutation.{{ ... }}`; the import's `Mutation` itself, and a field of it not called, can't be held either
- a lazy inline fragment (`... on Post`, no fields) narrows to an object, so it can't be used off a mutation, even selected from: it asks for the type with a request of its own, which would send the mutation. Select the fields it needs, `.{{ ... on Post {{ title }} }}`
- a result that is null, or a nullable field selected through, makes the data selected `null`, as a query's does. A `!` asserts what it is written on, as anywhere, in the same one request: `Mutation.f(x)!.age ?? 0` raises for a null result and is `0` for a null `age`, and `Mutation.f(x)!.age!` raises for either. The server has run the mutation by the time one raises. A `!` with no selection after it holds the object, and so does a `??`
- an `ID` that the schema reads as an object (`@expectedType`) is a leaf: the mutation answers it once, and the object is loaded by that ID, so it may be held. The mutation ends there: what follows is read by queries, so `Mutation.f(x).sync.manager` may be held as well
- to describe a mutation now and send it later, once, use a mutation block, below

### Mutation blocks {#mutation-blocks}

A mutation can be **data** too, as a query can ([#query-blocks]). A block
whose expected type is the builtin `GraphQL.Mutation[t]` is a **mutation
block**: it describes one mutation, selected from the import's `Mutation`,
and sends nothing. `GraphQL.mutation` makes one anywhere:

```dang
let touch = GraphQL.mutation {
  Mutation.touchNode(id: "User:1").{{ id }}
}

touch.document
```

- the body is a **chain** from a field of the import's `Mutation` to a selection or a leaf, `Mutation.deleteUser(id: x)`; a **selection** of its fields, `Demo.Mutation.{{ ... }}`; or a **record** of those. Several fields are one document and one request, which the server runs in order
- arguments are ordinary expressions, evaluated when the block is, and sent as **variables**, as a query block's are
- a `GraphQL.Mutation` has a `GraphQL.Query`'s members (`api`, `document`, `variables`, `request`, `decode`), shows, compares and encodes as one does, and is a **different type**: a query may be sent again, refetched or cached, and a mutation may not, so nothing that takes a `Query` accepts a `Mutation`, nor the reverse
- the two blocks don't mix: a query's root field in a mutation block, and a mutation in a query block, are compile errors that name the other block
- no type is both: `GraphQL.run` takes a `Query` and `GraphQL.send` a `Mutation`, and each refuses the other's, naming the one to use: `GraphQL.run(touch)` is `cannot use GraphQL.Mutation[…]! as GraphQL.Query[r]!: a mutation is not a query, … a mutation is sent once, by GraphQL.send or a host`. An `if`, `case` or `rescue` whose arms are one and the other is a union, as of any two types, which neither takes until a `case` tells them apart: `case (op) { q: GraphQL.Query[String!]! => GraphQL.run(q), m: GraphQL.Mutation[Boolean!]! => GraphQL.send(m) }`
- a `Query` or a `Mutation` whose value goes nowhere does nothing, so it is a compile error, on every target: a statement, the tail of an `if`, `case`, `rescue` or block used as one, the block of `each`, `loop` or any function that ignores what its block gives (see [#dropped-results]), a `let` nothing in its block reads. Reading one in any way uses it: printing or comparing it, or handing it to a function. `GraphQL.mutation { ... }` on a line of its own is `this mutation is never sent: its value is dropped here; a mutation block only describes a change: send it, GraphQL.send(...)`. Web's `Cmd` is held to the same rule ([#web-mutations]). What the REPL shows is used: each form of an entry at the prompt, the last of a docs example

`GraphQL.send` sends one, **once**, and returns its data. Holding the
`Mutation`, reading its members, or passing it around sends nothing, unlike
an ordinary mutation above, which is sent where it is called; only `send`
does, once each time it is called:

```dang
GraphQL.send(touch).id
```

Ordinary mutations are sent where they are called. A web app never runs
one: in a module declaring `target = "web"` an expression that starts at
`Mutation` is a mutation block, written or not. Web's `send(m)` and
`mutate { … }` make a task. Use `attempt`, `result` or `discard` to make a
command and emit it. The host sends the mutation once per emitted command.
See [#web-mutations].

> Laziness: GraphQL field access in Dang is lazy. A `GraphQLValue` accumulates a query chain (`.field`, `.{{...}}` selections, args); no request is sent until the value is **forced** — i.e. materialized at an expected-type boundary (assertion, `print`, assignment to a typed field, indexing into a result, etc.). Forcing runs the built-up selection as a single `Execute` against the endpoint. This is the desugaring that makes `user.{{ name, posts.{{ title }} }}` one round-trip. Two exceptions send a small query early: a handle that may be `null` is checked when it escapes the chain (see [#nullable-object-fields]), and `case` asks for the concrete type of an interface or union value it matches type patterns against (see [#interfaces-unions]). See [#graphql-mutations] for why a mutation's result is never a lazy object. Showing an object handle (`print`, `toString`, interpolation, `List.join`, the REPL) doesn't force it: it renders the lazy query it is, its type and the chain it holds, `<Container: container.from(address: …).withEnv(name: …, value: …)>`. Argument values are never shown, only their names, since any of them could be a secret. Select `.id` for the ID.

## Nullable object fields {#nullable-object-fields}

A field returning a **nullable** object, interface or union (`manager:
User`, not `User!`) may be `null`. So a handle to it is checked when it
**escapes** the chain: when it's bound with `let`, passed as an argument,
returned, compared, and so on. The check is one small query, so the value is
either `null` or a handle known to be non-null, and `== null`, `??`, `!`,
`null` patterns in `case`, and flow narrowing ([#flow-typing]) all behave as
written:

```dang
let boss = user(id: "User:2").manager
if (boss == null) {
  raise "no manager"
}

boss.name
```

The check fetched the manager's `id`, and `boss.name` then started from
`node(id:)` rather than re-running the chain.

A field that is only **selected through** isn't checked: whatever runs the
chain reveals the null itself. User 1 has no manager, so this is `null`, in
one round trip:

```dang
user(id: "User:1").manager.name
```

- anything selected off an unchecked nullable field may be null too, even a non-null field: `let d = a.maybeB.c.d` sends one check, for `d`, at the end of the chain; `a.maybeB.c.name` sends none
- the check fetches the object's `id` along with its `__typename`, when the type has a non-null `ID` id (not `String`, which doesn't promise IDs unique across types). The object is then **loaded by that ID**, the way the Dagger Go SDK does it: later selections start from the loader instead of re-running the chain (`node(id: "…") { ... on Agent { name } }`), and passing the object as an ID argument costs no extra query
- the loader is the schema's Relay-style `node(id: ID!)` root field, which Dagger engines expose. Without one the original chain is kept, with its ID remembered. Without an `id`, the check is just `__typename`. Older Dagger schemas' per-type `<T>ID` scalars and `load<T>FromID` loaders are not supported: a `<T>ID` is just a scalar
- the checked handle has the object's **concrete** type, even when the field returns an interface or union. `case` type patterns match it without another query; on any GraphQL interface or union value, nullable or not, they match the concrete type (see [#interfaces-unions])
- **non-null** object fields (`User!`) on a chain without nullable steps can't be null, so they stay lazy and cost nothing until forced
- this matches the Dagger SDKs, which also run nullable object fields right away (fetching their IDs) and keep non-null ones lazy
- **mutations:** nothing reached through a mutation is checked, because every query built on a mutation re-sends it; nor can it be held (see [#graphql-mutations]). A leaf or `.{{ }}` selected through a nullable field of it is `null` when the field is

## Object equality

`==` and `!=` compare GraphQL objects by **reference identity**. The
comparison itself sends nothing (though a nullable operand is checked for
null first, as above). A GraphQL object's identity is the query that
produced it, so the same handle equals itself, but two independent queries
don't, even when they denote the same server object. To ask whether two
objects are the *same server entity*, compare an identifying field, which
runs the fetch where you can see it. `primaryUser` is a non-null `User!`, so
only the `id` reads send anything here:

```dang
let first = primaryUser

[first == first, first == primaryUser, first.id == user(id: "User:1").id]
```

A `.{{ }}` selection is different: it makes an **anonymous record**, which
compares by **value** (see [#operators]):

```dang
primaryUser.{{ name }} == user(id: "User:1").{{ name }}
```

## Errors from the server

Non-null violations and GraphQL errors raise, and `rescue` can recover from
them (see [#errors]):

```dang-failure
user(id: "User:99").name
```

```dang
user(id: "User:1").alwaysFails rescue { e: GraphQLError! => e.message }
```

## Talking to multiple endpoints

- one `[imports.Name]` per endpoint; each becomes its own qualified namespace (config in [#modules])
- types from different endpoints are *distinct* even if they share a name (e.g. `Test.User` ≠ `Other.User`)
- a bare name provided by two imports is ambiguous. Qualify it in expressions and type annotations.

`implements` clauses and union members require unqualified names. To resolve
the ambiguity, put the declaration in a sibling file importing only the
intended provider. See [#modules] for the directory-mode limitation on
assigning imported objects to a local union.

You can qualify a type annotation even with only one import:

```dang
let viewer: Demo.User! = primaryUser
viewer.name
```
