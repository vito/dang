package dang

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/vito/dang/v2/pkg/hm"
)

// A call's arguments each say what the callee's type variables are, and
// what they say is joined: `pair(x: a, y: a)` given a Cat and a Dog takes
// them as Animals. Joining is only right where a variable is produced into
// (a covariant position: a lower bound). Where it must be exactly one type
// (a generic type's invariant argument, `Sink[b]`) or is consumed (a
// function parameter's parameter, `&f(x: b)`: an upper bound), a wider type
// than the argument said isn't one the argument takes: a Sink[Dog!] is no
// Sink[Animal!], and a function of Dogs none of Animals.
//
// So what the arguments say together is only kept when every argument still
// fits its parameter under it (argGroup.settle). When the join doesn't, the
// variables are decided by the positions that leave the least choice first
// (solveArgs), and each argument must fit what those decided.
//
// A generic type that varies in its argument takes a wider or narrower one,
// so a join would always fit it: `keep[b](c: Cell[b]!, v: b!): Cell[b]!`
// given a Cell[Cat!] and a Cat would return a Cell[Cat], since `b!` takes a
// Cat as well as a Cat!. But what the Cell says is all the call needs, and
// widening it loses what is known of the result. So the arguments are first
// solved as if every generic type were invariant (solveBounds): a type
// varying only makes calls fit that wouldn't otherwise, and never changes
// what one that would is.
//
// A call that does need widening loses no more than it must: each variable
// widens on its own. Arguments sharing none are settled apart (groupArgs), and
// of those that do, what is said exactly of a variable stands wherever they all
// still fit (tighten). So a Dog where `b` was a Cat says nothing of `a`.
//
// Nor does an argument say more than it does. An Int! for an `a!` leaves open
// whether `a` may be null, as both an Int and an Int! take it, and unless
// another argument says that it may, it is an Int! (hm.PreferNonNull). So an
// empty list, which says nothing of what it holds, is one of Int!s beside it:
// `append[a](xs: [a]!, x: a!): [a]!` of `([], 3)` is an `[Int!]!`, and of
// `([] :: [Int]!, 3)` an `[Int]!`.
//
// The call's blocks have no say in this. They are checked against what the
// arguments settled on, and only decide the variables no argument did. A block
// needing a wider type is an error, which says which argument to pass as one
// (argSettlement.explainBlock).
//
// Nor does it matter how the call orders its arguments: they are settled in
// the order of their parameters (settleArgs), whichever way it passes them. And
// where generic types say different types exactly and several would do, a
// Box[Cat!] and a Logger[Pet!] both fitting either, it is what values are
// produced as that the call makes the variable (saidOf.exact).
//
// None of this depends on whose the variables are. Those of a saved function
// (`let add = &append`) are weak, one type for all its calls, and the first
// call to say what they are settles them by all of its arguments too: they are
// only committed (hm.CommitWeak) once it has, not by each argument in turn.
//
// As that type outlives the call, so does what is expected of the call's
// result: where the arguments leave open whether such a variable may be null, a
// result expected to hold nulls says that it may (keepNullable). After `let xs:
// [Int]! = add([], 3)`, add takes xs. What the call is expected to emit has a say
// as an argument does in such a variable that it says something of and doesn't
// pin (callPin.emitFits).

// argFit is an argument a call passes, with the type it was inferred to
// have and its parameter's type, in the callee's own variables.
type argFit struct {
	// at is the place of the argument's parameter in the callee's signature.
	at  int
	key string
	// value is nil for what the call is expected to emit, which is no argument
	// but settled with them (callPin.emitFits).
	value  Node
	have   hm.Type
	want   hm.Type
	coerce *Coerce
	// subs is what checking the argument when it was inferred bound.
	subs hm.Subs
	// open is that subs binds weak variables of the callee's, which aren't
	// committed until the arguments are settled.
	open bool
	// said is subs before it took what the argument leaves open as non-null
	// (hm.PreferNonNull), and nullable the variables that aren't to be, as the
	// type expected of the call says that they may be null (keepNullable).
	said     hm.Subs
	nullable hm.TypeVarSet
	// only, if set, is the variables it says something of. The rest it leaves
	// to the others, and just has to fit what those make of them.
	only hm.TypeVarSet
}

// says records subs, what checking the argument bound.
func (f *argFit) says(subs hm.Subs) {
	f.said = f.onlySaid(subs)
	f.subs = f.onlySaid(hm.PreferNonNull(f.have, f.want, subs, f.nullable))
}

// onlySaid keeps of subs the variables the argument says something of.
func (f *argFit) onlySaid(subs hm.Subs) hm.Subs {
	if f.only == nil {
		return subs
	}
	out := hm.NewSubs()
	for tv, t := range subs {
		if f.only.Contains(tv) {
			out[tv] = t
		}
	}
	return out
}

