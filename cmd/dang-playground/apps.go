//go:build js && wasm

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"syscall/js"
	"testing/fstest"

	"github.com/vito/dang/v2/pkg/dang"
	"github.com/vito/dang/v2/pkg/ioctx"
	"github.com/vito/dang/v2/pkg/web"
	"github.com/vito/dang/v2/tests/gqlserver"
)

// Web app demos: the docs' \dang-app blocks (docs/go/app.go) run a web
// app in the page, its source editable. The app runs here as `dang serve
// --server` runs it, a pkg/web Visit standing in for the server, and the
// page's frame runs client.js in server mode, posting its events, answers
// and commands to perform to these functions (docs/js/playground.js carries
// them over). Its GraphQL import Demo is tests/gqlserver, in-process.
//
//   - dangAppLoad(demoID, source) loads source as the app of a demo (its
//     main.dang) and starts a visit: { ok, html, commands, log } or
//     { ok: false, error, stage }. An app that fails to load leaves the
//     demo's last one running, for the page to keep showing.
//   - dangAppPost(demoID, url, body) is a post of client.js's to its server,
//     /event, /answer, /perform or /sync, keyed as it keys it: { ok, html,
//     commands, log }, or for /perform, which hands over nothing, { ok, log };
//     { ok: false, error } if it failed.
//   - dangAppReset(demoID) forgets the demo: its app, and its Demo server's
//     data, which a demo keeps across edits, as a server keeps running while
//     its app is changed.
//   - dangAppAssets() is { client, style }: client.js and the default
//     stylesheet of an app's page.
//
// log is what the step printed: the app's print()s, and each GraphQL request
// the Demo server took ("→ query …").

// appDemo is one \dang-app block's state.
type appDemo struct {
	// demo is the demo's Demo server, its data the demo's own.
	demo  dang.ImportConfig
	app   *web.App
	visit *web.Visit
}

var appDemos = map[int]*appDemo{}

// appStdModules are the std modules (HTML, Web) the apps import, compiled
// once for every demo and every edit, as an editor keeps them: loading them
// is most of what loading an app takes.
var appStdModules = &sync.Map{}

func init() {
	js.Global().Set("dangAppLoad", js.FuncOf(dangAppLoad))
	js.Global().Set("dangAppPost", js.FuncOf(dangAppPost))
	js.Global().Set("dangAppReset", js.FuncOf(dangAppReset))
	js.Global().Set("dangAppAssets", js.FuncOf(func(js.Value, []js.Value) any {
		return map[string]any{"client": web.ClientJS(), "style": web.DefaultStyle()}
	}))
}

// appResult is the object a dangApp* function returns.
func appResult(u web.Update, log string) map[string]any {
	return map[string]any{"ok": true, "html": u.HTML, "version": u.Version, "commands": u.Commands, "unchanged": u.Unchanged, "reports": u.Reports, "log": log}
}

func appFailure(err error, stage, log string) map[string]any {
	return map[string]any{"ok": false, "error": plainError(err), "stage": stage, "log": log}
}

// ansi matches the terminal escapes a located error is rendered with.
var ansi = regexp.MustCompile("\x1b\\[[0-9;]*m")

// plainError is err as the CLI shows it, the source line quoted and marked,
// without the terminal's colors, or the "Error: " the page's label says.
func plainError(err error) string {
	msg := ansi.ReplaceAllString(err.Error()+dang.PitfallNotes(err), "")
	return strings.TrimRight(strings.TrimPrefix(msg, "Error: "), "\n")
}

// appMaxCallDepth is how deeply an app's calls may nest here, in place of
// dang.DefaultMaxCallDepth. Go's calls are the browser's in wasm, whose stack
// is about a megabyte, and overflowing it is no Dang error: it ends the Go
// program, and with it every demo of the page. In Chromium and Firefox that
// takes some 350 calls each made within a nested expression, or 1,000 plain
// ones, and the demos nest fewer than 20. The limit counts calls, not stack: a
// call buried in some hundred parentheses can still overflow it.
const appMaxCallDepth = 100

