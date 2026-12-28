package dang

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/vito/dang/v2/pkg/hm"
)

// Variance: an instance of a covariant type is an instance for any supertype
// of the argument (a Step[Counter!, m] is a Step[Component[m]!, m]), of a
// contravariant one for any subtype, and of an invariant one for that very
// argument. A generic type's parameter varies as the type's declaration
// uses it (see variance_infer.go), and may be marked covariant (`type
// Step[+s, m]`) or contravariant (`type Sink[-a]`) to promise that it does:
// a change that breaks the promise is an error where it is made. One marked
// invariant (`type Box[=a]`) relates fewer of its instances than its members
// would allow, which is always sound, so there is nothing to check.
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
// leaving the Step[Cat!] alone. A field holding a function is no different: one
// consuming an `a` (`&put(x: a): b`) may hold, in a Box[Cat!], a function that
// takes only Cats, and the same value seen as a Box[Animal!] would call it
// with a Dog.
//
// An object type's own methods are exempt. No value has a method of its own
// (see fixed_methods.go): it is always the one declared, whose code is
// parametric in `a`. It can't tell a Box[Cat!] seen as a Box[Animal!] from a
// Box[Animal!], and anything it does to the value (`value = x`) copies it, so
// it can only build new values or return. An interface's member isn't exempt,
// since its implementations are concrete (a `put(x: Int!)` really uses the
// Int).

// checkDeclaredVariance checks t's members, other than an object type's
// methods, against the variance its parameters are declared with, or were
// inferred to have before its body was.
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
			if _, isMethod := t.methods[name]; isMethod && t.Kind == ObjectKind {
				continue
			}
			if _, isType := t.LocalNamedType(name); isType {
				// A type declared in the body: its constructor is the
				// type's own code too.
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
				// Whatever function a value was given: it may use its
				// argument as the very type it had there.
				kind = "field"
				why = fmt.Sprintf(", and the function %s holds is each value's own; only a method, the type's own code, may", name)
			}
			if t.inference != nil && t.inference.bare[i] {
				// Its type turned out other than the declaration said:
				// code checked before it was relied on that.
				return NewInferError(fmt.Errorf("%s was inferred to be %s in %s before the type of `%s` was known, but %s %s %s; write its type",
					t, declared, p, name, kind, fieldSignature(name, scheme), bad.explain(declared)), at)
			}
			return NewInferError(fmt.Errorf("%s can't be %s in %s: %s %s %s%s",
				t, declared, p, kind, fieldSignature(name, scheme), bad.explain(declared), why), at)
		}
	}
	return nil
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
// its members: a value of the union seen as another instance of it must be
// one of that instance's members, for the arms naming them to cover it, so
// each member must vary with the parameters it shares with the union as the
// union does.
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
			tv, _, ok := union.paramOf(a)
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
					return NewInferError(fmt.Errorf("%s can't be %s in %s: its member %s is %s in %s (%s), so a pattern on %s couldn't tell what a value's argument is; make %s %s in %s too",
						union, declared, p, member.Instantiate(args), mv, member.typeParams[j], member.explainVariance(j), member, member, declared, member.typeParams[j]), at)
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
	// parameter, or the type capturing it, when that's what makes the
	// position invariant.
	inside string
	// captured is set for a use by a type that captures the parameter (see
	// captures.go), whose members may use it in any way.
	captured bool
	// setsNull is set for a use written `a?` or `a!`, which is the same type
	// whether or not a is nullable.
	setsNull bool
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
// variance, stopping at the first one visit rejects. It reports whether
// the walk met a fragment whose record has not been populated yet.
func walkVariance(t hm.Type, start hm.Variance, visit func(hm.TypeVariable, varianceUse) bool) (pendingFragment *Type) {
	return walkVarianceAt(t, start, func(origin *Type, i int) (hm.Variance, bool) {
		return hm.VarianceAt(origin.variances, i), true
	}, visit)
}

