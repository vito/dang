package main

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/vito/dang/v2/pkg/dang"
)

func TestTypeCommandShowsBounds(t *testing.T) {
	typeScope, _ := dang.BuildScopesFromImports("", nil)
	r := &replComponent{ctx: context.Background(), typeScope: typeScope}

	typeOf := func(expr string) string {
		e := newReplEntry(":type " + expr)
		r.typeCommand(e, []string{expr})
		return e.logs.String()
	}

	require.Contains(t, typeOf("[].sum"), "Type: [a: Numeric] a!")
	require.Contains(t, typeOf("[].sort"), "Type: [a: Ordered] [a!]!")

	// A selection instantiates the method's variables; its signature still
	// shows their bounds.
	sorted := typeOf("[1].sort")
	require.Contains(t, sorted, "Type: [Int!]!")
	require.Contains(t, sorted, "Method: List[a: Ordered!].sort(descending: Boolean = false): [a]!")
	require.Contains(t, typeOf("[1.5].sum"), "Method: List[a: Numeric!].sum: a")
	require.NotContains(t, typeOf(`["a"].length`), "Method:")

	require.NotContains(t, typeOf("[]"), "forall")
}

func TestTypeCommandShowsVariance(t *testing.T) {
	s := newTestReplSession(t)
	enter := func(src string) {
		t.Helper()
		_, err := s.enter(src)
		require.NoError(t, err)
	}
	enter("type Box[a] { value: a }")
	enter("type Wrap[a, b] { box: Box[a]! }")

	r := &replComponent{ctx: context.Background(), typeScope: s.typeScope}
	typeOf := func(expr string) string {
		e := newReplEntry(":type " + expr)
		r.typeCommand(e, []string{expr})
		return e.logs.String()
	}
	require.Contains(t, typeOf("Box"), "Variance: covariant in a: `value` produces it")
	require.Contains(t, typeOf("Wrap"), "Variance: covariant in a: `box` produces it")
	require.Contains(t, typeOf("Wrap"), "Variance: invariant in b: nothing it holds uses it")

	// Declaring Box again declares another type: what was made of the first
	// is as it was, and what is made of the second varies as that does.
	enter("type Box[a] { value: a\n &check(x: a): Boolean! }")
	enter("type Rewrap[a] { box: Box[a]! }")
	require.Contains(t, typeOf("Box"), "Variance: invariant in a: `value` produces it and `check` consumes it")
	require.Contains(t, typeOf("Wrap"), "Variance: covariant in a: `box` produces it")
	require.Contains(t, typeOf("Rewrap"), "Variance: invariant in a: `box` holds it in Box[a], which is invariant in a")

	enter("type Pinned[=a, +b] { value: a\n other: b }")
	require.Contains(t, typeOf("Pinned"), "Variance: invariant in a: declared =a")
	require.Contains(t, typeOf("Pinned"), "Variance: covariant in b: declared +b")
}

func TestTypeCommandShowsWeakBounds(t *testing.T) {
	s := newTestReplSession(t)
	_, err := s.enter("let xs = []")
	require.NoError(t, err)
	_, err = s.enter("let total = xs.sum")
	require.ErrorContains(t, err, "Int or Float")
	_, err = s.enter("let ys = []")
	require.NoError(t, err)
	_, err = s.enter("let sorted = ys.sort")
	require.NoError(t, err)

	r := &replComponent{ctx: context.Background(), typeScope: s.typeScope}
	typeOf := func(expr string) string {
		e := newReplEntry(":type " + expr)
		r.typeCommand(e, []string{expr})
		return e.logs.String()
	}
	// Sorting, unlike summing, can leave the element type open.
	require.Contains(t, typeOf("ys"), "Ordered")
	require.Contains(t, typeOf("{{x: ys}}"), "Ordered")
	// The binding's scheme reads the same as its type, so it isn't repeated.
	require.NotContains(t, typeOf("ys"), "Scheme:")
}
