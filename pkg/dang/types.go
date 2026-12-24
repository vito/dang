package dang

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/vito/dang/v2/pkg/hm"
)

type TypeNode interface {
	hm.Inferer
	ReferencedSymbols() []string
}

type NamedTypeNode struct {
	Base *NamedTypeNode
	Name string
	Loc  *SourceLocation
}

var _ TypeNode = (*NamedTypeNode)(nil)

func (t *NamedTypeNode) ReferencedSymbols() []string {
	if t.Name == "" {
		return nil
	}
	return []string{t.Name}
}

type UnresolvedTypeError struct {
	Name string
	// Qualifier is the spelling of the namespace a qualified name was looked
	// up in (`Test` for `Test.Path`), or empty.
	Qualifier string
	// Near are the type names spelled like Name, closest first.
	Near []string
}

func (e UnresolvedTypeError) Error() string {
	msg := fmt.Sprintf("type %q not found", e.Name)
	if e.Qualifier != "" {
		msg += " in " + e.Qualifier
	}
	if q := didYouMean(e.Near); q != "" {
		msg += "; " + q
	}
	return msg
}

// spelling spells the type name as written, qualifiers included.
func (t *NamedTypeNode) spelling() string {
	if t.Base != nil {
		return t.Base.spelling() + "." + t.Name
	}
	return t.Name
}

func (t *NamedTypeNode) GetSourceLocation() *SourceLocation {
	return t.Loc
}

func (t *NamedTypeNode) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	typ, err := t.resolve(ctx, env, fresh)
	if err != nil {
		return nil, err
	}
	if mod, ok := typ.(*Type); ok && mod.IsGeneric() {
		return nil, NewInferError(genericTypeNeedsArgsError(mod), t)
	}
	return typ, nil
}

// resolve finds the type t names, a generic type's origin included.
func (t *NamedTypeNode) resolve(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	return WithInferErrorHandling(t, func() (hm.Type, error) {
		if t.Name == "" {
			return nil, fmt.Errorf("NamedType.Infer: empty name")
		}

		typeScope := env.(TypeScope)
		if t.Base != nil {
			base, err := t.Base.Infer(ctx, env, fresh)
			if err != nil {
				return nil, fmt.Errorf("NamedType.Infer: base type: %w", err)
			}
			scope, ok := base.(TypeScope)
			if !ok {
				return nil, fmt.Errorf("%s has no member types", base)
			}
			// hoistMembers may have prepared a nested object's member
			// signatures for forward reads. Its body is not yet a type
			// namespace for other declarations (including its own
			// constructor, which could otherwise name Outer.Box).
			if obj, ok := scope.(*Type); ok && obj.Kind == ObjectKind && obj.declaredInSource && obj.constructorType == nil {
				return nil, UnresolvedTypeError{Name: t.Name, Qualifier: t.Base.spelling()}
			}
			typeScope = scope
		}

		s, found := typeScope.NamedType(t.Name)
		if !found {
			if t.Base != nil {
				var own []string
				for name := range typeScope.NamedTypes() {
					own = append(own, name)
				}
				slices.Sort(own)
				return nil, UnresolvedTypeError{Name: t.Name, Qualifier: t.Base.spelling(), Near: similarNames(t.Name, own)}
			}
			if c, ok := lookupConstraint(t); ok {
				return nil, constraintAsTypeError(c)
			}
			// A builtin type that is not a module (Decoded) resolves here,
			// below every scope: a declaration of the same name shadows it,
			// and an unqualified import never installs one (see
			// installUnqualifiedImportTypesFromModule).
			if pt, ok := PreludeType(t.Name); ok {
				return pt, nil
			}
			return nil, UnresolvedTypeError{Name: t.Name, Near: similarNames(t.Name, scopeTypeNames(typeScope))}
		}
		// A name two imports provide is ambiguous, as in value position,
		// rather than the first import's: the imports' order (which `dang
		// fmt` sorts) mustn't decide what it means. That holds in a scope
		// a qualifier names, too (`Outer.Box` for a body importing both),
		// since the qualifier names that scope, not an import.
		if conflicts := typeConflicts(typeScope, t.Name); len(conflicts) > 0 {
			qualifier := ""
			if t.Base != nil {
				qualifier = t.Base.spelling()
			}
			return nil, ambiguousTypeError(qualifier, t.Name, conflicts, true)
		}
		if t.Base == nil {
			noteSessionType(ctx, t.Name, s)
		}
		return s, nil
	})
}

// typeConflicts returns the imports providing the type a bare name looked up
// in env resolves to, when more than one does. The scope whose own type of
// that name the lookup finds decides, so a declaration shadows the imports.
func typeConflicts(env hm.Env, name string) []string {
	for depth := 0; env != nil && depth < 1024; depth++ {
		switch e := env.(type) {
		case *OverlayTypeScope:
			if _, found := e.primary.NamedType(name); found {
				env = e.primary
			} else {
				env = e.lexical
			}
		case *Type:
			if _, found := e.LocalNamedType(name); found {
				origin, _ := e.LocalTypeOrigin(name)
				return origin.ConflictingImports()
			}
			if e.Parent == nil {
				return nil
			}
			env = e.Parent
		case TypeScope:
			return e.CheckTypeConflict(name)
		default:
			return nil
		}
	}
	return nil
}

