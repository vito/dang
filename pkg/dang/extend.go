package dang

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"path/filepath"
	"slices"
	"strings"

	"github.com/vito/dang/v2/pkg/hm"
)

// Extensions: `extend type Bag[a: Numeric!] { sum: a { items.sum } }` adds
// methods and computed fields to a type declared in the same module, in this
// file or another. They belong to the type as much as those written in its own
// body: they see its private members, and every client of the type has them,
// whatever it imports. The extension's own code keeps the imports of its file.
//
// An extension of `Bag[a]`, or of a type that isn't generic, adds its members to
// every value of the type: they are declared on the type itself, as if written
// in its body. One that asks for more adds them to some of the type's instances
// only, those of its receiver:
//
//   - `Bag[a: Ordered!]` takes the type's own parameters and requires more of
//     them. Its members are on each Bag whose type argument is known to satisfy
//     that.
//   - `Bag[Pet!]` is one instance. Its members are on each Bag that can be used
//     as a Bag[Pet!], as if passed to a parameter of that type: a Bag[Cat!] too,
//     if Bag is covariant. They see the receiver as a Bag[Pet!] whatever it was.
//
// Such conditional members are declared on a frame of their own (see
// typeExtension.frame), so that nothing reading the type's members finds one
// without checking the receiver first: SchemeOf doesn't, and so no interface is
// implemented by them. A selection reads them through conditionalMember, a bare
// name in the type's own code through lookupScheme.
//
// Which members a value has follows from its static type alone. At runtime an
// object has them all, bound like its other methods.

// ExtendDecl is an extension of a type, `extend type Bag[a: Ordered!] { ... }`.
type ExtendDecl struct {
	InferredTypeHolder
	Name *Symbol
	// List is what follows the name in brackets, as written, or nil.
	List      []ExtendArg
	Value     *Block
	DocString string
	Loc       *SourceLocation

	// ext is the extension once linked to its type (see linkExtensions), nil
	// where it can't be.
	ext *typeExtension
	// rejected is set when linking failed, and said why.
	rejected bool
}

// ExtendArg is one of an extension's bracketed arguments: a type parameter with
// a bound or a variance mark, or a type, which a bare `a` or `a!` parses as.
type ExtendArg struct {
	Param *TypeParam
	Type  TypeNode
	Loc   *SourceLocation
}

func (a ExtendArg) GetSourceLocation() *SourceLocation { return a.Loc }

func (a ExtendArg) String() string {
	if a.Param != nil {
		return a.Param.String()
	}
	return typeNodeString(a.Type)
}

// asParam returns the type parameter a may be, or nil.
func (a ExtendArg) asParam() *TypeParam {
	if a.Param != nil {
		return a.Param
	}
	typ, nonNull := a.Type, false
	if nn, ok := typ.(NonNullTypeNode); ok {
		typ, nonNull = nn.Elem, true
	}
	if v, ok := typ.(VariableTypeNode); ok {
		return &TypeParam{Name: v.Name, NonNull: nonNull, Loc: a.Loc}
	}
	return nil
}

// extendedName is the name of the type an extension extends, rejecting that of
// another module's, `Lib.Bag`.
func (c *current) extendedName(name *Symbol, path []*Symbol) *Symbol {
	if len(path) > 0 {
		full := name.Name
		for _, n := range path {
			full += "." + n.Name
		}
		c.reject(name.Loc, cannotExtend(full))
	}
	return name
}

// cannotExtend is the message for extending name, a type of another module.
func cannotExtend(name string) string {
	return fmt.Sprintf("cannot extend %s, which this module doesn't declare: only the module declaring a type can add to it; write a function that takes a %s instead", name, name)
}

// extendDecl builds a parsed extension.
func (c *current) extendDecl(name *Symbol, list []ExtendArg, implements bool, body *Block) *ExtendDecl {
	if implements {
		c.reject(name.Loc, fmt.Sprintf(
			"an extension can't declare what a type implements: write `implements` where type %s is declared",
			name.Name))
	}
	return &ExtendDecl{Name: name, List: list, Value: body, Loc: c.Loc()}
}

// header is the extended type as written, `Bag[a: Ordered!]`.
func (d *ExtendDecl) header() string {
	if len(d.List) == 0 {
		return d.Name.Name
	}
	args := make([]string, len(d.List))
	for i, a := range d.List {
		args[i] = a.String()
	}
	return d.Name.Name + "[" + strings.Join(args, ", ") + "]"
}

var _ Node = (*ExtendDecl)(nil)
var _ Evaluator = (*ExtendDecl)(nil)

