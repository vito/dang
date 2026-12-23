package dang

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// What the JS backend lacks is refused on the web target where the module
// is checked (tests/web, lacks_js_*.dang). Off the web target the
// interpreter does all of it, as before.
func TestWebTargetLacksJSScripts(t *testing.T) {
	dir := writeFiles(t, mutationFiles("", `import Test

let t = Test
let r = GraphQL.{{run, send}}
print(YAML.encode({{a: 1}}))
print(9223372036854775807)
print(GraphQL.query { serverName }.document)
`))
	require.Equal(t, "a: 1\n9223372036854775807\nquery Query { f0: serverName }", runMain(context.Background(), t, dir))
}
