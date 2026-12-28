package dang

import (
	"context"
	"fmt"
	"slices"

	"github.com/vito/dang/v2/pkg/hm"
)

// Types that capture type variables.
//
// A type declared where a generic declaration's type variables are in scope
// (in a generic function's body, or in a generic type's body or methods)
// may use them: `type T { item: a! }` in `f[a]`. Its name doesn't say so,
// unlike a record's type, whose fields are part of it (see record_type.go),
// so nothing that substitutes or compares types tells the T of one call
// from another's. It is nonetheless a different type for each choice of the
// variables: a T made by `f("s")` holds a String! where one made by `f(1)`
// holds an Int!.
//
// Such a type *captures* every rigid variable in scope at its declaration
// (Type.captured), whether or not its members mention one: its methods
// close over the call's values all the same, and what a member is typed as
// may not be known when the question is asked (an unannotated field's is
// whatever its uses pin down). Enums are the exception: an enum's values
// hold nothing.
//
// A value of a capturing type must stay with the choice of variables that
// made it. Four checks keep it there, each rejecting a program rather
// than guessing, since values don't say which call they were made in, nor
// do their type arguments (see instances.go):
//
//   - A binding declared where a captured variable is out of scope can't
//     hold the type, as it can't hold the variable itself: hm.CommitWeak
//     refuses to pin a binding's unknown type to one (hm.Capturing). Nor
//     can a generic type's own field hold a type capturing its
//     parameters, declared in its body or methods: the field's type is
//     read for each instance's arguments, which reaches a `[t!]!` but not
//     a type that captures t (FieldDecl.fieldTypeParams).
//   - A member of a generic type whose type holds one capturing the
//     type's parameters (a method taking or returning a type declared in
//     its body, that type's constructor) is read only through the type's
//     own instance, `Box[t]` in Box's code: through any other it has no
//     type (foreignMemberType).
//   - A type pattern can't take a capturing type's values out of an
//     operand whose type doesn't capture as much: an interface declared
//     outside the function, which a value made by another call may have
//     been kept as (checkPatternCaptures).
//   - An interface doesn't take, by its shape alone, the values of another
//     interface that captures less than it does: they may be of a type
//     made for another choice, which a pattern on the first would then
//     take for its own (structuralMismatch).
//
// Everything else follows from where a type's name can be written: a
// function's signature can't name a type declared in its own body, so a
// value of one leaves a call only as a supertype declared outside (which
// the pattern check answers for) or through a binding (the first check).
// A generic type's method signatures can name the types declared in its
// body, which is what the second check is for; its fields, its new() and
// its `implements` clause can't.

var _ hm.Capturing = (*Type)(nil)

// capture records the rigid variables in scope in ctx, where t is declared,
// as captured by t (see above).
func (t *Type) capture(ctx context.Context) {
	if t.Kind == EnumKind {
		return
	}
	for _, rv := range rigidVars(ctx) {
		if t.captured.Contains(rv.tv) {
			continue
		}
		if t.captured == nil {
			t.captured = hm.NewTypeVarSet()
		}
		t.captured.Add(rv.tv)
	}
}

// CapturedTypeVars implements hm.Capturing: the rigid variables in scope
// where t, or the type it is an instance, a projection or the name of, was
// declared.
func (t *Type) CapturedTypeVars() hm.TypeVarSet {
	if t.metaOf != nil {
		t = t.metaOf
	}
	return canonicalModule(t).Origin().captured
}

// capturedIn returns the rigid variables the types within t capture: its
// own, and those of the types among its arguments, elements and fields.
func capturedIn(t hm.Type) hm.TypeVarSet {
	var vars hm.TypeVarSet
	hm.Captured(t, func(_ hm.Type, tv hm.TypeVariable) bool {
		if vars == nil {
			vars = hm.NewTypeVarSet()
		}
		vars.Add(tv)
		return true
	})
	return vars
}

