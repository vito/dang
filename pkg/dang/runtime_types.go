package dang

import (
	"context"
	"maps"

	"github.com/vito/dang/v2/pkg/hm"
)

// A generic body is checked once, with rigid variables. Each evaluation
// sees what the caller picked for them, so even an empty list the body
// builds has the right element type.
func typeArgs(ctx context.Context) hm.Subs {
	return currentFrame(ctx).typeArgs
}

func runtimeType(ctx context.Context, t hm.Type) hm.Type {
	return runtimeTypeIn(typeArgs(ctx), t)
}

func runtimeTypeIn(args hm.Subs, t hm.Type) hm.Type {
	if t == nil {
		return nil
	}
	t = hm.ResolveWeak(t)
	if len(args) == 0 || len(t.FreeTypeVar()) == 0 {
		return t
	}
	return t.Apply(args).(hm.Type)
}

// resultType is the runtime type of what f returns, which its signature says
// in terms of the generic call it was created in, if any: a block's result
// in a generic body (`xs.map { x => x * 2 }`) is the call's a!, not `a!`.
func (f FunctionValue) resultType() hm.Type {
	if f.FnType == nil {
		return nil
	}
	return runtimeTypeIn(f.TypeArgs, f.FnType.ReturnType())
}

// A merge can carry several declarations. Hoisting and checking the body
// produce distinct signatures but share the declaration's latent effect.
func callArgs(ctx context.Context, checked, declaration *hm.FunctionType) hm.Subs {
	effect := effectOf(declaration)
	for _, inst := range checked.Instantiations() {
		if inst.Declaration != declaration && (effect == nil || effectOf(inst.Declaration) != effect) {
			continue
		}
		args := hm.NewSubs()
		for tv, t := range inst.Args {
			args[tv] = runtimeType(ctx, t)
		}
		return args
	}
	return nil
}

// mapFunction changes the method's type evidence without rebinding a
// delegated method to the object that happens to hold it.
func mapFunction(fn Callable, adapt func(FunctionValue) FunctionValue) Callable {
	switch f := fn.(type) {
	case FunctionValue:
		return adapt(f)
	case BoundMethod:
		f.Method = adapt(f.Method)
		return f
	case BoundScalarMethod:
		f.Method = adapt(f.Method)
		return f
	case relabeledCallable:
		f.Callable = mapFunction(f.Callable, adapt)
		return f
	}
	return fn
}

// Specialize a copy: the same value can be called at many different types.
// A callback is specialized at handoff, before it loses its own signature.
func specializeCallable(ctx context.Context, fn Callable, checked *hm.FunctionType) Callable {
	if checked == nil {
		return fn
	}
	switch f := fn.(type) {
	case relabeledCallable:
		// Relabeling does not change declaration binders.
		f.Callable = specializeCallable(ctx, f.Callable, checked)
		return f
	case *ConstructorFunction:
		if f.ObjectType.IsGeneric() {
			// Apply to the constructor, not the factory slot, retaining
			// the concrete origin even for a slot returning an interface.
			cp := *f
			cp.FnType = f.FnType.Apply(callArgs(ctx, checked, f.FnType)).(*hm.FunctionType)
			return &cp
		}
	}
	return mapFunction(fn, func(f FunctionValue) FunctionValue { return f.specialize(ctx, checked) })
}

// Bind the receiver at selection, even if the method is saved for later.
// Its type arguments may occur only inside the body, not in the signature.
func (f FunctionValue) withReceiverType(ctx context.Context, receiver *Type, value Value, field string) FunctionValue {
	if receiver == nil {
		return f
	}
	view := receiver.argSubs()
	if receiver.Kind == InterfaceKind {
		if impl, ok := unwrapNonNull(value.Type()).(*Type); ok {
			iface := receiver.Origin()
			impl = impl.Origin()
			if o, ok := value.(*Object); ok && o.dispatch != nil && o.dispatch.iface == iface {
				f.methodArgs = applySolution(f.methodArgs, o.dispatch.methods[field])
			} else if plan, ok := impl.methodSolution(interfaceMethod{iface, field}, map[*Type]bool{}); ok {
				f.methodArgs = applySolution(f.methodArgs, plan)
			}
			view = nil
			if plan := impl.receiverPlans[iface]; len(plan) != 0 {
				actual := runtimeType(ctx, receiver)
				view = hm.NewSubs()
				for tv, read := range plan {
					if t := read(actual); t != nil {
						view[tv] = t
					}
				}
			}
		}
	}
	if len(view) == 0 {
		return f
	}
	args := hm.NewSubs()
	maps.Copy(args, f.TypeArgs)
	for tv, t := range view {
		t = runtimeType(ctx, t)
		// A contravariant view may restrict inputs but cannot narrow
		// values already held by the implementation.
		if captured := args[tv]; holdsTypeVars(captured) || (!holdsTypeVars(t) && typeFits(captured, t)) {
			args[tv] = t
		}
	}
	f.TypeArgs = args
	return f
}

