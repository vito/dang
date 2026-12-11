package dang

import (
	"slices"
	"strings"

	"github.com/vito/dang/v2/pkg/hm"
)

// Anonymous record types, `{{b: Int!}}`.
//
// A record type is a *Type with no name (see Type.record) whose bindings
// are its fields. Unlike a named type's members, which belong to the type's
// declaration, a record's field types are the record type: `{{b: a!}}` in a
// generic signature holds the signature's `a`. So they take part wherever a
// type's variables do:
//
//   - FreeTypeVar reports the fields' variables, so a call instantiates
//     them with the rest of the callee's signature (instantiateCallee), the
//     body sees them rigid (skolemSubs), and a binding makes them weak;
//   - Apply substitutes into the fields, giving a new record type when that
//     changes any (and the same one otherwise);
//   - unification pairs two records of the same field names field by field
//     (hm.Applied), each pair the same type: a record's field types must
//     match exactly, as a generic type's arguments must.
//
// Without that, a variable in a record's field was never bound: `g(x: a!,
// y: {{b: a!}}!): a!` took a `{{b: a!}}` built for a String! along with an
// Int!, and returned the String! as an Int!.

// newRecordType returns an anonymous record type with no fields yet.
func newRecordType() *Type {
	return &Type{Kind: ObjectKind, record: true}
}

// recordShape is what two anonymous records must share to be the same type
// for some field types: their field names. It is the records' type
// constructor (see hm.Applied), with the field types as its arguments.
type recordShape string

// recordConstructor returns the record's shape and its field types, in the
// order of the field names: the same order for every record of the shape.
func (t *Type) recordConstructor() (any, []hm.Type) {
	names := make([]string, 0, len(t.vars))
	for name := range t.vars {
		names = append(names, name)
	}
	slices.Sort(names)
	var fields []hm.Type
	if len(names) > 0 {
		fields = make([]hm.Type, len(names))
	}
	for i, name := range names {
		fields[i], _ = t.vars[name].Type()
	}
	return recordShape(strings.Join(names, "\x00")), fields
}

// recordOf returns the record of t's fields with types for their types,
// given in the order recordConstructor lists them.
func (t *Type) recordOf(types []hm.Type) *Type {
	names := make([]string, 0, len(t.vars))
	for name := range t.vars {
		names = append(names, name)
	}
	slices.Sort(names)
	vars := make(map[string]*hm.Scheme, len(names))
	for i, name := range names {
		vars[name] = t.vars[name]
		if i < len(types) {
			vars[name] = hm.NewScheme(t.vars[name].TypeVars(), types[i])
		}
	}
	return t.withFields(vars)
}

// withFields returns a copy of the record t whose fields are typed by
// vars: the same fields, in the same order, as public and as documented.
func (t *Type) withFields(vars map[string]*hm.Scheme) *Type {
	cp := *t
	cp.vars = vars
	cp.varOrder = slices.Clone(t.varOrder)
	return &cp
}

// openNullableVar reports whether t, the type of an expected record's
// field, is the nullable form of a variable still to be learned: a generic
// call's `a` that stands for nullable types only, or a held record's field
// a null left unknown. A value of T fits it as a T without its `!` (see
// nullableFieldType).
func openNullableVar(t hm.Type) bool {
	v, ok := hm.ResolveWeak(t).(hm.NullableTypeVariable)
	return ok && !v.IsRigid()
}

// nullableFieldType is the type a record literal's field of type have takes
// where the expected record's field is an open nullable variable, hint: the
// nullable form of have, as `c: 1 :: Int` would be, when have fits hint.
// Field types must otherwise match exactly, and no Int! is an a?.
func nullableFieldType(have, hint hm.Type) (hm.Type, bool) {
	if _, err := hm.AssignableUncommitted(have, hint); err != nil || assignableDecoded(have, hint) {
		return nil, false
	}
	if nn, ok := have.(hm.NonNullType); ok {
		if tv, ok := nn.Type.(hm.TypeVariable); ok {
			// b! is b's non-null form: its nullable form is b?, as `x ::
			// b` makes it, not the bare b, which may be non-null.
			return hm.NullableTypeVariable{TypeVariable: tv}, true
		}
	}
	return hm.Nullable(have), true
}

