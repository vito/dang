package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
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
	srv := newServer(mod, "app", "", "")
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
	page := wireViews{[]int{version}}
	f.send("/event", wireEvent{Version: version, Path: "0", Type: "input", Value: who, wireViews: page})
	_, cmds := f.send("/event", wireEvent{Version: version, Path: "1", Type: "click", wireViews: page})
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

// The view on the page takes its events however many answers are handled
// before they come, which the page has yet to hear of: the one it said it
// shows, or, should the reply reach it, the one it was sent.
func TestPerformBehindPage(t *testing.T) {
	const asks = 20
	for _, shows := range []struct {
		what    string
		version int
	}{{"shows", 0}, {"was sent", 2 * asks}} {
		t.Run(shows.what, func(t *testing.T) {
			f := newFlight(t, requestTimeout)
			ids := make([]int, asks)
			for i := range ids {
				who := fmt.Sprintf("u%d", i)
				f.up.release(who)
				ids[i] = f.ask(0, who)
			}
			for _, id := range ids {
				if rec := <-f.perform(context.Background(), id); rec.Code != http.StatusNoContent {
					t.Fatalf("performing %d: %d %s", id, rec.Code, rec.Body)
				}
			}
			// The first row there was a: here it is the last greeting.
			view, _ := f.send("/event", wireEvent{Version: shows.version, Path: "4.0.0", Type: "click", wireViews: wireViews{[]int{shows.version}}})
			contains(t, view, fmt.Sprintf(`data-version="%d"`, 3*asks+1), "remove hello u0", "remove hello u19", "remove b", "remove c")
			if strings.Contains(view, "remove a") {
				t.Errorf("a wasn't removed:\n%s", view)
			}
			// One it neither shows nor was sent is no longer known.
			if again, _ := f.send("/event", wireEvent{Version: 7, Path: "4.0.0", Type: "click"}); again != view {
				t.Errorf("an event from a view forgotten was handled:\n%s", again)
			}
		})
	}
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

// cuts serves host, cutting the connection of the first post to each of routes:
// before the host gets it, or once it has replied, where after is set.
func cuts(host http.Handler, after bool, routes ...string) http.Handler {
	var mu sync.Mutex
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		i := slices.Index(routes, r.URL.Path)
		if i >= 0 {
			routes = slices.Delete(slices.Clone(routes), i, i+1)
		}
		mu.Unlock()
		if i < 0 {
			host.ServeHTTP(w, r)
			return
		}
		if after {
			host.ServeHTTP(httptest.NewRecorder(), r)
		}
		panic(http.ErrAbortHandler)
	})
}

// A page whose connection is cut posts again until it hears: what the server
// did is done once, and its view and commands come, with no other event.
func TestClientCut(t *testing.T) {
	up := newUpstream(t)
	up.release("ann")
	routes := []string{"/event", "/perform", "/sync"}
	onHosts(t, flightApp(t, up), func(t *testing.T, name string, host http.Handler) {
		if name != "server" {
			t.Skip("in the page, a cut connection fails the query: see TestClientLostResponse")
		}
		for when, after := range map[string]bool{"before the server hears": false, "before the reply": true} {
			for _, cut := range append([][]string{routes}, []string{"/event"}, []string{"/perform"}, []string{"/sync"}) {
				t.Run(when+" "+strings.Join(cut, " "), func(t *testing.T) {
					before := len(up.requests())
					page := open(t, cuts(host, after, cut...))
					page.run(`fire("2", "click"); fire("1", "click")`)
					page.until("count 1, draft ann", "remove hello ann")
					page.run(`for (const end = Date.now() + 10000; !storage.greeted && Date.now() < end; ) await new Promise((r) => setTimeout(r, 5))`)
					if got := page.strings("return effects"); !slices.Equal(got, []string{"save greeted=hello ann at 1"}) {
						t.Errorf("performed %q, want the answer's save, once", got)
					}
					if got := len(up.requests()) - before; got != 1 {
						t.Errorf("the upstream got %d requests, want one", got)
					}
					if got := page.strings("return warnings"); len(got) != len(cut) {
						t.Errorf("warned %q, want %d", got, len(cut))
					}
					page.noErrors()
				})
			}
		}
	})
}

// Cut while the import has yet to answer, the page still shows the answer when
// it comes, and handles events meanwhile.
func TestClientCutInFlight(t *testing.T) {
	up := newUpstream(t)
	onHosts(t, flightApp(t, up), func(t *testing.T, name string, host http.Handler) {
		if name != "server" {
			t.Skip("in the page, a cut connection fails the query: see TestClientLostResponse")
		}
		var performs atomic.Int64
		page := open(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/perform" && performs.Add(1) == 1 {
				ctx, cut := context.WithCancel(r.Context())
				go host.ServeHTTP(httptest.NewRecorder(), r.WithContext(ctx))
				up.await(t, 1)
				cut()
				// As a proxy that gave up waiting says it.
				http.Error(w, "gateway timeout", http.StatusGatewayTimeout)
				return
			}
			host.ServeHTTP(w, r)
		}))
		page.run(`fire("1", "click")`)
		eventually(t, func() bool { return performs.Load() == 2 }, func() string { return "the page never posted the command again" })
		page.run(`fire("2", "click")`)
		page.until("count 1")
		up.release("ann")
		page.until("remove hello ann")
		if got := up.requests(); len(got) != 1 {
			t.Errorf("the upstream got %q, want one request", got)
		}
		page.noErrors()
	})
}

// A post made again by its key is answered as it was, having done nothing, its
// error too; one cut short before it was handled is handled then.
func TestPostOnce(t *testing.T) {
	f := newFlight(t, requestTimeout)
	count := wireEvent{Path: "2", Type: "click"}
	f.id += "&post=a.1"
	view, _ := f.send("/event", count)
	contains(t, view, "count 1")
	if again, _ := f.send("/event", count); again != view {
		t.Errorf("posted again:\n%s", again)
	}
	gone, leave := context.WithCancel(context.Background())
	leave()
	f.id = strings.Replace(f.id, "a.1", "a.2", 1)
	if rec := f.post(gone, "/event", count); rec.Code == http.StatusOK {
		t.Errorf("a client gone was answered %s", rec.Body)
	}
	view, _ = f.send("/event", count)
	contains(t, view, "count 2")
	f.id = strings.Replace(f.id, "a.2", "a.3", 1)
	for range 2 {
		rec := f.post(context.Background(), "/event", wireEvent{Version: 2, Path: "nope", Type: "click"})
		if rec.Code != http.StatusInternalServerError {
			t.Errorf("a bad path: %d %s, want its error", rec.Code, rec.Body)
		}
	}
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
