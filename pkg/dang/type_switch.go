package dang

import (
	"context"
	"slices"

	"github.com/vito/dang/v2/pkg/hm"
)

// A case is a type switch: a type pattern's arm takes the values that
// inhabit the pattern's type, the non-null type it binds. This file holds
// the one "value inhabits type" rule and its static counterparts, which
// decide whether a pattern can match an operand at all (typesOverlap), and
// whether arms cover an operand or each other (typeFits).
//
//   - Named types (objects, interfaces, unions, scalars, enums) match by
//     identity: the value's own type is the pattern's, implements it, or is
//     one of its members (matchesType). An instance of a generic type fits
//     another as the type's variance says.
//   - Lists and maps match by the element type they recorded when they were
//     built, their static type there (see recordedElemType): `[Cat(),
//     Dog()]` holds Cat!s and Dog!s, so it matches `[Pet!]!`, not `[Cat!]!`,
//     and a `[Animal!]!` list matches `[Cat!]!` only if it was built as one,
//     whatever it holds. Where that type still has type variables (one a
//     host built, say), the elements decide. They also do where it fits but
//     for the arguments of a generic type (see recordedFits).
//   - Records match by their field set and the fields' types, the same way.
//   - An instance of a generic type matches by its origin where the operand's
//     type says which instance its values of that origin are, and otherwise
//     by the one the value was made as (see matchMode.byInstance).
//   - Null never matches: every pattern is non-null.
//
// Decoded data is matched by its shape instead (see decodedShapeMatches).

// holdsTypeVars reports whether t is unknown or still holds type variables,
// anonymous records' fields included, so that it can't say statically which
// types it fits.
func holdsTypeVars(t hm.Type) bool {
	switch t := t.(type) {
	case nil:
		return true
	case hm.TypeVariable:
		return true
	case hm.NonNullType:
		return holdsTypeVars(t.Type)
	case GraphQLListType:
		return holdsTypeVars(t.Type)
	case *hm.UnionType:
		return slices.ContainsFunc(t.Options, holdsTypeVars)
	case *Type:
		if elem, ok := collectionElem(t); ok {
			return holdsTypeVars(elem)
		}
		if !isRecordModule(t) {
			return false
		}
		for _, field := range t.AsRecord().Fields {
			ft, mono := field.Value.Type()
			if !mono || holdsTypeVars(ft) {
				return true
			}
		}
		return false
	}
	return len(t.FreeTypeVar()) > 0
}

// isRecordModule reports whether mod is an anonymous record type, like
// `{{name: String!}}`.
func isRecordModule(mod *Type) bool {
	mod = canonicalModule(mod)
	return mod.Named == "" && mod.Kind == ObjectKind
}

// holdsNarrowed reports whether t is, or may be, a value narrowed by inline
// fragments (`x.{{... on Cat {{ lives }}}}`): a projection of its type
// holding only the selected fields (see Type.Canonical), or a union of them.
func holdsNarrowed(t hm.Type) bool {
	if opts, ok := unionOptions(t); ok {
		return slices.ContainsFunc(opts, holdsNarrowed)
	}
	if elem, ok := listElementTarget(t); ok {
		return holdsNarrowed(elem)
	}
	if val, ok := MapElem(t); ok {
		return holdsNarrowed(val)
	}
	mod, ok := unwrapNonNull(t).(*Type)
	if !ok {
		return false
	}
	if mod.Canonical != nil {
		return true
	}
	if mod.Kind == UnionKind {
		for _, m := range mod.GetMembers() {
			if mm, ok := m.(*Type); ok && mm.Canonical != nil {
				return true
			}
		}
	}
	return false
}

// unionOptions returns the options of an inline union, made non-null when
// the union itself is.
func unionOptions(t hm.Type) ([]hm.Type, bool) {
	if nn, ok := t.(hm.NonNullType); ok {
		u, ok := nn.Type.(*hm.UnionType)
		if !ok {
			return nil, false
		}
		opts := make([]hm.Type, len(u.Options))
		for i, o := range u.Options {
			opts[i] = hm.NonNull(o)
		}
		return opts, true
	}
	u, ok := t.(*hm.UnionType)
	if !ok {
		return nil, false
	}
	return u.Options, true
}

