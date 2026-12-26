package dang

import (
	"bytes"
	"context"
	"fmt"
	"strings"

	"github.com/vito/dang/v2/pkg/hm"
)

// Type variables for literal types
var (
	// Null does not have a type. Its type is always inferred as a free variable.
	// NullType    = NewObject("Null")

	IDType         = NewType("ID", ScalarKind)
	BooleanType    = NewType("Boolean", ScalarKind)
	StringType     = NewType("String", ScalarKind)
	IntType        = NewType("Int", ScalarKind)
	FloatType      = NewType("Float", ScalarKind)
	ListTypeModule = NewType("List", ScalarKind)
	MapTypeModule  = NewType("Map", ScalarKind)
	ErrorType      = NewType("Error", InterfaceKind)
	BasicErrorType = NewType("BasicError", ObjectKind)

	// The built-in error taxonomy: every caught failure is classified into
	// one of these (or arrives as the user's own raised Error implementer).
	// BasicError is reserved for `raise "string"`.
	AssertionErrorType = NewType("AssertionError", ObjectKind)
	RuntimeErrorType   = NewType("RuntimeError", ObjectKind)
	GraphQLErrorType   = NewType("GraphQLError", ObjectKind)
)

// Constant is implemented by nodes whose type can be determined without
// inspecting the surrounding environment (e.g. string, int, and boolean
// literals).  FieldDecl.Hoist uses this to register field types early so
// that sibling method default-value expressions can reference them.
type Constant interface {
	ConstantType() hm.Type
}

var _ Constant = (*String)(nil)
var _ Constant = (*Template)(nil)
var _ Constant = (*Int)(nil)
var _ Constant = (*Boolean)(nil)

// List represents a list literal
type List struct {
	InferredTypeHolder
	Elements []Node
	Loc      *SourceLocation

	// elemCell keeps alive the cell of an empty literal's element type
	// (see emptyElemType).
	elemCell *hm.WeakCell

	// elemAs has, for each element whose functions merging the elements'
	// types made another function type's, that handoff (see mergeHandoff);
	// nil when there is none.
	elemAs []*typeHandoff
}

var _ Node = (*List)(nil)
var _ Evaluator = (*List)(nil)

// emptyElemType returns the element type variable of an empty literal ([]
// or [:]): an open weak variable, which the first unification that pins it
// binds for good, wherever it happens (`xs ?? []`, an if branch, a reduce
// accumulator, an argument). Eval reads what it was bound to, so the empty
// value carries the type the program settled on. A parameter's default is
// left a flexible variable: it is checked against the function's own rigid
// variables instead (checkGenericDefault).
func emptyElemType(ctx context.Context, f hm.Fresher) (hm.Type, *hm.WeakCell) {
	tv := f.Fresh()
	if inParamDecl(ctx) {
		return tv, nil
	}
	w, cell := hm.NewOpenWeakVar(tv)
	return w, cell
}

// emptyRuntimeType returns the type an empty literal inferred as t holds
// elements of at runtime: elem as inference left it, its weak variables
// resolved and the generic function's type variables replaced by the types
// this call has them stand for (see runtimeType), or a placeholder variable
// while it isn't known.
func emptyRuntimeType(ctx context.Context, elem func(hm.Type) (hm.Type, bool), t hm.Type) hm.Type {
	if t != nil {
		if et, ok := elem(hm.ResolveWeak(t)); ok {
			if rt := runtimeType(ctx, et); len(rt.FreeTypeVar()) == 0 {
				return rt
			}
		}
	}
	return hm.TypeVariable('a')
}

func listElem(t hm.Type) (hm.Type, bool) {
	inner, _ := stripNonNull(t)
	lt, ok := inner.(ListType)
	if !ok {
		return nil, false
	}
	return lt.Type, true
}

func mapValue(t hm.Type) (hm.Type, bool) {
	inner, _ := stripNonNull(t)
	mt, ok := inner.(MapType)
	if !ok {
		return nil, false
	}
	return mt.Type, true
}

