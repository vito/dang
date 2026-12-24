package hm

import "fmt"

// IsSubtypeOf checks whether sub is a true subtype of super, ignoring
// value-level Coercible relationships. It is a question, not a constraint:
// it binds no weak variable.
func IsSubtypeOf(sub, super Type) bool {
	_, err := assignable(sub, super, false)
	return err == nil
}

// IsSupertypeOf checks whether super is a supertype of sub.
func IsSupertypeOf(super, sub Type) bool {
	return IsSubtypeOf(sub, super)
}

// CommonSupertype finds the least common supertype of two types using the
// Type.Supertypes lattice. It returns nil if no common supertype exists.
func CommonSupertype(t1, t2 Type) Type {
	if t1.Eq(t2) && sameDefaults(t1, t2) {
		return t1
	}

	if IsSubtypeOf(t1, t2) {
		return t2
	}
	if IsSubtypeOf(t2, t1) {
		return t1
	}

	supers1 := buildSupertypeSet(t1)
	supers2 := buildSupertypeSet(t2)

	var common []Type
	for super := range supers1 {
		if supers2[super] {
			common = append(common, super)
		}
	}
	if len(common) == 0 {
		return nil
	}

	for _, candidate := range common {
		least := true
		for _, other := range common {
			if candidate.Eq(other) {
				continue
			}
			if IsSubtypeOf(other, candidate) {
				least = false
				break
			}
		}
		if least {
			return candidate
		}
	}

	return common[0]
}

// MergeTypes returns the least type that can accept values of both current and
// next, plus any substitutions discovered while merging type variables. Its
// functions may be called only as both types' may (see JoinCallRules).
func MergeTypes(current, next Type) (Type, Subs, error) {
	merged, subs, err := mergeTypes(current, next)
	if err == nil {
		err = CommitWeak(subs)
	}
	if err != nil {
		return nil, nil, err
	}
	return merged, subs, nil
}

// mergeTypes is MergeTypes without committing weak variables, for merging
// within a unification, which commits them only if it succeeds as a whole.
func mergeTypes(current, next Type) (Type, Subs, error) {
	if current == nil {
		return next, NewSubs(), nil
	}
	if next == nil {
		return current, NewSubs(), nil
	}

	subs, err := assignable(next, current, false)
	if err == nil {
		return mergeInto(current, next, subs), subs, nil
	}
	if ce, ok := err.(ConstraintError); ok {
		// A bound failing says more than a common supertype would, and
		// none would satisfy it anyway.
		return nil, nil, ce
	}

	subs, err = assignable(current, next, false)
	if err == nil {
		return mergeInto(next, current, subs), subs, nil
	}
	if ce, ok := err.(ConstraintError); ok {
		return nil, nil, ce
	}

	if merged, subs, ok := mergeDefaults(current, next); ok {
		return merged, subs, nil
	}

	if common := CommonSupertype(next, current); common != nil {
		return common, NewSubs(), nil
	}
	if common, subs, ok := commonAppliedSupertype(next, current); ok {
		return common, subs, nil
	}

	return nil, nil, UnificationError{Have: next, Want: current}
}

// mergeInto is the type t is under subs, which values of from are taken as
// too: nullable if either is, and with the call rules of both.
func mergeInto(t, from Type, subs Subs) Type {
	merged := t.Apply(subs).(Type)
	from = from.Apply(subs).(Type)
	if _, ok := merged.(NonNullType); ok {
		if _, nonNull := from.(NonNullType); !nonNull {
			merged = makeNullable(merged)
		}
	}
	return JoinCallRules(keepNullableFn(merged, from), from)
}

// commonAppliedSupertype finds a supertype the two types share that is an
// instance of a generic type (see Applied), whose arguments may differ by
// variables still to be learned: Text[a] and On[Int!] both implementing
// Node[...] have Node[Int!] in common, with a := Int!. Pointer equality,
// which CommonSupertype matches supertypes by, can't see that. The nearest
// such supertype of t1 wins.
func commonAppliedSupertype(t1, t2 Type) (Type, Subs, bool) {
	nn1, ok1 := t1.(NonNullType)
	nn2, ok2 := t2.(NonNullType)
	if ok1 && ok2 {
		common, subs, ok := commonAppliedSupertype(nn1.Type, nn2.Type)
		if !ok {
			return nil, nil, false
		}
		return NonNull(common), subs, true
	}
	if ok1 != ok2 {
		if ok1 {
			t1 = nn1.Type
		} else {
			t2 = nn2.Type
		}
	}
	supers1 := appliedSupertypes(t1)
	supers2 := appliedSupertypes(t2)
	for _, s1 := range supers1 {
		ctor1, args1 := appliedOf(s1)
		for _, s2 := range supers2 {
			ctor2, args2 := appliedOf(s2)
			if ctor1 != ctor2 {
				continue
			}
			joined, subs, err := joinArgs(args1, args2, variancesOf(s1), defaultVariancesOf(s1))
			if err != nil {
				continue
			}
			if joined == nil {
				return JoinCallRules(s1.Apply(subs).(Type), s2.Apply(subs).(Type)), subs, true
			}
			ctor, ok := s1.(Reapplied)
			if !ok {
				continue
			}
			return ctor.Reapply(joined).Apply(subs).(Type), subs, true
		}
	}
	return nil, nil, false
}

