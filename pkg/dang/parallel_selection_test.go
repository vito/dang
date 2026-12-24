package dang

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/vito/dang/v2/pkg/hm"
)

// barrier releases all arrivals only once n of them are waiting at the same
// time. Used under synctest to prove work runs concurrently: if it ran
// serially the first arrival would block forever and synctest would report a
// deadlock, failing the test.
type barrier struct {
	n      int
	mu     sync.Mutex
	count  int
	gate   chan struct{}
	peaked int // highest simultaneous arrival count observed
}

func newBarrier(n int) *barrier {
	return &barrier{n: n, gate: make(chan struct{})}
}

func (b *barrier) arrive() {
	b.mu.Lock()
	b.count++
	if b.count > b.peaked {
		b.peaked = b.count
	}
	if b.count == b.n {
		close(b.gate)
	}
	b.mu.Unlock()
	<-b.gate
}

func TestEvalParallelRunsConcurrentlyAndOrders(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const n = 8
		bar := newBarrier(n)
		got, err := evalParallel(context.Background(), n, func(ctx context.Context, i int) (int, error) {
			// Every task must be in flight at once for the barrier to release;
			// a serial implementation would deadlock here.
			bar.arrive()
			return i * 10, nil
		})
		require.NoError(t, err)
		require.Equal(t, []int{0, 10, 20, 30, 40, 50, 60, 70}, got)
		require.Equal(t, n, bar.peaked, "all tasks should be running simultaneously")
	})
}

func TestEvalParallelFastPaths(t *testing.T) {
	// n == 0: fn is never called and an empty (non-nil) slice comes back.
	calls := 0
	got, err := evalParallel(context.Background(), 0, func(ctx context.Context, i int) (int, error) {
		calls++
		return 0, nil
	})
	require.NoError(t, err)
	require.Equal(t, []int{}, got)
	require.Equal(t, 0, calls)

	// n == 1: runs inline on the caller's context (no extra cancel wrapper) and
	// returns the single result.
	type markerKey struct{}
	callerCtx := context.WithValue(context.Background(), markerKey{}, "marker")
	var sawCtx context.Context
	got, err = evalParallel(callerCtx, 1, func(ctx context.Context, i int) (int, error) {
		sawCtx = ctx
		return 42, nil
	})
	require.NoError(t, err)
	require.Equal(t, []int{42}, got)
	require.Same(t, callerCtx, sawCtx, "single-item work should run on the caller's context")
}

func TestEvalParallelFailsFastPreferringRealError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sentinel := errors.New("boom")
		const n = 5
		const failAt = 3
		got, err := evalParallel(context.Background(), n, func(ctx context.Context, i int) (int, error) {
			if i == failAt {
				return 0, sentinel
			}
			// Siblings block until the failure cancels them. They return
			// context.Canceled, which must NOT mask the real error even though
			// several of them sit at a lower index than failAt.
			<-ctx.Done()
			return 0, context.Cause(ctx)
		})
		require.Nil(t, got)
		require.ErrorIs(t, err, sentinel)
	})
}

func TestEvalParallelReportsLowestIndexError(t *testing.T) {
	first := errors.New("first")
	second := errors.New("second")
	got, err := evalParallel(context.Background(), 4, func(ctx context.Context, i int) (int, error) {
		switch i {
		case 1:
			return 0, first
		case 3:
			return 0, second
		default:
			return i, nil
		}
	})
	require.Nil(t, got)
	require.ErrorIs(t, err, first)
}

// recoverTaskPanic runs fn, which must panic with a *TaskPanic on this
// goroutine, and returns that.
func recoverTaskPanic(t *testing.T, fn func()) (p *TaskPanic) {
	t.Helper()
	defer func() {
		r := recover()
		var ok bool
		p, ok = r.(*TaskPanic)
		require.True(t, ok, "expected a *TaskPanic, got %T: %v", r, r)
	}()
	fn()
	return nil
}

// panicInTask is a frame to look for in a panic's stack.
//
//go:noinline
func panicInTask(v any) { panic(v) }

