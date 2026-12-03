// Command live serves a Dang component over HTTP, LiveView-style: each visitor
// gets their own runtime on the server, the browser sends it DOM events, and
// it answers with the view's new HTML, which a small script morphs into the
// page.
//
//	go run ./demos/live demos/live/todo
//	go run ./demos/live demos/live/counters
//	go run ./demos/live demos/live/clock
//	GITHUB_TOKEN=$(gh auth token) go run ./demos/live -js demos/ghdash
//
// The page is styled with the app directory's style.css, or else the demos'
// own (style.css here).
//
// With -js, the app runs in the browser instead: the server compiles it to
// JavaScript (see dang build --target js) and serves it as /app.js, and the
// page's script fires events on it there, with no round trip per event.
//
//	go run ./demos/live -js demos/live/todo
//
// The app's directory is a Dang module defining `live`, a Runtime of the Live
// module (demos/live/live), which runs components viewed with the Html module
// (demos/html/html). The server keeps each visitor's runtime,
// an immutable Dang value, and handles an event by binding it as `live` in a
// fresh session of the module and evaluating `live.fire(...)` there: the
// module, and every other visitor, keep their own.
//
// Components emit commands (Live's Cmd: storage, focus, ...) from update,
// which the runtime collects as `live.commands`. The browser performs them
// in either mode: the server forwards them in the page (data-commands) and
// in each response (beside the view, see response), and the client posts
// each answer to /answer, which dispatches it as `live.answer(id, result)`.
// A query (Live's query) runs where the runtime is: the client posts its id
// to /perform, which runs it against the app's imports, as
// `live.perform(id)`; it queues like an event, so the visitor's later
// events wait until the query answers, as they wait for each other. In the
// browser (-js), queries run beside events: the app posts the query's
// GraphQL to /graphql/<import>, which sends it on with the import's
// credentials (see graphqlProxy).
package main

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/vito/dang/v2/pkg/dang"
)

//go:embed client.js
var clientJS string

//go:embed style.css
var styleCSS string

func main() {
	addr := flag.String("addr", "localhost:8080", "address to listen on")
	inBrowser := flag.Bool("js", false, "compile the app to JS and run it in the browser")
	ttl := flag.Duration("graphql-ttl", 0, "with -js, how long the GraphQL proxy keeps a query's response for every page asking the same")
	flag.Parse()
	dir := flag.Arg(0)
	if dir == "" {
		dir = "demos/live/todo"
	}

	style, err := appStyle(dir)
	if err != nil {
		log.Fatal(err)
	}

	ctx := context.Background()
	start := time.Now()
	if *inBrowser {
		// A dev server: values passed to @js bindings are frozen.
		js, err := dang.CompileJS(ctx, dir, dang.JSOptions{Dev: true})
		if err != nil {
			log.Fatalf("compiling %s to JS: %v", dir, err)
		}
		log.Printf("compiled %s to %d bytes of JS in %s", dir, len(js), time.Since(start).Round(time.Millisecond))
		// The app's GraphQL imports, for the proxy its queries post to.
		clients, stop, err := dang.GraphQLClients(ctx, dir)
		if err != nil {
			log.Fatalf("resolving %s's imports: %v", dir, err)
		}
		defer stop()
		proxy := &graphqlProxy{clients: clients, hosts: loopbackHosts(*addr), ttl: *ttl}
		log.Printf("serving on http://%s", *addr)
		log.Fatal(http.ListenAndServe(*addr, newJSServer(js, style, proxy)))
	}
	start = time.Now()
	mod, err := dang.LoadDir(ctx, dir, dang.LoadOptions{})
	if err != nil {
		log.Fatalf("loading %s: %v", dir, err)
	}
	defer mod.Close()
	log.Printf("loaded %s in %s", dir, time.Since(start).Round(time.Millisecond))

	log.Printf("serving on http://%s", *addr)
	log.Fatal(http.ListenAndServe(*addr, newServer(mod, style)))
}

