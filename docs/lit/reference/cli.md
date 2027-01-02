\use-plugin{dang}

# CLI reference {#cli}

> Meta: enumerated from `cmd/dang/` (root `main.go`, `repl_commands.go`). The binary is a single Cobra command (`dang`) with six subcommands (`check`, `fmt`, `init`, `migrate`, `build`, `serve`); running scripts, directory modules, the REPL, and LSP are all modes of the root command — there is no `run` subcommand.

## Synopsis

```
dang [flags] [file|directory]
dang <file.dang>     # run a single script
dang <directory>     # run a directory as a module
dang                 # no path -> interactive REPL
dang check <file|directory>
dang fmt [flags] [path...]
dang init [dir]
dang migrate [flags] [path...]
dang build --target js|web [flags] <file|directory>
dang serve [flags] [directory]
```

## Root command

- `dang <file.dang>` — run a single `.dang` script (`RunFile`)
- `dang <directory>` — run all `.dang` files in the directory as one module (`RunDir`). See [#modules].
- `dang` (no args) — start the interactive REPL (TUI)
- accepts at most one positional path argument

### Root flags

- `-d, --debug` — enable debug logging (slog at debug level)
- `--debug-addr <addr>` — serve debug/pprof handlers on this address (e.g. `localhost:6060`)
- `--clear-cache` — clear the GraphQL schema cache and exit. Cache lives under `$XDG_CACHE_HOME/dang/schemas` (or `~/.cache/dang/schemas`).
- `--lsp` — run as a Language Server (JSON-RPC over stdio)
- `--lsp-log-file <path>` — LSP log file (defaults to stderr)
- `--cpuprofile <file>` — write a CPU profile to file
- `--version` — print version (`v0.1.0`, commit `dev`) — provided by the `fang` wrapper
- `-h, --help`

## `dang check`

- type-check a script, or a directory as one module, the way `dang <path>` checks it before running it, and run nothing: neither its top level nor an imported module's
- its `dang.toml` imports are resolved as the editor resolves them, to read their schemas: an import with a `service` (or `dagger`) command and no `schema` file starts that command and introspects it. Give the import a `schema` file to check without starting anything
- errors are printed as `dang <path>` prints them, and any error exits `1`. Warnings found while checking (a `rescue` that can never fire, for one) are printed too, to stderr, and don't fail the check; a deprecated builtin's warning comes when the call runs, or from the editor
- the module is checked for the target its `dang.toml` declares (see [#web-target])
- flags:
  - `--target <web|script>` — check for this target instead, leaving the `dang.toml` as it is and asking no module to declare it: e.g. a library's author checking it for the web apps that import it (see [#query-library]). `script` names no target, what a module whose `dang.toml` declares none is checked for (it isn't a `dang.toml` value). Not to be confused with `dang build --target`, which picks what to write and always builds for the web

## `dang fmt`

- format Dang source according to the canonical style. See [#syntax].
- args: one or more files/directories (directories are scanned for `*.dang`, non-recursively)
- flags:
  - `-w, --write` — write the result back to the source file (default: print to stdout)
  - `-l, --list` — list files that would be formatted (or, with `-w`, that were changed)

## `dang init`

- make a directory (default: `.`) a project whose `dang.toml` declares its Dang version (`dang = "X.Y"`; see [#dang.toml])
- with no `dang.toml`, creates one declaring the running Dang's version; a `dang.toml` without the key gets that version too, which is the one it already means: nothing changes meaning, and later Dang releases leave it pinned there
- refuses a directory that is already part of a project further up

## `dang migrate`

- move every project under the given directories (default: `.`) to a newer Dang version: each `.dang` file a `dang.toml` governs is rewritten in the new version's syntax, and the `dang.toml`'s `dang` key is updated with it
- given a file, prints what migrating it makes of it, writing nothing; `-w` refuses a file, since migrating it alone would leave the rest of its project read in the new version without having been rewritten for it
- only reports what it would change unless `-w` is given; files spelled the same in both versions are left untouched
- it rewrites syntax only: code a newer version rejects for other reasons (e.g. a stricter type check) is left for you to fix
- refuses a file whose meaning would change, e.g. old syntax inside a `#nofmt` region, which must be migrated by hand
- flags:
  - `-w, --write` — write the migrated files and `dang.toml`
  - `--to <X.Y>` — version to migrate to (default: the running Dang's version)
  - `--from <X.Y>` — version of source whose version no `dang.toml` declares: source no `dang.toml` governs (e.g. a Dagger module pinned by its engine version), or a project from an older Dang whose `dang.toml` predates the `dang` key; migrating records the new version, creating a `dang.toml` if there is none. It applies to all such source under the given directories, nested projects without a `dang` key included; projects whose `dang.toml` declares a version migrate from it. Without it, `migrate` lists the projects that declare no version, read as the running Dang's
  - `--skip-unparseable` — leave files that don't parse in their version as they are (otherwise `-w` refuses to write)

## `dang build`

- compile a type-checked module (a directory, or a single script) and the native Dang modules it imports to JavaScript (experimental)
- `--target js` (default) writes one JS file assigning the module's public declarations to a global (also `module.exports` under node)
- `--target web` (experimental, like the whole web target; it prints a notice saying so) writes a web app as a static site, in the directory `-o` names: `index.html`, `app.js`, `client.js`, `style.css`, and `commands.js` if a library it imports ships JavaScript of its own (see [#web-host-commands]; `--target js` refuses such a module). An app sending GraphQL, itself or through a module it imports, is refused (it needs `dang serve`). See [#web-apps].
- either way the module is built for the web target, where a GraphQL expression describes a query rather than running one (see [#web-target]). A module importing GraphQL must declare `target = "web"` in its `dang.toml`, so that `dang <dir>` and the editor check it the same way; one importing none needs nothing
- flags:
  - `--target <js|web>` — what to write (default `js`)
  - `-o, --output <path>` — output file (default stdout); with `--target web`, the site's directory (required)
  - `--global <name>` — global the exports are assigned to (default `Dang`; `web` needs `Dang`)
  - `--dev` — development build: deep-freeze the values passed to `@js` bindings
  - `--allow-unsupported` — emit code raising at runtime for constructs the backend can't compile, instead of failing

## `dang serve`

- serve the web app in a directory (default: `.`), a module defining `app`, a `Runtime` of the Web module, over HTTP. See [#web-apps].
- experimental, like the whole web target: it prints a notice saying so, as do `dang build --target web` and `dang <path>` or `dang check` on a module whose `dang.toml` declares `target = "web"`
- by default the app is compiled to JS and runs in the browser, its GraphQL queries proxied by the server with the credentials `dang.toml` configures
- the app's `dang.toml` must configure an endpoint for every GraphQL import its code queries, or that a module it imports does: one missing is an error before anything is served
- in either mode the app is built for the web target (see [#web-target]); an app importing GraphQL must declare `target = "web"` in its `dang.toml`
- flags:
  - `--addr <host:port>` — address to listen on (default `localhost:8080`)
  - `--server` — run each visitor's runtime on the server instead
  - `--dev` — development build: deep-freeze the values passed to `@js` bindings, and log every event
  - `--graphql-ttl <duration>` — how long the GraphQL proxy keeps a query's response for every page asking the same (default: none); a mutation's is never kept
- stops on SIGINT/SIGTERM, letting requests in flight finish

## REPL

Started by running `dang` with no path. Banner:

```
Welcome to Dang REPL v0.1.0
Imports: GitHub, Dagger

Type :help for commands, Tab for completion, Alt+Enter for multiline, Ctrl+D to exit
```

The `Imports:` line appears only when `dang.toml` configures imports.

REPL commands (prefix `:`):

- `:help` — list commands
- `:exit` / `:quit` — leave the REPL (also Ctrl+D)
- `:doc` — interactive API/schema browser. See [#interop].
- `:env` — show environment bindings
- `:type <expr>` — show the inferred type of an expression. A bounded type variable shows its bound, as a type parameter list does (`:type [].sum` is `[a: Numeric] a!`), and selecting a method that is bounded, or that only some instances of its type have, also shows the method's own signature (`:type [1].sort` adds `Method: List[a: Ordered!].sort(descending: Boolean = false): [a]!`)
- `:find` / `:search <pattern>` — find functions/types by pattern
- `:reset` — rebuild the environment from imports
- `:clear` — clear the screen
- `:debug` — toggle debug mode
- `:version` — show version + configured imports
- `:history` — show recent input history

Input keys: Tab completion, Up/Down history, Alt+Enter (or Shift+Enter under a Kitty-protocol terminal) for multiline, Ctrl+L to clear.

## Configuration

- `dang.toml`'s top-level `dang = "X.Y"` key declares the Dang version the project is written for; see [#dang.toml].
- GraphQL connections are configured per-import in `dang.toml` under `[imports.<Name>]`. Keys: `dagger`, `schema` (local `.graphqls` SDL path), `endpoint`, `service` (command that prints its endpoint/session JSON), `authorization`, `headers`. A `path` key instead imports a native Dang module (a local directory of `.dang` files); see [#dang-imports].
- `endpoint`, `authorization`, and `headers` values support `${VAR}` environment expansion, and `${VAR:-default}` for a default when `VAR` is unset or empty. `$(...)` command substitution is **not** supported (use an env var instead). See [#getting-started] and [#interop].
- config is discovered by walking up from the working directory, stopping at a `.git` boundary.

## Exit codes

- `0` — success
- `1` — any error (runtime error, assertion failure, type/parse error, or a CLI usage error); there is no distinct exit code per failure kind

## Editor integration

- LSP via `dang --lsp` (handler in `pkg/lsp`) — point your editor's LSP client at the `dang` binary with that flag
- hover shows a symbol's type, with the bounds of its type variables (`largest: [a: Ordered](x: a!, y: a!): a!`); on a method only some instances of its type have (see [#conditional-members]), it adds which ones (`// List[a: Numeric!].sum: a`); on a closure it also lists the effects that limit where it can go — what it writes outside itself and which block parameters it calls, e.g. `// Effects: writes n; calls block` (see [#impure-closures])
- editor configs under `editors/` (`nvim`, `vscode`, `zed`)
