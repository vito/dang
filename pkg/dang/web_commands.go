package dang

import (
	"fmt"
	"maps"
	"slices"

	"github.com/vito/dang/v2/pkg/hm"
)

// A function's row says what gets OUT. Neither the row nor stopsEmits
// distinguishes a handled command from a stopped call of some other family.
// Save routeEmit's actual decision, including the last caller incurring a
// block's row. Index by the origin: only charge it if the block runs.
type commandRoute struct {
	via     string
	at      Node
	outcome emitOutcome
}

type viewFacts struct {
	imports      []*ImportDecl
	routes       map[Node]commandRoute
	auto         map[Node]*hm.FunctionType
	bindings     map[*Symbol]viewBinding
	reads        map[*FieldSelection]*Symbol
	initializers map[effTarget]*FieldDecl
}

func (p *appProfile) resetRoute(n Node) {
	if p != nil {
		delete(p.commands.routes, n)
		delete(p.commands.auto, n)
	}
}

func (p *appProfile) route(at Node, el emitElem, outcome emitOutcome) {
	if p != nil && isStdWebType(el.key, "Cmd") {
		setIn(&p.commands.routes, el.node, commandRoute{el.via, at, outcome})
	}
}

type viewBinding struct {
	slot   effTarget
	owner  *Effect
	scheme *hm.Scheme
}

func (v *viewFacts) bind(s *Symbol, frame TypeScope, scheme *hm.Scheme, fr *effFrame) {
	// A sequential import copies the export. Resolve its initial value
	// here; writes below still refer to this activation's private slot,
	// not to the exporting module or the import's other bindings.
	provider := declarationFrame(frame, s.Name)
	if imp, ok := s.local.(*ImportDecl); ok {
		binding, copied := imp.blockBindings[s.Name]
		if copied && binding.slot == s.slot() && binding.enum == nil {
			provider = providerFrame(frame, s.Name)
		}
	}
	b := viewBinding{slot: effTarget{provider, s.Name}, scheme: scheme}
	for ; fr != nil; fr = fr.parent {
		if !fr.field && !fr.block {
			b.owner = fr.eff
			break
		}
	}
	setIn(&v.bindings, s, b)
}

func (v *viewFacts) initializer(d *FieldDecl, frame TypeScope) {
	setIn(&v.initializers, effTarget{frame, d.Name.Name}, d)
}

// Invocation graph, local to one checked application. Analyze a body once
// per syntactic call site, not per call stack. This keeps defaults local
// to calls using them, and still bounds the work for recursive groups.
// For each formal, join its actuals with its invocations in either order:
// a reference may itself be another formal or have defaults of its own.
type viewIndex struct {
	viewFacts
	funcs       map[*Effect]*FunctionBase
	ctors       map[*Effect]*ObjectDecl
	scalars     map[*Type]*NewConstructorDecl
	scalarCalls map[*hm.FunctionType]*NewConstructorDecl
	written     map[effTarget]bool
	locals      map[localBinding]bool
	entries     map[*FunctionBase]bool
	reimports   map[*ImportDecl]bool
}

type viewCommands struct {
	viewIndex
	entered       bool
	patternOnly   map[*Type][]*ObjectDecl
	loaded        map[*dangModule]bool
	live          map[viewSite]bool
	queue         []viewBody
	demand        map[viewParam][]*FunCall
	waiting       map[viewParam][]viewBody
	loss, unknown error
}

type viewWalk struct {
	*viewCommands
	site *FunCall // call whose parameters are in scope; nil for implicit calls
}

type viewParam struct {
	effect *Effect
	site   *FunCall
}

type viewSite struct {
	node Node
	site *FunCall
}

type viewBody struct {
	viewSite
	path string
}