func (l *List) Infer(ctx context.Context, env hm.Env, f hm.Fresher) (hm.Type, error) {
	if len(l.Elements) == 0 {
		tv, cell := emptyElemType(ctx, f)
		l.elemCell = cell
		t := hm.NonNullType{Type: ListType{tv}}
		l.SetInferredType(t)
		return t, nil
	}

	// The element type expected, if any, decides when the elements have no
	// common type of their own that fits it (see expected_type.go).
	var want hm.Type
	if expected := expectedTypeOf(ctx, l); expected != nil {
		want, _ = listElem(expected)
	}
	if !concreteHint(want) {
		want = nil
	}
	l.elemAs = nil
	ets := make([]hm.Type, 0, len(l.Elements))
	// The elements' types as the merges so far have them, for elemAs.
	var settled []hm.Type
	var t hm.Type
	for i, el := range l.Elements {
		et, err := el.Infer(ctx, env, f)
		if err != nil {
			return nil, err
		}
		ets = append(ets, et)
		settled = append(settled, et)
		if t == nil {
			t = et
		} else {
			merged, subs, err := hm.MergeTypes(t, et)
			if err != nil && inferringProvisionally(ctx) {
				if why, _ := operationsDisjoint(t, et); why != "" {
					// The elements may be something else where the list is
					// inferred for good, which refuses it if they aren't.
					merged, err = hm.NewUnionType(t, et), nil
				}
			}
			if err != nil {
				if err := l.disjointElement(ctx, i, et, t, want != nil); err != nil {
					// Nothing expected of the list could join them either.
					return nil, err
				}
				mergeErr := NewInferError(fmt.Errorf("unify index %d: no common type between %s and %s", i, et, t), l.Elements[i])
				if want == nil {
					if expectedTypeOf(ctx, l) == nil {
						// Nothing says what the list is for: say how.
						return nil, NewInferError(fmt.Errorf("unify index %d: no common type between %s and %s%s", i, et, t, annotateListHint(t, et)), l.Elements[i])
					}
					return nil, mergeErr
				}
				return l.inferAsExpected(ctx, env, f, want, ets, mergeErr)
			}
			t = merged
			for j := range settled {
				settled[j] = applied(settled[j], subs)
			}
		}
	}
	if holdsFnType(t) {
		for i, et := range settled {
			if as := mergeHandoff(et, t); as != nil {
				if l.elemAs == nil {
					l.elemAs = make([]*typeHandoff, len(l.Elements))
				}
				l.elemAs[i] = as
			}
		}
	}
	if want != nil {
		if _, err := hm.AssignableUncommitted(t, want); err != nil {
			if fits, ok := l.elementsFit(ets, want); ok {
				return fits, nil
			}
		}
	}
	listType := hm.NonNullType{Type: ListType{t}}
	l.SetInferredType(listType)
	return listType, nil
}

// disjointElement refuses the element at i, of type et, among ones of type t,
// when one is a query and the other a mutation (see operationsDisjoint). again
// has it asked once more if a fragment's fields decide that and aren't known
// yet: nothing else refuses the list.
func (l *List) disjointElement(ctx context.Context, i int, et, t hm.Type, again bool) error {
	why, undecided := operationsDisjoint(t, et)
	if undecided && again {
		checkLate(ctx, l.Elements[i], "element", func() error { return l.disjointElement(ctx, i, et, t, again) })
	}
	if why == "" {
		return nil
	}
	return NewInferError(fmt.Errorf("unify index %d: no common type between %s and %s: %s", i, et, t, why), l.Elements[i])
}

// annotateListHint suggests annotating where a list whose elements of types
// a and b have no common type goes, when a type they would both fit is
// evident: given an element type, a list literal takes any elements that fit
// it. E.g. H[Msg!]! for H[A!]! and H[B!]! of an invariant H, A and B being
// members of union Msg.
func annotateListHint(a, b hm.Type) string {
	if t := elementTypeHint(a, b, 0); t != nil {
		return fmt.Sprintf("; annotate the list's binding (or parameter) with the element type it should have, e.g. `let xs: [%s]! = [...]`", t)
	}
	return ""
}