// keepNullable takes the variables in nullable as possibly null where every
// argument binding them leaves that open: an Int! for an `a!` does, but a
// [Int!]! for an `[a]!` says that it is an Int!.
func keepNullable(fits []*argFit, nullable hm.TypeVarSet) {
	keep := hm.TypeVarSet{}
	for tv := range nullable {
		if !slices.ContainsFunc(fits, func(f *argFit) bool {
			t := f.said[tv]
			return t != nil && concreteHint(t) && hm.NonNull(t).Eq(t)
		}) {
			keep.Add(tv)
		}
	}
	if len(keep) == 0 {
		return
	}
	for _, f := range fits {
		f.nullable = keep
		f.says(f.said)
	}
}

// bindsUndecided reports whether subs binds a weak variable that is yet to be
// bound.
func bindsUndecided(subs hm.Subs) bool {
	for tv := range subs {
		if tv.Undecided() {
			return true
		}
	}
	return false
}

// outdated reports whether a variable that the argument left open has been bound
// since it was checked.
func (f *argFit) outdated() bool {
	if !f.open {
		return false
	}
	for tv := range f.subs {
		if tv.IsWeak() && !tv.Undecided() {
			return true
		}
	}
	return false
}

// recheck checks the argument again, as when it was inferred, when an argument
// inferred after it has bound a variable that it left open: the inner call of
// `add(x: 3, xs: add([], 1))`, where add is one saved function, makes a type
// of its variable that 3 must then fit.
func (f *argFit) recheck(env hm.Env) error {
	if !f.outdated() {
		return nil
	}
	// An error is to name what they are bound to, even when it is only printed
	// once nothing else keeps their bindings (see hm.WeakCell).
	have, want := hm.ResolveWeak(f.have), hm.ResolveWeak(f.want)
	subs, _, err := assignableFnValue(env, have, want, f.value, assignableForValueUncommitted)
	if err != nil {
		return fmt.Errorf("argument %q: %w", f.key, NewInferError(err, f.value))
	}
	f.says(subs)
	return nil
}

// fit checks the argument against its parameter under subs, and returns
// what fitting it there binds, a variable whose nullability that leaves open
// as non-null (hm.PreferNonNull). Where subs binds none of their variables,
// that is the check made when the argument was inferred. Otherwise it is a
// plain subtype check: a value-level coercion (a literal for a scalar,
// decoded data for an object) is made by the Coerce the argument was
// wrapped in then, for the parameter type it had then, so it can't be
// counted on for a type the parameter only has once its variables are
// settled.
func (f *argFit) fit(subs hm.Subs) (hm.Subs, error) {
	have, haveTouched := applyTouched(f.have, subs)
	want, wantTouched := applyTouched(f.want, subs)
	if !haveTouched && !wantTouched {
		return f.subs, nil
	}
	s, err := hm.AssignableUncommitted(have, want)
	if err == nil {
		return f.onlySaid(hm.PreferNonNull(have, want, s, f.nullable)), nil
	}
	// Say why, as the argument's own check would, without committing
	// anything.
	if _, isNull := uncoerced(f.value).(*Null); isNull {
		if bare, _ := stripNonNull(have); isTypeVar(bare) {
			return nil, fmt.Errorf("cannot use null as %s", want)
		}
	}
	if misfit := fnValueMisfit(have, want); misfit != nil {
		return nil, misfit
	}
	if diag := diagnoseAssignment(have, want); diag != nil {
		return nil, withUnionProvenance(diag, have, want)
	}
	return nil, withUnionProvenance(err, have, want)
}

// applyTouched applies subs to t when it binds one of t's variables, and
// otherwise leaves t as it is: applying a substitution copies some types (a
// module's), and a copy needn't be the type it was. It reports whether it
// applied it.
func applyTouched(t hm.Type, subs hm.Subs) (hm.Type, bool) {
	for tv := range t.FreeTypeVar() {
		if _, bound := subs[tv]; bound {
			return t.Apply(subs).(hm.Type), true
		}
	}
	return t, false
}

// vars lists the flexible variables of the argument's type and its
// parameter's, in the order they are written.
func (f *argFit) vars() []hm.TypeVariable {
	var out []hm.TypeVariable
	seen := hm.TypeVarSet{}
	for _, t := range []hm.Type{f.want, f.have} {
		walkVariance(t, hm.Covariant, func(tv hm.TypeVariable, _ varianceUse) bool {
			if !tv.IsRigid() && !seen.Contains(tv) {
				seen.Add(tv)
				out = append(out, tv)
			}
			return true
		})
	}
	return out
}

// ownSubs keeps of s, what fitting the argument under subs binds, the
// variables of the argument's and its parameter's types under subs.
func (f *argFit) ownSubs(s, subs hm.Subs) hm.Subs {
	if len(s) == 0 {
		return s
	}
	have, _ := applyTouched(f.have, subs)
	want, _ := applyTouched(f.want, subs)
	vars := have.FreeTypeVar().Union(want.FreeTypeVar())
	var out hm.Subs
	for tv, t := range s {
		if !vars.Contains(tv) {
			continue
		}
		if out == nil {
			out = hm.NewSubs()
		}
		out[tv] = t
	}
	return out
}

