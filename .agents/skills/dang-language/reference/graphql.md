# GraphQL Interop, Modules, dang.toml, Directives

## Schema-as-stdlib
When you `import` a schema, every type and root function in it becomes part of the language:
- every imported schema's types are first-class Dang types
- root `Query` and `Mutation` fields become callable functions
- enum and input types map directly; custom scalars become Dang scalars

## Calling a field
```dang
let users = users(limit: 10)
```
- Named args as in the schema; positional args in schema-declared order.
- A no-arg field calls automatically: `serverInfo.platform` (no parens).

## Multi-field selection (the headline feature)
```dang
user.{{ name, email, posts.{{ title, createdAt }} }}
```
- Desugars to a **single GraphQL query**. Nested selections to arbitrary depth.
- Arguments on nested fields: `user.{{ posts(first: 5).{{ title }} }}`; positional works too: `users.{{ posts(1).{{ ... }} }}`.
- Selection on a nullable receiver propagates null: if `user` is `null`, `user.{{ name }}` is `null` (not an error).
- The result is a **record** (`{{ ... }}`); access fields by name.
- `{{ }}` **always evaluates its fields concurrently**, failing fast on the first error: over a GraphQL receiver it's the single batched query above, over a plain object or list it's parallel Dang evaluation. So fields can't write shared state (objects.md "Compile-time rules").
- **Aliases** rename a field in the result, GraphQL-style (alias before the colon): `user.{{ fullName: name, email }}`. A bare field is shorthand for aliasing to itself — `user.{{ name }}` ≡ `user.{{ name: name }}` — exactly as `{{ name }}` ≡ `{{ name: name }}` in a record literal.
- Aliases become real GraphQL aliases, so the **same field** can be selected more than once with different args: `user.{{ small: avatarUrl(size: 100), large: avatarUrl(size: 200) }}`.
- A record literal is `{{ }}` with no receiver, so it has the same parallelism: `{{ users: users.{{ name }}, posts: posts.{{ title }} }}` issues both queries at once.

## Inline fragments (unions/interfaces)
```dang
node(id: "x").{{
  ... on User {{ name, email }}
  ... on Post {{ title }}
}}
```
- Type-conditional selection on unions and interfaces; the result narrows in `case`.
- After selection you only have the selected fields: accessing an unselected field is a *compile* error (`field "lives" not found in Cat`), even after a `case` narrows the type.
- Type conditions resolve against the receiver's (GraphQL) schema, not a local type shadowing the name.
- The type name may be module-qualified to match an imported type: `... on Dagger.Editor` (or `... on Dagger.Editor!`).
- The field set uses the same double braces as any selection (`... on User {{ name, email }}`).
- Can nest: `... on Post {{ title, author.{{name}} }}`, and `edges.{{ node.{{ ... on User {{ ... }} }} }}`.
- A value of a type no fragment is on (a member the schema grew, or one left out) is an empty record `{{}}` that matches no type pattern: `case … else` takes it, and a `case` covering the fragments' types without `else` raises `no case matched`. So select only the members you handle, and keep an `else`.
- Decoding a response that breaks the schema, in either backend: an enum value the schema lacks is a value of the enum (equal to none of the others, ordered after them); a null or missing value where the schema allows none raises `users[1].name: null is not allowed for String!` (a non-list where a list is due raises `…: expected array, got object`, a union member without `__typename` `…: missing __typename`); down a chain (`maybe.best.title`), a nullable field answering null makes the data null. A value of the wrong kind raises in both, worded alike and naming its path: `count: expected int, got string`, `users[0]: expected object, got number`.

### Lazy inline fragments (no field block)
- `... on User` yields a typed reference / type assertion without selecting fields; chainable: `node(id).{{... on User}}.name`.
- Works on a single value or a list (`pets.{{ ... on Cat, ... on Dog }}`, comma/newline-separated, elementwise on lists).
- Non-matching assertion returns `null` (`cat.{{... on Dog}} == null`), as does a narrowing of a `null` value.
- Non-null form `... on Cat!` asserts and unwraps; a mismatch is a *runtime* error: `inline fragment type assertion failed: expected one of Cat, got Dog`. A `null` value raises too (`… got null`).
- On a value already known to be of a concrete type (a checked nullable field, a `case` binding), a narrowing is matched without a request.

## Named fragments
```dang
fragment TypeRef on TypeDef depth 3 {{
  kind, optional, asObject.{{name}},
  asList.{{elementTypeDef.{{...TypeRef}}}}
}}

fn.{{name, returnType.{{...TypeRef}}}}
```
- `fragment Name on Type {{ … }}` declares a selection body; `...Name` (or `...Lib.Name`, an import's) spreads it anywhere a field may go: beside fields, in nested selections, in other fragments, and in inline fragment bodies (`... on User {{ ...UserBits }}`). Names are upper-case, like types. Declared at the top level (hoisted like a type) or in a block (lexical, like a local type); not in a type's body.
- **Expanded at compile time**: a spread *is* the fields it stands for, so the selection still sends one query, the hand-expanded one. Works on Dang values too.
- **Arguments are the declaration's**: `fragment Recent on User {{ posts(first: pageSize).{{…}} }}` reads the `pageSize` in scope where `Recent` is declared (a module's private `let` included), never the spread site's.
- **Typing**: the receiver (a list's elements) must *be* the condition, implement it (interface) or be a member of it (union); a schema's types match by name across imports. Narrowing stays explicit: `...UserBits` on a `Node` is an error, write `... on User {{ ...UserBits }}`. Each spread is inferred against its own receiver. The fragment's **name is a type**: the record its body selects, a structural alias (`let f(t: TypeRef!)`, `[TypeRef!]!`, `Lib.TypeRef`), equal to any record of that shape. A fragment of inline fragments has no type name, and spreads only where inline fragments go. A type's body that reads a fragment's record through the declared types of what it names (a top-level function, an annotated variable, a Dang type's constructor, members or statics) is checked after the fragment, wherever either is declared, unless the fragment, or a type it needs, may need that type's body (it selects from it, or names it). A Dang type's body may name its own fragment (`describe(p: PetBits!)`); that fragment is then checked first, so it selects only the type's members whose types are written out. Reaching its own fragment only through a function's result doesn't reorder them: name it in the body.
- **Merging**: fields under one output key merge if they're the same field with the same arguments (written the same — positional ones by position, keyword ones by name in any order — and, when they name anything, from the same declaration: the same fragment, or both the selection itself; `f(1)` and `f(x: 1)` don't merge); their nested selections merge too, keys staying in order of first occurrence. Anything else under one key is a compile error (`… alias one of them`) — plain selections included (`{{name, name: id}}`). A spread can't be aliased: alias the field it sits under.
- **Recursion** only through itself, bounded: `depth N` (≥ 1) is how many times the body appears along any path; beyond it the self-spread is nothing, and a field left with an empty selection is dropped (so the innermost level has no `asList`). Errors: a self-spread without `depth`, `depth` on a fragment that doesn't spread itself, a cycle through other fragments (`fragment cycle: A -> B -> A`), an expansion past 5000 fields.

