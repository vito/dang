package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Khan/genqlient/graphql"
	"github.com/vito/dang/v2/pkg/dang"
)

// mutationApp is testdata/mutation, by its path from demos/web (see
// appDir): an app whose buttons each emit one mutation command.
const mutationApp = "../../pkg/web/testdata/mutation"

// mutationScript drives it: a user added (the expression form, with a
// query chained on it), renamed (the block form), removed (a leaf), and
// removed again, which the server refuses and the app rescues.
var mutationScript = jsScript{app: mutationApp, events: []jsEvent{
	{Version: 0, Path: "0", Type: "click"},
	{Version: 2, Path: "1", Type: "click"},
	{Version: 4, Path: "2", Type: "click"},
	{Version: 6, Path: "2", Type: "click"},
}}

func init() {
	// A mutation is a command either host performs: TestJSMatchesServer
	// holds the two to the same HTML, commands and requests.
	jsScripts["mutation"] = mutationScript
}

// The documents of the app's mutations, as either host sends them.
const (
	createUserMutation = `mutation Mutation($v0: CreateUserInput!) { f0: createUser(input: $v0) { id name } }`
	updateUserMutation = `mutation Mutation($v0: ID!, $v1: UpdateUserInput!) { f0: updateUser(id: $v0, input: $v1) { name } }`
	deleteUserMutation = `mutation Mutation($v0: ID!) { f0: deleteUser(id: $v0) }`
)

// mutationCommands are the mutation commands a log (see fakeHost) says were
// performed.
func mutationCommands(log []string) []string {
	var cmds []string
	for _, line := range log {
		if strings.HasPrefix(line, "cmd graphql.mutation ") {
			cmds = append(cmds, line)
		}
	}
	return cmds
}

// A mutation command (Web's send, and mutate) is performed by the host,
// from where the runtime is, and its response makes the message: a GraphQL
// error comes back as one too, through attempt. Each command emitted is
// exactly one mutation request, on the server and compiled to JS alike:
// the users the app counts after each say the same.
func TestMutation(t *testing.T) {
	// What each mode must have sent: one request for each command, in the
	// order they were emitted.
	want := []string{createUserMutation, updateUserMutation, deleteUserMutation, deleteUserMutation}
	check := func(t *testing.T, mode string, log []string, sent []string) {
		t.Helper()
		all := strings.Join(log, "\n")
		contains(t, all,
			// The expression form, its input a variable, and the query
			// chained on its answer: one user more.
			`cmd graphql.mutation {"api":"Test","query":"`+createUserMutation+`","variables":{"v0":{"name":"Ada","email":"ada@example.com"}},"operationName":"Mutation"}`,
			`<li>added Ada as User:3: 3 users</li>`,
			// The block form, with the id the first answered with.
			`cmd graphql.mutation {"api":"Test","query":"`+updateUserMutation+`","variables":{"v0":"User:3","v1":{"name":"Grace"}},"operationName":"Mutation"}`,
			`<li>renamed to Grace</li>`,
			// A leaf: one user fewer.
			`cmd graphql.mutation {"api":"Test","query":"`+deleteUserMutation+`","variables":{"v0":"User:3"},"operationName":"Mutation"}`,
			`<li>removed User:3: 2 users</li>`,
			// The server's error, rescued.
			`<li>failed: user not found</li>`,
		)
		if n := len(mutationCommands(log)); n != len(want) {
			t.Errorf("%s: %d mutation commands emitted, want %d:\n%s", mode, n, len(want), all)
		}
		if !slices.Equal(sent, want) {
			t.Errorf("%s: the endpoint got the mutations\n%s\nwant one for each command:\n%s", mode, strings.Join(sent, "\n"), strings.Join(want, "\n"))
		}
	}

	r := serverRunOf(t, mutationScript)
	check(t, "on the server", r.host.log, r.requests.sentMutations())
	// Each command is one request: the four mutations, and the two
	// queries chained on those that succeeded.
	if want := []int{1, 1, 1, 1, 1, 1}; !slices.Equal(r.performed, want) {
		t.Errorf("requests per command: got %v, want %v", r.performed, want)
	}
	if total := r.requests.total(); total != 6 {
		t.Errorf("the server sent %d requests, want 6", total)
	}

	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	log, requests := jsRun(t, node, mutationScript)
	check(t, "compiled to JS", log, requests.sentMutations())
	if total := requests.total(); total != 6 {
		t.Errorf("JS sent %d requests through the proxy, want 6", total)
	}
}

