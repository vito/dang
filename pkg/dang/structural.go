package dang

import (
	"fmt"

	"github.com/vito/dang/v2/pkg/hm"
)

// Interfaces declared in Dang are structural: a value of any object or
// interface type that has an interface's fields is a value of the interface,
// whether or not its type says `implements`, and whichever schema it comes
// from. That is what makes them cross-schema interfaces: `interface Error {
// message: String! }`, the prelude's, takes a Dagger `Error` as readily as
// a Dang type declaring it.
//
// Interfaces a GraphQL schema declares stay nominal, as GraphQL's are: the
// server decides which types implement them, and resolves fragments on them
// by that.
//
// `implements` still means what it did: it is checked where the type is
// declared, which pins the types of the fields it conforms with, and the
// interface becomes a supertype of the type for good. Structural conformance
// is only ever a question, asked where a value meets the interface, and pins
// nothing.

var _ hm.StructuralType = (*Type)(nil)

// isStructural reports whether t is an interface that other types satisfy
// by their shape: one declared in Dang (see above), unless it is generic. A
// generic interface's parameter may be phantom (`interface Node[m] {
// render: String! }`), so no shape says which instance a type is of: its
// instances are nominal, implemented by declaring `implements Node[m]`.
func (t *Type) isStructural() bool {
	return t.Kind == InterfaceKind && t.SourceSchema == nil && t.metaOf == nil && t.Canonical == nil && len(t.Origin().typeParams) == 0
}

// SatisfiedBy implements hm.StructuralType: have, an object or interface
// type, satisfies t, a Dang interface, when it has every field of t,
// public, with a type fitting t's by the rules `implements` checks (see
// validateFieldImplementation), short of pinning anything.
func (t *Type) SatisfiedBy(have hm.Type, fits func(have, want hm.Type) (hm.Subs, error)) bool {
	if !t.isStructural() {
		return false
	}
	mod, ok := have.(*Type)
	if !ok || mod.metaOf != nil || isRecordModule(mod) {
		return false
	}
	if mod.origin != nil {
		// Values of a generic type don't carry their arguments, so a
		// value can only be matched against an interface by what its
		// origin declares: an instance takes an interface by `implements`
		// alone, as generic interfaces are taken.
		return false
	}
	if mod.Kind == UnionKind {
		// A union's values are its members', so it has the shape when
		// each of them does. Each is asked about directly: through its
		// supertypes, a member would reach this union again, which the
		// check assumes has the shape.
		//
		// Not a schema's union, though: a handle on one is selected
		// through the union, which has no fields to read until the server
		// says what it holds.
		if mod.SourceSchema != nil {
			return false
		}
		members := mod.GetMembers()
		for _, m := range members {
			member, ok := m.(*Type)
			if !ok || member.Kind != ObjectKind && member.Kind != InterfaceKind {
				return false
			}
			if !member.ImplementsInterface(t) && !conformsStructurally(member, t, fits) {
				return false
			}
		}
		return len(members) > 0
	}
	if mod.Kind != ObjectKind && mod.Kind != InterfaceKind {
		return false
	}
	return conformsStructurally(mod, t, fits)
}

// satisfies reports whether a value of type have is a value of iface:
// have is iface, implements it, or satisfies it structurally.
func satisfies(have, iface *Type) bool {
	return hm.IsSubtypeOf(have, iface)
}

// conformsStructurally reports whether every field of iface is a public
// field of mod whose type fits.
func conformsStructurally(mod, iface *Type, fits func(have, want hm.Type) (hm.Subs, error)) bool {
	return structuralMismatch(mod, iface, fits) == ""
}

// structuralMismatch says why mod doesn't have the shape of iface: the
// first field of iface it lacks, hides, or has a type of that doesn't fit.
// It is empty when mod has the shape.
//
// An interface that captures type variables (see captures.go) doesn't take
// another interface that captures fewer, whatever its shape. An interface's
// values are of types declared anywhere, so one of them may be of a type
// made for another choice of those variables, which a pattern on iface
// would then take for this one's. An object's values are its own: the one
// at hand was made where its type says.
func structuralMismatch(mod, iface *Type, fits func(have, want hm.Type) (hm.Subs, error)) string {
	if iface.Origin().incompleteContract {
		return fmt.Sprintf("%s's field signatures are not yet known", iface)
	}
	if mod.Kind == InterfaceKind {
		if missing := missingCapture(mod, iface); missing != nil {
			return fmt.Sprintf("%s is declared in the scope of %s, so it is a different type for each %s, and a value of type %s may be of a type made for another",
				iface, capturedVarOwner(*missing), writtenName(*missing), mod)
		}
	}
	for field, ifaceScheme := range iface.Bindings(PrivateVisibility) {
		// Only the type's own members: a name its declaring scope binds is
		// no field of its values. Every field counts, `id` included: Dagger
		// supplies an `id` only for a type that implements a schema's
		// interface, which is never structural.
		modScheme, found := mod.LocalSchemeOf(field)
		if !found {
			return fmt.Sprintf("missing field %q", field)
		}
		if mod.Visibility(field) != PublicVisibility {
			return fmt.Sprintf("field %q is private (`let`), so a value of %s doesn't have it where %s is used", field, mod, iface)
		}
		ifaceType, _ := ifaceScheme.Type()
		modType, _ := modScheme.Type()
		if !fieldFitsStructurally(field, ifaceType, modType, fits) {
			return fmt.Sprintf("field %q: type %s doesn't fit %s", field, FormatType(modType), FormatType(ifaceType))
		}
	}
	return ""
}

