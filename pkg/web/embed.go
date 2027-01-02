package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"github.com/Khan/genqlient/graphql"
	"github.com/vito/dang/v2/pkg/dang"
)

// Embedding runs an app in-process, for a host of the embedder's own, the
// way the server runs one for each visitor (Options.Server) but with no
// HTTP between: the embedder hands a Visit what client.js posts (an event,
// an answer, a command's id to perform, a sync) and client.js what it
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
// the server does. imports are what its imports name: an FS has no paths to
// resolve a dang.toml's from (see dang.LoadOptions.FS). Without any, they are
// ctx's (dang.ContextWithImportConfigs), which imports otherwise replace.
//
// The app is checked against the import of a name, and its queries and
// mutations of that name, and those of the Dang modules it imports, are sent
// with that import's client. So no two may have one name, and one that
// anything is sent to needs a client.
//
// An app or module calling Web's hostCommand, hostNotify or hostSource is
// refused: the page needs to load its JavaScript, and an embedder has no
// way to be given it yet.
func LoadApp(ctx context.Context, fsys fs.FS, dir string, imports ...dang.ImportConfig) (*App, error) {
	ctx = dang.ContextRefusingGraphQL(dang.ContextWithTarget(ctx, dang.TargetWeb), errSendsGraphQL)
	if len(imports) > 0 {
		ctx = dang.ContextWithImportConfigs(ctx, imports...)
	}
	clients, err := importClients(dang.ImportConfigsFromContext(ctx))
	if err != nil {
		return nil, err
	}
	mod, err := dang.LoadDir(ctx, dir, dang.LoadOptions{FS: fsys, Checked: func(m *dang.CheckedModule) error {
		if err := checkDefinesApp(dir, m); err != nil {
			return err
		}
		if err := checkSends(m); err != nil {
			return err
		}
		if err := m.RefuseHostCommands("this app is embedded, which can't ship it to the page: serve the app with dang serve, or build it with dang build --target web"); err != nil {
			return err
		}
		return checkImportClients(m.Operations(), clients)
	}})
	if err != nil {
		return nil, err
	}
	return &App{mod: mod, clients: clients}, nil
}

// importClients are the clients of the GraphQL imports among imports, by
// name, or an error if two have one name: checking uses the first of a name,
// and which client is meant isn't known.
func importClients(imports []dang.ImportConfig) (map[string]graphql.Client, error) {
	named := map[string]int{}
	clients := map[string]graphql.Client{}
	for _, imp := range imports {
		named[imp.Name]++
		if imp.DangModuleDir == "" && imp.Client != nil {
			clients[imp.Name] = imp.Client
		}
	}
	for _, imp := range imports {
		if n := named[imp.Name]; n > 1 {
			return nil, fmt.Errorf("%d imports are named %s: give the app one, with the schema to check it against and the client to send its requests with", n, imp.Name)
		}
	}
	return clients, nil
}

// checkImportClients checks that clients has one for every import ops use,
// as the server does of the ones a dang.toml configures (see checkClients).
func checkImportClients(ops []dang.GraphQLOperation, clients map[string]graphql.Client) error {
	var missing []string
	for _, use := range usesOf(ops) {
		if clients[use.imp] == nil {
			missing = append(missing, fmt.Sprintf("%s, which has no client: give the app an import named %s with the client to send its requests with", use, use.imp))
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return errors.New(strings.Join(missing, "\n"))
}

// Close stops what loading the app started.
func (a *App) Close() { a.mod.Close() }

// A Visit is one page load of an App: a visitor's runtime.
type Visit struct {
	app *App
	v   *visitor
}

// An Update is the runtime's view after a step, as HTML, and the commands
// it sent since the last one, a JSON array, for the client to perform: what
// the server answers an event, an answer and a sync with (see response).
type Update struct {
	Version   int    // Runtime version of HTML, even for a view without a root element.
	Unchanged bool   // This view was already sent; keep the DOM if it shows Version.
	Reports   string // JSON array of discarded task errors, or null.
	HTML      string
	Commands  string
}

// Event is a DOM event as client.js posts it: the version of the view it
// happened in, the path of the element with the handler, and what the
// handler may read. Views are the versions of the views the page's next events
// may come from, which every post but one to perform says.
type Event struct {
	Version int    `json:"version"`
	Path    string `json:"path"`
	Type    string `json:"type"`
	Value   string `json:"value"`
	Checked bool   `json:"checked"`
	Key     string `json:"key"`
	Views   []int  `json:"views"`
}

// Answer is what client.js posts when it performed a command that answers:
// the command's id, and its result as JSON text.
type Answer struct {
	ID     int    `json:"id"`
	Result string `json:"result"`
	Views  []int  `json:"views"`
}

// Start starts a visit: the runtime the app defines as `app`, with the view a
// page loads with and the commands it starts with.
func (a *App) Start(ctx context.Context) (*Visit, Update, error) {
	v, err := newVisitor(ctx, a.mod)
	if err != nil {
		return nil, Update{}, err
	}
	res := v.take()
	start, err := update(&res, nil)
	if err != nil {
		return nil, Update{}, err
	}
	return &Visit{app: a, v: v}, start, nil
}

// Event fires ev on the runtime, as a post to /event does. post is the key
// client.js posts it by: one made again by the last one's key is answered as
// it was, doing nothing. None ("") is always a new one.
func (vs *Visit) Event(ctx context.Context, post string, ev Event) (Update, error) {
	return update(vs.v.handle(ctx, vs.app.mod, post, fireCall(wireEvent{
		Version: ev.Version, Path: ev.Path, Type: ev.Type,
		Value: ev.Value, Checked: ev.Checked, Key: ev.Key,
	}).keeping(wireViews{ev.Views})))
}

// Answer dispatches the answer to a command the client performed, as a post
// to /answer does: a query's or a mutation's is refused, being the host's
// to answer (see Perform).
func (vs *Visit) Answer(ctx context.Context, post string, a Answer) (Update, error) {
	return update(vs.v.answer(ctx, vs.app.mod, post, wireAnswer{ID: a.ID, Result: a.Result, wireViews: wireViews{a.Views}}))
}

// Perform sends the request of the query or mutation command id with the
// app's imports, and answers the command with the response, as a post to
// /perform does: once, however often it is asked, and handing over nothing.
// What the answer made comes with the next event, answer or sync, so that
// the page sees views and commands in the order the runtime made them. Other
// posts may be handled meanwhile.
func (vs *Visit) Perform(ctx context.Context, id int) error {
	return vs.v.perform(ctx, vs.app.mod, vs.app.clients, requestTimeout, id)
}

// Sync hands over the runtime's view and commands as they are, as a post to
// /sync does: client.js asks for what a command performed made.
func (vs *Visit) Sync(ctx context.Context, post string, views []int) (Update, error) {
	return update(vs.v.sync(ctx, vs.app.mod, post, wireViews{views}))
}

func update(res *response, err error) (Update, error) {
	if err != nil {
		return Update{}, err
	}
	cmds, err := json.Marshal(res.Commands)
	if err != nil {
		return Update{}, err
	}
	reports, err := json.Marshal(res.Reports)
	return Update{HTML: res.HTML, Version: res.Version, Commands: string(cmds), Unchanged: res.Unchanged, Reports: string(reports)}, err
}
