package dang

import (
	"context"
	"maps"
	"slices"
	"sync"

	"github.com/vito/dang/v2/pkg/hm"
)

// A generic body is checked once, with rigid variables. Each evaluation
// sees what the caller picked for them, so even an empty list the body
// builds has the right element type.
//
// The checker decides what they are, never the values passed: every call
// keeps its checked signature (callSite), every handoff of a function value
// to a slot of another function type keeps the two types it related
// (Coerce.handoff), and every interface a type implements keeps how each
// method was fitted to it (methodsFor). A function value carries what those
// make of its declaration's variables (fnView), wherever it is stored, and a
// call reads the rest off its own signature. Nothing is recorded on the
// types themselves, so no merge, interning or rebuilt container can drop it.
//
// A step is read, not solved, when the type the function is used as is an
// instance of the one it has. Where it only fits one, and no site kept how
// (a `rescue`'s alternatives, a block's result, a `break` value), the
// readings disagree, in type or only in nullability (readInstance), and
// the step is the answer of the check such a site makes: the same question
// (hm.Assignable, of the same two types) a handoff's Coerce records the
// answer to, asked when the function is first used that way (fitInstance).
// So a site that keeps nothing runs its functions as one that does.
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

// checkedType is t, a type the checker settled on for a call or a handoff
// in the code running, as that code's own call has it: its rigid variables
// are the enclosing declarations', which the frame says. Its flexible ones
// are left alone: they are a slot's own, for each later call to pick, even
// when written with the letter of an enclosing function's (whose frame has
// that letter too, for its return type as written).
func checkedType(ctx context.Context, t hm.Type) hm.Type {
	if t == nil {
		return nil
	}
	t = hm.ResolveWeak(t)
	args := typeArgs(ctx)
	if len(args) == 0 {
		return t
	}
	var rigid hm.Subs
	for tv := range t.FreeTypeVar() {
		if !tv.IsRigid() {
			continue
		}
		if arg, ok := args[tv]; ok {
			if rigid == nil {
				rigid = hm.NewSubs()
			}
			rigid[tv] = arg
		}
	}
	if rigid == nil {
		return t
	}
	return t.Apply(rigid).(hm.Type)
}

// resultType is the runtime type of what f returns, which its signature says
// in terms of the generic call it was created in, if any: a block's result
// in a generic body (`xs.map { x => x * 2 }`) is the call's a!, not `a!`.
func (f FunctionValue) resultType() hm.Type {
	if f.FnType == nil {
		return nil
	}
	return runtimeTypeIn(f.callTypeArgs(), f.FnType.ReturnType())
}

// fnHandoff is one checked step in a function value's life: used as from,
// an instance of the signature it had, it is from there on a function of
// type to. The checker made both from one substitution, so the variables
// left in from are to's: the ones each later call picks.
type fnHandoff struct {
	from, to *hm.FunctionType
}

// fnView is how a generic function value is typed where it is now: the
// signature of the slot it was last handed to, and what the declaration's
// own type variables are in terms of that signature's. A function nothing
// has converted has none: its signature is its declaration's.
type fnView struct {
	// sig is nil once a call has picked every variable.
	sig  *hm.FunctionType
	args hm.Subs
}

// retype takes the function through one checked step: used as from, an
// instance of the signature it has (decl, for a function without a view),
// and from then on typed to. What its signature's variables are in from is
// read off from, which the checker made from that signature by
// substitution.
func (v *fnView) retype(decl, from, to *hm.FunctionType) *fnView {
	pattern := decl
	if v != nil {
		pattern = v.sig
	}
	if pattern == nil || from == nil {
		return v
	}
	read, exact := readInstance(pattern, from)
	if !exact {
		// No site kept this step: the function is used as a type that
		// only fits an instance of its signature, which one reading
		// can't say. The check that related the two types does.
		if solved := fitInstance(pattern, from); solved != nil {
			if fitted, ok := readInstance(pattern, solved); ok {
				read = fitted
			}
		}
	}
	if v == nil {
		if len(read) == 0 {
			return nil
		}
		return &fnView{sig: to, args: read}
	}
	args := make(hm.Subs, len(v.args))
	for tv, t := range v.args {
		args[tv] = runtimeTypeIn(read, t)
	}
	return &fnView{sig: to, args: args}
}