func (p *appProfile) checkViewCommands(files []*FileBlock) error {
	// No possible loss anywhere in the linked Dang code? In particular an
	// open invocation by itself isn't evidence of a stopped command. Check
	// this on the entire application, never just the library defining a slot.
	all := append([]*FileBlock{PreludeFile()}, files...)
	modules := []*appProfile{p, preludeProfile}
	seen := map[*dangModule]bool{}
	for i := 0; i < len(modules); i++ {
		for _, imp := range modules[i].commands.imports {
			if m := imp.dangMod; !seen[m] {
				seen[m] = true
				all = append(all, m.blocks...)
				modules = append(modules, m.profile)
			}
		}
	}
	possible := false
	for _, m := range modules {
		for _, r := range m.commands.routes {
			if r.outcome != emitTaken && r.outcome != emitForwarded {
				possible = true
			}
		}
	}
	if !possible {
		return nil
	}
	v := viewIndex{
		viewFacts: viewFacts{
			routes:   map[Node]commandRoute{},
			bindings: map[*Symbol]viewBinding{},
			reads:    map[*FieldSelection]*Symbol{},
			auto:     map[Node]*hm.FunctionType{},
			// LoadDir leaves app variables lazy. Add imported variables
			// below only if a view can run before they are forced.
			initializers: map[effTarget]*FieldDecl{},
		},
		entries:     map[*FunctionBase]bool{},
		reimports:   map[*ImportDecl]bool{},
		funcs:       map[*Effect]*FunctionBase{},
		ctors:       map[*Effect]*ObjectDecl{},
		scalars:     map[*Type]*NewConstructorDecl{},
		scalarCalls: map[*hm.FunctionType]*NewConstructorDecl{},
		written:     map[effTarget]bool{},
		locals:      map[localBinding]bool{},
	}
	maps.Copy(v.initializers, p.commands.initializers)
	for _, m := range modules {
		maps.Copy(v.routes, m.commands.routes)
		maps.Copy(v.bindings, m.commands.bindings)
		maps.Copy(v.reads, m.commands.reads)
		maps.Copy(v.auto, m.commands.auto)
	}
	var roots []*ObjectDecl
	var structural []*Type
	for _, file := range all {
		file.Walk(func(n Node) bool {
			switch d := n.(type) {
			case *InterfaceDecl:
				if t := d.Inferred; t != nil && t.isStructural() && len(t.interfaceSupers()) != 0 {
					structural = append(structural, t)
				}
			case *ObjectDecl:
				if d.ctorFn != nil && d.ctorFn.effects != nil {
					e := d.ctorFn.effects.latent
					v.funcs[e] = d.ctorFn
					v.ctors[e] = d
				}
				if d.Inferred != nil {
					if m := d.Inferred.homeModule; m == nil || m.dang == nil || !m.dang.std {
						roots = append(roots, d)
					}
				}
			case *ScalarDecl:
				if d.Inferred != nil && d.Value != nil {
					if c := findNewConstructorIn(d.Value); c != nil {
						v.scalars[d.Inferred.Origin()] = c
						v.scalarCalls[d.ConstructorFnType] = c
					}
				}
			case *FunDecl:
				if d.effects != nil {
					v.funcs[d.effects.latent] = &d.FunctionBase
				}
			case *Reassignment:
				if s, ok := pathRoot(d.Target).(*Symbol); ok {
					if s.local != nil {
						v.locals[s.localBinding] = true
					} else {
						v.written[v.bindings[s].slot] = true
					}
				}
			}
			return true
		})
	}
	w := v.walk()
	byModule := map[*appProfile][]viewRoot{}
	for _, owner := range modules {
		byModule[owner] = nil // even a module with no roots can start a dependency's component
	}
	for _, d := range roots {
		owner := p
		if home := d.Inferred.homeModule; home != nil && home.dang != nil {
			owner = home.dang.profile
		}
		byModule[owner] = append(byModule[owner], w.roots(d, structural)...)
	}
	early := map[*dangModule]bool{}
	for m := range seen {
		if !m.std {
			early[m] = v.setupEntersView(m)
		}
	}

	// Check each entry at the earliest point its module can participate.
	// A runtime started by an import can use its dependencies' components,
	// but not those of an unrelated later sibling or the importing app.
	var enter func(*appProfile)
	enter = func(owner *appProfile) {
		entries, ok := byModule[owner]
		if !ok {
			return
		}
		delete(byModule, owner)
		for _, root := range entries {
			w.function(root.fn, nil, root.path)
		}
		for _, dep := range owner.commands.imports {
			enter(dep.dangMod.profile)
		}
	}
	w.eagerImports(files, func(m *dangModule) {
		if early[m] {
			enter(m.profile)
			w.drain()
			// Returning from the import guarantees all its variables
			// are forced, including for later unqualified reads.
			for slot := range m.profile.commands.initializers {
				delete(w.initializers, slot)
			}
		}
	})
	enter(p)
	w.drain()
	if w.loss != nil {
		return w.loss
	}
	return w.unknown
}