// typeFits reports whether every value of type have is a value of type want,
// as far as the types say: false if either still holds type variables.
// Lists and maps are covariant; records need the same fields, each fitting.
func typeFits(have, want hm.Type) bool {
	if holdsTypeVars(have) || holdsTypeVars(want) {
		return false
	}
	return fits(have, want, false)
}

// typeFitsByOrigin is typeFits with instances of a generic type compared by
// their origin, whatever their arguments: for matching by origin, where the
// arguments are known not to matter (see recordedFits).
func typeFitsByOrigin(have, want hm.Type) bool {
	if holdsTypeVars(have) || holdsTypeVars(want) {
		return false
	}
	return fits(have, want, true)
}

// fits is typeFits past its check for type variables. byOrigin compares
// instances of generic types by their origin alone (see typeFitsByOrigin).
func fits(have, want hm.Type, byOrigin bool) bool {
	if opts, ok := unionOptions(have); ok {
		for _, o := range opts {
			if !fits(o, want, byOrigin) {
				return false
			}
		}
		return len(opts) > 0
	}
	if opts, ok := unionOptions(want); ok {
		return slices.ContainsFunc(opts, func(o hm.Type) bool { return fits(have, o, byOrigin) })
	}
	_, haveNonNull := have.(hm.NonNullType)
	_, wantNonNull := want.(hm.NonNullType)
	if wantNonNull && !haveNonNull {
		return false
	}
	have, want = unwrapNonNull(have), unwrapNonNull(want)
	switch w := want.(type) {
	case GraphQLListType:
		h, ok := have.(GraphQLListType)
		return ok && fits(h.Type, w.Type, byOrigin)
	case *Type:
		if he, we, ok := collectionElems(have, w); ok {
			// A list or map records what it holds, so not by origin.
			return fits(he, we, byOrigin)
		}
		h, ok := have.(*Type)
		return ok && moduleFitsVia(h, w, byOrigin, map[*Type]bool{})
	}
	return have.Eq(want)
}

// moduleFits reports whether every value of the named type or record have is
// a value of want: the same type, a type implementing want or belonging to
// it (transitively), a union all of whose members fit, or a record with the
// same fields, each fitting.
func moduleFits(have, want *Type) bool {
	return moduleFitsVia(have, want, false, map[*Type]bool{})
}

// moduleFitsVia is moduleFits, skipping the types in progress: an object's
// supertypes include the unions it belongs to, whose members include it.
// byOrigin takes instances of one generic type for the same type.
func moduleFitsVia(have, want *Type, byOrigin bool, inProgress map[*Type]bool) bool {
	h, w := canonicalModule(have), canonicalModule(want)
	if h == w || byOrigin && h.Origin() == w.Origin() {
		return true
	}
	if h.origin != nil && (h.origin == w.origin || w.MemberLike(h) != nil) &&
		concreteHint(h) && concreteHint(w) && hm.IsSubtypeOf(h, w) {
		// By variance: every Cmd[At!] is a Cmd[Msg!] where Cmd is covariant,
		// and so a value of any union that has Cmd[Msg!] for a member.
		return true
	}
	if inProgress[h] {
		return false
	}
	inProgress[h] = true
	defer delete(inProgress, h)
	if isRecordModule(h) || isRecordModule(w) {
		return isRecordModule(h) && isRecordModule(w) &&
			recordFieldsMatch(h, w, func(a, b hm.Type) bool { return fits(a, b, byOrigin) })
	}
	for _, super := range h.Supertypes() {
		if sm, ok := super.(*Type); ok && moduleFitsVia(sm, w, byOrigin, inProgress) {
			return true
		}
	}
	if w.isStructural() && satisfies(have, w) {
		// An interface declared in Dang takes every type of its shape
		// (see structural.go). The shape is have's own: a projection
		// narrowed by inline fragments holds only the fields selected.
		return true
	}
	if h.Kind == UnionKind {
		members := h.GetMembers()
		for _, m := range members {
			mm, ok := m.(*Type)
			if !ok || !moduleFitsVia(mm, w, byOrigin, inProgress) {
				return false
			}
		}
		return len(members) > 0
	}
	return false
}

// recordFieldsMatch reports whether records a and b have the same fields,
// with each field's types related by rel.
func recordFieldsMatch(a, b *Type, rel func(a, b hm.Type) bool) bool {
	af, bf := a.AsRecord().Fields, b.AsRecord().Fields
	if len(af) != len(bf) {
		return false
	}
	for i := range af {
		if af[i].Key != bf[i].Key {
			return false
		}
		at, amono := af[i].Value.Type()
		bt, bmono := bf[i].Value.Type()
		if !amono || !bmono || !rel(at, bt) {
			return false
		}
	}
	return true
}

