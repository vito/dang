package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Khan/genqlient/graphql"
	"github.com/vito/dang/v2/pkg/dang"
)

// jsEvent is a DOM event as the client sends it.
type jsEvent = wireEvent

// jsScript is an event sequence an app (by its path in demos/web, see
// appDir) is driven through, by the server's runtime and by the app
// compiled to JS, which must render the same HTML after every event and
// answer, and send the same commands, performed by a host whose storage
// starts as storage.
type jsScript struct {
	app     string
	storage map[string]string
	events  []jsEvent
	// want are lines the log (see fakeHost) must have.
	want []string
	// clock is when the host's clock starts, in unix ms, if not at
	// fakeClockStart.
	clock int64

	// maxRequests, if set, is how many GraphQL requests the script's
	// queries may send in all.
	maxRequests int
}

var jsScripts = map[string]jsScript{
	// Each app loads what it stored when it starts: the answer to that is
	// version 1 (counters: 2, one per counter).
	"todo": {app: "todo", events: []jsEvent{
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
	}},
	// Todos stored by an earlier visit come back, and new ones number on
	// from them.
	"todo restored": {
		app:     "todo",
		storage: map[string]string{"todos": `[{"id": 7, "title": "stored", "done": true}]`},
		events: []jsEvent{
			{Version: 1, Path: "1.0", Type: "input", Value: "fresh"},
			{Version: 2, Path: "1", Type: "submit"},
			{Version: 3, Path: "2.1.2", Type: "click"},
		},
		want: []string{
			`cmd storage.load {"key":"todos"}`,
			`cmd dom.focus {"selector":".new-todo"}`,
			`cmd storage.save {"key":"todos","value":"[{\"id\":7,\"title\":\"stored\",\"done\":true},{\"id\":8,\"title\":\"fresh\",\"done\":false}]"}`,
			`cmd storage.save {"key":"todos","value":"[{\"id\":7,\"title\":\"stored\",\"done\":true}]"}`,
		},
	},
	"counters": {
		app:     "counters",
		storage: map[string]string{"counter:pears": "41"},
		events: []jsEvent{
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
		want: []string{
			`cmd storage.load {"key":"counter:pears"}`,
			`cmd storage.save {"key":"counter:pears","value":"43"}`,
			`cmd storage.load {"key":"counter:plums"}`,
			`cmd storage.save {"key":"counter:plums","value":"0"}`,
		},
	},
	// A "timer" event fires the oldest timer the app armed with Web's
	// after, moving the host's clock on by its delay; now answers with that
	// clock (see fakeClockStart), so both runtimes see the same times. (A
	// "clock" event moves the clock on by its value, in ms, firing nothing:
	// time passing while timers wait.)
	"clock": {
		app: "clock",
		events: []jsEvent{
			{Type: "timer"},
			{Version: 3, Path: "2.1", Type: "click"},
			{Type: "timer"},
			{Type: "timer"},
			{Version: 9, Path: "2.1", Type: "click"},
			{Version: 11, Path: "2.2", Type: "click"},
			{Type: "timer"},
		},
		want: []string{
			`cmd time.now {}`,
			`cmd time.after {"ms":750}`,
			`cmd time.after {"ms":1000}`,
		},
	},
}

// fakeClockStart is when the fake host's clock starts:
// 2026-11-28T14:03:11.250Z. Its offset is fakeClockOffset (UTC-5).
const (
	fakeClockStart  = 1795874591250
	fakeClockOffset = -300
)

// fakeTimer is a timer an app armed: the command's id, and its delay.
type fakeTimer struct {
	id int
	ms int64
}

// searchScript drives the search app, which queries tests/gqlserver: it
// starts by loading a greeting and the first page of posts.
var searchScript = jsScript{app: "search", events: []jsEvent{
	{Version: 2, Path: "1.0", Type: "input", Value: "o"},
	{Version: 3, Path: "1", Type: "submit"},
	{Version: 5, Path: "1.2", Type: "click"},
	{Version: 7, Path: "6", Type: "click"},
}}

func init() {
	// Queries, run by the server's runtime and through the host's proxy by
	// the app compiled to JS, make the same messages, failures included.
	jsScripts["search"] = searchScript
}

// wireCommand is a command as a runtime sends it to its host.
type wireCommand struct {
	ID     int    `json:"id"`
	Module string `json:"module"`
	Name   string `json:"name"`
	Args   string `json:"args"`
}

// fakeHost performs commands as the client does, with storage in memory,
// logging each view and each command performed. testdata/replay.js is the
// same host for an app compiled to JS. A query answers in its turn, before
// anything after it: what overlaps a request on its way is client_test.go's.
type fakeHost struct {
	storage map[string]string
	log     []string
	answer  func(id int, result string) response
	// perform runs a query command where the runtime is.
	perform func(id int) response
	// queue holds the answers to the commands performed, waiting for the
	// runtime to take them, as the client's does.
	queue []func() response

	// clock is the time now answers with, in unix ms, and timers the
	// timers armed and not fired yet, oldest first (see fire).
	clock  int64
	timers []fakeTimer
}

// fire fires the oldest timer, when its time comes: it moves the clock on
// by the timer's delay and answers it.
func (h *fakeHost) fire(t testing.TB) {
	t.Helper()
	if len(h.timers) == 0 {
		t.Fatal("no timer to fire")
	}
	timer := h.timers[0]
	h.timers = h.timers[1:]
	h.clock += max(0, timer.ms)
	h.render(t, h.answer(timer.id, "null"))
}

// render renders res's view and performs its commands, then has the runtime
// take their answers, in turn.
func (h *fakeHost) render(t testing.TB, res response) {
	t.Helper()
	h.step(t, res)
	for len(h.queue) > 0 {
		next := h.queue[0]
		h.queue = h.queue[1:]
		h.step(t, next())
	}
}

func (h *fakeHost) step(t testing.TB, res response) {
	t.Helper()
	h.log = append(h.log, "view "+res.HTML)
	for _, cmd := range res.Commands {
		var c wireCommand
		if err := json.Unmarshal(cmd, &c); err != nil {
			t.Fatalf("command %s: %v", cmd, err)
		}
		h.log = append(h.log, fmt.Sprintf("cmd %s.%s %s", c.Module, c.Name, c.Args))
		var args struct {
			Key, Value string
			MS         int64 `json:"ms"`
		}
		if err := json.Unmarshal([]byte(c.Args), &args); err != nil {
			t.Fatalf("command args %s: %v", c.Args, err)
		}
		switch c.Module + "." + c.Name {
		case "storage.load":
			result := "null"
			if v, ok := h.storage[args.Key]; ok {
				b, _ := json.Marshal(v)
				result = string(b)
			}
			h.queue = append(h.queue, func() response { return h.answer(c.ID, `{"value":`+result+`}`) })
		case "storage.save":
			h.storage[args.Key] = args.Value
			fallthrough
		case "dom.focus":
			h.queue = append(h.queue, func() response { return h.answer(c.ID, `{"value":true}`) })
		case "time.now":
			b, _ := json.Marshal(map[string]any{
				"time":          time.UnixMilli(h.clock).UTC().Format("2006-01-02T15:04:05.000Z"),
				"offsetMinutes": fakeClockOffset,
			})
			h.queue = append(h.queue, func() response { return h.answer(c.ID, string(b)) })
		case "time.after":
			h.timers = append(h.timers, fakeTimer{c.ID, args.MS})
		case "graphql.query", "graphql.mutation":
			h.queue = append(h.queue, func() response { return h.perform(c.ID) })
		default:
			t.Fatalf("unknown command %+v", c)
		}
	}
}

func newFakeHost(storage map[string]string, clock int64) *fakeHost {
	if clock == 0 {
		clock = fakeClockStart
	}
	h := &fakeHost{storage: map[string]string{}, clock: clock}
	for k, v := range storage {
		h.storage[k] = v
	}
	return h
}

// serverRun is an app's runtime on the server, driven as a client would,
// with a fakeHost performing its commands.
type serverRun struct {
	host *fakeHost
	ctx  context.Context
	mod  *dang.Module
	v    *visitor
	// requests counts the GraphQL requests the runtime's queries sent, and
	// performed how many each query command sent, in order.
	requests  *requestCounter
	performed []int
}

// requestCounter counts the GraphQL requests sent through the clients it
// wraps, by import, and those of them that are mutations.
type requestCounter struct {
	mu        sync.Mutex
	n         map[string]int
	mutations []string
}

// sentMutations are the documents of the mutations sent, in order.
func (c *requestCounter) sentMutations() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.mutations)
}

