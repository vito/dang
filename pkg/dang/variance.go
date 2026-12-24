package dang

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/vito/dang/v2/pkg/hm"
)

// Declared variance: a generic type's parameter may be marked covariant
// (`type Step[+s, m]`) or contravariant (`type Sink[-a]`); bare, it is
// invariant. An instance of a covariant type is an instance for any
// supertype of the argument (a Step[Counter!, m] is a Step[Component[m]!,
// m]), and of a contravariant one for any subtype.
//
// What makes that sound is checked against the type's members, all of
// them, public or private, as their readers see them: a field is read for
// its type, a method for its function type, whose arguments and block are
// contravariant positions and whose result is a covariant one. A parameter
// marked + may only appear in covariant positions, and one marked - only in
// contravariant ones; an invariant generic type's argument is a position of
// both, so neither may appear there.
//
// Fields need no more than that, though they can be written: a write
// copies the value at the static type it's made through, so a Step[Cat!]
// seen as a Step[Animal!] gets a Dog by becoming a new Step[Animal!],
// leaving the Step[Cat!] alone. Methods are where it bites: members are
// assignable values, methods included, so a member consuming an `a`
// (`put(x: a)`) could be replaced, through a Box[Cat!], by a function that
// takes only Cats, and then be called through the same value seen as a
// Box[Animal!] with a Dog.
//
// So such a method is sealed: an object type's method whose signature goes
// against its declared variance can't be assigned, from inside the type or
// out (see sealedMember). What stays is the method as declared, the type's
// own code, which is parametric in `a`: it can't tell a Box[Cat!] seen as a
// Box[Animal!] from a Box[Animal!], and anything it does to the value (`value
// = x`) copies it, so it can only build new values or return. A field can't
// be sealed (it is data any constructor call or write may set), so one so
// typed is still an error; nor can an interface's member, since its
// implementations are concrete (a `put(x: Int!)` really uses the Int).

// checkDeclaredVariance checks t's members against the variance its
// parameters are declared with. An object type's methods that go against
// it are sealed instead (see sealedMember).
func checkDeclaredVariance(t *Type, params []*TypeParam, node SourceLocatable) error {
	if t.variances == nil {
		return nil
	}
	for i, p := range t.typeParams {
		declared := hm.VarianceAt(t.variances, i)
		if declared == hm.Invariant {
			continue
		}
		for name, scheme := range t.Bindings(PrivateVisibility) {
			if t.sealable(name) {
				continue
			}
			mt, _ := scheme.Type()
			if mt == nil {
				continue
			}
			// A field typed by its initializer (`pub take = &takeAny`)
			// may have weak parts the type's own code pinned to a
			// parameter since (`self.take = &f`).
			mt = hm.ResolveWeak(mt)
			bad := varianceViolation(mt, p, declared)
			if bad == nil {
				continue
			}
			var at SourceLocatable = node
			if i < len(params) {
				at = params[i]
			}
			kind, why := "member", ""
			if t.Kind == ObjectKind && isMethodType(mt) {
				// A function stored in a field, say a method taken off
				// another value: it can't be sealed like a method.
				kind = "field"
				why = fmt.Sprintf(", and only a method can be sealed against reassignment: %s holds data, not the type's own code", name)
			}
			return NewInferError(fmt.Errorf("%s can't be %s in %s: %s %s %s%s",
				t, declared, p, kind, fieldSignature(name, scheme), bad.explain(declared), why), at)
		}
	}
	return nil
}

// memberUses is how a generic type's members use its parameters: whether
// they produce one, consume it, or both. A bare parameter is invariant all
// the same, except in which parameters the functions among an instance's
// arguments have defaults for (see hm.DefaultVariant). Two such types read
// alike and are equal, so `if (c) { Held(&f) } else { Held(&g) }` is one
// type, callable as both f and g are, unless a member of Held could tell: one
// that calls the function it is given would call g as f, leaving out an
// argument g needs. The type's own methods can't tell, as they are parametric
// in what they are given (see the top of this file), but what they are
// reassigned to can, so one consuming its parameter counts.
//
// A type has one once its members' types are known.
type memberUses struct {
	// solved is set once those of the types its members mention are too.
	solved atomic.Pointer[[]hm.Variance]
}

