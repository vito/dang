package dang

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/vito/dang/v2/pkg/introspection"
)

func TestSchemaFromSDL(t *testing.T) {
	sdl := `
enum Status {
  ACTIVE
  INACTIVE
}

scalar Timestamp

interface Node {
  id: String!
}

type Query {
  hello(name: String!): String!
  users: [User!]!
  status: Status!
  expectedUser(id: ID! @expectedType(name: "User")): ID! @expectedType(name: "User")
}

type User implements Node {
  id: String!
  name: String!
  age: Int
}

input CreateUserInput {
  name: String!
  email: String!
}

directive @custom(message: String) on FIELD_DEFINITION
directive @expectedType(name: String!) on ARGUMENT_DEFINITION | FIELD_DEFINITION
`

	schema, err := SchemaFromSDL(sdl, "test.graphqls")
	require.NoError(t, err)
	require.NotNil(t, schema)

	// Query type is set
	require.Equal(t, "Query", schema.QueryType.Name)

	// Types are converted
	queryType := schema.Types.Get("Query")
	require.NotNil(t, queryType)
	require.Equal(t, introspection.TypeKindObject, queryType.Kind)
	require.GreaterOrEqual(t, len(queryType.Fields), 3)

	// hello field has args
	var helloField *introspection.Field
	for _, f := range queryType.Fields {
		if f.Name == "hello" {
			helloField = f
			break
		}
	}
	require.NotNil(t, helloField)
	require.Len(t, helloField.Args, 1)
	require.Equal(t, "name", helloField.Args[0].Name)
	// arg type should be String! (NON_NULL -> String)
	require.Equal(t, introspection.TypeKindNonNull, helloField.Args[0].TypeRef.Kind)
	require.Equal(t, "String", helloField.Args[0].TypeRef.OfType.Name)

	var expectedUserField *introspection.Field
	for _, f := range queryType.Fields {
		if f.Name == "expectedUser" {
			expectedUserField = f
			break
		}
	}
	require.NotNil(t, expectedUserField)
	require.Equal(t, "User", expectedUserField.Directives.ExpectedType())
	require.Len(t, expectedUserField.Args, 1)
	require.Equal(t, "User", expectedUserField.Args[0].Directives.ExpectedType())

	// Enum type
	statusType := schema.Types.Get("Status")
	require.NotNil(t, statusType)
	require.Equal(t, introspection.TypeKindEnum, statusType.Kind)
	require.Len(t, statusType.EnumValues, 2)

	// Scalar type
	tsType := schema.Types.Get("Timestamp")
	require.NotNil(t, tsType)
	require.Equal(t, introspection.TypeKindScalar, tsType.Kind)

	// Interface type
	nodeType := schema.Types.Get("Node")
	require.NotNil(t, nodeType)
	require.Equal(t, introspection.TypeKindInterface, nodeType.Kind)

	// Object implementing interface
	userType := schema.Types.Get("User")
	require.NotNil(t, userType)
	require.Equal(t, introspection.TypeKindObject, userType.Kind)
	require.Len(t, userType.Interfaces, 1)
	require.Equal(t, "Node", userType.Interfaces[0].Name)

	// Input type
	inputType := schema.Types.Get("CreateUserInput")
	require.NotNil(t, inputType)
	require.Equal(t, introspection.TypeKindInputObject, inputType.Kind)
	require.Len(t, inputType.InputFields, 2)

	// Custom directive
	require.NotEmpty(t, schema.Directives)
	var customDir *introspection.DirectiveDef
	for _, d := range schema.Directives {
		if d.Name == "custom" {
			customDir = d
			break
		}
	}
	require.NotNil(t, customDir)
	require.Equal(t, []string{"FIELD_DEFINITION"}, customDir.Locations)
}

// An interface implementing another interface must keep that edge through
// the SDL path, as live introspection does; otherwise a list mixing two
// implementers infers the wrong common supertype.
func TestSchemaFromSDLInterfaceImplementsInterface(t *testing.T) {
	sdl := `
interface Node { id: ID! }
interface Syncer implements Node { id: ID! sync: ID! }
type Timer implements Node & Syncer { id: ID! sync: ID! }
type Query { timer: Timer! }
`
	schema, err := SchemaFromSDL(sdl, "test.graphqls")
	require.NoError(t, err)

	syncer := schema.Types.Get("Syncer")
	require.NotNil(t, syncer)
	require.Len(t, syncer.Interfaces, 1)
	require.Equal(t, "Node", syncer.Interfaces[0].Name)
}

