package tests

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/vito/dang/v2/pkg/dang"
	"github.com/vito/dang/v2/pkg/ioctx"
)

// TestJSDecodersAgree runs js_decoders, a table of GraphQL responses that
// break the schema their queries were checked against, under both backends:
// its asserts hold each decoder to the rule (docs/lit/web-apps.md#js-contract),
// and both must print the same. It is a module of its own, as it needs the
// web target, which tests/dang.toml can't declare.
func TestJSDecodersAgree(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	const dir = "js_decoders"
	ctx := context.Background()
	var interp bytes.Buffer
	if _, err := dang.RunDir(ioctx.StdoutToContext(ctx, &interp), dir, false); err != nil {
		t.Fatalf("interpreter: %v", err)
	}
	js, err := dang.CompileJS(ctx, dir, dang.JSOptions{})
	if err != nil {
		t.Fatalf("compiling to JS: %v", err)
	}
	bundle := filepath.Join(t.TempDir(), "main.js")
	if err := os.WriteFile(bundle, []byte(js), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(node, bundle).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	if string(out) != interp.String() {
		t.Errorf("the decoders disagree\ninterpreter:\n%s\njs:\n%s", interp.String(), out)
	}
}
