package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/vito/dang/v2/pkg/dang"
)

var visitorID = regexp.MustCompile(`data-visitor="([0-9a-f]+)"`)

// visit opens a page of srv, returning it and a function that sends the
// page's runtime an event as JSON and returns the new view.
func visit(t *testing.T, srv *server) (string, func(event string) string) {
	t.Helper()
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /: %d %s", rec.Code, rec.Body)
	}
	page := rec.Body.String()
	id := visitorID.FindStringSubmatch(page)
	if id == nil {
		t.Fatalf("no visitor in page:\n%s", page)
	}
	return page, func(event string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest("POST", "/event?visitor="+id[1], strings.NewReader(event)))
		if rec.Code != http.StatusOK {
			t.Fatalf("event %s: %d %s", event, rec.Code, rec.Body)
		}
		return decodeResponse(t, rec).HTML
	}
}

// decodeResponse decodes what the server answered an event or an answer
// with, which is all in the body: no header carries anything for the client.
func decodeResponse(t *testing.T, rec *httptest.ResponseRecorder) response {
	t.Helper()
	for name, values := range rec.Header() {
		if name != "Content-Type" {
			t.Errorf("unexpected header %s: %q", name, values)
		}
	}
	var res response
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("decoding %s: %v", rec.Body, err)
	}
	return res
}

func load(t *testing.T, dir string) *server {
	t.Helper()
	mod, err := dang.LoadDir(context.Background(), dir, dang.LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mod.Close)
	return newServer(mod, styleCSS)
}

func contains(t *testing.T, html string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(html, w) {
			t.Errorf("missing %q in:\n%s", w, html)
		}
	}
}

func TestTodo(t *testing.T) {
	page, send := visit(t, load(t, "todo"))
	contains(t, page, `data-version="0"`, `<span>0 items left</span>`, `<form data-on="submit" data-path="1">`)

	// What the client sends is only ever a string to Dang.
	tricky := `buy \"milk\" ${raise \"x\"} \\ <b>`
	send(`{"version": 0, "path": "1.0", "type": "input", "value": "` + tricky + `"}`)
	view := send(`{"version": 1, "path": "1", "type": "submit"}`)
	contains(t, view,
		`data-version="2"`,
		`<label data-on="dblclick" data-path="2.0.1">buy "milk" ${raise "x"} \ &lt;b&gt;</label>`,
		`<span>1 item left</span>`,
		`<input value="" placeholder="What needs doing?"`,
	)

	view = send(`{"version": 2, "path": "2.0.0", "type": "change", "checked": true}`)
	contains(t, view, `<li class="done">`, `<span>0 items left</span>`)

	view = send(`{"version": 3, "path": "3.1.1", "type": "click"}`)
	contains(t, view, `<ul class="todo-list"></ul>`, `<button class="selected" data-on="click" data-path="3.1.1">active</button>`)

	// Events nothing handles change nothing, nor do events from views the
	// runtime doesn't have.
	for _, ev := range []string{
		`{"version": 4, "path": "9.9", "type": "click"}`,
		`{"version": 5, "path": "3.1.0", "type": "click"}`,
		`{"version": -1, "path": "3.1.0", "type": "click"}`,
	} {
		if again := send(ev); again != view {
			t.Errorf("%s changed the view:\n%s", ev, again)
		}
	}
}

// Events sent before the page caught up go to the handlers of the view they
// were sent from: double-clicking a delete button deletes one todo, not the
// one that moved under the cursor.
func TestTodoEventsFromOlderViews(t *testing.T) {
	_, send := visit(t, load(t, "todo"))
	version := 0
	for _, title := range []string{"a", "b", "c"} {
		send(`{"version": ` + strconv.Itoa(version) + `, "path": "1.0", "type": "input", "value": "` + title + `"}`)
		send(`{"version": ` + strconv.Itoa(version+1) + `, "path": "1", "type": "submit"}`)
		version += 2
	}
	send(`{"version": 6, "path": "2.0.2", "type": "click"}`)
	view := send(`{"version": 6, "path": "2.0.2", "type": "click"}`)
	contains(t, view, `>b</label>`, `>c</label>`, `<span>2 items left</span>`)
}

func TestCounters(t *testing.T) {
	_, send := visit(t, load(t, "counters"))
	send(`{"version": 0, "path": "1.1.0.2", "type": "click"}`)
	send(`{"version": 1, "path": "1.1.0.2", "type": "click"}`)
	send(`{"version": 2, "path": "1.0.0.0", "type": "click"}`)
	send(`{"version": 3, "path": "2.0", "type": "input", "value": "plums"}`)
	send(`{"version": 4, "path": "2", "type": "submit"}`)
	view := send(`{"version": 5, "path": "1.2.0.2", "type": "click"}`)
	contains(t, view,
		`<span>apples: -1</span>`,
		`<span>pears: 2</span>`,
		`<span>plums: 1</span>`,
		`<p>Total: 2</p>`,
	)
}

