// Package web hosts Dang web apps: it is what `dang
// serve` and `dang build --target web` run.
//
// An app is a directory holding a Dang module that defines `app`, a
// Runtime of the std module Web (pkg/dang/std/web), which runs components
// viewed with the std module HTML:
//
//	let app = start(Todos, init: Load)
//
// A host runs it in one of two modes, and builds it for the web target (see
// dang.Target) in both: the app's GraphQL describes queries, which the host
// sends, and no code of the app's ever waits for one. An app that imports
// GraphQL declares the target in its dang.toml (target = "web").
//
// Compiled to JS (the default): the host compiles the app to JavaScript
// (dang.CompileJS) and serves a page loading it as app.js beside client.js,
// which fires the page's DOM events on the runtime there, with no round trip
// per event. A query command (Web's fetch, a Query as data) posts its
// request to /graphql/<import>, which the host sends on with the import's
// credentials (see graphqlProxy), and the response answers it. An app
// querying no GraphQL needs no host at all: WriteSite writes it as a static
// site.
//
// On the server (Options.Server), LiveView-style: each visitor gets their
// own runtime on the server, the browser sends it DOM events, and it answers
// with the view's new HTML, which client.js morphs into the page. The server
// keeps each visitor's runtime, an immutable Dang value, and handles an
// event by binding it as `app` in a fresh session of the module and
// evaluating `app.fire(...)` there: the module, and every other visitor,
// keep their own.
//
// Components emit commands (Web's Cmd: storage, focus, ...) from update,
// which the runtime collects as `app.commands`. The browser performs them
// in either mode: on the server, the host forwards them in the page
// (data-commands) and in each response (beside the view, see response), and
// the client posts each answer to /answer, which dispatches it as
// `app.answer(id, result)`. Discarded tasks take answers too, but do not
// dispatch a message or render. A query is sent from where the runtime is: on
// the server, the client posts its id to /perform, which sends the request
// the runtime holds for it (`app.request(id)`) with the app's imports'
// credentials and answers it with the response.
//
// A library may ship JavaScript for commands and source readers (Web's
// hostCommand, hostNotify and hostSource). What an app may have its page
// call is known once it is checked: a host serves it as commands.js, where
// client.js looks up handlers (see bindCommands). The JavaScript runs in
// the page in either mode, with all a page can do.
//
// In either mode, a runtime takes its inputs, events and answers, one at a
// time, in order. The client performs every command an input sent before the
// runtime takes another, so an answer it has at once (from storage, or the
// clock) is dispatched after its batch, in turn with the others. A query and
// a timer answer when they do: later inputs are handled meanwhile, and the
// answer is dispatched on whatever the runtime is by then.
//
// Every GraphQL request goes to the app's own import of its name, whichever
// module describes it: an app is refused when it is loaded if its dang.toml
// doesn't configure an import that it, or a native module it imports, queries
// (see checkClients). Its code never sends one itself: on the web target what
// would is a type error, and neither host runs what isn't (see checkSends).
//
// A mutation (Web's send, a Mutation as data) is a command performed the
// same way, its request sent once: the page performs the commands of each
// step once, and one it posts again, or its browser does, is sent on by
// neither host (see visitor.perform, and graphqlProxy.mutate). Nor does any
// part of a host send a request again.
// What a host can't know is whether a mutation whose response never
// arrived ran: it answers with an error, as for any request that failed.
//
// The page is styled with the app directory's style.css, or else a default
// (style.css here).
package web

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"html"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/vito/dang/v2/pkg/dang"
)

//go:embed client.js
var clientJS string

//go:embed sources.js
var sourcesJS string

func hasSources(m *dang.CheckedModule) bool {
	return slices.ContainsFunc(m.HostCommands(), func(c dang.HostCommand) bool { return c.Source })
}

//go:embed style.css
var styleCSS string

// ClientJS is the script driving an app's page: it delivers DOM events to the
// runtime, morphs the views it renders into the page, and performs the
// commands it sends.
func ClientJS() string { return clientJS }

// DefaultStyle is the stylesheet of an app's page when its directory has
// no style.css (see Style).
func DefaultStyle() string { return styleCSS }

