package dang

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/vito/dang/v2/pkg/hm"
)

// OperatorType defines the category of binary operator
type OperatorType int

const (
	ArithmeticOp OperatorType = iota // Unifies types, returns unified type
	ComparisonOp                     // Validates types, returns Boolean
)

// BinaryOperatorEvaluator defines the evaluation function for specific operators
type BinaryOperatorEvaluator func(leftVal, rightVal Value) (Value, error)

// operandClass is the set of value categories an arithmetic operator accepts.
// It is the static shadow of what each EvalFunc supports at runtime, letting
// the type checker reject e.g. `"a" * "b"` at definition time rather than
// failing mid-evaluation.
type operandClass uint8

const (
	numericOperand operandClass = 1 << iota // Int and Float (which may mix)
	stringOperand                           // String, e.g. concatenation with +
	listOperand                             // [a], e.g. concatenation with +
	// constrainedOperand: the domain is the built-in constraint that
	// enables the operator (BuiltinConstraint.Operators), e.g. Ordered for
	// < > <= >=.
	constrainedOperand
)

func (c operandClass) has(x operandClass) bool { return c&x != 0 }

// BinaryOperator provides common functionality for binary operators
type BinaryOperator struct {
	InferredTypeHolder
	Left     Node
	Right    Node
	Loc      *SourceLocation
	OpType   OperatorType
	OpName   string
	Operands operandClass // accepted operand categories (arithmetic + ordering comparisons)
	EvalFunc BinaryOperatorEvaluator

	// Concatenation can give either operand's functions the result's
	// function type (see mergeHandoff).
	leftAs, rightAs *typeHandoff
}

// Common interface implementations
func (b *BinaryOperator) DeclaredSymbols() []string {
	return nil // Binary operators don't declare anything
}

func (b *BinaryOperator) ReferencedSymbols() []string {
	var symbols []string
	symbols = append(symbols, b.Left.ReferencedSymbols()...)
	symbols = append(symbols, b.Right.ReferencedSymbols()...)
	return symbols
}

func (b *BinaryOperator) Body() hm.Expression { return b }

func (b *BinaryOperator) GetSourceLocation() *SourceLocation { return b.Loc }

// unconstrainedVar reports whether t is a rigid (skolem) type variable
// (optionally wrapped in NonNull) — i.e. an author-written, universally
// quantified type parameter such as the `b` in `do(&yield: b): b`. Such a type
// must work for every possible type, so it supports no operations and operators
// that require a concrete type must reject it at definition time.
//
// A flexible inference variable (e.g. the element type of an empty list literal)
// is deliberately NOT rejected: unification is still free to resolve it.
func unconstrainedVar(t hm.Type) (hm.Type, bool) {
	if nn, ok := t.(hm.NonNullType); ok {
		t = nn.Type
	}
	switch tv := t.(type) {
	case hm.TypeVariable:
		return tv, tv.IsRigid()
	case hm.NullableTypeVariable:
		return tv, tv.IsRigid()
	default:
		return nil, false
	}
}

// Common type inference based on operator type
func (b *BinaryOperator) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	return b.infer(ctx, env, fresh, nil)
}

// infer infers the operator, where want is the type expected of it, if
// any (see Addition.Infer).
func (b *BinaryOperator) infer(ctx context.Context, env hm.Env, fresh hm.Fresher, want hm.Type) (hm.Type, error) {
	var lt, rt hm.Type
	t, err := b.inferOperands(ctx, env, fresh, want, &lt, &rt)
	if err != nil && lt != nil && rt != nil {
		// An operand that is a query, where its data was wanted.
		err = queryAsData(ctx, rt, queryAsData(ctx, lt, err))
	}
	return t, err
}

// inferOperands infers the operator, leaving its operands' types in lt and
// rt once both are inferred.
func (b *BinaryOperator) inferOperands(ctx context.Context, env hm.Env, fresh hm.Fresher, want hm.Type, ltOut, rtOut *hm.Type) (hm.Type, error) {
	return WithInferErrorHandling(b, func() (hm.Type, error) {
		var lt, rt hm.Type
		var err error
		if b.OpType == ComparisonOp {
			// Either side may be a bare value of the other's enum.
			lt, rt, err = inferComparisonOperands(ctx, env, fresh, b.Left, b.Right)
			if err != nil {
				return nil, err
			}
		} else {
			lt, err = b.Left.Infer(ctx, env, fresh)
			if err != nil {
				return nil, err
			}
			rt, err = b.Right.Infer(ctx, env, fresh)
			if err != nil {
				return nil, err
			}
		}
		*ltOut, *rtOut = lt, rt
		if b.OpName == "inequality" {
			if err := queryNullTest(ctx, b.Left, lt, b.Right, rt); err != nil {
				return nil, err
			}
		}

		b.leftAs, b.rightAs = nil, nil
		switch b.OpType {
		case ArithmeticOp:
			t, err := b.resolveOperands(env, lt, rt, want)
			if err != nil {
				// Lists that don't concatenate as they are may still both
				// be lists of the elements expected: `[Text(s)] + nodes`
				// where [Node[m]!]! is.
				if fit, ok := b.fitExpectedList(want, lt, rt); ok {
					t, err = fit, nil
				}
			}
			if err == nil {
				// A concatenated list records its element type from it.
				b.SetInferredType(t)
			}
			return t, err
		case ComparisonOp:
			// Ordering comparisons (< > <= >=) carry a domain, the Ordered
			// types, and must reject operands outside it (e.g. two
			// objects). Inequality (!=) carries no domain, but like == its
			// operands must be able to be equal (checkComparable).
			if b.Operands.has(constrainedOperand) {
				c, ok := constraintEnabling(b.OpName)
				if !ok {
					return nil, fmt.Errorf("operator %s: internal error: no constraint enables it", b.OpName)
				}
				if err := b.checkConstrainedOperands(env, c, lt, rt); err != nil {
					return nil, err
				}
			} else if b.Operands != 0 {
				if _, err := b.resolveOperands(env, lt, rt, nil); err != nil {
					return nil, err
				}
				// Compared, not kept: nothing is handed off.
				b.leftAs, b.rightAs = nil, nil
			} else if err := checkDecodedComparison(b.Left, lt, b.Right, rt); err != nil {
				return nil, err
			} else {
				left, right, err := checkComparable(b.Left, b.Right, lt, rt)
				if err != nil {
					return nil, err
				}
				b.Left, b.Right = left, right
				if err := opaqueComparison(ctx, b.Left, lt, b.Right, rt); err != nil {
					return nil, err
				}
			}
			return NonNullTypeNode{&NamedTypeNode{nil, "Boolean", b.Loc}}.Infer(ctx, env, fresh)
		default:
			return nil, fmt.Errorf("unknown operator type: %d", b.OpType)
		}
	})
}

// checkDecodedComparison rejects an equality comparison (== or !=) between
// codec-decoded data (DecodedType) and anything but other decoded data of the
// same shape or null. Equality is defined across all types, but decoded data
// is only materialized where it meets an expected type, so comparing it with
// a typed value compares the raw data and is always unequal — even to the
// very value it decodes to. Decoded data compares with decoded data as data.
func checkDecodedComparison(left Node, lt hm.Type, right Node, rt hm.Type) error {
	if decodedComparable(left, lt, right, rt) {
		return nil
	}
	for _, side := range []struct {
		node Node
		typ  hm.Type
	}{{left, lt}, {right, rt}} {
		if containsDecoded(side.typ) {
			return NewInferError(fmt.Errorf("cannot compare decoded data (%s) before giving it a type; cast it to the type it has first, e.g. `(data :: T)`", side.typ), side.node)
		}
	}
	return nil
}