// The server forwards the commands an app sends to the client, which
// performs them and posts back the answers: the page carries the ones the
// app starts with, and each response the ones its event or answer sent.
func TestCommands(t *testing.T) {
	srv := load(t, "todo")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	page := rec.Body.String()
	contains(t, page, `data-commands="[{&#34;id&#34;:1,&#34;module&#34;:&#34;storage&#34;,&#34;name&#34;:&#34;load&#34;`)
	id := visitorID.FindStringSubmatch(page)[1]
	post := func(route string, body any) (string, string) {
		t.Helper()
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest("POST", route+"?visitor="+id, strings.NewReader(string(b))))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s %s: %d %s", route, b, rec.Code, rec.Body)
		}
		res := decodeResponse(t, rec)
		return res.HTML, string(res.Commands)
	}

	// The todos stored by an earlier visit come back as the answer to the
	// load, JSON text holding the stored string.
	stored, err := json.Marshal(`[{"id": 3, "title": "stored", "done": false}]`)
	if err != nil {
		t.Fatal(err)
	}
	view, cmds := post("/answer", wireAnswer{ID: 1, Result: string(stored)})
	contains(t, view, `data-version="1"`, `>stored</label>`, `<span>1 item left</span>`)
	if cmds != "[]" {
		t.Errorf("loading sent commands: %s", cmds)
	}
	// An answer to a command answered already changes nothing.
	if again, _ := post("/answer", wireAnswer{ID: 1, Result: "null"}); again != view {
		t.Errorf("a second answer changed the view:\n%s", again)
	}

	// Adding a todo saves the list, numbering on from the stored ones, and
	// focuses the input.
	post("/event", wireEvent{Version: 1, Path: "1.0", Type: "input", Value: "new"})
	view, cmds = post("/event", wireEvent{Version: 2, Path: "1", Type: "submit"})
	contains(t, view, `>new</label>`, `<span>2 items left</span>`)
	contains(t, cmds,
		`{"id":2,"module":"dom","name":"focus","args":"{\"selector\":\".new-todo\"}"}`,
		`"module":"storage","name":"save","args":"{\"key\":\"todos\",\"value\":\"[{\\\"id\\\":3,\\\"title\\\":\\\"stored\\\",\\\"done\\\":false},{\\\"id\\\":4,\\\"title\\\":\\\"new\\\",\\\"done\\\":false}]\"}"`,
	)

	// What changes nothing sends nothing: the save and focus were performed
	// already, and must not be again.
	for _, noop := range []struct {
		route string
		body  any
	}{
		{"/answer", wireAnswer{ID: 1, Result: "null"}},
		{"/event", wireEvent{Version: 3, Path: "9.9", Type: "click"}},
		{"/event", wireEvent{Version: 99, Path: "1", Type: "submit"}},
	} {
		again, cmds := post(noop.route, noop.body)
		if again != view {
			t.Errorf("%s %+v changed the view:\n%s", noop.route, noop.body, again)
		}
		if cmds != "[]" {
			t.Errorf("%s %+v sent commands again: %s", noop.route, noop.body, cmds)
		}
	}
}

// Commands carry the app's text as it is: a title beyond ASCII is saved
// intact. (They once went in a header, which fetch reads as Latin-1.)
func TestCommandsKeepUnicode(t *testing.T) {
	srv := load(t, "todo")
	page, send := visit(t, srv)
	id := visitorID.FindStringSubmatch(page)[1]
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest("POST", "/answer?visitor="+id, strings.NewReader(`{"id": 1, "result": "null"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("answering the load: %d %s", rec.Code, rec.Body)
	}

	const title = "ünï 🎉"
	send(`{"version": 1, "path": "1.0", "type": "input", "value": "` + title + `"}`)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest("POST", "/event?visitor="+id, strings.NewReader(`{"version": 2, "path": "1", "type": "submit"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("submit: %d %s", rec.Code, rec.Body)
	}
	res := decodeResponse(t, rec)
	contains(t, res.HTML, ">"+title+"</label>")

	var cmds []struct {
		Module, Name, Args string
	}
	if err := json.Unmarshal(res.Commands, &cmds); err != nil {
		t.Fatal(err)
	}
	var saved []struct{ Title string }
	for _, c := range cmds {
		if c.Module+"."+c.Name != "storage.save" {
			continue
		}
		var args struct{ Value string }
		if err := json.Unmarshal([]byte(c.Args), &args); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(args.Value), &saved); err != nil {
			t.Fatal(err)
		}
	}
	if len(saved) != 1 || saved[0].Title != title {
		t.Errorf("saved %+v, want one todo titled %q, from %s", saved, title, res.Commands)
	}
}

func TestVisitorsAreIndependent(t *testing.T) {
	srv := load(t, "counters")
	_, first := visit(t, srv)
	_, second := visit(t, srv)
	first(`{"version": 0, "path": "1.0.0.2", "type": "click"}`)
	contains(t, first(`{"version": 1, "path": "1.0.0.2", "type": "click"}`), `<span>apples: 2</span>`)
	contains(t, second(`{"version": 0, "path": "1.0.0.2", "type": "click"}`), `<span>apples: 1</span>`)
}