// elementTypeHint returns a type both a and b would fit if the type
// arguments they differ in were the least type taking both: the type a
// list holding them can be declared to have.
func elementTypeHint(a, b hm.Type, depth int) hm.Type {
	if depth > 16 || len(a.FreeTypeVar()) > 0 || len(b.FreeTypeVar()) > 0 {
		return nil
	}
	an, aNonNull := stripNonNull(a)
	bn, bNonNull := stripNonNull(b)
	if aNonNull && bNonNull {
		if t := elementTypeHint(an, bn, depth+1); t != nil {
			return hm.NonNullType{Type: t}
		}
		return nil
	}
	if aa, ok := an.(hm.Applied); ok {
		if ba, ok := bn.(hm.Applied); ok {
			actor, aargs := aa.TypeConstructor()
			bctor, bargs := ba.TypeConstructor()
			re, reapplies := an.(hm.Reapplied)
			if actor != nil && actor == bctor && len(aargs) == len(bargs) && reapplies {
				args := make([]hm.Type, len(aargs))
				for i := range aargs {
					if aargs[i].Eq(bargs[i]) {
						args[i] = aargs[i]
						continue
					}
					if args[i] = elementTypeHint(aargs[i], bargs[i], depth+1); args[i] == nil {
						return nil
					}
				}
				return re.Reapply(args)
			}
		}
	}
	if merged, _, err := hm.MergeTypes(a, b); err == nil {
		return merged
	}
	return nil
}

// inferAsExpected finishes inferring the elements of a list with no common
// element type, the first of which have types ets, as a list of the element
// type want expected of it: each element must fit want, or the list is
// reported as having no common type, mergeErr.
func (l *List) inferAsExpected(ctx context.Context, env hm.Env, f hm.Fresher, want hm.Type, ets []hm.Type, mergeErr error) (hm.Type, error) {
	for _, el := range l.Elements[len(ets):] {
		et, err := el.Infer(ctx, env, f)
		if err != nil {
			return nil, err
		}
		ets = append(ets, et)
	}
	if fits, ok := l.elementsFit(ets, want); ok {
		return fits, nil
	}
	return nil, mergeErr
}

// elementsFit returns the list type [want]! when every element type in ets
// fits want, committing what fitting them binds.
func (l *List) elementsFit(ets []hm.Type, want hm.Type) (hm.Type, bool) {
	all := hm.NewSubs()
	for _, et := range ets {
		subs, err := hm.AssignableUncommitted(et, want)
		if err != nil {
			return nil, false
		}
		if all, err = all.Compose(subs); err != nil {
			return nil, false
		}
	}
	if err := hm.CommitWeak(all); err != nil {
		return nil, false
	}
	listType := hm.NonNullType{Type: ListType{want}}
	l.SetInferredType(listType)
	return listType, true
}

func (l *List) DeclaredSymbols() []string {
	return nil // Lists don't declare anything
}

func (l *List) ReferencedSymbols() []string {
	var symbols []string

	// Add symbols from all elements
	for _, elem := range l.Elements {
		symbols = append(symbols, elem.ReferencedSymbols()...)
	}

	return symbols
}

func (l *List) Body() hm.Expression { return l }

func (l *List) GetSourceLocation() *SourceLocation { return l.Loc }

// Eval builds the list. It records its static element type, as inferred and
// resolved for this evaluation (see runtimeType), so that a type pattern
// matches the list by the type it was built as (see valueInhabits): `[1, x]`
// with a nullable x holds Int, not Int!, even when x isn't null.
func (l *List) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	if len(l.Elements) == 0 {
		return ListValue{Elements: []Value{}, ElemType: emptyRuntimeType(ctx, listElem, l.GetInferredType())}, nil
	}
	elemType := recordedRuntimeType(ctx, recordedElemType(l.GetInferredType()))

	values := make([]Value, len(l.Elements))
	for i, elem := range l.Elements {
		val, err := EvalNode(ctx, scope, elem)
		if err != nil {
			return nil, fmt.Errorf("evaluating list element %d: %w", i, err)
		}
		if i < len(l.elemAs) {
			val = l.elemAs[i].apply(ctx, val)
		}
		values[i] = val
	}

	return ListValue{Elements: values, ElemType: elemType}, nil
}

