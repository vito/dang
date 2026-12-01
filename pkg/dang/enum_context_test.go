package dang

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// A bare enum value in a directive argument resolves against the parameter's
// type, and evaluating the argument (as Dagger does for @cache) gives that
// enum's value, without looking the name up.
func TestDirectiveArgumentBareEnumValue(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "main.dang"), []byte(`
enum Policy { DEFAULT PER_SESSION NEVER }
enum Other { NEVER ALWAYS }

directive @cache(policy: Policy, ttl: String) on FIELD_DEFINITION

type Widget {
  @cache(policy: NEVER)
  named: String! { "x" }

  @cache(NEVER, ttl: "1h")
  positional: String! { "y" }
}
`), 0o600))
	ctx := context.Background()

	env, err := RunDir(ctx, dir, false)
	require.NoError(t, err)

	widgetVal, found := requireEvalGet(t, env, "Widget")
	require.True(t, found)
	widget := widgetVal.(*ConstructorFunction)

	for _, field := range []string{"named", "positional"} {
		directives := widget.ObjectType.GetDirectives(field)
		require.Len(t, directives, 1, field)
		val, err := EvalNode(ctx, widget.Closure, directives[0].Args[0].Value)
		require.NoError(t, err, field)
		policy, ok := val.(EnumValue)
		require.True(t, ok, "%s: got %T", field, val)
		require.Equal(t, "NEVER", policy.Val, field)
		require.Equal(t, "Policy", policy.EnumType.(*Type).Named, field)
	}
}
