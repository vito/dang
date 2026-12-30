package dang

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"slices"

	"github.com/vito/dang/v2/pkg/hm"
	"github.com/vito/dang/v2/pkg/introspection"
)

type Node interface {
	hm.Expression
	hm.Inferer
	GetSourceLocation() *SourceLocation

	// DeclaredSymbols returns the symbols that this node declares (introduces to scope)
	DeclaredSymbols() []string

	// ReferencedSymbols returns the symbols that this node references (depends on)
	ReferencedSymbols() []string

	// SetInferredType stores the inferred type for this node
	SetInferredType(hm.Type)

	// GetInferredType retrieves the inferred type for this node
	GetInferredType() hm.Type

	// Walk recursively visits this node and all its children, calling fn for each node.
	// The callback returns true to continue walking into children, false to skip children.
	Walk(fn func(Node) bool)
}

// InferredTypeHolder is embedded in AST nodes to store inferred types
type InferredTypeHolder struct {
	inferredType hm.Type
}

func (h *InferredTypeHolder) SetInferredType(t hm.Type) {
	h.inferredType = t
}

func (h *InferredTypeHolder) GetInferredType() hm.Type {
	return h.inferredType
}

type Keyed[X any] struct {
	Key        string
	Value      X
	Positional bool // true if this argument was passed positionally
}

type Visibility int

const (
	PrivateVisibility Visibility = iota
	PublicVisibility
)

// autoCallFnType returns the type that should be used for zero-arity function auto-calling
func autoCallFnType(t hm.Type) (hm.Type, bool, error) {
	// A bare reference to a possibly-null zero-arity function calls it when
	// it isn't null (isAutoCallableFn), so it reads as its possibly-null
	// result.
	if nfn, ok := t.(hm.NullableFunctionType); ok {
		ret, called, err := autoCallFnType(nfn.Fn)
		if err != nil || !called {
			return t, false, err
		}
		return Nullable(ret), true, nil
	}
	// Check if this is a zero-arity function and return its return type.
	// A bare reference auto-calls, so a bare reference to a function
	// requiring a block (one without a default block) is the same error as
	// calling it without a block. References without calling are spelled
	// `&name`.
	if ft, ok := t.(*hm.FunctionType); ok {
		if ft.RequiresBlock() {
			return t, false, fmt.Errorf("function requires a block argument")
		}
		if _, ok := ft.Arg().(*RecordType); ok {
			if !canAutoCallFunctionType(ft) {
				return t, false, nil
			}

			// All arguments are optional, return the return type
			return ft.Ret(false), true, nil
		}
	}
	// An abstract type may hold a callable at runtime, but inference did not
	// call it: a generic identity function must return its argument unchanged.
	return t, false, nil
}

// requiredCallArgument is shared by explicit-call validation, auto-calling and
// interface conformance. A parameter with a default is optional even if
// inference specializes its type to non-null, and one declared as a bare type
// variable without a default is required even if inference specializes it to a
// nullable type (see RecordType.Required).
func requiredCallArgument(args *RecordType, field Keyed[*hm.Scheme]) bool {
	if args.Defaulted[field.Key] {
		return false
	}
	if args.Required[field.Key] || needsArgument(args, field) {
		return true
	}
	// A type still unknown may turn out to be one null doesn't fit.
	t, mono := field.Value.Type()
	_, isVar := hm.ResolveWeak(t).(hm.TypeVariable)
	return mono && isVar
}

// needsArgument reports whether a function can't run with field left out: it
// has no default, and null doesn't fit its type.
func needsArgument(args *RecordType, field Keyed[*hm.Scheme]) bool {
	if args.Defaulted[field.Key] {
		return false
	}
	t, mono := field.Value.Type()
	_, nonNull := t.(hm.NonNullType)
	// A named block parameter's function type is non-null as is.
	_, isFn := t.(*hm.FunctionType)
	return mono && (nonNull || (isFn && args.Blocks[field.Key]))
}

// canAutoCallFunctionType reports whether the signature accepts an empty call,
// so that a bare reference to a function of that type is one. Nullable
// parameters without defaults are optional, just like defaulted ones; a block
// parameter is required unless it has a default block. Function and
// constructor signatures both encode defaults in their argument record.
func canAutoCallFunctionType(ft *hm.FunctionType) bool {
	return acceptsEmptyCall(ft, requiredCallArgument)
}

// canRunWithoutArguments reports whether a function value of type ft can be
// called with no arguments, which is what matters once the checker has settled
// that a reference is a call. It settles that by the reference's type, not the
// value's: a slot of type `(value: Int): String!` may hold &toString, whose own
// parameter callers must pass, and reading the slot calls it with null.
func canRunWithoutArguments(ft *hm.FunctionType) bool {
	return acceptsEmptyCall(ft, needsArgument)
}

