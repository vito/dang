package dang

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"testing"
	"weak"

	"github.com/Khan/genqlient/graphql"
	"github.com/stretchr/testify/require"
	"github.com/vito/dang/v2/pkg/introspection"
)

// A native module's namespace holds only the module's own public
// declarations, at runtime as in type checking: the builtins and prelude its
// own code sees are not reachable through it, nor are its `let`s.
func TestDangModuleExportsOnlyItsDeclarations(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "main.dang"), []byte(`
pub v: Int! = 42
pub text: String! = toString(v)
pub p: String! = Path("a/b").string
let hidden: String! = "h"
`), 0o600))
	ctx := context.Background()
	mod, err := loadDangModule(ctx, "Lib", dir)
	require.NoError(t, err)

	// Type checking: only the module's own names.
	for _, name := range []string{"v", "text", "p"} {
		_, found := mod.exportsType.SchemeOf(name)
		require.True(t, found, name)
	}
	for _, name := range []string{"toString", "print", "Path", "Random", "JSON"} {
		_, found := mod.exportsType.SchemeOf(name)
		require.False(t, found, name)
		_, found = mod.exportsType.NamedType(name)
		require.False(t, found, name)
	}

	// Runtime: the same, with the module's own code still using the prelude.
	exports, err := mod.exportsScope(ctx)
	require.NoError(t, err)
	for name, want := range map[string]Value{
		"v":    IntValue{Val: 42},
		"text": StringValue{Val: "42"},
		"p":    StringValue{Val: "a/b"},
	} {
		got, found, err := exports.Lookup(ctx, name)
		require.NoError(t, err)
		require.True(t, found, name)
		require.Equal(t, want, got, name)
	}
	for _, name := range []string{"toString", "print", "Path", "Random", "JSON", "hidden"} {
		_, found, err := exports.Lookup(ctx, name)
		require.NoError(t, err)
		require.False(t, found, name)
	}
}

func TestQualifiedFragmentScopes(t *testing.T) {
	program := func(src string) string {
		return writeFiles(t, map[string]string{
			"dang.toml": `[imports.Lib]
path = "lib"`,
			"lib/lib.dang": `type Post {
  title: String! = "foo"
  excerpt(n: Int!): Int! { n }
}
let count = 42
fragment Short on Post {{excerpt(count)}}
fragment Nested on Post {{...Short}}
fragment Fields on Post {{title}}
fragment Names on Post {{...Fields}}`,
			"main.dang": src,
		})
	}
	ctx := context.Background()
	// A type can qualify a spread that only supplies fields. JS doesn't
	// support reading T.Lib as a value, so run that path as a script.
	dir := program(`type T { import Lib }
print(T.Lib.Post.{{...T.Lib.Fields}}.title)
print(T.Lib.Post.{{...T.Lib.Names}}.title)`)
	require.Equal(t, "foo\nfoo", runMain(ctx, t, dir))

	// With a directly imported receiver the same type-only qualifier
	// works on both backends, even under a same-named value.
	dir = program(`import Lib
type T { import Lib }
read(T: Int!): String! { Lib.Post.{{...T.Lib.Names}}.title }
print(read(1))`)
	require.Equal(t, "foo", runMain(ctx, t, dir))
	require.Equal(t, "foo\n", runJS(t, filepath.Join(dir, "main.dang")))

	// The nested spread needs a real declaration scope. Don't substitute
	// a same-named caller binding for the missing runtime namespace.
	dir = program(`type T { import Lib }
let count = 1
print(T.Lib.Post.{{...T.Lib.Nested}}.excerpt)`)
	path := filepath.Join(dir, "main.dang")
	require.ErrorContains(t, RunFile(ctx, path, false), "T is not an imported namespace")
	_, err := CompileJS(ctx, path, JSOptions{})
	require.ErrorContains(t, err, "T is not an imported namespace")

	// A conditional extension forwards the type's imports. Both forms
	// of spread must see the library's private count, not either parameter.
	dir = program(`import Lib
type T[a] { import Lib; x: a }
extend type T[Int!] {
  read: Int! { Lib.Post.{{...Lib.Short}}.excerpt }
  nested(Lib: Int!, count: Int!): Int! { Post.{{...Lib.Nested}}.excerpt }
  bare: Int! { Post.{{...Short}}.excerpt }
}
print(T(1).read)
print(T(1).nested(2, 3))
print(T(1).bare)`)
	require.Equal(t, "42\n42\n42", runMain(ctx, t, dir))
	require.Equal(t, "42\n42\n42\n", runJS(t, filepath.Join(dir, "main.dang")))
}