// defaultVariances is how the generic type t varies with the defaults of the
// functions in its arguments (see memberUses), or nil while its members'
// types aren't known.
func (t *Type) defaultVariances() []hm.Variance {
	if t.uses == nil {
		return nil
	}
	if solved := t.uses.solved.Load(); solved != nil {
		return *solved
	}
	type use struct{ produced, consumed bool }
	// How t and the types its members mention, which may mention t, use
	// their parameters: what each says of its own, given the others, until
	// that says no more.
	found := map[*Type][]use{t: make([]use, len(t.typeParams))}
	complete := true
	argVariance := func(origin *Type, i int) (hm.Variance, bool) {
		if v := hm.VarianceAt(origin.variances, i); v != hm.Invariant {
			return v, true
		}
		if origin.uses == nil {
			complete = false
			return hm.Invariant, true
		}
		if solved := origin.uses.solved.Load(); solved != nil {
			return hm.VarianceAt(*solved, i), true
		}
		if _, ok := found[origin]; !ok {
			found[origin] = make([]use, len(origin.typeParams))
		}
		switch found[origin][i] {
		case use{}:
			return hm.Covariant, false
		case use{produced: true}:
			return hm.Covariant, true
		case use{consumed: true}:
			return hm.Contravariant, true
		}
		return hm.Invariant, true
	}
	for changed := true; changed; {
		changed = false
		known := len(found)
		for _, origin := range slices.Collect(maps.Keys(found)) {
			uses := found[origin]
			for i, p := range origin.typeParams {
				was := uses[i]
				for _, mt := range origin.memberTypes() {
					walkVarianceBy(mt, hm.Covariant, argVariance, func(v hm.TypeVariable, u varianceUse) bool {
						if v == p {
							uses[i].produced = uses[i].produced || u.pos != hm.Contravariant
							uses[i].consumed = uses[i].consumed || u.pos != hm.Covariant
						}
						return true
					})
					// A type declared in the body may use p without naming it.
					hm.Captured(mt, func(_ hm.Type, tv hm.TypeVariable) bool {
						if tv == p {
							uses[i] = use{true, true}
						}
						return tv != p
					})
				}
				changed = changed || uses[i] != was
			}
		}
		changed = changed || len(found) != known
	}
	out := make([]hm.Variance, len(t.typeParams))
	for i, u := range found[t] {
		switch {
		case !u.consumed:
			out[i] = hm.Covariant
		case !u.produced:
			out[i] = hm.Contravariant
		}
	}
	if complete {
		t.uses.solved.Store(&out)
	}
	return out
}

// memberTypes lists the types of a generic type's members: a union's are the
// instances it is made of.
func (t *Type) memberTypes() []hm.Type {
	var out []hm.Type
	for _, m := range t.members {
		if member, ok := m.(*Type); ok && len(t.memberArgs[member]) > 0 {
			out = append(out, member.Instantiate(t.memberArgs[member]))
		}
	}
	for _, scheme := range t.Bindings(PrivateVisibility) {
		if mt, _ := scheme.Type(); mt != nil {
			out = append(out, hm.ResolveWeak(mt))
		}
	}
	return out
}

// sealable reports whether t's member name is a method of an object type
// with declared variance, which is sealed rather than rejected when its
// signature goes against that variance.
func (t *Type) sealable(name string) bool {
	o := t.Origin()
	return o.variances != nil && o.Kind == ObjectKind && o.methods[name]
}

