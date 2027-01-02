package tests

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/vito/dang/v2/pkg/dang"
	"github.com/vito/dang/v2/pkg/ioctx"
)

// jsRefusal is in what the JS backend's runtime raises where it fails
// loudly rather than give another answer than the interpreter.
const jsRefusal = "JS backend"

// TestJSConformance holds the JS backend (dang build --target js) to its
// contract with the interpreter (docs/lit/web-apps.md#js-contract): the same
// answer, or a loud failure. js_conformance.txt lists every tests/test_*.dang
// and test_* directory module with its status (see hack/js-conformance,
// which regenerates it):
//
//   - pass: compiles to JS, runs under node and prints exactly what the
//     interpreter prints;
//   - raises: prints a prefix of that, then stops with an error naming the
//     JS backend;
//   - compile: refused at build time, for the reason it says;
//   - fail, outdiff: a divergence, which is a bug, so the test fails.
//
// Both run a copy of tests/ that declares the web target, which JS is built
// for: what a script's GraphQL reads is refused there, and no request is sent.
//
// A test the file doesn't list fails too: a new test gets a status.
func TestJSConformance(t *testing.T) {
	statuses, err := readConformance("js_conformance.txt")
	if err != nil {
		t.Fatal(err)
	}
	tests, err := filepath.Glob("test_*")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range tests {
		if _, ok := statuses[name]; !ok {
			t.Errorf("%s is not in js_conformance.txt: run hack/js-conformance", name)
		}
	}
	web := webTests(t)
	var run []string
	for name, line := range statuses {
		switch line.status {
		case "pass", "raises":
			run = append(run, name)
		case "compile":
			t.Run(name, func(t *testing.T) {
				_, err := dang.CompileJS(context.Background(), filepath.Join(web, name), dang.JSOptions{})
				if err == nil || !strings.Contains(err.Error(), line.why) {
					t.Errorf("want it refused with %q, got %v: run hack/js-conformance", line.why, err)
				}
			})
		case "fail", "outdiff":
			t.Errorf("%s diverges under JS (%s: %s): the JS backend must give the interpreter's answer or fail loudly", name, line.status, line.why)
		default:
			t.Errorf("%s: unknown status %q in js_conformance.txt", name, line.status)
		}
	}
	slices.Sort(run)

	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	tmp := t.TempDir()
	for _, name := range run {
		status := statuses[name].status
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(web, name)

			var err error
			var want bytes.Buffer
			ctx := ioctx.StdoutToContext(context.Background(), &want)
			if strings.HasSuffix(name, ".dang") {
				err = dang.RunFile(ctx, path, false)
			} else {
				_, err = dang.RunDir(ctx, path, false)
			}
			if err != nil {
				t.Fatalf("interpreter: %v", err)
			}

			js, err := dang.CompileJS(context.Background(), path, dang.JSOptions{})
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
			runErr := cmd.Run()
			if status == "raises" {
				if runErr == nil || !strings.Contains(stderr.String(), jsRefusal) {
					t.Fatalf("want it to stop with %q, got %v\n%s", jsRefusal, runErr, stderr.String())
				}
				if !strings.HasPrefix(want.String(), got.String()) {
					t.Errorf("output before it stops differs\ninterpreter:\n%s\njs:\n%s", want.String(), got.String())
				}
				return
			}
			if runErr != nil {
				t.Fatalf("node: %v\n%s", runErr, stderr.String())
			}
			if got.String() != want.String() {
				t.Errorf("output differs\ninterpreter:\n%s\njs:\n%s", want.String(), got.String())
			}
		})
	}
}

