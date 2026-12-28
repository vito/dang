package dang

import (
	"context"

	"github.com/vito/dang/v2/pkg/hm"
)

// Expected types.
//
// Where a value is checked against a known type, the site hands that type
// down to the parts of the value it reaches (withExpectedType): through
// groups, coercions, blocks' tails, `??` fallbacks, `if`/`case` arms, the
// code a `handle` is around, list/map elements, a record's fields and the
// operands of a list concatenation (`+`). Sites: call and directive
// arguments, typed bindings and field (defaults), reassignments, a
// function's declared result (its body's tail and its `return`s) and a
// block argument's, and a `::` hint. Two sites expect a type only once a
// call's callee says what it returns (resultHint): an `emit`, of what
// values of the type constructor go to there, and the receiver of a method
// returning its receiver's own type, of what is expected of the method's
// call (withReceiverHint). The other operand of a comparison, a `case` value
// pattern against the operand and a `??` fallback only compare with the type
// (withComparedType), so there it decides only bare enum values.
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

	// deferred maps nodes to types expected depending on what type they
	// are: see resultHint.
	deferred map[Node]resultHint

	// soft is set for a site that doesn't check the value against the
	// type, only compares or merges it with one of that type (see
	// withComparedType): its type is a hint for bare enum values only.
	soft bool
}

// resultHint is a type expected of a call that depends on the type its
// callee returns, ret, which isn't known until the callee is: what an
// `emit` goes to depends on the value's type constructor, and a receiver is
// expected to be what its method's result is only when the method returns
// its receiver's type. It returns nil when nothing is expected of that ret.
type resultHint func(ret hm.Type) hm.Type

// lookup returns the type the innermost site requiring one of n expects,
// past sites that only compare n with a type.
func (e *expectedTypes) lookup(n Node) hm.Type {
	for ; e != nil; e = e.parent {
		if t, ok := e.types[n]; ok && !e.soft {
			return t
		}
		if _, ok := e.deferred[n]; ok {
			// Expected only of a call, once its callee's result is known.
			return nil
		}
	}
	return nil
}

// result returns the type the innermost site requiring one of n expects,
// where n is a call whose callee returns ret.
func (e *expectedTypes) result(n Node, ret hm.Type) hm.Type {
	for ; e != nil; e = e.parent {
		if t, ok := e.types[n]; ok && !e.soft {
			return t
		}
		if hint, ok := e.deferred[n]; ok {
			return hint(ret)
		}
	}
	return nil
}

// expects reports whether a site requires something of n.
func (e *expectedTypes) expects(n Node) bool {
	for ; e != nil; e = e.parent {
		if _, ok := e.types[n]; ok && !e.soft {
			return true
		}
		if _, ok := e.deferred[n]; ok {
			return true
		}
	}
	return false
}

// expectedResultOf returns the type expected of the call n where ctx infers
// it, given the type its callee returns, or nil.
func expectedResultOf(ctx context.Context, n Node, ret hm.Type) hm.Type {
	expected, _ := ctx.Value(expectedTypesKey{}).(*expectedTypes)
	return expected.result(n, ret)
}

// withResultHint returns ctx for inferring value where hint says what is
// expected of it (and of each part of it whose type is value's).
func withResultHint(ctx context.Context, value Node, hint resultHint) context.Context {
	deferred := map[Node]resultHint{}
	collectResultHints(value, hint, deferred)
	parent, _ := ctx.Value(expectedTypesKey{}).(*expectedTypes)
	return context.WithValue(ctx, expectedTypesKey{}, &expectedTypes{parent: parent, deferred: deferred})
}

func collectResultHints(value Node, hint resultHint, hints map[Node]resultHint) {
	hints[value] = hint
	switch v := value.(type) {
	case *Grouped:
		collectResultHints(v.Expr, hint, hints)
	case *Coerce:
		collectResultHints(v.Expr, hint, hints)
	case *Block:
		if len(v.Forms) > 0 {
			collectResultHints(v.Forms[len(v.Forms)-1], hint, hints)
		}
	case *Default:
		collectResultHints(v.Right, hint, hints)
	case *Conditional:
		collectResultHints(v.Then, hint, hints)
		if v.Else != nil {
			collectResultHints(v.Else, hint, hints)
		}
	case *Case:
		for _, clause := range v.Clauses {
			if clause.Expr != nil {
				collectResultHints(clause.Expr, hint, hints)
			}
		}
	case *HandleExpr:
		collectResultHints(v.Operand, hint, hints)
	}
}

// withReceiverHint returns ctx for inferring the callee of call, a method
// selected off a receiver (sel), where a type is expected of call: when
// the method returns its receiver's own type (`rescuing(…): Cmd[m]!` on a
// Cmd[m]), the receiver is expected to be of that type as well, so a chain
// `fetch(q).map { … }.rescuing { … }` where a Cmd[Msg!]! is expected maps
// to a Msg!, as `fetch(q).map { … }` alone would.
//
// call is sel itself for a method auto-called (`Box(x).same`): then the
// hint holds only for a method it calls, one taking no argument it needs.
func withReceiverHint(ctx context.Context, call Node, sel *Select) context.Context {
	expected, _ := ctx.Value(expectedTypesKey{}).(*expectedTypes)
	if !expected.expects(call) {
		return ctx
	}
	method := sel.Field.Name
	auto := call == Node(sel)
	return withResultHint(ctx, sel.Receiver, func(ret hm.Type) hm.Type {
		if !returnsReceiver(ret, method) {
			return nil
		}
		if auto && !autoCalls(ret, method) {
			return nil
		}
		// The call's result is of the receiver's type, ret.
		return expected.result(call, ret)
	})
}

