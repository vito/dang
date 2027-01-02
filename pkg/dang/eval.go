package dang

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/Khan/genqlient/graphql"
	"github.com/kr/pretty"

	"github.com/vito/dang/v2/pkg/hm"
	"github.com/vito/dang/v2/pkg/introspection"
	"github.com/vito/dang/v2/pkg/querybuilder"
)

// Context key for inference-time state
type contextKey string

// ContextWithBlock attaches val as the block argument for the next
// Callable invocation that consumes ctx. The wrapped value must
// implement Callable so the body of a function declaring &body can
// invoke it.
//
// Embedders (e.g. Booklit) use this when programmatically calling a
// Dang function that declares a block parameter — the surface syntax
// `Foo(...) { ... }` sets the same state during evaluation.
func ContextWithBlock(ctx context.Context, val Value) context.Context {
	f := deriveFrame(ctx)
	f.blockArg = val
	return withFrame(ctx, f)
}

// currentBlockArg returns the block argument attached to ctx (see
// ContextWithBlock), or nil if there is none.
func currentBlockArg(ctx context.Context) Value {
	return currentFrame(ctx).blockArg
}

// Value represents a runtime value in the Dang language
type Value interface {
	Type() hm.Type
	String() string
}

// Evaluator defines the interface for evaluating AST nodes
type Evaluator interface {
	Eval(ctx context.Context, scope ValueScope) (Value, error)
}

// Callable defines the interface for all function-like values that can be called
type Callable interface {
	Value
	Call(ctx context.Context, scope ValueScope, args map[string]Value) (Value, error)
	ParameterNames() []string
	IsAutoCallable() bool
}

// ValueScope represents the evaluation environment
type ValueScope interface {
	Value
	// Lookup resolves a binding, forcing pending initializers on first read.
	Lookup(ctx context.Context, name string) (Value, bool, error)
	// Has reports whether name is bound (as a real value or a pending initializer).
	Has(name string) bool
	LookupLocal(name string) (Value, bool)
	Bindings(Visibility) []Keyed[Value]
	// Bind installs (or replaces) a binding in this scope.
	Bind(name string, value Value, visibility Visibility)
	// BindLazy installs a deferred initializer for name. The initializer
	// runs on first Lookup and the result replaces the pending entry.
	BindLazy(name string, init func(ctx context.Context) (Value, error), visibility Visibility)
	Update(name string, value Value)
	Visibility(name string) Visibility
	// Derive returns a fresh child scope. Local bindings shadow this scope.
	// If sealed, Update stays in the child rather than walking into parents.
	Derive(sealed bool) ValueScope
	// BindConstructor records c as the constructor of t's values in this
	// scope. Constructors are keyed by type identity, not name, so a binding
	// shadowing the type's name never hides them; decoding into a type finds
	// them with LookupConstructor (see constructorFor).
	BindConstructor(t *Type, c Callable)
	// LookupConstructor resolves t's constructor through the scope chain.
	LookupConstructor(t *Type) (Callable, bool)
	// Dynamic scope support for 'self'.
	// Derive shares the DynamicScope cell so that closures (e.g. block
	// args passed to .each) see mutations to self from prior iterations.
	// Code that establishes a NEW self (e.g. BoundMethod.Call) must call
	// EnterSelf to create a fresh, unshared cell.
	Self() (Value, bool)
	MutateSelf(value Value)
	EnterSelf(value Value)
}

// InputObjectConstructor creates an Object from named arguments,
// used for GraphQL input types like UserSort(field: ..., direction: ...).
type InputObjectConstructor struct {
	TypeName  string
	TypeScope *Type
	FnType    *hm.FunctionType
}

func (c InputObjectConstructor) Type() hm.Type  { return c.FnType }
func (c InputObjectConstructor) String() string { return fmt.Sprintf("input:%s", c.TypeName) }
func (c InputObjectConstructor) MarshalJSON() ([]byte, error) {
	return nil, fmt.Errorf("cannot marshal constructor value")
}
func (c InputObjectConstructor) IsAutoCallable() bool {
	return canRunWithoutArguments(c.FnType)
}

func (c InputObjectConstructor) ParameterNames() []string {
	rec := c.FnType.Arg().(*RecordType)
	names := make([]string, len(rec.Fields))
	for i, f := range rec.Fields {
		names[i] = f.Key
	}
	return names
}

func (c InputObjectConstructor) Call(ctx context.Context, scope ValueScope, args map[string]Value) (Value, error) {
	instance := NewObject(c.TypeScope)
	for name, val := range args {
		instance.Bind(name, val, PublicVisibility)
	}
	return instance, nil
}

// ScalarConstructor constructs a scalar value from a String by running the
// scalar's new() hook and wrapping the resulting canonical string. It is the
// value bound under the scalar's name when its declaration includes new()
// (Dang scalars) or when a builtin scalar registers a Go-native hook (Regexp),
// mirroring how a type's name doubles as its constructor.
type ScalarConstructor struct {
	ScalarType *Type
	FnType     *hm.FunctionType
	ArgName    string
}

func (c ScalarConstructor) Type() hm.Type        { return c.FnType }
func (c ScalarConstructor) String() string       { return fmt.Sprintf("scalar:%s", c.ScalarType.Named) }
func (c ScalarConstructor) IsAutoCallable() bool { return false }

func (c ScalarConstructor) MarshalJSON() ([]byte, error) {
	return nil, fmt.Errorf("cannot marshal constructor value")
}

func (c ScalarConstructor) ParameterNames() []string {
	return []string{c.ArgName}
}

func (c ScalarConstructor) Call(ctx context.Context, scope ValueScope, args map[string]Value) (Value, error) {
	raw, ok := args[c.ArgName].(StringValue)
	if !ok {
		return nil, fmt.Errorf("%s: argument %q must be String!, got %T", c.ScalarType.Named, c.ArgName, args[c.ArgName])
	}
	// The hook lives on the type (set before this constructor was built), so
	// this handles both Dang new() and Go-native hooks uniformly.
	v, hooked, err := applyScalarHook(ctx, scope, c.ScalarType, raw.Val)
	if err != nil {
		return nil, err
	}
	if !hooked {
		return ScalarValue{Val: raw.Val, ScalarType: c.ScalarType}, nil
	}
	return v, nil
}

// applyScalarHook materializes raw into scalarType through its new() hook —
// Go-native or Dang-defined — wrapping the canonical string into a
// ScalarValue. ok is false when the scalar has no hook and the caller should
// wrap raw unchanged.
func applyScalarHook(ctx context.Context, scope ValueScope, scalarType *Type, raw string) (v Value, ok bool, err error) {
	if hook := scalarType.GoScalarHook(); hook != nil {
		canonical, err := hook(raw)
		if err != nil {
			return nil, true, err
		}
		return ScalarValue{Val: canonical, ScalarType: scalarType}, true, nil
	}
	if hook, argName, ok := scalarType.ScalarHook(); ok {
		v, err := runScalarHook(ctx, scope, scalarType, hook, argName, raw)
		return v, true, err
	}
	return nil, false, nil
}

// runScalarHook runs a scalar's new() hook on raw and wraps the resulting
// canonical string into a ScalarValue. Shared by the derived constructor and
// materialization (literals, casts, decode).
func runScalarHook(ctx context.Context, scope ValueScope, scalarType *Type, hook FunctionValue, argName, raw string) (Value, error) {
	result, err := hook.Call(ctx, scope, map[string]Value{argName: StringValue{Val: raw}})
	if err != nil {
		return nil, err
	}
	str, ok := result.(StringValue)
	if !ok {
		return nil, fmt.Errorf("%s new() must produce String!, got %T", scalarType.Named, result)
	}
	return ScalarValue{Val: str.Val, ScalarType: scalarType}, nil
}

// GraphQLFunction represents a GraphQL API function that makes actual calls
type GraphQLFunction struct {
	Name       string
	TypeName   string
	Field      *introspection.Field
	FnType     *hm.FunctionType
	Client     graphql.Client
	Schema     *introspection.Schema
	TypeScope  TypeScope               // Type environment for looking up enum types
	QueryChain *querybuilder.Selection // Keep track of the query chain built so far
	IsMutation bool                    // True if this is a mutation field

	// MaybeNull is inherited from the receiver: the chain runs through a
	// nullable object field that was never probed, so the server may resolve
	// it, and thus anything selected off it, to null. See GraphQLValue.
	MaybeNull bool

	// selectedThrough is set when the call's result is immediately selected
	// from (`.field`, `.method(...)` or `.{{ }}`): whatever runs the chain
	// then reveals a null on its own, so probing for it here would be a
	// wasted round trip. See withSelectedThrough.
	selectedThrough bool

	// receiverLoaded is set when the receiver was loaded from an ID it
	// already knows, so running its chain ahead would only fetch that ID
	// again. See reloadableReceiver.
	receiverLoaded bool
}

// withSelectedThrough marks a GraphQL field function as being called for a
// receiver that is immediately selected from (see GraphQLFunction.Call) when
// selected is set. Callers pass the flag of the node being evaluated, so it
// only reaches the one call whose result feeds the selection, never nested
// evaluation such as the receiver or argument expressions. Other values pass
// through unchanged.
func withSelectedThrough(val Value, selected bool) Value {
	if !selected {
		return val
	}
	if g, ok := val.(GraphQLFunction); ok {
		g.selectedThrough = true
		return g
	}
	return val
}

func (g GraphQLFunction) Type() hm.Type {
	return g.FnType
}

func (g GraphQLFunction) String() string {
	return fmt.Sprintf("gql:%s.%s", g.TypeName, g.Name)
}

func (g GraphQLFunction) MarshalJSON() ([]byte, error) {
	return nil, fmt.Errorf("cannot marshal function value")
}

func (g GraphQLFunction) Call(ctx context.Context, scope ValueScope, args map[string]Value) (Value, error) {
	// Convert the Dang arguments to Go values for GraphQL, in the field's
	// order.
	type goArg struct {
		name string
		val  any
	}
	var goArgs []goArg
	for _, arg := range g.Field.Args {
		if val, ok := args[arg.Name]; ok {
			goVal, err := dangValueToGo(val)
			if err != nil {
				return nil, fmt.Errorf("converting argument %s: %w", arg.Name, err)
			}
			goArgs = append(goArgs, goArg{arg.Name, goVal})
		}
	}

	// Build the GraphQL query using querybuilder
	var query *querybuilder.Selection

	if g.QueryChain != nil {
		// Use existing query chain - extract the field name from the full name
		parts := strings.Split(g.Name, ".")
		fieldName := parts[len(parts)-1] // Get the last part as the field name
		recv := g.QueryChain
		if slices.ContainsFunc(goArgs, func(a goArg) bool { return querybuilder.NeedsIDRequest(a.val) }) {
			if load := g.reloadableReceiver(); load != nil {
				recv = recv.Reloadable(load)
			}
		}
		query = recv.Select(fieldName)
	} else {
		// Build from scratch for top-level functions
		root := querybuilder.Query()
		if g.IsMutation {
			root = querybuilder.Mutation()
		}
		// Check if this is a method call (contains a dot) or a top-level function
		if strings.Contains(g.Name, ".") {
			// This is a method call like "container.from" - we need to build a nested query
			parts := strings.Split(g.Name, ".")
			query = root
			for _, part := range parts {
				query = query.Select(part)
			}
		} else {
			// This is a top-level function call
			query = root.Select(g.Name)
		}
	}

	// Add arguments to the query
	for _, arg := range goArgs {
		query = query.Arg(arg.name, arg.val)
	}

	// For functions that return scalar types, execute the query immediately
	if isScalarType(g.Field.TypeRef, g.Schema) {
		// Execute the query and return the scalar value
		var result any
		query = query.Bind(&result).Client(g.Client)
		if err := query.Execute(ctx); err != nil {
			return nil, fmt.Errorf("executing GraphQL query for %s.%s: %w", g.TypeName, g.Name, err)
		}

		// On a MaybeNull chain, a null that came back without an error is the
		// unprobed nullable field's null, passed up the path to this leaf by
		// the query builder: had the leaf itself resolved null in spite of
		// being non-null, the server would have reported an error and nulled
		// out the nearest nullable parent instead. So the leaf is null too,
		// as the type checker already assumes for a selection through a
		// nullable receiver.
		if result == nil && g.MaybeNull {
			return NullValue{}, nil
		}

		return graphQLResultToValue(result, g.Field.TypeRef, g.Field.Directives.ExpectedType(), g.Schema, g.TypeScope, g.Client, g.Field.Name)
	}

	// For non-scalar types, return a GraphQLValue that can be further selected
	val := GraphQLValue{
		Name:       g.Name,
		TypeName:   getTypeName(g.Field.TypeRef),
		Field:      g.Field,
		ValType:    g.FnType.Ret(false),
		Client:     g.Client,
		Schema:     g.Schema,
		TypeScope:  g.TypeScope,  // Pass along the type environment
		QueryChain: query,        // Pass the query chain for further building
		IsMutation: g.IsMutation, // Propagate mutation flag
		MaybeNull:  g.MaybeNull || isNullableObjectType(g.Field.TypeRef, g.Schema),
	}

	// A handle that may be null has to be resolved before it escapes the
	// chain, the way scalars are: a lazy handle is never null, so `== null`,
	// `??`, `!`, null patterns and flow narrowing would all see a value, and
	// the null would only surface later as an unrelated error. That covers a
	// nullable object, interface or union field, and anything selected off
	// an unprobed one, including lists. Everything else stays lazy; this
	// mirrors the Dagger SDKs, which execute nullable object fields eagerly
	// and keep the rest lazy.
	//
	// The probe is skipped while the handle is selected through, as in
	// `a.maybeB.c.name` or `a.maybeB.{{name}}`: the leaf or projection that
	// eventually runs the chain reveals the null itself, so the probe would
	// be a wasted round trip. The handle is marked MaybeNull instead, and the
	// first call off it that escapes the chain probes once, at its end.
	//
	// Fields reached through a mutation are not probed. Every query built off
	// a mutation chain re-sends the mutation, so a probe would run it twice.
	// Such a handle is only ever selected through (see held_mutation.go), and
	// a `!` asserts it in the request that runs the chain (see
	// GraphQLValue.assert).
	if !val.MaybeNull || g.selectedThrough || g.IsMutation {
		return val, nil
	}
	return val.resolveNull(ctx, g.TypeName+"."+g.Name)
}

// reloadableReceiver returns how to select this call's receiver again from
// its ID, for a call with an argument whose ID needs a request: the
// receiver's chain can then run while that argument gets its ID (see
// querybuilder's Reloadable). It returns nil unless the receiver is an object
// node(id:) can load, and for a receiver that may be null, which has no ID to
// load, one reached through a mutation, which would run twice, or one loaded
// from an ID it knows, whose chain has nothing to run.
func (g GraphQLFunction) reloadableReceiver() func(id string) *querybuilder.Selection {
	if g.IsMutation || g.MaybeNull || g.receiverLoaded {
		return nil
	}
	t := g.Schema.Types.Get(g.TypeName)
	if t == nil || t.Kind != introspection.TypeKindObject || loadableIDField(t) == nil {
		return nil
	}
	loader := nodeLoaderFor(g.Schema, g.TypeName)
	if loader == nil {
		return nil
	}
	client, typeName := g.Client, g.TypeName
	return func(id string) *querybuilder.Selection {
		return nodeChain(client, loader, typeName, id)
	}
}

func (g GraphQLFunction) ParameterNames() []string {
	if ft, ok := g.FnType.Arg().(*RecordType); ok {
		names := make([]string, len(ft.Fields))
		for i, field := range ft.Fields {
			names[i] = field.Key
		}
		return names
	}
	return nil
}

func (g GraphQLFunction) IsAutoCallable() bool {
	return hasZeroRequiredArgs(g.Field)
}

// GraphQLValue represents a GraphQL object/field value
type GraphQLValue struct {
	Name       string
	TypeName   string
	Field      *introspection.Field
	ValType    hm.Type
	Client     graphql.Client
	Schema     *introspection.Schema
	TypeScope  TypeScope               // Type environment for looking up enum types
	QueryChain *querybuilder.Selection // Keep track of the query chain built so far
	IsMutation bool                    // True if this value came from a mutation

	// KnownID is the object's ID when this value was built by loading that ID
	// (see loadObjectFromID). Selecting `id` on such a chain would just hand
	// back the same ID, so remembering it saves a round trip whenever the value
	// flows into an ID-typed argument.
	KnownID string

	// MaybeNull marks a handle whose chain runs through a nullable object
	// field that was left unprobed because the handle was selected through
	// (see GraphQLFunction.Call). The server may resolve it to null, so a
	// null leaf off this chain is null rather than an error, and a handle
	// that escapes the chain is probed first. Values selected off this one
	// inherit it; probing clears it.
	MaybeNull bool

	// Assigned marks the result of a snippet whose last form assigns a
	// binding from before the snippet (`ws = ...`; see Snippet.Eval), as
	// opposed to the binding it stored, which stays unmarked. Assigning the
	// handle is the point of such a snippet, so Describe leaves out its
	// "not evaluated" hint there. Nothing else reads it, and values
	// selected off this one are built fresh, without it.
	Assigned bool
}

// markAssigned marks v as the result of a snippet ending in an assignment
// (see GraphQLValue.Assigned), if it is a GraphQL handle.
func markAssigned(v Value) Value {
	if g, ok := v.(GraphQLValue); ok {
		g.Assigned = true
		return g
	}
	return v
}

// assert is g asserted non-null without a request: whatever runs its chain
// raises the error null makes if the server resolved g to null, so what is
// selected off it isn't MaybeNull. It is for a mutation's object, which can't
// be probed (see GraphQLFunction.Call).
func (g GraphQLValue) assert(null func() error) GraphQLValue {
	g.QueryChain = g.QueryChain.NonNull(null)
	g.MaybeNull = false
	return g
}

func (g GraphQLValue) Type() hm.Type {
	return g.ValType
}

func (g GraphQLValue) String() string {
	return fmt.Sprintf("gql:Value:%s.%s", g.TypeName, g.Name)
}

func (g GraphQLValue) MarshalJSON() ([]byte, error) {
	id, err := g.ID(context.TODO())
	if err != nil {
		return nil, err
	}
	return json.Marshal(id)
}

// ID resolves the value's GraphQL ID, querying for it unless it is already
// known from having loaded the value by ID in the first place.
func (g GraphQLValue) ID(ctx context.Context) (string, error) {
	if g.KnownID != "" {
		return g.KnownID, nil
	}
	var id string
	err := g.QueryChain.Select("id").Client(g.Client).Bind(&id).Execute(ctx)
	if err != nil {
		return "", err
	}
	return id, nil
}

// SelectField handles field selection on a GraphQLValue
func (g GraphQLValue) SelectField(ctx context.Context, fieldName string) (Value, error) {
	// Find the type definition for this GraphQL value
	var objectType *introspection.Type
	for _, t := range g.Schema.Types {
		if t.Name == g.TypeName {
			objectType = t
			break
		}
	}

	if objectType == nil {
		return nil, fmt.Errorf("GraphQL type %s not found in schema", g.TypeName)
	}

	// Find the requested field in the object type
	var field *introspection.Field
	for _, f := range objectType.Fields {
		if f.Name == fieldName {
			field = f
			break
		}
	}

	if field == nil {
		return nil, fmt.Errorf("field %s not found on GraphQL type %s", fieldName, g.TypeName)
	}

	// Create a function type for this method call
	args := NewRecordType("")
	for _, arg := range field.Args {
		argType, err := gqlInputToTypeNode(g.TypeScope, arg)
		if err != nil {
			continue
		}
		args.Add(arg.Name, hm.NewScheme(nil, argType))
	}

	retType, err := gqlFieldToTypeNode(g.TypeScope, field)
	if err != nil {
		return nil, fmt.Errorf("failed to convert return type: %w", err)
	}

	fnType := hm.NewFnType(args, retType)

	return GraphQLFunction{
		Name:       fmt.Sprintf("%s.%s", g.Name, fieldName),
		TypeName:   g.TypeName,
		Field:      field,
		FnType:     fnType,
		Client:     g.Client,
		Schema:     g.Schema,
		TypeScope:  g.TypeScope,  // Pass along the type environment
		QueryChain: g.QueryChain, // Pass the current query chain
		IsMutation: g.IsMutation, // Propagate mutation flag
		MaybeNull:  g.MaybeNull,  // Propagate unprobed nullable steps

		receiverLoaded: g.KnownID != "",
	}, nil
}