## Lists of objects
```dang
users.{{ name, email }}    # distributes over elements -> [ {{ name, email }} ]
users.{{ name }}[0].name   # index to force the query
```
- A selection on a list reaches **into each element** (mirrors GraphQL: a selection set on a list-typed field applies per element). `.{{ … }}` is element-wise; `.field` treats the list as the receiver and resolves a list method (`.length`, `.map`). So `xs.{{ f }}` is not `xs.f`.
- The elements are projected **concurrently** (a non-GraphQL list fans out across its elements in parallel; a GraphQL list is still one batched query).
- Nested selections distribute the same way: `users.{{ name, posts.{{ title }} }}`.
- Result records compare by **value**, so lists of projections compare directly (`users.{{ name }} == [{{ name: "Alice" }}]`). The result is an ordinary list — chain `.map`, index, etc.

## Mutations
- Root `Mutation` fields are functions like queries; the result is whatever the schema declares.
- **A mutation's data is selected where it is called**: an expression starting at `Mutation` ends in data, a leaf (`Mutation.deleteUser(id: x)`, `Mutation.createUser(…).id`) or a `.{{ }}` selection (`Mutation.createUser(…).{{ id, name }}`), which sends it exactly once. A lazy object would re-send the mutation on every read, so **holding one is a compile error on every target**: `let u = Mutation.createUser(…)`, passing or returning it, putting it in a list or record, `case` on it, `toString` of it — `Mutation.createUser(…) is a Test.User! reached through a mutation, which can't be held: each read of it would send the mutation again` (pitfall `held-mutation`, hint: select the data where it's called, or `GraphQL.send(GraphQL.mutation { … })`). Likewise a field of object type selected without its fields (`.{{ id, posts }}`, `Mutation.{{ t: touchNode(id: x) }}` — `posts is a Test.PostConnection!, selected without its fields: …`), a lazy `... on Post` (even selected from: it asks for the type with a request of its own, which would send the mutation again), the bare `Mutation`, and an uncalled `Mutation.f`.
- Select all the way down: `.{{ id, author.{{ name }} }}`. An interface/union result is discriminated with fragments on the call, then `case` on the data: `case (Mutation.touchNode(id).{{ ... on Post {{ title }}, ... on User {{ name }} }}) { … }`. `!` goes after the selection (`Mutation.updateUser(…).{{ name }}!`), not before it. An `@expectedType` ID result is a leaf: sent once, then loaded by ID, so it may be held. Nothing reached through a mutation is null-checked.
- To hold a mutation **as data** and send it exactly once, describe it in a **mutation block** and send it: `let m = GraphQL.mutation { Mutation.createUser(input: i).{{id}} }` sends nothing, however `m` is read or passed; `GraphQL.send(m)` sends it, once per call. See "Mutation blocks" below. On the web target (`target = "web"`) every expression that starts at `Mutation` is one, and nothing in the module runs a mutation.

## Laziness / forcing
GraphQL field access is **lazy**. A GraphQL value accumulates a query chain (`.field`, `.{{...}}`, args); no request is sent until the value is **forced** — materialized at an expected-type boundary (assertion, `print`, assignment to a typed field, indexing into a result, etc.). Forcing runs the built-up selection as a single request. This is what makes `user.{{ name, posts.{{ title }} }}` one round-trip.
- **Exception — nullable object fields:** a nullable object/interface/union field (`parent: Agent`), or anything selected off one, is **checked for null when it escapes the chain** (bound with `let`, passed as an argument, returned, compared, …) with one `{ id __typename }` query, so `== null`, `??`, `!`, `null` patterns and flow narrowing work. Selecting through it (`me.parent.name`, `me.parent.{{ id }}`) sends no check: the leaf or projection reveals the null. Non-null object fields stay lazy.
- A checked value is **loaded by its ID**: later selections start from it, passing it as an ID argument is free, and it has its **concrete** type, so `case` type patterns match it without another query.
- **`case` on an interface/union value** that only knows its declared type (e.g. a non-null `favoriteNode: Node!`) asks for its `id`/`__typename` once, unless there are no type patterns or the first pattern is the declared type itself (`n: Node! =>`).

## Equality
- `==`/`!=` on GraphQL objects compare by **reference identity** (the query that produced them), with no network call: `primaryUser == user(id: "User:1")` is `false` even if both are the same user. Compare an identifying field instead: `a.id == b.id`.
- A `.{{ }}` selection is an anonymous record, which compares by **value** (objects.md "Equality").

## Errors from the server
- Non-null violations and GraphQL errors **raise** — recoverable via `rescue` (e.g. `dir.file("VERSION").contents rescue null`).

## Input types
User-defined `type`s and imported GraphQL **input** types share the same `Type(args)` construction syntax:
```dang
Mutation.createUser(input: CreateUserInput(name: "Alice", email: "...")).{{ id }}
Mutation.createUser(input: {{name: "Alice", email: "..."}}).{{ id }}   # the same: a record where an input is expected
```
- A record **written where an input is expected** (an argument, a typed binding, a function's declared result) is checked as the constructor's arguments are: each field typed by the input's (`String!` for a `String`, a bare `null`, a bare enum value), required fields required (`missing field "email", which Test.CreateUserInput requires`), errors naming the field (`field "age": cannot use String! as Int`). A record built elsewhere must match the input exactly.
- **Absent vs null**, both forms, both backends: a field left out is left out of the encoded variables; a field written `null` is sent as null (which an API may read as "clear this field").

## Multiple endpoints
- One `[imports.Name]` per endpoint; each becomes its own qualified namespace.
- Types from different endpoints are *distinct* even if same-named (`Test.User` ≠ `Other.User`).
- A bare unqualified name provided by two imports is ambiguous — must qualify.

---

## Modules and imports

### A single file is a module
- Top-level declarations are the module's surface; a typed declaration is exported, `let` keeps it private.
- Declarations are hoisted, so forward references work; top-level code still runs in source order, each `let` where it is written (or earlier, when read from above).

### A directory is also a module
- All `.dang` files in a directory are **one module**; file boundaries are invisible to type resolution. Declarations resolve across files whatever their order; top-level code runs file by file in name order, each in source order. A type defined in `types.dang` can be constructed/extended from `utils.dang` with no import.

### `dang.toml`
```toml
dang = "2.5"

