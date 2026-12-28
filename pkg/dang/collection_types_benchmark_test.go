package dang

import (
	"context"
	"strings"
	"testing"

	"github.com/vito/dang/v2/pkg/hm"
)

const collectionProgram = `
type CollectionsN {
  names: [String!]! = []
  byName: Map[[Int!]!]! = [:]

  add(name: String!, n: Int!): CollectionsN! {
    names += [name]
    byName = byName.with(name, (byName[name] ?? []) + [n])
    self
  }

  total: Int! {
    byName.values.flatMap { ns => ns.filter { n => n > 0 } }.reduce(0) { sum, n => sum + n }
  }

  grouped: Map[[String!]!]! { names.sort.groupBy { n => n.trimSpace } }
}
`

// BenchmarkInferCollections checks declarations made mostly of lists and maps.
func BenchmarkInferCollections(b *testing.B) {
	var src strings.Builder
	for _, n := range "ABCDEFGHIJ" {
		src.WriteString(strings.ReplaceAll(collectionProgram, "CollectionsN", "Collections"+string(n)))
	}
	b.ReportAllocs()
	for b.Loop() {
		b.StopTimer()
		parsed, err := ParseWithRecovery("collections", []byte(src.String()))
		if err != nil {
			b.Fatal(err)
		}
		scope, _ := BuildScopesFromImports("", nil)
		b.StartTimer()
		if _, err := InferFormsWithPhases(context.Background(), parsed.(*FileBlock).Forms, scope, hm.NewSimpleFresher()); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkAssignNestedLists relates two equal list types, five deep.
func BenchmarkAssignNestedLists(b *testing.B) {
	nested := func(t hm.Type) hm.Type {
		for range 5 {
			t = NonNull(ListOf(t))
		}
		return t
	}
	have, want := nested(NonNull(StringType)), nested(StringType)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := hm.Assignable(have, want); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkListValueType reads the type of a list value.
func BenchmarkListValueType(b *testing.B) {
	var list Value = ListValue{ElemType: NonNull(StringType)}
	b.ReportAllocs()
	for b.Loop() {
		if list.Type() == nil {
			b.Fatal("no type")
		}
	}
}