// differInDefaults reports whether two types are one type but for the
// defaults of the functions they hold.
func differInDefaults(a, b Type) bool {
	if _, err := assignableInvariant([]Type{a}, []Type{b}, nil); err == nil {
		return false
	}
	_, err := assignableInvariant([]Type{a}, []Type{b}, ignoringDefaults(nil))
	return err == nil
}

// Reapplied is implemented by applied types (see Applied) that can make
// the instance of their constructor for other arguments, as a join of two
// instances of a covariant type needs.
type Reapplied interface {
	Reapply(args []Type) Type
}

// joinArgs joins two argument lists of one type constructor: an invariant
// pair must be the same type, a covariant one joins to the least type
// taking both, and a contravariant one to whichever of the two takes the
// other. An invariant pair that differs only in the defaults of its functions
// joins as defaults says (see DefaultVariant). The joined list is nil when it
// is args1 under subs.
func joinArgs(args1, args2 []Type, variances, defaults []Variance) ([]Type, Subs, error) {
	if subs, err := assignableInvariant(args1, args2, nil); err == nil {
		return nil, subs, nil
	}
	if len(args1) != len(args2) {
		return nil, nil, fmt.Errorf("type argument count mismatch")
	}
	subs := NewSubs()
	joined := make([]Type, len(args1))
	for i := range args1 {
		a1 := args1[i].Apply(subs).(Type)
		a2 := args2[i].Apply(subs).(Type)
		var (
			arg Type
			s   Subs
			err error
		)
		variance := VarianceAt(variances, i)
		if variance == Invariant && differInDefaults(a1, a2) {
			variance = VarianceAt(defaults, i)
		}
		switch variance {
		case Covariant:
			arg, s, err = mergeTypes(a1, a2)
		case Contravariant:
			if s, err = assignable(a1, a2, false); err == nil {
				arg = a1
			} else if s, err = assignable(a2, a1, false); err == nil {
				arg = a2
			}
		default:
			arg = a1
			s, err = assignableInvariant([]Type{a1}, []Type{a2}, nil)
		}
		if err != nil {
			return nil, nil, err
		}
		if subs, err = subs.Compose(s); err != nil {
			return nil, nil, err
		}
		meet := variance == Contravariant
		arg, _ = joinCallRules(arg, a1, meet)
		joined[i], _ = joinCallRules(arg, a2, meet)
	}
	for i := range joined {
		joined[i] = joined[i].Apply(subs).(Type)
	}
	return joined, subs, nil
}

// appliedSupertypes lists t and its supertypes, transitively and nearest
// first, that are instances of generic types.
func appliedSupertypes(t Type) []Type {
	var out []Type
	queue := []Type{t}
	for depth := 0; len(queue) > 0 && depth < 16; depth++ {
		var next []Type
		for _, s := range queue {
			if ctor, _ := appliedOf(s); ctor != nil {
				out = append(out, s)
			}
			next = append(next, s.Supertypes()...)
		}
		queue = next
	}
	return out
}

// keepNullableFn keeps a merge of a function with a possibly-null function
// (or null) nullable: the function is assignable to it, but the merge is not
// a callable function.
func keepNullableFn(merged, other Type) Type {
	if fn, ok := merged.(*FunctionType); ok {
		if _, nullable := other.(NullableFunctionType); nullable {
			return NullableFunctionType{Fn: fn}
		}
	}
	return merged
}

func buildSupertypeSet(t Type) map[Type]bool {
	result := map[Type]bool{t: true}
	for _, super := range t.Supertypes() {
		for s := range buildSupertypeSet(super) {
			result[s] = true
		}
	}
	return result
}
