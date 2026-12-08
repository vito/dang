package dang

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

const codecContextSchema = `
interface Node {
  id: ID!
}

type Query {
  node(id: ID!): Node
  directory: Directory!
}

type Directory implements Node {
  id: ID!
}
`

// An engine object encodes as its ID, which takes a request for one not run
// yet. The request is made with the encoding call's context, which may carry
// what making it needs, such as the connection to make it on.
func TestEncodeEngineObjectWithCallContext(t *testing.T) {
	type callKey struct{}
	schema, err := SchemaFromSDL(codecContextSchema, "codec.graphqls")
	require.NoError(t, err)

	for source, want := range map[string]string{
		`JSON.encode({{dir: directory}})`: `{"dir":"dir-id"}`,
		`toJSON({{dir: directory}})`:      `{"dir":"dir-id"}`,
		`YAML.encode({{dir: directory}})`: `dir: dir-id`,
		`TOML.encode({{dir: directory}})`: `dir = "dir-id"`,
	} {
		t.Run(source, func(t *testing.T) {
			client := &scriptClient{handle: func(ctx context.Context, q string) (any, error) {
				if ctx.Value(callKey{}) == nil {
					return nil, errors.New("request made without the call's context")
				}
				return map[string]any{"directory": map[string]any{"id": "dir-id"}}, nil
			}}
			ctx := ContextWithImportConfigs(context.WithValue(context.Background(), callKey{}, true), ImportConfig{
				Name:       "Test",
				Schema:     schema,
				Client:     client,
				AutoImport: true,
			})
			m, err := LoadDir(ctx, t.TempDir(), LoadOptions{})
			require.NoError(t, err)
			t.Cleanup(func() { m.Close() })

			val, _, err := m.Eval(ctx, "", source)
			require.NoError(t, err)
			require.Equal(t, want, val.(StringValue).Val)
			require.Len(t, client.sent(), 1)
		})
	}
}