// selectedValueConflicts returns the imports providing the member name a
// selection from rec reads, when more than one does: the receiver's own
// binding decides, as typeConflicts does for a qualified type name.
func selectedValueConflicts(rec TypeScope, name string) []string {
	var env hm.Env = rec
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
				return origin.ConflictingImports()
			}
			if e.Parent == nil {
				return nil
			}
			env = e.Parent
		default:
			return nil
		}
	}
	return nil
}

// staticValueConflicts is selectedValueConflicts for a static of owner,
// such as a name a `self { }` block imports.
func staticValueConflicts(owner *Type, name string) []string {
	for owner.origin != nil {
		owner = owner.origin
	}
	if owner.meta == nil {
		return nil
	}
	return selectedValueConflicts(owner.meta, name)
}

// lookupTypeRef resolves an implements or union member name, returning nil
// for a missing name (each caller diagnoses that separately). Unlike an
// annotation, TypeRef only accepts a symbol, not a qualified name.
func lookupTypeRef(env TypeScope, sym *Symbol) (TypeScope, error) {
	if conflicts := typeConflicts(env, sym.Name); len(conflicts) > 0 {
		return nil, NewInferError(ambiguousTypeError("", sym.Name, conflicts, false), sym)
	}
	t, _ := env.NamedType(sym.Name)
	return t, nil
}

// resolveTypeRefs resolves each name of an implements clause or a union's
// members, adding an error for each that doesn't resolve to a type of kind
// want to errs and leaving its ref nil. Callers check the whole clause,
// arguments included, before linking any of it: a reverse link on an
// earlier declaration can outlive a rejected REPL entry, making a failed
// union a common type or a rejected implementer visible to a fragment.
func resolveTypeRefs(env TypeScope, names []*Symbol, want Kind, errs *InferenceErrors) []*Type {
	refs := make([]*Type, len(names))
	for idx, name := range names {
		ref, err := lookupTypeRef(env, name)
		if err != nil {
			errs.Add(err)
			continue
		}
		typ, ok := ref.(*Type)
		switch {
		case ok && typ.Kind == want:
			refs[idx] = typ
		case want == InterfaceKind && ref == nil:
			errs.Add(NewInferError(fmt.Errorf("interface %s not found", name.Name), name))
		case want == InterfaceKind:
			errs.Add(NewInferError(fmt.Errorf("%s is not an interface", name.Name), name))
		case ref == nil:
			errs.Add(NewInferError(fmt.Errorf("union member %s not found", name.Name), name))
		case !ok:
			errs.Add(NewInferError(fmt.Errorf("union member %s is not a type", name.Name), name))
		default:
			errs.Add(NewInferError(fmt.Errorf("union member %s must be an object type, got %s", name.Name, typ.Kind), name))
		}
	}
	return refs
}

// ambiguousTypeError reports a type name that imports provide, looked up in
// the scope qualifier spells (empty for a bare name). Qualifying it with an
// import reaches each one: `Alpha.Box`, or `Outer.Alpha.Box` in Outer.
func ambiguousTypeError(qualifier, name string, imports []string, canQualify bool) error {
	// Sorted, so the imports' order doesn't change the message.
	imports = slices.Sorted(slices.Values(imports))
	in, prefix := "", ""
	if qualifier != "" {
		in, prefix = " in "+qualifier, qualifier+"."
	}
	err := fmt.Errorf("ambiguous reference to %q%s: provided by imports %v", name, in, imports)
	if !canQualify {
		return err
	}
	qualified := make([]string, len(imports))
	for i, imp := range imports {
		qualified[i] = prefix + imp + "." + name
	}
	alternatives := strings.Join(qualified[:len(qualified)-1], ", ") + " or " + qualified[len(qualified)-1]
	return fmt.Errorf("%w; qualify it: %s", err, alternatives)
}

// AppliedTypeNode resolves a generic type application like List[a] or Map[a]
// written in source. Only the built-in generic types are supported for now.
type AppliedTypeNode struct {
	Base *NamedTypeNode
	Args []TypeNode
	Loc  *SourceLocation
}

var _ TypeNode = (*AppliedTypeNode)(nil)

func (t *AppliedTypeNode) ReferencedSymbols() []string {
	syms := t.Base.ReferencedSymbols()
	for _, a := range t.Args {
		syms = append(syms, a.ReferencedSymbols()...)
	}
	return syms
}

func (t *AppliedTypeNode) GetSourceLocation() *SourceLocation { return t.Loc }

func (t *AppliedTypeNode) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	return WithInferErrorHandling(t, func() (hm.Type, error) {
		if t.Base.Base == nil {
			switch t.Base.Name {
			case "List":
				elem, err := t.singleArg(ctx, env, fresh, "List")
				if err != nil {
					return nil, err
				}
				return ListType{elem}, nil
			case "Map":
				val, err := t.singleArg(ctx, env, fresh, "Map")
				if err != nil {
					return nil, err
				}
				return MapType{val}, nil
			}
		}
		base, err := t.Base.resolve(ctx, env, fresh)
		if err != nil {
			return nil, err
		}
		mod, ok := base.(*Type)
		if !ok || !mod.IsGeneric() {
			return nil, fmt.Errorf("type %s does not take type arguments", t.Base.Name)
		}
		args := make([]hm.Type, len(t.Args))
		for i, a := range t.Args {
			at, err := a.Infer(ctx, env, fresh)
			if err != nil {
				return nil, err
			}
			args[i] = at
		}
		return instantiateNamed(mod, args, t)
	})
}

func (t *AppliedTypeNode) singleArg(ctx context.Context, env hm.Env, fresh hm.Fresher, name string) (hm.Type, error) {
	if len(t.Args) != 1 {
		return nil, fmt.Errorf("%s[...] expects 1 type argument, got %d", name, len(t.Args))
	}
	return t.Args[0].Infer(ctx, env, fresh)
}