func acceptsEmptyCall(ft *hm.FunctionType, required func(*RecordType, Keyed[*hm.Scheme]) bool) bool {
	if ft == nil || ft.RequiresBlock() {
		return false
	}
	args, ok := ft.Arg().(*RecordType)
	if !ok {
		return false
	}
	for _, field := range args.Fields {
		if required(args, field) {
			return false
		}
	}
	return true
}

// isAutoCallableFn checks if a function value can be auto-called: whether it
// can run without arguments. The checker decides whether a reference is a call
// at all (see Symbol.keepCallable).
func isAutoCallableFn(val Value) bool {
	if callable, ok := val.(Callable); ok {
		return callable.IsAutoCallable()
	}
	return false
}

// hasZeroRequiredArgs checks if a GraphQL field has zero required arguments
func hasZeroRequiredArgs(field *introspection.Field) bool {
	if field == nil {
		return false
	}

	// Check if all arguments are optional (nullable or have defaults)
	for _, arg := range field.Args {
		if arg.TypeRef.Kind == "NON_NULL" && arg.DefaultValue == nil {
			// This argument is required (non-null with no default)
			return false
		}
	}

	// All arguments are optional, so this function can be called with zero args
	return true
}

// autoCallFn calls a zero-arity function with empty arguments
func autoCallFn(ctx context.Context, scope ValueScope, val Value) (Value, error) {
	return callSite{}.autoCallFn(ctx, scope, val)
}

func (site callSite) autoCallFn(ctx context.Context, scope ValueScope, val Value) (Value, error) {
	funCall := FunCall{Fun: createValueNode(val), callSite: site}
	return funCall.Eval(ctx, scope)
}

func inferNodeWithoutAutoCall(ctx context.Context, env hm.Env, fresh hm.Fresher, node Node) (hm.Type, error) {
	switch n := node.(type) {
	case *Symbol:
		prev := n.AutoCall
		n.AutoCall = false
		defer func() { n.AutoCall = prev }()
		return n.Infer(ctx, env, fresh)
	case *Select:
		prev := n.AutoCall
		n.AutoCall = false
		defer func() { n.AutoCall = prev }()
		return n.Infer(ctx, env, fresh)
	case *Index:
		prev := n.AutoCall
		n.AutoCall = false
		defer func() { n.AutoCall = prev }()
		return n.Infer(ctx, env, fresh)
	case *Grouped:
		t, err := inferNodeWithoutAutoCall(ctx, env, fresh, n.Expr)
		if err == nil {
			n.SetInferredType(t)
		}
		return t, err
	default:
		return node.Infer(ctx, env, fresh)
	}
}

// evalNodeWithoutAutoCall evaluates node as a reference (`&expr`): a
// zero-arity function it resolves to is returned, not called. It evaluates a
// copy of the node with AutoCall cleared rather than flipping the flag on the
// shared AST: the same node can be evaluated concurrently (a `{{ }}` task per
// field or list element), and mutating it would race with those readers.
func evalNodeWithoutAutoCall(ctx context.Context, scope ValueScope, node Node) (Value, error) {
	switch n := node.(type) {
	case *Symbol:
		ref := *n
		ref.AutoCall = false
		return EvalNode(ctx, scope, &ref)
	case *Select:
		ref := *n
		ref.AutoCall = false
		return EvalNode(ctx, scope, &ref)
	case *Index:
		ref := *n
		ref.AutoCall = false
		return EvalNode(ctx, scope, &ref)
	case *Grouped:
		return evalNodeWithoutAutoCall(ctx, scope, n.Expr)
	default:
		return EvalNode(ctx, scope, node)
	}
}

// ValueNode is a simple node that evaluates to a given value
type ValueNode struct {
	InferredTypeHolder
	Val Value
	Loc *SourceLocation
}

func (v *ValueNode) DeclaredSymbols() []string {
	return nil // ValueNodes don't declare anything
}

func (v *ValueNode) ReferencedSymbols() []string {
	return nil // ValueNodes don't reference anything
}

func (v *ValueNode) Body() hm.Expression                { return nil }
func (v *ValueNode) GetSourceLocation() *SourceLocation { return v.Loc }
func (v *ValueNode) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	return v.Val.Type(), nil
}
func (v *ValueNode) Eval(ctx context.Context, scope ValueScope) (Value, error) { return v.Val, nil }

func (v *ValueNode) Walk(fn func(Node) bool) {
	fn(v)
}

// createValueNode creates a simple node that evaluates to the given value
func createValueNode(val Value) *ValueNode {
	return &ValueNode{Val: val, Loc: nil}
}

// valuesEqual compares two values for equality.
//
// Objects compare by reference identity, never by structure: two separately
// constructed objects are unequal even if their fields match (just as
// Rabbit("x") != Rabbit("x")). For native objects identity is the *Object
// pointer; for GraphQL objects it's the query chain that produced them (an
// immutable builder allocated fresh per construction and shared across copies
// of a binding). To compare GraphQL objects as the *same server entity*,
// compare an identifying field explicitly, e.g. a.id == b.id.
func valuesEqual(left, right Value) bool {
	var c comparison
	return c.values(left, right)
}

