\use-plugin{dang}

# Write a web app {#write-a-web-app}

> Meta: one small app, grown in three steps that each run. A step's `dang`
> code fences, in order, are its `demos/tutorial/<step>/main.dang`, which
> `TestTutorialIsTheApps` (pkg/live) checks, and the pkg/live tests run each
> step on both hosts. An aside that isn't the app's code is a dang-literate
> block, which that test skips. Each step's dang-app-from-fences block runs those
> fences in the page (docs/go's TestTutorialApps holds them to the app).
> Link the reference rather than repeat it.

This builds a list of people kept by a GraphQL server, in three steps: a
component that keeps the list itself, then one that loads it from the
server, then one that adds people there. Then it checks and ships it.

The server is the one Dang's tests use, `tests/gqlserver`: the schema these
docs call `Demo` (see [#interop]). Work in a clone of the repository, with
the `dang` it builds:

```sh
$ git clone https://github.com/vito/dang
$ cd dang
$ go install ./cmd/dang
$ mkdir people
```

Each step's app is also in the repository, finished, in
[`demos/tutorial`](https://github.com/vito/dang/tree/main/demos/tutorial),
and the tests run every one of them. Each step ends with its app running in
this page, beneath its code, which you can edit to see what a change does
before trying it in a clone.

\include-section{./tutorial/component.md}
\include-section{./tutorial/query.md}
\include-section{./tutorial/mutation.md}
\include-section{./tutorial/ship.md}