type ListTypeNode struct {
	Elem TypeNode
}

var _ TypeNode = ListTypeNode{}

func (t ListTypeNode) ReferencedSymbols() []string {
	return t.Elem.ReferencedSymbols()
}

func (t ListTypeNode) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	e, err := t.Elem.Infer(ctx, env, fresh)
	if err != nil {
		return nil, fmt.Errorf("ListType.Infer: %w", err)
	}
	return ListType{e}, nil
}

type ListType struct {
	hm.Type
}

var _ hm.Type = ListType{}

func (t ListType) Name() string {
	return fmt.Sprintf("[%s]", t.Type)
}

func (t ListType) Apply(subs hm.Subs) hm.Substitutable {
	return ListType{t.Type.Apply(subs).(hm.Type)}
}

func (t ListType) Normalize(k, v hm.TypeVarSet) (hm.Type, error) {
	normalized, err := t.Type.Normalize(k, v)
	if err != nil {
		return nil, err
	}
	return ListType{normalized}, nil
}

func (t ListType) Types() hm.Types {
	ts := hm.BorrowTypes(1)
	ts[0] = t.Type
	return ts
}

func (t ListType) String() string {
	return fmt.Sprintf("[%s]", t.Type)
}

func (t ListType) Format(s fmt.State, c rune) {
	_, _ = fmt.Fprintf(s, "[%"+string(c)+"]", t.Type)
}

func (t ListType) Eq(other hm.Type) bool {
	if ot, ok := other.(ListType); ok {
		return t.Type.Eq(ot.Type)
	}
	return false
}

var _ hm.CallRuled = ListType{}

func (t ListType) JoinCallRules(other hm.Type, meet bool, join func(t, other hm.Type, meet bool) (hm.Type, bool)) (hm.Type, bool) {
	ot, ok := other.(ListType)
	if !ok {
		return t, false
	}
	elem, changed := join(t.Type, ot.Type, meet)
	return ListType{elem}, changed
}

func (t ListType) Supertypes() []hm.Type {
	innerSupers := t.Type.Supertypes()
	for i, t := range innerSupers {
		// Generalize into list type for each supertype
		innerSupers[i] = ListType{t}
	}
	return innerSupers
}

// MapType is a string-keyed map whose values all have the wrapped type. Keys
// are always String!, so only the value type is parameterized.
type MapType struct {
	hm.Type
}

var _ hm.Type = MapType{}

func (t MapType) Name() string {
	return fmt.Sprintf("Map[%s]", t.Type)
}

func (t MapType) Apply(subs hm.Subs) hm.Substitutable {
	return MapType{t.Type.Apply(subs).(hm.Type)}
}

func (t MapType) Normalize(k, v hm.TypeVarSet) (hm.Type, error) {
	normalized, err := t.Type.Normalize(k, v)
	if err != nil {
		return nil, err
	}
	return MapType{normalized}, nil
}

func (t MapType) Types() hm.Types {
	ts := hm.BorrowTypes(1)
	ts[0] = t.Type
	return ts
}

func (t MapType) String() string {
	return fmt.Sprintf("Map[%s]", t.Type)
}

func (t MapType) Format(s fmt.State, c rune) {
	_, _ = fmt.Fprintf(s, "Map[%"+string(c)+"]", t.Type)
}

func (t MapType) Eq(other hm.Type) bool {
	if ot, ok := other.(MapType); ok {
		return t.Type.Eq(ot.Type)
	}
	return false
}

var _ hm.CallRuled = MapType{}

func (t MapType) JoinCallRules(other hm.Type, meet bool, join func(t, other hm.Type, meet bool) (hm.Type, bool)) (hm.Type, bool) {
	ot, ok := other.(MapType)
	if !ok {
		return t, false
	}
	val, changed := join(t.Type, ot.Type, meet)
	return MapType{val}, changed
}

func (t MapType) Supertypes() []hm.Type {
	innerSupers := t.Type.Supertypes()
	for i, t := range innerSupers {
		// Generalize into map type for each supertype
		innerSupers[i] = MapType{t}
	}
	return innerSupers
}

// preludeTypes are the Prelude's builtin types that are not modules, so
// cannot sit among its TypeScope objects, by the name they resolve under.
// They resolve below every scope (NamedTypeNode.Infer), like any Prelude
// type: a declaration of the same name shadows one, and an unqualified
// import never does. Registered once at init.
var preludeTypes = map[string]preludeType{}

type preludeType struct {
	typ hm.Type
	doc string
}

// registerPreludeType registers a Prelude type that is not a module under its
// own name, with its doc string.
func registerPreludeType(t hm.Type, doc string) {
	preludeTypes[t.Name()] = preludeType{typ: t, doc: doc}
}

// PreludeType returns the Prelude's non-module builtin type of that name.
func PreludeType(name string) (hm.Type, bool) {
	pt, ok := preludeTypes[name]
	return pt.typ, ok
}

// PreludeTypeDoc returns the doc string of the Prelude's non-module builtin
// type of that name.
func PreludeTypeDoc(name string) string {
	return preludeTypes[name].doc
}

