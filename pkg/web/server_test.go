package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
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

// commandsJSON is res's commands as they came, a JSON array.
func commandsJSON(t *testing.T, res response) string {
	t.Helper()
	cmds := make([]string, len(res.Commands))
	for i, c := range res.Commands {
		cmds[i] = string(c)
	}
	return "[" + strings.Join(cmds, ",") + "]"
}

// appDir is the directory of a demo app, by its path in demos/web: "todo".
func appDir(app string) string {
	return filepath.Join("..", "..", "demos", "web", app)
}

func load(t *testing.T, app string) *server {
	t.Helper()
	mod, err := dang.LoadDir(context.Background(), appDir(app), dang.LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mod.Close)
	return newServer(mod, app, styleCSS, "")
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
	contains(t, view, `<li class="done" data-dang-key="1">`, `<span>0 items left</span>`)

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
		return res.HTML, commandsJSON(t, res)
	}

	// The todos stored by an earlier visit come back as the answer to the
	// load, JSON text holding the stored string.
	stored, err := json.Marshal(`[{"id": 3, "title": "stored", "done": false}]`)
	if err != nil {
		t.Fatal(err)
	}
	view, cmds := post("/answer", wireAnswer{ID: 1, Result: `{"value":` + string(stored) + `}`})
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
		`{"id":2,"module":"dom","name":"focus","args":"{\"selector\":\".new-todo\"}","rendered":true}`,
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
	if err := json.Unmarshal([]byte(commandsJSON(t, res)), &cmds); err != nil {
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
		t.Errorf("saved %+v, want one todo titled %q, from %s", saved, title, commandsJSON(t, res))
	}
}

