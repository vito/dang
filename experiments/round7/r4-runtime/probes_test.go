package tests

// Round 7 probes (r4-runtime): programs run by the interpreter and compiled
// to JS and run under node; each one's outputs are compared line by line.
// Not part of the suite: copy into tests/ to run (TestRound7Probes). Copy
// agree_test.go and node_order_test.go into pkg/dang the same way.

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/vito/dang/v2/pkg/dang"
	"github.com/vito/dang/v2/pkg/ioctx"
)

var r7Programs = map[string]string{
	"aliasing": `let xs = [1, 2, 3]
let ys = xs
ys[0] = 9
print(xs)
print(ys)
let m = ["a": 1]
let n = m
n["b"] = 2
n["a"] += 10
print(m)
print(n)
let bump(l: [Int!]!): [Int!]! {
  l[0] = 100
  l
}
let ws = [1, 2]
print(bump(ws))
print(ws)
let nested = [[1], [2]]
let alias = nested
alias[0][0] = 7
print(nested)
print(alias)
type P {
  pub xs: [Int!]! = [1]
}
let p = P()
let q = p
q.xs[0] = 5
print(p.xs)
print(q.xs)
let r = {{a: [1, 2]}}
let s = r
s.a[1] = 9
print(r)
print(s)
let grow = [1]
let snap = grow
grow += [2]
print(snap)
print([3, 1, 2].findIndex { x => x == 2 })
print([3, 1, 2].findIndex { x => x == 7 })
`,
	"strings": `print("é🎉".length)
print("🎉a".truncate(1))
print("é".center(5) + "|")
print("é".toBase64)
print("a🎉b".split(""))
print("héllo wörld".matchAll(Regexp("\\w+")).map { m => m.string })
print("ab".replaceMatches(Regexp("(?P<x>a)"), "[$x]"))
print("aaa".replaceMatches(Regexp("a*"), "-"))
print("x".containsMatch(Regexp("(?i)X")))
print("a\nb".matchAll(Regexp("^b")).length)
print("é".toUpper + "ß".toUpper)
print(["b", "a", "É", "e"].sort)
print("é🎉x".match(Regexp("x"))!.start)
print("é🎉x".match(Regexp("x"))!.end)
print(" é ".trim(" "))
print("a1b22".replaceMatches(Regexp("[0-9]+"), "<$0>"))
print("a.b".split(".", limit: 1))
print("ab".padLeft(4) + "|")
print("abc".replaceMatches(Regexp(""), "-"))
print("a,b,,c".splitMatches(Regexp(",*")))
print("xay".replaceMatches(Regexp("a|"), "-"))
print("é".matchAll(Regexp(".")).length)
print("aXbX".rewriteMatches(Regexp("X*")) { m => "[" + m.string + "]" })
print("$1".replaceMatches(Regexp("(1)"), "$$"))
print("ab".replaceMatches(Regexp("(a)(b)"), "$2$1$3"))
`,
	"regexp syntax": `print("aaa".match(Regexp("(?U)a+"))!.string)
print("a b".splitMatches(Regexp("\\s")).length)
print("a\u00a0b".splitMatches(Regexp("\\s")).length)
print("a1:b".matchAll(Regexp("[[:^digit:]]+")).map { m => m.string })
print("ab-12".matchAll(Regexp("[[:alpha:][:digit:]]+")).map { m => m.string })
print("café x".matchAll(Regexp("\\b\\w+\\b")).map { m => m.string })
print("ab".replaceMatches(Regexp("(a)"), "$1x"))
print("a\nb".matchAll(Regexp("(?m)^\\w")).length)
print("A".containsMatch(Regexp("(?i)a")))
print("x.y".matchAll(Regexp("\\Q.\\E")).length)
`,
	"floats": `print(0.1 + 0.2)
print(1.0e21)
print(1.0e-7)
print(100000000000000000000.0)
print(2.0 * 3)
print([1.5, 2.0].reduce(0.0) { a, x => a + x })
print(toString(-0.0))
print(7 % -2)
print(-7 % -2)
print(10 / 3 * 3)
`,
	"effects": `type Log {
  msg: String!
}

work(n: Int!): Int! emits Log {
  emit Log("start ${n}")
  if (n > 0) {
    let inner = collect Log! { work(n - 1) }
    emit Log("inner ${inner.length}")
  }
  n
}

print(collect Log! { work(2) }.map { l => l.msg })

guarded(): String! emits Log {
  {
    emit Log("x")
    "not reached"
  } rescue {
    e: Error! => "caught: " + e.message
  }
}

print(guarded() handle {
  l: Log! => raise "from clause"
})

type Tick {
  n: Int!
}

relay(n: Int!): Int! emits Tick {
  let got = work(n) handle {
    l: Log! => emit Tick(l.msg.length)
  }
  got
}

print(collect Tick! { relay(1) }.map { t => t.n })

rec(n: Int!): Int! emits Log {
  if (n == 0) {
    emit Log("bottom")
    0
  } else {
    let seen: [String!]! = []
    let r = rec(n - 1) handle {
      l: Log! => seen += ["${n}:${l.msg}"]
    }
    emit Log(seen.join(","))
    r + 1
  }
}

print(collect Log! { rec(3) }.map { l => l.msg })
`,
	"negative_int_division": `print(-7 / 2)
print((-7) / 2)
let a = -7
print(a / 2)
print(-a / 2)
print((0 - 7) / 2)
print(-7 % 2)
print(7 / -2)
let xs = [1, 2, 3]
print(-xs.length / 2)
let big = 9007199254740991
print((toString(-big - 5)) rescue {
  e: Error! => "raised: ${e.message}"
})
`,
	"nonlocal_return": `let f(n: Int!, &blk: String!): String! {
  if (n == 0) {
    blk
    "inner fell through"
  } else {
    let r = f(n - 1) { return "returned from f(${n})" }
    "f(${n}) continued after inner gave: ${r}"
  }
}

print(f(1) { "top" })
`,
	"nonlocal_break": `let h(n: Int!, &blk(x: Int!): Int!): String! {
  if (n == 0) {
    blk(1)
    "h(0) fell through"
  } else {
    let r = h(n - 1) { y =>
      if (n == 1) { blk(y) } else { break "broke out of the h(${n - 1}) call" }
    }
    "h(${n}) saw: ${r}"
  }
}

print(h(2) { x => x })
`,
	"erased_floats": `let show[a](x: a!): String! { toString(x) }

print(show(2.0))
print(show([2.0, 3.5]))

let id[a](x: a!): a! { x }

print(id(2.0))
print("${id(4.0)}")

let m = ["a": 2.0, "b": 1.5]
print(m)
print([[1.0, 2.0], [3.0]])
print({{a: 2.0, b: [1.0]}})

type P {
  x: Float!
  ys: [[Float!]!]! = [[1.0]]
  z: Float = 4.0
}

print(P(2.0))

let half[a: Numeric](x: a!): a! { x / 2 }

print(half(7))
print(half(8))

let xs: [Float!]! = [1.0, 2.0]
print(xs.map { x => x * 2 })
print(xs.reduce(0.0) { acc, x => acc + x })
let total = xs.reduce(0.0) { acc, x => acc + x }
print(total)
print([1, 2, 3].map { x => x * 1.0 })
let pair = {{n: 1, f: xs[0]}}
print(pair)
print(JSON.encode({{f: 2.0, g: xs}}))
`,
	"generic floats": `let wrap[a](x: a!): [a!]! { [x] }
print(wrap(2.0))
print(wrap([2.0]))
let pick[a](xs: [a!]!): a! { xs[0]! }
print(pick([[1.0, 2.0]]))
type Box[a] {
  pub v: a!
}
print(Box(1.0).v)
print(Box([1.0]).v)
print(toString(Box([[1.0]]).v))
let grid: [[Float!]!]! = [[1.0, 2.5], [3.0]]
print(grid)
print(grid.map { row => row.map { x => x } })
print(grid[1])
`,
	"case floats": `let describe(x: Float!): String! {
  let v: Float! = x
  "${v}"
}
print(describe(2.0))
print(["k": [1.0, 2.0]])
print({{ok: [[1.0]]}})
`,
}