// PreludeTypeNames lists the Prelude's non-module builtin types, sorted, for
// tools that enumerate type names.
func PreludeTypeNames() []string {
	names := make([]string, 0, len(preludeTypes))
	for name := range preludeTypes {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// DecodedType is the static type of a codec decode result (JSON.decode and
// friends): data whose shape is only known at runtime, carried as a
// DeferredValue until it reaches an expected type. Code names it `Decoded`
// (a Prelude type) to keep data undecoded: a `Map[Decoded!]!` materializes an
// object's keys and leaves each value deferred. It is deliberately opaque —
// it unifies only with itself and type variables, so operators, conditions
// and selections reject it, and equality accepts it only against other
// Decoded data or null (checkDecodedComparison, since it is otherwise
// defined across all types) — and it may cross into any fully known type
// only at a materializing boundary (a Coerce: annotations, arguments,
// returns, `::`), where assignableDecoded admits it and materializeValue
// converts the data or raises. Typing decode results as a bare type variable
// instead made them usable as anything without materialization, so
// `JSON.decode("1") + 1` type-checked and then failed at runtime.
type DecodedType struct{}

var _ hm.Type = DecodedType{}

func (t DecodedType) Name() string { return "Decoded" }

func (t DecodedType) Apply(hm.Subs) hm.Substitutable { return t }

func (t DecodedType) FreeTypeVar() hm.TypeVarSet { return nil }

func (t DecodedType) Normalize(k, v hm.TypeVarSet) (hm.Type, error) { return t, nil }

func (t DecodedType) Types() hm.Types { return nil }

func (t DecodedType) Supertypes() []hm.Type { return nil }

func (t DecodedType) String() string { return "Decoded" }

func (t DecodedType) Format(s fmt.State, c rune) { _, _ = fmt.Fprint(s, "Decoded") }

func (t DecodedType) Eq(other hm.Type) bool {
	_, ok := other.(DecodedType)
	return ok
}

// GraphQLListType represents a list returned from GraphQL that contains objects.
// Unlike ListType, it cannot be directly iterated - it must first be converted
// to a ListType via object selection (.{{fields}}) to avoid N+1 query problems.
type GraphQLListType struct {
	hm.Type
}

var _ hm.Type = GraphQLListType{}

func (t GraphQLListType) Name() string {
	return fmt.Sprintf("GraphQL[%s]", t.Type)
}

func (t GraphQLListType) Apply(subs hm.Subs) hm.Substitutable {
	return GraphQLListType{t.Type.Apply(subs).(hm.Type)}
}

func (t GraphQLListType) Normalize(k, v hm.TypeVarSet) (hm.Type, error) {
	normalized, err := t.Type.Normalize(k, v)
	if err != nil {
		return nil, err
	}
	return GraphQLListType{normalized}, nil
}

func (t GraphQLListType) Types() hm.Types {
	ts := hm.BorrowTypes(1)
	ts[0] = t.Type
	return ts
}

func (t GraphQLListType) String() string {
	return fmt.Sprintf("GraphQL[%s]", t.Type)
}

func (t GraphQLListType) Format(s fmt.State, c rune) {
	_, _ = fmt.Fprintf(s, "GraphQL[%"+string(c)+"]", t.Type)
}

func (t GraphQLListType) Eq(other hm.Type) bool {
	if ot, ok := other.(GraphQLListType); ok {
		return t.Type.Eq(ot.Type)
	}
	return false
}

func (t GraphQLListType) Supertypes() []hm.Type {
	return nil
}

type RecordType struct {
	Named      string
	Fields     []Keyed[*hm.Scheme]
	Directives []Keyed[[]*DirectiveApplication]
	DocStrings map[string]string // Maps field names to their doc strings
	// Defaulted names the fields, as a function's parameters, that have a
	// default value.
	Defaulted map[string]bool
	// Required names the fields, as a function's parameters, that callers
	// must pass although their type may be nullable: those declared as a
	// bare type variable, without a default. It is kept apart from the type
	// because the variable may since have become one that null fits: in a
	// call where `x: a` is an Int, x is no more optional than it was.
	Required map[string]bool
	// Blocks names the fields, as a function's parameters, that are named
	// block parameters: passed by name only, and as a block literal.
	Blocks map[string]bool
	// Trailing names the function's trailing block parameter, which is no
	// field of the record (it's the function type's Block) but may be
	// passed by name all the same. Empty when the function has none, or
	// its name isn't known (a builtin's).
	Trailing string
}

var _ hm.Type = (*RecordType)(nil)

// NewRecordType creates a new Record Type
func NewRecordType(name string, fields ...Keyed[*hm.Scheme]) *RecordType {
	return &RecordType{
		Named:  name,
		Fields: fields,
	}
}

// trailingBlockParam returns the block parameter among a declaration's
// parameters that is its trailing block: the last block parameter, wherever
// it is in the list. A block written after a call's parentheses is for it,
// as positional arguments are for the parameters in order; it may be passed
// by name too. Any others are named block parameters, ordinary parameters of
// a function type, passed by name only.
func trailingBlockParam(args []*FieldDecl) *FieldDecl {
	for i := len(args) - 1; i >= 0; i-- {
		if args[i].IsBlockParam {
			return args[i]
		}
	}
	return nil
}

// splitBlockParams separates a declaration's block parameters: the last is
// its trailing block, and the others are named block parameters, which stay
// among the regular arguments (they are passed by name, as a block literal
// or a function).
func splitBlockParams(args []*FieldDecl) (regular []*FieldDecl, block *FieldDecl) {
	block = trailingBlockParam(args)
	for _, arg := range args {
		if arg != block {
			regular = append(regular, arg)
		}
	}
	return regular, block
}

// paramSignatureType is the type callers see of a parameter whose type in
// the body is t: nullable when it has a default, so callers may omit it or
// pass null.
func paramSignatureType(a *FieldDecl, t hm.Type) hm.Type {
	if a.Value == nil {
		return t
	}
	switch tt := t.(type) {
	case hm.NonNullType:
		return tt.Type
	case *hm.FunctionType:
		// A named block parameter's: a function type is non-null as is.
		return hm.MakeNullable(tt)
	case hm.TypeVariable:
		if optionalVarParam(a) {
			return hm.MakeNullable(tt)
		}
	}
	return t
}

// optionalVarParam reports whether a is a parameter `x: a = null` of a type
// variable: it takes an a, or nothing. Its type, in the signature and the
// body, is a?, so leaving it out or passing null says nothing of a, and an
// argument that may be null makes a what it is when it isn't (a value of T
// fits a? with a := T!; see hm's assignableAssuming).
func optionalVarParam(a *FieldDecl) bool {
	if _, isNull := uncoerced(a.Value).(*Null); !isNull || a.IsBlockParam {
		return false
	}
	_, isVar := a.Type_.(VariableTypeNode)
	return isVar
}

// markBlockParams records on rec, the argument record of a function
// declaring args with the trailing block trailing (nil for none), which of
// its parameters are blocks.
func markBlockParams(rec *RecordType, args []*FieldDecl, trailing *FieldDecl) {
	rec.Blocks = namedBlockParams(args, trailing)
	rec.Trailing = ""
	if trailing != nil {
		rec.Trailing = trailing.Name.Name
	}
}

// namedBlockParams names the block parameters among args other than
// trailing, the trailing block.
func namedBlockParams(args []*FieldDecl, trailing *FieldDecl) map[string]bool {
	var out map[string]bool
	for _, a := range args {
		if a.IsBlockParam && a != trailing {
			if out == nil {
				out = map[string]bool{}
			}
			out[a.Name.Name] = true
		}
	}
	return out
}

// defaultedParams names the parameters among args that have a default (a
// trailing block's default, if args has it, is named too, harmlessly: it is
// no field of the argument record).
func defaultedParams(args []*FieldDecl) map[string]bool {
	var out map[string]bool
	for _, a := range args {
		if a.Value != nil {
			if out == nil {
				out = map[string]bool{}
			}
			out[a.Name.Name] = true
		}
	}
	return out
}

// requiredVarParams names the parameters among args declared as a bare type
// variable, `x: a`, without a default (see RecordType.Required).
func requiredVarParams(args []*FieldDecl) map[string]bool {
	var out map[string]bool
	for _, a := range args {
		if _, isVar := a.Type_.(VariableTypeNode); isVar && a.Value == nil {
			if out == nil {
				out = map[string]bool{}
			}
			out[a.Name.Name] = true
		}
	}
	return out
}

var _ hm.Env = (*RecordType)(nil)

func (t *RecordType) SchemeOf(key string) (*hm.Scheme, bool) {
	for _, f := range t.Fields {
		if f.Key == key {
			return f.Value, true
		}
	}
	return nil, false
}

func (t *RecordType) Clone() hm.Env {
	retVal := new(RecordType)
	ts := make([]Keyed[*hm.Scheme], len(t.Fields))
	for i, tt := range t.Fields {
		ts[i] = tt
		ts[i].Value = ts[i].Value.Clone()
	}
	retVal.Fields = ts
	retVal.Directives = t.Directives
	retVal.Defaulted = t.Defaulted
	retVal.Required = t.Required
	retVal.Blocks = t.Blocks
	retVal.Trailing = t.Trailing
	// Clone doc strings map
	if t.DocStrings != nil {
		retVal.DocStrings = make(map[string]string, len(t.DocStrings))
		maps.Copy(retVal.DocStrings, t.DocStrings)
	}
	return retVal
}

func (t *RecordType) Add(key string, type_ *hm.Scheme) hm.Env {
	t.Fields = append(t.Fields, Keyed[*hm.Scheme]{Key: key, Value: type_})
	return t
}

func (t *RecordType) Remove(key string) hm.Env {
	for i, f := range t.Fields {
		if f.Key == key {
			t.Fields = append(t.Fields[:i], t.Fields[i+1:]...)
		}
	}
	return t
}

func (t *RecordType) Apply(subs hm.Subs) hm.Substitutable {
	fields := make([]Keyed[*hm.Scheme], len(t.Fields))
	for i, v := range t.Fields {
		fields[i] = v
		fields[i].Value = v.Value.Apply(subs).(*hm.Scheme)
	}
	dup := NewRecordType(t.Named, fields...)
	dup.Directives = t.Directives
	dup.DocStrings = t.DocStrings
	dup.Defaulted = t.Defaulted
	dup.Required = t.Required
	dup.Blocks = t.Blocks
	dup.Trailing = t.Trailing
	return dup
}

func (t *RecordType) FreeTypeVar() hm.TypeVarSet {
	var tvs hm.TypeVarSet
	for _, v := range t.Fields {
		tvs = v.Value.FreeTypeVar().Union(tvs)
	}
	return tvs
}

func (t *RecordType) GetDynamicScopeType() hm.Type {
	return nil // RecordTypes don't have dynamic scope
}

func (t *RecordType) SetDynamicScopeType(hm.Type) {
	// RecordTypes don't have dynamic scope - noop
}

func (t *RecordType) Name() string {
	if t.Named != "" {
		return t.Named
	}
	return t.String()
}

func (t *RecordType) Normalize(k, v hm.TypeVarSet) (hm.Type, error) {
	cp := t.Clone().(*RecordType)
	for _, f := range cp.Fields {
		if err := f.Value.Normalize(); err != nil {
			return nil, fmt.Errorf("RecordType.Normalize: %w", err)
		}
	}
	return cp, nil
}

func (t *RecordType) Types() hm.Types {
	// Count monomorphic types first
	count := 0
	for _, f := range t.Fields {
		_, mono := f.Value.Type()
		if mono {
			count++
		}
	}

	ts := hm.BorrowTypes(count)
	index := 0
	for _, f := range t.Fields {
		typ, mono := f.Value.Type()
		if !mono {
			// TODO maybe omit? For now, skip non-monomorphic types
			continue
		}
		ts[index] = typ
		index++
	}
	return ts
}

func (t *RecordType) Eq(other hm.Type) bool {
	if ot, ok := other.(*RecordType); ok {
		if len(ot.Fields) != len(t.Fields) {
			return false
		}
		if t.Named != "" && ot.Named != "" && t.Named != ot.Named {
			// if either does not specify a name, allow a match
			//
			// either the client is wanting to duck type instead, or the API is
			// wanting to be generic
			//
			// TDOO: not sure if Eq is the right place for this
			return false
		}
		for i, f := range t.Fields {
			of := ot.Fields[i]
			if f.Key != of.Key {
				return false
			}
			// TODO
			ft, _ := f.Value.Type()
			oft, _ := of.Value.Type()
			if !ft.Eq(oft) {
				return false
			}
		}
		return true
	}
	return false
}

func (t *RecordType) Supertypes() []hm.Type {
	return nil
}

var _ hm.Labelled = (*RecordType)(nil)

// SameLabels reports whether other is a record with the same keys in the
// same order. Records mostly appear as function parameter lists, where
// callers may name any argument, so a function of one parameter list only
// stands in for another when every parameter is called the same.
func (t *RecordType) SameLabels(other hm.Type) bool {
	ot, ok := other.(*RecordType)
	if !ok || len(ot.Fields) != len(t.Fields) {
		return false
	}
	for i, f := range t.Fields {
		if f.Key != ot.Fields[i].Key {
			return false
		}
	}
	return true
}

var _ hm.CallRuled = (*RecordType)(nil)

// JoinCallRules makes t, a function's parameters, those of a function that
// may be t's or other's: a call must pass what either says it must, and may
// leave to its default only what has one in both. With meet they are those of
// a function that is both: a call must pass what both say it must, and may
// leave to a default what has one in either.
func (t *RecordType) JoinCallRules(other hm.Type, meet bool, join func(t, other hm.Type, meet bool) (hm.Type, bool)) (hm.Type, bool) {
	ot, ok := other.(*RecordType)
	if !ok || !t.SameLabels(ot) {
		return t, false
	}
	joined := t.Clone().(*RecordType)
	joined.Named = t.Named
	joined.Defaulted, joined.Required, joined.Blocks = nil, nil, nil
	changed := false
	rule := func(set *map[string]bool, key string, was, is bool) {
		changed = changed || was != is
		if is {
			if *set == nil {
				*set = map[string]bool{}
			}
			(*set)[key] = true
		}
	}
	either := func(a, b bool) bool { return a || b }
	both := func(a, b bool) bool { return a && b }
	if meet {
		either, both = both, either
	}
	for i, f := range t.Fields {
		k := f.Key
		rule(&joined.Defaulted, k, t.Defaulted[k], both(t.Defaulted[k], ot.Defaulted[k]))
		rule(&joined.Required, k, t.Required[k], either(t.Required[k], ot.Required[k]))
		// A block parameter's function type is required for being one's
		// (see needsArgument).
		rule(&joined.Blocks, k, t.Blocks[k], either(t.Blocks[k], ot.Blocks[k]))

		ft, mono := f.Value.Type()
		oft, otherMono := ot.Fields[i].Value.Type()
		if !mono || !otherMono {
			continue
		}
		// The function is given its parameters, so a function among them
		// must be what both take: the other way around.
		if param, did := join(ft, oft, !meet); did {
			joined.Fields[i].Value = hm.NewScheme(nil, param)
			changed = true
		}
	}
	if !changed {
		return t, false
	}
	return joined, true
}

var _ hm.Parameters = (*RecordType)(nil)

// PassedTo implements hm.Parameters: t, the parameters a function is called
// with, as params, those it has, get them (see omittable).
func (t *RecordType) PassedTo(params hm.Type) (hm.Type, bool) {
	own, ok := params.(*RecordType)
	if !ok || len(t.Defaulted) == 0 {
		return t, false
	}
	var passed *RecordType
	for i, f := range t.Fields {
		pt, omitted := t.omittable(f, own)
		if !omitted {
			continue
		}
		if passed == nil {
			passed = t.Clone().(*RecordType)
			passed.Named = t.Named
		}
		passed.Fields[i].Value = hm.NewScheme(nil, pt)
	}
	if passed == nil {
		return t, false
	}
	return passed, true
}

// omittable returns the type of what a function with the parameters own gets
// for f, when it is called as one with the parameters t, and whether that is
// other than f's own type: null too, where t has a default for f, so that
// callers may leave it out, and own has none.
func (t *RecordType) omittable(f Keyed[*hm.Scheme], own *RecordType) (hm.Type, bool) {
	ft, mono := f.Value.Type()
	if !mono || !t.Defaulted[f.Key] || own.Defaulted[f.Key] {
		return ft, false
	}
	if _, has := own.SchemeOf(f.Key); !has {
		return ft, false
	}
	orNull := hm.OrNull(ft)
	return orNull, !orNull.Eq(ft)
}

func (t *RecordType) Format(f fmt.State, c rune) {
	if t.Named != "" {
		_, _ = fmt.Fprint(f, t.Named)
	}
	_, _ = f.Write([]byte("{"))
	for i, v := range t.Fields {
		_, _ = fmt.Fprintf(f, "%s: %v", v.Key, v.Value)
		if i < len(t.Fields)-1 {
			_, _ = fmt.Fprintf(f, ", ")
		}
	}
	_, _ = f.Write([]byte("}"))
}

func (t *RecordType) String() string { return fmt.Sprintf("%v", t) }

type NonNullTypeNode struct {
	Elem TypeNode
}

var _ TypeNode = NonNullTypeNode{}

func (t NonNullTypeNode) ReferencedSymbols() []string {
	return t.Elem.ReferencedSymbols()
}

func (t NonNullTypeNode) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	e, err := t.Elem.Infer(ctx, env, fresh)
	if err != nil {
		return nil, fmt.Errorf("NonNullType.Infer: %w", err)
	}
	if ntv, ok := e.(hm.NullableTypeVariable); ok {
		// A generic body's `a` for a variable standing for nullable types
		// only is its a?, whose non-null form is a!.
		return hm.NonNullType{Type: ntv.TypeVariable}, nil
	}
	return hm.NonNullType{Type: e}, nil
}

type VariableTypeNode struct {
	// Name is the variable as written: one letter (`a`), or a longer
	// lowercase name (`msg`) that a type parameter list declares.
	Name string
	Loc  *SourceLocation
}

var _ TypeNode = VariableTypeNode{}

func (t VariableTypeNode) ReferencedSymbols() []string {
	return nil // Type variables don't reference other symbols
}

func (t VariableTypeNode) GetSourceLocation() *SourceLocation { return t.Loc }

func (t VariableTypeNode) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	tv := hm.NamedVar(t.Name)
	declared, isDeclared := typeParamVars(ctx)[tv]
	if isDeclared {
		tv = declared
	}
	if scoped, ok := scopedTypeVars(ctx)[tv]; ok {
		return scoped, nil
	}
	if !isDeclared && len(t.Name) > 1 {
		// Only one letter makes a variable by being written: a longer
		// name is a type parameter, declared by a list in scope.
		return nil, NewInferError(fmt.Errorf("type variable %s is not declared: a type variable named with more than one letter must be a type parameter, like the `%s` of `type Box[%s]`", t.Name, t.Name, t.Name), t)
	}
	return tv, nil
}