// NewValueScope creates an evaluation environment with built-in functions.
//
// The builtins and the Dang-source prelude's bindings live in a parent frame
// of the returned scope rather than in the scope itself, so that the program's
// own declarations shadow them: a declaration whose name is already bound in
// the frame it is published to is not published again (see FieldDecl.Eval),
// so a builtin bound there would win over a module's own `let loop = ...`.
func NewValueScope(typeScope TypeScope) ValueScope {
	builtinsFrame := newBuiltinsFrame(typeScope)

	// The builtin imports sit between the builtins and the program, like the
	// type scope's (see NewPreludeTypeScope). The frame is the builtins' too,
	// as far as copy-on-write and scope listings go: no generations of the
	// program's frames live there.
	importsFrame := builtinsFrame.Derive(false).(*Object)
	importsFrame.builtins = true
	installBuiltinImportValues(importsFrame)

	return importsFrame.Derive(false)
}

// newDirectoryValueScope is NewValueScope for a directory module, without the
// builtin imports, which each file imports along with its explicit imports
// (see evaluateDirectory and builtin_imports.go).
func newDirectoryValueScope(typeScope TypeScope) ValueScope {
	return newBuiltinsFrame(typeScope).Derive(false)
}

// newBuiltinsFrame returns the frame of builtins below a program's scope.
func newBuiltinsFrame(typeScope TypeScope) *Object {
	// Create an Object from the type environment
	builtinsFrame := NewObject(typeScope)
	builtinsFrame.builtins = true

	// Add builtin functions
	addBuiltinFunctions(builtinsFrame)

	// Bind the Dang-source prelude's public declarations, builtin-style.
	loadPrelude()
	for _, kv := range preludeBindings {
		builtinsFrame.Bind(kv.Key, kv.Value, PublicVisibility)
	}
	for t, c := range preludeConstructors {
		builtinsFrame.BindConstructor(t, c)
	}
	return builtinsFrame
}

// ValueScopeFromSchema creates the value namespace of a schema import: the
// schema's own values (its Query fields, enums, scalars, interfaces, unions,
// input constructors and Mutation) and nothing of Dang's, matching its type
// scope (see TypeScopeFromSchema). Builtins are reached unqualified, never
// through an import.
func ValueScopeFromSchema(typeScope TypeScope, client graphql.Client, schema *introspection.Schema) ValueScope {
	env := NewObject(typeScope)
	env.graphqlClient = client
	populateSchemaFunctions(env, typeScope, client, schema)
	return env
}

// BuildScopesFromImports creates type and eval environments from a set of import
// configurations. Each import's schema types and values are merged into the
// environments, with the first import taking precedence on name collisions. It
// panics on a schema TypeScopeFromSchema fails on.
func BuildScopesFromImports(name string, configs []ImportConfig) (TypeScope, ValueScope) {
	typeScope := NewPreludeTypeScope(name)

	for _, config := range configs {
		if config.Schema == nil {
			continue
		}
		schemaModule, err := TypeScopeFromSchema(config.Name, config.Schema)
		if err != nil {
			panic(fmt.Errorf("import %s: %w", config.Name, err))
		}
		installImportedTypeScope(typeScope, config.Name, schemaModule, nil)
	}

	valueScope := NewValueScope(typeScope)

	for _, config := range configs {
		if config.Schema == nil {
			continue
		}
		schemaModule, found := typeScope.NamedType(config.Name)
		if !found {
			continue
		}
		importValueScope := ValueScopeFromSchema(schemaModule, config.Client, config.Schema)
		if slot := registerNamespaceSlot(typeScope, config.Name, ""); slot != "" {
			valueScope.Bind(slot, importValueScope, importedBindingVisibility)
		}
		installImportedValueScope(valueScope, config.Name, importValueScope, nil)
	}

	return typeScope, valueScope
}

// populateSchemaFunctions adds GraphQL functions from a schema to an environment
func populateSchemaFunctions(env *Object, typeScope TypeScope, client graphql.Client, schema *introspection.Schema) {
	for _, t := range schema.Types {
		// Add enum values as enum constants for enum types
		if t.Kind == introspection.TypeKindEnum && len(t.EnumValues) > 0 {
			// Get the enum type environment
			enumTypeScope, found := typeScope.NamedType(t.Name)
			if !found {
				continue
			}

			// Create a module for the enum type
			enumModuleVal := NewObject(enumTypeScope)

			// Set each enum value as an EnumValue constant
			enumValues := make([]Value, len(t.EnumValues))
			for i, enumVal := range t.EnumValues {
				ev := EnumValue{
					Val:      enumVal.Name,
					EnumType: enumTypeScope,
				}
				enumModuleVal.Bind(enumVal.Name, ev, PublicVisibility)
				enumValues[i] = ev
			}

			// Add the values() method that returns all enum values as a list
			enumModuleVal.Bind("values", ListValue{
				Elements: enumValues,
				ElemType: NonNull(enumTypeScope),
			}, PublicVisibility)

			// Add the enum module to the environment
			env.Bind(t.Name, enumModuleVal, PublicVisibility)
		}

		// Add scalar types as available values for custom scalars
		if t.Kind == introspection.TypeKindScalar {
			// Skip built-in scalars (String, Int, Float, Boolean, ID)
			if t.Name == "String" || t.Name == "Int" || t.Name == "Float" || t.Name == "Boolean" || t.Name == "ID" {
				continue
			}

			// Get the scalar type environment
			scalarTypeScope, found := typeScope.NamedType(t.Name)
			if !found {
				continue
			}

			// Create a module for the scalar type (just a type placeholder)
			scalarModuleVal := NewObject(scalarTypeScope)

			// Add the scalar module to the environment
			env.Bind(t.Name, scalarModuleVal, PublicVisibility)
		}

		// Add interface types as available values
		if t.Kind == introspection.TypeKindInterface {
			// Get the interface type environment
			interfaceTypeScope, found := typeScope.NamedType(t.Name)
			if !found {
				continue
			}

			// Create a module for the interface type (just a type placeholder),
			// of its meta-type like its type-level binding, so no type
			// pattern on the interface matches it.
			interfaceModuleVal := NewObject(namespaceModuleOf(interfaceTypeScope))

			// Add the interface module to the environment
			env.Bind(t.Name, interfaceModuleVal, PublicVisibility)
		}

		// Add union types as available values
		if t.Kind == introspection.TypeKindUnion {
			unionTypeScope, found := typeScope.NamedType(t.Name)
			if !found {
				continue
			}

			unionModuleVal := NewObject(namespaceModuleOf(unionTypeScope))
			env.Bind(t.Name, unionModuleVal, PublicVisibility)
		}

		// Add input object constructors: UserSort(field: ..., direction: ...)
		if t.Kind == introspection.TypeKindInputObject {
			inputTypeScope, found := typeScope.NamedType(t.Name)
			if !found {
				continue
			}

			args := NewRecordType("")
			for _, f := range t.InputFields {
				argType, err := gqlInputToTypeNode(typeScope, f)
				if err != nil {
					continue
				}
				args.Add(f.Name, hm.NewScheme(nil, argType))
			}
			fnType := hm.NewFnType(args, NonNull(inputTypeScope))

			constructor := InputObjectConstructor{
				TypeName:  t.Name,
				TypeScope: inputTypeScope.(*Type),
				FnType:    fnType,
			}
			env.Bind(t.Name, constructor, PublicVisibility)
		}

		for _, f := range t.Fields {
			ret, err := gqlFieldToTypeNode(typeScope, f)
			if err != nil {
				continue
			}

			// This is a function - create a GraphQLFunction value
			args := NewRecordType("")
			for _, arg := range f.Args {
				argType, err := gqlInputToTypeNode(typeScope, arg)
				if err != nil {
					continue
				}
				args.Add(arg.Name, hm.NewScheme(nil, argType))
			}
			fnType := hm.NewFnType(args, ret)

			gqlFunc := GraphQLFunction{
				Name:       f.Name,
				TypeName:   t.Name,
				Field:      f,
				FnType:     fnType,
				Client:     client,
				Schema:     schema,
				TypeScope:  typeScope, // Pass the type environment
				QueryChain: nil,       // Top-level functions start with no query chain
			}

			// Add to environment if it's from the Query type
			if t.Name == schema.QueryType.Name {
				env.Bind(f.Name, gqlFunc, PublicVisibility)
			}
		}

		// Collect mutation fields into a Mutation module
		if isMutationRoot(schema, t.Name) {
			mutTypeScope, found := typeScope.NamedType(t.Name)
			if !found {
				continue
			}
			mutModule := NewObject(mutTypeScope)
			for _, f := range t.Fields {
				ret, err := gqlFieldToTypeNode(typeScope, f)
				if err != nil {
					continue
				}
				args := NewRecordType("")
				for _, arg := range f.Args {
					argType, err := gqlInputToTypeNode(typeScope, arg)
					if err != nil {
						continue
					}
					args.Add(arg.Name, hm.NewScheme(nil, argType))
				}
				fnType := hm.NewFnType(args, ret)
				mutFunc := GraphQLFunction{
					Name:       f.Name,
					TypeName:   t.Name,
					Field:      f,
					FnType:     fnType,
					Client:     client,
					Schema:     schema,
					TypeScope:  typeScope,
					QueryChain: nil,
					IsMutation: true,
				}
				mutModule.Bind(f.Name, mutFunc, PublicVisibility)
			}
			env.Bind(t.Name, mutModule, PublicVisibility)
		}
	}
}

// addBuiltinFunctions adds builtin functions like print to the evaluation environment
// allParamsDefaulted returns true if every parameter in the def has a default value.
func allParamsDefaulted(def BuiltinDef) bool {
	if len(def.ParamTypes) == 0 {
		return false // no params means zero-arg, handled by the len==0 check
	}
	for _, p := range def.ParamTypes {
		if p.DefaultValue == nil {
			return false
		}
	}
	return true
}

func addBuiltinFunctions(scope ValueScope) {
	// Register all builtin functions
	ForEachFunction(func(def BuiltinDef) {
		fnType := createFunctionTypeFromDef(def)
		builtinFn := BuiltinFunction{
			Name:         def.Name,
			FnType:       fnType,
			AllDefaulted: allParamsDefaulted(def),
			Deprecated:   def.Deprecated,
			CallFn: func(ctx context.Context, scope ValueScope, args map[string]Value) (Value, error) {
				// Apply defaults for missing arguments
				argsWithDefaults := applyDefaults(args, def)

				// Extract block from context if present
				var blockArg *FunctionValue
				if fnVal, ok := currentBlockArg(ctx).(FunctionValue); ok {
					blockArg = &fnVal
				}

				return def.Impl(ctx, nil, Args{Values: argsWithDefaults, Block: blockArg})
			},
		}
		for _, name := range builtinNames(def) {
			scope.Bind(name, builtinFn, PublicVisibility)
		}
	})

	// Register all builtin methods with naming convention
	for _, receiverType := range MethodReceivers() {
		ForEachMethod(receiverType, func(def BuiltinDef) {
			fnType := createFunctionTypeFromDef(def)
			callOn := func(ctx context.Context, self Value, args map[string]Value, result hm.Type) (Value, error) {
				// Apply defaults for missing arguments
				argsWithDefaults := applyDefaults(args, def)

				// Extract block from context if present
				var blockArg *FunctionValue
				if fnVal, ok := currentBlockArg(ctx).(FunctionValue); ok {
					blockArg = &fnVal
				}

				return def.Impl(ctx, self, Args{Values: argsWithDefaults, Block: blockArg, result: result})
			}
			builtinFn := BuiltinFunction{
				Name:         def.Name,
				FnType:       fnType,
				AllDefaulted: allParamsDefaulted(def),
				Deprecated:   def.Deprecated,
				CallFn: func(ctx context.Context, scope ValueScope, args map[string]Value) (Value, error) {
					selfVal, _ := scope.Self()
					return callOn(ctx, selfVal, args, fnType.ReturnType())
				},
				callOn: callOn,
			}
			methodKey := GetMethodKey(receiverType, def.Name)
			scope.Bind(methodKey, builtinFn, PrivateVisibility)
		})
	}

	// The Regexp(...) constructor: a builtin scalar with a Go-native hook,
	// bound like a Dang scalar's derived constructor. Its type-level scheme
	// lives in the Prelude (see env.go init).
	scope.Bind("Regexp", ScalarConstructor{
		ScalarType: RegexpType,
		FnType:     regexpConstructorType(),
		ArgName:    regexpConstructorArg,
	}, PublicVisibility)
}

// applyDefaults fills in the arguments a call to a builtin leaves out,
// matching user-defined functions (FunctionValue.BindArgs): a parameter left
// out, or passed an explicit null, is its default, or null if it has none.
// So the implementation finds a Dang value for every parameter, never Go's nil.
func applyDefaults(args map[string]Value, def BuiltinDef) map[string]Value {
	result := make(map[string]Value, len(def.ParamTypes))
	maps.Copy(result, args)
	for _, param := range def.ParamTypes {
		val, ok := result[param.Name]
		if ok {
			if _, isNull := val.(NullValue); !isNull {
				continue
			}
		}
		if param.DefaultValue != nil {
			result[param.Name] = param.DefaultValue
		} else {
			result[param.Name] = NullValue{}
		}
	}
	return result
}

// isNullableObjectType reports whether typeRef is a nullable, non-list object,
// interface or union type: a field returning one may resolve to null, which a
// lazy handle can't represent.
func isNullableObjectType(typeRef *introspection.TypeRef, schema *introspection.Schema) bool {
	if typeRef == nil || schema == nil {
		return false
	}
	if typeRef.Kind == introspection.TypeKindNonNull || typeRef.Kind == introspection.TypeKindList {
		return false
	}
	t := schema.Types.Get(typeRef.Name)
	if t == nil {
		return false
	}
	switch t.Kind {
	case introspection.TypeKindObject, introspection.TypeKindInterface, introspection.TypeKindUnion:
		return true
	}
	return false
}

func isObjectLikeType(typeRef *introspection.TypeRef, schema *introspection.Schema) bool {
	currentType := typeRef
	if currentType.Kind == "NON_NULL" {
		currentType = currentType.OfType
	}
	if currentType.Kind == introspection.TypeKindObject || currentType.Kind == introspection.TypeKindInterface {
		return true
	}
	if schema == nil {
		return false
	}
	t := schema.Types.Get(currentType.Name)
	return t != nil && (t.Kind == introspection.TypeKindObject || t.Kind == introspection.TypeKindInterface)
}

// Helper function to determine if a GraphQL type is scalar
func isScalarType(typeRef *introspection.TypeRef, schema *introspection.Schema) bool {
	// Unwrap NonNull and List wrappers
	currentType := typeRef
	for currentType.Kind == "NON_NULL" || currentType.Kind == "LIST" {
		currentType = currentType.OfType
	}

	// Check if it's a built-in scalar
	switch currentType.Name {
	case "String", "Int", "Float", "Boolean", "ID":
		return true
	}

	// Check if it's a custom scalar or enum in the schema
	for _, t := range schema.Types {
		if t.Name == currentType.Name && (t.Kind == "SCALAR" || t.Kind == introspection.TypeKindEnum) {
			return true
		}
	}

	return false
}

// Helper function to get the type name from a TypeRef
func getTypeName(typeRef *introspection.TypeRef) string {
	// Unwrap NonNull and List wrappers to get the base type name
	currentType := typeRef
	for currentType.Kind == "NON_NULL" || currentType.Kind == "LIST" {
		currentType = currentType.OfType
	}
	return currentType.Name
}

// loadObjectFromID turns an ID into a lazy handle for the object or interface
// it identifies, through the schema's Relay-style `node(id:)` root field (see
// nodeLoaderFor). The handle is typed as typeName itself, not as node's
// interface, and its chain reaches the type with an inline fragment, as in
// node(id: "...") { ... on Container { ... } }.
//
// Returns nil (and no error) if the schema has no node(id:) that can load the
// type.
func loadObjectFromID(id, typeName string, schema *introspection.Schema, typeScope TypeScope, client graphql.Client) (Value, error) {
	if schema == nil || typeScope == nil || client == nil {
		return nil, nil
	}
	loader := nodeLoaderFor(schema, typeName)
	if loader == nil {
		return nil, nil
	}
	schemaType := schema.Types.Get(typeName)
	if schemaType == nil {
		return nil, fmt.Errorf("loading %s from ID: type not found in schema", typeName)
	}
	loadedType, found := typeScope.NamedType(typeName)
	if !found {
		return nil, fmt.Errorf("loading %s from ID: type not found", typeName)
	}
	chain := nodeChain(client, loader, typeName, id)
	return GraphQLValue{
		Name:     loader.Name,
		TypeName: typeName,
		// Selections on this value resolve their types through Field, so it has
		// to describe the loaded type rather than `node`'s interface return
		// type, which is all the inline fragment leaves visible.
		Field:      concreteTypeField(loader.Name, schemaType),
		ValType:    hm.NonNullType{Type: loadedType},
		Client:     client,
		Schema:     schema,
		TypeScope:  typeScope,
		QueryChain: chain,
		KnownID:    id,
	}, nil
}

// nodeChain selects the object of typeName with the given ID through
// loader, the schema's node(id:) field.
func nodeChain(client graphql.Client, loader *introspection.Field, typeName, id string) *querybuilder.Selection {
	return querybuilder.Query().Client(client).Select(loader.Name).Arg("id", id).InlineFragment(typeName)
}

// concreteTypeField describes a field returning a non-null t, for handles
// whose type has been narrowed beyond the field that produced them.
func concreteTypeField(name string, t *introspection.Type) *introspection.Field {
	return &introspection.Field{
		Name: name,
		TypeRef: &introspection.TypeRef{
			Kind: introspection.TypeKindNonNull,
			OfType: &introspection.TypeRef{
				Kind: t.Kind,
				Name: t.Name,
			},
		},
	}
}

// nodeLoaderFor returns the schema's Relay-style `node(id: ID!)` root field
// when it can load an object of typeName, or nil. It is the only ID loader:
// Dagger engines expose it for every object, and older schemas' per-type
// `load<T>FromID` loaders and `<T>ID` scalars are not supported.
func nodeLoaderFor(schema *introspection.Schema, typeName string) *introspection.Field {
	node := nodeLoaderField(schema)
	if node == nil || getTypeName(node.Args[0].TypeRef) != "ID" || !nodeCanReturn(schema, node, typeName) {
		return nil
	}
	return node
}

// nodeCanReturn reports whether node, a `node(id:)` loader, can load
// typeName: it returns that type, or an interface or union the type belongs
// to. Abstract types are accepted as is, since an inline fragment on one is
// valid wherever it overlaps node's return type.
func nodeCanReturn(schema *introspection.Schema, node *introspection.Field, typeName string) bool {
	ret := getTypeName(node.TypeRef)
	if ret == typeName {
		return true
	}
	t := schema.Types.Get(typeName)
	if t == nil {
		return false
	}
	if t.Kind == introspection.TypeKindInterface || t.Kind == introspection.TypeKindUnion {
		return true
	}
	for _, iface := range t.Interfaces {
		if iface.Name == ret {
			return true
		}
	}
	if rt := schema.Types.Get(ret); rt != nil {
		for _, pt := range rt.PossibleTypes {
			if pt.Name == typeName {
				return true
			}
		}
	}
	return false
}

// nodeLoaderField returns the schema's `node(id:)` root field, the Relay-style
// convention for loading any object by its ID, or nil if the schema has none.
func nodeLoaderField(schema *introspection.Schema) *introspection.Field {
	queryType := schema.Types.Get(schema.QueryType.Name)
	if queryType == nil {
		return nil
	}
	for _, field := range queryType.Fields {
		if field.Name != "node" || len(field.Args) != 1 || field.Args[0].Name != "id" {
			continue
		}
		if !isObjectLikeType(field.TypeRef, schema) {
			continue
		}
		return field
	}
	return nil
}