// webTests copies this directory, declaring the web target in its dang.toml, as
// hack/js-conformance does, and returns the copy.
func webTests(t *testing.T) string {
	t.Helper()
	web := filepath.Join(t.TempDir(), "tests")
	if err := os.CopyFS(web, os.DirFS(".")); err != nil {
		t.Fatal(err)
	}
	config, err := os.ReadFile("dang.toml")
	if err != nil {
		t.Fatal(err)
	}
	lines := slices.DeleteFunc(strings.Split(string(config), "\n"), func(line string) bool {
		return strings.HasPrefix(line, "service = ")
	})
	if err := os.WriteFile(filepath.Join(web, "dang.toml"), []byte("target = \"web\"\n"+strings.Join(lines, "\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	return web
}

// TestJSRefusalsAreNotRescued: where the JS backend can't give the
// interpreter's answer it stops the program, and no rescue catches that,
// which would give the rescue's answer instead.
func TestJSRefusalsAreNotRescued(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	for name, src := range map[string]string{
		"an Int past 2^53": `let big = 9007199254740991

print({ toString(big + 1) } rescue { e: Error! => "rescued" })
`,
		"a decoded Int past 2^53": `print({ toString(JSON.decode("[9007199254740993]") :: [Int!]!) } rescue { e: Error! => "rescued" })
`,
		"a decoded Int past 2^53 matched by a case": `let n = JSON.decode("9007199254740993")

print({
  case (n) {
    i: Int! => "int"
    else => "other"
  }
} rescue { e: Error! => "rescued" })
`,
		"a String read as an Int past 2^53": `print({ toString("9007199254740992".toInt) } rescue { e: Error! => "rescued" })
`,
		"a number displayed that may be an Int or a Float": `two(whole: Boolean!): String! {
  toString(if (whole) { 2 } else { 2.0 })
}

print({ two(false) } rescue { e: Error! => "rescued" })
`,
		"a regexp JS can't read as RE2 does": `print({ toString("aB".containsMatch(Regexp("a(?i)b"))) } rescue { e: Error! => "rescued" })
`,
		"a regexp's repeated group with a capture some repetitions skip": `print({ toString("ab".match(Regexp("(?:(a)|b)*"))!.captures) } rescue { e: Error! => "rescued" })
`,
		"a regexp's repetition of what can match empty": `print({ toString("aa".match(Regexp("(|a)*"))!.string) } rescue { e: Error! => "rescued" })
`,
		"a GraphQL scalar that isn't a string, and one of its text, in lists": `import Test

let ns = JSON.decode("[42, \"42\"]") :: [Opaque!]!

print({ toString(ns.uniq) } rescue { e: Error! => "rescued" })
`,
		"recursion past the engine's stack": `walk(n: Int!): Int! {
  if (n == 0) { 0 } else { [n].map { x => 1 + walk(x - 1) }.sum }
}

print({ toString(walk(9000)) } rescue { e: Error! => "rescued" })
`,
		"recursion past the engine's stack, unrescued": `walk(n: Int!): Int! {
  if (n == 0) { 0 } else { [n].map { x => 1 + walk(x - 1) }.sum }
}

print(walk(9000))
`,
		"a number in a list of a union that may be an Int or a Float": `two(whole: Boolean!): String! {
  toString(if (whole) { [2] } else { [2.0] })
}

print({ two(false) } rescue { e: Error! => "rescued" })
`,
		"a type variable's Float beside an Int": `orZero[a](x: a): String! { toString(if (x == null) { 0 } else { x }) }

print({ orZero(3.0) } rescue { e: Error! => "rescued" })
`,
		"a type variable's list of Floats beside one of Ints": `orZero[a](x: a): String! { toString(if (x == null) { [0] } else { x }) }

print({ orZero([3.0]) } rescue { e: Error! => "rescued" })
`,
		"a regexp's negated class in brackets, case-insensitively": `print({ toString("a".containsMatch(Regexp("(?i)[\\P{Lu}]"))) } rescue { e: Error! => "rescued" })
`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			schema, err := filepath.Abs("gqlserver/schema.graphqls")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "dang.toml"), []byte(fmt.Sprintf("target = \"web\"\n\n[imports.Test]\nschema = %q\n", schema)), 0o644); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(dir, "main.dang")
			if err := os.WriteFile(file, []byte(src), 0o644); err != nil {
				t.Fatal(err)
			}
			js, err := dang.CompileJS(context.Background(), file, dang.JSOptions{})
			if err != nil {
				t.Fatalf("compiling to JS: %v", err)
			}
			bundle := filepath.Join(dir, "main.js")
			if err := os.WriteFile(bundle, []byte(js), 0o644); err != nil {
				t.Fatal(err)
			}
			out, err := exec.Command(node, bundle).CombinedOutput()
			if err == nil || strings.Contains(string(out), "rescued\n") || !strings.Contains(string(out), jsRefusal) {
				t.Fatalf("want it stopped by the JS backend, unrescued; got %v\n%s", err, out)
			}
		})
	}
}

