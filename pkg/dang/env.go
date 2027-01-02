package dang

import (
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/vito/dang/v2/pkg/hm"
	"github.com/vito/dang/v2/pkg/introspection"
)

type BindingOriginKind int

const (
	BindingOriginUnknown BindingOriginKind = iota
	BindingOriginLocal
	BindingOriginImport
)

type BindingOrigin struct {
	Kind        BindingOriginKind
	ImportNames []string
	Qualified   bool
}

func LocalBindingOrigin() BindingOrigin {
	return BindingOrigin{Kind: BindingOriginLocal}
}

func ImportedBindingOrigin(importName string, qualified bool) BindingOrigin {
	return BindingOrigin{Kind: BindingOriginImport, ImportNames: []string{importName}, Qualified: qualified}
}

func (o BindingOrigin) IsUnqualifiedImport() bool {
	return o.Kind == BindingOriginImport && !o.Qualified
}

func (o BindingOrigin) AddImportProvider(importName string) BindingOrigin {
	if o.Kind != BindingOriginImport {
		return ImportedBindingOrigin(importName, false)
	}
	if slices.Contains(o.ImportNames, importName) {
		return o
	}
	o.ImportNames = append(o.ImportNames, importName)
	return o
}

func (o BindingOrigin) ConflictingImports() []string {
	if !o.IsUnqualifiedImport() || len(o.ImportNames) < 2 {
		return nil
	}
	return o.ImportNames
}

// TypeScope is both a typing environment (hm.Env: name->scheme value bindings)
// and a type in its own right (hm.Type), so a declared type can appear in type
// positions while also carrying a namespace of members. On top of hm.Env it
// tracks three kinds of named symbol -- types, values, and directives -- each
// with parallel origin and conflict bookkeeping, plus docs and visibility.
//
// Throughout, the Local* variants consult only this scope; their non-Local
// counterparts fall back to Parent.
type TypeScope interface {
	hm.Env
	hm.Type

	// Named types declared or imported into this scope.
	NamedType(string) (TypeScope, bool)
	LocalNamedType(string) (TypeScope, bool)
	AddObject(string, TypeScope)
	NamedTypes() iter.Seq2[string, TypeScope]

	// Value/field bindings. hm.Env supplies SchemeOf/Add; these extend it.
	LocalSchemeOf(string) (*hm.Scheme, bool)
	Bindings(visibility Visibility) iter.Seq2[string, *hm.Scheme]
	SetVisibility(string, Visibility)

	// Directives: declarations (Add/GetDirective) and the applications
	// attached to a named member (Set/GetDirectives).
	AddDirective(string, *DirectiveDecl)
	GetDirective(string) (*DirectiveDecl, bool)
	SetDirectives(string, []*DirectiveApplication)
	GetDirectives(string) []*DirectiveApplication

	// Documentation, for individual members and for the scope itself.
	SetDocString(string, string)
	GetDocString(string) (string, bool)
	SetTypeDocString(string)
	GetTypeDocString() string

	// Binding origins: where each symbol came from (local vs which import),
	// tracked separately for types, values, and directives.
	SetTypeOrigin(string, BindingOrigin)
	LocalTypeOrigin(string) (BindingOrigin, bool)
	SetValueOrigin(string, BindingOrigin)
	LocalValueOrigin(string) (BindingOrigin, bool)
	SetDirectiveOrigin(string, BindingOrigin)
	LocalDirectiveOrigin(string) (BindingOrigin, bool)

	// Import-conflict detection: returns the imports that provide a name when
	// more than one does (nil if there is no conflict).
	CheckTypeConflict(symbolName string) []string
	CheckValueConflict(symbolName string) []string
	CheckDirectiveConflict(directiveName string) []string
}

// Kind represents the kind of a type.
type Kind int

const (
	ObjectKind Kind = iota
	EnumKind
	ScalarKind
	InterfaceKind
	UnionKind
	InputKind
	// CollectionKind is the kind of List and Map (see collections.go).
	CollectionKind
)

func (k Kind) String() string {
	switch k {
	case ObjectKind:
		return "object"
	case EnumKind:
		return "enum"
	case ScalarKind:
		return "scalar"
	case InterfaceKind:
		return "interface"
	case UnionKind:
		return "union"
	case InputKind:
		return "input"
	case CollectionKind:
		return "collection"
	default:
		return "unknown"
	}
}

func KindFromGraphQLKind(typeKind introspection.TypeKind) (Kind, error) {
	switch typeKind {
	case introspection.TypeKindScalar:
		return ScalarKind, nil
	case introspection.TypeKindObject:
		return ObjectKind, nil
	case introspection.TypeKindInterface:
		return InterfaceKind, nil
	case introspection.TypeKindUnion:
		return UnionKind, nil
	case introspection.TypeKindEnum:
		return EnumKind, nil
	case introspection.TypeKindInputObject:
		return InputKind, nil
	default:
		return -1, fmt.Errorf("unsupported GraphQL type kind: %s", typeKind)
	}
}

