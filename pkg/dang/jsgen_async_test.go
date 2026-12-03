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

const asyncProgram = `type Task {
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

// Code that isn't @async can't call @async code under JS.
func TestJSAsyncCalledSynchronously(t *testing.T) {
	dir := writeFiles(t, map[string]string{"main.dang": asyncProgram + "\npub now: String! {\n  ok.perform\n}\n"})
	_, err := CompileJS(context.Background(), filepath.Join(dir, "main.dang"), JSOptions{})
	require.ErrorContains(t, err, "perform is @async: under the JS backend only @async code calls it")
}