[imports.Dagger]
dagger = "v0.19.0"

[imports.MyApi]
schema = "./schema.graphqls"
service = ["go", "run", "./server"]

[imports.Remote]
endpoint = "https://api.example.com/graphql"
authorization = "Bearer ${API_TOKEN}"
[imports.Remote.headers]
X-Custom = "value"
```
- `target = "web"` (top level, before any `[imports…]` table) — the module is built for the web: a GraphQL expression in it describes a query instead of running one (see "The web target" below). Left out: GraphQL runs as it reads. Imported modules are checked for the importing build's target.
- `dang = "X.Y"` — the Dang version the source is written in; left out, it means the running Dang's version, and moves with each release (`dang init` pins it). Write the current syntax this skill describes. A project declaring an older version is written in that version's syntax (e.g. `for` loops, `try`/`catch`, type patterns without their `!` before 2.4, `"..."` that doesn't interpolate and a raw `"""` before 2.5): move it forward with `dang migrate` rather than mixing the two.
- One `[imports.<Name>]` per source; `<Name>` is the qualifier (`MyApi.User`). Must specify at least one of `dagger`, `schema`, `endpoint`, `service` — or `path` (native Dang module, below).
- `schema` — path to a local `.graphqls` SDL file (relative to `dang.toml`); used for type-checking and the LSP.
- `endpoint` — GraphQL HTTP URL for runtime queries; if set without `schema`, the schema is introspected (and cached) from it.
- `service` — command starting a GraphQL server that prints its endpoint URL as the first stdout line; started lazily, killed on exit.
- `dagger = "X.Y.Z"` — connect to a Dagger Engine session (via `dagger session`), written against that Dagger version's API. An engine older than the version is an error (upgrade Dagger). Not combinable with `endpoint`. The older form `dagger = true` connects without pinning a version.
- `authorization` — value for the `Authorization` header. `[imports.<Name>.headers]` — extra HTTP headers.
- `authorization` / `endpoint` / `headers` support `${ENV_VAR}` expansion, and `${ENV_VAR:-default}` (the default when the variable is unset or empty: `endpoint = "${GITHUB_GRAPHQL_URL:-https://api.github.com/graphql}"`); `$(...)` command substitution is **not** supported.
- Discovery walks **up** from the working directory, stopping at a `.git` boundary. Commit `dang.toml` — don't include credentials inline; reference env vars.

### Native Dang module imports
- `path = "./dir"` imports **another Dang module** (a directory of `.dang` files, relative to `dang.toml`) instead of a GraphQL source; mutually exclusive with `dagger`/`schema`/`endpoint`/`service` (`'path' cannot be combined with ...`).
- The module's public (non-`let`) surface becomes the import's API; `let` stays private **across the boundary** (the public/`let` rule of objects.md "Fields", enforced between modules).
- The namespace holds only the module's **own** declarations: Dang's builtins and prelude, which the module's code uses as usual, are not reachable through it (`Lib.toString`, `Lib.Path(...)` → `field "Path" not found in Lib`; `Lib.Path!` → `type "Path" not found in Lib`).
- **Module identity:** a module directory is **one instance per build**, shared by every module importing it (a diamond — app and library both importing `View` — gets one `View`, whose types unify everywhere); its top-level code runs once, and nothing outside can change its top-level state. Each module still resolves its own `dang.toml`. A schema imported under the same name with the same content (same `.graphqls`, or same API introspected at the same version) is likewise one set of types per build (a library's `Test.User` is the app's), while values keep their own import's client — an object passed to another import's query goes to that import's endpoint, which may not know its ID; differing schemas give distinct types (`the two User types come from different schemas imported as Test`). Two *different* modules declaring same-named types declare distinct types (`the "Widget" value here is a different type from the "Widget" expected: they are declared by different modules; share behavior through an interface instead`).
- Transitive `path` imports resolve each module's own `dang.toml`; cycles are reported (`import cycle detected: a -> b -> a`).

### Standard modules
Dang modules shipped in the `dang` binary, imported by name with **no `dang.toml` entry** (single-file scripts too): `import HTML`, `import Live`, `import JS`.
- `HTML` — typed HTML: `Node[m]`/`Element[m]`/`Text[m]`/`Raw[m]`, a function per tag (`div(class: "x") {[ ... ]}`, `p("text")`, `input(type: EMAIL, ...)`), `text`/`raw`/`document`, and event handlers passed to a tag by name, sending messages of type `m`: the message itself for `onClick`/`onDblclick`/`onSubmit` (`button("+", onClick: Increment)`), a block making it for `onInput`/`onChange` (`input(value: draft, onInput: { v => Draft(v) })`) and `onCheck` (`{ checked => ... }`), and a map from key to message for `onKeydown` (`onKeydown: ["Escape": Cancel]`). onSubmit is form's; onInput/onChange are input's, textarea's and select's, and form's and fieldset's (they bubble); onCheck is input's; the rest are every tag's. A tag's last block parameter may go after the call: its children, or, for input and textarea (which take text, not children), onInput: `input(value: draft) { v => Draft(v) }`. A handler may be null (`onClick: if (open) { Close } else { null }`). A tag makes an `Element[m]`: a message handler `onClick: m = null` is an m or nothing, so leaving it out, or passing one that may be null, leaves m non-null (see types.md, `x: a = null`); a function generic in its markup's messages writes `Element[m]`. `Event`/`Handler[m]` are what the runtime reads (`Element.on`).
- `Live` — components over HTML: `interface Component[m] { update(msg: m): Component[m]! emits Cmd[m]; view: Node[m]! }`, `start(app, init:)` → `Runtime[m]`, `embedView(child) { msg => ... }`, and commands `Cmd[+m]` emitted from `update` (`loadItem`/`saveItem`, `focus`, `now`/`after`, `query { ... }`/`fetch(q)` sending a `Query`, `mutate { ... }`/`send(m)` sending a `Mutation` exactly once, `c.andThen { r => nextCmd }` chaining one on another's answer). Importing `Live` decides nothing about GraphQL: a module is a web app's when its `dang.toml` declares `target = "web"`. See **Query blocks** and **The web target** below.
- `JS` — `@js` and `JSError` (below): write `import JS` in each file using them; without it `@js` is `directive @js not declared`, and a module's own `directive @js` is plain metadata the JS backend ignores. (`@async` was removed: queries are data, see **Query blocks**.)
- Loaded only when imported. **One instance per build**, like a `path` module: Live imports HTML itself, and an app importing both gets the same HTML, so its views' `Node[m]` is Live's.
- An `[imports.<Name>]` entry of the same name overrides the std module for the modules that `dang.toml` governs (std modules still import each other, so overriding `HTML` beside `Live` gives two HTMLs). Std modules are written in the running Dang's version.

### `import` declarations
```dang
import Dagger
import MyApi
```
- Exposes both *qualified* (`MyApi.User`) and *unqualified* (`User`) names.
- Covers types, root `Query`/`Mutation` functions, interfaces, unions, enums, scalars, and directives.
- The namespace holds **only what the schema defines**, plus GraphQL's built-in scalars (`MyApi.String`, `MyApi.Int`, …). Dang's own builtins and prelude are not in it: `MyApi.Path`, `MyApi.Random`, `MyApi.print` are errors (`field "print" not found in MyApi`, `type "Regexp" not found in MyApi`) unless the schema itself defines that name.
- Enum *values* become unqualified too: `ACTIVE` (== `Status.ACTIVE`) if no collision — a value name two enums provide (of one import or two, schema or native module) is ambiguous (`provided by enums [Other.Status Test.Status]`) unless an enum is expected there (`usersByStatus(status: ACTIVE)` picks `Status`; see types.md "Enums"); else qualify it.
- Imported directives are usable unqualified: `@customDirective(...)`.

### Shadowing & ambiguity
- A local `type User { ... }` shadows the imported `User` (qualified `MyApi.User` still works); a local declaration also resolves an otherwise-ambiguous unqualified name (local wins).
- Without a local shadow, an unqualified name provided by two imports is an error: `ambiguous reference to "Status": provided by imports [Other Test]` — must qualify. Same for a type name in an annotation, from any kind of import (`let f(u: User!)` with two imports declaring `User` → `...; qualify it: Demo.User or Users.User`; never the first import's), and for `Mutation` and directives.
- Your own declarations shadow builtins too (`let loop = ...`, `pub toString(...)`), but an unqualified import never does: an imported root field named like a builtin is reachable only qualified (`MyApi.print`).
- Nor does an unqualified import name override an import's namespace, whether an explicit import's or a builtin import's (`JSON`, `YAML`, `TOML`, `Random`, `UUID`; see stdlib.md "Builtin imports"): a schema's `scalar JSON` is reached as `MyApi.JSON`, and unqualified `JSON` stays the builtin, as a type (the builtin `JSON` scalar) and as a value (`JSON.encode`); convert between them with a cast (`j :: MyApi.JSON!`, `d :: JSON!`).

### Ordering & cycles
- Forward references across files work.
- Direct circular variable initializers caught statically (`circular module variable initializer: a -> b -> a`); cycles behind an auto-called function/constructor default caught at runtime (`initialization cycle while evaluating variable "..."`).
- Circular *types* (interface-implementing-interface, mutually-referencing types) are fine.

### What a module exports
- Every public (typed) field, type, interface, union, enum, scalar, directive. Nothing `let`.

---

## Directives

A directive is a typed annotation attachable to a declaration or argument — a **real declaration** (type-checked args, locations, defaults), not a comment pragma. It's **structural, not semantic**: it attaches typed data; it never runs code at a call site and has no runtime effect on the annotated field. It's metadata read by tooling / the schema / a host (e.g. Dagger reads `@defaultPath`).

### Declaration
```dang
directive @deprecated(reason: String = "No longer supported") on FIELD_DEFINITION | OBJECT
directive @experimental on FIELD_DEFINITION | ARGUMENT_DEFINITION
directive @auth(role: String!) on FIELD_DEFINITION
directive @cache(ttl: Int! = 300, key: String) on FIELD_DEFINITION
```
- A directive with no args omits the `()`. Arg list is like a function's: required, optional, defaulted.
- Locations (`on ...`): `FIELD_DEFINITION`, `OBJECT`, `ARGUMENT_DEFINITION`, `INTERFACE`, `UNION`, `ENUM`, ... (mirror GraphQL); `|`-separated for multiple positions.

### Applying
```dang
type Person @deprecated(reason: "use NewPerson") {
  name: String! @deprecated
  email: String! @cache(ttl: 60)
}

@check
mixedField: String! @cache(ttl: 120) { "mixed" }   # prefix and suffix both collected
```
- Suffix form attaches to the field/type; prefix form sits on its own line before the declaration. Both forms apply to types, scalars (`scalar Tag @experimental`), fields, and function/field arguments (`process(user: Person! @experimental)`). Multiple prefix directives go on separate lines.
- Args: named (`@cache(ttl: 60, key: "user")`) or positional shorthand (`@cache(60, key: "user")`); positionals before named (`positional arguments must come before named arguments`). Declaration defaults apply when omitted.

### Qualified access
- `@MyApi.experimental` disambiguates when an import shadows a name. Two imports providing the same unqualified directive → `ambiguous reference to directive @experimental`.
- Qualified access is **suffix-only** — the prefix form does not accept a `Module.` scope (`@MyApi.experimental name: ...` on its own line is a syntax error).

### Common built-ins
- `@defaultPath(path: ...)` — provides a default for a `Directory!` field (Dagger)
- `@example(code: String!)` — attaches a runnable example to a declaration, read by doc tooling (declared in the prelude, available everywhere). Idiomatically the code is a language-tagged fenced template so editors highlight it as Dang:
  ````dang
  """
  doubles a number
  """
  @example(```dang
  double(21)
  ```)
  double(n: Int!): Int! { n * 2 }
  ````
- `@ignorePatterns(patterns: [...])` — filtering metadata
- `@js(module: String!, name: String, only: Boolean! = false)` — binds a top-level function to a JavaScript export (below; from `import JS`)
- plus every directive imported from connected schemas

### Query blocks: GraphQL as data
A block whose expected type is a **`GraphQL.Query[t]`** (the builtin import `GraphQL`, see stdlib.md) is a **query block**: it describes a query, it doesn't run it. Its body is one selection, typed as the data it selects; the block's value is a `GraphQL.Query` of that data. Blocks of `GraphQL.query { … }`, and of Live's `query { … }` (`query[r](&q: GraphQL.Query[r]!): Cmd[r]!`), are query blocks; so is any block a parameter of that type takes. It's core, not Live's: overriding or replacing Live leaves query blocks alone.
```dang
fragment Greeting on Query {{ me: primaryUser.{{name}}, info: serverInfo.{{version}} }}

let q = GraphQL.query { Test.{{ ...Greeting, users.{{name}} }} }    # GraphQL.Query[{{me: …, info: …, users: …}}!]!
GraphQL.run(q).users.map { u => u.name }                           # the interpreter sends it

emit query {
  {{ greeting: Test.{{ ...Greeting }}, posts: primaryUser.posts(first: 1, after: cursor).{{posts.{{title}}}} }}
}.map { r => Loaded(r.greeting.me.name, r.greeting.info.version) }.rescuing { e => Failed(e.message) }
emit query { secondaryUser.{{id}} }.andThen { u => query { user(id: u.id).{{name}} }.map { x => Got(x) } }
```
- Body forms: a **selection from an import**, `Test.{{ … }}`, whose fields are the import's root fields and where named fragments `on Query` spread; a **chain** from a root field to a `.{{ }}` selection or a leaf, `user(id: x).{{name}}`; or a **record literal** of those. Everything is **one** GraphQL document and one request (root fields aliased `f0`, `f1`, …).
- **Reuse is a named fragment**: `fragment Greeting on Query {{ … }}` holds root fields; spread it with `...Greeting` in a query block, and name its data's type `Greeting!` (`let greet(g: Greeting!): String! { … }`). There's no other way to splice one query into another (no `selection { }` helper, no `Query` values in a body), and fragments take no parameters: a field's arguments live in the query block.
- Arguments are ordinary expressions, evaluated when the block is, sent as **variables** (`$v0: String!`, …): the document is fixed per block. An argument can't query GraphQL itself (`` an argument is evaluated where the query is made … fetch what it needs in a query of its own first, and pass the data ``).
- Refused at check time, in every backend: computing with the data (`` a query block only describes what to fetch, and .length computes with the data … compute with it in .map ``), statements (`a query block holds one selection, not statements`), an object without a selection (`users is a GraphQL object, not data: select its fields`), a non-root GraphQL value (`held is not a root field of a GraphQL import`), mutations (`a query block only queries: a mutation is described in a mutation block (GraphQL.mutation { ... }), which is sent once`), a field taking arguments left uncalled, two imports in one block, `@expectedType` IDs, field-less fragments, inline fragments on the root.
- A `GraphQL.Query[t]` holds `api` (the import's name), `document`, `variables` (JSON), `request` (the JSON a host sends: `{api, query, variables, operationName}`) and `decode(response: String!): t`, which raises a `GraphQLError` for any error in the response: **one failing field fails the whole query**. `GraphQL.run(q)` sends it from the interpreter (not on the web target); Live's `fetch(q)`/`query { }` make a `graphql.query` command of it, which the host performs (browser → `dang serve`'s proxy, which takes only the documents the app's queries make, query blocks and GraphQL expressions alike; `--server` → from Go), answering with the response; errors, a failed connection's included, go to `rescuing`. `Cmd.andThen` sends the next command once the first answers. Only `fetch`/`send` make a `graphql` command: the runtime refuses one built with `Cmd("graphql", …)` when it is emitted, the same on both hosts, and a host sends the request `fetch`/`send` put in a command whatever its `args` say.
- A `Query` (and a `Mutation`) is **opaque**, on every target: `toString`, `print`, interpolation, `==`/`!=` and `JSON`/`YAML`/`TOML.encode` refuse one, or a list, record or declared type holding one — the text verbs only in a field they show, not a `let` field (`cannot convert GraphQL.Query[String!]! to text: a query is opaque, a request rather than the data it would fetch`; `cannot compare GraphQL.Query[…]! with GraphQL.Query[…]!: …`). Read its members (`document`, `request`) instead; a nullable one may still be tested for null in a script. It is a check of the static type at the call: code generic over its argument (`show[a](x: a): String! { toString(x) }`) and list methods comparing elements (`[q].contains(q)`) still read the request.
- A function returning a query needs its result type written: `pub named(n: String!): GraphQL.Query[{{name: String!}}]! { GraphQL.query { user(name: n).{{name}} } }`.

### Mutation blocks: a mutation as data, sent once
A block whose expected type is a **`GraphQL.Mutation[t]`** is a **mutation block**: a query block for a mutation. It describes one mutation, selected from an import's `Mutation`, and sends nothing; its value is a `GraphQL.Mutation` of the data it selects. Blocks of `GraphQL.mutation { … }`, and of Live's `mutate { … }` (`mutate[r](&m: GraphQL.Mutation[r]!): Cmd[r]!`), are mutation blocks; so is any block a parameter of that type takes.
```dang
# a script
let add = GraphQL.mutation { Mutation.createUser(input: CreateUserInput(name: n, email: e)).{{id, name}} }
GraphQL.send(add).id                                  # the interpreter sends it, once per send call
let gone = GraphQL.mutation { Test.Mutation.deleteUser(id: id) }     # a leaf: GraphQL.Mutation[Boolean!]!

# a live app's update (target = "web"): the host sends each emitted command once
emit send(gone).map { ok => Removed(id) }.rescuing { e => Failed(e.message) }
emit mutate { Mutation.deleteUser(id: id) }.andThen { ok => query { users.{{id}} } }.map { us => Counted(us.length) }
```
- Body forms: a **chain** from a field of the import's `Mutation` (`Mutation.f(…)` or `Test.Mutation.f(…)`) to a `.{{ }}` selection or a leaf; a **selection of the Mutation's fields**, `Test.Mutation.{{ a: createUser(…).{{id}}, deleteUser(id: x) }}`; or a **record literal** of those. One document (`mutation Mutation($v0: …) { f0: … f1: … }`), one request; several root fields run **in order** on the server, and an error in a later one fails the whole response though the earlier ones ran.
- Arguments are variables, evaluated when the block is; an argument can't read GraphQL itself (`an argument is evaluated where the mutation is made, so it can't read GraphQL itself: … and pass the data`): fetch first and chain, `fetch(q).andThen { d => send(Mutation.f(id: d.id)) }`.
- **`GraphQL.Mutation[t]` is not a `GraphQL.Query[t]`**: same members (`api`, `document`, `variables`, `request`, `decode`), different type. A query may be sent again (refetched, polled, cached); a mutation may not, so nothing taking one accepts the other, in either direction: `cannot use GraphQL.Mutation[Boolean!]! as GraphQL.Query[r]!: a mutation is not a query, which may be sent again (refetched, cached): a mutation is sent once, by GraphQL.send or a host`; `cannot use GraphQL.Query[…]! as GraphQL.Mutation[r]!: a query is not a mutation: a query is fetched, by GraphQL.run or a host`. So `fetch(m)`/`query { Mutation.… }`, `send(q)`/`mutate { users.… }`, `GraphQL.run(m)` and `GraphQL.send(q)` are compile errors. No type is both: a helper is written over a `Query` or over a `Mutation`, never either.
- The blocks don't mix: a query's root field in a mutation block (`a mutation block only mutates: users is a query's root field, not a field of the import's Mutation, and is described in a query block (GraphQL.query { ... })`), a mutation in a query block (above). Otherwise it refuses what a query block does, in its own words (`a mutation block holds one selection, not statements`, `addUser is a GraphQL object, not data: select its fields, …`).
- **Sending.** A script: `GraphQL.send(m)`, one request per call (send it twice, it mutates twice). A live app: `send(m)`/`mutate { }` make a `graphql.mutation` command, which the host performs **exactly once per emitted command**: the page performs each command once; `dang serve`'s proxy relays each mutation it is posted, by its exact document like a query's, and never caches one (`--graphql-ttl` is for queries); `--server` sends a command's request once however often its id is posted, dispatches its answer even if the page went away meanwhile, and a client can't answer one itself. No host retries. **Not covered**: a response lost on the way from the import (the command is answered with an error, and the mutation may have run; nothing resends it), and a command emitted twice (a double click is two commands: guard in `update` by ignoring the message while one is pending; a disabled button isn't enough, a second click can come from the view before it). A mutation **statement** (`Mutation.deleteUser(id: x)` on its own line, as a script writes it) is refused on the web target (must use, below); emit it. With `--graphql-ttl`, relaying a mutation drops what the proxy keeps of that import's queries, so a query chained after it reads what it wrote.
- **Must use**, on every target: a `Query`, `Mutation` or Live `Cmd` whose value goes nowhere is a compile error — a statement, the tail of an `if`/`case`/`rescue`/block used as one, a block whose result the callee can only drop (`each`: an unbounded result type nothing else in the signature has), a `let` nothing in its block reads (one that is the block's last form is its value), a `handle` clause's value, a `collect` body's, `send(m)`/`fetch(q)` without `emit`: `this mutation is never sent: its value is dropped here; on the web target a mutation only describes a change: send it, …` (`this query is never fetched`, `this command is never performed: … emit it`; off the web target the advice is `GraphQL.run(...)` for a query, `GraphQL.send(...)` for a mutation). Emit it or return it. Exempt, as shown: every form of a terminal REPL entry; the last form of a session snippet, playground run or literate block; an expression whose type is asked (`:type`, completion). Not caught: a list of them (`ids.map { … }` as a statement).
- Ordinary script mutations (`Mutation.createUser(…).{{id}}` read where it runs) are unchanged.

### The web target: a GraphQL expression is a query (or a mutation)
`target = "web"` at the top level of a module's `dang.toml` makes it a **web-target** module: one whose code may run in a browser, where nothing can wait for a response. There, **a GraphQL expression outside a query block is a query block without the block** (one that starts at `Mutation`, a mutation block: see "Mutations" below): its type is `GraphQL.Query[T]` (T the data it selects), it evaluates to the same `Query` as `GraphQL.query { <expr> }` in both backends, and **nothing is sent**. Using it as data is an ordinary type error where it happens.
```dang
# dang.toml: target = "web"
let q = users.{{name}}                              # GraphQL.Query[[{{name: String!}}!]!]!, nothing sent
emit fetch(q).map { us => Loaded(us) }              # the host sends it; .map has the data
emit fetch(user(id: id).{{name}}).map { u => … }    # id is its variable
emit query { users.{{name}} }.map { … }             # the block written: the same Query
names = users.{{name}}.map { u => u.name }          # ERROR: field "map" not found in GraphQL.Query[…]
                                                    #   hint: on the web target this is a query, not its data: …
```
- **The target is declared, never guessed.** No `target` → GraphQL runs as it reads (scripts, Dagger modules), whatever the module imports or names: a script importing `Live`, or declaring `live`, still reads anywhere. The only target is `"web"` (`unknown target "desktop"` otherwise; `dang check --target script` is the CLI's name for none).
- **A build has one target, its root module's** (the module run, served, built or opened in the editor); **imported modules are checked for it too**, whatever their own `dang.toml` declares. `dang <dir>`, `dang check <dir>` and the editor read it from `dang.toml` (`dang check --target web|script <dir>` checks for another: see **Libraries** below). `dang serve` (both modes) and `dang build --target js|web` always build for the web: a module importing **no** GraphQL needs no `dang.toml` for it; one that does must declare it, or they refuse (`` Test is a GraphQL import in a build for the web target (dang serve, dang build), which …/dang.toml doesn't declare: add `target = "web"` at its top level … ``). `target` written below an `[imports.X]` header is refused (TOML reads it as the import's). **Everything a web `dang.toml` governs is web**: a script in a directory under it, and the REPL started there, can't send a query either; give scripts that read GraphQL a directory with a `dang.toml` of their own.
- **Where the expression ends** (the maximal GraphQL expression): from a root field (bare, or `Test.field`), through every field selected/called after it, to the `.{{ }}` or leaf that ends it. `users.{{name}}` — one query. `user(id: x).manager.{{name}}` — one query. `Test.{{ …Greeting, users.{{name}} }}` — one query. `serverInfo.version` — a `Query[String!]`. `users.{{name}}.length` — the selection is the query, `.length` is selected **on the Query** (error). Arguments are its variables, evaluated where it's written. Inside an explicit query block nothing is wrapped twice.
- **Refused** (same from `dang <dir>`, `dang check`, `dang serve` both modes, `dang build`, the editor):
  - a GraphQL object held — `let u = user(id: x)`, `user(id: x) != null`, `case (search(…))`, passing one to a function, a bare `users`: `on the web target a GraphQL object can't be held: select its fields, user(id: x).{{ ... }}`. Selecting from a handle that isn't a root field (a parameter `u: User!` → `u.name`): `… and u holds one: a query starts at a root field of a GraphQL import and selects its data in the same expression`.
  - list methods on a list of GraphQL objects (`users.map { … }`, `users.length`): `on the web target a list of GraphQL objects can't be held, nor computed with (.map): select its elements' fields, users.{{ ... }}, …`.
  - an argument that queries (`user(id: viewer.id).{{name}}`): `an argument is evaluated where the query is made, so it can't query GraphQL itself: … (see Cmd.andThen)`.
  - what the JS backend lacks: `YAML`/`TOML` `encode`/`decode` and `fromYAML` (their literals and directives are fine; `YAML is unavailable on the web target: compiled to JS, there is no YAML encoding or decoding yet`), an Int literal past 2^53 (`Int literal … is outside the web target's 53-bit Int range: …`), an import held as a value (`let t = Test` → `Test is an import, which on the web target can't be held as a value: select from it where it is used, Test.<name>`).
  - `GraphQL.run` and `GraphQL.send`, however reached (`GraphQL.{{run}}`, an alias of `GraphQL`): `GraphQL.run is unavailable on the web target: … Emit it with Live's fetch (a mutation with Live's send) and compute with the data in .map`; `GraphQL.send is unavailable on the web target: … Emit it with Live's send …`.
  - `@expectedType` IDs, field-less fragments (`... on User`).
- **Mutations**: an expression that starts at an import's `Mutation` (`Mutation.deleteUser(id: x)`, `Test.Mutation.createUser(…).{{id}}`, `Mutation.{{ … }}`) is a **mutation block without the block**: a `GraphQL.Mutation[T]`, the same value as `GraphQL.mutation { <expr> }` in both backends, and nothing is sent. `emit send(Mutation.deleteUser(id: x)).map { ok => … }` has the host send it, once (see "Mutation blocks"). Used as its data it gets the hint `on the web target this is a mutation, not its data: nothing is sent until a host performs it, once, e.g. emit send(...).map { data => ... }` (`field "name" not found in GraphQL.Mutation[…]`, `cannot interpolate GraphQL.Mutation[…]!: it is a mutation, not the text it would answer with`, `cannot compare … with null: it is a mutation, which never is, …`); no hint where a `Query` or a `Mutation` was wanted. Its objects can't be held either (`let u = Mutation.createUser(…)`). Input objects work as in scripts (see "Input types"): `UpdateUserInput(name: n)` or `{{name: n}}` where the input is expected; fields left out aren't sent, and a written `null` is.
- **A query used as data** gets the hint `on the web target this is a query, not its data: nothing is sent until a host fetches it, e.g. emit fetch(...).map { data => ... }` on the ordinary error: selecting a member of the data (`.map`, `.name`), a mismatch (`cannot use GraphQL.Query[String!]! as String!`, `return type mismatch`, `cannot assign`), indexing, operators (`==`, `+`, `>`), a null test (`user(id: x).{{name}} != null` → `cannot compare GraphQL.Query[…]! with null: it is a query, which never is, not the data it would fetch`), and interpolating a GraphQL expression (`cannot interpolate GraphQL.Query[String!]!: it is a query, not the text it would fetch`). No hint where a `Query` was wanted and one of other data given, or on a misspelled `Query` member. `Query` stays opaque: its members are only `api`/`document`/`variables`/`request`/`decode`.
- **The advice depends on the file.** The `GraphQL.run`/`GraphQL.send` refusals, the must-use errors and the as-data hints quoted above name Live's `fetch`/`send` only in a file that imports Live. In one that doesn't (a library, a helper file of the app) they say to return the query or mutation, or pass it on, for the host to send, with an aside on where `fetch`/`send` come from (`… Return the query, or pass it on, for the host to send (a Live app imports Live and emits fetch(...))`; hint `… so return the query or pass it on, and compute with its data where it is fetched (…)`). A script run or checked as a file (`dang <file>`, `dang check <file>`) in a directory below a web app's `dang.toml`, other than one the dang.toml imports by path, is told ``this script is checked for the web target, which ../dang.toml declares, where …: to run it as a script, give it a directory with a dang.toml of its own, or check it as one with `dang check --target script` ``.
- Fragments, the types they name and the data itself are fine anywhere.

**Libraries.** A library a web-target module imports is checked for the web target, all of it, used or not: a library function that reads GraphQL and computes with it is a type error **in the library**, reported with why (`` `Users` (imported at app/main.dang:3) is checked for the web target: field "map" not found in GraphQL.Query[…] ``, at the library's own line). The other way round, a library declaring `target = "web"` imported by a script is checked for the script's build, where its GraphQL runs (`` `Users` (imported at …) declares the web target, but is checked for this build, which isn't for it: … ``). **The library's author checks it alone** with `dang check --target web <dir>` (or `--target script`): the target for that check, whatever its `dang.toml` declares, which is left as it is and isn't asked to declare it; `dang check` runs nothing, so nothing is sent. A library for apps **and** scripts exports queries in **written** query blocks, which mean the same under both targets:
```dang
# users/users.dang (declares no target)
fragment Person on User {{ name }}
pub everyone = GraphQL.query { users.{{ ...Person }} }
pub userQuery(id: ID!): GraphQL.Query[Person]! { GraphQL.query { user(id: id).{{ ...Person }} } }

emit fetch(Users.userQuery(id)).map { u => Loaded(u!.name) }   # a web app
print(GraphQL.run(Users.everyone).map { u => u.name })         # a script
```
The host sends an app's queries with the **app's** imports: its `dang.toml` declares the library's GraphQL import too, under the same name.

Compiled to JS (`dang build --target js`/`web`) every module is built for the web target, so the above is all there is: a query is a command its host sends. Results are data: records, lists, enums, scalars as strings, inline fragments as values `case` matches by type; numbers keep their JSON text, so an Int past 2^53 raises (`integer … is outside the JS backend's 53-bit Int range`). Input objects are built as in scripts (constructor, or a record where the input is expected) and sent in variables: a field left out isn't sent, and one written `null` is (which overrides the field's default). Not yet (compile errors): lazy inline fragments.

### JS bindings: `@js`
A **binding module** is an ordinary native module (`[imports.Dates] path = "./dates"`) that does `import JS` and whose top-level functions carry `@js`. It is the exception to "directives never run code": compiled to JS (`dang build --target js`), a call runs the export instead of the body; the interpreter runs the **body, the fallback** — write one that agrees with the JS.
```dang
import JS

@js(module: "./dates.mjs", name: "format")   # path relative to this .dang file; name defaults to the function's
pub formatDay(day: Int!, &label(n: Int!): String!): String! { label(day) }
```
- The `.mjs` is inlined into the single output file (no bundler): top-level `export function|const|let|var|class x` and `export { a, b as c }` only; `import`, `export default`, re-exports and top-level `await` are compile errors, as are unknown export names. Exports must be synchronous: a Promise result raises `JSError`.
- Top-level functions only: `@js` on a method, static or local function is a type error. Parameter and result types must be checkable data: scalars, enums, lists, maps, records, Dang object types (all the way down), `Decoded` — no type variables, interfaces or unions; a function only as a parameter (a callback). An object type JS returns can't need a private (`let`) field its constructor requires, since JS never sees one.
- **Out (Dang → JS)**, a fresh copy: objects → plain objects of their public fields (null fields left out), enums → their names, lists → arrays, maps → plain objects, a null argument → `undefined`. `dang build --dev` deep-freezes it, so a binding mutating its input throws; production builds (the default) don't.
- **In (JS → Dang)**, checked and decoded by the declared type into fresh values: `null`/`undefined` → null where nullable; Int must be a safe integer; enums from names; maps come back with sorted keys; extra object keys are dropped. A misfit raises `JSError` (`Dates.format returned undefined for String!`), as does anything the JS throws (`name` = the JS error's); a Dang error raised in a callback passes through unchanged. All builds check.
- **Callbacks**: function-typed parameters escape (JS may keep them), so a caller's block must be pure: `` `formatDay` hands `label` to JavaScript, which may keep it, so this block must not write outer state ``. Their arguments are checked and decoded like results.
- `@js(only: true)`: the function exists only in JS. The interpreter refuses, when checking, any code that **reaches** it — from top-level code (and, for a host loading a module, its public functions and its snippets), through calls, blocks, function references and calls through interfaces (to every method that may answer them): `` this reaches `now` through `stamp` → `clock`, but `now` is a @js(only: true) binding ``. Code that could reach it but isn't run type-checks; the body still must (e.g. `raise "JS only"`). A type's field defaults and statics count as run where the type is declared.
