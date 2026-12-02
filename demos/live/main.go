// Command live serves a Dang component over HTTP, LiveView-style: each visitor
// gets their own runtime on the server, the browser sends it DOM events, and
// it answers with the view's new HTML, which a small script morphs into the
// page.
//
//	go run ./demos/live demos/live/todo
//	go run ./demos/live demos/live/counters
//
// With -js, the app runs in the browser instead: the server compiles it to
// JavaScript (see dang build --target js) and serves it as /app.js, and the
// page's script fires events on it there, with no round trip per event.
//
//	go run ./demos/live -js demos/live/todo
//
// The app's directory is a Dang module defining `live`, a Runtime (see
// demos/html/html/component.dang). The server keeps each visitor's runtime,
// an immutable Dang value, and handles an event by binding it as `live` in a
// fresh session of the module and evaluating `live.fire(...)` there: the
// module, and every other visitor, keep their own.
//
// The commands a component's update issues (saving to localStorage, focusing
// an input) are performed by the page either way: the server sends them
// along with each view, and the page posts what a command returns back to
// /reply, which hands it to the runtime as `live.reply(...)`.
package main

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"html"
	"io"
	"log"
	"net/http"
	"strconv"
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
	flag.Parse()
	dir := flag.Arg(0)
	if dir == "" {
		dir = "demos/live/todo"
	}

	ctx := context.Background()
	start := time.Now()
	if *inBrowser {
		js, err := dang.CompileJS(ctx, dir, dang.JSOptions{})
		if err != nil {
			log.Fatalf("compiling %s to JS: %v", dir, err)
		}
		log.Printf("compiled %s to %d bytes of JS in %s", dir, len(js), time.Since(start).Round(time.Millisecond))
		log.Printf("serving on http://%s", *addr)
		log.Fatal(http.ListenAndServe(*addr, newJSServer(js)))
	}
	start = time.Now()
	mod, err := dang.LoadDir(ctx, dir, dang.LoadOptions{})
	if err != nil {
		log.Fatalf("loading %s: %v", dir, err)
	}
	defer mod.Close()
	log.Printf("loaded %s in %s", dir, time.Since(start).Round(time.Millisecond))

	log.Printf("serving on http://%s", *addr)
	log.Fatal(http.ListenAndServe(*addr, newServer(mod)))
}

type server struct {
	*http.ServeMux
	mod *dang.Module

	mu       sync.Mutex
	visitors map[string]*visitor
}

func newServer(mod *dang.Module) *server {
	srv := &server{ServeMux: http.NewServeMux(), mod: mod, visitors: map[string]*visitor{}}
	srv.HandleFunc("GET /{$}", srv.page)
	srv.HandleFunc("POST /event", srv.event)
	srv.HandleFunc("POST /reply", srv.reply)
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
	requests, err := evalString(r.Context(), session, "live.requests")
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
<div id="app" data-visitor="%s" data-requests="%s">%s</div>
<script>%s</script>
</body>
</html>
`, styleCSS, html.EscapeString(id), html.EscapeString(requests), view, clientJS)
}

// newJSServer serves an app compiled to JS: a page that loads it, which the
// client script runs in the browser.
func newJSServer(appJS string) http.Handler {
	mux := http.NewServeMux()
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
`, styleCSS, clientJS)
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

// update is what the server answers an event or a reply with: the view, and
// the commands the update issued, which the client performs (see
// Runtime.requests).
type update struct {
	HTML     string          `json:"html"`
	Requests json.RawMessage `json:"requests"`
}

// lookup finds the visitor a request names, answering it when there's none.
func (srv *server) lookup(w http.ResponseWriter, r *http.Request) *visitor {
	srv.mu.Lock()
	v := srv.visitors[r.URL.Query().Get("visitor")]
	srv.mu.Unlock()
	if v == nil {
		http.Error(w, "unknown visitor; reload the page", http.StatusGone)
	}
	return v
}

func (srv *server) event(w http.ResponseWriter, r *http.Request) {
	v := srv.lookup(w, r)
	if v == nil {
		return
	}
	var ev wireEvent
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&ev); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	srv.respond(w, r, v, fireSource(ev), ev.Type+" "+ev.Path)
}

// reply delivers the result of a command the client performed, as JSON.
func (srv *server) reply(w http.ResponseWriter, r *http.Request) {
	v := srv.lookup(w, r)
	if v == nil {
		return
	}
	id, err := strconv.Atoi(r.URL.Query().Get("id"))
	if err != nil {
		http.Error(w, "bad id: "+err.Error(), http.StatusBadRequest)
		return
	}
	result, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	srv.respond(w, r, v, replySource(id, string(result)), fmt.Sprintf("reply %d", id))
}

func (srv *server) respond(w http.ResponseWriter, r *http.Request, v *visitor, src, what string) {
	start := time.Now()
	view, requests, err := v.handle(r.Context(), srv.mod, src)
	if err != nil {
		log.Printf("%s: %v", what, err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	log.Printf("%s: %s", what, time.Since(start).Round(time.Microsecond))
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(update{HTML: view, Requests: json.RawMessage(requests)}) //nolint:errcheck
}

// fireSource is the snippet firing ev on the runtime. The event's strings go
// into it as literals that escape every character but letters, digits and
// spaces, so nothing the client sends can be anything but a string.
func fireSource(ev wireEvent) string {
	return fmt.Sprintf("live.fire(%d, %s, %s, value: %s, checked: %t, key: %s)",
		ev.Version, dangString(ev.Path), dangString(ev.Type), dangString(ev.Value), ev.Checked, dangString(ev.Key))
}

// replySource is the snippet delivering a command's result to the runtime.
func replySource(id int, result string) string {
	return fmt.Sprintf("live.reply(%d, %s)", id, dangString(result))
}

// handle evaluates src, a snippet returning the visitor's runtime after an
// event or a reply, in a session of its own, and returns the new runtime's
// view and requests.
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
	requests, err := evalString(ctx, session, "live.requests")
	if err != nil {
		return "", "", err
	}
	v.runtime = next
	return view, requests, nil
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
