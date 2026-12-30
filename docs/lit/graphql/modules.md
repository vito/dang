\use-plugin{dang}
\literate-fences

# Modules and imports {#modules}

> Meta: three audiences, in this order so each can stop reading early — single-file users (next section), directory-module users, then people wiring up `dang.toml`. `import`/shadowing/cycles follow.

> The examples on this page are live: they share one Dang environment, so
> later snippets use earlier definitions. Each result is computed and baked
> in by the docs build — edit a snippet and hit Run ▶ to replay the page in
> your browser. Blocks that show an error are *supposed* to fail: the build
> verifies the failure the same way it verifies the results.

## A single file is a module

- top-level declarations are the module's surface
- public (the default) is exported, `let` is private (see [#fields])
- declarations are hoisted, so forward references work; top-level code still runs in source order, each `let` where it is written (see [#fields-functions])

```dang
greeting: String! { `${salutation}, ${audience}!` }   # exported
let salutation = "Hello"                              # private to the module
let audience = "world"

greeting
```

## A directory is also a module

- all `.dang` files in a directory are one module
- file boundaries are invisible to type resolution
- declarations are visible across files whatever their order; top-level code runs file by file, in name order, each in source order

```
mymod/
  main.dang
  types.dang
  utils.dang
```

- a type defined in `types.dang` can be constructed from `utils.dang` or `main.dang`, or extended there (see [#extend-type]), with no import

## `dang.toml` {#dang.toml}

`dang.toml` is discovered by walking up from the working directory (stopping at
a `.git` boundary).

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
```

The `endpoint`, `authorization`, and `headers` values support `${VAR}`
environment expansion, and `${VAR:-default}` for a value used when `VAR` is
unset or empty (`endpoint = "${GITHUB_GRAPHQL_URL:-https://api.github.com/graphql}"`);
`$(...)` command substitution is not supported.

- `target = "web"` — the module is built for the web: its GraphQL describes queries and mutations, which a host sends, instead of running where it is read (see [#web-target]). Left out, GraphQL runs as it reads, as in a script or a Dagger module. It is the target of every build the module is the root of, and the modules it imports are checked for it too; `dang check --target web|script <dir>` checks the module for another, without running it (see [#cli])
- `dang = "X.Y"` — the Dang version the project's source is written for (its release's major.minor). A leading `v` and a patch are accepted (`"v2.1.4"` means `"2.1"`: patch releases don't change the language). Newer Dang releases keep parsing older versions' syntax, so a project keeps working until you move it forward with `dang migrate` (see [#cli]). A version newer than the running Dang is an error asking you to upgrade. Left out, the project follows the running Dang's version, like source no `dang.toml` governs, and moves with each release; declare it (`dang init` writes it for you) to keep a version.
- one `[imports.<Name>]` per imported source; `<Name>` is the qualifier (`MyApi.User`)
- must specify at least one of `dagger`, `schema`, `endpoint`, or `service` — or `path`, to import a native Dang module instead of a GraphQL source (see [#dang-imports])
- `schema = "..."` — path to a local `.graphqls` SDL file (relative to `dang.toml`); used for type-checking and the LSP
- `endpoint = "..."` — GraphQL HTTP URL for runtime queries; if set without `schema`, the schema is introspected (and cached) from it
- `service = [...]` — command that starts a GraphQL server, printing its endpoint URL as the first stdout line; started lazily, killed on exit
- `dagger = "X.Y.Z"` — connect to a Dagger Engine session, written against that Dagger version's API: like a Dagger module's `engineVersion` (copy it verbatim; a prerelease such as `v1.0.0-beta.21` is kept and gets that prerelease's API; build metadata such as `+abc` is dropped), written like `dang = "..."` (`v` and patch optional). `service` defaults to `["dagger", "session"]`; Dang appends `--version vX.Y.Z` (e.g. `--version v1.0.0-beta.21`) to it, so newer engines keep serving that API, and introspects a Dagger module's schema at it. An engine of an older release than the version (e.g. a `v1.0.0` engine for `v1.0.1`) is an error asking you to upgrade Dagger; as in Dagger, a later prerelease of the engine's own release, or that release itself (e.g. `v1.0.0` on a `v1.0.0-beta.22` engine), is not, and gets the engine's newest API; a version older than the engine still supports (`v0.19.0` as of Dagger 0.19) fails to start the session. Can't be combined with `endpoint`. In a Dagger module, keep it equal to the module's `engineVersion`: Dagger runs the module's functions at that version. `dagger = true` (the older form) connects without a version, so the API follows the `dagger` CLI and a module's schema its `engineVersion`; it's the form to use with `endpoint`
- `authorization = "..."` — value for the `Authorization` header
- `[imports.<Name>.headers]` — extra HTTP headers (table of key = value)
- `authorization` / `endpoint` / `headers` values support `${ENV_VAR}` expansion, and `${ENV_VAR:-default}` (note: the old `DANG_GRAPHQL_*` env-var config was dropped)
- runtime queries are GraphQL interop; see [#interop]

## Importing another Dang module {#dang-imports}

An import can point at **another Dang module** on disk instead of a GraphQL
source. Its public surface becomes available under the qualifier, exactly like a
GraphQL import.

```toml
[imports.Helpers]
path = "./lib/helpers"
```

- `path = "..."` — a directory of `.dang` files (relative to `dang.toml`), compiled as a module
- mutually exclusive with the GraphQL source kinds: `'path' cannot be combined with 'dagger', 'schema', 'endpoint', or 'service'`
- the module's public (non-`let`) declarations are its API; `let` declarations stay private **across the import boundary** — the same public/`let` rule as [#fields], now enforced between modules
- `import Helpers` then exposes `Helpers.Greeting` (qualified) and `Greeting` (unqualified), like any import
- the namespace holds only the module's own declarations: Dang's builtins and prelude, which the module's code uses as usual, aren't reachable through it (`Helpers.toString` or `Helpers.Path` is an error)
- transitive `path` imports work (an imported module resolves its own `dang.toml` from its directory); import cycles are reported: `import cycle detected: a -> b -> a`

### Module identity

- a module directory is **one instance per build**, however many modules import it: in a diamond, where your program and a library it imports both import `View`, both get the same `View`, so a `View.Node` from the library is a `View.Node` to you
- its top-level code runs once, and its top-level state is shared — safely, since nothing outside can change it: its functions can't write its top-level bindings, and writing through an import (`View.count = 1`) changes only the writer's own view of the namespace
- each module still resolves its **own** `dang.toml`: an import name means what the importing module's `dang.toml` says, and only what resolves to the same directory is shared
- a schema imported under the same name and with the same content (the same `.graphqls`, or the same API introspected from the same version) is likewise one set of types per build: a library's `Test.User` is yours. Each import's values keep talking to the endpoint that import configured, so an object one import made, passed to another import's query, is sent to that import's endpoint, which may not know its ID. Schemas that differ at all are different types, said so when they meet: `the two User types come from different schemas imported as Test`
- two **different** modules declaring a type of one name declare two types, which don't unify even when structurally identical: `the "Widget" value here is a different type from the "Widget" expected: they are declared by different modules; share behavior through an interface instead`

## Standard modules {#std-modules}

Some Dang modules ship inside the `dang` binary. Import one by name, with no
`dang.toml` entry, from a project or a single-file script alike:

```dang-static
import HTML

print(p("Hello", class: "greeting").render)   # <p class="greeting">Hello</p>
```

- `HTML` — typed HTML: `View[m]` (any markup), `Element[m]`, one function per tag (`div`, `a`, `input`, …) taking its attributes as parameters, and its event handlers, passed by name (`onClick: Increment`, `onInput: { v => Draft(v) }` or `onInput: Draft`, …), sending messages of type `m`; a tag's last block parameter may go after the call: its children, or an input's or textarea's `onInput` (`input(value: d) { v => Draft(v) }`); `key:` tells an item of a list that changes from its siblings (see [#web-keys])
- `Web` — components over `HTML` (`Component[m]`, `Runtime[m]`, `start`, `embedView`), the commands they emit for their host (`Cmd[m]`: `loadItem`/`saveItem`, `focus`, `now`/`after`, `query`/`fetch`, `mutate`/`send`, chained with `andThen`; `hostCommand`/`hostNotify` for a library's own JavaScript, see [#web-host-commands]), fetching GraphQL queries as data (`fetch(q)`, `query { viewer.{{login}} }`, see [#query-blocks]) and sending mutations as data, once each (`send(m)`, `mutate { … }`, see [#web-mutations]); see [#web-apps]. Importing it doesn't make a program a web app: its `dang.toml` declaring `target = "web"` does (see [#web-target])
- `JS` — JavaScript interop for `dang build --target js`: the `@js` directive binding a function to a JavaScript export, and `JSError`, what a binding's JavaScript raises; without `import JS`, `@js` isn't declared, and a module's own `directive @js` is plain metadata
- a std module is loaded only when imported: a program that imports none pays nothing for them
- like a `path` module, a std module is **one instance per build**, shared by every module that imports it: `Web` imports `HTML` too, so the `View` your component returns is the `View` `Web` renders
- an `[imports.<Name>]` entry of the same name in `dang.toml` (or an import an embedder supplies) overrides the std module for the modules it governs; std modules keep importing each other, so overriding `HTML` while importing `Web` gives two different `HTML`s
- std modules are written in the running Dang's version, whatever version your project declares

## `import` declarations

An `import` names one of the `[imports.<Name>]` entries, or else a standard
module (see [#std-modules]). These docs come with
one called `Demo`, a small GraphQL schema served in-process (see
[#interop]); each request it receives is printed as `→ query …`:

```dang
import Demo
```

An import exposes both *qualified* (`Demo.User`) and *unqualified* (`User`)
names. That covers types, root `Query`/`Mutation` functions, interfaces,
unions, enums, scalars, and directives (see [#interop]):

```dang
[Demo.primaryUser.name, primaryUser.name]
```

Enum *values* become unqualified too, when no other enum, of this import or
another, has a value of the same name (even one whose own name is shadowed),
the enum's own name isn't another import's type too, and the import has no
other value of that name, in whatever order the imports come; and wherever
their enum is expected regardless (see [#enums-scalars]):

```dang
[status == ACTIVE, Demo.Status.ACTIVE == Status.ACTIVE]
```

- imported directives are usable unqualified: `@customDirective(...)` (see [#directives])
- the import's namespace holds only what the schema defines, plus GraphQL's built-in scalars (`Demo.String`, `Demo.Int`, …); Dang's own builtins and types aren't in it, so `Demo.print` or `Demo.Path` is an error unless the schema defines that name

## Builtin imports

Every module also gets Dang's builtin imports — `JSON`, `YAML`, `TOML`,
`Random` and `UUID` — as imports it doesn't write (see [#json-yaml] and
[#stdlib]). They are reached qualified only:

```dang
{{encoded: JSON.encode([1, 2]), uuidLength: UUID.v4.length}}
```

- there is no bare `encode`, `decode` or `int`: always `JSON.decode(…)`, `Random.int(…)`
- a declaration of the same name in the module shadows one: a `type JSON { … }` or `scalar JSON` both as a type and as a value, a `let Random = …` as a value only (`Random!` as a type, `@JSON.field` directives, and a type's statics such as `JSON.encode`, still reach the builtin)
- an import of the same name replaces one: with `[imports.YAML]` in `dang.toml`, a file that writes `import YAML` (or gets it as an auto-import) sees that import as `YAML`, and other files still see the builtin
- an unqualified name from an explicit import never overrides one: a schema's `scalar JSON` (Dagger has one) is reached as `Dagger.JSON`, and `JSON` stays Dang's, as a type (the `JSON` scalar) and as a value (`JSON.encode`)
- like every import of a module, they aren't part of what it exports: `Demo.YAML`, or `Helpers.YAML` from a native module, is an error unless that schema or module defines a `YAML`

## Shadowing

A local declaration shadows an imported name of the same spelling, and the
qualified name still reaches the import:

```dang
type User {
  name: String!
  origin: String! = "local"
}

let remote: Demo.User! = Demo.primaryUser

[User("Ada").origin, remote.name]
```

The two `User`s are different types, so a Demo user doesn't fit the local
one. Types match by name, not shape: even a local `User` with exactly
Demo's fields would be rejected.

```dang-failure
let mine: User! = primaryUser
```

- a local declaration also *resolves* an otherwise-ambiguous unqualified name (local wins)
- without a local shadow, an unqualified name provided by two imports is an error: `ambiguous reference to "Status": provided by imports [Other Test]`
- that goes for a type name in an annotation too, whatever kind of import provides it (a schema, a Dang module): with two imports declaring `User`, `let f(u: User!)` is `ambiguous reference to "User": provided by imports [Demo Users]; qualify it: Demo.User or Users.User`, never the first import's `User`, so the imports' order (which `dang fmt` sorts) doesn't decide what a type means
- likewise an enum value two enums provide, where no enum is expected: `ambiguous reference to "ACTIVE": provided by enums [Other.Status Test.Status]`
- same for unqualified `Mutation` and directives (`ambiguous reference to directive @experimental`)

In an annotation, qualify the type to choose an import (`Alpha.Shape!`).
An `implements` clause or union member takes an unqualified name instead:
`implements Shape`, not `implements Alpha.Shape`, and `union Parcel = Box`,
not `union Parcel = Alpha.Box`. If two imports provide the name, move the
declaration to a sibling file that imports only the intended provider.
Files in a directory module share declarations, not imports.

This resolves the name in the declaration. Assignment has a separate
limitation in directory mode: if `Alpha` exports `type Box {}`, Dang accepts
`union Parcel = Box` in the file importing only `Alpha`, but currently
rejects assigning an imported object to the union in any file of the
directory, including that one: `let parcel: Parcel! = Box` fails there with
`cannot use Box! as Parcel!`, as does `Alpha.Box` in the file importing both
modules. The same file run alone as a script (`dang a.dang`) accepts it.

A qualifier that names a type whose body imports both providers names that
type, not a provider: with `type Outer { import Alpha; import Beta }`,
`Outer.Box` is ambiguous as a type and as a value. Name the provider through
it instead, `Outer.Alpha.Box`.

## Ordering and cycles

- forward references across files work
- circular *types* (interface-implementing-interface, mutually-referencing types across files) are fine

Direct circular *variable initializers* are caught statically:

```dang-failure
left: Int! = right
right: Int! = left
```

Cycles hidden behind an auto-called function or constructor default are
caught at runtime, when the variable is first read. Run as a script, this
reports `initialization cycle while evaluating variable "seed"`:

```dang-static
seed: Int! = grow
grow: Int! { seed * 2 }
```

## What a module exports

- every public (non-`let`) field, type, interface, union, enum, scalar, directive
- nothing `let`

> Meta: `dang.toml` discovery walks up from the file's directory to the nearest `.git` boundary; the `dang` CLI runs the resolved module (see [#cli]).
