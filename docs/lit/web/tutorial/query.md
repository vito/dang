\use-plugin{dang}

# Load with a query {#web-app-query}

\dang-app-file{../../../../demos/tutorial/2-query/main.dang}

The list now starts with the users of a GraphQL server: the one Dang's
tests use, imported as `Demo` (see [#interop]), and run here in the page.
Beneath the app are the requests it took. The editor checks the query
against `Demo`'s schema, as `dang check` does: misspell a field,
`users.{{nam}}`, and it says so.

- `start(People, init: Load)` sends `Load` first. `Loaded` brings back
  the names, `Failed` an error message.
- `query { users.{{name}} }` is a task. Its *query block* describes a
  request but sends nothing (see [#query-blocks]). `.map` extracts the
  names. `.attempt` turns the task into a command with both outcomes
  handled (see [#web-tasks]). `update` emits that command and returns.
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
