package lsp

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vito/dang/v2/pkg/dang"
	"github.com/vito/dang/v2/pkg/hm"
)

func TestFormatTypeDefinitionForHover(t *testing.T) {
	tests := []struct {
		name string
		src  string
		want string
	}{
		{
			name: "type",
			src: `"""
A person type.
"""
type Person {
  name: String!
}
`,
			want: "type Person {\n  name: String!\n}",
		},
		{
			name: "interface",
			src: `"""
A thing interface.
"""
interface Thing {
  id: String!
}
`,
			want: "interface Thing {\n  id: String!\n}",
		},
		{
			name: "inferred variance",
			src: `"""
A checked cell.
"""
type Cell[a, b, +c, =d] {
  value: a
  &validate(x: a): Boolean!
  other: b
  marked: c
  pinned: d
}
`,
			want: "type Cell[a, +b, +c, =d] {\n" +
				"  value: a\n  &validate(x: a): Boolean!\n  other: b\n  marked: c\n  pinned: d\n}\n\n" +
				"// invariant in a: `value` produces it and `validate` consumes it\n" +
				"// covariant in b: `other` produces it",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			parsed, err := dang.Parse("hover.dang", []byte(tt.src))
			if err != nil {
				t.Fatalf("parse: %v", err)
			}

			mod := parsed.(*dang.FileBlock)
			if _, err := mod.Infer(context.Background(), dang.NewPreludeTypeScope(""), hm.NewSimpleFresher()); err != nil {
				t.Fatalf("infer: %v", err)
			}
			name, _, _ := strings.Cut(strings.Fields(tt.want)[1], "[")
			codeBlock, docString := formatTypeDefinitionForHover(nil, mod.Forms[0], name)

			if codeBlock != tt.want {
				t.Fatalf("code block:\n%s\nwant:\n%s", codeBlock, tt.want)
			}
			if docString == "" {
				t.Fatalf("expected doc string")
			}
			if strings.Contains(codeBlock, docString) {
				t.Fatalf("code block should not contain top-level doc string: %q", codeBlock)
			}
		})
	}
}

func TestFormatPublicTypeShape(t *testing.T) {
	iface := dang.NewType("Thing", dang.InterfaceKind)
	iface.SetTypeDocString("A GraphQL-loaded interface.")
	iface.Add("id", hm.NewScheme(nil, hm.NewFnType(
		dang.NewRecordType(""),
		hm.NonNullType{Type: dang.StringType},
	)))
	iface.SetVisibility("id", dang.PublicVisibility)
	iface.SetDocString("id", "The stable ID.")

	argRecord := dang.NewRecordType("", dang.Keyed[*hm.Scheme]{
		Key:   "limit",
		Value: hm.NewScheme(nil, dang.IntType),
	})
	iface.Add("items", hm.NewScheme(nil, hm.NewFnType(
		argRecord,
		hm.NonNullType{Type: dang.GraphQLListType{Type: hm.NonNullType{Type: dang.StringType}}},
	)))
	iface.SetVisibility("items", dang.PublicVisibility)

	codeBlock := dang.FormatPublicTypeShape(iface)
	docString := iface.GetTypeDocString()
	want := `interface Thing {
  """
  The stable ID.
  """
  id: String!
  items(limit: Int): [String!]!
}`
	if codeBlock != want {
		t.Fatalf("code block:\n%s\nwant:\n%s", codeBlock, want)
	}
	if docString != "A GraphQL-loaded interface." {
		t.Fatalf("doc string = %q", docString)
	}
}

func TestFormatPublicTypeShapeShowsBounds(t *testing.T) {
	box := dang.NewType("Box", dang.ObjectKind)
	k := hm.NonNullType{Type: dang.OrderedVar('k')}
	box.Add("larger", hm.NewScheme(nil, hm.NewFnType(
		dang.NewRecordType("",
			dang.Keyed[*hm.Scheme]{Key: "x", Value: hm.NewScheme(nil, k)},
			dang.Keyed[*hm.Scheme]{Key: "y", Value: hm.NewScheme(nil, k)},
		),
		k,
	)))
	box.SetVisibility("larger", dang.PublicVisibility)

	codeBlock := dang.FormatPublicTypeShape(box)
	if !strings.Contains(codeBlock, "larger[k: Ordered](x: k!, y: k!): k!") {
		t.Fatalf("code block does not show the bound:\n%s", codeBlock)
	}
}

