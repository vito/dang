package dang

import (
	"context"
	"fmt"
	"strings"

	"github.com/vito/dang/v2/pkg/hm"
)

// Contextual enum values.
//
// A bare name where an enum is expected names that enum's value of the same
// name: with `paint(c: Color!)`, `paint(RED)` is `paint(Color.RED)`. The
// expected type comes from the sites a string literal is checked against an
// enum (checkLiterals): a call argument, a typed binding or field (default),
// a reassignment, a function's declared result (its body's tail and its
// `return`s), a list or map element of those, the other operand of a
// comparison, and a `case` value pattern against the operand.
//
// The site hands the expected type down (withExpectedEnums) to the bare
// names in the value that the enum has a value for, following groups,
// blocks' tails, `if`/`case` arms and list/map elements. Symbol.Infer then
// resolves one to the enum only when the name is not otherwise bound in its
// own scope, or is ambiguous there (two imports' unqualified names): an
// ordinary binding always wins. The resolution is recorded on the Symbol
// (enumValue), and evaluation produces exactly that value, never looking the
// name up, so the two can't disagree.

type expectedEnumsKey struct{}

// expectedEnums maps the bare names a site expects an enum for to that enum,
// layered over the enclosing sites'.
type expectedEnums struct {
	parent *expectedEnums
	syms   map[*Symbol]*Type
}

func (e *expectedEnums) lookup(s *Symbol) *Type {
	for ; e != nil; e = e.parent {
		if enum, ok := e.syms[s]; ok {
			return enum
		}
	}
	return nil
}

// withExpectedEnums returns ctx for inferring value where a want is
// expected: each bare name in value that want's enum (at that position)
// has a value for may resolve to it.
func withExpectedEnums(ctx context.Context, value Node, want hm.Type) context.Context {
	if value == nil || want == nil {
		return ctx
	}
	syms := map[*Symbol]*Type{}
	collectExpectedEnums(value, want, syms)
	if len(syms) == 0 {
		return ctx
	}
	parent, _ := ctx.Value(expectedEnumsKey{}).(*expectedEnums)
	return context.WithValue(ctx, expectedEnumsKey{}, &expectedEnums{parent: parent, syms: syms})
}

func collectExpectedEnums(value Node, want hm.Type, syms map[*Symbol]*Type) {
	want = hm.ResolveWeak(want)
	if nn, ok := want.(hm.NonNullType); ok {
		want = nn.Type
	}
	switch v := value.(type) {
	case *Grouped:
		collectExpectedEnums(v.Expr, want, syms)
	case *Coerce:
		collectExpectedEnums(v.Expr, want, syms)
	case *Block:
		if len(v.Forms) > 0 {
			collectExpectedEnums(v.Forms[len(v.Forms)-1], want, syms)
		}
	case *Conditional:
		collectExpectedEnums(v.Then, want, syms)
		if v.Else != nil {
			collectExpectedEnums(v.Else, want, syms)
		}
	case *Case:
		for _, clause := range v.Clauses {
			if clause.Expr != nil {
				collectExpectedEnums(clause.Expr, want, syms)
			}
		}
	case *List:
		if lt, ok := want.(ListType); ok {
			for _, el := range v.Elements {
				collectExpectedEnums(el, lt.Type, syms)
			}
		}
	case *MapLiteral:
		if mt, ok := want.(MapType); ok {
			for _, entry := range v.Entries {
				collectExpectedEnums(entry.Value, mt.Type, syms)
			}
		}
	case *Symbol:
		if enum := expectedEnum(want); enum != nil && isUnqualifiedEnumValue(v.Name) {
			syms[v] = enum
		}
	}
}

// expectedEnum returns the enum t is (nullable or not), or nil.
func expectedEnum(t hm.Type) *Type {
	t = hm.ResolveWeak(t)
	if nn, ok := t.(hm.NonNullType); ok {
		t = nn.Type
	}
	if enum, ok := t.(*Type); ok && enum.Kind == EnumKind && !enum.IsMeta() {
		return enum
	}
	return nil
}

// contextualEnum returns the enum the bare name s resolves to in env: the
// one its site expects, when s is not otherwise bound there or is
// ambiguous. A name bound nowhere that the enum has no value for is an
// error saying which values it has.
func contextualEnum(ctx context.Context, env hm.Env, s *Symbol) (*Type, error) {
	expected, _ := ctx.Value(expectedEnumsKey{}).(*expectedEnums)
	enum := expected.lookup(s)
	if enum == nil || boundUnambiguously(env, s.Name) {
		return nil, nil
	}
	if !enumHasValue(enum, s.Name) {
		if _, found := env.SchemeOf(s.Name); found {
			// Ambiguous: reported as such.
			return nil, nil
		}
		return nil, fmt.Errorf("%w; %s has no value %s: expected one of %s",
			&nameNotFoundError{Name: s.Name}, enum, s.Name, strings.Join(enumValueNames(enum), ", "))
	}
	return enum, nil
}

// boundUnambiguously reports whether name has a binding in env that a bare
// reference resolves to: one, not two imports' unqualified names.
func boundUnambiguously(env hm.Env, name string) bool {
	if ts, ok := env.(TypeScope); ok {
		if len(ts.CheckValueConflict(name)) > 0 || len(ts.CheckTypeConflict(name)) > 0 {
			return false
		}
	}
	_, found := env.SchemeOf(name)
	return found
}

// inferComparisonOperands infers a comparison's operands, each with the
// other's type expected of it, so a bare enum value compares with a value
// of its enum on either side: a bare name that is not otherwise bound is
// inferred after the other operand.
func inferComparisonOperands(ctx context.Context, env hm.Env, fresh hm.Fresher, left, right Node) (hm.Type, hm.Type, error) {
	if unboundSymbol(env, left) && !unboundSymbol(env, right) {
		rt, err := right.Infer(ctx, env, fresh)
		if err != nil {
			return nil, nil, err
		}
		lt, err := left.Infer(withExpectedEnums(ctx, left, rt), env, fresh)
		if err != nil {
			return nil, nil, err
		}
		return lt, rt, nil
	}
	lt, err := left.Infer(ctx, env, fresh)
	if err != nil {
		return nil, nil, err
	}
	rt, err := right.Infer(withExpectedEnums(ctx, right, lt), env, fresh)
	if err != nil {
		return nil, nil, err
	}
	return lt, rt, nil
}

// unboundSymbol reports whether n is a bare name with no unambiguous binding
// in env, which only an expected enum can resolve.
func unboundSymbol(env hm.Env, n Node) bool {
	s, ok := unwrapGrouped(n).(*Symbol)
	return ok && !boundUnambiguously(env, s.Name)
}

// enumValueHint adds to err, a value not fitting want, the enum value a bare
// name was probably meant to be: a binding of the name won over the value of
// the enum expected there.
func enumValueHint(err error, value Node, want hm.Type) error {
	s, ok := unwrapGrouped(value).(*Symbol)
	if !ok || s.enumValue != nil {
		return err
	}
	enum := expectedEnum(want)
	if enum == nil || !isUnqualifiedEnumValue(s.Name) || !enumHasValue(enum, s.Name) {
		return err
	}
	return fmt.Errorf("%w; did you mean %s.%s?", err, enum, s.Name)
}