// autoCalls reports whether a bare reference to method, of values of type
// t, calls it: it requires no argument (see autoCallFnType).
func autoCalls(t hm.Type, method string) bool {
	inner, _ := stripNonNull(t)
	ty, ok := inner.(*Type)
	if !ok {
		return false
	}
	scheme, _, _ := ty.Origin().declaredMember(method)
	if scheme == nil {
		return false
	}
	mt, _ := scheme.Type()
	_, called, err := autoCallFnType(mt)
	return err == nil && called
}

// returnsReceiver reports whether method, of values of type t, returns
// their own type: declared as the type with its own parameters, `Cmd[m]!`
// on Cmd[m]. Its parameters may only take values of the type's parameters
// from the caller (`rescuing(&f(error: Error!): m)`), never hand them out
// (`peek(&f(x: m): Boolean!)`): what the receiver is expected to be fixes
// them, and a block given one would see the expected type rather than the
// receiver's own.
func returnsReceiver(t hm.Type, method string) bool {
	inner, _ := stripNonNull(t)
	ty, ok := inner.(*Type)
	if !ok {
		return false
	}
	origin := ty.Origin()
	scheme, receiver, typeParams := origin.declaredMember(method)
	if scheme == nil {
		return false
	}
	mt, _ := scheme.Type()
	ft := fnTypeOf(mt)
	if ft == nil {
		return false
	}
	ret, _ := stripNonNull(ft.Ret(false))
	self, ok := ret.(*Type)
	if !ok || !self.Eq(receiver) {
		return false
	}
	params := []hm.Type{ft.Arg()}
	if block := ft.Block(); block != nil {
		params = append(params, block)
	}
	takesOnly := true
	for _, p := range typeParams {
		for _, param := range params {
			// Parameters are contravariant: the caller supplies them.
			variancePositions(param, p, hm.Contravariant, func(u varianceUse) bool {
				if u.pos != hm.Contravariant {
					takesOnly = false
				}
				return takesOnly
			})
		}
	}
	return takesOnly
}

// declaredMember returns the origin t's member as declared, with the type of its
// receiver there and what stands for t's parameters in it, or nil: an extension
// that asks more of them has its own.
func (t *Type) declaredMember(name string) (_ *hm.Scheme, receiver *Type, params []hm.TypeVariable) {
	if x := t.conditional[name]; x != nil {
		return x.frame.vars[name], x.receiver, x.vars
	}
	scheme, _ := t.LocalSchemeOf(name)
	return scheme, t.selfInstance(), t.typeParams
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
	case *HandleExpr:
		collectExpectedTypes(v.Operand, want, types)
	case *Addition:
		// Concatenation: each operand is a list of the elements expected
		// (and non-null, as + requires).
		if _, ok := ListElem(inner); ok {
			collectExpectedTypes(v.Left, hm.NonNullType{Type: inner}, types)
			collectExpectedTypes(v.Right, hm.NonNullType{Type: inner}, types)
		}
	case *List:
		if elem, ok := ListElem(inner); ok {
			for _, el := range v.Elements {
				collectExpectedTypes(el, elem, types)
			}
		}
	case *MapLiteral:
		if elem, ok := MapElem(inner); ok {
			for _, entry := range v.Entries {
				collectExpectedTypes(entry.Value, elem, types)
			}
		}
	case *ObjectLiteral:
		// A record: each field written without a type is expected to be of
		// the record's field of its name. (An input's fields are typed by
		// the input itself: see ObjectLiteral.expectedInput.)
		if rec, ok := inner.(*Type); ok && isRecordModule(rec) {
			for _, field := range v.Fields {
				if field.Value == nil || field.Type_ != nil || field.funDecl() != nil {
					continue
				}
				if ft := memberType(rec, field.Name.Name); ft != nil {
					collectExpectedTypes(field.Value, ft, types)
				}
			}
		}
	}
}

// memberType is the declared type of a member of t, or nil.
func memberType(t *Type, name string) hm.Type {
	if t == nil {
		return nil
	}
	scheme, ok := t.LocalSchemeOf(name)
	if !ok {
		return nil
	}
	mt, _ := scheme.Type()
	return mt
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
		if elem, ok := collectionElem(t); ok {
			walk(elem, depth+1)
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
		case GraphQLListType:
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

// baseType is t past weak variables and non-null.
func baseType(t hm.Type) hm.Type {
	for {
		if t == nil {
			return nil
		}
		t = hm.ResolveWeak(t)
		switch tt := t.(type) {
		case hm.NonNullType:
			t = tt.Type
		default:
			return t
		}
	}
}

// isListType reports whether t is a list, non-null or not.
func isListType(t hm.Type) bool {
	_, ok := ListElem(baseType(t))
	return ok
}
