package dang

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"weak"

	"github.com/vito/dang/v2/pkg/hm"
)

// Generic types: a `type`, `interface` or `union` declared with type
// parameters (`type Box[a] { value: a }`) is a generic type, its *origin*,
// and each use of it with type arguments (`Box[Int!]`) is an *instance*.
//
// An origin's members are typed in terms of its parameters, each a rigid
// variable of the declaration's own (rigid, like a generic function's
// variables in its body: the type's code can't assume anything of them). An
// instance is a *Type of its own that reads the origin's members with the
// parameters replaced by its arguments, so the code that handles named types
// (member lookup, supertypes, union members, case patterns) handles instances
// as it does any type. Instances are interned per origin, so two uses with
// equal arguments are the same *Type, and pointer identity keeps meaning
// "the same type".
//
// Whether a Box[Cat!] is a Box[Animal!] is up to how Box uses its parameter
// (see variance.go). At runtime, an object built by a generic type's
// constructor has the origin as its type, and says apart from that which
// instance it was made as (see instances.go). A case pattern on an instance
// matches by origin where the operand's static type says which instance the
// origin's values are, and asks the value where it doesn't.

// genericSuper is a supertype a type declares that is an instance of a
// generic interface or union: `implements Container[a]`, or membership of a
// `union Either[a, b] = Lft[a] | Rgt[b]`. Args are the supertype's
// arguments in terms of the declaring type's own parameters. A union
// parameter its member doesn't determine (Lft says nothing of Either's b)
// is left as the union's own parameter, and stands for any type: each read
// of the supertypes gives it a fresh variable.
type genericSuper struct {
	super *Type
	args  []hm.Type
}

// typeRef is a type a declaration names (an interface it implements, a
// union's member), with its type arguments when it is generic.
type typeRef struct {
	Name *Symbol
	Args []TypeNode
}

// splitTypeRefs splits parsed typeRefs into their names and their argument
// lists, which are nil altogether when none has arguments.
func splitTypeRefs(val any) ([]*Symbol, [][]TypeNode) {
	refs := sliceOf[typeRef](val)
	if refs == nil {
		return nil, nil
	}
	names := make([]*Symbol, len(refs))
	var args [][]TypeNode
	for i, r := range refs {
		names[i] = r.Name
		if len(r.Args) > 0 {
			if args == nil {
				args = make([][]TypeNode, len(refs))
			}
			args[i] = r.Args
		}
	}
	return names, args
}

// typeRefArgs returns the type arguments written for the ith of a
// declaration's type references, or nil.
func typeRefArgs(args [][]TypeNode, i int) []TypeNode {
	if i < len(args) {
		return args[i]
	}
	return nil
}

// instanceTable interns a generic type's instances, for as long as anything
// else holds them: a type outlives programs that instantiate it with types of
// their own when a cache keeps its module (see WithStdModuleCache), which must
// not keep every program's types too.
type instanceTable struct {
	mu    sync.Mutex
	byKey map[string][]weak.Pointer[Type]
	// size counts byKey's instances, those that are gone included, which are
	// dropped once there are sweepAt.
	size, sweepAt int
}

// minInstanceSweep is the least instances a table drops those gone at.
const minInstanceSweep = 64

// add interns inst under key. Dropping what is gone only once the table has
// doubled since it last did costs each instance added a constant share, and
// keeps the table within twice what is held.
func (it *instanceTable) add(key string, inst *Type) {
	if it.size >= max(it.sweepAt, minInstanceSweep) {
		it.size = 0
		for k, insts := range it.byKey {
			insts = slices.DeleteFunc(insts, func(p weak.Pointer[Type]) bool { return p.Value() == nil })
			if len(insts) == 0 {
				delete(it.byKey, k)
				continue
			}
			it.byKey[k] = insts
			it.size += len(insts)
		}
		it.sweepAt = 2 * it.size
	}
	it.byKey[key] = append(it.byKey[key], weak.Make(inst))
	it.size++
}

// IsGeneric reports whether t is a generic type's origin: declared with
// type parameters, used only through its instances.
func (t *Type) IsGeneric() bool {
	return t.origin == nil && len(t.typeParams) > 0
}

// Origin returns the generic type t is an instance of, or t itself.
func (t *Type) Origin() *Type {
	if t.origin != nil {
		return t.origin
	}
	return t
}

// TypeArgs returns an instance's type arguments, or nil.
func (t *Type) TypeArgs() []hm.Type { return t.typeArgs }

// TypeParams returns a generic type's parameters, rigid variables of its own.
func (t *Type) TypeParams() []hm.TypeVariable { return t.Origin().typeParams }

// Instantiate returns the instance of the generic type t with the given
// arguments, one per parameter, interned: equal arguments give the same
// *Type. A process-wide type's are not (see Type.processWide): those are equal
// (Type.Eq), not identical.
func (t *Type) Instantiate(args []hm.Type) *Type {
	origin := t.Origin()
	if origin.processWide {
		return origin.newInstance(args)
	}
	key := typeArgsKey(args)
	origin.ensureInstances()
	origin.instances.mu.Lock()
	defer origin.instances.mu.Unlock()
	for _, p := range origin.instances.byKey[key] {
		if inst := p.Value(); inst != nil && typeArgsEq(inst.typeArgs, args) {
			return inst
		}
	}
	inst := origin.newInstance(args)
	origin.instances.add(key, inst)
	return inst
}

// newInstance makes an instance of the origin t without interning it: for
// one whose arguments hold variables made for a single use, which no other
// use could share, or of a type whose instances aren't interned.
func (t *Type) newInstance(args []hm.Type) *Type {
	origin := t
	// The one argument most have is allocated with the instance.
	inst := &struct {
		Type
		arg [1]hm.Type
	}{}
	inst.Type = Type{
		Named:            origin.Named,
		Kind:             origin.Kind,
		Qualifier:        origin.Qualifier,
		SourceSchema:     origin.SourceSchema,
		homeModule:       origin.homeModule,
		localFrame:       origin.localFrame,
		declaredInSource: origin.declaredInSource,
		origin:           origin,
		typeArgs:         append(inst.arg[:0], args...),
	}
	return &inst.Type
}

var instancesInit sync.Mutex

func (t *Type) ensureInstances() {
	instancesInit.Lock()
	defer instancesInit.Unlock()
	if t.instances == nil {
		t.instances = &instanceTable{byKey: map[string][]weak.Pointer[Type]{}}
	}
}

// typeArgsKey is the key instances are interned by. It tells apart arguments
// that differ only in how their functions may be called, though such types are
// equal: a Box of one function isn't read as a Box of the other.
func typeArgsKey(args []hm.Type) string {
	var key strings.Builder
	for i, a := range args {
		if i > 0 {
			key.WriteString(", ")
		}
		key.WriteString(a.String())
		writeCallRules(&key, a)
	}
	return key.String()
}

// writeCallRules spells the call rules (see hm.CallRuled) of the functions t
// is made of.
func writeCallRules(key *strings.Builder, t hm.Type) {
	if t == nil {
		return
	}
	if tv, ok := t.(hm.TypeVariable); ok {
		if bound := hm.ResolveWeak(tv); bound != hm.Type(tv) {
			writeCallRules(key, bound)
		}
		return
	}
	parts := t.Types()
	switch v := t.(type) {
	case hm.NullableTypeVariable:
		writeCallRules(key, v.TypeVariable)
		return
	case *hm.UnionType:
		parts = v.Options
	case *RecordType:
		for _, f := range v.Fields {
			if v.Defaulted[f.Key] {
				key.WriteString("; " + f.Key + " defaulted")
			}
			if v.Required[f.Key] {
				key.WriteString("; " + f.Key + " required")
			}
			if v.Blocks[f.Key] {
				key.WriteString("; " + f.Key + " block")
			}
		}
	}
	for _, part := range parts {
		writeCallRules(key, part)
	}
}

