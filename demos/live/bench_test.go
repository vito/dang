package main

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/vito/dang/v2/pkg/dang"
)

// benchVisitor loads an app and starts one visitor's runtime, returning a
// function that handles one event the way the server does (fire in a fresh
// session, then html).
func benchVisitor(b *testing.B, dir string) (func(version int, path, typ, value string, checked bool) string, func() int) {
	b.Helper()
	ctx := context.Background()
	mod, err := dang.LoadDir(ctx, dir, dang.LoadOptions{})
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(mod.Close)
	session, err := mod.NewSession(ctx)
	if err != nil {
		b.Fatal(err)
	}
	runtime, err := eval(ctx, session, "live")
	if err != nil {
		b.Fatal(err)
	}
	v := &visitor{runtime: runtime}
	version := 0
	fire := func(ver int, path, typ, value string, checked bool) string {
		src := fmt.Sprintf("live.fire(%d, %s, %s, value: %s, checked: %t)", ver, dangString(path), dangString(typ), dangString(value), checked)
		view, _, err := v.handle(ctx, mod, src)
		if err != nil {
			b.Fatal(err)
		}
		version++
		return view
	}
	return fire, func() int { return version }
}

// benchApps are the apps benchmarked, by name, and their directories, and
// whether they query GitHub (which a fakeGitHub stands in for).
var benchApps = []struct {
	name, dir string
	github    bool
}{
	{"todo", "todo", false},
	{"counters", "counters", false},
	{"ghdash", "../ghdash", true},
}

// BenchmarkLoad measures what a server pays once per app: loading and
// type-checking it (and the Html and Live modules).
func BenchmarkLoad(b *testing.B) {
	for _, app := range benchApps {
		b.Run(app.name, func(b *testing.B) {
			if app.github {
				useFakeGitHub(b, "")
			}
			for b.Loop() {
				mod, err := dang.LoadDir(context.Background(), app.dir, dang.LoadOptions{})
				if err != nil {
					b.Fatal(err)
				}
				mod.Close()
			}
		})
	}
}

// BenchmarkCompileJS measures dang build --target js.
func BenchmarkCompileJS(b *testing.B) {
	for _, app := range benchApps {
		b.Run(app.name, func(b *testing.B) {
			if app.github {
				useFakeGitHub(b, "")
			}
			for b.Loop() {
				if _, err := dang.CompileJS(context.Background(), app.dir, dang.JSOptions{}); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkServerEvent measures one event on the server's runtime, without
// HTTP: the same updates bench.js times on the app compiled to JS.
func BenchmarkServerEvent(b *testing.B) {
	b.Run("todo/typeEmpty", func(b *testing.B) {
		fire, version := benchVisitor(b, "todo")
		i := 0
		for b.Loop() {
			fire(version(), "1.0", "input", fmt.Sprintf("draft %d", i), false)
			i++
		}
	})
	b.Run("todo/toggle100", func(b *testing.B) {
		fire, version := benchVisitor(b, "todo")
		start := time.Now()
		for i := range 100 {
			fire(version(), "1.0", "input", fmt.Sprintf("todo %d", i), false)
			fire(version(), "1", "submit", "", false)
		}
		b.Logf("adding 100 todos took %s", time.Since(start))
		i := 0
		for b.Loop() {
			fire(version(), fmt.Sprintf("2.%d.0", i%100), "change", "", true)
			i++
		}
	})
	b.Run("counters/click", func(b *testing.B) {
		fire, version := benchVisitor(b, "counters")
		i := 0
		for b.Loop() {
			fire(version(), fmt.Sprintf("1.%d.0.2", i%2), "click", "", false)
			i++
		}
	})
	// Expanding and collapsing a PR's details, once the data is loaded
	// (version 5, see ghdashSteps): the whole dashboard is viewed again.
	b.Run("ghdash/expand", func(b *testing.B) {
		r := startServer(b, jsScript{app: "../ghdash", github: true, clock: ghdashClock})
		version := 5
		for b.Loop() {
			r.event(b, jsEvent{Version: version, Path: "4.1.15.0.0", Type: "click"})
			version++
		}
	})
}
