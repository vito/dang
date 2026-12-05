package live

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Khan/genqlient/graphql"
	"github.com/vito/dang/v2/pkg/dang"
)

// Probes of the hosts from the red team's side, asserting what happens at
// this commit.

// DEFECT (the hosts read a hand-built command differently). A command is
// plain data, and Cmd a public constructor: an app can emit a
// "graphql.query" command whose request is a mutation it wrote as text.
// The server host sends it, with the import's credentials: it sends
// whatever request the runtime holds. Compiled to JS, the same command
// posts to the proxy, which has no such document and refuses it. One app,
// two behaviours, and on the server a mutation no checker ever saw, sent
// as a query.
func TestRedteamHandwrittenMutationCommand(t *testing.T) {
	const handwritten = `mutation { deleteUser(id: \"User:1\") }`
	dir := hostApp(t, "target = \"web\"\n",
		`emit Cmd("graphql", "query", args: JSON.encode({{api: "Test", query: "`+handwritten+`"}})).decoding { r => r }`)
	document := strings.ReplaceAll(handwritten, `\"`, `"`)
	if js, server := hostErrors(t, dir); js != "" || server != "" {
		t.Fatalf("refused:\n%s\n%s", js, server)
	}

	// On the server: performed, as any query command is.
	ctx := context.Background()
	mod, err := dang.LoadDir(dang.ContextWithTarget(ctx, dang.TargetWeb), dir, dang.LoadOptions{})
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
	v := &visitor{runtime: runtime}
	_, cmds, err := v.handle(ctx, mod, `live.dispatch("go")`)
	if err != nil {
		t.Fatal(err)
	}
	contains(t, cmds, `{"id":1,"module":"graphql","name":"query"`)
	stub := &stubClient{}
	if _, _, err := v.perform(ctx, mod, map[string]graphql.Client{"Test": stub}, 1); err != nil {
		t.Fatalf("perform: %v", err)
	}
	if stub.count() != 1 || stub.requests[0].Query != document {
		t.Fatalf("the server sent %d requests (%+v), want the handwritten mutation once", stub.count(), stub.requests)
	}

	// Compiled to JS: the proxy holds the page to the documents the
	// compiler wrote, and this isn't one.
	queries := &dang.QueryManifest{}
	if _, err := dang.CompileJS(ctx, dir, dang.JSOptions{Queries: queries}); err != nil {
		t.Fatal(err)
	}
	relayed := &stubClient{}
	proxy := &graphqlProxy{clients: map[string]graphql.Client{"Test": relayed}, allow: queries}
	body, _ := json.Marshal(map[string]any{"api": "Test", "query": document})
	req := httptest.NewRequest("POST", "/graphql/Test", strings.NewReader(string(body)))
	req.SetPathValue("import", "Test")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	proxy.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || relayed.count() != 0 {
		t.Fatalf("the proxy answered %d and relayed %d requests, want it refused", rec.Code, relayed.count())
	}
}

// gatedClient answers each request once its gate is opened, saying when it
// has arrived: an import whose requests take a while, in an order the test
// picks.
type gatedClient struct {
	mu      sync.Mutex
	n       int
	arrived chan string
	gates   map[string]chan struct{}
}

func (c *gatedClient) MakeRequest(_ context.Context, req *graphql.Request, resp *graphql.Response) error {
	kind := "query"
	if strings.HasPrefix(req.Query, "mutation") {
		kind = "mutation"
	}
	c.mu.Lock()
	c.n++
	n := c.n
	gate := c.gates[kind]
	c.mu.Unlock()
	if gate != nil {
		c.arrived <- kind
		<-gate
	}
	*resp.Data.(*json.RawMessage) = json.RawMessage(`{"f0": ` + string(rune('0'+n)) + `}`)
	return nil
}

func (c *gatedClient) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n
}

// Holds: under --graphql-ttl, no interleaving of a query and a mutation
// leaves the proxy keeping what the query read before the mutation. A
// query on its way when a mutation is relayed isn't kept; nor is one that
// was answered while the mutation was on its way.
func TestRedteamProxyKeepsNothingStaleAcrossAMutation(t *testing.T) {
	const users = `query Query { f0: users { id } }`
	post := func(p *graphqlProxy, document string) string {
		body, _ := json.Marshal(map[string]any{"query": document})
		req := httptest.NewRequest("POST", "/graphql/Test", strings.NewReader(string(body)))
		req.SetPathValue("import", "Test")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Errorf("%s: %d %s", document, rec.Code, rec.Body)
		}
		return strings.TrimSpace(rec.Body.String())
	}
	wait := func(c *gatedClient, kind string) {
		t.Helper()
		select {
		case got := <-c.arrived:
			if got != kind {
				t.Fatalf("a %s arrived, want a %s", got, kind)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("no %s arrived", kind)
		}
	}

	t.Run("a query on its way", func(t *testing.T) {
		gate := make(chan struct{})
		client := &gatedClient{arrived: make(chan string, 4), gates: map[string]chan struct{}{"query": gate}}
		proxy := &graphqlProxy{clients: map[string]graphql.Client{"Test": client}, ttl: time.Minute}
		done := make(chan string)
		go func() { done <- post(proxy, users) }()
		wait(client, "query")
		// The mutation goes and comes back while the query waits.
		post(proxy, deleteUserMutation)
		close(gate)
		old := <-done
		client.mu.Lock()
		client.gates = nil
		client.mu.Unlock()
		if fresh := post(proxy, users); client.count() != 3 || fresh == old {
			t.Errorf("the query read before the mutation was kept: %d requests, %s then %s", client.count(), old, fresh)
		}
	})

	t.Run("a mutation on its way", func(t *testing.T) {
		gate := make(chan struct{})
		client := &gatedClient{arrived: make(chan string, 4), gates: map[string]chan struct{}{"mutation": gate}}
		proxy := &graphqlProxy{clients: map[string]graphql.Client{"Test": client}, ttl: time.Minute}
		done := make(chan string)
		go func() { done <- post(proxy, deleteUserMutation) }()
		wait(client, "mutation")
		// A query answered meanwhile: by an import that may not have
		// applied the mutation yet.
		old := post(proxy, users)
		close(gate)
		<-done
		if fresh := post(proxy, users); client.count() != 3 || fresh == old {
			t.Errorf("the query answered during the mutation was kept: %d requests, %s then %s", client.count(), old, fresh)
		}
	})
}
