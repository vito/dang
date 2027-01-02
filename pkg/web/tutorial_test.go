package web

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vito/dang/v2/pkg/dang"
)

// The tutorial (docs/lit/web/tutorial) builds an app step by step. Each
// step's app is in demos/tutorial: the page's ```dang fences, in order, are
// its main.dang, so the code a reader copies is the code these tests run.
var tutorialSteps = []struct {
	page string // in docs/lit/web/tutorial
	app  string // by its path from demos/web (see appDir)
}{
	{"component.md", "../tutorial/1-component"},
	{"query.md", "../tutorial/2-query"},
	{"mutation.md", "../tutorial/3-mutation"},
}

// tutorialScripts drive the steps' apps: a name typed and submitted, then a
// blank one. The apps that load their users start at version 1.
var tutorialScripts = map[string]jsScript{
	"tutorial 1": {app: "../tutorial/1-component", events: []jsEvent{
		{Version: 0, Path: "0.0", Type: "input", Value: "Ada"},
		{Version: 1, Path: "0", Type: "submit"},
		{Version: 2, Path: "0", Type: "submit"},
	}},
	"tutorial 2": {app: "../tutorial/2-query", events: []jsEvent{
		{Version: 1, Path: "0.0", Type: "input", Value: "Ada"},
		{Version: 2, Path: "0", Type: "submit"},
	}},
	"tutorial 3": {app: "../tutorial/3-mutation", events: []jsEvent{
		{Version: 1, Path: "0.0", Type: "input", Value: "Ada"},
		{Version: 2, Path: "0", Type: "submit"},
		{Version: 4, Path: "0", Type: "submit"},
	}},
}

func init() {
	// TestJSMatchesServer holds each step to the same HTML, commands and
	// requests on both hosts.
	for name, script := range tutorialScripts {
		jsScripts[name] = script
	}
}

// Each step does what the tutorial says it does.
func TestTutorial(t *testing.T) {
	t.Run("component", func(t *testing.T) {
		r := serverRunOf(t, tutorialScripts["tutorial 1"])
		contains(t, strings.Join(r.host.log, "\n"),
			`cmd dom.focus {"selector":"input"}`,
			`<ul><li>Ada</li></ul>`,
		)
		if total := r.requests.total(); total != 0 {
			t.Errorf("sent %d GraphQL requests, want none", total)
		}
	})
	t.Run("query", func(t *testing.T) {
		r := serverRunOf(t, tutorialScripts["tutorial 2"])
		contains(t, strings.Join(r.host.log, "\n"),
			`<ul><li>John Doe</li><li>Jane Smith</li></ul>`,
			`<ul><li>John Doe</li><li>Jane Smith</li><li>Ada</li></ul>`,
		)
		if total := r.requests.total(); total != 1 {
			t.Errorf("sent %d GraphQL requests, want 1", total)
		}
	})
	t.Run("mutation", func(t *testing.T) {
		r := serverRunOf(t, tutorialScripts["tutorial 3"])
		log := strings.Join(r.host.log, "\n")
		contains(t, log,
			`cmd graphql.mutation {"api":"Demo","query":"mutation Mutation($v0: CreateUserInput!) { f0: createUser(input: $v0) { id } }","variables":{"v0":{"name":"Ada","email":"ada@example.com"}},"operationName":"Mutation"}`,
			`<ul><li>John Doe</li><li>Jane Smith</li><li>Ada</li></ul>`,
		)
		// The load, the mutation, and the query chained on it; the blank
		// name sends nothing.
		if n := len(mutationCommands(r.host.log)); n != 1 {
			t.Errorf("%d mutation commands, want 1:\n%s", n, log)
		}
		if total := r.requests.total(); total != 3 {
			t.Errorf("sent %d GraphQL requests, want 3", total)
		}
	})
}

// peopleServer is the tutorial's API, answering each request when the test says
// and as it says: "list", or "create NAME", in the order they came.
type peopleServer struct {
	*httptest.Server
	mu      sync.Mutex
	got     []string
	answers []chan string
}

// lost answers a request that was handled by cutting its connection.
const lost = "lost"

func newPeopleServer(t *testing.T) *peopleServer {
	s := &peopleServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Query     string
			Variables struct{ V0 struct{ Name string } }
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		what := "list"
		if strings.HasPrefix(req.Query, "mutation") {
			what = "create " + req.Variables.V0.Name
		}
		answer := make(chan string, 1)
		s.mu.Lock()
		s.got, s.answers = append(s.got, what), append(s.answers, answer)
		s.mu.Unlock()
		select {
		case body := <-answer:
			if body == lost {
				panic(http.ErrAbortHandler)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, body)
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() {
		s.CloseClientConnections()
		s.Close()
	})
	return s
}

func (s *peopleServer) requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.got)
}