func (l *List) Walk(fn func(Node) bool) {
	if !fn(l) {
		return
	}
	for _, elem := range l.Elements {
		elem.Walk(fn)
	}
}

// MapEntry is a single key: value pair in a map literal. Keys are arbitrary
// expressions constrained to String! during inference.
type MapEntry struct {
	Key   Node
	Value Node
}

// MapLiteral represents a map literal like ["a": 1, "b": 2] or the empty [:].
type MapLiteral struct {
	InferredTypeHolder
	Entries []MapEntry
	Loc     *SourceLocation

	// valCell keeps alive the cell of an empty literal's value type (see
	// emptyElemType).
	valCell *hm.WeakCell

	// valAs is List.elemAs for the entries' values.
	valAs []*typeHandoff
}

var _ Node = (*MapLiteral)(nil)
var _ Evaluator = (*MapLiteral)(nil)

func (m *MapLiteral) Infer(ctx context.Context, env hm.Env, f hm.Fresher) (hm.Type, error) {
	if len(m.Entries) == 0 {
		tv, cell := emptyElemType(ctx, f)
		m.valCell = cell
		t := hm.NonNullType{Type: MapType{tv}}
		m.SetInferredType(t)
		return t, nil
	}

	wantKey := hm.NonNullType{Type: StringType}
	m.valAs = nil
	var settled []hm.Type
	var valType hm.Type
	for i, entry := range m.Entries {
		kt, err := entry.Key.Infer(ctx, env, f)
		if err != nil {
			return nil, err
		}
		if _, err := hm.Assignable(kt, wantKey); err != nil {
			return nil, NewInferError(fmt.Errorf("map key must be String!, got %s", kt), entry.Key)
		}

		vt, err := entry.Value.Infer(ctx, env, f)
		if err != nil {
			return nil, err
		}
		settled = append(settled, vt)
		if valType == nil {
			valType = vt
		} else {
			merged, subs, err := hm.MergeTypes(valType, vt)
			if err != nil {
				return nil, NewInferError(fmt.Errorf("unify entry %d: no common value type between %s and %s", i, vt, valType), m.Entries[i].Value)
			}
			valType = merged
			for j := range settled {
				settled[j] = applied(settled[j], subs)
			}
		}
	}
	if holdsFnType(valType) {
		for i, vt := range settled {
			if as := mergeHandoff(vt, valType); as != nil {
				if m.valAs == nil {
					m.valAs = make([]*typeHandoff, len(m.Entries))
				}
				m.valAs[i] = as
			}
		}
	}
	mapType := hm.NonNullType{Type: MapType{valType}}
	m.SetInferredType(mapType)
	return mapType, nil
}

func (m *MapLiteral) DeclaredSymbols() []string { return nil }

func (m *MapLiteral) ReferencedSymbols() []string {
	var symbols []string
	for _, entry := range m.Entries {
		symbols = append(symbols, entry.Key.ReferencedSymbols()...)
		symbols = append(symbols, entry.Value.ReferencedSymbols()...)
	}
	return symbols
}

func (m *MapLiteral) Body() hm.Expression { return m }

func (m *MapLiteral) GetSourceLocation() *SourceLocation { return m.Loc }

