package dang

import (
	"context"
	"slices"

	"github.com/vito/dang/v2/pkg/hm"
)

// An object of a generic type knows which instance it was made as
// (Object.inst): the `Box[Cat!]` of a call the checker settled on one for,
// never what its fields happen to hold. A box of the same cat built where a
// Box[Animal!] was expected is a Box[Animal!].
//
//   - Its constructor makes it (ConstructorFunction.instanceBuilt), called by
//     name, through a function value or by a decode. A host says which it is
//     making in the type it gives NewObject.
//   - Typing it as something wider doesn't change it: it is the same value.
//   - Writing a field makes a copy, of the type the writer has for the value
//     (pathWriter, DynamicScope.writtenAs). That is the type the new field was
//     checked for, and one the value already was, so the other fields fit it.
//     The value copied from is left as it was.
//
// A list or map says the same of what it holds (see recordedElemType), and an
// anonymous record built in a generic body has its fields' types for the call
// that built it, in the same field.
//
// Every value is of its static type, and the static type of a value being
// built or written is the checker's, for the type arguments of the call
// running (see runtime_types.go): so a value is always of the instance it says
// it is. One made by a host, which says none, or whose arguments a view of its
// receiver left unknown (receiverUnknown), matches no pattern that has to ask.

// madeAs returns the type the object was made as, or nil where it is of a
// generic type and that isn't known.
func (m *Object) madeAs() *Type {
	if m.inst != nil {
		return m.inst
	}
	mod, ok := m.Mod.(*Type)
	if !ok || mod == nil || mod.IsGeneric() {
		return nil
	}
	return mod
}

// instanceBuilt returns the instance of its generic type that c, called as its
// view says, builds, or nil when no call has settled on one: the variables
// left are then the signature's, not of a value of any type.
func (c *ConstructorFunction) instanceBuilt(built *Type) *Type {
	if c.view == nil || c.view.sig != nil && len(built.FreeTypeVar()) > 0 {
		return nil
	}
	return built
}

// instanceKnown reports whether t, the type a value was made as, says what the
// value is. The variables of a call that nothing decided (`Box(null)`'s) are
// flexible, and stand for any type: so may the value be used. One a generic
// body has left is a type nobody said.
func instanceKnown(t hm.Type) bool {
	if t == nil {
		return false
	}
	for tv := range t.FreeTypeVar() {
		if tv.IsRigid() || hm.Type(tv) == receiverUnknown {
			return false
		}
	}
	return true
}

// instanceFits reports whether every value made as have, which instanceKnown
// knows, is a want.
func instanceFits(have, want hm.Type) bool {
	if typeFits(have, want) {
		return true
	}
	// A pattern in a generic body may name a type its caller left open. No
	// value is known to be of that, but one that is of any type.
	if skolem, _ := skolemSubs(want); len(skolem) > 0 {
		want = want.Apply(skolem).(hm.Type)
	}
	return hm.IsSubtypeOf(have, want)
}

// madeAsInstance reports whether val is of the instance of a generic type
// pattern is, by the type it was made as (see matchMode.byInstance).
func madeAsInstance(val Value, pattern *Type) bool {
	mod := valueModule(val)
	if obj, ok := val.(*Object); ok {
		mod = obj.madeAs()
	}
	if mod == nil || mod.Canonical != nil || !instanceKnown(mod) {
		return false
	}
	return instanceFits(hm.NonNullType{Type: mod}, hm.NonNullType{Type: pattern})
}

// writtenInstance is what an object made as was becomes when a field is
// written through as, the static type the writer has for it: that type. A
// type that isn't generic, or a record, whose fields' types are exactly its
// type's, stays what it is.
func writtenInstance(was, as *Type) *Type {
	if as == nil || as.origin == nil {
		return was
	}
	return as
}

// writtenAs returns what `self`, made as was, becomes when the method running
// writes a field. One that doesn't say stays that way: called through an
// interface, the method has only what that shows of the type arguments, which
// needn't be the value's (see widensTo).
func (d *DynamicScope) writtenAs(was *Type) *Type {
	if was == nil || d == nil || d.selfType == nil {
		return was
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.writes == nil {
		as := d.selfType
		args := make([]hm.Type, len(as.typeArgs))
		for i, arg := range as.typeArgs {
			args[i] = runtimeTypeIn(d.typeArgs, arg)
			if args[i] == receiverUnknown {
				// An interface that says nothing of it takes none either.
				args[i] = was.typeArgs[i]
			}
		}
		if slices.EqualFunc(was.typeArgs, args, identical) {
			d.writes = was
		} else {
			d.writes = as.origin.Instantiate(args)
		}
	}
	return d.writes
}

// forkWithField is forkWithField for a write to `self`, held in d.
func (d *DynamicScope) forkWithField(obj *Object, name string, value Value) *Object {
	next := forkWithField(obj, name, value)
	next.inst = d.writtenAs(obj.inst)
	return next
}

// selfCell returns the cell scope reads `self` from (see ValueScope.Self).
func selfCell(scope ValueScope) *DynamicScope {
	switch s := scope.(type) {
	case OverlayValueScope:
		if cell := selfCell(s.primary); cell != nil {
			return cell
		}
		return selfCell(s.lexical)
	case recordFieldScope:
		return selfCell(s.OverlayValueScope)
	case *ConstructorScope:
		return s.dynamicScope
	case *Object:
		for o := s; o != nil; o = o.Parent {
			if o.dynamicScope != nil && o.dynamicScope.get() != nil {
				return o.dynamicScope
			}
		}
	}
	return nil
}

// recordBuilt returns the type of the record a literal of type mod builds in
// the generic call ctx is in, or nil when that is mod.
func recordBuilt(ctx context.Context, mod *Type) *Type {
	if len(typeArgs(ctx)) == 0 || !isRecordModule(mod) || mod.Canonical != nil {
		return nil
	}
	if built, ok := runtimeType(ctx, mod).(*Type); ok && built != mod {
		return built
	}
	return nil
}
