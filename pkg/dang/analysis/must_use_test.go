package analysis_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/vito/dang/v2/pkg/dang"
	"github.com/vito/dang/v2/pkg/dang/analysis"
)

// The editor refuses a dropped mutation as the commands do, where it is
// dropped, with no pitfall: the message says what to do.
func TestDiagnosticsOfDroppedValues(t *testing.T) {
	schema, err := dang.SchemaFromSDLFile(filepath.Join("..", "..", "..", "tests", "gqlserver", "schema.graphqls"))
	require.NoError(t, err)
	files := map[string]string{
		"app/main.dang": "import Web\nimport Test\n\npub remove(id: ID!, go: Boolean!): String! {\n  if (go) { Mutation.deleteUser(id: id) }\n  \"done\"\n}\n",
	}
	a, err := analysis.Analyze(context.Background(), mapFS(files), "app", analysis.Options{
		ImportConfigs: []dang.ImportConfig{{Name: "Test", Schema: schema}},
		Target:        dang.TargetWeb,
	})
	require.NoError(t, err)
	diags := a.Diagnostics()
	require.Len(t, diags, 1)
	require.Equal(t, analysis.SeverityError, diags[0].Severity)
	require.Equal(t, "this mutation is never sent: its value is dropped here; on the web target a mutation only describes a change: send it, `emit send(...).attempt(onSuccess: ..., onError: ...)`", diags[0].Message)
	require.Empty(t, diags[0].Pitfall)
	require.Equal(t, analysis.Pos{Line: 5, Column: len("  if (go) { ") + 1}, diags[0].Range.Start)
}
