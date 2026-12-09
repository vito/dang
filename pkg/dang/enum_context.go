package dang

import (
	"context"
	"fmt"
	"strings"

	"github.com/vito/dang/v2/pkg/hm"
)

// Contextual enum values.
//
// A bare name where an enum is expected names that enum's value of the same
// name: with `paint(c: Color!)`, `paint(RED)` is `paint(Color.RED)`. The
// expected type comes from the sites a string literal is checked against an
// enum (checkLiterals): a call or directive argument, a typed binding or
// field (default), a reassignment, a function's declared result (its body's
// tail and its `return`s), a list or map element of those, the other operand
// of a comparison, and a `case` value pattern against the operand.
//
// The site hands the expected type down (withExpectedEnums) to the bare
// names in the value, following groups, blocks' tails, `??` fallbacks,
// `if`/`case` arms and list/map elements. Symbol.Infer then resolves one to
// the enum unless a binding of the name wins (boundUnambiguously): code's
// own bindings and an unambiguous import of a non-enum value do; builtins,
// another enum's imported value and ambiguous names don't. The resolution
// is recorded on the Symbol
// (enumValue), and evaluation produces exactly that value, never looking the
// name up, so the two can't disagree.

type expectedEnumsKey struct{}

// expectedEnums maps the bare names a site expects an enum for to that enum,
// layered over the enclosing sites'.
type expectedEnums struct {
	parent *expectedEnums
	syms   map[*Symbol]*Type
}

func (e *expectedEnums) lookup(s *Symbol) *Type {
	for ; e != nil; e = e.parent {
		if enum, ok := e.syms[s]; ok {
			return enum
		}
	}
	return nil
}

// withExpectedEnums returns ctx for inferring value where a want is
// expected: each bare name in value that want's enum (at that position)
// has a value for may resolve to it.
func withExpectedEnums(ctx context.Context, value Node, want hm.Type) context.Context {
	if value == nil || want == nil {
		return ctx
	}
	syms := map[*Symbol]*Type{}
	collectExpectedEnums(value, want, syms)
	if len(syms) == 0 {
		return ctx
	}
	parent, _ := ctx.Value(expectedEnumsKey{}).(*expectedEnums)
	return context.WithValue(ctx, expectedEnumsKey{}, &expectedEnums{parent: parent, syms: syms})
}

func collectExpectedEnums(value Node, want hm.Type, syms map[*Symbol]*Type) {
	want = hm.ResolveWeak(want)
	if nn, ok := want.(hm.NonNullType); ok {
		want = nn.Type
	}
	switch v := value.(type) {
	case *Grouped:
		collectExpectedEnums(v.Expr, want, syms)
	case *Coerce:
		collectExpectedEnums(v.Expr, want, syms)
	case *Block:
		if len(v.Forms) > 0 {
			collectExpectedEnums(v.Forms[len(v.Forms)-1], want, syms)
		}
	case *Default:
		collectExpectedEnums(v.Right, want, syms)
	case *Conditional:
		collectExpectedEnums(v.Then, want, syms)
		if v.Else != nil {
			collectExpectedEnums(v.Else, want, syms)
		}
	case *Case:
		for _, clause := range v.Clauses {
			if clause.Expr != nil {
				collectExpectedEnums(clause.Expr, want, syms)
			}
		}
	case *List:
		if lt, ok := want.(ListType); ok {
			for _, el := range v.Elements {
				collectExpectedEnums(el, lt.Type, syms)
			}
		}
	case *MapLiteral:
		if mt, ok := want.(MapType); ok {
			for _, entry := range v.Entries {
				collectExpectedEnums(entry.Value, mt.Type, syms)
			}
		}
	case *Symbol:
		if enum := expectedEnum(want); enum != nil && isUnqualifiedEnumValue(v.Name) {
			syms[v] = enum
		}
	}
}

// expectedEnum returns the enum t is (nullable or not), or nil.
func expectedEnum(t hm.Type) *Type {
	t = hm.ResolveWeak(t)
	if nn, ok := t.(hm.NonNullType); ok {
		t = nn.Type
	}
	if enum, ok := t.(*Type); ok && enum.Kind == EnumKind && !enum.IsMeta() {
		return enum
	}
	return nil
}

// contextualEnum returns the enum the bare name s resolves to in env: the
// one its site expects, when s is not otherwise bound there or is
// ambiguous. A name bound nowhere that the enum has no value for, but which
// is spelled like one of them, is an error naming the values it may mean.
func contextualEnum(ctx context.Context, env hm.Env, s *Symbol) (*Type, error) {
	expected, _ := ctx.Value(expectedEnumsKey{}).(*expectedEnums)
	enum := expected.lookup(s)
	if enum == nil || boundUnambiguously(env, s.Name) {
		return nil, nil
	}
	if !enumHasValue(enum, s.Name) {
		if _, found := env.SchemeOf(s.Name); found {
			// Ambiguous, or a builtin: reported as such.
			return nil, nil
		}
		if len(similarNames(s.Name, enumValueNames(enum))) > 0 {
			return nil, notEnumValueError(s.Name, enum)
		}
		if looksLikeEnumValue(s.Name) && len(similarNames(s.Name, namesInScope(ctx, env))) == 0 {
			return nil, notEnumValueError(s.Name, enum)
		}
		// Most likely a misspelled variable: an ordinary not-found error,
		// suggesting the bindings spelled like it.
		return nil, nil
	}
	return enum, nil
}

// looksLikeEnumValue reports whether name is spelled like an enum value
// conventionally is, in capitals.
func looksLikeEnumValue(name string) bool {
	return strings.ToUpper(name) == name && strings.ToLower(name) != name
}