// mutationServer serves the mutation app from the server, its GraphQL
// requests counted, and returns a function posting a visitor's requests:
// it returns the status, and the response (none for a /perform, whose answer
// a /sync brings) or the error's text.
func mutationServer(t *testing.T) (*server, *requestCounter, func(route string, body any) (int, response, string)) {
	t.Helper()
	srv := load(t, mutationApp)
	clients, stop, err := dang.GraphQLClients(context.Background(), appDir(mutationApp))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	requests := countRequests(clients)
	srv.clients = clients
	srv.logf = t.Logf

	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	id := visitorID.FindStringSubmatch(rec.Body.String())
	if id == nil {
		t.Fatalf("no visitor in page:\n%s", rec.Body)
	}
	post := func(route string, body any) (int, response, string) {
		t.Helper()
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest("POST", route+"?visitor="+id[1], strings.NewReader(string(b))))
		if rec.Code != http.StatusOK {
			return rec.Code, response{}, rec.Body.String()
		}
		return rec.Code, decodeResponse(t, rec), ""
	}
	return srv, requests, post
}

// On the server a mutation command's request is sent once, however often
// its id is posted: a second /perform finds the command answered and sends
// nothing, as does every one of several at once but the first, and the
// client can't answer it itself, before or after.
func TestMutationPerformedOnce(t *testing.T) {
	_, requests, post := mutationServer(t)
	sent := func() int { return len(requests.sentMutations()) }

	// A click emits the command: nothing is sent yet.
	code, res, msg := post("/event", wireEvent{Version: 0, Path: "0", Type: "click"})
	if code != http.StatusOK {
		t.Fatalf("click: %d %s", code, msg)
	}
	contains(t, commandsJSON(t, res), `{"id":1,"module":"graphql","name":"mutation"`)
	if sent() != 0 {
		t.Fatalf("emitting the command sent %d mutations", sent())
	}

	// The client can't answer it with data of its own: refused, and
	// nothing sent.
	forged := `{"data": {"f0": {"id": "User:forged", "name": "Mallory"}}}`
	if code, _, msg := post("/answer", wireAnswer{ID: 1, Result: forged}); code == http.StatusOK || !strings.Contains(msg, "which the server answers") {
		t.Errorf("answering a mutation: got %d %s, want it refused", code, msg)
	}
	if sent() != 0 {
		t.Fatalf("a refused answer sent %d mutations", sent())
	}

	// Performed: one request, and the query chained on its answer.
	if code, _, msg = post("/perform", wirePerform{ID: 1}); code != http.StatusNoContent {
		t.Fatalf("perform: %d %s", code, msg)
	}
	_, res, _ = post("/sync", struct{}{})
	contains(t, commandsJSON(t, res), `{"id":2,"module":"graphql","name":"query"`)
	if sent() != 1 {
		t.Fatalf("performing the command sent %d mutations, want 1", sent())
	}

	// Posted again, and answered again: nothing is sent, nothing changes.
	for _, again := range []struct {
		route string
		body  any
		want  int
	}{
		{"/perform", wirePerform{ID: 1}, http.StatusNoContent},
		{"/perform", wirePerform{ID: 1}, http.StatusNoContent},
		{"/answer", wireAnswer{ID: 1, Result: forged}, http.StatusOK},
	} {
		if code, _, msg := post(again.route, again.body); code != again.want {
			t.Fatalf("%s again: %d %s", again.route, code, msg)
		}
		_, res, _ := post("/sync", struct{}{})
		if cmds := commandsJSON(t, res); cmds != "[]" {
			t.Errorf("%s again sent commands: %s", again.route, cmds)
		}
		if strings.Contains(res.HTML, "Mallory") {
			t.Errorf("%s again changed the view:\n%s", again.route, res.HTML)
		}
	}
	if sent() != 1 {
		t.Fatalf("a repeated /perform or /answer sent the mutation again: %d requests", sent())
	}
	if got := requests.sentMutations(); !slices.Equal(got, []string{createUserMutation}) {
		t.Errorf("sent %q", got)
	}

	// The chained query shows one user added, and a second click's
	// command, posted many times at once, is one request more.
	if code, _, msg = post("/perform", wirePerform{ID: 2}); code != http.StatusNoContent {
		t.Fatalf("perform 2: %d %s", code, msg)
	}
	_, res, _ = post("/sync", struct{}{})
	contains(t, res.HTML, `<li>added Ada as User:3: 3 users</li>`)
	code, res, msg = post("/event", wireEvent{Version: 2, Path: "0", Type: "click"})
	if code != http.StatusOK {
		t.Fatalf("second click: %d %s", code, msg)
	}
	contains(t, commandsJSON(t, res), `{"id":3,"module":"graphql","name":"mutation"`)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { post("/perform", wirePerform{ID: 3}) })
	}
	wg.Wait()
	if sent() != 2 {
		t.Fatalf("eight /perform at once sent the mutation %d times, want 1", sent()-1)
	}
	if code, _, msg = post("/perform", wirePerform{ID: 4}); code != http.StatusNoContent {
		t.Fatalf("perform 4: %d %s", code, msg)
	}
	_, res, _ = post("/sync", struct{}{})
	contains(t, res.HTML, `<li>added Ada as User:4: 4 users</li>`)
}