func (c *requestCounter) total() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, k := range c.n {
		n += k
	}
	return n
}

// countRequests wraps clients, in place, counting their requests.
func countRequests(clients map[string]graphql.Client) *requestCounter {
	c := &requestCounter{n: map[string]int{}}
	for api, client := range clients {
		clients[api] = countingClient{api, client, c}
	}
	return c
}

type countingClient struct {
	api    string
	client graphql.Client
	c      *requestCounter
}

func (cc countingClient) MakeRequest(ctx context.Context, req *graphql.Request, resp *graphql.Response) error {
	cc.c.mu.Lock()
	cc.c.n[cc.api]++
	if strings.HasPrefix(req.Query, "mutation") {
		cc.c.mutations = append(cc.c.mutations, req.Query)
	}
	cc.c.mu.Unlock()
	return cc.client.MakeRequest(ctx, req, resp)
}

// startServer loads script's app and starts a runtime, performing the
// commands it starts with.
func startServer(t testing.TB, script jsScript) *serverRun {
	t.Helper()
	ctx := context.Background()
	mod, err := dang.LoadDir(ctx, appDir(script.app), dang.LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mod.Close)
	v, err := newVisitor(ctx, mod)
	if err != nil {
		t.Fatal(err)
	}
	clients, stop, err := dang.GraphQLClients(ctx, appDir(script.app))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	r := &serverRun{host: newFakeHost(script.storage, script.clock), ctx: ctx, mod: mod, v: v}
	r.requests = countRequests(clients)
	r.host.answer = func(id int, result string) response {
		t.Helper()
		res, err := r.v.answer(r.ctx, r.mod, "", wireAnswer{ID: id, Result: result})
		if err != nil {
			t.Fatalf("answer %d: %v", id, err)
		}
		return *res
	}
	r.host.perform = func(id int) response {
		t.Helper()
		before := r.requests.total()
		if err := r.v.perform(r.ctx, r.mod, clients, requestTimeout, id); err != nil {
			t.Fatalf("perform %d: %v", id, err)
		}
		r.performed = append(r.performed, r.requests.total()-before)
		return r.v.take()
	}
	r.host.render(t, r.v.take())
	return r
}