// loadableIDField returns t's `id` field when it identifies the object for
// node(id:): a non-null `ID!` that takes no required arguments. Returns nil
// otherwise.
//
// Other scalars don't count, `String!` included: loading through `node(id:)`
// relies on the Relay convention that IDs are unique across every type, which
// only a schema declaring its IDs as `ID` promises. A `String!` id might be a
// per-type key that would load the wrong object.
func loadableIDField(t *introspection.Type) *introspection.Field {
	if t == nil {
		return nil
	}
	for _, f := range t.Fields {
		if f.Name != "id" {
			continue
		}
		if f.TypeRef == nil || f.TypeRef.Kind != introspection.TypeKindNonNull ||
			f.TypeRef.OfType == nil || f.TypeRef.OfType.Kind != introspection.TypeKindScalar ||
			f.TypeRef.OfType.Name != "ID" {
			return nil
		}
		if !hasZeroRequiredArgs(f) {
			return nil
		}
		return f
	}
	return nil
}

// possibleObjectTypes lists the object types an interface or union can
// resolve to, falling back to scanning for implementers when the schema
// carries no possibleTypes (as with some SDL-built schemas).
func possibleObjectTypes(schema *introspection.Schema, t *introspection.Type) []*introspection.Type {
	var types []*introspection.Type
	if len(t.PossibleTypes) > 0 {
		for _, pt := range t.PossibleTypes {
			if full := schema.Types.Get(pt.Name); full != nil {
				types = append(types, full)
			}
		}
		return types
	}
	if t.Kind != introspection.TypeKindInterface {
		return nil
	}
	for _, candidate := range schema.Types {
		if candidate.Kind != introspection.TypeKindObject {
			continue
		}
		for _, iface := range candidate.Interfaces {
			if iface.Name == t.Name {
				types = append(types, candidate)
				break
			}
		}
	}
	return types
}

// nullProbeSelection is the selection set that checks whether an object of
// type typeName is null: `__typename`, plus its `id` when it has a loadable
// one (see loadableIDField), so that a non-null result can be loaded by ID.
// For an interface without an `id` of its own, or a union, the IDs of the
// possible types that have one are fetched with inline fragments.
func nullProbeSelection(schema *introspection.Schema, typeName string) []string {
	t := schema.Types.Get(typeName)
	if t == nil {
		return []string{"__typename"}
	}
	if loadableIDField(t) != nil {
		return []string{"id", "__typename"}
	}
	fields := []string{"__typename"}
	if t.Kind != introspection.TypeKindInterface && t.Kind != introspection.TypeKindUnion {
		return fields
	}
	for _, pt := range possibleObjectTypes(schema, t) {
		if loadableIDField(pt) == nil {
			continue
		}
		fields = append(fields, "... on "+pt.Name+" { id }")
	}
	return fields
}

// resolveNull probes a handle that may be null (see GraphQLFunction.Call)
// with a single query against the end of its chain, returning null or a
// handle known to be non-null. what names the field for error messages.
//
// An object, interface or union handle is probed with resolveObject, so it
// comes back loaded by ID and narrowed to its concrete type.
func (g GraphQLValue) resolveNull(ctx context.Context, what string) (Value, error) {
	if g.Field != nil && isListTypeRef(g.Field.TypeRef) {
		// Lists are only probed for a null they inherit from an unprobed
		// nullable step; each element's __typename is the cheapest valid
		// selection.
		var result any
		if err := g.QueryChain.Select("__typename").Bind(&result).Client(g.Client).Execute(ctx); err != nil {
			return nil, fmt.Errorf("executing GraphQL query for %s: %w", what, err)
		}
		if result == nil {
			return NullValue{}, nil
		}
		g.MaybeNull = false
		return g, nil
	}
	return g.resolveObject(ctx, what)
}

// isAbstract reports whether the handle is typed as a GraphQL interface or
// union, so its concrete type is not known without asking the server. List
// handles never are: their elements are reached through a projection, which
// reports each element's type itself.
func (g GraphQLValue) isAbstract() bool {
	if g.Schema == nil || (g.Field != nil && isListTypeRef(g.Field.TypeRef)) {
		return false
	}
	t := g.Schema.Types.Get(g.TypeName)
	return t != nil && (t.Kind == introspection.TypeKindInterface || t.Kind == introspection.TypeKindUnion)
}

// concreteObjectTypeName returns the handle's type name when it is already
// known to be a concrete object type, with a chain scoped to it: a single
// (non-list) handle of an object type that can't still turn out null. Inline
// fragments on such a handle are matched without asking for __typename.
func (g GraphQLValue) concreteObjectTypeName() (string, bool) {
	if g.MaybeNull || g.Schema == nil || (g.Field != nil && isListTypeRef(g.Field.TypeRef)) {
		return "", false
	}
	t := g.Schema.Types.Get(g.TypeName)
	if t == nil || t.Kind != introspection.TypeKindObject {
		return "", false
	}
	return g.TypeName, true
}

// resolveObject runs a single query against the end of the handle's chain
// for the object's `__typename`, and its `id` when it has a loadable one (see
// nullProbeSelection). It returns null if the server resolved the object to
// null, or else a non-null handle of the object's concrete type. It backs
// both the null probe (resolveNull) and `case` on an interface or union
// handle (see Case.Eval). what names the field for error messages.
//
// Like the Dagger Go SDK, the object is then loaded from its ID, so later
// selections start from the loader instead of re-running the whole chain, and
// passing the object as an ID-typed argument costs nothing. Without a loader
// the original chain is kept, still with its ID known. Either way the handle
// is narrowed to its concrete type, so an interface- or union-typed handle
// matches `case` type patterns by what it actually is.
func (g GraphQLValue) resolveObject(ctx context.Context, what string) (Value, error) {
	fields := nullProbeSelection(g.Schema, g.TypeName)
	var result map[string]any
	probe := g.QueryChain.SelectMultiple(fields...).Bind(&result).Client(g.Client)
	if err := probe.Execute(ctx); err != nil {
		return nil, fmt.Errorf("executing GraphQL query for %s: %w", what, err)
	}
	if result == nil {
		return NullValue{}, nil
	}
	g.MaybeNull = false

	typeName, _ := result["__typename"].(string)
	if !g.knowsType(typeName) {
		typeName = g.TypeName
	}
	if id, ok := result["id"].(string); ok && id != "" {
		loaded, err := loadObjectFromID(id, typeName, g.Schema, g.TypeScope, g.Client)
		if err != nil {
			return nil, err
		}
		if loaded != nil {
			return loaded, nil
		}
		g.KnownID = id
	}
	if typeName != g.TypeName {
		g = g.narrowTo(typeName)
	}
	return g, nil
}

// knowsType reports whether typeName is a type the handle can be retyped as:
// one present in both the schema and the type environment.
func (g GraphQLValue) knowsType(typeName string) bool {
	if typeName == "" || g.Schema == nil || g.TypeScope == nil || g.Schema.Types.Get(typeName) == nil {
		return false
	}
	_, found := g.TypeScope.NamedType(typeName)
	return found
}

// fieldName is the name of the field g is the value of.
func (g GraphQLValue) fieldName() string {
	if g.Field != nil {
		return g.Field.Name
	}
	return g.Name
}

// narrowTo retypes an interface- or union-typed handle as the concrete type
// typeName it was found to have, selecting further fields through an inline
// fragment. The handle is returned unchanged if the type is unknown.
func (g GraphQLValue) narrowTo(typeName string) GraphQLValue {
	if !g.knowsType(typeName) {
		return g
	}
	concrete, _ := g.TypeScope.NamedType(typeName)
	name := g.fieldName()
	g.TypeName = typeName
	g.Field = concreteTypeField(name, g.Schema.Types.Get(typeName))
	g.ValType = hm.NonNullType{Type: concrete}
	g.QueryChain = g.QueryChain.InlineFragment(typeName)
	return g
}

// isListTypeRef reports whether typeRef is a (possibly non-null) list.
func isListTypeRef(typeRef *introspection.TypeRef) bool {
	if typeRef != nil && typeRef.Kind == introspection.TypeKindNonNull {
		typeRef = typeRef.OfType
	}
	return typeRef != nil && typeRef.Kind == introspection.TypeKindList
}

// graphQLResultToValue converts raw, the value at path in a GraphQL response
// of a field of type typeRef. Its errors name path, worded as the JS
// backend's decoder words them ($gqMat), and as decoding data words them
// (materializeDecoded).
func graphQLResultToValue(raw any, typeRef *introspection.TypeRef, expectedType string, schema *introspection.Schema, typeScope TypeScope, client graphql.Client, path string) (Value, error) {
	if typeRef == nil {
		return ToValue(raw)
	}

	switch typeRef.Kind {
	case introspection.TypeKindNonNull:
		if raw == nil {
			return nil, materializeError(path, "null is not allowed for %s", gqlTypeString(typeRef))
		}
		return graphQLResultToValue(raw, typeRef.OfType, expectedType, schema, typeScope, client, path)
	case introspection.TypeKindList:
		if raw == nil {
			return NullValue{}, nil
		}
		items, ok := raw.([]any)
		if !ok {
			return nil, materializeError(path, "expected array, got %s", decodedKind(raw))
		}
		values := make([]Value, len(items))
		for i, item := range items {
			converted, err := graphQLResultToValue(item, typeRef.OfType, expectedType, schema, typeScope, client, joinIndexPath(path, i))
			if err != nil {
				return nil, err
			}
			values[i] = converted
		}
		list := ListValue{Elements: values}
		if typeScope != nil {
			if elemType, err := gqlOutputTypeRefToTypeNode(typeScope, typeRef.OfType, expectedType); err == nil {
				list.ElemType = elemType
			}
		}
		return list, nil
	}

	if raw == nil {
		return NullValue{}, nil
	}

	switch typeRef.Name {
	case "String", "ID":
		str, ok := raw.(string)
		if !ok {
			return nil, materializeError(path, "expected string, got %s", decodedKind(raw))
		}
		if typeRef.Name == "ID" && expectedType != "" {
			// @expectedType makes an ID-returning field infer as the object it
			// identifies (see gqlOutputTypeRefToTypeNode), so the runtime has to
			// hand back something you can actually select fields on, not the raw
			// ID string. Load the ID back into a lazy handle for that type; the
			// value keeps behaving as an ID wherever one is expected, since
			// arguments marshal it back through GraphQLValue.ID.
			val, err := loadObjectFromID(str, expectedType, schema, typeScope, client)
			if err != nil {
				return nil, err
			}
			if val == nil {
				// The raw ID string is not a value of the object type the
				// field is typed as, so don't pass it off as one.
				return nil, materializeError(path, "cannot load %s from ID %q: the schema has no node(id: ID!) field that can return it", expectedType, str)
			}
			return val, nil
		}
		return StringValue{Val: str}, nil
	case "Int":
		return graphQLIntResultToValue(raw, path)
	case "Float":
		return graphQLFloatResultToValue(raw, path)
	case "Boolean":
		b, ok := raw.(bool)
		if !ok {
			return nil, materializeError(path, "expected boolean, got %s", decodedKind(raw))
		}
		return BoolValue{Val: b}, nil
	}

	if schema != nil {
		if schemaType := schema.Types.Get(typeRef.Name); schemaType != nil {
			switch schemaType.Kind {
			case introspection.TypeKindEnum:
				str, ok := raw.(string)
				if !ok {
					return nil, materializeError(path, "expected string for enum %s, got %s", typeRef.Name, decodedKind(raw))
				}
				if typeScope == nil {
					return nil, fmt.Errorf("enum type %s not found", typeRef.Name)
				}
				enumType, found := typeScope.NamedType(typeRef.Name)
				if !found {
					return nil, fmt.Errorf("enum type %s not found", typeRef.Name)
				}
				return EnumValue{Val: str, EnumType: enumType}, nil
			case introspection.TypeKindScalar:
				if typeScope == nil {
					return nil, fmt.Errorf("scalar type %s not found", typeRef.Name)
				}
				scalarType, found := typeScope.NamedType(typeRef.Name)
				if !found {
					return nil, fmt.Errorf("scalar type %s not found", typeRef.Name)
				}
				if str, ok := raw.(string); ok {
					return ScalarValue{Val: str, ScalarType: scalarType}, nil
				}
				// A custom scalar may be any JSON value. Keep it as its JSON
				// (numbers stay json.Number, so their text is exact) so it is
				// still a value of the scalar type, and goes back to the
				// server unchanged.
				encoded, err := json.Marshal(raw)
				if err != nil {
					return nil, fmt.Errorf("encoding %s value: %w", typeRef.Name, err)
				}
				return ScalarValue{Val: string(encoded), ScalarType: scalarType, Encoded: true}, nil
			}
		}
	}

	return ToValue(raw)
}

// graphQLIntResultToValue and graphQLFloatResultToValue convert a GraphQL
// number to a Dang value. GraphQL responses are decoded with UseNumber (see
// querybuilder.unpack), so numbers arrive as json.Number, which converts to
// DataNumber to share decodedNumberToInt with decoded data.
func graphQLIntResultToValue(raw any, path string) (Value, error) {
	num, ok := raw.(json.Number)
	if !ok {
		return nil, materializeError(path, "expected int, got %s", decodedKind(raw))
	}
	val, err := decodedNumberToInt(DataNumber(num))
	if err != nil {
		return nil, materializeError(path, "%s", err)
	}
	return IntValue{Val: val}, nil
}

func graphQLFloatResultToValue(raw any, path string) (Value, error) {
	num, ok := raw.(json.Number)
	if !ok {
		return nil, materializeError(path, "expected number, got %s", decodedKind(raw))
	}
	val, err := num.Float64()
	if err != nil {
		return nil, materializeError(path, "invalid number %q", num.String())
	}
	return FloatValue{Val: val}, nil
}

// Helper function to convert Dang values to Go values for GraphQL
func dangValueToGo(val Value) (any, error) {
	switch v := val.(type) {
	case StringValue:
		return v.Val, nil
	case EnumValue:
		return gqlEnumValue{val: v.Val}, nil
	case ScalarValue:
		if v.Encoded {
			// A non-string scalar goes back as the JSON value it came as.
			return jsonBytesToRaw([]byte(v.Val))
		}
		// Scalar values are represented as strings in GraphQL
		return v.Val, nil
	case IntValue:
		return v.Val, nil
	case FloatValue:
		return v.Val, nil
	case BoolValue:
		return v.Val, nil
	case NullValue:
		return nil, nil
	case MapValue:
		// Convert map to a Go map (used for input objects / map-shaped scalars)
		result := make(map[string]any, len(v.Entries))
		for key, fieldVal := range v.Entries {
			goVal, err := dangValueToGo(fieldVal)
			if err != nil {
				return nil, fmt.Errorf("converting map entry %q: %w", key, err)
			}
			result[key] = goVal
		}
		return result, nil
	case ListValue:
		// Convert list elements to Go slice
		result := make([]any, len(v.Elements))
		for i, elem := range v.Elements {
			goVal, err := dangValueToGo(elem)
			if err != nil {
				return nil, fmt.Errorf("converting list element %d: %w", i, err)
			}
			result[i] = goVal
		}
		return result, nil
	case *Object:
		// Convert module value to map (used for input objects)
		result := make(map[string]any)
		for name, fieldVal := range v.Values {
			goVal, err := dangValueToGo(fieldVal)
			if err != nil {
				return nil, fmt.Errorf("converting field %s: %w", name, err)
			}
			result[name] = goVal
		}
		return result, nil
	case GraphQLValue:
		if isObjectLikeType(v.Field.TypeRef, v.Schema) {
			return gqlObjectMarshaller{val: v}, nil
		}
		return nil, fmt.Errorf("unsupported value type (%T): %s", val, pretty.Sprint(v))
	default:
		return nil, fmt.Errorf("unsupported value type: %T", val)
	}
}

// gqlEnumValue implements the querybuilder enum interface so enum values
// are serialized as bare identifiers (REPOSITORY) rather than strings ("REPOSITORY").
type gqlEnumValue struct {
	val string
}

func (e gqlEnumValue) IsEnum()        {}
func (e gqlEnumValue) Name() string   { return e.val }
func (e gqlEnumValue) Value() string  { return e.val }
func (e gqlEnumValue) String() string { return e.val }

type gqlObjectMarshaller struct {
	val GraphQLValue
}

func (m gqlObjectMarshaller) XXX_GraphQLType() string {
	return m.val.TypeName
}

func (m gqlObjectMarshaller) XXX_GraphQLIDType() string {
	return "ID"
}

// XXX_GraphqlID is an internal function. It returns the underlying type ID
func (m gqlObjectMarshaller) XXX_GraphQLID(ctx context.Context) (string, error) {
	return m.val.ID(ctx)
}

// XXX_GraphQLIDKnown is an internal function. It reports whether the ID is
// known without a request.
func (m gqlObjectMarshaller) XXX_GraphQLIDKnown() bool {
	return m.val.KnownID != ""
}

func (m gqlObjectMarshaller) MarshalJSON() ([]byte, error) {
	id, err := m.XXX_GraphQLID(context.TODO())
	if err != nil {
		return nil, err
	}
	return json.Marshal(id)
}

// Runtime value implementations

// DeferredValue is an opaque decoded data value returned by deserializers like
// JSON.decode and YAML.decode. It is materialized only when an expected type is
// available. Naming is how the decoder's data names a type's fields (a
// format's @FORMAT.field renames), so a later cast reads the data as its
// decode would have; nil means every field under its own name. Strict
// records a `decode(strict: true)`: materializing into an object then rejects
// input keys that match no field. It travels with the value (and with any
// part of it left deferred), since the target type is only known where it is
// materialized.
type DeferredValue struct {
	Raw    any
	Naming FieldNaming
	Strict bool
}

var _ Value = DeferredValue{}

func (d DeferredValue) Type() hm.Type {
	return DecodedType{}
}

func (d DeferredValue) String() string {
	return Repr(d)
}

func (d DeferredValue) MarshalJSON() ([]byte, error) {
	return decodedJSON(d)
}

// StringValue represents a string value
type StringValue struct {
	Val string
}

func (s StringValue) Type() hm.Type {
	return hm.NonNullType{Type: StringType}
}

func (s StringValue) String() string {
	return s.Val
}

func (s StringValue) MarshalJSON() ([]byte, error) {
	return json.Marshal(s.Val)
}

// EnumValue represents an enum value with a specific enum type
type EnumValue struct {
	Val      string
	EnumType hm.Type
}

var _ Value = EnumValue{}

func (e EnumValue) Type() hm.Type {
	return hm.NonNullType{Type: e.EnumType}
}

func (e EnumValue) String() string {
	return e.Val
}

func (e EnumValue) MarshalJSON() ([]byte, error) {
	return json.Marshal(e.Val)
}

// ScalarValue represents a custom scalar value
type ScalarValue struct {
	// Val is the scalar's string form: the string itself for a string-valued
	// scalar, and otherwise (Encoded) the JSON encoding of its value.
	Val        string
	ScalarType hm.Type
	// Encoded marks a scalar whose GraphQL value is not a string (a number,
	// object, list or boolean): Val holds its JSON, which is sent back to
	// the server as that same value and reads as the JSON text in String
	// slots.
	Encoded bool
}

var _ Value = ScalarValue{}

func (s ScalarValue) Type() hm.Type {
	return hm.NonNullType{Type: s.ScalarType}
}

func (s ScalarValue) String() string {
	return s.Val
}

func (s ScalarValue) MarshalJSON() ([]byte, error) {
	if s.Encoded {
		return []byte(s.Val), nil
	}
	return json.Marshal(s.Val)
}

// IntValue represents an integer value
type IntValue struct {
	Val int
}

func (i IntValue) Type() hm.Type {
	return hm.NonNullType{Type: IntType}
}