// appStyle is the stylesheet of the app in dir: its style.css, if it has
// one, or the demos' own.
func appStyle(dir string) (string, error) {
	css, err := os.ReadFile(filepath.Join(dir, "style.css"))
	if errors.Is(err, fs.ErrNotExist) {
		return styleCSS, nil
	}
	return string(css), err
}

type server struct {
	*http.ServeMux
	mod   *dang.Module
	style string

	mu       sync.Mutex
	visitors map[string]*visitor
}

func newServer(mod *dang.Module, style string) *server {
	srv := &server{ServeMux: http.NewServeMux(), mod: mod, style: style, visitors: map[string]*visitor{}}
	srv.HandleFunc("GET /{$}", srv.page)
	srv.HandleFunc("POST /event", srv.event)
	srv.HandleFunc("POST /answer", srv.answer)
	srv.HandleFunc("POST /perform", srv.perform)
	return srv
}

// A visitor is one page load's runtime.
type visitor struct {
	mu      sync.Mutex
	runtime dang.Value
}

func (srv *server) page(w http.ResponseWriter, r *http.Request) {
	session, err := srv.mod.NewSession(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	runtime, err := eval(r.Context(), session, "live")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	view, err := evalString(r.Context(), session, "live.html")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	cmds, err := evalString(r.Context(), session, "live.commands")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	id := newID()
	srv.mu.Lock()
	srv.visitors[id] = &visitor{runtime: runtime}
	srv.mu.Unlock()

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprintf(w, `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Dang live</title>
<style>%s</style>
</head>
<body>
<div id="app" data-visitor="%s" data-commands="%s">%s</div>
<script>%s</script>
</body>
</html>
`, srv.style, html.EscapeString(id), html.EscapeString(cmds), view, clientJS)
}

// loopbackHosts are the Host headers a server listening on addr, a
// loopback address, answers to: DNS-rebinding pages name others. For
// another address, any.
func loopbackHosts(addr string) []string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil
	}
	if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return nil
	}
	return []string{addr, net.JoinHostPort("localhost", port), net.JoinHostPort("127.0.0.1", port), net.JoinHostPort("::1", port)}
}

