package web

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/Khan/genqlient/graphql"
	"github.com/vito/dang/v2/pkg/dang"
	"github.com/vito/dang/v2/tests/gqlserver"
)

// demoServer is a Demo import with a server of its own, holding a user named
// name besides the ones it starts with, and the count of what it is sent.
func demoServer(t *testing.T, name string) (dang.ImportConfig, *requestCounter) {
	t.Helper()
	demo, err := gqlserver.ImportConfig("Demo")
	if err != nil {
		t.Fatal(err)
	}
	var added any
	if err := demo.Client.MakeRequest(context.Background(), &graphql.Request{
		Query:     `mutation($name: String!) { createUser(input: {name: $name, email: "x@example.com"}) { id } }`,
		Variables: map[string]any{"name": name},
	}, &graphql.Response{Data: &added}); err != nil {
		t.Fatal(err)
	}
	clients := map[string]graphql.Client{"Demo": demo.Client}
	requests := countRequests(clients)
	demo.Client = clients["Demo"]
	return demo, requests
}

// tutorialFS is a tutorial step's app, as an embedder's FS.
func tutorialFS(t *testing.T, app string) fstest.MapFS {
	t.Helper()
	src, err := os.ReadFile(filepath.Join(appDir("../tutorial/"+app), "main.dang"))
	if err != nil {
		t.Fatal(err)
	}
	return fstest.MapFS{"app/main.dang": {Data: src}}
}

// performAll performs the queries and mutations among u's commands, and among
// those each sync hands over, until there are none. It returns the last
// update and the ids it performed.
func performAll(t *testing.T, visit *Visit, u Update) (Update, []int) {
	t.Helper()
	var ids []int
	for range 10 {
		var cmds []struct {
			ID     int    `json:"id"`
			Module string `json:"module"`
		}
		if err := json.Unmarshal([]byte(u.Commands), &cmds); err != nil {
			t.Fatal(err)
		}
		sent := false
		for _, cmd := range cmds {
			if cmd.Module != "graphql" {
				continue
			}
			if err := visit.Perform(context.Background(), cmd.ID); err != nil {
				t.Fatal(err)
			}
			ids, sent = append(ids, cmd.ID), true
		}
		if !sent {
			return u, ids
		}
		var err error
		if u, err = visit.Sync(context.Background(), "", nil); err != nil {
			t.Fatal(err)
		}
	}
	t.Fatal("the app never stops sending")
	return u, ids
}

// An app's imports are LoadApp's, or the context's if it is given none: it is
// checked against the one it sends its requests with.
func TestEmbeddedImports(t *testing.T) {
	for _, tc := range []struct {
		name string
		// The servers of the imports given each way, by the user each has.
		context, explicit []string
		want              string // the server sent to
	}{
		{name: "explicit", explicit: []string{"one"}, want: "one"},
		{name: "context", context: []string{"one"}, want: "one"},
		{name: "explicit over context", context: []string{"one"}, explicit: []string{"two"}, want: "two"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			servers := map[string]*requestCounter{}
			serve := func(names []string) (configs []dang.ImportConfig) {
				for _, name := range names {
					config, requests := demoServer(t, name)
					servers[name] = requests
					configs = append(configs, config)
				}
				return configs
			}
			ctx := context.Background()
			if tc.context != nil {
				ctx = dang.ContextWithImportConfigs(ctx, serve(tc.context)...)
			}
			app, err := LoadApp(ctx, tutorialFS(t, "2-query"), "app", serve(tc.explicit)...)
			if err != nil {
				t.Fatal(err)
			}
			defer app.Close()
			visit, start, err := app.Start(ctx)
			if err != nil {
				t.Fatal(err)
			}
			u, _ := performAll(t, visit, start)
			contains(t, u.HTML, "<li>"+tc.want+"</li>")
			for name, requests := range servers {
				want := 0
				if name == tc.want {
					want = 1
				}
				if got := requests.total(); got != want {
					t.Errorf("server %s was sent %d requests, want %d", name, got, want)
				}
			}
		})
	}
}

// Two imports of one name are refused, whichever comes first or has the
// client, and however they are given: checking would use one, and sending
// perhaps the other.
func TestEmbeddedImportsOfOneName(t *testing.T) {
	one, oneRequests := demoServer(t, "one")
	two, twoRequests := demoServer(t, "two")
	schemaOnly := one
	schemaOnly.Client = nil
	module := dang.ImportConfig{Name: "Demo", DangModuleDir: t.TempDir()}
	for name, imports := range map[string][]dang.ImportConfig{
		"one, two":            {one, two},
		"two, one":            {two, one},
		"schema only, client": {schemaOnly, one},
		"client, schema only": {one, schemaOnly},
		"client, Dang module": {one, module},
	} {
		t.Run(name, func(t *testing.T) {
			const want = "2 imports are named Demo"
			ctx := context.Background()
			inContext := dang.ContextWithImportConfigs(ctx, imports...)
			if _, err := LoadApp(ctx, tutorialFS(t, "2-query"), "app", imports...); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("explicit: got %v, want %q", err, want)
			}
			if _, err := LoadApp(inContext, tutorialFS(t, "2-query"), "app"); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("the context's: got %v, want %q", err, want)
			}
			// The context's don't count where there are explicit ones.
			app, err := LoadApp(inContext, tutorialFS(t, "2-query"), "app", one)
			if err != nil {
				t.Fatal(err)
			}
			app.Close()
		})
	}
	if n := oneRequests.total() + twoRequests.total(); n != 0 {
		t.Errorf("loading sent %d requests", n)
	}
}