func (r *serverRun) handle(t testing.TB, c call) response {
	t.Helper()
	res, err := r.v.handle(r.ctx, r.mod, "", c)
	if err != nil {
		t.Fatalf("%+v: %v", c, err)
	}
	return *res
}

// event sends the runtime ev, or for a "timer" or "clock" one, does what
// the host's clock does (see jsScripts), performing what it sends.
func (r *serverRun) event(t testing.TB, ev jsEvent) {
	t.Helper()
	switch ev.Type {
	case "timer":
		r.host.fire(t)
	case "clock":
		ms, err := strconv.ParseInt(ev.Value, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		r.host.clock += ms
	default:
		r.host.render(t, r.handle(t, fireCall(ev)))
	}
}

// view is the view the runtime rendered last.
func (r *serverRun) view() string {
	for i := len(r.host.log) - 1; i >= 0; i-- {
		if view, ok := strings.CutPrefix(r.host.log[i], "view "); ok {
			return view
		}
	}
	return ""
}

// serverLog drives the server's runtime through events, performing its
// commands, returning the host's log.
func serverLog(t *testing.T, script jsScript) []string {
	t.Helper()
	return serverRunOf(t, script).host.log
}

// serverRunOf drives the server's runtime through events, performing its
// commands.
func serverRunOf(t *testing.T, script jsScript) *serverRun {
	t.Helper()
	r := startServer(t, script)
	for _, ev := range script.events {
		r.event(t, ev)
	}
	return r
}

// jsLog drives the app compiled to JS through events under node, returning
// the log and how many GraphQL requests its queries sent through the proxy.
func jsLog(t *testing.T, node string, script jsScript) ([]string, int) {
	t.Helper()
	log, requests := jsRun(t, node, script)
	return log, requests.total()
}

// jsRun is jsLog, returning the count of the requests sent through the
// proxy itself.
func jsRun(t *testing.T, node string, script jsScript) ([]string, *requestCounter) {
	t.Helper()
	queries := &dang.QueryManifest{}
	js, err := dang.CompileJS(context.Background(), appDir(script.app), dang.JSOptions{Queries: queries})
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	bundle := filepath.Join(tmp, "app.js")
	if err := os.WriteFile(bundle, []byte(js), 0o644); err != nil {
		t.Fatal(err)
	}
	// The host's GraphQL proxy, which the app's queries post to.
	clients, stop, err := dang.GraphQLClients(context.Background(), appDir(script.app))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	requests := countRequests(clients)
	mux := http.NewServeMux()
	// The proxy takes only what the app may query, as dang serve's does.
	mux.Handle("POST /graphql/{import}", &graphqlProxy{clients: clients, allow: queries})
	host := httptest.NewServer(mux)
	t.Cleanup(host.Close)
	clock := script.clock
	if clock == 0 {
		clock = fakeClockStart
	}
	input, err := json.Marshal(map[string]any{
		"storage": script.storage,
		"events":  script.events,
		"graphql": host.URL,
		"clock":   clock,
	})
	if err != nil {
		t.Fatal(err)
	}
	inputFile := filepath.Join(tmp, "script.json")
	if err := os.WriteFile(inputFile, input, 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(node, "testdata/replay.js", bundle, inputFile).Output()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			t.Fatalf("node: %v\n%s", err, ee.Stderr)
		}
		t.Fatal(err)
	}
	var log []string
	if err := json.Unmarshal(out, &log); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return log, requests
}