// resolveOperands validates a binary operator's operands against its declared
// domain and returns the result type. Arithmetic callers use that type
// directly; ordering-comparison callers discard it and return Boolean. It
// rejects operands outside the domain (e.g. `"a" * "b"` or `"a" < "b"`) and
// allows Int and Float to mix, widening to Float when either side is Float —
// something the old "assign right to left" check rejected.
//
// want is the type expected of the result, if any. Lists whose element
// types differ join (see joinListTypes) only where no list type is
// expected: one that is decides instead (see fitExpectedList), so a
// mismatch is reported as the operands' rather than as a joined list that
// doesn't fit.
func (b *BinaryOperator) resolveOperands(env hm.Env, lt, rt, want hm.Type) (hm.Type, error) {
	join := func(l, r hm.Type) (hm.Type, bool) {
		if _, ok := listElem(want); ok && concreteHint(want) {
			return nil, false
		}
		return b.joinListTypes(l, r)
	}
	// A type variable bounded by Numeric supports the numeric operators.
	if b.Operands.has(numericOperand) {
		if t, ok, err := b.resolveNumericVars(env, lt, rt); ok {
			return t, err
		}
	}

	// An operator is not defined for an unconstrained generic type variable: a
	// universally-quantified type (e.g. the `b` in `do(&yield: b): b`) must work
	// for every possible type, so we cannot assume it is numeric/string/etc.
	// Reject at definition time rather than failing at the call site — without
	// typeclasses, a generic value can only be passed around, not operated on.
	if tv, ok := unconstrainedVar(lt); ok {
		return nil, b.unboundedOperandError(tv, rt)
	}
	if tv, ok := unconstrainedVar(rt); ok {
		return nil, b.unboundedOperandError(tv, lt)
	}

	// A null operand raises at runtime (operators don't propagate null the way
	// field access does), so a nullable operand is a type error.

	// If either side is still an open inference variable, we cannot domain-check
	// yet; fall back to plain unification and let later constraints decide.
	// (Rigid signature variables were already rejected above.) A side already
	// known to be nullable is still an error (`ys + []` with ys: [Int!]).
	if hasFreeVar(lt) || hasFreeVar(rt) {
		if knownNullable(lt) {
			return nil, b.nullableOperandError(env, b.Left, lt)
		}
		if knownNullable(rt) {
			return nil, b.nullableOperandError(env, b.Right, rt)
		}
		t, err := b.fitRight(lt, rt)
		if err != nil {
			// Two non-null lists may still join (see below).
			lb, lNonNull := stripNonNull(lt)
			rb, rNonNull := stripNonNull(rt)
			if b.Operands.has(listOperand) && lNonNull && rNonNull {
				if joined, ok := join(lb, rb); ok {
					return joined, nil
				}
			}
			return nil, err
		}
		return t, nil
	}

	lb, lNonNull := stripNonNull(lt)
	rb, rNonNull := stripNonNull(rt)

	numeric := b.Operands.has(numericOperand) && isNumeric(lb) && isNumeric(rb)
	str := b.Operands.has(stringOperand) && lb == StringType && rb == StringType
	list := b.Operands.has(listOperand) && isList(lb) && isList(rb)

	// Operand types outside the domain are reported as such below; only
	// in-domain operands get the more specific nullability error.
	if numeric || str || list {
		if !lNonNull {
			return nil, b.nullableOperandError(env, b.Left, lt)
		}
		if !rNonNull {
			return nil, b.nullableOperandError(env, b.Right, rt)
		}
	}

	switch {
	case numeric:
		result := IntType
		if lb == FloatType || rb == FloatType {
			result = FloatType
		}
		return hm.NonNullType{Type: result}, nil
	case str:
		return hm.NonNullType{Type: StringType}, nil
	case list:
		// Both sides are lists; unify their element types.
		t, err := b.fitRight(lt, rt)
		if err != nil {
			// Or join them, as a list literal joins its elements': lists
			// are immutable, so `[cat] + [dog]` is a fine [Animal!]!.
			if joined, ok := join(lb, rb); ok {
				return joined, nil
			}
			if le, ok := listElem(lb); ok {
				if re, ok := listElem(rb); ok {
					if hint := annotateListHint(le, re); hint != "" {
						return nil, fmt.Errorf("%w%s", err, hint)
					}
				}
			}
			return nil, err
		}
		return t, nil
	}

	if !lt.Eq(rt) {
		return nil, withUnionProvenance(
			fmt.Errorf("operator %s is not defined between types %s and %s", b.OpName, lt, rt), lt, rt)
	}
	return nil, withUnionProvenance(
		fmt.Errorf("operator %s is not defined for type %s", b.OpName, lt), lt)
}

// fitRight is the type of two operands that must be one type, the left
// one's: the right one's has to fit it. Where they are lists of functions
// and the right one's function type only fits the left one's (`[&twoCats] +
// [&pair]`), its functions are the left one's type from there on, which the
// evaluation hands them off as (rightAs), like a list literal's elements.
func (b *BinaryOperator) fitRight(lt, rt hm.Type) (hm.Type, error) {
	subs, err := hm.Assignable(rt, lt)
	if err != nil {
		return nil, err
	}
	t := lt.Apply(subs).(hm.Type)
	b.rightAs = mergeHandoff(applied(rt, subs), t)
	return t, nil
}

// fitExpectedList returns want, a list type expected of a list operator,
// as non-null, when both operand types lt and rt fit it, committing what
// fitting them binds.
func (b *BinaryOperator) fitExpectedList(want, lt, rt hm.Type) (hm.Type, bool) {
	if !b.Operands.has(listOperand) || !concreteHint(want) {
		return nil, false
	}
	inner, _ := stripNonNull(want)
	if _, ok := inner.(ListType); !ok {
		return nil, false
	}
	want = hm.NonNullType{Type: inner}
	all := hm.NewSubs()
	for _, t := range []hm.Type{lt, rt} {
		subs, err := hm.AssignableUncommitted(t, want)
		if err != nil {
			return nil, false
		}
		if all, err = all.Compose(subs); err != nil {
			return nil, false
		}
	}
	if err := hm.CommitWeak(all); err != nil {
		return nil, false
	}
	b.leftAs = mergeHandoff(applied(lt, all), want)
	b.rightAs = mergeHandoff(applied(rt, all), want)
	return want, true
}

// joinListTypes returns the non-null list of the least element type taking
// the elements of both lists l and r (see hm.MergeTypes).
func (b *BinaryOperator) joinListTypes(l, r hm.Type) (hm.Type, bool) {
	ll, ok := l.(ListType)
	if !ok {
		return nil, false
	}
	rl, ok := r.(ListType)
	if !ok {
		return nil, false
	}
	merged, subs, err := hm.MergeTypes(ll.Type, rl.Type)
	if err != nil {
		return nil, false
	}
	t := hm.NonNullType{Type: ListType{merged}}
	b.leftAs = mergeHandoff(applied(hm.NonNullType{Type: l}, subs), t)
	b.rightAs = mergeHandoff(applied(hm.NonNullType{Type: r}, subs), t)
	return t, true
}

// checkConstrainedOperands validates the operands of an operator whose
// domain is the constraint c that enables it (Ordered, for < > <= >=): two
// values of one type satisfying c (see BuiltinConstraint.Why), Int and Float
// mixing as in arithmetic. A generic type variable qualifies only if its
// declaration bounds it by c (`[a: Ordered]`), and only its non-null values
// (`a!`). An operand whose type is still unknown is bounded by c, which a
// weak variable keeps for good.
func (b *BinaryOperator) checkConstrainedOperands(env hm.Env, c *BuiltinConstraint, lt, rt hm.Type) error {
	sides := []struct {
		node Node
		t    hm.Type
	}{{b.Left, lt}, {b.Right, rt}}
	for _, side := range sides {
		if tv, ok := unconstrainedVar(side.t); ok {
			if v := varOfType(tv); !v.Has(c.Constraint) {
				return NewInferError(b.unboundedVarError(tv), side.node)
			}
		}
	}
	for _, side := range sides {
		if knownNullable(side.t) {
			return b.nullableOperandError(env, side.node, side.t)
		}
	}
	lb, _ := stripNonNull(lt)
	rb, _ := stripNonNull(rt)
	if !numbersMix(lb, rb) {
		subs, err := hm.Assignable(rt, lt)
		if err != nil {
			subs, err = hm.Assignable(lt, rt)
		}
		if err != nil {
			return withUnionProvenance(
				fmt.Errorf("operator %s is not defined between types %s and %s", b.OpName, lt, rt), lt, rt)
		}
		lt = lt.Apply(subs).(hm.Type)
		rt = rt.Apply(subs).(hm.Type)
	}
	// Both sides: one may be wider than the other (a union the other is
	// a member of), and each must satisfy c.
	for _, t := range []hm.Type{lt, rt} {
		subs, err := hm.Require(c.Constraint, t)
		if err == nil {
			err = hm.CommitWeak(subs)
		}
		if err != nil {
			var ce hm.ConstraintError
			if errors.As(err, &ce) {
				return withUnionProvenance(
					fmt.Errorf("operator %s is not defined for type %s: %s", b.OpName, t, ce.Why), t)
			}
			return err
		}
	}
	return nil
}

// unboundedOperandError is unboundedVarError for an arithmetic operand of
// type t beside one of type other. Numeric only gives + its numeric meaning,
// so beside a string or list (`"n=" + x`) declaring it wouldn't help, and
// isn't suggested.
func (b *BinaryOperator) unboundedOperandError(t, other hm.Type) error {
	if ob, _ := stripNonNull(other); ob == StringType || isList(ob) {
		return fmt.Errorf("operator %s is not defined for the generic type %s: a type variable supports no operations", b.OpName, t)
	}
	return b.unboundedVarError(t)
}