// sealedMember explains why t's member name can't be assigned, when it is
// a method sealed by t's declared variance (see the top of this file), or
// returns "".
func sealedMember(t *Type, name string) string {
	o := t.Origin()
	if !o.sealable(name) {
		return ""
	}
	scheme, ok := o.LocalSchemeOf(name)
	if !ok {
		return ""
	}
	mt, _ := scheme.Type()
	if mt == nil {
		return ""
	}
	for i, p := range o.typeParams {
		declared := hm.VarianceAt(o.variances, i)
		if declared == hm.Invariant {
			continue
		}
		bad := varianceViolation(mt, p, declared)
		if bad == nil {
			continue
		}
		var what string
		switch {
		case bad.pos == hm.Invariant && bad.inside != "":
			what = fmt.Sprintf("holds %s in %s", p, bad.inside)
		case bad.pos == hm.Invariant:
			what = fmt.Sprintf("holds %s where it must stay exactly the type it is", p)
		case declared == hm.Covariant:
			what = "takes " + withArticle(p.String())
		default:
			what = "returns " + withArticle(p.String())
		}
		than := "wider"
		if declared == hm.Contravariant {
			than = "narrower"
		}
		return fmt.Sprintf("%s.%s is sealed: it %s, and %s is %s in %s, so reassigning it could see %s %s than it was written for",
			o.Named, name, what, o.Named, declared, p, withArticle(than), p)
	}
	return ""
}

// checkSealedWrite rejects an assignment to a sealed method (see
// sealedMember): `x.m = f` or `self.m = f` through a value of the type, or a
// bare `m = f` in its own code.
func checkSealedWrite(env hm.Env, r *Reassignment) error {
	var why string
	switch t := r.Target.(type) {
	case *Symbol:
		if frame, ok := resolveBinding(env, t.Name).(*Type); ok {
			why = sealedMember(frame, t.Name)
		}
	case *Select:
		typed, ok := t.Receiver.(interface{ GetInferredType() hm.Type })
		if !ok {
			return nil
		}
		rt, _ := stripNonNull(typed.GetInferredType())
		if mod, ok := rt.(*Type); ok {
			why = sealedMember(mod, t.Field.Name)
		}
	}
	if why == "" {
		return nil
	}
	return NewInferError(fmt.Errorf("cannot assign to %s: %s", strings.TrimSpace(Format(r.Target)), why), r)
}

// withArticle puts "a" or "an" before word, by how it's spoken: a single
// letter by its name ("an m", "a t").
func withArticle(word string) string {
	if len(word) == 1 {
		if strings.ContainsAny(word, "aefhilmnorsx") {
			return "an " + word
		}
		return "a " + word
	}
	if word != "" && strings.ContainsAny(word[:1], "aeiou") {
		return "an " + word
	}
	return "a " + word
}

// checkUnionVariance checks a generic union's declared variance against
// its members: a member's value is matched by its origin (see
// checkPatternArgsDetermined), so each member must vary with the
// parameters it shares with the union as the union does.
func checkUnionVariance(union *Type, params []*TypeParam, node SourceLocatable) error {
	if union.variances == nil {
		return nil
	}
	for _, m := range union.members {
		member, ok := m.(*Type)
		if !ok {
			continue
		}
		args := union.memberArgs[member]
		for j, a := range args {
			tv, ok := a.(hm.TypeVariable)
			if !ok {
				continue
			}
			for i, p := range union.typeParams {
				declared := hm.VarianceAt(union.variances, i)
				if p != tv || declared == hm.Invariant {
					continue
				}
				if mv := hm.VarianceAt(member.variances, j); mv != declared {
					var at SourceLocatable = node
					if i < len(params) {
						at = params[i]
					}
					return NewInferError(fmt.Errorf("%s can't be %s in %s: its member %s is %s in %s, so a pattern on %s couldn't tell what a value's argument is; make %s %s in %s too",
						union, declared, p, member.Instantiate(args), mv, member.typeParams[j], member, member, declared, member.typeParams[j]), at)
				}
			}
		}
	}
	return nil
}

