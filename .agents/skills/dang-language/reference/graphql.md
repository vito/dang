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
- **Typing**: the receiver (a list's elements) must *be* the condition, implement it (interface) or be a member of it (union); a schema's types match by name across imports. Narrowing stays explicit: `...UserBits` on a `Node` is an error, write `... on User {{ ...UserBits }}`. Each spread is inferred against its own receiver. The fragment's **name is a type**: the record its body selects, a structural alias (`let f(t: TypeRef!)`, `[TypeRef!]!`, `Lib.TypeRef`), equal to any record of that shape. A fragment of inline fragments has no type name, and spreads only where inline fragments go.
- **Checking order**: a fragment may be declared anywhere: it is checked before whatever may read its record, by name or through a declared type (a function's, an annotated variable's, a Dang type's constructor, members or statics, or what it implements: `implements Slot[Shape!]`), its own condition's body included (`describe(p: PetBits!)`). The exception is a body that reads what is only known with a Dang type's body: a member without an annotation (`pub words = …`), a type nested in it (its constructor, what it implements), or a variable that needs either. Type bodies are checked in the order written, so in that type's body and those above it the fragment's record can be passed on, but reading its fields, spreading the fragment, or using its record as another one is an error (``the fields of fragment F aren't known here, …: it reads `Post.words`, which has no type until the body of Post is checked``). Annotate the member or variable the message names (`words: Int! = …`; annotating only a variable holding a `Post` doesn't help), or declare the type first, the only way for a nested type.
- **Merging**: fields under one output key merge if they're the same field with the same arguments (written the same — positional ones by position, keyword ones by name in any order — and, when they name anything, from the same declaration: the same fragment, or both the selection itself; `f(1)` and `f(x: 1)` don't merge); their nested selections merge too, keys staying in order of first occurrence. Anything else under one key is a compile error (`… alias one of them`) — plain selections included (`{{name, name: id}}`). A spread can't be aliased: alias the field it sits under.
- **Recursion** only through itself, bounded: `depth N` (≥ 1) is how many times the body appears along any path; beyond it the self-spread is nothing, and a field left with an empty selection is dropped (so the innermost level has no `asList`). Errors: a self-spread without `depth`, `depth` on a fragment that doesn't spread itself, a cycle through other fragments (`fragment cycle: A -> B -> A`), a spread of the fragment in one of its own fields' arguments, directly or through others, whatever the depth (select the fields the argument needs instead), an expansion past 5000 fields.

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
- Side effects happen when the call **executes**, which is when its value is **forced** (same laziness rules as queries). An object-returning mutation is re-sent by **every** forced selection off it: `let u = Mutation.createUser(…)` runs nothing, then `u.name` and `u.id` create two users. Select what you need in one `.{{ }}` on the call to run it once: `Mutation.createUser(…).{{ id, name }}`.
- Values reached through a mutation are never checked for null (they stay lazy and never `== null`), and `case` can't match concrete type patterns on a mutation-returned interface/union: the first undecidable pattern raises `cannot match type pattern Post against a Node reached through mutation …`. Discriminate with fragments on the call instead: `Mutation.touchNode(id).{{ ... on Post {{ title }}, ... on User {{ name }} }}`.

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
Mutation.createUser(input: CreateUserInput(name: "Alice", email: "..."))
```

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
- plus every directive imported from connected schemas