// DeclaredSymbols is empty: an extension declares members, not a name.
func (d *ExtendDecl) DeclaredSymbols() []string { return nil }

func (d *ExtendDecl) ReferencedSymbols() []string { return d.Value.ReferencedSymbols() }

func (d *ExtendDecl) Body() hm.Expression { return d.Value }

func (d *ExtendDecl) GetSourceLocation() *SourceLocation { return d.Loc }

func (d *ExtendDecl) Walk(fn func(Node) bool) {
	if !fn(d) {
		return
	}
	d.Value.Walk(fn)
}

// Extended returns the type d extends, once it is known.
func (d *ExtendDecl) Extended() *Type {
	if d.ext == nil {
		return nil
	}
	return d.ext.origin
}

// MemberScope returns the frame d's members are declared in, once it is known:
// the extended type's own, or that of the instances d extends.
func (d *ExtendDecl) MemberScope() *Type {
	if d.ext == nil {
		return nil
	}
	return d.ext.frame
}

// typeExtension is an extension linked to its type.
type typeExtension struct {
	decl   *ExtendDecl
	origin *Type
	// env is the scope the extension is declared in, with its file's imports.
	env TypeScope
	// forms are its members that an extension may declare.
	forms []Node
	// receiver is the type of its members' `self`.
	receiver *Type
	// frame is where its members are declared: the type itself, or for
	// conditional ones, a frame of their own, whose lookups go on to the
	// members of receiver (see lookup).
	frame *Type

	// params are what the extension asks of the type's parameters, for one
	// that asks for more than the type does: vars are then rigid variables
	// standing for the arguments in its code, bounded by all that is asked.
	params []paramRequirement
	vars   []hm.TypeVariable
	owners []*rigidOwner
}

// conditional reports whether only some of the type's instances have the
// extension's members.
func (x *typeExtension) conditional() bool { return x.frame != x.origin }

// paramRequirement is what a declaration asks of the type argument for one of
// its receiver's parameters: `a: Ordered!`, `a: Ordered`, `a!`, or nothing.
type paramRequirement struct {
	bounds  []hm.Constraint
	nonNull bool
}

// none reports whether r asks for nothing.
func (r paramRequirement) none() bool { return len(r.bounds) == 0 && !r.nonNull }

// satisfy checks arg, returning it with what isn't known of it yet narrowed to
// what satisfies the requirement, for good where a binding's type is the unknown.
func (r paramRequirement) satisfy(arg hm.Type) (hm.Type, error) {
	for _, c := range r.bounds {
		of := hm.ResolveWeak(arg)
		if !r.nonNull {
			// Null is no reason for an argument that may be null not to do.
			of = hm.NonNull(of)
		}
		subs, err := hm.Require(c, of)
		if err != nil {
			return nil, err
		}
		if err := hm.CommitWeak(subs); err != nil {
			return nil, err
		}
		if len(subs) > 0 {
			arg = arg.Apply(subs).(hm.Type)
		}
	}
	if !r.nonNull || typeIsNonNull(arg) {
		return arg, nil
	}
	if tv, ok := hm.ResolveWeak(arg).(hm.TypeVariable); ok && !tv.IsRigid() {
		subs := hm.NewSubs()
		subs.Add(tv, hm.NonNullType{Type: hm.Freshen(tv)})
		if err := hm.CommitWeak(subs); err != nil {
			return nil, err
		}
		return arg.Apply(subs).(hm.Type), nil
	}
	return nil, errors.New("it may be null")
}

// view returns t, an instance of the extended type, as the extension's members
// take their receiver, or why they aren't t's.
func (x *typeExtension) view(t *Type) (*Type, error) {
	if !x.conditional() {
		return t, nil
	}
	if x.params == nil {
		if _, err := hm.Assignable(hm.NonNullType{Type: t}, hm.NonNullType{Type: x.receiver}); err != nil {
			if why := typeArgsMismatch(t, x.receiver); t.origin != nil && why != "" {
				return nil, errors.New(why)
			}
			return nil, err
		}
		return x.receiver, nil
	}
	return requireArgs(t, x.params)
}

// requireArgs checks the type arguments of the instance t against what is asked
// of each, returning the instance with what isn't known of them yet narrowed.
func requireArgs(t *Type, params []paramRequirement) (*Type, error) {
	args := slices.Clone(t.typeArgs)
	for i, r := range params {
		if i >= len(args) {
			break
		}
		// What one argument was narrowed to may be part of another.
		arg, err := r.satisfy(hm.ResolveWeak(args[i]))
		if err != nil {
			return nil, &unmetRequirement{paramRequirement: r, arg: hm.ResolveWeak(args[i]), err: err}
		}
		args[i] = arg
	}
	return t.Origin().Instantiate(args), nil
}

