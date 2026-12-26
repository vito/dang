package hm

import "slices"

// CallRuled is implemented by the host language's types that say, or hold
// function types whose parameters say, how a function may be called beyond
// what its parameters' types do: which of them a call must pass, say. Eq
// ignores such rules, so two types that are equal may still differ in them.
type CallRuled interface {
	Type

	// JoinCallRules returns the type with rules that hold for calls of both
	// its functions and other's, and whether that changed anything. join does
	// the same for the types they are made of.
	JoinCallRules(other Type, join func(t, other Type) (Type, bool)) (Type, bool)
}

// JoinableEffect is implemented by the host language's effects that say what a
// call may pass for a function's parameters. Eq ignores effects as it does the
// rules of CallRuled, so they are joined with those.
type JoinableEffect interface {
	Effect

	// JoinEffect returns the effect of what may have either this effect or
	// other (nil for none), and whether that differs from this one.
	JoinEffect(other Effect) (Effect, bool)
}

// joinEffects joins the effects of two functions a value may be either of.
func joinEffects(e, other Effect) (Effect, bool) {
	if j, ok := e.(JoinableEffect); ok {
		return j.JoinEffect(other)
	}
	if j, ok := other.(JoinableEffect); ok {
		joined, _ := j.JoinEffect(e)
		return joined, true
	}
	return e, false
}

// JoinCallRules returns t, a type values of type other are taken as too, with
// call rules that hold for both (see CallRuled and JoinableEffect). A value of
// the type may be either's function, so a call must satisfy the rules of each.
// Whichever of two types gives a merge its shape, the merge then has the same
// rules.
func JoinCallRules(t, other Type) Type {
	joined, _ := joinCallRules(t, other)
	return joined
}

func joinCallRules(t, other Type) (Type, bool) {
	if t == nil || other == nil {
		return t, false
	}
	t, other = prune(t), prune(other)
	bare := other
	if nn, ok := other.(NonNullType); ok {
		bare = prune(nn.Type)
	}
	if from, ok := bare.(*UnionType); ok {
		if _, both := t.(*UnionType); !both {
			// t takes every option. (If it is a union wrapped in a
			// NonNullType, they are matched up once that is unwrapped.)
			return joinEach(t, from.Options)
		}
		other = bare
	}
	switch tt := t.(type) {
	case NonNullType:
		joined, changed := joinCallRules(tt.Type, other)
		if !changed {
			return t, false
		}
		return NonNullType{Type: joined}, true
	case NullableFunctionType:
		joined, changed := joinCallRules(tt.Fn, other)
		if !changed {
			return t, false
		}
		return NullableFunctionType{Fn: joined.(*FunctionType)}, true
	case *FunctionType:
		return joinFnCallRules(tt, bare)
	case *UnionType:
		return joinUnionCallRules(tt, other)
	}
	if ruled, ok := t.(CallRuled); ok {
		return ruled.JoinCallRules(bare, joinCallRules)
	}
	return joinArgCallRules(t, bare)
}

func joinEach(t Type, others []Type) (Type, bool) {
	changed := false
	for _, other := range others {
		joined, did := joinCallRules(t, other)
		t, changed = joined, changed || did
	}
	return t, changed
}

func joinFnCallRules(fn *FunctionType, other Type) (Type, bool) {
	if nullable, ok := other.(NullableFunctionType); ok {
		other = nullable.Fn
	}
	from, ok := other.(*FunctionType)
	if !ok || fn == from {
		return fn, false
	}
	arg, argChanged := joinCallRules(fn.arg, from.arg)
	ret, retChanged := joinCallRules(fn.ret, from.ret)
	block, blockChanged := fn.block, false
	if fn.block != nil && from.block != nil {
		var joined Type
		joined, blockChanged = joinFnCallRules(fn.block, from.block)
		block = joined.(*FunctionType)
	}
	effect, effectChanged := joinEffects(fn.effect, from.effect)
	if !argChanged && !retChanged && !blockChanged && !effectChanged {
		return fn, false
	}
	cp := *fn
	cp.arg, cp.ret, cp.block, cp.effect = arg, ret, block, effect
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
	for i, option := range options {
		for _, o := range from {
			if IsSubtypeOf(o, option) {
				joined, did := joinCallRules(options[i], o)
				options[i], changed = joined, changed || did
			}
		}
	}
	if !changed {
		return t, false
	}
	return &UnionType{Options: options, sources: t.sources}, true
}

// joinArgCallRules joins the rules in the arguments of two instances of one
// generic type (see Applied), or of an instance and a type with one among its
// supertypes.
func joinArgCallRules(t, other Type) (Type, bool) {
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
	joined, changed := make([]Type, len(args)), false
	for i := range args {
		arg, did := joinCallRules(args[i], otherArgs[i])
		joined[i], changed = arg, changed || did
	}
	if !changed {
		return t, false
	}
	return reapplied.Reapply(joined), true
}