func (v viewIndex) walk() viewWalk {
	return viewWalk{viewCommands: &viewCommands{
		viewIndex: v,
		loaded:    map[*dangModule]bool{},
		live:      map[viewSite]bool{},
		demand:    map[viewParam][]*FunCall{},
		waiting:   map[viewParam][]viewBody{},
	}}
}

func (w viewWalk) drain() {
	for i := 0; i < len(w.queue) && w.loss == nil; i++ {
		body := w.queue[i]
		w.site = body.site
		body.node.Walk(func(n Node) bool { return w.visit(n, body.path) })
	}
	w.queue = w.queue[:0]
}

// Probe setup with the same call graph, but without charging commands: a
// stop in setup itself isn't a stop in a view. As in evaluateDirectory,
// statics run first, then statements and variable forces in source order.
// Even an earlier statement can force a later initializer that starts a view.
func (v viewIndex) setupEntersView(m *dangModule) bool {
	w := v.walk()
	w.routes = nil
	w.initializers = m.profile.commands.initializers
	// Even a module first loaded in a block has finished its own file
	// imports before any code inside it runs. This guarantee is local:
	// the same import in a sibling module might still be the first.
	w.eagerImports(m.blocks, nil)
	for _, imp := range m.profile.commands.imports {
		if imp.blockBindings != nil && w.loaded[imp.dangMod] {
			v.reimports[imp] = true
		}
	}
	forced := map[Node]bool{}
	for _, file := range m.blocks {
		for _, form := range file.Forms {
			if classifyForm(form) == phaseType {
				w.add(form, "setup")
			}
		}
	}
	w.drain()
	// An unresolved invocation isn't proof that setup finishes first.
setup:
	for _, file := range m.blocks {
		for _, form := range file.Forms {
			switch classifyForm(form) {
			case phaseVariable, phaseNonDeclaration:
				w.add(form, "setup")
				w.drain()
				if w.entered || w.unknown != nil {
					break setup
				}
				forced[form] = true
			}
		}
	}
	if !w.entered && w.unknown == nil {
		return false
	}
	for slot, field := range w.initializers {
		if !forced[field] && classifyForm(field) == phaseVariable {
			v.initializers[slot] = field
		}
	}
	return true
}

// Like evaluateDirectory and emitLoad, finish each import (including its
// setup) before starting the next one. Only completed imports are exempt
// when a block in a view imports a module again.
func (v *viewCommands) eagerImports(files []*FileBlock, setup func(*dangModule)) {
	for _, file := range files {
		for _, form := range file.Forms {
			imp, ok := form.(*ImportDecl)
			if !ok || imp.dangMod == nil || v.loaded[imp.dangMod] {
				continue
			}
			m := imp.dangMod
			v.eagerImports(m.blocks, setup)
			if setup != nil {
				setup(m)
			}
			v.loaded[m] = true
		}
	}
}

func isStdHTMLView(t *Type) bool {
	o := t.Origin()
	m := o.homeModule
	return o.Named == "View" && m != nil && m.dang != nil && m.dang.std && m.dang.dir == "std/html"
}

type viewRoot struct {
	fn   *FunctionBase
	path string
}

// The host enters these through the corresponding std interfaces. A
// component may be a child or a later state, not just start's argument.
func (v viewWalk) roots(d *ObjectDecl, structural []*Type) []viewRoot {
	t := d.Inferred.Origin()
	q := t.interfaceSupers()
	// Component and View are nominal, but a non-generic specialization
	// of either accepts a value by shape without an implements clause.
	for _, iface := range structural {
		if satisfies(t.selfInstance(), iface) {
			q = append(q, iface)
		} else if t.IsGeneric() && satisfies(t, iface) {
			// Assignment checks the instance. A type pattern tests the
			// origin (matchesType and ifaceClasses). Defer these possible
			// implementations until the view reaches such a pattern.
			setIn(&v.patternOnly, iface, append(v.patternOnly[iface], d))
		}
	}
	roots := v.interfaceRoots(d, q)
	for _, root := range roots {
		v.entries[root.fn] = true
	}
	return roots
}