// capture returns the context an app is run in, to load it or to take a step:
// its calls nest at most appMaxCallDepth deep, and its stdout and stderr go to
// the returned buffer.
func capture() (context.Context, *bytes.Buffer) {
	var out bytes.Buffer
	ctx := dang.ContextWithMaxCallDepth(context.Background(), appMaxCallDepth)
	ctx = ioctx.StdoutToContext(ctx, &out)
	return ioctx.StderrToContext(ctx, &out), &out
}

func dangAppLoad(_ js.Value, args []js.Value) any {
	if len(args) < 2 || args[0].Type() != js.TypeNumber || args[1].Type() != js.TypeString {
		return appFailure(errString("dangAppLoad expects (demoID, source)"), "parse", "")
	}
	id, source := args[0].Int(), args[1].String()
	d := appDemos[id]
	if d == nil {
		demo, err := gqlserver.ImportConfig("Demo")
		if err != nil {
			return appFailure(err, "eval", "")
		}
		d = &appDemo{demo: demo}
		appDemos[id] = d
	}
	// A parse error is told as one, not as the type error loading reports.
	if _, err := dang.ParseWithRecovery("main.dang", []byte(source)); err != nil {
		return appFailure(err, "parse", "")
	}
	ctx, out := capture()
	ctx = dang.WithStdModuleCache(ctx, appStdModules)
	app, err := web.LoadApp(ctx, fstest.MapFS{"main.dang": {Data: []byte(source)}}, ".", d.demo)
	if err != nil {
		return appFailure(err, "type", out.String())
	}
	visit, start, err := app.Start(ctx)
	if err != nil {
		app.Close()
		return appFailure(err, "eval", out.String())
	}
	if d.app != nil {
		d.app.Close()
	}
	d.app, d.visit = app, visit
	return appResult(start, out.String())
}

// dangAppPost does what the server does for a post (see pkg/web's client.js).
func dangAppPost(_ js.Value, args []js.Value) any {
	if len(args) < 3 || args[0].Type() != js.TypeNumber || args[1].Type() != js.TypeString || args[2].Type() != js.TypeString {
		return appFailure(errString("dangAppPost expects (demoID, url, body)"), "eval", "")
	}
	d := appDemos[args[0].Int()]
	if d == nil || d.visit == nil {
		return appFailure(errString("the demo isn't running"), "eval", "")
	}
	to, err := url.Parse(args[1].String())
	if err != nil {
		return appFailure(err, "eval", "")
	}
	ctx, out := capture()
	res, err := d.post(ctx, to.Path, to.Query().Get("post"), []byte(args[2].String()))
	if err != nil {
		return appFailure(err, "eval", out.String())
	}
	if res == nil {
		return map[string]any{"ok": true, "log": out.String()}
	}
	return appResult(*res, out.String())
}

// post posts body to route by its key, returning what the server would answer:
// nothing for /perform.
func (d *appDemo) post(ctx context.Context, route, key string, body []byte) (*web.Update, error) {
	var u web.Update
	var err error
	switch route {
	case "/event":
		var ev web.Event
		if err := json.Unmarshal(body, &ev); err != nil {
			return nil, err
		}
		u, err = d.visit.Event(ctx, key, ev)
	case "/answer":
		var a web.Answer
		if err := json.Unmarshal(body, &a); err != nil {
			return nil, err
		}
		u, err = d.visit.Answer(ctx, key, a)
	case "/sync":
		var s struct {
			Views []int `json:"views"`
		}
		if err := json.Unmarshal(body, &s); err != nil {
			return nil, err
		}
		u, err = d.visit.Sync(ctx, key, s.Views)
	case "/perform":
		var p struct {
			ID int `json:"id"`
		}
		if err := json.Unmarshal(body, &p); err != nil {
			return nil, err
		}
		return nil, d.visit.Perform(ctx, p.ID)
	default:
		return nil, fmt.Errorf("no route %s", route)
	}
	if err != nil {
		return nil, err
	}
	return &u, nil
}

func dangAppReset(_ js.Value, args []js.Value) any {
	if len(args) < 1 || args[0].Type() != js.TypeNumber {
		return false
	}
	id := args[0].Int()
	if d := appDemos[id]; d != nil && d.app != nil {
		d.app.Close()
	}
	delete(appDemos, id)
	return true
}

type errString string

func (e errString) Error() string { return string(e) }