func TestRound7Probes(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	type prog struct{ name, path string }
	var progs []prog
	tmp := t.TempDir()
	var names []string
	for name := range r7Programs {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		dir := filepath.Join(tmp, strings.ReplaceAll(name, " ", "_"))
		os.MkdirAll(dir, 0o755)
		p := filepath.Join(dir, "main.dang")
		os.WriteFile(p, []byte(r7Programs[name]), 0o644)
		progs = append(progs, prog{name, p})
	}
	for _, p := range progs {
		ctx := context.Background()
		var want bytes.Buffer
		ierr := dang.RunFile(ioctx.StdoutToContext(ctx, &want), p.path, false)
		interp := want.String()
		if ierr != nil {
			interp += "ERROR: " + firstLine(ierr.Error())
		}
		var js string
		code, err := dang.CompileJS(ctx, p.path, dang.JSOptions{})
		if err != nil {
			js = "COMPILE ERROR: " + firstLine(err.Error())
		} else {
			bundle := filepath.Join(tmp, strings.ReplaceAll(p.name, " ", "_")+".js")
			os.WriteFile(bundle, []byte(code), 0o644)
			var out, stderr bytes.Buffer
			cmd := exec.Command(node, bundle)
			cmd.Stdout, cmd.Stderr = &out, &stderr
			rerr := cmd.Run()
			js = out.String()
			if rerr != nil {
				msg := firstLine(stderr.String())
				for _, l := range strings.Split(stderr.String(), "\n") {
					if strings.Contains(l, "rror") {
						msg = strings.TrimSpace(l)
						break
					}
				}
				js += "ERROR: " + msg
			}
		}
		if interp == js {
			t.Logf("=== %s: agree\n%s", p.name, interp)
			continue
		}
		il := strings.Split(interp, "\n")
		jl := strings.Split(js, "\n")
		var b strings.Builder
		for i := 0; i < len(il) || i < len(jl); i++ {
			var a, c string
			if i < len(il) {
				a = il[i]
			}
			if i < len(jl) {
				c = jl[i]
			}
			if a == c {
				b.WriteString("    " + a + "\n")
			} else {
				b.WriteString("  I " + a + "\n  J " + c + "\n")
			}
		}
		t.Logf("=== %s: DIFFER\n%s", p.name, b.String())
	}
	t.Error("probe report")
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	for _, l := range strings.Split(s, "\n") {
		if strings.TrimSpace(l) != "" && !strings.Contains(l, "node:internal") {
			return l
		}
	}
	return s
}