// TestJSRefusesAmbiguousPatterns: a pattern whose values JS can't tell from
// others that may reach it doesn't compile, whichever arm comes first and
// whether or not the arms cover every value, rather than taking the wrong arm.
// Each program runs in the interpreter, so what is refused is the JS backend's.
func TestJSRefusesAmbiguousPatterns(t *testing.T) {
	const animals = `interface Animal {
  name: String!
}

type Cat implements Animal {
  name: String!
}

type Box[+a] {
  item: a
}

let cat = Cat("tom")
let animal: Animal! = cat
`
	const byArgs = "by their type arguments, which can't be told when compiled to JS"
	const numbers = "an Int and a Float are both numbers"
	for name, tc := range map[string]struct {
		src string
		// refused is what the refusal says, or "" where it compiles.
		refused string
	}{
		"Int before Float": {`print(case (if (true) { 2.0 } else { 2 }) {
  i: Int! => "int"
  f: Float! => "float"
})
`, numbers},
		"Float before Int": {`kind(whole: Boolean!): String! {
  let n = if (whole) { 2 } else { 2.0 }
  case (n) {
    f: Float! => "float"
    i: Int! => "int"
  }
}

print(kind(true))
`, numbers},
		"Int in a case's result": {`print(case (case (1) {
  1 => 2.0
  else => 2
}) {
  i: Int! => "int"
  else => "float"
})
`, numbers},
		"Int in a rescued value": {`fails: Int! { raise "no" }

print(case (fails rescue 2.0) {
  i: Int! => "int"
  else => "float"
})
`, numbers},
		"ID or String": {`idOrElse(plain: Boolean!): String! {
  let v = if (plain) { "s" } else { "x" :: ID! }
  case (v) {
    i: ID! => "id"
    else => "other"
  }
}

print(idOrElse(true))
`, "ID and String are both strings"},
		"an instance": {animals + `kind(b: Box[Animal!]!): String! {
  case (b) {
    c: Box[Cat!]! => "cat"
    else => "animal"
  }
}

print([kind(Box(cat)), kind(Box(animal))])
`, byArgs},
		"instances in a list": {animals + `kind(cats: Boolean!): String! {
  let bs = if (cats) { [Box(cat)] } else { [Box(1)] }
  case (bs) {
    n: [Box[Int!]!]! => "ints"
    c: [Box[Cat!]!]! => "cats"
  }
}

print([kind(true), kind(false)])
`, byArgs},
		"an error's instance": {`type Failure[a] implements Error {
  message: String!
  value: a
}

fail[a](v: a): Int! { raise Failure("failed", v) }

print({ fail("x") } rescue {
  f: Failure[Int!]! => f.value
  else => 0
})
`, byArgs},
		"only one instance may get there": {animals + `kind(boxed: Boolean!): String! {
  let v = if (boxed) { Box(cat) } else { cat }
  case (v) {
    b: Box[Cat!]! => "box"
    c: Cat! => "cat"
  }
}

print([kind(true), kind(false)])
`, ""},
		"lists of numbers": {`kind(ints: Boolean!): String! {
  let xs = if (ints) { [1].filter { n => false } } else { [1.0] }
  case (xs) {
    f: [Float!]! => "floats"
    i: [Int!]! => "ints"
  }
}

print([kind(true), kind(false)])
`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			file := filepath.Join(t.TempDir(), "main.dang")
			if err := os.WriteFile(file, []byte(tc.src), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := dang.RunFile(ioctx.StdoutToContext(ctx, &bytes.Buffer{}), file, false); err != nil {
				t.Fatalf("interpreter: %v", err)
			}
			_, err := dang.CompileJS(ctx, file, dang.JSOptions{})
			switch {
			case tc.refused == "" && err != nil:
				t.Fatalf("want it compiled, got %v", err)
			case tc.refused != "" && (err == nil || !strings.Contains(err.Error(), tc.refused)):
				t.Fatalf("want it refused with %q, got %v", tc.refused, err)
			}
		})
	}
}

