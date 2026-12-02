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
// page's runtime an event as JSON and returns the new view. Nothing performs
// the commands the runtime issues, as if the page had none of the effects
// they name.
func visit(t *testing.T, srv *server) (string, func(event string) string) {
	t.Helper()
	page, post := visitWithRequests(t, srv)
	return page, func(event string) string {
		t.Helper()
		return post("/event", event).HTML
	}
}

// visitWithRequests is visit, sending anything a page sends (an event to
// /event, a reply to /reply?id=...) and returning the whole answer.
func visitWithRequests(t *testing.T, srv *server) (string, func(path, body string) update) {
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
	return page, func(path, body string) update {
		t.Helper()
		sep := "?"
		if strings.Contains(path, "?") {
			sep = "&"
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest("POST", path+sep+"visitor="+id[1], strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s %s: %d %s", path, body, rec.Code, rec.Body)
		}
		var u update
		if err := json.Unmarshal(rec.Body.Bytes(), &u); err != nil {
			t.Fatalf("%s %s: %v: %s", path, body, err, rec.Body)
		}
		return u
	}
}

func load(t *testing.T, dir string) *server {
	t.Helper()
	mod, err := dang.LoadDir(context.Background(), dir, dang.LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mod.Close)
	return newServer(mod)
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

func TestVisitorsAreIndependent(t *testing.T) {
	srv := load(t, "counters")
	_, first := visit(t, srv)
	_, second := visit(t, srv)
	first(`{"version": 0, "path": "1.0.0.2", "type": "click"}`)
	contains(t, first(`{"version": 1, "path": "1.0.0.2", "type": "click"}`), `<span>apples: 2</span>`)
	contains(t, second(`{"version": 0, "path": "1.0.0.2", "type": "click"}`), `<span>apples: 1</span>`)
}