type scopedTypeVarsKey struct{}

// withScopedTypeVars brings a generic function's own type variables into
// scope for its body, as the rigid variables skolem maps them to: there, an
// `a` written in an annotation (`let r: a = v`, `v :: a`, a nested function's
// signature) is the function's `a`, which stands for whatever type the caller
// picks, not a new variable free to unify with anything. owner names the
// function (see rigidVars).
func withScopedTypeVars(ctx context.Context, owner string, skolem hm.Subs) context.Context {
	outer := scopedTypeVars(ctx)
	scoped := make(hm.Subs, len(outer)+len(skolem))
	for tv, t := range outer {
		scoped[tv] = t
	}
	var own []rigidVar
	for tv, t := range skolem {
		// Only written variables can be written again; fresh ones (from an
		// inferred default, say) have no name to write.
		if !tv.IsWritten() {
			continue
		}
		scoped[tv] = t
		if ntv, ok := t.(hm.NullableTypeVariable); ok {
			// A variable standing for nullable types only, `a?` in the
			// body (see inferFunctionType).
			t = ntv.TypeVariable
		}
		if rv, ok := t.(hm.TypeVariable); ok {
			own = append(own, rigidVar{tv: rv, letter: tv.Unbounded().String(), owner: owner})
		}
	}
	ctx = withRigidVars(ctx, own...)
	return context.WithValue(ctx, scopedTypeVarsKey{}, scoped)
}