func (i IntValue) String() string {
	return fmt.Sprintf("%d", i.Val)
}

func (i IntValue) MarshalJSON() ([]byte, error) {
	return json.Marshal(i.Val)
}

// FloatValue represents a floating-point value
type FloatValue struct {
	Val float64
}

func (f FloatValue) Type() hm.Type {
	return hm.NonNullType{Type: FloatType}
}

func (f FloatValue) String() string {
	return fmt.Sprintf("%g", f.Val)
}

func (f FloatValue) MarshalJSON() ([]byte, error) {
	return json.Marshal(f.Val)
}

// BoolValue represents a boolean value
type BoolValue struct {
	Val bool
}

func (b BoolValue) Type() hm.Type {
	return hm.NonNullType{Type: BooleanType}
}

func (b BoolValue) String() string {
	return fmt.Sprintf("%t", b.Val)
}

func (b BoolValue) MarshalJSON() ([]byte, error) {
	return json.Marshal(b.Val)
}

// NullValue represents a null value
type NullValue struct{}

func (n NullValue) Type() hm.Type {
	// Null has no specific type, return a fresh type variable
	return hm.TypeVariable('n')
}

func (n NullValue) String() string {
	return "null"
}

func (n NullValue) MarshalJSON() ([]byte, error) {
	return json.Marshal(nil)
}

// ListValue represents a list value
type ListValue struct {
	Elements []Value
	ElemType hm.Type
}

func (l ListValue) Type() hm.Type {
	return hm.NonNullType{Type: ListOf(l.ElemType)}
}

func (l ListValue) String() string {
	var result strings.Builder
	result.WriteString("[")
	for i, elem := range l.Elements {
		if i > 0 {
			result.WriteString(", ")
		}
		result.WriteString(elem.String())
	}
	return result.String() + "]"
}

func (l ListValue) MarshalJSON() ([]byte, error) {
	if l.Elements == nil {
		return []byte("[]"), nil
	}
	return json.Marshal(l.Elements)
}

// MapValue is an immutable string-keyed map. Keys are tracked in insertion
// order so iteration, printing, and JSON marshalling are deterministic.
type MapValue struct {
	Keys    []string
	Entries map[string]Value
	ValType hm.Type
}

func (m MapValue) Type() hm.Type {
	return hm.NonNullType{Type: MapOf(m.ValType)}
}

// Get returns the value for a key, and whether it was present.
func (m MapValue) Get(key string) (Value, bool) {
	v, ok := m.Entries[key]
	return v, ok
}

// With returns a copy of the map with key set to value (insertion order
// preserved; existing keys keep their position).
func (m MapValue) With(key string, value Value) MapValue {
	entries := make(map[string]Value, len(m.Entries)+1)
	for k, v := range m.Entries {
		entries[k] = v
	}
	keys := append([]string{}, m.Keys...)
	if _, exists := entries[key]; !exists {
		keys = append(keys, key)
	}
	entries[key] = value
	return MapValue{Keys: keys, Entries: entries, ValType: m.ValType}
}

// Without returns a copy of the map with key removed.
func (m MapValue) Without(key string) MapValue {
	if _, exists := m.Entries[key]; !exists {
		return m
	}
	entries := make(map[string]Value, len(m.Entries))
	keys := make([]string, 0, len(m.Keys))
	for _, k := range m.Keys {
		if k == key {
			continue
		}
		keys = append(keys, k)
		entries[k] = m.Entries[k]
	}
	return MapValue{Keys: keys, Entries: entries, ValType: m.ValType}
}

func (m MapValue) String() string {
	if len(m.Keys) == 0 {
		return "[:]"
	}
	var result strings.Builder
	result.WriteString("[")
	for i, k := range m.Keys {
		if i > 0 {
			result.WriteString(", ")
		}
		result.WriteString(quoteString(k))
		result.WriteString(": ")
		result.WriteString(m.Entries[k].String())
	}
	return result.String() + "]"
}

func (m MapValue) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, k := range m.Keys {
		if i > 0 {
			buf.WriteByte(',')
		}
		key, err := json.Marshal(k)
		if err != nil {
			return nil, err
		}
		buf.Write(key)
		buf.WriteByte(':')
		val, err := json.Marshal(m.Entries[k])
		if err != nil {
			return nil, err
		}
		buf.Write(val)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

// FunctionValue represents a function value
type FunctionValue struct {
	Args           []string
	// LocalArgs, when set, are the names the body binds each of Args to
	// (index-aligned). A block takes on the parameter names of the
	// signature it was passed for, so callers can name its arguments,
	// while its body keeps its own names for them.
	LocalArgs      []string
	Body           Node
	Closure        ValueScope
	FnType         *hm.FunctionType
	Defaults       map[string]Node // Map of argument name to default value expression
	ArgDecls       []*FieldDecl    // Original argument declarations with directives
	BlockParamName string          // Name of the block parameter, if any
	DefaultBlock   *BlockArg       // The block parameter's default, run when the caller passes no block
	Directives     []*DirectiveApplication

	// The flags are together to keep the value, which every object holds one
	// of for each of its methods, small.

	IsDynamic bool // True if this function has access to dynamic scope
	// NamedDefaultBlocks is set when a named block parameter has a default
	// block (in Defaults), which is made like DefaultBlock.
	NamedDefaultBlocks bool
	// Nested marks a function declared inside a method or new() body. It is
	// a closure, like a block: its body runs on its own Closure, so the
	// method's args and locals shadow fields as they do anywhere else in the
	// method, and it shares the method's `self` cell, so its field writes
	// accumulate into the method's fork; see FunctionValue.Call.
	Nested     bool
	IsBlockArg bool
	// Generic reports whether the function's signature has type variables.
	Generic bool

	// SelfScope is the scope a dynamic (method-like) function was referenced
	// from by bare name (`helper(1)`, `&helper`); see bindLexicalSelf. Its
	// `self` is the receiver the function runs against, wherever the value
	// ends up being called. Nil until referenced.
	SelfScope ValueScope

	CapturedReturnFrame *ControlFrame
	CapturedBreakFrame  *ControlFrame
	// CapturedHandlers are the emit handlers around a block where it is
	// written, which take what it emits whoever calls it.
	CapturedHandlers *emitHandler

	// TypeArgs are the type arguments of the generic call the function was
	// created in (see runtime_types.go), and of the receiver it is bound
	// to: a block or nested function in a generic body sees that call's
	// type variables, whoever calls it.
	TypeArgs hm.Subs
	// OwnVars maps the signature's written variables to the rigid
	// variables the body has for them (see FunctionBase.bodyVars).
	OwnVars hm.Subs
	// view is what the checked steps the value has been through (handoffs,
	// an interface it was read through, the call running it) make of the
	// signature's own variables; nil before any. See fnView.
	view *fnView
	// selfType is what a method of a generic type has for the type of `self`:
	// `Box[a]` or, in an extension of one instance, `Box[String!]`. Nil for
	// any other function.
	selfType *Type
	// seenArgs is TypeArgs with the type arguments an interface shows the
	// receiver with in place of its own, where those differ (see asSeen).
	seenArgs hm.Subs
}

func (f FunctionValue) Type() hm.Type {
	return f.FnType
}

func (f FunctionValue) String() string {
	return fmt.Sprintf("function(%v)", f.Args)
}

func (f FunctionValue) MarshalJSON() ([]byte, error) {
	return nil, fmt.Errorf("cannot marshal function value")
}

// bindLexicalSelf records scope as the place a dynamic function was referenced
// by bare name, so that calls run against that scope's `self` (read when the
// call happens, like any closure variable) rather than the caller's. selfType is
// the type the code there has for self, or nil. Blocks
// already close over their scope, and an already-bound value keeps its
// original binding however far it travels.
func (f FunctionValue) bindLexicalSelf(ctx context.Context, scope ValueScope, selfType *Type) FunctionValue {
	if !f.IsDynamic || f.IsBlockArg || f.SelfScope != nil {
		return f
	}
	if self, ok := scope.Self(); ok {
		// A sibling sees self at this call's type, just like self.method.
		// Capture that view here, before a reference can escape.
		if mod, ok := unwrapNonNull(self.Type()).(*Type); ok && mod.IsGeneric() && !f.Nested {
			if selfType == nil || selfType.Origin() != mod {
				selfType = mod.selfInstance()
			}
			f = f.withReceiverType(ctx, selfType, self)
		}
		f.SelfScope = scope
	}
	return f
}

func (f FunctionValue) Call(ctx context.Context, scope ValueScope, args map[string]Value) (Value, error) {
	// A naked self-call to a sibling method or computed field (`foo()` rather
	// than `self.foo()`, recursion included) must behave exactly like
	// `self.foo()`: each call forks `self` into its own sealed receiver, so the
	// body's field writes stay isolated copy-on-write generations. Dispatch it
	// through the same path as an explicit method call. Running the body against
	// the closure scope instead (the fall-through below) shares one `self` cell
	// across recursive calls and lets bare field writes leak out to the original
	// instance through the lexical parent chain — scrambling state. Block
	// arguments are excluded: they intentionally share the enclosing method's
	// `self` (so `xs.each { self.x += ... }` accumulates), and BoundMethod.Call
	// would re-dispatch a block straight back here.
	//
	// The receiver is the `self` of the scope the function was referenced
	// from (SelfScope), not of the scope calling it: a reference that escapes
	// (`b.hook = &helper`, then `b.fire` calls `hook(x)`) must keep running
	// against the object it was written in, never whichever object happens to
	// invoke it. The caller's `self` is only a fallback for values that were
	// never bound.
	//
	// Nested functions (declared inside a method body) are closures and skip
	// this dispatch; see below.
	selfScope := scope
	if f.SelfScope != nil {
		selfScope = f.SelfScope
	}
	if f.IsDynamic && !f.IsBlockArg && !f.Nested {
		if self, ok := selfScope.Self(); ok {
			method := f
			method.SelfScope = nil // the receiver below is the binding now
			if recv, ok := self.(ValueScope); ok {
				return BoundMethod{Method: method, Receiver: recv}.Call(ctx, scope, args)
			}
			// A scalar method's self is a plain value, not a scope: a bare
			// sibling call inside a scalar body re-dispatches with a fresh
			// self cell the same way (falling through would MutateSelf a
			// scope derived from the shared closure).
			if sv, ok := self.(ScalarValue); ok {
				return BoundScalarMethod{Method: method, Receiver: sv}.Call(ctx, scope, args)
			}
		}
	}

	frame, err := enterCall(ctx)
	if err != nil {
		return nil, err
	}
	block := takeBlockArg(&frame)

	fnScope := f.Closure.Derive(false)

	switch {
	case f.Nested:
		// A nested function is a closure, like a block: it runs on a derive
		// of its closure, so the enclosing method's args and locals resolve
		// lexically (shadowing fields), and it shares the method's `self`
		// cell, so its field writes (bare or `self.`) accumulate into the
		// method's fork. That is what makes it usable as an inline helper,
		// e.g. `let bump: Int! { n += 1; n }` called repeatedly.
	case f.IsDynamic && !f.IsBlockArg:
		// Fallback for a receiver that is neither a scope nor a scalar. Enter
		// a fresh cell: MutateSelf would overwrite the cell fnScope shares
		// with the closure, rebinding `self` for everything else closed over
		// it.
		if self, ok := selfScope.Self(); ok {
			fnScope.EnterSelf(self)
		}
	}

	if f.IsBlockArg {
		invocationFrame := NewControlFrame(BlockInvocationFrame)

		frame.returnFrame = f.CapturedReturnFrame
		frame.breakFrame = f.CapturedBreakFrame
		frame.handlers = f.CapturedHandlers
		frame.continueFrame = invocationFrame
		frame.typeArgs = f.callTypeArgs()
		blockCtx := withFrame(ctx, frame)

		bodyScope, err := f.BindArgs(blockCtx, fnScope, args, block)
		if err != nil {
			return nil, err
		}

		val, err := EvalNode(blockCtx, bodyScope, f.Body)
		if err != nil {
			var continueEx *ContinueException
			if errors.As(err, &continueEx) && controlFrameMatches(continueEx.Target, invocationFrame) {
				if continueEx.HasValue && continueEx.Value != nil {
					return continueEx.Value, nil
				}
				return NullValue{}, nil
			}
			return nil, err
		}
		return val, nil
	}

	returnFrame := NewControlFrame(ReturnFrame)
	frame.enterFunctionControlBoundary()
	frame.returnFrame = returnFrame
	frame.handlers = emitBoundary(frame.handlers, f.FnType)
	frame.typeArgs = f.callTypeArgs()
	fnCtx := withFrame(ctx, frame)

	bodyScope, err := f.BindArgs(fnCtx, fnScope, args, block)
	if err != nil {
		return nil, err
	}

	val, err := EvalNode(fnCtx, bodyScope, f.Body)
	if err != nil {
		if returnVal, ok := returnValueFromError(err, returnFrame); ok {
			return returnVal, nil
		}
		return nil, err
	}
	return val, nil
}

// BindArgs binds args, and block (the block the caller passed, nil for none),
// in fnScope, evaluating defaults for the ones left out. It returns the scope
// to run the body in: fnScope, or a scope derived from it.
func (f FunctionValue) BindArgs(ctx context.Context, fnScope ValueScope, args map[string]Value, block Value) (ValueScope, error) {
	// The arguments as bound, which a default block sees (see below).
	var bound []Keyed[Value]
	bind := func(local string, val Value) {
		fnScope.Bind(local, val, PrivateVisibility)
		if f.DefaultBlock != nil || f.NamedDefaultBlocks {
			bound = append(bound, Keyed[Value]{Key: local, Value: val})
		}
	}
	// evalDefault evaluates a parameter's default. A default block is made
	// like the trailing block's default (see below): over the arguments as
	// bound so far, not the body's later writes to them.
	evalDefault := func(expr Node) (Value, error) {
		if _, isBlock := uncoerced(expr).(*BlockArg); !isBlock {
			// Evaluate in fnScope so earlier args are visible to the default expression
			return EvalNode(ctx, fnScope, expr)
		}
		defScope := forkTaskScope(fnScope)
		for _, arg := range bound {
			defScope.Bind(arg.Key, arg.Value, PrivateVisibility)
		}
		val, err := EvalNode(ctx, defScope, expr)
		fnScope = fnScope.Derive(false)
		return val, err
	}

	// Bind arguments to the function environment
	for i, argName := range f.Args {
		local := argName
		if i < len(f.LocalArgs) {
			local = f.LocalArgs[i]
			if local == "" { // a block argument the body ignores
				continue
			}
		}
		if val, exists := args[argName]; exists {
			// Handle null values with defaults
			if _, isNull := val.(NullValue); isNull {
				if defaultExpr, hasDefault := f.Defaults[argName]; hasDefault {
					defaultVal, err := evalDefault(defaultExpr)
					if err != nil {
						return nil, fmt.Errorf("evaluating default value for argument %q: %w", argName, err)
					}
					bind(local, defaultVal)
				} else {
					bind(local, val)
				}
			} else {
				bind(local, val)
			}
		} else if defaultExpr, hasDefault := f.Defaults[argName]; hasDefault {
			// Use default value when argument not provided.
			defaultVal, err := evalDefault(defaultExpr)
			if err != nil {
				return nil, fmt.Errorf("evaluating default value for argument %q: %w", argName, err)
			}
			bind(local, defaultVal)
		} else {
			bind(local, NullValue{})
		}
	}

	// Bind the block parameter, if the function has one: the caller's block,
	// or else the default block.
	if f.BlockParamName != "" {
		if block == nil && f.DefaultBlock != nil {
			// Like an argument default, the default block is made at call
			// entry and sees the arguments and `self` as they are now: it
			// closes over a sealed fork of the call's scope holding its own
			// copies of them and its own `self` cell, so the body's writes
			// (to a parameter, or to `self`) don't reach it however late it
			// runs. It doesn't see the block parameter either (an outer
			// binding of its name is what it reads), so that is bound in a
			// scope of the body's own.
			defScope := forkTaskScope(fnScope)
			for _, arg := range bound {
				defScope.Bind(arg.Key, arg.Value, PrivateVisibility)
			}
			defaultBlock, err := EvalNode(ctx, defScope, f.DefaultBlock)
			if err != nil {
				return nil, fmt.Errorf("evaluating default block for %q: %w", f.BlockParamName, err)
			}
			block = defaultBlock
			fnScope = fnScope.Derive(false)
		}
		if block != nil {
			fnScope.Bind(f.BlockParamName, block, PrivateVisibility)
		} else if f.FnType != nil && f.FnType.BlockOptional() {
			// A block defaulting to null.
			fnScope.Bind(f.BlockParamName, NullValue{}, PrivateVisibility)
		}
	}

	return fnScope, nil
}

// takeBlockArg takes the block argument out of frame, the frame of a call
// about to run a Dang body: the call consumes it, and calls the body makes
// without a block must not see it.
func takeBlockArg(frame *evalFrame) Value {
	block := frame.blockArg
	frame.blockArg = nil
	return block
}

func (f FunctionValue) ParameterNames() []string {
	return f.Args
}

func (f FunctionValue) IsAutoCallable() bool {
	// canRunWithoutArguments rules out a required block; an optional one
	// has a default block, or defaults to null.
	return canRunWithoutArguments(f.FnType)
}

// pendingInit is a deferred initializer registered via BindLazy. It runs at
// most once: on the first Lookup for its name. The result replaces the
// pending entry in Values, so subsequent reads bypass the initializer. The one
// exception is a run cut short by cancellation, which is abandoned rather
// than memoized (see force), so a later read runs it again from the start,
// repeating whatever side effects the cut-short run had.
//
// Concurrent readers (e.g. independent `{{ }}` fields that reference the same
// lazy binding) run the initializer once and share the result, value or error:
// the first reader marks it running and runs Init, later ones wait for ready
// to close. mu guards the state below and is never held across Init, which
// runs arbitrary user code.
//
// Waiting is where a cycle would deadlock, so force checks for one first: a
// re-entry by the same evaluation chain (forceChain.has), or a cycle through
// other goroutines' chains (see awaitInit).
type pendingInit struct {
	Init       func(ctx context.Context) (Value, error)
	Visibility Visibility

	mu      sync.Mutex
	running bool
	done    bool
	ready   chan struct{} // closed once done; made by the first waiter
	val     Value
	err     error

	// waits counts, per pendingInit, the forces blocked on it from within
	// this initializer: by the goroutine running Init or by any goroutine it
	// spawned (a `{{ }}` inside the initializer), i.e. every force whose chain
	// includes this pendingInit. These are the edges of the wait-for graph
	// walked by awaitInit. Guarded by forceGraphMu.
	waits map[*pendingInit]int
}

// forceChain is a linked list, carried on the evaluation frame, of the pending
// initializers currently being forced in one evaluation chain. It lets force
// distinguish a genuine self-referential cycle (the same chain re-enters a
// pending it is already forcing) from ordinary concurrent access by an
// unrelated goroutine (which must wait, not error).
//
// Goroutines spawned by a `{{ }}` inside an initializer inherit the chain
// through ctx: they belong to every initializer on it, since each of those
// initializers waits for them to finish (evalParallel awaits every task).
type forceChain struct {
	p      *pendingInit
	parent *forceChain
}

// has reports whether p is being forced on this chain.
func (fc *forceChain) has(p *pendingInit) bool {
	for ; fc != nil; fc = fc.parent {
		if fc.p == p {
			return true
		}
	}
	return false
}

// forceGraphMu guards every pendingInit's waits: the wait-for graph between
// initializers. It is taken only by a force about to wait for another
// goroutine's initializer, and never together with any other lock.
var forceGraphMu sync.Mutex

// awaitInit blocks until p, which another evaluation chain is initializing,
// is done. It returns false, without blocking, if waiting would deadlock: an
// initialization cycle spanning goroutines, which no single chain can see.
//
// The wait-for graph has an edge q → w while a force whose chain includes q is
// blocked waiting for w; it is recorded on every initializer of the waiting
// chain, because none of them can finish before that force returns. Waiting
// for p from chain deadlocks iff p already (transitively) waits for one of
// chain's initializers, which in turn wait for us: so before blocking, we walk
// the edges out of p looking for chain. Checking and recording under one lock
// means that of the forces closing a cycle, the last to arrive always sees
// the others' edges and errors, whatever the interleaving; its error then
// propagates through the initializers on the cycle to the forces waiting on
// them. Which force that is depends on scheduling, so the binding the error
// names (and which initializer could rescue it) does too, much as a
// sequential cycle error names whichever binding was entered first.
//
// An edge outlives its wait briefly, between ready closing and its removal
// below. That can't produce a false cycle: the stale target is done, so no
// chain includes it, and the forces within it all returned (removing their
// own edges) before it finished, so the walk dead-ends there.
//
// The wait also ends, early, once done closes: the waiting evaluation was
// cancelled, and the caller must not take p's result for granted.
func awaitInit(chain *forceChain, p *pendingInit, ready, done <-chan struct{}) bool {
	forceGraphMu.Lock()
	if chain != nil && waitsReach(p, chain) {
		forceGraphMu.Unlock()
		return false
	}
	for fc := chain; fc != nil; fc = fc.parent {
		if fc.p.waits == nil {
			fc.p.waits = make(map[*pendingInit]int)
		}
		fc.p.waits[p]++
	}
	forceGraphMu.Unlock()

	select {
	case <-ready:
	case <-done:
	}

	forceGraphMu.Lock()
	for fc := chain; fc != nil; fc = fc.parent {
		if fc.p.waits[p]--; fc.p.waits[p] == 0 {
			delete(fc.p.waits, p)
		}
	}
	forceGraphMu.Unlock()
	return true
}

// waitsReach reports whether p is, or transitively waits for, an initializer
// on chain. forceGraphMu must be held.
func waitsReach(p *pendingInit, chain *forceChain) bool {
	seen := map[*pendingInit]bool{}
	stack := []*pendingInit{p}
	for len(stack) > 0 {
		q := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[q] {
			continue
		}
		seen[q] = true
		if chain.has(q) {
			return true
		}
		for w := range q.waits {
			stack = append(stack, w)
		}
	}
	return false
}

// withForceChain returns ctx extended with p as the innermost initializer
// being forced.
func withForceChain(ctx context.Context, p *pendingInit) context.Context {
	f := deriveFrame(ctx)
	f.forceChain = &forceChain{p: p, parent: f.forceChain}
	return withFrame(ctx, f)
}

// evalParallel runs fn for each index in [0, n) concurrently and returns the
// results in index order. It is the shared concurrency contract behind every
// `{{ }}`: independent work runs in parallel and evaluation fails fast — the
// first error cancels the context handed to the still-running tasks — but every
// task is awaited and a single error is chosen deterministically regardless of
// completion order. Single-item (and empty) work runs inline to avoid goroutine
// and context overhead.
//
// A Go panic in a task (a bug in the interpreter, or in a host's callback)
// also cancels the others, and is raised again here once every task is done,
// as a *TaskPanic: a panic can be recovered only on its own goroutine, so the
// program embedding Dang couldn't otherwise. It takes precedence over errors,
// and the lowest-index one over other panics.
func evalParallel[T any](ctx context.Context, n int, fn func(ctx context.Context, i int) (T, error)) ([]T, error) {
	results := make([]T, n)
	switch n {
	case 0:
		return results, nil
	case 1:
		v, err := fn(ctx, 0)
		if err != nil {
			return nil, err
		}
		results[0] = v
		return results, nil
	}

	// The tasks' context is cancelled once one fails, to stop in-flight I/O
	// (GraphQL queries). Dang code in the other tasks still runs to
	// completion: it ignores a cancellation with this cause unless the
	// context we were given is done too (see cancellation).
	watch := watchedContext(ctx, currentFrame(ctx))
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	taskFrame := deriveFrame(ctx)
	taskFrame.task = &parallelTask{ctx: ctx, watch: watch}
	ctx = withFrame(ctx, taskFrame)

	errs := make([]error, n)
	panics := make([]*TaskPanic, n)
	var wg sync.WaitGroup
	wg.Add(n)
	for i := range n {
		go func(i int) {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					panics[i] = newTaskPanic(r)
					cancel(errSiblingFailed)
				}
			}()
			v, err := fn(ctx, i)
			if err != nil {
				errs[i] = err
				cancel(errSiblingFailed)
				return
			}
			results[i] = v
		}(i)
	}
	wg.Wait()

	for _, p := range panics {
		if p != nil {
			panic(p)
		}
	}

	// Report the lowest-index failure, but prefer a genuine error over the
	// context.Canceled errors our own fail-fast cancellation may have induced in
	// still-running siblings — otherwise the actual cause could be masked by
	// cancellation noise from a lower index (e.g. a list of GraphQL queries
	// where one fails and the rest are cancelled mid-flight). A CancelledError
	// counts as noise too, whatever its context error: when the whole
	// evaluation is cancelled, every task reports it, and one is enough.
	// Completed sibling failures ride along on a parallelFailure wrapper so
	// the boundary report can show every parallel failure that actually
	// happened; the wrapper unwraps to the primary, so rescue dispatch and
	// errors.Is/As are unaffected.
	var canceled error
	var genuine []error
	for i := range errs {
		switch {
		case errs[i] == nil:
		case errors.Is(errs[i], context.Canceled), errors.Is(errs[i], errSiblingFailed), isCancelled(errs[i]):
			if canceled == nil {
				canceled = errs[i]
			}
		default:
			genuine = append(genuine, errs[i])
		}
	}
	switch {
	case len(genuine) == 1:
		return nil, genuine[0]
	case len(genuine) > 1:
		return nil, &parallelFailure{Primary: genuine[0], Also: genuine[1:]}
	case canceled != nil:
		return nil, canceled
	}
	return results, nil
}