// unraisableMember returns an option or member of pattern, a rescue clause's
// pattern, that no error can inhabit: one that doesn't overlap Error. A
// rescue arm only ever binds a raised error, so a union pattern is rejected
// when any of its options or members couldn't be one. Nil means every one
// could.
func unraisableMember(pattern hm.Type) hm.Type {
	return unraisableMemberVia(pattern, map[*Type]bool{})
}

func unraisableMemberVia(pattern hm.Type, seen map[*Type]bool) hm.Type {
	if opts, ok := unionOptions(pattern); ok {
		for _, o := range opts {
			if bad := unraisableMemberVia(o, seen); bad != nil {
				return bad
			}
		}
		return nil
	}
	if mod, ok := unwrapNonNull(pattern).(*Type); ok {
		mod = canonicalModule(mod)
		if mod.Kind == UnionKind {
			if seen[mod] {
				return nil
			}
			seen[mod] = true
			for _, m := range mod.GetMembers() {
				if bad := unraisableMemberVia(hm.NonNullType{Type: unwrapNonNull(m)}, seen); bad != nil {
					return bad
				}
			}
			return nil
		}
	}
	if !typesOverlap(pattern, hm.NonNullType{Type: ErrorType}) {
		return pattern
	}
	return nil
}

// typesOverlap reports whether some non-null value inhabits both pattern
// and operand, so that an arm of that pattern can match. It is
// conservative: types it can't prove overlap, such as two unrelated
// interfaces or a type variable, don't.
func typesOverlap(pattern, operand hm.Type) bool {
	if opts, ok := unionOptions(operand); ok {
		return slices.ContainsFunc(opts, func(o hm.Type) bool { return typesOverlap(pattern, o) })
	}
	if opts, ok := unionOptions(pattern); ok {
		return slices.ContainsFunc(opts, func(p hm.Type) bool { return typesOverlap(p, operand) })
	}
	pattern, operand = unwrapNonNull(pattern), unwrapNonNull(operand)
	if holdsTypeVars(pattern) || holdsTypeVars(operand) {
		return false
	}
	switch o := operand.(type) {
	case *Type:
		if pe, oe, ok := collectionElems(pattern, o); ok {
			return typesOverlap(pe, oe)
		}
		p, ok := pattern.(*Type)
		return ok && modulesOverlap(p, o)
	}
	return pattern.Eq(operand)
}

// modulesOverlap reports whether some value inhabits both named types or
// records: one fits the other, they share a union member, or one is a union
// with a member inhabiting the other (e.g. implementing an interface).
func modulesOverlap(a, b *Type) bool {
	a, b = canonicalModule(a), canonicalModule(b)
	if moduleFits(a, b) || moduleFits(b, a) {
		return true
	}
	if isRecordModule(a) || isRecordModule(b) {
		return isRecordModule(a) && isRecordModule(b) &&
			recordFieldsMatch(a, b, typesOverlap)
	}
	for _, pair := range [][2]*Type{{a, b}, {b, a}} {
		union, other := pair[0], pair[1]
		if union.Kind != UnionKind {
			continue
		}
		for _, m := range union.GetMembers() {
			if mm, ok := m.(*Type); ok && modulesOverlap(mm, other) {
				return true
			}
		}
	}
	return false
}

// typeCoveredBy reports whether every non-null value of t matches one of
// the patterns: t, or each of its options, fits one of them, and a named
// union is covered when each of its members is. An interface is covered
// only by a pattern it fits, since its implementers are open.
func typeCoveredBy(t hm.Type, patterns []hm.Type) bool {
	if opts, ok := unionOptions(t); ok {
		for _, o := range opts {
			if _, nn := o.(hm.NonNullType); !nn {
				// A nullable option admits null, which no pattern matches.
				return false
			}
			if !typeCoveredBy(o, patterns) {
				return false
			}
		}
		return len(opts) > 0
	}
	inner := unwrapNonNull(t)
	nonNull := hm.NonNullType{Type: inner}
	for _, p := range patterns {
		if typeFits(nonNull, p) {
			return true
		}
	}
	if mod, ok := inner.(*Type); ok {
		mod = canonicalModule(mod)
		if mod.Kind == UnionKind {
			members := mod.GetMembers()
			for _, m := range members {
				mm, ok := m.(*Type)
				if !ok || !typeCoveredBy(mm, patterns) {
					return false
				}
			}
			return len(members) > 0
		}
	}
	return false
}