// Web's time commands go to the client like any others: the clock asks for
// the time (now) and arms a timer (after), and the client posts back their
// answers. Here the test is the client, answering with fixed times.
func TestClock(t *testing.T) {
	srv := load(t, "clock")
	page, _ := visit(t, srv)
	contains(t, page,
		`data-commands="[{&#34;id&#34;:1,&#34;module&#34;:&#34;time&#34;,&#34;name&#34;:&#34;now&#34;,&#34;args&#34;:&#34;{}&#34;}]"`,
		`<p class="face">…</p>`,
		`<span class="elapsed">0:00</span>`,
		`<p class="started">stopped</p>`,
	)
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
		return res.HTML, commandsJSON(t, res)
	}
	now := func(id int, time string, offset int) (string, string) {
		t.Helper()
		result, err := json.Marshal(map[string]any{"time": time, "offsetMinutes": offset})
		if err != nil {
			t.Fatal(err)
		}
		return post("/answer", wireAnswer{ID: id, Result: string(result)})
	}
	equal := func(got, want string) {
		t.Helper()
		if got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	}

	// The time comes in UTC and is shown on the visitor's clock, UTC-5;
	// the next tick is on the next second.
	view, cmds := now(1, "2026-11-28T14:03:11.250Z", -300)
	contains(t, view,
		`data-version="1"`,
		`<p class="time">09:03:11</p>`,
		`<p class="date">Saturday, November 28, 2026 (UTC-05:00)</p>`,
	)
	equal(cmds, `[{"id":2,"module":"time","name":"after","args":"{\"ms\":750}"}]`)

	// The timer asks for the time again, which ticks again.
	_, cmds = post("/answer", wireAnswer{ID: 2, Result: "null"})
	equal(cmds, `[{"id":3,"module":"time","name":"now","args":"{}"}]`)
	view, cmds = now(3, "2026-11-28T14:03:12.004Z", -300)
	contains(t, view, `data-version="3"`, `<p class="time">09:03:12</p>`)
	equal(cmds, `[{"id":4,"module":"time","name":"after","args":"{\"ms\":996}"}]`)

	// Starting the stopwatch asks when, and arms no other timer.
	_, cmds = post("/event", wireEvent{Version: 3, Path: "2.1", Type: "click"})
	equal(cmds, `[{"id":5,"module":"time","name":"now","args":"{}"}]`)
	view, cmds = now(5, "2026-11-28T14:03:12.500Z", -300)
	contains(t, view,
		`<button data-on="click" data-path="2.1">stop</button>`,
		`<button disabled data-on="click" data-path="2.2">reset</button>`,
		`<p class="started">started 0s ago</p>`,
	)
	equal(cmds, `[]`)

	// Ticks move it on, from the time each tick brings.
	_, cmds = post("/answer", wireAnswer{ID: 4, Result: "null"})
	equal(cmds, `[{"id":6,"module":"time","name":"now","args":"{}"}]`)
	view, _ = now(6, "2026-11-28T14:04:20Z", -300)
	contains(t, view,
		`<p class="time">09:04:20</p>`,
		`<span class="elapsed">1:07</span>`,
		`<p class="started">started 1m ago</p>`,
	)

	// A timer answered already changes nothing, nor sends anything.
	again, cmds := post("/answer", wireAnswer{ID: 4, Result: "null"})
	if again != view {
		t.Errorf("a second answer changed the view:\n%s", again)
	}
	equal(cmds, `[]`)

	// Stopping keeps what it ran, to the millisecond, and reset clears it.
	_, cmds = post("/event", wireEvent{Version: 7, Path: "2.1", Type: "click"})
	equal(cmds, `[{"id":8,"module":"time","name":"now","args":"{}"}]`)
	view, _ = now(8, "2026-11-28T14:04:21.499Z", -300)
	contains(t, view,
		`<span class="elapsed">1:08</span>`,
		`<button data-on="click" data-path="2.1">start</button>`,
		`<button data-on="click" data-path="2.2">reset</button>`,
		`<p class="started">stopped</p>`,
	)
	view, _ = post("/event", wireEvent{Version: 9, Path: "2.2", Type: "click"})
	contains(t, view, `<span class="elapsed">0:00</span>`)

	// The offset is whatever the client's clock says.
	_, cmds = post("/answer", wireAnswer{ID: 7, Result: "null"})
	equal(cmds, `[{"id":9,"module":"time","name":"now","args":"{}"}]`)
	view, _ = now(9, "2026-11-28T23:30:00Z", 60)
	contains(t, view,
		`<p class="time">00:30:00</p>`,
		`<p class="date">Sunday, November 29, 2026 (UTC+01:00)</p>`,
	)
}

// The server sends a query command (Web's fetch) from where the runtime
// is, when the client posts its id to /perform, and answers it with the
// response, which makes the message: a GraphQL error comes back as one too.
// A record of selections is one request, and andThen sends a second with
// what the first brought.
func TestQuery(t *testing.T) {
	r := serverRunOf(t, searchScript)
	log := strings.Join(r.host.log, "\n")
	contains(t, log,
		`<h1>John Doe on 1.0.0</h1>`,
		`<p class="team">Jane Smith reports to John Doe</p>`,
		`<p>7 found</p>`,
		`<li>user: John Doe (active)</li>`,
		`<li>post: Second Post by Jane Smith</li>`,
		`<p class="error">Failed: this field always fails</p>`,
		`<ul class="posts"><li>First Post</li><li>Third Post</li></ul>`,
		// The first query, three root fields: the fragment Greeting's two,
		// spread first.
		`cmd graphql.query {"api":"Test","query":"query Query { f0: primaryUser { name } f1: serverInfo { version users: totalUsers } f2: secondaryUser { id } }","variables":{},"operationName":"Query"}`,
		// The one andThen sent with its answer, its argument a variable.
		`cmd graphql.query {"api":"Test","query":"query Query($v0: ID!) { f0: user(id: $v0) { name manager { name } } }","variables":{"v0":"User:2"},"operationName":"Query"}`,
	)
	// Each query command is one request: the load's two (the second
	// chained on the first), a page of posts, the search, the failing
	// chain's two, and the next page.
	if want := []int{1, 1, 1, 1, 1, 1, 1}; !slices.Equal(r.performed, want) {
		t.Errorf("requests per query: got %v, want %v", r.performed, want)
	}
}

