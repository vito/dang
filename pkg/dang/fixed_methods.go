package dang

import (
	"fmt"
	"strings"

	"github.com/vito/dang/v2/pkg/hm"
)

// Fixed methods. A method is code its type defines, the same for every value;
// a field is data each value has its own of, and may hold a function. So a
// method can't be assigned, whatever is assigned to it and whatever the value
// is seen as: calls of it, and what the checker works out from its
// declaration (its variance, say, or what it does with the blocks it's
// passed), can count on the declared one. A type whose values are to differ in
// what they do has a block field instead (see FieldDecl.BlockField).

// checkFixedMethodWrite rejects an assignment to a method: `x.m = f`, `self.m
// = f`, or a bare `m = f` in the type's own code. A local named like a method
// shadows it, and is assigned like any other.
func checkFixedMethodWrite(env hm.Env, r *Reassignment) error {
	var owner *Type
	var name string
	switch t := r.Target.(type) {
	case *Symbol:
		name = t.Name
		owner, _ = resolveBinding(env, name).(*Type)
	case *Select:
		typed, ok := t.Receiver.(interface{ GetInferredType() hm.Type })
		if !ok || typed.GetInferredType() == nil {
			return nil
		}
		name = t.Field.Name
		owner, _ = unwrapNonNull(hm.ResolveWeak(typed.GetInferredType())).(*Type)
	}
	if owner == nil {
		return nil
	}
	owner = owner.Origin()
	method, ok := owner.methods[name]
	if !ok {
		return nil
	}
	return NewInferError(fmt.Errorf("cannot assign to %s: %s", strings.TrimSpace(Format(r.Target)), fixedMethodWhy(owner, name, method)), r)
}

// fixedMethodWhy says why owner's method name can't be assigned, and what to
// declare instead for a value to have a function of its own. method is its
// declaration, nil for a builtin's.
func fixedMethodWhy(owner *Type, name string, method *FunDecl) string {
	kind := "method"
	if owner.IsMeta() {
		kind = "static method"
	}
	why := fmt.Sprintf("%s is a %s of %s, whose code is the same for every value", name, kind, owner)
	if method == nil || owner.Kind != ObjectKind || owner.IsMeta() {
		return why
	}
	if scheme, _, _ := owner.declaredMember(name); scheme != nil {
		t, _ := scheme.Type()
		for tv := range t.FreeTypeVar() {
			if !tv.IsRigid() && !tv.IsWeak() {
				return fmt.Sprintf("%s; no field can stand in for it, as each call of %s picks its %s, and a field holds one function, of one type",
					why, name, writtenName(tv))
			}
		}
	}
	field, ok := blockFieldFor(name, method)
	if !ok {
		return why
	}
	advice := fmt.Sprintf("to have each value hold a function of its own, declare a block field, `%s`", field)
	if len(method.Args) == 0 && method.BlockParam == nil && method.Ret != nil {
		advice = fmt.Sprintf("to have each value hold its own, declare a field, `%s: %s`, or a block field, `%s`, for a function",
			name, typeNodeString(method.Ret), field)
	}
	return why + "; " + advice
}

// blockFieldFor writes the block field of method's signature, or reports that
// there is none: a block takes at most one block, and declares no emits.
func blockFieldFor(name string, method *FunDecl) (string, bool) {
	if method.Ret == nil || len(method.Emits) > 0 {
		return "", false
	}
	var args []*FieldDecl
	blocks := 0
	for _, arg := range withBlockParam(method.Args, method.BlockParam) {
		if arg.IsBlockParam {
			blocks++
		}
		// Its name and type, without the documentation.
		args = append(args, &FieldDecl{Name: arg.Name, Type_: arg.Type_, Value: uncoerced(arg.Value), IsBlockParam: arg.IsBlockParam})
	}
	if blocks > 1 {
		return "", false
	}
	field := strings.TrimSpace(Format(&FieldDecl{
		Name:         &Symbol{Name: name},
		Type_:        FunTypeNode{Args: args, Ret: method.Ret},
		Visibility:   PublicVisibility,
		IsBlockParam: true,
		BlockField:   true,
	}))
	// A signature running over several lines (a default's block may) doesn't
	// fit a message.
	return field, !strings.Contains(field, "\n")
}