// TaskPanic is what a Go panic in one of several concurrent `{{ }}` tasks is
// raised again as, on the goroutine evaluating the `{{ }}`, so that a program
// embedding Dang can recover it there. It is only ever a panic's value, never
// an error an evaluation returns, so no `rescue` catches it.
type TaskPanic struct {
	// Value is the value the task panicked with.
	Value any
	// Stack is the panicking goroutine's stack, as debug.Stack formats it. The
	// stack where the TaskPanic is recovered shows only who waited for the task.
	Stack []byte
}

// newTaskPanic returns the panic to raise again for r, recovered in a task.
// It must be called by the deferred function that recovered r, while the
// stack still shows where the panic came from.
func newTaskPanic(r any) *TaskPanic {
	if p, ok := r.(*TaskPanic); ok {
		// Raised again by a `{{ }}` within the task: keep the original.
		return p
	}
	return &TaskPanic{Value: r, Stack: debug.Stack()}
}

// Error includes the stack, which Go then prints if nothing recovers the panic.
func (p *TaskPanic) Error() string {
	return fmt.Sprintf("panic in a `{{ }}` task: %v\n\n%s", p.Value, p.Stack)
}

// Unwrap returns the value the task panicked with if it is an error, such as
// a runtime.Error.
func (p *TaskPanic) Unwrap() error {
	err, _ := p.Value.(error)
	return err
}

// forkTaskScope derives the scope one concurrent `{{ }}` task evaluates in.
//
// Sealing (Derive(true)) keeps the task's writes to outer locals private, but
// Derive shares the dynamic-scope cell, so a field write inside the task
// (`self.field = ...`, or a bare one, which forks `self` the same way) would
// write the enclosing method's cell: racing with sibling tasks and leaking into
// the method's `self` after the `{{ }}`. Each task therefore gets its own cell,
// seeded with the enclosing `self`. The task frame starts name resolution with
// that cell, so its bare field reads and writes go through the task's `self`
// generation too (see nextFrame), and the copy-on-write forks they create stay
// task-local.
func forkTaskScope(scope ValueScope) ValueScope {
	task := scope.Derive(true)
	if self, ok := scope.Self(); ok {
		task.EnterSelf(self)
		if cell, own := selfCell(scope), selfCell(task); cell != nil && own != nil {
			own.selfType, own.typeArgs = cell.selfType, cell.typeArgs
		}
	}
	return task
}

// DynamicScope is a shared mutable cell for the 'self' value.
// Cloned environments share the same cell so that mutations to self
// inside closures (e.g. inside .each blocks) are visible to the
// enclosing scope.
//
// The cell is guarded by mu because a closure can write it from several
// goroutines at once: a block created in a method and invoked from the
// concurrent tasks of a `{{ }}` writes the method's `self` (writes made
// lexically inside a task go to that task's private cell, see forkTaskScope).
// The order of such writes is unspecified; the lock only keeps them memory-safe
// and stops a fork from being lost (see swap). mu is a leaf lock: nothing else
// is acquired while it is held.
type DynamicScope struct {
	mu    sync.Mutex
	value Value

	// selfType and typeArgs are the type the method running has for `self`,
	// where that is an instance of a generic type, and its type arguments.
	// They are set before the cell is shared. writes is what a field write
	// makes of `self`, once one has worked it out (see writtenAs).
	selfType *Type
	typeArgs hm.Subs
	writes   *Type
}

func newDynamicScope(v Value) *DynamicScope {
	return &DynamicScope{value: v}
}

// get returns the current `self`.
func (d *DynamicScope) get() Value {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.value
}

// set replaces the current `self`.
func (d *DynamicScope) set(v Value) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.value = v
}

// swap replaces `self` with next only if it is still old, reporting whether it
// did. Callers derive next from old outside the lock and retry on failure, so
// a concurrent fork of `self` is built on rather than overwritten. old is an
// *Object so the identity comparison can never hit an uncomparable Value.
func (d *DynamicScope) swap(old *Object, next Value) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if cur, ok := d.value.(*Object); !ok || cur != old {
		return false
	}
	d.value = next
	return true
}

// Object represents an instance of a Type; it implements ValueScope
type Object struct {
	// mu guards Values, Visibilities, and Pending so a scope can be read
	// concurrently while lazy initializers are forced — e.g. when independent
	// object-literal fields are evaluated in parallel and read shared lexical
	// bindings.
	mu           sync.Mutex
	Mod          TypeScope
	Values       map[string]Value
	Visibilities map[string]Visibility   // Track visibility of each field
	Pending      map[string]*pendingInit // Deferred initializers; entries move to Values on force
	Parent       *Object                 // For hierarchical scoping
	IsForked     bool                    // Sealed scopes keep Update local (no walk into Parent)
	dynamicScope *DynamicScope           // Shared cell for 'self' in this scope

	// inst is the type the value was made as where Mod, a generic type or a
	// record in a generic body, doesn't say: nil otherwise, or if it isn't
	// known (see instances.go). It is no part of the value: equality and
	// encodings don't see it. It is fixed once the object is shared.
	inst *Type

	// appSource marks a Runtime returned by a checked application's
	// session. Set on the host's copy only (Session.Rebind).
	appSource *Module

	// constructors holds the constructors of the types declared in this
	// frame, keyed by canonical type; nil until one is bound. Guarded by mu.
	// Imported types are not bound here: constructorFor finds them in their
	// home module's scope. See BindConstructor.
	constructors map[*Type]Callable

	// Only a GraphQL namespace carries a client. Like its fields, the
	// client belongs to this runtime value, not to the shared schema.
	graphqlClient graphql.Client

	// importNamespaces marks the bindings of this frame that are imports'
	// namespaces (see markImportNamespace); a later Bind of the name clears
	// its mark. Guarded by mu.
	importNamespaces map[string]bool

	// declScopes maps the top-level declarations of a directory module, on
	// its module frame, to the scope of the file declaring each: the module
	// scope with that file's imports (see DeclarationScope). Guarded by mu.
	declScopes map[string]ValueScope

	// selfParent marks a method call's outermost frame (see BoundMethod.Call).
	// Its effective parent is not Parent but the current value of its `self`
	// cell, so bare field reads see the latest copy-on-write generation of
	// `self` (including `self.x = v` writes), and bare field writes fork `self`
	// instead of mutating a receiver frame in place. See nextFrame and Update.
	selfParent bool

	// builtins marks the frame of builtins under a program's scope (see
	// NewValueScope). A frame whose parent it is counts as a root for
	// copy-on-write: its parent holds no generations of it (see ownParent).
	builtins bool
}

// ownParent reports whether m's parent is an earlier generation or an outer
// scope of m's own, rather than nothing or the builtins frame.
func (m *Object) ownParent() bool {
	return m.Parent != nil && !m.Parent.builtins
}

// nextFrame returns the frame name resolution continues in after m, and
// whether that frame is `self` (see selfParent). It reads only fields that
// are fixed once a frame is built, plus the `self` cell, so it is safe with or
// without m.mu held.
//
// cell is the `self` cell of the frame the resolution started from. A
// selfParent frame continues into that cell's `self` rather than its own, so
// a frame that entered a fresh `self` over a method's scope (a `{{ }}` task,
// see forkTaskScope) resolves the method's locals and args lexically but its
// fields through its own `self`. Every other frame shares its method's cell,
// making the two the same; nil falls back to m's.
func (m *Object) nextFrame(cell *DynamicScope) (*Object, bool) {
	if m.selfParent {
		if cell == nil {
			cell = m.dynamicScope
		}
		if cell != nil {
			if self, ok := cell.get().(*Object); ok {
				return self, true
			}
		}
	}
	return m.Parent, false
}

// NewObject creates a new Object with an empty values map. A host that builds a
// value of a generic type gives the instance it is of (`Box[Int!]`), as its
// constructor would; one that gives only the generic type makes a value that
// doesn't say.
func NewObject(mod TypeScope) *Object {
	// An instance ends up binding every member its type declares, so size
	// its maps for them up front rather than growing them one by one.
	var size int
	var inst *Type
	if t, ok := mod.(*Type); ok && t != nil {
		if t.origin != nil {
			inst, t = t, t.origin
			mod = t
		}
		size = len(t.vars)
	}
	return &Object{
		Mod:          mod,
		inst:         inst,
		Values:       make(map[string]Value, size),
		Visibilities: make(map[string]Visibility, size),
		Parent:       nil,
	}
}

func (m *Object) Type() hm.Type {
	return hm.NonNullType{Type: m.Mod}
}

func (m *Object) String() string {
	return fmt.Sprintf("module %s", m.Mod)
}

// The frame-chain walks below (lookupFrom, hasFrom, lookupValueFrom,
// visibilityFrom, bindingsFrom, updateFrom, Self) are loops rather than
// recursion, so a deep chain costs heap, not Go stack. Each follows nextFrame
// with the `cell` its resolution started from (Self follows Parent) and locks
// one frame at a time, child before parent, releasing each before moving on.
// The exception is updateFrom's writes: it calls visibilityLocked with the
// written frame's lock still held, which walks on through visibilityFrom,
// locking each further frame in turn while the written frame stays locked —
// two locks at once, still in child -> parent order. The `self` cell's lock
// (taken by nextFrame) is a leaf lock.

func (m *Object) Lookup(ctx context.Context, name string) (Value, bool, error) {
	return m.lookupFrom(ctx, name, m.dynamicScope)
}

// lookupFrom is Lookup for a resolution that started at a frame whose `self`
// cell is cell (see nextFrame).
func (m *Object) lookupFrom(ctx context.Context, name string, cell *DynamicScope) (Value, bool, error) {
	for o := m; o != nil; {
		o.mu.Lock()
		p, pending := o.Pending[name]
		val, hasVal := o.Values[name]
		parent, _ := o.nextFrame(cell)
		o.mu.Unlock()
		if pending {
			return o.force(ctx, name, p)
		}
		if hasVal {
			return val, true, nil
		}
		o = parent
	}
	return nil, false, nil
}

func (m *Object) Has(name string) bool {
	return m.hasFrom(name, m.dynamicScope)
}

func (m *Object) hasFrom(name string, cell *DynamicScope) bool {
	for o := m; o != nil; {
		o.mu.Lock()
		_, pending := o.Pending[name]
		_, hasVal := o.Values[name]
		parent, isSelf := o.nextFrame(cell)
		o.mu.Unlock()
		if pending || hasVal {
			return true
		}
		// A field `self`'s type declares is there even before it has a
		// value (a required field new() has yet to assign), so a bare write
		// to it is a field write, not a write to some outer binding.
		if parent != nil && isSelf && declaresField(parent, name) {
			return true
		}
		o = parent
	}
	return false
}

// BindLazy records a deferred initializer. The first Lookup for name will run
// init and replace the pending entry with the resulting value. BindLazy is a
// no-op if name is already bound locally — letting earlier bindings
// (constructor args, prior installs) shadow the placeholder.
func (m *Object) BindLazy(name string, init func(ctx context.Context) (Value, error), visibility Visibility) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, alreadyReal := m.Values[name]; alreadyReal {
		return
	}
	if _, alreadyPending := m.Pending[name]; alreadyPending {
		return
	}
	if m.Pending == nil {
		m.Pending = make(map[string]*pendingInit)
	}
	m.Pending[name] = &pendingInit{
		Init:       init,
		Visibility: visibility,
	}
	m.Visibilities[name] = visibility
}

func (m *Object) force(ctx context.Context, name string, p *pendingInit) (Value, bool, error) {
	// A genuine initialization cycle: this evaluation chain is already forcing
	// p, so waiting for it would wait for ourselves.
	chain := currentFrame(ctx).forceChain
	if chain.has(p) {
		return nil, true, initCycleError(name)
	}

	for {
		p.mu.Lock()
		if p.done {
			val, err := p.val, p.err
			p.mu.Unlock()
			return val, true, err
		}
		if !p.running {
			break
		}
		// Another chain is initializing p: wait for its result, unless that
		// would close a cycle through other goroutines.
		if p.ready == nil {
			p.ready = make(chan struct{})
		}
		ready := p.ready
		p.mu.Unlock()
		if !awaitInit(chain, p, ready, watchedContext(ctx, currentFrame(ctx)).Done()) {
			return nil, true, initCycleError(name)
		}
		// Usually p is done now. If this evaluation was cancelled instead,
		// stop waiting; if p's run was abandoned (see below), try again:
		// maybe running it ourselves.
		if cancelled := evalCancelled(ctx); cancelled != nil {
			return nil, true, cancelled
		}
	}
	p.running = true
	p.mu.Unlock()

	// Run the initializer, at most once to completion. Distinct bindings run
	// independently, so independent fields still force in parallel. Should
	// Init panic, the waiters are still released, with an error.
	finished := false
	defer func() {
		if !finished {
			p.finish(nil, fmt.Errorf("initializer for variable %q did not complete", name))
		}
	}()

	val, err := p.Init(withForceChain(ctx, p))
	if err == nil && val == nil {
		err = fmt.Errorf("initializer for variable %q returned nil", name)
	}
	if err != nil {
		finished = true
		if cutShort(ctx, err) {
			// The force was cut short: the evaluation was cancelled, or (in a
			// `{{ }}` task) I/O was cancelled because a sibling failed. The
			// error says nothing about the binding itself, so don't memoize
			// it: a later force (say, by a host evaluating again in the same
			// scope) runs it again, rather than failing forever with an error
			// nothing can rescue.
			p.abandon()
		} else {
			p.finish(nil, err)
		}
		return nil, true, err
	}

	m.mu.Lock()
	delete(m.Pending, name)
	m.Values[name] = val
	m.mu.Unlock()

	finished = true
	p.finish(val, nil)
	return val, true, nil
}

// finish memoizes p's result and releases its waiters.
func (p *pendingInit) finish(val Value, err error) {
	p.mu.Lock()
	p.val, p.err, p.done = val, err, true
	if p.ready != nil {
		close(p.ready)
	}
	p.mu.Unlock()
}

// abandon gives up a run of p without a result, releasing its waiters to try
// again (see force).
func (p *pendingInit) abandon() {
	p.mu.Lock()
	p.running = false
	if p.ready != nil {
		close(p.ready)
		p.ready = nil
	}
	p.mu.Unlock()
}

func initCycleError(name string) error {
	return fmt.Errorf("initialization cycle while evaluating variable %q", name)
}