// A query command is the server's to answer (see perform): a client
// answering one itself, with data of its own making, is refused, since a
// chained query's arguments may be made of it.
func TestQueryAnswersRefused(t *testing.T) {
	ctx := context.Background()
	mod, err := dang.LoadDir(ctx, appDir("search"), dang.LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mod.Close)
	v, err := newVisitor(ctx, mod)
	if err != nil {
		t.Fatal(err)
	}
	contains(t, commandsJSON(t, v.take()), `{"id":1,"module":"graphql","name":"query"`)
	forged := `{"data": {"f0": {"name": "x"}, "f1": {"version": "x", "users": 1}, "f2": {"id": "User:forged"}}}`
	if _, err := v.answer(ctx, mod, "", wireAnswer{ID: 1, Result: forged}); err == nil || !strings.Contains(err.Error(), "which the server answers") {
		t.Errorf("answering a query: got %v, want it refused", err)
	}
}

// Unlike a notification, discarded work needs an answer at every stage.
// Inspect the actual visitor too: no visible message would also be consistent
// with simply dropping the answer and leaking the command.
func TestVisitorDiscard(t *testing.T) {
	dir := writeApp(t, map[string]string{"app/main.dang": `import HTML
import Web

type App implements Component[String!] {
  update(msg: String!): App! {
    if (msg != "start") { raise "unexpected message" }
    emit focus("#target").andThen { ok => saveItem("key", "private") }.discard
    emit saveItem("other", "private").discard
    self
  }
  view: View[String!]! { input(id: "target") }
}
let app = start(App, init: "start")
`})
	ctx := context.Background()
	mod, err := dang.LoadDir(ctx, dir, dang.LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mod.Close)
	v, err := newVisitor(ctx, mod)
	if err != nil {
		t.Fatal(err)
	}
	initial := v.take()
	answer := func(key string, id int, result, pending string) *response {
		t.Helper()
		r, err := v.answer(ctx, mod, key, wireAnswer{ID: id, Result: result})
		if err != nil {
			t.Fatal(err)
		}
		if !r.Unchanged || r.HTML != initial.HTML {
			t.Fatal("rendered on discard")
		}
		v.mu.Lock()
		defer v.mu.Unlock()
		ids, _, err := v.evalLocked(ctx, mod, call{src: "JSON.encode(app.pending.map { p => p.id })"})
		if err != nil {
			t.Fatal(err)
		}
		if got := ids.(dang.StringValue).Val; got != pending {
			t.Fatalf("pending %s, want %s", got, pending)
		}
		return r
	}
	const ok = `{"value":true}`
	const denied = `{"error":{"name":"QuotaExceededError","message":"private"}}`
	first := answer("a", 1, ok, "[2,3]")
	contains(t, commandsJSON(t, *first), `"id":3,"module":"storage","name":"save"`)
	if len(first.Reports) != 0 || len(first.Commands) != 1 {
		t.Fatal("unexpected first completion")
	}
	if again := answer("a", 1, ok, "[2,3]"); again != first {
		t.Fatal("lost reply was not replayed")
	}
	if r := answer("b", 2, ok, "[3]"); len(r.Reports) != 0 || len(r.Commands) != 0 {
		t.Fatal("unexpected success report")
	}
	if r := answer("c", 3, denied, "[]"); !slices.Equal(r.Reports, []string{"discarded task failed: storage.save"}) || len(r.Commands) != 0 {
		t.Fatal("expected one sanitized report")
	}
	if r := answer("d", 3, denied, "[]"); len(r.Reports) != 0 || len(r.Commands) != 0 {
		t.Fatal("duplicate report")
	}
}

