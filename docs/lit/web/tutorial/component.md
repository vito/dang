\use-plugin{dang}

# A component {#web-app-component}

\dang-app-file{../../../../demos/tutorial/1-component/main.dang}

Type a name and add it. Try greeting each one, `li("Hello, ${name}!")`.

The app is a *component*, from the standard module `Web`: its fields are
its state, `update` makes the next state from each message, and `view`
renders the state with `HTML`'s elements, one function per tag (see
[#std-modules]).

- `union Msg` declares the messages this component handles. `Add` carries no
  data; `Draft` carries the name being typed. Each is an ordinary type, so
  the view can send `Add` or use `Draft` as the input handler (see
  [#union-bodies]).
- `People` is a `Component[Msg!]`, a component of those messages (see
  [#generics]). Its `case` must handle each of them: declare another and the
  app doesn't check until `update` has an arm for it. For larger apps, see
  [#web-messages].
- The view's handlers send them: `onSubmit: Add` when the form is
  submitted, and `onInput: Draft` with the input's text. A handler takes a
  block, `{ text => Draft(text) }`, or a function in its place, like
  `Draft`'s constructor.
- `update` changes a copy of the state, which it returns as `self`: values
  are immutable (see [#mutation]).
- `emit focus("input").discard` asks the host to focus the input after rendering. The app needs no message back. `discard` turns the task into a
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
