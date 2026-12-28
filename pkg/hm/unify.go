package hm

import (
	"fmt"
	"reflect"
	"slices"
)

// UnificationError represents errors during unification
type UnificationError struct {
	Have, Want Type
}

func (e UnificationError) Error() string {
	return fmt.Sprintf("cannot use %s as %s", e.Have, e.Want)
}

// Assignable attempts to unify two types, returning a substitution or error.
// If unification fails, it checks pure subtyping: have can be assigned to want
// if have is a subtype of want. It does not accept value-level coercions such
// as String -> ID/custom scalar; use AssignableWithCoercion at explicit Coerce
// boundaries instead.
func Assignable(have, want Type) (Subs, error) {
	subs, err := assignable(have, want, false)
	if err == nil {
		err = CommitWeak(subs)
	}
	if err != nil {
		return nil, err
	}
	return subs, nil
}

// AssignableUncommitted is Assignable without committing the weak variables
// its substitution binds, for checks that compose several substitutions
// first: the caller commits the one it keeps (CommitWeak).
func AssignableUncommitted(have, want Type) (Subs, error) {
	return assignable(have, want, false)
}

// AssignableWithCoercion is like Assignable, but additionally accepts explicit
// Coercible relationships such as String -> ID/custom scalar/enum. Use this
// only when the expression is wrapped in a runtime Coerce node.
func AssignableWithCoercion(have, want Type) (Subs, error) {
	subs, err := assignable(have, want, true)
	if err == nil {
		err = CommitWeak(subs)
	}
	if err != nil {
		return nil, err
	}
	return subs, nil
}

// AssignableWithCoercionUncommitted is to AssignableWithCoercion what
// AssignableUncommitted is to Assignable.
func AssignableWithCoercionUncommitted(have, want Type) (Subs, error) {
	return assignable(have, want, true)
}

func assignable(have, want Type, allowCoercion bool) (Subs, error) {
	return assignableAssuming(have, want, allowCoercion, nil)
}

// StructuralType is a type that values of other types inhabit by their
// shape, without the types declaring it among their Supertypes: Dang's own
// interfaces, which a type satisfies by having their fields.
type StructuralType interface {
	Type

	// SatisfiedBy reports whether every value of have is a value of this
	// type, by have's shape. It asks about the parts of the two shapes
	// through fits, which is assignability assuming the answer to this
	// question is yes, so that a recursive shape (an interface whose field
	// holds the interface) is judged coinductively. A substitution fits
	// returns is hypothetical: SatisfiedBy must not keep it, and must not
	// answer yes on the strength of one that binds a weak variable.
	SatisfiedBy(have Type, fits func(have, want Type) (Subs, error)) bool
}

// SumType is a type whose values are its members': a host language's named
// unions.
type SumType interface {
	Type

	// MemberLike returns the member that is an instance of the generic type
	// have is one of, for the union's own arguments, or nil when there is
	// none.
	MemberLike(have Type) Type
}

// assumptions are the pairs a structural check in progress assumes to hold
// (see StructuralType). They live on the stack of one check, so concurrent
// checks never see each other's.
type assumptions struct {
	pairs [][2]Type
}

func (a *assumptions) holds(have, want Type) bool {
	if a == nil {
		return false
	}
	for _, p := range a.pairs {
		if p[0].Eq(have) && p[1].Eq(want) {
			return true
		}
	}
	return false
}

// satisfiedStructurally reports whether have satisfies want, a structural
// type, assuming it does while the parts are checked.
func satisfiedStructurally(have Type, want StructuralType, assumed *assumptions) bool {
	if assumed.holds(have, want) {
		return true
	}
	inner := &assumptions{}
	if assumed != nil {
		inner.pairs = append(inner.pairs, assumed.pairs...)
	}
	inner.pairs = append(inner.pairs, [2]Type{have, want})
	return want.SatisfiedBy(have, func(h, w Type) (Subs, error) {
		return assignableAssuming(h, w, false, inner)
	})
}