// varianceUse is a position a type parameter is found in where its
// declared variance doesn't allow it.
type varianceUse struct {
	pos hm.Variance
	// inside names the invariant generic type whose argument holds the
	// parameter, when that's what makes the position invariant.
	inside string
}

func (u *varianceUse) explain(declared hm.Variance) string {
	switch {
	case u.pos == hm.Invariant && u.inside != "":
		return fmt.Sprintf("holds it in %s", u.inside)
	case u.pos == hm.Invariant:
		return "holds it where it must stay exactly the type it is"
	case declared == hm.Covariant:
		return "consumes it"
	default:
		return "produces it"
	}
}

// varianceViolation finds a position of p in t, itself in a covariant
// position, that its declared variance doesn't allow, or nil.
func varianceViolation(t hm.Type, p hm.TypeVariable, declared hm.Variance) *varianceUse {
	var found *varianceUse
	variancePositions(t, p, hm.Covariant, func(u varianceUse) bool {
		if u.pos != declared {
			found = &u
			return false
		}
		return true
	})
	return found
}

// variancePositions visits each position of p in t, itself in a position
// of variance start, until visit returns false.
func variancePositions(t hm.Type, p hm.TypeVariable, start hm.Variance, visit func(varianceUse) bool) {
	walkVariance(t, start, func(v hm.TypeVariable, u varianceUse) bool {
		return v != p || visit(u)
	})
}

// walkVariance visits every variable occurrence along with its composed
// variance, stopping at the first one visit rejects.
func walkVariance(t hm.Type, start hm.Variance, visit func(hm.TypeVariable, varianceUse) bool) {
	walkVarianceBy(t, start, func(origin *Type, i int) (hm.Variance, bool) {
		return hm.VarianceAt(origin.variances, i), true
	}, visit)
}

// walkVarianceBy is walkVariance with argVariance saying how a generic type
// varies in its ith argument, and whether it uses it at all: one it doesn't
// is no position.
func walkVarianceBy(t hm.Type, start hm.Variance, argVariance func(origin *Type, i int) (_ hm.Variance, used bool), visit func(hm.TypeVariable, varianceUse) bool) {
	done := false
	type recordPosition struct {
		record *Type
		pos    hm.Variance
	}
	seen := map[recordPosition]bool{}
	var walk func(t hm.Type, pos hm.Variance, inside string)
	walk = func(t hm.Type, pos hm.Variance, inside string) {
		if done || t == nil {
			return
		}
		switch v := t.(type) {
		case hm.TypeVariable:
			if !visit(v, varianceUse{pos: pos, inside: inside}) {
				done = true
			}
		case hm.NullableTypeVariable:
			walk(v.TypeVariable, pos, inside)
		case hm.NonNullType:
			walk(v.Type, pos, inside)
		case ListType:
			walk(v.Type, pos, inside)
		case MapType:
			walk(v.Type, pos, inside)
		case GraphQLListType:
			walk(v.Type, pos, inside)
		case *hm.FunctionType:
			walk(v.Arg(), pos.Of(hm.Contravariant), inside)
			if b := v.Block(); b != nil {
				walk(b, pos.Of(hm.Contravariant), inside)
			}
			walk(v.Ret(false), pos, inside)
		case hm.NullableFunctionType:
			walk(v.Fn, pos, inside)
		case *hm.UnionType:
			for _, o := range v.Options {
				walk(o, pos, inside)
			}
		case *RecordType:
			for _, f := range v.Fields {
				ft, _ := f.Value.Type()
				walk(ft, pos, inside)
			}
		case *Type:
			if v.origin != nil {
				for i, a := range v.typeArgs {
					argVar, used := argVariance(v.origin, i)
					if !used {
						continue
					}
					argPos := pos.Of(argVar)
					argInside := inside
					if argPos == hm.Invariant && pos != hm.Invariant && i < len(v.origin.typeParams) {
						argInside = fmt.Sprintf("%s, which is invariant in %s", v, v.origin.typeParams[i])
					}
					walk(a, argPos, argInside)
				}
				return
			}
			// An anonymous record type is read for its fields; a named
			// type's members are its own.
			key := recordPosition{v, pos}
			if v.Named == "" && v.metaOf == nil && v.importedAs == "" && !seen[key] {
				seen[key] = true
				walk(v.AsRecord(), pos, inside)
			}
		default:
			// A type of components whose variance isn't known here: hold
			// them invariant.
			for _, c := range t.Types() {
				walk(c, hm.Invariant, inside)
			}
		}
	}
	walk(t, start, "")
}

