package dang

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const asyncProgram = `import JS

type Task {
  label: String!
  run: String! @async { raise "${label} runs nothing" }
  perform: String! @async {
    run rescue {
      e: Error! => "failed: ${e.message}"
    }
  }
  then(&f(s: String!): String!): Task! {
    let mapped: String! @async { f(run) }
    let t = Task(label)
    t.run = &mapped
    t
  }
}

pub task(label: String!, &q: String! @async): Task! {
  let t = Task(label)
  t.run = &q
  t
}

pub ok: Task! {
  task("ok") { "a" }.then { s => s + "b" }
}

pub bad: Task! {
  task("bad") { raise "nope" }.then { s => s + "!" }
}
`

// @async code compiles to async JS functions, which the host awaits: a
// zero-argument member is a method then, and a block passed for an @async
// block parameter an async arrow.
func TestJSAsync(t *testing.T) {
	dir := writeFiles(t, map[string]string{"main.dang": asyncProgram})
	js, err := CompileJS(context.Background(), filepath.Join(dir, "main.dang"), JSOptions{})
	require.NoError(t, err)
	require.Contains(t, js, "async perform()")
	require.Contains(t, js, "async run()")
	require.Contains(t, js, "await self.run()")
	require.Contains(t, js, `async () => "a"`)

	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	bundle := filepath.Join(dir, "main.js")
	require.NoError(t, os.WriteFile(bundle, []byte(js), 0o644))
	out, err := exec.Command(node, "-e", `const D = require(process.argv[1]);
(async () => console.log(await D.ok().perform(), "|", await D.bad().perform()))();`, bundle).CombinedOutput()
	require.NoError(t, err, string(out))
	require.Equal(t, "ab | failed: nope", strings.TrimSpace(string(out)))

	// The interpreter runs it as any other code.
	interp := writeFiles(t, map[string]string{"main.dang": asyncProgram + "print(ok.perform)\nprint(bad.perform)\n"})
	require.NoError(t, RunFile(context.Background(), filepath.Join(interp, "main.dang"), false))
}

// Code that isn't @async can't call @async code under JS, nor can @async
// code escape to where a call wouldn't wait for it.
func TestJSAsyncRefused(t *testing.T) {
	for name, tc := range map[string]struct{ dang, want string }{
		"called synchronously": {
			dang: "pub now: String! {\n  ok.perform\n}\n",
			want: "perform is @async: under the JS backend only @async code calls it",
		},
		"through a local, synchronously": {
			dang: "pub now: String! {\n  let p = &ok.perform\n  p()\n}\n",
			want: "p is @async: under the JS backend only @async code calls it",
		},
		"stored in a plain member": {
			dang: "type Box {\n  f: String! { \"\" }\n}\n\npub boxed: Box! {\n  let b = Box()\n  b.f = &ok.perform\n  b\n}\n",
			want: "perform is @async: under the JS backend it can only be called, or stored in an @async member or a local",
		},
		"collected": {
			dang: "pub held: Int! {\n  [&ok.perform].length\n}\n",
			want: "perform is @async: under the JS backend it can only be called",
		},
		"implementing an interface": {
			dang: "interface Runs {\n  go: String!\n}\n\ntype R implements Runs {\n  go: String! @async { \"x\" }\n}\n\npub r: Runs! {\n  R()\n}\n",
			want: "R.go is @async, so under the JS backend it can't implement Runs's go",
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := writeFiles(t, map[string]string{"main.dang": asyncProgram + "\n" + tc.dang})
			_, err := CompileJS(context.Background(), filepath.Join(dir, "main.dang"), JSOptions{})
			require.ErrorContains(t, err, tc.want)
		})
	}
}

// A block parameter's directives are checked like an argument's.
func TestBlockParamDirectivesChecked(t *testing.T) {
	dir := writeFiles(t, map[string]string{"main.dang": "pub f(&q: Int! @bogus): Int! { q }\n\nprint(f { 1 })\n"})
	err := RunFile(context.Background(), filepath.Join(dir, "main.dang"), false)
	require.ErrorContains(t, err, "directive @bogus not declared")
}
