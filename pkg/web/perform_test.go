package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vito/dang/v2/pkg/dang"
)

// flight is a visitor of flightApp on the server, asking up for greetings,
// driven by the requests a client sends.
type flight struct {
	t  *testing.T
	up *upstream
	h  http.Handler
	id string
}

func newFlight(t *testing.T, timeout time.Duration) *flight {
	t.Helper()
	up := newUpstream(t)
	dir := flightApp(t, up)
	mod, err := dang.LoadDir(context.Background(), dir, dang.LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mod.Close)
	clients, stop, err := graphqlClients(context.Background(), dir, mod.Checked().Operations())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	srv := newServer(mod, "app", "")
	srv.clients, srv.timeout = clients, timeout
	return (&flight{t: t, up: up, h: srv}).visit()
}

// visit is another visitor of the same server.
func (f *flight) visit() *flight {
	f.t.Helper()
	page, _ := visit(f.t, f.h.(*server))
	other := *f
	other.id = visitorID.FindStringSubmatch(page)[1]
	return &other
}

func (f *flight) post(ctx context.Context, route string, body any) *httptest.ResponseRecorder {
	b, err := json.Marshal(body)
	if err != nil {
		f.t.Error(err)
	}
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, httptest.NewRequest("POST", route+"?visitor="+f.id, strings.NewReader(string(b))).WithContext(ctx))
	return rec
}

// send posts body, returning the view and the commands that came with it.
func (f *flight) send(route string, body any) (string, string) {
	f.t.Helper()
	rec := f.post(context.Background(), route, body)
	if rec.Code != http.StatusOK {
		f.t.Fatalf("%s %+v: %d %s", route, body, rec.Code, rec.Body)
	}
	res := decodeResponse(f.t, rec)
	return res.HTML, commandsJSON(f.t, res)
}

// ask types who and asks for a greeting, at the given version of the view,
// returning the query command's id.
func (f *flight) ask(version int, who string) int {
	f.t.Helper()
	f.send("/event", wireEvent{Version: version, Path: "0", Type: "input", Value: who})
	_, cmds := f.send("/event", wireEvent{Version: version, Path: "1", Type: "click"})
	var sent []wireCommand
	if err := json.Unmarshal([]byte(cmds), &sent); err != nil {
		f.t.Fatal(err)
	}
	if len(sent) != 1 || sent[0].Name != "query" {
		f.t.Fatalf("asking sent %s, want a query", cmds)
	}
	return sent[0].ID
}

// perform posts the query command id to be performed, as one client's request
// of ctx, returning where its reply comes.
func (f *flight) perform(ctx context.Context, id int) <-chan *httptest.ResponseRecorder {
	reply := make(chan *httptest.ResponseRecorder, 1)
	go func() { reply <- f.post(ctx, "/perform", wirePerform{ID: id}) }()
	return reply
}

// A query's request is sent once however often its id is posted, at once or
// later: every post waits for the one answer, which one sync hands over.
func TestPerformOnce(t *testing.T) {
	f := newFlight(t, requestTimeout)
	id := f.ask(0, "ann")
	replies := make([]<-chan *httptest.ResponseRecorder, 5)
	for i := range replies {
		replies[i] = f.perform(context.Background(), id)
	}
	f.up.await(t, 1)
	// Nothing waits for it: neither an event, nor a sync.
	view, cmds := f.send("/event", wireEvent{Version: 2, Path: "2", Type: "click"})
	contains(t, view, "count 1")
	if sync, _ := f.send("/sync", struct{}{}); sync != view || cmds != "[]" {
		t.Errorf("a sync before the answer: %s, sent with the event: %s", sync, cmds)
	}
	for i, reply := range replies {
		select {
		case rec := <-reply:
			t.Fatalf("post %d got %d %s before the answer", i, rec.Code, rec.Body)
		default:
		}
	}
	f.up.release("ann")
	for i, reply := range replies {
		if rec := <-reply; rec.Code != http.StatusNoContent || rec.Body.Len() > 0 {
			t.Errorf("post %d: %d %s, want no content", i, rec.Code, rec.Body)
		}
	}
	if rec := <-f.perform(context.Background(), id); rec.Code != http.StatusNoContent {
		t.Errorf("posted again: %d %s, want no content", rec.Code, rec.Body)
	}
	view, cmds = f.send("/sync", struct{}{})
	contains(t, view, "remove hello ann", "count 1")
	contains(t, cmds, `hello ann at 1`)
	// Handed over once.
	if again, cmds := f.send("/sync", struct{}{}); again != view || cmds != "[]" {
		t.Errorf("a second sync sent %s", cmds)
	}
	if got := f.up.requests(); !slices.Equal(got, []string{"ann"}) {
		t.Errorf("the upstream got %q, want one request", got)
	}
}