// Eval builds the map. Like a list literal, it records its static value
// type, as inferred.
func (m *MapLiteral) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	keys := make([]string, 0, len(m.Entries))
	entries := make(map[string]Value, len(m.Entries))

	for i, entry := range m.Entries {
		keyVal, err := EvalNode(ctx, scope, entry.Key)
		if err != nil {
			return nil, fmt.Errorf("evaluating map key %d: %w", i, err)
		}
		keyStr, ok := keyVal.(StringValue)
		if !ok {
			return nil, fmt.Errorf("map key %d must be a string, got %s", i, keyVal.Type())
		}

		val, err := EvalNode(ctx, scope, entry.Value)
		if err != nil {
			return nil, fmt.Errorf("evaluating map value for key %q: %w", keyStr.Val, err)
		}
		if i < len(m.valAs) {
			val = m.valAs[i].apply(ctx, val)
		}
		if _, exists := entries[keyStr.Val]; !exists {
			keys = append(keys, keyStr.Val)
		}
		entries[keyStr.Val] = val
	}

	if len(m.Entries) == 0 {
		return MapValue{Keys: keys, Entries: entries, ValType: emptyRuntimeType(ctx, mapValue, m.GetInferredType())}, nil
	}
	valType := recordedRuntimeType(ctx, recordedElemType(m.GetInferredType()))
	return MapValue{Keys: keys, Entries: entries, ValType: valType}, nil
}

func (m *MapLiteral) Walk(fn func(Node) bool) {
	if !fn(m) {
		return
	}
	for _, entry := range m.Entries {
		entry.Key.Walk(fn)
		entry.Value.Walk(fn)
	}
}

// Null represents a null literal
type Null struct {
	InferredTypeHolder
	Loc *SourceLocation
}

var _ Node = (*Null)(nil)
var _ Evaluator = (*Null)(nil)

func (n *Null) Body() hm.Expression { return n }

func (n *Null) GetSourceLocation() *SourceLocation { return n.Loc }

func (n *Null) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	t := hm.NullableTypeVariable{TypeVariable: fresh.Fresh()}
	n.SetInferredType(t)
	return t, nil
}

func (n *Null) DeclaredSymbols() []string {
	return nil // Null literals don't declare anything
}

func (n *Null) ReferencedSymbols() []string {
	return nil // Null literals don't reference anything
}

func (n *Null) Eval(ctx context.Context, _ ValueScope) (Value, error) {
	return NullValue{}, nil
}

func (n *Null) Walk(fn func(Node) bool) {
	fn(n)
}

// SelfKeyword represents the 'self' keyword that accesses dynamic scope
type SelfKeyword struct {
	InferredTypeHolder
	Loc *SourceLocation
}

var _ Node = (*SelfKeyword)(nil)
var _ Evaluator = (*SelfKeyword)(nil)

func (s *SelfKeyword) Body() hm.Expression { return s }

func (s *SelfKeyword) GetSourceLocation() *SourceLocation { return s.Loc }

func (s *SelfKeyword) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	t := env.GetDynamicScopeType()
	if t == nil {
		return nil, NewInferError(fmt.Errorf("'self' is not available in this context"), s)
	}
	if err := checkDefaultSelf(ctx, env); err != nil {
		return nil, NewInferError(err, s)
	}
	s.SetInferredType(t)
	return t, nil
}

func (s *SelfKeyword) DeclaredSymbols() []string {
	return nil // self doesn't declare anything
}

func (s *SelfKeyword) ReferencedSymbols() []string {
	return nil // self doesn't reference a lexical symbol
}

func (s *SelfKeyword) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	if dynScope, ok := scope.Self(); ok {
		return dynScope, nil
	}
	return nil, fmt.Errorf("'self' is not available in this context")
}

func (s *SelfKeyword) Walk(fn func(Node) bool) {
	fn(s)
}

// String represents a string literal without interpolations. A double-quoted
// literal with ${...} interpolations is a Template.
type String struct {
	InferredTypeHolder
	Value        string
	TripleQuoted bool // true if originally written with triple quotes

	// Quote is the quote the literal was written with: '"' (or zero) for
	// `"..."` and `"""..."""`, '\'' for `'...'` and `'''...'''`.
	Quote byte `dang:"spelling"`

	// Verbatim reports whether the literal's text is its value as written
	// (dedenting aside), with no escapes or interpolation: single-quoted
	// strings, and triple-quoted ones before Dang 2.5 (see literalQuotes).
	Verbatim bool `dang:"spelling"`

	// Lang is the optional language tag of a triple-quoted string (used for
	// editor highlighting).
	Lang string `dang:"spelling"`

	Loc *SourceLocation
}

var _ Node = (*String)(nil)
var _ Evaluator = (*String)(nil)

