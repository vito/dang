package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// get serves a GET of path, failing unless it answers 200 with contentType.
func get(t *testing.T, h http.Handler, path, contentType string) string {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s: %d %s", path, rec.Code, rec.Body)
	}
	if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, contentType) {
		t.Errorf("GET %s: Content-Type %q, want %s", path, got, contentType)
	}
	return rec.Body.String()
}

func newHost(t *testing.T, app string, opts Options) *Host {
	t.Helper()
	opts.Logf = t.Logf
	host, err := NewHost(context.Background(), appDir(app), opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	return host
}

// Compiled to JS, the page loads the app and the client beside it, by
// paths relative to it.
func TestHostJS(t *testing.T) {
	host := newHost(t, "todo", Options{})
	page := get(t, host, "/", "text/html")
	contains(t, page,
		`<title>todo</title>`,
		`<link rel="stylesheet" href="style.css">`,
		`<div id="app"></div>`,
		`<script src="app.js"></script>`+"\n"+`<script src="client.js"></script>`,
	)
	if js := get(t, host, "/app.js", "text/javascript"); !strings.Contains(js, "\n  get app() {") {
		t.Errorf("app.js doesn't export app:\n%s", js[max(0, len(js)-500):])
	}
	if got := get(t, host, "/client.js", "text/javascript"); got != clientJS {
		t.Errorf("client.js isn't the client")
	}
	if got := get(t, host, "/style.css", "text/css"); got != styleCSS {
		t.Errorf("style.css isn't the default style")
	}
}

// On the server, the page holds the view, and loads the client.
func TestHostServer(t *testing.T) {
	host := newHost(t, "todo", Options{Server: true})
	page := get(t, host, "/", "text/html")
	contains(t, page,
		`<title>todo</title>`,
		`<link rel="stylesheet" href="style.css">`,
		`data-visitor="`,
		`<span>0 items left</span>`,
		`<script src="client.js"></script>`,
	)
	if strings.Contains(page, "app.js") {
		t.Errorf("the server's page loads app.js:\n%s", page)
	}
	get(t, host, "/client.js", "text/javascript")
	get(t, host, "/style.css", "text/css")
}

// An app's own style.css replaces the default.
func TestHostAppStyle(t *testing.T) {
	// The todo app, with a style.css of its own.
	dir := t.TempDir()
	for _, name := range []string{"dang.toml", "main.dang"} {
		src, err := os.ReadFile(filepath.Join(appDir("todo"), name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), src, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const want = "body { color: rebeccapurple; }\n"
	if err := os.WriteFile(filepath.Join(dir, "style.css"), []byte(want), 0o644); err != nil {
		t.Fatal(err)
	}
	host, err := NewHost(context.Background(), dir, Options{Server: true, Logf: t.Logf})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	if got := get(t, host, "/style.css", "text/css"); got != want {
		t.Errorf("style.css isn't the app's")
	}
}

// On a loopback address, the host answers no request naming another host,
// as a DNS-rebinding page's do, in either mode.
func TestHostRefusesOtherHosts(t *testing.T) {
	for _, server := range []bool{false, true} {
		host := newHost(t, "todo", Options{Server: server, Addr: "localhost:8080"})
		for _, name := range []string{"localhost:8080", "127.0.0.1:8080", "evil.example:8080"} {
			req := httptest.NewRequest("GET", "/", nil)
			req.Host = name
			rec := httptest.NewRecorder()
			host.ServeHTTP(rec, req)
			want := http.StatusOK
			if name == "evil.example:8080" {
				want = http.StatusForbidden
			}
			if rec.Code != want {
				t.Errorf("server %t, Host %s: %d, want %d", server, name, rec.Code, want)
			}
		}
	}
}

// A directory defining no app is refused, saying what to define.
func TestHostNoApp(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "main.dang"), []byte("let greeting = \"hi\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, server := range []bool{false, true} {
		_, err := NewHost(context.Background(), dir, Options{Server: server, Logf: t.Logf})
		if err == nil || !strings.Contains(err.Error(), "doesn't define app") {
			t.Errorf("server %t: got %v, want a missing app", server, err)
		}
	}
}

// The server forgets visitors idle too long, and the one idle longest when
// it keeps too many.
func TestVisitorsExpire(t *testing.T) {
	srv := load(t, "counters")
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	srv.now = func() time.Time { return now }
	srv.max = 2
	click := `{"version": 0, "path": "1.0.0.2", "type": "click"}`
	post := func(page string) int {
		t.Helper()
		id := visitorID.FindStringSubmatch(page)[1]
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest("POST", "/event?visitor="+id, strings.NewReader(click)))
		return rec.Code
	}

	first, _ := visit(t, srv)
	now = now.Add(time.Minute)
	second, _ := visit(t, srv)
	now = now.Add(time.Minute)
	// The first visitor is seen again, so the second is idle longest.
	if code := post(first); code != http.StatusOK {
		t.Fatalf("first: %d", code)
	}
	third, _ := visit(t, srv)
	if code := post(second); code != http.StatusGone {
		t.Errorf("second, beyond the limit: %d, want %d", code, http.StatusGone)
	}
	if code := post(third); code != http.StatusOK {
		t.Errorf("third: %d", code)
	}

	now = now.Add(visitorTTL + time.Second)
	if code := post(first); code != http.StatusGone {
		t.Errorf("first, idle too long: %d, want %d", code, http.StatusGone)
	}
}