func assignableAssuming(have, want Type, allowCoercion bool, assumed *assumptions) (Subs, error) {
	have, want = prune(have), prune(want)

	// Handle nullable type variables first (before regular TypeVariable,
	// since NullableTypeVariable embeds TypeVariable)
	if haveNTV, ok := have.(NullableTypeVariable); ok {
		switch want.(type) {
		case NonNullType, *FunctionType:
			// A function type is non-null as is: a required block
			// parameter can't be passed null.
			return nil, UnificationError{have, want}
		}
		// A rigid variable stands for whatever type the caller picks, which
		// may be non-null: a possibly-null value is no value of it. (The
		// same rigid variable made nullable, `a?`, is matched by
		// bindNullableVar.)
		if wantTV, ok := want.(TypeVariable); ok && wantTV.IsRigid() {
			return nil, UnificationError{have, want}
		}
		return bindNullableVar(haveNTV, want)
	}
	if wantNTV, ok := want.(NullableTypeVariable); ok {
		if haveTV, ok := have.(TypeVariable); ok {
			// An a is an a?, whatever a is, and so a b? when a is b.
			subs, err := bindVar(haveTV, wantNTV.TypeVariable)
			if _, ok := err.(UnificationError); ok {
				return nil, UnificationError{have, want}
			}
			return subs, err
		}
		if !wantNTV.IsRigid() && varOf(have) < 0 && !occursCheck(wantNTV.TypeVariable, have) {
			// A value of T where an a? is wanted: a is T!, the most a
			// can be. A parameter `x: a = null` (an a or nothing) is a?,
			// so an argument that may be null doesn't make a nullable.
			subs := NewSubs()
			if err := bind(subs, wantNTV.TypeVariable, NonNull(have)); err != nil {
				return nil, err
			}
			return subs, nil
		}
		subs, err := bindNullableVar(wantNTV, have)
		if _, ok := err.(UnificationError); ok {
			// bindNullableVar reports the variable as the value; it is the
			// target.
			return nil, UnificationError{have, want}
		}
		return subs, err
	}

	// Handle type variables
	if haveTV, ok := have.(TypeVariable); ok {
		return bindVar(haveTV, want)
	}
	if wantTV, ok := want.(TypeVariable); ok {
		// a! (an a known not to be null) is an a.
		if nn, ok := have.(NonNullType); ok && varOf(nn.Type) == wantTV {
			return NewSubs(), nil
		}
		subs, err := bindVar(wantTV, have)
		if _, ok := err.(UnificationError); ok {
			// bindVar reports the variable as the value; it is the target.
			return nil, UnificationError{have, want}
		}
		return subs, err
	}

	// Try Type.Eq first (simplest check)
	if have.Eq(want) {
		return NewSubs(), nil
	}

	// Handle inline union sources. Assigning from a union requires every
	// possible option to be assignable to the target. If the target is also a
	// union, each option may match any of the target union's options.
	if haveUnion, ok := have.(*UnionType); ok {
		return assignableFromUnion(haveUnion, want, allowCoercion, assumed)
	}

	// Functions are contravariant in what they are given (arguments and
	// block) and covariant in what they return.
	if haveFn, ok := have.(*FunctionType); ok {
		if wantFn, ok := want.(*FunctionType); ok {
			return assignableFunction(haveFn, wantFn, assumed)
		}
	}

	// Instances of a generic type: the same type constructor applied to
	// arguments that each relate as the type declares (see Variant): the
	// same type, by default. Instances of different generic types only
	// meet through supertypes.
	haveCtor, haveArgs := appliedOf(have)
	wantCtor, wantArgs := appliedOf(want)
	if haveCtor != nil && haveCtor == wantCtor {
		// Nothing else relates two instances of one type: not a
		// supertype, nor a shape, which would ignore the arguments.
		subs, err := assignableArgs(haveArgs, wantArgs, variancesOf(have), allowCoercion && coercesArgs(want), assumed)
		if err != nil {
			if _, ok := err.(ConstraintError); ok {
				return nil, err
			}
			return nil, UnificationError{have, want}
		}
		return subs, nil
	}

	// Handle composite types using Types() method
	haveTypes := have.Types()
	wantTypes := want.Types()

	if haveTypes != nil && wantTypes != nil && haveCtor == nil && wantCtor == nil {
		// Both have component types - but we must ensure they're the same
		// type constructor before unifying components.
		// For example, NonNullType{Int} and NullableFunctionType both have component
		// types, but they're different constructors and should not unify.
		//
		// TODO: cleaner way to do this
		if reflect.TypeOf(have) == reflect.TypeOf(want) {
			// Check length and unify components
			if len(haveTypes) != len(wantTypes) {
				return nil, UnificationError{have, want}
			}
			if labelled, ok := have.(Labelled); ok && !labelled.SameLabels(want) {
				return nil, UnificationError{have, want}
			}

			var subs = NewSubs()
			for i, comp1 := range haveTypes {
				comp2 := wantTypes[i]

				// Unify each component against the original component types, then
				// merge the resulting substitutions. Applying substitutions eagerly
				// makes repeated type variables order-dependent (e.g. (Int!, null)
				// against (a, a)); checked composition widens those constraints once
				// all component evidence is available.
				componentSubs, err := assignableAssuming(comp1, comp2, allowCoercion, assumed)
				if err != nil {
					return nil, unifyError(err, have, want)
				}

				subs, err = subs.Compose(componentSubs)
				if err != nil {
					return nil, unifyError(err, have, want)
				}
			}
			return subs, nil
		}
	}

	// Fall back on checking supertypes
	for _, supertype := range have.Supertypes() {
		if subs, err := assignableAssuming(supertype, want, allowCoercion, assumed); err == nil {
			return subs, nil
		}
	}

	// A supertype says which instance of a generic union have's own arguments
	// make it a member of. A union takes whatever its member takes, though,
	// and where the member varies, that is have for other arguments too.
	if sum, ok := want.(SumType); ok {
		if member := sum.MemberLike(have); member != nil {
			return assignableAssuming(have, member, allowCoercion, assumed)
		}
	}

	// A structural type takes a value of any type with its shape. This is a
	// question about have, never a constraint on it: whatever the check
	// binds is dropped.
	if structural, ok := want.(StructuralType); ok && satisfiedStructurally(have, structural, assumed) {
		return NewSubs(), nil
	}

	// Check if want type accepts coercion from have type
	// This is used for custom scalar types that accept built-in scalar values
	if allowCoercion {
		if coercible, ok := want.(Coercible); ok {
			if coercible.AcceptsCoercionFrom(have) {
				return NewSubs(), nil
			}
		}
	}

	// Assigning to a union succeeds if any option accepts the value. This runs
	// after supertype checks so NonNull(T1 | T2) can still flow to T1 | T2.
	if wantUnion, ok := want.(*UnionType); ok {
		return assignableToUnion(have, wantUnion, allowCoercion, assumed)
	}

	return nil, UnificationError{have, want}
}