// boundUnambiguously reports whether name has a binding in env that wins
// over an expected enum's value of that name: the innermost binding of it,
// unless that is two imports' unqualified names (ambiguous), an imported
// enum's value (the expected enum's own value is the same one, and another
// enum's never wins over it), a builtin, or an import's namespace (such as
// the builtin import JSON). So only code's own bindings and unambiguous
// unqualified imports of other values shadow an enum value.
func boundUnambiguously(env hm.Env, name string) bool {
	scope, origin, found := innermostBinding(env, name)
	if !found || isPreludeScope(scope) {
		return false
	}
	if origin.Kind == BindingOriginImport && (origin.Qualified || isImportedEnumValue(origin)) {
		return false
	}
	return len(origin.ConflictingImports()) == 0
}

// isImportedEnumValue reports whether origin is that of an imported enum's
// value bound unqualified: every provider is an enum (see
// enumValueProvider).
func isImportedEnumValue(origin BindingOrigin) bool {
	if !origin.IsUnqualifiedImport() || len(origin.ImportNames) == 0 {
		return false
	}
	for _, provider := range origin.ImportNames {
		if !strings.Contains(provider, ".") {
			return false
		}
	}
	return true
}

// shadowsImports reports whether the binding a bare name resolves to in env
// is the code's own, not an import's, so no import ambiguity concerns it.
// (A type's frame merges the conflicts of the scope it is declared in, which
// its own fields shadow.)
func shadowsImports(env hm.Env, name string) bool {
	scope, origin, found := innermostBinding(env, name)
	return found && !isPreludeScope(scope) && origin.Kind == BindingOriginLocal
}

// isPreludeScope reports whether scope holds builtins: Go-native ones
// (Prelude) or the Dang-source prelude's declarations.
func isPreludeScope(scope TypeScope) bool {
	if scope == nil {
		return false
	}
	return scope == TypeScope(Prelude) || (preludeModule != nil && scope == TypeScope(preludeModule))
}

// innermostBinding finds the scope whose own binding of name a lookup in
// env resolves to, and that binding's origin.
func innermostBinding(env hm.Env, name string) (TypeScope, BindingOrigin, bool) {
	for depth := 0; env != nil && depth < 1024; depth++ {
		switch e := env.(type) {
		case *OverlayTypeScope:
			if _, found := e.primary.SchemeOf(name); found {
				env = e.primary
			} else {
				env = e.lexical
			}
		case *Type:
			if _, found := e.LocalSchemeOf(name); found {
				origin, _ := e.LocalValueOrigin(name)
				return e, origin, true
			}
			if e.Parent == nil {
				return nil, BindingOrigin{}, false
			}
			env = e.Parent
		case TypeScope:
			if _, found := e.LocalSchemeOf(name); found {
				origin, _ := e.LocalValueOrigin(name)
				return e, origin, true
			}
			_, found := e.SchemeOf(name)
			return e, BindingOrigin{}, found
		default:
			_, found := env.SchemeOf(name)
			return nil, BindingOrigin{}, found
		}
	}
	return nil, BindingOrigin{}, false
}

// inferComparisonOperands infers a comparison's operands, each with the
// other's type expected of it, so a bare enum value compares with a value
// of its enum on either side: a bare name that is not otherwise bound is
// inferred after the other operand.
func inferComparisonOperands(ctx context.Context, env hm.Env, fresh hm.Fresher, left, right Node) (hm.Type, hm.Type, error) {
	// A function compared with null (an optional block parameter, say) is
	// only looked at, not stored: it doesn't escape.
	lctx, rctx := ctx, ctx
	if isNullLiteral(right) {
		lctx = withNullableOperand(withAllowedFn(ctx, unwrapGrouped(left)), left)
	} else if isNullLiteral(left) {
		rctx = withNullableOperand(withAllowedFn(ctx, unwrapGrouped(right)), right)
	}
	if unboundSymbol(env, left) && !unboundSymbol(env, right) {
		rt, err := right.Infer(rctx, env, fresh)
		if err != nil {
			return nil, nil, err
		}
		lt, err := left.Infer(withExpectedEnums(lctx, left, rt), env, fresh)
		if err != nil {
			return nil, nil, err
		}
		return lt, rt, nil
	}
	lt, err := left.Infer(lctx, env, fresh)
	if err != nil {
		return nil, nil, err
	}
	rt, err := right.Infer(withExpectedEnums(rctx, right, lt), env, fresh)
	if err != nil {
		return nil, nil, err
	}
	return lt, rt, nil
}

// isNullLiteral reports whether n is `null`, maybe grouped or coerced.
func isNullLiteral(n Node) bool {
	switch v := n.(type) {
	case *Null:
		return true
	case *Grouped:
		return isNullLiteral(v.Expr)
	case *Coerce:
		return isNullLiteral(v.Expr)
	}
	return false
}

// unboundSymbol reports whether n is a bare name with no unambiguous binding
// in env, which only an expected enum can resolve.
func unboundSymbol(env hm.Env, n Node) bool {
	s, ok := unwrapGrouped(n).(*Symbol)
	return ok && !boundUnambiguously(env, s.Name)
}

// enumValueHint adds to err, a value not fitting want, the enum value a bare
// name was probably meant to be: a binding of the name won over the value of
// the enum expected there.
func enumValueHint(err error, value Node, want hm.Type) error {
	s, ok := unwrapGrouped(value).(*Symbol)
	if !ok || s.enumValue != nil {
		return err
	}
	enum := expectedEnum(want)
	if enum == nil || !isUnqualifiedEnumValue(s.Name) || !enumHasValue(enum, s.Name) {
		return err
	}
	return fmt.Errorf("%w; did you mean %s.%s?", err, enum, s.Name)
}
