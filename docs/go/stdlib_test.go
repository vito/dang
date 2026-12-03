package dangdocs

import (
	"maps"
	"slices"
	"testing"

	"github.com/vito/booklit"
	"github.com/vito/dang/v2/pkg/dang"
)

func TestReplacementTag(t *testing.T) {
	cases := map[string]string{
		"JSON.encode":     "stdlib-JSON-encode",
		"JSON.decode":     "stdlib-JSON-decode",
		"YAML.decode":     "stdlib-YAML-decode",
		"String.toBase64": "stdlib-String-toBase64",
		"loop":            "stdlib-fn-loop", // bare name => top-level function card
	}
	for replacement, want := range cases {
		if got := replacementTag(replacement); got != want {
			t.Errorf("replacementTag(%q) = %q, want %q", replacement, got, want)
		}
	}
}

// A prelude type's cards cover its fields and its statics, not only its
// methods: LocalDateTime's dateTime, and DateTime.fromUnixMs and DateTime.day.
func TestPreludeDefsCoverFieldsAndStatics(t *testing.T) {
	signatures := func(defs []dang.BuiltinDef) map[string]dang.BuiltinDef {
		bySig := map[string]dang.BuiltinDef{}
		for _, d := range defs {
			bySig[signature(d, "")] = d
		}
		return bySig
	}
	timeType, ok := preludeTypeByName("DateTime")
	if !ok {
		t.Fatal("no prelude DateTime")
	}
	localType, ok := preludeTypeByName("LocalDateTime")
	if !ok {
		t.Fatal("no prelude LocalDateTime")
	}
	for _, tc := range []struct {
		defs []dang.BuiltinDef
		want []string
	}{
		{preludeMemberDefs(timeType), []string{"unixMs: Int!", "add(ms: Int!): DateTime!"}},
		{preludeMemberDefs(localType), []string{"dateTime: DateTime!", "offsetMinutes: Int!", "dayKey: String!"}},
		{preludeStaticDefs(timeType), []string{"fromUnixMs(ms: Int!): DateTime!", "day: Int!"}},
	} {
		got := signatures(tc.defs)
		for _, sig := range tc.want {
			d, ok := got[sig]
			if !ok {
				t.Errorf("no card %q among %v", sig, slices.Collect(maps.Keys(got)))
				continue
			}
			if d.Doc == "" || d.Example == "" {
				t.Errorf("card %q has no description or example", sig)
			}
		}
	}
}

func TestDeprecatedBadgeLinksReplacement(t *testing.T) {
	var p Plugin

	// With a replacement, the badge appends a reference to the replacement's card.
	badge := p.deprecatedBadge("JSON.encode")
	seq, ok := badge.(booklit.Sequence)
	if !ok {
		t.Fatalf("expected a Sequence, got %T", badge)
	}
	var ref *booklit.Reference
	for _, c := range seq {
		if r, isRef := c.(*booklit.Reference); isRef {
			ref = r
		}
	}
	if ref == nil {
		t.Fatalf("badge has no reference to the replacement: %#v", seq)
	}
	if ref.TagName != "stdlib-JSON-encode" {
		t.Errorf("reference tag = %q, want %q", ref.TagName, "stdlib-JSON-encode")
	}
	if ref.Content.String() != "JSON.encode" {
		t.Errorf("reference display = %q, want %q", ref.Content.String(), "JSON.encode")
	}

	// Without a replacement, it is just the plain marker — no link.
	bare := p.deprecatedBadge("")
	bareSeq, ok := bare.(booklit.Sequence)
	if !ok {
		t.Fatalf("expected a Sequence, got %T", bare)
	}
	for _, c := range bareSeq {
		if _, isRef := c.(*booklit.Reference); isRef {
			t.Errorf("badge with no replacement should not contain a reference: %#v", bareSeq)
		}
	}
	if bareSeq.String() != "@deprecated" {
		t.Errorf("bare badge = %q, want %q", bareSeq.String(), "@deprecated")
	}
}
