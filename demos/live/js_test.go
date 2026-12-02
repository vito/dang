package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vito/dang/v2/pkg/dang"
)

// jsEvent is a DOM event as the client sends it.
type jsEvent = wireEvent

// jsScript is a run of an app: what its storage holds to begin with (JSON
// by key), and the events it's driven through.
type jsScript struct {
	Storage map[string]string `json:"storage"`
	Events  []jsEvent         `json:"events"`
}

// jsScripts are the runs each app goes through, by the server's runtime and
// by the app compiled to JS, which must render the same HTML after every
// event and reply, and perform the same commands. Both perform commands as
// testdata/replay.js does (see fakeHost): the apps load what they saved when
// they start, so a run's first event is in the view of the replies' version.
var jsScripts = map[string]jsScript{
	"todo": {Events: []jsEvent{
		{Version: 1, Path: "1.0", Type: "input", Value: `buy "milk" ${raise "x"} \ <b> ünïcødé 🎉`},
		{Version: 2, Path: "1", Type: "submit"},
		{Version: 3, Path: "1.0", Type: "input", Value: "  walk the dog  "},
		{Version: 4, Path: "1", Type: "submit"},
		{Version: 5, Path: "1.0", Type: "input", Value: "   "},
		{Version: 6, Path: "1", Type: "submit"},
		{Version: 7, Path: "2.0.0", Type: "change", Checked: true},
		{Version: 8, Path: "3.1.1", Type: "click"},
		{Version: 9, Path: "3.1.2", Type: "click"},
		{Version: 10, Path: "3.1.0", Type: "click"},
		{Version: 11, Path: "2.1.1", Type: "dblclick"},
		{Version: 12, Path: "9.9", Type: "click"},
		{Version: 13, Path: "3.1.0", Type: "click"},
		{Version: -1, Path: "3.1.0", Type: "click"},
		{Version: 13, Path: "3.2", Type: "click"},
		{Version: 14, Path: "2.0.2", Type: "click"},
		// From a view several versions old.
		{Version: 11, Path: "2.0.2", Type: "click"},
		// Clearing the done todo saves; clearing again, with none done,
		// changes nothing, and saves nothing.
		{Version: 13, Path: "3.2", Type: "click"},
		{Version: 14, Path: "3.2", Type: "click"},
	}},
	"counters": {
		Storage: map[string]string{"counter:pears": "5"},
		Events: []jsEvent{
			{Version: 2, Path: "1.1.0.2", Type: "click"},
			{Version: 3, Path: "1.1.0.2", Type: "click"},
			{Version: 4, Path: "1.0.0.0", Type: "click"},
			{Version: 5, Path: "2.0", Type: "input", Value: "plums"},
			{Version: 6, Path: "2", Type: "submit"},
			{Version: 8, Path: "1.2.0.2", Type: "click"},
			{Version: 9, Path: "2.0", Type: "input", Value: " "},
			{Version: 10, Path: "2", Type: "submit"},
			{Version: 11, Path: "1.2.0.0", Type: "click"},
		},
	},
}

// request is a command a runtime issued, as its requests list it.
type request struct {
	ID      int    `json:"id"`
	Module  string `json:"module"`
	Name    string `json:"name"`
	Args    string `json:"args"`
	Replies bool   `json:"replies"`
}

// fakeHost performs commands as testdata/replay.js does: storage in memory,
// and nothing to focus. It logs each call.
type fakeHost struct {
	storage map[string]string
	log     []string
}

// perform calls req's effect, returning its result as JSON.
func (h *fakeHost) perform(t *testing.T, req request) string {
	t.Helper()
	var args []json.RawMessage
	if err := json.Unmarshal([]byte(req.Args), &args); err != nil {
		t.Fatalf("%+v: %v", req, err)
	}
	h.log = append(h.log, fmt.Sprintf("%s.%s%s", req.Module, req.Name, req.Args))
	str := func(raw json.RawMessage) string {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			t.Fatalf("%+v: %v", req, err)
		}
		return s
	}
	switch req.Module + "." + req.Name {
	case "live/storage.load":
		if saved, ok := h.storage[str(args[0])]; ok {
			return saved
		}
		return "null"
	case "live/storage.save":
		h.storage[str(args[0])] = string(args[1])
		return "null"
	case "live/dom.focus":
		return "null"
	}
	t.Fatalf("no effect %s.%s", req.Module, req.Name)
	return ""
}

// serverRun drives the server's runtime through a run, performing its
// commands, returning the view after each event and reply (the initial view
// first) and the calls made.
func serverRun(t *testing.T, dir string, script jsScript) ([]string, []string) {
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
	requests, err := evalString(ctx, session, "live.requests")
	if err != nil {
		t.Fatal(err)
	}
	host := &fakeHost{storage: map[string]string{}}
	for k, v := range script.Storage {
		host.storage[k] = v
	}
	v := &visitor{runtime: runtime}
	views := []string{view}
	// Commands are performed in the order they're issued, and a reply's
	// before the next event.
	var drain func(requests string)
	drain = func(requests string) {
		var reqs []request
		if err := json.Unmarshal([]byte(requests), &reqs); err != nil {
			t.Fatalf("%v: %s", err, requests)
		}
		for _, req := range reqs {
			result := host.perform(t, req)
			if !req.Replies {
				continue
			}
			view, requests, err := v.handle(ctx, mod, replySource(req.ID, result))
			if err != nil {
				t.Fatalf("reply %+v: %v", req, err)
			}
			views = append(views, view)
			drain(requests)
		}
	}
	drain(requests)
	for _, ev := range script.Events {
		view, requests, err := v.handle(ctx, mod, fireSource(ev))
		if err != nil {
			t.Fatalf("%+v: %v", ev, err)
		}
		views = append(views, view)
		drain(requests)
	}
	return views, host.log
}