// Applied is implemented by types that are a type constructor applied to
// arguments: instances of a host language's generic types, `Box[Int!]`. A
// nil constructor means the type isn't one. Two such types are the same type
// when their constructors are and each pair of arguments is the same type.
// One is a subtype of the other when each pair relates as the constructor's
// variance says (see Variant): invariant arguments, the default, must be the
// same type.
type Applied interface {
	TypeConstructor() (ctor any, args []Type)
}

// Composite is implemented by applied types (see Applied) that are made of
// their arguments, the way an anonymous record is of its fields' types,
// rather than a generic type applied to them. They unify as any
// applied type does, but a variable among their arguments is read where it
// occurs in them (see NonNullVars): `a!` there is a's non-null form, and a
// bare `a` an invariant use of a, as a generic type's argument is.
type Composite interface {
	Applied
	IsComposite() bool
}

func isComposite(t Type) bool {
	c, ok := t.(Composite)
	return ok && c.IsComposite()
}

func appliedOf(t Type) (any, []Type) {
	if a, ok := t.(Applied); ok {
		return a.TypeConstructor()
	}
	return nil, nil
}

// Variance says how an instance of a generic type varies with one of its
// arguments.
type Variance int

const (
	// Invariant: Box[Cat!] and Box[Animal!] are unrelated.
	Invariant Variance = iota
	// Covariant: a Source[Cat!] is a Source[Animal!].
	Covariant
	// Contravariant: a Sink[Animal!] is a Sink[Cat!].
	Contravariant
)