// unboundedVarError reports the operator used on a value of a type variable
// that isn't bounded to support it, saying which bound would, if any does.
func (b *BinaryOperator) unboundedVarError(t hm.Type) error {
	if c, ok := constraintEnabling(b.OpName); ok {
		tv := varOfType(t)
		name := writtenName(tv)
		why := "a type variable supports no operations"
		// Keep the bounds it has: `[a: Numeric & Ordered]`.
		bounds := c.Name
		if have := tv.Bounds(); len(have) > 0 {
			var names []string
			for _, h := range have {
				names = append(names, h.Name())
			}
			why = fmt.Sprintf("%s doesn't support it", strings.Join(names, " & "))
			bounds = strings.Join(names, " & ") + " & " + c.Name
		}
		return fmt.Errorf("operator %s is not defined for the generic type %s: %s; declare it `[%s: %s]` to use it", b.OpName, t, why, name, bounds)
	}
	return fmt.Errorf("operator %s is not defined for the generic type %s: a type variable supports no operations", b.OpName, t)
}

// varOfType returns the variable t is, nullable or not.
func varOfType(t hm.Type) hm.TypeVariable {
	if ntv, ok := t.(hm.NullableTypeVariable); ok {
		return ntv.TypeVariable
	}
	return t.(hm.TypeVariable)
}

// stripNonNull unwraps a NonNullType, reporting whether the wrapper was present.
func stripNonNull(t hm.Type) (hm.Type, bool) {
	if nn, ok := t.(hm.NonNullType); ok {
		return nn.Type, true
	}
	return t, false
}

// notBooleanError reports a non-Boolean! condition or logical operand. A
// nullable Boolean (e.g. `xs.isEmpty` on a nullable list) gets advice, since
// "must be Boolean!, got Boolean" alone reads as a contradiction.
func notBooleanError(what string, t hm.Type, operand Node) error {
	if mod, ok := t.(*Type); ok && mod == BooleanType {
		advice := "check it for null first, or supply a default with ??"
		if g, ok := operand.(*Grouped); ok {
			operand = g.Expr
		}
		if _, isSym := operand.(*Symbol); !isSym {
			// A check on a field or call result doesn't narrow it.
			advice = "supply a default with ?? (e.g. `?? false`), or check its receiver for null first"
		}
		return &notBooleanErr{msg: fmt.Sprintf("%s must be Boolean!, got %s, which may be null: %s", what, t, advice)}
	}
	// Decoded data needs a type, a type variable a bound and a function a
	// call, rather than a test; anything else is a value used for its
	// truthiness.
	inner := unwrapNonNull(t)
	_, decoded := inner.(DecodedType)
	_, function := inner.(*hm.FunctionType)
	return &notBooleanErr{
		msg:        fmt.Sprintf("%s must be Boolean!, got %s", what, t),
		truthiness: !decoded && !function && !isTypeVar(inner),
	}
}

// notBooleanErr is the error notBooleanError returns. truthiness marks a
// value of a type other than Boolean used as one: the truthiness pitfall.
type notBooleanErr struct {
	msg        string
	truthiness bool
}

func (e *notBooleanErr) Error() string { return e.msg }

// knownNullable reports whether t is certainly nullable: a nullable type
// variable or concrete type, or a union with such a member. A NonNull type,
// a flexible type variable (which may still resolve to one), and unions of
// those are not known to be nullable yet; nor is a function type, which is a
// computed member's storage, not a value that can be null.
func knownNullable(t hm.Type) bool {
	switch t := t.(type) {
	case hm.NonNullType, hm.TypeVariable, *hm.FunctionType:
		return false
	case *hm.UnionType:
		for _, option := range t.Options {
			if knownNullable(option) {
				return true
			}
		}
		return false
	default:
		return true
	}
}

// nullableOperandError reports a nullable operand, located at the operand
// itself. A null check only narrows a bare name holding a value, or a stored
// field of an immutable local (not a call, index, auto-called member or other
// field), so for anything else the advice is to bind it to a local first.
func (b *BinaryOperator) nullableOperandError(env hm.Env, operand Node, t hm.Type) error {
	advice := "supply a default with ??, assert it with !, or bind it to a local with let and check that for null"
	switch op := operand.(type) {
	case *Symbol:
		if _, narrowable := nonNullType(env, op.Name); narrowable {
			advice = "check it for null first, supply a default with ??, or assert it with !"
		}
	case *Select:
		if op.path != nil {
			// A stored field of an immutable local narrows (narrowPath).
			advice = "check it for null first, supply a default with ??, or assert it with !"
		} else if _, onSelf := op.Receiver.(*SelfKeyword); onSelf {
			advice += "; if it's a field with a default, declare it non-null (T! = default)"
		}
	}
	return NewInferError(fmt.Errorf("operator %s is not defined for nullable type %s: %s", b.OpName, t, advice), operand)
}

func isNumeric(t hm.Type) bool { return t == IntType || t == FloatType }

func isList(t hm.Type) bool {
	switch t.(type) {
	case ListType, GraphQLListType:
		return true
	default:
		return false
	}
}

func hasFreeVar(t hm.Type) bool { return len(t.FreeTypeVar()) > 0 }

// checkComparable rejects == and != between operands whose types can never
// hold equal values (`1 == "1"`, an enum against a non-literal String, two
// unrelated object types): such a comparison is always false (or always
// true), which is never what was meant. Operands may differ in nullability,
// be a subtype and its supertype, a union and one of its members, Int and
// Float (which compare numerically), or anything involving a type variable
// (`null`, generics).
//
// A string literal compared with a scalar or enum value converts to it, as
// it does at every other boundary (arguments, `case` patterns): the returned
// operands wrap it in that conversion, and a literal must name one of an
// enum's values, or be text a builtin scalar's Go-native hook accepts
// (checkLiterals). A computed string (a template with interpolations) is
// validated when it converts, raising if the target rejects it.
func checkComparable(left, right Node, lt, rt hm.Type) (Node, Node, error) {
	if typesComparable(lt, rt) {
		return left, right, nil
	}
	if target, ok := literalComparisonTarget(left, rt); ok {
		if err := checkLiterals(unwrapGrouped(left), target); err != nil {
			return nil, nil, err
		}
		return wrapCoerce(left, target, ""), right, nil
	}
	if target, ok := literalComparisonTarget(right, lt); ok {
		if err := checkLiterals(unwrapGrouped(right), target); err != nil {
			return nil, nil, err
		}
		return left, wrapCoerce(right, target, ""), nil
	}
	err := fmt.Sprintf("cannot compare %s with %s: they are unrelated types", lt, rt)
	if hint := comparisonHint(left, right, lt, rt); hint != "" {
		err += "; " + hint
	}
	return nil, nil, withUnionProvenance(fmt.Errorf("%s", err), lt, rt)
}

// literalComparisonTarget reports the type a string literal operand converts
// to when compared with a value of other's type: a string-backed scalar
// (custom, ID, JSON, ...) or an enum, non-null.
func literalComparisonTarget(operand Node, other hm.Type) (hm.Type, bool) {
	switch unwrapGrouped(operand).(type) {
	case *String, *Template:
	default:
		return nil, false
	}
	t, _ := stripNonNull(other)
	mod, ok := t.(*Type)
	if !ok || mod.IsMeta() {
		return nil, false
	}
	if mod.Kind == EnumKind || (mod.Kind == ScalarKind && !isPrimitiveScalar(mod)) {
		return hm.NonNullType{Type: mod}, true
	}
	return nil, false
}

func typesComparable(a, b hm.Type) bool {
	if hasFreeVar(a) || hasFreeVar(b) {
		return true
	}
	a, _ = stripNonNull(a)
	b, _ = stripNonNull(b)
	for _, pair := range [][2]hm.Type{{a, b}, {b, a}} {
		if union, ok := pair[0].(*hm.UnionType); ok {
			for _, option := range union.Options {
				if typesComparable(option, pair[1]) {
					return true
				}
			}
			return false
		}
	}
	if isNumeric(a) && isNumeric(b) {
		return true
	}
	switch at := a.(type) {
	case ListType:
		if bt, ok := b.(ListType); ok {
			return typesComparable(at.Type, bt.Type)
		}
	case MapType:
		if bt, ok := b.(MapType); ok {
			return typesComparable(at.Type, bt.Type)
		}
	case GraphQLListType:
		if bt, ok := b.(GraphQLListType); ok {
			return typesComparable(at.Type, bt.Type)
		}
	}
	// Two interfaces or unions may share an implementation or member.
	if am, ok := a.(*Type); ok && isAbstractType(am) {
		if bm, ok := b.(*Type); ok && isAbstractType(bm) {
			return true
		}
	}
	if _, err := hm.Assignable(a, b); err == nil {
		return true
	}
	if _, err := hm.Assignable(b, a); err == nil {
		return true
	}
	return false
}