// comparison is one run of valuesEqual, over everything the two values hold.
//
// Values can hold themselves, as a type's statics do when one of them is
// `[self]`. Every way back to a value goes through an object, all else being
// immutable, so it's enough to notice a pair of objects met before. Such a pair
// counts as equal: the first difference anywhere ends the comparison, so if the
// pair has one, the visit that recorded it finds it.
type comparison struct {
	// met are the pairs of objects compared so far, or being compared.
	met map[[2]*Object]struct{}
}

// values is valuesEqual within c.
func (c *comparison) values(left, right Value) bool {
	// Handle null values
	_, leftIsNull := left.(NullValue)
	_, rightIsNull := right.(NullValue)
	if leftIsNull && rightIsNull {
		return true
	}
	if leftIsNull || rightIsNull {
		// Decoded data holding null is null, wherever it came from.
		return isNullDecoded(left) || isNullDecoded(right)
	}

	// Compare by type
	switch l := left.(type) {
	case StringValue:
		if r, ok := right.(StringValue); ok {
			return l.Val == r.Val
		}
		// Allow comparison with ScalarValue
		if r, ok := right.(ScalarValue); ok {
			return l.Val == r.Val
		}
	case EnumValue:
		// Compare enum values - must be same value
		if r, ok := right.(EnumValue); ok {
			// TODO: test that enums with same constructor but different type are not equal
			//
			// more precisely, that should be caught at type checking time, and the
			// bottom can be simplified
			return l.EnumType == r.EnumType && l.Val == r.Val
		}
	case ScalarValue:
		// Compare scalar values - must be same value and same type
		if r, ok := right.(ScalarValue); ok {
			return l.ScalarType == r.ScalarType && l.Encoded == r.Encoded && l.Val == r.Val
		}
		// Allow comparison with StringValue
		if r, ok := right.(StringValue); ok {
			return l.Val == r.Val
		}
	case IntValue:
		switch r := right.(type) {
		case IntValue:
			return l.Val == r.Val
		case FloatValue:
			return float64(l.Val) == r.Val
		}
	case FloatValue:
		switch r := right.(type) {
		case IntValue:
			return l.Val == float64(r.Val)
		case FloatValue:
			return l.Val == r.Val
		}
	case BoolValue:
		if r, ok := right.(BoolValue); ok {
			return l.Val == r.Val
		}
	case ListValue:
		if r, ok := right.(ListValue); ok {
			if len(l.Elements) != len(r.Elements) {
				return false
			}
			for i := range l.Elements {
				if !c.values(l.Elements[i], r.Elements[i]) {
					return false
				}
			}
			return true
		}
	case MapValue:
		if r, ok := right.(MapValue); ok {
			if len(l.Entries) != len(r.Entries) {
				return false
			}
			for k, lv := range l.Entries {
				rv, ok := r.Entries[k]
				if !ok || !c.values(lv, rv) {
					return false
				}
			}
			return true
		}
	case *Object:
		// Value semantics for anonymous records, nominal identity for named
		// types. See comparison.objects and issue #150.
		if r, ok := right.(*Object); ok {
			return c.objects(l, r)
		}
	case GraphQLValue:
		// Reference equality: a GraphQL object's identity is its query chain,
		// so the same handle compares equal to itself but two independent
		// constructions don't.
		if r, ok := right.(GraphQLValue); ok {
			return l.QueryChain == r.QueryChain
		}
	case DeferredValue:
		// Decoded data compares as data: key order and number spelling
		// don't matter, nor which format decoded it.
		if r, ok := right.(DeferredValue); ok {
			return decodedEqual(l, r)
		}
	}

	// Different types or unsupported comparison
	return false
}