// jsRun drives the app compiled to JS through a run under node.
func jsRun(t *testing.T, node, dir string, script jsScript) ([]string, []string) {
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
	if script.Storage == nil {
		script.Storage = map[string]string{}
	}
	run, err := json.Marshal(script)
	if err != nil {
		t.Fatal(err)
	}
	runFile := filepath.Join(tmp, "run.json")
	if err := os.WriteFile(runFile, run, 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(node, "testdata/replay.js", bundle, runFile).Output()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			t.Fatalf("node: %v\n%s", err, ee.Stderr)
		}
		t.Fatal(err)
	}
	var result struct {
		Views []string `json:"views"`
		Log   []string `json:"log"`
	}
	if err := json.Unmarshal(out, &result); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return result.Views, result.Log
}

// TestJSMatchesServer checks that an app compiled to JS renders exactly
// what the server's runtime renders, and performs the same commands, event
// after event.
func TestJSMatchesServer(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	for app, script := range jsScripts {
		t.Run(app, func(t *testing.T) {
			want, wantLog := serverRun(t, app, script)
			got, gotLog := jsRun(t, node, app, script)
			if len(got) != len(want) {
				t.Fatalf("got %d views, want %d", len(got), len(want))
			}
			for i := range want {
				if got[i] != want[i] {
					t.Errorf("view %d differs:\n server: %s\n     js: %s", i, want[i], got[i])
				}
			}
			if strings.Join(gotLog, "\n") != strings.Join(wantLog, "\n") {
				t.Errorf("calls differ:\n server: %q\n     js: %q", wantLog, gotLog)
			}
		})
	}
}

// TestCommands checks the commands the apps issue, and what their replies
// do, on the server's runtime.
func TestCommands(t *testing.T) {
	t.Run("todo", func(t *testing.T) {
		views, log := serverRun(t, "todo", jsScripts["todo"])
		want := []string{
			`live/storage.load["todos"]`,
			`live/storage.save["todos",[{"id":1,"title":"buy \"milk\" ${raise \"x\"} \\ `,
			`live/dom.focus[".new-todo"]`,
		}
		for i, w := range want {
			if i >= len(log) || !strings.HasPrefix(log[i], w) {
				t.Fatalf("call %d: want %s..., got %q", i, w, log)
			}
		}
		saves := 0
		for _, call := range log {
			if strings.HasPrefix(call, "live/storage.save") {
				saves++
			}
		}
		// Two adds, a toggle, a double-click toggle, a removal and clearing
		// the done todo; the blank add, the filters, and clearing when none
		// is done save nothing.
		if saves != 6 {
			t.Errorf("%d saves, want 6: %q", saves, log)
		}
		contains(t, views[len(views)-1], `<span>0 items left</span>`)
	})

	t.Run("todo loads what it saved", func(t *testing.T) {
		views, _ := serverRun(t, "todo", jsScript{
			Storage: map[string]string{"todos": `[{"id":7,"title":"saved","done":true}]`},
			Events: []jsEvent{
				{Version: 1, Path: "1.0", Type: "input", Value: "next"},
				{Version: 2, Path: "1", Type: "submit"},
			},
		})
		contains(t, views[1], `data-version="1"`, `<li class="done">`, `>saved</label>`)
		// Ids go on from the saved ones.
		contains(t, views[len(views)-1], `>next</label>`, `<span>1 item left</span>`)
	})

	t.Run("counters", func(t *testing.T) {
		views, log := serverRun(t, "counters", jsScripts["counters"])
		contains(t, views[2], `data-version="2"`, `<span>apples: 0</span>`, `<span>pears: 5</span>`)
		contains(t, views[len(views)-1],
			`<span>apples: -1</span>`,
			`<span>pears: 7</span>`,
			`<span>plums: 0</span>`,
			`<p>Total: 6</p>`,
		)
		// Each counter loads its count when made, and saves it on change,
		// its commands forwarded through the list.
		contains(t, strings.Join(log, "\n"),
			`live/storage.load["counter:apples"]`,
			`live/storage.load["counter:pears"]`,
			`live/storage.save["counter:pears",7]`,
			`live/storage.load["counter:plums"]`,
			`live/storage.save["counter:plums",0]`,
		)
	})

	t.Run("server forwards commands", func(t *testing.T) {
		page, post := visitWithRequests(t, load(t, "todo"))
		contains(t, page, `data-requests="[{&#34;id&#34;:0,&#34;module&#34;:&#34;live/storage&#34;,&#34;name&#34;:&#34;load&#34;`)
		u := post("/reply?id=0", `[{"id":3,"title":"from the page","done":false}]`)
		contains(t, u.HTML, `data-version="1"`, `>from the page</label>`)
		if string(u.Requests) != "[]" {
			t.Errorf("loading issued %s", u.Requests)
		}
		post("/event", `{"version": 1, "path": "1.0", "type": "input", "value": "x"}`)
		u = post("/event", `{"version": 2, "path": "1", "type": "submit"}`)
		contains(t, string(u.Requests), `"module":"live/storage","name":"save"`, `"module":"live/dom","name":"focus"`)
		// A reply to nothing awaited changes nothing.
		if again := post("/reply?id=0", `null`); again.HTML != u.HTML || string(again.Requests) != "[]" {
			t.Errorf("a second reply changed the runtime: %+v", again)
		}
	})
}