func isAbstractType(t *Type) bool {
	return !t.IsMeta() && (t.Kind == InterfaceKind || t.Kind == UnionKind)
}

// comparisonHint suggests the typed form of a comparison between an enum or
// scalar and a non-literal String (a literal converts by itself; see
// checkComparable).
func comparisonHint(left, right Node, lt, rt hm.Type) string {
	for _, side := range []struct {
		typ      hm.Type
		other    Node
		otherTyp hm.Type
	}{{lt, right, rt}, {rt, left, lt}} {
		t, _ := stripNonNull(side.typ)
		mod, ok := t.(*Type)
		if !ok || mod.IsMeta() {
			continue
		}
		if ot, _ := stripNonNull(side.otherTyp); ot != StringType {
			continue
		}
		// Quote the operand as written: `(s :: Email!)`.
		cast := fmt.Sprintf("(%s :: %s!)", strings.TrimSpace(Format(side.other)), mod)
		switch {
		case mod.Kind == EnumKind:
			if names := enumValueNames(mod); len(names) > 0 {
				return fmt.Sprintf("compare with a %s value, like %s.%s, or cast the string: %s", mod, mod, names[0], cast)
			}
		case mod.Kind == ScalarKind && !isPrimitiveScalar(mod):
			return "cast the string to compare: " + cast
		}
	}
	return ""
}

// Common evaluation logic
func (b *BinaryOperator) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	return WithEvalErrorHandling(ctx, b, func() (Value, error) {
		leftVal, err := EvalNode(ctx, scope, b.Left)
		if err != nil {
			return nil, fmt.Errorf("evaluating left side: %w", err)
		}
		rightVal, err := EvalNode(ctx, scope, b.Right)
		if err != nil {
			return nil, fmt.Errorf("evaluating right side: %w", err)
		}

		result, err := b.EvalFunc(b.leftAs.apply(ctx, leftVal), b.rightAs.apply(ctx, rightVal))
		if list, ok := result.(ListValue); ok && err == nil {
			// Like a list literal, a concatenation records its static
			// element type (see recordedElemType).
			if elem := runtimeType(ctx, recordedElemType(b.GetInferredType())); !holdsTypeVars(elem) {
				list.ElemType = elem
				result = list
			}
		}
		return result, err
	})
}

// Evaluation functions for specific operators
func additionEval(leftVal, rightVal Value) (Value, error) {
	switch l := leftVal.(type) {
	case IntValue:
		switch r := rightVal.(type) {
		case IntValue:
			return IntValue{Val: l.Val + r.Val}, nil
		case FloatValue:
			return FloatValue{Val: float64(l.Val) + r.Val}, nil
		}
	case FloatValue:
		switch r := rightVal.(type) {
		case IntValue:
			return FloatValue{Val: l.Val + float64(r.Val)}, nil
		case FloatValue:
			return FloatValue{Val: l.Val + r.Val}, nil
		}
	case StringValue:
		if r, ok := rightVal.(StringValue); ok {
			return StringValue{Val: l.Val + r.Val}, nil
		}
	case ListValue:
		if r, ok := rightVal.(ListValue); ok {
			return concatLists(l, r, nil), nil
		}
	}
	return nil, fmt.Errorf("addition not supported for types %T and %T", leftVal, rightVal)
}

func subtractionEval(leftVal, rightVal Value) (Value, error) {
	switch l := leftVal.(type) {
	case IntValue:
		switch r := rightVal.(type) {
		case IntValue:
			return IntValue{Val: l.Val - r.Val}, nil
		case FloatValue:
			return FloatValue{Val: float64(l.Val) - r.Val}, nil
		}
	case FloatValue:
		switch r := rightVal.(type) {
		case IntValue:
			return FloatValue{Val: l.Val - float64(r.Val)}, nil
		case FloatValue:
			return FloatValue{Val: l.Val - r.Val}, nil
		}
	}
	return nil, fmt.Errorf("subtraction not supported for types %T and %T", leftVal, rightVal)
}

func multiplicationEval(leftVal, rightVal Value) (Value, error) {
	switch l := leftVal.(type) {
	case IntValue:
		switch r := rightVal.(type) {
		case IntValue:
			return IntValue{Val: l.Val * r.Val}, nil
		case FloatValue:
			return FloatValue{Val: float64(l.Val) * r.Val}, nil
		}
	case FloatValue:
		switch r := rightVal.(type) {
		case IntValue:
			return FloatValue{Val: l.Val * float64(r.Val)}, nil
		case FloatValue:
			return FloatValue{Val: l.Val * r.Val}, nil
		}
	}
	return nil, fmt.Errorf("multiplication not supported for types %T and %T", leftVal, rightVal)
}

func divisionEval(leftVal, rightVal Value) (Value, error) {
	switch l := leftVal.(type) {
	case IntValue:
		switch r := rightVal.(type) {
		case IntValue:
			if r.Val == 0 {
				return nil, fmt.Errorf("division by zero")
			}
			return IntValue{Val: l.Val / r.Val}, nil
		case FloatValue:
			if r.Val == 0 {
				return nil, fmt.Errorf("division by zero")
			}
			return FloatValue{Val: float64(l.Val) / r.Val}, nil
		}
	case FloatValue:
		switch r := rightVal.(type) {
		case IntValue:
			if r.Val == 0 {
				return nil, fmt.Errorf("division by zero")
			}
			return FloatValue{Val: l.Val / float64(r.Val)}, nil
		case FloatValue:
			if r.Val == 0 {
				return nil, fmt.Errorf("division by zero")
			}
			return FloatValue{Val: l.Val / r.Val}, nil
		}
	}
	return nil, fmt.Errorf("division not supported for types %T and %T", leftVal, rightVal)
}

func moduloEval(leftVal, rightVal Value) (Value, error) {
	// Like the other arithmetic operators, a Float operand makes the result
	// a Float: Go's math.Mod, which takes the sign of the dividend.
	var l, r float64
	switch lv := leftVal.(type) {
	case IntValue:
		switch rv := rightVal.(type) {
		case IntValue:
			if rv.Val == 0 {
				return nil, fmt.Errorf("modulo by zero")
			}
			return IntValue{Val: lv.Val % rv.Val}, nil
		case FloatValue:
			l, r = float64(lv.Val), rv.Val
		default:
			return nil, fmt.Errorf("modulo not supported for types %T and %T", leftVal, rightVal)
		}
	case FloatValue:
		switch rv := rightVal.(type) {
		case IntValue:
			l, r = lv.Val, float64(rv.Val)
		case FloatValue:
			l, r = lv.Val, rv.Val
		default:
			return nil, fmt.Errorf("modulo not supported for types %T and %T", leftVal, rightVal)
		}
	default:
		return nil, fmt.Errorf("modulo not supported for types %T and %T", leftVal, rightVal)
	}
	if r == 0 {
		return nil, fmt.Errorf("modulo by zero")
	}
	return FloatValue{Val: math.Mod(l, r)}, nil
}

func inequalityEval(leftVal, rightVal Value) (Value, error) {
	// Compare the values
	equal := valuesEqual(leftVal, rightVal)
	return BoolValue{Val: !equal}, nil
}

func lessThanEval(leftVal, rightVal Value) (Value, error) {
	switch lv := leftVal.(type) {
	case IntValue:
		switch rv := rightVal.(type) {
		case IntValue:
			return BoolValue{Val: lv.Val < rv.Val}, nil
		case FloatValue:
			return BoolValue{Val: float64(lv.Val) < rv.Val}, nil
		}
	case FloatValue:
		switch rv := rightVal.(type) {
		case IntValue:
			return BoolValue{Val: lv.Val < float64(rv.Val)}, nil
		case FloatValue:
			return BoolValue{Val: lv.Val < rv.Val}, nil
		}
	case StringValue:
		if rv, ok := rightVal.(StringValue); ok {
			return BoolValue{Val: lv.Val < rv.Val}, nil
		}
	}
	return orderedEval(leftVal, rightVal, func(c int) bool { return c < 0 })
}

func greaterThanEval(leftVal, rightVal Value) (Value, error) {
	switch lv := leftVal.(type) {
	case IntValue:
		switch rv := rightVal.(type) {
		case IntValue:
			return BoolValue{Val: lv.Val > rv.Val}, nil
		case FloatValue:
			return BoolValue{Val: float64(lv.Val) > rv.Val}, nil
		}
	case FloatValue:
		switch rv := rightVal.(type) {
		case IntValue:
			return BoolValue{Val: lv.Val > float64(rv.Val)}, nil
		case FloatValue:
			return BoolValue{Val: lv.Val > rv.Val}, nil
		}
	case StringValue:
		if rv, ok := rightVal.(StringValue); ok {
			return BoolValue{Val: lv.Val > rv.Val}, nil
		}
	}
	return orderedEval(leftVal, rightVal, func(c int) bool { return c > 0 })
}

