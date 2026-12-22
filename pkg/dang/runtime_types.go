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

// specializeCallable connects a call's checked signature to the declaration
// actually called, which may have come through a function value or interface.
// Specialize a copy: the same value can be called at many different types.
func specializeCallable(ctx context.Context, fn Callable, checked *hm.FunctionType) Callable {
	if checked == nil {
		return fn
	}
	switch f := fn.(type) {
	case FunctionValue:
		if f.Generic {
			return f.specialize(ctx, checked)
		}
	case BoundMethod:
		if f.Method.Generic {
			f.Method = f.Method.specialize(ctx, checked)
			return f
		}
	case BoundScalarMethod:
		if f.Method.Generic {
			f.Method = f.Method.specialize(ctx, checked)
			return f
		}
	case relabeledCallable:
		if rec, ok := checked.Arg().(*RecordType); ok {
			checked = checked.WithArg(relabelRecord(rec, f.inverse))
		}
		f.Callable = specializeCallable(ctx, f.Callable, checked)
		return f
	case *ConstructorFunction:
		if f.ObjectType.IsGeneric() {
			// A factory slot may return an interface. Substitute into the
			// constructor, not the slot, to retain its concrete origin.
			args := hm.NewSubs()
			bindSignature(args, f.FnType, runtimeType(ctx, checked))
			cp := *f
			cp.FnType = f.FnType.Apply(args).(*hm.FunctionType)
			return &cp
		}
	}
	return fn
}

// Bind the receiver at selection, even if the method is saved for later.
// Its type arguments may occur only inside the body, not in the signature.
func (f FunctionValue) withReceiverType(ctx context.Context, receiver *Type, value Value) FunctionValue {
	if receiver == nil || receiver.origin == nil {
		return f
	}
	args := receiver.argSubs()
	for tv, t := range args {
		args[tv] = runtimeType(ctx, t)
	}
	// An interface has its own variables. For a method selected through
	// Source[Animal!], read `implements Source[a]` as a := Animal!, not
	// the narrower type the constructor may have seen. Keep captured
	// arguments the interface doesn't expose.
	if receiver.Kind == InterfaceKind {
		if impl, ok := unwrapNonNull(value.Type()).(*Type); ok && impl.IsGeneric() {
			for _, view := range appliedSupertypesOf(impl.selfInstance()) {
				if view.origin == receiver.origin {
					bindSignature(args, view, runtimeType(ctx, receiver))
					break
				}
			}
		}
	}
	for tv, t := range f.TypeArgs {
		// A contravariant view can accept fewer inputs, but it doesn't
		// narrow values already held by the implementation.
		if view := args[tv]; holdsTypeVars(view) || (!holdsTypeVars(t) && !typeFits(t, view)) {
			args[tv] = t
		}
	}
	f.TypeArgs = args
	return f
}

func (f FunctionValue) specialize(ctx context.Context, checked *hm.FunctionType) FunctionValue {
	args := hm.NewSubs()
	maps.Copy(args, f.TypeArgs)
	bindSignature(args, f.FnType, runtimeType(ctx, checked))
	// The body uses its own rigid variables; return coercions use the
	// flexible ones as written. Neither is the fresh copy at the call.
	for tv, t := range args {
		if tv.IsRigid() {
			continue
		}
		key := hm.Rigid(tv)
		if own, ok := f.OwnVars[tv]; ok {
			key = own.(hm.TypeVariable)
		}
		args[key] = t
	}
	f.TypeArgs = args
	return f
}

// Read the declaration's variables from the instantiated signature. A bare
// occurrence (including Box[a]) preserves the whole type. The projections
// a! and a? lose nullability, so they only decide a in the absence of an
// exact occurrence. Neither replaces a binding captured at handoff.
func bindSignature(args hm.Subs, declared, checked hm.Type) {
	var b signatureBindings
	b.collect(declared, checked)
	for tv, t := range b.projected {
		if _, exact := b.exact[tv]; !exact && t != nil && holdsTypeVars(args[tv]) {
			args[tv] = t
		}
	}
	for tv, t := range b.exact {
		if t != nil && holdsTypeVars(args[tv]) {
			args[tv] = t
		}
	}
}

type signatureBindings struct {
	exact, projected hm.Subs
}

func (b *signatureBindings) add(tv hm.TypeVariable, t hm.Type, projected bool) {
	if tv.IsWeak() || holdsTypeVars(t) {
		return
	}
	bindings := &b.exact
	if projected {
		bindings = &b.projected
	}
	if *bindings == nil {
		*bindings = hm.NewSubs()
	}
	// An interface or function slot may expose different types at two
	// occurrences of one implementation parameter. Never narrow to one
	// of them when the implementation must accept both.
	if prev, ok := (*bindings)[tv]; ok {
		if prev == nil || prev.Eq(t) {
			return
		}
		t = hm.CommonSupertype(prev, t)
	}
	(*bindings)[tv] = t
}

func (b *signatureBindings) collect(declared, checked hm.Type) {
	if declared == nil || checked == nil || len(declared.FreeTypeVar()) == 0 {
		return
	}
	switch d := declared.(type) {
	case hm.TypeVariable:
		b.add(d, checked, false)
	case hm.NullableTypeVariable:
		b.add(d.TypeVariable, hm.Nullable(checked), true)
	case hm.NonNullType:
		inner, _ := stripNonNull(checked)
		if tv, ok := d.Type.(hm.TypeVariable); ok {
			b.add(tv, inner, true)
		} else {
			b.collect(d.Type, inner)
		}
	case ListType:
		if elem, ok := listElem(checked); ok {
			b.collect(d.Type, elem)
		}
	case MapType:
		if elem, ok := mapValue(checked); ok {
			b.collect(d.Type, elem)
		}
	case *hm.FunctionType:
		if ft := fnTypeOf(checked); ft != nil {
			b.collect(d.Arg(), ft.Arg())
			if d.Block() != nil && ft.Block() != nil {
				b.collect(d.Block(), ft.Block())
			}
			b.collect(d.ReturnType(), ft.ReturnType())
		}
	case hm.NullableFunctionType:
		b.collect(d.Fn, checked)
	case *RecordType:
		// Implementations may order their parameters differently.
		if rec, ok := checked.(*RecordType); ok {
			for _, field := range d.Fields {
				if scheme, ok := rec.SchemeOf(field.Key); ok {
					from, _ := field.Value.Type()
					to, _ := scheme.Type()
					b.collect(from, to)
				}
			}
		}
	case *Type:
		if inst, ok := unwrapNonNull(checked).(*Type); ok {
			origin, from := d.TypeConstructor()
			other, to := inst.TypeConstructor()
			if origin != nil && origin == other && len(from) == len(to) {
				for i, t := range from {
					b.collect(t, to[i])
				}
			}
		}
	}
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
