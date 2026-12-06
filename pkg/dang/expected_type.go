package dang

import (
	"context"

	"github.com/vito/dang/v2/pkg/hm"
)

// Expected types.
//
// Where a value is checked against a known type, the site hands that type
// down to the parts of the value it reaches (withExpectedType): through
// groups, coercions, blocks' tails, `??` fallbacks, `if`/`case` arms,
// list/map elements and the operands of a list concatenation (`+`). Sites:
// call and directive arguments, typed bindings and field (defaults),
// reassignments, a function's declared result (its body's
// tail and its `return`s) and a block argument's, and a `::` hint. The other
// operand of a comparison, a `case` value pattern against the operand and a
// `??` fallback only compare with the type (withComparedType), so there it
// decides only bare enum values.
//
// The expected type is a hint: what a value may be is decided as it always
// is, and the hint only picks among the choices inference would otherwise
// make without knowing where the value goes. Its consumers:
//
//   - a bare name may be a value of the enum expected (contextualEnum);
//   - a call pins the type parameters its result holds as a generic type's
//     arguments before its arguments are checked, so they are checked as
//     the result requires (FunCall.pinToExpected);
//   - a list literal whose elements have no common type may still be a list
//     of the element type expected (List.Infer).

type expectedTypesKey struct{}

// expectedTypes maps the nodes a site expects a type of to that type,
// layered over the enclosing sites'.
type expectedTypes struct {
	parent *expectedTypes
	types  map[Node]hm.Type

	// soft is set for a site that doesn't check the value against the
	// type, only compares or merges it with one of that type (see
	// withComparedType): its type is a hint for bare enum values only.
	soft bool
}

// lookup returns the type the innermost site requiring one of n expects,
// past sites that only compare n with a type.
func (e *expectedTypes) lookup(n Node) hm.Type {
	for ; e != nil; e = e.parent {
		if t, ok := e.types[n]; ok && !e.soft {
			return t
		}
	}
	return nil
}

// withExpectedType returns ctx for inferring value where a want is
// expected: value, and each part of it whose type is value's (a block's
// tail, an `if`'s arms, ...), or whose type follows from it (a list's
// elements), is expected to be of that type.
func withExpectedType(ctx context.Context, value Node, want hm.Type) context.Context {
	return withExpected(ctx, value, want, false)
}

// withComparedType is withExpectedType for a site that only compares value
// with a want (`==`, a `case` value pattern) or falls back to it (`??`)
// rather than requiring one: a bare name may still be want's enum value,
// but nothing else is decided by want, since a value of another type may
// do there as well.
func withComparedType(ctx context.Context, value Node, want hm.Type) context.Context {
	return withExpected(ctx, value, want, true)
}

func withExpected(ctx context.Context, value Node, want hm.Type, soft bool) context.Context {
	if value == nil || want == nil {
		return ctx
	}
	types := map[Node]hm.Type{}
	collectExpectedTypes(value, want, types)
	if len(types) == 0 {
		return ctx
	}
	parent, _ := ctx.Value(expectedTypesKey{}).(*expectedTypes)
	return context.WithValue(ctx, expectedTypesKey{}, &expectedTypes{parent: parent, types: types, soft: soft})
}

// expectedTypeOf returns the type expected of n where ctx infers it, or nil.
func expectedTypeOf(ctx context.Context, n Node) hm.Type {
	expected, _ := ctx.Value(expectedTypesKey{}).(*expectedTypes)
	return expected.lookup(n)
}

func collectExpectedTypes(value Node, want hm.Type, types map[Node]hm.Type) {
	want = hm.ResolveWeak(want)
	types[value] = want
	inner := want
	if nn, ok := inner.(hm.NonNullType); ok {
		inner = nn.Type
	}
	switch v := value.(type) {
	case *Grouped:
		collectExpectedTypes(v.Expr, want, types)
	case *Coerce:
		collectExpectedTypes(v.Expr, want, types)
	case *Block:
		if len(v.Forms) > 0 {
			collectExpectedTypes(v.Forms[len(v.Forms)-1], want, types)
		}
	case *Default:
		collectExpectedTypes(v.Right, want, types)
	case *Conditional:
		collectExpectedTypes(v.Then, want, types)
		if v.Else != nil {
			collectExpectedTypes(v.Else, want, types)
		}
	case *Case:
		for _, clause := range v.Clauses {
			if clause.Expr != nil {
				collectExpectedTypes(clause.Expr, want, types)
			}
		}
	case *Addition:
		// Concatenation: each operand is a list of the elements expected
		// (and non-null, as + requires).
		if lt, ok := inner.(ListType); ok {
			collectExpectedTypes(v.Left, hm.NonNullType{Type: lt}, types)
			collectExpectedTypes(v.Right, hm.NonNullType{Type: lt}, types)
		}
	case *List:
		if lt, ok := inner.(ListType); ok {
			for _, el := range v.Elements {
				collectExpectedTypes(el, lt.Type, types)
			}
		}
	case *MapLiteral:
		if mt, ok := inner.(MapType); ok {
			for _, entry := range v.Entries {
				collectExpectedTypes(entry.Value, mt.Type, types)
			}
		}
	}
}

// typeArgVars returns the type variables t holds as the arguments of a
// generic type, where t must have them exactly to be some other type: in
// `[Handler[m]!]!`, m, but in `a` or `[a]!`, nothing.
func typeArgVars(t hm.Type) hm.TypeVarSet {
	vars := hm.TypeVarSet{}
	var walk func(hm.Type, int)
	walk = func(t hm.Type, depth int) {
		if t == nil || depth > 64 {
			return
		}
		if a, ok := t.(hm.Applied); ok {
			if ctor, args := a.TypeConstructor(); ctor != nil {
				for _, arg := range args {
					for tv := range arg.FreeTypeVar() {
						vars[tv] = true
					}
				}
				return
			}
		}
		switch v := t.(type) {
		case hm.NonNullType:
			walk(v.Type, depth+1)
		case ListType:
			walk(v.Type, depth+1)
		case GraphQLListType:
			walk(v.Type, depth+1)
		case MapType:
			walk(v.Type, depth+1)
		}
	}
	walk(t, 0)
	return vars
}

// concreteHint reports whether t, an expected type, is known enough to
// decide by: it has no flexible type variables, which would be some other
// inference's unknowns. (Rigid ones are the enclosing generic function's
// own parameters, as known as any type.)
func concreteHint(t hm.Type) bool {
	if t == nil {
		return false
	}
	for tv := range t.FreeTypeVar() {
		if !tv.IsRigid() {
			return false
		}
	}
	return true
}