func lessThanEqualEval(leftVal, rightVal Value) (Value, error) {
	switch lv := leftVal.(type) {
	case IntValue:
		switch rv := rightVal.(type) {
		case IntValue:
			return BoolValue{Val: lv.Val <= rv.Val}, nil
		case FloatValue:
			return BoolValue{Val: float64(lv.Val) <= rv.Val}, nil
		}
	case FloatValue:
		switch rv := rightVal.(type) {
		case IntValue:
			return BoolValue{Val: lv.Val <= float64(rv.Val)}, nil
		case FloatValue:
			return BoolValue{Val: lv.Val <= rv.Val}, nil
		}
	case StringValue:
		if rv, ok := rightVal.(StringValue); ok {
			return BoolValue{Val: lv.Val <= rv.Val}, nil
		}
	}
	return orderedEval(leftVal, rightVal, func(c int) bool { return c <= 0 })
}

func greaterThanEqualEval(leftVal, rightVal Value) (Value, error) {
	switch lv := leftVal.(type) {
	case IntValue:
		switch rv := rightVal.(type) {
		case IntValue:
			return BoolValue{Val: lv.Val >= rv.Val}, nil
		case FloatValue:
			return BoolValue{Val: float64(lv.Val) >= rv.Val}, nil
		}
	case FloatValue:
		switch rv := rightVal.(type) {
		case IntValue:
			return BoolValue{Val: lv.Val >= float64(rv.Val)}, nil
		case FloatValue:
			return BoolValue{Val: lv.Val >= rv.Val}, nil
		}
	case StringValue:
		if rv, ok := rightVal.(StringValue); ok {
			return BoolValue{Val: lv.Val >= rv.Val}, nil
		}
	}
	return orderedEval(leftVal, rightVal, func(c int) bool { return c >= 0 })
}

// orderedEval compares values the fast paths of the ordering operators
// don't cover (enums, lists, records, booleans, scalars) as sort orders
// them, and reports whether the comparison's result c satisfies holds.
func orderedEval(leftVal, rightVal Value, holds func(c int) bool) (Value, error) {
	c, err := (&orderer{}).compare(leftVal, rightVal)
	if err != nil {
		return nil, err
	}
	return BoolValue{Val: holds(c)}, nil
}

type Default struct {
	InferredTypeHolder
	Left  Node
	Right Node
	Loc   *SourceLocation
}

var _ Node = (*Default)(nil)
var _ Evaluator = (*Default)(nil)

func (d *Default) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	return WithInferErrorHandling(d, func() (hm.Type, error) {
		lt, err := d.Left.Infer(withNullableOperand(ctx, d.Left), env, fresh)
		if err != nil {
			return nil, err
		}
		// The fallback may be a bare value of the left side's enum.
		rt, err := d.Right.Infer(withComparedType(ctx, d.Right, lt), env, fresh)
		if err != nil {
			return nil, err
		}

		// For the default operator, the left side can be nullable and the right side
		// provides the fallback value. We need to unify the non-null version of the
		// left type with the right type.

		// Unify types with subtyping support for nullable/NonNull compatibility
		subs, err := hm.Assignable(rt, lt)
		if err != nil {
			return nil, err
		}

		// Return the right type (the fallback value type) with substitutions applied
		return rt.Apply(subs).(hm.Type), nil
	})
}

func (d *Default) DeclaredSymbols() []string {
	return nil // Default operator doesn't declare anything
}

func (d *Default) ReferencedSymbols() []string {
	var symbols []string
	symbols = append(symbols, d.Left.ReferencedSymbols()...)
	symbols = append(symbols, d.Right.ReferencedSymbols()...)
	return symbols
}

func (d *Default) Body() hm.Expression { return d }

func (d *Default) GetSourceLocation() *SourceLocation { return d.Loc }

func (d *Default) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	return WithEvalErrorHandling(ctx, d, func() (Value, error) {
		leftVal, err := EvalNode(ctx, scope, d.Left)
		if err != nil {
			return nil, fmt.Errorf("evaluating left side: %w", err)
		}

		// Check if left value is null; Decoded data holding null is null
		// here too, as it is to ==.
		if _, isNull := leftVal.(NullValue); isNull || isNullDecoded(leftVal) {
			// Use the right side as default
			return EvalNode(ctx, scope, d.Right)
		}

		return leftVal, nil
	})
}

func (d *Default) Walk(fn func(Node) bool) {
	if !fn(d) {
		return
	}
	d.Left.Walk(fn)
	d.Right.Walk(fn)
}

type Equality struct {
	InferredTypeHolder
	Left  Node
	Right Node
	Loc   *SourceLocation
}

var _ Node = (*Equality)(nil)
var _ Evaluator = (*Equality)(nil)

func (e *Equality) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	return WithInferErrorHandling(e, func() (hm.Type, error) {
		// Either side may be a bare value of the other's enum.
		lt, rt, err := inferComparisonOperands(ctx, env, fresh, e.Left, e.Right)
		if err != nil {
			return nil, err
		}
		// Decoded data is only materialized at a typed boundary, so comparing
		// it as is would compare the raw data and always come out unequal.
		if err := checkDecodedComparison(e.Left, lt, e.Right, rt); err != nil {
			return nil, err
		}
		if err := queryNullTest(ctx, e.Left, lt, e.Right, rt); err != nil {
			return nil, err
		}
		noteCheck(ctx, e)
		// `==` takes a nullable operand, so a refinement it reads needn't
		// hold (see handleWatch).
		forgetWatchedReads(ctx, e.Left, e.Right)
		left, right, err := checkComparable(e.Left, e.Right, lt, rt)
		if err != nil {
			// A query on one side, where its data was wanted.
			return nil, queryAsData(ctx, rt, queryAsData(ctx, lt, err))
		}
		e.Left, e.Right = left, right
		if err := opaqueComparison(ctx, e.Left, lt, e.Right, rt); err != nil {
			return nil, err
		}

		// Equality always returns a boolean
		return NonNullTypeNode{&NamedTypeNode{nil, "Boolean", e.Loc}}.Infer(ctx, env, fresh)
	})
}

func (e *Equality) DeclaredSymbols() []string {
	return nil // Equality operator doesn't declare anything
}

func (e *Equality) ReferencedSymbols() []string {
	var symbols []string
	symbols = append(symbols, e.Left.ReferencedSymbols()...)
	symbols = append(symbols, e.Right.ReferencedSymbols()...)
	return symbols
}

func (e *Equality) Body() hm.Expression { return e }

func (e *Equality) GetSourceLocation() *SourceLocation { return e.Loc }

func (e *Equality) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	return WithEvalErrorHandling(ctx, e, func() (Value, error) {
		leftVal, err := EvalNode(ctx, scope, e.Left)
		if err != nil {
			return nil, fmt.Errorf("evaluating left side: %w", err)
		}

		rightVal, err := EvalNode(ctx, scope, e.Right)
		if err != nil {
			return nil, fmt.Errorf("evaluating right side: %w", err)
		}

		// Compare the values
		equal := valuesEqual(leftVal, rightVal)
		return BoolValue{Val: equal}, nil
	})
}

func (e *Equality) Walk(fn func(Node) bool) {
	if !fn(e) {
		return
	}
	e.Left.Walk(fn)
	e.Right.Walk(fn)
}

type Addition struct {
	BinaryOperator
}

var _ Node = (*Addition)(nil)
var _ Evaluator = (*Addition)(nil)

func NewAddition(left, right Node, loc *SourceLocation) *Addition {
	return &Addition{
		BinaryOperator: BinaryOperator{
			Left:     left,
			Right:    right,
			Loc:      loc,
			OpType:   ArithmeticOp,
			OpName:   "addition",
			Operands: numericOperand | stringOperand | listOperand,
			EvalFunc: additionEval,
		},
	}
}

// Infer infers a + b, which, concatenating lists, may be a list of the
// elements expected of it when its operands are (see fitExpectedList).
func (a *Addition) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	return a.infer(ctx, env, fresh, expectedTypeOf(ctx, a))
}

func (a *Addition) Walk(fn func(Node) bool) {
	if !fn(a) {
		return
	}
	a.Left.Walk(fn)
	a.Right.Walk(fn)
}

type Subtraction struct {
	BinaryOperator
}

var _ Node = (*Subtraction)(nil)
var _ Evaluator = (*Subtraction)(nil)