// unmetRequirement is a type argument that isn't what a member asks for.
type unmetRequirement struct {
	paramRequirement
	arg hm.Type
	err error
}

func (e *unmetRequirement) Error() string { return fmt.Sprintf("%s won't do: %s", e.arg, e.why()) }
func (e *unmetRequirement) Unwrap() error { return e.err }

// why says what is wrong with the argument, called "it".
func (e *unmetRequirement) why() string {
	var ce hm.ConstraintError
	if errors.As(e.err, &ce) {
		return ce.Why
	}
	return e.err.Error()
}

// explain says why the argument won't do, and what would.
func (e *unmetRequirement) explain() string {
	inner, nonNull := stripNonNull(e.arg)
	if tv, ok := inner.(hm.TypeVariable); ok && tv.IsRigid() {
		const why = "%s may stand for a type that won't do; "
		if nonNull {
			// Its declaration may ask for that already, or not.
			_, needs, _ := strings.Cut(requiredParam("", e.bounds, false).String(), ": ")
			return fmt.Sprintf(why+"its declaration must ask for %s", tv, needs)
		}
		bounds := tv.Bounds()
		for _, c := range e.bounds {
			if !slices.Contains(bounds, c) {
				bounds = append(slices.Clip(bounds), c)
			}
		}
		return fmt.Sprintf(why+"declare it `[%s]`", tv, requiredParam(writtenName(tv), bounds, e.nonNull))
	}
	if e.nonNull && !typeIsNonNull(e.arg) {
		return fmt.Sprintf("%s may be null", e.arg)
	}
	if why, ok := strings.CutPrefix(e.why(), "it "); ok {
		return fmt.Sprintf("%s %s", e.arg, why)
	}
	return e.why()
}

// scope is the scope the extension's members are declared and checked in.
func (x *typeExtension) scope() *OverlayTypeScope {
	return &OverlayTypeScope{primary: x.frame, lexical: x.env}
}

// withParams brings the type's parameters into scope, as the extension's code
// has them.
func (x *typeExtension) withParams(ctx context.Context) context.Context {
	if !x.origin.IsGeneric() || x.conditional() && x.params == nil {
		return ctx
	}
	params := make([]*TypeParam, len(x.origin.typeParams))
	for i, p := range x.origin.typeParams {
		params[i] = &TypeParam{Name: writtenName(p)}
	}
	if !x.conditional() {
		return withTypeDeclParams(ctx, x.origin, params)
	}
	return withDeclaredParams(ctx, x.origin.Named, params, x.vars, func(i int) bool { return x.params[i].nonNull })
}

// hoist declares the signatures of the extension's members.
func (x *typeExtension) hoist(ctx context.Context, fresh hm.Fresher) error {
	return hoistMembers(x.withParams(ctx), x.forms, x.scope(), fresh, false)
}

// lookup finds what a name the extension doesn't declare is in its code: a
// member of its receiver, those of the type's other extensions included.
func (x *typeExtension) lookup(name string) (*hm.Scheme, schemeStatus) {
	s, status := lookupScheme(x.receiver, name)
	if status != schemeUnmet {
		return s, status
	}
	if m, err := conditionalMember(x.receiver, name); m != nil && err == nil {
		return m.scheme, schemeFound
	}
	return nil, schemeUnmet
}

// declaring returns the frame declaring what lookup finds.
func (x *typeExtension) declaring(name string) *Type {
	if _, ok := x.origin.vars[name]; ok {
		return x.origin
	}
	if m, err := conditionalMember(x.receiver, name); m != nil && err == nil {
		return m.ext.frame
	}
	return nil
}

// receiverMember is a conditional member read off a receiver it is on.
type receiverMember struct {
	ext *typeExtension
	// receiver is the receiver's type as the member takes it.
	receiver *Type
	scheme   *hm.Scheme
}

// scope is a scope of the member alone, for what infers a name in a receiver.
func (m *receiverMember) scope(name string) *Type {
	t := NewType(m.receiver.Named, m.receiver.Kind)
	t.Add(name, m.scheme)
	return t
}