func (m *Object) LookupLocal(name string) (Value, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	val, ok := m.Values[name]
	return val, ok
}

// lookupValue walks Values + the parent chain (without forcing pending
// initializers). Use this only when pending has already been forced —
// otherwise Lookup is the right call.
func (m *Object) lookupValue(name string) (Value, bool) {
	return m.lookupValueFrom(name, m.dynamicScope)
}

func (m *Object) lookupValueFrom(name string, cell *DynamicScope) (Value, bool) {
	for o := m; o != nil; {
		o.mu.Lock()
		val, ok := o.Values[name]
		parent, _ := o.nextFrame(cell)
		o.mu.Unlock()
		if ok {
			return val, true
		}
		o = parent
	}
	return nil, false
}

func (m *Object) Bind(name string, value Value, visibility Visibility) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Values[name] = value
	m.Visibilities[name] = visibility
	delete(m.importNamespaces, name)
}

func (m *Object) Visibility(name string) Visibility {
	return m.visibilityFrom(name, m.dynamicScope)
}

func (m *Object) BindConstructor(t *Type, c Callable) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.constructors == nil {
		m.constructors = make(map[*Type]Callable)
	}
	m.constructors[canonicalModule(t)] = c
}

func (m *Object) LookupConstructor(t *Type) (Callable, bool) {
	t = canonicalModule(t)
	cell := m.dynamicScope
	for o := m; o != nil; {
		o.mu.Lock()
		c, ok := o.constructors[t]
		parent, _ := o.nextFrame(cell)
		o.mu.Unlock()
		if ok {
			return c, true
		}
		o = parent
	}
	return nil, false
}

func (m *Object) visibilityFrom(name string, cell *DynamicScope) Visibility {
	for o := m; o != nil; {
		o.mu.Lock()
		vis, ok := o.Visibilities[name]
		parent, _ := o.nextFrame(cell)
		o.mu.Unlock()
		if ok {
			return vis
		}
		o = parent
	}
	return PrivateVisibility
}

// visibilityLocked resolves a visibility while the caller already holds m.mu.
// Local lookups stay under the held lock; the fallback walks on from m's next
// frame with visibilityFrom, taking each frame's own lock in turn while m.mu
// stays held (child -> parent ordering, never the reverse).
func (m *Object) visibilityLocked(name string, cell *DynamicScope) Visibility {
	if vis, ok := m.Visibilities[name]; ok {
		return vis
	}
	if parent, _ := m.nextFrame(cell); parent != nil {
		return parent.visibilityFrom(name, cell)
	}
	return PrivateVisibility
}

func (m *Object) Bindings(vis Visibility) []Keyed[Value] {
	return m.bindingsFrom(vis, m.dynamicScope)
}

func (m *Object) bindingsFrom(vis Visibility, cell *DynamicScope) []Keyed[Value] {
	var bindings []Keyed[Value]

	// Collect bindings frame by frame, nearest first, recording every key
	// seen (whatever its visibility) so bindings it shadows further along the
	// chain are filtered out.
	shadowed := map[string]struct{}{}
	for o := m; o != nil; {
		o.mu.Lock()
		for name, value := range o.Values {
			if _, isShadowed := shadowed[name]; isShadowed {
				continue
			}
			shadowed[name] = struct{}{}
			if o.Visibilities[name] >= vis {
				bindings = append(bindings, Keyed[Value]{
					Key:        name,
					Value:      value,
					Positional: false, // Type bindings are never positional
				})
			}
		}
		parent, _ := o.nextFrame(cell)
		o.mu.Unlock()
		o = parent
	}

	return bindings
}

func (m *Object) Derive(sealed bool) ValueScope {
	return &Object{
		Mod:          m.Mod,
		Values:       make(map[string]Value),
		Visibilities: make(map[string]Visibility),
		Parent:       m,
		IsForked:     sealed,         // Sealed scopes keep Update local
		dynamicScope: m.dynamicScope, // Share cell so closures see mutations
		inst:         m.inst,
	}
}

// snapshotReceiver returns a sealed receiver frame for a method call that is
// immune to later in-place writes on m's chain.
//
// Field writes inside a method or new() never touch existing frames — bare or
// not, they fork `self` (see Object.Update, newSelfFrame and
// ConstructorScope.Update) — so a receiver is normally never written in place
// after the call starts. The snapshot is defensive against any remaining
// in-place writer of a receiver's chain, and it keeps receiver chains shallow,
// since every copy-on-write write adds a frame.
// Only frames sharing m's Mod are flattened (an instance's copy-on-write
// generations); the root and anything beyond stay shared. Those frames hold
// only accumulated writes, so this copies little.
func (m *Object) snapshotReceiver() *Object {
	var frames []*Object
	base := m
	for base.ownParent() && base.Mod == m.Mod {
		frames = append(frames, base)
		base = base.Parent
	}
	if len(frames) == 0 {
		return m.Derive(true).(*Object)
	}

	snap := &Object{
		Mod:          m.Mod,
		Values:       make(map[string]Value),
		Visibilities: make(map[string]Visibility),
		Parent:       base,
		IsForked:     true,
		dynamicScope: m.dynamicScope,
		inst:         m.inst,
	}
	// Apply the farthest frame first so nearer frames shadow it.
	for i := len(frames) - 1; i >= 0; i-- {
		f := frames[i]
		f.mu.Lock()
		for name, val := range f.Values {
			snap.Values[name] = val
			delete(snap.Pending, name)
		}
		for name, p := range f.Pending {
			if snap.Pending == nil {
				snap.Pending = make(map[string]*pendingInit)
			}
			snap.Pending[name] = p
			delete(snap.Values, name)
		}
		for name, vis := range f.Visibilities {
			snap.Visibilities[name] = vis
		}
		for t, c := range f.constructors {
			if snap.constructors == nil {
				snap.constructors = make(map[*Type]Callable)
			}
			snap.constructors[t] = c
		}
		f.mu.Unlock()
	}
	return snap
}

// Update overwrites the nearest existing binding following proper scoping rules:
// - If the variable exists locally, update it locally
// - If the variable doesn't exist locally but exists in parent, update parent (unless forked)
// - If the variable doesn't exist anywhere, set it locally
func (m *Object) Update(name string, value Value) {
	m.updateFrom(name, value, m.dynamicScope)
}

func (m *Object) updateFrom(name string, value Value, cell *DynamicScope) {
	// inChain records that o's chain is known to bind name (the previous
	// step's parent.hasFrom, or by induction its own inChain), sparing a full
	// re-walk at every step: if o holds neither a value nor a pending
	// initializer for name and its next frame is not `self`, hasFrom(o) can
	// only have been true because hasFrom(parent) is, which is exactly the
	// check below. A frame with a pending initializer for name, or a `self`
	// link (whose cell may hold a newer generation by now, and where
	// declaresField also counts), re-checks from scratch.
	inChain := false
	for o := m; ; {
		o.mu.Lock()
		if _, existsLocally := o.Values[name]; existsLocally {
			// Variable exists locally, update it locally
			o.Values[name] = value
			o.Visibilities[name] = o.visibilityLocked(name, cell)
			o.mu.Unlock()
			return
		}
		_, pendingLocally := o.Pending[name]
		parent, isSelf := o.nextFrame(cell)
		forked := o.IsForked
		o.mu.Unlock()

		known := inChain && !pendingLocally && !isSelf
		inChain = false
		if parent != nil && !forked && (known || parent.hasFrom(name, cell) || isSelf && declaresField(parent, name)) {
			// A bare field write (`total += x`) inside a method: values are
			// immutable, so fork `self` exactly like `self.total += x` does
			// rather than writing into the receiver in place, which would
			// show through every alias of it (`let r = self`, a stored
			// `self`, a returned snapshot). The fork goes into the cell
			// nextFrame resolved `self` from.
			//
			// The cell can be written concurrently (a block invoked from
			// several `{{ }}` tasks), so install the fork only if `self` is
			// still the generation it was built from; otherwise fork the newer
			// generation, so neither write is lost.
			if isSelf && cell == nil {
				cell = o.dynamicScope
			}
			if !isSelf {
				// parent's chain binds name (see inChain).
				inChain = true
			}
			for isSelf {
				if cell.swap(parent, cell.forkWithField(parent, name, value)) {
					return
				}
				parent, isSelf = o.nextFrame(cell)
			}
			// Variable exists in parent, update parent (only if not forked)
			o = parent
			continue
		}

		if forked && parent != nil {
			// A sealed frame (a `{{ }}` task, see forkTaskScope) keeps writes to
			// outer locals and args private by setting them locally, below. A
			// write to a field of `self` must still fork `self`, though — into
			// this frame's own cell, which for a task is private — or the task's
			// `self.field` reads would miss its bare `field = v` writes.
			if cell == nil {
				cell = o.dynamicScope
			}
			if cell != nil && parent.resolvesToSelfField(name, cell) {
				for {
					self, ok := cell.get().(*Object)
					if !ok {
						break
					}
					if cell.swap(self, cell.forkWithField(self, name, value)) {
						return
					}
				}
			}
		}

		// Variable doesn't exist anywhere (or we're a forked boundary): set it
		// locally. A pending initializer here (a top-level `let` assigned by
		// a statement above it) is superseded, as bindOverPending does:
		// Lookup prefers a pending entry, so leaving it would lose the write
		// to the initializer's value on the next read.
		o.mu.Lock()
		delete(o.Pending, name)
		o.Values[name] = value
		o.Visibilities[name] = o.visibilityLocked(name, cell)
		o.mu.Unlock()
		return
	}
}

// forkWithField returns a copy-on-write fork of obj with name set to value,
// leaving obj itself untouched — the same result `self.x = v` produces in
// evalPathAssignment. The caller installs the result as the new `self`.
func forkWithField(obj *Object, name string, value Value) *Object {
	vis := obj.Visibility(name)
	next := obj.cowCopy()
	next.bindOverPending(name, value, vis)
	return next
}

// bindOverPending binds name on m, superseding any pending initializer m holds
// for it (Lookup prefers a pending entry over a value). Use it to write a field
// on a frame fresh from cowCopy, whose pending entries are copies of its
// source's.
func (m *Object) bindOverPending(name string, value Value, vis Visibility) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.Pending, name)
	m.Values[name] = value
	m.Visibilities[name] = vis
}

// cowCopy returns a fresh copy of m for a copy-on-write write to bind on,
// leaving m itself untouched. Every field write — bare (forkWithField) or
// through a path (`a.x = v`, `self.a.b = v`, see evalPathAssignment) — forks
// through here.
//
// Deriving a child frame per write would make a loop of writes
// (`xs.each { x => total += x }`, or `a.x += 1` in a `loop`) build a chain as
// deep as its iteration count, and every read of a field the loop doesn't
// write — and every Bindings/MarshalJSON/equality walk — would walk all of it:
// quadratic, and every superseded generation would stay reachable. So when m
// is itself a copy-on-write frame (it has a parent), its frame is copied
// instead, with the new generation as m's sibling: chains stay as deep as
// they were, and a write costs one copy of the fields written so far.
func (m *Object) cowCopy() *Object {
	if !m.ownParent() {
		return m.Derive(false).(*Object)
	}
	m.mu.Lock()
	next := &Object{
		Mod:          m.Mod,
		Values:       maps.Clone(m.Values),
		Visibilities: maps.Clone(m.Visibilities),
		Pending:      maps.Clone(m.Pending),
		Parent:       m.Parent,
		IsForked:     m.IsForked,
		dynamicScope: m.dynamicScope,
		constructors: maps.Clone(m.constructors),
		inst:         m.inst,
	}
	m.mu.Unlock()
	if next.Values == nil {
		next.Values = make(map[string]Value)
	}
	if next.Visibilities == nil {
		next.Visibilities = make(map[string]Visibility)
	}
	return next
}

// resolvesToSelfField reports whether name, resolved starting at m, is a field
// of the `self` held in cell — reached through a selfParent frame (see
// nextFrame) — rather than a local or argument bound in a frame before it.
func (m *Object) resolvesToSelfField(name string, cell *DynamicScope) bool {
	for f := m; f != nil; {
		f.mu.Lock()
		_, has := f.Values[name]
		_, pending := f.Pending[name]
		f.mu.Unlock()
		if has || pending {
			return false
		}
		next, isSelf := f.nextFrame(cell)
		if isSelf {
			return next.hasFrom(name, cell) || declaresField(next, name)
		}
		f = next
	}
	return false
}

// newSelfFrame returns a frame for a body executing with self as its receiver
// (a method call, see BoundMethod.Call): a fresh, unshared `self` cell holding
// self, and a selfParent link so that bare names resolve through whatever
// generation of `self` the cell holds. Bind the body's arguments in it and
// Derive the body's scopes from it.
func newSelfFrame(self *Object) *Object {
	frame := self.Derive(false).(*Object)
	frame.selfParent = true
	frame.EnterSelf(self)
	return frame
}

// inMethodBody reports whether scope lies inside a method or new() body, i.e.
// its frames reach a method's newSelfFrame (or a constructor scope) before any
// `self` value. Functions declared there are nested functions: they close over
// the body's locals and `self` (see FunctionValue.Nested).
func inMethodBody(scope ValueScope) bool {
	switch s := scope.(type) {
	case *ConstructorScope:
		return true
	case OverlayValueScope:
		return inMethodBody(s.primary)
	case recordFieldScope:
		// A record literal field: the record itself is never a method body,
		// but the scope it was written in may be.
		return inMethodBody(s.lexical)
	case *Object:
		for f := s; f != nil; f = f.Parent {
			if f.selfParent {
				return true
			}
		}
	}
	return false
}

// Self returns the dynamic scope value ('self')
func (m *Object) Self() (Value, bool) {
	for o := m; o != nil; o = o.Parent {
		if o.dynamicScope != nil {
			if v := o.dynamicScope.get(); v != nil {
				return v, true
			}
		}
	}
	return nil, false
}

// MutateSelf updates the dynamic scope value ('self') in the
// existing shared cell, or creates a new cell if none exists.
func (m *Object) MutateSelf(value Value) {
	if m.dynamicScope != nil {
		m.dynamicScope.set(value)
	} else {
		m.dynamicScope = newDynamicScope(value)
	}
}

// EnterSelf creates a fresh, unshared dynamic scope cell.
// Use this when establishing a new self (e.g. entering a method body)
// rather than updating self within the current scope.
func (m *Object) EnterSelf(value Value) {
	m.dynamicScope = newDynamicScope(value)
}