func NewSubtraction(left, right Node, loc *SourceLocation) *Subtraction {
	return &Subtraction{
		BinaryOperator: BinaryOperator{
			Left:     left,
			Right:    right,
			Loc:      loc,
			OpType:   ArithmeticOp,
			OpName:   "subtraction",
			Operands: numericOperand,
			EvalFunc: subtractionEval,
		},
	}
}

func (s *Subtraction) Walk(fn func(Node) bool) {
	if !fn(s) {
		return
	}
	s.Left.Walk(fn)
	s.Right.Walk(fn)
}

type Multiplication struct {
	BinaryOperator
}

var _ Node = (*Multiplication)(nil)
var _ Evaluator = (*Multiplication)(nil)

func NewMultiplication(left, right Node, loc *SourceLocation) *Multiplication {
	return &Multiplication{
		BinaryOperator: BinaryOperator{
			Left:     left,
			Right:    right,
			Loc:      loc,
			OpType:   ArithmeticOp,
			OpName:   "multiplication",
			Operands: numericOperand,
			EvalFunc: multiplicationEval,
		},
	}
}

func (m *Multiplication) Walk(fn func(Node) bool) {
	if !fn(m) {
		return
	}
	m.Left.Walk(fn)
	m.Right.Walk(fn)
}

type Division struct {
	BinaryOperator
}

var _ Node = (*Division)(nil)
var _ Evaluator = (*Division)(nil)

func NewDivision(left, right Node, loc *SourceLocation) *Division {
	return &Division{
		BinaryOperator: BinaryOperator{
			Left:     left,
			Right:    right,
			Loc:      loc,
			OpType:   ArithmeticOp,
			OpName:   "division",
			Operands: numericOperand,
			EvalFunc: divisionEval,
		},
	}
}

func (d *Division) Walk(fn func(Node) bool) {
	if !fn(d) {
		return
	}
	d.Left.Walk(fn)
	d.Right.Walk(fn)
}

type Modulo struct {
	BinaryOperator
}

var _ Node = (*Modulo)(nil)
var _ Evaluator = (*Modulo)(nil)

func NewModulo(left, right Node, loc *SourceLocation) *Modulo {
	return &Modulo{
		BinaryOperator: BinaryOperator{
			Left:     left,
			Right:    right,
			Loc:      loc,
			OpType:   ArithmeticOp,
			OpName:   "modulo",
			Operands: numericOperand,
			EvalFunc: moduloEval,
		},
	}
}

func (m *Modulo) Walk(fn func(Node) bool) {
	if !fn(m) {
		return
	}
	m.Left.Walk(fn)
	m.Right.Walk(fn)
}

type Inequality struct {
	BinaryOperator
}

var _ Node = (*Inequality)(nil)
var _ Evaluator = (*Inequality)(nil)

func NewInequality(left, right Node, loc *SourceLocation) *Inequality {
	return &Inequality{
		BinaryOperator: BinaryOperator{
			Left:     left,
			Right:    right,
			Loc:      loc,
			OpType:   ComparisonOp,
			OpName:   "inequality",
			EvalFunc: inequalityEval,
		},
	}
}

func (i *Inequality) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	t, err := i.BinaryOperator.Infer(ctx, env, fresh)
	if err == nil {
		noteCheck(ctx, i)
		forgetWatchedReads(ctx, i.Left, i.Right)
	}
	return t, err
}

func (i *Inequality) Walk(fn func(Node) bool) {
	if !fn(i) {
		return
	}
	i.Left.Walk(fn)
	i.Right.Walk(fn)
}

type LessThan struct {
	BinaryOperator
}

var _ Node = (*LessThan)(nil)
var _ Evaluator = (*LessThan)(nil)

func NewLessThan(left, right Node, loc *SourceLocation) *LessThan {
	return &LessThan{
		BinaryOperator: BinaryOperator{
			Left:     left,
			Right:    right,
			Loc:      loc,
			OpType:   ComparisonOp,
			OpName:   "less_than",
			Operands: constrainedOperand,
			EvalFunc: lessThanEval,
		},
	}
}

func (l *LessThan) Walk(fn func(Node) bool) {
	if !fn(l) {
		return
	}
	l.Left.Walk(fn)
	l.Right.Walk(fn)
}

type GreaterThan struct {
	BinaryOperator
}

var _ Node = (*GreaterThan)(nil)
var _ Evaluator = (*GreaterThan)(nil)

func NewGreaterThan(left, right Node, loc *SourceLocation) *GreaterThan {
	return &GreaterThan{
		BinaryOperator: BinaryOperator{
			Left:     left,
			Right:    right,
			Loc:      loc,
			OpType:   ComparisonOp,
			OpName:   "greater_than",
			Operands: constrainedOperand,
			EvalFunc: greaterThanEval,
		},
	}
}

func (g *GreaterThan) Walk(fn func(Node) bool) {
	if !fn(g) {
		return
	}
	g.Left.Walk(fn)
	g.Right.Walk(fn)
}

type LessThanEqual struct {
	BinaryOperator
}

var _ Node = (*LessThanEqual)(nil)
var _ Evaluator = (*LessThanEqual)(nil)

func NewLessThanEqual(left, right Node, loc *SourceLocation) *LessThanEqual {
	return &LessThanEqual{
		BinaryOperator: BinaryOperator{
			Left:     left,
			Right:    right,
			Loc:      loc,
			OpType:   ComparisonOp,
			OpName:   "less_than_equal",
			Operands: constrainedOperand,
			EvalFunc: lessThanEqualEval,
		},
	}
}

func (l *LessThanEqual) Walk(fn func(Node) bool) {
	if !fn(l) {
		return
	}
	l.Left.Walk(fn)
	l.Right.Walk(fn)
}

type GreaterThanEqual struct {
	BinaryOperator
}

var _ Node = (*GreaterThanEqual)(nil)
var _ Evaluator = (*GreaterThanEqual)(nil)

func NewGreaterThanEqual(left, right Node, loc *SourceLocation) *GreaterThanEqual {
	return &GreaterThanEqual{
		BinaryOperator: BinaryOperator{
			Left:     left,
			Right:    right,
			Loc:      loc,
			OpType:   ComparisonOp,
			OpName:   "greater_than_equal",
			Operands: constrainedOperand,
			EvalFunc: greaterThanEqualEval,
		},
	}
}

func (g *GreaterThanEqual) Walk(fn func(Node) bool) {
	if !fn(g) {
		return
	}
	g.Left.Walk(fn)
	g.Right.Walk(fn)
}

type UnaryNegation struct {
	InferredTypeHolder
	Expr Node
	Loc  *SourceLocation
}

var _ Node = (*UnaryNegation)(nil)
var _ Evaluator = (*UnaryNegation)(nil)

func (u *UnaryNegation) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	return WithInferErrorHandling(u, func() (hm.Type, error) {
		exprType, err := u.Expr.Infer(ctx, env, fresh)
		if err != nil {
			return nil, err
		}

		// Verify that the expression is of type Boolean
		boolType, err := NonNullTypeNode{&NamedTypeNode{nil, "Boolean", u.Loc}}.Infer(ctx, env, fresh)
		if err != nil {
			return nil, err
		}

		_, err = hm.Assignable(exprType, boolType)
		if err != nil {
			return nil, notBooleanError("the operand of !", exprType, u.Expr)
		}

		// Return Boolean type
		return boolType, nil
	})
}

func (u *UnaryNegation) DeclaredSymbols() []string {
	return nil
}

func (u *UnaryNegation) ReferencedSymbols() []string {
	return u.Expr.ReferencedSymbols()
}

func (u *UnaryNegation) Body() hm.Expression { return u }

func (u *UnaryNegation) GetSourceLocation() *SourceLocation { return u.Loc }

func (u *UnaryNegation) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	return WithEvalErrorHandling(ctx, u, func() (Value, error) {
		val, err := EvalNode(ctx, scope, u.Expr)
		if err != nil {
			return nil, fmt.Errorf("evaluating expression: %w", err)
		}

		if boolVal, ok := val.(BoolValue); ok {
			return BoolValue{Val: !boolVal.Val}, nil
		}

		return nil, fmt.Errorf("unary negation requires Boolean value, got %T", val)
	})
}

func (u *UnaryNegation) Walk(fn func(Node) bool) {
	if !fn(u) {
		return
	}
	u.Expr.Walk(fn)
}

// UnaryMinus represents the -expr arithmetic negation operator.
type UnaryMinus struct {
	InferredTypeHolder
	Expr Node
	Loc  *SourceLocation
}

var _ Node = (*UnaryMinus)(nil)
var _ Evaluator = (*UnaryMinus)(nil)