// conditionalMember returns the member called name that an extension adds to
// some instances of t's type, t among them. It is nil when no extension adds
// one by that name, and an error when t isn't one of those that have it.
func conditionalMember(t *Type, name string) (*receiverMember, error) {
	if t == nil {
		return nil, nil
	}
	x := t.Origin().conditional[name]
	if x == nil {
		return nil, nil
	}
	view, err := x.view(t)
	if err != nil {
		return nil, x.unavailable(t, name, err)
	}
	s, ok := x.frame.vars[name]
	if !ok {
		// Its declaration failed, and said so.
		return nil, &poisonedError{Name: name}
	}
	return &receiverMember{ext: x, receiver: view, scheme: view.instScheme(s)}, nil
}

// unavailable reports selecting the member name off a t, which doesn't have it
// because of err.
func (x *typeExtension) unavailable(t *Type, name string, err error) error {
	why := err.Error()
	var unmet *unmetRequirement
	if errors.As(err, &unmet) {
		why = unmet.explain()
	}
	return fmt.Errorf("%q is declared for %s, which %s is not: %s", name, x.header(), t, why)
}

// header is what the extension extends, `Bag[a: Ordered!]`, with all that is
// asked of each parameter, by the type as well.
func (x *typeExtension) header() string {
	if x.params == nil {
		return x.receiver.String()
	}
	return requiredType(x.origin, x.params)
}

// requiredType writes the instances of origin whose arguments satisfy params,
// as an extension does: `Bag[a: Ordered!]`.
func requiredType(origin *Type, params []paramRequirement) string {
	written := make([]string, len(params))
	for i, r := range params {
		written[i] = requiredParam(writtenName(origin.typeParams[i]), r.bounds, r.nonNull).String()
	}
	return origin.String() + "[" + strings.Join(written, ", ") + "]"
}

// memberSource returns the type holding what t's type says of its member name:
// its docs, visibility and directives. That is t itself but for a conditional
// member.
func (t *Type) memberSource(name string) *Type {
	if t.conditional != nil {
		if x := t.conditional[name]; x != nil {
			return x.frame
		}
	}
	return t
}

// ConditionalMember is a member an extension adds to some instances of a type.
type ConditionalMember struct {
	Name string
	// Requires is what the extension extends, `Bag[a: Ordered!]`.
	Requires string
	// Availability says whether the type asked has the member, and Scheme is
	// its type: as read off that type if so, and otherwise as declared.
	Availability Availability
	Scheme       *hm.Scheme
	// Scope holds the member's docs, visibility and directives.
	Scope *Type
}

// Availability is whether a type has a member that only some instances of a
// generic type have.
type Availability int

const (
	// MemberUndecided is a member of a type not all of which is known, or of
	// the generic type itself.
	MemberUndecided Availability = iota
	MemberAvailable
	MemberUnavailable
)

// ConditionalMembers yields the members of at least the given visibility that
// t's extensions add to some instances of its type only, in declaration order.
func (t *Type) ConditionalMembers(visibility Visibility) iter.Seq[ConditionalMember] {
	return func(yield func(ConditionalMember) bool) {
		for _, x := range t.Origin().extensions {
			if !x.conditional() {
				continue
			}
			has := t.availability(x.view)
			for name, s := range x.frame.Bindings(visibility) {
				m := ConditionalMember{Name: name, Requires: x.header(), Availability: has, Scheme: s, Scope: x.frame}
				if has == MemberAvailable {
					if view, err := x.view(t); err == nil {
						m.Scheme = view.instScheme(s)
					}
				}
				if !yield(m) {
					return
				}
			}
		}
	}
}

// ConditionalMember returns the member called name that an extension adds to
// some instances of t's type only, if there is one.
func (t *Type) ConditionalMember(name string) (ConditionalMember, bool) {
	for m := range t.ConditionalMembers(PrivateVisibility) {
		if m.Name == name {
			return m, true
		}
	}
	return ConditionalMember{}, false
}

// Availability reports whether t, a list or a map, has the method def.
func (def BuiltinDef) Availability(t *Type) Availability {
	if def.requires.none() {
		return MemberAvailable
	}
	return t.availability(func(t *Type) (*Type, error) {
		return requireArgs(t, []paramRequirement{def.requires})
	})
}

// availability reports whether t is one of the instances view reads, without
// deciding anything of t that isn't known yet.
func (t *Type) availability(view func(*Type) (*Type, error)) Availability {
	if t.origin == nil {
		return MemberUndecided
	}
	known := true
	typeVarsOf(t, func(tv hm.TypeVariable) { known = known && tv.IsRigid() })
	if !known {
		return MemberUndecided
	}
	if _, err := view(t); err != nil {
		return MemberUnavailable
	}
	return MemberAvailable
}

