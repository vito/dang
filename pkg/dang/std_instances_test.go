package dang

import (
	"context"
	"fmt"
	"io"
	"maps"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"
	"weak"

	"github.com/stretchr/testify/require"
	"github.com/vito/dang/v2/pkg/hm"
	"github.com/vito/dang/v2/pkg/ioctx"
)

// stdApp is a web app whose types instantiate those of the std modules it
// imports. Msg stands for its union's name, to give a build's another.
const stdApp = `import HTML
import Web

type Up { by: Int! }
type Saved { n: Int! }
union Msg = Up | Saved

type Counter implements Component[Msg!] {
  count: Int! = 0

  update(msg: Msg!): Counter! {
    case (msg) {
      u: Up! => {
        count += u.by
        emit now { t => Saved(count) }
      }
      s: Saved! => { count = s.n }
    }
    self
  }

  view: View[Msg!]! {
    div {[button("${count}", onClick: Up(1)), p("hi")]}
  }
}

let app = start(Counter)
`

// stdBuilds loads apps one after another sharing their std modules, as an
// editor and the docs' live demos do.
type stdBuilds struct {
	ctx context.Context
	std *sync.Map
}

func newStdBuilds() *stdBuilds {
	std := &sync.Map{}
	ctx := ioctx.StdoutToContext(context.Background(), io.Discard)
	return &stdBuilds{WithStdModuleCache(ContextWithTarget(ctx, TargetWeb), std), std}
}

// load loads src as an app and runs a step of it, returning its module and
// the text of its view.
func (s *stdBuilds) load(t testing.TB, src string) (*Module, string, error) {
	t.Helper()
	mod, err := LoadDir(s.ctx, ".", LoadOptions{FS: fstest.MapFS{"main.dang": {Data: []byte(src)}}})
	if err != nil {
		return nil, "", err
	}
	val, _, err := mod.Eval(s.ctx, "", "app.dispatch(Up(2)).html")
	require.NoError(t, err)
	return mod, val.String(), nil
}

// held is how many instances of the std modules' generic types anything holds.
func (s *stdBuilds) held() int {
	n := 0
	s.std.Range(func(_, v any) bool {
		for _, named := range v.(*dangModule).exportsType.primary.(*Type).objects {
			if t, ok := named.(*Type); ok && t.origin == nil && t.instances != nil {
				t.instances.mu.Lock()
				for _, insts := range t.instances.byKey {
					for _, p := range insts {
						if p.Value() != nil {
							n++
						}
					}
				}
				t.instances.mu.Unlock()
			}
		}
		return true
	})
	return n
}

// The std modules outlive the programs an editor or a live demo builds with
// them. They must not keep a program's types, which instantiate theirs, nor
// grow with every build.
func TestStdModulesRetainNoPrograms(t *testing.T) {
	for _, tc := range []struct {
		name string
		src  func(i int) string
		// fails is whether each is an edit that doesn't check.
		fails bool
	}{
		{name: "again", src: func(int) string { return stdApp }},
		{name: "types of other names", src: func(i int) string {
			return strings.ReplaceAll(stdApp, "Msg", fmt.Sprintf("Msg%d", i))
		}},
		{name: "failing to check", fails: true, src: func(int) string {
			return stdApp + "let bad: View[Msg!]! = Counter\n"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			builds := newStdBuilds()
			// The first build compiles the std modules, and one stays loaded.
			live, view, err := builds.load(t, stdApp)
			require.NoError(t, err)
			runtime.GC()
			before := builds.held()

			refs := map[string]weak.Pointer[Type]{}
			for i := range 40 {
				mod, _, err := builds.load(t, tc.src(i))
				if tc.fails {
					require.Error(t, err)
					continue
				}
				require.NoError(t, err)
				for name, named := range mod.TypeEnv.(*OverlayTypeScope).primary.(*Type).objects {
					refs[fmt.Sprintf("%s of build %d", name, i)] = weak.Make(named.(*Type))
				}
				mod.Close()
			}
			require.Eventually(t, func() bool {
				runtime.GC()
				maps.DeleteFunc(refs, func(_ string, p weak.Pointer[Type]) bool { return p.Value() == nil })
				return len(refs) == 0 && builds.held() <= before
			}, 5*time.Second, 10*time.Millisecond, "the std modules hold what the programs gone made")

			val, _, err := live.Eval(builds.ctx, "", "app.dispatch(Up(2)).html")
			require.NoError(t, err)
			require.Equal(t, view, val.String())
		})
	}
}

