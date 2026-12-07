package live

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/vito/dang/v2/tests/gqlserver"
)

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
	host := newFakeHost(script.storage, script.clock)
	host.answer = func(id int, result string) (string, string) {
		t.Helper()
		u, err := visit.Answer(ctx, id, result)
		if err != nil {
			t.Fatalf("answer %d: %v", id, err)
		}
		return u.HTML, u.Commands
	}
	host.perform = func(id int) (string, string) {
		t.Helper()
		u, err := visit.Perform(ctx, id)
		if err != nil {
			t.Fatalf("perform %d: %v", id, err)
		}
		return u.HTML, u.Commands
	}
	host.render(t, start.HTML, start.Commands)
	for _, ev := range script.events {
		u, err := visit.Event(ctx, Event(ev))
		if err != nil {
			t.Fatalf("event %+v: %v", ev, err)
		}
		host.render(t, u.HTML, u.Commands)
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

// An app that doesn't check, or doesn't define live, isn't loaded.
func TestEmbeddedRefuses(t *testing.T) {
	ctx := context.Background()
	for src, want := range map[string]string{
		"import HTML\nimport Live\nlet live = start(Nope)\n": "Nope",
		"let x = 1\n": "doesn't define live",
	} {
		_, err := LoadApp(ctx, fstest.MapFS{"app/main.dang": {Data: []byte(src)}}, "app")
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, want an error with %q", src, err, want)
		}
	}
}

// Each app has the GraphQL imports it is given: a query's request goes to
// the client of its import, and an app given none can't send one.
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
	if _, err := visit.Answer(ctx, 1, `{"data":{"f0":[]}}`); err == nil {
		t.Error("a query answered by the client")
	}
	u, err := visit.Perform(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	contains(t, u.HTML, "<li>John Doe</li><li>Jane Smith</li>")
	// Asked again, nothing is sent: the command is answered.
	if again, err := visit.Perform(ctx, 1); err != nil || again.HTML != u.HTML {
		t.Errorf("performing again: %v, %q", err, again.HTML)
	}
}
