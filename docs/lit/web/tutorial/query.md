\use-plugin{dang}
\literate-fences

# Load with a query {#web-app-query}

Import the server's schema as `Demo`, in `people/dang.toml`:

```toml
dang = "2.5"
target = "web"

[imports.Demo]
schema = "../tests/gqlserver/schema.graphqls"
service = ["go", "run", "../tests/gqlserver/service"]
```

`schema` is what the app is checked against; `service` starts the server
when the app is served, and says where it listens (see [#dang.toml]). An
app importing GraphQL must declare `target = "web"`: `dang serve` refuses it
otherwise, so that the editor and `dang check` check it as it is served.

```dang
import Demo
import HTML
import Web
```

Two messages more: `Load`, which the app starts with, and `Loaded`, which
the query's answer makes.

```dang
# What can happen: the name is typed, the form is submitted, the list is
# asked for, and the server answers.
type Draft { name: String! }
type Add {}
type Load {}
type Loaded { names: [String!]! }
union Msg = Draft | Add | Load | Loaded
```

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
        emit focus("input")
      }
      l: Load! => {
        # The host sends the query; its answer comes back as Loaded.
        emit query { users.{{name}} }.map { users =>
          Loaded(users.map { u => u.name })
        }
      }
      l: Loaded! => { names = l.names }
    }
    self
  }

  # HTML's Node, not Demo's: the schema has a Node type too.
  view: HTML.Node[Msg!]! {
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

- `query { users.{{name}} }` is a command fetching what its block
  describes: every user's name, in one request. The block is a *query
  block*: it describes the query as data, and sends nothing where it is
  written (see [#query-blocks])
- `update` can't wait for the data: it emits the command and returns. The
  host sends the query, and `.map` makes the message of its data once it
  arrives: `Loaded`, which `update` handles like any other
- on the web target the block can be left out: `fetch(users.{{name}})` is the
  same command. Using a query as its data instead, say `names =
  users.{{name}}.map { u => u.name }`, is a type error saying so (see
  [#graphql-on-the-web-target])
- `Demo`'s schema has a `Node` type too (a GraphQL interface), so the view's
  type names `HTML`'s

The app starts with `Load`:

```dang
# Start by loading the list.
let app = start(People, init: Load)
```

In this page the app's `Demo` is the same server, run in the page: the app
starts, sends its query, and lists the two users the server answers with.
Beneath it are the requests the server took. The editor checks the query
against `Demo`'s schema, as `dang check` does: select a field it lacks,
`users.{{nam}}`, and the error says so.

\dang-app-from-fences

Serve it again. `dang serve people` starts the server, and the page shows
its two users. Compiled to JS, the page posts the query to `dang serve`,
which sends it on with the endpoint and credentials `dang.toml` configures,
and only the queries the app was compiled with (see [#web-graphql]); with
`--server` the server sends it from the visitor's runtime. Adding a name
still only changes the page.