// Type is a declared named type -- object, interface, scalar, enum, union,
// input, or collection, distinguished by Kind. It is deliberately one Kind-tagged struct
// rather than a struct per kind, because every named type is uniformly a scope
// (it implements TypeScope): it can carry value bindings and nested named
// types. That uniformity is the point. A scalar like String having methods, an
// object like Container having fields, and Regexp exposing a nested Regexp.Match
// type are all the same machinery -- members attach to any named type, the way
// Ruby attaches methods to any object.
//
// The Kind tag also mirrors GraphQL introspection's __Type, which is itself one
// type with a kind enum; that keeps schema import a near 1:1 mapping (see
// KindFromGraphQLKind). The cost is that kind-specific behavior is gated
// by Kind checks rather than enforced by the type system.
type Type struct {
	Named string
	Kind  Kind

	// Qualifier is the import/module alias used for display-only type names.
	Qualifier string

	// SourceSchema is the introspection schema this type was imported from,
	// or nil for user-declared types. It lets static analysis recover facts
	// the hm.Type mapping erases — most importantly whether a field's
	// underlying GraphQL return type is a scalar leaf (the request executes
	// at the call site) or an object (the call only extends a lazy query
	// chain), which @expectedType rewriting otherwise makes indistinguishable.
	SourceSchema *introspection.Schema

	Parent TypeScope

	localBinding

	// Private namespace aliases belong to the importing scope, never to
	// a shared schema type. Repeated block imports keep the first slot.
	namespaceSlots map[string]string

	objects          map[string]TypeScope
	vars             map[string]*hm.Scheme
	varOrder         []string
	visibility       map[string]Visibility
	directives       map[string]*DirectiveDecl
	typeOrigins      map[string]BindingOrigin
	valueOrigins     map[string]BindingOrigin
	directiveOrigins map[string]BindingOrigin
	fieldDirectives  map[string][]*DirectiveApplication
	docStrings       map[string]string
	typeDocString    string

	// pending names the variables declared here whose types are still to be
	// inferred (see FieldDecl.reserve and sessionEntry.reserve). They aren't bound yet,
	// but they already shadow the scopes around this one, and what an earlier
	// entry of a session bound here: a lookup reaching a pending name finds
	// nothing, rather than a binding (an import, a builtin) that evaluation
	// wouldn't read.
	pending map[string]bool

	// Type-level dynamic scope type
	dynamicScopeType hm.Type

	// narrowed marks names bound here only as flow-sensitive refinements of
	// an outer binding (see applyNarrowings).
	narrowed map[string]bool
	// narrowings holds the refinements applied in this frame, including of
	// names it declares.
	narrowings map[string]*Narrowing
	// pathNarrowings holds the refinements of paths of stored fields from
	// immutable locals applied in this frame, by key (see narrowPath).
	pathNarrowings map[string]*Narrowing
	// rootSchemes holds the declared schemes of the names a refinement in
	// this frame, which declares them, replaced (see applyNarrowings).
	rootSchemes map[string]*hm.Scheme

	// weakDecls keeps alive the declarations of the bindings here whose
	// types have weak variables, and so their cells (see keepWeakCells).
	weakDecls map[*FieldDecl]struct{}

	// session is set on the top-level frame of an interactive session (see
	// session.go): which later entries' redefinitions earlier code depends on.
	session *sessionState

	// Scalar-body runtime hooks: Dang-defined methods and the new()
	// materialization hook for scalars declared with a body. Written once by
	// ScalarDecl.Eval and frozen afterwards (see SetScalarMethods).
	scalarMethods *Object
	scalarHook    *scalarHook
	// goScalarHook is the Go-native counterpart of scalarHook, for builtin
	// scalars whose validation cannot be expressed in Dang (Regexp's compile
	// check). Registered once at stdlib init.
	goScalarHook func(raw string) (string, error)

	// How the type stands in for the interfaces it implements (see
	// runtime_types.go). receiverPlans read its parameters off an
	// interface's arguments, and methodsFor are its methods as their
	// declaration fitted them to an interface's: both written once, when
	// the declaration is checked. fits caches the same for interfaces it
	// only has the shape of, asked for when a method is first read through
	// one; made on first use (see fitCache).
	receiverPlans map[*Type]receiverPlan
	methodsFor    map[interfaceMethod]fnHandoff
	fits          *sync.Map

	// Interface tracking
	interfaces   []TypeScope // Interfaces this type implements
	implementers []TypeScope // Types that implement this interface (for interface modules)

	// An interface with outstanding field signatures cannot be satisfied
	// by shape until they resolve (see InterfaceDecl.hoistFields).
	incompleteContract bool

	// Narrowed projections (inline fragment selections) create modules
	// with a subset of fields.  Canonical points back to the full type
	// so that runtime type matching can use identity instead of names.
	Canonical *Type
	// narrowedFrom is the union or interface a selection's inline
	// fragments narrowed into this union of projections (see
	// sameProjection).
	narrowedFrom *Type

	// Union tracking
	members []TypeScope // Member types of this union (for union modules)
	unions  []TypeScope // Unions this type is a member of

	// Metaclass support: a type T that declares static members (a self { }
	// block) gets a companion meta-type describing the *name* T (as opposed to
	// instances of T). Static members' schemes live on the meta-type's own
	// scheme table, distinct from instance members on T, so `T.static` and
	// `value.instance` resolve separately and can never collide. See the
	// type-statics design.
	meta    *Type   // companion meta-type; lazily created via MetaType
	metaOf  *Type   // non-nil iff THIS is a meta-type, pointing to the instance type it describes
	statics *Object // runtime namespace of static members; nil until a self { } block is evaluated

	// homeModule identifies the compilation unit (directory module, single
	// file, or the prelude) this type was declared in. It powers module-level
	// visibility: a `let` member is reachable anywhere within its home module
	// but rejected from another module. Stamped once at declareLocalType from
	// the module scope threaded through the inference context; nil for types
	// not created that way (builtins, schema-derived, anonymous records), for
	// which visibility is never enforced. See moduleScope.
	homeModule *moduleScope

	// importedAs names a native Dang module's declarations, which importers
	// see as its namespace (dangModule.exportsType), by the import that
	// first loaded it; each import's namespace is named as that import
	// names it (see dangModule.namespace). The type itself is unnamed, like
	// a record, so messages use this instead. Empty for every other type.
	importedAs string

	// localFrame is the frame declaring this type when that is a function,
	// block or type body rather than its module's top level; nil otherwise.
	// Such a type gets a constructor per evaluation of its declaring scope
	// (per call, per instance), so only code inside that scope can decode
	// into it: see checkDecodeTarget. Stamped once at declareLocalType.
	localFrame TypeScope

	// captured are the rigid type variables in scope where the type is
	// declared: those of the generic functions and types whose bodies
	// enclose it (see captures.go). Stamped at declareLocalType.
	captured hm.TypeVarSet

	// constructorType is an object type's constructor signature, recorded
	// when its declaration is hoisted, or a schema input object's, recorded
	// when its schema is loaded. checkDecodeTarget reads its parameters (the
	// fields decoding constructs), and decoding builds input objects from it.
	constructorType *hm.FunctionType

	// declaredInSource marks a type declared in Dang source (see
	// declareLocalType), as opposed to a builtin or schema type. A declared
	// object type always has a constructor, so the decode-target check never
	// faults one whose constructor signature failed to check (see
	// hasDecodableShape).
	declaredInSource bool

	// builtinImports marks the frame of builtin imports below a module's
	// own frame (see builtinImportsTypeScope).
	builtinImports bool

	// fragment is the named fragment this anonymous record is the type of,
	// as its name, a structural alias: it shows as the fragment's name and
	// is equal to any record of its shape (see FragmentDecl.declare).
	fragment *FragmentDecl
	// Non-nil only on a fragment alias awaiting its inferred fields (see
	// awaitsFields): the checks of implemented interfaces to make again
	// once the record is known.
	pendingImplements []func() error

	// late are the members, by name, that have no type until the type's body
	// is inferred, while it and the fragments beside it are (see
	// fragment_order.go).
	late map[string]*lateMember
	// lateLinks is set as late is, for a type nested in another's body.
	lateLinks *lateLinks

	// Generic types (see generics.go). typeParams are a generic type's
	// parameters; origin and typeArgs make an instance of one, whose
	// members are its origin's read for its arguments. instances interns an
	// origin's instances. genericSupers are the generic interfaces and
	// unions a type belongs to, and memberArgs a generic union's members'
	// arguments, in terms of the declaring type's parameters.
	typeParams []hm.TypeVariable
	// nonNullParams says which parameters stand for non-null types only (see
	// TypeParam.requiresNonNull), nil for none: each `a` in the type's members
	// is then the variable's non-null form, and no instance has an argument
	// that may be null.
	nonNullParams []bool
	// paramOwners say whose typeParams are, for as long as the type is
	// held (see noteRigidOwner).
	paramOwners []*rigidOwner
	// variances are a generic type's parameters' variances, declared or
	// inferred (see variance.go), nil when all are invariant.
	variances []hm.Variance
	// inference is how the variances of the parameters without a mark are
	// inferred, nil when all have one (see variance_infer.go).
	inference *varianceInference
	// methods are an object or scalar type's members declared as methods
	// (with a body), or a meta-type's static ones, as opposed to fields,
	// whatever their types. They are the type's own code, so can't be
	// assigned (see fixed_methods.go). A builtin's have no declaration.
	methods map[string]*FunDecl
	// extensions are the extensions of an object type (see extend.go), and
	// conditional those of its members that only some of its instances have,
	// by name, with the extension adding each. extends is set on the frame
	// such members are declared in.
	extensions  []*typeExtension
	conditional map[string]*typeExtension
	extends     *typeExtension
	// blockFields are an object type's fields declared as block fields (see
	// FieldDecl.BlockField).
	blockFields   map[string]bool
	origin        *Type
	typeArgs      []hm.Type
	instances     *instanceTable
	genericSupers []genericSuper
	memberArgs    map[*Type][]hm.Type
	// processWide marks a generic type's origin that belongs to no program,
	// such as List, whose instances are not interned: every program would
	// share the one table, and its lock, for the types they make most.
	processWide bool
	// ctorVars are the flexible variables a generic type's constructor
	// signature has for its parameters.
	ctorVars []hm.TypeVariable

	// record marks an anonymous record type: a `{{ }}` literal's or
	// selection's, or one written `{{b: Int!}}`. It is its fields' types
	// and nothing else, so they are part of it for substitution and
	// unification (see record_type.go). No other unnamed *Type is: a
	// scope's bindings are not what the scope is.
	record bool
}

func NewType(name string, kind Kind) *Type {
	// The maps are made on first write (see setIn): most types, such as the
	// scope built for each builtin method call, never bind anything, and
	// reading a nil map is the same as reading an empty one.
	return &Type{
		Named: name,
		Kind:  kind,
	}
}

// setIn sets m[k] = v, making the map first if it is nil.
func setIn[K comparable, V any](m *map[K]V, k K, v V) {
	if *m == nil {
		*m = make(map[K]V)
	}
	(*m)[k] = v
}

func gqlFieldToTypeNode(mod TypeScope, field *introspection.Field) (hm.Type, error) {
	return gqlOutputTypeRefToTypeNode(mod, field.TypeRef, field.Directives.ExpectedType())
}

func gqlOutputTypeRefToTypeNode(mod TypeScope, ref *introspection.TypeRef, expectedType string) (hm.Type, error) {
	switch ref.Kind {
	case introspection.TypeKindList:
		inner, err := gqlOutputTypeRefToTypeNode(mod, ref.OfType, expectedType)
		if err != nil {
			return nil, err
		}
		// Lists of objects, interfaces and unions use GraphQLListType (not
		// directly iterable). Lists of scalars and enums are regular lists.
		if ref.OfType.IsComposite() {
			return GraphQLListType{inner}, nil
		}
		return ListOf(inner), nil
	case introspection.TypeKindNonNull:
		inner, err := gqlOutputTypeRefToTypeNode(mod, ref.OfType, expectedType)
		if err != nil {
			return nil, err
		}
		return hm.NonNullType{Type: inner}, nil
	case introspection.TypeKindScalar:
		if ref.Name == "ID" && expectedType != "" {
			t, found := mod.NamedType(expectedType)
			if !found {
				return nil, fmt.Errorf("expected type %q not found", expectedType)
			}
			return t, nil
		}
		fallthrough
	default:
		t, found := mod.NamedType(ref.Name)
		if !found {
			return nil, fmt.Errorf("%s %q not found", ref.Kind, ref.Name)
		}
		return t, nil
	}
}

func gqlInputToTypeNode(mod TypeScope, input introspection.InputValue) (hm.Type, error) {
	return gqlInputTypeRefToTypeNode(mod, input.TypeRef, input.Directives.ExpectedType())
}

func gqlInputTypeRefToTypeNode(mod TypeScope, ref *introspection.TypeRef, expectedType string) (hm.Type, error) {
	switch ref.Kind {
	case introspection.TypeKindList:
		inner, err := gqlInputTypeRefToTypeNode(mod, ref.OfType, expectedType)
		if err != nil {
			return nil, err
		}
		return ListOf(inner), nil
	case introspection.TypeKindNonNull:
		inner, err := gqlInputTypeRefToTypeNode(mod, ref.OfType, expectedType)
		if err != nil {
			return nil, err
		}
		return hm.NonNullType{Type: inner}, nil
	case introspection.TypeKindScalar:
		if expectedType != "" && ref.Name == "ID" {
			t, found := mod.NamedType(expectedType)
			if !found {
				return nil, fmt.Errorf("expected type %q not found", expectedType)
			}
			return t, nil
		}
		fallthrough
	default:
		t, found := mod.NamedType(ref.Name)
		if !found {
			return nil, fmt.Errorf("%s %q not found", ref.Kind, ref.Name)
		}
		return t, nil
	}
}

var Prelude *Type

