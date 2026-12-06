package tests

import (
	"bufio"
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vito/dang/v2/pkg/dang"
	"github.com/vito/dang/v2/pkg/ioctx"
)

// TestJSConformance keeps the JS backend (dang build --target js) and the
// interpreter in step: every test js_conformance.txt marks `pass` must
// compile to JS, run under node without raising, and print exactly what the
// interpreter prints. The other lines say why a test doesn't, so a fix
// shows up as a line to flip; regenerate with hack/js-conformance.
func TestJSConformance(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	f, err := os.Open("js_conformance.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var passing []string
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) >= 2 && fields[0] == "pass" {
			passing = append(passing, fields[1])
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	for _, name := range passing {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()

			var want bytes.Buffer
			if err := dang.RunFile(ioctx.StdoutToContext(ctx, &want), name, false); err != nil {
				t.Fatalf("interpreter: %v", err)
			}

			js, err := dang.CompileJS(ctx, name, dang.JSOptions{})
			if err != nil {
				t.Fatalf("compiling to JS: %v", err)
			}
			bundle := filepath.Join(tmp, strings.TrimSuffix(name, ".dang")+".js")
			if err := os.WriteFile(bundle, []byte(js), 0o644); err != nil {
				t.Fatal(err)
			}
			var got, stderr bytes.Buffer
			cmd := exec.Command(node, bundle)
			cmd.Stdout, cmd.Stderr = &got, &stderr
			if err := cmd.Run(); err != nil {
				t.Fatalf("node: %v\n%s", err, stderr.String())
			}
			if got.String() != want.String() {
				t.Errorf("output differs\ninterpreter:\n%s\njs:\n%s", want.String(), got.String())
			}
		})
	}
}

// TestJSRefusesCodecScalars: a YAML or TOML value is validated by parsing
// it, which the JS backend can't do yet, so code that makes one from a
// computed String doesn't compile rather than accepting anything. Literal
// text is fine: the type checker validates it.
func TestJSRefusesCodecScalars(t *testing.T) {
	for name, tc := range map[string]struct {
		src     string
		refused bool
	}{
		"cast":    {"let s = \"a: [\"\nlet y = (s :: YAML!)\n", true},
		"list":    {"let s = \"a = 1\"\nlet xs = ([s] :: [TOML!]!)\n", true},
		"decode":  {"type Doc {\n  body: YAML!\n}\n\nlet d: Doc! = JSON.decode(\"{}\")\n", true},
		"literal": {"let x: TOML! = \"a = 1\"\nlet ys: [YAML!]! = [\"a: 1\", \"- b\"]\n", false},
	} {
		t.Run(name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "main.dang")
			if err := os.WriteFile(file, []byte(tc.src), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := dang.CompileJS(context.Background(), file, dang.JSOptions{})
			switch {
			case !tc.refused && err != nil:
				t.Fatalf("want it compiled, got %v", err)
			case tc.refused && (err == nil || !strings.Contains(err.Error(), "decoding are not supported by the JS backend yet")):
				t.Fatalf("want the codec refused, got %v", err)
			}
		})
	}
}