func TestSchemaFromSDLFile(t *testing.T) {
	// Test loading the actual test server schema
	schema, err := SchemaFromSDLFile("../../tests/gqlserver/schema.graphqls")
	require.NoError(t, err)
	require.NotNil(t, schema)
	require.Equal(t, "Query", schema.QueryType.Name)

	// Verify some known types from the test schema
	require.NotNil(t, schema.Types.Get("User"))
	require.NotNil(t, schema.Types.Get("Post"))
	require.NotNil(t, schema.Types.Get("Status"))
	require.NotNil(t, schema.Types.Get("ServerInfo"))
}

func TestProjectConfigImports(t *testing.T) {
	// Test that dang.json schema-only imports work for type checking.
	// This simulates what the LSP does: type-check using only the SDL schema.
	ctx := context.Background()

	configPath := "../../tests/dang.toml"
	config, err := LoadProjectConfig(configPath)
	require.NoError(t, err)

	configDir := filepath.Dir(configPath)
	resolved, err := ResolveImportConfigs(ctx, config, configDir)
	require.NoError(t, err)
	require.Len(t, resolved, 23)

	// Verify we got schemas for both GraphQL imports, and a module dir for each
	// native Dang import (Lib/Util/Calc/Enums), which carries no schema/client.
	var testConfig, otherConfig, libConfig ImportConfig
	for _, c := range resolved {
		switch c.Name {
		case "Test":
			testConfig = c
		case "Other":
			otherConfig = c
		case "Lib":
			libConfig = c
		}
	}
	require.NotNil(t, testConfig.Schema, "Test import should have a schema")
	require.NotNil(t, otherConfig.Schema, "Other import should have a schema")
	require.Nil(t, libConfig.Schema, "native Dang import should have no schema")
	require.Nil(t, libConfig.Client, "native Dang import should have no client")
	require.NotEmpty(t, libConfig.DangModuleDir, "native Dang import should resolve a module dir")

	// Verify the schema has expected types
	require.NotNil(t, testConfig.Schema.Types.Get("User"))
	require.NotNil(t, testConfig.Schema.Types.Get("Query"))

	// Client is a lazy service process (service is configured in dang.toml)
	require.NotNil(t, testConfig.Client, "import with service should have a lazy client")

	// Verify type inference works with schema-only imports
	ctx = ContextWithImportConfigs(ctx, resolved...)
	source := []byte(`import Test
let x = hello(name: "world")
`)
	parsed, err := Parse("test", source)
	require.NoError(t, err)

	typeScope := NewPreludeTypeScope("")
	_, err = Infer(ctx, typeScope, parsed.(*FileBlock), true)
	require.NoError(t, err)
}

func TestLoadProjectConfig(t *testing.T) {
	// Test loading the test dang.toml
	config, err := LoadProjectConfig("../../tests/dang.toml")
	require.NoError(t, err)
	require.NotNil(t, config)
	require.Len(t, config.Imports, 23)
	require.NotNil(t, config.Imports["Test"])
	require.Equal(t, "./gqlserver/schema.graphqls", config.Imports["Test"].Schema)
	require.NotNil(t, config.Imports["Other"])
	require.NotNil(t, config.Imports["Lib"])
	require.Equal(t, "./importlib", config.Imports["Lib"].Path)
	// Native Dang modules backing the module identity tests.
	require.NotNil(t, config.Imports["Util"])
	require.Equal(t, "./importutil", config.Imports["Util"].Path)
	require.NotNil(t, config.Imports["Calc"])
	require.Equal(t, "./importcalc", config.Imports["Calc"].Path)
	// A native Dang module whose enums share value names.
	require.NotNil(t, config.Imports["Enums"])
	require.Equal(t, "./importenums", config.Imports["Enums"].Path)
	require.NotNil(t, config.Imports["Clash"])
	require.Equal(t, "./importclash", config.Imports["Clash"].Path)
	require.NotNil(t, config.Imports["Konst"])
	require.Equal(t, "./importkonst", config.Imports["Konst"].Path)
	// Modules sharing enum value names, and aliases for either import order.
	require.Equal(t, "./importkinds", config.Imports["Kinds"].Path)
	require.Equal(t, "./importlevels", config.Imports["Levels"].Path)
	require.Equal(t, "./importkinds", config.Imports["ZKinds"].Path)
	require.Equal(t, "./importclash", config.Imports["ZClash"].Path)
	// Generic types across modules, a diamond of modules importing View, and
	// modules with same-named types or their own import of this schema.
	require.Equal(t, "./importview", config.Imports["View"].Path)
	require.Equal(t, "./importwidgets", config.Imports["Widgets"].Path)
	require.Equal(t, "./importforms", config.Imports["Forms"].Path)
	require.Equal(t, "./importgadgets", config.Imports["Gadgets"].Path)
	require.Equal(t, "./importusers", config.Imports["Users"].Path)
	// Modules declaring the same name, for per-file imports.
	require.Equal(t, "./importone", config.Imports["One"].Path)
	require.Equal(t, "./importtwo", config.Imports["Two"].Path)
	// A directory test also imported at the top level and inside type bodies.
	require.Equal(t, "./test_forward_nested_lib", config.Imports["ForwardNested"].Path)
	// Modules each declaring a type Note, which emits tell apart.
	require.Equal(t, "./importnotesa", config.Imports["NotesA"].Path)
	require.Equal(t, "./importnotesb", config.Imports["NotesB"].Path)
}

