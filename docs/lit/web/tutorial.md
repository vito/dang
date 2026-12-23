\use-plugin{dang}

# Write a web app {#write-a-web-app}

> Meta: one small app, in three steps. Each step's page opens with its app,
> run in the page from `demos/tutorial/<step>/main.dang`, so the code shown
> is the code the tests run (docs/go's TestTutorialApps, and the pkg/web
> tests on both hosts). Below it, say briefly how it works, pointing at the
> code with short mentions rather than showing it again, and link the
> reference rather than repeat it.

This builds a list of people in three steps: one kept in the page, one
loaded from a GraphQL server, and one that adds people to it. Each step's
app runs in the page once you press Run: edit its code and it runs again,
or says why it can't. Reset puts the code back.

Each app is in the repository, in
[`demos/tutorial`](https://github.com/vito/dang/tree/main/demos/tutorial).
To run them yourself, install `dang` from a clone:

```sh
$ git clone https://github.com/vito/dang
$ cd dang
$ go install ./cmd/dang
```

\include-section{./tutorial/component.md}
\include-section{./tutorial/query.md}
\include-section{./tutorial/mutation.md}
\include-section{./tutorial/ship.md}