// Options configures a Host.
type Options struct {
	// Server runs each visitor's runtime on the server, instead of
	// compiling the app to JS to run in the browser.
	Server bool

	// Dev makes a development host: the app compiled to JS is a dev build
	// (dang.JSOptions.Dev), and the server logs every event it handles.
	Dev bool

	// Addr is the address the host is served on. When it is a loopback
	// address, the host answers only requests naming it (or localhost,
	// 127.0.0.1 or [::1] on its port) as their Host, on every route,
	// refusing DNS-rebinding pages.
	Addr string

	// GraphQLTTL is how long the GraphQL proxy keeps a query's response,
	// for every page asking the same; zero keeps none. A mutation's is
	// never kept.
	GraphQLTTL time.Duration

	// Logf logs what the host does; nil logs with the log package.
	Logf func(format string, args ...any)
}

func (opts Options) logf(format string, args ...any) {
	if opts.Logf != nil {
		opts.Logf(format, args...)
	} else {
		log.Printf(format, args...)
	}
}

// Host serves a web app over HTTP.
type Host struct {
	http.Handler
	close func()
}

// Close stops what the host started: the app's import services.
func (h *Host) Close() {
	if h.close != nil {
		h.close()
	}
}

// NewHost loads the app in dir, ready to serve as opts says: compiled to JS,
// or loaded to run on the server.
func NewHost(ctx context.Context, dir string, opts Options) (*Host, error) {
	if err := checkDir(dir); err != nil {
		return nil, err
	}
	style, err := Style(dir)
	if err != nil {
		return nil, err
	}
	title := Title(dir)
	// On a loopback address, every route answers only requests naming it
	// as their Host: a DNS-rebinding page names another, and could read
	// what the app shows with its imports' credentials.
	hosts := loopbackHosts(opts.Addr)
	// The import services the host starts live until Close, not until ctx
	// is done: requests in flight when it is still need them.
	services := context.WithoutCancel(ctx)
	start := time.Now()
	if opts.Server {
		// Either way of serving it, the app is built for the web target
		// (see dang.Target): the interpreter checks and evaluates it as the
		// JS backend compiles it, a GraphQL expression a query to send,
		// never a request made where it is evaluated.
		var refused error
		var commands string
		mod, err := dang.LoadDir(dang.ContextRefusingGraphQL(dang.ContextWithTarget(services, dang.TargetWeb), errSendsGraphQL), dir, dang.LoadOptions{Checked: func(m *dang.CheckedModule) error {
			if refused = bindCommands(CheckApp(dir), &commands)(m); refused == nil {
				refused = checkSends(m)
			}
			return refused
		}})
		if refused != nil {
			return nil, refused
		}
		if err != nil {
			return nil, fmt.Errorf("loading %s: %w", dir, err)
		}
		opts.logf("loaded %s in %s", dir, time.Since(start).Round(time.Millisecond))
		// The app's GraphQL imports, which its queries are sent with.
		clients, stop, err := graphqlClients(services, dir, mod.Checked().Operations())
		if err != nil {
			mod.Close()
			return nil, err
		}
		srv := newServer(mod, title, style, commands)
		srv.clients = clients
		srv.logf = opts.logf
		srv.verbose = opts.Dev
		return &Host{Handler: allowHosts(hosts, srv), close: func() { stop(); mod.Close() }}, nil
	}
	// What the app may query, which the proxy holds its pages to.
	queries := &dang.QueryManifest{}
	// What it and its modules may query, which it configures clients for: as
	// on the server, what is written, whether or not it is compiled.
	var ops []dang.GraphQLOperation
	var noApp error
	var commands string
	js, err := dang.CompileJS(ctx, dir, dang.JSOptions{Dev: opts.Dev, Queries: queries, Checked: func(m *dang.CheckedModule) error {
		ops = m.Operations()
		noApp = bindCommands(CheckApp(dir), &commands)(m)
		return noApp
	}})
	if noApp != nil {
		return nil, noApp
	}
	if err != nil {
		return nil, fmt.Errorf("compiling %s to JS: %w", dir, err)
	}
	opts.logf("compiled %s to %d bytes of JS in %s", dir, len(js), time.Since(start).Round(time.Millisecond))
	// The app's GraphQL imports, for the proxy its queries post to.
	clients, stop, err := graphqlClients(services, dir, ops)
	if err != nil {
		return nil, err
	}
	proxy := &graphqlProxy{clients: clients, allow: queries, ttl: opts.GraphQLTTL, timeout: requestTimeout, logf: opts.logf}
	return &Host{Handler: allowHosts(hosts, newJSServer(js, title, style, commands, proxy)), close: stop}, nil
}

