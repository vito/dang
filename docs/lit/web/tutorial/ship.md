\use-plugin{dang}

# Check and ship {#web-app-ship}

`dang check` type-checks an app for the target its `dang.toml` declares,
as `dang serve` and the editor do, and runs none of it; it exits `1` if the
app has errors (see [#cli]).

```sh
$ dang check demos/tutorial/3-mutation
```

An app that queries nothing builds as a static site, which any file server
can serve:

```sh
$ dang build --target web demos/tutorial/1-component -o site
$ ls site
app.js  client.js  index.html  style.css
```

An app that uses GraphQL is refused:

```sh
$ dang build --target web demos/tutorial/3-mutation -o site
demos/tutorial/3-mutation needs a host for its GraphQL, holding the credentials (the app queries and mutates Demo): serve it with dang serve instead
```

A page can't keep an API's credentials from whoever loads it. `dang serve`
holds them, and sends only the queries and mutations the app was compiled
with (see [#web-graphql]), for anyone who can reach it. So deploy such an
app by running `dang serve` where its visitors can reach it (see
[#web-apps] for `--addr`, and for a reverse proxy in front).