// nullableRecordHint is the type s, a record literal's field whose value
// is of type have, takes where its expected type is an open nullable
// variable (see nullableFieldType).
func (s *FieldDecl) nullableRecordHint(have hm.Type) (hm.Type, bool) {
	if s.recordHint == nil || !openNullableVar(s.recordHint) {
		return nil, false
	}
	return nullableFieldType(have, s.recordHint)
}

// fitsAsIs reports whether a record literal's field whose value is of type
// have may take hint, an expected field type with unknowns, as its type:
// when have is a hint already, binding nothing, as `x` of type a! is an a
// where the default `{{v: x}}` of `r: {{v: a}}!` is checked. Then the field
// is what `v: x :: a` would make it; anything that binds a variable is left
// to unification, which checks it against the rest of the record.
func fitsAsIs(have, hint hm.Type) bool {
	if assignableDecoded(have, hint) {
		return false
	}
	subs, err := hm.AssignableUncommitted(have, hint)
	return err == nil && len(subs) == 0
}

// recordValuesComparable reports whether values of the anonymous records a
// and b, the types two record values recorded where they were built, may be
// equal: they have the same fields, and each field's types are the same
// type. A field whose recorded type still holds a variable (a record built
// in a generic body records its `a`; a `{{c: null}}` its null's unknown)
// says nothing of what its values are, so the values decide for it, as
// they do for a function field, which is behavior rather than data.
func recordValuesComparable(a, b *Type) bool {
	af, bf := a.AsRecord().Fields, b.AsRecord().Fields
	if len(af) != len(bf) {
		return false
	}
	for i := range af {
		if af[i].Key != bf[i].Key {
			return false
		}
		at, _ := af[i].Value.Type()
		bt, _ := bf[i].Value.Type()
		at, bt = hm.ResolveWeak(at), hm.ResolveWeak(bt)
		if isMethodType(at) || isMethodType(bt) ||
			len(at.FreeTypeVar()) > 0 || len(bt.FreeTypeVar()) > 0 {
			continue
		}
		if !at.Eq(bt) || !bt.Eq(at) {
			return false
		}
	}
	return true
}

// isRecordFrame reports whether bindings in env are a record literal's
// fields.
func isRecordFrame(env hm.Env) bool {
	frame, ok := envFrame(env).(*Type)
	return ok && frame.record
}

// identical reports whether a and b are the very same type value, as
// hm.ResolveWeak returns a type that has nothing to resolve.
func identical(a, b hm.Type) (same bool) {
	defer func() {
		if recover() != nil {
			same = false
		}
	}()
	return a == b
}

// sameTypeFor reports whether have and want are the same type for some
// types of their unknowns, as two records' fields of one name must be to
// unify: each fits the other. It is a question: it binds nothing.
func sameTypeFor(have, want hm.Type) bool {
	subs, err := hm.AssignableUncommitted(have, want)
	if err != nil {
		return false
	}
	_, err = hm.AssignableUncommitted(want.Apply(subs).(hm.Type), have.Apply(subs).(hm.Type))
	return err == nil
}

// recordApply substitutes into the record's field types. It returns t
// itself when that changes nothing, so a record with nothing to substitute
// keeps its identity. Bound weak variables are resolved, as hm.ResolveWeak
// asks with an empty substitution: they are Eq to what they are bound to,
// but a pattern check reads the binding.
func (t *Type) recordApply(subs hm.Subs) *Type {
	var vars map[string]*hm.Scheme
	for name, scheme := range t.vars {
		before, _ := scheme.Type()
		weakBound := !identical(hm.ResolveWeak(before), before)
		if len(subs) == 0 && !weakBound {
			continue
		}
		applied := scheme.Apply(subs).(*hm.Scheme)
		after, _ := applied.Type()
		if !weakBound && before.Eq(after) && after.Eq(before) {
			continue
		}
		if vars == nil {
			vars = make(map[string]*hm.Scheme, len(t.vars))
			for n, s := range t.vars {
				vars[n] = s
			}
		}
		vars[name] = applied
	}
	if vars == nil {
		return t
	}
	return t.withFields(vars)
}
