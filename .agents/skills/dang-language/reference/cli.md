# CLI and REPL

The `dang` binary is a single command with six subcommands (`check`, `fmt`, `init`, `migrate`, `build`, `serve`). Running scripts, directory modules, the REPL, and the LSP are all modes of the root command — there is **no** `run` subcommand.

## Synopsis
```
dang [flags] [file|directory]
dang <file.dang>     # run a single script
dang <directory>     # run all .dang files in the dir as one module
dang                 # no path -> interactive REPL (TUI)
dang check <file|directory>
dang fmt [flags] [path...]
dang init [dir]
dang migrate [flags] [path...]
dang build --target js|web [flags] <file|directory>
dang serve [flags] [directory]
```
Accepts at most one positional path argument.

## Install
```sh
go install github.com/vito/dang/v2/cmd/dang@latest    # or: go install ./cmd/dang
```

## Root flags
- `-d, --debug` — debug logging (slog at debug level)
- `--debug-addr <addr>` — serve debug/pprof handlers (e.g. `localhost:6060`)
- `--clear-cache` — clear the GraphQL schema cache and exit (cache under `$XDG_CACHE_HOME/dang/schemas` or `~/.cache/dang/schemas`)
- `--lsp` — run as a Language Server (JSON-RPC over stdio)
- `--lsp-log-file <path>` — LSP log file (defaults to stderr)
- `--cpuprofile <file>` — write a CPU profile
- `--version` — print version
- `-h, --help`