// readInstance reads what pattern's variables are in from, and reports
// whether from is an instance of pattern: it has pattern's shape, and every
// occurrence of a variable reads the same type. A bare `a` reads all of it,
// so two of them must agree on nullability too (`a` as String! in one
// parameter and String in another is no instance). An occurrence written
// `a!` reads no nullability: it only has to agree on the type, and what the
// variable is comes from a bare occurrence when there is one.
func readInstance(pattern, from *hm.FunctionType) (hm.Subs, bool) {
	read := hm.NewSubs()
	whole := hm.NewTypeVarSet()
	exact := true
	shaped := hm.MatchOccurrences(pattern, from, func(tv hm.TypeVariable, t hm.Type, all bool) {
		prev, seen := read[tv]
		switch {
		case !seen:
			read[tv] = t
		case !sameType(bareReading(prev), bareReading(t)):
			exact = false
			return
		case !all:
			return
		case !whole.Contains(tv):
			read[tv] = t
		case !sameType(prev, t):
			exact = false
			return
		}
		if all {
			whole.Add(tv)
		}
	})
	return read, exact && shaped
}

func sameType(a, b hm.Type) bool {
	return a.Eq(b) && b.Eq(a)
}

// fitInstance returns the instance of pattern that checking a function of
// that type against want, the type it is used as, settles on: what a
// handoff recording the step would have kept as its `from`. It is nil when
// the check fails. want's own variables are each later call's to pick, so
// they are rigid for the check, as a generic slot's are.
func fitInstance(pattern, want *hm.FunctionType) *hm.FunctionType {
	skolem, unskolem := skolemSubs(want)
	var slot hm.Type = want
	if len(skolem) > 0 {
		slot = want.Apply(skolem).(hm.Type)
	}
	subs, err := hm.AssignableUncommitted(pattern, slot)
	if err != nil {
		return nil
	}
	solved := applied(applied(pattern, subs), unskolem)
	return fnTypeOf(solved)
}

// bareReading is a reading without its nullability.
func bareReading(t hm.Type) hm.Type {
	t = unwrapNonNull(t)
	if n, ok := t.(hm.NullableTypeVariable); ok {
		return n.TypeVariable
	}
	return t
}

func (f FunctionValue) retype(from, to *hm.FunctionType) FunctionValue {
	if f.Generic || f.view != nil {
		f.view = f.view.retype(f.FnType, from, to)
	}
	return f
}

// callTypeArgs returns the type arguments f's body runs with: those of the
// scope it was created in, and its own as its view has them. The body has
// its own rigid variables for the signature's; return coercions use the
// flexible ones as written.
func (f FunctionValue) callTypeArgs() hm.Subs {
	if f.view == nil || len(f.view.args) == 0 {
		return f.TypeArgs
	}
	args := make(hm.Subs, len(f.TypeArgs)+2*len(f.view.args))
	maps.Copy(args, f.TypeArgs)
	for tv, t := range f.view.args {
		// The view may name the receiver's or an enclosing function's
		// variables (an implementation fitted to an interface does).
		t = runtimeTypeIn(f.TypeArgs, t)
		key := hm.Rigid(tv)
		if own, ok := f.OwnVars[tv].(hm.TypeVariable); ok {
			key = own
		}
		args[tv], args[key] = t, t
	}
	return args
}

// isGenericCallable reports whether fn runs a body that a checked step
// could say anything about.
func isGenericCallable(fn Callable) bool {
	switch f := fn.(type) {
	case FunctionValue:
		return f.Generic || f.view != nil
	case BoundMethod:
		return f.Method.Generic || f.Method.view != nil
	case BoundScalarMethod:
		return f.Method.Generic || f.Method.view != nil
	case relabeledCallable:
		return isGenericCallable(f.Callable)
	case *ConstructorFunction:
		return f.ObjectType.IsGeneric()
	}
	return false
}