// A discarded mutation can finish between page posts. Keep its report
// until the page asks, even when another finishes before the next sync.
func TestDiscardedMutation(t *testing.T) {
	_, requests, post := mutationServer(t)
	for i := range 2 {
		code, r, msg := post("/event", wireEvent{Version: i, Path: "3", Type: "click"})
		if code != http.StatusOK {
			t.Fatalf("click: %d %s", code, msg)
		}
		contains(t, commandsJSON(t, r), `"module":"graphql","name":"mutation"`)
	}
	for _, id := range []int{2, 1, 2, 1} {
		if code, _, msg := post("/perform", wirePerform{ID: id}); code != http.StatusNoContent {
			t.Fatalf("perform: %d %s", code, msg)
		}
	}
	if got := requests.sentMutations(); !slices.Equal(got, []string{deleteUserMutation, deleteUserMutation}) {
		t.Fatalf("sent %v, want one mutation per click", got)
	}
	const report = "discarded task failed: graphql.mutation"
	for _, want := range [][]string{{report, report}, nil} {
		_, r, _ := post("/sync", struct{}{})
		contains(t, r.HTML, `data-version="2"`, `<ul></ul>`)
		if !r.Unchanged || len(r.Commands) != 0 || !slices.Equal(r.Reports, want) {
			t.Fatalf("sync: %+v, want only reports %v", r, want)
		}
	}
}

// A mutation whose answer the runtime couldn't take (here the server's
// error is raised by the terminal builder) was sent all the same: its
// command stays unanswered, and performing it again sends nothing.
func TestMutationNotSentAgainAfterFailedAnswer(t *testing.T) {
	_, requests, post := mutationServer(t)
	// Rename, with no user added: the server answers an error.
	code, res, msg := post("/event", wireEvent{Version: 0, Path: "1", Type: "click"})
	if code != http.StatusOK {
		t.Fatalf("click: %d %s", code, msg)
	}
	contains(t, commandsJSON(t, res), `{"id":1,"module":"graphql","name":"mutation"`)

	code, _, msg = post("/perform", wirePerform{ID: 1})
	if code != http.StatusInternalServerError || !strings.Contains(msg, "user not found") {
		t.Fatalf("perform: got %d %s, want the server's error", code, msg)
	}
	if got := requests.sentMutations(); !slices.Equal(got, []string{updateUserMutation}) {
		t.Fatalf("sent %q, want the one mutation", got)
	}
	for range 2 {
		code, _, msg = post("/perform", wirePerform{ID: 1})
		if code != http.StatusInternalServerError || !strings.Contains(msg, "its request was sent already, and is not sent again") {
			t.Errorf("perform again: got %d %s, want it refused", code, msg)
		}
	}
	// Nor can the client answer it now.
	if code, _, msg := post("/answer", wireAnswer{ID: 1, Result: `{"data": {"f0": {"name": "x"}}}`}); code == http.StatusOK {
		t.Errorf("answering it: got %d %s, want it refused", code, msg)
	}
	if got := requests.sentMutations(); len(got) != 1 {
		t.Errorf("the mutation was sent %d times, want once", len(got))
	}
	// The visitor's runtime is as it was, and goes on.
	code, res, msg = post("/event", wireEvent{Version: 1, Path: "0", Type: "click"})
	if code != http.StatusOK {
		t.Fatalf("a later click: %d %s", code, msg)
	}
	contains(t, commandsJSON(t, res), `"name":"mutation"`)
}

