package dang

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/vito/dang/v2/pkg/hm"
)

// A @oneOf type is GraphQL's OneOf input object: a type of nullable fields
// of which each value sets exactly one. That makes it a tagged union in
// GraphQL's own terms, each field a variant and its type the variant's
// payload:
//
//	type Msg @oneOf {
//	  add: Boolean
//	  toggle: Int
//	}
//
// A value names its one field, `Msg(toggle: 3)`, and a case on one takes an
// arm per field it handles: `toggle: id => ...` binds the field's value,
// non-null, and `add => ...` ignores it. A case with an arm for every
// field, or an else, is exhaustive.

// hasOneOfDirective reports whether a declaration is marked @oneOf.
func hasOneOfDirective(ds []*DirectiveApplication) bool {
	return slices.ContainsFunc(ds, func(d *DirectiveApplication) bool {
		return d.Scope == nil && d.Name == "oneOf"
	})
}

// declareOneOf checks the declaration of a @oneOf type, whose constructor
// takes params, and records its fields on object.
func (c *ObjectDecl) declareOneOf(object *Type, params []*FieldDecl) error {
	if !hasOneOfDirective(c.Directives) {
		return nil
	}
	if nd := c.findNewConstructor(); nd != nil {
		return NewInferError(fmt.Errorf("@oneOf type %s can't have a new(): a value is made by naming one of its fields", c.Name.Name), nd)
	}
	if len(params) == 0 {
		return NewInferError(fmt.Errorf("@oneOf type %s needs a field: each value sets exactly one", c.Name.Name), c.Name)
	}
	names := make([]string, len(params))
	for i, p := range params {
		names[i] = p.Name.Name
		switch {
		case p.Value != nil:
			return NewInferError(fmt.Errorf("field %s of @oneOf type %s can't have a default: a value sets the one field it names", p.Name.Name, c.Name.Name), p)
		case p.Type_ == nil:
			return NewInferError(fmt.Errorf("field %s of @oneOf type %s needs a type", p.Name.Name, c.Name.Name), p)
		}
		if nn, ok := p.Type_.(NonNullTypeNode); ok {
			return NewInferError(fmt.Errorf("field %s of @oneOf type %s must be nullable, `%s: %s`: a value sets one field, so the others are null", p.Name.Name, c.Name.Name, p.Name.Name, typeNodeString(nn.Elem)), p)
		}
	}
	object.oneOf = names
	return nil
}

// oneOfType returns the @oneOf type t is, or nil.
func oneOfType(t hm.Type) *Type {
	mod, ok := unwrapNonNull(t).(*Type)
	if !ok || mod.oneOf == nil {
		return nil
	}
	return mod
}

// oneOfConstructor returns the @oneOf type ft constructs, or nil.
func oneOfConstructor(ft *hm.FunctionType) *Type {
	if ft == nil {
		return nil
	}
	mod := oneOfType(ft.Ret(false))
	if mod == nil || mod.constructorType != ft {
		return nil
	}
	return mod
}

// checkOneOfCall checks a call of a @oneOf type's constructor: it names
// exactly one field, with a value that isn't null.
func checkOneOfCall(c *FunCall, mod *Type) error {
	example := fmt.Sprintf("`%s(%s: ...)`", mod.Named, mod.oneOf[0])
	if len(c.Args) != 1 {
		return NewInferError(fmt.Errorf("a %s sets exactly one of its fields (%s), named: %s", mod.Named, strings.Join(mod.oneOf, ", "), example), c)
	}
	arg := c.Args[0]
	if arg.Positional {
		return NewInferError(fmt.Errorf("a %s names the field it sets: %s", mod.Named, example), arg.Value)
	}
	value := arg.Value
	if co, ok := value.(*Coerce); ok {
		value = co.Expr
	}
	if t := value.GetInferredType(); t != nil && !isNonNull(t) {
		return NewInferError(fmt.Errorf("%s's %s field is set to a value that may be null (%s): a %s sets exactly one field, so check it for null first", mod.Named, arg.Key, t, mod.Named), arg.Value)
	}
	return nil
}

