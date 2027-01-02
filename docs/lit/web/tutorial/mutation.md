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
  `Failed`, the message `Msg` adds here, of an error in either.
- `everyone` makes `Loaded`, yet is a `Cmd[Msg!]`: `Cmd` is covariant (see
  [#declared-variance]).
- The host sends each mutation command once, whatever comes back (see
  [#one-request-each]). An error doesn't say that nothing was written: the
  answer may have been lost, or the list may have failed to load.
- Two commands are two mutations, so `update` ignores `Add` while `busy`,
  leaving the name typed. The app asks for one thing at a time, the first
  load included, so a `Loaded` or a `Failed` is always its answer.
  Disabling the button isn't enough, since a click can arrive before it
  renders.
- Leave out `emit` and the command is an error, `this command is never
  performed` (see [#web-mutations]).

Served with `dang serve demos/tutorial/3-mutation`, a name you add stays
when the page reloads, for every visitor, until the server stops.
