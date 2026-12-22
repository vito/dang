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
