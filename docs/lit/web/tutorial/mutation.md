\use-plugin{dang}
\literate-fences

# Add with a mutation {#web-app-mutation}

Now `Add` creates the user on the server, with `Demo`'s `createUser`
mutation, and loads the list again once it has. `dang.toml` stays as it is.

```dang
import Demo
import HTML
import Web
```

`Failed` carries an error the server answers with.

```dang
# What can happen: the name is typed, the form is submitted, the list is
# asked for, and the server answers, or fails.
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
# Everyone's names, as a command: the answer comes back as Loaded.
let everyone: Cmd[Msg!]! {
  query { users.{{name}} }.map { users => Loaded(users.map { u => u.name }) }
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
        let name = draft.trimSpace
        # Every mutation emitted is sent: wait for what was sent before to
        # answer, the first load included.
        if (!busy and name != "") {
          busy = true
          draft = ""
          error = ""
          # Create the user, then load the list again to show it.
          emit mutate {
            Mutation.createUser(input: CreateUserInput(name: name, email: "${name.toLower}@example.com")).{{id}}
          }.andThen { created => everyone }.rescuing { err => Failed(err.message) }
        }
      }
      l: Load! => {
        busy = true
        emit everyone.rescuing { err => Failed(err.message) }
      }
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

  view: View[Msg!]! {
    section {[
      form(onSubmit: Add) {[
        input(value: draft, placeholder: "Name", onInput: Draft),
        button("Add", disabled: busy),
      ]},
      p(error),
      ul { names.map { name => li(name) } },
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
- `.andThen { created => everyone }` sends the query once the mutation has
  answered, so it reads what the mutation wrote; `.rescuing` makes `Failed`
  of an error in either
- the host sends each mutation command once: never again, whatever comes
  back (see [#one-request-each]). An error doesn't say that nothing was
  written: the server may have added the user before the answer was lost, or
  before the list failed to load
- a command emitted twice is two mutations, though: `update` ignores `Add`
  while `busy`, leaving the name typed, so a second one can't be sent before
  the first has answered and the list is loaded again. (Disabling the button
  isn't enough: a click can arrive before the page renders it disabled.)
- the first load makes the app `busy` too. Were a name added before it
  answered, its `Loaded` would be taken for the end of the mutation, letting
  another through, or come last and show the list without the new name. With
  one thing asked for at a time, a `Loaded` or a `Failed` is always its answer
- a command, a mutation or a query whose value goes nowhere is refused:
  without `emit`, the command above is an error, `this command is never
  performed`, saying to emit it (see [#web-mutations])

```dang
# Start by loading the list.
let app = start(People, init: Load)
```

Add a name below: the mutation goes to the server, then the query chained
on it, as the requests beneath the app show, and the list has the new name.
The server keeps it while you edit the app, as a server keeps running while
its app changes; Reset starts both over.

\dang-app-from-fences

Serve it again, and add a name: it stays when the page reloads, and every
visitor sees it, until the server stops (it keeps its users in memory).
