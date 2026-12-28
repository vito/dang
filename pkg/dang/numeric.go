package dang

import (
	"context"
	"fmt"

	"github.com/vito/dang/v2/pkg/hm"
)

// numericKinds names the Numeric types: those the arithmetic operators
// (+ - * / %) take, sum adds up, and a type parameter bounded by Numeric
// stands for.
const numericKinds = "Numeric types are Int! and Float!"

// A Numeric parameter may be used for sum in the body, even if it only
// occurs nested inside another type in the signature. An empty sum needs
// a particular zero. Check after inference so later uses can determine it.
type numericCall struct {
	node   Node
	site   *callSite
	direct effTarget
}

// unresolvedNumeric checks the variables of the implementation after
// fitting it to a contract. A rigid Numeric belongs to the caller, whose
// own call site will be checked in turn.
func unresolvedNumeric(vars hm.TypeVarSet, subs hm.Subs) bool {
	for tv := range vars {
		if tv.IsRigid() || !tv.Has(numericConstraint.Constraint) {
			continue
		}
		for v := range tv.Apply(subs).(hm.Type).FreeTypeVar() {
			if !v.IsRigid() {
				return true
			}
		}
	}
	return false
}

// A declaration can prove that no choice of numeric zero is needed. The
// zero value marks a binding that was written and can't supply that proof.
type numericProof struct {
	body *Effect
	uses []*hm.FunctionType
	// sig is the declaration's signature, and own the body's variables
	// for the ones it writes.
	sig        *hm.FunctionType
	own        hm.Subs
	collection bool
}

// takesAnyElement reports whether n selects a method any list or map has, so
// one that does the same whichever numbers the receiver holds, or none.
func takesAnyElement(n Node) bool {
	sel, ok := unwrapGrouped(n).(*Select)
	return ok && sel.builtinMethodType != nil && !sel.builtinNumeric
}

// noteNumeric records a call that needs to know which Numeric type it is of,
// in the functions around it, and for checkNumericCalls where nothing has
// settled on one yet.
//
// What a call returns is made for its checked type (see Args.result), so this
// is only about there being one: `[].sum` alone is 0 or 0.0. Every call of a
// function with a Numeric variable counts, whatever its body does, but for
// the ones numericProof answers for.
func (site *callSite) noteNumeric(ctx context.Context, env hm.Env, node, callee Node, declared hm.Type) {
	// A number passed through an unconstrained variable (e.g. print's)
	// doesn't make a choice necessary. Collection methods already have
	// the receiver substituted, so only one that asks for numbers itself
	// counts, not filter, map, etc. on a receiver that holds them.
	if ref, ok := unwrapGrouped(callee).(*FunctionRef); ok {
		callee = ref.Expr
	}
	// A helper instantiated entirely at concrete types (e.g. sum on
	// Int fees) makes no demand on the enclosing function's parameters.
	if takesAnyElement(callee) || len(site.checked.FreeTypeVar()) == 0 {
		return
	}
	for tv := range declared.FreeTypeVar() {
		if !tv.Has(numericConstraint.Constraint) {
			continue
		}
		// A nested function or block may use an enclosing parameter.
		for fr := effFrameFrom(ctx); fr != nil; fr = fr.parent {
			fr.numericUses = append(fr.numericUses, site.checked)
		}
		if solver, ok := ctx.Value(effSolverKey{}).(*effectSolver); ok && unresolvedNumeric(site.checked.FreeTypeVar(), nil) {
			call := numericCall{node: node, site: site}
			if sym, ok := unwrapGrouped(callee).(*Symbol); ok {
				call.direct = effTarget{resolveBinding(env, sym.Name), sym.Name}
			}
			solver.numeric = append(solver.numeric, call)
		}
		return
	}
}

// independent proves that the particular unresolved variable is not
// needed, not that the body contains no arithmetic. A call on concrete
// fees, for example, doesn't use the type of a separate empty list.
//
// The call's signature is the declaration's with types for its variables,
// so which of them the unknown is part of is read off the two.
func (p numericProof) independent(ft *hm.FunctionType, unknown hm.TypeVariable) bool {
	if p.collection {
		return true
	}
	if p.body == nil || p.body != effectOf(ft) || ft.ReturnType().FreeTypeVar().Contains(unknown) {
		return false
	}
	found, unused := false, true
	hm.MatchInstance(p.sig, ft, func(tv hm.TypeVariable, arg hm.Type) {
		if !arg.FreeTypeVar().Contains(unknown) {
			return
		}
		found = true
		bodyVar, ok := p.own[tv].(hm.TypeVariable)
		if !ok {
			unused = false
			return
		}
		for _, use := range p.uses {
			if use.FreeTypeVar().Contains(bodyVar) {
				unused = false
			}
		}
	})
	return found && unused
}