// retypeCallable takes the function fn runs through one checked step,
// whatever binds or renames it. It returns a copy: the same value can be
// handed to many slots, and called at many types.
func retypeCallable(fn Callable, from, to *hm.FunctionType) Callable {
	switch f := fn.(type) {
	case FunctionValue:
		return f.retype(from, to)
	case BoundMethod:
		f.Method = f.Method.retype(from, to)
		return f
	case BoundScalarMethod:
		f.Method = f.Method.retype(from, to)
		return f
	case relabeledCallable:
		// Relabeling renames parameters, which are read by position.
		f.Callable = retypeCallable(f.Callable, from, to)
		return f
	case *ConstructorFunction:
		if f.ObjectType.IsGeneric() {
			cp := *f
			cp.view = f.view.retype(f.FnType, from, to)
			return &cp
		}
	}
	return fn
}

// specializeCallable gives fn the types a call checked as checked picked.
func specializeCallable(ctx context.Context, fn Callable, checked *hm.FunctionType) Callable {
	if checked == nil || !isGenericCallable(fn) {
		return fn
	}
	return retypeCallable(fn, fnTypeOf(checkedType(ctx, checked)), nil)
}

// handOff takes the function values in val, a value of type from, through
// the conversion to type to that the checker made of it at a handoff, in
// the types the code running has for both.
func handOff(ctx context.Context, val Value, from, to hm.Type) Value {
	switch v := val.(type) {
	case Callable:
		if !isGenericCallable(v) {
			return val
		}
		have := fnTypeOf(checkedType(ctx, from))
		if have == nil {
			return val
		}
		// A slot that is no function type (a type variable, say) leaves
		// the function typed as it was used.
		want := fnTypeOf(checkedType(ctx, to))
		if want == nil {
			want = have
		}
		return retypeCallable(v, have, want)
	case ListValue:
		fromElem, ok := ListElem(from)
		toElem, toOk := ListElem(to)
		if !ok || !toOk || !holdsFnType(fromElem) {
			return val
		}
		elements := make([]Value, len(v.Elements))
		for i, elem := range v.Elements {
			elements[i] = handOff(ctx, elem, fromElem, toElem)
		}
		v.Elements = elements
		return v
	case MapValue:
		fromVal, ok := MapElem(from)
		toVal, toOk := MapElem(to)
		if !ok || !toOk || !holdsFnType(fromVal) {
			return val
		}
		entries := make(map[string]Value, len(v.Entries))
		for k, entry := range v.Entries {
			entries[k] = handOff(ctx, entry, fromVal, toVal)
		}
		v.Entries = entries
		return v
	}
	return val
}

// holdsFnType reports whether values of type t are, or are collections of,
// functions.
func holdsFnType(t hm.Type) bool {
	if t == nil {
		return false
	}
	if fnTypeOf(t) != nil {
		return true
	}
	if elem, ok := ListElem(t); ok {
		return holdsFnType(elem)
	}
	if val, ok := MapElem(t); ok {
		return holdsFnType(val)
	}
	return false
}