func TestFormatNamedTypeForHoverUsesTypeScope(t *testing.T) {
	iface := dang.NewType("Thing", dang.InterfaceKind)
	iface.SetTypeDocString("Loaded from GraphQL.")
	iface.Add("id", hm.NewScheme(nil, hm.NewFnType(
		dang.NewRecordType(""),
		hm.NonNullType{Type: dang.StringType},
	)))
	iface.SetVisibility("id", dang.PublicVisibility)

	env := dang.NewPreludeTypeScope("")
	env.AddObject("Thing", iface)
	f := &File{TypeScope: env}

	codeBlock, docString := formatNamedTypeForHover(f, Position{}, "Thing")
	if !strings.Contains(codeBlock, "interface Thing {") || !strings.Contains(codeBlock, "id: String!") {
		t.Fatalf("unexpected code block: %q", codeBlock)
	}
	if docString != "Loaded from GraphQL." {
		t.Fatalf("doc string = %q", docString)
	}
}

func TestFormatNamedTypeForHoverDecoded(t *testing.T) {
	f := &File{TypeScope: dang.NewPreludeTypeScope("")}

	codeBlock, docString := formatNamedTypeForHover(f, Position{}, "Decoded")
	if codeBlock != "Decoded" {
		t.Fatalf("unexpected code block: %q", codeBlock)
	}
	if docString != dang.PreludeTypeDoc("Decoded") || docString == "" {
		t.Fatalf("doc string = %q", docString)
	}
}

func TestFormatNamedTypeForHoverResolvesQualifiedType(t *testing.T) {
	imported := dang.NewType("ServerInfo", dang.ObjectKind)
	imported.SetTypeDocString("Imported GraphQL type.")
	imported.Add("version", hm.NewScheme(nil, hm.NewFnType(
		dang.NewRecordType(""),
		hm.NonNullType{Type: dang.StringType},
	)))
	imported.SetVisibility("version", dang.PublicVisibility)

	local := dang.NewType("ServerInfo", dang.ObjectKind)
	local.Add("localOnly", hm.NewScheme(nil, hm.NonNullType{Type: dang.IntType}))
	local.SetVisibility("localOnly", dang.PublicVisibility)

	testTypeScope := dang.NewPreludeTypeScope("Test")
	testTypeScope.AddObject("ServerInfo", imported)

	preludeTypeScope := dang.NewPreludeTypeScope("")
	preludeTypeScope.AddObject("Test", testTypeScope)
	preludeTypeScope.AddObject("ServerInfo", local)

	text := "let info: Test.ServerInfo! = null"
	pos := Position{Line: 0, Character: strings.Index(text, "ServerInfo")}
	f := &File{Text: text, TypeScope: preludeTypeScope}

	codeBlock, docString := formatNamedTypeForHover(f, pos, "ServerInfo")
	if !strings.Contains(codeBlock, "version: String!") {
		t.Fatalf("expected imported type, got: %q", codeBlock)
	}
	if strings.Contains(codeBlock, "localOnly") {
		t.Fatalf("qualified hover resolved local shadow: %q", codeBlock)
	}
	if docString != "Imported GraphQL type." {
		t.Fatalf("doc string = %q", docString)
	}
}

func TestFormatNamedTypeForHoverFromGraphQLImport(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join("testdata", "hover.dang")
	absPath, err := filepath.Abs(path)
	if err != nil {
		t.Fatalf("abs path: %v", err)
	}
	textBytes, err := os.ReadFile(absPath)
	if err != nil {
		t.Fatalf("read hover fixture: %v", err)
	}
	text := string(textBytes)

	h := NewHandler(ctx)
	uri := toURI(absPath)
	if err := h.openFile(uri, "dang", 1); err != nil {
		t.Fatalf("open file: %v", err)
	}
	version := 1
	if err := h.updateFile(ctx, uri, text, &version); err != nil {
		t.Fatalf("update file: %v", err)
	}

	f := h.waitForFile(uri)
	lineIdx := -1
	for i, line := range strings.Split(text, "\n") {
		if strings.Contains(line, "info: ServerInfo!") {
			lineIdx = i
			break
		}
	}
	if lineIdx < 0 {
		t.Fatalf("fixture missing ServerInfo annotation")
	}
	line := strings.Split(text, "\n")[lineIdx]
	pos := Position{Line: lineIdx, Character: strings.Index(line, "ServerInfo")}

	codeBlock, _ := formatNamedTypeForHover(f, pos, "ServerInfo")
	if !strings.Contains(codeBlock, "type ServerInfo {") || !strings.Contains(codeBlock, "version: String!") {
		t.Fatalf("unexpected code block: %q", codeBlock)
	}
}

func TestHoverResultWithDocBelow(t *testing.T) {
	h := &langHandler{}
	res, err := h.hoverResultWithDocBelow("A thing interface.", "interface Thing {\n  id: String!\n}")
	if err != nil {
		t.Fatalf("hover result: %v", err)
	}

	hover := res.(*Hover)
	contents := hover.Contents.(MarkupContent)
	want := "```dang\ninterface Thing {\n  id: String!\n}\n```\n\n---\n\nA thing interface."
	if contents.Value != want {
		t.Fatalf("hover markdown:\n%s\nwant:\n%s", contents.Value, want)
	}
}