// matchMode says how valueInhabits judges values.
type matchMode struct {
	// byContents judges lists, maps and records by what they hold instead
	// of the types they recorded (see Case.Eval).
	byContents bool
	// idStrings lets an ID pattern take a plain string, as an ID from a
	// GraphQL result is at runtime: where the operand's type holds no
	// String a plain string could be instead (see idPatternTakesStrings).
	idStrings bool
	// byInstance has a value of a generic type match by the instance it was
	// made as (see instances.go), for a pattern that takes only some of those
	// the operand's type allows (see checkPatternArgsDetermined). A value
	// that doesn't say which matches none.
	byInstance bool
}

// valueInhabits reports whether val is a value of type t, by the rules at
// the top of this file.
func valueInhabits(val Value, t hm.Type, how matchMode) bool {
	if opts, ok := unionOptions(t); ok {
		return slices.ContainsFunc(opts, func(o hm.Type) bool { return valueInhabits(val, o, how) })
	}
	_, isNull := val.(NullValue)
	if nn, ok := t.(hm.NonNullType); ok {
		if isNull || val == nil {
			return false
		}
		t = nn.Type
	} else if isNull {
		return true
	}
	if elem, ok := elemOf(ListTypeModule, t); ok {
		list, ok := val.(ListValue)
		if !ok {
			return false
		}
		return recordedFits(list.ElemType, elem, how, func() bool {
			for _, e := range list.Elements {
				if !valueInhabits(e, elem, how) {
					return false
				}
			}
			return true
		})
	}
	if elem, ok := elemOf(MapTypeModule, t); ok {
		m, ok := val.(MapValue)
		if !ok {
			return false
		}
		return recordedFits(m.ValType, elem, how, func() bool {
			for _, k := range m.Keys {
				if !valueInhabits(m.Entries[k], elem, how) {
					return false
				}
			}
			return true
		})
	}
	switch want := t.(type) {
	case DecodedType:
		_, ok := val.(DeferredValue)
		return ok
	case *Type:
		if isRecordModule(want) {
			return recordInhabits(val, want, how)
		}
		if _, isString := val.(StringValue); isString && how.idStrings && canonicalModule(want) == IDType {
			return true
		}
		if how.byInstance && want.origin != nil {
			return madeAsInstance(val, want)
		}
		return matchesType(val, want)
	}
	return false
}

// recordedFits decides whether a list or map that recorded the element type
// recorded holds values of want: by that type, unless it still holds type
// variables (or the mode is byContents), where elementwise decides.
//
// A generic call records its inferred arguments, but a recorded type can
// still have unknowns inside generic instances (e.g. Box(null)). A type that
// fits but for such arguments leaves it to the elements, each matched by its
// origin like any value of a generic type. The checker answers for their
// arguments: it has a pattern match so only where the operand's type says
// what the arguments of its origin's values are, and by instance anywhere
// else (see checkPatternArgsDetermined). By instance, the recorded type
// decides, unknowns of a call nothing decided standing for any type, unless
// nothing says what it is: then the elements do, each by its own instance.
//
// That holds for a pattern naming a type variable of the generic body it is
// written in (`[Box[a]!]!`) as for one of concrete arguments: the operand's
// type must say its Boxes are Box[a]s, the body's own `a` (a nested
// declaration's `a` is another variable, and refused). A call that decides
// `a` has made the pattern concrete by now (see CaseClause.matches). One
// that leaves it open (`passed([])`, `passed([Box(null)])`) has not: want
// still holds a variable there, and no type a list recorded can be compared
// with a variable, so the origin and the elements decide there too. Taking
// such a list for no Box list at all sent it to `else`, or to whichever arm
// of an exhaustive case its contents happened to fit first.
func recordedFits(recorded, want hm.Type, how matchMode, elementwise func() bool) bool {
	if how.byContents || holdsTypeVars(recorded) {
		return elementwise()
	}
	if typeFits(recorded, want) {
		return true
	}
	if how.byInstance {
		if !instanceKnown(recorded) {
			return elementwise()
		}
		return instanceFits(recorded, want)
	}
	return typeFitsByOrigin(recorded, want) && elementwise()
}