// A visitor holds no more for having sent many messages, whatever commands
// they emit: neither a view, nor what a command's block sees, outlives its use.
func TestVisitorMemory(t *testing.T) {
	loads := writeApp(t, map[string]string{"app/main.dang": `import HTML
import Web

type Load {}
type Loaded { value: String }
union Msg = Load | Loaded

type App implements Component[Msg!] {
  loaded: Int! = 0

  update(msg: Msg!): App! {
    case (msg) {
      l: Load! => { emit loadItem("K").attempt(onSuccess: { v => Loaded(v) }, onError: { e => raise e }) }
      l: Loaded! => {
        loaded += 1
        emit loadItem("K").attempt(onSuccess: { v => Loaded(v) }, onError: { e => raise e }).map { m => m }
      }
    }
    self
  }

  view: View[Msg!]! {
    button("loaded ${loaded}", onClick: Load)
  }
}

let app = start(App, init: Load)
`})
	ctx := context.Background()
	for _, test := range []struct {
		name, dir string
		// next is the call after res, the reply showing the given version.
		next func(version int, res *response) call
	}{
		{"events", appDir("counters"), func(version int, _ *response) call {
			return fireCall(wireEvent{Version: version, Path: "1.0.0.2", Type: "click"})
		}},
		{"sources", writeApp(t, sourceFiles), func(_ int, _ *response) call {
			return call{src: "app.deliver(1, arg0)", args: []string{`[{"kind":"event","data":"one"},{"kind":"event","data":"two"}]`}}
		}},
		{"answers", loads, func(_ int, res *response) call {
			var cmd wireCommand
			if err := json.Unmarshal(res.Commands[0], &cmd); err != nil {
				t.Fatal(err)
			}
			return answerCall(wireAnswer{ID: cmd.ID, Result: `{"value":null}`})
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			mod, err := dang.LoadDir(ctx, test.dir, dang.LoadOptions{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(mod.Close)
			v, err := startVisitor(ctx, mod, hasSources(mod.Checked()))
			if err != nil {
				t.Fatal(err)
			}
			heap := func() int {
				runtime.GC()
				runtime.GC()
				var m runtime.MemStats
				runtime.ReadMemStats(&m)
				return int(m.HeapAlloc) >> 10
			}
			start := v.take()
			res := &start
			var before int
			for version := range 300 {
				if version == 100 {
					before = heap()
				}
				res, err = v.handle(ctx, mod, "", test.next(version, res).keeping(wireViews{[]int{version}}))
				if err != nil {
					t.Fatal(err)
				}
				// The counters save after every click. As on the page, consume
				// the acknowledgement before testing what the visitor retains.
				if test.name == "events" {
					var cmd wireCommand
					if err := json.Unmarshal(res.Commands[0], &cmd); err != nil {
						t.Fatal(err)
					}
					res, err = v.answer(ctx, mod, "", wireAnswer{ID: cmd.ID, Result: `{"value":true}`})
					if err != nil {
						t.Fatal(err)
					}
					if !res.Unchanged || len(res.Reports) != 0 {
						t.Fatal("unexpected save outcome")
					}
				}
			}
			contains(t, res.HTML, `data-version="300"`)
			if grew := heap() - before; grew > 2<<10 {
				t.Errorf("200 messages grew the heap by %d KB", grew)
			}
			runtime.KeepAlive(v)
		})
	}
}

// A client has the server keep two views at most, however many it names.
func TestKeepingFewViews(t *testing.T) {
	for want, views := range map[string][]int{
		"app.keep([])":     nil,
		"app.keep([1])":    {1},
		"app.keep([1, 2])": {1, 2, 3, 4},
	} {
		if got := (call{src: "app"}).keeping(wireViews{views}).src; got != want {
			t.Errorf("naming %v: got %s, want %s", views, got, want)
		}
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
