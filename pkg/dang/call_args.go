package dang

import (
	"context"
	"fmt"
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
// fits its parameter under it (settleArgs). When the join doesn't, the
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

// argFit is an argument a call passes, with the type it was inferred to
// have and its parameter's type, in the callee's own variables.
type argFit struct {
	key    string
	value  Node
	have   hm.Type
	want   hm.Type
	coerce *Coerce
	// subs is what checking the argument when it was inferred bound.
	subs hm.Subs
}

// fit checks the argument against its parameter under subs, and returns
// what fitting it there binds. Where subs binds none of their variables,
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
		return s, nil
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
	see(f.want, hm.Covariant)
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
func (m *argMisfit) inferError() error {
	return fmt.Errorf("argument %q: %w", m.fit.key, NewInferError(m.err, m.fit.value))
}

// maxSettleRounds bounds how often fitting the arguments under a
// substitution may bind more: each round only binds variables the last one
// left, so this is never reached in practice.
const maxSettleRounds = 8

// fitArgs checks that every argument fits its parameter under subs, and
// returns subs with whatever fitting them there still binds.
func fitArgs(fits []argFit, subs hm.Subs) (hm.Subs, *argMisfit) {
	subs, err := resolveSubs(subs)
	if err != nil {
		return nil, &argMisfit{fit: &fits[0], err: err}
	}
	for range maxSettleRounds {
		var more hm.Subs
		for i := range fits {
			f := &fits[i]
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
			return nil, &argMisfit{fit: &fits[0], err: err}
		}
		subs = next
	}
	return nil, &argMisfit{fit: &fits[0], err: fmt.Errorf("the arguments don't settle what the type variables of the call are")}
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

// settleArgs returns the substitution a call's arguments make together: what
// the generic types among them say exactly, when that takes them all, or else
// joined, what each said alone merged to common supertypes, when every
// argument fits its parameter under that, and otherwise what solveArgs finds.
func settleArgs(fits []argFit, joined hm.Subs) (hm.Subs, *argMisfit) {
	var exactMisfit *argMisfit
	if len(fits) > 1 && slices.ContainsFunc(fits, func(f argFit) bool { return f.varies() }) {
		subs, misfit := solveBounds(fits, true)
		if misfit == nil {
			return subs, nil
		}
		exactMisfit = misfit
	}
	if subs, misfit := fitArgs(fits, joined); misfit == nil {
		return subs, nil
	}
	subs, misfit := solveArgs(fits)
	if misfit != nil && exactMisfit != nil {
		// What the generic types say is what the other arguments are
		// expected to fit.
		return nil, exactMisfit
	}
	return subs, misfit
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
func solveArgs(fits []argFit) (hm.Subs, *argMisfit) {
	return solveBounds(fits, false)
}

// solveBounds is solveArgs, or with exactly, solveArgs as if every generic
// type were invariant.
func solveBounds(fits []argFit, exactly bool) (hm.Subs, *argMisfit) {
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
			return nil, &argMisfit{fit: &fits[0], err: fmt.Errorf("the arguments don't settle what the type variables of the call are")}
		}
	}
	// readyAt[i] lists the arguments whose variables the first i+1 decide.
	readyAt := make([][]*argFit, len(vars))
	for i := range fits {
		last := -1
		for _, tv := range fits[i].vars() {
			if j, ok := index[tv]; ok && j > last {
				last = j
			}
		}
		if last >= 0 {
			readyAt[last] = append(readyAt[last], &fits[i])
		}
	}

	// The most preferred candidates, for the error when nothing fits.
	preferred := hm.NewSubs()
	from := map[hm.TypeVariable][]string{}
	for i, tv := range vars {
		// One a fresh value's own unknowns don't make (a `Cell(null)`'s).
		c := cands[i][0]
		for _, other := range cands[i] {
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
		first = &argMisfit{fit: &fits[0], err: fmt.Errorf("the arguments don't settle what the type variables of the call are")}
	}
	first.err = pinnedError(first.err, first.fit, preferred, from)
	return nil, first
}

// maxSolveSteps bounds how many candidates solveArgs tries in all.
const maxSolveSteps = 1024

// candidate is a type a variable may be decided as, and the arguments that
// said so.
type candidate struct {
	t    hm.Type
	from []string
}

// saidOf is what each argument binding a variable said it is, by how it
// bounds the variable (see argBound).
type saidOf map[argBound][]candidate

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
		out = append(out, candidate{t, from})
	}
	if exact := s[boundExact]; len(exact) > 0 {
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
func collectBounds(fits []argFit, exactly bool) (map[hm.TypeVariable]saidOf, []hm.TypeVariable, *argMisfit) {
	out := map[hm.TypeVariable]saidOf{}
	var vars []hm.TypeVariable
	none := hm.NewSubs()
	for i := range fits {
		f := &fits[i]
		s, err := f.fit(none)
		if err != nil {
			return nil, nil, &argMisfit{fit: f, err: err}
		}
		bounds := f.bounds(none, exactly)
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
			out[tv][b] = append(out[tv][b], candidate{t, []string{f.key}})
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
func reinferMisfits(ctx context.Context, env hm.Env, fresh hm.Fresher, fits []argFit, misfit *argMisfit, joined hm.Subs) (hm.Subs, *argMisfit) {
	if misfit.want == nil {
		return nil, misfit
	}
	// redo infers f again as a value of want, reporting whether its type
	// changed.
	redo := func(f *argFit, want hm.Type) bool {
		if !concreteHint(want) || fnTypeOf(want) != nil {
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
		f.have, f.subs = have, subs
		return true
	}
	// What the arguments said joined, which a fresh instance may be made
	// as: `put(Cell(Cat("a")), Dog("d"))` with `put[b](x: Cell[b]!, v: b!)`
	// takes a Cell[Animal!].
	if len(joined) > 0 {
		changed := false
		for i := range fits {
			if want, touched := applyTouched(fits[i].want, joined); touched && redo(&fits[i], want) {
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
	for i := range fits {
		f := &fits[i]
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