// TestJSRefusesNestedGraphQLImports: a GraphQL import in a block or a type's
// body doesn't compile.
func TestJSRefusesNestedGraphQLImports(t *testing.T) {
	for name, tc := range map[string]struct{ src, refused string }{
		"block": {"import Test\n\nf: String! {\n  import Other\n  \"x\"\n}\n\nprint(f)\n", "a GraphQL import in a block is not supported"},
		"type":  {"type T {\n  import Other\n\n  x: String! = \"x\"\n}\n\nprint(T.x)\n", "a GraphQL import in a type's body is not supported"},
	} {
		t.Run(name, func(t *testing.T) {
			schema, err := filepath.Abs("gqlserver/schema.graphqls")
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			config := fmt.Sprintf("target = \"web\"\n\n[imports.Test]\nschema = %q\n\n[imports.Other]\nschema = %q\n", schema, schema)
			if err := os.WriteFile(filepath.Join(dir, "dang.toml"), []byte(config), 0o644); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(dir, "main.dang")
			if err := os.WriteFile(file, []byte(tc.src), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err = dang.CompileJS(context.Background(), file, dang.JSOptions{})
			if err == nil || !strings.Contains(err.Error(), tc.refused) {
				t.Fatalf("want it refused with %q, got %v", tc.refused, err)
			}
		})
	}
}

// TestJSRefusesBodyNames: a name in a type's body that has no value in JS, read
// off a value of the type, doesn't compile, each on its own: read, it would be
// undefined, and called, raise an error that a rescue catches. Each program runs
// in the interpreter.
func TestJSRefusesBodyNames(t *testing.T) {
	lib, err := filepath.Abs("importlib")
	if err != nil {
		t.Fatal(err)
	}
	const imports = "type T {\n  import Lib\n\n  x: Int! = 1\n}\n\n"
	const statics = "type T {\n  self {\n    import Lib\n\n    x: Int! = 1\n  }\n}\n\n"
	for name, tc := range map[string]struct{ src, refused string }{
		"scalar":                    {"type T {\n  scalar Id\n\n  x: Int! = 1\n}\n\nprint(T.Id)\n", "T.Id"},
		"scalar selected":           {"type T {\n  scalar Id\n\n  x: Int! = 1\n}\n\nprint(T.{{Id, x}})\n", "T.Id"},
		"import":                    {imports + "print(T.Lib)\n", "T.Lib"},
		"import's member":           {imports + "print(T.Lib.answer)\n", "T.Lib"},
		"imported value":            {imports + "print(T.answer)\n", "T.answer"},
		"imported enum value":       {imports + "print(T.RED)\n", "T.RED"},
		"imported type":             {imports + "print(T.Dog)\n", "T.Dog"},
		"imported type called":      {imports + "print(toString(T.LibPoint(1, 2)) rescue \"rescued\")\n", "T.LibPoint"},
		"imported by statics":       {statics + "print(T.answer)\n", "T.answer"},
		"type called by statics":    {statics + "print(toString(T.LibPoint(1, 2)) rescue \"rescued\")\n", "T.LibPoint"},
		"imported value, selected":  {imports + "print(T.{{answer, x}})\n", "T.answer"},
		"imported type, in a list":  {imports + "print([T].{{Dog}})\n", "T.Dog"},
		"imported type in a method": {"type T {\n  import Lib\n\n  x: Int! = 1\n\n  dog: String! { toString(self.Dog) }\n}\n\nprint(T.dog)\n", "T.Dog"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "dang.toml"), []byte(fmt.Sprintf("[imports.Lib]\npath = %q\n", lib)), 0o644); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(dir, "main.dang")
			if err := os.WriteFile(file, []byte(tc.src), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := dang.RunFile(ioctx.StdoutToContext(ctx, &bytes.Buffer{}), file, false); err != nil {
				t.Fatalf("interpreter: %v", err)
			}
			_, err := dang.CompileJS(ctx, file, dang.JSOptions{})
			if want := tc.refused + " is not supported by the JS backend"; err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("want it refused with %q, got %v", want, err)
			}
		})
	}
}