func typeArgsEq(a, b []hm.Type) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !a[i].Eq(b[i]) || !b[i].Eq(a[i]) {
			return false
		}
	}
	return true
}

// paramNonNull reports whether the generic type t's parameter i stands for
// non-null types only.
func (t *Type) paramNonNull(i int) bool {
	o := t.Origin()
	return i < len(o.nonNullParams) && o.nonNullParams[i]
}

// paramArg is the generic type t's parameter i as its own code writes it.
func (t *Type) paramArg(i int) hm.Type {
	tv := t.Origin().typeParams[i]
	if t.paramNonNull(i) {
		return hm.NonNullType{Type: tv}
	}
	return tv
}

// paramOf returns the parameter of the generic type t that arg is, as t's own
// code writes it (see paramArg), and its index.
func (t *Type) paramOf(arg hm.Type) (hm.TypeVariable, int, bool) {
	for i, p := range t.Origin().typeParams {
		if t.paramArg(i).Eq(arg) {
			return p, i, true
		}
	}
	return 0, 0, false
}

// selfInstance is a generic type as its own code sees it: the instance whose
// arguments are its parameters (`Box[a]` in Box's body). For any other type
// it is the type itself.
func (t *Type) selfInstance() *Type {
	if !t.IsGeneric() {
		return t
	}
	args := make([]hm.Type, len(t.typeParams))
	for i := range t.typeParams {
		args[i] = t.paramArg(i)
	}
	return t.Instantiate(args)
}

// argSubs maps an instance's origin's parameters to its arguments, and so the
// variables its extensions have for them.
func (t *Type) argSubs() hm.Subs {
	if t.origin == nil {
		return nil
	}
	subs := hm.NewSubs()
	for i, p := range t.origin.typeParams {
		if i < len(t.typeArgs) {
			subs.Add(p, t.typeArgs[i])
		}
	}
	// The members of extensions that ask more of a parameter have a variable
	// of their own for it.
	for _, x := range t.origin.extensions {
		for i, v := range x.vars {
			if i < len(t.typeArgs) {
				subs.Add(v, t.typeArgs[i])
			}
		}
	}
	return subs
}

// receiverPlan compiles projections from an implemented interface's
// arguments to the receiver's binders. For Bag[a] implements Source[[a]!],
// read the element of Source's first argument. The implementation owns
// these projections: a local or imported type needn't be visible where
// the interface was declared or the selection was checked.
type receiverPlan map[hm.TypeVariable]func(hm.Type) shownArg

// shownArg is what an interface's arguments show of one of the receiver's
// parameters.
type shownArg struct {
	// t is nil when they show nothing.
	t hm.Type
	// maybeNonNull says that t is without the nullability of an `a!`: the
	// argument is non-null, whether the parameter is or not. It isn't set
	// where an argument is nullable, as that is all the more general.
	maybeNonNull bool
}

// receiverUnknown is what a receiverPlan reads for a parameter the
// interface's arguments say unrelated things of: a variable nothing binds.
var receiverUnknown hm.Type = hm.Freshen(hm.NamedVar("unknown"))

func (plan receiverPlan) project(t hm.Type, read func(hm.Type) hm.Type) {
	switch x := t.(type) {
	case hm.TypeVariable:
		plan.add(x, func(v hm.Type) shownArg { return shownArg{t: read(v)} })
	case hm.NonNullType:
		if tv, ok := x.Type.(hm.TypeVariable); ok {
			plan.add(tv, func(v hm.Type) shownArg {
				arg := read(v)
				_, nonNull := arg.(hm.NonNullType)
				return shownArg{t: unwrapNonNull(arg), maybeNonNull: nonNull}
			})
			return
		}
		plan.project(x.Type, func(v hm.Type) hm.Type { return unwrapNonNull(read(v)) })
	case hm.NullableTypeVariable:
		// `implements Source[a?]`: a nullable argument is as much as it
		// says of a, as it is of an `a!` above.
		plan.project(x.TypeVariable, read)
	case *Type:
		ctor, args := x.TypeConstructor()
		for i, arg := range args {
			plan.project(arg, func(v hm.Type) hm.Type {
				if actual, ok := unwrapNonNull(read(v)).(*Type); ok {
					if c, values := actual.TypeConstructor(); c == ctor && i < len(values) {
						return values[i]
					}
				}
				return nil
			})
		}
	}
}

// add has the plan read the parameter tv with read. One the interface is given
// twice (`implements Pair[a, a]`) is whatever both arguments allow: each says
// the receiver's values are its own, so they are the narrower's (a Pair[Named!,
// Named] of it holds Named!s). Two that say unrelated things say nothing: the
// parameter is unknown, never what the constructor was given, which a wider
// view of the object may since have written past.
func (plan receiverPlan) add(tv hm.TypeVariable, read func(hm.Type) shownArg) {
	prev := plan[tv]
	if prev == nil {
		plan[tv] = read
		return
	}
	plan[tv] = func(v hm.Type) shownArg {
		a, b := prev(v), read(v)
		maybeNonNull := a.maybeNonNull && b.maybeNonNull
		switch {
		case a.t == nil || b.t == nil:
			return shownArg{}
		case typeFits(a.t, b.t):
			return shownArg{a.t, maybeNonNull}
		case typeFits(b.t, a.t):
			return shownArg{b.t, maybeNonNull}
		}
		return shownArg{t: receiverUnknown}
	}
}

// instScheme reads one of the origin's member schemes as a member of the
// instance t.
func (t *Type) instScheme(s *hm.Scheme) *hm.Scheme {
	if s == nil {
		return nil
	}
	subs := t.argSubs()
	if len(subs) == 0 {
		return s
	}
	// Imported GraphQL entries never mention the enclosing type's
	// parameters. Keep the scheme that identifies the root, including
	// the mutation marker used to reject a held lazy result.
	if len(t.Origin().namespaceSlots) != 0 && gqlEntryOf(s) != nil {
		return s
	}
	if foreign, ok := t.foreignMember(s); ok {
		return hm.NewScheme(nil, foreign)
	}
	if t.isCollection() {
		return t.nativeScheme(s, subs)
	}
	return s.Apply(subs).(*hm.Scheme)
}

// instanceApply substitutes into an instance's arguments.
func (t *Type) instanceApply(subs hm.Subs) *Type {
	var args []hm.Type
	for i, a := range t.typeArgs {
		applied := a.Apply(subs).(hm.Type)
		if args == nil {
			if identical(applied, a) || !t.origin.processWide && applied.Eq(a) && a.Eq(applied) {
				continue
			}
			args = slices.Clone(t.typeArgs)
		}
		args[i] = applied
	}
	if args == nil {
		return t
	}
	return t.origin.Instantiate(args)
}

