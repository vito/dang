package dang

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/vito/dang/v2/pkg/hm"
)

// dispatchedCall stands in for a method an embedder runs elsewhere.
type dispatchedCall struct{ method FunctionValue }

func (d dispatchedCall) Type() hm.Type            { return d.method.Type() }
func (d dispatchedCall) String() string           { return "dispatched" }
func (d dispatchedCall) ParameterNames() []string { return d.method.ParameterNames() }
func (d dispatchedCall) IsAutoCallable() bool     { return d.method.IsAutoCallable() }
func (d dispatchedCall) Call(_ context.Context, _ ValueScope, args map[string]Value) (Value, error) {
	if who, ok := args["who"]; ok {
		return StringValue{Val: "elsewhere " + who.(StringValue).Val}, nil
	}
	return StringValue{Val: "elsewhere"}, nil
}

const methodDispatchSource = `type Greeter {
  pub name: String! = "here"
  pub plain: String! { name }
  pub greet(who: String!): String! { name + " " + who }

  pub throughSelf: [String!]! {
    let picked = self.{{plain}}
    [self.plain, self.greet("self"), plain, greet("bare"), picked.plain]
  }
}

type Mute {
  pub name: String! = "mute"
}

union Speaker = Greeter | Mute

type Caller {
  pub other: Greeter! = Greeter()

  pub throughFragment: [String!]! {
    let speaker: Speaker! = other
    case (speaker.{{... on Greeter {{plain, greeting: greet("fragment"), name}}, ... on Mute {{name}}}}) {
      g: Greeter! => [g.plain, g.greeting, g.name]
      m: Mute! => [m.name]
    }
  }

  pub fromOutside: [String!]! {
    let picked = other.{{plain, greeting: greet("selected")}}
    let ref = &other.greet
    [other.plain, other.greet("call"), ref("reference"), picked.plain, picked.greeting, other.name]
  }
}
`

func TestMethodDispatch(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "main.dang"), []byte(methodDispatchSource), 0o600))
	ctx := context.Background()
	m, err := LoadDir(ctx, dir, LoadOptions{})
	require.NoError(t, err)
	t.Cleanup(func() { m.Close() })

	var mu sync.Mutex
	var asked []string
	dispatching := ContextWithMethodDispatch(ctx, func(receiver *Object, name string, method FunctionValue) (Callable, bool) {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, name)
		if name == "throughSelf" {
			return nil, false
		}
		return dispatchedCall{method}, true
	})

	strings := func(val Value) []string {
		var out []string
		for _, elem := range val.(ListValue).Elements {
			out = append(out, elem.(StringValue).Val)
		}
		return out
	}

	val, _, err := m.Eval(dispatching, "", `Greeter().throughSelf`)
	require.NoError(t, err)
	require.Equal(t, []string{"here", "here self", "here", "here bare", "here"}, strings(val))
	// The call of throughSelf itself is the only selection not through self.
	require.Equal(t, []string{"throughSelf"}, asked)
}

func TestMethodDispatchFromOutside(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "main.dang"), []byte(methodDispatchSource), 0o600))
	ctx := context.Background()
	m, err := LoadDir(ctx, dir, LoadOptions{})
	require.NoError(t, err)
	t.Cleanup(func() { m.Close() })

	dispatching := ContextWithMethodDispatch(ctx, func(receiver *Object, name string, method FunctionValue) (Callable, bool) {
		if receiver.Mod.Name() != "Greeter" {
			return nil, false
		}
		return dispatchedCall{method}, true
	})

	for name, ctx := range map[string]context.Context{"dispatched": dispatching, "no dispatch": ctx} {
		t.Run(name, func(t *testing.T) {
			eval := func(source string) []string {
				val, _, err := m.Eval(ctx, "", source)
				require.NoError(t, err)
				var got []string
				for _, elem := range val.(ListValue).Elements {
					got = append(got, elem.(StringValue).Val)
				}
				return got
			}
			got, fragment := eval(`Caller().fromOutside`), eval(`Caller().throughFragment`)
			if name == "dispatched" {
				// A field is read here, whoever's object it is.
				require.Equal(t, []string{"elsewhere", "elsewhere call", "elsewhere reference", "elsewhere", "elsewhere selected", "here"}, got)
				require.Equal(t, []string{"elsewhere", "elsewhere fragment", "here"}, fragment)
			} else {
				require.Equal(t, []string{"here", "here call", "here reference", "here", "here selected", "here"}, got)
				require.Equal(t, []string{"here", "here fragment", "here"}, fragment)
			}
		})
	}
}

// A fragment's fields run together, like any other selection's: one that fails
// cancels the rest.
func TestMethodDispatchFragmentFailsFast(t *testing.T) {
	const source = `type Worker {
  pub slow: String! { "slow" }
  pub fail: String! { "fail" }
}

type Idle {
  pub name: String! = "idle"
}

union Either = Worker | Idle

let either: Either! = Worker()

pub both: String! {
  case (either.{{... on Worker {{slow, fail}}, ... on Idle {{name}}}}) {
    w: Worker! => w.slow + w.fail
    i: Idle! => i.name
  }
}
`
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "main.dang"), []byte(source), 0o600))
	ctx := context.Background()
	m, err := LoadDir(ctx, dir, LoadOptions{})
	require.NoError(t, err)
	t.Cleanup(func() { m.Close() })

	canceled := make(chan bool, 1)
	failure := errors.New("failed at once")
	dispatching := ContextWithMethodDispatch(ctx, func(_ *Object, name string, method FunctionValue) (Callable, bool) {
		return elsewhere{dispatchedCall{method}, func(ctx context.Context) (Value, error) {
			if name == "fail" {
				return nil, failure
			}
			select {
			case <-ctx.Done():
				canceled <- true
				return nil, ctx.Err()
			case <-time.After(5 * time.Second):
				canceled <- false
				return StringValue{Val: "never canceled"}, nil
			}
		}}, true
	})

	_, _, err = m.Eval(dispatching, "", `both`)
	require.ErrorContains(t, err, failure.Error())
	require.True(t, <-canceled, "the waiting field is canceled by the failing one")
}

// elsewhere is a dispatched method that runs call.
type elsewhere struct {
	dispatchedCall
	call func(context.Context) (Value, error)
}

func (e elsewhere) Call(ctx context.Context, _ ValueScope, _ map[string]Value) (Value, error) {
	return e.call(ctx)
}