func scopedTypeVars(ctx context.Context) hm.Subs {
	s, _ := ctx.Value(scopedTypeVarsKey{}).(hm.Subs)
	return s
}

type rigidVarsKey struct{}

// rigidVar is a rigid type variable in scope, the letter it is declared
// with, and the name of the generic function or type it belongs to.
type rigidVar struct {
	tv     hm.TypeVariable
	letter string
	owner  string
	// ofType is set for a generic type's parameter, in scope in the type's
	// body and methods, as opposed to a generic function's.
	ofType bool
}

// rigidVars returns the rigid type variables in scope: those of the generic
// functions and types ctx is written in, outermost first. scopedTypeVars
// says which of them a written letter names; an inner declaration may take
// a letter for a variable of its own (`inner[a]` in `outer[a]`), and the
// enclosing variable, though it can't be written there any more, is still
// the type of the values the inner code sees, so it stays listed here.
func rigidVars(ctx context.Context) []rigidVar {
	s, _ := ctx.Value(rigidVarsKey{}).([]rigidVar)
	return s
}

// withRigidVars brings rigid type variables into scope.
func withRigidVars(ctx context.Context, vars ...rigidVar) context.Context {
	if len(vars) == 0 {
		return ctx
	}
	outer := rigidVars(ctx)
	scope := make([]rigidVar, len(outer), len(outer)+len(vars))
	copy(scope, outer)
	for _, v := range vars {
		if !slices.ContainsFunc(outer, func(rv rigidVar) bool { return rv.tv == v.tv }) {
			scope = append(scope, v)
		}
	}
	return context.WithValue(ctx, rigidVarsKey{}, scope)
}