// Serve serves the app in dir on opts.Addr until ctx is done, then shuts
// down, giving the requests in flight a few seconds to finish.
func Serve(ctx context.Context, dir string, opts Options) error {
	if opts.Addr == "" {
		opts.Addr = "localhost:8080"
	}
	ln, err := net.Listen("tcp", opts.Addr)
	if err != nil {
		return err
	}
	defer ln.Close()
	// The address as named, on the port bound (for :0, one picked).
	if host, _, err := net.SplitHostPort(opts.Addr); err == nil {
		if _, port, err := net.SplitHostPort(ln.Addr().String()); err == nil {
			opts.Addr = net.JoinHostPort(host, port)
		}
	}
	host, err := NewHost(ctx, dir, opts)
	if err != nil {
		return err
	}
	defer host.Close()
	srv := &http.Server{
		Handler: host,
		// Bounds on what a slow or idle client holds. Writes may wait on
		// a GraphQL query (the proxy, or a query run on the server), and
		// then say that it timed out.
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       time.Minute,
		WriteTimeout:      requestTimeout + 30*time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	opts.logf("serving %s on http://%s", dir, opts.Addr)
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return srv.Shutdown(shutdown)
}

// allowHosts serves h the requests whose Host header is one of hosts, if
// there are any, refusing the rest.
func allowHosts(hosts []string, h http.Handler) http.Handler {
	if len(hosts) == 0 {
		return h
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !slices.Contains(hosts, r.Host) {
			http.Error(w, "unknown host "+r.Host, http.StatusForbidden)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// Style is the stylesheet of the app in dir: its style.css, if it has one,
// or the default.
func Style(dir string) (string, error) {
	css, err := os.ReadFile(filepath.Join(dir, "style.css"))
	if errors.Is(err, fs.ErrNotExist) {
		return styleCSS, nil
	}
	return string(css), err
}

// Title is the title of the page of the app in dir: the directory's name.
func Title(dir string) string {
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	return filepath.Base(dir)
}

// page writes the page of an app: a document titled title, styled by
// style.css, whose #app element has attrs (already escaped) and holds view,
// and which runs scripts (see scripts). Assets are named relative to the page,
// so a site may be served from any path.
func page(title, attrs, view string, scripts ...string) string {
	var b strings.Builder
	fmt.Fprintf(&b, `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>%s</title>
<link rel="stylesheet" href="style.css">
</head>
<body>
<div id="app"%s>%s</div>
`, html.EscapeString(title), attrs, view)
	for _, s := range scripts {
		fmt.Fprintf(&b, "<script src=\"%s\"></script>\n", s)
	}
	b.WriteString("</body>\n</html>\n")
	return b.String()
}

// serveAssets adds the routes of the assets every page loads: its
// stylesheet, the client script, and the handlers of its host commands, if it
// has any.
func serveAssets(mux *http.ServeMux, style, commands string) {
	if commands != "" {
		mux.HandleFunc("GET /commands.js", serveText("text/javascript", commands))
	}
	mux.HandleFunc("GET /style.css", serveText("text/css", style))
	mux.HandleFunc("GET /client.js", serveText("text/javascript", clientJS))
}

// bindCommands is check, then the binding of the program's host commands: it
// sets commands to the script of their handlers, commands.js, "" for none, and
// has the program, compiled or run after, name them as the script does (see
// dang.CheckedModule.BindHostCommands).
func bindCommands(check func(*dang.CheckedModule) error, commands *string) func(*dang.CheckedModule) error {
	return func(m *dang.CheckedModule) error {
		if err := check(m); err != nil {
			return err
		}
		script, err := m.BindHostCommands()
		if err == nil && script != "" && hasSources(m) {
			script += sourcesJS
		}
		*commands = script
		return err
	}
}

// scripts are the scripts of a page, in the order it runs them: app, the app
// compiled to JS, unless it runs on the server (""), and the handlers of its
// host commands, if it has any, both of which client.js reads as it starts.
func scripts(app, commands string) []string {
	var names []string
	if app != "" {
		names = append(names, app)
	}
	if commands != "" {
		names = append(names, "commands.js")
	}
	return append(names, "client.js")
}

func serveText(contentType, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType+"; charset=utf-8")
		_, _ = fmt.Fprint(w, body)
	}
}

// newJSServer serves an app compiled to JS: a page that loads it, which the
// client script runs in the browser, and the proxy its GraphQL queries post
// to (see graphqlProxy).
func newJSServer(appJS, title, style, commands string, gql http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("POST /graphql/{import}", gql)
	index := page(title, "", "", scripts("app.js", commands)...)
	mux.HandleFunc("GET /{$}", serveText("text/html", index))
	mux.HandleFunc("GET /app.js", serveText("text/javascript", appJS))
	serveAssets(mux, style, commands)
	return mux
}
