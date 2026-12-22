package hm

import "testing"

// MatchInstance is hm's own algorithm over hm's own types, which no Dang
// program reaches directly: Dang's fixtures cover what it is used for (the
// types a generic body runs at), these the readings themselves.

func readInstance(pattern, actual Type) map[TypeVariable][]Type {
	read := map[TypeVariable][]Type{}
	MatchInstance(pattern, actual, func(tv TypeVariable, t Type) {
		read[tv] = append(read[tv], t)
	})
	return read
}

func TestMatchInstanceReadsEveryOccurrence(t *testing.T) {
	cat := &testNamed{name: "Cat"}
	a := TypeVariable('a')
	box := func(arg Type) Type { return &testApplied{ctor: "Box", args: []Type{arg}} }

	// (x: a!, b: Box[a]): a  at  (x: Cat!, b: Box[Cat]): Cat
	pattern := NewFnType(&testApplied{ctor: "args", args: []Type{NonNullType{a}, box(a)}}, a)
	actual := NewFnType(&testApplied{ctor: "args", args: []Type{NonNullType{cat}, box(cat)}}, cat)
	read := readInstance(pattern, actual)
	if len(read) != 1 || len(read[a]) != 3 {
		t.Fatalf("expected three readings of a, got %v", read)
	}
	for _, got := range read[a] {
		if got != Type(cat) {
			t.Errorf("expected every occurrence of a to read Cat, got %s", got)
		}
	}
}

func TestMatchInstanceReadsTheResultFirst(t *testing.T) {
	cat, animal := &testNamed{name: "Cat"}, &testNamed{name: "Animal"}
	a := TypeVariable('a')
	// A function only used as a supertype of an instance reads differently
	// in its arguments; its result's reading comes first.
	pattern := NewFnType(&testApplied{ctor: "args", args: []Type{a}}, a)
	actual := NewFnType(&testApplied{ctor: "args", args: []Type{cat}}, animal)
	read := readInstance(pattern, actual)
	if len(read[a]) != 2 || read[a][0] != Type(animal) || read[a][1] != Type(cat) {
		t.Errorf("expected the result's reading first, got %v", read[a])
	}
}

func TestMatchInstanceReportsShape(t *testing.T) {
	cat := &testNamed{name: "Cat"}
	a := TypeVariable('a')
	box := func(arg Type) Type { return &testApplied{ctor: "Box", args: []Type{arg}} }
	crate := &testApplied{ctor: "Crate", args: []Type{cat}}
	shaped := func(pattern, actual Type) bool {
		return MatchInstance(pattern, actual, func(TypeVariable, Type) {})
	}
	if !shaped(NewFnType(box(a), a), NewFnType(box(cat), cat)) {
		t.Error("expected an instance to have its pattern's shape")
	}
	// Another constructor where the pattern holds a variable is no
	// instance; where it holds none, there was nothing to read.
	if shaped(NewFnType(box(a), cat), NewFnType(crate, cat)) {
		t.Error("expected another constructor in a variable's place to be reported")
	}
	if !shaped(NewFnType(box(cat), a), NewFnType(crate, cat)) {
		t.Error("expected a part without variables not to count")
	}
	if shaped(NewFnType(box(a), a), cat) {
		t.Error("expected a non-function for a function holding variables to be reported")
	}
	// Rigid and weak variables are not read, so they are no shape to miss.
	rigid := Rigid(TypeVariable('r'))
	if !shaped(box(rigid), crate) {
		t.Error("expected a part holding only rigid variables not to count")
	}
}

func TestMatchOccurrencesSaysWhatReadsNullability(t *testing.T) {
	cat := &testNamed{name: "Cat"}
	a := TypeVariable('a')
	box := func(arg Type) Type { return &testApplied{ctor: "Box", args: []Type{arg}} }
	type reading struct {
		t     Type
		whole bool
	}
	var got []reading
	// (x: a, y: a!, z: a?, b: Box[a]!)  at  (x: Cat!, y: Cat!, z: Cat, b: Box[Cat]!)
	pattern := &testApplied{ctor: "args", args: []Type{a, NonNullType{a}, NullableTypeVariable{a}, NonNullType{box(a)}}}
	actual := &testApplied{ctor: "args", args: []Type{NonNullType{cat}, NonNullType{cat}, cat, NonNullType{box(cat)}}}
	MatchOccurrences(pattern, actual, func(_ TypeVariable, t Type, whole bool) {
		got = append(got, reading{t, whole})
	})
	want := []reading{
		// A bare a is all of what it stands for, non-null here.
		{NonNullType{cat}, true},
		// `a!` and `a?` say the type, not whether a may be null.
		{cat, false},
		{cat, false},
		// A type's argument is a bare a again, whatever wraps the type.
		{cat, true},
	}
	if len(got) != len(want) {
		t.Fatalf("expected %d readings, got %v", len(want), got)
	}
	for i, w := range want {
		if !got[i].t.Eq(w.t) || got[i].whole != w.whole {
			t.Errorf("reading %d: expected %v, got %v", i, w, got[i])
		}
	}
}

func TestMatchInstanceLeavesOtherVariablesAlone(t *testing.T) {
	cat := &testNamed{name: "Cat"}
	a := TypeVariable('a')
	rigid := Rigid(TypeVariable('r'))
	weak, cell := NewOpenWeakVar(TypeVariable('w'))
	_ = cell
	pattern := &testApplied{ctor: "args", args: []Type{a, rigid, weak, NullableTypeVariable{a}}}
	actual := &testApplied{ctor: "args", args: []Type{cat, cat, cat, cat}}
	read := readInstance(pattern, actual)
	if len(read) != 1 || len(read[a]) != 2 {
		t.Errorf("expected only the flexible a to be read, twice, got %v", read)
	}
}

func TestMatchInstanceReadsNothingAcrossShapes(t *testing.T) {
	cat := &testNamed{name: "Cat"}
	a := TypeVariable('a')
	box := &testApplied{ctor: "Box", args: []Type{a}}
	crate := &testApplied{ctor: "Crate", args: []Type{cat}}
	if read := readInstance(box, crate); len(read) != 0 {
		t.Errorf("expected nothing read from another constructor, got %v", read)
	}
	if read := readInstance(NewFnType(box, a), cat); len(read) != 0 {
		t.Errorf("expected nothing read from a non-function, got %v", read)
	}
	// A possibly-null function is the same function when it isn't null.
	fn := NewFnType(&testApplied{ctor: "args"}, a)
	nullable := NullableFunctionType{Fn: NewFnType(&testApplied{ctor: "args"}, cat)}
	if read := readInstance(fn, nullable); len(read[a]) != 1 || read[a][0] != Type(cat) {
		t.Errorf("expected a to read Cat through a nullable function, got %v", read)
	}
}