func (s *effectSolver) checkNumericCalls(errs *effErrors) {
	// Report the call introducing the unknown, not every use of it.
	seen := hm.NewTypeVarSet()
	for _, c := range s.numeric {
		// Trust a body only when calling that very declaration. A merged
		// function type can carry the effect of just one alternative.
		ft := c.site.checked
		proof := s.numberIndependent[c.direct]
		for tv := range ft.FreeTypeVar() {
			if !tv.IsRigid() && tv.Has(numericConstraint.Constraint) && !seen.Contains(tv) && !proof.independent(ft, tv) {
				seen.Add(tv)
				errs.add(c.node, "cannot infer whether this call needs Int or Float; give the result or an argument a concrete numeric type")
			}
		}
	}
}

// whyNotNumeric is Numeric's predicate (see BuiltinConstraint.Why): it
// explains why values of type t aren't numbers, or returns "" when they are,
// or might: a type not yet known (a flexible type variable) passes, and is
// appended to needs. what names the value in the explanation.
func whyNotNumeric(c *BuiltinConstraint, t hm.Type, what string, needs *[]hm.Need) string {
	inner, nonNull := stripNonNull(t)
	switch tv := inner.(type) {
	case hm.TypeVariable:
		return notNumericVar(c, tv, nonNull, what, needs)
	case hm.NullableTypeVariable:
		if nonNull {
			return notNumericVar(c, tv.TypeVariable, true, what, needs)
		}
		if tv.IsRigid() && !tv.Has(c.Constraint) {
			return notNumericVar(c, tv.TypeVariable, true, what, needs)
		}
		if tv.IsRigid() {
			// A generic body's bare a, for a variable that stands for
			// nullable types only, or a possibly-null a.
			return fmt.Sprintf("%s may be null; supply a default with ??, assert it with !, or declare a parameter %s! for the generic type's non-null values", what, writtenName(tv.TypeVariable))
		}
		return fmt.Sprintf("%s may be null; supply a default with ??", what)
	}
	if _, decoded := inner.(DecodedType); decoded {
		return fmt.Sprintf("%s is decoded data; give it a type first, e.g. `(JSON.decode(...) :: T)`", what)
	}
	if union, ok := inner.(*hm.UnionType); ok && !knownNullable(union) {
		// `if (c) { 1 } else { 2.5 }`: each member is a number, but a
		// bounded variable stands for one type.
		return fmt.Sprintf("%s mixes types; return one type from every branch", what)
	}
	if isNumeric(inner) {
		if !nonNull {
			return fmt.Sprintf("%s may be null; supply a default with ??", what)
		}
		return ""
	}
	if what != "it" {
		what = fmt.Sprintf("%s (%s)", what, t)
	}
	return fmt.Sprintf("%s is not a number; %s", what, numericKinds)
}

// notNumericVar is whyNotNumeric for a type variable tv, written non-null
// (`a!`) or not. A flexible variable may still come to stand for a number,
// so it passes, as one of the needs. A rigid one stands for whatever its
// declaration says: a number if it is bounded by Numeric, and then possibly
// null unless written `a!`.
func notNumericVar(c *BuiltinConstraint, tv hm.TypeVariable, nonNull bool, what string, needs *[]hm.Need) string {
	if !tv.IsRigid() {
		if needs != nil {
			*needs = append(*needs, hm.Need{Var: tv, NonNull: nonNull})
		}
		return ""
	}
	name, written := tv.Unbounded(), writtenName(tv)
	if !tv.Has(c.Constraint) {
		return fmt.Sprintf("%s is of the generic type %s, which isn't known to be a number; %s", what, name, declareIt(tv, !nonNull, c.Constraint))
	}
	if !nonNull {
		return fmt.Sprintf("%s is of the generic type %s, which may be null; write %s! for its non-null values", what, name, written)
	}
	return ""
}

