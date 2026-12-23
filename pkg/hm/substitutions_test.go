package hm

import "testing"

type simpleType string

func (t simpleType) Name() string { return string(t) }

func (t simpleType) Apply(Subs) Substitutable { return t }

func (t simpleType) FreeTypeVar() TypeVarSet { return NewTypeVarSet() }

func (t simpleType) Normalize(TypeVarSet, TypeVarSet) (Type, error) { return t, nil }

func (t simpleType) Types() Types { return nil }

func (t simpleType) Eq(other Type) bool {
	otherSimple, ok := other.(simpleType)
	return ok && t == otherSimple
}

func (t simpleType) Supertypes() []Type { return nil }

func (t simpleType) String() string { return string(t) }

func TestComposeMergesNullableConstraint(t *testing.T) {
	intType := simpleType("Int")

	left := Subs{
		TypeVariable('a'): NonNullType{Type: intType},
	}
	right := Subs{
		TypeVariable('a'): NullableTypeVariable{TypeVariable: TypeVariable('n')},
	}

	got, err := left.Compose(right)
	if err != nil {
		t.Fatalf("compose failed: %v", err)
	}

	merged, found := got.Get(TypeVariable('a'))
	if !found {
		t.Fatalf("missing merged substitution for a")
	}
	if !merged.Eq(intType) {
		t.Fatalf("expected nullable Int, got %s", merged)
	}
}

// A composed substitution resolves what it binds: applied once, it leaves
// no variable it binds. With `b := a!, c := a!` (a function `(x: a!): a!`
// for `(x: b): c`) composed with `b := String!`, merging b's bindings
// learns `a := String`, which c's binding must see too.
func TestComposeIsIdempotent(t *testing.T) {
	str := simpleType("String")
	a, b, c := TypeVariable('a'), TypeVariable('b'), TypeVariable('c')
	fn := Subs{
		b: NonNullType{Type: a},
		c: NonNullType{Type: a},
	}
	arg := Subs{
		b: NonNullType{Type: str},
	}
	for _, order := range [][2]Subs{{fn, arg}, {arg, fn}} {
		got, err := order[0].Compose(order[1])
		if err != nil {
			t.Fatalf("compose failed: %v", err)
		}
		cType, _ := got.Get(c)
		if want := (NonNullType{Type: str}); !cType.Eq(want) {
			t.Fatalf("c := %s, want %s (all: %v)", cType, want, got)
		}
		for tv, bound := range got {
			for fv := range bound.FreeTypeVar() {
				if _, ok := got[fv]; ok && fv != tv {
					t.Fatalf("%s := %s mentions %s, which is bound too", tv, bound, fv)
				}
			}
		}
	}

	// One substitution's binding may mention a variable the other binds.
	got, err := Subs{c: NonNullType{Type: str}}.Compose(Subs{b: c})
	if err != nil {
		t.Fatalf("compose failed: %v", err)
	}
	if bType, _ := got.Get(b); !bType.Eq(NonNullType{Type: str}) {
		t.Fatalf("b := %s, want String!", bType)
	}

	// A variable within its own binding is no finite type.
	if _, err := (Subs{a: NonNullType{Type: b}}).Compose(Subs{b: NewFnType(a, a)}); err == nil {
		t.Fatalf("expected an occurs-check failure")
	}
	if _, err := (Subs{c: str}).Compose(Subs{a: NewFnType(a, a)}); err == nil {
		t.Fatalf("expected an occurs-check failure for a binding holding its own variable")
	}

	// Variables standing for each other through `!` alone are one
	// non-null type: not an occurs-check failure.
	d := TypeVariable('d')
	if _, err := (Subs{b: c, d: NonNullType{Type: a}}).Compose(Subs{a: NonNullType{Type: b}, c: NonNullType{Type: d}}); err != nil {
		t.Fatalf("compose of a non-null cycle failed: %v", err)
	}

	// A binding is resolved after the bindings it mentions, whatever the
	// map's order: d is a?, a is c!, c is b, and b is String!, so d is a
	// String that may be null.
	for range 50 {
		got, err := Subs{a: NonNullType{Type: c}, b: NonNullType{Type: str}}.Compose(Subs{c: b, d: NullableTypeVariable{TypeVariable: a}})
		if err != nil {
			t.Fatalf("compose failed: %v", err)
		}
		if dType, _ := got.Get(d); !dType.Eq(str) {
			t.Fatalf("d := %s, want String", dType)
		}
	}
}

// Merging a repeated binding may learn bindings whose own merges learn more:
// none of what the first merge learned is lost on the way. x is (a): b and
// ((String!): String!): Int!, so a is (String!): String!, which merged with
// a's (c): c makes c String!, and b is Int!.
func TestComposeKeepsEveryLearnedBinding(t *testing.T) {
	str := NonNullType{Type: simpleType("String")}
	integer := NonNullType{Type: simpleType("Int")}
	a, b, c, x := TypeVariable('a'), TypeVariable('b'), TypeVariable('c'), TypeVariable('x')
	for range 200 {
		got, err := Subs{
			x: NewFnType(a, b),
			a: NewFnType(c, c),
		}.Compose(Subs{
			x: NewFnType(NewFnType(str, str), integer),
		})
		if err != nil {
			t.Fatalf("compose failed: %v", err)
		}
		for tv, want := range map[TypeVariable]Type{b: integer, c: str, a: NewFnType(str, str)} {
			if have, ok := got.Get(tv); !ok || !have.Eq(want) {
				t.Fatalf("%s := %v, want %s (all: %v)", tv, have, want, got)
			}
		}
	}
}

func TestComposeRejectsIncompatibleRepeatedBinding(t *testing.T) {
	left := Subs{
		TypeVariable('a'): NonNullType{Type: simpleType("Int")},
	}
	right := Subs{
		TypeVariable('a'): NonNullType{Type: simpleType("String")},
	}

	if _, err := left.Compose(right); err == nil {
		t.Fatalf("expected incompatible repeated binding to fail")
	}
}