// oneOfArgsError is the runtime check of a @oneOf type's construction, for a
// constructor called where its arguments aren't known statically: exactly
// one of args isn't null. The JS backend raises the same (see emitFactory).
func oneOfArgsError(mod *Type, args map[string]Value) error {
	set := 0
	for _, name := range mod.oneOf {
		if v, ok := args[name]; ok {
			if _, null := v.(NullValue); !null {
				set++
			}
		}
	}
	if set == 1 {
		return nil
	}
	return fmt.Errorf("%s", oneOfArgsMessage(mod))
}

func oneOfArgsMessage(mod *Type) string {
	return fmt.Sprintf("a %s sets exactly one of its fields (%s)", mod.Named, strings.Join(mod.oneOf, ", "))
}

// oneOfArm resolves a case clause on a @oneOf operand to the field it
// handles and the name it binds the field's value to, if any. The clause is
// parsed as any other: `toggle: id =>` as a type pattern binding toggle,
// `add =>` as a value pattern.
func oneOfArm(mod *Type, clause *CaseClause) (field, bind string, err error) {
	switch {
	case clause.TypePattern != nil && clause.PatternBase == nil && !clause.PatternBang:
		field, bind = clause.Binding, clause.TypePattern.Name
	case !clause.IsTypePattern() && clause.Value != nil:
		sym, ok := unwrapGrouped(clause.Value).(*Symbol)
		if !ok {
			return "", "", NewInferError(fmt.Errorf("a case on a %s takes an arm per field: `%s: value =>` binds its value, `%s =>` ignores it", mod.Named, mod.oneOf[0], mod.oneOf[0]), clause.Value)
		}
		field = sym.Name
	default:
		var at SourceLocatable = clause
		if clause.IsTypePattern() {
			at = clause.patternNode()
		}
		return "", "", NewInferError(fmt.Errorf("a case on a %s takes an arm per field: `%s: value =>` binds its value, `%s =>` ignores it", mod.Named, mod.oneOf[0], mod.oneOf[0]), at)
	}
	if !slices.Contains(mod.oneOf, field) {
		var at SourceLocatable = clause
		if clause.Value != nil {
			at = clause.Value
		}
		return "", "", NewInferError(withSuggestions(fmt.Sprintf("%s has no field %s; its fields are %s", mod.Named, field, joinProse(mod.oneOf, "and")), field, mod.oneOf), at)
	}
	return field, bind, nil
}

// inferOneOfArm checks a case clause on mod, a @oneOf operand, after the
// arms handling seen, and returns the type its body is checked with in
// scope: the env the arm's binding, if any, is added to.
func inferOneOfArm(ctx context.Context, env hm.Env, mod *Type, clause *CaseClause, seen map[string]*CaseClause) (hm.Env, error) {
	field, bind, err := oneOfArm(mod, clause)
	if err != nil {
		return nil, err
	}
	if prev, ok := seen[field]; ok {
		return nil, NewInferError(fmt.Errorf("unreachable clause: the clause on line %d already handles %s", prev.Loc.Line, field), clause)
	}
	seen[field] = clause
	clause.oneOfField, clause.oneOfBind = field, bind
	if bind == "" {
		return env, nil
	}
	scheme, ok := mod.SchemeOf(field)
	if !ok {
		return nil, NewInferError(fmt.Errorf("%s has no field %s", mod.Named, field), clause)
	}
	t, _ := scheme.Type()
	return env.Clone().Add(bind, hm.NewScheme(nil, hm.NonNull(unwrapNonNull(t)))), nil
}

// evalOneOfArm reports whether a case clause on a @oneOf value takes val,
// and the scope its body runs in.
func evalOneOfArm(ctx context.Context, scope ValueScope, clause *CaseClause, val Value) (ValueScope, bool, error) {
	obj, ok := val.(*Object)
	if !ok {
		return nil, false, fmt.Errorf("case on a @oneOf value: got %T", val)
	}
	v, found, err := obj.Lookup(ctx, clause.oneOfField)
	if err != nil {
		return nil, false, err
	}
	if _, null := v.(NullValue); !found || null {
		return nil, false, nil
	}
	child := scope.Derive(false)
	if clause.oneOfBind != "" {
		child.Bind(clause.oneOfBind, v, PrivateVisibility)
	}
	return child, true, nil
}
