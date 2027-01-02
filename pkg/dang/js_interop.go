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
	pure   bool
}

// jsDirectiveParams are @js's parameters, in order.
var jsDirectiveParams = []string{"module", "name", "only", "pure"}

// isJSDirective reports whether d, once inferred, applies std JS's @js,
// rather than one a program declares itself: `@js`, or `@JS.js` qualified.
func isJSDirective(d *DirectiveApplication) bool {
	return d.Name == "js" && isStdJSDirective(d.Decl())
}

// isStdJSDirective reports whether decl is one of std JS's directives: the
// JS backend gives only those a meaning, so a program's own @js is plain
// metadata.
func isStdJSDirective(decl *DirectiveDecl) bool {
	return decl != nil && decl.stdJS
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
		seenPure := false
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
			case "pure":
				// Only a single, literal assertion is a trust decision.
				v, literal := a.Value.(*Boolean)
				b.pure = literal && v.Value && !seenPure
				seenPure = true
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
// when it checks a program, code that may reach one: the effect solver
// records what each body may run (calls, and function values it lets
// escape: effReach), and checkJSOnly walks that graph from the entry
// points, the modules' top-level code, plus, for a host loading a module
// (LoadDir), its public functions. The JS backend and editors don't check.

// effReach is an edge of that graph: running a body may run eff, at node
// (named name).
type effReach struct {
	eff  *Effect
	node Node
	name string
}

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

func checkingJSOnly(ctx context.Context) (*effectSolver, bool) {
	s, ok := ctx.Value(effSolverKey{}).(*effectSolver)
	return s, ok && s.jsOnly != nil
}

// noteReach records that the code being inferred may run eff: the innermost
// body, or the module's top-level code, an entry point.
func noteReach(ctx context.Context, eff *Effect, node Node, name string) {
	if eff == nil || eff.kind != effClosure || node == nil {
		return
	}
	s, ok := checkingJSOnly(ctx)
	if !ok {
		return
	}
	if fr := bodyFrame(ctx); fr != nil {
		if fr.eff != eff {
			fr.eff.reaches = append(fr.eff.reaches, effReach{eff: eff, node: node, name: name})
		}
		return
	}
	s.roots = append(s.roots, effReach{eff: eff, node: node, name: name})
}

// effMethod is a method, where a call through an interface may land.
type effMethod struct {
	owner *Type
	name  string
	eff   *Effect
}

// effDispatchKey is a member called through an interface.
type effDispatchKey struct {
	iface *Type
	name  string
}

// noteFunction records a function f declared in env: a method, where calls
// through interfaces may land, or, when a host loads the module, a public
// top-level function, an entry point.
func noteFunction(ctx context.Context, env hm.Env, f *FunDecl) {
	s, ok := checkingJSOnly(ctx)
	if !ok {
		return
	}
	latent := f.fnEffects().latent
	if self := methodSelfFrame(env); self != nil {
		s.methods = append(s.methods, effMethod{owner: self, name: f.Named, eff: latent})
		return
	}
	// Outside any body: not a method, static or local function.
	if !s.jsOnly.exported || f.Visibility != PublicVisibility || bodyFrame(ctx) != nil {
		return
	}
	if moduleScopeFromContext(ctx) != s.jsOnly.entry {
		return
	}
	if latent.jsOnly {
		// Declaring one is fine; the host is on its own calling it.
		return
	}
	s.roots = append(s.roots, effReach{eff: latent, node: f, name: f.Named})
}

// noteDispatch records a selection of member name through rec, at node: when
// rec is an interface, what it runs is up to the value's type, so it
// reaches a stand-in that checkJSOnly links to every method it may be.
func noteDispatch(ctx context.Context, rec TypeScope, name string, node Node) {
	s, ok := checkingJSOnly(ctx)
	if !ok {
		return
	}
	iface, ok := rec.(*Type)
	if !ok || iface.Kind != InterfaceKind {
		return
	}
	key := effDispatchKey{iface: iface, name: name}
	eff := s.dispatches[key]
	if eff == nil {
		if s.dispatches == nil {
			s.dispatches = map[effDispatchKey]*Effect{}
		}
		eff = newClosureEffect(iface.Named + "." + name)
		s.dispatches[key] = eff
	}
	noteReach(ctx, eff, node, name)
}

// linkDispatches links each call through an interface to the methods of
// the types satisfying it.
func (s *effectSolver) linkDispatches() {
	for key, eff := range s.dispatches {
		eff.reaches = nil
		for _, m := range s.methods {
			if m.name != key.name {
				continue
			}
			owner := m.owner
			if owner.ImplementsInterface(key.iface) || owner.ImplementsInterface(key.iface.Origin()) || satisfies(owner, key.iface) {
				eff.reaches = append(eff.reaches, effReach{eff: m.eff, name: m.name})
			}
		}
	}
}

// checkJSOnly reports the entry points reaching a @js(only: true) binding.
func (s *effectSolver) checkJSOnly(errs *effErrors) {
	if s.jsOnly == nil || len(s.roots) == 0 {
		return
	}
	s.linkDispatches()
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
		for _, r := range all[i].reaches {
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
			for i := range e.reaches {
				if r := &e.reaches[i]; tainted(r.eff) {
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
