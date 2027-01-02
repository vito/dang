\use-plugin{dang}

# Load with a query {#web-app-query}

\dang-app-file{../../../../demos/tutorial/2-query/main.dang}

The list now starts with the users of a GraphQL server: the one Dang's
tests use, imported as `Demo` (see [#interop]), and run here in the page.
Beneath the app are the requests it took. The editor checks the query
against `Demo`'s schema, as `dang check` does: misspell a field,
`users.{{nam}}`, and it says so.

- `Msg` declares two more messages: `Load`, to ask for the list, and
  `Loaded`, with the names that came. `start(People, init: Load)` sends
  `Load` first.
- `query { users.{{name}} }` is a command fetching what its block
  describes, in one request: the block, a *query block*, sends nothing
  where it's written (see [#query-blocks]). `update` emits it and returns;
  `.map` makes the answer a `Loaded` message, which `update` handles like
  any other.
- Using a query as data, say `names = users.{{name}}.map { u => u.name }`,
  is a type error on the web target (see [#graphql-on-the-web-target]).

The app's `dang.toml` imports the server's schema:

```toml
dang = "2.5"
target = "web"

[imports.Demo]
schema = "../../../tests/gqlserver/schema.graphqls"
service = ["go", "run", "../../../tests/gqlserver/service"]
```

`schema` is what the app is checked against; `service` starts the server
when the app is served (see [#dang.toml]). `dang serve
demos/tutorial/2-query` sends the app's queries on to it, with the
credentials `dang.toml` configures, and only the queries the app was
compiled with (see [#web-graphql]).
