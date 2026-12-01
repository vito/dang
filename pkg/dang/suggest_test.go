package dang

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSimilarNames(t *testing.T) {
	params := []string{"text", "href", "target", "rel", "download", "hreflang", "type", "referrerPolicy"}
	for _, tc := range []struct {
		name       string
		candidates []string
		want       []string
	}{
		// One edit for a name of up to five letters.
		{"hreff", params, []string{"href"}},
		// A transposition is one edit.
		{"txet", params, []string{"text"}},
		{"EMIAL", []string{"TEXT", "EMAIL", "PASSWORD"}, []string{"EMAIL"}},
		// Case alone is closest, whatever the name's length.
		{"HREF", params, []string{"href"}},
		// Otherwise a case change is an edit like any other.
		{"totl", []string{"TOML", "Total", "total"}, []string{"total"}},
		{"lastname", []string{"firstName", "lastName"}, []string{"lastName"}},
		{"id", []string{"ID"}, []string{"ID"}},
		// Closest first, ties in the candidates' order.
		{"typ", []string{"tip", "type", "typo", "top"}, []string{"tip", "type", "typo"}},
		{"targte", params, []string{"target"}},
		{"refererPolicy", params, []string{"referrerPolicy"}},
		// At most three.
		{"ab", []string{"AB", "aB", "Ab", "ab2"}, []string{"AB", "aB", "Ab"}},
		// Short names allow no edits, so nothing is close.
		{"ab", []string{"ac", "abc", "b"}, nil},
		{"idd", []string{"id"}, []string{"id"}},
		// Too far.
		{"xyzzy", params, nil},
		{"hreflangs", []string{"href"}, nil},
		// The name itself isn't near itself, and duplicates count once.
		{"href", []string{"href", "hrefs", "hrefs"}, []string{"hrefs"}},
		{"", params, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, similarNames(tc.name, tc.candidates))
		})
	}
}

func TestEditDistance(t *testing.T) {
	require.Equal(t, 0, EditDistance("find", "find"))
	require.Equal(t, 1, EditDistance("lenght", "length"))
	require.Equal(t, 3, EditDistance("kitten", "sitting"))
	require.Equal(t, 3, EditDistance("", "abc"))
	require.Equal(t, 3, EditDistance("abc", ""))
	require.Equal(t, 1, EditDistance("é", "e"))
}

func TestDidYouMean(t *testing.T) {
	require.Equal(t, "", didYouMean(nil))
	require.Equal(t, `did you mean "href"?`, didYouMean([]string{"href"}))
	require.Equal(t, `did you mean "a" or "b"?`, didYouMean([]string{"a", "b"}))
	require.Equal(t, `did you mean "a", "b" or "c"?`, didYouMean([]string{"a", "b", "c"}))
}

func TestUnknownArgError(t *testing.T) {
	wide := make([]string, 0, 20)
	for _, c := range "abcdefghijklmnopqrst" {
		wide = append(wide, "param"+string(c)+string(c))
	}
	for _, tc := range []struct {
		err  unknownArgError
		want string
	}{
		{
			unknownArgError{Callee: "link()", Name: "hreff", Params: []string{"text", "href", "target"}},
			`link() has no argument "hreff"; did you mean "href"?`,
		},
		{
			unknownArgError{Callee: "link()", Name: "colour", Params: []string{"text", "href", "target"}},
			`link() has no argument "colour"; its arguments are text, href and target`,
		},
		{
			unknownArgError{Callee: "Person.greet()", Name: "loud", Params: []string{"greeting"}},
			`Person.greet() has no argument "loud"; its only argument is greeting`,
		},
		{
			unknownArgError{Callee: "now()", Name: "tz", Params: nil},
			`now() takes no arguments, but was given "tz"`,
		},
		{
			unknownArgError{Callee: "xs.filter()", Name: "predicate", BlockOnly: true},
			`xs.filter() takes only a block argument, but was given "predicate"`,
		},
		{
			unknownArgError{Name: "x", Params: wide},
			`the function has no argument "x"; none of its 20 arguments is close`,
		},
	} {
		require.Equal(t, tc.want, tc.err.Error())
	}
}