// withoutRigidVars takes rigid type variables back out of scope.
func withoutRigidVars(ctx context.Context, vars ...hm.TypeVariable) context.Context {
	outer := rigidVars(ctx)
	scope := make([]rigidVar, 0, len(outer))
	for _, rv := range outer {
		if !slices.Contains(vars, rv.tv) {
			scope = append(scope, rv)
		}
	}
	return context.WithValue(ctx, rigidVarsKey{}, scope)
}

type ObjectTypeField struct {
	Key  string
	Type TypeNode
}

type ObjectTypeNode struct {
	Fields []ObjectTypeField
}

var _ TypeNode = ObjectTypeNode{}

func (t ObjectTypeNode) ReferencedSymbols() []string {
	var symbols []string
	for _, field := range t.Fields {
		symbols = append(symbols, field.Type.ReferencedSymbols()...)
	}
	return symbols
}

func (t ObjectTypeNode) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	mod := newRecordType()
	for _, field := range t.Fields {
		fieldType, err := field.Type.Infer(ctx, env, fresh)
		if err != nil {
			return nil, fmt.Errorf("ObjectTypeNode.Infer: field %q: %w", field.Key, err)
		}
		scheme := hm.NewScheme(nil, fieldType)
		mod.Add(field.Key, scheme)
		// A record's fields are its data, readable wherever it is.
		mod.SetVisibility(field.Key, PublicVisibility)
	}
	return mod, nil
}

