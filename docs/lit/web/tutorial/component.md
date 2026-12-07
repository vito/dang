\use-plugin{dang}

# A component {#web-app-component}

\dang-app-file{../../../../demos/tutorial/1-component/main.dang}

Type a name and add it. Try greeting each one, `li("Hello, ${n}!")`.

The app is a *component*, from the standard module `Web`: its fields are
its state, `update` makes the next state from each message, and `view`
renders the state with `HTML`'s elements, one function per tag (see
[#std-modules]).

- The messages are types, joined in the union `Msg` (see
  [#interfaces-unions]), which `Component[Msg!]` is generic in (see
  [#generics]).
- The view's handlers send them: `onSubmit: Add` when the form is
  submitted, and `onInput: { v => Draft(v) }` with the input's text.
- `update` changes a copy of the state, which it returns as `self`: values
  are immutable (see [#mutation]).
- `emit focus("input")` asks the host to focus the input. It's a
  *command*: data the host performs, as it does storage, timers and
  queries (see [#effects]).
- `app`, Web's `start` running the component, is what a host serves.

## Serve it {#web-app-serve}

An app is a directory module. Its `dang.toml` declares the web target, for
the browser (see [#web-target]):

```toml
dang = "2.5"
target = "web"
```

```sh
$ dang serve demos/tutorial/1-component
```

Open `http://localhost:8080`. `dang serve` compiles the app to JavaScript,
so its events never leave the page. With `--server`, each visitor's runtime
runs on the server instead, as the apps in this page run in its WebAssembly;
the app is the same either way (see [#web-apps]).
