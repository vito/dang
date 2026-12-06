package dang

import (
	"bytes"
	"context"
	"path/filepath"
	"testing"

	"github.com/vito/dang/v2/pkg/ioctx"
)

// r4-runtime round 7: which Node a module sees when a schema and HTML both
// provide one, before and after dang fmt.
func TestRound7NodeOrder(t *testing.T) {
	schema := "interface Node {\n  id: ID!\n}\n\ntype User implements Node {\n  id: ID!\n  name: String!\n}\n\ntype Query {\n  node(id: ID!): Node\n}\n"
	body := "\n\nlet n: Node = null\nprint(\"checked\")\n"
	for _, order := range []string{"import Test\nimport HTML", "import HTML\nimport Test"} {
		src := order + body
		formatted, ferr := FormatFile([]byte(src))
		for label, s := range map[string]string{"as written": src, "after fmt": formatted} {
			dir := writeFiles(t, map[string]string{
				"dang.toml":       "target = \"web\"\n\n[imports.Test]\nschema = \"schema.graphqls\"\n",
				"schema.graphqls": schema,
				"main.dang":       s,
			})
			var out bytes.Buffer
			err := RunFile(ioctx.StdoutToContext(context.Background(), &out), filepath.Join(dir, "main.dang"), false)
			t.Logf("%q %s (fmt err %v): out=%q err=%v", order, label, ferr, out.String(), err)
		}
		t.Logf("formatted:\n%s", formatted)
	}
	t.Error("report")
}