// A panic in one task is the caller's to recover, not the end of the process:
// its siblings are cancelled and have finished by then, and it carries the
// value and stack it was raised with.
func TestEvalParallelPanicIsRecoverable(t *testing.T) {
	for panicAt := range 2 {
		t.Run(fmt.Sprintf("task %d", panicAt), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				boom := errors.New("boom")
				// Not atomic: -race checks that the sibling is awaited.
				var siblingCause error
				p := recoverTaskPanic(t, func() {
					_, _ = evalParallel(context.Background(), 2, func(ctx context.Context, i int) (int, error) {
						if i == panicAt {
							panicInTask(boom)
						}
						<-ctx.Done()
						time.Sleep(time.Second)
						siblingCause = context.Cause(ctx)
						return i, nil
					})
				})
				require.Equal(t, errSiblingFailed, siblingCause, "the sibling should be cancelled and awaited")
				require.Equal(t, boom, p.Value)
				require.ErrorIs(t, p, boom)
				require.Contains(t, string(p.Stack), "panicInTask")
				require.ErrorContains(t, p, "panicInTask", "an unrecovered panic should print the original stack")
			})
		})
	}
}

// Of several panics the lowest-index one is raised again, over any error. One
// from a nested evalParallel keeps its value and stack.
func TestEvalParallelPanicPrecedence(t *testing.T) {
	bar := newBarrier(4)
	p := recoverTaskPanic(t, func() {
		_, _ = evalParallel(context.Background(), 4, func(ctx context.Context, i int) (int, error) {
			bar.arrive()
			switch i {
			case 0:
				return 0, errors.New("an error")
			case 2:
				return evalOne(evalParallel(ctx, 2, func(_ context.Context, j int) (int, error) {
					if j == 1 {
						panicInTask("nested")
					}
					return j, nil
				}))
			case 3:
				panic("last")
			default:
				return i, nil
			}
		})
	})
	require.Equal(t, "nested", p.Value)
	require.Contains(t, string(p.Stack), "panicInTask")
}

func evalOne(vs []int, err error) (int, error) {
	if err != nil {
		return 0, err
	}
	return vs[0], nil
}

// A panic among `{{ }}` fields stays a panic: no rescue catches it, in the
// field, around the `{{ }}`, or in a field waiting for the one that panics
// (which must be released, or the panic would never be raised again).
func TestFieldPanicIsNotRescued(t *testing.T) {
	for name, src := range map[string]string{
		"in the field":         `{{ a: (Gate.f0 rescue "rescued"), b: 1 }}`,
		"around the selection": `{{ a: Gate.f0, b: 1 }} rescue null`,
		"in a dependent field": `{{ a: Gate.f0, b: (a rescue "rescued"), c: (a rescue "rescued") }}`,
		"nested":               `{{ a: {{ x: Gate.f0, y: 1 }} rescue null, b: 1 }}`,
	} {
		t.Run(name, func(t *testing.T) {
			typeScope, valueScope := barrierModuleScopes(t, "Gate", 1, func() {
				// Let dependent fields start waiting.
				time.Sleep(10 * time.Millisecond)
				panicInTask("boom")
			})
			p := recoverTaskPanic(t, func() { runProgram(t, typeScope, valueScope, src) })
			require.Equal(t, "boom", p.Value)
			require.Contains(t, string(p.Stack), "panicInTask")
		})
	}
}

// TestMultiFieldSelectionEvaluatesFieldsConcurrently proves the non-GraphQL
// multi-field selection path (`recv.{{ a, b, ... }}`) fans its fields out
// concurrently, end to end through parse → infer → eval. Each selected field
// calls a builtin that blocks on a shared barrier sized to the field count, so
// the selection only completes if every field is evaluated at the same time.
func TestMultiFieldSelectionEvaluatesFieldsConcurrently(t *testing.T) {
	const n = 4
	var active *barrier
	typeScope, valueScope := barrierModuleScopes(t, "ParObj", n, func() { active.arrive() })

	synctest.Test(t, func(t *testing.T) {
		active = newBarrier(n)
		result := runProgram(t, typeScope, valueScope, "ParObj.{{ f0, f1, f2, f3 }}")
		obj, ok := result.(*Object)
		require.True(t, ok, "expected an object, got %T", result)
		for i := range n {
			val, found, err := obj.Lookup(context.Background(), fmt.Sprintf("f%d", i))
			require.NoError(t, err)
			require.True(t, found)
			require.Equal(t, StringValue{Val: fmt.Sprintf("v%d", i)}, val)
		}
		require.Equal(t, n, active.peaked, "all selected fields should evaluate simultaneously")
	})
}