## `dang check`
- `dang check <path>` — type-check a script or a directory module as `dang <path>` would before running it, and run **nothing** (neither its top level nor an imported module's). Its `dang.toml` imports are resolved as the editor resolves them, to read their schemas: an import with a `service` (or `dagger`) command and no `schema` file **starts that command** and introspects it; a `schema` file avoids that. Errors print as `dang <path>` prints them; any error exits 1. Warnings found while checking (a `rescue` that can never fire, …) print too, to stderr, without failing the check; a deprecated builtin's warning comes when the call runs, or from the editor.
- Checks for the target `dang.toml` declares. `--target <web|script>` checks for another (the `dang.toml` is left unchanged): a library's author checks it for the web apps importing it with `dang check --target web <dir>`. `script` names no target (not a `dang.toml` value). Unrelated to `dang build --target js|web`, which picks the output.

## `dang fmt`
- Format Dang source to the canonical style. Args: files/directories (directories scanned for `*.dang`, non-recursively).
- `-w, --write` — write result back to source (default: print to stdout)
- `-l, --list` — list files that would be formatted (or, with `-w`, that were changed)

The formatter: ends every line of a multi-line list with a comma (a newline alone doesn't always separate elements: `1` then `-2` on the next line is `1 - 2`), keeps a block argument's list hugging its braces when written that way (`p {[` … `]}`, elements indented once), keeps comments attached to following/preceding code.

## `dang init` / `dang migrate`
- `dang init [dir]` — create a `dang.toml` declaring the running Dang's version (`dang = "X.Y"`).
- `dang migrate [dir...]` — move projects to a newer Dang version: rewrites their `.dang` files in the new syntax and updates the `dang` key. Dry run unless `-w`. `--to X.Y` (default: running version); `--from X.Y` for source whose version isn't declared. Rewrites syntax only: code the new version is stricter about is left for you to fix.
- `dang migrate <file.dang>` — print one file's migration without writing.

## `dang build` / `dang serve` (web apps, experimental JS backend)
- `dang build --target js <path> [-o out.js]` — compile a module (or script) and its native imports to one JS file; exports go to a global (`--global`, default `Dang`; also `module.exports` under node). `--dev` deep-freezes values handed to `@js` bindings; `--allow-unsupported` compiles what the backend can't to raise when reached.
- A **web app** is a directory module defining `app` (`let app = start(App, init: Load)`), whose checked type must be Web's `Runtime[…]!`, a value, not a function: `serve`, `serve --server` and `build --target web` refuse any other; `build --target js` takes any module. Examples in `demos/web/*`, and the tutorial's in `demos/tutorial/*`.
- `GITHUB_TOKEN="$(gh auth token)" dang serve demos/ghdash` — a read-only dashboard. Checking and loading it need a reachable GraphQL endpoint for introspection. The token stays on the host; set `GITHUB_GRAPHQL_URL` only to a trusted endpoint.
- **The target.** `dang build` and `dang serve` (both modes) always build for the **web target** (graphql.md "The web target"); `dang <dir>`, `dang check` and the editor read the target from `dang.toml` (`target = "web"`; `dang check --target web|script <dir>` checks for another). So a module that imports GraphQL must declare it, or build/serve refuse: `` Test is a GraphQL import in a build for the web target (dang serve, dang build), which …/dang.toml doesn't declare: add `target = "web"` at its top level … ``. A module importing none needs no `dang.toml`. Every command then reports the same errors for the same module.
- **Tasks**: `loadItem`, `saveItem`, `focus`, `hostCommand`, HTTP and Web GraphQL requests are `Task[a]!`. Map successes with `.map` and sequence tasks with `.andThen` before emitting a command: `emit task.attempt(onSuccess: Loaded, onError: Failed)` or `emit task.result { r => Received(id, r) }` (`Result[a]!` is `Ok[a]` with `value` or `Err` with `error: Error!`). Failures in a message builder or a later `Cmd.map` are application errors, not task failures. `emit focus("#search").discard` runs the task without dispatching any message; errors go to the console. `after`, `now` and `hostNotify` are commands already.
- **Message order** (both modes; docs: web-apps "The order things happen in"): one message at a time. All of an update's commands are performed, in order, before the next message; immediate answers (`loadItem`, `now`) are then dispatched in order. Queries and timers hold nothing up: later events are handled and shown while a request is in flight, and its answer goes to the component as it is on arrival. An import is sent a request once, never retried: a lost or late (2 min) response answers with an error (`attempt`). With `--server`, a page has at most four requests (queries and mutations) out at once, and posts again what a cut connection left without a reply (the server handles each post once); events waiting in the page are lost only if it is closed or reloaded, or its session is gone. An error handling a message drops it, leaving the component as it was.
- **GraphQL in imported modules**: the host sends a module's query blocks with the *app's* `dang.toml` endpoint for that import name, so the app must declare each GraphQL import its modules have query or mutation blocks for, called or not (`Users queries Test, which app/dang.toml doesn't declare: add [imports.Test] with the endpoint to use`, at load, both modes). Two modules using one name share the app's endpoint. Only the host sends GraphQL: on the web target a GraphQL expression is a `Query` or a `Mutation`, and `GraphQL.run` and `GraphQL.send` are compile errors, a module's included, in both modes.
- `dang serve [dir]` — serve a web app (default `localhost:8080`, `--addr`). Default: compiled to JS (production build; `--dev` for a dev one), the page loading `app.js` + `client.js` + `style.css` (the app's own `style.css`, else a default); GraphQL queries and mutations (every GraphQL expression is one or the other on the web target, see graphql.md "The web target") go through the server's proxy at `POST /graphql/<Import>`, which adds `dang.toml`'s endpoint/credentials and takes only the documents the app's queries and mutations make (`--graphql-ttl` caches queries' responses, never a mutation's: each mutation command is sent once, see graphql.md "Mutation blocks"). `--server`: each visitor's runtime runs on the server instead (sessions expire after an hour idle, at most 1000 kept).
- `dang build --target web <dir> -o <outdir>` — the same page as a static site (`index.html`, `app.js`, `client.js`, `style.css`), no server needed; refuses apps that can reach a query or a mutation, a library's included (they need `dang serve`'s proxy); an import nothing queries is fine.
- **A library's own JavaScript** (experimental; docs: web-apps "JavaScript of a library's own"; example `demos/layout` + `demos/web/measure`): `measure(selector: String!): Task[Bounds!]! { hostCommand("./layout.mjs", "measure", {{selector}}) { r => r :: Bounds! } }` beside `layout.mjs`; apps just import the library and `emit Layout.measure("#box").attempt(onSuccess: Measured, onError: Failed)`. `hostNotify(module, name, args)` for an export with no answer. `module`/`name` must be string literals and the functions only called, never held; the file must be in the `.dang` file's directory or below, self-contained ESM (no `import`, default export or top-level `await`). `args` and answers are data only; throws, rejections and non-data answers are a `HostError`. `rendered: false` skips waiting for the view. Every such module goes in `commands.js`, loaded between `app.js` and `client.js`; `build --target js` and `web.LoadApp` (the docs playground) refuse apps with any. It runs with the page's full authority, `--server` too. Test with `runtime.sent`, `runtime.answer(id, hostReply(…))` and `hostFailure(…)`.
- **Addresses, focus and measurements in a web app** (experimental; docs: web-apps "Addresses" and "Focus, keys and measurements"): links and GET forms stay native. `demos/page` (example `demos/web/logbook`): `Page.here` from `init` reads query, fragment and `returning`; `Page.reveal` goes to a late fragment; reserve tall space for late data in the first view, while `here.returning ?? true`, and keep it on error, so Back returns to its position. `demos/history` (example `demos/web/steps`), only for addresses that load no page: `History.begin` from the first message, `History.follow(address) { a => Moved(a) }` in the view (an element that hears every Back/Forward while it is there), `History.push/replace("?step=2")` (same path only, else `AddressError`; scrolls nowhere); show the answered address, but count from the last one asked for, since with `--server` a second click comes before the answer; in-page Back loses its scroll position if the view was shorter. State a control changes that should survive reload/Back goes in the address (`logbook`'s sort menu: `History.replace`). Never re-emit a one-shot command as a listener. `demos/layout`: `measure`, `viewport`, `bringIntoView`, `focusOn`, `focusLeaves`, all after the view; a missing target is a `NotFoundError`, one that can't take the focus a `NotFocusableError`; number requests and ignore stale answers. A key in an `onKeydown` map always loses its default, whatever modifiers or IME composition: no Tab, no letters, no Enter around a text field.
- **JSON over HTTP from a web app** (experimental; docs: web-apps "Requests of the page's origin"; library `demos/http`, example `demos/web/sightings`): `HTTP.get("/api/x", query: ["tag": ["a", "b"]])` and `HTTP.post("/api/x", bodyJson: JSON.encode({{key, name}}))` (text, sent as written; encode a record of named fields, never an app object: `JSON.encode` includes `let` fields and drops functions) are `Task[Response!]!` (`status`, `statusText`, `body` text; any status answers), sent by the page to its own origin, also with `--server`. No whole response is a `HostError` for `attempt`, named `NetworkError`, `TimeoutError` (`timeoutMs`, 30 s), `RedirectError` or `RequestError` (nothing sent, nor will be). A page has at most four on their way, three of them GETs; one more is a `RequestError` at once ("busy"), never queued, so show it with a way to try again. For an id in a path, `URL("/api/items").appendPath([id]).escapedPath`, but refuse `""` first (it gives `/api/items/`). Large ids must be JSON strings, `String!`: compiled to JS, an `Int!` past 2^53 drops the message past `attempt`. Check `status` before `JSON.decode(res.body)`; number reads and take the last one's answer only; never put a write and the read after it in one chain; any error after a write but a `RequestError` means unknown, not failed. A browser may send a POST twice by itself: send a `UUID.v4` key and dedupe in the service.
- Host code: `pkg/web` (Go); its tests drive the demo apps.
- **The JS backend's contract** (docs: web-apps "The JS backend's contract"): compiled to JS, a program gives the interpreter's answer or fails loudly — refused at build time, or stopped by an error naming the JS backend, which no `rescue` catches (refused: a `case`/`rescue` pattern JS can't tell from others that may reach it — `Int!` beside `Float!`, two of `String!`/`ID!`/a custom scalar, one instance of a generic type such as `Box[Cat!]!` beside `Box[Animal!]!` — YAML/TOML, `GraphQL.run`/`send`, a GraphQL import in a block or type body, reading a type body's scalar or imported name off a value of the type (an enum, interface or union is fine, and so are an imported type's statics, `Report.LibPoint.origin`, which raise in both until something has imported the module: making a `Report`, or an import at the top level of any of the program's files, which loads it before the program's own code runs), assigning through an import, a member named `__proto__`; stopped: an Int past 2^53, recursion deeper than the JS engine's stack, encoding a type's statics that hold themselves through an ordinary object — `self { let boxed = Box(self) }` — where the interpreter's error may name either; through lists, maps and records alone it is that error, which `rescue` takes — displaying a whole number typed as Int or Float). Another answer without failing is a bug: `TestJSConformance` fails on it, and on any `tests/test_*.dang` or `tests/test_*` directory module missing from `tests/js_conformance.txt` (regenerate with `hack/js-conformance`). GraphQL responses that break the schema decode alike (`tests/web/decoders`): an unselected union member reaches `else`, an unknown enum value is kept, a null in a non-null field raises naming its path.

## REPL
Started by running `dang` with no path. Imports configured in `dang.toml` are loaded.

Commands (prefix `:`):
- `:help` — list commands
- `:exit` / `:quit` — leave (also Ctrl+D)
- `:doc` — interactive API/schema browser
- `:env` — show environment bindings
- `:type <expr>` — show the inferred type of an expression; bounded type variables show their bounds (`[].sum` → `[a: Numeric] a!`), and selecting a method with bounded type variables, or one only some instances of its type have, adds its signature (`[1].sort` → `Method: List[a: Ordered!].sort(descending: Boolean = false): [a]!`)
- `:find` / `:search <pattern>` — find functions/types by pattern
- `:reset` — rebuild the environment from imports
- `:clear` — clear the screen
- `:debug` — toggle debug mode
- `:version` — show version + configured imports
- `:history` — show recent input history

Input keys: Tab completion, Up/Down history, Alt+Enter (or Shift+Enter under a Kitty-protocol terminal) for multiline, Ctrl+L to clear.

## Exit codes
- `0` — success
- `1` — any error (runtime, assertion failure, type/parse error, or CLI usage error); no distinct code per failure kind

## Editor integration
- Dang ships a language server: run `dang --lsp` and point your editor's LSP client at the `dang` binary with that flag (autocomplete, type-on-hover, diagnostics). Types show the bounds of their type variables (`largest: [a: Ordered](x: a!, y: a!): a!`), and hover on a method only some instances of its type have adds which (`// List[a: Numeric!].sum: a`). Hover on a closure also shows what it writes outside itself and which block params it calls (`// Effects: writes n; calls block`), which decide where it may be stored (objects.md "Compile-time rules").
- Ready-made editor configs ship for Neovim, VS Code, and Zed (see `editors/` in the Dang repo).