// objects compares two *Object values: structural value semantics for
// anonymous records ({{…}} literals and .{{…}} selections), nominal identity
// for named types. See issue #150.
//
// A "type/shape gate" decides whether two objects are even comparable: both
// anonymous requires the same field names, and the values decide, as they
// do for scalars (`1 == 1.0`; see sameFieldNames); either named
// requires the *Types to be the same pointer (a Rabbit is only ever
// comparable to that same Rabbit type — not to another type, not across
// namespaces, not to an anonymous record of the same shape). Pointer equality
// is written out explicitly rather than delegated to Type.Eq, which keys off
// the receiver's name and would make the result order-dependent — == must be
// commutative.
//
// If the gate passes, the stored data fields are compared structurally.
// Methods and computed `{ }` members are excluded: they carry function types in
// the module and are behavior, not state (re-evaluated on each read, never
// written back). Fields are resolved across the copy-on-write Parent chain
// without forcing pending initializers, so the comparison stays pure — no ctx,
// no I/O, no error path (the #145 constraint that keeps case/contains/uniq
// usable). Two objects that hold themselves are equal unless some field differs
// (see comparison).
func (c *comparison) objects(l, r *Object) bool {
	if l == r {
		// Same instance: fast path.
		return true
	}
	lt, lok := l.Mod.(*Type)
	rt, rok := r.Mod.(*Type)
	if !lok || !rok {
		// Non-*Type module: nothing structural to compare; instance identity
		// (ruled out above) is the only equality.
		return false
	}
	if lt.Named != "" || rt.Named != "" {
		// Either side named: nominal identity via pointer-equal *Types.
		if lt != rt {
			return false
		}
	} else if !sameFieldNames(lt, rt) {
		// Both anonymous: the same fields, whose values decide (see
		// sameFieldNames).
		return false
	}
	pair := [2]*Object{l, r}
	if _, met := c.met[pair]; met {
		return true
	}
	if c.met == nil {
		c.met = map[[2]*Object]struct{}{}
	}
	c.met[pair] = struct{}{}
	// Shapes match (so both modules declare the same fields). Compare each
	// declared data field's stored value.
	for name, scheme := range lt.Bindings(PrivateVisibility) {
		if t, _ := scheme.Type(); isMethodType(t) {
			continue
		}
		if rs, ok := rt.LocalSchemeOf(name); ok && rs != nil {
			// Either side's say: a record built in a generic body may
			// record a function field as its `a`.
			if t, _ := rs.Type(); isMethodType(t) {
				continue
			}
		}
		lv, lfound := l.lookupValue(name)
		rv, rfound := r.lookupValue(name)
		if lfound != rfound {
			return false
		}
		if lfound && !c.values(lv, rv) {
			return false
		}
	}
	return true
}

// isMethodType reports whether a module member's declared type is a function
// type — a method or computed `{ }` member, or a field holding a function, or
// one that may be null — unwrapping a non-null wrapper.
func isMethodType(t hm.Type) bool {
	return fnTypeOf(t) != nil
}

// OverlayValueScope overlays a primary evaluation scope on a lexical one.
// Reads check primary first, then fall through to lexical; writes
// (Bind/BindLazy/Update) and self all go to primary. It backs every situation
// where one value scope shadows another: an object body / method / constructor
// instance (primary = the object/self, lexical = the closure), and a file's
// scope (primary = the directory env so sibling declarations stay visible,
// lexical = the file's own imports).
type OverlayValueScope struct {
	primary ValueScope // First lookup + target for all writes
	lexical ValueScope // Fallback lookup (closure / file imports)
}

func (c OverlayValueScope) Lookup(ctx context.Context, name string) (Value, bool, error) {
	// First check the primary environment (receiver/parameters)
	// This allows parameters and receiver fields to shadow lexical scope
	if val, found, err := c.primary.Lookup(ctx, name); err != nil {
		return nil, found, err
	} else if found {
		return val, true, nil
	}
	// Then check the lexical environment for fallback
	return c.lexical.Lookup(ctx, name)
}

func (c OverlayValueScope) Has(name string) bool {
	return c.primary.Has(name) || c.lexical.Has(name)
}

func (c OverlayValueScope) BindLazy(name string, init func(ctx context.Context) (Value, error), visibility Visibility) {
	c.primary.BindLazy(name, init, visibility)
}

func (c OverlayValueScope) LookupLocal(name string) (Value, bool) {
	// Only consult primary: when lexical holds file-scoped imports, they must
	// not be treated as already-defined "local" bindings by FieldDecl.Eval —
	// that would silently swallow declarations sharing a name with an import.
	return c.primary.LookupLocal(name)
}

func (c OverlayValueScope) Bindings(vis Visibility) []Keyed[Value] {
	var bs []Keyed[Value]
	seen := map[string]bool{}
	for _, kv := range c.primary.Bindings(vis) {
		bs = append(bs, kv)
		seen[kv.Key] = true
	}
	for _, kv := range c.lexical.Bindings(vis) {
		if seen[kv.Key] {
			continue
		}
		bs = append(bs, kv)
	}
	return bs
}

// MarshalJSON serializes the primary scope, including private fields so that
// state can be retained.
func (m OverlayValueScope) MarshalJSON() ([]byte, error) {
	return json.Marshal(m.primary)
}

var _ ValueScope = OverlayValueScope{}

func (c OverlayValueScope) String() string {
	return fmt.Sprintf("OverlayValueScope{primary: %v, lexical: %v}", c.primary, c.lexical)
}

func (c OverlayValueScope) Type() hm.Type {
	return c.primary.Type()
}

func (c OverlayValueScope) Bind(name string, value Value, visibility Visibility) {
	// All new bindings go to the primary environment (copy-on-write semantics)
	c.primary.Bind(name, value, visibility)
}