func TestDaggerImportSource(t *testing.T) {
	t.Run("parses dagger = true", func(t *testing.T) {
		dir := t.TempDir()
		configPath := filepath.Join(dir, "dang.toml")
		require.NoError(t, os.WriteFile(configPath, []byte(`
[imports.Dagger]
dagger = true
`), 0644))

		config, err := LoadProjectConfig(configPath)
		require.NoError(t, err)
		require.NotNil(t, config.Imports["Dagger"])
		assert.True(t, config.Imports["Dagger"].Dagger.Enabled)
		assert.True(t, config.Imports["Dagger"].Dagger.Version.IsZero())
		assert.Empty(t, config.Imports["Dagger"].Service)
	})

	t.Run("dagger with custom service", func(t *testing.T) {
		dir := t.TempDir()
		configPath := filepath.Join(dir, "dang.toml")
		require.NoError(t, os.WriteFile(configPath, []byte(`
[imports.DaggerDev]
dagger = true
service = ["~/src/dagger/bin/dagger", "session"]
`), 0644))

		config, err := LoadProjectConfig(configPath)
		require.NoError(t, err)
		require.NotNil(t, config.Imports["DaggerDev"])
		assert.True(t, config.Imports["DaggerDev"].Dagger.Enabled)
		assert.Equal(t, []string{"~/src/dagger/bin/dagger", "session"}, config.Imports["DaggerDev"].Service)
	})

	t.Run("resolve sets Dagger flag on ImportConfig", func(t *testing.T) {
		dir := t.TempDir()
		configPath := filepath.Join(dir, "dang.toml")
		require.NoError(t, os.WriteFile(configPath, []byte(`
[imports.Dagger]
dagger = true
`), 0644))

		config, err := LoadProjectConfig(configPath)
		require.NoError(t, err)

		ctx := context.Background()
		resolved, err := ResolveImportConfigs(ctx, config, dir)
		require.NoError(t, err)
		require.Len(t, resolved, 1)
		assert.Equal(t, "Dagger", resolved[0].Name)
		assert.True(t, resolved[0].Dagger)
		assert.NotNil(t, resolved[0].Client, "dagger import should have a lazy client")
	})

	t.Run("multiple dagger imports", func(t *testing.T) {
		dir := t.TempDir()
		configPath := filepath.Join(dir, "dang.toml")
		require.NoError(t, os.WriteFile(configPath, []byte(`
[imports.Dagger]
dagger = true

[imports.DaggerDev]
dagger = true
service = ["/usr/local/bin/dagger-dev", "session"]
`), 0644))

		config, err := LoadProjectConfig(configPath)
		require.NoError(t, err)

		ctx := context.Background()
		resolved, err := ResolveImportConfigs(ctx, config, dir)
		require.NoError(t, err)
		require.Len(t, resolved, 2)

		// Both should be marked as dagger imports
		for _, ic := range resolved {
			assert.True(t, ic.Dagger, "import %q should be dagger", ic.Name)
			assert.NotNil(t, ic.Client)
		}
	})

	t.Run("a dang.toml does not auto-detect a Dagger module", func(t *testing.T) {
		// A script in a Dagger module runs without Dagger when no dang.toml
		// governs it, so one written just to declare the Dang version (as
		// `dang init` does) must not start a Dagger session either.
		root := t.TempDir()
		require.NoError(t, os.Mkdir(filepath.Join(root, ".git"), 0755))
		require.NoError(t, os.WriteFile(filepath.Join(root, "dagger.json"), []byte("{}"), 0644))
		scripts := filepath.Join(root, "scripts")
		require.NoError(t, os.Mkdir(scripts, 0755))

		ctx := context.Background()
		before, err := ensureProjectImports(ctx, scripts)
		require.NoError(t, err)
		assert.Empty(t, importConfigsFromContext(before))

		require.NoError(t, os.WriteFile(filepath.Join(scripts, "dang.toml"), []byte("dang = \"2.1\"\n"), 0644))
		after, err := ensureProjectImports(ctx, scripts)
		require.NoError(t, err)
		assert.Empty(t, importConfigsFromContext(after))
	})
}

