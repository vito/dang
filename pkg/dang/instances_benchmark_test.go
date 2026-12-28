package dang

import "testing"

// BenchmarkGenericObjects makes, copies and calls objects of a generic type,
// which keep the instance they were made as, next to ones of a plain type.
func BenchmarkGenericObjects(b *testing.B) {
	const types = `
interface Getter[a] {
  get(n: Int!): a
}

type Box[a] implements Getter[a] {
  item: a

  get(n: Int!): a { item }
  set(x: a): Box[a]! { self.item = x; self }
}

type Plain {
  item: Int!

  get(n: Int!): Int! { item }
  set(x: Int!): Plain! { self.item = x; self }
}

let box = Box(1)
let getter: Getter[Int!]! = box
let plain = Plain(1)
let ns = [1, 2, 3, 4, 5, 6, 7, 8, 9, 10]

wrap[a](x: a): Box[a]! { Box(x) }

`
	for _, bc := range []struct{ name, src string }{
		{"construct/plain", `ns.map { n => Plain(n) }.length`},
		{"construct/generic", `ns.map { n => Box(n) }.length`},
		{"construct/generic-body", `ns.map { n => wrap(n) }.length`},
		{"write/plain", `ns.map { n => plain.set(n) }.length`},
		{"write/generic", `ns.map { n => box.set(n) }.length`},
		{"call/plain", `ns.map { n => plain.get(n) }.length`},
		{"call/generic", `ns.map { n => box.get(n) }.length`},
		{"call/interface", `ns.map { n => getter.get(n) }.length`},
		{"match", `ns.map { n => case (getter) {
  b: Box[Int!]! => 1
  else => 0
} }.length`},
	} {
		b.Run(bc.name, func(b *testing.B) {
			ctx, scope, node := prepareScopeChainProgram(b, types+bc.src)
			b.ReportAllocs()
			for b.Loop() {
				if _, err := EvalNode(ctx, scope, node); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