func init() {
	Prelude = NewType("Prelude", ObjectKind)

	// Install built-in types
	Prelude.AddObject("ID", IDType)
	Prelude.AddObject("String", StringType)
	Prelude.AddObject("Int", IntType)
	Prelude.AddObject("Float", FloatType)
	Prelude.AddObject("Boolean", BooleanType)
	Prelude.AddObject("List", ListTypeModule)
	Prelude.AddObject("Map", MapTypeModule)

	// Install regex types so user code can refer to them by name, and the
	// Regexp(...) constructor value so a pattern can be built explicitly
	// (the runtime ScalarConstructor is bound in addBuiltinFunctions).
	Prelude.AddObject("Regexp", RegexpType)
	Prelude.Add("Regexp", hm.NewScheme(nil, regexpConstructorType()))
	RegexpType.AddObject("Match", MatchType)

	// Decoded, the type of decoded data not yet given a type, is not a
	// module, so it is registered beside the Prelude's objects.
	registerPreludeType(DecodedType{}, "decoded data not yet given a type: any shape, read at a type by a cast or a typed slot")

	// Install Error interface with message field
	Prelude.AddObject("Error", ErrorType)
	ErrorType.Add("message", hm.NewScheme(nil, hm.NewFnType(NewRecordType(""), hm.NonNullType{Type: StringType})))
	ErrorType.SetVisibility("message", PublicVisibility)

	// Install the built-in error taxonomy. BasicError is the concrete type
	// behind `raise "msg"`; AssertionError comes from failed assert{} blocks;
	// RuntimeError covers interpreter faults (division by zero, null
	// assertions, coercion failures); GraphQLError carries errors returned in
	// a GraphQL response. Classification happens in extractErrorValue.
	for _, errMod := range []*Type{BasicErrorType, AssertionErrorType, RuntimeErrorType, GraphQLErrorType} {
		Prelude.AddObject(errMod.Named, errMod)
		errMod.Add("message", hm.NewScheme(nil, hm.NonNullType{Type: StringType}))
		errMod.SetVisibility("message", PublicVisibility)
		errMod.AddInterface(ErrorType)
		ErrorType.AddImplementer(errMod)
	}

	// GraphQLError additionally exposes the response path and extensions.
	// extensions is the JSON-encoded extensions object ("{}" when absent),
	// text to decode at whatever type the caller expects.
	GraphQLErrorType.Add("path", hm.NewScheme(nil, NonNull(ListOf(NonNull(StringType)))))
	GraphQLErrorType.SetVisibility("path", PublicVisibility)
	GraphQLErrorType.Add("extensions", hm.NewScheme(nil, hm.NonNullType{Type: StringType}))
	GraphQLErrorType.SetVisibility("extensions", PublicVisibility)

	// Register standard library builtins
	registerStdlib()

	// Register builtin function types from the registry
	registerBuiltinTypes()
}

// NewPreludeTypeScope creates the type scope of a module: an empty frame for
// its declarations and imports, over the builtin imports (see
// builtin_imports.go), over the prelude.
func NewPreludeTypeScope(name string) *OverlayTypeScope {
	loadPrelude()
	mod := NewType(name, ObjectKind)
	return &OverlayTypeScope{primary: mod, lexical: builtinImportsTypeScope()}
}

// graphQLBuiltinScalars holds GraphQL's built-in scalars, the only types every
// schema has without declaring them, as Dang's types. It is the fallback of a
// schema's type scope instead of the prelude, so an import's namespace holds
// what the schema defines and nothing of Dang's own: `Test.String` resolves,
// but `Test.Path` and `Test.toString` (unless the schema has a toString) don't.
var graphQLBuiltinScalars = func() *Type {
	scope := NewType("", ObjectKind)
	for _, t := range []*Type{IDType, StringType, IntType, FloatType, BooleanType} {
		scope.AddObject(t.Named, t)
	}
	return scope
}()