func (s *String) Body() hm.Expression { return s }

func (s *String) GetSourceLocation() *SourceLocation { return s.Loc }

func (s *String) ConstantType() hm.Type { return hm.NonNullType{Type: StringType} }

func (s *String) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	t := s.ConstantType()
	s.SetInferredType(t)
	return t, nil
}

func (s *String) DeclaredSymbols() []string {
	return nil // String literals don't declare anything
}

func (s *String) ReferencedSymbols() []string {
	return nil // String literals don't reference anything
}

func (s *String) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	return StringValue{Val: s.Value}, nil
}

func (s *String) Walk(fn func(Node) bool) {
	fn(s)
}

// TemplatePart is one segment of a Template: either a literal string chunk
// (Expr is nil) or an interpolated expression (Lit is empty).
type TemplatePart struct {
	Lit  string
	Expr Node
}

// Template represents a string literal that may interpolate ${...}: a
// backtick-delimited template (with or without interpolations), or a
// double-quoted string with at least one interpolation.
// Fence is the count of delimiters (1 for single-line, >=3 for multi-line).
// Lang is the optional language tag on multi-line templates (used for editor
// highlighting).
type Template struct {
	InferredTypeHolder
	Parts []TemplatePart
	Fence int
	Lang  string

	// Quote is the delimiter the template was written with: '`' (or zero)
	// for backticks, '"' for a double-quoted string.
	Quote byte `dang:"spelling"`

	Loc *SourceLocation
}

var _ Node = (*Template)(nil)
var _ Evaluator = (*Template)(nil)

func (t *Template) Body() hm.Expression { return t }

func (t *Template) GetSourceLocation() *SourceLocation { return t.Loc }

func (t *Template) ConstantType() hm.Type { return hm.NonNullType{Type: StringType} }

func (t *Template) IsLiteralOnly() bool {
	for _, p := range t.Parts {
		if p.Expr != nil {
			return false
		}
	}
	return true
}

func (t *Template) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	for _, p := range t.Parts {
		if p.Expr == nil {
			continue
		}
		// `${NAME}` in a double-quoted string is often text meant for a
		// shell, written before double quotes interpolated. Unless it is
		// spelled like a name in scope and not like a shell variable
		// (`${nmae}`): then it's a typo of that name, which the reference's
		// own error suggests.
		if sym, ok := p.Expr.(*Symbol); ok && t.Quote == '"' {
			if _, status := lookupScheme(env, sym.Name); status == schemeMissing && !declaredLater(ctx, env, sym.Name) {
				near := similarNames(sym.Name, namesInScope(ctx, env))
				if len(near) == 0 || isShellVariableName(sym.Name) {
					msg := fmt.Sprintf("%q not found", sym.Name)
					if q := didYouMean(near); q != "" {
						msg += "; " + q
					}
					return nil, NewInferError(fmt.Errorf("%s; to write ${%s} as text, single-quote the string or escape it as \\${%s}", msg, sym.Name, sym.Name), sym)
				}
			}
		}
		// A function here is reported as one, not as escaping.
		pt, err := p.Expr.Infer(withAllowedFn(ctx, unwrapGrouped(p.Expr)), env, fresh)
		if err != nil {
			return nil, err
		}
		// Anything interpolates, as its text, but a Query or a Mutation,
		// which is opaque (see opaqueRead): its text is never what was
		// meant, its data was.
		if isGraphQLOperation(hm.ResolveWeak(pt)) && !inferringProvisionally(ctx) {
			msg := fmt.Errorf("cannot interpolate %s: it is a query, not the text it would fetch", pt)
			if isGraphQLMutation(pt) {
				msg = fmt.Errorf("cannot interpolate %s: it is a mutation, not the text it would answer with", pt)
			}
			return nil, NewInferError(msg, p.Expr)
		}
		if err := opaqueRead(ctx, verbInterpolate, pt, p.Expr); err != nil {
			return nil, err
		}
		if err := checkInterpolated(p.Expr, pt); err != nil {
			return nil, NewInferError(err, p.Expr)
		}
	}
	tt := t.ConstantType()
	t.SetInferredType(tt)
	return tt, nil
}

