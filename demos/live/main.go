// Command live serves a Dang component over HTTP, LiveView-style: each visitor
// gets their own runtime on the server, the browser sends it DOM events, and
// it answers with the view's new HTML, which a small script morphs into the
// page.
//
//	go run ./demos/live demos/live/todo
//	go run ./demos/live demos/live/counters
//
// The app's directory is a Dang module defining `live`, a Runtime (see
// demos/html/html/component.dang). Each visitor's runtime is a session of
// the module: an event rebinds the session's `live` to the runtime after it,
// so the module, and every other visitor, keep their own.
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
	"log"
	"net/http"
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
	flag.Parse()
	dir := flag.Arg(0)
	if dir == "" {
		dir = "demos/live/todo"
	}

	ctx := context.Background()
	start := time.Now()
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
	return srv
}

// A visitor is one page load's runtime: a session of the app's module.
type visitor struct {
	mu      sync.Mutex
	session *dang.Session
}

func (srv *server) page(w http.ResponseWriter, r *http.Request) {
	session, err := srv.mod.NewSession(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	v := &visitor{session: session}
	view, err := v.eval(r.Context(), "live.html")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	id := newID()
	srv.mu.Lock()
	srv.visitors[id] = v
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
<div id="app" data-visitor="%s">%s</div>
<script>%s</script>
</body>
</html>
`, styleCSS, html.EscapeString(id), view, clientJS)
}

// wireEvent is what the client sends for a DOM event.
type wireEvent struct {
	Path    string `json:"path"`
	Type    string `json:"type"`
	Value   string `json:"value"`
	Checked bool   `json:"checked"`
	Key     string `json:"key"`
}

func (srv *server) event(w http.ResponseWriter, r *http.Request) {
	srv.mu.Lock()
	v := srv.visitors[r.URL.Query().Get("visitor")]
	srv.mu.Unlock()
	if v == nil {
		http.Error(w, "unknown visitor; reload the page", http.StatusGone)
		return
	}
	var ev wireEvent
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&ev); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	// The event's fields go into the snippet as string literals that escape
	// every character but letters, digits and spaces, so nothing the client
	// sends can be anything but a string.
	src := fmt.Sprintf("live = live.fire(%s, %s, value: %s, checked: %t, key: %s)\nlive.html",
		dangString(ev.Path), dangString(ev.Type), dangString(ev.Value), ev.Checked, dangString(ev.Key))
	start := time.Now()
	view, err := v.eval(r.Context(), src)
	if err != nil {
		log.Printf("%s %s: %v", ev.Type, ev.Path, err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	log.Printf("%s %s: %s", ev.Type, ev.Path, time.Since(start).Round(time.Microsecond))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprint(w, view)
}

// eval runs a snippet in the visitor's session, returning its string result.
func (v *visitor) eval(ctx context.Context, src string) (string, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	snippet, err := v.session.Check(ctx, "", src)
	if err != nil {
		return "", err
	}
	val, err := snippet.Eval(ctx)
	if err != nil {
		return "", err
	}
	s, ok := val.(dang.StringValue)
	if !ok {
		return "", fmt.Errorf("expected a String, got %s", val)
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