// withReceiverType binds a method to the receiver's type arguments as the
// selection's static type has them, even if the method is saved for later:
// they may occur only inside the body, not in the signature. It is for a
// method about to be bound to that receiver. A function already bound to
// another (a delegate stored in the slot) keeps the receiver it has.
//
// What that type doesn't say (an interface may not show a parameter) is as
// the value was made (see instances.go), not as its constructor was called: a
// field may have been written through a wider type since.
func (f FunctionValue) withReceiverType(ctx context.Context, receiver *Type, value Value) FunctionValue {
	if receiver == nil {
		return f
	}
	var made *Type
	if obj, ok := value.(*Object); ok && obj.inst != nil && obj.inst.origin != nil {
		made = obj.inst
	}
	origin := receiver.Origin()
	view := receiver.argSubs()
	var maybeNonNull map[hm.TypeVariable]bool
	if receiver.Kind == InterfaceKind {
		view = nil
		if impl, ok := unwrapNonNull(value.Type()).(*Type); ok {
			origin = impl.Origin()
			if plan := impl.Origin().receiverPlans[receiver.Origin()]; len(plan) != 0 {
				actual := runtimeType(ctx, receiver)
				view = hm.NewSubs()
				for tv, read := range plan {
					shown := read(actual)
					if shown.t == nil {
						continue
					}
					view[tv] = shown.t
					if shown.maybeNonNull && made != nil {
						if maybeNonNull == nil {
							maybeNonNull = map[hm.TypeVariable]bool{}
						}
						maybeNonNull[tv] = true
					}
				}
			}
		}
	}
	stale := made != nil && !f.boundAs(made)
	if len(view) == 0 && !stale {
		return f
	}
	var seen hm.Subs
	args := hm.NewSubs()
	maps.Copy(args, f.TypeArgs)
	if stale {
		maps.Copy(args, made.argSubs())
	}
	for tv, t := range view {
		if t == receiverUnknown {
			// The interface's arguments disagree on it (see
			// receiverPlan): unknown, whatever was captured.
			args[tv] = t
			continue
		}
		t = runtimeType(ctx, t)
		if made != nil {
			// The value is of the type it is selected from. What an
			// interface shows may not be what the body runs with (see
			// bodyArg): seen then has what it showed.
			if receiver.Kind != InterfaceKind {
				if holdsTypeVars(t) && !holdsTypeVars(args[tv]) {
					continue
				}
			} else if i := slices.Index(origin.typeParams, tv); i >= 0 {
				if origin.paramNonNull(i) {
					// The plan reads an `a!` without its nullability.
					t = hm.NonNull(t)
				}
				arg := origin.bodyArg(i, args[tv], t, maybeNonNull[tv])
				if !identical(t, arg) {
					if seen == nil {
						seen = hm.NewSubs()
					}
					seen[tv] = t
				}
				t = arg
			}
		}
		args[tv] = t
	}
	f.TypeArgs, f.seenArgs = args, nil
	if seen != nil {
		f.seenArgs = maps.Clone(args)
		maps.Copy(f.seenArgs, seen)
	}
	return f
}

// bodyArg returns what a method runs with for parameter i of the generic type t,
// where its receiver was made with have and an interface it is typed as shows
// the parameter as shown (see receiverPlan). That is what the interface shows
// only if the value is of that instance too, and have otherwise.
//
// An interface may show less than the value was made as: any wider type, for an
// invariant type implementing a covariant interface, and nothing of nullability
// where the implements clause writes `a?` or `a!`. An On[Int!] is a
// Listener[Int], with `On[-a] implements Listener[a?]`, but no On[Int], whose
// handler takes null.
//
// With maybeNonNull (see shownArg) nothing asked for a nullable type, so a value
// known to be made with a non-null one keeps that: with `Text[+a] implements
// Msg[a!]`, a Text[Int!] typed as a Msg[Int!] isn't made a Text[Int].
func (t *Type) bodyArg(i int, have, shown hm.Type, maybeNonNull bool) hm.Type {
	switch hm.VarianceAt(t.variances, i) {
	case hm.Covariant:
		// Whichever way it is written, shown is no narrower than have.
		if _, nonNull := have.(hm.NonNullType); nonNull && maybeNonNull {
			return hm.NonNull(shown)
		}
		return shown
	case hm.Contravariant:
		if typeFits(shown, have) {
			return shown
		}
	}
	return have
}

// asSeen returns val, what a call of f returned, as the receiver's type said it
// would be: a list or map records its static type where it is handed out (see
// recordedElemType), which an interface may have shown wider than the type
// arguments the body ran with.
func (f FunctionValue) asSeen(ctx context.Context, scope ValueScope, val Value) (Value, error) {
	if f.seenArgs == nil {
		return val, nil
	}
	switch val.(type) {
	case ListValue, MapValue:
	default:
		return val, nil
	}
	own := f.resultType()
	f.TypeArgs = f.seenArgs
	seen := f.resultType()
	if holdsTypeVars(seen) || !hm.IsSubtypeOf(own, seen) {
		// Not of anything invariant in it.
		return val, nil
	}
	return materializeValue(ctx, scope, val, seen, "")
}

// boundAs reports whether f runs with the type arguments of made, the
// instance its receiver was made as.
func (f FunctionValue) boundAs(made *Type) bool {
	for i, tv := range made.origin.typeParams {
		if !identical(f.TypeArgs[tv], made.typeArgs[i]) {
			return false
		}
	}
	return true
}

