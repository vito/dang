package hm

import "testing"

// A rigid variable may stand for a non-null type, so nothing possibly null
// is one of its values, and unification never binds it to make it nullable.
func TestRigidVariablesStayNonNullable(t *testing.T) {
	a := Rigid(TypeVariable('a'))
	b := Rigid(TypeVariable('b'))
	null := NullableTypeVariable{TypeVariable: FreshVar(0)}
	flex := FreshVar(1)

	refused := []struct {
		name       string
		have, want Type
	}{
		{"null as a", null, a},
		{"a? as a", NullableTypeVariable{TypeVariable: a}, a},
		{"a? as b?", NullableTypeVariable{TypeVariable: a}, NullableTypeVariable{TypeVariable: b}},
		{"Int as a?", simpleType("Int"), NullableTypeVariable{TypeVariable: a}},
	}
	for _, c := range refused {
		if subs, err := Assignable(c.have, c.want); err == nil {
			t.Errorf("%s: want an error, got %v", c.name, subs)
		}
	}

	accepted := []struct {
		name       string
		have, want Type
	}{
		{"a as a?", a, NullableTypeVariable{TypeVariable: a}},
		{"a as null's variable", a, null},
		{"a? as null's variable", NullableTypeVariable{TypeVariable: a}, null},
		{"a! as a", NonNullType{Type: a}, a},
		{"a as a flexible variable", a, flex},
	}
	for _, c := range accepted {
		subs, err := Assignable(c.have, c.want)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		for tv := range subs {
			if tv.IsRigid() {
				t.Errorf("%s: bound rigid %s in %v", c.name, tv, subs)
			}
		}
	}
}

// The nullable form of a! is a?, not a: merging a value of a! with null
// gives an a?, which is no a, as a may stand for a non-null type.
func TestNullableFormOfNonNullVariable(t *testing.T) {
	a := Rigid(TypeVariable('a'))
	if got := Nullable(NonNullType{Type: a}); !got.Eq(NullableTypeVariable{TypeVariable: a}) {
		t.Errorf("Nullable(a!) = %s, want a?", got)
	}
	null := NullableTypeVariable{TypeVariable: FreshVar(0)}
	for _, pair := range [][2]Type{{NonNullType{Type: a}, null}, {null, NonNullType{Type: a}}} {
		merged, _, err := MergeTypes(pair[0], pair[1])
		if err != nil {
			t.Fatalf("merging %s and %s: %v", pair[0], pair[1], err)
		}
		if !merged.Eq(NullableTypeVariable{TypeVariable: a}) {
			t.Errorf("merging %s and %s = %s, want a?", pair[0], pair[1], merged)
		}
		if IsSubtypeOf(merged, a) {
			t.Errorf("merging %s and %s gave %s, which fits a", pair[0], pair[1], merged)
		}
	}
}

// A value where a flexible variable's nullable form a? is wanted makes a
// its non-null form: a parameter `x: a = null` takes an a or nothing, so an
// argument that may be null says a is what it is when it isn't.
func TestNullableFormBindsNonNull(t *testing.T) {
	a := FreshVar(0)
	intType := simpleType("Int")
	for _, have := range []Type{intType, NonNullType{Type: intType}} {
		subs, err := Assignable(have, NullableTypeVariable{TypeVariable: a})
		if err != nil {
			t.Fatalf("%s as a?: %v", have, err)
		}
		if got, ok := subs[a]; !ok || !got.Eq(NonNullType{Type: intType}) {
			t.Errorf("%s as a?: a should be Int!, got %v", have, subs)
		}
	}
}