func (u *UnaryMinus) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	return WithInferErrorHandling(u, func() (hm.Type, error) {
		exprType, err := u.Expr.Infer(ctx, env, fresh)
		if err != nil {
			return nil, err
		}

		nonNull, ok := exprType.(hm.NonNullType)
		if !ok {
			if tv, ok := numericVar(exprType); ok {
				// A bare a from [a: Numeric]: maybe null.
				return nil, fmt.Errorf("unary minus is not defined for the generic type %s, which may be null; write %s! for its non-null values", exprType, writtenName(tv))
			}
			return nil, fmt.Errorf("unary minus requires Int or Float, got %s", exprType)
		}
		if tv, ok := nonNull.Type.(hm.TypeVariable); ok && tv.IsRigid() && tv.Has(numericConstraint.Constraint) {
			// a! from [a: Numeric]: a number, negated.
			u.SetInferredType(exprType)
			return exprType, nil
		}
		if tv, ok := nonNull.Type.(hm.TypeVariable); ok && tv.IsRigid() {
			bounds := "Numeric"
			for _, have := range tv.Bounds() {
				bounds = have.Name() + " & " + bounds
			}
			return nil, fmt.Errorf("unary minus is not defined for the generic type %s: declare it `[%s: %s]` to negate it", exprType, writtenName(tv), bounds)
		}
		if nonNull.Type != IntType && nonNull.Type != FloatType {
			return nil, fmt.Errorf("unary minus requires Int or Float, got %s", exprType)
		}
		// Typed like the operators are, so that what compiles from it
		// knows its type: `-7 / 2` is an Int division.
		u.SetInferredType(exprType)
		return exprType, nil
	})
}

func (u *UnaryMinus) DeclaredSymbols() []string {
	return nil
}

func (u *UnaryMinus) ReferencedSymbols() []string {
	return u.Expr.ReferencedSymbols()
}

func (u *UnaryMinus) Body() hm.Expression { return u }

func (u *UnaryMinus) GetSourceLocation() *SourceLocation { return u.Loc }

func (u *UnaryMinus) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	return WithEvalErrorHandling(ctx, u, func() (Value, error) {
		val, err := EvalNode(ctx, scope, u.Expr)
		if err != nil {
			return nil, fmt.Errorf("evaluating expression: %w", err)
		}

		switch v := val.(type) {
		case IntValue:
			return IntValue{Val: -v.Val}, nil
		case FloatValue:
			return FloatValue{Val: -v.Val}, nil
		}
		return nil, fmt.Errorf("unary minus requires Int or Float value, got %T", val)
	})
}

func (u *UnaryMinus) Walk(fn func(Node) bool) {
	if !fn(u) {
		return
	}
	u.Expr.Walk(fn)
}

// NonNullAssert represents the postfix `expr!` operator, which asserts that
// the operand is non-null. At the type level it narrows `T` to `T!`; at
// runtime it raises if the value turns out to be null.
type NonNullAssert struct {
	InferredTypeHolder
	Expr Node
	Loc  *SourceLocation

	// Callee is set by the parser for `f!(args)`: the operand is the
	// function being called, so it isn't auto-called (even when the
	// function it holds at runtime takes no required arguments, as one
	// accepting more than its static type may) and doesn't escape.
	Callee bool

	// selectedThrough marks an assertion selected from (`x!.f`,
	// `x!.{{ … }}`): see markSelectedThrough. selectedDirectly marks one
	// selected from without parentheses between.
	selectedThrough  bool
	selectedDirectly bool

	// chained marks an assertion inside a mutation's chain, `Mutation.f(x)!.id`,
	// which asserts where the chain ends instead: it reads as
	// `Mutation.f(x).id!`. The mutation's object can't be held to assert it
	// (held_mutation.go), and the selection after it is the one request
	// sending the mutation. Parentheses, `(Mutation.f(x)!).id`, end the
	// chain at the `!` as they do elsewhere.
	chained bool
}

// chainAssert returns the `!` the GraphQL chain ending at n asserts at its
// end (see NonNullAssert.chained), or nil.
func chainAssert(n Node) *NonNullAssert {
	for n != nil {
		switch x := n.(type) {
		case *NonNullAssert:
			if x.chained {
				return x
			}
			return nil
		case *Grouped:
			// `(Mutation.f(x)!.friend).name`: the chain goes on through
			// the parentheses (`(Mutation.f(x)!).id` has no chained `!`).
			n = x.Expr
		case *ObjectSelection:
			n = x.Receiver
		case *FunCall:
			n = x.Fun
		case *Select:
			n = x.Receiver
		default:
			return nil
		}
	}
	return nil
}

// endChain is t, the type of n, which ends a GraphQL chain, asserted by
// the `!` the chain asserts at its end, if any (see NonNullAssert.chained),
// and that `!`, for n's Eval to raise.
func endChain(n Node, t hm.Type) (hm.Type, *NonNullAssert) {
	a := chainAssert(n)
	if a == nil {
		return t, nil
	}
	return hm.NonNull(t), a
}

// assertChainEnd raises, at a, the `!` of a chain ending in val (see
// NonNullAssert.chained), when val is null.
func assertChainEnd(ctx context.Context, a *NonNullAssert, val Value, err error) (Value, error) {
	if a == nil || err != nil {
		return val, err
	}
	if _, isNull := val.(NullValue); isNull {
		return nil, CreateEvalError(ctx, errNonNullAssertion, a)
	}
	return val, nil
}

var errNonNullAssertion = errors.New("non-null assertion failed: value is null")

var _ Node = (*NonNullAssert)(nil)
var _ Evaluator = (*NonNullAssert)(nil)

func (n *NonNullAssert) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	return WithInferErrorHandling(n, func() (hm.Type, error) {
		var t hm.Type
		var err error
		if n.Callee {
			t, err = inferNodeWithoutAutoCall(withAllowedFn(ctx, unwrapGrouped(n.Expr)), env, fresh, n.Expr)
		} else {
			exprCtx := ctx
			// Selected from directly, the `!` may be inside a mutation's
			// chain, which then goes on from its operand: so it does,
			// until the operand turns out not to start at a Mutation.
			chain := n.selectedDirectly && !inQueryBlock(ctx)
			switch {
			case chain:
				markSelectedThrough(n.Expr)
			case n.selectedThrough:
				// `(Mutation.f(…)!).{{ … }}` asserts before a selection.
				exprCtx = withAssertedBeforeSelection(ctx, n.Expr)
			default:
				// `Mutation.f(…)!` asserts a mutation's object.
				exprCtx = withAssertedHeld(ctx, n.Expr)
			}
			t, err = n.Expr.Infer(exprCtx, env, fresh)
			// A `!` after the data is selected (`….{{ name }}!.name`)
			// asserts that data, as anywhere.
			n.chained = chain && err == nil && startsAtMutation(n.Expr) && !isGraphQLData(t)
			if chain && !n.chained {
				unmarkSelectedThrough(n.Expr)
			}
		}
		if err != nil {
			return nil, err
		}
		if n.chained {
			// The chain's end asserts instead (see chained).
			n.SetInferredType(t)
			return t, nil
		}

		// Strip the outer nullability. If the type is already non-null the
		// assertion is a no-op and we keep the type as-is. A function value
		// is non-null as is; a possibly-null one asserts to it (hm.NonNull).
		result := hm.NonNull(t)
		n.SetInferredType(result)
		return result, nil
	})
}

func (n *NonNullAssert) DeclaredSymbols() []string {
	return nil
}

func (n *NonNullAssert) ReferencedSymbols() []string {
	return n.Expr.ReferencedSymbols()
}

func (n *NonNullAssert) Body() hm.Expression { return n }

func (n *NonNullAssert) GetSourceLocation() *SourceLocation { return n.Loc }

func (n *NonNullAssert) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	return WithEvalErrorHandling(ctx, n, func() (Value, error) {
		var val Value
		var err error
		if n.Callee {
			val, err = evalNodeWithoutAutoCall(ctx, scope, n.Expr)
		} else {
			val, err = EvalNode(ctx, scope, n.Expr)
		}
		if err != nil {
			return nil, err
		}

		if _, isNull := val.(NullValue); isNull {
			return nil, fmt.Errorf("non-null assertion failed: value is null")
		}

		return val, nil
	})
}

func (n *NonNullAssert) Walk(fn func(Node) bool) {
	if !fn(n) {
		return
	}
	n.Expr.Walk(fn)
}

// FunctionRef represents the &foo function-reference operator.
type FunctionRef struct {
	InferredTypeHolder
	Expr Node
	Loc  *SourceLocation

	// nullable is set by Infer when the referenced function may be null.
	nullable bool
}

// notAFunctionError is the error for `&` applied to something other than a
// function.
type notAFunctionError struct {
	typ string
}

func (e *notAFunctionError) Error() string {
	return fmt.Sprintf("& requires a function, got %s", e.typ)
}

