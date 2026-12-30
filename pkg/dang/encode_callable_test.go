package dang

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

// An embedder may marshal values itself, as to retain an object's state, so
// each callable refuses to be marshalled rather than leave encoding/json to
// follow its fields: a constructor's lead to the scope it was declared in, and
// so back to a list there that holds it. tests/test_encode_functions.dang
// covers the encoders.
func TestCallablesDoNotMarshal(t *testing.T) {
	scope := NewObject(NewType("scope", ObjectKind))
	constructor := &ConstructorFunction{Closure: scope}
	scope.Bind("makers", ListValue{Elements: []Value{constructor}}, PrivateVisibility)

	for _, callable := range []Callable{
		constructor,
		InputObjectConstructor{},
		ScalarConstructor{},
		GraphQLFunction{},
		BuiltinFunction{},
		FunctionValue{Closure: scope},
		BoundMethod{Receiver: scope},
		BoundScalarMethod{},
		BoundBuiltinMethod{},
		relabeledCallable{Callable: constructor},
	} {
		for _, val := range []Value{
			callable,
			ListValue{Elements: []Value{callable}},
			MapValue{Keys: []string{"f"}, Entries: map[string]Value{"f": callable}},
		} {
			_, err := json.Marshal(val)
			require.ErrorContains(t, err, "cannot marshal", "%T in %T", callable, val)
		}
	}

	_, err := json.Marshal(scope)
	require.ErrorContains(t, err, "cannot marshal constructor value")
}

// An embedder's callable encodes no more than Dang's own do.
func TestEncodeEmbedderCallable(t *testing.T) {
	for _, val := range []Value{
		dispatchedCall{},
		ListValue{Elements: []Value{dispatchedCall{}}},
	} {
		_, err := encodeJSON(t.Context(), val, defaultJSONOptions)
		require.EqualError(t, err, "cannot marshal function value")
		_, err = encodeYAML(t.Context(), val, false)
		require.EqualError(t, err, "cannot marshal function value")
	}
}