// genericSupertypes returns the instances of generic interfaces and unions
// t declares as supertypes, read for t's arguments when it is an instance.
func (t *Type) genericSupertypes() []hm.Type {
	origin := t.Origin()
	if len(origin.genericSupers) == 0 {
		return nil
	}
	subs := t.argSubs()
	out := make([]hm.Type, 0, len(origin.genericSupers))
	for _, gs := range origin.genericSupers {
		args := make([]hm.Type, len(gs.args))
		// The supertype's own parameters left in its arguments stand for
		// any type: a fresh variable each time.
		free := hm.NewSubs()
		usesFree := false
		for i, a := range gs.args {
			if len(subs) > 0 {
				a = a.Apply(subs).(hm.Type)
			}
			for _, p := range gs.super.typeParams {
				if a.FreeTypeVar().Contains(p) {
					usesFree = true
					if _, ok := free[p]; !ok {
						free.Add(p, hm.Freshen(p))
					}
				}
			}
			args[i] = a
		}
		if !usesFree {
			out = append(out, gs.super.Instantiate(args))
			continue
		}
		// Variables made for this one read aren't worth interning: no
		// other read could share them.
		for i, a := range args {
			args[i] = a.Apply(free).(hm.Type)
		}
		out = append(out, gs.super.newInstance(args))
	}
	return out
}

// instanceMembers returns a union instance's members, each member read for
// the union's arguments.
func (t *Type) instanceMembers() []TypeScope {
	origin := t.Origin()
	subs := t.argSubs()
	members := make([]TypeScope, 0, len(origin.members))
	for _, m := range origin.members {
		mm, ok := m.(*Type)
		if !ok {
			members = append(members, m)
			continue
		}
		args, generic := origin.memberArgs[mm]
		if !generic {
			members = append(members, m)
			continue
		}
		applied := make([]hm.Type, len(args))
		for i, a := range args {
			applied[i] = a.Apply(subs).(hm.Type)
		}
		members = append(members, mm.Instantiate(applied))
	}
	return members
}

// asMembers returns want, a type a have is given for, with each generic union
// have holds a member of read as that member: how the member varies is what
// have may be, not how the union does (see MemberLike).
func asMembers(have, want hm.Type) hm.Type {
	if nn, ok := want.(hm.NonNullType); ok {
		return hm.NonNullType{Type: asMembers(unwrapNonNull(have), nn.Type)}
	}
	have = unwrapNonNull(have)
	switch w := want.(type) {
	case *Type:
		h, ok := have.(*Type)
		if !ok || w.origin == nil || h.origin == nil {
			return want
		}
		if member, ok := w.MemberLike(h).(*Type); ok {
			w = member
		}
		if h.origin != w.origin {
			return w
		}
		args := make([]hm.Type, len(w.typeArgs))
		for i, arg := range w.typeArgs {
			args[i] = asMembers(h.typeArgs[i], arg)
		}
		return w.origin.Instantiate(args)
	}
	return want
}

var _ hm.SumType = (*Type)(nil)

// MemberLike implements hm.SumType: `Box[Pet!]` for a `Box[Cat!]` and
// `Result[Pet!]`, with `union Result[a] = Box[a] | Empty`. How Result varies
// says which of its instances are others, not what its members take.
func (t *Type) MemberLike(have hm.Type) hm.Type {
	h, ok := have.(*Type)
	if !ok || h.origin == nil || t.origin == nil || t.Kind != UnionKind {
		return nil
	}
	if !slices.ContainsFunc(h.origin.genericSupers, func(gs genericSuper) bool { return gs.super == t.origin }) {
		return nil
	}
	for _, m := range t.instanceMembers() {
		if member, ok := m.(*Type); ok && member.origin == h.origin {
			return member
		}
	}
	return nil
}

// declareTypeParams gives a generic type declaration its parameters: a
// rigid variable of its own for each, bounded as declared.
func declareTypeParams(t *Type, params []*TypeParam) error {
	if len(params) == 0 || len(t.typeParams) > 0 {
		return nil
	}
	// The parameters are declared even when the list is wrong, so that the
	// error is reported once, by the first hoisting pass.
	var err error
	seen := map[string]bool{}
	vars := make([]hm.TypeVariable, len(params))
	owners := make([]*rigidOwner, len(params))
	for i, p := range params {
		vars[i] = hm.Rigid(hm.Freshen(p.variable()))
		owners[i] = noteRigidOwner(nil, vars[i], t.Named, "type parameter", p.Name, p.requiresNonNull())
		if err != nil {
			continue
		}
		if !validTypeParamName(p.Name) {
			err = NewInferError(fmt.Errorf("type parameter %s: a type parameter is a single lowercase letter, like `a`", p.Name), p)
		} else if seen[p.Name] {
			err = NewInferError(fmt.Errorf("type parameter %s is declared twice", p.Name), p)
		}
		seen[p.Name] = true
		for _, b := range p.Bounds {
			if err == nil {
				err = checkBound(p, b)
			}
		}
	}
	t.typeParams = vars
	t.paramOwners = owners
	for i, p := range params {
		if p.requiresNonNull() {
			if t.nonNullParams == nil {
				t.nonNullParams = make([]bool, len(params))
			}
			t.nonNullParams[i] = true
		}
		if p.Variance != hm.Invariant {
			if t.variances == nil {
				t.variances = make([]hm.Variance, len(params))
			}
			t.variances[i] = p.Variance
		}
	}
	return err
}

// withTypeDeclParams brings a generic type's parameters into scope for its
// declaration: there, a written `a` is the type's own parameter, rigid.
func withTypeDeclParams(ctx context.Context, t *Type, params []*TypeParam) context.Context {
	if len(t.typeParams) == 0 || len(params) != len(t.typeParams) {
		return ctx
	}
	return withDeclaredParams(ctx, t.Named, params, t.typeParams, t.paramNonNull)
}

// withDeclaredParams brings params, a generic type's as its declaration or an
// extension of it writes them, into scope as the rigid variables vars. nonNull
// says which stand for non-null types only.
func withDeclaredParams(ctx context.Context, owner string, params []*TypeParam, vars []hm.TypeVariable, nonNull func(i int) bool) context.Context {
	outer := scopedTypeVars(ctx)
	scoped := make(hm.Subs, len(outer)+len(params))
	for tv, s := range outer {
		scoped[tv] = s
	}
	declared := declaredVars(ctx, len(params))
	for i, p := range params {
		name := hm.NamedVar(p.Name)
		// The written name is declared (a longer name needs that), and
		// stands for the type's rigid parameter.
		declared[name] = declaredVar{name, nonNull(i)}
		scoped[name] = vars[i]
	}
	ctx = context.WithValue(ctx, typeParamsKey{}, declared)
	own := make([]rigidVar, len(params))
	for i, p := range params {
		own[i] = rigidVar{tv: vars[i], letter: p.Name, owner: owner, ofType: true}
	}
	ctx = withRigidVars(ctx, own...)
	return context.WithValue(ctx, scopedTypeVarsKey{}, scoped)
}

// withoutTypeDeclParams takes a generic type's parameters back out of scope:
// for its statics, which belong to the type's name, not to an instance, so
// no argument says what the parameters are there.
func withoutTypeDeclParams(ctx context.Context, t *Type, params []*TypeParam) context.Context {
	if len(t.typeParams) == 0 {
		return ctx
	}
	names := map[hm.TypeVariable]bool{}
	for _, p := range params {
		names[hm.NamedVar(p.Name)] = true
	}
	scoped := hm.NewSubs()
	for tv, s := range scopedTypeVars(ctx) {
		if !names[tv] {
			scoped[tv] = s
		}
	}
	vars := map[hm.TypeVariable]declaredVar{}
	for tv, d := range typeParamVars(ctx) {
		if !names[tv] {
			vars[tv] = d
		}
	}
	ctx = context.WithValue(ctx, typeParamsKey{}, vars)
	ctx = withoutRigidVars(ctx, t.typeParams...)
	return context.WithValue(ctx, scopedTypeVarsKey{}, scoped)
}