func (v Variance) String() string {
	switch v {
	case Covariant:
		return "covariant"
	case Contravariant:
		return "contravariant"
	}
	return "invariant"
}

// Mark is how the variance is declared before a type parameter: `+a`, `-a`
// or `=a`.
func (v Variance) Mark() string {
	switch v {
	case Covariant:
		return "+"
	case Contravariant:
		return "-"
	}
	return "="
}

// Of is the variance of a position of variance inner inside a position of
// variance v: an argument of a function in an argument position is
// covariant again.
func (v Variance) Of(inner Variance) Variance {
	switch v {
	case Invariant:
		return Invariant
	case Covariant:
		return inner
	}
	switch inner {
	case Covariant:
		return Contravariant
	case Contravariant:
		return Covariant
	}
	return Invariant
}

// Variant is implemented by applied types (see Applied) whose constructor
// declares the variance of its arguments. An Applied type that isn't Variant
// is invariant in every argument, as is an argument past the end of the
// list.
type Variant interface {
	ArgVariances() []Variance
}

func variancesOf(t Type) []Variance {
	if v, ok := t.(Variant); ok {
		return v.ArgVariances()
	}
	return nil
}

// ArgCoercible is implemented by applied types (see Applied) whose values the
// host language converts part by part at a Coerce boundary: a list, whose
// elements it can reach, unlike whatever a declared generic type's value did
// with its argument. Where coercion is allowed for such a type, it is for its
// covariant arguments too.
type ArgCoercible interface {
	CoercesArgs() bool
}

func coercesArgs(t Type) bool {
	c, ok := t.(ArgCoercible)
	return ok && c.CoercesArgs()
}

// VarianceAt is the variance of an argument of an applied type t.
func VarianceAt(vs []Variance, i int) Variance {
	if i < len(vs) {
		return vs[i]
	}
	return Invariant
}

// assignableArgs relates two argument lists of one type constructor, each
// pair as the constructor's variance says, under what the pairs before them
// said. A variable is still bound to exactly the type it meets, as anywhere
// else: variance only widens what two known types may be. allowCoercion lets
// a covariant pair relate by coercion (see ArgCoercible).
func assignableArgs(have, want []Type, variances []Variance, allowCoercion bool, assumed *assumptions) (Subs, error) {
	if len(have) != len(want) {
		return nil, fmt.Errorf("type argument count mismatch")
	}
	subs := NewSubs()
	for _, i := range argOrder(have, want) {
		directions := [2][2]int{{0, 1}, {1, 0}}
		related := directions[:]
		coerce := false
		switch VarianceAt(variances, i) {
		case Covariant:
			related = directions[:1]
			coerce = allowCoercion
		case Contravariant:
			related = directions[1:]
		}
		for _, d := range related {
			pair := [2]Type{have[i], want[i]}
			if len(subs) > 0 {
				pair = [2]Type{have[i].Apply(subs).(Type), want[i].Apply(subs).(Type)}
			}
			s, err := assignableAssuming(pair[d[0]], pair[d[1]], coerce, assumed)
			if err != nil {
				return nil, err
			}
			if len(s) == 0 {
				continue
			}
			subs, err = subs.Compose(s)
			if err != nil {
				return nil, err
			}
		}
	}
	return subs, nil
}