// TypeScopeFromSchema builds the type scope of the schema import name. It fails
// on a schema that names a type it doesn't define.
func TypeScopeFromSchema(name string, schema *introspection.Schema) (TypeScope, error) {
	env := &OverlayTypeScope{primary: NewType(name, ObjectKind), lexical: graphQLBuiltinScalars}

	isBuiltinScalar := func(t *introspection.Type) bool {
		if t.Kind != introspection.TypeKindScalar {
			return false
		}
		switch t.Name {
		case "ID", "String", "Int", "Float", "Boolean":
			return true
		default:
			return false
		}
	}

	for _, t := range schema.Directives {
		var args []*FieldDecl
		for _, arg := range t.Args {
			args = append(args, &FieldDecl{
				Name: &Symbol{
					Name: arg.Name,
				},
				Type_:     introspectionTypeRefToTypeNode(arg.TypeRef),
				DocString: arg.Description,
			})
		}
		var locations []DirectiveLocation
		for _, loc := range t.Locations {
			locations = append(locations, DirectiveLocation{Name: loc})
		}
		directive := &DirectiveDecl{
			Name:      t.Name,
			Args:      args,
			Locations: locations,
			DocString: t.Description,
			declScope: env,
		}
		env.AddDirective(t.Name, directive)
	}

	// Track schema-owned types separately from env.NamedType. env has GraphQL's
	// built-in scalars as a lexical fallback, which must not participate in
	// schema declaration ownership.
	schemaTypes := map[string]TypeScope{}
	var mutationSchemes []*hm.Scheme
	defer func() {
		// The Mutation is a way into the import (see graphql_check.go).
		if q, ok := schemaTypes[schema.QueryType.Name].(*Type); ok {
			for _, s := range mutationSchemes {
				markGQLEntry(s, q, true)
			}
		}
	}()

	for _, t := range schema.Types {
		var sub TypeScope
		if isBuiltinScalar(t) {
			var found bool
			sub, found = env.lexical.NamedType(t.Name)
			if !found {
				slog.Warn("built-in scalar not found", "type", t.Name)
				continue
			}
		} else {
			var found bool
			sub, found = schemaTypes[t.Name]
			if !found {
				kind, err := KindFromGraphQLKind(t.Kind)
				if err != nil {
					slog.Warn("skipping unsupported type", "type", t.Name, "kind", t.Kind, "error", err)
					continue
				}
				sub = NewType(t.Name, kind)
				if subMod, ok := sub.(*Type); ok {
					subMod.Qualifier = name
					subMod.SourceSchema = schema
				}
				// Store type description as module documentation
				if t.Description != "" {
					sub.SetTypeDocString(t.Description)
				}
				schemaTypes[t.Name] = sub
				env.AddObject(t.Name, sub)
			}
		}
		if t.Name == schema.QueryType.Name {
			// TODO: "lexical" is maybe not the right word anymore
			env.lexical = &OverlayTypeScope{primary: sub, lexical: env.lexical}
		}
		// Expose the Mutation type as a named value (not lexical) so fields
		// are accessed via Mutation.fieldName rather than bare names.
		if isMutationRoot(schema, t.Name) {
			scheme := hm.NewScheme(nil, NonNull(sub))
			env.Add(t.Name, scheme)
			env.SetVisibility(t.Name, PublicVisibility)
			mutationSchemes = append(mutationSchemes, scheme)
		}
	}

	// Make enum types available as values in the module
	for _, t := range schema.Types {
		if t.Kind == introspection.TypeKindEnum {
			sub, found := schemaTypes[t.Name]
			if found {
				// Bind the enum's namespace; its members are filled in with
				// the enum's values below.
				if subMod, ok := sub.(*Type); ok {
					env.Add(t.Name, hm.NewScheme(nil, typeNameValueType(subMod)))
					env.SetVisibility(t.Name, PublicVisibility)
				}
			}
		}
	}

	// Make custom scalar types available as values in the module
	for _, t := range schema.Types {
		if t.Kind == introspection.TypeKindScalar {
			// Skip built-in scalars (String, Int, Float, Boolean, ID)
			if isBuiltinScalar(t) {
				continue
			}
			sub, found := schemaTypes[t.Name]
			if !found {
				continue
			}
			// Add the scalar type as a scheme. Its name is its namespace (the
			// meta-type), not a value of the scalar.
			var scalarScheme *hm.Scheme
			if subMod, ok := sub.(*Type); ok {
				scalarScheme = hm.NewScheme(nil, typeNameValueType(subMod))
			} else {
				scalarScheme = hm.NewScheme(nil, sub)
			}
			env.Add(t.Name, scalarScheme)
			env.SetVisibility(t.Name, PublicVisibility)
		}
	}

	// Make interface types available as values in the module
	for _, t := range schema.Types {
		if t.Kind == introspection.TypeKindInterface {
			sub, found := schemaTypes[t.Name]
			if found {
				if subMod, ok := sub.(*Type); ok {
					env.Add(t.Name, hm.NewScheme(nil, typeNameValueType(subMod)))
					env.SetVisibility(t.Name, PublicVisibility)
				}
			}
		}
	}

	// Make union types available as values in the module
	for _, t := range schema.Types {
		if t.Kind == introspection.TypeKindUnion {
			sub, found := schemaTypes[t.Name]
			if found {
				if subMod, ok := sub.(*Type); ok {
					env.Add(t.Name, hm.NewScheme(nil, typeNameValueType(subMod)))
					env.SetVisibility(t.Name, PublicVisibility)
				}
			}
		}
	}

	// Make input object types available as constructors:
	// UserSort(field: ..., direction: ...) creates a UserSort value
	for _, t := range schema.Types {
		if t.Kind == introspection.TypeKindInputObject {
			sub, found := schemaTypes[t.Name]
			if found {
				args := NewRecordType("")
				// The constructor evaluation binds (populateSchemaFunctions)
				// keeps defaulted fields non-null; decoding builds input
				// objects with the same signature.
				decodeArgs := NewRecordType("")
				for _, f := range t.InputFields {
					fieldType, err := gqlInputToTypeNode(env, f)
					if err != nil {
						continue
					}
					decodeArgs.Add(f.Name, hm.NewScheme(nil, fieldType))
					if f.DefaultValue != nil {
						if nn, ok := fieldType.(hm.NonNullType); ok {
							fieldType = nn.Type
						}
					}
					args.Add(f.Name, hm.NewScheme(nil, fieldType))
				}
				constructorType := hm.NewFnType(args, NonNull(sub))
				env.Add(t.Name, hm.NewScheme(nil, constructorType))
				env.SetVisibility(t.Name, PublicVisibility)
				// Decoding builds input objects from this (see constructorFor).
				if subMod, ok := sub.(*Type); ok {
					subMod.constructorType = hm.NewFnType(decodeArgs, NonNull(sub))
				}
			}
		}
	}

	for _, t := range schema.Types {
		install, found := schemaTypes[t.Name]
		if !found {
			// Built-in GraphQL scalars come from graphQLBuiltinScalars (the
			// schema scope's fallback) and have no schema fields to install.
			// All schema-owned types were recorded above.
			continue
		}

		// Input objects: register their fields so they can be used as constructors
		if t.Kind == introspection.TypeKindInputObject {
			for _, f := range t.InputFields {
				fieldType, err := gqlInputToTypeNode(env, f)
				if err != nil {
					return nil, fmt.Errorf("%s.%s: %w", t.Name, f.Name, err)
				}
				if f.DefaultValue != nil {
					// Optional field: make nullable in the type
					if nn, ok := fieldType.(hm.NonNullType); ok {
						fieldType = nn.Type
					}
				}
				install.Add(f.Name, hm.NewScheme(nil, fieldType))
				install.SetVisibility(f.Name, PublicVisibility)
				if f.Description != "" {
					install.SetDocString(f.Name, f.Description)
				}
			}
		}

		// Assign enum values as string fields for enum types
		if t.Kind == introspection.TypeKindEnum {
			for _, enumVal := range t.EnumValues {
				// Enum values are represented with the enum type itself
				install.Add(enumVal.Name, hm.NewScheme(nil, NonNull(install)))
				// Enum values are public by default
				install.SetVisibility(enumVal.Name, PublicVisibility)
				// Store enum value description as documentation
				if enumVal.Description != "" {
					install.SetDocString(enumVal.Name, enumVal.Description)
				}
			}
			// Add the values() method that returns all enum values as a list
			valuesType := hm.NewScheme(nil, NonNull(ListOf(NonNull(install))))
			install.Add("values", valuesType)
			install.SetVisibility("values", PublicVisibility)
			if enumMod, ok := install.(*Type); ok {
				enumNamespaceType(enumMod)
			}
		}

		for _, f := range t.Fields {
			ret, err := gqlFieldToTypeNode(env, f)
			if err != nil {
				return nil, fmt.Errorf("%s.%s: %w", t.Name, f.Name, err)
			}

			args := NewRecordType("")
			for _, arg := range f.Args {
				argType, err := gqlInputToTypeNode(env, arg)
				if err != nil {
					return nil, fmt.Errorf("%s.%s(%s:): %w", t.Name, f.Name, arg.Name, err)
				}
				if arg.DefaultValue != nil {
					// If an argument has a default, make sure it's nullable in the
					// function signature.
					t, ok := argType.(hm.NonNullType)
					if ok {
						argType = t.Type
					}
				}
				args.Add(arg.Name, hm.NewScheme(nil, argType))
				if arg.Description != "" {
					if args.DocStrings == nil {
						args.DocStrings = make(map[string]string)
					}
					args.DocStrings[arg.Name] = arg.Description
				}
			}
			scheme := hm.NewScheme(nil, hm.NewFnType(args, ret))
			install.Add(f.Name, scheme)
			if t.Name == schema.QueryType.Name {
				// A way into the import (see graphql_check.go).
				if q, ok := install.(*Type); ok {
					markGQLEntry(scheme, q, false)
				}
			}
			// GraphQL schema fields are public by default
			install.SetVisibility(f.Name, PublicVisibility)
			// Store field description as documentation
			if f.Description != "" {
				install.SetDocString(f.Name, f.Description)
			}
		}
	}

	// Link interface implementations
	for _, t := range schema.Types {
		// Skip types that don't implement any interfaces
		if len(t.Interfaces) == 0 {
			continue
		}

		implType, found := schemaTypes[t.Name]
		if !found {
			continue
		}

		// For each interface this type implements
		for _, iface := range t.Interfaces {
			ifaceModule, found := schemaTypes[iface.Name]
			if !found {
				slog.Warn("interface not found", "interface", iface.Name, "implementer", t.Name)
				continue
			}

			// Link them together
			if implMod, ok := implType.(*Type); ok {
				implMod.AddInterface(ifaceModule)
			}
			if ifaceMod, ok := ifaceModule.(*Type); ok {
				ifaceMod.AddImplementer(implType)
			}
		}
	}

	// Link union members
	for _, t := range schema.Types {
		if t.Kind != introspection.TypeKindUnion {
			continue
		}

		unionType, found := schemaTypes[t.Name]
		if !found {
			continue
		}

		unionMod, ok := unionType.(*Type)
		if !ok {
			continue
		}

		for _, member := range t.PossibleTypes {
			memberType, found := schemaTypes[member.Name]
			if !found {
				slog.Warn("union member not found", "union", t.Name, "member", member.Name)
				continue
			}

			unionMod.LinkMember(memberType)
		}
	}

	return env, nil
}

func introspectionTypeRefToTypeNode(ref *introspection.TypeRef) TypeNode {
	switch ref.Kind {
	case introspection.TypeKindList:
		return ListTypeNode{
			Elem: introspectionTypeRefToTypeNode(ref.OfType),
		}
	case introspection.TypeKindNonNull:
		return NonNullTypeNode{
			Elem: introspectionTypeRefToTypeNode(ref.OfType),
		}
	default:
		name := ref.Name
		if ref.Name == "" {
			name = "-INVALID_NAME_MISSING-"
		}
		return &NamedTypeNode{
			Name: name,
		}
	}
}

func (e *Type) Bindings(visibility Visibility) iter.Seq2[string, *hm.Scheme] {
	if e.origin != nil {
		return func(yield func(string, *hm.Scheme) bool) {
			for name, s := range e.origin.Bindings(visibility) {
				if !yield(name, e.instScheme(s)) {
					return
				}
			}
		}
	}
	e.noteFieldRead()
	for _, m := range e.late {
		m.read = true
	}
	return func(yield func(string, *hm.Scheme) bool) {
		seen := map[string]bool{}
		for _, name := range e.varOrder {
			v, ok := e.vars[name]
			if !ok {
				continue
			}
			seen[name] = true
			if e.visibility[name] >= visibility {
				if !yield(name, v) {
					return
				}
			}
		}

		// Be robust to modules constructed before varOrder existed or by tests
		// that mutate vars directly in-package: yield any stragglers
		// deterministically after the ordered entries.
		var unordered []string
		for name := range e.vars {
			if !seen[name] {
				unordered = append(unordered, name)
			}
		}
		sort.Strings(unordered)
		for _, name := range unordered {
			if e.visibility[name] >= visibility {
				if !yield(name, e.vars[name]) {
					return
				}
			}
		}
	}
}

var _ hm.Substitutable = (*Type)(nil)

func (e *Type) Apply(subs hm.Subs) hm.Substitutable {
	if e.origin != nil {
		return e.instanceApply(subs)
	}
	if e.record {
		return e.recordApply(subs)
	}
	// A named type's members, like a scope's bindings, are its own: no
	// substitution reaches them.
	return e
}

func (e *Type) FreeTypeVar() hm.TypeVarSet {
	var retVal hm.TypeVarSet
	for _, a := range e.typeArgs {
		retVal = a.FreeTypeVar().Union(retVal)
	}
	if e.record {
		// An anonymous record is its fields' types.
		for _, v := range e.vars {
			retVal = v.FreeTypeVar().Union(retVal)
		}
	}
	return retVal
}

func (e *Type) Add(name string, s *hm.Scheme) hm.Env {
	if _, exists := e.vars[name]; !exists {
		e.varOrder = append(e.varOrder, name)
	}
	delete(e.rootSchemes, name)
	delete(e.pending, name)
	setIn(&e.vars, name, s)
	setIn(&e.valueOrigins, name, LocalBindingOrigin())
	if _, ok := e.visibility[name]; !ok {
		setIn(&e.visibility, name, PrivateVisibility)
	}
	return e
}

func (e *Type) SetValueOrigin(name string, origin BindingOrigin) {
	setIn(&e.valueOrigins, name, origin)
}

func (e *Type) LocalValueOrigin(name string) (BindingOrigin, bool) {
	origin, ok := e.valueOrigins[name]
	return origin, ok
}

