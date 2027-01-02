package dang

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// A script under a web app's dang.toml is checked for the web target, which
// is the surprise there: its refusals say so, and how to run it as a script
// instead. The same code in a file beside the dang.toml is one of the app's,
// and checked for the web target on request (dang check --target web) it
// is no script by surprise either: both are advised as a module without
// Web is. (tests/web/advice_with_web has a module's files with and
// without Web.)
func TestWebAdviceForAScript(t *testing.T) {
	const code = `import Test

let n = users.{{name}}.length
print(GraphQL.run(GraphQL.query { users.{{name}} }).length)
Mutation.addUser(name: "x").{{name}}
`
	const asScript = "this script is checked for the web target, which ../dang.toml declares, where %s: to run it as a script, give it a directory with a dang.toml of its own, or check it as one with `dang check --target script`"
	script := []string{
		"= hint: " + fmt.Sprintf(asScript, "this is a query, not its data"),
		"GraphQL.run is unavailable on the web target: it sends a query from where the program runs and waits for the response, and " + fmt.Sprintf(asScript, "a host sends the queries"),
		"this mutation is never sent: its value is dropped here; " + fmt.Sprintf(asScript, "a mutation only describes a change"),
	}
	module := []string{
		"= hint: on the web target this is a query, not its data: nothing is sent until a host fetches it, so return the query or pass it on, and compute with its data where it is fetched (a web app imports Web and emits `fetch(...).result { r => ... }`)",
		"GraphQL.run is unavailable on the web target: it sends a query from where the program runs and waits for the response, and here a host sends the queries. Return the query, or pass it on, for the host to send (a web app imports Web and emits `fetch(...).result { r => ... }`)",
		"this mutation is never sent: its value is dropped here; on the web target a mutation only describes a change: return it, or pass it on, for the host to send (a web app imports Web and emits `send(...).result { r => ... }`)",
	}

	files := mutationFiles("web", code)
	files["scripts/seed.dang"] = code
	// A library of the app's, which its dang.toml imports by path, is no
	// script either.
	files["dang.toml"] += "\n[imports.Lib]\npath = \"lib\"\n"
	files["lib/lib.dang"] = code
	dir := writeFiles(t, files)
	seed := filepath.Join(dir, "scripts", "seed.dang")
	verdict := func(err error) string {
		t.Helper()
		require.Error(t, err)
		return ansiCodes.ReplaceAllString(err.Error(), "")
	}

	for name, got := range map[string]string{
		"run":   verdict(RunFile(context.Background(), seed, false)),
		"check": verdict(CheckFile(context.Background(), seed)),
	} {
		for _, want := range script {
			require.Contains(t, got, want, name)
		}
		require.NotContains(t, got, "for the host to", name)
	}

	for name, got := range map[string]string{
		"checked for the web":  verdict(CheckFile(ContextOverridingTarget(context.Background(), TargetWeb), seed)),
		"beside the dang.toml": verdict(RunFile(context.Background(), filepath.Join(dir, "main.dang"), false)),
		"a library's":          verdict(CheckFile(context.Background(), filepath.Join(dir, "lib", "lib.dang"))),
	} {
		for _, want := range module {
			require.Contains(t, got, want, name)
		}
		require.NotContains(t, got, "this script", name)
	}

	// Checked as a script, as advised, it is one.
	require.NoError(t, CheckFile(ContextOverridingTarget(context.Background(), ""), seed))
}