// argBound is how the positions a variable is found in, in an argument's
// type and its parameter's, bound the variable.
type argBound int

const (
	// boundExact: an invariant position. The variable is that type.
	boundExact argBound = iota
	// boundMixed: positions that bound it from both sides (the b of `&f(x:
	// b): b`).
	boundMixed
	// boundLower: only positions values are produced into. It may be any
	// supertype of what they produce, so several join.
	boundLower
	// boundUpper: only positions values are consumed from. It may be any
	// subtype of what those take, so several meet.
	boundUpper
)

// bounds says how the argument bounds each flexible variable of its
// parameter's type and its own, under subs. With exactly, a generic type's
// argument is a position of its own exact type, however the type varies.
func (f *argFit) bounds(subs hm.Subs, exactly bool) map[hm.TypeVariable]argBound {
	out := map[hm.TypeVariable]argBound{}
	varianceAt := func(origin *Type, i int) (hm.Variance, bool) {
		if exactly {
			return hm.Invariant, true
		}
		return hm.VarianceAt(origin.variances, i), true
	}
	see := func(t hm.Type, start hm.Variance) {
		t, _ = applyTouched(t, subs)
		walkVarianceAt(t, start, varianceAt, func(tv hm.TypeVariable, u varianceUse) bool {
			if tv.IsRigid() {
				return true
			}
			b := boundExact
			switch u.pos {
			case hm.Covariant:
				b = boundLower
			case hm.Contravariant:
				b = boundUpper
			}
			if prev, seen := out[tv]; seen && prev != b {
				if prev == boundExact || b == boundExact {
					b = boundExact
				} else {
					b = boundMixed
				}
			}
			out[tv] = b
			return true
		})
	}
	// The argument's value goes into the parameter: a variable the
	// parameter produces into is bounded from below, and one the argument's
	// own type produces from above.
	see(asMembers(f.have, f.want), hm.Covariant)
	see(f.have, hm.Contravariant)
	return out
}

// argMisfit is an argument that doesn't fit its parameter once the others
// have decided the callee's variables.
type argMisfit struct {
	fit *argFit
	err error
	// want is the parameter's type it doesn't fit, under pins.
	want hm.Type
	pins hm.Subs
	// from names the other arguments that decided the variables of want.
	from []string
	// widened is the misfit left when the arguments may widen, where this
	// one is of what they say exactly.
	widened *argMisfit
}

// misfitAt is the misfit of f, which doesn't fit its parameter under subs.
func misfitAt(f *argFit, subs hm.Subs, err error) *argMisfit {
	want, _ := applyTouched(f.want, subs)
	return &argMisfit{fit: f, err: err, want: want, pins: subs}
}

func (m *argMisfit) Error() string { return m.err.Error() }
func (m *argMisfit) Unwrap() error { return m.err }

// inferError reports the misfit at its argument, as a misfit found when the
// argument was inferred is.
//
// An argument that isn't what a generic type among the others says exactly is
// reported as that, `x` in `logTo(catLogger, Dog("rex"))` being no Cat. But when
// several arguments widened to something together (boxes of a Cat and of a Dog
// are both boxes of a Pet), and another doesn't take that, they are fine, and
// the other is what doesn't fit.
func (m *argMisfit) inferError() error {
	if w := m.widened; w != nil && w.fit != m.fit &&
		slices.ContainsFunc(w.from, func(k string) bool { return k != m.fit.key }) {
		m = w
	}
	return fmt.Errorf("argument %q: %w", m.fit.key, NewInferError(m.err, m.fit.value))
}

// maxSettleRounds bounds how often fitting the arguments under a
// substitution may bind more: each round only binds variables the last one
// left, so this is never reached in practice.
const maxSettleRounds = 8

// fitArgs checks that every argument fits its parameter under subs, and
// returns subs with whatever fitting them there still binds.
func fitArgs(fits []*argFit, subs hm.Subs) (hm.Subs, *argMisfit) {
	subs, err := resolveSubs(subs)
	if err != nil {
		return nil, &argMisfit{fit: fits[0], err: err}
	}
	for range maxSettleRounds {
		var more hm.Subs
		for _, f := range fits {
			s, err := f.fit(subs)
			if err != nil {
				return nil, misfitAt(f, subs, err)
			}
			// Only what it says of the call's own variables: relating the
			// two may bind variables of its own (a union member's freshened
			// arguments), new ones each time.
			s = f.ownSubs(s, subs)
			if len(s) == 0 {
				continue
			}
			if more == nil {
				more = s
			} else if more, err = more.Compose(s); err != nil {
				return nil, &argMisfit{fit: f, err: err}
			}
		}
		if len(more) == 0 {
			return subs, nil
		}
		next, err := subs.Compose(more)
		if err != nil {
			return nil, &argMisfit{fit: fits[0], err: err}
		}
		subs = next
	}
	return nil, &argMisfit{fit: fits[0], err: fmt.Errorf("the arguments don't settle what the type variables of the call are")}
}