// extensionLinker links the extensions of a group of declarations, a file's or a
// directory module's, to the types the group declares.
type extensionLinker struct {
	fresh hm.Fresher
	errs  *InferenceErrors
	// decls are the object types the group declares, and other the names of its
	// other types, with what they are.
	decls map[*Type]*ObjectDecl
	other map[string]string
}

// linkExtensions resolves the extensions exts to types, checks what they may
// declare, and notes them on the types. It is called with a whole group's
// forms once the types are declared by name, before their signatures are.
func linkExtensions(ctx context.Context, types, exts []scopedForm, fresh hm.Fresher, errs *InferenceErrors) {
	l := &extensionLinker{fresh: fresh, errs: errs, decls: map[*Type]*ObjectDecl{}, other: map[string]string{}}
	for _, form := range types {
		switch d := form.node.(type) {
		case *ObjectDecl:
			if d.Inferred != nil {
				l.decls[d.Inferred] = d
				d.Inferred.extensions, d.Inferred.conditional = nil, nil
			}
		case *InterfaceDecl:
			l.other[d.Name.Name] = "an interface"
		case *UnionDecl:
			l.other[d.Name.Name] = "a union"
		case *EnumDecl:
			l.other[d.Name.Name] = "an enum"
		case *ScalarDecl:
			l.other[d.Name.Name] = "a scalar"
		case *FragmentDecl:
			l.other[d.Name.Name] = "a fragment"
		}
	}
	for _, form := range exts {
		d := form.node.(*ExtendDecl)
		x, err := l.link(ctx, d, form.env.(TypeScope))
		if err != nil {
			d.ext, d.rejected = nil, true
			errs.addTypeErrors(err)
			continue
		}
		d.ext, d.rejected = x, false
		x.origin.extensions = append(x.origin.extensions, x)
	}
	for _, form := range types {
		if d, ok := form.node.(*ObjectDecl); ok && d.Inferred != nil && len(d.Inferred.extensions) > 0 {
			l.checkMembers(d)
			d.declareMethods(d.Inferred)
		}
	}
}

// link resolves what d, declared in env, extends.
func (l *extensionLinker) link(ctx context.Context, d *ExtendDecl, env TypeScope) (*typeExtension, error) {
	origin, err := l.target(ctx, d, env)
	if err != nil {
		return nil, err
	}
	x := d.ext
	if x == nil || x.origin != origin {
		x = &typeExtension{decl: d, origin: origin}
	}
	x.env = env
	x.receiver, x.frame = origin.selfInstance(), origin
	x.forms = l.members(d, origin)
	if err := l.resolveList(ctx, d, x); err != nil {
		return nil, err
	}
	return x, nil
}

// target returns the type d extends, which must be an object type the group
// declares.
func (l *extensionLinker) target(ctx context.Context, d *ExtendDecl, env TypeScope) (*Type, error) {
	name := d.Name.Name
	found, err := lookupTypeRef(env, d.Name)
	if err != nil {
		return nil, err
	}
	t, _ := found.(*Type)
	if t != nil && l.decls[t] != nil {
		return t, nil
	}
	if what, ok := l.other[name]; ok {
		return nil, NewInferError(fmt.Errorf("cannot extend %s, %s: only an object type, `type %s { ... }`, can be extended", name, what, name), d.Name)
	}
	if _, builtin := PreludeType(name); found == nil && !builtin {
		near := similarNames(name, l.declared())
		msg := fmt.Sprintf("type %s not found: an extension adds to a type declared in the same module", name)
		if q := didYouMean(near); q != "" {
			msg += "; " + q
		}
		return nil, NewInferError(errors.New(msg), d.Name)
	}
	if t != nil && t.homeModule != nil && t.homeModule == moduleScopeFromContext(ctx) {
		return nil, NewInferError(fmt.Errorf("cannot extend type %s, which an earlier entry declared: declare the type and its extensions together", name), d.Name)
	}
	return nil, NewInferError(errors.New(cannotExtend(name)), d.Name)
}

func (l *extensionLinker) declared() []string {
	var names []string
	for t := range l.decls {
		names = append(names, t.Named)
	}
	slices.Sort(names)
	return names
}

// members returns the members d declares, reporting what an extension can't.
func (l *extensionLinker) members(d *ExtendDecl, origin *Type) []Node {
	var members []Node
	for _, form := range d.Value.Forms {
		if why := notExtensionMember(form); why != "" {
			l.errs.Add(NewInferError(fmt.Errorf("an extension adds methods and computed fields, %s where type %s is declared", why, origin.Named), form))
			continue
		}
		members = append(members, form)
	}
	return members
}

