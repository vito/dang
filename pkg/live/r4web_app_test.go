package live

import (
	"context"
	"os/exec"
	"strings"
	"testing"

	"github.com/vito/dang/v2/pkg/dang"
)

// r4AppScript drives testdata/r4web, r4-web's round-6 probe app: a users
// admin with a loading state, a create form with an optimistic row, a
// rename, a remove that refetches, and a failing write that is rolled back.
var r4AppScript = jsScript{app: "../../pkg/live/testdata/r4web", events: r4Events}

// The view: section [0 p.status, 1 form [0 name, 1 email, 2 age, 3 Add],
// 2 ul [li [0 span, 1 Rename, 2 Remove]], 3 Remove-404, 4 p.error].
var r4Events = []jsEvent{
	// Version 1: the list loaded (two users).
	{Version: 1, Path: "1.0", Type: "input", Value: "Ada"},
	{Version: 2, Path: "1.1", Type: "input", Value: "ada@example.com"},
	{Version: 3, Path: "1.2", Type: "input", Value: "36"},
	// Submit: the optimistic row (4), then the server's (5).
	{Version: 4, Path: "1", Type: "submit"},
	// Rename the new user (the third row) to what the name field holds.
	{Version: 5, Path: "1.0", Type: "input", Value: "Grace"},
	{Version: 6, Path: "2.2.1", Type: "click"},
	// Remove it: pending (8), then the refetched list (9).
	{Version: 8, Path: "2.2.2", Type: "click"},
	// A write that fails: rolled back, with the error shown.
	{Version: 9, Path: "3", Type: "click"},
	// Submit with an age that is no number.
	{Version: 10, Path: "1.0", Type: "input", Value: "Bob"},
	{Version: 11, Path: "1.2", Type: "input", Value: "old"},
	{Version: 12, Path: "1", Type: "submit"},
}

// TestR4WebApp is a probe: it reports what checking the app says, and, when
// it is accepted, what each host rendered and sent.
func TestR4WebApp(t *testing.T) {
	dir := appDir(r4AppScript.app)
	js, server := hostErrors(t, dir)
	if js != "" || server != "" {
		r4Report(t, "JS:\n%s", js)
		if server != js {
			r4Report(t, "SERVER DIFFERS:\n%s", server)
		}
		return
	}
	r := serverRunOf(t, r4AppScript)
	r4Report(t, "SERVER LOG:\n%s", strings.Join(r.host.log, "\n"))
	r4Report(t, "server requests: %d, mutations:\n%s", r.requests.total(), strings.Join(r.requests.sentMutations(), "\n"))

	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	log, requests := jsRun(t, node, r4AppScript)
	if got, want := strings.Join(log, "\n"), strings.Join(r.host.log, "\n"); got != want {
		r4Report(t, "JS LOG DIFFERS:\n%s", got)
	} else {
		r4Report(t, "JS log identical to the server's (%d entries), %d requests", len(log), requests.total())
	}
	bundle, err := dang.CompileJS(context.Background(), dir, dang.JSOptions{})
	if err == nil {
		r4Report(t, "bundle: %d bytes", len(bundle))
	}
}

// TestR4WebDoubleClick probes the guard the docs recommend against a
// command emitted twice: two clicks on one Remove button, from the same
// view, before the first is answered.
func TestR4WebDoubleClick(t *testing.T) {
	r := startServer(t, r4AppScript)
	click := fireSrc(jsEvent{Version: 1, Path: "2.1.2", Type: "click"})
	_, first := r.handle(t, click)
	_, second := r.handle(t, click)
	r4Report(t, "first click:  %s\nsecond click: %s", first, second)
}

// TestR4WebInputConstructor probes an input object written with its
// constructor, as a script writes it, in a web app: what each host makes of
// it.
func TestR4WebInputConstructor(t *testing.T) {
	ctx := context.Background()
	for name, update := range map[string]string{
		"constructor": `emit send(Mutation.updateUser(id: id, input: UpdateUserInput(name: draft)).{{name}}).map { u => Loaded([u!.name]) }`,
		"record":      `emit send(Mutation.updateUser(id: id, input: {{name: draft :: String, email: null :: String, age: null :: Int}}).{{name}}).map { u => Loaded([u!.name]) }`,
	} {
		dir := r4App(t, "target = \"web\"\n", "", update, "")
		mod, err := dang.LoadDir(ctx, dir, dang.LoadOptions{})
		if err != nil {
			r4Report(t, "%s: the server's loader refuses it:\n%v", name, err)
		} else {
			session, err := mod.NewSession(ctx)
			if err != nil {
				t.Fatal(err)
			}
			runtime, err := eval(ctx, session, "live")
			if err != nil {
				t.Fatal(err)
			}
			v := &visitor{runtime: runtime}
			_, cmds, err := v.handle(ctx, mod, "live.dispatch(Go)")
			r4Report(t, "%s: on the server, the command is %s (err %v)", name, cmds, err)
			mod.Close()
		}
		if _, err := dang.CompileJS(ctx, dir, dang.JSOptions{}); err != nil {
			r4Report(t, "%s: the JS compiler refuses it:\n%v", name, err)
		} else {
			r4Report(t, "%s: compiles to JS", name)
		}
	}
}
