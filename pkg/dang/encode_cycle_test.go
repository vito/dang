package dang

import (
	"encoding/json"
	"runtime/debug"
	"testing"

	"github.com/stretchr/testify/require"
)

// An embedder marshals values itself, as to retain an object's state, so
// Object.MarshalJSON fails for an object that holds itself too: Go can't
// recover from the stack overflow following it would end in.
// tests/test_encode_cycles.dang covers the encoders.
func TestMarshalObjectHoldingItself(t *testing.T) {
	defer debug.SetMaxStack(debug.SetMaxStack(32 << 20))

	record := func(fields map[string]Value) *Object {
		obj := NewObject(NewType("", ObjectKind))
		for name, val := range fields {
			obj.Bind(name, val, PrivateVisibility)
		}
		return obj
	}
	for name, hold := range map[string]func(self Value) Value{
		"itself": func(self Value) Value { return self },
		"list":   func(self Value) Value { return ListValue{Elements: []Value{self}} },
		"map": func(self Value) Value {
			return MapValue{Keys: []string{"me"}, Entries: map[string]Value{"me": self}}
		},
		"record": func(self Value) Value { return record(map[string]Value{"me": self}) },
	} {
		t.Run(name, func(t *testing.T) {
			obj := NewObject(NewType("Holder", ObjectKind))
			obj.Bind("held", hold(obj), PrivateVisibility)
			for _, val := range []Value{obj, ListValue{Elements: []Value{obj}}, obj.snapshotReceiver()} {
				_, err := json.Marshal(val)
				require.ErrorContains(t, err, "it contains itself")
			}
		})
	}
}

// What an embedder has stored of an object's state must read back: its fields
// sorted, a map's entries in order, each leaf as it marshals itself, and an
// object held twice written twice.
func TestMarshalObject(t *testing.T) {
	leaf := NewObject(NewType("Leaf", ObjectKind))
	leaf.Bind("text", StringValue{Val: "<a>"}, PrivateVisibility)
	obj := NewObject(NewType("Root", ObjectKind))
	obj.Bind("z", IntValue{Val: 1}, PrivateVisibility)
	obj.Bind("none", NullValue{}, PrivateVisibility)
	obj.Bind("empty", ListValue{}, PrivateVisibility)
	obj.Bind("list", ListValue{Elements: []Value{leaf, leaf, FloatValue{Val: 1.5}}}, PrivateVisibility)
	obj.Bind("map", MapValue{
		Keys:    []string{"b", "a"},
		Entries: map[string]Value{"a": leaf, "b": BoolValue{Val: true}},
	}, PrivateVisibility)
	obj.Bind("raw", ScalarValue{Val: `{"y": 1, "x": 2}`, Encoded: true}, PrivateVisibility)

	out, err := json.Marshal(obj)
	require.NoError(t, err)
	leafJSON := `{"text":"\u003ca\u003e"}`
	require.Equal(t, `{"empty":[],"list":[`+leafJSON+`,`+leafJSON+`,1.5],"map":{"b":true,"a":`+leafJSON+`},`+
		`"none":null,"raw":{"y":1,"x":2},"z":1}`, string(out))
}