func (v viewWalk) interfaceRoots(d *ObjectDecl, q []*Type) (roots []viewRoot) {
	t := d.Inferred.Origin()
	seen := map[*Type]bool{}
	for len(q) > 0 {
		x := q[0].Origin()
		q = q[1:]
		if seen[x] {
			continue
		}
		seen[x] = true
		q = append(q, x.interfaceSupers()...)
		var name string
		switch {
		case isStdWebType(x, "Component"):
			name = "view"
		case isStdHTMLView(x):
			// Embedding renders, but doesn't implicitly map. An explicit
			// map is an invocation with its own callback, like any other.
			name = "render"
		default:
			continue
		}
		path := t.Named + "." + name
		f := t.methods[name]
		if f == nil || f.effects == nil {
			v.unsure(d, path, "open method")
			continue
		}
		roots = append(roots, viewRoot{&f.FunctionBase, path})
	}
	return roots
}

func (v viewWalk) patternRoots(pattern hm.Type) {
	if len(v.patternOnly) == 0 {
		return
	}
	for _, leaf := range patternOperandLeaves(pattern) {
		t := commandElement(leaf)
		if t == nil {
			continue
		}
		iface := canonicalModule(t).Origin()
		for _, d := range v.patternOnly[iface] {
			for _, root := range v.interfaceRoots(d, []*Type{iface}) {
				v.function(root.fn, nil, root.path)
			}
		}
		delete(v.patternOnly, iface)
	}
}

func (v viewWalk) unsure(n Node, path, why string) {
	if v.unknown == nil {
		v.unknown = NewInferError(fmt.Errorf("cannot verify that %s handles Web commands: %s", path, why), n)
	}
}

func (v viewWalk) add(n Node, path string) {
	key := viewSite{n, v.site}
	if n != nil && !v.live[key] {
		v.live[key] = true
		v.queue = append(v.queue, viewBody{key, path})
	}
}

func (v viewWalk) visit(n Node, path string) bool {
	if r, ok := v.routes[n]; ok {
		switch r.outcome {
		case emitStopped, emitNoFrame:
			if v.loss == nil {
				v.loss = NewInferError(fmt.Errorf("%s → %s: Web commands from this call would be dropped; handle Cmd here or issue commands in update", path, r.via), n)
			}
		case emitInBlock:
			// Dot application doesn't incur the block's row at its caller.
			// In particular an enclosing handler need not survive storage.
			v.unsure(r.at, path, "no verified handler for Cmd leaving this block")
		case emitInvalid:
			v.unsure(n, path, "unresolved Cmd route")
		}
	}
	switch x := n.(type) {
	case *FunDecl, *BlockArg, *NewConstructorDecl, *InterfaceDecl, *FragmentDecl, *ExtendDecl:
		return false
	case *ImportDecl:
		if m := x.dangMod; m != nil && !v.loaded[m] && !v.reimports[x] {
			v.loaded[m] = true
			for _, file := range m.blocks {
				for _, form := range file.Forms {
					v.add(form, path+" → import "+x.Name.Name)
				}
			}
		}
		return false
	case *ObjectDecl:
		// Nested declarations run their statics now, not field defaults.
		for _, form := range staticForms(x.Value) {
			v.add(form, path+" → "+x.Name.Name+" statics")
		}
		return false
	case *ScalarDecl:
		if x.Value != nil {
			v.add(x.Value, path+" → "+x.Name.Name)
		}
		return false
	case *DotApply:
		v.add(x.Block.BodyNode, path+" → dot block")
	case *Case:
		for _, clause := range x.Clauses {
			if t := clause.decodedPatternType; t != nil {
				v.inbound(x, t, path)
			} else if clause.matchType != nil {
				v.patternRoots(clause.matchType)
			}
		}
	case *Coerce:
		v.conversion(x, path)
	case *FunCall:
		v.invoke(x.Fun, x.checked, x, path)
	case *Symbol:
		if ft, called := v.auto[x]; called {
			v.invoke(x, ft, nil, path)
		} else if d := v.initializers[v.bindings[x].slot]; d != nil {
			v.add(d.Value, path+" → "+x.Name)
		}
	case *Select:
		if ft, called := v.auto[x]; called {
			v.invoke(x, ft, nil, path)
		}
	case *Index:
		if _, called := v.auto[x]; called {
			v.unsure(x, path, "indexed function")
		}
	case *ObjectSelection:
		// Walk sees the spelling, not what runs. The expanded calls have
		// already resolved arguments in each spread's declaration scope.
		v.add(x.Receiver, path)
		v.selection(x, x.Fields, path)
		for _, fragment := range x.InlineFragments {
			v.selection(x, fragment.Fields, path)
		}
		return false
	}
	return true
}

