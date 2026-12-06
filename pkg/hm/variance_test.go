package hm

import (
	"strings"
	"testing"
)

// testNamed is a named type with declared supertypes.
type testNamed struct {
	name   string
	supers []Type
}

func (t *testNamed) Name() string                                   { return t.name }
func (t *testNamed) Apply(Subs) Substitutable                       { return t }
func (t *testNamed) FreeTypeVar() TypeVarSet                        { return NewTypeVarSet() }
func (t *testNamed) Normalize(TypeVarSet, TypeVarSet) (Type, error) { return t, nil }
func (t *testNamed) Types() Types                                   { return nil }
func (t *testNamed) Eq(o Type) bool                                 { return t == o }
func (t *testNamed) Supertypes() []Type                             { return t.supers }
func (t *testNamed) String() string                                 { return t.name }

// testApplied is an instance of a generic type whose constructor declares
// variances.
type testApplied struct {
	ctor      string
	args      []Type
	variances []Variance
}

func (t *testApplied) TypeConstructor() (any, []Type) { return t.ctor, t.args }
func (t *testApplied) ArgVariances() []Variance       { return t.variances }
func (t *testApplied) Reapply(args []Type) Type {
	return &testApplied{t.ctor, args, t.variances}
}
func (t *testApplied) Name() string { return t.String() }
func (t *testApplied) Apply(s Subs) Substitutable {
	args := make([]Type, len(t.args))
	for i, a := range t.args {
		args[i] = a.Apply(s).(Type)
	}
	return &testApplied{t.ctor, args, t.variances}
}
func (t *testApplied) FreeTypeVar() TypeVarSet {
	var out TypeVarSet
	for _, a := range t.args {
		out = a.FreeTypeVar().Union(out)
	}
	return out
}
func (t *testApplied) Normalize(TypeVarSet, TypeVarSet) (Type, error) { return t, nil }
func (t *testApplied) Types() Types                                   { return t.args }
func (t *testApplied) Eq(o Type) bool {
	ot, ok := o.(*testApplied)
	if !ok || ot.ctor != t.ctor || len(ot.args) != len(t.args) {
		return false
	}
	for i := range t.args {
		if !t.args[i].Eq(ot.args[i]) {
			return false
		}
	}
	return true
}
func (t *testApplied) Supertypes() []Type { return nil }
func (t *testApplied) String() string {
	args := make([]string, len(t.args))
	for i, a := range t.args {
		args[i] = a.String()
	}
	return t.ctor + "[" + strings.Join(args, ", ") + "]"
}

func TestDeclaredVariance(t *testing.T) {
	animal := &testNamed{name: "Animal"}
	cat := &testNamed{name: "Cat", supers: []Type{animal}}
	dog := &testNamed{name: "Dog", supers: []Type{animal}}

	inst := func(v Variance, arg Type) Type {
		return &testApplied{"T", []Type{arg}, []Variance{v}}
	}
	for _, c := range []struct {
		v                        Variance
		catToAnimal, animalToCat bool
	}{
		{Invariant, false, false},
		{Covariant, true, false},
		{Contravariant, false, true},
	} {
		if _, err := Assignable(inst(c.v, cat), inst(c.v, animal)); (err == nil) != c.catToAnimal {
			t.Errorf("%s: T[Cat] to T[Animal]: %v", c.v, err)
		}
		if _, err := Assignable(inst(c.v, animal), inst(c.v, cat)); (err == nil) != c.animalToCat {
			t.Errorf("%s: T[Animal] to T[Cat]: %v", c.v, err)
		}
	}

	// A variable is bound to exactly the type it meets.
	a := TypeVariable('a')
	subs, err := Assignable(inst(Covariant, cat), inst(Covariant, a))
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := subs.Get(a); got != Type(cat) {
		t.Errorf("a bound to %v, want Cat", got)
	}

	// Joins meet at the arguments' common supertype when covariant, at the
	// narrower one when contravariant, and not at all when invariant.
	merged, _, err := MergeTypes(inst(Covariant, cat), inst(Covariant, dog))
	if err != nil {
		t.Fatal(err)
	}
	if !merged.Eq(inst(Covariant, animal)) {
		t.Errorf("covariant join: %v", merged)
	}
	merged, _, err = MergeTypes(inst(Contravariant, cat), inst(Contravariant, animal))
	if err != nil {
		t.Fatal(err)
	}
	if !merged.Eq(inst(Contravariant, cat)) {
		t.Errorf("contravariant join: %v", merged)
	}
	if _, _, err := MergeTypes(inst(Invariant, cat), inst(Invariant, dog)); err == nil {
		t.Error("invariant instances joined")
	}
}
