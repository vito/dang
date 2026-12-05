package live

import (
	"bytes"
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vito/dang/v2/pkg/dang"
	"github.com/vito/dang/v2/pkg/ioctx"
)

// A reviewappStep is an event sent to the directory (see jsScripts) and
// what the views it renders and the commands it sends until the next must
// have.
type reviewappStep struct {
	ev   jsEvent
	want []string
}

// reviewappSteps drive the directory (demos/live/reviewapp) over
// tests/gqlserver. It starts by loading the list, whose answer is version 1
// of the view; each click below sends a query, so its answer is a version
// too.
var reviewappSteps = []reviewappStep{
	// A user's detail: a second query, its argument an id the list brought.
	{jsEvent{Version: 1, Path: "4.1.0", Type: "click"}, []string{
		`<p class="detail">Loading User:2…</p>`,
		`cmd graphql.query {"api":"Test","query":"query Query($v0: ID!, $v1: Int) { f0: user(id: $v0) { id name emails manager { name } posts(first: $v1) { posts { title } } } }","variables":{"v0":"User:2","v1":3},"operationName":"Query"}`,
		`<div class="detail"><h2>Jane Smith</h2><p class="emails">jane@example.com</p><p class="manager">Reports to John Doe</p><ul class="posts"><li>Second Post</li><li>Fifth Post</li></ul><button data-on="click" data-path="5.4">Remove</button></div>`,
	}},
	// A user the server doesn't have: the query's error is a message.
	{jsEvent{Version: 3, Path: "2", Type: "click"}, []string{
		`<p class="detail">Loading User:99…</p>`,
		`<p class="error">Failed: user not found</p>`,
		`<p class="detail">Pick a user.</p>`,
	}},
	// Reload fetches the list again, clearing the error.
	{jsEvent{Version: 5, Path: "1", Type: "click"}, []string{
		`<button disabled data-on="click" data-path="1">Reload</button>`,
		`<p class="error"></p><p class="loading">Loading…</p>`,
		`cmd graphql.query {"api":"Test","query":"query Query { f0: users { id name status } }","variables":{},"operationName":"Query"}`,
		`<p class="error"></p><ul class="users"><li><button data-on="click" data-path="4.0.0">John Doe</button><span> active</span></li>`,
	}},
	// The boss reports to nobody.
	{jsEvent{Version: 7, Path: "4.0.0", Type: "click"}, []string{
		`<h2>John Doe</h2><p class="emails">john@example.com, john.doe@work.com</p><p class="manager">Reports to nobody</p>`,
	}},
	// A user added: the Users module's mutation, its input a variable, sent
	// once, then the list fetched again, which has them.
	{jsEvent{Version: 9, Path: "6.0", Type: "input", Value: "  Ada Lovelace "}, nil},
	{jsEvent{Version: 10, Path: "6", Type: "submit"}, []string{
		`<button disabled>Add</button>`,
		`cmd graphql.mutation {"api":"Test","query":"` + reviewappAdd + `","variables":{"v0":{"name":"Ada Lovelace","email":"ada.lovelace@example.com","age":null}},"operationName":"Mutation"}`,
		`<li><button data-on="click" data-path="4.2.0">Ada Lovelace</button><span> active</span></li></ul><p class="detail">Pick a user.</p>`,
		`<input value="" placeholder="A new user's name" data-on="input" data-path="6.0"><button>Add</button></form><p class="note">Added Ada Lovelace</p>`,
	}},
	// Their detail, then removed: the app's own mutation, an expression.
	{jsEvent{Version: 12, Path: "4.2.0", Type: "click"}, []string{
		`<h2>Ada Lovelace</h2><p class="emails">ada.lovelace@example.com</p><p class="manager">Reports to John Doe</p><ul class="posts"></ul>`,
	}},
	{jsEvent{Version: 14, Path: "5.4", Type: "click"}, []string{
		`<button disabled data-on="click" data-path="5.4">Remove</button>`,
		`cmd graphql.mutation {"api":"Test","query":"` + reviewappRemove + `","variables":{"v0":"User:3"},"operationName":"Mutation"}`,
		`<span> pending</span></li></ul><p class="detail">Pick a user.</p>`,
		`<p class="note">Removed User:3</p>`,
	}},
	// Remove clicked again, in the view that still showed it: the guard in
	// update only holds while a mutation is on its way, so this one is
	// sent, and the server's refusal is the message.
	{jsEvent{Version: 14, Path: "5.4", Type: "click"}, []string{
		`cmd graphql.mutation {"api":"Test","query":"` + reviewappRemove + `","variables":{"v0":"User:3"},"operationName":"Mutation"}`,
		`<p class="error">Failed: user not found</p>`,
	}},
}