// answer answers the request after the first before, once it came. It must be
// what, and stay the last while it waits: the page is given time to send more.
func (s *peopleServer) answer(t *testing.T, before int, what, body string) {
	t.Helper()
	eventually(t, func() bool { return len(s.requests()) > before }, func() string { return "nothing sent, want " + what })
	time.Sleep(200 * time.Millisecond)
	if got := s.requests()[before:]; !slices.Equal(got, []string{what}) {
		t.Fatalf("sent %q, want only %q until it is answered", got, what)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answers[before] <- body
}

// people is the answer to a list.
func people(names ...string) string {
	users := make([]map[string]string, len(names))
	for i, name := range names {
		users[i] = map[string]string{"name": name}
	}
	body, _ := json.Marshal(map[string]any{"data": map[string]any{"f0": users}})
	return string(body)
}

// The mutation step's app asks for one thing at a time, on both hosts. A name
// submitted while the first load, a mutation or the load after it is on its way
// isn't sent, and stays typed; once that is answered, or failed, submitting
// sends it.
func TestTutorialAddsOneAtATime(t *testing.T) {
	const (
		created = `{"data": {"f0": {"id": "User:9"}}}`
		down    = `{"errors": [{"message": "the list is down"}]}`
	)
	api := newPeopleServer(t)
	main, err := os.ReadFile(filepath.Join(appDir("../tutorial/3-mutation"), "main.dang"))
	if err != nil {
		t.Fatal(err)
	}
	schema, err := os.ReadFile(filepath.Join("..", "..", "tests", "gqlserver", "schema.graphqls"))
	if err != nil {
		t.Fatal(err)
	}
	dir := writeApp(t, map[string]string{
		"schema.graphqls": string(schema),
		"app/dang.toml":   "[imports.Demo]\nschema = \"../schema.graphqls\"\nendpoint = \"" + api.URL + "\"\n",
		"app/main.dang":   string(main),
	})
	const submit = `fire("0", "submit")`
	add := func(name string) string { return `fire("0.0", "input", {value: "` + name + `"}); ` + submit }

	onHosts(t, dir, func(t *testing.T, _ string, host http.Handler) {
		t.Run("overlapping", func(t *testing.T) {
			t.Cleanup(api.CloseClientConnections)
			at := len(api.requests())
			page := open(t, host)
			page.run(add("Ada"))
			api.answer(t, at, "list", people("John"))
			page.until("<li>John</li>", `value="Ada"`)

			page.run(submit + "; " + submit + "; " + add("Bob"))
			api.answer(t, at+1, "create Ada", created)
			page.run(add("Bob"))
			api.answer(t, at+2, "list", people("John", "Ada"))
			page.until("<li>Ada</li>", `value="Bob"`)

			page.run(submit)
			api.answer(t, at+3, "create Bob", created)
			api.answer(t, at+4, "list", people("John", "Ada", "Bob"))
			page.until("<li>Bob</li>")
			page.settled("<li>", 3)
			page.noErrors()
			if got := api.requests()[at:]; len(got) != 5 {
				t.Errorf("sent %q, want 5 requests", got)
			}
		})
		t.Run("failing", func(t *testing.T) {
			t.Cleanup(api.CloseClientConnections)
			at := len(api.requests())
			page := open(t, host)
			api.answer(t, at, "list", down)
			page.until("<p>the list is down</p>")

			// It may have been written: only the visitor asks again.
			page.run(add("Ada"))
			api.answer(t, at+1, "create Ada", lost)
			page.until("<p>GraphQL request to Demo failed")
			page.settled("<li>", 0)
			page.run(add("Ada"))
			api.answer(t, at+2, "create Ada", created)
			api.answer(t, at+3, "list", down)
			page.until("<p>the list is down</p>")

			page.run(add("Bob"))
			api.answer(t, at+4, "create Bob", created)
			api.answer(t, at+5, "list", people("Ada", "Ada", "Bob"))
			page.until("<li>Bob</li>", "<p></p>")
			page.settled("<li>", 3)
			page.noErrors()
			if got := api.requests()[at:]; len(got) != 6 {
				t.Errorf("sent %q, want 6 requests", got)
			}
		})
	})
}

// The tutorial's code is its apps' code.
func TestTutorialIsTheApps(t *testing.T) {
	fence := regexp.MustCompile("(?ms)^```dang\n(.*?)^```$")
	for _, step := range tutorialSteps {
		t.Run(step.page, func(t *testing.T) {
			doc, err := os.ReadFile(filepath.Join("..", "..", "docs", "lit", "web", "tutorial", step.page))
			if err != nil {
				t.Fatal(err)
			}
			var parts []string
			for _, m := range fence.FindAllStringSubmatch(string(doc), -1) {
				parts = append(parts, m[1])
			}
			app, err := os.ReadFile(filepath.Join(appDir(step.app), "main.dang"))
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(parts, "\n"); got != string(app) {
				t.Errorf("the page's ```dang fences, joined by blank lines, aren't %s/main.dang:\n%s", step.app, got)
			}
		})
	}
}

// The first step needs no host, and builds as a static site; the steps
// querying GraphQL are refused one, the last as the page on shipping shows.
func TestTutorialSites(t *testing.T) {
	ship, err := os.ReadFile(filepath.Join("..", "..", "docs", "lit", "web", "tutorial", "ship.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range tutorialSteps {
		_, err := SiteFiles(context.Background(), appDir(step.app), dang.JSOptions{})
		if step.page == "component.md" {
			if err != nil {
				t.Errorf("%s: %v", step.app, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), "the app queries ") || !strings.Contains(err.Error(), "dang serve") {
			t.Errorf("%s: got %v, want a refusal pointing at dang serve", step.app, err)
		} else if said := strings.Replace(err.Error(), appDir(step.app), "people", 1); step.page == "mutation.md" && !strings.Contains(string(ship), said) {
			t.Errorf("ship.md doesn't show the refusal: %s", said)
		}
	}
}