// checkInterpolated refuses a function, or a function that may be null, as
// the value t of an interpolated expression: `${need}` for a need that takes
// an argument reads as its result, but is a description of the function.
// Only the value's own type counts, not what it holds, and a generic type's
// value may still turn out to be a function.
func checkInterpolated(expr Node, t hm.Type) error {
	t = hm.ResolveWeak(t)
	what := "this expression"
	src := strings.TrimSpace(Format(expr))
	if !strings.Contains(src, "\n") && len(src) <= 40 {
		what = src
	}
	bare, _ := stripNonNull(t)
	if union, ok := bare.(*hm.UnionType); ok && allFunctionTypes(union.Options) {
		return fmt.Errorf("cannot interpolate %s: it is one of the functions %s; call one of them instead", what, t)
	}
	fn := fnTypeOf(t)
	if fn == nil {
		return nil
	}

	// A call through a possibly-null receiver is null when that is.
	sel, _ := readFunction(expr).(*Select)
	_, nullable := t.(hm.NullableFunctionType)
	nullable = nullable && (sel == nil || !sel.NullableReceiver)

	is := "it is a function"
	if nullable {
		is = "it is a function that may be null"
	}
	needs, args := neededForCall(fn)
	if len(needs) > 0 {
		is += ", and needs " + joinProse(needs, "and")
	}
	read := readFunction(expr)
	_, indexed := read.(*Index)
	switch {
	case what != src || read == nil || fn.RequiresBlock() && (nullable || indexed):
		// There is no short way to write the call: the grammar takes no
		// block after `f!(...)` or `fs[0](...)`.
		return fmt.Errorf("cannot interpolate %s: %s; call it, and interpolate the result", what, is)
	}
	name := strings.TrimSpace(Format(read))
	switch {
	case len(needs) == 0:
		// Read without the `&`, it is called: see autoCallFnType.
		return fmt.Errorf("cannot interpolate %s: %s; call it, as in ${%s}", what, is, name)
	case nullable:
		return fmt.Errorf("cannot interpolate %s: %s; check it for null, then call it, as in ${%s!%s}", what, is, name, args)
	}
	return fmt.Errorf("cannot interpolate %s: %s; call it, as in ${%s%s}", what, is, name, args)
}

// readFunction returns the name, selection or index that expr, a function,
// reads it from, with or without `&`, or nil when expr works the function out
// some other way, by calling one that returns it say.
func readFunction(expr Node) Node {
	expr = unwrapGrouped(expr)
	ref, isRef := expr.(*FunctionRef)
	if isRef {
		expr = unwrapGrouped(ref.Expr)
	}
	read := false
	switch n := expr.(type) {
	case *Symbol:
		read = isRef || n.keepCallable
	case *Select:
		read = isRef || n.keepCallable
	case *Index:
		read = isRef || n.keepCallable
	}
	if !read {
		return nil
	}
	return expr
}

// neededForCall lists what a call of a function must pass, for a message, and
// spells such a call's arguments.
func neededForCall(ft *hm.FunctionType) (needs []string, spelling string) {
	var args []string
	if rec, ok := ft.Arg().(*RecordType); ok {
		for _, field := range rec.Fields {
			if requiredCallArgument(rec, field) {
				args = append(args, fmt.Sprintf("%q", field.Key))
			}
		}
	}
	if len(args) > 0 {
		noun := "an argument"
		if len(args) > 1 {
			noun = "arguments"
		}
		needs = append(needs, noun+" for "+joinProse(args, "and"))
		spelling = "(...)"
	}
	if ft.RequiresBlock() {
		needs = append(needs, "a block")
		spelling += " { ... }"
	}
	return needs, spelling
}

// isShellVariableName reports whether name is spelled like an environment
// variable: upper-case letters, digits and underscores (`HOME`, `GOBIN`).
func isShellVariableName(name string) bool {
	hasUpper := false
	for _, r := range name {
		switch {
		case r >= 'A' && r <= 'Z':
			hasUpper = true
		case r >= '0' && r <= '9', r == '_':
		default:
			return false
		}
	}
	return hasUpper
}