// TestJSRefusesNestedFragments: an inline fragment nested in a selection off an
// import of native Dang doesn't compile, as off any value: the interpreter fails
// on it. What it does select, it selects in JS too.
func TestJSRefusesNestedFragments(t *testing.T) {
	const lib = `interface Node { n: Int! }

type Leaf implements Node { n: Int! }

type Branch implements Node {
  n: Int!

  kid: Either!
}

union Either = Leaf | Branch

either: Either! { Leaf(3) }

node: Node! { Leaf(4) }

nodes: [Node!]! { [Leaf(1), Branch(2, Leaf(9))] }

of(n: Int!): Either! {
  if (n > 5) {
    Branch(n, Leaf(1))
  } else {
    Leaf(n)
  }
}
`
	const refused = "nested inline fragments (... on T) on values are not supported"
	node, _ := exec.LookPath("node")
	// refused is where, or empty for one that runs and prints want.
	for name, tc := range map[string]struct{ src, refused, want string }{
		"union":             {"import Lib\n\nprint(Lib.{{either.{{... on Leaf {{n}}}}}})\n", "main.dang:3:20", ""},
		"interface":         {"import Lib\n\nprint(Lib.{{node.{{... on Leaf {{n}}}}}})\n", "main.dang:3:18", ""},
		"by another name":   {"import Alias\n\nprint(Alias.{{either.{{... on Leaf {{n}}}}}})\n", "main.dang:3:22", ""},
		"list, among more":  {"import Lib\n\nprint(Lib.{{either, node.{{n}}, nodes.{{... on Leaf {{n}}}}}})\n", "main.dang:3:39", ""},
		"renamed, a call":   {"import Lib\n\nprint(Lib.{{small: of(2).{{... on Leaf {{n}}}}}})\n", "main.dang:3:26", ""},
		"in a block":        {"f: String! {\n  import Lib\n  toString(Lib.{{either.{{... on Leaf {{n}}}}}})\n}\n\nprint(f)\n", "main.dang:3:25", ""},
		"deeper":            {"import Lib\n\ntype Tree {\n  top: Lib.Either!\n}\n\nprint({{t: Tree(Lib.either)}}.{{t.{{top.{{... on Leaf {{n}}}}}}}})\n", "main.dang:7:41", ""},
		"direct":            {"import Lib\n\nprint(Lib.either.{{... on Leaf {{n}}}})\nprint(Lib.of(7).{{... on Leaf {{n}}, ... on Branch {{n}}}})\n", "", "{{n: 3}}\n{{n: 7}}\n"},
		"direct, in a list": {"import Lib\n\nprint(Lib.nodes.{{... on Leaf {{n}}}})\n", "", "[{{n: 1}}, null]\n"},
		"nested fields":     {"import Alias\n\nprint(Alias.{{big: of(9), node.{{n}}, nodes.{{n}}}})\n", "", "{{big: Branch(n: 9, kid: Leaf(n: 1)), node: {{n: 4}}, nodes: [{{n: 1}}, {{n: 2}}]}}\n"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			dir := t.TempDir()
			for name, content := range map[string]string{
				"dang.toml":     "[imports.Lib]\npath = \"./lib\"\n\n[imports.Alias]\npath = \"./lib\"\n",
				"lib/tree.dang": lib,
				"main.dang":     tc.src,
			} {
				file := filepath.Join(dir, name)
				if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			file := filepath.Join(dir, "main.dang")
			var got bytes.Buffer
			runErr := dang.RunFile(ioctx.StdoutToContext(ctx, &got), file, false)
			js, err := dang.CompileJS(ctx, file, dang.JSOptions{})
			if tc.refused != "" {
				if runErr == nil {
					t.Errorf("the interpreter runs it, printing %q: it needs no refusal", got.String())
				}
				if want := tc.refused + ": " + refused; err == nil || !strings.Contains(err.Error(), want) {
					t.Fatalf("want it refused with %q, got %v", want, err)
				}
				return
			}
			if runErr != nil || got.String() != tc.want {
				t.Fatalf("interpreter: want %q, got %q, %v", tc.want, got.String(), runErr)
			}
			if err != nil {
				t.Fatalf("compiling to JS: %v", err)
			}
			if node == "" {
				t.Skip("node is not installed")
			}
			bundle := filepath.Join(dir, "main.js")
			if err := os.WriteFile(bundle, []byte(js), 0o644); err != nil {
				t.Fatal(err)
			}
			if out, err := exec.Command(node, bundle).CombinedOutput(); err != nil || string(out) != tc.want {
				t.Fatalf("js: want %q, got %q, %v", tc.want, out, err)
			}
		})
	}
}