type FunTypeNode struct {
	Args []*FieldDecl
	Ret  TypeNode
}

var _ TypeNode = FunTypeNode{}

func (t FunTypeNode) ReferencedSymbols() []string {
	var symbols []string
	for _, arg := range t.Args {
		if arg.Type_ != nil {
			symbols = append(symbols, arg.Type_.ReferencedSymbols()...)
		}
		if arg.Value != nil {
			symbols = append(symbols, arg.Value.ReferencedSymbols()...)
		}
	}
	if t.Ret != nil {
		symbols = append(symbols, t.Ret.ReferencedSymbols()...)
	}
	return symbols
}

func (t FunTypeNode) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	var regularArgs []Keyed[*hm.Scheme]
	var directives []Keyed[[]*DirectiveApplication]
	var docStrings = make(map[string]string)
	var blockType *hm.FunctionType
	blockOptional := false

	trailing := trailingBlockParam(t.Args)
	for _, a := range t.Args {
		if a == trailing {
			blockOptional = a.Value != nil
			// This is a block parameter - infer it as a function type
			blockFnType, err := a.Type_.Infer(ctx, env, fresh)
			if err != nil {
				return nil, fmt.Errorf("FunTypeNode.Infer: block parameter: %w", err)
			}
			bt, ok := blockFnType.(*hm.FunctionType)
			if !ok {
				return nil, fmt.Errorf("FunTypeNode.Infer: block parameter must be a function type, got %T", blockFnType)
			}
			blockType = bt
		} else {
			// Regular argument
			dt, err := a.Type_.Infer(ctx, env, fresh)
			if err != nil {
				return nil, fmt.Errorf("FunTypeNode.Infer: %w", err)
			}

			// Apply the same nullable transformation as in inferFunctionArguments
			signatureType := paramSignatureType(a, dt)

			regularArgs = append(regularArgs, Keyed[*hm.Scheme]{
				Key:   a.Name.Name,
				Value: hm.NewScheme(nil, signatureType),
			})
			if len(a.Directives) > 0 {
				directives = append(directives, Keyed[[]*DirectiveApplication]{
					Key:   a.Name.Name,
					Value: a.Directives,
				})
			}
			// Capture doc string if present
			if a.DocString != "" {
				docStrings[a.Name.Name] = a.DocString
			}
		}
	}

	ret, err := t.Ret.Infer(ctx, env, fresh)
	if err != nil {
		return nil, fmt.Errorf("FunTypeNode.Infer: %w", err)
	}

	// Include directives and doc strings in args type
	argsRec := NewRecordType("", regularArgs...)
	argsRec.Directives = directives
	argsRec.DocStrings = docStrings
	argsRec.Defaulted = defaultedParams(t.Args)
	argsRec.Required = requiredVarParams(t.Args)
	markBlockParams(argsRec, t.Args, trailing)

	// Create function type with optional block parameter
	fnType := hm.NewFnType(argsRec, ret)
	if blockType != nil {
		fnType.SetBlock(blockType)
		fnType.SetBlockOptional(blockOptional)
	}
	return fnType, nil
}

// not needed yet
//
// type RecordTypeNode struct {
// 	Named  string
// 	Fields []FieldDecl
// }

// var _ TypeNode = RecordTypeNode{}

// func (t RecordTypeNode) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
// 	fields := make([]Keyed[*hm.Scheme], len(t.Fields))
// 	for i, f := range t.Fields {
// 		dt, err := f.Type_.Infer(ctx, env, fresh)
// 		if err != nil {
// 			return nil, fmt.Errorf("RecordType.Infer: %w", err)
// 		}
// 		// TODO: more scheme/type awkwardness, double check this
// 		// TODO: should we infer from value?
// 		fields[i] = Keyed[*hm.Scheme]{Key: f.Named, Value: hm.NewScheme(nil, dt)}
// 	}
// 	return NewRecordType(t.Named, fields...), nil
// }
