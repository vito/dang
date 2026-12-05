package live

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vito/dang/v2/pkg/dang"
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
	if js := get(t, host, "/app.js", "text/javascript"); !exportsLive(js) {
		t.Errorf("app.js doesn't export live:\n%s", js[max(0, len(js)-500):])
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
	host := newHost(t, "../ghdash", Options{Server: true})
	want, err := os.ReadFile(filepath.Join(appDir("../ghdash"), "style.css"))
	if err != nil {
		t.Fatal(err)
	}
	if got := get(t, host, "/style.css", "text/css"); got != string(want) {
		t.Errorf("style.css isn't ghdash's")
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

// A directory defining no live is refused, saying what to define.
func TestHostNoLive(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "main.dang"), []byte("let greeting = \"hi\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, server := range []bool{false, true} {
		_, err := NewHost(context.Background(), dir, Options{Server: server, Logf: t.Logf})
		if err == nil || !strings.Contains(err.Error(), "doesn't define live") {
			t.Errorf("server %t: got %v, want a missing live", server, err)
		}
	}
}

// writeApp writes files, by slash-separated path, under a fresh directory,
// returning it.
func writeApp(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// usersApp is an app over a library, Users, shared with scripts: the
// library reads GraphQL in one function, for them, and exports the query as
// data in another, for either. update runs the given statement.
func usersApp(t *testing.T, update string) string {
	t.Helper()
	schema, err := filepath.Abs(filepath.Join("..", "..", "tests", "gqlserver", "schema.graphqls"))
	if err != nil {
		t.Fatal(err)
	}
	test := "[imports.Test]\nschema = " + strconv.Quote(filepath.ToSlash(schema)) + "\n"
	return filepath.Join(writeApp(t, map[string]string{
		"users/dang.toml": test,
		"users/users.dang": `import Test

# For a script: it reads where it is called, and waits.
pub namesNow: [String!]! {
  users.{{name}}.map { u => u.name }
}

# For an app, or a script: the query, as data.
pub names = GraphQL.query { users.{{name}} }
`,
		// The host sends the app's queries with the app's own imports.
		"app/dang.toml": test + "\n[imports.Users]\npath = \"../users\"\n",
		"app/main.dang": `import HTML
import Live
import Users

type App implements Component[String!] {
  names: [String!]! = []

  update(msg: String!): App! {
    ` + update + `
    self
  }

  view: Node[String!]! { p(names.join(", ")) }
}

let live = start(App, init: "load")
`,
	}), "app")
}

// What a live app runs can't wait for GraphQL: a library function reading
// it, called from update, is refused by either host with one error, which
// says how update gets there. It is the checker's, so the app never gets to
// run on the server with the read inside update, nor to the JS backend.
func TestHostRefusesWaiting(t *testing.T) {
	dir := usersApp(t, "names = Users.namesNow")
	const want = "this reaches GraphQL outside a query block (`App.update` → `Users.namesNow` (users/users.dang:4) → reads `users.{{…}}`), but this module's `live` is compiled to JS, or run by a host, where code can't wait for a response"
	var errs []string
	for _, server := range []bool{false, true} {
		_, err := NewHost(context.Background(), dir, Options{Server: server, Logf: t.Logf})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("server %t: got %v, want %s", server, err, want)
		}
		if !strings.Contains(err.Error(), "names = Users.namesNow") {
			t.Errorf("server %t: the error doesn't show the call:\n%v", server, err)
		}
		errs = append(errs, errors.Unwrap(err).Error())
	}
	if errs[0] != errs[1] {
		t.Errorf("the hosts report different errors:\n%s\n\n%s", errs[0], errs[1])
	}
}

// The same library's query, as data, is the app's to fetch: either host
// serves it, the JS one holding its pages to the library's document.
func TestHostFetchesLibraryQuery(t *testing.T) {
	dir := usersApp(t, `if (msg == "load") {
      emit fetch(Users.names).map { us => us.map { u => u.name }.join(",") }
    } else {
      names = msg.split(",")
    }`)
	for _, server := range []bool{false, true} {
		host, err := NewHost(context.Background(), dir, Options{Server: server, Logf: t.Logf})
		if err != nil {
			t.Fatalf("server %t: %v", server, err)
		}
		t.Cleanup(host.Close)
		get(t, host, "/", "text/html")
	}
	queries := &dang.QueryManifest{}
	if _, err := dang.CompileJS(context.Background(), dir, dang.JSOptions{Queries: queries}); err != nil {
		t.Fatal(err)
	}
	if !queries.Allows("Test", `query Query { f0: users { name } }`) {
		t.Errorf("the library's query isn't one of the app's: %v", queries.Documents)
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