func (c OverlayValueScope) BindConstructor(t *Type, ctor Callable) {
	c.primary.BindConstructor(t, ctor)
}

func (c OverlayValueScope) LookupConstructor(t *Type) (Callable, bool) {
	if ctor, ok := c.primary.LookupConstructor(t); ok {
		return ctor, true
	}
	return c.lexical.LookupConstructor(t)
}

func (c OverlayValueScope) Update(name string, value Value) {
	// Reassign the binding where reads find it: primary first, then lexical.
	// A name only the lexical scope binds (e.g. a top-level binding written
	// from a method, constructor, nested function, or a block inside one)
	// must be updated there — the same binding a free function's write
	// reaches — not silently re-bound as a new local in primary, where the
	// write would vanish when the call returns.
	if !c.primary.Has(name) && c.lexical.Has(name) {
		c.lexical.Update(name, value)
		return
	}
	c.primary.Update(name, value)
}

func (c OverlayValueScope) Visibility(name string) Visibility {
	// Speculative: don't fall back to lexical, we should consider that always private?
	return c.primary.Visibility(name)
}

func (c OverlayValueScope) Derive(sealed bool) ValueScope {
	// Derive the primary environment and keep the same lexical environment
	return OverlayValueScope{
		primary: c.primary.Derive(sealed),
		lexical: c.lexical,
	}
}

// Self returns the dynamic scope from the primary environment, falling back to
// the lexical one when primary has none — e.g. an object literal `{{s: self}}`
// inside a method, whose primary is the fresh record. This mirrors
// OverlayTypeScope.GetDynamicScopeType, which already lets such code infer.
func (c OverlayValueScope) Self() (Value, bool) {
	if v, ok := c.primary.Self(); ok {
		return v, true
	}
	return c.lexical.Self()
}

// MutateSelf sets the dynamic scope in the primary environment
func (c OverlayValueScope) MutateSelf(value Value) {
	c.primary.MutateSelf(value)
}

// EnterSelf creates a fresh dynamic scope cell in the primary environment
func (c OverlayValueScope) EnterSelf(value Value) {
	c.primary.EnterSelf(value)
}

// CreateOverlayValueScope overlays primary on lexical (see OverlayValueScope).
func CreateOverlayValueScope(primary ValueScope, lexical ValueScope) OverlayValueScope {
	return OverlayValueScope{
		primary: primary,
		lexical: lexical,
	}
}

// ConstructorScope is a specialized environment for new() constructor bodies.
// Declarations bind to constructor-local lexical scope, while reassignment can
// still update constructor args or existing instance fields.
//
// The instance under construction is not held here: it is always the current
// `self`, read from the dynamic-scope cell that every derived scope (nested
// blocks, block args, closures) shares. Bare field reads and writes therefore
// see the same generation of the instance as `self.field`, no matter how
// deeply nested, and a bare field write is copy-on-write exactly like
// `self.field = value` (see Update). The instance as it stood when field
// defaults were evaluated is never written in place, so values that captured
// an earlier `self` — an alias (`let s = self`) or the receiver snapshot of a
// method called from new() — never observe the constructor's later writes.
type ConstructorScope struct {
	locals  ValueScope // Constructor-body let bindings
	args    ValueScope // Constructor arguments
	closure ValueScope // Lexical closure (outer scope)

	dynamicScope *DynamicScope // `self`: the current generation of the instance
}

func CreateConstructorScope(instance *Object, args ValueScope, closure ValueScope) *ConstructorScope {
	return &ConstructorScope{
		locals:       NewObject(NewType("_constructor_locals_", ObjectKind)),
		args:         args,
		closure:      closure,
		dynamicScope: newDynamicScope(instance),
	}
}

// declaresField reports whether inst's type declares name, whether or not
// the instance holds a value for it yet.
func declaresField(inst *Object, name string) bool {
	if inst.Mod == nil {
		return false
	}
	_, found := inst.Mod.LocalSchemeOf(name)
	return found
}

// instance returns the current generation of the object under construction.
func (e *ConstructorScope) instance() (*Object, bool) {
	self, ok := e.Self()
	if !ok {
		return nil, false
	}
	inst, ok := self.(*Object)
	return inst, ok
}

func (e *ConstructorScope) Lookup(ctx context.Context, name string) (Value, bool, error) {
	// Constructor-body locals shadow args, fields, and outer scope.
	if val, found, err := e.locals.Lookup(ctx, name); err != nil {
		return nil, found, err
	} else if found {
		return val, true, nil
	}
	// Constructor args shadow fields and outer scope.
	if val, found, err := e.args.Lookup(ctx, name); err != nil {
		return nil, found, err
	} else if found {
		return val, true, nil
	}
	// Then instance fields
	if inst, ok := e.instance(); ok {
		if val, found, err := inst.Lookup(ctx, name); err != nil {
			return nil, found, err
		} else if found {
			return val, true, nil
		}
	}
	// Then lexical closure
	return e.closure.Lookup(ctx, name)
}

