\use-plugin{dang}

# Add with a mutation {#web-app-mutation}

\dang-app-file{../../../../demos/tutorial/3-mutation/main.dang}

Add a name: the app creates the user on the server, then loads the list
again, as the requests beneath it show. The server keeps its users while
you edit the app; Reset starts both over. Its `dang.toml` is the last
step's.

- `mutate { Mutation.createUser(...).{{id}} }` is a command sending what
  its block, a *mutation block*, describes, the input built with
  `CreateUserInput(...)` (see [#mutation-blocks]).
- `.andThen { created => everyone }` sends the query once the mutation has
  answered, so it reads what the mutation wrote, and `.rescuing` makes
  `Failed` of an error in either.
- `everyone` makes `Loaded`, yet is a `Cmd[Msg!]`: `Cmd` is covariant (see
  [#declared-variance]).
- The host sends each mutation command once, whatever comes back (see
  [#exactly-once]), but two commands are two mutations: `busy` keeps a
  second `Add` from sending one before the first has answered. Disabling
  the button isn't enough, since a click can arrive before it renders.
- Leave out `emit` and the command is an error, `this command is never
  performed` (see [#web-mutations]).

Served with `dang serve demos/tutorial/3-mutation`, a name you add stays
when the page reloads, for every visitor, until the server stops.