// TestJSMatchesServer checks that an app compiled to JS renders exactly
// what the server's runtime renders, and sends the same commands, event
// after event, its queries as many GraphQL requests.
func TestJSMatchesServer(t *testing.T) {
	node, nodeErr := exec.LookPath("node")
	for name, script := range jsScripts {
		t.Run(name, func(t *testing.T) {
			r := serverRunOf(t, script)
			want := r.host.log
			if total := r.requests.total(); script.maxRequests > 0 && total > script.maxRequests {
				t.Errorf("the server sent %d GraphQL requests, want at most %d", total, script.maxRequests)
			}
			for _, line := range script.want {
				if !slices.Contains(want, line) {
					t.Errorf("the server's log has no %s:\n%s", line, strings.Join(want, "\n"))
				}
			}
			if nodeErr != nil {
				t.Skip("node is not installed")
			}
			got, requests := jsLog(t, node, script)
			if wantRequests := r.requests.total(); requests != wantRequests {
				t.Errorf("JS sent %d GraphQL requests, the server %d", requests, wantRequests)
			}
			if len(got) != len(want) {
				t.Errorf("got %d entries, want %d", len(got), len(want))
			}
			for i := range min(len(got), len(want)) {
				if got[i] != want[i] {
					t.Errorf("entry %d differs:\n server: %s\n     js: %s", i, want[i], got[i])
				}
			}
		})
	}
}
