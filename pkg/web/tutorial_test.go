package web

import (
	"context"
	"strings"
	"testing"

	"github.com/vito/dang/v2/pkg/dang"
)

// The tutorial (docs/lit/web/tutorial) builds an app step by step. Each
// step's page runs its app's main.dang, from demos/tutorial (docs/go's
// TestTutorialApps), so the code a reader edits is the code these tests
// run.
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

// The first step needs no host, and builds as a static site; the steps
// querying GraphQL are refused one.
func TestTutorialSites(t *testing.T) {
	for _, step := range tutorialSteps {
		dir := appDir(step.app)
		js, err := dang.CompileJS(context.Background(), dir, dang.JSOptions{})
		if err != nil {
			t.Fatal(err)
		}
		_, err = SiteFiles(dir, js)
		if step.page == "component.md" {
			if err != nil {
				t.Errorf("%s: %v", step.app, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), "queries GraphQL (Demo)") {
			t.Errorf("%s: got %v, want a refusal pointing at dang serve", step.app, err)
		}
	}
}
