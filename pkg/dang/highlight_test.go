//go:build !js && !dang_nowasm

package dang

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// classOf returns the class covering the first rune of needle within source,
// or "" if needle isn't found / isn't styled. Used to assert highlighting
// without pinning exact span boundaries.
func classOf(t *testing.T, source, needle string) string {
	t.Helper()
	idx := runeIndex(source, needle)
	require.GreaterOrEqual(t, idx, 0, "needle %q not found in %q", needle, source)
	for _, sp := range Highlight(source) {
		if idx >= sp.Start && idx < sp.End {
			return sp.Class
		}
	}
	return ""
}

func runeIndex(source, needle string) int {
	runes := []rune(source)
	nr := []rune(needle)
	for i := 0; i+len(nr) <= len(runes); i++ {
		if string(runes[i:i+len(nr)]) == needle {
			return i
		}
	}
	return -1
}

func TestHighlightClasses(t *testing.T) {
	src := `let x = 42
let s = "hello"
# a comment
let c: Container = null`

	assert.Equal(t, ClassKeyword, classOf(t, src, "let"))
	assert.Equal(t, ClassNumber, classOf(t, src, "42"))
	assert.Equal(t, ClassString, classOf(t, src, `"hello"`))
	assert.Equal(t, ClassComment, classOf(t, src, "# a comment"))
	// Capitalized names in type position are types (in expression position
	// they're variables — matching the editors and docs).
	assert.Equal(t, ClassType, classOf(t, src, "Container"))
	assert.Equal(t, ClassOperator, classOf(t, src, "="))
}

// styledRuns renders source's highlighting as one "class text" string per
// span, leaving out punctuation.
func styledRuns(source string) []string {
	runes := []rune(source)
	var runs []string
	for _, sp := range Highlight(source) {
		if sp.Class != ClassPunct {
			runs = append(runs, sp.Class+" "+string(runes[sp.Start:sp.End]))
		}
	}
	return runs
}

func TestHighlightDang26(t *testing.T) {
	for _, tc := range []struct {
		name, source string
		want         []string
	}{
		{
			"extend type",
			"extend type Lib.Bag[a: Numeric!] { sum: a { items.sum } }",
			[]string{
				"keyword extend", "keyword type", "type Lib", "type Bag",
				"type a", "type Numeric", "operator !",
				"function sum", "type a", "variable items", "function sum",
			},
		},
		{
			"extend type with an instance",
			"extend type Bag[String!] { n: Int! { 1 } }",
			[]string{
				"keyword extend", "keyword type", "type Bag", "type String", "operator !",
				"function n", "type Int", "operator !", "number 1",
			},
		},
		{"extend as a variable", "let extend = 1", []string{"keyword let", "function extend", "operator =", "number 1"}},
		{"extend as a call", "extend(extend: 1)", []string{"function extend", "property extend", "number 1"}},
		{"extend as a member", "plan.extend", []string{"variable plan", "function extend"}},
		{"extend above a type", "extend\ntype Plan {}", []string{"variable extend", "keyword type", "type Plan"}},
		{
			"variance marks and a block field",
			"type Step[+a, -b, =c] { &run(input: b, last: a?): [a!]! }",
			[]string{
				"keyword type", "type Step",
				"operator +", "type a", "operator -", "type b", "operator =", "type c",
				"operator &", "function run", "variable input", "type b", "variable last", "type a?",
				"type a", "operator !", "operator !",
			},
		},
		{
			"fragments",
			"fragment Bits on User {{ name, ...Other }}",
			[]string{"keyword fragment", "type Bits", "keyword on", "type User", "property name", "type Other"},
		},
		{
			"effects",
			"work: Int! emits Log! { emit Log(1) }",
			[]string{
				"function work", "type Int", "operator !", "keyword emits", "type Log", "operator !",
				"keyword emit", "function Log", "number 1",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, styledRuns(tc.source))
		})
	}
}

func TestHighlightSpansSortedNonOverlapping(t *testing.T) {
	spans := Highlight(`let greeting = "hi"`)
	require.NotEmpty(t, spans)
	prevEnd := 0
	for _, sp := range spans {
		assert.GreaterOrEqual(t, sp.Start, prevEnd, "spans overlap or unsorted: %+v", spans)
		assert.Less(t, sp.Start, sp.End, "empty span")
		assert.NotEmpty(t, sp.Class)
		prevEnd = sp.End
	}
}

func TestHighlightUnicodeRuneOffsets(t *testing.T) {
	// A multibyte rune before a keyword must not shift the keyword's span:
	// offsets are in runes, not bytes.
	src := "\"café\"\nlet x = 1"
	assert.Equal(t, ClassKeyword, classOf(t, src, "let"))
	assert.Equal(t, ClassString, classOf(t, src, `"café"`))
}

func TestHighlightEmptyAndPlain(t *testing.T) {
	assert.Empty(t, Highlight(""))
}