// An import with only a schema is enough to check against, but not to send
// with: an app describing a request to it, or whose library does, is refused
// as it loads.
func TestEmbeddedImportsWithoutClients(t *testing.T) {
	ctx := context.Background()
	schemaOnly, _ := demoServer(t, "one")
	schemaOnly.Client = nil
	library := dang.ImportConfig{Name: "Users", DangModuleDir: filepath.Join(filepath.Dir(writeApp(t, usersFiles)), "users")}
	const start = "let app = start(Counter)\n"
	for name, tc := range map[string]struct {
		src    string
		config dang.ImportConfig
		want   string // "" for an app accepted
	}{
		"nothing sent": {
			src:    "import Demo\n" + counterApp + "let ada = CreateUserInput(name: \"Ada\", email: \"ada@example.com\")\n" + start,
			config: schemaOnly,
		},
		"a query block": {
			src:    "import Demo\n" + counterApp + "let q = GraphQL.query { users.{{name}} }\n" + start,
			config: schemaOnly,
			want:   "the app queries Demo, which has no client",
		},
		"expressions": {
			src:    "import Demo\n" + counterApp + "let q = users.{{name}}\nlet m = Mutation.deleteUser(id: \"1\")\n" + start,
			config: schemaOnly,
			want:   "the app queries and mutates Demo, which has no client",
		},
		"a library": {
			src:    usersFiles["app/main.dang"],
			config: library,
			want:   "Users queries and mutates Test, which has no client",
		},
	} {
		t.Run(name, func(t *testing.T) {
			app, err := LoadApp(ctx, fstest.MapFS{"app/main.dang": {Data: []byte(tc.src)}}, "app", tc.config)
			if err == nil {
				app.Close()
			}
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("got %v, want %q", err, tc.want)
			}
		})
	}
}

// answering is a client answering every request with its data, as JSON.
type answering string

func (a answering) MakeRequest(_ context.Context, _ *graphql.Request, resp *graphql.Response) error {
	return json.Unmarshal([]byte(a), resp.Data)
}

// A library's requests are sent with the embedder's import of the name the
// library uses, as the server sends them with the app's.
func TestEmbeddedLibraryClients(t *testing.T) {
	ctx := context.Background()
	users := filepath.Join(filepath.Dir(writeApp(t, usersFiles)), "users")
	app, err := LoadApp(ctx, fstest.MapFS{"app/main.dang": {Data: []byte(usersFiles["app/main.dang"])}}, "app",
		dang.ImportConfig{Name: "Users", DangModuleDir: users},
		dang.ImportConfig{Name: "Test", Client: answering(`{"f0": [{"name": "ann"}]}`)})
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	visit, start, err := app.Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := performAll(t, visit, start)
	contains(t, u.HTML, "<li>ann</li>")
}

// Two apps of one source each have the server they are given, though they
// share the std modules, and performing a command again sends nothing.
func TestEmbeddedInstances(t *testing.T) {
	ctx := context.Background()
	std := &sync.Map{}
	type instance struct {
		visit    *Visit
		requests *requestCounter
	}
	open := func(name string) instance {
		demo, requests := demoServer(t, name)
		app, err := LoadApp(dang.WithStdModuleCache(ctx, std), tutorialFS(t, "3-mutation"), "app", demo)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(app.Close)
		visit, start, err := app.Start(ctx)
		if err != nil {
			t.Fatal(err)
		}
		u, _ := performAll(t, visit, start)
		contains(t, u.HTML, "<li>"+name+"</li>")
		return instance{visit, requests}
	}
	one, two := open("one"), open("two")
	event := func(ev Event) Update {
		t.Helper()
		var version string
		now, err := one.visit.Sync(ctx, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fmt.Sscanf(now.HTML[strings.Index(now.HTML, "data-version="):], "data-version=%q", &version); err != nil {
			t.Fatal(err)
		}
		ev.Version, _ = strconv.Atoi(version)
		u, err := one.visit.Event(ctx, "", ev)
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	event(Event{Path: "0.0", Type: "input", Value: "Ada"})
	u, ids := performAll(t, one.visit, event(Event{Path: "0", Type: "submit"}))
	contains(t, u.HTML, "<li>one</li><li>Ada</li>")
	for _, id := range ids {
		if err := one.visit.Perform(ctx, id); err != nil {
			t.Error(err)
		}
	}
	if got := len(one.requests.sentMutations()); got != 1 {
		t.Errorf("sent %d mutations, want 1", got)
	}
	if got := one.requests.total(); got != 3 { // the mutation, and a load before and after
		t.Errorf("sent %d requests, want 3", got)
	}
	if got := two.requests.total(); got != 1 {
		t.Errorf("the other app's server was sent %d requests, want its load", got)
	}
}