func (v viewWalk) selection(x *ObjectSelection, fields []*FieldSelection, path string) {
	for _, field := range fields {
		if call := field.InferredCall; call != nil {
			v.add(call, path)
		} else if s := v.reads[field]; s != nil {
			v.add(s, path)
		} else {
			v.unsure(x, path, "unresolved selection of "+field.Name)
		}
		if field.Selection != nil {
			v.add(field.Selection, path)
		}
	}
}

func selectionNamespace(x *Select) *Type {
	if x.staticOwner != nil {
		return x.staticOwner.Origin().meta
	}
	rec, _ := baseType(x.Receiver.GetInferredType()).(TypeScope)
	return importedModuleDeclarations(rec)
}

func commandCallee(n Node) Node {
	for {
		switch x := n.(type) {
		case *FunctionRef:
			n = x.Expr
		case *Grouped:
			n = x.Expr
		case *Coerce:
			n = x.Expr
		default:
			return n
		}
	}
}

// Match declarations, not just the effects on their types: a join may
// retain one arm's type and an alias can copy a replaced function.
func (v viewWalk) direct(e *Effect, slot effTarget, local Node) bool {
	f := v.funcs[e]
	if f == nil {
		return false
	}
	if local != nil {
		switch d := local.(type) {
		case *FieldDecl:
			fn := d.funDecl()
			return fn != nil && &fn.FunctionBase == f
		case *ObjectDecl:
			return d == v.ctors[e]
		case *ImportDecl:
			// Compare the provider recorded at this use.
		default:
			return false
		}
	}
	name := f.declName
	if d := v.ctors[e]; d != nil {
		name = d.Name.Name
	}
	return slot.frame != nil && f.declFrame == slot.frame && name == slot.name
}

func (v viewWalk) scalarCall(scheme *hm.Scheme, path string) bool {
	if scheme != nil {
		t, _ := scheme.Type()
		if ctor := v.scalarCalls[fnTypeOf(t)]; ctor != nil {
			v.add(ctor.BodyBlock, path+".new")
			return true
		}
	}
	return false
}

