package dang

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"strings"
	"testing"
	"time"

	"github.com/vito/dang/v2/pkg/hm"
	"github.com/vito/dang/v2/pkg/ioctx"
)

// TestProfileHtmlModuleLoad times the phases of loading demos/html (a
// generated module of ~110 tag functions with ~38 parameters each) and how
// inference scales with function count and parameter count. It is a
// measurement harness, not a test: it needs Go (timings, pprof, phase
// internals), and it is skipped unless DANG_PROFILE_HTML is set. Set
// DANG_PROFILE_CPU=<file> to also write a CPU profile of repeated loads of
// the Html module, DANG_PROFILE_ALLOCS=<file> for an allocation profile, and
// DANG_PROFILE_RENDER_CPU=<file> for a CPU profile of rendering 1000 cards.
func TestProfileHtmlModuleLoad(t *testing.T) {
	if os.Getenv("DANG_PROFILE_HTML") == "" {
		t.Skip("set DANG_PROFILE_HTML=1 to profile the Html module load")
	}
	loadPrelude()
	demo, err := filepath.Abs("../../demos/html")
	if err != nil {
		t.Fatal(err)
	}
	htmlDir := filepath.Join(demo, "html")

	// Warm up once so the first measured run isn't paying for page faults
	// and lazily built tables.
	profileModulePhases(t, htmlDir, false)

	const runs = 3
	for i := range runs {
		t.Logf("--- Html module, run %d ---", i+1)
		profileModulePhases(t, htmlDir, true)
	}

	// The whole demo as `dang .` runs it: the main file, which imports Html.
	for i := range runs {
		var out bytes.Buffer
		ctx := ioctx.StdoutToContext(context.Background(), &out)
		start := time.Now()
		if _, err := RunDir(ctx, demo, false); err != nil {
			t.Fatal(err)
		}
		t.Logf("RunDir(demos/html) run %d: %v (%d bytes of output)", i+1, time.Since(start), out.Len())
	}

	// With a syntax cache, a reload skips parsing but not inference.
	cache := NewSyntaxCache()
	for i := range runs {
		var out bytes.Buffer
		ctx := WithSyntaxCache(ioctx.StdoutToContext(context.Background(), &out), cache)
		start := time.Now()
		if _, err := RunDir(ctx, demo, false); err != nil {
			t.Fatal(err)
		}
		t.Logf("RunDir(demos/html) with syntax cache, run %d: %v (%+v)", i+1, time.Since(start), cache.Stats())
	}

	profileRender(t, demo)

	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	before := ms.TotalAlloc
	beforeN := ms.Mallocs
	profileModulePhases(t, htmlDir, false)
	runtime.ReadMemStats(&ms)
	t.Logf("Html module load allocates %.1f MiB in %d objects", float64(ms.TotalAlloc-before)/(1<<20), ms.Mallocs-beforeN)

	if path := os.Getenv("DANG_PROFILE_CPU"); path != "" {
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := pprof.StartCPUProfile(f); err != nil {
			t.Fatal(err)
		}
		for range 10 {
			profileModulePhases(t, htmlDir, false)
		}
		pprof.StopCPUProfile()
	}
	if path := os.Getenv("DANG_PROFILE_ALLOCS"); path != "" {
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := pprof.Lookup("allocs").WriteTo(f, 0); err != nil {
			t.Fatal(err)
		}
	}

	profileScaling(t)
}

