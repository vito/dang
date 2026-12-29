\use-plugin{dang}

# Check and ship {#web-app-ship}

`dang check` type-checks the app for the target its `dang.toml` declares,
as `dang serve` and the editor do, and runs nothing: no query or mutation is
sent. It reads each GraphQL import's schema as the editor does, so an import
with a `service` (or `dagger`) command and no `schema` file starts that
command to introspect it; a `schema` file avoids that. It exits `1` with
the errors when the app has any, and otherwise prints only warnings, if it
finds code that likely doesn't do what was meant (see [#cli]).

```sh
$ dang check people
```

An app that queries nothing needs no server, and builds as a static site:
the first step's app does, finished in the repository.

```sh
$ dang build --target web demos/tutorial/1-component -o site
$ ls site
app.js  client.js  index.html  style.css
```

Any static file server can serve the directory. The app as it is now is
refused:

```sh
$ dang build --target web people -o site
people needs a host for its GraphQL, holding the credentials (the app queries and mutates Demo): serve it with dang serve instead
```

A page can't hold an API's endpoint and credentials for itself: whoever
loads it could read them, and send whatever they liked. `dang serve` holds
them, and sends only the queries and mutations the app was compiled with
(see [#web-graphql]). So deploy an app that uses GraphQL by running `dang
serve` itself, on an address its visitors can reach, mindful of who can
reach it, since it runs those queries and mutations for anyone who does
(see [#web-apps] for `--addr`, and for a reverse proxy in front).
