package hm

import (
	"fmt"
	"reflect"
	"slices"
)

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
	if t1.Eq(t2) {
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
// next, plus any substitutions discovered while merging type variables.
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
		merged := current.Apply(subs).(Type)
		resolvedNext := next.Apply(subs).(Type)
		if _, ok := merged.(NonNullType); ok {
			if _, nextNonNull := resolvedNext.(NonNullType); !nextNonNull {
				merged = makeNullable(merged)
			}
		}
		merged = mergeFunctionEvidence(merged, resolvedNext)
		return merged, subs, nil
	}
	if ce, ok := err.(ConstraintError); ok {
		// A bound failing says more than a common supertype would, and
		// none would satisfy it anyway.
		return nil, nil, ce
	}

	subs, err = assignable(current, next, false)
	if err == nil {
		merged := next.Apply(subs).(Type)
		resolvedCurrent := current.Apply(subs).(Type)
		if _, ok := merged.(NonNullType); ok {
			if _, currentNonNull := resolvedCurrent.(NonNullType); !currentNonNull {
				merged = makeNullable(merged)
			}
		}
		merged = mergeFunctionEvidence(merged, resolvedCurrent)
		return merged, subs, nil
	}
	if ce, ok := err.(ConstraintError); ok {
		return nil, nil, ce
	}

	if common := CommonSupertype(next, current); common != nil {
		return common, NewSubs(), nil
	}
	if common, subs, ok := commonAppliedSupertype(next, current); ok {
		return common, subs, nil
	}

	return nil, nil, UnificationError{Have: next, Want: current}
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
			joined, subs, err := joinArgs(args1, args2, variancesOf(s1))
			if err != nil {
				continue
			}
			if joined == nil {
				return s1.Apply(subs).(Type), subs, true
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

// Reapplied is implemented by applied types (see Applied) that can make
// the instance of their constructor for other arguments, as a join of two
// instances of a covariant type needs.
type Reapplied interface {
	Reapply(args []Type) Type
}

// joinArgs joins two argument lists of one type constructor: an invariant
// pair must be the same type, a covariant one joins to the least type
// taking both, and a contravariant one to whichever of the two takes the
// other. The joined list is nil when it is args1 under subs.
func joinArgs(args1, args2 []Type, variances []Variance) ([]Type, Subs, error) {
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
		switch VarianceAt(variances, i) {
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
		joined[i] = arg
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

// mergeFunctionEvidence keeps the substitutions of either possible
// implementation, even when the functions are reached by indexing a
// collection or selecting a record field. Both sides already have the
// merge's substitution; this walk makes no new type choices.
func mergeFunctionEvidence(merged, other Type) Type {
	if t := withOtherInstances(merged, other); t != nil {
		return t
	}
	return merged
}

// Return nil when nothing changes. Equality ignores instantiations and
// host types need not be comparable, so don't compare the reconstructed
// parts to decide whether to keep them.
func withOtherInstances(merged, other Type) Type {
	if n, ok := other.(NonNullType); ok {
		other = n.Type
	}
	if n, ok := merged.(NonNullType); ok {
		if inner := withOtherInstances(n.Type, other); inner != nil {
			return NonNullType{Type: inner}
		}
		return nil
	}
	if ctor, ok := merged.(Reapplied); ok && reflect.TypeOf(merged) == reflect.TypeOf(other) {
		// As in assignableAssuming, check the applied constructor (a
		// record's field names) as well as the host type (list vs map).
		left, args := appliedOf(merged)
		right, alts := appliedOf(other)
		if left != right {
			return nil
		}
		if left == nil {
			args, alts = merged.Types(), other.Types()
		}
		if len(args) == 0 || len(args) != len(alts) {
			return nil
		}
		var changed []Type
		for i, arg := range args {
			if combined := withOtherInstances(arg, alts[i]); combined != nil {
				if changed == nil {
					changed = append([]Type(nil), args...)
				}
				changed[i] = combined
			}
		}
		if changed != nil {
			return ctor.Reapply(changed)
		}
		return nil
	}
	// A function merged with a possibly-null one remains nullable.
	fn, _ := merged.(*FunctionType)
	nullable := false
	if n, ok := merged.(NullableFunctionType); ok {
		fn, nullable = n.Fn, true
	}
	alt, _ := other.(*FunctionType)
	if n, ok := other.(NullableFunctionType); ok {
		alt, nullable = n.Fn, true
	}
	if fn == nil || alt == nil {
		return nil
	}
	// Repeatedly merging a saved function with itself must not double
	// the evidence on every merge. Dispatch keys on the declaration.
	instances := fn.instances[:len(fn.instances):len(fn.instances)]
	for _, next := range alt.instances {
		if !slices.ContainsFunc(instances, func(i Instantiation) bool { return i.Declaration == next.Declaration }) {
			instances = append(instances, next)
		}
	}
	if len(instances) != len(fn.instances) {
		cp := *fn
		cp.instances = instances
		fn = &cp
	} else if _, alreadyNullable := merged.(NullableFunctionType); alreadyNullable || !nullable {
		return nil
	}
	if nullable {
		return NullableFunctionType{Fn: fn}
	}
	return fn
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