func (e *ConstructorScope) Has(name string) bool {
	if e.locals.Has(name) || e.args.Has(name) {
		return true
	}
	if inst, ok := e.instance(); ok && (inst.Has(name) || declaresField(inst, name)) {
		return true
	}
	return e.closure.Has(name)
}

func (e *ConstructorScope) BindLazy(name string, init func(ctx context.Context) (Value, error), visibility Visibility) {
	e.locals.BindLazy(name, init, visibility)
}

func (e *ConstructorScope) LookupLocal(name string) (Value, bool) {
	return e.locals.LookupLocal(name)
}

func (e *ConstructorScope) Bindings(vis Visibility) []Keyed[Value] {
	var bs []Keyed[Value]
	seen := map[string]bool{}
	for _, kv := range e.locals.Bindings(vis) {
		bs = append(bs, kv)
		seen[kv.Key] = true
	}
	for _, kv := range e.args.Bindings(vis) {
		if !seen[kv.Key] {
			bs = append(bs, kv)
			seen[kv.Key] = true
		}
	}
	if inst, ok := e.instance(); ok {
		for _, kv := range inst.Bindings(vis) {
			if !seen[kv.Key] {
				bs = append(bs, kv)
				seen[kv.Key] = true
			}
		}
	}
	for _, kv := range e.closure.Bindings(vis) {
		if !seen[kv.Key] {
			bs = append(bs, kv)
		}
	}
	return bs
}

func (e *ConstructorScope) MarshalJSON() ([]byte, error) {
	self, _ := e.Self()
	return json.Marshal(self)
}

func (e *ConstructorScope) Bind(name string, value Value, visibility Visibility) {
	e.locals.Bind(name, value, visibility)
}

func (e *ConstructorScope) BindConstructor(t *Type, c Callable) {
	e.locals.BindConstructor(t, c)
}

// LookupConstructor resolves like Lookup: a type declared in the body of the
// type under construction is bound on the instance.
func (e *ConstructorScope) LookupConstructor(t *Type) (Callable, bool) {
	if c, ok := e.locals.LookupConstructor(t); ok {
		return c, true
	}
	if c, ok := e.args.LookupConstructor(t); ok {
		return c, true
	}
	if inst, ok := e.instance(); ok {
		if c, ok := inst.LookupConstructor(t); ok {
			return c, true
		}
	}
	return e.closure.LookupConstructor(t)
}

func (e *ConstructorScope) Update(name string, value Value) {
	// If the name is constructor-local, reassign there so later reads see it.
	if e.locals.Has(name) {
		e.locals.Update(name, value)
		return
	}
	// If the name is a constructor arg, reassign there so that
	// subsequent reads (which check args first) see the new value.
	if e.args.Has(name) {
		e.args.Update(name, value)
		return
	}
	// Otherwise it is a field write: copy-on-write onto the current `self`,
	// exactly like `self.name = value` (and like a bare field write in a
	// method, see Object.Update). Never write in place — earlier generations
	// of the instance may be aliased (`let s = self`) or shared by the
	// receiver snapshot of a method called from this constructor.
	//
	// Like Object.Update, install the fork only if `self` is still the
	// generation it was built from, so a concurrent write (a block called
	// from several `{{ }}` tasks) is built on rather than dropped.
	for {
		inst, ok := e.instance()
		if !ok {
			return
		}
		// A name the type doesn't declare but the enclosing scope does (a
		// top-level binding) is reassigned there, like from any function
		// body, rather than grafted onto the instance as a new field. Ask
		// the type, not the instance: a required field has no value until
		// new() assigns it, and that first write must still land on self.
		if !inst.Has(name) && !declaresField(inst, name) && e.closure.Has(name) {
			e.closure.Update(name, value)
			return
		}
		if e.dynamicScope.swap(inst, e.dynamicScope.forkWithField(inst, name, value)) {
			return
		}
	}
}

func (e *ConstructorScope) Visibility(name string) Visibility {
	if e.locals.Has(name) {
		return e.locals.Visibility(name)
	}
	if e.args.Has(name) {
		return e.args.Visibility(name)
	}
	if inst, ok := e.instance(); ok {
		return inst.Visibility(name)
	}
	return PrivateVisibility
}

func (e *ConstructorScope) Derive(sealed bool) ValueScope {
	return &ConstructorScope{
		locals:       e.locals.Derive(sealed),
		args:         e.args,
		closure:      e.closure,
		dynamicScope: e.dynamicScope, // share `self`, and with it the instance
	}
}

func (e *ConstructorScope) Self() (Value, bool) {
	if e.dynamicScope != nil {
		if v := e.dynamicScope.get(); v != nil {
			return v, true
		}
	}
	return nil, false
}