// planGenericSuper checks an implemented interface's arguments as written,
// returning them in terms of sub's own parameters for addGenericSuper. A
// non-generic interface takes no arguments (nil) and is linked by the
// caller. It links nothing itself, so a clause can be checked whole first.
func planGenericSuper(ctx context.Context, env hm.Env, fresh hm.Fresher, sub, super *Type, sym *Symbol, argNodes []TypeNode) ([]hm.Type, error) {
	if !super.IsGeneric() {
		if len(argNodes) > 0 {
			return nil, NewInferError(fmt.Errorf("type %s does not take type arguments", super), sym)
		}
		return nil, nil
	}
	if len(argNodes) == 0 {
		return nil, NewInferError(genericTypeNeedsArgsError(super), sym)
	}
	args, err := inferTypeArgs(ctx, env, fresh, argNodes)
	if err != nil {
		return nil, err
	}
	if super.Origin() == sub.Origin() {
		return nil, NewInferError(fmt.Errorf("%s can't implement itself", sub), sym)
	}
	if reachesOrigin(super, sub, map[*Type]bool{}) {
		return nil, NewInferError(fmt.Errorf("%s can't implement %s, which implements %s already", sub, super, sub), sym)
	}
	inst, err := instantiateNamed(super, args, sym)
	if err != nil {
		return nil, err
	}
	check := implementsCheck{sub: sub, inst: inst.(*Type), sym: sym}
	if err := check.validate(); err != nil {
		return nil, err
	}
	return check.inst.typeArgs, nil
}

type implementsCheck struct {
	sub, inst *Type
	sym       *Symbol
}

// Widening or narrowing sub must preserve this interface view. Even
// an empty interface is nominal in its arguments; its members alone
// cannot tell us whether the declaration is sound.
func (c implementsCheck) validate() error {
	sub, inst, sym := c.sub, c.inst, c.sym
	var err error
	pending := walkVariance(inst, hm.Covariant, func(v hm.TypeVariable, use varianceUse) bool {
		i := slices.Index(sub.typeParams, v)
		if i < 0 && use.captured {
			// An enclosing declaration's.
			return true
		}
		if i < 0 {
			err = NewInferError(fmt.Errorf("%s can't implement %s: %s is not a type parameter of %s", sub, inst, v, sub), sym)
			return false
		}
		declared := hm.VarianceAt(sub.variances, i)
		if declared != hm.Invariant && use.pos != declared {
			if waits := awaitingVariance(inst); waits != nil {
				// What it implements may yet vary as declared.
				waits.inference.checks = append(waits.inference.checks, c.validate)
				return false
			}
			err = NewInferError(fmt.Errorf("%s can't be %s in %s: it implements %s, where %s occurs in %s position", sub, declared, v, inst, v, withArticle(use.pos.String())), sym)
			return false
		}
		return true
	})
	if err == nil && pending != nil {
		// One unknown record is enough: its completion rechecks the
		// whole clause and may wait on the next record in turn.
		pending.pendingImplements = append(pending.pendingImplements, c.validate)
	}
	return err
}

// inferTypeArgs resolves the type arguments written for a type reference,
// reporting every one that fails rather than just the first.
func inferTypeArgs(ctx context.Context, env hm.Env, fresh hm.Fresher, argNodes []TypeNode) ([]hm.Type, error) {
	args := make([]hm.Type, len(argNodes))
	var failed []error
	for i, n := range argNodes {
		t, err := n.Infer(ctx, env, fresh)
		if err != nil {
			failed = append(failed, err)
			continue
		}
		args[i] = t
	}
	switch len(failed) {
	case 0:
		return args, nil
	case 1:
		return nil, failed[0]
	}
	var errs InferenceErrors
	for _, err := range failed {
		errs.addTypeErrors(err)
	}
	return nil, &errs
}

// checkGenericSupersAgree rejects a type that reaches one generic interface
// for two different arguments through the interfaces it implements:
// `Const[a] implements Node[a] & IntNode[a]` with `IntNode[z] implements
// Node[Int!]` would make a Const[String!] both a Node[String!] and a
// Node[Int!], so what a Node's arguments are wouldn't say what its values'
// are (see checkPatternArgsDetermined, receiverPlan).
//
// Two arguments made of fragments' records may turn out to be the same type or
// not once the fields of those are known (see awaitsFields). Neither is
// assumed: the check is made again then.
func checkGenericSupersAgree(t *Type, node SourceLocatable) error {
	var undecided *Type
	reached := map[*Type]*Type{}
	seen := map[*Type]bool{}
	queue := t.selfInstance().Supertypes()
	for len(queue) > 0 {
		s, ok := queue[0].(*Type)
		queue = queue[1:]
		if !ok || s.Kind != InterfaceKind || seen[s] {
			continue
		}
		seen[s] = true
		if s.origin != nil {
			if prev, ok := reached[s.origin]; ok && !prev.Eq(s) {
				_, unready := recordsIn(prev)
				if len(unready) == 0 {
					_, unready = recordsIn(s)
				}
				if len(unready) == 0 {
					return NewInferError(fmt.Errorf("%s implements %s twice, as %s and as %s: a type implements one instance of a generic interface", t, s.origin, prev, s), node)
				}
				undecided = unready[0]
			}
			reached[s.origin] = s
		}
		queue = append(queue, s.Supertypes()...)
	}
	if undecided != nil {
		// Waiting for one is enough: checking again may wait for the next.
		undecided.pendingImplements = append(undecided.pendingImplements, func() error {
			return checkGenericSupersAgree(t, node)
		})
	}
	if t.IsGeneric() {
		for iface, view := range reached {
			plan := receiverPlan{}
			plan.project(view, func(t hm.Type) hm.Type { return t })
			setIn(&t.receiverPlans, iface, plan)
		}
	}
	return nil
}

// superLink is one interface of an implements clause, checked before any of
// the clause is linked (see planImplements).
type superLink struct {
	super *Type
	// args are the generic interface's arguments, in terms of the
	// implementer's own parameters (see planGenericSuper).
	args []hm.Type
	// local reports whether the interface is declared beside the
	// implementer, so it can index it among its implementers.
	local bool
}

// planImplements checks the whole implements clause of sub: every name,
// generic arguments and repetitions. Any error rejects the clause; sub and
// its interfaces stay as they were, so a rejected declaration leaves no
// link behind on an earlier one (a REPL entry, say).
func planImplements(ctx context.Context, env TypeScope, fresh hm.Fresher, sub *Type, names []*Symbol, args [][]TypeNode) ([]superLink, error) {
	var errs InferenceErrors
	supers := resolveTypeRefs(env, names, InterfaceKind, &errs)
	links := make([]superLink, 0, len(supers))
	for idx, super := range supers {
		if super == nil {
			continue
		}
		sym := names[idx]
		if err := checkImplementsOnce(names, idx, env); err != nil {
			errs.addTypeErrors(err)
			continue
		}
		superArgs, err := planGenericSuper(ctx, env, fresh, sub, super, sym, typeRefArgs(args, idx))
		if err != nil {
			errs.addTypeErrors(err)
			continue
		}
		local, found := env.LocalNamedType(sym.Name)
		links = append(links, superLink{super: super, args: superArgs, local: found && local == TypeScope(super)})
	}
	if errs.HasErrors() {
		return nil, &errs
	}
	return links, nil
}