// Structural conformance is local to a handoff. In Calc -> General ->
// Specific the last check is against General, not Calc. Keep the actual
// path on a private view, composing once per handoff rather than searching
// for a path through unrelated structural checks at selection time.
type interfaceDispatch struct {
	iface   *Type
	methods map[string]hm.Subs
}

func (o *Object) asInterface(iface *Type) *Object {
	impl, ok := o.Mod.(*Type)
	if !ok || o.dispatch != nil && o.dispatch.iface == iface {
		return o
	}
	view := &interfaceDispatch{iface: iface}
	for name := range iface.Bindings(PrivateVisibility) {
		method := interfaceMethod{iface, name}
		var args hm.Subs
		if prev := o.dispatch; prev != nil && prev.methods[name] != nil {
			if outer, ok := prev.iface.methodSolution(method, map[*Type]bool{}); ok {
				args = applySolution(prev.methods[name], outer)
			}
		}
		if args == nil {
			args, _ = impl.Origin().methodSolution(method, map[*Type]bool{})
		}
		if len(args) != 0 {
			setIn(&view.methods, name, args)
		}
	}
	if len(view.methods) == 0 {
		return o
	}
	copy := o.cowCopy()
	copy.dispatch = view
	return copy
}

// An interface may itself implement another. Follow the checked edges
// and substitute the intermediate interface's binders out of the plan.
func (impl *Type) methodSolution(method interfaceMethod, seen map[*Type]bool) (hm.Subs, bool) {
	if solution, ok := impl.methodsFor[method]; ok {
		return solution, true
	}
	if methods := method.owner.structuralMethods; methods != nil {
		if plan, ok := methods.Load(interfaceMethod{impl, method.name}); ok {
			return plan.(hm.Subs), true
		}
	}
	if seen[impl] {
		return nil, false
	}
	seen[impl] = true
	for _, super := range impl.Supertypes() {
		mid, ok := super.(*Type)
		if !ok || mid.Kind != InterfaceKind {
			continue
		}
		solution, ok := impl.methodsFor[interfaceMethod{mid.Origin(), method.name}]
		if !ok {
			continue
		}
		outer, ok := mid.Origin().methodSolution(method, seen)
		if !ok {
			continue
		}
		receiver := mid.argSubs()
		args := hm.NewSubs()
		for tv, t := range solution {
			args[tv] = runtimeTypeIn(receiver, runtimeTypeIn(outer, t))
		}
		return args, true
	}
	return nil, false
}

// An implementation may be adapted more than once (e.g. a reassigned
// method selected through an interface). Each step just substitutes the
// slot's arguments into the preceding solution.
func applySolution(solution, slot hm.Subs) hm.Subs {
	if solution == nil {
		return slot
	}
	impl := hm.NewSubs()
	for tv, t := range solution {
		impl[tv] = runtimeTypeIn(slot, t)
	}
	return impl
}

func (f FunctionValue) specialize(ctx context.Context, checked *hm.FunctionType) FunctionValue {
	if !f.Generic {
		return f
	}
	decl := f.FnType
	if f.contract != nil {
		decl = f.contract
	}
	solution := applySolution(f.methodArgs, callArgs(ctx, checked, decl))
	if len(solution) == 0 {
		return f
	}
	args := hm.NewSubs()
	maps.Copy(args, f.TypeArgs)
	f.methodArgs = solution
	for tv, t := range solution {
		t = runtimeTypeIn(f.TypeArgs, t)
		// The body uses its own rigid variables; return coercions use
		// the flexible ones as written.
		key := hm.Rigid(tv)
		if own, ok := f.OwnVars[tv]; ok {
			key = own.(hm.TypeVariable)
		}
		args[tv], args[key] = t, t
	}
	f.TypeArgs = args
	return f
}

// captureTypeArgs returns the type arguments of the generic calls ctx is in
// that a function or block declared there sees: those of the enclosing
// generic functions and types whose variables were in scope where it is
// written, not a call that merely happens to be running when it is created.
func captureTypeArgs(ctx context.Context, scope hm.TypeVarSet) hm.Subs {
	args := typeArgs(ctx)
	if len(args) == 0 || len(scope) == 0 {
		return nil
	}
	var captured hm.Subs
	for tv, t := range args {
		if !scope.Contains(tv) {
			continue
		}
		if captured == nil {
			captured = hm.NewSubs()
		}
		captured[tv] = t
	}
	return captured
}

func isGenericSignature(ft *hm.FunctionType) bool {
	if ft != nil {
		for tv := range ft.FreeTypeVar() {
			if !tv.IsWeak() {
				return true
			}
		}
	}
	return false
}
