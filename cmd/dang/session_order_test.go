package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/vito/dang/v2/pkg/dang"
)

// sessionPaths are the ways an interactive session runs its entries: at the
// REPL, which binds them all in one frame, and as LoadDir snippets, each in a
// frame of its own over the module's.
var sessionPaths = map[string]func(t *testing.T, before string) func(string) (dang.Value, error){
	"repl": func(t *testing.T, before string) func(string) (dang.Value, error) {
		s := newTestReplSession(t)
		_, err := s.enter(before)
		require.NoError(t, err)
		return s.enter
	},
	"snippet": func(t *testing.T, before string) func(string) (dang.Value, error) {
		ctx := context.Background()
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "main.dang"), []byte(before), 0o600))
		m, err := dang.LoadDir(ctx, dir, dang.LoadOptions{})
		require.NoError(t, err)
		t.Cleanup(m.Close)
		s, err := m.NewSession(ctx)
		require.NoError(t, err)
		return func(source string) (dang.Value, error) {
			t.Helper()
			snippet, err := s.Check(ctx, "", source)
			if err != nil {
				return nil, err
			}
			v, err := snippet.Eval(ctx)
			require.NoError(t, err)
			return v, nil
		}
	},
}

// An entry runs in source order, so its initializers and statements are checked
// against what their names are bound to where they are written, not against a
// redefinition below. What an entry is accepted with must evaluate, to values
// of their static types: each read is an expression only the right type allows.
func TestSessionSourceOrder(t *testing.T) {
	// A type keeping a function it is given.
	const keep = `
type Keep {
  let &f(x: Int!): Int! = { x => x }
  store(&cb(x: Int!): Int!): Keep! { self.f = cb; self }
  call: Int! { f(1) }
}
`
	const deferred = "type T { pub v = \"x\" + \"y\" }\n"
	type read struct{ expr, want string }
	for _, tc := range []struct {
		name, before, entry string
		// Either the entry is rejected with wantErr, or it leaves reads.
		wantErr string
		reads   []read
		// rejected is a read the static types rule out.
		rejected string
	}{
		{
			name:   "above a redefinition that waits for a type",
			before: "let limit = 10",
			entry: `let width = limit
type Reader { resize(width: Int!): Int! { width } }
type Config { pub value = "a" + "b" }
let limit = Config.value`,
			reads:    []read{{"width + 1", "11"}, {`limit + "!"`, `"ab!"`}, {"Reader.resize(3)", "3"}},
			rejected: `width + "!"`,
		},
		{
			name:   "above it, and read by a type",
			before: "let limit = 10",
			entry: `let width = limit + 1
type Reader { size: Int! { width } }
type Config { pub value = 1.5 + 1.5 }
let limit = Config.value`,
			reads: []read{{"Reader.size + width", "22"}, {"limit", "3.0"}},
		},
		{
			name:   "above it, annotated with the new type",
			before: "let limit = 10",
			entry: `let width: Float! = limit + 1
type Reader { size: Float! { width } }
type Config { pub value = 1.5 + 1.5 }
let limit = Config.value`,
			wantErr: "cannot use Int! as Float!",
		},
		{
			name:     "computed redefinition",
			before:   "let n = 1",
			entry:    "let w = n\nlet n = \"x\" + \"y\"",
			reads:    []read{{"w + 1", "2"}, {`n + "!"`, `"xy!"`}},
			rejected: `w + "!"`,
		},
		{
			name:     "constant redefinition",
			before:   "let n = 1",
			entry:    "let w = n\nlet n = \"x\"",
			reads:    []read{{"w + 1", "2"}, {`n + "!"`, `"x!"`}},
			rejected: `w + "!"`,
		},
		{
			name:   "annotated redefinition",
			before: "let n = 1",
			entry:  "let w = n\nlet n: String! = \"x\" + \"y\"",
			reads:  []read{{"w + 1", "2"}, {`n + "!"`, `"xy!"`}},
		},
		{
			name:   "redefinition that waits for a type",
			before: "let n = 1",
			entry:  "let w = n\n" + deferred + "let n = T.v",
			reads:  []read{{"w + 1", "2"}, {`n + "!"`, `"xy!"`}},
		},
		{
			name:    "annotated with the new type",
			before:  "let n = 1",
			entry:   "let w: String! = n\nlet n = \"x\" + \"y\"",
			wantErr: "cannot use Int! as String!",
		},
		{
			name:    "its own name, annotated",
			before:  "let n = 1",
			entry:   "let n: String! = n",
			wantErr: "cannot use Int! as String!",
		},
		{
			name:   "its own name",
			before: "let n = 1",
			entry:  "let n = n + 1",
			reads:  []read{{"n + 1", "3"}},
		},
		{
			name:   "its own name, in a block",
			before: "let n = 1",
			entry:  "let n = [1, 2].map { x => toString(x + n) }",
			reads:  []read{{"n", `["2", "3"]`}},
		},
		{
			name:    "nothing earlier",
			before:  "let z = 1",
			entry:   "let w = n\nlet n = \"x\" + \"y\"",
			wantErr: `"n" not found: it is declared below`,
		},
		{
			name:    "nothing earlier, in a block",
			before:  "let z = 1",
			entry:   "let w = [1].map { x => x + n }\nlet n = 1 + 1",
			wantErr: `"n" not found: it is declared below`,
		},
		{
			name:    "function below",
			before:  "let z = 1",
			entry:   "let w = f(1)\nf(x: Int!): Int! { x }",
			wantErr: `"f" not found: it is declared below`,
		},
		{
			name:   "redefined function",
			before: "f(x: Int!): Int! { x }",
			entry:  "let w = f(1)\nf(x: Int!): String! { \"s\" }",
			reads:  []read{{"w + 1", "2"}, {`f(1) + "!"`, `"s!"`}},
		},
		{
			name:     "function called above one that needs an argument",
			before:   "f(v: Int = 1): Int { v }",
			entry:    "let w = f()\nlet s = \"${f}\"\nf(v: a): a { v }",
			reads:    []read{{"[w, f(2)]", "[1, 2]"}, {`s + "!"`, `"1!"`}},
			rejected: "f()",
		},
		{
			name:    "function above one that needs no argument",
			before:  "f(v: a): a { v }",
			entry:   "let w = f()\nf: Int! { 1 }",
			wantErr: `missing required argument: "v"`,
		},
		{
			name:    "function interpolated above one that needs no argument",
			before:  "f(v: a): a { v }",
			entry:   "let s = \"${f}\"\nf: Int! { 1 }",
			wantErr: "cannot interpolate f",
		},
		{
			name:     "redefined type",
			before:   "type T { pub a: Int! = 1 }",
			entry:    "let t = T\ntype T { pub b: String! = \"b\" }",
			reads:    []read{{"t.a + 1", "2"}, {`T.b + "!"`, `"b!"`}},
			rejected: "t.b",
		},
		{
			name:    "redefined type, annotated",
			before:  "type T { pub a: Int! = 1 }",
			entry:   "let t: T! = T\ntype T { pub b: String! = \"b\" }",
			wantErr: "cannot use T! as T!",
		},
		{
			name:   "swap",
			before: "let a = 1\nlet b = \"b\"",
			entry:  "let c = a\nlet a = b\nlet b = c",
			reads:  []read{{`a + "!"`, `"b!"`}, {"b + 1", "2"}},
		},
		{
			name:    "cycle",
			before:  "let z = 1",
			entry:   "let a = b\nlet b = a",
			wantErr: "circular module variable initializer",
		},
		{
			name:    "statement",
			before:  "let n = 1\nlet xs = [\"a\"]",
			entry:   "xs += [n]\nlet n = \"x\" + \"y\"",
			wantErr: "cannot use [Int!]! as [String!]!",
		},
		{
			name:   "statement of the earlier type",
			before: "let n = 1\nlet total = 0",
			entry:  "total += n\nlet n = \"x\" + \"y\"",
			reads:  []read{{"total + 1", "2"}},
		},
		{
			name:    "guard above a redefinition",
			before:  "let n: Int = 5",
			entry:   "if (n == null) { raise \"no\" }\nlet n: Int = null\nn + 1",
			wantErr: "operator addition is not defined for nullable type Int",
		},
		{
			name:   "guard with the redefinition below",
			before: "let n: Int = 5\nlet total = 0",
			entry:  "if (n == null) { raise \"no\" }\ntotal += n + 1\nlet n: Int = null",
			reads:  []read{{"total", "6"}},
		},
		{
			name:   "assigned, then declared",
			before: "let n = 1",
			entry:  "n = 5\nlet n = \"x\"",
			reads:  []read{{`n + "!"`, `"x!"`}},
		},
		{
			name:    "function run above what it reads",
			before:  "let n = 1",
			entry:   "f: String! { n }\nlet w = f\nlet n = \"x\" + \"y\"",
			wantErr: "`w`'s initializer may run the code of `f`, which reads `n` as String!, but `n` is still Int! until it is redefined (line 3)",
		},
		{
			name:    "function run by a statement",
			before:  "let n = 1",
			entry:   "f: String! { n }\nprint(f)\nlet n = \"x\" + \"y\"",
			wantErr: "this statement may run the code of `f`",
		},
		{
			name:    "method run above what it reads",
			before:  "let n = 1",
			entry:   "type T { v: String! { n } }\nlet t = T\nlet w = t.v\nlet n = \"x\" + \"y\"",
			wantErr: "may run the code of `T`, which reads `n` as String!",
		},
		{
			name:    "static above what it reads",
			before:  "let n = 1",
			entry:   "type T { self { pub a: String! = n } }\nlet n = \"x\" + \"y\"",
			wantErr: "the `self { }` block of `T` reads `n` as String!",
		},
		{
			name:    "stored function run above what it reads",
			before:  "let n = 1.5" + keep,
			entry:   "g(x: Int!): Int! { x + n }\nlet w = Keep.store(cb: &g).call\nlet n = 1 + 1",
			wantErr: "may run the code of `g`, which reads `n` as Int!",
		},
		{
			name:   "function run above, of the same type",
			before: "let n = 1",
			entry:  "f: Int! { n }\nlet w = f\nlet n = 1 + 1",
			reads:  []read{{"[w, f]", "[1, 2]"}},
		},
		{
			name:   "function run below",
			before: "let n = 1",
			entry:  "f: String! { n }\nlet n = \"x\" + \"y\"\nlet w = f",
			reads:  []read{{`w + "!"`, `"xy!"`}},
		},
		{
			name:   "earlier function run above",
			before: "let n = 1\nf: Int! { n }",
			entry:  "let w = f\nlet n = \"x\" + \"y\"\nf: String! { n }",
			reads:  []read{{"w + 1", "2"}, {`f + "!"`, `"xy!"`}},
		},
		{
			name:    "stored block",
			before:  "let n = 1" + keep,
			entry:   "let k = Keep.store { x => x + n }\nlet n = \"x\" + \"y\"",
			wantErr: "`n` is Int! here, but this code may be kept and run after `n` is redefined as String!",
		},
		{
			name:    "stored block reading its own variable's name",
			before:  "let n = 1" + keep,
			entry:   "let n = Keep.store { x => x + n }",
			wantErr: "may be kept and run after `n` is redefined as Keep!",
		},
		{
			name:    "stored block under a guard",
			before:  "let n: Int = 1" + keep,
			entry:   "if (n == null) { raise \"no\" }\nKeep.store { x => x + n }\nlet n: Int = null",
			wantErr: "may be kept and run after `n` is redefined as Int",
		},
		{
			name:    "stored block reading a builtin",
			before:  "let z = 1" + keep,
			entry:   "let k = Keep.store { x => toString(x).length }\nlet toString = 1 + 1",
			wantErr: "may be kept and run after `toString` is redefined as Int!",
		},
		{
			name:   "stored block, same type",
			before: "let n = 1" + keep,
			entry:  "let k = Keep.store { x => x + n }\nlet n = 5 + 5",
			reads:  []read{{"k.call", "11"}},
		},
		{
			name:   "stored block, nothing earlier",
			before: "let z = 1" + keep,
			entry:  "let k = Keep.store { x => x + \"${n}\".length }\nlet n = 5 + 5",
			reads:  []read{{"k.call", "3"}},
		},
		{
			name:    "block stored by a constructor",
			before:  "let n = 1\ntype Own { &f(x: Int!): Int! }",
			entry:   "let k = Own { x => x + n }\nlet n = \"x\" + \"y\"",
			wantErr: "`n` is Int! here, but this code may be kept and run after `n` is redefined as String!",
		},
		{
			name:    "default block run above what it reads",
			before:  "let n = 1",
			entry:   "type T { &v: String! = { n } }\nlet t = T\nlet w = t.v\nlet n = \"x\" + \"y\"",
			wantErr: "may run the code of `T`, which reads `n` as String!",
		},
		{
			name:   "block that isn't kept",
			before: "let n = 1",
			entry:  "let r = [1].map { x => x + n }\nlet n = \"x\" + \"y\"",
			reads:  []read{{"r", "[2]"}, {`n + "!"`, `"xy!"`}},
		},
		{
			name:    "declared twice, inferred out of order",
			before:  "let z = 1",
			entry:   "let n = \"a\" + \"b\"\nlet n = 1",
			wantErr: `"n" already defined as String!, trying to redefine as Int!`,
		},
		{
			name:    "function declared twice",
			before:  "let z = 1",
			entry:   "f: Int! { 1 }\nf: String! { \"s\" }",
			wantErr: `"f" already defined as (): Int!, trying to redefine as (): String!`,
		},
		{
			name:    "declared twice, pinned to different types",
			before:  "let z = 1",
			entry:   "let xs = []\nxs += [1]\nlet xs = []\nxs += [\"a\"]",
			wantErr: `"xs" already defined as [Int!]!, trying to redefine as [String!]!`,
		},
		{
			name:   "fragment named like an earlier value",
			before: "let Bits = 1\ntype Post { title: String! }",
			entry:  "let w = Bits + 1\nfragment Bits on Post {{title}}\nlet b: Bits! = Post(\"a\").{{...Bits}}",
			reads:  []read{{"w", "2"}, {"b.title", `"a"`}, {"Bits + 1", "2"}},
		},
		{
			name:   "enum below an annotation",
			before: "let z = 1",
			entry:  "let c: Color! = \"RED\"\nenum Color { RED }",
			reads:  []read{{"c == Color.RED", "true"}},
		},
		{
			// A later entry's handle clause may write it.
			name:    "checked before an emit",
			before:  "type Log { msg: String! }\nlet y: String = \"abc\"",
			entry:   "go: Int! emits Log! {\n  let n = 0\n  if (y != null) {\n    emit Log(\"a\")\n    n += y.length\n  }\n  n\n}",
			wantErr: "operator addition is not defined for nullable type Int",
		},
		{
			name:   "checked after an emit",
			before: "type Log { msg: String! }\nlet y: String = \"abc\"",
			entry:  "go: Int! emits Log! {\n  let n = 0\n  emit Log(\"a\")\n  if (y != null) { n += y.length }\n  n\n}",
			// A snippet writes a y of its own, which go doesn't read.
			reads: []read{{"let n = go handle { l: Log! => print(l.msg) }\nn + 1", "4"}, {"(go handle { l: Log! => y = null }) < 4", "true"}},
		},
	} {
		for path, start := range sessionPaths {
			t.Run(tc.name+"/"+path, func(t *testing.T) {
				enter := start(t, tc.before)
				_, err := enter(tc.entry)
				if tc.wantErr != "" {
					require.ErrorContains(t, err, tc.wantErr)
					return
				}
				require.NoError(t, err)
				for _, r := range tc.reads {
					v, err := enter(r.expr)
					require.NoError(t, err, r.expr)
					require.Equal(t, r.want, dang.Repr(v), r.expr)
				}
				if tc.rejected != "" {
					_, err := enter(tc.rejected)
					require.Error(t, err, tc.rejected)
				}
			})
		}
	}
}

