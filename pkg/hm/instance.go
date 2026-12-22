package hm

import "reflect"

// MatchInstance reads what the flexible variables of pattern stand for in
// actual, a type made from pattern by substituting for them (a call's checked
// signature, from its callee's), calling visit for each occurrence of one
// with the part of actual in its place: `(x: a!): [a!]!` in `(x: Int!):
// [Int!]!` has a stand for Int, twice.
//
// It solves nothing: where the two types differ in shape there is nothing to
// read, and an occurrence is reported as it is found, the result's before
// the block's and the arguments'. Substitution gives every occurrence of a
// variable the same type, so a caller that keeps the first reading keeps
// the only one.
//
// It reports whether actual has pattern's shape wherever pattern holds one
// of those variables. A type that is not an instance of pattern, only a
// supertype of one (what a function is used as, past a conversion nothing
// recorded), may not, or may read one variable differently in two places:
// either says the readings are not what a check of the two types settled
// on, which is then for that check to say.
//
// Rigid and weak variables are not pattern variables: the first stand for
// what an enclosing declaration's caller picked, the second for one type
// wherever they are.
func MatchInstance(pattern, actual Type, visit func(tv TypeVariable, t Type)) bool {
	if pattern == nil || actual == nil {
		return pattern == nil || !holdsPatternVar(pattern)
	}
	pattern, actual = prune(pattern), prune(actual)
	switch p := pattern.(type) {
	case TypeVariable:
		if !p.IsRigid() && !p.IsWeak() {
			visit(p, actual)
		}
		return true
	case NullableTypeVariable:
		if !p.IsRigid() && !p.IsWeak() {
			visit(p.TypeVariable, actual)
		}
		return true
	case NonNullType:
		if a, ok := actual.(NonNullType); ok {
			actual = a.Type
		}
		return MatchInstance(p.Type, actual, visit)
	case NullableFunctionType:
		return MatchInstance(p.Fn, actual, visit)
	case *FunctionType:
		var a *FunctionType
		switch at := actual.(type) {
		case *FunctionType:
			a = at
		case NullableFunctionType:
			a = at.Fn
		}
		if a == nil {
			return !holdsPatternVar(p)
		}
		ok := MatchInstance(p.ret, a.ret, visit)
		if p.block != nil {
			if a.block != nil {
				ok = MatchInstance(p.block, a.block, visit) && ok
			} else if holdsPatternVar(p.block) {
				ok = false
			}
		}
		return MatchInstance(p.arg, a.arg, visit) && ok
	case *UnionType:
		return !holdsPatternVar(p)
	}
	if a, ok := actual.(NonNullType); ok {
		actual = prune(a.Type)
	}
	pctor, pargs := appliedOf(pattern)
	actor, aargs := appliedOf(actual)
	if pctor != nil || actor != nil {
		if pctor != actor {
			return !holdsPatternVar(pattern)
		}
	} else {
		if reflect.TypeOf(pattern) != reflect.TypeOf(actual) {
			return !holdsPatternVar(pattern)
		}
		pargs, aargs = pattern.Types(), actual.Types()
	}
	ok := true
	for i, parg := range pargs {
		if i >= len(aargs) {
			if holdsPatternVar(parg) {
				ok = false
			}
			continue
		}
		ok = MatchInstance(parg, aargs[i], visit) && ok
	}
	return ok
}

// holdsPatternVar reports whether t holds a variable MatchInstance reads.
func holdsPatternVar(t Type) bool {
	if t == nil {
		return false
	}
	for tv := range t.FreeTypeVar() {
		if !tv.IsRigid() && !tv.IsWeak() {
			return true
		}
	}
	return false
}