// newJSServer serves an app compiled to JS: a page that loads it, which the
// client script runs in the browser, and the proxy its GraphQL queries post
// to (see graphqlProxy).
func newJSServer(appJS, style string, gql http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("POST /graphql/{import}", gql)
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Dang live (in the browser)</title>
<style>%s</style>
</head>
<body>
<div id="app"></div>
<script src="/app.js"></script>
<script>%s</script>
</body>
</html>
`, style, clientJS)
	})
	mux.HandleFunc("GET /app.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		fmt.Fprint(w, appJS)
	})
	return mux
}

// wireEvent is what the client sends for a DOM event: the version of the view
// it happened in, where, and what the handler may read.
type wireEvent struct {
	Version int    `json:"version"`
	Path    string `json:"path"`
	Type    string `json:"type"`
	Value   string `json:"value"`
	Checked bool   `json:"checked"`
	Key     string `json:"key"`
}

// fireSrc is the snippet firing ev on the runtime bound as live. The event's
// strings go into it as literals that escape every character but letters,
// digits and spaces, so nothing the client sends can be anything but a
// string.
func fireSrc(ev wireEvent) string {
	return fmt.Sprintf("live.fire(%d, %s, %s, value: %s, checked: %t, key: %s)",
		ev.Version, dangString(ev.Path), dangString(ev.Type), dangString(ev.Value), ev.Checked, dangString(ev.Key))
}

// wireAnswer is what the client sends when it performed a command that
// answers: the command's id, and its result as JSON text.
type wireAnswer struct {
	ID     int    `json:"id"`
	Result string `json:"result"`
}

func answerSrc(a wireAnswer) string {
	return fmt.Sprintf("live.answer(%d, %s)", a.ID, dangString(a.Result))
}

func (srv *server) event(w http.ResponseWriter, r *http.Request) {
	var ev wireEvent
	srv.serve(w, r, &ev, func() (string, string) { return fireSrc(ev), ev.Type + " " + ev.Path })
}

// answer dispatches the answer to a command the client performed.
func (srv *server) answer(w http.ResponseWriter, r *http.Request) {
	var a wireAnswer
	srv.serve(w, r, &a, func() (string, string) { return answerSrc(a), fmt.Sprintf("answer %d", a.ID) })
}

// wirePerform is what the client sends for a query command (Live's query):
// its id. The query runs here, where the runtime is, against the app's
// imports.
type wirePerform struct {
	ID int `json:"id"`
}

func performSrc(p wirePerform) string {
	return fmt.Sprintf("live.perform(%d)", p.ID)
}

// perform runs a query command the runtime sent, dispatching the message it
// makes.
func (srv *server) perform(w http.ResponseWriter, r *http.Request) {
	var p wirePerform
	srv.serve(w, r, &p, func() (string, string) { return performSrc(p), fmt.Sprintf("perform %d", p.ID) })
}

// response is what the server answers an event or an answer with: the new
// view, and the commands the runtime sent, as JSON, for the client to
// perform. Both go in the body: in a header, the commands' text would reach
// the client as Latin-1, mangling everything else.
type response struct {
	HTML     string          `json:"html"`
	Commands json.RawMessage `json:"commands"`
}

// serve decodes the request's JSON into req, runs the snippet src returns
// for it on the visitor's runtime, and responds with the new view and the
// commands it sent (see response).
func (srv *server) serve(w http.ResponseWriter, r *http.Request, req any, src func() (string, string)) {
	srv.mu.Lock()
	v := srv.visitors[r.URL.Query().Get("visitor")]
	srv.mu.Unlock()
	if v == nil {
		http.Error(w, "unknown visitor; reload the page", http.StatusGone)
		return
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	snippet, what := src()
	start := time.Now()
	view, cmds, err := v.handle(r.Context(), srv.mod, snippet)
	if err != nil {
		log.Printf("%s: %v", what, err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	log.Printf("%s: %s", what, time.Since(start).Round(time.Microsecond))
	w.Header().Set("Content-Type", "application/json")
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(response{HTML: view, Commands: json.RawMessage(cmds)}); err != nil {
		log.Printf("%s: %v", what, err)
	}
}

// handle evaluates src, a snippet returning the visitor's runtime after an
// event or an answer, in a session of its own, and returns the new
// runtime's view and the commands it sent (as JSON).
//
// A session is used once: every snippet joining a session adds a frame to
// it, so one kept for the visitor would hold every runtime it ever had.
func (v *visitor) handle(ctx context.Context, mod *dang.Module, src string) (string, string, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	session, err := mod.NewSession(ctx)
	if err != nil {
		return "", "", err
	}
	if err := session.Rebind("live", v.runtime); err != nil {
		return "", "", err
	}
	next, err := eval(ctx, session, src)
	if err != nil {
		return "", "", err
	}
	if err := session.Rebind("live", next); err != nil {
		return "", "", err
	}
	view, err := evalString(ctx, session, "live.html")
	if err != nil {
		return "", "", err
	}
	cmds, err := evalString(ctx, session, "live.commands")
	if err != nil {
		return "", "", err
	}
	v.runtime = next
	return view, cmds, nil
}

func eval(ctx context.Context, session *dang.Session, src string) (dang.Value, error) {
	snippet, err := session.Check(ctx, "", src)
	if err != nil {
		return nil, err
	}
	return snippet.Eval(ctx)
}

func evalString(ctx context.Context, session *dang.Session, src string) (string, error) {
	val, err := eval(ctx, session, src)
	if err != nil {
		return "", err
	}
	s, ok := val.(dang.StringValue)
	if !ok {
		return "", fmt.Errorf("%s: expected a String, got %s", src, val)
	}
	return s.Val, nil
}

// dangString writes s as a Dang string literal.
func dangString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		if r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r) || r == ' ') {
			b.WriteRune(r)
		} else {
			fmt.Fprintf(&b, `\U%08x`, r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

func newID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}