// isScopeName reports whether name, bound in e's body, is only there for the
// body's code to use: a type declared in it, or what an import in it brought
// in. Such a name is a member of e's values (`T.State`) but no field of theirs,
// so it is no part of their data: it isn't shown, encoded or decoded. It goes
// by the declaration, as a field may hold such a namespace too, and may take
// the name of an unqualified import.
func (e *Type) isScopeName(name string) bool {
	e = e.Origin()
	if origin, ok := e.LocalValueOrigin(name); ok && origin.Kind == BindingOriginImport {
		return true
	}
	origin, isType := e.LocalTypeOrigin(name)
	return isType && origin.Kind != BindingOriginImport
}

func (e *Type) SetVisibility(name string, visibility Visibility) {
	setIn(&e.visibility, name, visibility)
}

func (e *Type) SchemeOf(name string) (*hm.Scheme, bool) {
	s, status := lookupScheme(e, name)
	return s, status == schemeFound
}

type schemeStatus int

const (
	schemeMissing schemeStatus = iota
	schemeFound
	// schemePending is a declaration without a type yet (see Type.pending).
	schemePending
	// schemeUnmet is a member that not every instance of the type has, and
	// the one looked up in isn't known to (see conditionalMember). At runtime
	// the name is bound to it all the same, so no outer binding is meant.
	schemeUnmet
)

// lookupScheme is SchemeOf, also telling a name nothing binds from one whose
// declaration is pending or that names a member the receiver may lack, where the
// lookup stops.
func lookupScheme(env hm.Env, name string) (*hm.Scheme, schemeStatus) {
	s, status, _ := lookupBinding(env, name)
	return s, status
}

// lookupBinding returns the scheme and the frame that declares it together.
// Instantiation and refinement change the type, not the binding.
func lookupBinding(env hm.Env, name string) (*hm.Scheme, schemeStatus, TypeScope) {
	switch e := env.(type) {
	case *OverlayTypeScope:
		if s, status, frame := lookupBinding(e.primary, name); status != schemeMissing {
			return s, status, frame
		}
		return lookupBinding(e.lexical, name)
	case *Type:
		if e.origin != nil {
			s, status, frame := lookupBinding(e.origin, name)
			return e.instScheme(s), status, frame
		}
		e.noteFieldRead()
		e.noteMemberRead(name)
		// A session's variable may be pending over the one it redefines
		// (sessionEntry.reserve).
		if e.pending[name] {
			return nil, schemePending, nil
		}
		if s, ok := e.vars[name]; ok {
			if e.narrowed[name] {
				return s, schemeFound, e.narrowings[name].target.frame
			}
			return s, schemeFound, e
		}
		if e.extends != nil {
			return e.extends.lookup(name)
		}
		if e.conditional[name] != nil {
			return nil, schemeUnmet, nil
		}
		if e.Parent != nil {
			return lookupBinding(e.Parent, name)
		}
		return nil, schemeMissing, nil
	}
	if s, ok := env.SchemeOf(name); ok {
		return s, schemeFound, nil
	}
	return nil, schemeMissing, nil
}

// unmetMember returns why the bare name, looked up in env, names a member of
// self that not every value of its type has, or nil if it doesn't.
func unmetMember(env hm.Env, name string) error {
	self, _ := unwrapNonNull(env.GetDynamicScopeType()).(*Type)
	if _, err := conditionalMember(self, name); err != nil {
		return err
	}
	return fmt.Errorf("%q is a member only some values of the type have", name)
}

func (e *Type) LocalSchemeOf(name string) (*hm.Scheme, bool) {
	if e.origin != nil {
		s, ok := e.origin.LocalSchemeOf(name)
		return e.instScheme(s), ok
	}
	e.noteFieldRead()
	e.noteMemberRead(name)
	s, ok := e.vars[name]
	return s, ok
}

func (e *Type) Clone() hm.Env {
	mod := NewType(e.Named, e.Kind)
	mod.Qualifier = e.Qualifier
	mod.SourceSchema = e.SourceSchema
	mod.Parent = e
	mod.dynamicScopeType = e.dynamicScopeType
	return mod
}

func (e *Type) GetDynamicScopeType() hm.Type {
	if e.origin != nil {
		return e.origin.GetDynamicScopeType()
	}
	if e.dynamicScopeType != nil {
		return e.dynamicScopeType
	}
	if e.Parent != nil {
		return e.Parent.GetDynamicScopeType()
	}
	return nil
}

func (e *Type) SetDynamicScopeType(t hm.Type) {
	e.dynamicScopeType = t
}

func (e *Type) NamedTypes() iter.Seq2[string, TypeScope] {
	if e.origin != nil {
		return e.origin.NamedTypes()
	}
	return func(yield func(string, TypeScope) bool) {
		for name, env := range e.objects {
			if !yield(name, env) {
				break
			}
		}
	}
}

func (e *Type) AddObject(name string, c TypeScope) {
	setIn(&e.objects, name, c)
	setIn(&e.typeOrigins, name, LocalBindingOrigin())
}

func (e *Type) SetTypeOrigin(name string, origin BindingOrigin) {
	setIn(&e.typeOrigins, name, origin)
}

func (e *Type) LocalTypeOrigin(name string) (BindingOrigin, bool) {
	origin, ok := e.typeOrigins[name]
	return origin, ok
}

func (e *Type) AddDirective(name string, directive *DirectiveDecl) {
	setIn(&e.directives, name, directive)
	setIn(&e.directiveOrigins, name, LocalBindingOrigin())
}

func (e *Type) SetDirectiveOrigin(name string, origin BindingOrigin) {
	setIn(&e.directiveOrigins, name, origin)
}

func (e *Type) LocalDirectiveOrigin(name string) (BindingOrigin, bool) {
	origin, ok := e.directiveOrigins[name]
	return origin, ok
}

func (e *Type) GetDirective(name string) (*DirectiveDecl, bool) {
	directive, ok := e.directives[name]
	if ok {
		return directive, ok
	}
	if e.Parent != nil {
		return e.Parent.GetDirective(name)
	}
	return nil, false
}

func (e *Type) NamedType(name string) (TypeScope, bool) {
	t, ok := e.LocalNamedType(name)
	if ok {
		return t, ok
	}
	if e.Parent != nil {
		return e.Parent.NamedType(name)
	}
	return nil, false
}

// localTypeOwner is the frame that declares the types visible as local
// here. Instances and extensions both see the original type's declarations.
func (e *Type) localTypeOwner() *Type {
	if e.origin != nil {
		return e.origin.localTypeOwner()
	}
	if e.extends != nil {
		return e.extends.origin.localTypeOwner()
	}
	return e
}

func (e *Type) LocalNamedType(name string) (TypeScope, bool) {
	t, ok := e.localTypeOwner().objects[name]
	return t, ok
}

func (e *Type) Remove(name string) hm.Env {
	// TODO: lol, tombstone???? idk if i ever use this method. maybe i don't need
	// to conform to hm.Env?
	delete(e.vars, name)
	delete(e.pending, name)
	for i, orderedName := range e.varOrder {
		if orderedName == name {
			e.varOrder = append(e.varOrder[:i], e.varOrder[i+1:]...)
			break
		}
	}
	return e
}

// orderBindings moves the named bindings to the front of the binding order
// (Bindings), in the order given; the rest keep their relative order.
func (e *Type) orderBindings(names []string) {
	order := make([]string, 0, len(e.varOrder))
	placed := make(map[string]bool, len(names))
	for _, name := range names {
		if _, ok := e.vars[name]; ok && !placed[name] {
			placed[name] = true
			order = append(order, name)
		}
	}
	for _, name := range e.varOrder {
		if !placed[name] {
			order = append(order, name)
		}
	}
	e.varOrder = order
}

// SetDocString sets the documentation string for a symbol
func (e *Type) SetDocString(name string, docString string) {
	setIn(&e.docStrings, name, docString)
}

// GetDocString gets the documentation string for a symbol
func (e *Type) GetDocString(name string) (string, bool) {
	if e.origin != nil {
		return e.origin.GetDocString(name)
	}
	if src := e.memberSource(name); src != e {
		return src.GetDocString(name)
	}
	if docString, ok := e.docStrings[name]; ok {
		return docString, true
	}
	if e.Parent != nil {
		if parent, ok := e.Parent.(*Type); ok {
			return parent.GetDocString(name)
		}
	}
	return "", false
}

// SetDirectives sets the documentation string for a symbol
func (e *Type) SetDirectives(name string, directives []*DirectiveApplication) {
	setIn(&e.fieldDirectives, name, directives)
}

// GetDirectives gets the documentation string for a symbol
func (e *Type) GetDirectives(name string) []*DirectiveApplication {
	if e.origin != nil {
		return e.origin.GetDirectives(name)
	}
	if src := e.memberSource(name); src != e {
		return src.GetDirectives(name)
	}
	if fieldDirectives, ok := e.fieldDirectives[name]; ok {
		return fieldDirectives
	}
	if e.Parent != nil {
		if parent, ok := e.Parent.(*Type); ok {
			return parent.GetDirectives(name)
		}
	}
	return nil
}

// registerBuiltinTypes registers types for all builtins in the Prelude
func registerBuiltinTypes() {
	// Register all builtin function types
	ForEachFunction(func(def BuiltinDef) {
		fnType := createFunctionTypeFromDef(def)
		for _, name := range builtinNames(def) {
			scheme := hm.NewScheme(nil, fnType)
			Prelude.Add(name, scheme)
			builtinFunctions[scheme] = def
		}
	})

	// Register the types of the methods registered so far. List's and Map's
	// are declared in Dang, which can only be read once the Prelude is built
	// (see loadCollections).
	for _, receiverType := range builtins.methodReceivers {
		for _, def := range builtins.methods[receiverType] {
			registerMethodType(def)
		}
	}

	// Register all static method types on their host modules' namespaces.
	for _, hostModule := range StaticModules() {
		target := builtinNamespaceType(hostModule)
		ForEachStaticMethod(hostModule, func(def BuiltinDef) {
			fnType := createFunctionTypeFromDef(def)
			target.Add(def.Name, hm.NewScheme(nil, fnType))
			target.SetVisibility(def.Name, PublicVisibility)
		})
		if target != hostModule {
			// A type's statics are read off its statics namespace
			// (Select.Eval), as a declared scalar's self { } members are.
			hostModule.SetStatics(newBuiltinImportValue(hostModule))
		}
	}
}