// argOrder is the order to relate two argument lists in: as they are, but for a
// pair that leaves open what another settles. An Int for an a? leaves a either
// an Int or an Int!, and it is taken for the Int! unless something has said
// which, so an Int for an a goes before it. Nothing else does: a pair for
// another variable, or for another type than Int, says nothing of that.
func argOrder(have, want []Type) []int {
	order := make([]int, 0, len(have))
	if len(have) < 2 || !slices.ContainsFunc(have, holdsNullableVar) && !slices.ContainsFunc(want, holdsNullableVar) {
		for i := range have {
			order = append(order, i)
		}
		return order
	}
	met := make([][]varMet, len(have))
	rest := make([]int, len(have))
	for i := range have {
		rest[i] = i
		eachVarMet(have[i], want[i], func(m varMet) { met[i] = append(met[i], m) })
	}
	for len(rest) > 0 {
		next := slices.IndexFunc(rest, func(i int) bool {
			return !slices.ContainsFunc(rest, func(j int) bool { return j != i && settles(met[j], met[i]) })
		})
		// Pairs that each settle what the other leaves open go as they are.
		next = max(next, 0)
		order = append(order, rest[next])
		rest = slices.Delete(rest, next, next+1)
	}
	return order
}

// holdsNullableVar reports whether an a? occurs in t.
func holdsNullableVar(t Type) bool {
	switch v := prune(t).(type) {
	case nil:
		return false
	case NullableTypeVariable:
		return true
	case *UnionType:
		// A union lists no components in Types.
		return slices.ContainsFunc(v.Options, holdsNullableVar)
	default:
		return slices.ContainsFunc(v.Types(), holdsNullableVar)
	}
}

// varMet is a variable and the type opposite it in two types being related.
type varMet struct {
	tv TypeVariable
	// nullable is set for an a?, and nonNull for an a!.
	nullable, nonNull bool
	// t is the type opposite, or nil where the two types don't line up.
	t Type
}

// open reports whether relating m leaves open if its variable is nullable: an
// a? with some type opposite. One with a variable opposite takes that as it is.
func (m varMet) open() bool {
	return m.nullable && !m.tv.IsRigid() && (m.t == nil || varOf(m.t) < 0)
}

// settles reports whether by says of a variable what m leaves open, without m
// saying so itself.
func settles(by, m []varMet) bool {
	return slices.ContainsFunc(m, func(open varMet) bool {
		says := func(s varMet) bool {
			return s.tv == open.tv && !s.nullable &&
				(s.t == nil || open.t == nil || varOf(s.t) >= 0 || NonNull(s.t).Eq(NonNull(open.t)))
		}
		return open.open() && slices.ContainsFunc(by, says) && !slices.ContainsFunc(m, says)
	})
}

// eachVarMet visits the variables of x and y, two types being related, each
// with what is opposite it. An a! is visited as the a it holds.
func eachVarMet(x, y Type, visit func(varMet)) {
	if x == nil || y == nil {
		return
	}
	x, y = prune(x), prune(y)
	mx, xIsVar := metVar(x)
	my, yIsVar := metVar(y)
	if xIsVar || yIsVar {
		if xIsVar {
			mx.t = y
			visit(mx)
		}
		if yIsVar {
			my.t = x
			visit(my)
		}
		return
	}
	bareX, bareY := withoutNullability(x), withoutNullability(y)
	xCtor, xs := appliedOf(bareX)
	yCtor, ys := appliedOf(bareY)
	if xCtor == nil && yCtor == nil && reflect.TypeOf(bareX) == reflect.TypeOf(bareY) {
		xs, ys = bareX.Types(), bareY.Types()
	}
	if _, isUnion := bareX.(*UnionType); xCtor == yCtor && len(xs) == len(ys) && len(xs) > 0 && !isUnion {
		for i := range xs {
			eachVarMet(xs[i], ys[i], visit)
		}
		return
	}
	eachVar(bareX, visit)
	eachVar(bareY, visit)
}