// fieldFitsStructurally reports whether a field of type have stands in for
// an interface field of type want, as validateFieldImplementation decides
// it for a declared implementation: a stored field for a stored field or an
// argumentless method, and a method for a method taking the same arguments,
// as well as optional ones of its own. The interface's type variables are
// rigid, since its callers pick them; the field's own are fresh, and may be
// bound, but nothing else may: the check pins no type.
//
// A method is fitted as a declared implementation's is (solveImplementation),
// so that a value reaching the interface by its shape runs as one declared
// to implement it does: a method read through the interface asks the same
// question again (Type.implementedAs), and gets the same answer.
func fieldFitsStructurally(field string, want, have hm.Type, fits func(have, want hm.Type) (hm.Subs, error)) bool {
	have, own := freshVars(have)
	wantFn, wantIsFn := want.(*hm.FunctionType)
	haveFn, haveIsFn := have.(*hm.FunctionType)
	if !haveIsFn {
		skolem, _ := skolemSubs(want)
		want = want.Apply(skolem).(hm.Type)
		wantFn, _ = want.(*hm.FunctionType)
	}
	switch {
	case !wantIsFn && !haveIsFn:
		return fitsOwn(have, want, own, fits)
	case !wantIsFn:
		return false
	case !haveIsFn:
		args, ok := wantFn.Arg().(*RecordType)
		if !ok || len(args.Fields) > 0 || wantFn.Block() != nil {
			return false
		}
		return fitsOwn(have, wantFn.Ret(false), own, fits)
	}

	// Callers through the interface pass its arguments, by name, so the
	// method must take each of them, and nothing else it requires.
	wantArgs, ok := wantFn.Arg().(*RecordType)
	if !ok {
		return false
	}
	haveArgs, ok := haveFn.Arg().(*RecordType)
	if !ok {
		return false
	}
	for _, arg := range wantArgs.Fields {
		if _, found := haveArgs.SchemeOf(arg.Key); !found {
			return false
		}
	}
	for _, arg := range haveArgs.Fields {
		if _, found := wantArgs.SchemeOf(arg.Key); found {
			continue
		}
		if requiredCallArgument(haveArgs, arg) {
			return false
		}
	}
	if haveFn.RequiresBlock() && !wantFn.RequiresBlock() {
		return false
	}
	solved, err := solveImplementation(field, wantFn, haveFn, fits, false)
	return err == nil && solved != nil && rowFitsStructurally(solved, wantFn, own, fits)
}

// rowFitsStructurally reports whether what a method of type have may emit,
// by the row it declares or inherits, fits the row of want, the interface
// member it stands in for: callers through the interface handle only that
// row, as checkImplEmits requires of a declared implementation.
func rowFitsStructurally(have, want *hm.FunctionType, own hm.TypeVarSet, fits func(have, want hm.Type) (hm.Subs, error)) bool {
	row := have.Emits()
	if row == nil {
		row = effectOf(have).emitRow()
	}
	for _, t := range row {
		key, ok := emitKey(t)
		if !ok {
			return false
		}
		w := rowWant(want.Emits(), key)
		if w == nil || !fitsOwn(emitRowType(t), w, own, fits) {
			return false
		}
	}
	return true
}

// fitsOwn asks fits whether have fits want, and accepts the answer only
// if it binds no type variable besides own, the ones fieldFitsStructurally
// freshened: binding any other would make a type of the program's what this
// check needs it to be, and this check pins nothing.
func fitsOwn(have, want hm.Type, own hm.TypeVarSet, fits func(have, want hm.Type) (hm.Subs, error)) bool {
	subs, err := fits(have, want)
	if err != nil || unresolvedNumeric(own, subs) {
		return false
	}
	for tv := range subs {
		if !own.Contains(tv) {
			return false
		}
	}
	return true
}

// freshVars gives t's flexible type variables new identities and returns them.
func freshVars(t hm.Type) (hm.Type, hm.TypeVarSet) {
	subs := hm.NewSubs()
	own := hm.NewTypeVarSet()
	for tv := range t.FreeTypeVar() {
		if tv.IsRigid() || tv.IsWeak() {
			continue
		}
		fresh := hm.Freshen(tv)
		subs.Add(tv, fresh)
		own.Add(fresh)
	}
	if len(subs) == 0 {
		return t, own
	}
	return t.Apply(subs).(hm.Type), own
}