// Posting the id of a command that isn't a query, or of none, changes
// nothing and sends nothing.
func TestPerformNoQuery(t *testing.T) {
	srv := load(t, "todo")
	page, _ := visit(t, srv)
	f := &flight{t: t, h: srv, id: visitorID.FindStringSubmatch(page)[1]}
	// 1 is the load of the stored todos, which the client answers.
	for _, id := range []int{1, 99} {
		if rec := <-f.perform(context.Background(), id); rec.Code != http.StatusNoContent {
			t.Errorf("performing %d: %d %s, want no content", id, rec.Code, rec.Body)
		}
	}
	view, _ := f.send("/sync", struct{}{})
	contains(t, view, `data-version="0"`)
	view, _ = f.send("/answer", wireAnswer{ID: 1, Result: "null"})
	contains(t, view, `data-version="1"`)
}

// A client that goes away once its query is sent changes nothing: the request
// goes on, once, and the runtime takes its answer.
func TestPerformDisconnect(t *testing.T) {
	f := newFlight(t, requestTimeout)
	id := f.ask(0, "ann")
	ctx, leave := context.WithCancel(context.Background())
	first := f.perform(ctx, id)
	f.up.await(t, 1)
	second := f.perform(ctx, id)
	leave()
	// The second only waited: it goes with its client.
	<-second
	f.up.release("ann")
	<-first
	view, cmds := f.send("/sync", struct{}{})
	contains(t, view, "remove hello ann")
	contains(t, cmds, "hello ann at 0")
	if got := f.up.requests(); len(got) != 1 {
		t.Errorf("the upstream got %q, want one request", got)
	}
}

// Where handling an answer raises, the runtime stays as it was, taking
// events: performing the command again is an error, sending nothing.
func TestPerformFailedAnswer(t *testing.T) {
	f := newFlight(t, requestTimeout)
	id := f.ask(0, "boom")
	first, second := f.perform(context.Background(), id), f.perform(context.Background(), id)
	f.up.await(t, 1)
	f.up.release("boom")
	for _, rec := range []*httptest.ResponseRecorder{<-first, <-second, <-f.perform(context.Background(), id)} {
		if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "no greeting for boom") {
			t.Errorf("got %d %s, want the answer's error", rec.Code, rec.Body)
		}
	}
	rec := <-f.perform(context.Background(), id)
	contains(t, rec.Body.String(), "is not sent again")
	view, cmds := f.send("/event", wireEvent{Version: 2, Path: "2", Type: "click"})
	contains(t, view, "count 1", "remove a")
	if cmds != "[]" {
		t.Errorf("sent %s, want nothing", cmds)
	}
	if got := f.up.requests(); len(got) != 1 {
		t.Errorf("the upstream got %q, want one request", got)
	}
}

// Visitors of one server wait for nothing of each other's.
func TestPerformVisitors(t *testing.T) {
	f := newFlight(t, requestTimeout)
	g := f.visit()
	first := f.perform(context.Background(), f.ask(0, "ann"))
	f.up.await(t, 1)
	second := g.perform(context.Background(), g.ask(0, "bo"))
	f.up.release("bo")
	<-second
	view, _ := g.send("/sync", struct{}{})
	contains(t, view, "remove hello bo")
	if view, _ := f.send("/sync", struct{}{}); strings.Contains(view, "hello") {
		t.Errorf("the first visitor got an answer:\n%s", view)
	}
	f.up.release("ann")
	<-first
	view, _ = f.send("/sync", struct{}{})
	contains(t, view, "remove hello ann")
}

