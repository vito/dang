package dang

import (
	"context"
	"fmt"
	"strings"

	"github.com/vito/dang/v2/pkg/hm"
)

// JS interop: the @js directive of the std module JS (std/js/js.dang, which
// a binding module imports) binds a function to an export of a JavaScript
// module. The JS backend calls the export instead of the function's body
// (jsgen_ffi.go); the interpreter runs the body, unless the binding is
// @js(only: true), which interpreted code may not reach at all (see
// checkJSOnly).

// jsBinding is what a @js application says.
type jsBinding struct {
	app *DirectiveApplication
	// module is the JS module's path as written, relative to the .dang file
	// declaring the binding; name is the export, by default the
	// function's own name.
	module string
	name   string
	only   bool
}

// jsDirectiveParams are @js's parameters, in order.
var jsDirectiveParams = []string{"module", "name", "only"}

// isJSDirective reports whether d, once inferred, applies std JS's @js,
// rather than one a program declares itself: `@js`, or `@JS.js` qualified.
func isJSDirective(d *DirectiveApplication) bool {
	return d.Name == "js" && isStdJSDirective(d.Decl())
}

// stdJSFile is the file of the std module JS declaring @js.
const stdJSFile = "std/js/js.dang"

// isStdJSDirective reports whether decl is one of std JS's directives: the
// JS backend gives only those a meaning, so a program's own @js is plain
// metadata.
func isStdJSDirective(decl *DirectiveDecl) bool {
	if decl == nil {
		return false
	}
	loc := decl.GetSourceLocation()
	return loc != nil && loc.Filename == stdJSFile
}

// jsBindingOf returns the @js binding among a declaration's inferred
// directives, if any. fallback names the export when the application
// doesn't.
func jsBindingOf(dirs []*DirectiveApplication, fallback string) *jsBinding {
	return jsBindingWhere(dirs, fallback, isJSDirective)
}

// jsBindingIn is jsBindingOf for directives that may not be inferred yet,
// resolving @js in env, where they are applied.
func jsBindingIn(dirs []*DirectiveApplication, env hm.Env) *jsBinding {
	return jsBindingWhere(dirs, "", func(d *DirectiveApplication) bool {
		if d.Decl() != nil {
			return isJSDirective(d)
		}
		if d.Name != "js" {
			return false
		}
		scope, ok := env.(TypeScope)
		if !ok {
			return false
		}
		if d.Scope != nil {
			// @JS.js: the directive of the import named so.
			ns, found := scope.NamedType(d.Scope.Name)
			if !found {
				return false
			}
			scope = ns
		}
		decl, _ := scope.GetDirective("js")
		return isStdJSDirective(decl)
	})
}

func jsBindingWhere(dirs []*DirectiveApplication, fallback string, isJS func(*DirectiveApplication) bool) *jsBinding {
	for _, d := range dirs {
		if !isJS(d) {
			continue
		}
		b := &jsBinding{app: d, name: fallback}
		for i, a := range d.Args {
			key := a.Key
			if key == "" && a.Positional && i < len(jsDirectiveParams) {
				// Not inferred yet: positional arguments are in
				// declaration order.
				key = jsDirectiveParams[i]
			}
			switch key {
			case "module":
				b.module, _ = literalString(a.Value)
			case "name":
				if s, ok := literalString(a.Value); ok {
					b.name = s
				}
			case "only":
				if v, ok := a.Value.(*Boolean); ok {
					b.only = v.Value
				}
			}
		}
		return b
	}
	return nil
}

// @js(only: true) bindings exist only in JS, so the interpreter refuses,
// when it checks a program, code that may reach one: checkJSOnly walks what
// each body may run (see reach.go) from the entry points, the modules'
// top-level code, plus, for a host loading a module (LoadDir), its public
// functions. The JS backend and editors don't check. (Its mirror image,
// what code compiled to JS can't do, is checked from a module defining
// `live`, by every command: see live_check.go.)

// jsOnlyCheck asks the effect solver to check reaches of @js(only: true)
// bindings. exported makes the public top-level functions of entry, the
// module being loaded, entry points too.
type jsOnlyCheck struct {
	entry    *moduleScope
	exported bool
}

type jsOnlyCheckKey struct{}

// withJSOnlyCheck has the effect solvers inferring under ctx refuse code
// reaching a @js(only: true) binding: ctx is the interpreter's, about to
// check the module ctx's module scope names.
func withJSOnlyCheck(ctx context.Context, exported bool) context.Context {
	return context.WithValue(ctx, jsOnlyCheckKey{}, &jsOnlyCheck{entry: moduleScopeFromContext(ctx), exported: exported})
}

func jsOnlyCheckFrom(ctx context.Context) *jsOnlyCheck {
	c, _ := ctx.Value(jsOnlyCheckKey{}).(*jsOnlyCheck)
	return c
}

// noteExported records f, a top-level function, as an entry point when a
// host loads its module, which may call its public functions.
func noteExported(ctx context.Context, s *effectSolver, f *FunDecl) {
	// Outside any body: not a method, static or local function.
	if s.jsOnly == nil || !s.jsOnly.exported || f.Visibility != PublicVisibility || bodyFrame(ctx) != nil {
		return
	}
	if moduleScopeFromContext(ctx) != s.jsOnly.entry {
		return
	}
	latent := f.fnEffects().latent
	if latent.jsOnly {
		// Declaring one is fine; the host is on its own calling it.
		return
	}
	s.roots = append(s.roots, effReach{eff: latent, node: f, name: f.Named})
}

// checkJSOnly reports the entry points reaching a @js(only: true) binding.
func (s *effectSolver) checkJSOnly(errs *effErrors) {
	if s.jsOnly == nil || len(s.roots) == 0 {
		return
	}
	g := s.reachGraph()
	// The bodies the entry points may run.
	var all []*Effect
	seen := map[*Effect]bool{}
	visit := func(e *Effect) {
		if !seen[e] {
			seen[e] = true
			all = append(all, e)
		}
	}
	for _, r := range s.roots {
		visit(r.eff)
	}
	for i := 0; i < len(all); i++ {
		for _, r := range g.calls(all[i]) {
			visit(r.eff)
		}
	}
	// next is, for a body that may run a binding, its first step there.
	next := map[*Effect]*effReach{}
	tainted := func(e *Effect) bool { return e.jsOnly || next[e] != nil }
	for changed := true; changed; {
		changed = false
		for _, e := range all {
			if tainted(e) {
				continue
			}
			calls := g.calls(e)
			for i := range calls {
				if r := &calls[i]; tainted(r.eff) {
					next[e] = r
					changed = true
					break
				}
			}
		}
	}
	for _, r := range s.roots {
		if !tainted(r.eff) {
			continue
		}
		var via []string
		e := r.eff
		for !e.jsOnly {
			if e.name != "block" {
				via = append(via, "`"+e.name+"`")
			}
			e = next[e].eff
		}
		msg := fmt.Sprintf("`%s` is a @js(only: true) binding: it runs only compiled to JS (dang build --target js), not in the interpreter", e.name)
		if len(via) > 0 {
			msg = fmt.Sprintf("this reaches `%s` through %s, but %s", e.name, strings.Join(via, " → "), msg)
		}
		errs.add(r.node, msg)
	}
}
