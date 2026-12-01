package hm

import "testing"

func blockFn(block *FunctionType, optional bool) *FunctionType {
	ft := NewFnType(simpleType("{}"), simpleType("Int"))
	if block != nil {
		ft.SetBlock(block)
		ft.SetBlockOptional(optional)
	}
	return ft
}

// A function with a default block may stand in for one whose callers must
// pass a block, or never pass one, but not the reverse: callers of a type
// with an optional block may leave it out.
func TestOptionalBlockAssignability(t *testing.T) {
	block := NewFnType(simpleType("{}"), simpleType("String"))
	none := blockFn(nil, false)
	required := blockFn(block, false)
	optional := blockFn(block, true)

	for _, c := range []struct {
		name       string
		have, want *FunctionType
		ok         bool
	}{
		{"optional as required", optional, required, true},
		{"optional as optional", optional, optional, true},
		{"optional as none", optional, none, true},
		{"required as optional", required, optional, false},
		{"required as none", required, none, false},
		{"none as optional", none, optional, false},
	} {
		_, err := Assignable(c.have, c.want)
		if (err == nil) != c.ok {
			t.Errorf("%s: Assignable(%s, %s) = %v, want ok=%v", c.name, c.have, c.want, err, c.ok)
		}
	}
}

func TestOptionalBlockSurvivesCopies(t *testing.T) {
	a := TypeVariable('a')
	ft := blockFn(NewFnType(simpleType("{}"), a), true)
	applied := ft.Apply(Subs{a: simpleType("Int")}).(*FunctionType)
	if !applied.BlockOptional() {
		t.Errorf("Apply dropped the optional block: %s", applied)
	}
	normalized, err := ft.Normalize(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !normalized.(*FunctionType).BlockOptional() {
		t.Errorf("Normalize dropped the optional block: %s", normalized)
	}
	if ft.Eq(blockFn(NewFnType(simpleType("{}"), a), false)) {
		t.Errorf("optional and required blocks compare equal")
	}
	if got, want := ft.String(), "(&block: (): a = …): Int"; got != want {
		t.Errorf("String() = %q, want %q", got, want)
	}
}