// checkPatternVariance rejects a pattern on an instance of origin (whose
// arguments vars stand for) that a value of the operand option o could
// match for other arguments than the pattern names, by the operand's
// variance. o says what the arguments of its values that have the
// pattern's origin are through the instance of its own generic type the
// pattern's origin has among its supertypes, say Source[v] for Const[v]: a
// v found in a covariant argument of o's type (Source[+a]) is any subtype
// of what o says, which the pattern only takes when origin is covariant in
// it too; one in a contravariant argument is any supertype, likewise. One
// held invariantly anywhere is exactly what o says.
func checkPatternVariance(pattern hm.Type, pmod, origin *Type, erased hm.Type, vars []hm.TypeVariable, o hm.Type) error {
	om, ok := unwrapNonNull(o).(*Type)
	if !ok || om.origin == nil {
		return nil
	}
	var super *Type
	for _, s := range appliedSupertypesOf(unwrapNonNull(erased)) {
		if s.origin == om.origin {
			super = s
			break
		}
	}
	if super == nil {
		return nil
	}
	for i, v := range vars {
		var co, contra, inv bool
		for j, a := range super.typeArgs {
			variancePositions(a, v, hm.VarianceAt(om.origin.variances, j), func(u varianceUse) bool {
				switch u.pos {
				case hm.Covariant:
					co = true
				case hm.Contravariant:
					contra = true
				default:
					inv = true
				}
				return true
			})
		}
		if inv || co == contra {
			continue
		}
		need, kin := hm.Covariant, "subtype"
		if contra {
			need, kin = hm.Contravariant, "supertype"
		}
		if hm.VarianceAt(origin.variances, i) == need {
			continue
		}
		param := origin.typeParams[i]
		want := "?"
		if i < len(pmod.typeArgs) {
			want = pmod.typeArgs[i].String()
		}
		return fmt.Errorf("pattern %s can't be told apart from other %s values: %s is %s, so a %s may hold a %s whose %s is any %s of %s, and values don't carry their type arguments; %s would have to be %s in %s too",
			pattern, origin, om.origin, varianceIn(om.origin), o, origin, param, kin, want, origin, need, param)
	}
	return nil
}

// varianceIn describes the variance a generic type declares, `covariant
// in a`.
func varianceIn(t *Type) string {
	var parts []string
	for i, p := range t.typeParams {
		if v := hm.VarianceAt(t.variances, i); v != hm.Invariant {
			parts = append(parts, fmt.Sprintf("%s in %s", v, p))
		}
	}
	if len(parts) == 0 {
		return "invariant"
	}
	return strings.Join(parts, " and ")
}

// appliedSupertypesOf lists t and its supertypes, transitively and nearest
// first, that are instances of generic types.
func appliedSupertypesOf(t hm.Type) []*Type {
	var out []*Type
	seen := map[hm.Type]bool{}
	queue := []hm.Type{t}
	for depth := 0; len(queue) > 0 && depth < 16; depth++ {
		var next []hm.Type
		for _, s := range queue {
			if seen[s] {
				continue
			}
			seen[s] = true
			if st, ok := s.(*Type); ok && st.origin != nil {
				out = append(out, st)
			}
			next = append(next, s.Supertypes()...)
		}
		queue = next
	}
	return out
}