// notExtensionMember says what form is, for a message, if it can't be declared in
// an extension: whatever makes a value of the type more than its declaration
// says, or belongs to its name.
func notExtensionMember(form Node) string {
	switch f := form.(type) {
	case *FieldDecl:
		name := f.Name.Name
		switch {
		case name == "new":
			return "not constructors: write new()"
		case f.BlockField:
			return fmt.Sprintf("not fields holding a value: declare the block field &%s", name)
		case f.funDecl() == nil:
			return fmt.Sprintf("not fields holding a value: declare %s", name)
		}
		return ""
	case *NewConstructorDecl:
		return "not constructors: write new()"
	case *SelfBlockDecl:
		return "not statics: write the self { } block"
	}
	switch classifyForm(form) {
	case phaseType, phaseExtension:
		return "not types: declare the type"
	case phaseImport:
		return "not imports: import at the top of the file, or"
	case phaseDirective:
		return "not directives: declare the directive"
	}
	return "not statements: write it"
}

// resolveList reads what d's brackets say of the instances it extends into x.
func (l *extensionLinker) resolveList(ctx context.Context, d *ExtendDecl, x *typeExtension) error {
	origin := x.origin
	if !origin.IsGeneric() {
		if len(d.List) > 0 {
			return NewInferError(fmt.Errorf("type %s does not take type arguments", origin), d.List[0])
		}
		return nil
	}
	own := fmt.Sprintf("%s[%s]", origin, writtenParams(origin))
	if len(d.List) == 0 {
		return NewInferError(fmt.Errorf("type %s is generic: extend %s to add to all of its instances", origin, own), d.Name)
	}
	params := make([]*TypeParam, len(d.List))
	written := 0
	for i, a := range d.List {
		if params[i] = a.asParam(); params[i] != nil {
			written++
		}
	}
	switch {
	case written == len(d.List):
		return l.requireParams(origin, own, params, d, x)
	case written > 0 || slices.ContainsFunc(d.List, func(a ExtendArg) bool { return a.Param == nil && mentionsAnyVariable(a.Type) }):
		return NewInferError(fmt.Errorf(
			"%s is neither %s nor one instance of it: an extension takes the type's own parameters, which it may ask more of (`a: Ordered`, `a!`), or a type for each, without type variables",
			d.header(), own), d.List[0])
	}
	argNodes := make([]TypeNode, len(d.List))
	for i, a := range d.List {
		argNodes[i] = a.Type
	}
	args, err := inferTypeArgs(ctx, x.env, l.fresh, argNodes)
	if err != nil {
		return err
	}
	inst, err := instantiateNamed(origin, args, d.List[0])
	if err != nil {
		return err
	}
	l.condition(x, inst.(*Type))
	return nil
}

// requireParams reads params, the type's own parameters with what an extension
// asks of them, into x.
func (l *extensionLinker) requireParams(origin *Type, own string, params []*TypeParam, d *ExtendDecl, x *typeExtension) error {
	if len(params) != len(origin.typeParams) {
		return NewInferError(fmt.Errorf("type %s has %s: extend %s", origin, plural(len(origin.typeParams), "type parameter"), own), d.List[0])
	}
	reqs := make([]paramRequirement, len(params))
	more := false
	for i, p := range params {
		tv := origin.typeParams[i]
		if name := writtenName(tv); p.Name != name {
			return NewInferError(fmt.Errorf("%s is not %s's type parameter %s: an extension names the type's own parameters, in order: extend %s", p.Name, origin, name, own), p)
		}
		if p.Marked {
			return NewInferError(fmt.Errorf("an extension can't say how %s varies in %s: mark it where type %s is declared", origin, p.Name, origin), p)
		}
		asks := tv
		for _, b := range p.Bounds {
			if err := checkBound(p, b); err != nil {
				return err
			}
			c, _ := lookupConstraint(b.NamedTypeNode)
			asks = hm.Bound(asks, c.Constraint)
		}
		reqs[i] = paramRequirement{bounds: asks.Bounds(), nonNull: p.requiresNonNull() || origin.paramNonNull(i)}
		more = more || asks != tv || reqs[i].nonNull && !origin.paramNonNull(i)
	}
	if !more {
		// Nothing the type doesn't ask for itself.
		return nil
	}
	x.params = reqs
	if x.vars == nil {
		x.vars = make([]hm.TypeVariable, len(params))
		x.owners = make([]*rigidOwner, len(params))
		for i, tv := range origin.typeParams {
			v := hm.NamedVar(writtenName(tv))
			for _, c := range reqs[i].bounds {
				v = hm.Bound(v, c)
			}
			x.vars[i] = hm.Rigid(hm.Freshen(v))
			x.owners[i] = noteRigidOwner(nil, x.vars[i], x.header(), "type parameter", writtenName(tv))
		}
	}
	args := make([]hm.Type, len(x.vars))
	for i, v := range x.vars {
		args[i] = v
		if reqs[i].nonNull {
			args[i] = hm.NonNullType{Type: v}
		}
	}
	l.condition(x, origin.Instantiate(args))
	return nil
}

