package web

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/vito/dang/v2/tests/gqlserver"
)

// These are Go tests as embedding is a Go API: an fs.FS in, client.js's posts
// carried to it.

// embeddedRun loads the main.dang of script's app as an embedder does,
// from an FS with the test GraphQL server in-process as Demo, and drives it
// through the script's events, returning the host's log.
func embeddedRun(t *testing.T, script jsScript) []string {
	t.Helper()
	ctx := context.Background()
	src, err := os.ReadFile(filepath.Join(appDir(script.app), "main.dang"))
	if err != nil {
		t.Fatal(err)
	}
	demo, err := gqlserver.ImportConfig("Demo")
	if err != nil {
		t.Fatal(err)
	}
	app, err := LoadApp(ctx, fstest.MapFS{"app/main.dang": {Data: src}}, "app", demo)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Close)
	visit, start, err := app.Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// What the server would have sent the client.
	wire := func(u Update, err error) response {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		res := response{HTML: u.HTML}
		if err := json.Unmarshal([]byte(u.Commands), &res.Commands); err != nil {
			t.Fatal(err)
		}
		return res
	}
	host := newFakeHost(script.storage, script.clock)
	host.answer = func(id int, result string) response {
		t.Helper()
		return wire(visit.Answer(ctx, "", Answer{ID: id, Result: result}))
	}
	host.perform = func(id int) response {
		t.Helper()
		if err := visit.Perform(ctx, id); err != nil {
			t.Fatalf("perform %d: %v", id, err)
		}
		return wire(visit.Sync(ctx, "", nil))
	}
	host.render(t, wire(start, nil))
	for _, ev := range script.events {
		host.render(t, wire(visit.Event(ctx, "", Event{
			Version: ev.Version, Path: ev.Path, Type: ev.Type,
			Value: ev.Value, Checked: ev.Checked, Key: ev.Key,
		})))
	}
	return host.log
}

// An embedded app is the server's: each tutorial step, run in-process from
// its source with an in-process GraphQL server, renders and sends what it
// does on the server.
func TestEmbeddedIsTheServer(t *testing.T) {
	for _, name := range []string{"tutorial 1", "tutorial 2", "tutorial 3"} {
		t.Run(name, func(t *testing.T) {
			script := tutorialScripts[name]
			got := embeddedRun(t, script)
			want := serverLog(t, script)
			if !slices.Equal(got, want) {
				t.Errorf("embedded:\n%s\n\nserver:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
		})
	}
}

// An app that doesn't check, doesn't define app, or defines one a host can't
// run, isn't loaded.
func TestEmbeddedRefuses(t *testing.T) {
	ctx := context.Background()
	for src, want := range map[string]string{
		"import HTML\nimport Web\nlet app = start(Nope)\n": "Nope",
		"let x = 1\n":     "doesn't define app",
		"let app = 1\n":   "not a Runtime",
		"let app: = 1 \n": "main.dang:1",
	} {
		_, err := LoadApp(ctx, fstest.MapFS{"app/main.dang": {Data: []byte(src)}}, "app")
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, want an error with %q", src, err, want)
		}
	}
}

// Each app has the GraphQL imports it is given: a query's request goes to
// the client of its import, once, and what it answers comes with the next
// step.
func TestEmbeddedQueriesItsImports(t *testing.T) {
	ctx := context.Background()
	src, err := os.ReadFile(filepath.Join(appDir("../tutorial/2-query"), "main.dang"))
	if err != nil {
		t.Fatal(err)
	}
	fsys := fstest.MapFS{"app/main.dang": {Data: src}}
	demo, err := gqlserver.ImportConfig("Demo")
	if err != nil {
		t.Fatal(err)
	}
	app, err := LoadApp(ctx, fsys, "app", demo)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	visit, start, err := app.Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	contains(t, start.Commands, `"module":"graphql","name":"query"`)
	// A client can't answer the query itself.
	if _, err := visit.Answer(ctx, "", Answer{ID: 1, Result: `{"data":{"f0":[]}}`}); err == nil {
		t.Error("a query answered by the client")
	}
	if err := visit.Perform(ctx, 1); err != nil {
		t.Fatal(err)
	}
	u, err := visit.Sync(ctx, "a.1", nil)
	if err != nil {
		t.Fatal(err)
	}
	contains(t, u.HTML, "<li>John Doe</li><li>Jane Smith</li>")
	// Asked again, nothing is sent: the command is answered.
	if err := visit.Perform(ctx, 1); err != nil {
		t.Errorf("performing again: %v", err)
	}
	if again, err := visit.Sync(ctx, "a.2", nil); err != nil || again.HTML != u.HTML {
		t.Errorf("after performing again: %v, %q", err, again.HTML)
	}
}

// An event posted again by its key is handled once, and one from a view the
// page says it still shows goes to that view's handler.
func TestEmbeddedPosts(t *testing.T) {
	ctx := context.Background()
	app, err := LoadApp(ctx, os.DirFS(appDir("../tutorial/1-component")), ".")
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	visit, _, err := app.Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	typed := Event{Path: "0.0", Type: "input", Value: "Ada", Views: []int{0}}
	first, err := visit.Event(ctx, "a.1", typed)
	if err != nil {
		t.Fatal(err)
	}
	again, err := visit.Event(ctx, "a.1", typed)
	if err != nil || again != first {
		t.Errorf("posted again: %+v %v, want %+v", again, err, first)
	}
	contains(t, first.HTML, `data-version="1"`, "Ada")
	for i, post := range []string{"a.2", "a.3"} {
		// Both from the page as it loaded, which the first's post said.
		typed.Value = strings.Repeat("x", i+1)
		u, err := visit.Event(ctx, post, typed)
		if err != nil {
			t.Fatal(err)
		}
		contains(t, u.HTML, `value="`+typed.Value+`"`)
	}
}
