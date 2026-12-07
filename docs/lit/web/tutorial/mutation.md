\use-plugin{dang}
\literate-fences

# Add with a mutation {#web-app-mutation}

Now `Add` creates the user on the server, with `Demo`'s `createUser`
mutation, and loads the list again once it has. `dang.toml` stays as it is.

```dang
import Demo
import HTML
import Live
```

`Failed` carries an error the server answers with.

```dang
type Draft { name: String! }
type Add {}
type Load {}
type Loaded { names: [String!]! }
type Failed { message: String! }
union Msg = Draft | Add | Load | Loaded | Failed
```

Loading is needed twice now, so it is a command of its own. A command making
a `Loaded` is a `Cmd[Msg!]` too, since `Cmd` is covariant (see
[#declared-variance]):

```dang
# Everyone's names, as a command: the data arrives as a Loaded message.
let everyone: Cmd[Msg!]! {
  query { users.{{name}} }.map { us => Loaded(us.map { u => u.name }) }
}
```

```dang
type People implements Component[Msg!] {
  names: [String!]! = []
  draft: String! = ""
  busy: Boolean! = false
  error: String! = ""

  update(msg: Msg!): People! {
    case (msg) {
      d: Draft! => { draft = d.name }
      a: Add! => {
        let n = draft.trimSpace
        if (!busy and n != "") {
          busy = true
          draft = ""
          error = ""
          emit mutate {
            Mutation.createUser(input: CreateUserInput(name: n, email: "${n.toLower}@example.com")).{{id}}
          }.andThen { u => everyone }.rescuing { e => Failed(e.message) }
        }
      }
      l: Load! => { emit everyone }
      l: Loaded! => {
        names = l.names
        busy = false
      }
      f: Failed! => {
        error = f.message
        busy = false
      }
    }
    self
  }

  view: HTML.Node[Msg!]! {
    section {[
      form(on: [onSubmit(Add)]) {[
        input(value: draft, placeholder: "Name", on: [onInput { v => Draft(v) }]),
        button("Add", disabled: busy),
      ]},
      p(error),
      ul { names.map { n => li(n) } },
    ]}
  }
}
```

- `mutate { … }` is a command sending what its block describes, a
  *mutation block* (see [#mutation-blocks]): `createUser`, its input built
  with the input type's constructor, `CreateUserInput(...)`, and sent as a
  variable. On the web target the block can be left out here too:
  `send(Mutation.createUser(...).{{id}})` is the same command (see
  [#web-mutations])
- `.andThen { u => everyone }` sends the query once the mutation has
  answered, so it reads what the mutation wrote; `.rescuing` makes `Failed`
  of an error in either
- the host sends each mutation command once: never again, whatever comes
  back (see [#exactly-once]). A command emitted twice is two mutations,
  though: `update` ignores `Add` while `busy`, so a second name can't be
  sent before the first has answered. (Disabling the button isn't enough:
  a click can arrive before the page renders it disabled.)
- a command, a mutation or a query whose value goes nowhere is refused:
  without `emit`, the command above is an error, `this command is never
  performed`, saying to emit it (see [#web-mutations])

```dang
let live = start(People, init: Load)
```

Add a name below: the mutation goes to the server, then the query chained
on it, as the requests beneath the app show, and the list has the new name.
The server keeps it while you edit the app, as a server keeps running while
its app changes; Reset starts both over.

\dang-app-from-fences

Serve it again, and add a name: it stays when the page reloads, and every
visitor sees it, until the server stops (it keeps its users in memory).