// checkImplementsOnce rejects the idx-th interface of an implements clause
// when an earlier one names the same generic interface: a type implements
// one instance of it, as its supertypes keep one per generic interface.
func checkImplementsOnce(impls []*Symbol, idx int, env TypeScope) error {
	t, found := env.NamedType(impls[idx].Name)
	if !found {
		return nil
	}
	tt, ok := t.(*Type)
	if !ok || !tt.IsGeneric() {
		return nil
	}
	for _, prev := range impls[:idx] {
		if p, found := env.NamedType(prev.Name); found && p == t {
			return NewInferError(fmt.Errorf("%s is implemented twice: a type implements one instance of a generic interface", tt), impls[idx])
		}
	}
	return nil
}

// reachesOrigin reports whether from is target, or has it among its
// supertypes, by origin: a generic interface implementing an instance of
// itself (`interface A[a] implements A[[a]!]`) would have supertypes
// without end.
func reachesOrigin(from, target *Type, seen map[*Type]bool) bool {
	from = from.Origin()
	if from == target.Origin() {
		return true
	}
	if seen[from] {
		return false
	}
	seen[from] = true
	for _, gs := range from.genericSupers {
		if reachesOrigin(gs.super, target, seen) {
			return true
		}
	}
	for _, i := range from.interfaces {
		if it, ok := i.(*Type); ok && reachesOrigin(it, target, seen) {
			return true
		}
	}
	return false
}

// addGenericSuper records super[args] among t's supertypes, replacing what
// an earlier hoisting pass recorded for super.
func (t *Type) addGenericSuper(super *Type, args []hm.Type) {
	for i, gs := range t.genericSupers {
		if gs.super == super {
			t.genericSupers[i].args = args
			return
		}
	}
	t.genericSupers = append(t.genericSupers, genericSuper{super: super, args: args})
}

// unionMemberLink is how a union links one of its members, checked before
// any member of the union is linked (see UnionDecl.linkMembers).
type unionMemberLink struct {
	member *Type
	// local reports whether the member is declared beside the union, so
	// it can record the union among its own supertypes.
	local bool
	// generic: either the union or the member is generic, linked with
	// memberArgs (nil unless the member is generic) and superArgs.
	generic    bool
	memberArgs []hm.Type
	superArgs  []hm.Type
}

// planUnionMember checks member, the idx-th member of the union u declares,
// and returns how to link it. A generic member's arguments must be distinct
// parameters of the union (`union Either[a, b] = Lft[a] | Rgt[b]`): then
// each of the member's instances belongs to exactly one family of the
// union's instances, so matching a value of the union by its runtime type
// (its member's origin) is sound. The member gets the union as a supertype,
// its parameters standing for the union's ones its arguments name, and the
// union's others for any type.
func (u *UnionDecl) planUnionMember(ctx context.Context, env TypeScope, fresh hm.Fresher, union, member *Type, idx int) (unionMemberLink, error) {
	sym := u.Members[idx]
	link := unionMemberLink{member: member}
	if local, found := env.LocalNamedType(sym.Name); found && local == TypeScope(member) {
		link.local = true
	}
	argNodes := typeRefArgs(u.MemberArgs, idx)
	if !union.IsGeneric() && !member.IsGeneric() {
		if len(argNodes) > 0 {
			return link, NewInferError(fmt.Errorf("type %s does not take type arguments", member), sym)
		}
		return link, nil
	}
	link.generic = true
	if member.IsGeneric() {
		if len(argNodes) == 0 {
			return link, NewInferError(genericTypeNeedsArgsError(member), sym)
		}
		args, err := inferTypeArgs(ctx, env, fresh, argNodes)
		if err != nil {
			return link, err
		}
		inst, err := instantiateNamed(member, args, sym)
		if err != nil {
			return link, err
		}
		link.memberArgs = inst.(*Type).typeArgs
		seen := map[hm.TypeVariable]bool{}
		for i, a := range link.memberArgs {
			tv, _, ok := union.paramOf(a)
			if !ok || seen[tv] {
				return link, NewInferError(fmt.Errorf("union member %s: type argument %s must be one of %s's own type parameters (%s), each used once", inst, argNodeString(argNodes, i), union, union.typeParamNames()), sym)
			}
			seen[tv] = true
		}
	} else if len(argNodes) > 0 {
		return link, NewInferError(fmt.Errorf("type %s does not take type arguments", member), sym)
	}
	if !union.IsGeneric() {
		// Only one of the member's instances would be of the union, and
		// values can't be told apart by their arguments at runtime.
		return link, NewInferError(fmt.Errorf("union member %s: a union that isn't generic can't have a generic member; declare %s[%s]", sym.Name, union, member.typeParamNames()), sym)
	}
	// The union, seen from the member: its parameters the member's
	// arguments name are the member's corresponding parameters.
	toMember := hm.NewSubs()
	for i, a := range link.memberArgs {
		tv, _, _ := union.paramOf(a)
		toMember.Add(tv, member.typeParams[i])
	}
	link.superArgs = make([]hm.Type, len(union.typeParams))
	for i, p := range union.typeParams {
		link.superArgs[i] = hm.Type(p).Apply(toMember).(hm.Type)
	}
	return link, nil
}

// apply links the member planUnionMember checked into union.
func (link unionMemberLink) apply(union *Type) {
	member := link.member
	if !link.generic {
		if link.local {
			union.LinkMember(member)
		} else {
			union.AddMember(member)
		}
		return
	}
	union.AddMember(member)
	if link.memberArgs != nil {
		if union.memberArgs == nil {
			union.memberArgs = map[*Type][]hm.Type{}
		}
		union.memberArgs[member] = link.memberArgs
	}
	if link.local {
		member.addGenericSuper(union, link.superArgs)
	}
}

func argNodeString(nodes []TypeNode, i int) string {
	if i < len(nodes) {
		return typeNodeString(nodes[i])
	}
	return "?"
}

// genericSuperInstance returns the instance of super that t (an origin)
// declares it implements, in terms of t's own parameters, if it does.
func (t *Type) genericSuperInstance(super *Type) (*Type, bool) {
	for _, gs := range t.Origin().genericSupers {
		if gs.super == super {
			return super.Instantiate(gs.args), true
		}
	}
	return nil, false
}

// flexibleParams maps a generic type's rigid parameters to flexible
// variables of the same names and bounds: its constructor's, which each
// call instantiates. They are recorded, so that a type of the constructor's
// signature can be read for an instance (ctorTypeFor).
func flexibleParams(t *Type) hm.Subs {
	subs := hm.NewSubs()
	t.ctorVars = make([]hm.TypeVariable, len(t.typeParams))
	for i, p := range t.typeParams {
		t.ctorVars[i] = hm.Freshen(p)
		subs.Add(p, t.ctorVars[i])
	}
	return subs
}

// ctorTypeFor reads a type from a generic type's constructor signature for
// the instance t: what decoding into a Box[Int!] passes for `value: a`.
func (t *Type) ctorTypeFor(ct hm.Type) hm.Type {
	if t.origin == nil || ct == nil {
		return ct
	}
	subs := hm.NewSubs()
	for i, v := range t.origin.ctorVars {
		if i < len(t.typeArgs) {
			subs.Add(v, t.typeArgs[i])
		}
	}
	return ct.Apply(subs).(hm.Type)
}