// resolveSubs returns subs with each binding rewritten in terms of the
// others' (see hm.Subs.Compose), so that applying it once leaves none of
// the variables it binds. Candidates are bound one variable at a time, and a
// variable's may mention another's: a generic function value's own `a :=
// b` beside `b := Int!`. Applied once, that would leave b in the function's
// type, for fitting it to bind b again.
func resolveSubs(subs hm.Subs) (hm.Subs, error) {
	if len(subs) == 0 {
		return subs, nil
	}
	return hm.NewSubs().Compose(subs)
}

// argGroup is arguments that bear on each other: each shares a variable with
// another of them. Those of two groups say nothing of each other's variables.
type argGroup struct {
	fits []*argFit
	vars hm.TypeVarSet
	// joined is what each argument said alone merged to common supertypes,
	// nil when some have none.
	joined hm.Subs
	// subs is what the arguments settled on.
	subs hm.Subs
}

// groupArgs splits arguments into groups, in the order of their first
// arguments. Those that decide no variable are left out: they were checked
// when they were inferred.
func groupArgs(fits []*argFit) []*argGroup {
	var groups []*argGroup
	for _, f := range fits {
		vars := f.sharedVars()
		if len(vars) == 0 {
			continue
		}
		into := &argGroup{vars: vars}
		groups = slices.DeleteFunc(groups, func(g *argGroup) bool {
			if !g.sharesVar(vars) {
				return false
			}
			// Those before it that it links are one group with it.
			if len(into.fits) == 0 {
				g.vars = g.vars.Union(into.vars)
				into = g
				return false
			}
			into.fits = append(into.fits, g.fits...)
			into.vars = into.vars.Union(g.vars)
			return true
		})
		if len(into.fits) == 0 {
			groups = append(groups, into)
		}
		into.fits = append(into.fits, f)
	}
	groups = slices.DeleteFunc(groups, func(g *argGroup) bool {
		return !slices.ContainsFunc(g.fits, func(f *argFit) bool { return len(f.subs) > 0 })
	})
	for _, g := range groups {
		slices.SortFunc(g.fits, func(a, b *argFit) int { return a.at - b.at })
	}
	return groups
}

func (g *argGroup) sharesVar(vars hm.TypeVarSet) bool {
	for tv := range vars {
		if g.vars.Contains(tv) {
			return true
		}
	}
	return false
}

// sharedVars is the flexible variables the argument relates: those of its type
// and its parameter's, and of what checking the one against the other bound.
func (f *argFit) sharedVars() hm.TypeVarSet {
	vars := hm.TypeVarSet{}
	add := func(t hm.Type) {
		for tv := range hm.ResolveWeak(t).FreeTypeVar() {
			if !tv.IsRigid() {
				vars.Add(tv)
			}
		}
	}
	add(f.have)
	add(f.want)
	for tv, t := range f.subs {
		if vars.Contains(tv) {
			add(t)
		}
	}
	return vars
}

// join merges what each argument of the group said alone. It fails at the
// argument that has no common supertype with those before it.
func (g *argGroup) join() error {
	for _, f := range g.fits {
		if g.joined == nil {
			g.joined = f.subs
			continue
		}
		joined, err := g.joined.Compose(f.subs)
		if err != nil {
			g.joined = nil
			return NewInferError(err, f.value)
		}
		g.joined = joined
	}
	return nil
}

// settle returns the substitution the group's arguments make together: what
// the generic types among them say exactly, when that takes them all, or else
// joined, when every argument fits its parameter under that, and otherwise what
// solveArgs finds.
func (g *argGroup) settle() (hm.Subs, *argMisfit) {
	if len(g.fits) < 2 || !slices.ContainsFunc(g.fits, (*argFit).varies) {
		return g.widen()
	}
	exact, misfit := solveBounds(g.fits, true)
	if misfit == nil {
		return exact, nil
	}
	wide, widened := g.widen()
	if widened == nil {
		return g.tighten(wide), nil
	}
	// What the generic types say is what the other arguments are expected to
	// fit.
	misfit.widened = widened
	return nil, misfit
}

// widen is settle where no argument is taken exactly.
func (g *argGroup) widen() (hm.Subs, *argMisfit) {
	if g.joined != nil {
		if subs, misfit := fitArgs(g.fits, g.joined); misfit == nil {
			return subs, nil
		}
	}
	return solveArgs(g.fits)
}

// argSettlement is what a call's arguments settled its variables on.
type argSettlement struct {
	fits   []*argFit
	groups []*argGroup
	// subs is that of all groups, nil when there is none.
	subs hm.Subs
}