// metVar returns the variable t is, as an a, an a! or an a?, with nothing
// opposite it.
func metVar(t Type) (varMet, bool) {
	nn, nonNull := t.(NonNullType)
	if nonNull {
		t = prune(nn.Type)
	}
	tv := varOf(t)
	_, nullable := t.(NullableTypeVariable)
	return varMet{tv: tv, nullable: nullable && !nonNull, nonNull: nonNull}, tv >= 0
}

// withoutNullability is what t is but for whether it may be null.
func withoutNullability(t Type) Type {
	switch v := t.(type) {
	case NonNullType:
		return prune(v.Type)
	case NullableFunctionType:
		return v.Fn
	}
	return t
}

// eachVar visits the variables of t, with nothing opposite them.
func eachVar(t Type, visit func(varMet)) {
	if t == nil {
		return
	}
	t = prune(t)
	if m, ok := metVar(t); ok {
		visit(m)
		return
	}
	switch v := t.(type) {
	case *UnionType:
		for _, o := range v.Options {
			eachVar(o, visit)
		}
	default:
		for _, c := range v.Types() {
			eachVar(c, visit)
		}
	}
}

// PreferNonNull returns subs, what relating have to want bound, with the
// variables whose nullability the two leave open made non-null. A T! for an a!
// says that a is a T, but not whether it may be null: a may be T or T!, and
// subs has T, where this makes it T!. (What an a? leaves open is a T! in subs
// already.)
//
// A variable stands as it is where something says that it may be null: a bare
// a (a type argument, say) opposite a T, or opposite another variable that may
// be null, or anywhere in types that don't line up. So does one bound to
// another variable, flexible or rigid: whether that may be null is for others
// to say, or for the caller of the function declaring it.
//
// So do those of nullable, which something else says may be null.
//
// Like AssignableUncommitted, it commits no weak variable.
func PreferNonNull(have, want Type, subs Subs, nullable TypeVarSet) Subs {
	settled := true
	for _, t := range subs {
		settled = settled && !knownNullable(t)
	}
	if settled {
		return subs
	}
	var mets []varMet
	eachVarMet(have, want, func(m varMet) { mets = append(mets, m) })
	open := NewSubs()
	for _, m := range mets {
		if t := subs[m.tv]; knownNullable(t) && !nullable.Contains(m.tv) {
			open[m.tv] = NonNull(t)
		}
	}
	// saysNull reports whether m says that its variable may be null.
	saysNull := func(m varMet) bool {
		if m.nonNull || m.nullable {
			return false
		}
		if tv, isVar := m.t.(TypeVariable); isVar && !tv.IsRigid() {
			_, isOpen := open[tv]
			return !isOpen && knownNullable(subs[tv])
		}
		return m.t == nil || mayBeNull(m.t)
	}
	// One that turns out to be null may say so of others.
	for said := true; said; {
		said = false
		for _, m := range mets {
			if _, isOpen := open[m.tv]; isOpen && saysNull(m) {
				delete(open, m.tv)
				said = true
			}
		}
	}
	if len(open) == 0 {
		return subs
	}
	// What else is bound may depend on them.
	rest, err := assignable(have.Apply(open).(Type), want.Apply(open).(Type), true)
	if err != nil {
		return subs
	}
	preferred, err := open.Compose(rest)
	if err != nil {
		return subs
	}
	for tv, t := range subs {
		if _, bound := preferred[tv]; !bound {
			preferred[tv] = t
		}
	}
	return preferred
}

// TakenAsNull returns the variables of have, a type being used as want, that are
// found somewhere want lets a null be, or whose place there isn't known, as the
// two don't line up. An a! opposite a T! isn't, though it binds a as the T.
func TakenAsNull(have, want Type) TypeVarSet {
	vars := TypeVarSet{}
	eachVarMet(have, want, func(m varMet) {
		if m.t == nil || mayBeNull(m.t) {
			vars.Add(m.tv)
		}
	})
	return vars
}

// mayBeNull reports whether t isn't known to be non-null.
func mayBeNull(t Type) bool {
	switch prune(t).(type) {
	case NonNullType, *FunctionType:
		return false
	}
	return true
}