func (v viewWalk) invoke(fun Node, ft *hm.FunctionType, call *FunCall, path string) {
	n := commandCallee(fun)
	if ft == nil {
		v.unsure(n, path, "indirect call")
		return
	}
	path += " → " + calleeNameOf(n)
	e := effectOf(ft)
	var def BuiltinDef
	var builtin bool
	switch x := n.(type) {
	case *Symbol:
		b := v.bindings[x]
		if v.locals[x.localBinding] || x.local == nil && v.written[b.slot] {
			v.unsure(x, path, "reassigned function")
			return
		}
		if e != nil && e.kind == effParam {
			if x.local != nil || b.owner != e.owner || e.name != x.Name {
				v.unsure(x, path, "indirect or captured function")
				return
			}
		} else if e != nil && !v.direct(e, b.slot, x.local) {
			v.unsure(x, path, "indirect function binding")
			return
		}
		def, builtin = builtinFunctions[b.scheme]
		if e == nil && !builtin && v.scalarCall(b.scheme, path) {
			return
		}
	case *Select:
		if t := x.receiverType; t != nil && t.Kind == InterfaceKind {
			if isStdWebType(t, "Component") && x.Field.Name == "view" || isStdHTMLView(t) && x.Field.Name == "render" {
				v.entered = true
				return
			}
			v.unsure(n, path, "interface dispatch")
			return
		}
		frame := selectionNamespace(x)
		if e != nil && !v.direct(e, effTarget{frame, x.Field.Name}, nil) {
			var method *FunDecl
			if x.receiverType != nil {
				method = x.receiverType.Origin().memberSource(x.Field.Name).methods[x.Field.Name]
			}
			if method == nil || &method.FunctionBase != v.funcs[e] {
				v.unsure(x, path, "stored function")
				return
			}
		}
		if e == nil && frame != nil {
			scheme, _ := frame.LocalSchemeOf(x.Field.Name)
			if v.scalarCall(scheme, path) {
				return
			}
		}
		if x.staticOwner != nil {
			if d, ok := builtinStatic(x.staticOwner, x.Field.Name); ok {
				def, builtin = *d, true
			}
		} else if t := x.receiverType; t != nil {
			def, builtin = LookupMethod(t, x.Field.Name)
			if !builtin && t.Kind == ScalarKind && t.methods[x.Field.Name] == nil {
				def, builtin = LookupMethod(StringType, x.Field.Name)
			}
		}
	default:
		v.unsure(n, path, "indirect call")
		return
	}
	if e != nil && e.kind == effParam {
		// Keep the invocation's arguments for defaults, but don't try to
		// bind a second level of callbacks in the wrong lexical scope.
		for _, cb := range fnParams(ft) {
			if cb != nil {
				v.unsure(n, path, "callback passed through a function value")
				return
			}
		}
		key := viewParam{e, v.site}
		if !slices.Contains(v.demand[key], call) {
			v.demand[key] = append(v.demand[key], call)
			for _, b := range v.waiting[key] {
				v.callback(b, call)
			}
		}
		return
	}
	if f := v.funcs[e]; f != nil {
		if v.entries[f] {
			v.entered = true
		}
		v.function(f, call, path)
		return
	}
	if builtin {
		if call != nil {
			if call.BlockArg != nil {
				v.add(call.BlockArg.BodyNode, path+" block")
			}
			// Only declared callbacks run. A generic data argument can
			// specialize to a function (Map.with, reduce's initial value).
			for _, p := range def.ParamTypes {
				if fnTypeOf(p.Type) == nil {
					continue
				}
				for _, a := range call.Args {
					if a.Key == p.Name {
						v.callback(viewBody{viewSite{a.Value, v.site}, path + " callback"}, nil)
					}
				}
			}
		}
		return
	}
	v.unsure(n, path, "open function value")
}

func (v viewWalk) callback(b viewBody, call *FunCall) {
	// Resolve the actual in its lexical context, but keep the shape of
	// the invocation. Forwarding &f doesn't turn f("ok") into f().
	v.site = b.site
	switch a := commandCallee(b.node).(type) {
	case *BlockArg:
		v.add(a.BodyNode, b.path)
	case *Null:
	default:
		v.invoke(a, fnTypeOf(staticType(a)), call, b.path)
	}
}

