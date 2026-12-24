package hm

import "slices"

// CallRuled is implemented by the host language's types that say, or hold
// function types whose parameters say, how a function may be called beyond
// what its parameters' types do: which of them a call must pass, say. Eq
// ignores such rules, so two types that are equal may still differ in them.
type CallRuled interface {
	Type

	// JoinCallRules returns the type with rules that hold for calls of both
	// its functions and other's, and whether that changed anything. With
	// meet it is the other way around: every call that satisfies the rules
	// of either's functions satisfies the result's. join does the same for
	// the types they are made of, given which of the two it is for each: a
	// function's parameters are the other way around from the function.
	JoinCallRules(other Type, meet bool, join func(t, other Type, meet bool) (Type, bool)) (Type, bool)
}

// Parameters is implemented by the host language's type of a function's
// parameters, if callers may leave some of them to a default.
type Parameters interface {
	Type

	// PassedTo returns what a function taking params is passed when it is
	// called as one with these parameters: these, but null too for one that
	// callers may leave to its default and that has none in params. Which
	// function runs decides its defaults, not the type it is called as. It
	// reports whether that is any different from these parameters.
	PassedTo(params Type) (Type, bool)
}

func passedTo(callers, params Type) (Type, bool) {
	if p, ok := callers.(Parameters); ok {
		return p.PassedTo(params)
	}
	return callers, false
}

// OrNull is the type of a value of t or null.
func OrNull(t Type) Type {
	t = makeNullable(prune(t))
	union, ok := t.(*UnionType)
	if !ok {
		return t
	}
	options := make([]Type, len(union.Options))
	for i, o := range union.Options {
		options[i] = OrNull(o)
	}
	return NewUnionTypeWithSources(options, union.sources)
}

// sameDefaults reports whether functions in a and b, two types that are
// equal, may be called leaving out the same parameters: whether each type's
// functions can stand in for the other's.
func sameDefaults(a, b Type) bool {
	a, b = prune(a), prune(b)
	switch at := a.(type) {
	case NonNullType:
		bt, ok := b.(NonNullType)
		return ok && sameDefaults(at.Type, bt.Type)
	case NullableFunctionType:
		bt, ok := b.(NullableFunctionType)
		return ok && sameDefaults(at.Fn, bt.Fn)
	case *FunctionType:
		bt, ok := b.(*FunctionType)
		if !ok {
			return false
		}
		if at == bt {
			return true
		}
		if _, differ := passedTo(at.arg, bt.arg); differ {
			return false
		}
		if _, differ := passedTo(bt.arg, at.arg); differ {
			return false
		}
		if (at.block == nil) != (bt.block == nil) || at.block != nil && !sameDefaults(at.block, bt.block) {
			return false
		}
		return sameDefaults(at.arg, bt.arg) && sameDefaults(at.ret, bt.ret)
	case *UnionType:
		bt, ok := b.(*UnionType)
		return ok && coversDefaults(at, bt) && coversDefaults(bt, at)
	}
	ats, bts := a.Types(), b.Types()
	if len(ats) != len(bts) {
		// Equal though made differently: neither holds functions.
		return true
	}
	for i, at := range ats {
		if !sameDefaults(at, bts[i]) {
			return false
		}
	}
	return true
}

func coversDefaults(a, b *UnionType) bool {
	for _, o := range a.Options {
		if !slices.ContainsFunc(b.Options, func(p Type) bool { return o.Eq(p) && sameDefaults(o, p) }) {
			return false
		}
	}
	return true
}

// JoinCallRules returns t, a type values of type other are taken as too, with
// call rules that hold for both (see CallRuled). A value of the type may be
// either's function, so a call must satisfy the rules of each. Whichever of
// two types gives a merge its shape, the merge then has the same rules.
func JoinCallRules(t, other Type) Type {
	joined, _ := joinCallRules(t, other, false)
	return joined
}

func joinCallRules(t, other Type, meet bool) (Type, bool) {
	if t == nil || other == nil {
		return t, false
	}
	t, other = prune(t), prune(other)
	bare := other
	if nn, ok := other.(NonNullType); ok {
		bare = prune(nn.Type)
	}
	if from, ok := bare.(*UnionType); ok {
		if meet {
			// t is one of its options already, or fits one.
			return t, false
		}
		if _, both := t.(*UnionType); !both {
			// t takes every option. (If it is a union wrapped in a
			// NonNullType, they are matched up once that is unwrapped.)
			return joinEach(t, from.Options)
		}
		other = bare
	}
	switch tt := t.(type) {
	case NonNullType:
		joined, changed := joinCallRules(tt.Type, other, meet)
		if !changed {
			return t, false
		}
		return NonNullType{Type: joined}, true
	case NullableFunctionType:
		joined, changed := joinCallRules(tt.Fn, other, meet)
		if !changed {
			return t, false
		}
		return NullableFunctionType{Fn: joined.(*FunctionType)}, true
	case *FunctionType:
		return joinFnCallRules(tt, bare, meet)
	case *UnionType:
		if meet {
			return t, false
		}
		return joinUnionCallRules(tt, other)
	}
	if ruled, ok := t.(CallRuled); ok {
		return ruled.JoinCallRules(bare, meet, joinCallRules)
	}
	return joinArgCallRules(t, bare, meet)
}

func joinEach(t Type, others []Type) (Type, bool) {
	changed := false
	for _, other := range others {
		joined, did := joinCallRules(t, other, false)
		t, changed = joined, changed || did
	}
	return t, changed
}