// knownNullable reports whether t is a possibly-null type, rather than none
// or a variable.
func knownNullable(t Type) bool {
	return t != nil && mayBeNull(t) && varOf(prune(t)) < 0
}

// assignableInvariant unifies two argument lists invariantly: each pair
// must be assignable both ways, under what the pairs before them said.
func assignableInvariant(have, want []Type, assumed *assumptions) (Subs, error) {
	return assignableArgs(have, want, nil, false, assumed)
}

// Labelled is implemented by composite types whose components are labelled,
// such as records. Component-wise unification only pairs two such types
// when SameLabels holds: components are unified by position, and positions
// only line up when the labels do.
type Labelled interface {
	SameLabels(other Type) bool
}

// assignableFunction reports whether a function of type have can be used
// where one of type want is expected. Callers of a want-typed function pass
// want's arguments and block, which have's body must accept (contravariance),
// and expect want's result, which have must produce (covariance). Value-level
// coercions never apply under a function type: nothing coerces the values
// passing through a function at call time.
func assignableFunction(have, want *FunctionType, assumed *assumptions) (Subs, error) {
	type pair struct{ from, to Type }
	pairs := []pair{
		{want.arg, have.arg},
		{have.ret, want.ret},
	}
	// A block have defaults may be omitted by want's callers, and a block
	// want's callers may omit must have a default in have.
	switch {
	case have.block == nil && want.block == nil:
	case have.block != nil && want.block == nil && have.blockOptional:
		// want's callers never pass one: have runs its default.
	case have.block != nil && want.block != nil && (have.blockOptional || !want.blockOptional):
		pairs = append(pairs, pair{want.block, have.block})
	default:
		return nil, UnificationError{have, want}
	}

	subs := NewSubs()
	for _, p := range pairs {
		componentSubs, err := assignableAssuming(p.from, p.to, false, assumed)
		if err != nil {
			return nil, unifyError(err, have, want)
		}
		subs, err = subs.Compose(componentSubs)
		if err != nil {
			return nil, unifyError(err, have, want)
		}
	}
	// Composing widens a variable bound on both sides of the arrow to a
	// common supertype (`ident(d: a): a` for `(d: Animal!): Dog!` binds a to
	// Animal!), which holds for the parameters but not the result. Every
	// pair must still hold under the combined substitution.
	if len(subs) > 0 {
		for _, p := range pairs {
			from := p.from.Apply(subs).(Type)
			to := p.to.Apply(subs).(Type)
			if _, err := assignableAssuming(from, to, false, assumed); err != nil {
				return nil, unifyError(err, have, want)
			}
		}
	}
	return subs, nil
}

func assignableToUnion(have Type, want *UnionType, allowCoercion bool, assumed *assumptions) (Subs, error) {
	for _, option := range want.Options {
		if subs, err := assignableAssuming(have, option, allowCoercion, assumed); err == nil {
			return subs, nil
		}
	}
	return nil, UnificationError{have, want}
}

func assignableFromUnion(have *UnionType, want Type, allowCoercion bool, assumed *assumptions) (Subs, error) {
	subs := NewSubs()
	for _, option := range have.Options {
		optionType := option.Apply(subs).(Type)
		wantType := want.Apply(subs).(Type)
		optionSubs, err := assignableAssuming(optionType, wantType, allowCoercion, assumed)
		if err != nil {
			return nil, unifyError(err, have, want)
		}
		var composeErr error
		subs, composeErr = subs.Compose(optionSubs)
		if composeErr != nil {
			return nil, unifyError(composeErr, have, want)
		}
	}
	return subs, nil
}