func (v viewWalk) function(f *FunctionBase, call *FunCall, path string) {
	caller := v.site
	v.site = call
	v.add(f.Body, path)
	args := map[string]Node{}
	if call != nil {
		mapping, err := call.mapArgumentsForInference(call.checked)
		if err != nil {
			v.unsure(call, path, "argument mapping")
			return
		}
		// A function reference takes the slot's labels by position
		// (relabelFn). Translate back before testing its own defaults.
		var labels map[string]string
		if effectOf(call.checked) != f.effects.latent {
			rec, ok := call.checked.Arg().(*RecordType)
			if !ok || len(rec.Fields) != len(f.Args) {
				v.unsure(call, path, "callback argument mapping")
				return
			}
			labels = map[string]string{}
			for i, field := range rec.Fields {
				labels[field.Key] = f.Args[i].Name.Name
			}
		}
		for i, a := range call.Args {
			key := call.getArgumentKey(a, mapping, i)
			if name, ok := labels[key]; ok {
				key = name
			}
			args[key] = a.Value
		}
		if call.BlockArg != nil && f.BlockParam != nil {
			args[f.BlockParam.Name.Name] = call.BlockArg
		}
	}
	var implicit *Type
	if d := v.ctors[f.effects.latent]; d != nil {
		ctor := d.findNewConstructor()
		if ctor != nil {
			v.add(ctor.BodyBlock, path+".new")
		} else {
			implicit = d.Inferred
			if call != nil {
				if t, ok := unwrapNonNull(call.checked.ReturnType()).(*Type); ok && t.Origin() == d.Inferred.Origin() {
					implicit = t
				}
			}
		}
		for _, form := range d.instanceForms() {
			if field, ok := form.(*FieldDecl); ok {
				if ctor != nil || field.Visibility == PrivateVisibility {
					v.add(field.Value, path+" → "+field.Name.Name)
				}
			} else {
				v.add(form, path)
			}
		}
	}
	foreign := jsBindingOf(f.Directives, f.declName)
	if foreign != nil {
		// Trust is local to the export. Its return and its callback inputs
		// pass through Dang's decoders; the fallback runs on the server.
		v.inbound(foreign.app, f.Inferred.ReturnType(), path)
		for _, cb := range fnParams(f.Inferred) {
			if cb == nil {
				continue
			}
			if rec, ok := cb.Arg().(*RecordType); ok {
				for _, a := range rec.Fields {
					t, _ := a.Value.Type()
					v.inbound(foreign.app, t, path+" callback")
				}
			}
		}
	}
	param := func(p *FieldDecl) {
		name := p.Name.Name
		a := args[name]
		bind := func(actual Node, site *FunCall) {
			q := f.effects.params[name]
			if q == nil && !p.IsBlockParam && p != f.BlockParam {
				return
			}
			b := viewBody{viewSite{actual, site}, path + " " + name}
			if foreign != nil {
				v.callback(b, nil)
			} else if q != nil {
				key := viewParam{q, call}
				v.waiting[key] = append(v.waiting[key], b)
				for _, use := range v.demand[key] {
					v.callback(b, use)
				}
			}
		}
		if a != nil {
			bind(a, caller)
		}
		if p.Value != nil && !overridesDefault(a, p, implicit) {
			v.add(p.Value, path+" default "+name)
			// A default refers to this call's formals, not its caller's.
			bind(p.Value, call)
		}
	}
	for _, p := range f.Args {
		param(p)
	}
	if f.BlockParam != nil {
		param(f.BlockParam)
	}
}

// A supplied null can still select a function's default. Field-derived
// constructors instead preserve it for fields written as nullable.
func overridesDefault(n Node, p *FieldDecl, implicit *Type) bool {
	if n == nil {
		return false
	}
	if implicit != nil && !nullTakesDefault(p, memberType(implicit, p.Name.Name)) {
		return true
	}
	if _, ok := commandCallee(n).(*BlockArg); ok {
		return true
	}
	t := staticType(n)
	if co, ok := n.(*Coerce); ok && co.argType != nil {
		t = co.argType
	}
	// Decoded! promises a wrapper, not non-null data. Materializing
	// JSON null into a nullable argument can still hand the call null.
	return t != nil && typeIsNonNull(t) && !isDecodedType(t)
}

func (v viewWalk) conversion(c *Coerce, path string) {
	if coerceAtRuntime(c) {
		v.inbound(c, c.Target, path)
		return
	}
	// The other conversion that can execute Dang is a scalar hook,
	// including through lists and maps.
	t := commandElement(c.Target)
	if t != nil && t != commandElement(staticType(c.Expr)) {
		v.scalar(t, path)
	}
}

func commandElement(target hm.Type) *Type {
	for target != nil {
		if elem, ok := ListElem(target); ok {
			target = elem
			continue
		}
		if elem, ok := MapElem(target); ok {
			target = elem
			continue
		}
		t, _ := unwrapNonNull(target).(*Type)
		return t
	}
	return nil
}

func (v viewWalk) scalar(t *Type, path string) {
	if ctor := v.scalars[t.Origin()]; ctor != nil {
		v.add(ctor.BodyBlock, path+" → "+t.Named+".new")
	}
}

func (v viewWalk) inbound(at Node, target hm.Type, path string) {
	t := commandElement(target)
	if t != nil && (t.Kind == ScalarKind || t.Kind == EnumKind) {
		v.scalar(t, path)
		return
	}
	v.unsure(at, path, "decoding may run constructors")
}