// The documents of the app's mutations, as either host sends them.
const (
	reviewappAdd    = `mutation Mutation($v0: CreateUserInput!) { f0: createUser(input: $v0) { id name status } }`
	reviewappRemove = `mutation Mutation($v0: ID!) { f0: deleteUser(id: $v0) }`
)

var reviewappScript = jsScript{app: "reviewapp"}

func init() {
	for _, s := range reviewappSteps {
		reviewappScript.events = append(reviewappScript.events, s.ev)
	}
	// TestJSMatchesServer drives the app compiled to JS through the same
	// events: the queries, which are the Users module's, go through the
	// host's proxy, which must know them as the app's.
	jsScripts["reviewapp"] = reviewappScript
}

// The directory on the server: loading, then the list; a detail, an error,
// and a reload, each query one request; then a user added and removed, each
// mutation one request.
func TestReviewapp(t *testing.T) {
	r := startServer(t, reviewappScript)
	contains(t, strings.Join(r.host.log, "\n"),
		// Before the list's answer.
		`<section class="directory" data-version="0"><h1>Users</h1><button disabled data-on="click" data-path="1">Reload</button>`,
		`<p class="loading">Loading…</p><p class="detail">Pick a user.</p>`,
		`cmd graphql.query {"api":"Test","query":"query Query { f0: users { id name status } }","variables":{},"operationName":"Query"}`,
	)
	contains(t, r.view(),
		`<section class="directory" data-version="1">`,
		`<button data-on="click" data-path="1">Reload</button>`,
		`<ul class="users"><li><button data-on="click" data-path="4.0.0">John Doe</button><span> active</span></li><li><button data-on="click" data-path="4.1.0">Jane Smith</button><span> pending</span></li></ul>`,
	)
	for i, s := range reviewappSteps {
		before := len(r.host.log)
		r.event(t, s.ev)
		got := strings.Join(r.host.log[before:], "\n")
		for _, w := range s.want {
			if !strings.Contains(got, w) {
				t.Errorf("step %d (%+v): missing %q in:\n%s", i, s.ev, w, got)
			}
		}
	}
	// The list, then one request per command: a query per click, and for
	// each mutation that went through, the list fetched after it.
	if want := []int{1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1}; !slices.Equal(r.performed, want) {
		t.Errorf("requests per command: got %v, want %v", r.performed, want)
	}
	// Each mutation command was one request.
	if got, want := r.requests.sentMutations(), []string{reviewappAdd, reviewappRemove, reviewappRemove}; !slices.Equal(got, want) {
		t.Errorf("the endpoint got the mutations\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// The script beside the app (cli/list.dang, a project of its own: the app's
// declares the web target) runs the same queries and mutations with the
// interpreter, and prints the list the app shows.
func TestReviewappScript(t *testing.T) {
	// The service's own chatter (go run's) goes to stderr.
	var out, errs bytes.Buffer
	ctx := ioctx.StdoutToContext(context.Background(), &out)
	ctx = ioctx.StderrToContext(ctx, &errs)
	if err := dang.RunFile(ctx, filepath.Join(appDir("reviewapp"), "cli", "list.dang"), false); err != nil {
		t.Fatalf("%v\n%s", err, errs.String())
	}
	want := "John Doe (active)\n" +
		"Jane Smith (pending)\n" +
		"John Doe: john@example.com, john.doe@work.com. Reports to nobody.\n" +
		"added Ada Lovelace (active): 3 users\n" +
		"removed Ada Lovelace: true, 2 users\n"
	if got := out.String(); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}