// TestJSRefusesProto: a member named __proto__, which in JS is what an object
// inherits from, doesn't compile, wherever it is named.
func TestJSRefusesProto(t *testing.T) {
	for name, src := range map[string]string{
		"field":     "type T {\n  pub __proto__: Int!\n}\n",
		"record":    "let r = {{__proto__: 1}}\n",
		"selection": "type T {\n  pub x: Int!\n}\n\nlet r = T(1).{{__proto__: x}}\n",
		"decoded":   "let r = JSON.decode(\"{}\") :: {{__proto__: Int}}!\n",
	} {
		t.Run(name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "main.dang")
			if err := os.WriteFile(file, []byte(src), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := dang.CompileJS(context.Background(), file, dang.JSOptions{})
			if err == nil || !strings.Contains(err.Error(), "named __proto__ is not supported by the JS backend") {
				t.Fatalf("want __proto__ refused, got %v", err)
			}
		})
	}
}

type conformanceLine struct {
	status, why string
}

// readConformance reads js_conformance.txt: "STATUS NAME[: WHY]" per line.
func readConformance(path string) (map[string]conformanceLine, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	lines := map[string]conformanceLine{}
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		status, rest, ok := strings.Cut(scanner.Text(), " ")
		if !ok {
			continue
		}
		name, why, _ := strings.Cut(rest, ": ")
		lines[strings.TrimSuffix(name, ":")] = conformanceLine{status, why}
	}
	return lines, scanner.Err()
}

// TestJSBindingsDev: a development build (dang build --dev) deep-freezes
// what @js bindings receive, so a binding mutating its argument throws,
// which raises a JSError; a production build hands it a copy to mutate.
func TestJSBindingsDev(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	dir := t.TempDir()
	lib, err := filepath.Abs("importjs")
	if err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(dir, lib)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"dang.toml": "[imports.Text]\npath = " + strconv.Quote(filepath.ToSlash(rel)) + "\n",
		"main.dang": `import JS
import Text

print(sortInPlace([3, 1, 2]) rescue {
  e: JSError! => "${e.name}: ${e.message}"
})
print(mapAll([1, 2]) { x => "${x}" })
`,
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		dev  bool
		want string
	}{
		{false, "[1, 2, 3]\n[\"1\", \"2\"]\n"},
		{true, "TypeError: Cannot assign to read only property '0' of object '[object Array]'\n[\"1\", \"2\"]\n"},
	} {
		js, err := dang.CompileJS(context.Background(), filepath.Join(dir, "main.dang"), dang.JSOptions{Dev: tc.dev})
		if err != nil {
			t.Fatalf("dev=%v: compiling to JS: %v", tc.dev, err)
		}
		bundle := filepath.Join(dir, "main.js")
		if err := os.WriteFile(bundle, []byte(js), 0o644); err != nil {
			t.Fatal(err)
		}
		var got, stderr bytes.Buffer
		cmd := exec.Command(node, bundle)
		cmd.Stdout, cmd.Stderr = &got, &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("dev=%v: node: %v\n%s", tc.dev, err, stderr.String())
		}
		if got.String() != tc.want {
			t.Errorf("dev=%v: got\n%s\nwant\n%s", tc.dev, got.String(), tc.want)
		}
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