// profileModulePhases parses, infers and evaluates a native module directory
// as loadDangModule and valueScope do, timing each phase.
func profileModulePhases(t *testing.T, dir string, log bool) {
	t.Helper()
	logf := func(format string, args ...any) {
		if log {
			t.Logf(format, args...)
		}
	}
	ctx := context.Background()
	total := time.Now()

	start := time.Now()
	ctx, blocks, err := parseModuleBlocks(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	logf("%-22s %v", "parse", time.Since(start))

	types := NewPreludeTypeScope("")
	fresh := hm.NewSimpleFresher()
	ctx = withModuleScope(ctx, &moduleScope{label: "module:" + dir})
	overall := &InferenceErrors{}
	ctx = withTopLevelFrame(ctx, types)
	ctx, solver, _ := withEffectSolver(ctx)

	start = time.Now()
	scopes := prepareFileScopes(ctx, blocks, types, fresh, overall)
	logf("%-22s %v", "imports", time.Since(start))
	for _, phase := range inferencePhases {
		start = time.Now()
		runDirectoryPhases(ctx, scopes, fresh, overall, []directoryPhase{phase})
		logf("%-22s %v", phase.name, time.Since(start))
	}
	start = time.Now()
	for _, err := range solver.solve() {
		overall.Add(err)
	}
	logf("%-22s %v", "effect solve", time.Since(start))
	if overall.HasErrors() {
		t.Fatal(overall)
	}

	start = time.Now()
	values := newDirectoryValueScope(types)
	evalCtx := WithEvalContext(ctx, NewEvalContext(dir, ""))
	if err := evaluateDirectoryFiles(evalCtx, blocks, values); err != nil {
		t.Fatal(err)
	}
	logf("%-22s %v", "eval", time.Since(start))
	logf("%-22s %v", "total", time.Since(total))
}

// profileRender times building and rendering pages of n cards (seven
// elements each) in the demo's scope, apart from checking the snippet.
func profileRender(t *testing.T, demo string) {
	t.Helper()
	ctx := ioctx.StdoutToContext(context.Background(), &bytes.Buffer{})
	m, err := LoadDir(ctx, demo, LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	for _, n := range []int{10, 100, 1000} {
		var src strings.Builder
		src.WriteString("import Html\nlet many = [\n")
		for i := range n {
			fmt.Fprintf(&src, "  Post(\"Post %d\", \"post-%d\", \"Summary <%d>\", tags: [\"a\", \"b\"]),\n", i, i, i)
		}
		src.WriteString("]\n")
		src.WriteString("let tree = html { [body { [main { many.map { p => card(p) } }] }] }\n")
		src.WriteString("document(tree).length\n")
		session, err := m.NewSession(ctx)
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		snippet, err := session.Check(ctx, "", src.String())
		if err != nil {
			t.Fatal(err)
		}
		check := time.Since(start)
		var profile *os.File
		if path := os.Getenv("DANG_PROFILE_RENDER_CPU"); path != "" && n == 1000 {
			profile, err = os.Create(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := pprof.StartCPUProfile(profile); err != nil {
				t.Fatal(err)
			}
		}
		start = time.Now()
		val, err := snippet.Eval(ctx)
		if err != nil {
			t.Fatal(err)
		}
		eval := time.Since(start)
		if profile != nil {
			pprof.StopCPUProfile()
			profile.Close()
		}
		elements := 7*n + 3
		t.Logf("render cards=%-5d check %10v  build+render %10v  %8v/element  (%v chars)",
			n, check, eval, eval/time.Duration(elements), val)
	}
}

// profileScaling infers synthetic modules shaped like the generated tag
// functions, varying the function count and the parameter count, to show
// whether either costs more than linearly.
func profileScaling(t *testing.T) {
	infer := func(funcs, params, calls int) time.Duration {
		src := syntheticTagModule(funcs, params, calls)
		var best time.Duration
		for range 3 {
			parsed, err := Parse("synthetic.dang", []byte(src))
			if err != nil {
				t.Fatal(err)
			}
			block := parsed.(*FileBlock)
			ctx := withModuleScope(context.Background(), &moduleScope{label: "synthetic"})
			start := time.Now()
			if err := InferDirectoryFiles(ctx, []*FileBlock{block}, NewPreludeTypeScope(""), hm.NewSimpleFresher()); err != nil {
				t.Fatal(err)
			}
			if d := time.Since(start); best == 0 || d < best {
				best = d
			}
		}
		return best
	}
	t.Logf("--- scaling: parse (params=32, calls=0) ---")
	for _, n := range []int{25, 50, 100, 200} {
		src := syntheticTagModule(n, 32, 0)
		start := time.Now()
		if _, err := Parse("synthetic.dang", []byte(src)); err != nil {
			t.Fatal(err)
		}
		d := time.Since(start)
		t.Logf("funcs=%-4d %6d lines %10v  %8v/line", n, strings.Count(src, "\n"), d, d/time.Duration(strings.Count(src, "\n")))
	}
	t.Logf("--- scaling: functions (params=32, calls=0) ---")
	for _, n := range []int{25, 50, 100, 200} {
		d := infer(n, 32, 0)
		t.Logf("funcs=%-4d %10v  %8v/func", n, d, d/time.Duration(n))
	}
	t.Logf("--- scaling: params (funcs=50, calls=0) ---")
	for _, p := range []int{8, 16, 32, 64} {
		d := infer(50, p, 0)
		t.Logf("params=%-3d %10v  %8v/param", p, d, d/time.Duration(50*p))
	}
	t.Logf("--- scaling: call sites of a 32-param function (funcs=1) ---")
	base := infer(1, 32, 0)
	for _, c := range []int{100, 200, 400, 800} {
		d := infer(1, 32, c) - base
		t.Logf("calls=%-4d %10v  %8v/call", c, d, d/time.Duration(c))
	}
}

// syntheticTagModule writes funcs functions like the generated tag functions,
// each taking params optional String parameters and a children block, and
// calls call sites of the first one, each passing two arguments.
func syntheticTagModule(funcs, params, calls int) string {
	var b strings.Builder
	b.WriteString(`type Attr {
  name: String!
  value: String = null
}
type El {
  tag: String!
  attrs: [Attr!]! = []
  children: [El!]! = []
}
let strAttr(name: String!, value: String): Attr {
  if (value == null) { null } else { Attr(name, value) }
}
let keep(attrs: [Attr]!): [Attr!]! {
  attrs.flatMap { a => if (a != null) { [a] } else { [] } }
}
`)
	for f := range funcs {
		fmt.Fprintf(&b, "tag%d(\n", f)
		for p := range params {
			fmt.Fprintf(&b, "  p%d: String = null,\n", p)
		}
		b.WriteString("  &children: [El!]! = { [] },\n): El! {\n")
		fmt.Fprintf(&b, "  El(\"tag%d\", attrs: keep([\n", f)
		for p := range params {
			fmt.Fprintf(&b, "    strAttr(\"p%d\", p%d),\n", p, p)
		}
		b.WriteString("  ]), children: children())\n}\n")
	}
	if calls > 0 {
		b.WriteString("let page = [\n")
		for c := range calls {
			fmt.Fprintf(&b, "  tag0(p0: \"a%d\", p1: \"b\") { [tag0(p2: \"c\")] },\n", c)
		}
		b.WriteString("]\n")
	}
	return b.String()
}