// registerMethodType adds the builtin method def to its receiver's type.
func registerMethodType(def BuiltinDef) {
	t := def.ReceiverType
	t.Add(def.Name, hm.NewScheme(nil, createFunctionTypeFromDef(def)))
	t.SetVisibility(def.Name, PublicVisibility)
	if def.Doc != "" {
		t.SetDocString(def.Name, def.Doc)
	}
}

// createFunctionTypeFromDef creates a FunctionType from a BuiltinDef
func createFunctionTypeFromDef(def BuiltinDef) *hm.FunctionType {
	args := NewRecordType("")
	for _, param := range def.ParamTypes {
		paramType := param.Type
		// Parameters with defaults are optional — strip NonNull so the
		// type checker treats them as nullable (not required).
		if param.DefaultValue != nil {
			if nn, ok := paramType.(hm.NonNullType); ok {
				paramType = nn.Type
			}
		}
		args.Add(param.Name, hm.NewScheme(nil, paramType))
	}
	args.Required = def.requiredVarParams()
	fnType := hm.NewFnType(args, def.ReturnType)

	// Set block type if present
	if def.BlockType != nil {
		fnType.SetBlock(def.BlockType)
	}

	return fnType
}

// MetaType returns T's companion meta-type, creating it on first use. The
// meta-type is nominal (Type.Eq compares named types by pointer identity) and
// deliberately shares T's display name so member-not-found errors read
// naturally ("field x not found in Foo"); it is never entered into any type
// namespace, so the shared name cannot collide with a real lookup.
func (e *Type) MetaType() *Type {
	if e.origin != nil {
		// A generic type's name is one namespace, whatever its arguments.
		return e.origin.MetaType()
	}
	if e.meta == nil {
		m := NewType(e.Named, ObjectKind)
		m.metaOf = e
		e.meta = m
	}
	return e.meta
}

// IsMeta reports whether this type is a meta-type (the type of a type *name*,
// as opposed to instances of the type).
func (e *Type) IsMeta() bool { return e.metaOf != nil }

// ExistingMetaType returns T's meta-type if one has been created, holding
// T's statics (or, for an enum, its values), and nil otherwise. Unlike
// MetaType it never creates one, so it is safe on types shared between
// analyses and evaluations.
func (e *Type) ExistingMetaType() *Type { return e.meta }

// typeNameValueType is the type of an interface or union name used as a
// value (`Named != null`): its namespace, the meta-type, which has no
// members of its own. It is not an instance, so it can't stand in for one
// and its fields can't be read off it. The meta-type is created here, while
// the declaring scope is still private to one goroutine.
func typeNameValueType(t *Type) hm.Type {
	return hm.NonNullType{Type: t.MetaType()}
}

// namespaceModuleOf returns the module for the runtime value of a type's
// name: its meta-type when one was created at type-check time (see
// typeNameValueType), else the type itself. It never creates a meta-type,
// so it is safe on types shared between evaluations.
func namespaceModuleOf(t TypeScope) TypeScope {
	if mod, ok := t.(*Type); ok && mod.meta != nil {
		return mod.meta
	}
	return t
}

// enumNamespaceType is the type of an enum's name used as a value: the
// namespace holding its values (`Color.RED`, `Color.values`), as opposed to
// an enum value, which has no members. It copies the enum's public members
// onto its meta-type; call it once they are all declared, while the enum is
// still private to one goroutine. The enum keeps its own copy, so readers
// listing an enum's values (hover, imports, validation) see them as before.
func enumNamespaceType(enum *Type) hm.Type {
	meta := enum.MetaType()
	for name, scheme := range enum.Bindings(PublicVisibility) {
		meta.Add(name, scheme)
		meta.SetVisibility(name, PublicVisibility)
		if doc, ok := enum.GetDocString(name); ok {
			meta.SetDocString(name, doc)
		}
	}
	return hm.NonNullType{Type: meta}
}

// InstanceType returns the type a meta-type describes, or nil when e is not a
// meta-type.
func (e *Type) InstanceType() *Type { return e.metaOf }

// StaticScheme returns the scheme of a static member declared on e (in a
// self { } block), if any. It consults only e's meta-type's own table, so a
// static never shadows or is shadowed by an instance member or an outer
// binding: the two live on separate tables by construction. Returns
// (nil, false) when e declares no statics or has no such static.
func (e *Type) StaticScheme(name string) (*hm.Scheme, bool) {
	if e.origin != nil {
		return e.origin.StaticScheme(name)
	}
	if e.meta == nil {
		return nil, false
	}
	return e.meta.LocalSchemeOf(name)
}

// StaticVisibility reports the declared visibility of a static member, or
// PrivateVisibility when there is no such static.
func (e *Type) StaticVisibility(name string) Visibility {
	if e.meta == nil {
		return PrivateVisibility
	}
	if vis, ok := e.meta.visibility[name]; ok {
		return vis
	}
	return PrivateVisibility
}

// Visibility reports the declared visibility of a member, walking the Parent
// chain like SchemeOf so a runtime clone (whose own table is empty) resolves to
// the original declaration. Defaults to PublicVisibility for an unknown member:
// an unmarked declaration is public (visOrPublic), so only an explicit `let`
// reads back private.
func (e *Type) Visibility(name string) Visibility {
	if e.origin != nil {
		return e.origin.Visibility(name)
	}
	if src := e.memberSource(name); src != e {
		return src.Visibility(name)
	}
	if v, ok := e.visibility[name]; ok {
		return v
	}
	if pt, ok := e.Parent.(*Type); ok {
		return pt.Visibility(name)
	}
	return PublicVisibility
}

// HomeModule returns the module this type was declared in, walking the Parent
// chain (a clone shares its original's home). Nil for types not declared via
// declareLocalType — builtins, schema-derived types, anonymous records — for
// which module-level visibility is never enforced.
func (e *Type) HomeModule() *moduleScope {
	if e.homeModule != nil {
		return e.homeModule
	}
	if pt, ok := e.Parent.(*Type); ok {
		return pt.HomeModule()
	}
	return nil
}

// SetStatics records the runtime namespace object holding a type's evaluated
// static members. Written once when a self { } block is evaluated.
func (e *Type) SetStatics(statics *Object) { e.statics = statics }

// Statics returns the runtime namespace of static members, or nil.
func (e *Type) Statics() *Object { return e.statics }

// SetScalarMethods records the runtime methods object for a scalar declared
// with a body. Select.Eval dispatches ScalarValue receivers through it.
// Written once during the scalar declaration's Eval and treated as frozen
// afterwards (shared-Prelude discipline applies for prelude scalars).
func (e *Type) SetScalarMethods(methods *Object) {
	e.scalarMethods = methods
}

// ScalarMethods returns the scalar's Dang-defined methods object, or nil.
func (e *Type) ScalarMethods() *Object {
	return e.scalarMethods
}

// SetScalarHook records the scalar's new() hook: a String! -> String!
// function run at every materialization of the scalar (literals, casts,
// decode, and the derived constructor). argName is the hook's parameter name.
func (e *Type) SetScalarHook(hook FunctionValue, argName string) {
	e.scalarHook = &scalarHook{fn: hook, argName: argName}
}

// scalarHook is a scalar's new() hook. It is held by reference: a type is made
// for every list type read, and few are scalars.
type scalarHook struct {
	fn      FunctionValue
	argName string
}

// ScalarHook returns the scalar's new() hook and its parameter name;
// ok is false when the scalar has no hook.
func (e *Type) ScalarHook() (hook FunctionValue, argName string, ok bool) {
	if e.scalarHook == nil {
		return FunctionValue{}, "", false
	}
	return e.scalarHook.fn, e.scalarHook.argName, true
}

// SetGoScalarHook records a Go-native new() hook: like a Dang new() hook it
// validates raw and returns the canonical underlying string, and it runs at
// the same materialization boundaries (see applyScalarHook). For builtin
// scalars whose validation cannot be expressed in Dang.
func (e *Type) SetGoScalarHook(hook func(raw string) (string, error)) {
	e.goScalarHook = hook
}

// GoScalarHook returns the scalar's Go-native new() hook, or nil.
func (e *Type) GoScalarHook() func(raw string) (string, error) {
	return e.goScalarHook
}

// SetTypeDocString sets the documentation string for the type itself
// (as opposed to its members, which use SetDocString).
func (e *Type) SetTypeDocString(docString string) {
	e.typeDocString = docString
}

// GetTypeDocString gets the documentation string for the type itself
func (e *Type) GetTypeDocString() string {
	return e.typeDocString
}

func (e *Type) AsRecord() *RecordType {
	if e.origin != nil {
		rec := e.origin.AsRecord()
		for i, f := range rec.Fields {
			rec.Fields[i].Value = e.instScheme(f.Value)
		}
		return rec
	}
	e.noteFieldRead()
	var rec RecordType
	for name, scheme := range e.vars {
		rec.Fields = append(rec.Fields, Keyed[*hm.Scheme]{
			Key:   name,
			Value: scheme,
		})
	}
	sort.Slice(rec.Fields, func(i, j int) bool {
		return rec.Fields[i].Key < rec.Fields[j].Key
	})
	return &rec
}

