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
		return fmt.Errorf("pattern %s can't be told apart from other %s values: %s is %s, so a %s may hold a %s whose %s is any %s of %s, and values don't carry their type arguments; %s would have to be %s in %s too, but is %s (%s)",
			pattern, origin, om.origin, varianceIn(om.origin), o, origin, param, kin, want, origin, need, param, hm.VarianceAt(origin.variances, i), origin.explainVariance(i))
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