// MarshalJSON implements json.Marshaler for Object
// Includes private fields, so that state can be retained
func (m *Object) MarshalJSON() ([]byte, error) {
	// The tree is built here, objects it holds included, rather than leaving
	// those to their own MarshalJSON, which couldn't tell it is inside of m.
	tree, err := stateTree(m, enclosingObjects{})
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := renderJSON(&buf, tree, false); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// BoundMethod represents a method bound to a specific receiver
type BoundMethod struct {
	Method   FunctionValue
	Receiver ValueScope
}

func (b BoundMethod) Type() hm.Type {
	return b.Method.Type()
}

func (b BoundMethod) String() string {
	return fmt.Sprintf("bound_method(%s)", b.Method.String())
}

func (b BoundMethod) MarshalJSON() ([]byte, error) {
	return nil, fmt.Errorf("cannot marshal bound method value")
}

func (b BoundMethod) Call(ctx context.Context, scope ValueScope, args map[string]Value) (Value, error) {
	// A block keeps its enclosing method's `self`; a function referenced by
	// bare name (`b.hook = &helper`, later called as `b.hook(x)`) keeps the
	// `self` it was referenced under, and a nested function the `self` of the
	// method it was declared in. One declared outside any type has none, and
	// its names are what they were there. None of them rebinds to this
	// receiver, whose field may hold them.
	if b.Method.IsBlockArg || b.Method.Nested || b.Method.SelfScope != nil || !b.Method.IsDynamic {
		return b.Method.Call(ctx, scope, args)
	}

	frame, err := enterCall(ctx)
	if err != nil {
		return nil, err
	}
	block := takeBlockArg(&frame)
	typeArgs := b.Method.callTypeArgs()

	// Create a composite environment that includes both the receiver and the method's closure
	var fnScope OverlayValueScope
	if obj, ok := b.Receiver.(*Object); ok {
		// Bare field reads and writes resolve through the method's `self`
		// cell (see newSelfFrame), so they track self's copy-on-write
		// generations exactly like `self.x`.
		self := newSelfFrame(obj.snapshotReceiver())
		if b.Method.selfType != nil {
			self.dynamicScope.selfType = b.Method.selfType
			self.dynamicScope.typeArgs = typeArgs
		}
		fnScope = CreateOverlayValueScope(self, b.Method.Closure)
	} else {
		recv := b.Receiver.Derive(true)
		fnScope = CreateOverlayValueScope(recv.Derive(false), b.Method.Closure)
		fnScope.EnterSelf(recv)
	}

	returnFrame := NewControlFrame(ReturnFrame)
	frame.returnFrame = returnFrame
	frame.handlers = emitBoundary(frame.handlers, b.Method.FnType)
	frame.typeArgs = typeArgs
	methodCtx := withFrame(ctx, frame)

	bodyScope, err := b.Method.BindArgs(methodCtx, fnScope, args, block)
	if err != nil {
		return nil, err
	}

	val, err := EvalNode(methodCtx, bodyScope, b.Method.Body)
	if err != nil {
		returnVal, ok := returnValueFromError(err, returnFrame)
		if !ok {
			return nil, err
		}
		val = returnVal
	}
	return b.Method.asSeen(ctx, scope, val)
}

func (b BoundMethod) ParameterNames() []string {
	return b.Method.Args
}

func (b BoundMethod) IsAutoCallable() bool {
	return b.Method.IsAutoCallable()
}

// BoundScalarMethod is a Dang-defined scalar method bound to its receiver
// value. Scalar receivers are plain values, not scopes, so unlike BoundMethod
// the receiver enters the body only as `self`; bare names resolve through the
// method's closure, which overlays the scalar's sibling methods.
type BoundScalarMethod struct {
	Method   FunctionValue
	Receiver Value
}

func (b BoundScalarMethod) Type() hm.Type {
	return b.Method.Type()
}

func (b BoundScalarMethod) String() string {
	return fmt.Sprintf("bound_scalar_method(%s)", b.Method.String())
}

func (b BoundScalarMethod) MarshalJSON() ([]byte, error) {
	return nil, fmt.Errorf("cannot marshal bound method value")
}

func (b BoundScalarMethod) Call(ctx context.Context, scope ValueScope, args map[string]Value) (Value, error) {
	frame, err := enterCall(ctx)
	if err != nil {
		return nil, err
	}
	block := takeBlockArg(&frame)

	// EnterSelf installs a fresh, unshared cell on the derived scope, so the
	// (possibly process-shared) closure's own cell is never touched.
	fnScope := b.Method.Closure.Derive(false)
	fnScope.EnterSelf(b.Receiver)

	returnFrame := NewControlFrame(ReturnFrame)
	frame.returnFrame = returnFrame
	frame.handlers = emitBoundary(frame.handlers, b.Method.FnType)
	frame.typeArgs = b.Method.callTypeArgs()
	methodCtx := withFrame(ctx, frame)

	bodyScope, err := b.Method.BindArgs(methodCtx, fnScope, args, block)
	if err != nil {
		return nil, err
	}

	val, err := EvalNode(methodCtx, bodyScope, b.Method.Body)
	if err != nil {
		if returnVal, ok := returnValueFromError(err, returnFrame); ok {
			return returnVal, nil
		}
		return nil, err
	}
	return val, nil
}

func (b BoundScalarMethod) ParameterNames() []string {
	return b.Method.Args
}

func (b BoundScalarMethod) IsAutoCallable() bool {
	return b.Method.IsAutoCallable()
}

// BoundBuiltinMethod represents a builtin method bound to a primitive value (like StringValue)
type BoundBuiltinMethod struct {
	Method   BuiltinFunction
	Receiver Value
}

func (b BoundBuiltinMethod) Type() hm.Type {
	return b.Method.Type()
}

func (b BoundBuiltinMethod) String() string {
	return fmt.Sprintf("bound_builtin_method(%s)", b.Method.String())
}

func (b BoundBuiltinMethod) MarshalJSON() ([]byte, error) {
	return nil, fmt.Errorf("cannot marshal bound builtin method value")
}

func (b BoundBuiltinMethod) Call(ctx context.Context, scope ValueScope, args map[string]Value) (Value, error) {
	if b.Method.callOn != nil {
		return b.Method.callOn(ctx, b.Receiver, args, b.Method.FnType.ReturnType())
	}

	// Create a temporary environment with the receiver as dynamic scope
	tempType := NewType("_temp_", ObjectKind)
	tempScope := NewObject(tempType)
	tempScope.EnterSelf(b.Receiver)

	// Call the builtin function with the receiver context
	return b.Method.Call(ctx, tempScope, args)
}

func (b BoundBuiltinMethod) ParameterNames() []string {
	return b.Method.ParameterNames()
}

func (b BoundBuiltinMethod) IsAutoCallable() bool {
	return b.Method.IsAutoCallable()
}

// BuiltinFunction represents a builtin function like print
type BuiltinFunction struct {
	Name         string
	FnType       *hm.FunctionType
	CallFn       func(ctx context.Context, scope ValueScope, args map[string]Value) (Value, error)
	AllDefaulted bool // true when every parameter has a default value
	// Deprecated, when non-empty, is the reason this builtin is deprecated.
	// FunCall.Eval emits a warning naming the call site whenever it is called.
	Deprecated string
	// callOn calls a method on self, for a result of the type given (see
	// Args.result). Nil for any other function.
	callOn func(ctx context.Context, self Value, args map[string]Value, result hm.Type) (Value, error)
}

func (b BuiltinFunction) Type() hm.Type {
	return b.FnType
}

func (b BuiltinFunction) String() string {
	return fmt.Sprintf("builtin:%s", b.Name)
}

func (b BuiltinFunction) MarshalJSON() ([]byte, error) {
	return nil, fmt.Errorf("cannot marshal builtin function value")
}

func (b BuiltinFunction) Call(ctx context.Context, scope ValueScope, args map[string]Value) (Value, error) {
	return b.CallFn(ctx, scope, args)
}

func (b BuiltinFunction) ParameterNames() []string {
	if ft, ok := b.FnType.Arg().(*RecordType); ok {
		names := make([]string, len(ft.Fields))
		for i, field := range ft.Fields {
			names[i] = field.Key
		}
		return names
	}
	return nil
}

func (b BuiltinFunction) IsAutoCallable() bool {
	if b.FnType != nil && b.FnType.Block() != nil {
		return false
	}
	return b.AllDefaulted || canRunWithoutArguments(b.FnType)
}

// ConstructorFunction represents a object constructor that evaluates the object body when called
type ConstructorFunction struct {
	Closure         ValueScope
	ObjectName      string
	Parameters      []*FieldDecl
	BlockParamName  string
	DefaultBlock    *BlockArg  // the block parameter's default block, if any
	BlockField      *FieldDecl // the field the block is, if the constructor is the implicit one
	ObjectType      *Type
	FnType          *hm.FunctionType
	// ObjectBodyForms are what makes an object of the type, evaluated in a
	// scope of the object over Closure: the declarations of its body, without
	// NewConstructorDecl, and those of its extensions, which keep the scope of
	// their own file (see MemberScope). An embedder evaluates them to rebuild an
	// object from its stored fields. Those every object of the type has are
	// each a *FieldDecl.
	ObjectBodyForms []Node
	NewBody         *Block // Explicit new() body, if present

	// extensions are the type's, whose members are among ObjectBodyForms. A
	// constructor with only these is what they left for the type's declaration
	// to complete.
	extensions []extensionMembers

	// view is what the checked steps a generic type's constructor has been
	// through make of its signature's variables, as for a function (see
	// fnView): the type arguments of the objects it builds.
	view *fnView
}

// MemberScope returns the scope the type's member called name is declared in:
// Closure, or that of the file whose extension of the type adds it. A file's
// imports are its own, so this is the scope to evaluate the arguments of the
// member's directives in (see also DeclarationScope).
func (c *ConstructorFunction) MemberScope(name string) ValueScope {
	for _, members := range c.extensions {
		if members.declares(name) {
			return members.scope
		}
	}
	return c.Closure
}

func (c *ConstructorFunction) Type() hm.Type {
	return c.FnType
}

func (c *ConstructorFunction) String() string {
	return fmt.Sprintf("constructor:%s", c.ObjectName)
}

func (c *ConstructorFunction) MarshalJSON() ([]byte, error) {
	return nil, fmt.Errorf("cannot marshal constructor value")
}

func (c *ConstructorFunction) Call(ctx context.Context, scope ValueScope, args map[string]Value) (Value, error) {
	frame, err := enterCall(ctx)
	if err != nil {
		return nil, err
	}
	block := takeBlockArg(&frame)
	frame.enterFunctionControlBoundary()
	frame.handlers = nil // it can't declare a row
	// Methods close over the constructor's type arguments just like nested
	// functions. This works even through an interface that doesn't expose
	// the receiver's parameters. The object has them too (see instances.go).
	var made *Type
	if c.ObjectType.IsGeneric() && c.FnType != nil {
		built := c.FnType.ReturnType()
		if c.view != nil {
			built = runtimeTypeIn(c.view.args, built)
		}
		if inst, ok := unwrapNonNull(built).(*Type); ok && inst.origin == c.ObjectType {
			made = c.instanceBuilt(inst)
			args := inst.argSubs()
			for tv, t := range frame.typeArgs {
				if _, own := args[tv]; !own {
					args[tv] = t
				}
			}
			frame.typeArgs = args
		}
	}
	ctx = withFrame(ctx, frame)

	// Create a new instance of the object
	instance := NewObject(c.ObjectType)
	instance.inst = made

	instanceScope := CreateOverlayValueScope(instance, c.Closure)

	// Set dynamic scope to the instance so self is available
	instanceScope.EnterSelf(instance)

	if c.NewBody != nil {
		// Explicit new() constructor: evaluate field declarations that have
		// defaults, then execute the new() body (which must assign required fields).

		// Filter to only include FieldDecls with defaults and methods
		var formsWithDefaults []Node
		for _, form := range c.ObjectBodyForms {
			if field, ok := form.(*FieldDecl); ok {
				// Skip required fields without defaults — new() will set them
				if field.Value == nil {
					continue
				}
			}
			formsWithDefaults = append(formsWithDefaults, form)
		}

		_, err := EvaluateFormsWithPhases(ctx, formsWithDefaults, instanceScope)
		if err != nil {
			return nil, fmt.Errorf("evaluating object body for %s: %w", c.ObjectName, err)
		}

		// Bind constructor args so they shadow both instance fields and
		// the outer closure (see #23). Args go in a separate env that is
		// only consulted for reads (Lookup), while writes (Bind/Update) go
		// to the instance as before.
		argScope := NewObject(NewType("_constructor_args_", ObjectKind))
		// Parameter defaults are scoped like field defaults: they read the
		// fields as the field defaults left them, and the earlier parameters,
		// which shadow fields. Each parameter gets its own layer over the
		// instance (and the closure behind it), so a closure created in a
		// default sees exactly the parameters before it, as it was checked.
		var defaultScope ValueScope = instanceScope
		for _, param := range c.Parameters {
			var val Value
			arg, found := args[param.Name.Name]
			if _, isNull := arg.(NullValue); found && isNull && param.Value != nil {
				// An explicit null falls back to the default, as for function
				// calls (FunctionValue.BindArgs).
				found = false
			}
			if found {
				val = arg
			} else if param.Value != nil {
				// Evaluate in defaultScope so earlier args are visible.
				defaultVal, err := EvalNode(ctx, defaultScope, param.Value)
				if err != nil {
					return nil, fmt.Errorf("evaluating default for constructor arg %q: %w", param.Name.Name, err)
				}
				val = defaultVal
			} else {
				val = NullValue{}
			}
			argScope.Bind(param.Name.Name, val, PrivateVisibility)
			layer := NewObject(NewType("_constructor_default_", ObjectKind))
			layer.Bind(param.Name.Name, val, PrivateVisibility)
			defaultScope = CreateOverlayValueScope(layer, defaultScope)
		}
		if c.BlockParamName != "" {
			if block == nil && c.DefaultBlock != nil {
				// Made like a parameter default, after the parameters.
				block, err = EvalNode(ctx, defaultScope, c.DefaultBlock)
				if err != nil {
					return nil, fmt.Errorf("evaluating default block for constructor %s: %w", c.ObjectName, err)
				}
			}
			if block == nil {
				if c.FnType == nil || !c.FnType.BlockOptional() {
					return nil, fmt.Errorf("missing block argument for constructor %s", c.ObjectName)
				}
				// A block defaulting to null.
				block = NullValue{}
			}
			argScope.Bind(c.BlockParamName, block, PrivateVisibility)
		}

		// Execute the new() body with access to self and constructor args.
		// Block.Eval derives the locals but shares the self cell with us.
		// The instance itself lives in
		// newBodyScope's `self` cell: every field write in the body (bare or
		// `self.field = ...`, at any nesting depth) installs a new
		// copy-on-write generation there, so `instance` — whose field
		// defaults were evaluated above — is never written in place.
		newBodyScope := CreateConstructorScope(instance, argScope, c.Closure)
		returnFrame := NewControlFrame(ReturnFrame)
		frame.returnFrame = returnFrame
		newBodyCtx := withFrame(ctx, frame)

		lastVal, err := c.NewBody.Eval(newBodyCtx, newBodyScope)
		if err != nil {
			if returnVal, ok := returnValueFromError(err, returnFrame); ok {
				lastVal = returnVal
			} else {
				return nil, fmt.Errorf("evaluating new() for %s: %w", c.ObjectName, err)
			}
		}

		// The latest generation of self is the instance by default.
		if updatedInstance, found := newBodyScope.Self(); found {
			if obj, ok := updatedInstance.(*Object); ok {
				instance = obj
			}
		}

		// The new() body returns self as its last expression, just like a
		// normal function. This is enforced at inference time. Using the
		// last value (rather than the tracked instance) ensures method
		// chains like self.withFoo() propagate their changes (see #24).
		if mv, ok := lastVal.(*Object); ok {
			instance = mv
		}

		// Check that all non-null fields have been assigned
		if err := c.checkRequiredFields(ctx, instance); err != nil {
			return nil, err
		}
	} else {
		// Field-derived constructor: bind provided arguments on the instance,
		// then evaluate field declarations.
		for _, param := range c.Parameters {
			if arg, found := args[param.Name.Name]; found {
				if _, isNull := arg.(NullValue); isNull {
					paramType := param.GetInferredType()
					if c.ObjectType.IsGeneric() {
						// Its type in the instance being built.
						paramType = paramType.Apply(frame.typeArgs).(hm.Type)
					}
					if nullTakesDefault(param, paramType) {
						// An explicit null falls back to the default, as for
						// function calls (FunctionValue.BindArgs).
						continue
					}
				}
				instanceScope.Bind(param.Name.Name, arg, param.Visibility)
			}
		}
		if field := c.BlockField; field != nil {
			if block != nil {
				instanceScope.Bind(field.Name.Name, block, field.Visibility)
			} else if field.Value == nil {
				return nil, fmt.Errorf("missing block argument for constructor %s", c.ObjectName)
			}
		}

		_, err := EvaluateFormsWithPhases(ctx, c.ObjectBodyForms, instanceScope)
		if err != nil {
			return nil, fmt.Errorf("evaluating object body for %s: %w", c.ObjectName, err)
		}
	}

	return instance, nil
}

// checkRequiredFields verifies that all non-null fields have been assigned.
// By the time this runs, the object body's pending initializers have all been
// forced; Get walks the instance's parent chain to cover fields placed on
// earlier copy-on-write generations (each `self.f = ...` clones the instance).
func (c *ConstructorFunction) checkRequiredFields(ctx context.Context, instance *Object) error {
	for name, scheme := range c.ObjectType.Bindings(PrivateVisibility) {
		fieldType, _ := scheme.Type()
		_, required := fieldType.(hm.NonNullType)
		if _, isFn := fieldType.(*hm.FunctionType); isFn {
			// A function is non-null as it is. A method is always there.
			_, isMethod := c.ObjectType.methods[name]
			required = !isMethod
		}
		if required {
			val, found, err := instance.Lookup(ctx, name)
			if err != nil {
				return err
			}
			if !found {
				return fmt.Errorf("new() for %s: required field %q was not assigned", c.ObjectName, name)
			}
			if _, isNull := val.(NullValue); isNull {
				return fmt.Errorf("new() for %s: required field %q was not assigned", c.ObjectName, name)
			}
		}
	}
	return nil
}

func (c *ConstructorFunction) ParameterNames() []string {
	names := make([]string, len(c.Parameters))
	for i, param := range c.Parameters {
		names[i] = param.Name.Name
	}
	return names
}

func (c *ConstructorFunction) IsAutoCallable() bool {
	// canRunWithoutArguments rules out a required block; an optional one
	// has a default block, or defaults to null.
	return canRunWithoutArguments(c.FnType)
}

func RunFile(ctx context.Context, filePath string, debug bool) error {
	// Ensure service registry exists for cleanup
	ctx, services := ensureServiceRegistry(ctx)
	if services != nil {
		defer services.StopAll()
	}

	ctx, node, typeScope, source, err := checkFile(ctx, filePath, debug)
	if err != nil {
		return err
	}

	// Create evaluation context for enhanced error reporting
	evalCtx := NewEvalContext(filePath, source)

	// Now evaluate the program
	valueScope := NewValueScope(typeScope)

	ctx = withHostBindings(ctx, (&CheckedModule{files: []*FileBlock{node}}).bindings())
	result, err := EvalNodeWithContext(ctx, valueScope, node, evalCtx)
	if err != nil {
		if translated, ok := translateBoundaryEvalError(err, evalCtx); ok {
			return translated
		}
		return fmt.Errorf("evaluation error: %w", err)
	}

	slog.Debug("evaluation completed", "result", result.String())

	return nil
}

// CheckFile type-checks the .dang file at filePath as RunFile does before it
// runs it, and runs nothing: `dang check <file>`. Its imports are loaded to
// check against (a schema import may introspect its service), but no
// imported module's code runs.
func CheckFile(ctx context.Context, filePath string) error {
	ctx, services := ensureServiceRegistry(ctx)
	if services != nil {
		defer services.StopAll()
	}
	_, _, _, _, err := checkFile(ctx, filePath, false)
	return err
}

// checkFile parses and type-checks the file at filePath for RunFile and
// CheckFile, returning the context to evaluate it under, its syntax, its
// type scope and its source.
func checkFile(ctx context.Context, filePath string, debug bool) (context.Context, *FileBlock, *OverlayTypeScope, string, error) {
	// Load project config (dang.toml) if not already in context
	ctx, err := ensureProjectImports(ctx, filepath.Dir(filePath))
	if err != nil {
		// Don't wrap SourceErrors — they already carry full context
		var sourceErr *SourceError
		if errors.As(err, &sourceErr) {
			return ctx, nil, nil, "", err
		}
		return ctx, nil, nil, "", fmt.Errorf("loading project config: %w", err)
	}
	ctx = pinTarget(ctx, filepath.Dir(filePath))
	noteScript(ctx, filePath)

	// Read the source file for error reporting
	sourceBytes, err := os.ReadFile(filePath)
	if err != nil {
		return ctx, nil, nil, "", fmt.Errorf("failed to read source file: %w", err)
	}
	source := string(sourceBytes)

	version, err := VersionForDir(ctx, filepath.Dir(filePath))
	if err != nil {
		return ctx, nil, nil, "", fmt.Errorf("determining Dang version: %w", err)
	}
	ctx = bindContextVersion(ctx, filepath.Dir(filePath))

	parsed, err := ParseFileWithRecovery(filePath, GlobalStore("filePath", filePath), WithVersion(version))
	if err != nil {
		return ctx, nil, nil, "", err
	}

	node := parsed.(*FileBlock)

	// Inject auto-imports for any import configs in context
	node.Forms = InjectAutoImports(ctx, node.Forms)

	if debug {
		_, _ = pretty.Println(node)
	}

	typeScope := NewPreludeTypeScope("")

	// Tag this program as its own module so `let` members declared in it are
	// private to it (and prelude `let` members stay invisible here). See
	// moduleScope.
	ctx = withModuleScope(ctx, &moduleScope{label: "file:" + filePath})
	// The interpreter runs the program: it may not reach JS-only code.
	ctx = withHostFiles(withJSOnlyCheck(ctx, false))

	inferred, err := Infer(ctx, typeScope, node, true)
	if err := inferFailure(ctx, err); err != nil {
		// An InferError becomes a SourceError with full context
		return ctx, nil, nil, "", err
	}

	slog.Debug("type inference completed", "type", inferred)
	return ctx, node, typeScope, source, nil
}

func translateBoundaryEvalError(err error, evalCtx *EvalContext) (error, bool) {
	// If it's already a SourceError, don't wrap it again.
	var sourceErr *SourceError
	if errors.As(err, &sourceErr) {
		return err, true
	}

	sourceFor := func(loc *SourceLocation) string {
		if evalCtx == nil {
			return ""
		}
		return evalCtx.sourceFor(loc)
	}

	var returned *ReturnException
	if errors.As(err, &returned) {
		return NewSourceError(
			errors.New(returned.Error()),
			returned.Location,
			sourceFor(returned.Location),
		), true
	}

	var broken *BreakException
	if errors.As(err, &broken) {
		return NewSourceError(
			errors.New(broken.Error()),
			broken.Location,
			sourceFor(broken.Location),
		), true
	}

	var continued *ContinueException
	if errors.As(err, &continued) {
		return NewSourceError(
			errors.New(continued.Error()),
			continued.Location,
			sourceFor(continued.Location),
		), true
	}

	// Surface uncaught raise errors with the full report: raise site,
	// public data fields, cause chain, and concurrent sibling failures.
	var raised *RaisedError
	if errors.As(err, &raised) {
		report := &uncaughtErrorReport{Raised: raised, Source: sourceFor(raised.Location)}
		var parallel *parallelFailure
		if errors.As(err, &parallel) {
			report.Also = parallel.Also
		}
		return report, true
	}

	return nil, false
}

// ensureServiceRegistry adds a ServiceRegistry to the context if one isn't
// already present. Returns the new context and the registry (nil if one was
// already present, meaning the caller shouldn't defer StopAll).
func ensureServiceRegistry(ctx context.Context) (context.Context, *ServiceRegistry) {
	if servicesFromContext(ctx) != nil {
		return ctx, nil // already have one, caller is not responsible
	}
	services := &ServiceRegistry{}
	return ContextWithServices(ctx, services), services
}

// ensureProjectImports discovers dang.toml and merges its import configs
// into the context, without overriding any configs already set (e.g. by
// the Dagger SDK entrypoint).
func ensureProjectImports(ctx context.Context, dir string) (context.Context, error) {
	// Skip if project config or import configs are already loaded
	if _, cfg := projectConfigFromContext(ctx); cfg != nil {
		return ctx, nil
	}
	if len(ImportConfigsFromContext(ctx)) > 0 {
		return ctx, nil
	}

	configPath, config, err := FindProjectConfig(dir)
	if err != nil {
		return ctx, fmt.Errorf("finding dang.toml: %w", err)
	}
	if config == nil {
		return ctx, nil
	}

	configDir := filepath.Dir(configPath)
	ctx = ContextWithProjectConfig(ctx, configPath, config)

	resolved, err := ResolveImportConfigs(ctx, config, configDir)
	if err != nil {
		return ctx, err
	}

	// Resolve a Dagger import dang.toml declares, making it auto-imported and
	// module-aware. Don't auto-detect one from a Dagger module config, as the
	// REPL and LSP do: a script runs without a dang.toml, so whether it talks
	// to Dagger must not depend on whether one exists (e.g. after `dang init`
	// writes one just to declare the Dang version).
	if slices.ContainsFunc(resolved, func(ic ImportConfig) bool { return ic.Dagger }) {
		resolved = ResolveDaggerImport(ctx, resolved, dir)
	}

	// Merge: project configs go first, then any existing context configs
	// (existing configs take priority by name in loadImportConfig)
	existing := ImportConfigsFromContext(ctx)

	// Deduplicate: existing configs override project configs
	existingNames := make(map[string]bool)
	for _, c := range existing {
		existingNames[c.Name] = true
	}
	var merged []ImportConfig
	for _, c := range resolved {
		if !existingNames[c.Name] {
			merged = append(merged, c)
		}
	}
	merged = append(merged, existing...)

	if len(merged) > 0 {
		ctx = ContextWithImportConfigs(ctx, merged...)
	}
	return ctx, nil
}

// InjectAutoImports prepends synthetic ImportDecl nodes for any import configs
// in the context that aren't already explicitly imported by the user's code.
func InjectAutoImports(ctx context.Context, forms []Node) []Node {
	configs := ImportConfigsFromContext(ctx)
	if len(configs) == 0 {
		return forms
	}

	// Collect names that are already imported
	imported := make(map[string]bool)
	for _, form := range forms {
		if imp, ok := form.(*ImportDecl); ok && imp.Name != nil {
			imported[imp.Name.Name] = true
		}
	}

	// Prepend synthetic imports for any auto-import configs not already present
	var injected []Node
	for _, config := range configs {
		if config.AutoImport && !imported[config.Name] {
			injected = append(injected, &ImportDecl{
				Name: &Symbol{Name: config.Name},
			})
		}
	}

	if len(injected) == 0 {
		return forms
	}

	return append(injected, forms...)
}

// parseDirBlocks parses every .dang file in dirPath into a *FileBlock and
// returns them in deterministic order. Files keep their own forms so that
// downstream callers can apply file-scoped policy (e.g. file-local imports).
func parseDirBlocks(ctx context.Context, dirPath string) (context.Context, []*FileBlock, error) {
	ctx, err := ensureProjectImports(ctx, dirPath)
	if err != nil {
		return ctx, nil, fmt.Errorf("loading project config: %w", err)
	}
	// The module's target, unless it is being parsed for a build, whose
	// root module pinned its own.
	ctx = pinTarget(ctx, dirPath)

	dangFiles, err := filepath.Glob(filepath.Join(dirPath, "*.dang"))
	if err != nil {
		return ctx, nil, fmt.Errorf("failed to find .dang files in directory %s: %w", dirPath, err)
	}

	if len(dangFiles) == 0 {
		return ctx, nil, nil
	}

	sort.Strings(dangFiles)

	// The version depends only on where the source lives, not on the project
	// or import configs already attached to ctx (e.g. by an embedder).
	version, err := VersionForDir(ctx, dirPath)
	if err != nil {
		return ctx, nil, fmt.Errorf("determining Dang version: %w", err)
	}
	ctx = bindContextVersion(ctx, dirPath)

	blocks := make([]*FileBlock, 0, len(dangFiles))
	for _, filePath := range dangFiles {
		parsed, err := parseFileWithSyntaxCache(ctx, filePath, version)
		if err != nil {
			return ctx, nil, fmt.Errorf("failed to parse file %s: %w", filePath, err)
		}
		block, ok := parsed.(*FileBlock)
		if !ok {
			return ctx, nil, fmt.Errorf("parsed result for %s is not a FileBlock", filePath)
		}
		blocks = append(blocks, block)
	}

	return ctx, blocks, nil
}

// ParseSourceFile parses the .dang file at filename as RunDir and DeclareDir parse
// it: at the Dang version of its directory, and through the context's syntax
// cache (WithSyntaxCache) when there is one. With a cache, an unchanged file
// is copied from it rather than parsed again, and a file parsed here is
// reused by the next RunDir or DeclareDir of the same source. Each call gets
// its own syntax nodes. It loads no imports and checks no types.
func ParseSourceFile(ctx context.Context, filename string) (*FileBlock, error) {
	version, err := VersionForDir(ctx, filepath.Dir(filename))
	if err != nil {
		return nil, fmt.Errorf("determining Dang version: %w", err)
	}
	parsed, err := parseFileWithSyntaxCache(ctx, filename, version)
	if err != nil {
		return nil, err
	}
	block, ok := parsed.(*FileBlock)
	if !ok {
		return nil, fmt.Errorf("parsed result for %s is not a FileBlock", filename)
	}
	return block, nil
}

// DeclareDir declares all .dang files in a directory as a single module and
// returns an evaluation environment containing only declared API-shape values.
// It resolves imports and signatures, but it does not infer or evaluate
// function bodies, computed variables, or non-declaration expressions. Each
// file's imports are file-local: a sibling file's `import X` does not make X
// visible here.
func DeclareDir(ctx context.Context, dirPath string, isDebug bool) (ValueScope, error) {
	// Ensure service registry exists for cleanup.
	ctx, services := ensureServiceRegistry(ctx)
	if services != nil {
		defer services.StopAll()
	}

	ctx, blocks, err := parseDirBlocks(ctx, dirPath)
	if err != nil {
		return nil, err
	}
	if len(blocks) == 0 {
		return newDirectoryValueScope(NewPreludeTypeScope("")), nil
	}

	if isDebug {
		var totalForms int
		for _, b := range blocks {
			totalForms += len(b.Forms)
		}
		fmt.Printf("Declaring directory: %s\n", dirPath)
		fmt.Printf("Found %d .dang files with %d total forms\n", len(blocks), totalForms)
	}

	typeScope := NewPreludeTypeScope("")
	fresh := hm.NewSimpleFresher()
	if err := declareDirectoryFiles(ctx, blocks, typeScope, fresh); err != nil {
		return nil, ConvertInferError(err)
	}

	// Like evaluateDirectory: each file's imports go in a frame of its own,
	// after the builtin imports, composed under the shared module scope, and
	// the file's declarations are evaluated (closing over) that composite.
	valueScope := newDirectoryValueScope(typeScope)
	fileScopes := make([]ValueScope, len(blocks))
	for i, block := range blocks {
		imports, rest := partitionImports(block.Forms)
		importsScope := valueScope.Derive(true)
		installBuiltinImportValues(importsScope)
		for _, imp := range imports {
			if _, err := EvalNode(ctx, importsScope, imp); err != nil {
				return nil, err
			}
		}
		fileScopes[i] = CreateOverlayValueScope(valueScope, importsScope)
		recordDeclarationScopes(valueScope, rest, fileScopes[i])
	}
	// An extension may be of a type in an earlier file.
	for i, block := range blocks {
		for _, form := range block.Forms {
			if _, ok := form.(*ExtendDecl); ok {
				if _, err := EvalNode(ctx, fileScopes[i], form); err != nil {
					return nil, err
				}
			}
		}
	}
	for i, block := range blocks {
		_, rest := partitionImports(block.Forms)
		rest = slices.DeleteFunc(rest, func(form Node) bool { return classifyForm(form) == phaseExtension })
		if _, err := EvaluateDeclaredFormsWithPhases(ctx, rest, fileScopes[i]); err != nil {
			return nil, err
		}
	}

	return valueScope, nil
}

// declareDirectoryFiles runs only the declaration phases across files (no body
// inference). It is the DeclareDir counterpart to InferDirectoryFiles. Mutates
// block.Forms to prepend auto-imports so later evaluation reuses the same
// *ImportDecl nodes inferred here.
func declareDirectoryFiles(ctx context.Context, files []*FileBlock, dirScope TypeScope, fresh hm.Fresher) error {
	overall := &InferenceErrors{}
	ctx = withImportCaches(pinTarget(ctx, ""))
	scopes := prepareFileScopes(ctx, files, dirScope, fresh, overall)
	runDirectoryPhases(ctx, scopes, fresh, overall, declarationPhases)

	if overall.HasErrors() {
		return overall
	}
	return nil
}

// RunDir evaluates all .dang files in a directory as a single module. Each
// file's imports are file-local during type inference: a sibling file's
// `import X` does not make X visible here.
func RunDir(ctx context.Context, dirPath string, isDebug bool) (ValueScope, error) {
	// Ensure service registry exists for cleanup
	ctx, services := ensureServiceRegistry(ctx)
	if services != nil {
		defer services.StopAll()
	}

	ctx, blocks, typeScope, err := checkDir(ctx, dirPath, isDebug)
	if err != nil {
		return nil, err
	}

	valueScope := newDirectoryValueScope(typeScope)

	if isDebug {
		fmt.Println("Running phased evaluation...")
	}

	evalCtx := NewEvalContext(dirPath, "")
	ctx = WithEvalContext(ctx, evalCtx)
	ctx = withHostBindings(ctx, (&CheckedModule{files: blocks}).bindings())

	// Per-file evaluation matches type inference: each file's imports populate
	// a fresh per-file env, composed with the shared valueScope so cross-file
	// declarations stay visible to siblings while imported names don't leak.
	if err := evaluateDirectoryFiles(ctx, blocks, valueScope); err != nil {
		if translated, ok := translateBoundaryEvalError(err, evalCtx); ok {
			return nil, translated
		}
		return nil, err
	}

	slog.Debug("directory evaluation completed", "dir", dirPath)

	return valueScope, nil
}

// CheckDir type-checks the .dang files of dirPath as one module, as RunDir
// does before it runs them, and runs nothing: `dang check <dir>`. Its
// imports are loaded to check against (a schema import may introspect its
// service), but no imported module's code runs.
func CheckDir(ctx context.Context, dirPath string) error {
	ctx, services := ensureServiceRegistry(ctx)
	if services != nil {
		defer services.StopAll()
	}
	_, _, _, err := checkDir(ctx, dirPath, false)
	return err
}

// checkDir parses and type-checks the module in dirPath for RunDir and
// CheckDir, returning the context to evaluate it under, its files' syntax
// and its type scope.
func checkDir(ctx context.Context, dirPath string, isDebug bool) (context.Context, []*FileBlock, *OverlayTypeScope, error) {
	ctx, blocks, err := parseDirBlocks(ctx, dirPath)
	if err != nil {
		return ctx, nil, nil, err
	}
	if len(blocks) == 0 {
		return ctx, nil, nil, fmt.Errorf("no .dang files found in directory: %s", dirPath)
	}

	if isDebug {
		var totalForms int
		for _, b := range blocks {
			totalForms += len(b.Forms)
		}
		fmt.Printf("Evaluating directory: %s\n", dirPath)
		fmt.Printf("Found %d .dang files with %d total forms\n", len(blocks), totalForms)
	}

	typeScope := NewPreludeTypeScope("")
	fresh := hm.NewSimpleFresher()

	// All files in the directory share one module identity, so a `let` member
	// declared in any file is reachable from its siblings but not from another
	// module (or from user code touching a prelude type). See moduleScope.
	ctx = withModuleScope(ctx, &moduleScope{label: "dir:" + dirPath})
	// The interpreter runs the module: it may not reach JS-only code.
	ctx = withHostFiles(withJSOnlyCheck(ctx, false))

	if isDebug {
		fmt.Println("Running phased inference...")
	}

	if err := inferFailure(ctx, InferDirectoryFiles(ctx, blocks, typeScope, fresh)); err != nil {
		return ctx, nil, nil, err
	}

	slog.Debug("directory type inference completed", "dir", dirPath)
	return ctx, blocks, typeScope, nil
}

// DeclarationScope returns the scope the top-level declaration name of a
// directory module was evaluated in, given the module's scope as RunDir,
// DeclareDir, LoadDir (Module.ValueEnv) or PreparedDirectory.Evaluate
// returns it: the module's scope with the imports of the file declaring
// name. A module's imports are file-local, so this is the scope to evaluate
// a declaration's directive arguments in when they may name an import. For
// any other name or scope, it returns scope itself.
func DeclarationScope(scope ValueScope, name string) ValueScope {
	if module, ok := scope.(*Object); ok {
		module.mu.Lock()
		file, found := module.declScopes[name]
		module.mu.Unlock()
		if found {
			return file
		}
	}
	return scope
}

// recordDeclarationScopes records, on a directory module's frame, the file
// scope each of the file's forms is declared in (see DeclarationScope).
func recordDeclarationScopes(module ValueScope, forms []Node, file ValueScope) {
	frame, ok := module.(*Object)
	if !ok {
		return
	}
	frame.mu.Lock()
	defer frame.mu.Unlock()
	for _, form := range forms {
		// Directives have a namespace of their own, so a directive mustn't
		// take the entry of a value or type of the same name.
		if _, isDirective := form.(*DirectiveDecl); isDirective {
			continue
		}
		for _, name := range form.DeclaredSymbols() {
			setIn(&frame.declScopes, name, file)
		}
	}
}

// evaluateDirectoryFiles evaluates each file's forms with file-local imports
// composed over the shared valueScope, mirroring InferDirectoryFiles' per-file
// scoping. Declaration phases run in lockstep across files, and every file's
// variables are bound lazily before any runs, so cross-file references resolve
// regardless of file order. Then the top-level code runs file by file, in the
// order the files are loaded (by name), each in source order (see
// evaluateTopLevelForms).
//
// Imports are file-scoped regardless of file count: even a single-file directory
// installs its imports into a per-file env rather than the returned valueScope,
// so `import` consistently means "this file imports X" and imported symbols never
// leak into the module scope. A declaration with a closure captures its file's
// composite scope (e.g. ConstructorFunction.Closure), so its directive
// arguments and method bodies that reference imported symbols continue to
// resolve. One without (an interface) has its directive arguments evaluated in
// DeclarationScope(valueScope, name), which each file's declarations are
// recorded for.
func evaluateDirectoryFiles(ctx context.Context, blocks []*FileBlock, valueScope ValueScope) error {
	return evaluateDirectory(ctx, blocks, valueScope, true)
}

// evaluateDirectory is evaluateDirectoryFiles, or with eager unset, its
// declaring half: the directory's top-level variables are bound as lazy
// initializers, run on first read rather than all up front, and top-level
// statements don't run at all (see LoadDir).
func evaluateDirectory(ctx context.Context, blocks []*FileBlock, valueScope ValueScope, eager bool) error {
	if checkedApp(blocks) {
		ctx = appExecution(ctx)
	}
	type fileEvalScope struct {
		forms      []Node
		classified ClassifiedForms
		scope      ValueScope
	}

	fileScopes := make([]fileEvalScope, 0, len(blocks))
	for _, block := range blocks {
		imports, rest := partitionImports(block.Forms)

		// Install imports into a fresh per-file env. Using Derive (rather than
		// a sibling Object) keeps the prelude reachable for any lookups
		// the imports phase performs during installation. The builtin
		// imports come first, so an explicit import replaces one of the same
		// name (see builtin_imports.go); valueScope, from
		// newDirectoryValueScope, has none of its own.
		importsScope := valueScope.Derive(true)
		installBuiltinImportValues(importsScope)
		for _, imp := range imports {
			if _, err := EvalNode(ctx, importsScope, imp); err != nil {
				return err
			}
		}

		composite := CreateOverlayValueScope(valueScope, importsScope)
		recordDeclarationScopes(valueScope, rest, composite)
		fileScopes = append(fileScopes, fileEvalScope{
			forms:      rest,
			classified: classifyForms(rest),
			scope:      composite,
		})
	}

	// Phase order matches evaluateTopLevelForms (minus imports, which we
	// already ran per file above): directives, constants, types, functions,
	// variables (as lazy fields), then each file's variables and
	// non-declarations in source order.
	for _, fs := range fileScopes {
		for _, form := range fs.classified.Directives {
			if _, err := EvalNode(ctx, fs.scope, form); err != nil {
				return fmt.Errorf("directive evaluation failed: %w", err)
			}
		}
	}
	for _, fs := range fileScopes {
		for _, form := range fs.classified.Constants {
			if _, err := EvalNode(ctx, fs.scope, form); err != nil {
				return fmt.Errorf("constant evaluation failed: %w", err)
			}
		}
	}
	for _, fs := range fileScopes {
		for _, form := range fs.classified.Extensions {
			if _, err := EvalNode(ctx, fs.scope, form); err != nil {
				return fmt.Errorf("extension evaluation failed: %w", err)
			}
		}
	}
	for _, fs := range fileScopes {
		for _, form := range fs.classified.Types {
			if _, err := EvalNode(ctx, fs.scope, form); err != nil {
				return fmt.Errorf("type evaluation failed: %w", err)
			}
		}
	}
	for _, fs := range fileScopes {
		for _, form := range fs.classified.Functions {
			if _, err := EvalNode(ctx, fs.scope, form); err != nil {
				return fmt.Errorf("function evaluation failed: %w", err)
			}
		}
	}
	// Variables phase across files: install all lazy fields first, then force.
	// Without the split, file order would dictate eval order — a consumer file
	// would force its body before a producer's `pub make = ...` had even been
	// bound, so cross-file `make` lookups would fail.
	handlers, webApp := currentFrame(ctx).handlers, currentFrame(ctx).webApp
	for _, fs := range fileScopes {
		scope := fs.scope
		for _, form := range fs.classified.Variables {
			field, ok := form.(*FieldDecl)
			if !ok {
				continue
			}
			scope.BindLazy(field.Name.Name, func(ctx context.Context) (Value, error) {
				// ValueEnv.Lookup can force this with no session. Keep the
				// restriction, but take cancellation and IO from the reader.
				if webApp {
					ctx = appExecution(ctx)
				}
				return EvalNode(withHandlers(ctx, handlers), scope, field.Value)
			}, field.Visibility)
		}
	}
	if !eager {
		return nil
	}
	// Run the top-level code of each file, in the order the files were loaded
	// (by name), in source order: each variable is forced where it is
	// written, unless a read above it, in this file or an earlier one, forced
	// it already, and each statement runs where it is written.
	for _, fs := range fileScopes {
		if _, err := runInSourceOrder(ctx, fs.forms, fs.scope); err != nil {
			return err
		}
	}
	return nil
}

// EvalNode evaluates any AST node (legacy interface)
func EvalNode(ctx context.Context, scope ValueScope, node Node) (Value, error) {
	ctx, frame := ensureFrame(ctx)
	return evalNode(ctx, scope, node, frame.evalCtx)
}

// EvalNodeWithContext evaluates any AST node with enhanced error reporting
func EvalNodeWithContext(ctx context.Context, scope ValueScope, node Node, evalCtx *EvalContext) (Value, error) {
	// Store the eval context in the Go context for evaluators to access
	if evalCtx != nil {
		ctx = WithEvalContext(ctx, evalCtx)
	} else {
		ctx, _ = ensureFrame(ctx)
	}
	return evalNode(ctx, scope, node, evalCtx)
}

// evalNode evaluates node under ctx's frame, reporting errors against evalCtx.
// It never changes the frame itself: evaluating a node costs no context layer.
func evalNode(ctx context.Context, scope ValueScope, node Node, evalCtx *EvalContext) (Value, error) {
	if evaluator, ok := node.(Evaluator); ok {
		val, err := evaluator.Eval(ctx, scope)
		if err != nil {
			// Let control-flow sentinel errors propagate unwrapped so their
			// nearest runtime boundary can intercept them cleanly.
			var raised *RaisedError
			if errors.As(err, &raised) || isControlFlowException(err) {
				return nil, err
			}
			if evalCtx != nil {
				return nil, evalCtx.CreateSourceError(err, node)
			} else {
				return nil, err
			}
		}
		if val == nil {
			return nil, fmt.Errorf("Evaluator(%T) returned nil", node)
		}
		return val, nil
	}

	// Fallback for nodes that don't implement Evaluator directly
	switch n := node.(type) {
	case *String:
		return StringValue{Val: n.Value}, nil
	case *Int:
		return IntValue{Val: int(n.Value)}, nil
	case *Boolean:
		return BoolValue{Val: n.Value}, nil
	case *Null:
		return NullValue{}, nil
	default:
		err := fmt.Errorf("evaluation not implemented for node type %T", node)
		if evalCtx != nil {
			return nil, evalCtx.CreateSourceError(err, node)
		}
		return nil, err
	}
}