// instantiateNamed resolves a generic type applied to arguments in source,
// `Box[Int!]`.
func instantiateNamed(t *Type, args []hm.Type, node SourceLocatable) (hm.Type, error) {
	origin := t.Origin()
	if !origin.IsGeneric() {
		return nil, NewInferError(fmt.Errorf("type %s does not take type arguments", origin), node)
	}
	if len(args) != len(origin.typeParams) {
		return nil, NewInferError(fmt.Errorf("type %s takes %s (%s), got %d", origin, plural(len(origin.typeParams), "type argument"), origin.typeParamNames(), len(args)), node)
	}
	for i, p := range origin.typeParams {
		for _, c := range p.Bounds() {
			if _, err := hm.Assignable(args[i], hm.Bound(hm.Freshen(p.Unbounded()), c)); err != nil {
				return nil, NewInferError(fmt.Errorf("type argument %s of %s: %w", args[i], origin, err), node)
			}
		}
		if origin.paramNonNull(i) && !typeIsNonNull(args[i]) {
			return nil, NewInferError(fmt.Errorf("type argument %s of %s: %s", args[i], origin, whyNotNonNull(args[i], fmt.Sprintf("%s requires a non-null type (it is declared %s[%s])", origin, origin, strings.Join(origin.paramRequirements(), ", ")))), node)
		}
	}
	return origin.Instantiate(args), nil
}

