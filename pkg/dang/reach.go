package dang

import (
	"context"
	"sort"

	"github.com/vito/dang/v2/pkg/hm"
)

// What code may run. As each body is inferred, what it may run is recorded
// on its Effect: the closures (functions, methods, constructors, blocks,
// type bodies) it calls, and the function values it lets escape, which
// whoever holds them may call (effReach). A module's top-level code is
// bodies too: each declaration's initializer (declEffect), which a read of
// the declaration may run, and its statements (topEffect). What a call
// lands on isn't always known until everything is inferred, so two kinds of
// link are made then (reachGraph): a call through an interface may run the
// member of any type satisfying it, and, for checkLive, a type's code is
// compiled together.
//
// Two checks walk the graph once inference is complete: checkJSOnly
// (js_interop.go), from the entry points the interpreter runs, for
// bindings that exist only in JS; and checkLive (live_check.go), from a
// module defining `live`, for what code compiled to JS can't do.
//
// An imported module is inferred under its importer's solver, so the graph
// spans a build. A module compiled by an earlier one (a std module an
// editor keeps, see WithStdModuleCache) keeps its part of the graph, which
// a later build's solver takes up when it is imported (adopt).

// effReach is an edge of the graph: running a body may run eff, at node
// (named name).
type effReach struct {
	eff  *Effect
	node Node
	name string
	// whole is set on a link from one member of a type to another: its
	// code is compiled together.
	whole *Type
	// declares is set where a type is declared, which reaches its body:
	// its statics run there, under the interpreter.
	declares bool
	// note says why a link made once everything is inferred holds, for
	// a message.
	note string
}

func solverFrom(ctx context.Context) *effectSolver {
	s, _ := ctx.Value(effSolverKey{}).(*effectSolver)
	return s
}

// noteBody records a body about to be inferred: the code of the module
// being inferred.
func noteBody(ctx context.Context, eff *Effect) {
	eff.home = topLevelFrameFrom(ctx)
	if s := solverFrom(ctx); s != nil {
		s.bodies = append(s.bodies, eff)
	}
}

// topEffect returns the effect of the top-level statements of the module
// being inferred, and of declaring its types: a body like any other in the
// graph, which nothing calls. It runs when the module is loaded.
func (s *effectSolver) topEffect(ctx context.Context) *Effect {
	frame := topLevelFrameFrom(ctx)
	if frame == nil {
		return nil
	}
	if e, ok := s.tops[frame]; ok {
		return e
	}
	if s.tops == nil {
		s.tops = map[TypeScope]*Effect{}
	}
	e := newClosureEffect("top level")
	e.home = frame
	s.tops[frame] = e
	return e
}

// declEffect returns the effect of the initializer of name, a top-level
// declaration of the module whose top-level frame is frame: a body too,
// which runs where the declaration is first read (or with the module's
// statements, if it has any).
func (s *effectSolver) declEffect(frame TypeScope, name string) *Effect {
	key := effTarget{frame: frame, name: name}
	if e, ok := s.decls[key]; ok {
		return e
	}
	if s.decls == nil {
		s.decls = map[effTarget]*Effect{}
	}
	e := newClosureEffect(name)
	e.home = frame
	s.decls[key] = e
	return e
}

