package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/vito/dang/v2/pkg/dang"
)

// visit loads the app in dir and opens a page of it, returning a function
// that sends that page's runtime an event as JSON and returns the new view.
func visit(t *testing.T, dir string) (string, func(event string) string) {
	t.Helper()
	mod, err := dang.LoadDir(context.Background(), dir, dang.LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mod.Close)
	srv := newServer(mod)

	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /: %d %s", rec.Code, rec.Body)
	}
	page := rec.Body.String()
	id := regexp.MustCompile(`data-visitor="([0-9a-f]+)"`).FindStringSubmatch(page)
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
		return rec.Body.String()
	}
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
	page, send := visit(t, "todo")
	contains(t, page, `<span>0 items left</span>`, `<form data-on="submit" data-path="1">`)

	// What the client sends is only ever a string to Dang.
	tricky := `buy \"milk\" ${raise \"x\"} \\ <b>`
	send(`{"path": "1.0", "type": "input", "value": "` + tricky + `"}`)
	view := send(`{"path": "1", "type": "submit"}`)
	contains(t, view,
		`<label data-on="dblclick" data-path="2.0.1">buy "milk" ${raise "x"} \ &lt;b&gt;</label>`,
		`<span>1 item left</span>`,
		`<input value="" placeholder="What needs doing?"`,
	)

	view = send(`{"path": "2.0.0", "type": "change", "checked": true}`)
	contains(t, view, `<li class="done">`, `<span>0 items left</span>`)

	view = send(`{"path": "3.1.1", "type": "click"}`)
	contains(t, view, `<ul class="todo-list"></ul>`, `<button class="selected" data-on="click" data-path="3.1.1">active</button>`)

	// Events nothing handles change nothing.
	if again := send(`{"path": "9.9", "type": "click"}`); again != view {
		t.Errorf("unhandled event changed the view:\n%s", again)
	}
}

func TestCounters(t *testing.T) {
	_, send := visit(t, "counters")
	send(`{"path": "1.1.0.2", "type": "click"}`)
	send(`{"path": "1.1.0.2", "type": "click"}`)
	send(`{"path": "1.0.0.0", "type": "click"}`)
	send(`{"path": "2.0", "type": "input", "value": "plums"}`)
	send(`{"path": "2", "type": "submit"}`)
	view := send(`{"path": "1.2.0.2", "type": "click"}`)
	contains(t, view,
		`<span>apples: -1</span>`,
		`<span>pears: 2</span>`,
		`<span>plums: 1</span>`,
		`<p>Total: 2</p>`,
	)
}

func TestVisitorsAreIndependent(t *testing.T) {
	mod, err := dang.LoadDir(context.Background(), "counters", dang.LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mod.Close)
	srv := newServer(mod)
	ids := make([]string, 2)
	for i := range ids {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
		ids[i] = regexp.MustCompile(`data-visitor="([0-9a-f]+)"`).FindStringSubmatch(rec.Body.String())[1]
	}
	click := func(id string) string {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest("POST", "/event?visitor="+id, strings.NewReader(`{"path": "1.0.0.2", "type": "click"}`)))
		return rec.Body.String()
	}
	click(ids[0])
	contains(t, click(ids[0]), `<span>apples: 2</span>`)
	contains(t, click(ids[1]), `<span>apples: 1</span>`)
}
