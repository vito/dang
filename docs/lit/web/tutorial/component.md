\use-plugin{dang}
\literate-fences

# A component {#web-app-component}

A web app is a directory module. Start `people/dang.toml` with:

```toml
dang = "2.5"
target = "web"
```

`target = "web"` builds the module for the browser, where GraphQL describes
queries for a host to send rather than running where it is read (see
[#web-target]). This step reads none; the next does.

The app is a *component*: a value holding the app's state, an `update` that
makes the next one from each message, and a `view` that renders it as HTML.
The standard modules `HTML` and `Web` provide them (see [#std-modules]).
Write `people/main.dang`, starting with:

```dang
import HTML
import Web
```

The messages are types, one for each thing that can happen, joined in a
union (see [#interfaces-unions]): the name being typed, and asking to add
it. Each is short enough to declare on one line, with what it carries
between the braces, or nothing:

```dang
# What can happen: the name is typed, and the form is submitted.
type Draft { name: String! }
type Add {}
union Msg = Draft | Add
```

The component implements Web's `Component`, generic in the type of its
messages (see [#generics]):

```dang
type People implements Component[Msg!] {
  names: [String!]! = []
  draft: String! = ""

  update(msg: Msg!): People! {
    case (msg) {
      d: Draft! => { draft = d.name }
      a: Add! => {
        let name = draft.trimSpace
        if (name != "") {
          names += [name]
          draft = ""
        }
        # Put the cursor back in the input, for the next name.
        emit focus("input")
      }
    }
    self
  }

  view: Node[Msg!]! {
    section {[
      form(onSubmit: Add) {[
        input(value: draft, placeholder: "Name", onInput: Draft),
        button("Add"),
      ]},
      ul { names.map { name => li(name) } },
    ]}
  }
}
```

- its fields, with their defaults, are the state the app starts with
- `update` handles each message with `case`. Values are immutable: assigning
  `draft` or `names` changes the copy `update` returns as `self` (see
  [#mutation])
- what else a message calls for, `update` asks its host for with a
  *command*, which it emits (see [#effects]): `emit focus("input")` has the
  page focus the input once it is rendered. A command is data, which the
  host performs; one that answers (storage, a query) answers with a
  message, which comes back to `update`
- `view` is a `Node[Msg!]!` of HTML's elements, one function per tag.
  Its event handlers, passed by name, send messages: `onSubmit: Add` sends
  `Add` when the form is submitted, `onInput: Draft` makes a `Draft` of the
  input's text. `onInput` takes a block, `{ v => Draft(v) }`, or a function
  in its place, like `Draft`'s constructor. An input has no children, so its
  `onInput` is its last block parameter, which may also go after the call:
  `input(value: draft) { v => Draft(v) }`

Last, `app` is what a host serves: Web's `start`, running the component.

```dang
let app = start(People)
```

A runtime is a value too, so a message can be sent to it without a page:
the view and the commands it sends are what a host would get (and what a
test of the app can check).

\dang-literate{{{
let after = app.dispatch(Draft("Ada")).dispatch(Add)
print(after.html)
after.commands
}}}

Here it is: Run runs it in this page. Type a name and add it. The editor
holds the whole of `main.dang`, the code above. Edit it and the app runs
again as you type, or says why it can't, running the last version that did
until the code checks again. Make the list greet, `li("Hello, ${n}!")`, or
start it with someone in it, `names: [String!]! = ["Ada"]`. Each run starts
the app over: the list is kept nowhere but in its state. Reset puts the code
back.

\dang-app-from-fences

## Serve it {#web-app-serve}

```sh
$ dang serve people
```

Open `http://localhost:8080`, add a name, and the list grows. `dang serve`
compiled the app to JavaScript, which runs in the browser: events never
leave the page. With `--server`, each visitor's runtime runs on the server
instead, and the page posts it each event:

```sh
$ dang serve --server people
```

The app is the same either way, and so is what it renders. The list is gone
when the page reloads: the app keeps it nowhere but in its state. The next
step loads it from a server. See [#web-apps] for the flags, the modes and
how to style the page.