func (e *ConstructorScope) MutateSelf(value Value) {
	if e.dynamicScope != nil {
		e.dynamicScope.set(value)
	} else {
		e.dynamicScope = newDynamicScope(value)
	}
}

func (e *ConstructorScope) EnterSelf(value Value) {
	e.dynamicScope = newDynamicScope(value)
}

func (e *ConstructorScope) Type() hm.Type {
	if self, ok := e.Self(); ok {
		return self.Type()
	}
	return e.locals.Type()
}

func (e *ConstructorScope) String() string {
	self, _ := e.Self()
	return fmt.Sprintf("ConstructorScope(%s)", self)
}

// OverlayTypeScope is the inference-time analogue of OverlayValueScope: it
// overlays a primary type scope on a lexical one. Reads check primary first,
// then fall through to lexical; new schemes are added to primary. It backs
// object-body inference (primary = the object type), file scope (primary = the
// directory env, lexical = the file's imports), and module-over-prelude.
type OverlayTypeScope struct {
	primary TypeScope // First lookup + where new schemes are added
	lexical TypeScope // Fallback lookup (closure / file imports / prelude)

	// importedAs names a native module's namespace as the imports of one
	// name see it (see dangModule.namespace): one module imported under
	// two names is two namespaces over its one set of declarations, each
	// named as written.
	importedAs string
}

func (c *OverlayTypeScope) SchemeOf(name string) (*hm.Scheme, bool) {
	// First the primary environment (reopened module/object fields), so
	// object fields have precedence over outer scope variables, then the
	// lexical environment (current scope).
	scheme, status := lookupScheme(c, name)
	return scheme, status == schemeFound
}

func (c *OverlayTypeScope) LocalSchemeOf(name string) (*hm.Scheme, bool) {
	// Local scope is the primary environment.
	return c.primary.LocalSchemeOf(name)
}

func (c *OverlayTypeScope) Clone() hm.Env {
	return &OverlayTypeScope{
		primary: c.primary.Clone().(TypeScope),
		lexical: c.lexical, // Keep same lexical environment
	}
}

func (c *OverlayTypeScope) Add(name string, scheme *hm.Scheme) hm.Env {
	c.primary.Add(name, scheme)
	return c
}

func (c *OverlayTypeScope) SetValueOrigin(name string, origin BindingOrigin) {
	c.primary.SetValueOrigin(name, origin)
}

func (c *OverlayTypeScope) LocalValueOrigin(name string) (BindingOrigin, bool) {
	return c.primary.LocalValueOrigin(name)
}

func (c *OverlayTypeScope) SetVisibility(name string, visibility Visibility) {
	c.primary.SetVisibility(name, visibility)
}

func (c *OverlayTypeScope) SetDocString(name string, doc string) {
	c.primary.SetDocString(name, doc)
}

func (c *OverlayTypeScope) GetDocString(name string) (string, bool) {
	// First check the primary environment (reopened module)
	if doc, found := c.primary.GetDocString(name); found {
		return doc, true
	}
	// Then check the lexical environment (current scope)
	return c.lexical.GetDocString(name)
}

func (c *OverlayTypeScope) SetDirectives(name string, directives []*DirectiveApplication) {
	c.primary.SetDirectives(name, directives)
}

func (c *OverlayTypeScope) GetDirectives(name string) []*DirectiveApplication {
	// This is a bit naive, but I'd rather wait until it becomes a problem so I
	// can understand the use case
	return append(c.primary.GetDirectives(name), c.lexical.GetDirectives(name)...)
}

func (c *OverlayTypeScope) SetTypeDocString(doc string) {
	c.primary.SetTypeDocString(doc)
}

func (c *OverlayTypeScope) GetTypeDocString() string {
	return c.primary.GetTypeDocString()
}

func (c *OverlayTypeScope) Remove(name string) hm.Env {
	c.primary.Remove(name)
	return c
}

func (c *OverlayTypeScope) Apply(subs hm.Subs) hm.Substitutable {
	return &OverlayTypeScope{
		primary:    c.primary.Apply(subs).(TypeScope),
		lexical:    c.lexical.Apply(subs).(TypeScope),
		importedAs: c.importedAs,
	}
}

func (c *OverlayTypeScope) FreeTypeVar() hm.TypeVarSet {
	primaryVars := c.primary.FreeTypeVar()
	lexicalVars := c.lexical.FreeTypeVar()
	return primaryVars.Union(lexicalVars)
}

func (c *OverlayTypeScope) GetDynamicScopeType() hm.Type {
	// First check primary (object/module being inferred)
	if t := c.primary.GetDynamicScopeType(); t != nil {
		return t
	}
	// Then check lexical scope
	return c.lexical.GetDynamicScopeType()
}

func (c *OverlayTypeScope) SetDynamicScopeType(t hm.Type) {
	c.primary.SetDynamicScopeType(t)
}

var _ TypeScope = &OverlayTypeScope{}