// An import that doesn't answer in time is a failure the app rescues, on
// either host: the server's, or the proxy of an app compiled to JS.
func TestRequestTimeout(t *testing.T) {
	f := newFlight(t, 50*time.Millisecond)
	if rec := <-f.perform(context.Background(), f.ask(0, "slow")); rec.Code != http.StatusNoContent {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
	view, _ := f.send("/sync", struct{}{})
	contains(t, view, "failed: GraphQL request to Test failed", "deadline exceeded")

	srv := f.h.(*server)
	p := &graphqlProxy{clients: srv.clients, timeout: 50 * time.Millisecond}
	req := httptest.NewRequest("POST", "/graphql/Test", strings.NewReader(`{"query": "query Query($v0: String!) { f0: greet(name: $v0) }", "variables": {"v0": "slow"}}`))
	req.Header.Set("Content-Type", "application/json")
	req.SetPathValue("import", "Test")
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "deadline exceeded") {
		t.Errorf("the proxy: %d %s, want a timeout", rec.Code, rec.Body)
	}
}

// A page whose /perform reply is lost asks for what came of it, and never
// posts the id again: the request was sent, and its answer handled.
func TestClientLostReply(t *testing.T) {
	up := newUpstream(t)
	up.release("ann")
	onHosts(t, flightApp(t, up), func(t *testing.T, name string, host http.Handler) {
		if name != "server" {
			t.Skip("a query's one reply is its response, in the page")
		}
		var performs atomic.Int64
		page := open(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/perform" {
				host.ServeHTTP(w, r)
				return
			}
			performs.Add(1)
			host.ServeHTTP(httptest.NewRecorder(), r)
			panic(http.ErrAbortHandler)
		}))
		page.run(`fire("1", "click")`)
		page.until("remove hello ann")
		page.run(`fire("2", "click")`)
		page.until("count 1")
		if got := page.run("return storage.greeted"); got != "hello ann at 0" {
			t.Errorf("the answer saved %v", got)
		}
		if n := performs.Load(); n != 1 {
			t.Errorf("the page posted the command %d times, want once", n)
		}
		if got := up.requests(); len(got) != 1 {
			t.Errorf("the upstream got %q, want one request", got)
		}
	})
}

// In the page, a query whose response is lost is a failure, not tried again.
func TestClientLostResponse(t *testing.T) {
	up := newUpstream(t)
	up.release("slow")
	onHosts(t, flightApp(t, up), func(t *testing.T, name string, host http.Handler) {
		if name != "js" {
			t.Skip("the server gets the response")
		}
		page := open(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasPrefix(r.URL.Path, "/graphql/") {
				host.ServeHTTP(w, r)
				return
			}
			host.ServeHTTP(httptest.NewRecorder(), r)
			panic(http.ErrAbortHandler)
		}))
		page.run(`fire("0", "input", {value: "slow"}); fire("1", "click")`)
		page.until("failed: GraphQL request to Test failed")
		if got := up.requests(); len(got) != 1 {
			t.Errorf("the upstream got %q, want one request", got)
		}
	})
}

// A visitor's page is told once its runtime is forgotten, and posts nothing
// that was waiting.
func TestClientExpired(t *testing.T) {
	up := newUpstream(t)
	onHosts(t, flightApp(t, up), func(t *testing.T, name string, host http.Handler) {
		if name != "server" {
			t.Skip("nothing expires in the page")
		}
		var posts atomic.Int64
		page := open(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "POST" {
				posts.Add(1)
				http.Error(w, "unknown visitor; reload the page", http.StatusGone)
				return
			}
			host.ServeHTTP(w, r)
		}))
		page.run(`for (let i = 0; i < 3; i++) fire("2", "click")
			for (const end = Date.now() + 10000; !document.getElementById("dang-expired") && Date.now() < end; ) await new Promise((r) => setTimeout(r, 5))`)
		text := fmt.Sprint(page.run(`return document.getElementById("dang-expired")?.textContent`))
		contains(t, text, "session has expired")
		if n := posts.Load(); n != 1 {
			t.Errorf("the page posted %d events, want one", n)
		}
	})
}