// settleArgs decides a call's variables by its arguments, each group of them on
// its own. It takes them in the order of their parameters, so that a call
// passing them by name in another order is no other call.
func settleArgs(ctx context.Context, env hm.Env, fresh hm.Fresher, fits []*argFit) (*argSettlement, error) {
	fits = slices.Clone(fits)
	slices.SortStableFunc(fits, func(a, b *argFit) int { return a.at - b.at })
	settled := &argSettlement{fits: fits, groups: groupArgs(fits)}
	for _, g := range settled.groups {
		joinErr := g.join()
		var misfit *argMisfit
		if g.subs, misfit = g.settle(); misfit != nil {
			g.subs, misfit = reinferMisfits(ctx, env, fresh, g.fits, misfit, g.joined)
		}
		switch {
		case misfit == nil:
		case joinErr != nil:
			return nil, joinErr
		default:
			return nil, misfit.inferError()
		}
	}
	if misfit := settled.combine(); misfit != nil {
		return nil, misfit.inferError()
	}
	return settled, nil
}

// combine puts together what each group settled on, and checks that every
// argument of the call fits under it.
func (s *argSettlement) combine() *argMisfit {
	s.subs = nil
	for _, g := range s.groups {
		if s.subs == nil {
			s.subs = g.subs
			continue
		}
		subs, err := s.subs.Compose(g.subs)
		if err != nil {
			return &argMisfit{fit: g.fits[0], err: err}
		}
		s.subs = subs
	}
	if len(s.groups) < 2 {
		return nil
	}
	subs, misfit := fitArgs(s.fits, s.subs)
	s.subs = subs
	return misfit
}

// escapeError reports err, binding what the arguments of call settled on
// failing, at the argument that alone would fail so, if one would.
func (s *argSettlement) escapeError(err error, call Node) error {
	for _, f := range s.fits {
		if own := hm.CheckWeak(f.subs); own != nil {
			return fmt.Errorf("argument %q: %w", f.key, NewInferError(own, f.value))
		}
	}
	return NewInferError(err, call)
}

// tighten returns subs, what the group's arguments widened to, with each
// variable as a generic type among them says exactly where every argument still
// fits that: only what kept them from fitting exactly has to widen.
func (g *argGroup) tighten(subs hm.Subs) hm.Subs {
	said, vars, misfit := collectBounds(g.fits, true)
	if misfit != nil {
		return subs
	}
	for _, tv := range vars {
		for _, c := range said[tv].exact() {
			if t, bound := subs[tv]; bound && c.t.Eq(t) {
				break
			}
			tighter := maps.Clone(subs)
			tighter[tv] = c.t
			if fitting, misfit := fitArgs(g.fits, tighter); misfit == nil {
				subs = fitting
				break
			}
		}
	}
	return subs
}

// explainBlock adds to err, block's result not fitting the parameter of type
// want in the callee's own variables, which arguments decided what those are.
// Where the arguments could be had as wider types that take the block's result
// too, it says which to pass as what: a block doesn't widen them itself.
func (s *argSettlement) explainBlock(err error, block *BlockArg, want *hm.FunctionType) {
	var at *InferError
	if want == nil || block.gives == nil || !errors.As(err, &at) {
		return
	}
	ret := want.Ret(false)
	// What the block's result alone would make of them.
	gives, misfit := hm.AssignableUncommitted(block.gives, ret)
	if misfit != nil {
		gives = nil
	}
	for _, tv := range slices.Sorted(maps.Keys(ret.FreeTypeVar())) {
		i := slices.IndexFunc(s.groups, func(g *argGroup) bool { return g.vars.Contains(tv) })
		if i < 0 {
			continue
		}
		g := s.groups[i]
		is, decided := g.subs[tv]
		if !decided || !concreteHint(is) {
			continue
		}
		from := g.deciding(tv, is)
		at.Inner = pinnedError(at.Inner, &argFit{want: tv}, hm.Subs{tv: is}, map[hm.TypeVariable][]string{tv: from})
		if as, key := g.widerFor(tv, gives[tv]); as != nil {
			at.Inner = fmt.Errorf("%w; to allow that, pass %q as a %s", at.Inner, key, as)
		}
	}
}

// deciding lists the arguments that say tv is what the group settled on. Those
// that leave open whether it may be null (see hm.PreferNonNull) only do where
// no other says so.
func (g *argGroup) deciding(tv hm.TypeVariable, is hm.Type) []string {
	var from, open []string
	for _, f := range g.fits {
		if said, ok := f.subs[tv]; !ok || !said.Eq(is) {
			continue
		}
		if says, err := hm.AssignableUncommitted(f.have, f.want); err == nil && says[tv] != nil && !says[tv].Eq(is) {
			open = append(open, f.key)
			continue
		}
		from = append(from, f.key)
	}
	if len(from) == 0 {
		return open
	}
	return from
}

