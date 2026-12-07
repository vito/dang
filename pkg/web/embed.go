package web

import (
	"context"
	"io/fs"

	"github.com/Khan/genqlient/graphql"
	"github.com/vito/dang/v2/pkg/dang"
)

// Embedding runs an app in-process, for a host of the embedder's own, the
// way the server runs one for each visitor (Options.Server) but with no
// HTTP between: the embedder hands a Visit what client.js posts (an event,
// an answer, a command's id to perform) and client.js the Update it
// returns. The docs' live demos run apps so, in WebAssembly
// (cmd/dang-playground), in place of a server: client.js runs in server
// mode in a frame, its posts carried to the embedder (window.dangEmbed).
//
// A Visit is a visitor of the server, with the same code: what an embedded
// app shows and sends is what `dang serve --server` would, which the tests
// hold to what the app compiled to JS shows and sends (TestJSMatchesServer).

// An App is a web app loaded to run in-process (see LoadApp).
type App struct {
	mod *dang.Module
	// clients are the app's GraphQL imports, which its queries and
	// mutations are sent with (see Visit.Perform).
	clients map[string]graphql.Client
}

// LoadApp loads the app in dir, a directory of fsys, for the web target, as
// the server does. Its GraphQL imports are imports, by name, which its
// queries and mutations are sent with: an FS has no paths to resolve a
// dang.toml's imports from (see dang.LoadOptions.FS).
func LoadApp(ctx context.Context, fsys fs.FS, dir string, imports ...dang.ImportConfig) (*App, error) {
	ctx = dang.ContextWithTarget(ctx, dang.TargetWeb)
	if len(imports) > 0 {
		ctx = dang.ContextWithImportConfigs(ctx, imports...)
	}
	mod, err := dang.LoadDir(ctx, dir, dang.LoadOptions{FS: fsys})
	if err != nil {
		return nil, err
	}
	if _, ok := mod.TypeEnv.LocalSchemeOf("app"); !ok {
		mod.Close()
		return nil, noApp(dir)
	}
	clients := map[string]graphql.Client{}
	for _, imp := range imports {
		if imp.Client != nil {
			clients[imp.Name] = imp.Client
		}
	}
	return &App{mod: mod, clients: clients}, nil
}

// Close stops what loading the app started.
func (a *App) Close() { a.mod.Close() }

// A Visit is one page load of an App: a visitor's runtime.
type Visit struct {
	app *App
	v   *visitor
}

// An Update is the runtime's view after a step, as HTML, and the commands
// it sent, as JSON, for the client to perform: what the server answers each
// post with (see response).
type Update struct {
	HTML     string
	Commands string
}

// Event is a DOM event as client.js posts it: the version of the view it
// happened in, the path of the element with the handler, and what the
// handler may read.
type Event struct {
	Version int    `json:"version"`
	Path    string `json:"path"`
	Type    string `json:"type"`
	Value   string `json:"value"`
	Checked bool   `json:"checked"`
	Key     string `json:"key"`
}

// Start starts a visit: the runtime the app defines as `app`, with the view a
// page loads with and the commands it starts with.
func (a *App) Start(ctx context.Context) (*Visit, Update, error) {
	v, view, cmds, err := startVisitor(ctx, a.mod)
	if err != nil {
		return nil, Update{}, err
	}
	return &Visit{app: a, v: v}, Update{HTML: view, Commands: cmds}, nil
}

// Event fires ev on the runtime, as a post to /event does.
func (vs *Visit) Event(ctx context.Context, ev Event) (Update, error) {
	return update(vs.v.handle(ctx, vs.app.mod, fireSrc(wireEvent(ev))))
}

// Answer dispatches the answer to a command the client performed, as a post
// to /answer does: a query's or a mutation's is refused, being the host's
// to answer (see Perform).
func (vs *Visit) Answer(ctx context.Context, id int, result string) (Update, error) {
	return update(vs.v.answer(ctx, vs.app.mod, wireAnswer{ID: id, Result: result}))
}

// Perform sends the request of the query or mutation command id with the
// app's imports, and answers the command with the response, as a post to
// /perform does: once, however often it is asked.
func (vs *Visit) Perform(ctx context.Context, id int) (Update, error) {
	return update(vs.v.perform(ctx, vs.app.mod, vs.app.clients, id))
}

func update(view, cmds string, err error) (Update, error) {
	if err != nil {
		return Update{}, err
	}
	return Update{HTML: view, Commands: cmds}, nil
}
