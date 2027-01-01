package web

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vito/dang/v2/pkg/dang"
)

// implicitScript drives testdata/implicit, an app fetching one query
// written as a GraphQL expression and as the query block of the same body,
// and one held in a binding first.
var implicitScript = jsScript{app: "../../pkg/web/testdata/implicit", events: []jsEvent{
	{Version: 0, Path: "0", Type: "click"},
	{Version: 2, Path: "1", Type: "click"},
	{Version: 4, Path: "2", Type: "click"},
}}

func init() {
	// On the web target a GraphQL expression is a query either host sends:
	// TestJSMatchesServer holds the two to the same HTML, commands and
	// requests.
	jsScripts["implicit"] = implicitScript
	jsScripts["task"] = jsScript{app: implicitScript.app, events: []jsEvent{
		{Version: 0, Path: "3", Type: "click"},
	}, maxRequests: 2}
}

func TestTaskChain(t *testing.T) {
	r := serverRunOf(t, jsScripts["task"])
	if !slices.Equal(r.performed, []int{1, 1}) || r.requests.total() != 2 {
		t.Errorf("requests per command: %v, total %d", r.performed, r.requests.total())
	}
	contains(t, r.view(), `data-version="2"`, `<ul><li>chain: John Doe</li></ul>`)
}

// A GraphQL expression in a web app is the query it describes: the command
// fetching it is the one fetching the block of the same body, a request
// each, sent by the host and never where the expression is evaluated, and
// its document one of those the proxy relays.
func TestImplicitQuery(t *testing.T) {
	r := serverRunOf(t, implicitScript)
	log := strings.Join(r.host.log, "\n")
	const named = `cmd graphql.query {"api":"Test","query":"query Query { f0: primaryUser { name } }","variables":{},"operationName":"Query"}`
	if n := strings.Count(log, named); n != 2 {
		t.Errorf("the expression and the block sent %d commands alike, want 2:\n%s", n, log)
	}
	contains(t, log,
		`cmd graphql.query {"api":"Test","query":"query Query { f0: serverInfo { version } }","variables":{},"operationName":"Query"}`,
		`<ul><li>implicit: John Doe</li><li>explicit: John Doe</li><li>version 1.0.0</li></ul>`,
	)
	// Each command is one request, and nothing else sent any.
	if want := []int{1, 1, 1}; !slices.Equal(r.performed, want) {
		t.Errorf("requests per query: got %v, want %v", r.performed, want)
	}
	if total := r.requests.total(); total != 3 {
		t.Errorf("the server sent %d requests, want 3", total)
	}

	queries := &dang.QueryManifest{}
	if _, err := dang.CompileJS(context.Background(), appDir(implicitScript.app), dang.JSOptions{Queries: queries}); err != nil {
		t.Fatal(err)
	}
	for _, doc := range []string{
		`query Query { f0: primaryUser { name } }`,
		// Only ever written as an expression.
		`query Query { f0: serverInfo { version } }`,
	} {
		if !queries.Allows("Test", doc) {
			t.Errorf("%s: refused", doc)
		}
	}
	if queries.Allows("Test", `query Query { f0: primaryUser { name emails } }`) {
		t.Error("a query the app doesn't describe is allowed")
	}
}

// hostApp writes a web app importing Test, whose endpoint nothing answers,
// under the given dang.toml lines, whose update runs the statement.
func hostApp(t *testing.T, config, update string) string {
	t.Helper()
	schema, err := filepath.Abs(filepath.Join("..", "..", "tests", "gqlserver", "schema.graphqls"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	files := map[string]string{
		"dang.toml": config + fmt.Sprintf("\n[imports.Test]\nschema = %q\nendpoint = \"http://127.0.0.1:1/query\"\n", schema),
		"main.dang": `import HTML
import Web
import Test

type App implements Component[String!] {
  names: [String!]! = []

  update(msg: String!): App! {
    ` + update + `
    self
  }

  view: View[String!]! { p(names.join(", ")) }
}

let app = start(App)
`,
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// hostErrors loads the app in dir each way a host serves it, returning the
// errors without what each says it was doing.
func hostErrors(t *testing.T, dir string) (js, server string) {
	t.Helper()
	text := func(server bool) string {
		host, err := NewHost(context.Background(), dir, Options{Server: server, Logf: t.Logf})
		if err != nil {
			msg := strings.TrimPrefix(err.Error(), "loading "+dir+": ")
			return strings.TrimPrefix(msg, "compiling "+dir+" to JS: ")
		}
		host.Close()
		return ""
	}
	return text(false), text(true)
}

// A host builds an app for the web target, however it serves it. An app
// importing GraphQL must say so in its dang.toml, where the editor and
// `dang <dir>` read the target; one that does is served.
func TestHostTarget(t *testing.T) {
	const fetches = "emit fetch(primaryUser.{{name}}).map { u => u.name }.attempt(onSuccess: { s => s }, onError: { e => e.message })"

	js, server := hostErrors(t, hostApp(t, "", fetches))
	for mode, msg := range map[string]string{"compiled to JS": js, "on the server": server} {
		for _, want := range []string{
			"Test is a GraphQL import in a build for the web target (dang serve, dang build), which ",
			"dang.toml doesn't declare: add `target = \"web\"` at its top level",
			"import Test",
		} {
			if !strings.Contains(msg, want) {
				t.Errorf("%s, undeclared: missing %q in:\n%s", mode, want, msg)
			}
		}
	}
	if js != server {
		t.Errorf("the hosts disagree:\n%s\n%s", js, server)
	}

	if js, server := hostErrors(t, hostApp(t, "target = \"web\"\n", fetches)); js != "" || server != "" {
		t.Errorf("declared: refused\n%s\n%s", js, server)
	}
}

// Both hosts give an app one verdict: a query used as its data is the same
// type error, with the same hint, compiled to JS or loaded on the server.
func TestHostsAgree(t *testing.T) {
	dir := hostApp(t, "target = \"web\"\n", "names = [primaryUser.{{name}}.name]")
	js, server := hostErrors(t, dir)
	for _, want := range []string{
		`field "name" not found in GraphQL.Query[{name: String!}!]`,
		"on the web target this is a query, not its data",
		"names = [primaryUser.{{name}}.name]",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("missing %q in:\n%s", want, js)
		}
	}
	if js != server {
		t.Errorf("the hosts disagree:\n%s\n%s", js, server)
	}
	// As `dang <dir>` does, which reads the target the app declares.
	_, err := dang.RunDir(context.Background(), dir, false)
	if err == nil || err.Error() != js {
		t.Errorf("dang <dir> disagrees:\n%v\n%s", err, js)
	}
}