// Failed checks on fragment fields must not let an import enter the cache.
func TestFragmentImplementsWithImportCache(t *testing.T) {
	inherited := `interface Slot[t] {}
interface Left implements Slot[AShape!] {}
interface Right implements Slot[BShape!] {}
type Both implements Left & Right {}
type Row {
  a: Int!
  b: String!
}
fragment AShape on Row {{a}}
`
	for _, test := range []struct{ name, lib, err string }{
		{"argument", `interface Slot[t] {}
type Cell implements Slot[Shape!] {}
type Row { empty[t](n: Int!): [t]! { [] } }
fragment Shape on Row {{v: empty(1)}}`, "Cell can't implement Slot[Shape!]"},
		{"inherited, different", inherited + "fragment BShape on Row {{b}}", "Both implements Slot twice"},
		{"inherited, same", inherited + "fragment BShape on Row {{a}}", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			lib := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(lib, "lib.dang"), []byte(test.lib), 0o600))
			dir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(dir, "main.dang"), []byte("import Lib\n"), 0o600))
			ctx := ContextWithImportConfigs(context.Background(), ImportConfig{Name: "Lib", DangModuleDir: lib})
			for range 2 {
				_, err := RunDir(ctx, dir, false)
				if test.err == "" {
					require.NoError(t, err)
				} else {
					require.ErrorContains(t, err, test.err)
				}
			}
		})
	}
}

// A module reading, as text, an operation in a field of a type a later file
// declares compiles each time it is imported, from the cache or not.
func TestLateOperationFieldWithImportCache(t *testing.T) {
	for name, reader := range map[string]string{
		"method":        "text: String! { toString(asks) }",
		"field default": "pub text = toString(asks)",
	} {
		t.Run(name, func(t *testing.T) {
			lib := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(lib, "a.dang"), []byte("type Shows {\n  "+reader+"\n}\n"), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(lib, "b.dang"), []byte("let none: GraphQL.Query[String!] = null\n\nlet asks: Asks! = Asks\n\ntype Asks {\n  pub q = none\n}\n"), 0o600))
			dir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(dir, "main.dang"), []byte("import Lib\n\nprint(Lib.Shows.text)\n"), 0o600))
			ctx := ContextWithImportConfigs(context.Background(), ImportConfig{Name: "Lib", DangModuleDir: lib})
			ctx = WithDangModuleCache(ctx, &sync.Map{})
			for range 2 {
				require.Equal(t, "Asks(q: null)", runMain(ctx, t, dir))
			}
		})
	}
}

// reorderingClient serves a schema for introspection, listing its types in
// reverse on every other request, as a server may list them in any order.
type reorderingClient struct {
	schema *introspection.Schema
	calls  int
}

func (c *reorderingClient) MakeRequest(ctx context.Context, req *graphql.Request, resp *graphql.Response) error {
	c.calls++
	schema := *c.schema
	if c.calls%2 == 0 {
		schema.Types = slices.Clone(schema.Types)
		slices.Reverse(schema.Types)
	}
	data, err := json.Marshal(map[string]any{"__schema": &schema})
	if err != nil {
		return err
	}
	return json.Unmarshal(data, resp.Data)
}