// A page that goes away while its mutation is on its way doesn't take the
// answer with it: the request is sent, and its answer dispatched, whatever
// becomes of the client's request, so the visitor's runtime knows what came
// of the mutation, and nothing is left to send again.
func TestMutationAnsweredThoughTheClientLeft(t *testing.T) {
	ctx := context.Background()
	mod, err := dang.LoadDir(ctx, appDir(mutationApp), dang.LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mod.Close)
	v, err := newVisitor(ctx, mod)
	if err != nil {
		t.Fatal(err)
	}
	clients, stop, err := dang.GraphQLClients(ctx, appDir(mutationApp))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	requests := countRequests(clients)
	res, err := v.handle(ctx, mod, "", fireCall(wireEvent{Version: 0, Path: "0", Type: "click"}))
	if err != nil {
		t.Fatal(err)
	}
	contains(t, commandsJSON(t, *res), `{"id":1,"module":"graphql","name":"mutation"`)

	// The client's request ends as soon as the import has the mutation.
	leaving, leave := context.WithCancel(ctx)
	clients["Test"] = leavingClient{clients["Test"], leave}
	if err := v.perform(leaving, mod, clients, requestTimeout, 1); err != nil {
		t.Fatalf("perform, the client gone: %v", err)
	}
	if leaving.Err() == nil {
		t.Fatal("the client's request wasn't cancelled")
	}
	// The runtime took the answer: the chained query is its next command.
	contains(t, commandsJSON(t, v.take()), `{"id":2,"module":"graphql","name":"query"`)
	if err := v.perform(ctx, mod, clients, requestTimeout, 2); err != nil {
		t.Fatal(err)
	}
	contains(t, v.take().HTML, `<li>added Ada as User:3: 3 users</li>`)
	// And the mutation went once, however often it is asked for now.
	if err := v.perform(ctx, mod, clients, requestTimeout, 1); err != nil {
		t.Errorf("perform again: %v", err)
	}
	if cmds := commandsJSON(t, v.take()); cmds != "[]" {
		t.Errorf("perform again sent %s", cmds)
	}
	if got := requests.sentMutations(); !slices.Equal(got, []string{createUserMutation}) {
		t.Errorf("sent %q, want the mutation once", got)
	}
}

// leavingClient cancels the request of the client being served once the
// import has answered: a page that went away meanwhile.
type leavingClient struct {
	graphql.Client
	leave context.CancelFunc
}

func (c leavingClient) MakeRequest(ctx context.Context, req *graphql.Request, resp *graphql.Response) error {
	err := c.Client.MakeRequest(ctx, req, resp)
	c.leave()
	return err
}

// stubClient answers every request with data naming how many it got.
type stubClient struct {
	mu       sync.Mutex
	requests []*graphql.Request
}

func (c *stubClient) MakeRequest(_ context.Context, req *graphql.Request, resp *graphql.Response) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.requests = append(c.requests, req)
	*resp.Data.(*json.RawMessage) = json.RawMessage(fmt.Sprintf(`{"f0": %d}`, len(c.requests)))
	return nil
}

func (c *stubClient) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.requests)
}