var _ hm.Type = (*Type)(nil)

// Name returns the type's name. A list or map has no other name than what it
// is, `[Int!]`.
func (t *Type) Name() string {
	if t.isCollection() {
		return t.String()
	}
	return t.Named
}

func (t *Type) Normalize(k, v hm.TypeVarSet) (hm.Type, error) { return t, nil }

// Types returns an instance's type arguments, or an anonymous record's field
// types, so that walks over a type's components (free variables, canonical
// renaming) reach them. Unification never pairs them up by position: it
// handles instances and records itself (see hm.Applied).
func (t *Type) Types() hm.Types {
	if t.record {
		_, fields := t.recordConstructor()
		return fields
	}
	return t.typeArgs
}

// TypeConstructor implements hm.Applied for generic instances, and for
// anonymous records (see recordConstructor).
func (t *Type) TypeConstructor() (any, []hm.Type) {
	if t.origin == nil {
		if t.record {
			return t.recordConstructor()
		}
		return nil, nil
	}
	return t.origin, t.typeArgs
}

// IsComposite implements hm.Composite: a record is made of its fields'
// types, which NonNullVars reads as they occur.
func (t *Type) IsComposite() bool { return t.record }

// CoercesArgs implements hm.ArgCoercible: a value handed to a slot converts
// element by element when it is a list or a map (a ["RED"] given as [Color!]
// holds Colors). An object is handed over as it is.
func (t *Type) CoercesArgs() bool { return t.isCollection() }

// ArgVariances implements hm.Variant: an instance varies with its
// arguments as its origin declares. (A record's fields are invariant.)
func (t *Type) ArgVariances() []hm.Variance { return t.Origin().variances }

// Reapply implements hm.Reapplied: the instance of t's origin for args, or
// the record of t's fields with args for their types.
func (t *Type) Reapply(args []hm.Type) hm.Type {
	if t.record {
		return t.recordOf(args)
	}
	return t.Origin().Instantiate(args)
}

func (t *Type) String() string {
	if t.origin != nil {
		args := make([]string, len(t.typeArgs))
		for i, a := range t.typeArgs {
			args[i] = a.String()
		}
		if t.origin == ListTypeModule {
			return "[" + args[0] + "]"
		}
		return t.origin.String() + "[" + strings.Join(args, ", ") + "]"
	}
	if t.metaOf != nil {
		// A meta-type displays as the type it describes, qualifier
		// included (`Dagger.JSON`).
		return t.metaOf.String()
	}
	if t.Named != "" {
		if t.Qualifier != "" {
			return t.Qualifier + "." + t.Named
		}
		return t.Named
	}
	if t.importedAs != "" {
		// A native module's namespace: name it as its importers do.
		return t.importedAs
	}
	if t.fragment != nil {
		return t.fragment.Name.Name
	}
	return t.AsRecord().String()
}

//	func (t *Type) Format(s fmt.State, c rune) {
//		switch c {
//		case 'v':
//			fmt.Fprintf(s, "%+v", t.)
//		case 's':
//			fmt.Fprintf(s, "%s", t.String())
//		default:
//			fmt.Fprintf(s, "%#v", t)
//		}
//	}
func (t *Type) Eq(other hm.Type) bool {
	otherMod, ok := other.(*Type)
	if !ok {
		return false
	}
	if t != otherMod {
		t.Origin().noteLinksRead()
		otherMod.Origin().noteLinksRead()
	}
	if t.origin != nil || otherMod.origin != nil {
		// Instances of one generic type with equal arguments are the same
		// type, interned or not (a weak variable may have been bound since).
		if t == otherMod || t.origin != otherMod.origin {
			return t == otherMod
		}
		if elem, otherElem, ok := collectionElems(t, otherMod); ok {
			// Compared one way, as t and other are: both ways would
			// double the work at every level of a nested list.
			return elem.Eq(otherElem)
		}
		return typeArgsEq(t.typeArgs, otherMod.typeArgs)
	}
	if t.awaitsFields() || otherMod.awaitsFields() {
		// Nothing says yet that another record, or a projection (see
		// sameProjection), has the same fields.
		return t == otherMod
	}
	if (t.Named != "" || otherMod.Named != "") && sameProjection(t, otherMod) {
		return true
	}
	if t.Named != "" {
		// Named modules are only equal if they're the exact same instance (pointer equality)
		return t == otherMod
	}
	if otherMod.Named != "" {
		// Named types are nominal: a record of the same shape isn't one.
		// Input objects are the exception: plain data with no identity
		// (no `case`, no methods), so a record of their shape is one.
		if otherMod.Kind != InputKind {
			return false
		}
	}
	// Unnamed modules (anonymous record-like modules) use structural
	// equality: the same fields, of the very same types. Two records typed
	// with variables of their own (two `{{xs: []}}`s, or a `{{x: []}}` and a
	// `{{x: [a]!}}` parameter) are not equal, but unify, field by field (see
	// record_type.go): a variable in a record's field is bound like any
	// other, never taken for another just because the shapes agree.
	return t.AsRecord().Eq(otherMod.AsRecord())
}

func (t *Type) Supertypes() []hm.Type {
	// Object types have their implemented interfaces and unions as
	// supertypes. Interfaces have their parent interfaces (from
	// `interface Foo implements Bar`) as supertypes too.
	if t.Kind != ObjectKind && t.Kind != InterfaceKind {
		return nil
	}
	base := t.Origin()
	if len(base.interfaces) == 0 && len(base.unions) == 0 && len(base.genericSupers) == 0 {
		return nil
	}
	result := make([]hm.Type, 0, len(base.interfaces)+len(base.unions)+len(base.genericSupers))
	for _, iface := range base.interfaces {
		result = append(result, iface.(hm.Type))
	}
	for _, union := range base.unions {
		result = append(result, union.(hm.Type))
	}
	return append(result, t.genericSupertypes()...)
}

// AcceptsCoercionFrom implements hm.Coercible for explicit scalar/enum casts.
// Enums and string-backed scalars (including ID and custom scalars) accept
// coercion from String so runtime materialization can validate/construct the
// target value. String additionally accepts the reverse "degrade" coercion
// from any custom scalar. Primitive scalars otherwise do not accept
// value-level coercion.
func (t *Type) AcceptsCoercionFrom(other hm.Type) bool {
	if t.Kind == EnumKind {
		return other == StringType
	}

	if t.Kind != ScalarKind {
		return false
	}

	// String accepts degrade coercion from any custom scalar — such values
	// are strings underneath (ScalarValue), so they may flow into String
	// slots at value-handoff boundaries. This is the mirror image of the
	// literal→scalar rule below.
	if t == StringType {
		otherMod, ok := other.(*Type)
		return ok && isDegradableScalar(otherMod)
	}

	// Primitive scalars are not coerced. ID is intentionally excluded here: Dang
	// treats it as a distinct string-backed scalar that can be explicitly cast
	// from String.
	switch t {
	case IntType, FloatType, BooleanType:
		return false
	}

	return other == StringType
}

// AddInterface adds an interface that this type implements
func (m *Type) AddInterface(iface TypeScope) {
	if slices.Contains(m.interfaces, iface) {
		return
	}
	m.interfaces = append(m.interfaces, iface)
}

// GetInterfaces returns the interfaces this type implements
func (m *Type) GetInterfaces() []TypeScope {
	return m.interfaces
}

// AddImplementer adds a type that implements this interface (for interface modules)
func (m *Type) AddImplementer(impl TypeScope) {
	if slices.Contains(m.implementers, impl) {
		return
	}
	m.implementers = append(m.implementers, impl)
}

// GetImplementers returns the types that implement this interface (for interface modules)
func (m *Type) GetImplementers() []TypeScope {
	return m.implementers
}

// ImplementsInterface checks if this type implements the given interface.
// Asked about a generic interface's origin, it says whether the type
// implements any instance of it, as a value matched by its origin is asked
// (see matchesType). Asked about an instance, it says whether the
// type implements that very instance.
func (m *Type) ImplementsInterface(iface TypeScope) bool {
	base := m.Origin()
	if slices.Contains(base.interfaces, iface) {
		return true
	}
	it, ok := iface.(*Type)
	if !ok {
		return false
	}
	if it.origin != nil {
		// Through any number of interfaces in between.
		seen := map[*Type]bool{}
		queue := m.Supertypes()
		for len(queue) > 0 {
			s, ok := queue[0].(*Type)
			queue = queue[1:]
			if !ok || s.Kind != InterfaceKind || seen[s] {
				continue
			}
			if s.Eq(it) {
				return true
			}
			seen[s] = true
			queue = append(queue, s.Supertypes()...)
		}
		return false
	}
	if it.IsGeneric() {
		return base != it && reachesOrigin(base, it, map[*Type]bool{})
	}
	return false
}

// AddMember adds a member type to this union (for union modules).
func (m *Type) AddMember(member TypeScope) {
	if slices.Contains(m.members, member) {
		return
	}
	m.members = append(m.members, member)
}