// walkVarianceAt is walkVariance with at giving the variance of a generic
// type in its ith parameter, and whether the type uses that parameter at
// all: an argument for one it doesn't use isn't visited.
func walkVarianceAt(t hm.Type, start hm.Variance, at func(origin *Type, i int) (hm.Variance, bool), visit func(hm.TypeVariable, varianceUse) bool) (pendingFragment *Type) {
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
			if !visit(v.TypeVariable, varianceUse{pos: pos, inside: inside, setsNull: true}) {
				done = true
			}
		case hm.NonNullType:
			if tv, ok := v.Type.(hm.TypeVariable); ok {
				if !visit(tv, varianceUse{pos: pos, inside: inside, setsNull: true}) {
					done = true
				}
				return
			}
			walk(v.Type, pos, inside)
		case GraphQLListType:
			walk(v.Type, pos, inside)
		case *hm.FunctionType:
			walk(v.Arg(), pos.Of(hm.Contravariant), inside)
			if b := v.Block(); b != nil {
				walk(b, pos.Of(hm.Contravariant), inside)
			}
			walk(v.Ret(false), pos, inside)
			// What it emits goes to whoever calls it, as its result does.
			for _, e := range v.Emits() {
				walk(e, pos, inside)
			}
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
			for _, tv := range slices.Sorted(maps.Keys(v.CapturedTypeVars())) {
				if done {
					return
				}
				if !visit(tv, varianceUse{pos: hm.Invariant, inside: fmt.Sprintf("%s, which is declared in the scope of %s", v, capturedVarOwner(tv)), captured: true}) {
					done = true
				}
			}
			if v.origin != nil {
				for i, a := range v.typeArgs {
					argVariance, used := at(v.origin, i)
					if !used {
						continue
					}
					argPos := pos.Of(argVariance)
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
			if v.pendingImplements != nil {
				pendingFragment = v
				return
			}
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
	return pendingFragment
}

// checkPatternVariance reports a pattern on an instance of origin (whose
// arguments vars stand for) that by origin a value of the operand option o
// could match for other arguments than the pattern names, by the operand's
// variance. o says what the arguments of its values that have the
// pattern's origin are through the instance of its own generic type the
// pattern's origin has among its supertypes, say Source[v] for Const[v]: a
// v found in a covariant argument of o's type (Source[+a]) is any subtype
// of what o says, which the pattern only takes when origin is covariant in
// it too; one in a contravariant argument is any supertype, likewise. One
// held invariantly anywhere is exactly what o says.
func checkPatternVariance(pattern hm.Type, pmod, origin *Type, erased hm.Type, vars []hm.TypeVariable, o hm.Type) error {
	om, super := operandSuper(erased, o)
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
		return &patternArgsError{pattern: pattern, origin: origin,
			reason: fmt.Sprintf("%s is %s, so a %s may hold a %s whose %s is any %s of %s", om.origin, varianceIn(om.origin), o, origin, param, kin, want),
			hint:   fmt.Sprintf("%s would have to be %s in %s too, but is %s (%s)", origin, need, param, hm.VarianceAt(origin.variances, i), origin.explainVariance(i))}
	}
	return nil
}

// operandSuper returns the instance the operand option o is, and the one of
// the same generic type that erased, a pattern's origin applied to variables,
// has among its supertypes: Source[v] for Const[v] on a Source[Int!]. They are
// nil when there is none.
func operandSuper(erased, o hm.Type) (om, super *Type) {
	om, ok := unwrapNonNull(o).(*Type)
	if !ok || om.origin == nil {
		return nil, nil
	}
	for _, s := range appliedSupertypesOf(unwrapNonNull(erased)) {
		if s.origin == om.origin {
			return om, s
		}
	}
	return nil, nil
}

// nullableReadings are the two instances of origin that differ in whether the
// argument of its parameter param is nullable, both of which values of an
// operand option may be (see eitherNullability).
type nullableReadings struct {
	param             int
	super             *Type
	nonNull, nullable hm.Type
}

// eitherNullability finds the parameters of origin that a value of the operand
// option o may have a nullable or a non-null argument for, o's type not saying
// which: with `Slot[a] implements Source[a?]`, a Slot[Int] and a Slot[Int!]
// are both a Source[Int], and with `On[a] implements Listener[a!]`, an On[Int]
// and an On[Int!] are both a Listener[Int!]. A parameter declared `a!` stands
// for no nullable type, so it has just the one reading. subs is what o says of
// vars, the variables origin's parameters are in erased. A pattern matching by
// origin must take values of both.
func eitherNullability(origin *Type, erased hm.Type, vars []hm.TypeVariable, subs hm.Subs, o hm.Type) []nullableReadings {
	_, super := operandSuper(erased, o)
	if super == nil {
		return nil
	}
	var found []nullableReadings
	for i, v := range vars {
		bound, ok := subs[v]
		if !ok || origin.paramNonNull(i) || !slices.ContainsFunc(super.typeArgs, func(a hm.Type) bool { return setsNullability(a, v) }) {
			continue
		}
		read := func(arg hm.Type) (hm.Type, bool) {
			args := make([]hm.Type, len(vars))
			for j, w := range vars {
				args[j] = w.Apply(subs).(hm.Type)
			}
			args[i] = arg
			t := hm.NonNullType{Type: origin.Instantiate(args)}
			_, err := hm.AssignableUncommitted(t, o)
			return t, err == nil
		}
		nonNull, mayBeNonNull := read(hm.NonNull(bound))
		nullable, mayBeNullable := read(hm.Nullable(bound))
		if mayBeNonNull && mayBeNullable {
			found = append(found, nullableReadings{param: i, super: super, nonNull: nonNull, nullable: nullable})
		}
	}
	return found
}

// setsNullability reports whether v is written `v?` or `v!` anywhere in t.
func setsNullability(t hm.Type, v hm.TypeVariable) bool {
	found := false
	variancePositions(t, v, hm.Covariant, func(u varianceUse) bool {
		found = u.setsNull
		return !found
	})
	return found
}

// checkPatternNullability reports a pattern on an instance of origin that
// doesn't take both of the instances eitherNullability finds: only one that
// varies in the parameter can.
func checkPatternNullability(pattern hm.Type, pmod, origin *Type, erased hm.Type, vars []hm.TypeVariable, subs hm.Subs, o hm.Type) error {
	written := hm.NewSubs()
	for i, v := range vars {
		written.Add(v, origin.typeParams[i])
	}
	takes := func(t hm.Type) bool {
		_, err := hm.AssignableUncommitted(unwrapNonNull(t), pmod)
		return err == nil
	}
	for _, r := range eitherNullability(origin, erased, vars, subs, o) {
		if takes(r.nonNull) && takes(r.nullable) {
			continue
		}
		param := origin.typeParams[r.param]
		var hint string
		switch hm.VarianceAt(origin.variances, r.param) {
		case hm.Covariant:
			hint = fmt.Sprintf("match %s, which takes both", r.nullable)
		case hm.Contravariant:
			hint = fmt.Sprintf("match %s, which takes both", r.nonNull)
		default:
			hint = fmt.Sprintf("only a pattern on a type that varies in %s could take both, and %s is invariant", param, origin)
			if e := origin.explainVariance(r.param); e != "" {
				hint += " (" + e + ")"
			}
		}
		return &patternArgsError{pattern: pattern, origin: origin, hint: hint,
			reason: fmt.Sprintf("%s implements %s, so a %s may hold a %s or a %s", origin, r.super.Apply(written), o, unwrapNonNull(r.nonNull), unwrapNonNull(r.nullable))}
	}
	return nil
}

// varianceIn describes the variance of a generic type, `covariant in a`.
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