func TestExpandEnvVars(t *testing.T) {
	t.Run("no variables", func(t *testing.T) {
		result, err := expandEnvVars("hello world")
		require.NoError(t, err)
		assert.Equal(t, "hello world", result)
	})

	t.Run("empty string", func(t *testing.T) {
		result, err := expandEnvVars("")
		require.NoError(t, err)
		assert.Equal(t, "", result)
	})

	t.Run("defined variable", func(t *testing.T) {
		t.Setenv("DANG_TEST_VAR", "expanded")
		result, err := expandEnvVars("Bearer ${DANG_TEST_VAR}")
		require.NoError(t, err)
		assert.Equal(t, "Bearer expanded", result)
	})

	t.Run("multiple defined variables", func(t *testing.T) {
		t.Setenv("DANG_TEST_A", "foo")
		t.Setenv("DANG_TEST_B", "bar")
		result, err := expandEnvVars("${DANG_TEST_A}/${DANG_TEST_B}")
		require.NoError(t, err)
		assert.Equal(t, "foo/bar", result)
	})

	t.Run("default", func(t *testing.T) {
		_ = os.Unsetenv("DANG_TEST_UNDEFINED")
		t.Setenv("DANG_TEST_EMPTY", "")
		t.Setenv("DANG_TEST_VAR", "http://localhost:8080/graphql")
		result, err := expandEnvVars("${DANG_TEST_UNDEFINED:-https://api.github.com/graphql}")
		require.NoError(t, err)
		assert.Equal(t, "https://api.github.com/graphql", result)
		// Empty counts as unset, as in a shell.
		result, err = expandEnvVars("${DANG_TEST_EMPTY:-fallback}")
		require.NoError(t, err)
		assert.Equal(t, "fallback", result)
		result, err = expandEnvVars("${DANG_TEST_VAR:-https://api.github.com/graphql}")
		require.NoError(t, err)
		assert.Equal(t, "http://localhost:8080/graphql", result)
		result, err = expandEnvVars("Bearer ${DANG_TEST_UNDEFINED:-}")
		require.NoError(t, err)
		assert.Equal(t, "Bearer ", result)
	})

	t.Run("undefined variable", func(t *testing.T) {
		_ = os.Unsetenv("DANG_TEST_UNDEFINED")
		_, err := expandEnvVars("Bearer ${DANG_TEST_UNDEFINED}")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "${DANG_TEST_UNDEFINED}")
		assert.Contains(t, err.Error(), "not set")

		// Should be an expandError with the pattern for source highlighting
		var expErr *expandError
		require.ErrorAs(t, err, &expErr)
		assert.Equal(t, "${DANG_TEST_UNDEFINED}", expErr.pattern)
	})

	t.Run("command substitution", func(t *testing.T) {
		_, err := expandEnvVars("Bearer $(gh auth token)")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "$() command substitution is not supported")
		assert.Contains(t, err.Error(), "${VAR}")

		var expErr *expandError
		require.ErrorAs(t, err, &expErr)
		assert.Equal(t, "$(gh auth token)", expErr.pattern)
	})
}

func TestTomlSourceError(t *testing.T) {
	// Write a temporary dang.toml
	dir := t.TempDir()
	configPath := filepath.Join(dir, "dang.toml")
	tomlSource := `[imports.GitHub]
endpoint = "https://api.github.com/graphql"
authorization = "Bearer ${GH_TOKEN}"
`
	require.NoError(t, os.WriteFile(configPath, []byte(tomlSource), 0644))

	t.Run("wraps expandError with source location", func(t *testing.T) {
		inner := &expandError{
			msg:     "environment variable ${GH_TOKEN} is not set",
			pattern: "${GH_TOKEN}",
		}
		err := tomlSourceError(configPath, inner)

		var sourceErr *SourceError
		require.ErrorAs(t, err, &sourceErr)
		assert.Equal(t, configPath, sourceErr.Location.Filename)
		assert.Equal(t, 3, sourceErr.Location.Line)
		assert.Equal(t, len("${GH_TOKEN}"), sourceErr.Location.Length)
	})

	t.Run("unwraps through fmt.Errorf wrapping", func(t *testing.T) {
		inner := &expandError{
			msg:     "environment variable ${GH_TOKEN} is not set",
			pattern: "${GH_TOKEN}",
		}
		wrapped := fmt.Errorf("authorization: %w", inner)
		err := tomlSourceError(configPath, wrapped)

		var sourceErr *SourceError
		require.ErrorAs(t, err, &sourceErr)
		assert.Contains(t, sourceErr.Error(), "authorization:")
		assert.Equal(t, 3, sourceErr.Location.Line)
	})

	t.Run("returns original error if not an expandError", func(t *testing.T) {
		plain := fmt.Errorf("something else")
		err := tomlSourceError(configPath, plain)
		assert.Equal(t, plain, err)
	})
}
