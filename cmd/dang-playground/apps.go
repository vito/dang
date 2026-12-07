//go:build js && wasm

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"sync"
	"syscall/js"
	"testing/fstest"

	"github.com/vito/dang/v2/pkg/dang"
	"github.com/vito/dang/v2/pkg/ioctx"
	"github.com/vito/dang/v2/pkg/live"
	"github.com/vito/dang/v2/tests/gqlserver"
)

// Live app demos: the docs' \dang-app blocks (docs/go/app.go) run a web
// app in the page, its source editable. The app runs here as `dang serve
// --server` runs it, a pkg/live Visit standing in for the server, and the
// page's frame runs client.js in server mode, posting its events, answers
// and commands to perform to these functions (docs/js/playground.js carries
// them over). Its GraphQL import Demo is tests/gqlserver, in-process.
//
//   - dangAppLoad(demoID, source) loads source as the app of a demo (its
//     main.dang) and starts a visit: { ok, html, commands, log } or
//     { ok: false, error, stage }. An app that fails to load leaves the
//     demo's last one running, for the page to keep showing.
//   - dangAppEvent(demoID, eventJSON), dangAppAnswer(demoID, id, result) and
//     dangAppPerform(demoID, id) are client.js's posts to /event, /answer and
//     /perform: { ok, html, commands, log } or { ok: false, error }.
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
	app   *live.App
	visit *live.Visit
}

var appDemos = map[int]*appDemo{}

// appStdModules are the std modules (HTML, Live) the apps import, compiled
// once for every demo and every edit, as an editor keeps them: loading them
// is most of what loading an app takes.
var appStdModules = &sync.Map{}

func init() {
	js.Global().Set("dangAppLoad", js.FuncOf(dangAppLoad))
	js.Global().Set("dangAppEvent", js.FuncOf(dangAppEvent))
	js.Global().Set("dangAppAnswer", js.FuncOf(dangAppAnswer))
	js.Global().Set("dangAppPerform", js.FuncOf(dangAppPerform))
	js.Global().Set("dangAppReset", js.FuncOf(dangAppReset))
	js.Global().Set("dangAppAssets", js.FuncOf(func(js.Value, []js.Value) any {
		return map[string]any{"client": live.ClientJS(), "style": live.DefaultStyle()}
	}))
}

// appResult is the object a dangApp* function returns.
func appResult(u live.Update, log string) map[string]any {
	return map[string]any{"ok": true, "html": u.HTML, "commands": u.Commands, "log": log}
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

// capture returns a context whose stdout and stderr go to the returned
// buffer.
func capture() (context.Context, *bytes.Buffer) {
	var out bytes.Buffer
	ctx := ioctx.StdoutToContext(context.Background(), &out)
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
	app, err := live.LoadApp(ctx, fstest.MapFS{"main.dang": {Data: []byte(source)}}, ".", d.demo)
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

// appVisit is the running visit of the demo args[0] names.
func appVisit(args []js.Value) *live.Visit {
	if len(args) < 1 || args[0].Type() != js.TypeNumber {
		return nil
	}
	if d := appDemos[args[0].Int()]; d != nil {
		return d.visit
	}
	return nil
}

func dangAppEvent(_ js.Value, args []js.Value) any {
	visit := appVisit(args)
	if visit == nil || len(args) < 2 || args[1].Type() != js.TypeString {
		return appFailure(errString("dangAppEvent expects (demoID, eventJSON) of a loaded demo"), "eval", "")
	}
	var ev live.Event
	if err := json.Unmarshal([]byte(args[1].String()), &ev); err != nil {
		return appFailure(err, "eval", "")
	}
	ctx, out := capture()
	u, err := visit.Event(ctx, ev)
	if err != nil {
		return appFailure(err, "eval", out.String())
	}
	return appResult(u, out.String())
}

func dangAppAnswer(_ js.Value, args []js.Value) any {
	visit := appVisit(args)
	if visit == nil || len(args) < 3 || args[1].Type() != js.TypeNumber || args[2].Type() != js.TypeString {
		return appFailure(errString("dangAppAnswer expects (demoID, id, result) of a loaded demo"), "eval", "")
	}
	ctx, out := capture()
	u, err := visit.Answer(ctx, args[1].Int(), args[2].String())
	if err != nil {
		return appFailure(err, "eval", out.String())
	}
	return appResult(u, out.String())
}

func dangAppPerform(_ js.Value, args []js.Value) any {
	visit := appVisit(args)
	if visit == nil || len(args) < 2 || args[1].Type() != js.TypeNumber {
		return appFailure(errString("dangAppPerform expects (demoID, id) of a loaded demo"), "eval", "")
	}
	ctx, out := capture()
	u, err := visit.Perform(ctx, args[1].Int())
	if err != nil {
		return appFailure(err, "eval", out.String())
	}
	return appResult(u, out.String())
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