// Data is decoded as the type written for it, whatever is collected while the
// program is compiled: a type only the compiler makes, as the Reply[R1!] that a
// Wrap[R1!] holds, must not leave its descriptor to one made in its place.
func TestJSDecodesUnderGC(t *testing.T) {
	const n = 150
	var src, want strings.Builder
	src.WriteString("type Reply[a] { items: [a]! }\ntype Wrap[a] { reply: Reply[a]! }\n\n")
	for i := range n {
		fmt.Fprintf(&src, "type R%d { f%d: Int! }\n", i, i)
	}
	for i := range n {
		// Selecting its reply would have the program hold the Reply too.
		fmt.Fprintf(&src, "print(JSON.decode(\"{\\\"reply\\\": {\\\"items\\\": [{\\\"f%d\\\": %d}]}}\") :: Wrap[R%d!]!)\n", i, i, i)
		fmt.Fprintf(&want, "Wrap(reply: Reply(items: [R%d(f%d: %d)]))\n", i, i, i)
	}
	path := filepath.Join(writeFiles(t, map[string]string{"main.dang": src.String()}), "main.dang")

	defer debug.SetGCPercent(debug.SetGCPercent(1))
	first, err := CompileJS(context.Background(), path, JSOptions{})
	require.NoError(t, err)
	for range 5 {
		js, err := CompileJS(context.Background(), path, JSOptions{})
		require.NoError(t, err)
		require.True(t, first == js, "a program compiled again differs")
	}
	require.Equal(t, want.String(), runJS(t, path))
}

// An instance is the same type to every use while any holds it, and a table
// doesn't grow with the instances nothing does.
func TestInstancesInternedWhileHeld(t *testing.T) {
	box := NewType("Box", ObjectKind)
	box.typeParams = []hm.TypeVariable{hm.Rigid(hm.Freshen('a'))}
	local := func() *Type { return NewType("Local", ObjectKind) }

	// Two programs' types of one name have instances of their own.
	one, two := local(), local()
	ofOne, ofTwo := box.Instantiate([]hm.Type{one}), box.Instantiate([]hm.Type{two})
	require.NotSame(t, ofOne, ofTwo)
	require.False(t, ofOne.Eq(ofTwo))

	for i := range 5000 {
		arg := local()
		if i%2 == 0 {
			arg.Named = fmt.Sprintf("Local%d", i)
		}
		inst := box.Instantiate([]hm.Type{arg})
		require.Same(t, inst, box.Instantiate([]hm.Type{arg}))
		runtime.KeepAlive(inst)
		if i%50 == 49 {
			runtime.GC()
			require.LessOrEqual(t, box.instances.size, 3*minInstanceSweep)
			require.LessOrEqual(t, len(box.instances.byKey), 3*minInstanceSweep)
		}
	}
	require.Same(t, ofOne, box.Instantiate([]hm.Type{one}))
	require.Same(t, ofTwo, box.Instantiate([]hm.Type{two}))
}

// Programs sharing the std modules may be checked at once, each instantiating
// their types with its own.
func TestInstantiateConcurrently(t *testing.T) {
	box := NewType("Box", ObjectKind)
	box.typeParams = []hm.TypeVariable{hm.Rigid(hm.Freshen('a'))}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			own := NewType("Local", ObjectKind)
			held := box.Instantiate([]hm.Type{own})
			for i := range 500 {
				box.Instantiate([]hm.Type{NewType("Local", ObjectKind)})
				if i%100 == 0 {
					runtime.GC()
				}
				if box.Instantiate([]hm.Type{own}) != held {
					t.Error("an instance held was made again")
					return
				}
			}
		})
	}
	wg.Wait()
}