func (t *Template) DeclaredSymbols() []string { return nil }

func (t *Template) ReferencedSymbols() []string {
	var syms []string
	for _, p := range t.Parts {
		if p.Expr != nil {
			syms = append(syms, p.Expr.ReferencedSymbols()...)
		}
	}
	return syms
}

func (t *Template) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	var buf bytes.Buffer
	for i, p := range t.Parts {
		if p.Expr == nil {
			buf.WriteString(p.Lit)
			continue
		}
		val, err := EvalNode(ctx, scope, p.Expr)
		if err != nil {
			return nil, fmt.Errorf("evaluating template part %d: %w", i, err)
		}
		buf.WriteString(Display(val))
	}
	return StringValue{Val: buf.String()}, nil
}

func (t *Template) Walk(fn func(Node) bool) {
	if !fn(t) {
		return
	}
	for _, p := range t.Parts {
		if p.Expr != nil {
			p.Expr.Walk(fn)
		}
	}
}

// Boolean represents a boolean literal
type Boolean struct {
	InferredTypeHolder
	Value bool
	Loc   *SourceLocation
}

var _ Node = (*Boolean)(nil)
var _ Evaluator = (*Boolean)(nil)

func (b *Boolean) Body() hm.Expression { return b }

func (b *Boolean) GetSourceLocation() *SourceLocation { return b.Loc }

func (b *Boolean) ConstantType() hm.Type { return hm.NonNullType{Type: BooleanType} }

func (b *Boolean) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	t := b.ConstantType()
	b.SetInferredType(t)
	return t, nil
}

func (b *Boolean) DeclaredSymbols() []string {
	return nil // Boolean literals don't declare anything
}

func (b *Boolean) ReferencedSymbols() []string {
	return nil // Boolean literals don't reference anything
}

func (b *Boolean) Eval(ctx context.Context, _ ValueScope) (Value, error) {
	return BoolValue{Val: b.Value}, nil
}

func (b *Boolean) Walk(fn func(Node) bool) {
	fn(b)
}

// Int represents an integer literal
type Int struct {
	InferredTypeHolder
	Value int64
	Loc   *SourceLocation
}

var _ Node = (*Int)(nil)
var _ Evaluator = (*Int)(nil)

func (i *Int) Body() hm.Expression { return i }

func (i *Int) GetSourceLocation() *SourceLocation { return i.Loc }

func (i *Int) ConstantType() hm.Type { return hm.NonNullType{Type: IntType} }

func (i *Int) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	t := i.ConstantType()
	i.SetInferredType(t)
	return t, nil
}

func (i *Int) DeclaredSymbols() []string {
	return nil // Int literals don't declare anything
}

func (i *Int) ReferencedSymbols() []string {
	return nil // Int literals don't reference anything
}

func (i *Int) Eval(ctx context.Context, _ ValueScope) (Value, error) {
	return IntValue{Val: int(i.Value)}, nil
}

func (i *Int) Walk(fn func(Node) bool) {
	fn(i)
}

// Float represents a floating-point literal
type Float struct {
	InferredTypeHolder
	Value float64
	Text  string // original source text, to preserve formatting
	Loc   *SourceLocation
}

var _ Node = (*Float)(nil)
var _ Evaluator = (*Float)(nil)

func (f *Float) Body() hm.Expression { return f }

func (f *Float) GetSourceLocation() *SourceLocation { return f.Loc }

func (f *Float) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	t := hm.NonNullType{Type: FloatType}
	f.SetInferredType(t)
	return t, nil
}

func (f *Float) DeclaredSymbols() []string {
	return nil // Float literals don't declare anything
}

func (f *Float) ReferencedSymbols() []string {
	return nil // Float literals don't reference anything
}

func (f *Float) Eval(ctx context.Context, _ ValueScope) (Value, error) {
	return FloatValue{Val: f.Value}, nil
}

func (f *Float) Walk(fn func(Node) bool) {
	fn(f)
}