// At the REPL, redefining a name rebinds it for the code of earlier entries
// too, which a snippet's frame doesn't. That code was checked against the old
// definition, and still runs until it is redefined itself.
func TestReplSourceOrderEarlierCode(t *testing.T) {
	for _, tc := range []struct{ name, before, entry, wantErr string }{
		{
			name:    "run between the two redefinitions",
			before:  "let n = 1\nf: Int! { n }",
			entry:   "let n = \"x\" + \"y\"\nlet w = f\nf: String! { n }",
			wantErr: "`w`'s initializer uses `f` from before this entry, which reads `n` as Int!, but `n` is redefined as String! (line 1); move the new `f` above this one",
		},
		{
			name:    "kept across them",
			before:  "let n = 1\ntype T { v: Int! { n } }",
			entry:   "let t = T\nlet n = \"x\" + \"y\"\ntype T { v: String! { n } }",
			wantErr: "`t`'s initializer uses `T` from before this entry",
		},
		{
			name:    "run between two declarations",
			before:  "let n = 1\nf: Int! { n + 1 }",
			entry:   "let n = \"a\"\nlet w = f\nlet n = 2",
			wantErr: "redefining `n` changes its type from Int! to String!, but `f`, declared earlier, still uses it",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestReplSession(t)
			_, err := s.enter(tc.before)
			require.NoError(t, err)
			_, err = s.enter(tc.entry)
			require.ErrorContains(t, err, tc.wantErr)

			// The rejected entry leaves what it redefined as it was.
			v, err := s.enter("n + 1")
			require.NoError(t, err)
			require.Equal(t, "2", dang.Repr(v))
		})
	}

	// Each declaration of a name binds it anew, for what reads it there.
	s := newTestReplSession(t)
	for _, entry := range []string{"let n = 1\nf: Int! { 1 }", "let n = \"a\"\nlet w = n\nlet n = 2.5\nf: Int! { 2 }\nlet v = f\nf: String! { \"s\" }"} {
		_, err := s.enter(entry)
		require.NoError(t, err)
	}
	for expr, want := range map[string]string{`w + "!"`: `"a!"`, "n + 1": "3.5", "v + 1": "3", `f + "!"`: `"s!"`} {
		v, err := s.enter(expr)
		require.NoError(t, err)
		require.Equal(t, want, dang.Repr(v))
	}
}