// widerFor returns an argument to pass as a wider type, and that type, for the
// group to settle on a tv that takes a t as well, or nil when it can't.
func (g *argGroup) widerFor(tv hm.TypeVariable, t hm.Type) (hm.Type, string) {
	if t == nil {
		return nil, ""
	}
	wide, err := hm.Subs{tv: g.subs[tv]}.Compose(hm.Subs{tv: t})
	if err != nil || !concreteHint(wide[tv]) {
		return nil, ""
	}
	wider := maps.Clone(g.subs)
	wider[tv] = wide[tv]
	if _, misfit := fitArgs(g.fits, wider); misfit != nil {
		return nil, ""
	}
	for _, f := range g.fits {
		if said, ok := f.subs[tv]; ok && said.Eq(g.subs[tv]) && f.varies() {
			as, _ := applyTouched(f.want, wider)
			if says, err := hm.AssignableUncommitted(as, f.want); err != nil || says[tv] == nil || !says[tv].Eq(wide[tv]) {
				// For a Box[a?], a Box[Int] says a is Int! too.
				continue
			}
			return as, f.key
		}
	}
	return nil, ""
}

// varies reports whether a flexible variable of the argument's type or its
// parameter's is held in a generic type that varies in it.
func (f *argFit) varies() bool {
	exactly := f.bounds(hm.NewSubs(), true)
	for tv, b := range f.bounds(hm.NewSubs(), false) {
		if exactly[tv] != b {
			return true
		}
	}
	return false
}

// solveArgs decides the variables a call's arguments bind by how each
// argument bounds them (see argBound): an exact type first, which every
// other argument must then fit. A variable bounded otherwise is then the
// join of its lower bounds, or failing that the meet of its upper bounds
// (with `v: b!, &f(x: b!)`, a v of Dog! says b is at least Dog, and an f of
// Dog! that it is at most Dog!); what an argument bounding it from both
// sides says (`&f(x: b!): b!`) is only one type in the range it allows, so
// it decides the variable when nothing else does, or failing everything
// else. Each argument is fitted again under what is decided, so one that
// can't take it is reported, with where the type came from.
//
// The variables are decided in the order the arguments write them, each
// taking the first of its candidates under which the arguments whose
// variables are then all decided fit, backtracking when a later one has
// none: variables no argument relates are decided independently.
func solveArgs(fits []*argFit) (hm.Subs, *argMisfit) {
	return solveBounds(fits, false)
}

// solveBounds is solveArgs, or with exactly, solveArgs as if every generic
// type were invariant.
func solveBounds(fits []*argFit, exactly bool) (hm.Subs, *argMisfit) {
	said, vars, bad := collectBounds(fits, exactly)
	if bad != nil {
		return nil, bad
	}
	index := make(map[hm.TypeVariable]int, len(vars))
	for i, tv := range vars {
		index[tv] = i
	}
	cands := make([][]candidate, len(vars))
	for i, tv := range vars {
		if cands[i] = said[tv].candidates(tv); len(cands[i]) == 0 {
			return nil, &argMisfit{fit: fits[0], err: fmt.Errorf("the arguments don't settle what the type variables of the call are")}
		}
	}
	// readyAt[i] lists the arguments whose variables the first i+1 decide.
	readyAt := make([][]*argFit, len(vars))
	for _, f := range fits {
		last := -1
		for _, tv := range f.vars() {
			if j, ok := index[tv]; ok && j > last {
				last = j
			}
		}
		if last >= 0 {
			readyAt[last] = append(readyAt[last], f)
		}
	}

	// The most preferred candidates, for the error when nothing fits. What
	// is said exactly is taken as the parameters go: which would do best
	// doesn't matter when none does.
	preferred := hm.NewSubs()
	from := map[hm.TypeVariable][]string{}
	for i, tv := range vars {
		says := cands[i]
		if exact := said[tv][boundExact]; len(exact) > 0 {
			says = exact
		}
		// One a fresh value's own unknowns don't make (a `Cell(null)`'s).
		c := says[0]
		for _, other := range says {
			if concreteHint(other.t) {
				c = other
				break
			}
		}
		preferred[tv] = c.t
		from[tv] = c.from
	}

	budget := maxSolveSteps
	pins := hm.NewSubs()
	var solve func(i int) (hm.Subs, bool)
	solve = func(i int) (hm.Subs, bool) {
		if i == len(vars) {
			subs, bad := fitArgs(fits, pins)
			return subs, bad == nil
		}
		tv := vars[i]
	next:
		for _, c := range cands[i] {
			if budget--; budget < 0 {
				return nil, false
			}
			pins[tv] = c.t
			resolved, err := resolveSubs(pins)
			if err != nil {
				continue
			}
			for _, f := range readyAt[i] {
				if _, err := f.fit(resolved); err != nil {
					continue next
				}
			}
			if subs, ok := solve(i + 1); ok {
				return subs, true
			}
		}
		delete(pins, tv)
		return nil, false
	}
	if subs, ok := solve(0); ok {
		return subs, nil
	}
	_, first := fitArgs(fits, preferred)
	if first == nil {
		first = &argMisfit{fit: fits[0], err: fmt.Errorf("the arguments don't settle what the type variables of the call are")}
	}
	first.err = pinnedError(first.err, first.fit, preferred, from)
	for tv := range first.fit.want.FreeTypeVar() {
		for _, k := range from[tv] {
			if k != first.fit.key {
				first.from = append(first.from, k)
			}
		}
	}
	return nil, first
}