// An import whose schema is introspected is introspected once per build, so
// every file of a module gets the same types, however the server orders them.
func TestIntrospectedImportSharedAcrossFiles(t *testing.T) {
	schema, err := SchemaFromSDL("type Query {\n  user: User!\n}\n\ntype User {\n  name: String!\n}\n", "x.graphqls")
	require.NoError(t, err)
	client := &reorderingClient{schema: schema}
	ctx := ContextWithImportConfigs(context.Background(), ImportConfig{Name: "X", Client: client})
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.dang"), []byte("import X\n\npub take(u: X.User!): String! { u.name }\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "b.dang"), []byte("import X\n\npub pass(u: X.User!): String! { take(u) }\n"), 0o600))
	_, err = RunDir(ctx, dir, false)
	require.NoError(t, err)
	require.Equal(t, 1, client.calls)
}

// Repeated builds can share an import's schema without sharing their type
// graphs. Its lifetime must not extend the lifetime of any build's cache.
func TestSchemaModuleCacheLifetime(t *testing.T) {
	schema := expectedTypeTestSchema()
	var caches []weak.Pointer[sync.Map]
	for range 3 {
		ctx := ContextWithImportConfigs(t.Context())
		_, err := sharedImportModule(ctx, "X", schema)
		require.NoError(t, err)
		caches = append(caches, weak.Make(ctx.Value(schemaModuleCacheKey{}).(*sync.Map)))
	}
	runtime.GC()
	for _, cache := range caches {
		require.Nil(t, cache.Value(), "discarded build's cache is still live")
	}
	runtime.KeepAlive(schema)
}

func TestSchemaModuleCacheDoesNotRootSchema(t *testing.T) {
	schema := expectedTypeTestSchema()
	ref := weak.Make(schema)
	_, err := sharedImportModule(ContextWithImportConfigs(t.Context()), "X", schema)
	require.NoError(t, err)
	runtime.GC()
	require.Nil(t, ref.Value(), "neither the schema nor its type graph has an owner")
}

// LSP passes and import retries may supply fresh copies of the same schema.
// Keep the shared module but not all those copies or memo entries for them.
func TestSchemaModuleCacheAcrossPasses(t *testing.T) {
	cache := &sync.Map{}
	entries := func() int {
		var n int
		cache.Range(func(_, _ any) bool { n++; return true })
		return n
	}
	ctx := WithSchemaModuleCache(t.Context(), cache)
	first, err := sharedImportModule(ContextWithImportConfigs(ctx), "X", expectedTypeTestSchema())
	require.NoError(t, err)
	initial := entries()
	pass := ContextWithImportConfigs(ctx)
	for range 3 {
		schema := expectedTypeTestSchema()
		ref := weak.Make(schema)
		second, err := sharedImportModule(pass, "X", schema)
		require.NoError(t, err)
		require.Same(t, first, second)
		require.Equal(t, initial, entries(), "cache grew for an equivalent schema")
		runtime.GC()
		require.Nil(t, ref.Value(), "cache retained a duplicate schema")
	}
	runtime.KeepAlive(pass)
}

// Two modules with the same public shape are still different imports: their
// namespaces don't unify like records.
func TestDangModuleNamespacesKeepTheirIdentity(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"lib", "lib2"} {
		require.NoError(t, os.MkdirAll(filepath.Join(root, name), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(root, name, "main.dang"), []byte("pub v: Int! = 1\n"), 0o600))
	}
	ctx := ContextWithImportConfigs(context.Background(),
		ImportConfig{Name: "Lib", DangModuleDir: filepath.Join(root, "lib")},
		ImportConfig{Name: "Lib2", DangModuleDir: filepath.Join(root, "lib2")},
	)
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "main.dang"), []byte("import Lib\nimport Lib2\nlet same = Lib == Lib2\n"), 0o600))
	_, err := RunDir(ctx, dir, false)
	require.ErrorContains(t, err, "cannot compare Lib! with Lib2!")
}
