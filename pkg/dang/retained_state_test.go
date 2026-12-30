package dang

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// A host retains an object's state by marshalling it, and restores it by binding
// what it kept and evaluating the type's body around that, as the Dagger SDK
// does. A type declared in the body is no part of the state, and is there again
// once restored; every field is, private ones included. (In Go since only a host
// does this.)
func TestRetainedStateLeavesOutNestedTypes(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "machine.dang"), []byte(`
type Machine {
  union State { Off; On { level: Int! } }
  enum Color { RED BLUE }
  scalar Id

  x: Int! = 1
  let state = Off :: State!
  let color = Color.RED

  set(level: Int!): Machine! {
    state = On(level)
    color = Color.BLUE
    x = 5
    self
  }
}
let machine = Machine.set(3)
`), 0o600))
	scope, err := RunDir(ctx, dir, false)
	require.NoError(t, err)
	lookup := func(in ValueScope, name string) Value {
		val, found, err := in.Lookup(ctx, name)
		require.NoError(t, err)
		require.True(t, found, name)
		return val
	}

	machine := lookup(scope, "machine").(*Object)
	kept, err := json.Marshal(machine)
	require.NoError(t, err)
	require.JSONEq(t, `{"x": 5, "state": {"level": 3}, "color": "BLUE"}`, string(kept))

	var fields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(kept, &fields))
	restored := NewObject(machine.Mod)
	for name := range fields {
		// A host makes each value from its JSON and its field's type.
		restored.Bind(name, lookup(machine, name), PrivateVisibility)
	}
	constructor := lookup(scope, "Machine").(*ConstructorFunction)
	body := CreateOverlayValueScope(restored, constructor.Closure)
	body.EnterSelf(restored)
	_, err = EvaluateFormsWithPhases(ctx, constructor.ObjectBodyForms, body)
	require.NoError(t, err)

	again, err := json.Marshal(restored)
	require.NoError(t, err)
	require.Equal(t, string(kept), string(again))
	require.True(t, valuesEqual(machine, restored))
	for _, name := range []string{"State", "On", "Color", "Id"} {
		lookup(restored, name)
	}
}