// condition makes x an extension of receiver's instances only.
func (l *extensionLinker) condition(x *typeExtension, receiver *Type) {
	x.receiver = receiver
	frame := NewType(x.origin.Named, x.origin.Kind)
	frame.Qualifier = x.origin.Qualifier
	frame.homeModule = x.origin.homeModule
	frame.extends = x
	frame.SetDynamicScopeType(hm.NonNullType{Type: receiver})
	frame.methods = declaredMethods(x.forms)
	x.frame = frame
}

// writtenParams lists a generic type's parameters by name.
func writtenParams(t *Type) string {
	names := make([]string, len(t.typeParams))
	for i, tv := range t.typeParams {
		names[i] = writtenName(tv)
	}
	return strings.Join(names, ", ")
}

// mentionsAnyVariable reports whether the type written as n mentions a type
// variable.
func mentionsAnyVariable(n TypeNode) bool {
	return anyTypeNode(n, func(n TypeNode) bool {
		_, isVar := n.(VariableTypeNode)
		return isVar
	})
}

// checkMembers reports each member of the type d declares that another
// declaration already has the name of, in its body or an extension, dropping it.
func (l *extensionLinker) checkMembers(d *ObjectDecl) {
	first := map[string]Node{}
	for _, form := range d.bodyFormsWithoutNew() {
		for _, name := range form.DeclaredSymbols() {
			if first[name] == nil {
				first[name] = form
			}
		}
	}
	for _, x := range d.Inferred.extensions {
		x.forms = slices.DeleteFunc(slices.Clone(x.forms), func(form Node) bool {
			for _, name := range form.DeclaredSymbols() {
				prev := first[name]
				if prev == nil {
					first[name] = form
					if x.conditional() {
						setIn(&d.Inferred.conditional, name, x)
					}
					continue
				}
				l.errs.Add(NewInferError(fmt.Errorf(
					"%s already declares %s%s: a type and its extensions declare a member once, whatever each asks for",
					d.Name.Name, name, declaredAt(prev, form)), form))
				return true
			}
			return false
		})
		if x.conditional() {
			x.frame.methods = declaredMethods(x.forms)
		}
	}
}

// declaredAt says where n is, for a message about another declaration.
func declaredAt(n, other Node) string {
	loc, at := n.GetSourceLocation(), other.GetSourceLocation()
	switch {
	case loc == nil:
		return ""
	case at != nil && at.Filename != loc.Filename:
		return fmt.Sprintf(" (%s:%d)", filepath.Base(loc.Filename), loc.Line)
	}
	return fmt.Sprintf(" (line %d)", loc.Line)
}

// declareMethods records which of object's members are methods, its extensions'
// included.
func (c *ObjectDecl) declareMethods(object *Type) {
	object.methods = declaredMethods(c.bodyFormsWithoutNew())
	for _, x := range object.extensions {
		for name, fd := range declaredMethods(x.forms) {
			setIn(&object.methods, name, fd)
		}
	}
}

// instanceForms returns the members every value of the type has: those of its
// body, and of the extensions of all of its instances.
func (c *ObjectDecl) instanceForms() []Node {
	forms := c.bodyFormsWithoutNew()
	if c.Inferred == nil {
		return forms
	}
	for _, x := range c.Inferred.extensions {
		if !x.conditional() {
			forms = append(forms, x.forms...)
		}
	}
	return forms
}