func joinFnCallRules(fn *FunctionType, other Type, meet bool) (Type, bool) {
	if nullable, ok := other.(NullableFunctionType); ok {
		other = nullable.Fn
	}
	from, ok := other.(*FunctionType)
	if !ok || fn == from {
		return fn, false
	}
	arg, argChanged := joinCallRules(fn.arg, from.arg, meet)
	ret, retChanged := joinCallRules(fn.ret, from.ret, meet)
	block, blockChanged := fn.block, false
	if fn.block != nil && from.block != nil {
		// The function calls its block, so what it may be is the other way
		// around, as for a function among its parameters.
		var joined Type
		joined, blockChanged = joinFnCallRules(fn.block, from.block, !meet)
		block = joined.(*FunctionType)
	}
	if !argChanged && !retChanged && !blockChanged {
		return fn, false
	}
	cp := *fn
	cp.arg, cp.ret, cp.block = arg, ret, block
	return &cp, true
}

// joinUnionCallRules joins other's rules, or each of its options' when it is
// a union, to the options of t that take it.
func joinUnionCallRules(t *UnionType, other Type) (Type, bool) {
	from := []Type{other}
	if union, ok := other.(*UnionType); ok {
		from = union.Options
	}
	options, changed := slices.Clone(t.Options), false
	for i := range options {
		for _, o := range from {
			if joined, did := joinInto(options[i], o); did {
				options[i], changed = joined, true
			}
		}
	}
	if !changed {
		return t, false
	}
	return &UnionType{Options: options, sources: t.sources}, true
}

// joinInto joins other's call rules to t's where that makes a type that
// takes the values of both, and reports whether it did and changed t.
func joinInto(t, other Type) (Type, bool) {
	if _, err := assignableAssuming(other, t, false, ignoringDefaults(nil)); err != nil {
		return t, false
	}
	joined, changed := joinCallRules(t, other, false)
	if !changed || !IsSubtypeOf(t, joined) || !IsSubtypeOf(other, joined) {
		return t, false
	}
	return joined, true
}

// joinArgCallRules joins the rules in the arguments of two instances of one
// generic type (see Applied), or of an instance and a type with one among its
// supertypes.
func joinArgCallRules(t, other Type, meet bool) (Type, bool) {
	ctor, args := appliedOf(t)
	reapplied, ok := t.(Reapplied)
	if ctor == nil || len(args) == 0 || !ok {
		return t, false
	}
	otherCtor, otherArgs := appliedOf(other)
	if otherCtor != ctor {
		for _, super := range appliedSupertypes(other) {
			if otherCtor, otherArgs = appliedOf(super); otherCtor == ctor {
				break
			}
		}
	}
	if otherCtor != ctor || len(otherArgs) != len(args) {
		return t, false
	}
	variances, defaults := variancesOf(t), defaultVariancesOf(t)
	joined, changed := make([]Type, len(args)), false
	for i := range args {
		argMeet := meet != consumesArg(variances, defaults, i)
		arg, did := joinCallRules(args[i], otherArgs[i], argMeet)
		joined[i], changed = arg, changed || did
	}
	if !changed {
		return t, false
	}
	return reapplied.Reapply(joined), true
}

// consumesArg reports whether a generic type's instances only consume their
// ith argument, as far as the call rules of its functions go.
func consumesArg(variances, defaults []Variance, i int) bool {
	v := VarianceAt(variances, i)
	if v == Invariant {
		v = VarianceAt(defaults, i)
	}
	return v == Contravariant
}

// DefaultVariant is implemented by applied types (see Applied) that can say
// how an argument they are invariant in may vary all the same, when all that
// differs is which parameters the functions in it have defaults for. Such
// types are equal, and an invariant argument need only be exactly the type it
// is where the instance both produces and consumes it.
type DefaultVariant interface {
	DefaultVariances() []Variance
}

func defaultVariancesOf(t Type) []Variance {
	if v, ok := t.(DefaultVariant); ok {
		return v.DefaultVariances()
	}
	return nil
}

// mergeDefaults merges two types neither of which takes the other's values
// only because their functions have defaults for different parameters: the
// merge has the defaults both have. It is one of the two types otherwise.
func mergeDefaults(current, next Type) (Type, Subs, bool) {
	if !holdsFunction(current) || !holdsFunction(next) {
		return nil, nil, false
	}
	for _, p := range [][2]Type{{current, next}, {next, current}} {
		into, from := p[0], p[1]
		subs, err := assignableAssuming(from, into, false, ignoringDefaults(nil))
		if err != nil {
			continue
		}
		merged := mergeInto(into, from, subs)
		// Ignoring the defaults, it may not take the values of either: a
		// generic type's argument can't be both of two types.
		fits := true
		for _, t := range p {
			s, err := assignable(t.Apply(subs).(Type), merged.Apply(subs).(Type), false)
			if err == nil {
				subs, err = subs.Compose(s)
			}
			if err != nil {
				fits = false
				break
			}
		}
		if fits {
			return merged.Apply(subs).(Type), subs, true
		}
	}
	return nil, nil, false
}

// holdsFunction reports whether t is, or is made of, a function type.
func holdsFunction(t Type) bool {
	t = prune(t)
	switch v := t.(type) {
	case nil:
		return false
	case *FunctionType, NullableFunctionType:
		return true
	case *UnionType:
		return slices.ContainsFunc(v.Options, holdsFunction)
	}
	return slices.ContainsFunc(t.Types(), holdsFunction)
}

// FitsButForDefaults reports whether values of have would be values of want
// if not for a parameter that callers of a function in want may leave out,
// and that the function in have can't do without.
func FitsButForDefaults(have, want Type) bool {
	if IsSubtypeOf(have, want) {
		return false
	}
	_, err := assignableAssuming(have, want, false, ignoringDefaults(nil))
	return err == nil
}