// The proxy of an app compiled to JS takes the app's mutations, by their
// exact documents like its queries, and relays each one it is posted: with
// a ttl, a query's response is kept and a mutation's never is, nor is one
// answered from what is kept, so the same mutation posted twice is two
// requests.
func TestGraphQLProxyMutations(t *testing.T) {
	queries := &dang.QueryManifest{}
	if _, err := dang.CompileJS(context.Background(), appDir(mutationApp), dang.JSOptions{Queries: queries}); err != nil {
		t.Fatal(err)
	}
	for _, doc := range []string{createUserMutation, updateUserMutation, deleteUserMutation, `query Query { f0: users { id } }`} {
		if !queries.Allows("Test", doc) {
			t.Errorf("%s: refused", doc)
		}
	}

	client := &stubClient{}
	proxy := &graphqlProxy{clients: map[string]graphql.Client{"Test": client}, allow: queries, ttl: time.Minute}
	post := func(p *graphqlProxy, document, operation, variables string) (int, string) {
		t.Helper()
		body, err := json.Marshal(map[string]any{"query": document, "variables": json.RawMessage(variables), "operationName": operation})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("POST", "/graphql/Test", strings.NewReader(string(body)))
		req.SetPathValue("import", "Test")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, req)
		return rec.Code, strings.TrimSpace(rec.Body.String())
	}

	// A query asked twice is sent once: the cache is on.
	const users = `query Query { f0: users { id } }`
	_, first := post(proxy, users, "Query", `{}`)
	_, second := post(proxy, users, "Query", `{}`)
	if client.count() != 1 || first != second {
		t.Fatalf("a query asked twice was sent %d times, answered %s then %s", client.count(), first, second)
	}

	// The same mutation, the same variables, posted twice: two requests,
	// and two answers.
	const remove = `{"v0": "User:1"}`
	code, first := post(proxy, deleteUserMutation, "Mutation", remove)
	if code != http.StatusOK {
		t.Fatalf("the app's mutation: %d %s", code, first)
	}
	_, second = post(proxy, deleteUserMutation, "Mutation", remove)
	if client.count() != 3 {
		t.Errorf("a mutation posted twice was sent %d times, want 2", client.count()-1)
	}
	if first == second {
		t.Errorf("the second mutation was answered with the first's response: %s", second)
	}
	if got := client.requests[2]; got.Query != deleteUserMutation || got.OpName != "Mutation" || fmt.Sprint(got.Variables) != "map[v0:User:1]" {
		t.Errorf("relayed %+v", got)
	}
	// A page that reads after it writes reads what it wrote: relaying
	// the mutations forgot what was kept of the import's queries, so the
	// query is sent again, and then kept again.
	_, fresh := post(proxy, users, "Query", `{}`)
	if client.count() != 4 || fresh == second {
		t.Errorf("the query after the mutations was sent %d times in all (want 4), answered %s", client.count(), fresh)
	}
	if _, kept := post(proxy, users, "Query", `{}`); client.count() != 4 || kept != fresh {
		t.Errorf("the query asked again was sent again, or answered otherwise: %s", kept)
	}

	// Another mutation, of the same field even, isn't the app's: refused,
	// and nothing sent.
	for _, doc := range []string{
		`mutation Mutation($v0: ID!) { f0: deleteUser(id: $v0) f1: deleteUser(id: $v0) }`,
		`mutation Mutation { f0: deleteUser(id: "User:1") }`,
		"# a comment\n" + deleteUserMutation,
		`mutation Mutation($v0: ID!) { f0: touchNode(id: $v0) { id } }`,
	} {
		if code, body := post(proxy, doc, "Mutation", remove); code != http.StatusForbidden {
			t.Errorf("%s: got %d %s, want it refused", doc, code, body)
		}
	}
	if client.count() != 4 {
		t.Errorf("a refused mutation was sent: %d requests", client.count())
	}
	// A refused request forgets nothing.
	if _, kept := post(proxy, users, "Query", `{}`); client.count() != 4 || kept != fresh {
		t.Errorf("a refused mutation made the proxy forget the query: %s", kept)
	}

	// Whatever a document looks like, only one of queries alone is kept:
	// a proxy that holds its pages to no documents keeps no mutation's
	// response either, however it is written.
	open := &graphqlProxy{clients: map[string]graphql.Client{"Test": client}, ttl: time.Minute}
	for _, tc := range []struct{ doc, operation string }{
		{deleteUserMutation, "Mutation"},
		{"# query\n" + deleteUserMutation, "Mutation"},
		{"query Read { users { id } } " + deleteUserMutation, "Mutation"},
		{"query Read { users { id } } " + deleteUserMutation, "Read"},
	} {
		before := client.count()
		post(open, tc.doc, tc.operation, remove)
		post(open, tc.doc, tc.operation, remove)
		if sent := client.count() - before; sent != 2 {
			t.Errorf("%q posted twice was sent %d times, want 2", tc.doc, sent)
		}
	}
}

