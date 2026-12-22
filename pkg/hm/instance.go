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
// the only one; a type that is only a supertype of an instance (what a
// function is used as, past a conversion nothing recorded) can read
// differently in its arguments, and there the result's reading is the one
// that holds for every value the function returns.
//
// Rigid and weak variables are not pattern variables: the first stand for
// what an enclosing declaration's caller picked, the second for one type
// wherever they are.
func MatchInstance(pattern, actual Type, visit func(tv TypeVariable, t Type)) {
	if pattern == nil || actual == nil {
		return
	}
	pattern, actual = prune(pattern), prune(actual)
	switch p := pattern.(type) {
	case TypeVariable:
		if !p.IsRigid() && !p.IsWeak() {
			visit(p, actual)
		}
		return
	case NullableTypeVariable:
		if !p.IsRigid() && !p.IsWeak() {
			visit(p.TypeVariable, actual)
		}
		return
	case NonNullType:
		if a, ok := actual.(NonNullType); ok {
			actual = a.Type
		}
		MatchInstance(p.Type, actual, visit)
		return
	case NullableFunctionType:
		MatchInstance(p.Fn, actual, visit)
		return
	case *FunctionType:
		var a *FunctionType
		switch at := actual.(type) {
		case *FunctionType:
			a = at
		case NullableFunctionType:
			a = at.Fn
		}
		if a == nil {
			return
		}
		MatchInstance(p.ret, a.ret, visit)
		if p.block != nil && a.block != nil {
			MatchInstance(p.block, a.block, visit)
		}
		MatchInstance(p.arg, a.arg, visit)
		return
	case *UnionType:
		return
	}
	if a, ok := actual.(NonNullType); ok {
		actual = prune(a.Type)
	}
	pctor, pargs := appliedOf(pattern)
	actor, aargs := appliedOf(actual)
	if pctor != nil || actor != nil {
		if pctor != actor {
			return
		}
	} else {
		if reflect.TypeOf(pattern) != reflect.TypeOf(actual) {
			return
		}
		pargs, aargs = pattern.Types(), actual.Types()
	}
	for i := 0; i < len(pargs) && i < len(aargs); i++ {
		MatchInstance(pargs[i], aargs[i], visit)
	}
}