// Infer checks the bodies of the extension's members. Their signatures are
// declared with the type's (see ObjectDecl.Hoist).
func (d *ExtendDecl) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	x := d.ext
	if d.rejected {
		return nil, &poisonedError{Name: d.Name.Name}
	}
	if x == nil {
		return nil, NewInferError(fmt.Errorf("an extension is declared at a module's top level, like the type it extends"), d.Name)
	}
	// As for the type's own body (see ObjectDecl.Infer), of which this is a
	// part.
	ctx = withFunctionBody(contextWithInferFunctionControlBoundary(ctx))
	ctx = x.withParams(ctx)
	scope := x.scope()
	ctx = withTypeBodyEffFrame(ctx, x.origin, x.origin, scope)
	fr := effFrameFrom(ctx)
	fr.owns = append(fr.owns, x.frame)
	if _, err := InferFormsWithPhases(withTypeBody(ctx, x.origin, nil), x.forms, scope, fresh); err != nil {
		return nil, err
	}
	if err := validateAppliedDirectives(x.frame); err != nil {
		return nil, err
	}
	exitNarrowBody(ctx, fr)
	// Its code may have settled what the type's own left open of a field.
	if !x.conditional() {
		if err := checkDeclaredVariance(x.origin, nil, d.Name); err != nil {
			return nil, err
		}
	}
	d.SetInferredType(x.origin)
	return x.origin, nil
}

// Eval gives the type's constructor the scope the extension's members are
// created in. It runs before the type's own declaration, whose statics may
// build values already, but for a session's, whose forms are evaluated in the
// order written (see evalExtensions).
func (d *ExtendDecl) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	x := d.ext
	if x == nil {
		return nil, fmt.Errorf("ExtendDecl.Eval: extension of %s has not been inferred", d.Name.Name)
	}
	have := evaluatedExtensions(x.origin, scope)
	if !hasExtension(have, x) {
		scope.BindConstructor(x.origin, &ConstructorFunction{
			ObjectName: x.origin.Named,
			ObjectType: x.origin,
			extensions: append(slices.Clip(have), extensionMembers{ext: x, scope: scope}),
		})
	}
	return NullValue{}, nil
}

// evalExtensions returns the members that t's extensions add to its objects, as
// t is declared in scope. An extension yet to be evaluated is one written after
// t in the same scope.
func evalExtensions(t *Type, scope ValueScope) []extensionMembers {
	if len(t.extensions) == 0 {
		return nil
	}
	members := evaluatedExtensions(t, scope)
	for _, x := range t.extensions {
		if !hasExtension(members, x) {
			members = append(slices.Clip(members), extensionMembers{ext: x, scope: scope})
		}
	}
	return members
}

// evaluatedExtensions returns the members of t's extensions evaluated so far.
func evaluatedExtensions(t *Type, scope ValueScope) []extensionMembers {
	if ctor, ok := scope.LookupConstructor(t); ok {
		if ctor, ok := ctor.(*ConstructorFunction); ok {
			return ctor.extensions
		}
	}
	return nil
}

func hasExtension(members []extensionMembers, x *typeExtension) bool {
	return slices.ContainsFunc(members, func(m extensionMembers) bool { return m.ext == x })
}

// extensionMembers are the members an extension adds to the objects a
// constructor builds, and the scope it is declared in.
type extensionMembers struct {
	ext   *typeExtension
	scope ValueScope
}

// declares reports whether name is one of the members.
func (m extensionMembers) declares(name string) bool {
	return slices.ContainsFunc(m.ext.forms, func(form Node) bool {
		return slices.Contains(form.DeclaredSymbols(), name)
	})
}

// bodyForms returns the members as part of the type's body, for its constructor
// or an embedder to evaluate with the rest (ConstructorFunction.ObjectBodyForms).
// Conditional ones are a form of their own: what lists a type's members by its
// body must not take one for a member that all of its objects have.
func (m extensionMembers) bodyForms() []Node {
	if m.ext.conditional() {
		return []Node{&conditionalMembers{ExtendDecl: m.ext.decl, members: m}}
	}
	forms := make([]Node, len(m.ext.forms))
	for i, form := range m.ext.forms {
		// Each evaluation of a program has scopes of its own.
		member := *form.(*FieldDecl)
		member.home = m.scope
		forms[i] = &member
	}
	return forms
}

// conditionalMembers creates the members of an extension of some of a type's
// instances on an object. Which has them is for the checker to say.
type conditionalMembers struct {
	*ExtendDecl
	members extensionMembers
}

func (c *conditionalMembers) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	return EvaluateFormsWithPhases(ctx, c.members.ext.forms, bodyScopeIn(scope, c.members.scope))
}

// bodyScopeIn is body, the scope an object's body is evaluated in, over home in
// place of the scope the type is declared in.
func bodyScopeIn(body, home ValueScope) ValueScope {
	if o, ok := body.(OverlayValueScope); ok {
		body = o.primary
	}
	return CreateOverlayValueScope(body, home)
}