// declsOf returns the effects of the top-level declarations of the module
// whose top-level frame is frame, by name.
func (s *effectSolver) declsOf(frame TypeScope) []effReach {
	var out []effReach
	for key, e := range s.decls {
		if key.frame == frame {
			out = append(out, effReach{eff: e, name: key.name})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out
}

// bodyEffect returns the effect of the code being inferred: the innermost
// body's, or at a module's top level, its declaration's or its statements'.
func bodyEffect(ctx context.Context) *Effect {
	if fr := bodyFrame(ctx); fr != nil {
		return fr.eff
	}
	s := solverFrom(ctx)
	if s == nil {
		return nil
	}
	if f := topFormFrom(ctx); f != nil && f.decl != "" {
		return s.declEffect(f.top, f.decl)
	}
	return s.topEffect(ctx)
}

// noteTopDecl records that the initializer of decl, a top-level
// declaration of the module being inferred, is about to be inferred.
func noteTopDecl(ctx context.Context, decl *FieldDecl) {
	if s := solverFrom(ctx); s != nil {
		if top := topLevelFrameFrom(ctx); top != nil {
			s.declEffect(top, decl.Name.Name).decl = decl
		}
	}
}

// noteTopStatement records that the module being inferred has top-level
// statements: loading it runs them, after every declaration's initializer.
func noteTopStatement(ctx context.Context) {
	if s := solverFrom(ctx); s != nil {
		if top := s.topEffect(ctx); top != nil {
			top.statements = true
		}
	}
}

// noteDeclRead records a read, at node, of name, bound to scheme in env:
// when it is a top-level declaration, of the module being inferred or of
// one it imports, the read may run its initializer.
func noteDeclRead(ctx context.Context, env hm.Env, name string, scheme *hm.Scheme, node Node) {
	s := solverFrom(ctx)
	if s == nil {
		return
	}
	eff, imported := s.vars[scheme]
	if !imported {
		top := topLevelFrameFrom(ctx)
		if top == nil || resolveBinding(env, name) != top {
			return
		}
		eff = s.declEffect(top, name)
	}
	noteRead(ctx, effReach{eff: eff, node: node, name: name})
}

// noteImportedRead records a read, at node, of name off the namespace of an
// imported module, whose declarations are declared.
func noteImportedRead(ctx context.Context, declared *Type, name string, node Node) {
	if s := solverFrom(ctx); s != nil {
		noteRead(ctx, effReach{eff: s.declEffect(declared, name), node: node, name: name})
	}
}

// noteRead records a read of a top-level declaration, or a use of a type,
// on the code being inferred. They are kept apart from what the code calls:
// the interpreter initializes every declaration when its module is loaded,
// whatever reads it, and declares every type, so checkJSOnly doesn't follow
// them.
func noteRead(ctx context.Context, r effReach) {
	if e := bodyEffect(ctx); e != nil && e != r.eff {
		e.reads = append(e.reads, r)
	}
}

// noteTypeUse records that the code being inferred uses t, at node, without
// calling its code: it reads one of its statics, matches a value against
// it, or decodes into it. Compiled to JS, that takes the type, whose code
// is compiled together: the use reaches a stand-in the graph links to all
// of it.
func noteTypeUse(ctx context.Context, t *Type, node Node) {
	s := solverFrom(ctx)
	if s == nil || t == nil || node == nil {
		return
	}
	owner := t.Origin()
	eff := s.typeUses[owner]
	if eff == nil {
		if s.typeUses == nil {
			s.typeUses = map[*Type]*Effect{}
		}
		eff = newClosureEffect(owner.Named)
		eff.memberOf = owner
		eff.typeUse = true
		s.typeUses[owner] = eff
	}
	noteRead(ctx, effReach{eff: eff, node: node, name: owner.Named})
}

// noteTypeUses is noteTypeUse for each type declared in Dang that a value
// of type t holds: t itself, its elements, and its fields'.
func noteTypeUses(ctx context.Context, t hm.Type, node Node) {
	if solverFrom(ctx) == nil || t == nil || node == nil {
		return
	}
	seen := map[*Type]bool{}
	var walk func(t hm.Type)
	walk = func(t hm.Type) {
		switch x := unwrapNonNull(hm.ResolveWeak(t)).(type) {
		case ListType:
			walk(x.Type)
		case MapType:
			walk(x.Type)
		case *RecordType:
			for _, f := range x.Fields {
				if ft, ok := f.Value.Type(); ok {
					walk(ft)
				}
			}
		case *Type:
			if seen[x] || x.SourceSchema != nil || (x.Kind != ObjectKind && x.Kind != ScalarKind) {
				return
			}
			seen[x] = true
			if x.Named != "" {
				noteTypeUse(ctx, x, node)
			}
			if x.Kind != ObjectKind {
				return
			}
			for _, scheme := range x.Bindings(PrivateVisibility) {
				if ft, ok := scheme.Type(); ok && fnTypeOf(ft) == nil {
					walk(ft)
				}
			}
			for _, arg := range x.typeArgs {
				walk(arg)
			}
		}
	}
	walk(t)
}

// noteReach records that the code being inferred may run eff: the innermost
// body, or the module's top-level code, an entry point.
func noteReach(ctx context.Context, eff *Effect, node Node, name string) {
	noteReachEdge(ctx, effReach{eff: eff, node: node, name: name})
}

// noteDeclared records that the code being inferred declares the type
// whose body's effect is eff, at node: it may run the body.
func noteDeclared(ctx context.Context, eff *Effect, node Node, name string) {
	noteReachEdge(ctx, effReach{eff: eff, node: node, name: name, declares: true})
}

func noteReachEdge(ctx context.Context, r effReach) {
	eff := r.eff
	if eff == nil || eff.kind != effClosure || r.node == nil {
		return
	}
	if fr := bodyFrame(ctx); fr != nil {
		if fr.eff != eff {
			fr.eff.reaches = append(fr.eff.reaches, r)
		}
		return
	}
	s := solverFrom(ctx)
	if s == nil {
		return
	}
	s.roots = append(s.roots, r)
	if top := bodyEffect(ctx); top != nil {
		top.reaches = append(top.reaches, r)
	}
}

// effMember is code of a type, of the module whose top-level frame is
// home: a method, where calls through interfaces may land (name is its
// name), or its constructor, body or a static (name is empty).
type effMember struct {
	owner *Type
	name  string
	eff   *Effect
	home  TypeScope
}

// noteMember records eff as code of owner.
func noteMember(ctx context.Context, owner *Type, name string, eff *Effect) {
	if owner == nil || eff == nil {
		return
	}
	eff.memberOf = owner.Origin()
	if s := solverFrom(ctx); s != nil {
		s.members = append(s.members, effMember{owner: owner, name: name, eff: eff, home: topLevelFrameFrom(ctx)})
	}
}

// effDispatchKey is a member called through an interface.
type effDispatchKey struct {
	iface *Type
	name  string
}

// noteFunction records a function f declared in env: a method, where calls
// through interfaces may land, other code of a type, or, when a host loads
// the module, a public top-level function, an entry point.
func noteFunction(ctx context.Context, env hm.Env, f *FunDecl) {
	latent := f.fnEffects().latent
	latent.decl = f
	if self := methodSelfFrame(env); self != nil {
		noteMember(ctx, self, f.Named, latent)
		return
	}
	if fr := bodyFrame(ctx); fr != nil && fr.typeBody && fr.sealed != nil {
		// A static, or a scalar's method.
		noteMember(ctx, fr.sealed, "", latent)
		return
	}
	if s := solverFrom(ctx); s != nil {
		noteExported(ctx, s, f)
	}
}

// noteDispatch records a selection of member name through rec, at node: when
// rec is an interface, what it runs is up to the value's type, so it
// reaches a stand-in that the graph links to every method it may be.
func noteDispatch(ctx context.Context, rec TypeScope, name string, node Node) {
	iface, ok := rec.(*Type)
	if !ok || iface.Kind != InterfaceKind {
		return
	}
	s := solverFrom(ctx)
	if s == nil {
		return
	}
	key := effDispatchKey{iface: iface, name: name}
	eff := s.dispatches[key]
	if eff == nil {
		if s.dispatches == nil {
			s.dispatches = map[effDispatchKey]*Effect{}
		}
		eff = newClosureEffect(iface.Named + "." + name)
		eff.dispatch = &key
		s.dispatches[key] = eff
	}
	noteReach(ctx, eff, node, name)
}

// reachGraph is the graph once everything is inferred, with the links
// that takes.
type reachGraph struct {
	// methods are the methods inferred, by name, and code each type's.
	methods map[string][]effMember
	code    map[*Type][]*Effect

	dispatched map[*Effect][]effReach
	compiled   map[*Effect][]effReach
}

func (s *effectSolver) reachGraph() *reachGraph {
	g := &reachGraph{
		methods:    map[string][]effMember{},
		code:       map[*Type][]*Effect{},
		dispatched: map[*Effect][]effReach{},
		compiled:   map[*Effect][]effReach{},
	}
	// A declaration may be recorded more than once: when it is hoisted,
	// and each time it is inferred.
	seen := map[*Effect]bool{}
	for _, m := range s.members {
		if seen[m.eff] {
			continue
		}
		seen[m.eff] = true
		owner := m.owner.Origin()
		g.code[owner] = append(g.code[owner], m.eff)
		if m.name != "" {
			g.methods[m.name] = append(g.methods[m.name], m)
		}
	}
	return g
}

// calls returns what running e may run: what its body reaches, or for a
// call through an interface, the methods of the types satisfying it.
func (g *reachGraph) calls(e *Effect) []effReach {
	if e.dispatch == nil {
		return e.reaches
	}
	if out, ok := g.dispatched[e]; ok {
		return out
	}
	key := e.dispatch
	var out []effReach
	for _, m := range g.methods[key.name] {
		owner := m.owner
		if owner.ImplementsInterface(key.iface) || owner.ImplementsInterface(key.iface.Origin()) || satisfies(owner, key.iface) {
			out = append(out, effReach{eff: m.eff, name: m.name})
		}
	}
	g.dispatched[e] = out
	return out
}

// compiles returns what compiling e takes compiling: what it may run
// (calls), the top-level declarations it reads, whose initializers run
// where they are first read, and for code of a type, the rest of the
// type's, since a type is compiled whole.
func (g *reachGraph) compiles(e *Effect) []effReach {
	calls := g.calls(e)
	if e.memberOf == nil && len(e.reads) == 0 {
		return calls
	}
	if out, ok := g.compiled[e]; ok {
		return out
	}
	out := append([]effReach(nil), calls...)
	out = append(out, e.reads...)
	if e.memberOf != nil {
		for _, sib := range g.code[e.memberOf] {
			if sib != e {
				out = append(out, effReach{eff: sib, name: sib.name, whole: e.memberOf})
			}
		}
	}
	g.compiled[e] = out
	return out
}

// moduleReach is an imported module's part of the graph, beyond what its
// bodies' effects hold: the members of its types, its bodies, its top-level
// code, and its declarations, by name and by scheme.
type moduleReach struct {
	frame   TypeScope
	members []effMember
	bodies  []*Effect
	top     *Effect
	decls   map[string]*Effect
	vars    map[*hm.Scheme]*Effect
}

type compilingModuleKey struct{}

// withCompilingModule marks ctx for inferring the files of m, an imported
// module, whose part of the graph is kept with it.
func withCompilingModule(ctx context.Context, m *dangModule) context.Context {
	return context.WithValue(ctx, compilingModuleKey{}, m)
}

// keepModuleReach keeps, with the imported module whose files were inferred
// under ctx, if any, its part of the graph: frame is its top-level frame.
func (s *effectSolver) keepModuleReach(ctx context.Context, frame TypeScope) {
	m, _ := ctx.Value(compilingModuleKey{}).(*dangModule)
	if m == nil || m.reach != nil || frame == nil {
		return
	}
	r := &moduleReach{frame: frame, top: s.tops[frame], decls: map[string]*Effect{}, vars: map[*hm.Scheme]*Effect{}}
	for _, mem := range s.members {
		if mem.home == frame {
			r.members = append(r.members, mem)
		}
	}
	for _, e := range s.bodies {
		if e.home == frame {
			r.bodies = append(r.bodies, e)
		}
	}
	for key, e := range s.decls {
		if key.frame != frame {
			continue
		}
		r.decls[key.name] = e
		// An importer's unqualified name for the declaration is bound to
		// its scheme (see installUnqualifiedImportValuesForInference).
		if scheme, ok := frame.LocalSchemeOf(key.name); ok {
			r.vars[scheme] = e
		}
	}
	m.reach = r
	if s.adopted == nil {
		s.adopted = map[*dangModule]bool{}
	}
	s.adopted[m] = true
	s.importVars(r)
}

// importVars makes the declarations of an imported module known by their
// schemes.
func (s *effectSolver) importVars(r *moduleReach) {
	if s.vars == nil {
		s.vars = map[*hm.Scheme]*Effect{}
	}
	for scheme, e := range r.vars {
		s.vars[scheme] = e
	}
}

// adopt takes up the part of the graph of m, a module imported in this
// build but compiled by an earlier one, and of the modules it imports.
func (s *effectSolver) adopt(m *dangModule) {
	if m == nil || s.adopted[m] {
		return
	}
	if s.adopted == nil {
		s.adopted = map[*dangModule]bool{}
	}
	s.adopted[m] = true
	if r := m.reach; r != nil {
		s.members = append(s.members, r.members...)
		s.bodies = append(s.bodies, r.bodies...)
		if r.top != nil {
			if s.tops == nil {
				s.tops = map[TypeScope]*Effect{}
			}
			s.tops[r.frame] = r.top
		}
		if s.decls == nil {
			s.decls = map[effTarget]*Effect{}
		}
		for name, e := range r.decls {
			s.decls[effTarget{frame: r.frame, name: name}] = e
		}
		s.importVars(r)
	}
	for _, b := range m.blocks {
		for _, form := range b.Forms {
			if imp, ok := form.(*ImportDecl); ok {
				s.adopt(imp.dangMod)
			}
		}
	}
}