// recordInhabits reports whether val is a record with the fields of want,
// each of a type that fits (or, where its type holds type variables or
// differs in a generic type's arguments, a value that inhabits) the
// pattern's field type: see recordedFits.
func recordInhabits(val Value, want *Type, how matchMode) bool {
	obj, ok := val.(*Object)
	if !ok {
		return false
	}
	mod := obj.madeAs()
	if mod == nil || !isRecordModule(mod) {
		return false
	}
	have, wantFields := canonicalModule(mod).AsRecord().Fields, want.AsRecord().Fields
	if len(have) != len(wantFields) {
		return false
	}
	for i, field := range have {
		if field.Key != wantFields[i].Key {
			return false
		}
		wt, mono := wantFields[i].Value.Type()
		if !mono {
			return false
		}
		ht, _ := field.Value.Type()
		if !recordedFits(ht, wt, how, func() bool {
			fv, found := obj.lookupValue(field.Key)
			return found && valueInhabits(fv, wt, how)
		}) {
			return false
		}
	}
	return true
}

// recordedElemType returns the element type a list or map built as a value
// of static type t records (see valueInhabits): the element type of t, a
// list or map type, or nil where t isn't known to be one.
func recordedElemType(t hm.Type) hm.Type {
	if t == nil {
		return nil
	}
	if elem, ok := listElementTarget(t); ok {
		return elem
	}
	if val, ok := MapElem(t); ok {
		return val
	}
	return nil
}

// joinRecordedTypes returns the element type to record for a list holding
// the elements of two lists that recorded a and b: the one the other fits,
// or else what both merge to. An empty side holds no elements, so only the
// other one's type counts. Where neither fits the other and they don't
// merge, or either holds type variables, the result is a type variable, so
// the elements decide.
func joinRecordedTypes(a hm.Type, aEmpty bool, b hm.Type, bEmpty bool) hm.Type {
	switch {
	case aEmpty && bEmpty:
		return a
	case aEmpty:
		return b
	case bEmpty:
		return a
	case holdsTypeVars(a) || holdsTypeVars(b):
		return unknownElemType
	case typeFits(a, b):
		return b
	case typeFits(b, a):
		return a
	}
	if merged, _, err := hm.MergeTypes(a, b); err == nil && !holdsTypeVars(merged) {
		return merged
	}
	return unknownElemType
}

// unknownElemType is the element type a list or map records when its
// elements' static type is unknown: a type variable, so they decide what it
// matches (see recordedFits).
var unknownElemType hm.Type = hm.TypeVariable('a')

// recordedValueType is what a single value added to a list or map at
// runtime contributes to its recorded element type: the type it was made as,
// or nothing known for null, or for a value that doesn't say.
func recordedValueType(v Value) hm.Type {
	if _, isNull := v.(NullValue); isNull || v == nil {
		return unknownElemType
	}
	if obj, ok := v.(*Object); ok {
		made := obj.madeAs()
		if made == nil {
			return unknownElemType
		}
		return hm.NonNullType{Type: made}
	}
	return v.Type()
}

// recordedOr returns t, the static type a list or map records for its
// elements, or unknownElemType where it has none.
func recordedOr(t hm.Type) hm.Type {
	if t == nil {
		return unknownElemType
	}
	return t
}

// recordedRuntimeType is recordedOr for a list or map built where ctx is:
// its static element type with weak variables resolved and the type
// variables of the generic calls ctx is in replaced by what they stand for
// (see runtimeType). Variables left over make the elements decide.
func recordedRuntimeType(ctx context.Context, t hm.Type) hm.Type {
	return recordedOr(runtimeType(ctx, t))
}

// concatLists returns the list holding l's elements, then r's. It records
// the element type of static, the concatenation's static type, like a list
// literal does; where that isn't known (or holds type variables), a type both
// sides' recorded types fit.
func concatLists(l, r ListValue, static hm.Type) ListValue {
	combined := make([]Value, len(l.Elements)+len(r.Elements))
	copy(combined, l.Elements)
	copy(combined[len(l.Elements):], r.Elements)
	elem := recordedElemType(static)
	if holdsTypeVars(elem) {
		elem = joinRecordedTypes(l.ElemType, len(l.Elements) == 0, r.ElemType, len(r.Elements) == 0)
	}
	return ListValue{Elements: combined, ElemType: elem}
}