var _ Node = (*FunctionRef)(nil)
var _ Evaluator = (*FunctionRef)(nil)

func (f *FunctionRef) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	return WithInferErrorHandling(f, func() (hm.Type, error) {
		// The reference itself is checked here, so its operand is not.
		allowed := fnAllowedAt(ctx, f)
		t, err := inferNodeWithoutAutoCall(withAllowedFn(ctx, f.Expr), env, fresh, f.Expr)
		if err != nil {
			var notFn *notAFunctionError
			if _, doubled := f.Expr.(*FunctionRef); doubled && errors.As(err, &notFn) {
				// `&&x` is most likely `&&` for `and`, on a continuation
				// line: report it on the whole `&&x`.
				return nil, NewInferError(notFn, f)
			}
			return nil, err
		}

		// A function read through a nullable receiver (`&t.foo`) is a
		// possibly-null function: the reference is null when t is.
		_, f.nullable = t.(hm.NullableFunctionType)
		if _, ok := t.(*hm.FunctionType); !ok && !f.nullable {
			return nil, NewInferError(&notAFunctionError{typ: t.Name()}, f.Expr)
		}
		if !allowed {
			if err := checkEscape(ctx, f, calleeNameOf(f.Expr), t); err != nil {
				return nil, err
			}
		}

		f.SetInferredType(t)
		return t, nil
	})
}

func (f *FunctionRef) DeclaredSymbols() []string {
	return nil
}

func (f *FunctionRef) ReferencedSymbols() []string {
	return f.Expr.ReferencedSymbols()
}

func (f *FunctionRef) Body() hm.Expression { return f }

func (f *FunctionRef) GetSourceLocation() *SourceLocation { return f.Loc }

func (f *FunctionRef) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	return WithEvalErrorHandling(ctx, f, func() (Value, error) {
		val, err := evalNodeWithoutAutoCall(ctx, scope, f.Expr)
		if err != nil {
			return nil, err
		}

		if _, isNull := val.(NullValue); isNull && f.nullable {
			return val, nil
		}
		if _, ok := val.(Callable); !ok {
			return nil, fmt.Errorf("& requires a function, got %T", val)
		}

		return val, nil
	})
}

func (f *FunctionRef) Walk(fn func(Node) bool) {
	if !fn(f) {
		return
	}
	f.Expr.Walk(fn)
}

// LogicalAnd represents the 'and' operator with short-circuit evaluation
type LogicalAnd struct {
	InferredTypeHolder
	Left  Node
	Right Node
	Loc   *SourceLocation
}

var _ Node = (*LogicalAnd)(nil)
var _ Evaluator = (*LogicalAnd)(nil)

func (l *LogicalAnd) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	return WithInferErrorHandling(l, func() (hm.Type, error) {
		// Both sides must be Boolean
		leftType, err := l.Left.Infer(ctx, env, fresh)
		if err != nil {
			return nil, err
		}
		// The right side only runs when the left is true, so it sees the
		// left's truthy refinements: `x != null and x > 0`.
		rightEnv := withNarrowings(ctx, env, analyzeCondition(l.Left, env).Truthy)
		rightType, err := l.Right.Infer(ctx, rightEnv, fresh)
		if err != nil {
			return nil, err
		}

		boolType, err := NonNullTypeNode{&NamedTypeNode{nil, "Boolean", l.Loc}}.Infer(ctx, env, fresh)
		if err != nil {
			return nil, err
		}

		// Verify left side is Boolean
		_, err = hm.Assignable(leftType, boolType)
		if err != nil {
			return nil, notBooleanError("logical 'and' left operand", leftType, l.Left)
		}

		// Verify right side is Boolean
		_, err = hm.Assignable(rightType, boolType)
		if err != nil {
			return nil, notBooleanError("logical 'and' right operand", rightType, l.Right)
		}

		return boolType, nil
	})
}

func (l *LogicalAnd) DeclaredSymbols() []string {
	return nil
}

func (l *LogicalAnd) ReferencedSymbols() []string {
	var symbols []string
	symbols = append(symbols, l.Left.ReferencedSymbols()...)
	symbols = append(symbols, l.Right.ReferencedSymbols()...)
	return symbols
}

func (l *LogicalAnd) Body() hm.Expression { return l }

func (l *LogicalAnd) GetSourceLocation() *SourceLocation { return l.Loc }

func (l *LogicalAnd) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	return WithEvalErrorHandling(ctx, l, func() (Value, error) {
		// Evaluate left side first
		leftVal, err := EvalNode(ctx, scope, l.Left)
		if err != nil {
			return nil, fmt.Errorf("evaluating left side: %w", err)
		}

		leftBool, ok := leftVal.(BoolValue)
		if !ok {
			return nil, fmt.Errorf("logical 'and' requires Boolean operands, left side is %T", leftVal)
		}

		// Short-circuit: if left is false, return false without evaluating right
		if !leftBool.Val {
			return BoolValue{Val: false}, nil
		}

		// Left is true, evaluate right side
		rightVal, err := EvalNode(ctx, scope, l.Right)
		if err != nil {
			return nil, fmt.Errorf("evaluating right side: %w", err)
		}

		rightBool, ok := rightVal.(BoolValue)
		if !ok {
			return nil, fmt.Errorf("logical 'and' requires Boolean operands, right side is %T", rightVal)
		}

		return BoolValue{Val: rightBool.Val}, nil
	})
}

func (l *LogicalAnd) Walk(fn func(Node) bool) {
	if !fn(l) {
		return
	}
	l.Left.Walk(fn)
	l.Right.Walk(fn)
}

// LogicalOr represents the 'or' operator with short-circuit evaluation
type LogicalOr struct {
	InferredTypeHolder
	Left  Node
	Right Node
	Loc   *SourceLocation
}

var _ Node = (*LogicalOr)(nil)
var _ Evaluator = (*LogicalOr)(nil)

func (l *LogicalOr) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	return WithInferErrorHandling(l, func() (hm.Type, error) {
		// Both sides must be Boolean
		leftType, err := l.Left.Infer(ctx, env, fresh)
		if err != nil {
			return nil, err
		}
		// The right side only runs when the left is false, so it sees the
		// left's falsy refinements: `x == null or x > 0`.
		rightEnv := withNarrowings(ctx, env, analyzeCondition(l.Left, env).Falsy)
		rightType, err := l.Right.Infer(ctx, rightEnv, fresh)
		if err != nil {
			return nil, err
		}

		boolType, err := NonNullTypeNode{&NamedTypeNode{nil, "Boolean", l.Loc}}.Infer(ctx, env, fresh)
		if err != nil {
			return nil, err
		}

		// Verify left side is Boolean
		_, err = hm.Assignable(leftType, boolType)
		if err != nil {
			return nil, notBooleanError("logical 'or' left operand", leftType, l.Left)
		}

		// Verify right side is Boolean
		_, err = hm.Assignable(rightType, boolType)
		if err != nil {
			return nil, notBooleanError("logical 'or' right operand", rightType, l.Right)
		}

		return boolType, nil
	})
}

func (l *LogicalOr) DeclaredSymbols() []string {
	return nil
}

func (l *LogicalOr) ReferencedSymbols() []string {
	var symbols []string
	symbols = append(symbols, l.Left.ReferencedSymbols()...)
	symbols = append(symbols, l.Right.ReferencedSymbols()...)
	return symbols
}

func (l *LogicalOr) Body() hm.Expression { return l }

func (l *LogicalOr) GetSourceLocation() *SourceLocation { return l.Loc }

func (l *LogicalOr) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	return WithEvalErrorHandling(ctx, l, func() (Value, error) {
		// Evaluate left side first
		leftVal, err := EvalNode(ctx, scope, l.Left)
		if err != nil {
			return nil, fmt.Errorf("evaluating left side: %w", err)
		}

		leftBool, ok := leftVal.(BoolValue)
		if !ok {
			return nil, fmt.Errorf("logical 'or' requires Boolean operands, left side is %T", leftVal)
		}

		// Short-circuit: if left is true, return true without evaluating right
		if leftBool.Val {
			return BoolValue{Val: true}, nil
		}

		// Left is false, evaluate right side
		rightVal, err := EvalNode(ctx, scope, l.Right)
		if err != nil {
			return nil, fmt.Errorf("evaluating right side: %w", err)
		}

		rightBool, ok := rightVal.(BoolValue)
		if !ok {
			return nil, fmt.Errorf("logical 'or' requires Boolean operands, right side is %T", rightVal)
		}

		return BoolValue{Val: rightBool.Val}, nil
	})
}

func (l *LogicalOr) Walk(fn func(Node) bool) {
	if !fn(l) {
		return
	}
	l.Left.Walk(fn)
	l.Right.Walk(fn)
}