// numericVar returns the rigid type variable t is, nullable or not, when its
// declaration bounds it by Numeric (`[a: Numeric]`).
func numericVar(t hm.Type) (hm.TypeVariable, bool) {
	inner, _ := stripNonNull(t)
	var tv hm.TypeVariable
	switch v := inner.(type) {
	case hm.TypeVariable:
		tv = v
	case hm.NullableTypeVariable:
		tv = v.TypeVariable
	default:
		return 0, false
	}
	return tv, tv.IsRigid() && tv.Has(numericConstraint.Constraint)
}

// numbersMix reports whether two operand types (non-null stripped) are both
// numbers, which mix in comparisons as in arithmetic: Int and Float, or a
// Numeric-bounded variable with either (`x < 0` for `[a: Ordered &
// Numeric]`) or with itself.
func numbersMix(l, r hm.Type) bool {
	lv, lok := numericVar(l)
	rv, rok := numericVar(r)
	switch {
	case lok && rok:
		return lv == rv
	case lok:
		return isNumeric(r)
	case rok:
		return isNumeric(l)
	}
	return isNumeric(l) && isNumeric(r)
}

// resolveNumericVars types an arithmetic operator with an operand of a type
// variable bounded by Numeric (`a!`, from `[a: Numeric]`), reporting whether
// either operand is one. Bound, a stands for Int! or Float!, so:
//
//   - a! op a! is a!;
//   - a! op Int! (either way round) is a!, as Int op Int is Int and Float op
//     Int is Float;
//   - a! op Float! is Float!, as either kind of number with a Float is;
//   - a! op b! is rejected: with a Int and b Float its type would be neither.
//
// Only the numeric meaning of + applies: a Numeric variable's values don't
// concatenate with strings or lists. A bounded a may be null, so its values
// are refused until written a!.
func (b *BinaryOperator) resolveNumericVars(env hm.Env, lt, rt hm.Type) (hm.Type, bool, error) {
	lv, lok := numericVar(lt)
	rv, rok := numericVar(rt)
	if !lok && !rok {
		return nil, false, nil
	}
	c := numericConstraint
	sides := []struct {
		node    Node
		t       hm.Type
		bounded bool
	}{{b.Left, lt, lok}, {b.Right, rt, rok}}
	for _, side := range sides {
		if !side.bounded {
			continue
		}
		if why := c.Why(c, side.t, "it", nil); why != "" {
			return nil, true, NewInferError(fmt.Errorf("operator %s is not defined for type %s: %s", b.OpName, side.t, why), side.node)
		}
	}
	if lok && rok {
		if lv != rv {
			return nil, true, fmt.Errorf("operator %s is not defined between types %s and %s: they may be different Numeric types (one Int, the other Float); use one type parameter for both", b.OpName, lt, rt)
		}
		return hm.NonNullType{Type: lv}, true, nil
	}
	numT, other, otherNode := hm.Type(hm.NonNullType{Type: lv}), rt, b.Right
	if rok {
		numT, other, otherNode = hm.NonNullType{Type: rv}, lt, b.Left
	}
	if _, ok := unconstrainedVar(other); ok {
		// Bounding it by Numeric too wouldn't help: two Numeric
		// parameters don't mix (see above).
		return nil, true, NewInferError(fmt.Errorf("operator %s is not defined between types %s and %s: %s is a Numeric type, and a type variable supports no operations; give it the same type (%s)", b.OpName, lt, rt, numT, numT), otherNode)
	}
	if knownNullable(other) {
		return nil, true, b.nullableOperandError(env, otherNode, other)
	}
	if hasFreeVar(other) {
		// Not known yet: it must be the same number type.
		if _, err := hm.Assignable(other, numT); err != nil {
			return nil, true, err
		}
		return numT, true, nil
	}
	switch ob, _ := stripNonNull(other); ob {
	case IntType:
		return numT, true, nil
	case FloatType:
		return hm.NonNullType{Type: FloatType}, true, nil
	}
	return nil, true, withUnionProvenance(
		fmt.Errorf("operator %s is not defined between types %s and %s: %s is a Numeric type, so only numbers go with it", b.OpName, lt, rt, numT), lt, rt)
}