// What the proxy may keep a response for: a document of queries, read as
// the import reads it.
func TestOnlyQueries(t *testing.T) {
	for doc, want := range map[string]bool{
		`query Query { f0: users { id } }`:                 true,
		`{ users { id } }`:                                 true,
		`query A { a } query B { b }`:                      true,
		"# mutation\nquery Query { a }":                    true,
		deleteUserMutation:                                 false,
		"# query\n" + deleteUserMutation:                   false,
		"  \n\t" + deleteUserMutation:                      false,
		`query A { a } mutation B { b }`:                   false,
		`mutation { b }`:                                   false,
		`subscription S { s }`:                             false,
		`fragment F on User { id }`:                        false,
		`query Query { `:                                   false,
		``:                                                 false,
		`query Query { a } fragment F on User { id }`:      true,
		`mutation M { ...F } fragment F on Mutation { b }`: false,
	} {
		if got := onlyQueries(doc); got != want {
			t.Errorf("%q: got %t, want %t", doc, got, want)
		}
	}
}

// Both hosts give an app one verdict on its mutations, as on its queries
// (TestHostsAgree): one used as its data is the same type error with the
// same hint, and one fetched as a query the same error with none.
func TestHostsAgreeOnMutations(t *testing.T) {
	const adds = `Mutation.createUser(input: {{name: msg, email: msg, age: null :: Int}}).{{name}}`
	for name, tc := range map[string]struct {
		update string
		want   []string
	}{
		"sent": {
			update: "emit send(" + adds + ").map { u => u.name }.attempt(onSuccess: { s => s }, onError: { e => e.message })",
		},
		"as its data": {
			update: "names = [" + adds + ".name]",
			want: []string{
				`field "name" not found in GraphQL.Mutation[{name: String!}!]`,
				"on the web target this is a mutation, not its data: nothing is sent until a host performs it, once",
				"names = [" + adds + ".name]",
			},
		},
		"fetched": {
			update: "emit fetch(" + adds + ").map { u => u.name }.attempt(onSuccess: { s => s }, onError: { e => e.message })",
			want: []string{
				"cannot use GraphQL.Mutation[{name: String!}!]! as GraphQL.Query[r]!: a mutation is not a query, which may be sent again (refetched, cached): a mutation is sent once, by GraphQL.send or a host",
			},
		},
		"in a query block": {
			update: "emit query { " + adds + " }.map { u => u.name }.attempt(onSuccess: { s => s }, onError: { e => e.message })",
			want: []string{
				"a query block only queries: a mutation is described in a mutation block (GraphQL.mutation { ... }, or Web's mutate { ... }), which is sent once",
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := hostApp(t, "target = \"web\"\n", tc.update)
			js, server := hostErrors(t, dir)
			if len(tc.want) == 0 && js != "" {
				t.Errorf("refused:\n%s", js)
			}
			for _, want := range tc.want {
				if !strings.Contains(js, want) {
					t.Errorf("missing %q in:\n%s", want, js)
				}
			}
			if js != server {
				t.Errorf("the hosts disagree:\n%s\n%s", js, server)
			}
			// As `dang <dir>` does, which reads the target the app declares.
			_, err := dang.RunDir(context.Background(), dir, false)
			got := ""
			if err != nil {
				got = err.Error()
			}
			if got != js {
				t.Errorf("dang <dir> disagrees:\n%s\n%s", got, js)
			}
		})
	}
}

// An app that mutates needs a host as one that queries does: its mutations
// post to the proxy holding the credentials, so it is no static site.
func TestSiteRefusesMutations(t *testing.T) {
	for dir, want := range map[string]string{
		appDir(mutationApp): "the app queries and mutates Test",
		hostApp(t, "target = \"web\"\n", `emit send(Mutation.deleteUser(id: msg :: ID!)).map { gone => msg }.attempt(onSuccess: { s => s }, onError: { e => e.message })`): "the app mutates Test",
	} {
		_, err := SiteFiles(context.Background(), dir, dang.JSOptions{})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("got %v, want it refused: %s", err, want)
		}
	}
}
