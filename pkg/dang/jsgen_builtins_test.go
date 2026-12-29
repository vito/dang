package dang

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Every builtin has a body in the JS runtime, or is refused by name when a
// program is compiled: one added to the interpreter alone would only be missed
// by the program calling it, as it runs.
func TestJSRuntimeHasEveryBuiltin(t *testing.T) {
	var helpers []string
	add := func(helper string) { helpers = append(helpers, helper) }
	ForEachFunction(func(def BuiltinDef) {
		switch def.Name {
		case "assert", "fromYAML":
			// Compiled in place, and refused.
			return
		}
		add("$fn." + def.Name)
	})
	for _, receiver := range MethodReceivers() {
		ForEachMethod(receiver, func(def BuiltinDef) { add(builtinHelper(&def)) })
	}
	for _, mod := range StaticModules() {
		if jsUnsupportedStatic(mod) != "" || mod == GraphQLModule {
			// Refused, or compiled in place: see TestJSGraphQL.
			continue
		}
		ForEachStaticMethod(mod, func(def BuiltinDef) {
			add("$B[" + jsQuote(mod.Named) + "]." + def.Name)
		})
	}
	require.Contains(t, helpers, "$L.map")
	require.Contains(t, helpers, "$M.map")

	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	script := jsRuntime + "\nconst missing = [];\n"
	for _, helper := range helpers {
		quoted := jsQuote(helper)
		script += "try { if (typeof " + helper + " !== \"function\") missing.push(" + quoted + "); } catch (e) { missing.push(" + quoted + "); }\n"
	}
	script += "console.log(missing.join(\"\\n\"));\n"
	file := filepath.Join(t.TempDir(), "builtins.js")
	require.NoError(t, os.WriteFile(file, []byte(script), 0o644))
	out, err := exec.Command(node, file).CombinedOutput()
	require.NoError(t, err, string(out))
	require.Empty(t, strings.TrimSpace(string(out)), "builtins the JS runtime lacks")
}