// maxSolveSteps bounds how many candidates solveArgs tries in all.
const maxSolveSteps = 1024

// candidate is a type a variable may be decided as, and the arguments that
// said so.
type candidate struct {
	t    hm.Type
	from []string
	// produced is that the argument only produces values of t, though it is
	// taken to say t exactly: what the variable is may as well be wider.
	produced bool
}

// saidOf is what each argument binding a variable said it is, by how it
// bounds the variable (see argBound).
type saidOf map[argBound][]candidate

// exact lists the types arguments fix the variable as exactly, most
// preferred first. Several may do where generic types that vary say
// different ones: a Box[Cat!] is a Box[Pet!], and a Logger[Pet!] is a
// Logger[Cat!]. What is produced comes first, the narrowest of it before the
// rest, so that the call's result is known as what is in it, a Cat!. One too
// narrow for what others produce or too wide for what they take doesn't fit
// them, so those that do are each a subtype or supertype of the others, and
// this leaves no choice between unrelated ones.
func (s saidOf) exact() []candidate {
	var produced, others []candidate
	for _, c := range s[boundExact] {
		if !c.produced {
			others = append(others, c)
			continue
		}
		at := slices.IndexFunc(produced, func(p candidate) bool {
			return hm.IsSubtypeOf(c.t, p.t) && !hm.IsSubtypeOf(p.t, c.t)
		})
		if at < 0 {
			at = len(produced)
		}
		produced = slices.Insert(produced, at, c)
	}
	return append(produced, others...)
}

// candidates lists the types the variable may be, most preferred first:
// one an argument fixes exactly (in either nullability, since `Cell[b!]`
// and `Cell[b]` fix it as Cat and Cat! for the same Cell[Cat!]); otherwise
// the join of its lower bounds, the meet of its upper bounds, what an
// argument bounding it from both sides says (only one type in the range
// that argument allows), and each upper bound, which the join may be
// either side of when the lower bounds have several least common
// supertypes.
func (s saidOf) candidates(tv hm.TypeVariable) []candidate {
	var out []candidate
	add := func(t hm.Type, from []string) {
		if t == nil {
			return
		}
		for i, c := range out {
			if c.t.Eq(t) {
				out[i].t = hm.JoinCallRules(c.t, t)
				return
			}
		}
		out = append(out, candidate{t: t, from: from})
	}
	if exact := s.exact(); len(exact) > 0 {
		for _, c := range exact {
			add(c.t, c.from)
		}
		for _, c := range exact {
			add(hm.NonNull(c.t), c.from)
		}
		return out
	}
	var joined hm.Type
	var joinedFrom []string
	for _, c := range s[boundLower] {
		joinedFrom = append(joinedFrom, c.from...)
		if joined == nil {
			joined = c.t
			continue
		}
		j, err := hm.Subs{tv: joined}.Compose(hm.Subs{tv: c.t})
		if err != nil {
			joined = nil
			break
		}
		joined = j[tv]
	}
	add(joined, joinedFrom)
	var met hm.Type
	var metFrom []string
	for _, c := range s[boundUpper] {
		metFrom = append(metFrom, c.from...)
		if met == nil {
			met = c.t
			continue
		}
		if met = meetOf(met, c.t); met == nil {
			break
		}
	}
	add(met, metFrom)
	for _, c := range s[boundMixed] {
		add(c.t, c.from)
	}
	for _, c := range s[boundUpper] {
		add(c.t, c.from)
		add(hm.NonNull(c.t), c.from)
	}
	if joined != nil {
		add(hm.NonNull(joined), joinedFrom)
	}
	return out
}

// meetOf returns the widest of a, b and their non-null forms that is a
// subtype of both, or nil: a `b!` taking a Cat! bounds b by Cat, and a
// Sink[Animal!] by Animal!, which Cat! meets.
func meetOf(a, b hm.Type) hm.Type {
	for _, c := range []hm.Type{a, b, hm.NonNull(a), hm.NonNull(b)} {
		if hm.IsSubtypeOf(c, a) && hm.IsSubtypeOf(c, b) {
			return c
		}
	}
	return nil
}

