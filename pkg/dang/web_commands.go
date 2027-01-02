package dang

import (
	"fmt"
	"maps"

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
	imports      []*dangModule
	routes       map[Node]commandRoute
	bindings     map[*Symbol]viewBinding
	reads        map[*FieldSelection]*Symbol
	initializers map[effTarget]*FieldDecl
}

func (p *appProfile) resetRoute(n Node) {
	if p != nil {
		delete(p.commands.routes, n)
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

// Invocation graph, local to one checked application. A body becomes live
// once. A call of a formal activates its actuals (possibly other formals),
// including at calls found later. These two monotone sets solve recursive
// groups together, without assuming that passing a block invokes it.
type viewCommands struct {
	viewFacts
	funcs         map[*Effect]*FunctionBase
	ctors         map[*Effect]*ObjectDecl
	scalars       map[*Type]*NewConstructorDecl
	scalarCalls   map[*hm.FunctionType]*NewConstructorDecl
	written       map[effTarget]bool
	locals        map[localBinding]bool
	live          map[Node]bool
	queue         []viewBody
	demand        map[*Effect]bool
	waiting       map[*Effect][]viewBody
	loss, unknown error
}

type viewBody struct {
	node Node
	path string
}

func (p *appProfile) checkViewCommands(files []*FileBlock) error {
	// No possible loss anywhere in the linked Dang code? In particular an
	// open invocation by itself isn't evidence of a stopped command. Check
	// this on the entire application, never just the library defining a slot.
	modules := []*appProfile{p}
	seen := map[*dangModule]bool{}
	all := append([]*FileBlock(nil), files...)
	for i := 0; i < len(modules); i++ {
		for _, m := range modules[i].commands.imports {
			if !seen[m] {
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
	v := &viewCommands{
		viewFacts: viewFacts{
			routes:       map[Node]commandRoute{},
			bindings:     map[*Symbol]viewBinding{},
			reads:        map[*FieldSelection]*Symbol{},
			initializers: map[effTarget]*FieldDecl{},
		},
		funcs:       map[*Effect]*FunctionBase{},
		ctors:       map[*Effect]*ObjectDecl{},
		scalars:     map[*Type]*NewConstructorDecl{},
		scalarCalls: map[*hm.FunctionType]*NewConstructorDecl{},
		written:     map[effTarget]bool{},
		locals:      map[localBinding]bool{},
		live:        map[Node]bool{},
		demand:      map[*Effect]bool{},
		waiting:     map[*Effect][]viewBody{},
	}
	for _, m := range modules {
		maps.Copy(v.routes, m.commands.routes)
		maps.Copy(v.bindings, m.commands.bindings)
		maps.Copy(v.reads, m.commands.reads)
		maps.Copy(v.initializers, m.commands.initializers)
	}
	var roots []*ObjectDecl
	for _, file := range all {
		file.Walk(func(n Node) bool {
			switch d := n.(type) {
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
	for _, d := range roots {
		v.roots(d)
	}
	for i := 0; i < len(v.queue) && v.loss == nil; i++ {
		body := v.queue[i]
		body.node.Walk(func(n Node) bool { return v.visit(n, body.path) })
	}
	if v.loss != nil {
		return v.loss
	}
	return v.unknown
}

func isStdHTMLView(t *Type) bool {
	o := t.Origin()
	m := o.homeModule
	return o.Named == "View" && m != nil && m.dang != nil && m.dang.std && m.dang.dir == "std/html"
}

// The host enters these through the corresponding std interfaces. A
// component may be a child or a later state, not just start's argument.
func (v *viewCommands) roots(d *ObjectDecl) {
	t := d.Inferred.Origin()
	seen := map[*Type]bool{}
	for q := t.interfaceSupers(); len(q) > 0; {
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
		v.function(&f.FunctionBase, nil, path)
	}
}

func (v *viewCommands) unsure(n Node, path, why string) {
	if v.unknown == nil {
		v.unknown = NewInferError(fmt.Errorf("cannot verify that %s handles Web commands: %s", path, why), n)
	}
}

func (v *viewCommands) add(n Node, path string) {
	if n != nil && !v.live[n] {
		v.live[n] = true
		v.queue = append(v.queue, viewBody{n, path})
	}
}

func (v *viewCommands) visit(n Node, path string) bool {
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
	case *FunDecl, *BlockArg, *NewConstructorDecl, *InterfaceDecl, *FragmentDecl:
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
			}
		}
	case *Coerce:
		v.conversion(x, path)
	case *FunCall:
		v.invoke(x.Fun, x.checked, x, path)
	case *Symbol:
		if x.AutoCall && !x.keepCallable && x.checked != nil {
			v.invoke(x, x.checked, nil, path)
		} else if d := v.initializers[v.bindings[x].slot]; d != nil {
			v.add(d.Value, path+" → "+x.Name)
		}
	case *Select:
		if x.AutoCall && !x.keepCallable && x.checked != nil {
			v.invoke(x, x.checked, nil, path)
		} else {
			frame := selectionNamespace(x)
			if d := v.initializers[effTarget{frame, x.Field.Name}]; d != nil {
				v.add(d.Value, path+" → "+x.Field.Name)
			}
		}
	case *Index:
		if x.checked != nil {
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

func (v *viewCommands) selection(x *ObjectSelection, fields []*FieldSelection, path string) {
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
func (v *viewCommands) direct(e *Effect, slot effTarget, local Node) bool {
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

func (v *viewCommands) scalarCall(scheme *hm.Scheme, path string) bool {
	if scheme != nil {
		t, _ := scheme.Type()
		if ctor := v.scalarCalls[fnTypeOf(t)]; ctor != nil {
			v.add(ctor.BodyBlock, path+".new")
			return true
		}
	}
	return false
}

func (v *viewCommands) invoke(fun Node, ft *hm.FunctionType, call *FunCall, path string) {
	n := commandCallee(fun)
	if ft == nil {
		v.unsure(n, path, "indirect call")
		return
	}
	path += " → " + calleeNameOf(n)
	e := effectOf(ft)
	builtin := false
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
		_, builtin = builtinFunctions[b.scheme]
		if e == nil && !builtin && v.scalarCall(b.scheme, path) {
			return
		}
	case *Select:
		if t := x.receiverType; t != nil && t.Kind == InterfaceKind {
			if isStdWebType(t, "Component") && x.Field.Name == "view" || isStdHTMLView(t) && x.Field.Name == "render" {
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
		builtin = x.builtinMethodType != nil
		if x.staticOwner != nil {
			_, builtin = builtinStatic(x.staticOwner, x.Field.Name)
		} else if t := x.receiverType; t != nil && !builtin {
			_, builtin = LookupMethod(t, x.Field.Name)
			if !builtin && t.Kind == ScalarKind && t.methods[x.Field.Name] == nil {
				_, builtin = LookupMethod(StringType, x.Field.Name)
			}
		}
	default:
		v.unsure(n, path, "indirect call")
		return
	}
	if e != nil && e.kind == effParam {
		// We propagate a demand, not a second call signature with its
		// own higher-order arguments.
		for _, cb := range fnParams(ft) {
			if cb != nil {
				v.unsure(n, path, "callback passed through a function value")
			}
		}
		if !v.demand[e] {
			v.demand[e] = true
			for _, b := range v.waiting[e] {
				v.callback(b)
			}
		}
		return
	}
	if f := v.funcs[e]; f != nil {
		v.function(f, call, path)
		return
	}
	if builtin {
		if call != nil {
			if call.BlockArg != nil {
				v.add(call.BlockArg.BodyNode, path+" block")
			}
			for _, a := range call.Args {
				if fnTypeOf(staticType(a.Value)) != nil {
					v.callback(viewBody{a.Value, path + " callback"})
				}
			}
		}
		return
	}
	v.unsure(n, path, "open function value")
}

func (v *viewCommands) callback(b viewBody) {
	switch a := commandCallee(b.node).(type) {
	case *BlockArg:
		v.add(a.BodyNode, b.path)
	case *Null:
	default:
		v.invoke(a, fnTypeOf(staticType(a)), nil, b.path)
	}
}

func (v *viewCommands) function(f *FunctionBase, call *FunCall, path string) {
	v.add(f.Body, path)
	args := map[string]Node{}
	if call != nil {
		mapping, err := call.mapArgumentsForInference(call.checked)
		if err != nil {
			v.unsure(call, path, "argument mapping")
			return
		}
		for i, a := range call.Args {
			args[call.getArgumentKey(a, mapping, i)] = a.Value
		}
		if call.BlockArg != nil && f.BlockParam != nil {
			args[f.BlockParam.Name.Name] = call.BlockArg
		}
	}
	if d := v.ctors[f.effects.latent]; d != nil {
		ctor := d.findNewConstructor()
		if ctor != nil {
			v.add(ctor.BodyBlock, path+".new")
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
		bind := func(actual Node) {
			b := viewBody{actual, path + " " + name}
			q := f.effects.params[name]
			if foreign != nil || v.demand[q] {
				v.callback(b)
			} else if q != nil {
				v.waiting[q] = append(v.waiting[q], b)
			}
		}
		if a != nil && (p.IsBlockParam || p == f.BlockParam || f.effects.params[name] != nil) {
			bind(a)
		}
		if p.Value != nil && !supplied(a) {
			v.add(p.Value, path+" default "+name)
			if p.IsBlockParam || p == f.BlockParam || f.effects.params[name] != nil {
				bind(p.Value)
			}
		}
	}
	for _, p := range f.Args {
		param(p)
	}
	if f.BlockParam != nil {
		param(f.BlockParam)
	}
}

func supplied(n Node) bool {
	if n == nil {
		return false
	}
	if _, ok := commandCallee(n).(*BlockArg); ok {
		return true
	}
	t := staticType(n)
	if co, ok := n.(*Coerce); ok && co.argType != nil {
		t = co.argType
	}
	return t != nil && typeIsNonNull(t)
}

func (v *viewCommands) conversion(c *Coerce, path string) {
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

func (v *viewCommands) scalar(t *Type, path string) {
	if ctor := v.scalars[t.Origin()]; ctor != nil {
		v.add(ctor.BodyBlock, path+" → "+t.Named+".new")
	}
}

func (v *viewCommands) inbound(at Node, target hm.Type, path string) {
	t := commandElement(target)
	if t != nil && (t.Kind == ScalarKind || t.Kind == EnumKind) {
		v.scalar(t, path)
		return
	}
	v.unsure(at, path, "decoding may run constructors")
}