// isOwnMethod reports whether f, read from an object's slot, is a method
// that selecting it binds to that object: not a block or nested function,
// which keep the `self` they closed over, nor a function referenced under
// another receiver.
func (f FunctionValue) isOwnMethod() bool {
	return f.IsDynamic && !f.IsBlockArg && !f.Nested && f.SelfScope == nil
}

type interfaceMethod struct {
	owner *Type
	name  string
}

var fitsInit sync.Mutex

func (t *Type) fitCache() *sync.Map {
	fitsInit.Lock()
	defer fitsInit.Unlock()
	if t.fits == nil {
		t.fits = new(sync.Map)
	}
	return t.fits
}

// implementedAs returns the checked steps by which the member name of impl,
// a type's origin, stands in for iface's: none when it needs no conversion.
//
// It depends on the two types alone, never on how a value came to be typed
// as the interface: a value cast through another interface on the way, held
// in a container converted as a whole, or returned where the interface was
// expected runs the same as one handed over directly. A declared
// implementation has the fit its declaration was checked with. A structural
// one is fitted by the same check the first time it is asked for; that asks
// the checker's question of the same two signatures, so every site gets the
// answer a direct handoff does, whether or not the program has one.
func (impl *Type) implementedAs(iface *Type, name string) []fnHandoff {
	if step, ok := impl.methodsFor[interfaceMethod{iface, name}]; ok {
		return []fnHandoff{step}
	}
	if impl == iface {
		return nil
	}
	key := interfaceMethod{iface, name}
	cache := impl.fitCache()
	if steps, ok := cache.Load(key); ok {
		return steps.([]fnHandoff)
	}
	steps := impl.fitTo(iface, name, map[*Type]bool{})
	cache.Store(key, steps)
	return steps
}

func (impl *Type) fitTo(iface *Type, name string, seen map[*Type]bool) []fnHandoff {
	if step, ok := impl.methodsFor[interfaceMethod{iface, name}]; ok {
		return []fnHandoff{step}
	}
	if seen[impl] {
		return nil
	}
	seen[impl] = true
	if iface.isStructural() && !impl.IsGeneric() && impl.origin == nil {
		if want, have := memberFnType(iface, name), memberFnType(impl, name); want != nil && have != nil {
			solved, err := solveImplementation(name, want, have, hm.AssignableUncommitted, false)
			if err == nil && solved != nil {
				return []fnHandoff{{from: solved, to: want}}
			}
		}
	}
	// An interface may itself implement another: follow the declared
	// edges, reading the intermediate interface's parameters as the
	// implementation's declaration has them.
	for _, super := range impl.Supertypes() {
		mid, ok := super.(*Type)
		if !ok || mid.Kind != InterfaceKind {
			continue
		}
		first, ok := impl.methodsFor[interfaceMethod{mid.Origin(), name}]
		if !ok {
			continue
		}
		rest := mid.Origin().fitTo(iface, name, seen)
		if rest == nil {
			continue
		}
		steps := []fnHandoff{first}
		params := mid.argSubs()
		for _, step := range rest {
			steps = append(steps, fnHandoff{
				from: fnTypeOf(runtimeTypeIn(params, step.from)),
				to:   fnTypeOf(runtimeTypeIn(params, step.to)),
			})
		}
		return steps
	}
	return nil
}

func memberFnType(t *Type, name string) *hm.FunctionType {
	scheme, found := t.LocalSchemeOf(name)
	if !found {
		return nil
	}
	mt, _ := scheme.Type()
	ft, _ := mt.(*hm.FunctionType)
	return ft
}

// throughInterface gives fn, read from the slot name of an object and
// selected through the interface iface, the interface's signature.
func throughInterface(fn Callable, value Value, iface *Type, name string) Callable {
	if !isGenericCallable(fn) {
		return fn
	}
	impl, ok := unwrapNonNull(value.Type()).(*Type)
	if !ok {
		return fn
	}
	for _, step := range impl.Origin().implementedAs(iface.Origin(), name) {
		fn = retypeCallable(fn, step.from, step.to)
	}
	return fn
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