// LinkMember adds a union member and records the reverse relationship on the
// member. Only call this when the member module is owned by the same local
// environment; Prelude modules are shared process-wide and must not record
// per-module union declarations.
func (m *Type) LinkMember(member TypeScope) {
	m.AddMember(member)
	if memberMod, ok := member.(*Type); ok {
		if slices.Contains(memberMod.unions, TypeScope(m)) {
			return
		}
		memberMod.unions = append(memberMod.unions, m)
	}
}

// GetMembers returns the member types of this union (for union modules). A
// generic union's instance has its members' instances for its arguments.
func (m *Type) GetMembers() []TypeScope {
	if m.origin != nil {
		return m.instanceMembers()
	}
	return m.members
}

// HasMember checks if this union contains the given type as a member
func (m *Type) HasMember(t TypeScope) bool {
	return slices.Contains(m.GetMembers(), t)
}

// GetUnions returns the unions this type is a member of
func (m *Type) GetUnions() []TypeScope {
	return m.unions
}

// CheckTypeConflict checks if a type-level symbol has import conflicts.
// Returns the list of imports that provide it (empty if no conflict or not tracked).
func (m *Type) CheckTypeConflict(symbolName string) []string {
	if origin, found := m.LocalTypeOrigin(symbolName); found {
		return origin.ConflictingImports()
	}
	if m.Parent != nil {
		return m.Parent.CheckTypeConflict(symbolName)
	}
	return nil
}

// CheckValueConflict checks if a value-level symbol has import conflicts.
// Returns the list of imports that provide it (empty if no conflict or not tracked).
func (m *Type) CheckValueConflict(symbolName string) []string {
	if origin, found := m.LocalValueOrigin(symbolName); found {
		return origin.ConflictingImports()
	}
	if m.Parent != nil {
		return m.Parent.CheckValueConflict(symbolName)
	}
	return nil
}

// CheckDirectiveConflict checks if a directive has import conflicts.
// Returns the list of imports that provide it (empty if no conflict or not tracked).
func (m *Type) CheckDirectiveConflict(directiveName string) []string {
	if origin, found := m.LocalDirectiveOrigin(directiveName); found {
		return origin.ConflictingImports()
	}
	if m.Parent != nil {
		return m.Parent.CheckDirectiveConflict(directiveName)
	}
	return nil
}

// validateFieldImplementation validates that a object field correctly implements an interface field
// according to GraphQL interface implementation rules:
// - Return types must be covariant (implementation can be more specific)
// - Argument types must be contravariant (implementation can be more general)
// - All interface arguments must be present
// - Additional arguments must be optional
func validateFieldImplementation(fieldName string, ifaceFieldType, objectFieldType hm.Type, iface, object *Type) error {
	// mismatch says how what of the field doesn't fit, unless it can't be told
	// yet (see unreadyMismatch).
	mismatch := func(format string, have, want hm.Type, args ...any) error {
		haveStr, wantStr := twinStrings(have, want)
		what := fmt.Sprintf(format, append(args, haveStr, wantStr)...)
		if unready := unreadyDifference(have, want); len(unready) > 0 {
			return newUnreadyFragmentError(what, unready...)
		}
		return errors.New(what)
	}

	// This is schema-level compatibility, not a value handoff, so use pure
	// subtyping (no value-level scalar coercions such as String -> ID).
	// Both must be function types (fields in GraphQL are represented as functions)
	ifaceFn, ifaceIsFn := ifaceFieldType.(*hm.FunctionType)
	objectFn, objectIsFn := objectFieldType.(*hm.FunctionType)
	if objectIsFn {
		// The method's type variables are its own, whatever their letters:
		// `count(xs: a!)` implements `count(xs: [a]!)`.
		objectFn = objectFn.Apply(freshenSubs(objectFn.FreeTypeVar())).(*hm.FunctionType)
	}

	// If interface field is not a function, object field must match exactly
	if !ifaceIsFn {
		if !objectIsFn {
			// Both are non-function types - check covariance. A stored
			// field's type is pinned by conforming: reading it through the
			// interface is a use like any other.
			if _, err := hm.Assignable(objectFieldType, ifaceFieldType); err != nil {
				return mismatch("field %q: type %s is not compatible with interface type %s",
					objectFieldType, ifaceFieldType, fieldName)
			}
			return nil
		}
		return fmt.Errorf("field %q: object has function type but interface does not", fieldName)
	}

	// Interface field is a function
	// Check if it's a zero-argument function (common for GraphQL fields and properties)
	isZeroArgFn := false
	if ifaceFn != nil {
		if rt, ok := ifaceFn.Arg().(*RecordType); ok {
			isZeroArgFn = len(rt.Fields) == 0
		}
	}

	// If interface has a zero-arg function and object has a simple field, unwrap and compare
	if isZeroArgFn && !objectIsFn {
		// Unwrap the function to get the return type
		ifaceRetType := ifaceFn.Ret(false)
		// Compare the return type with the object field type, pinning the
		// field's type as above.
		if _, err := hm.Assignable(objectFieldType, ifaceRetType); err != nil {
			return mismatch("field %q: type %s is not compatible with interface type %s",
				objectFieldType, ifaceRetType, fieldName)
		}
		return nil
	}

	// Interface field is a function - object field must also be a function
	if !objectIsFn {
		return fmt.Errorf("field %q: interface has function type but object does not", fieldName)
	}

	// Validate return type (covariant - object can return more specific type)
	objectRetType := objectFn.Ret(false)
	ifaceRetType := ifaceFn.Ret(false)

	if !hm.IsSubtypeOf(objectRetType, ifaceRetType) {
		return mismatch("field %q: return type %s is not compatible with interface return type %s (covariance required)",
			objectRetType, ifaceRetType, fieldName)
	}

	// Validate arguments (contravariant - object can accept more general types)
	ifaceArgs, ifaceArgsOk := ifaceFn.Arg().(*RecordType)
	objectArgs, objectArgsOk := objectFn.Arg().(*RecordType)

	if !ifaceArgsOk || !objectArgsOk {
		// Arguments must be records
		return fmt.Errorf("field %q: arguments must be record types", fieldName)
	}

	// Check that all interface arguments are present in object
	for _, ifaceArg := range ifaceArgs.Fields {
		objectArgScheme, found := objectArgs.SchemeOf(ifaceArg.Key)
		if !found {
			return fmt.Errorf("field %q: missing argument %q required by interface", fieldName, ifaceArg.Key)
		}

		// Validate argument type compatibility (contravariant)
		objectArgType, _ := objectArgScheme.Type()
		ifaceArgType, _ := ifaceArg.Value.Type()

		// For contravariance: object arg type must be a supertype of interface arg type
		// This means: if interface requires String!, object can accept String or String!
		// But if interface requires String, object must accept String (can't require String!)
		if !hm.IsSupertypeOf(objectArgType, ifaceArgType) {
			return mismatch("field %q, argument %q: type %s is not compatible with interface type %s (contravariance required)",
				objectArgType, ifaceArgType, fieldName, ifaceArg.Key)
		}
	}

	// Check that any additional arguments in object are optional
	for _, objectArg := range objectArgs.Fields {
		// Check if this argument exists in the interface
		_, found := ifaceArgs.SchemeOf(objectArg.Key)
		if !found {
			// Additional argument - must be optional (nullable or has default)
			if requiredCallArgument(objectArgs, objectArg) {
				return fmt.Errorf("field %q, argument %q: additional arguments not in interface must be optional (nullable or have default)",
					fieldName, objectArg.Key)
			}
		}
	}

	// The block argument is an argument too: callers going through the
	// interface pass a block of the interface's block type, which the
	// object's method then calls as its own block type.
	ifaceBlock, objectBlock := ifaceFn.Block(), objectFn.Block()
	switch {
	case objectBlock == nil:
		// Any block the interface's callers pass is ignored.
	case ifaceBlock == nil && objectFn.BlockOptional():
		// The interface's callers never pass one: the default runs.
	case ifaceBlock == nil:
		return fmt.Errorf("field %q: object takes a block argument %s but interface does not",
			fieldName, objectBlock)
	case ifaceFn.BlockOptional() && !objectFn.BlockOptional():
		// The interface's callers may leave the block out.
		return fmt.Errorf("field %q: object requires a block argument %s but the interface's block is optional; give it a default block",
			fieldName, objectBlock)
	case !sameParamNames(ifaceBlock, objectBlock):
		// Callers may name a block's arguments, so they must agree.
		return fmt.Errorf("field %q: block argument type %s names its parameters differently from interface block type %s",
			fieldName, objectBlock, ifaceBlock)
	case !hm.IsSubtypeOf(ifaceBlock, objectBlock):
		return fmt.Errorf("field %q: block argument type %s is not compatible with interface block type %s (contravariance required)",
			fieldName, objectBlock, ifaceBlock)
	}

	// The interface's own type variables stand for any type its callers
	// pick, which the object's method must then take. (A member without
	// arguments can't have any: see checkFieldsConcrete, which reports it.)
	if isZeroArgFn && ifaceFn.Block() == nil {
		for tv := range ifaceRetType.FreeTypeVar() {
			// Rigid parameters of the receiver are valid here. Its
			// implementation still has to fit, omissions and the row
			// included.
			if !tv.IsRigid() {
				return nil
			}
		}
	}
	return checkGenericImplementation(fieldName, ifaceFn, objectFn, iface, object)
}

// sameParamNames reports whether two function types name their parameters
// alike, in the same order.
func sameParamNames(a, b *hm.FunctionType) bool {
	aArgs, aOk := a.Arg().(*RecordType)
	bArgs, bOk := b.Arg().(*RecordType)
	return aOk && bOk && aArgs.SameLabels(bArgs)
}