// bindVar binds a type variable to a type
func bindVar(tv TypeVariable, t Type) (Subs, error) {
	// Check if tv and t are the same
	if tv2, ok := t.(TypeVariable); ok && tv == tv2 {
		return NewSubs(), nil
	}

	// A rigid (skolem) variable stands for "some unknown type" and must not be
	// pinned to anything else while checking the body it was declared in. The
	// sole exception is a flexible variable on the other side, which may absorb
	// the rigid one — bind the flexible var to the rigid, not the reverse.
	if tv.IsRigid() {
		if tv2, ok := t.(TypeVariable); ok && !tv2.IsRigid() {
			subs := NewSubs()
			if err := bind(subs, tv2, tv); err != nil {
				return nil, err
			}
			return subs, nil
		}
		return nil, UnificationError{tv, t}
	}

	// Occurs check
	if occursCheck(tv, t) {
		return nil, fmt.Errorf("occurs check failed: %s occurs in %s", tv, t)
	}

	subs := NewSubs()
	// A weak variable meeting a flexible one keeps its identity: the
	// flexible one, which nothing persists, takes the weak one on.
	if tv2, ok := t.(TypeVariable); ok && tv.IsWeak() && !tv2.IsWeak() && !tv2.IsRigid() {
		if err := bind(subs, tv2, tv); err != nil {
			return nil, err
		}
		return subs, nil
	}
	if err := bind(subs, tv, t); err != nil {
		return nil, err
	}
	return subs, nil
}

// bindNullableVar binds a nullable type variable to a type while preserving
// its nullability taint. This ensures that null always resolves to a nullable
// type: binding NullableTypeVariable to String! produces String, not String!,
// and binding it to a plain type variable taints that variable as nullable.
func bindNullableVar(tv NullableTypeVariable, t Type) (Subs, error) {
	subs := NewSubs()

	if tv2, ok := t.(NullableTypeVariable); ok {
		if tv.TypeVariable == tv2.TypeVariable {
			return subs, nil
		}
		// An a? is a b? when a is b: neither has to be nullable itself, as
		// a value of T makes a T! below. Never bind a rigid variable: a
		// flexible one absorbs it instead. Nor a weak one to a flexible
		// one, which nothing persists.
		var err error
		switch {
		case !tv.IsRigid() && !(tv.IsWeak() && !tv2.IsWeak() && !tv2.IsRigid()):
			err = bind(subs, tv.TypeVariable, tv2.TypeVariable)
		case !tv2.IsRigid():
			err = bind(subs, tv2.TypeVariable, tv.TypeVariable)
		default:
			return nil, UnificationError{tv, t}
		}
		if err != nil {
			return nil, err
		}
		return subs, nil
	}

	if tv2, ok := t.(TypeVariable); ok {
		// Bind the other variable to the nullable one so the taint is visible when
		// that variable appears elsewhere, such as a generic function's return type.
		if err := bind(subs, tv2, tv); err != nil {
			return nil, err
		}
		return subs, nil
	}

	// Strip NonNull — null is inherently nullable.
	t = makeNullable(t)
	if _, ok := t.(NullableTypeVariable); ok {
		// b! was wanted, whose nullable form is b?: the two nullable
		// variables meet as above.
		return bindNullableVar(tv, t)
	}
	if !tv.IsRigid() && varOf(t) < 0 && !occursCheck(tv.TypeVariable, t) {
		// Bind it as precisely as this allows: its nullable form a? fits T
		// when a is T!, which keeps `let n: Int = xs[0]` from making xs a
		// list of nullable Ints, and `call(&g(x: a = 3): a): a` from
		// returning an Int when g takes an Int and returns an Int!.
		if err := bind(subs, tv.TypeVariable, NonNull(t)); err != nil {
			return nil, err
		}
		return subs, nil
	}
	return bindVar(tv.TypeVariable, t)
}

// varOf returns the variable t is, nullable or not, or -1.
func varOf(t Type) TypeVariable {
	switch v := t.(type) {
	case TypeVariable:
		return v
	case NullableTypeVariable:
		return v.TypeVariable
	}
	return -1
}

// occursCheck checks if a type variable occurs in a type
func occursCheck(tv TypeVariable, t Type) bool {
	ftvs := t.FreeTypeVar()
	return ftvs.Contains(tv)
}