// TestListSelectionEvaluatesElementsConcurrently proves selection over a list
// (`list.{{ field }}`) fans out across the list elements concurrently. The list
// holds n module values whose selected field blocks on a barrier sized to the
// element count, so the selection only completes if every element is evaluated
// at the same time.
func TestListSelectionEvaluatesElementsConcurrently(t *testing.T) {
	const n = 4
	var active *barrier
	typeScope, valueScope := barrierModuleScopes(t, "ParList", n, func() { active.arrive() })

	synctest.Test(t, func(t *testing.T) {
		active = newBarrier(n)
		result := runProgram(t, typeScope, valueScope, "[ParList, ParList, ParList, ParList].{{ f0 }}")
		list, ok := result.(ListValue)
		require.True(t, ok, "expected a list, got %T", result)
		require.Len(t, list.Elements, n)
		for _, elem := range list.Elements {
			obj, ok := elem.(*Object)
			require.True(t, ok, "expected an object element, got %T", elem)
			val, found, err := obj.Lookup(context.Background(), "f0")
			require.NoError(t, err)
			require.True(t, found)
			require.Equal(t, StringValue{Val: "v0"}, val)
		}
		require.Equal(t, n, active.peaked, "all list elements should evaluate simultaneously")
	})
}

// barrierModuleScopes registers a host module named modName with n zero-arg
// static methods f0..f{n-1}; each runs hit() (to synchronize on a barrier) and
// returns "v{i}". It returns type and value scopes in which the module
// resolves. The builtin registry is saved and restored around the test, and the
// method type schemes are installed by hand because the Prelude — where init()
// would normally register them — is frozen at process start.
func barrierModuleScopes(t *testing.T, modName string, n int, hit func()) (TypeScope, ValueScope) {
	t.Helper()
	// The prelude must load against the real registry before it is swapped
	// out, or it infers against an empty one (when this test runs first).
	loadPrelude()
	// Register into a throwaway registry so these test-only builtins never leak
	// into the shared one (Register mutates the registry in place, so swapping
	// the pointer is the only way to isolate it).
	saved := builtins
	builtins = newBuiltinRegistry()
	t.Cleanup(func() { builtins = saved })

	host := NewType(modName, ObjectKind)
	for i := range n {
		name := fmt.Sprintf("f%d", i)
		val := fmt.Sprintf("v%d", i)
		StaticMethod(host, name).
			Returns(NonNull(StringType)).
			Impl(func(ctx context.Context, _ Args) (Value, error) {
				hit()
				return StringValue{Val: val}, nil
			})
		// Mirror registerBuiltinTypes for this late registration.
		host.Add(name, hm.NewScheme(nil, hm.NewFnType(NewRecordType(""), NonNull(StringType))))
		host.SetVisibility(name, PublicVisibility)
	}

	typeScope := NewPreludeTypeScope("")
	typeScope.primary.AddObject(modName, host)
	typeScope.primary.Add(modName, hm.NewScheme(nil, hm.NonNullType{Type: host}))

	// NewValueScope picks the host module's static methods up from the registry
	// (which, unlike the Prelude, reflects the late registration above).
	return typeScope, NewValueScope(typeScope)
}

// runProgram parses, type-checks, and evaluates src against the given scopes and
// returns the value of the final form.
func runProgram(t *testing.T, typeScope TypeScope, valueScope ValueScope, src string) Value {
	t.Helper()
	parsed, err := ParseWithRecovery("barrier", []byte(src))
	require.NoError(t, err)
	file, ok := parsed.(*FileBlock)
	require.True(t, ok, "unexpected parse result %T", parsed)

	fresh := hm.NewSimpleFresher()
	_, err = InferFormsWithPhases(context.Background(), file.Forms, typeScope, fresh)
	require.NoError(t, err)

	var result Value
	for _, node := range file.Forms {
		result, err = EvalNode(context.Background(), valueScope, node)
		require.NoError(t, err)
	}
	return result
}