// collectBounds gathers what each argument, checked on its own, said of
// each variable it binds, by how it bounds the variable, and lists those
// variables in the order the arguments write them.
func collectBounds(fits []*argFit, exactly bool) (map[hm.TypeVariable]saidOf, []hm.TypeVariable, *argMisfit) {
	out := map[hm.TypeVariable]saidOf{}
	var vars []hm.TypeVariable
	none := hm.NewSubs()
	for _, f := range fits {
		s, err := f.fit(none)
		if err != nil {
			return nil, nil, &argMisfit{fit: f, err: err}
		}
		bounds := f.bounds(none, false)
		varying := bounds
		if exactly {
			bounds = f.bounds(none, true)
		}
		for _, tv := range f.vars() {
			t, bindsIt := s[tv]
			b, bounded := bounds[tv]
			if !bindsIt || !bounded {
				continue
			}
			if out[tv] == nil {
				out[tv] = saidOf{}
				vars = append(vars, tv)
			}
			out[tv][b] = append(out[tv][b], candidate{
				t:        t,
				from:     []string{f.key},
				produced: varying[tv] == boundLower,
			})
		}
	}
	return out, vars, nil
}

// reinferMisfits infers arguments again as values of the parameter types
// the others make theirs, and settles again: a fresh `Cell(3)` beside a
// Cell[Int] is a Cell[Int] when one is expected of it, though inferred
// alone it is a Cell[Int!]. First every argument, as a value of what the
// arguments said joined; then the argument that doesn't fit, as a value of
// the type it misfits; then the others, as values of what the misfit says
// its variables are (or, for a null, may be: the nullable forms of what
// they were). It returns the original misfit when that doesn't help.
func reinferMisfits(ctx context.Context, env hm.Env, fresh hm.Fresher, fits []*argFit, misfit *argMisfit, joined hm.Subs) (hm.Subs, *argMisfit) {
	if misfit.want == nil {
		return nil, misfit
	}
	// redo infers f again as a value of want, reporting whether its type
	// changed.
	redo := func(f *argFit, want hm.Type) bool {
		if f.value == nil || !concreteHint(want) || fnTypeOf(want) != nil {
			return false
		}
		have, err := f.value.Infer(withExpectedType(ctx, f.value, want), env, fresh)
		if err != nil || have.Eq(f.have) {
			return false
		}
		subs, err := hm.AssignableUncommitted(have, f.want)
		if err != nil {
			return false
		}
		f.have = have
		f.open = f.open || bindsUndecided(subs)
		f.says(subs)
		return true
	}
	// What the arguments said joined, which a fresh instance may be made
	// as: `put(Cell(Cat("a")), Dog("d"))` with `put[b](x: Cell[b]!, v: b!)`
	// takes a Cell[Animal!].
	if len(joined) > 0 {
		changed := false
		for _, f := range fits {
			if want, touched := applyTouched(f.want, joined); touched && redo(f, want) {
				changed = true
			}
		}
		if changed {
			if settled, again := solveArgs(fits); again == nil {
				return settled, nil
			}
		}
	}
	if redo(misfit.fit, misfit.want) {
		if settled, again := solveArgs(fits); again == nil {
			return settled, nil
		}
	}
	_, isNull := uncoerced(misfit.fit.value).(*Null)
	says := hm.NewSubs()
	for tv := range misfit.fit.want.FreeTypeVar() {
		if t, ok := misfit.fit.subs[tv]; ok && concreteHint(t) {
			says[tv] = t
		} else if t, ok := misfit.pins[tv]; ok && isNull {
			says[tv] = hm.Nullable(t)
		}
	}
	if len(says) == 0 {
		return nil, misfit
	}
	changed := false
	for _, f := range fits {
		if f == misfit.fit {
			continue
		}
		if want, touched := applyTouched(f.want, says); touched && redo(f, want) {
			changed = true
		}
	}
	if changed {
		if settled, again := solveArgs(fits); again == nil {
			return settled, nil
		}
	}
	return nil, misfit
}

// pinnedError adds to err, f not fitting its parameter under pins, which of
// its parameter's variables the other arguments decided, and which ones.
func pinnedError(err error, f *argFit, pins hm.Subs, from map[hm.TypeVariable][]string) error {
	var notes []string
	for tv := range f.want.FreeTypeVar() {
		t, pinned := pins[tv]
		if !pinned {
			continue
		}
		others := slices.DeleteFunc(slices.Clone(from[tv]), func(k string) bool { return k == f.key })
		if len(others) == 0 {
			continue
		}
		t = t.Apply(pins).(hm.Type)
		if bare, _ := stripNonNull(t); isTypeVar(bare) {
			// A variable of the call's own (a null's) says nothing the
			// source does.
			continue
		}
		for i, k := range others {
			others[i] = fmt.Sprintf("%q", k)
		}
		noun := "argument"
		if len(others) > 1 {
			noun = "arguments"
		}
		notes = append(notes, fmt.Sprintf("%s is %s here, from %s %s", tv, t, noun, strings.Join(others, " and ")))
	}
	if len(notes) == 0 {
		return err
	}
	slices.Sort(notes)
	return fmt.Errorf("%w; %s", err, strings.Join(notes, "; "))
}
