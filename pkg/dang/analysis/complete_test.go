package analysis_test

import (
	"context"
	"sort"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/vito/dang/v2/pkg/dang"
	"github.com/vito/dang/v2/pkg/dang/analysis"
)

func TestCompleteListsTheSameMembers(t *testing.T) {
	ctx := context.Background()
	scope := testScope(t, membersSource)

	for _, input := range []string{
		`"a".spl`,
		`"a".`,
		`[1, 2].re`,
		`["a": 1].`,
		`Person(name: "a").`,
		`Test.serverInfo.`,
		`ad`,
		`add(`,
		`add(x: 1, `,
	} {
		t.Run(input, func(t *testing.T) {
			pos := analysis.Pos{Line: 1, Column: len(input) + 1}
			got := analysis.Complete(ctx, scope, input, pos)
			want := dang.Complete(ctx, scope, input, 0, len(input))
			require.NotEmpty(t, want.Items)
			require.Equal(t, want.ReplaceFrom, got.ReplaceFrom)
			require.Equal(t, labels(want.Items), labels(got.Items))
		})
	}
}

func TestCompleteBlockLocal(t *testing.T) {
	ctx := context.Background()
	schema, err := dang.SchemaFromSDL(`type Query { serverInfo: ServerInfo! }
type ServerInfo { version: String! platform: String! }`, "api.graphqls")
	require.NoError(t, err)
	for _, receiver := range []string{"serverInfo", "Test.serverInfo"} {
		src := `import Test
bar: ServerInfo! {
  let ctr = ` + receiver + `.version
  let d = ` + receiver + `.platform
  ct
}`
		a, err := analysis.Analyze(ctx, mapFS(map[string]string{"main.dang": src}), ".", analysis.Options{
			ImportConfigs: []dang.ImportConfig{{Name: "Test", Schema: schema}},
		})
		require.NoError(t, err)
		pos := at(t, src, "  ct\n", 0, 4)
		scope := a.ScopeAt("main.dang", pos)
		got := analysis.Complete(ctx, scope, src, pos)
		require.Contains(t, labels(got.Items), "ctr", receiver)
		_, found := a.FileScope("main.dang").SchemeOf("ctr")
		require.False(t, found)
	}
}

func TestCompleteBeforeShadow(t *testing.T) {
	const src = `f(value: String!): String! {
  let ctr = value
  let read: String! { ctr + value }
  let ctr = 42
  read
}`
	a := analyzeShadow(t, map[string]string{"main.dang": src})
	scope := a.ScopeAt("main.dang", at(t, src, "ctr + value", 0, 0))
	for _, input := range []string{"ctr.", "value."} {
		got := analysis.Complete(context.Background(), scope, input, analysis.Pos{Line: 1, Column: len(input) + 1})
		require.Contains(t, labels(got.Items), "split", input)
	}
	scope.AddObject("Scratch", dang.StringType)
	again := a.ScopeAt("main.dang", at(t, src, "ctr + value", 0, 0))
	_, ok := again.NamedType("Scratch")
	require.False(t, ok)
}

func TestCompleteDocumentsBuiltins(t *testing.T) {
	ctx := context.Background()
	scope := testScope(t, membersSource)

	got := analysis.Complete(ctx, scope, "Random.", analysis.Pos{Line: 1, Column: len("Random.") + 1})
	for _, item := range got.Items {
		if item.Label == "int" {
			require.NotEmpty(t, item.Documentation, "static builtins are documented from their definitions")
			return
		}
	}
	t.Fatalf("no Random.int in %v", labels(got.Items))
}

func TestCompleteNamespaceMembers(t *testing.T) {
	ctx := context.Background()
	scope := testScope(t, membersSource)

	got := analysis.Complete(ctx, scope, "Test.", analysis.Pos{Line: 1, Column: len("Test.") + 1})
	require.Contains(t, labels(got.Items), "serverInfo")
	// dang.Complete offered Test.Path, the prelude's Path.
	require.NotContains(t, labels(got.Items), "Path", "the prelude an import sees isn't its members")
}

func TestCompleteShowsBounds(t *testing.T) {
	ctx := context.Background()
	scope := testScope(t, membersSource+`
pub larger[k: Ordered](x: k!, y: k!): k! {
  if (x < y) { y } else { x }
}
`)

	got := analysis.Complete(ctx, scope, "larg", analysis.Pos{Line: 1, Column: len("larg") + 1})
	for _, item := range got.Items {
		if item.Label == "larger" {
			require.Contains(t, item.Detail, "[k: Ordered]")
			return
		}
	}
	t.Fatalf("no larger in %v", labels(got.Items))
}

func labels(items []dang.Completion) []string {
	var ls []string
	for _, item := range items {
		ls = append(ls, item.Label)
	}
	sort.Strings(ls)
	return ls
}
