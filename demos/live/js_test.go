package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/vito/dang/v2/pkg/dang"
)

// jsEvent is a DOM event as the client sends it.
type jsEvent = wireEvent

// jsScripts are event sequences each app is driven through, by the server's
// runtime and by the app compiled to JS, which must render the same HTML
// after every event.
var jsScripts = map[string][]jsEvent{
	"todo": {
		{Version: 0, Path: "1.0", Type: "input", Value: `buy "milk" ${raise "x"} \ <b> ünïcødé 🎉`},
		{Version: 1, Path: "1", Type: "submit"},
		{Version: 2, Path: "1.0", Type: "input", Value: "  walk the dog  "},
		{Version: 3, Path: "1", Type: "submit"},
		{Version: 4, Path: "1.0", Type: "input", Value: "   "},
		{Version: 5, Path: "1", Type: "submit"},
		{Version: 6, Path: "2.0.0", Type: "change", Checked: true},
		{Version: 7, Path: "3.1.1", Type: "click"},
		{Version: 8, Path: "3.1.2", Type: "click"},
		{Version: 9, Path: "3.1.0", Type: "click"},
		{Version: 10, Path: "2.1.1", Type: "dblclick"},
		{Version: 11, Path: "9.9", Type: "click"},
		{Version: 12, Path: "3.1.0", Type: "click"},
		{Version: -1, Path: "3.1.0", Type: "click"},
		{Version: 12, Path: "3.2", Type: "click"},
		{Version: 13, Path: "2.0.2", Type: "click"},
		// From a view several versions old.
		{Version: 10, Path: "2.0.2", Type: "click"},
	},
	"counters": {
		{Version: 0, Path: "1.1.0.2", Type: "click"},
		{Version: 1, Path: "1.1.0.2", Type: "click"},
		{Version: 2, Path: "1.0.0.0", Type: "click"},
		{Version: 3, Path: "2.0", Type: "input", Value: "plums"},
		{Version: 4, Path: "2", Type: "submit"},
		{Version: 5, Path: "1.2.0.2", Type: "click"},
		{Version: 6, Path: "2.0", Type: "input", Value: " "},
		{Version: 7, Path: "2", Type: "submit"},
		{Version: 8, Path: "1.2.0.0", Type: "click"},
	},
}

// serverViews drives the server's runtime through events, returning the
// view after each (the initial view first).
func serverViews(t *testing.T, dir string, events []jsEvent) []string {
	t.Helper()
	ctx := context.Background()
	mod, err := dang.LoadDir(ctx, dir, dang.LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mod.Close)
	session, err := mod.NewSession(ctx)
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := eval(ctx, session, "live")
	if err != nil {
		t.Fatal(err)
	}
	view, err := evalString(ctx, session, "live.html")
	if err != nil {
		t.Fatal(err)
	}
	v := &visitor{runtime: runtime}
	views := []string{view}
	for _, ev := range events {
		src := fmt.Sprintf("live.fire(%d, %s, %s, value: %s, checked: %t, key: %s)",
			ev.Version, dangString(ev.Path), dangString(ev.Type), dangString(ev.Value), ev.Checked, dangString(ev.Key))
		view, err := v.handle(ctx, mod, src)
		if err != nil {
			t.Fatalf("%+v: %v", ev, err)
		}
		views = append(views, view)
	}
	return views
}

// jsViews drives the app compiled to JS through events under node.
func jsViews(t *testing.T, node, dir string, events []jsEvent) []string {
	t.Helper()
	js, err := dang.CompileJS(context.Background(), dir, dang.JSOptions{})
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	bundle := filepath.Join(tmp, "app.js")
	if err := os.WriteFile(bundle, []byte(js), 0o644); err != nil {
		t.Fatal(err)
	}
	evs, err := json.Marshal(events)
	if err != nil {
		t.Fatal(err)
	}
	eventsFile := filepath.Join(tmp, "events.json")
	if err := os.WriteFile(eventsFile, evs, 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(node, "testdata/replay.js", bundle, eventsFile).Output()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			t.Fatalf("node: %v\n%s", err, ee.Stderr)
		}
		t.Fatal(err)
	}
	var views []string
	if err := json.Unmarshal(out, &views); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return views
}

// TestJSMatchesServer checks that an app compiled to JS renders exactly
// what the server's runtime renders, event after event.
func TestJSMatchesServer(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	for app, events := range jsScripts {
		t.Run(app, func(t *testing.T) {
			want := serverViews(t, app, events)
			got := jsViews(t, node, app, events)
			if len(got) != len(want) {
				t.Fatalf("got %d views, want %d", len(got), len(want))
			}
			for i := range want {
				if got[i] != want[i] {
					t.Errorf("view %d differs:\n server: %s\n     js: %s", i, want[i], got[i])
				}
			}
		})
	}
}