func (t *OverlayTypeScope) Eq(other hm.Type) bool                         { return other == t }
func (t *OverlayTypeScope) Normalize(k, v hm.TypeVarSet) (hm.Type, error) { return t, nil }
func (t *OverlayTypeScope) Types() hm.Types                               { return nil }
func (t *OverlayTypeScope) Supertypes() []hm.Type                         { return t.primary.Supertypes() }
func (t *OverlayTypeScope) Name() string                                  { return t.primary.Name() }

func (t *OverlayTypeScope) String() string {
	if t.importedAs != "" {
		return t.importedAs
	}
	return t.primary.String()
}

// NamedType looks up object types, needed for NamedTypeNode.Infer compatibility
func (c *OverlayTypeScope) NamedType(name string) (TypeScope, bool) {
	// First check the primary environment (reopened module)
	if t, found := c.primary.NamedType(name); found {
		return t, true
	}
	// Then check the lexical environment (current scope)
	return c.lexical.NamedType(name)
}

func (c *OverlayTypeScope) LocalNamedType(name string) (TypeScope, bool) {
	return c.primary.LocalNamedType(name)
}

func (c *OverlayTypeScope) NamedTypes() iter.Seq2[string, TypeScope] {
	return func(yield func(string, TypeScope) bool) {
		seen := map[string]bool{}
		for name, env := range c.primary.NamedTypes() {
			seen[name] = true
			if !yield(name, env) {
				return
			}
		}
		for name, env := range c.lexical.NamedTypes() {
			if !seen[name] {
				if !yield(name, env) {
					return
				}
			}
		}
	}
}

// AddObject adds a object type to the primary environment
func (c *OverlayTypeScope) AddObject(name string, object TypeScope) {
	c.primary.AddObject(name, object)
}

func (c *OverlayTypeScope) SetTypeOrigin(name string, origin BindingOrigin) {
	c.primary.SetTypeOrigin(name, origin)
}

func (c *OverlayTypeScope) LocalTypeOrigin(name string) (BindingOrigin, bool) {
	return c.primary.LocalTypeOrigin(name)
}

// CheckTypeConflict delegates to the primary module
func (c *OverlayTypeScope) CheckTypeConflict(symbolName string) []string {
	imports := c.primary.CheckTypeConflict(symbolName)
	// Fall back to lexical scope if primary isn't a Type
	for _, importer := range c.lexical.CheckTypeConflict(symbolName) {
		if !slices.Contains(imports, importer) {
			imports = append(imports, importer)
		}
	}
	return imports
}

// CheckValueConflict delegates to the primary module
func (c *OverlayTypeScope) CheckValueConflict(symbolName string) []string {
	imports := c.primary.CheckValueConflict(symbolName)
	// Fall back to lexical scope if primary isn't a Type
	for _, importer := range c.lexical.CheckValueConflict(symbolName) {
		if !slices.Contains(imports, importer) {
			imports = append(imports, importer)
		}
	}
	return imports
}

// CheckDirectiveConflict delegates to the primary module
func (c *OverlayTypeScope) CheckDirectiveConflict(directiveName string) []string {
	imports := c.primary.CheckDirectiveConflict(directiveName)
	// Fall back to lexical scope if primary isn't a Type
	for _, importer := range c.lexical.CheckDirectiveConflict(directiveName) {
		if !slices.Contains(imports, importer) {
			imports = append(imports, importer)
		}
	}
	return imports
}

// AddDirective adds a directive to the primary environment
func (c *OverlayTypeScope) AddDirective(name string, directive *DirectiveDecl) {
	c.primary.AddDirective(name, directive)
}

func (c *OverlayTypeScope) SetDirectiveOrigin(name string, origin BindingOrigin) {
	c.primary.SetDirectiveOrigin(name, origin)
}

func (c *OverlayTypeScope) LocalDirectiveOrigin(name string) (BindingOrigin, bool) {
	return c.primary.LocalDirectiveOrigin(name)
}

// GetDirective gets a directive from either environment
func (c *OverlayTypeScope) GetDirective(name string) (*DirectiveDecl, bool) {
	// First check the primary environment (reopened module)
	if directive, found := c.primary.GetDirective(name); found {
		return directive, true
	}
	// Then check the lexical environment (current scope)
	return c.lexical.GetDirective(name)
}

// Bindings iterates over the primary and lexical bindings, with the primary
// bindings shadowing the lexical ones
func (c *OverlayTypeScope) Bindings(visibility Visibility) iter.Seq2[string, *hm.Scheme] {
	return func(yield func(key string, val *hm.Scheme) bool) {
		seen := map[string]bool{}
		for k, v := range c.primary.Bindings(visibility) {
			if !yield(k, v) {
				return
			}
			seen[k] = true
		}
		for k, v := range c.lexical.Bindings(visibility) {
			if seen[k] {
				continue
			}
			if !yield(k, v) {
				return
			}
		}
	}
}