// missingCapture returns a rigid variable want captures and have doesn't,
// the same one each time, or nil: when there is none, a value typed have
// was made for the choice of variables that want is read for.
func missingCapture(have, want hm.Type) *hm.TypeVariable {
	need := capturedIn(want)
	if len(need) == 0 {
		return nil
	}
	has := capturedIn(have)
	var missing *hm.TypeVariable
	for tv := range need {
		if !has.Contains(tv) && (missing == nil || tv < *missing) {
			least := tv
			missing = &least
		}
	}
	return missing
}

// checkPatternCaptures rejects a type pattern on a type that captures type
// variables (see above) where the operand's type doesn't say its values of
// that type were made for the same choice of them. A value matches by its
// own type, whichever call made it, so `t: T! =>` on an interface declared
// outside T's generic function would take a T that an earlier call kept as
// one, and read its fields as this call's types.
//
// operands lists the types the operand's values may have where the pattern
// is tried (see patternOperandLeaves). A list, map or record pattern holds
// to the same rule for what it holds, as in checkPatternArgsDetermined.
func checkPatternCaptures(pattern hm.Type, operands []hm.Type) error {
	if opts, ok := unionOptions(pattern); ok {
		for _, p := range opts {
			if err := checkPatternCaptures(p, operands); err != nil {
				return err
			}
		}
		return nil
	}
	if elem, ok := listElementTarget(pattern); ok {
		return checkElementPatternCaptures(elem, operands, listElementTarget)
	}
	if val, ok := MapElem(pattern); ok {
		return checkElementPatternCaptures(val, operands, MapElem)
	}
	pmod, ok := unwrapNonNull(pattern).(*Type)
	if !ok {
		return nil
	}
	if isRecordModule(pmod) {
		want := canonicalModule(pmod).AsRecord().Fields
		for _, o := range operands {
			var have []Keyed[*hm.Scheme]
			if om, ok := unwrapNonNull(o).(*Type); ok && isRecordModule(om) {
				// Only a record of the pattern's fields can match it.
				have = canonicalModule(om).AsRecord().Fields
				if !slices.EqualFunc(want, have, func(w, h Keyed[*hm.Scheme]) bool { return w.Key == h.Key }) {
					continue
				}
			} else if !isVarOperand(o) {
				continue
			}
			for i := range want {
				wt, mono := want[i].Value.Type()
				if !mono {
					continue
				}
				// A value of a type variable may be a record of any fields.
				ht := o
				if have != nil {
					if ht, mono = have[i].Value.Type(); !mono {
						continue
					}
				}
				if err := checkPatternCaptures(wt, patternOperandLeaves(ht)); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if len(capturedIn(pattern)) == 0 {
		return nil
	}
	for _, o := range operands {
		if !mayHoldValueOf(o, pmod) {
			continue
		}
		missing := missingCapture(o, pattern)
		if missing == nil {
			continue
		}
		// Name the type that captures it: the pattern's own, or one of
		// its arguments.
		captor := hm.Type(pmod)
		hm.Captured(pattern, func(by hm.Type, tv hm.TypeVariable) bool {
			if tv == *missing {
				captor = by
				return false
			}
			return true
		})
		return fmt.Errorf("pattern %s can't be told apart from other %s values: %s is declared in the scope of %s, so it is a different type for each %s, and a value of type %s may be one made for another: values don't carry which",
			pattern, captor, captor, capturedVarOwner(*missing), writtenName(*missing), unwrapNonNull(o))
	}
	return nil
}

// foreignMemberType is what a member of a generic type reads as through an
// instance for other arguments than its own parameters (a Box[Int!]'s, in
// Box[t]'s code or anywhere outside it), when its type holds a type that
// captures the generic type's parameters: a method returning a type
// declared in the generic type's body, or that type's own constructor.
//
// An instance reads its origin's members with its arguments in place of
// the parameters (Type.instScheme), which reaches the parameters a member's
// type mentions but not the ones a type it names captures: `wrap: T!`
// would be the same T for a Box[Int!] as for the Box[String!] whose code
// reads it, whose T holds a String!. There is no type to give such a
// member there, so it has this one, which is no type a value can be used
// as: reading it is an error (foreignMemberError), and whatever reads it
// some other way gets a type that fits nothing.
type foreignMemberType struct {
	// instance is the instance read through, and member the member's type
	// as its origin declares it.
	instance *Type
	member   hm.Type
	// captor is the type within member that captures param, a parameter
	// of instance's origin that instance has another type for.
	captor hm.Type
	param  hm.TypeVariable
}

var _ hm.Type = foreignMemberType{}

func (f foreignMemberType) Name() string                                  { return f.String() }
func (f foreignMemberType) Apply(hm.Subs) hm.Substitutable                { return f }
func (f foreignMemberType) FreeTypeVar() hm.TypeVarSet                    { return nil }
func (f foreignMemberType) Normalize(_, _ hm.TypeVarSet) (hm.Type, error) { return f, nil }
func (f foreignMemberType) Types() hm.Types                               { return nil }
func (f foreignMemberType) Supertypes() []hm.Type                         { return nil }

func (f foreignMemberType) String() string {
	return fmt.Sprintf("%s (of %s)", f.member, f.instance)
}

func (f foreignMemberType) Eq(other hm.Type) bool {
	o, ok := other.(foreignMemberType)
	return ok && o.instance == f.instance && o.member.Eq(f.member) && f.member.Eq(o.member)
}

// foreignMember reports whether s, a member scheme of the origin of the
// instance t, has no type there (see foreignMemberType), and the type it
// reads as instead.
func (t *Type) foreignMember(s *hm.Scheme) (foreignMemberType, bool) {
	origin := t.origin
	member, _ := s.Type()
	if origin == nil || member == nil {
		return foreignMemberType{}, false
	}
	var found foreignMemberType
	foreign := false
	hm.Captured(member, func(by hm.Type, tv hm.TypeVariable) bool {
		i := slices.Index(origin.typeParams, tv)
		if i < 0 || i >= len(t.typeArgs) {
			return true
		}
		if p, j, ok := origin.paramOf(hm.ResolveWeak(t.typeArgs[i])); ok && i == j && p == tv {
			// The type's own instance: its parameter stands for itself.
			return true
		}
		if !foreign || tv < found.param {
			found = foreignMemberType{instance: t, member: member, captor: by, param: tv}
			foreign = true
		}
		return true
	})
	return found, foreign
}

// foreignMemberError reports reading the member name where its type t is a
// foreignMemberType, or nil where it isn't.
func foreignMemberError(name string, t hm.Type) error {
	f, ok := t.(foreignMemberType)
	if !ok {
		return nil
	}
	origin := f.instance.Origin()
	return fmt.Errorf("cannot use %q of %s here: its type %s holds %s, which is declared in the scope of %s, so it is a different type for each %s: only %s's own code can use it, on %s",
		name, withArticle(f.instance.String()), f.member, f.captor, capturedVarOwner(f.param), writtenName(f.param), origin, withArticle(origin.selfInstance().String()))
}

// capturedVarOwner says whose a captured rigid variable is, for an error:
// `f's type parameter a`.
func capturedVarOwner(tv hm.TypeVariable) string {
	if owner, ok := ownerOf(tv); ok {
		return owner
	}
	return fmt.Sprintf("a generic declaration's %s", writtenName(tv))
}

// checkElementPatternCaptures checks elem, the element pattern of a list or
// map pattern, against the elements of each of the operands that elementOf
// says is such a list or map (see checkPatternCaptures).
func checkElementPatternCaptures(elem hm.Type, operands []hm.Type, elementOf func(hm.Type) (hm.Type, bool)) error {
	for _, o := range operands {
		oe, ok := elementOf(o)
		if !ok {
			if !isVarOperand(o) {
				continue
			}
			// A value of a type variable may hold elements of any type.
			oe = o
		}
		if err := checkPatternCaptures(elem, patternOperandLeaves(oe)); err != nil {
			return err
		}
	}
	return nil
}

// isVarOperand reports whether t, an operand's type or part of one, is a
// type variable, nullable or not: a type that says nothing of its values.
func isVarOperand(t hm.Type) bool {
	return isTypeVar(hm.ResolveWeak(unwrapNonNull(t)))
}

// mayHoldValueOf reports whether a value of the operand option o may be a
// value of the named type pattern, as far as matching by the value's own
// type goes. It errs on the side of yes: only two types that each have
// values of their own and nothing else's (objects, scalars, enums) and
// aren't the same one are known to share none.
func mayHoldValueOf(o hm.Type, pattern *Type) bool {
	if isVarOperand(o) {
		return true
	}
	om, ok := hm.ResolveWeak(unwrapNonNull(o)).(*Type)
	if !ok || isRecordModule(om) {
		return false
	}
	om, pattern = canonicalModule(om), canonicalModule(pattern)
	if pattern.Kind == UnionKind && pattern.SourceSchema == nil {
		// A union's values are its members'.
		return slices.ContainsFunc(pattern.GetMembers(), func(m TypeScope) bool {
			mm, ok := m.(*Type)
			return !ok || mayHoldValueOf(o, mm)
		})
	}
	if isOpenKind(om) || isOpenKind(pattern) {
		return true
	}
	return om.Origin() == pattern.Origin()
}

// isOpenKind reports whether t's values are other types' values: an
// interface's or a union's.
func isOpenKind(t *Type) bool {
	return t.Kind == InterfaceKind || t.Kind == UnionKind
}

// State the runtime keeps once per declared type.
//
// A type's statics (`self { }`) and a scalar's methods and new() hook hang
// off the one *Type (SetStatics, SetScalarMethods, SetScalarHook). A type
// declared in a generic type's body or methods is declared again for every
// instance, and by every call of the method, so each evaluation overwrites
// what the others, still alive, go on to read. Between two instances for
// the same arguments that is a wrong value. Between a Host[Int!] and a
// Host[String!] it is a value of the wrong type: each instance's code is
// checked against its own `t`, and reads what the other's stored.
//
// No rule about where values go catches this: nothing leaves its instance.
// So until the runtime keeps that state per evaluation, a type declared in
// the scope of a generic type's parameter can have none (sharedStateError).
// A generic function's local types have the same fault, as plain functions'
// do in values only; those forms were accepted before generic types
// existed and are left as they were.

// enclosingTypeParam returns the innermost parameter of a generic type in
// scope in ctx: of a type whose body or methods ctx is written in. A type's
// own statics are out of its parameters' scope (withoutTypeDeclParams).
func enclosingTypeParam(ctx context.Context) (rigidVar, bool) {
	vars := rigidVars(ctx)
	for i := len(vars) - 1; i >= 0; i-- {
		if vars[i].ofType {
			return vars[i], true
		}
	}
	return rigidVar{}, false
}

// sharedStateError refuses a declaration of t, in ctx, that has state the
// runtime would share between a generic type's instances (see above): has
// names what t declares (`a self { } block`) and state what would be shared
// (`statics`). It is nil where no generic type's parameter is in scope.
func sharedStateError(ctx context.Context, t *Type, has, state string) error {
	rv, ok := enclosingTypeParam(ctx)
	if !ok {
		return nil
	}
	return fmt.Errorf("%s can't have %s: it is declared in the scope of %s, so it is a different type for each %s, but its %s would be shared by them all; declare %s outside %s",
		t.Named, has, capturedVarOwner(rv.tv), rv.letter, state, t.Named, rv.owner)
}