// checkPatternArgsDetermined reports, with a patternArgsError, a type pattern
// on an instance of a generic type (`c: Const[String!]!`) that can't match by
// its origin alone, taking every Const: that is only sound when every value of
// the operand's type that has the pattern's origin has the pattern's arguments
// too. A case's or a rescue's arm then asks a value which instance it was made
// as (see CaseClause.byInstance). A handle's clause can't: what is emitted goes
// to the one clause a handler has for its origin, as rows have one type for
// each. `l: Lft[String!]!` on an Either[String!, Int!] qualifies (an Lft[x] is
// an Either[x, ...] only for x = String!), but on a Node[Int!] that any
// Const[x] implements, `Const[String!]` would also match a Const[Int!].
//
// operands lists the types the operand's values may have where the pattern
// is tried (see patternOperandLeaves).
//
// A list, map or record pattern holds to the same rule for what it holds.
// Such a value matches by the element types it recorded where it was built,
// but where those don't settle it (they still hold type variables, differ
// from the pattern's in a generic type's arguments, or fit no arm of an
// exhaustive case: see recordedFits and Case.Eval) it matches by its
// elements, by origin each by its own: `[Box[String!]!]!` would take a list of
// Box[Int!] that a `[Box[String!]!]! | [Box[Int!]!]!` operand may hold.
// So each element pattern is checked against the element types of every
// list, map or record the operand may be; nested is set for those, which no
// arm of their own can take first.
func checkPatternArgsDetermined(pattern hm.Type, operands []hm.Type, nested bool) error {
	if opts, ok := unionOptions(pattern); ok {
		// An inline union pattern takes what any of its options does.
		for _, p := range opts {
			if err := checkPatternArgsDetermined(p, operands, nested); err != nil {
				return err
			}
		}
		return nil
	}
	if elem, ok := listElementTarget(pattern); ok {
		return checkElementPatternArgs(elem, operands, listElementTarget)
	}
	if val, ok := MapElem(pattern); ok {
		return checkElementPatternArgs(val, operands, MapElem)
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
			} else if !isRigidTypeVar(o) {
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
				if err := checkPatternArgsDetermined(wt, patternOperandLeaves(ht), true); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if pmod.origin == nil {
		return nil
	}
	origin := pmod.origin
	if origin.Kind == UnionKind {
		// A union pattern matches its members' values, each by its own
		// origin: each must be told apart.
		for _, m := range pmod.GetMembers() {
			if err := checkPatternArgsDetermined(m.(hm.Type), operands, nested); err != nil {
				return err
			}
		}
		return nil
	}
	fresh := make([]hm.Type, len(origin.typeParams))
	vars := make([]hm.TypeVariable, len(origin.typeParams))
	for i, p := range origin.typeParams {
		vars[i] = hm.Freshen(p.Unbounded())
		fresh[i] = vars[i]
	}
	erased := hm.NonNullType{Type: origin.Instantiate(fresh)}
	for _, o := range operands {
		o = hm.NonNullType{Type: unwrapNonNull(o)}
		if isRigidTypeVar(o) {
			return &patternArgsError{pattern: pattern, origin: origin,
				reason: fmt.Sprintf("a value of type %s may be a %s of any type arguments", unwrapNonNull(o), origin)}
		}
		// What a value of the option that has the pattern's origin says
		// of its arguments: the option is a supertype of the origin's
		// instances (an Either[String!, Int!] of Lft[String!]), or, for an
		// interface or union pattern, one of them is its supertype (a
		// Box[Int!] of Container[Int!]).
		subs, err := hm.AssignableUncommitted(erased, o)
		if err != nil {
			subs, err = hm.AssignableUncommitted(o, erased)
		}
		if err != nil {
			// An option that holds none of the origin's values can't
			// match, whatever the arguments. One that might, by origin,
			// without saying what its arguments are, can.
			if om, ok := unwrapNonNull(o).(*Type); ok && mayHoldOrigin(om, origin) {
				hint := "match a type that isn't generic"
				if !nested && om.origin == nil {
					// An earlier arm can take the option's values first
					// (see patternOperandLeavesPast), unless it is of a
					// generic type itself, where this pattern's own
					// option would refuse it the same way.
					hint = fmt.Sprintf("match %s in an earlier arm, or %s", o, hint)
				}
				return &patternArgsError{pattern: pattern, origin: origin, hint: hint,
					reason: fmt.Sprintf("a %s may be a %s too, without saying what its type arguments are", o, origin)}
			}
			continue
		}
		for _, tv := range vars {
			bound, ok := subs[tv]
			determined := ok
			for _, other := range vars {
				if ok && bound.FreeTypeVar().Contains(other) {
					determined = false
				}
			}
			if !determined {
				return &patternArgsError{pattern: pattern, origin: origin,
					reason: fmt.Sprintf("a %s doesn't say what %s's type arguments are", o, origin),
					hint:   "match a type whose arguments it does say, or one that isn't generic"}
			}
		}
		if err := checkPatternNullability(pattern, pmod, origin, erased, vars, subs, o); err != nil {
			return err
		}
		// The values have the arguments o says, or, by o's variance,
		// others in their place (see checkPatternVariance); either way
		// the pattern must take them: name the same ones, or, by its own
		// variance, wider ones. One still unknown is what the pattern says
		// from here on.
		said := origin.Instantiate(applyAll(fresh, subs))
		if _, err := hm.Assignable(said, pmod); err != nil {
			return &patternArgsError{pattern: pattern, origin: origin,
				reason: fmt.Sprintf("the operand may be a %s", said),
				hint:   "match the type arguments the operand's type says"}
		}
		if err := checkPatternVariance(pattern, pmod, origin, erased, vars, o); err != nil {
			return err
		}
	}
	return nil
}

// patternArgsError is why a type pattern on an instance of origin can't match
// by that alone (see checkPatternArgsDetermined): what else the operand may
// hold, and what to match instead, if anything. It reads as a handle clause's.
type patternArgsError struct {
	pattern      hm.Type
	origin       *Type
	reason, hint string
}

func (e *patternArgsError) Error() string {
	msg := fmt.Sprintf("pattern %s can't be told apart from other %s values: %s, and a handler has just one clause for every %s", e.pattern, e.origin, e.reason, e.origin)
	if e.hint != "" {
		msg += "; " + e.hint
	}
	return msg
}

// inferPatternArgs returns the instance of origin that a type pattern naming
// it without arguments (`c: Cmd! =>`) matches: the one the operand's type says
// its values of origin are, or the join of them, which variance allows
// (Cmd[+m]: Cmd[At!] and Cmd[Name!] values are Cmd[Msg!]s). Where the types
// say several that nothing joins, or none, there is no one instance to bind,
// and the pattern has to say which it is for. (One that says none
// itself, like the Tag of `union U[a] = Box[a] | Tag`, is a value of the
// instance the others say.) It is nil when operands (see
// patternOperandOptions) hold no value of origin. Its result must still pass
// checkPatternArgsDetermined. Messages spell types as they're written in env.
// handler is set for a handle clause, for which writing the arguments wouldn't
// do.
func inferPatternArgs(env hm.Env, origin *Type, operands []hm.Type, handler bool) (hm.Type, error) {
	name := spelledIn(env, origin)
	unsaid := func(o hm.Type) error {
		if handler {
			return fmt.Errorf("can't tell %[1]s's type arguments: %[2]s doesn't say what they are, and a handler has just one clause for every %[1]s; match a type whose arguments it does say, or one that isn't generic", name, spelledIn(env, o))
		}
		return fmt.Errorf("can't tell %[1]s's type arguments: %[2]s doesn't say what they are; write the ones to match, `%[1]s[…]! =>`, or match a type that isn't generic", name, spelledIn(env, o))
	}
	vars := make([]hm.TypeVariable, len(origin.typeParams))
	fresh := make([]hm.Type, len(origin.typeParams))
	for i, p := range origin.typeParams {
		vars[i] = hm.Freshen(p.Unbounded())
		fresh[i] = vars[i]
	}
	erased := hm.NonNullType{Type: origin.Instantiate(fresh)}
	var joined hm.Type
	var silent []hm.Type
	for _, o := range operands {
		o = hm.NonNullType{Type: unwrapNonNull(o)}
		if isRigidTypeVar(o) {
			return nil, unsaid(o)
		}
		subs, err := hm.AssignableUncommitted(erased, o)
		if err != nil {
			subs, err = hm.AssignableUncommitted(o, erased)
		}
		if err != nil {
			if om, ok := unwrapNonNull(o).(*Type); ok && mayHoldOrigin(om, origin) {
				return nil, unsaid(o)
			}
			continue
		}
		args := applyAll(fresh, subs)
		for _, r := range eitherNullability(origin, erased, vars, subs, o) {
			// The one that takes both, if origin varies in it.
			if hm.VarianceAt(origin.variances, r.param) == hm.Contravariant {
				args[r.param] = hm.NonNull(args[r.param])
			} else {
				args[r.param] = hm.Nullable(args[r.param])
			}
		}
		said := hm.NonNullType{Type: origin.Instantiate(args)}
		if !concreteHint(said) {
			if mod, ok := unwrapNonNull(o).(*Type); ok && mod.origin == origin {
				return nil, fmt.Errorf("can't tell %[1]s's type arguments: nothing says what those of %[2]s are yet; write them, `%[1]s[…]! =>`", name, spelledIn(env, o))
			}
			silent = append(silent, o)
			continue
		}
		if joined == nil {
			joined = said
			continue
		}
		merged, _, err := hm.MergeTypes(joined, said)
		if err == nil {
			if m, ok := unwrapNonNull(merged).(*Type); !ok || m.origin != origin {
				err = fmt.Errorf("not a %s", origin)
			}
		}
		if err != nil {
			hint := "write the ones to match, `%[1]s[…]! =>`"
			if handler {
				hint = "write ones that take both, `%[1]s[…]! =>`, if any do"
			}
			return nil, fmt.Errorf("can't tell %[1]s's type arguments: it may be a %[2]s or a %[3]s; "+hint, name, spelledIn(env, joined), spelledIn(env, said))
		}
		joined = merged
	}
	for _, o := range silent {
		if joined == nil || holdsTypeVars(o) {
			return nil, unsaid(o)
		}
		if _, err := hm.AssignableUncommitted(o, joined); err != nil {
			return nil, unsaid(o)
		}
	}
	return joined, nil
}

// checkElementPatternArgs checks elem, the element pattern of a list or map
// pattern, against the elements of each of the operands that elementOf says
// is such a list or map (see checkPatternArgsDetermined).
func checkElementPatternArgs(elem hm.Type, operands []hm.Type, elementOf func(hm.Type) (hm.Type, bool)) error {
	for _, o := range operands {
		oe, ok := elementOf(o)
		if !ok {
			if !isRigidTypeVar(o) {
				continue
			}
			// A value of a type variable may hold elements of any type.
			oe = o
		}
		if err := checkPatternArgsDetermined(elem, patternOperandLeaves(oe), true); err != nil {
			return err
		}
	}
	return nil
}

// isRigidTypeVar reports whether t is a type variable of the generic
// declaration being checked: a type its callers pick, so any type at all.
func isRigidTypeVar(t hm.Type) bool {
	switch v := unwrapNonNull(t).(type) {
	case hm.TypeVariable:
		return v.IsRigid()
	case hm.NullableTypeVariable:
		return v.TypeVariable.IsRigid()
	}
	return false
}

// mayHoldOrigin reports whether a value of o, an operand option that isn't
// related to origin's instances by subtyping, may have origin all the same.
// An object's values have its own origin and no other. An interface's or
// union's may when it is related to origin by declaration, for arguments
// that just don't line up. And any two interfaces may share a value, neither
// extending the other: a type implementing both a Read[String!] and Named is
// a Named that `Read[Int!]!` would match.
func mayHoldOrigin(o, origin *Type) bool {
	if o.Kind == ObjectKind {
		return false
	}
	if o.Kind == InterfaceKind && origin.Kind == InterfaceKind {
		return true
	}
	return reachesOrigin(origin, o, map[*Type]bool{}) || reachesOrigin(o, origin, map[*Type]bool{})
}

// patternOperandLeaves lists the types a value of operand may have, as far
// as matching goes: an inline union's options and a named union's members,
// recursively.
func patternOperandLeaves(operand hm.Type) []hm.Type {
	return patternOperandOptions(operand, nil)
}

// patternOperandOptions is patternOperandLeaves, but for instances of the
// generic union whole, if any: those say their own type arguments, which their
// members needn't all.
func patternOperandOptions(operand hm.Type, whole *Type) []hm.Type {
	if opts, ok := unionOptions(operand); ok {
		var out []hm.Type
		for _, o := range opts {
			out = append(out, patternOperandOptions(o, whole)...)
		}
		return out
	}
	if mod, ok := unwrapNonNull(operand).(*Type); ok && mod.Kind == UnionKind && mod.SourceSchema == nil && mod.Origin() != whole {
		var out []hm.Type
		for _, m := range mod.GetMembers() {
			if mt, ok := m.(hm.Type); ok {
				out = append(out, patternOperandOptions(hm.NonNullType{Type: mt}, whole)...)
			}
		}
		return out
	}
	return []hm.Type{operand}
}

// patternOperandLeavesPast is patternOperandLeaves for an arm tried after
// the prior ones: without the options whose values an earlier arm takes,
// every one. That is an arm naming the option itself, or an interface that
// takes values by their shape (see structural.go), which the option's all
// have. An arm on any other supertype doesn't count: it takes the types
// declared to implement it, which a value that has the option's shape alone
// isn't. Nor does a list, map or record option: it matches an arm by the
// type it recorded, which its static type doesn't promise.
func patternOperandLeavesPast(operand hm.Type, prior []*CaseClause) []hm.Type {
	return optionsPast(patternOperandLeaves(operand), prior)
}

// optionsPast returns those of options that reach an arm tried after the prior
// ones (see patternOperandLeavesPast).
func optionsPast(options []hm.Type, prior []*CaseClause) []hm.Type {
	return slices.DeleteFunc(slices.Clone(options), func(o hm.Type) bool {
		om, ok := unwrapNonNull(o).(*Type)
		if !ok || isRecordModule(om) || om.isCollection() {
			return false
		}
		o = hm.NonNullType{Type: om}
		return slices.ContainsFunc(prior, func(p *CaseClause) bool {
			pm, ok := unwrapNonNull(p.matchType).(*Type)
			return ok && !isRecordModule(pm) && typeFits(o, p.matchType) &&
				(pm.isStructural() || typeFits(p.matchType, o))
		})
	})
}

func applyAll(ts []hm.Type, subs hm.Subs) []hm.Type {
	out := make([]hm.Type, len(ts))
	for i, t := range ts {
		out[i] = t.Apply(subs).(hm.Type)
	}
	return out
}

// typeArgsMismatch says why two instances of one generic type differ: the
// first pair of arguments that aren't the same type.
func typeArgsMismatch(have, want *Type) string {
	for i := range have.typeArgs {
		if i >= len(want.typeArgs) {
			break
		}
		h, w := have.typeArgs[i], want.typeArgs[i]
		if h.Eq(w) && w.Eq(h) {
			continue
		}
		p := have.origin.typeParams[i]
		if ce, ok := boundMismatch(h, w); ok {
			return fmt.Sprintf("its type argument %s is %s, which won't do for `%s: %s`: %s", p, h, writtenName(ce.Var), ce.Constraint.Name(), ce.Why)
		}
		switch hm.VarianceAt(have.origin.variances, i) {
		case hm.Covariant:
			if hm.IsSubtypeOf(h, w) {
				continue
			}
			return fmt.Sprintf("its type argument %s is %s, which is no %s, and %s is covariant in %s: only %s or a subtype of it will do", p, h, w, have.origin, p, w)
		case hm.Contravariant:
			if hm.IsSubtypeOf(w, h) {
				continue
			}
			return fmt.Sprintf("its type argument %s is %s, of which %s is no subtype, and %s is contravariant in %s: only %s or a supertype of it will do", p, h, w, have.origin, p, w)
		}
		return fmt.Sprintf("its type argument %s is %s, not %s, and must match exactly: %s is invariant in %s (%s)", p, h, w, have.origin, p, have.origin.explainVariance(i))
	}
	return ""
}

// supertypeArgsMismatch says why have isn't want, an instance of a generic
// interface it implements or union it is a member of, when it is another
// instance of that.
func supertypeArgsMismatch(have, want hm.Type) string {
	haveMod, ok := unwrapNonNull(have).(*Type)
	if !ok {
		return ""
	}
	wantMod, ok := unwrapNonNull(want).(*Type)
	if !ok || wantMod.origin == nil {
		return ""
	}
	if member, ok := wantMod.MemberLike(haveMod).(*Type); ok {
		// Only the member can keep it out: a union takes whatever its
		// members do.
		if reason := typeArgsMismatch(haveMod, member); reason != "" {
			return fmt.Sprintf("it isn't the %s that %s holds: %s", member, wantMod, reason)
		}
		return ""
	}
	for _, s := range haveMod.Supertypes() {
		if super, ok := s.(*Type); ok && super.origin == wantMod.origin {
			if reason := typeArgsMismatch(super, wantMod); reason != "" {
				return fmt.Sprintf("it is a %s, and %s", super, reason)
			}
		}
	}
	return ""
}

// typeIsNonNull reports whether no value of type t is null, whatever its
// variables stand for.
func typeIsNonNull(t hm.Type) bool {
	switch v := hm.ResolveWeak(t).(type) {
	case hm.NonNullType, *hm.FunctionType:
		return true
	case *hm.UnionType:
		return !slices.ContainsFunc(v.Options, func(o hm.Type) bool { return !typeIsNonNull(o) })
	}
	return false
}

// whyNotNonNull says why t won't do where a non-null type is required, as
// requires says, and what will.
func whyNotNonNull(t hm.Type, requires string) string {
	switch v := hm.ResolveWeak(t).(type) {
	case hm.TypeVariable:
		return fmt.Sprintf("%s, and %s may stand for a type that isn't; %s, or write %s! for its non-null form", requires, v, declareIt(v, true), writtenName(v))
	case hm.NullableTypeVariable:
		return fmt.Sprintf("%s, and %s may be null", requires, v)
	case DecodedType, *Type:
		return fmt.Sprintf("%s, and %s may be null; write %s!", requires, v, v)
	}
	return fmt.Sprintf("%s, and %s may be null", requires, t)
}

// paramRequirements lists a generic type's parameters with what each asks of
// the type it stands for, `a: Ordered!`, without how it varies.
func (t *Type) paramRequirements() []string {
	params := make([]string, len(t.typeParams))
	for i, tv := range t.typeParams {
		params[i] = requiredParam(writtenName(tv), tv.Bounds(), t.paramNonNull(i)).String()
	}
	return params
}

// requiredParam is a type parameter asking for bounds, and for a non-null type
// if nonNull.
func requiredParam(name string, bounds []hm.Constraint, nonNull bool) *TypeParam {
	p := &TypeParam{Name: name}
	for _, c := range bounds {
		p.Bounds = append(p.Bounds, TypeBound{NamedTypeNode: &NamedTypeNode{Name: c.Name()}})
	}
	if nonNull {
		if len(p.Bounds) == 0 {
			p.NonNull = true
		} else {
			p.Bounds[len(p.Bounds)-1].NonNull = true
		}
	}
	return p
}

// typeParamNames lists a generic type's parameters as declared, `a, b`.
func (t *Type) typeParamNames() string {
	names := make([]string, len(t.typeParams))
	for i, p := range t.typeParams {
		names[i] = p.String()
	}
	return strings.Join(names, ", ")
}

// genericTypeNeedsArgsError reports a generic type named without arguments
// where a type is expected.
func genericTypeNeedsArgsError(t *Type) error {
	return fmt.Errorf("type %s takes type arguments: write %s[%s]", t, t, t.typeParamNames())
}

// bareGenericTypeError is genericTypeNeedsArgsError for t named without a
// qualifier in env. An unqualified import never shadows a builtin type, so where
// t is one, a type of its name that an import declares, such as a schema's
// `scalar Map`, may be what was meant: say how to reach it.
func bareGenericTypeError(env hm.Env, t *Type) error {
	err := genericTypeNeedsArgsError(t)
	if !isPreludeType(t) {
		return err
	}
	imported := importedTypes(env, t.Named)
	if len(imported) == 0 {
		return err
	}
	return fmt.Errorf("%w, or %s for the imported one", err, strings.Join(imported, " or "))
}

// importedTypes lists the types called name that the imports in env declare, as
// they are written: `Atlas.Map`, `Charts.List[a]`.
func importedTypes(env hm.Env, name string) []string {
	found := map[string]bool{}
	var walk func(env hm.Env)
	walk = func(env hm.Env) {
		switch e := env.(type) {
		case *OverlayTypeScope:
			walk(e.primary)
			walk(e.lexical)
		case *Type:
			for importName, scope := range e.NamedTypes() {
				origin, _ := e.LocalTypeOrigin(importName)
				if origin.Kind != BindingOriginImport || !origin.Qualified {
					continue
				}
				local, ok := scope.LocalNamedType(name)
				if !ok {
					continue
				}
				spelled := importName + "." + name
				if mod, ok := local.(*Type); ok && mod.IsGeneric() {
					spelled += "[" + mod.typeParamNames() + "]"
				}
				found[spelled] = true
			}
			if e.Parent != nil {
				walk(e.Parent)
			}
		}
	}
	walk(env)
	return slices.Sorted(maps.Keys(found))
}
