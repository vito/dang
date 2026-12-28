package dang

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/vito/dang/v2/pkg/hm"
)

// A declaration and its body in Go must agree, or the interpreter doesn't start.
func TestBindNatives(t *testing.T) {
	impl := func(context.Context, Value, Args) (Value, error) { return NullValue{}, nil }
	bodies := natives{
		"pick": {params: []string{"count"}, block: 1, impl: impl},
		"size": {impl: impl},
	}
	const (
		example = "@example(\"1\") "
		pick    = example + "pick(count: Int = 1, &block(item: a): Boolean!): [a]! { native }\n"
		size    = example + "size: Int! { native }\n"
	)
	bin := func(members string) string { return "type Bin[+a] {\n" + members + "}\n" }

	for _, tc := range []struct {
		name, src string
		// want is part of the error, or "" for none.
		want string
	}{
		{"agrees", bin(pick + size), ""},
		{"in an extension", bin(size) + "extend type Bin[a: Ordered!] { " + pick + " }", ""},

		{"without a declaration", bin(size), "Bin.pick has a body in Go but isn't declared"},
		{"without a body", bin(pick + size + example + "more: a? { native }\n"), "Bin.more: it has no body in Go"},
		{"declared twice", bin(pick + size + size), "Bin.size is declared twice"},
		{"declared twice, in an extension", bin(pick+size) + "extend type Bin[a: Ordered!] { " + size + " }", "Bin.size is declared twice"},

		{"parameter renamed", bin(strings.Replace(pick, "count:", "n:", 1) + size), "declares the parameters (n), but its body in Go reads (count)"},
		{"parameter added", bin(pick + example + "size(of: a): Int! { native }\n"), "declares the parameters (of), but its body in Go reads ()"},
		{"parameter dropped", bin(strings.Replace(pick, "count: Int = 1, ", "", 1) + size), "declares the parameters (), but its body in Go reads (count)"},
		{"block value added", bin(strings.Replace(pick, "item: a", "item: a, index: Int!", 1) + size), "its block takes 2 values, but its body in Go passes 1"},
		{"block dropped", bin(strings.Replace(pick, ", &block(item: a): Boolean!", "", 1) + size), "its block takes 0 values, but its body in Go passes 1"},
		{"block renamed", bin(strings.Replace(pick, "&block", "&f", 1) + size), "its block is &f"},
		{"block optional", bin(strings.Replace(pick, "Boolean!)", "Boolean! = null)", 1) + size), "block can't have a default"},

		{"default of another type", bin(strings.Replace(pick, "= 1", `= "1"`, 1) + size), "count: its default"},
		{"computed default", bin(strings.Replace(pick, "= 1", "= 1 + 1", 1) + size), "default must be a literal"},
		{"undeclared type variable", bin(pick + example + "size[b](of: b, or: c): Int! { native }\n"), "type variable c is not declared"},
		{"unknown bound", bin(pick + example + "size[b: Orderly](of: b): Int! { native }\n"), "unknown bound Orderly"},
		{"unknown type", bin(pick + example + "size: Integer! { native }\n"), "Integer"},

		{"body in Dang", bin(pick + example + "size: Int! { 1 }\n"), "its body must be { native }"},
		{"private", bin(pick + example + "let size: Int! { native }\n"), "can't be private"},
		{"without an example", bin(pick + "size: Int! { native }\n"), "needs an @example"},
		{"field", bin(pick + size + "items: [a]!\n"), "only methods can be declared here"},

		{"another variance", strings.Replace(bin(pick+size), "+a", "a", 1), "`type Bin[+a]`"},
		{"another parameter", "type Bin[+b] {\n" + strings.ReplaceAll(strings.ReplaceAll(pick, ": a)", ": b)"), "[a]", "[b]") + size + "}\n", "`type Bin[+a]`"},
		{"extension of one instance", bin(size) + "extend type Bin[Int!] { " + pick + " }", "not for Bin[Int!]"},
		{"extension of another type", bin(pick+size) + "extend type Bag[a!] { " + size + " }", "only Bin can be extended here"},
		{"another type", bin(pick+size) + "scalar Bag\n", "only Bin and its extensions"},
		{"no type", "extend type Bin[a!] { " + pick + size + " }", "type Bin is not declared"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := bindNatives(newCollectionType("Bin"), "bin.dang", []byte(tc.src), bodies)
			switch {
			case tc.want == "" && err != nil:
				t.Fatal(err)
			case tc.want == "" && len(got.methods) != len(bodies):
				t.Fatalf("%d methods, want %d", len(got.methods), len(bodies))
			case tc.want != "" && err == nil:
				t.Fatalf("no error, want %q", tc.want)
			case tc.want != "" && !strings.Contains(err.Error(), tc.want):
				t.Fatalf("got error:\n%s\nwant %q", err, tc.want)
			}
		})
	}
}

// collectionDecls are List and Map with the source declaring their methods.
func collectionDecls(t *testing.T) map[*Type]string {
	decls := map[*Type]string{}
	for typ, file := range map[*Type]string{ListTypeModule: "list.dang", MapTypeModule: "map.dang"} {
		src, err := preludeFS.ReadFile("prelude/collections/" + file)
		if err != nil {
			t.Fatal(err)
		}
		decls[typ] = string(src)
	}
	return decls
}

// What declares List's and Map's methods is ordinary Dang: a program that
// declares the same of a type of its own, with some body for each, gives it
// methods of the same types on the same instances.
func TestCollectionDeclarationsAreOrdinaryDang(t *testing.T) {
	header := regexp.MustCompile(`(?m)^((?:extend )?type )(?:List|Map)\[`)
	for typ, src := range collectionDecls(t) {
		t.Run(typ.Named, func(t *testing.T) {
			src := header.ReplaceAllString(src, "${1}Own[")
			// A body for them all, of whatever type is asked for.
			src += "\nlet native: r { loop { null } }\n"
			parsed, err := ParseWithRecovery("own.dang", []byte(src))
			if err != nil {
				t.Fatal(err)
			}
			scope := NewPreludeTypeScope("own")
			if _, err := InferFormsWithPhases(context.Background(), parsed.(*FileBlock).Forms, scope, hm.NewSimpleFresher()); err != nil {
				t.Fatal(err)
			}
			found, ok := scope.NamedType("Own")
			if !ok {
				t.Fatal("type Own is not declared")
			}
			own := found.(*Type)
			if own.variances[0] != typ.variances[0] {
				t.Errorf("Own is %s, but %s is %s", own.variances[0], typ, typ.variances[0])
			}

			record := NonNull(ListOf(NonNull(StringType)))
			methods := 0
			ForEachMethod(typ, func(def BuiltinDef) {
				methods++
				for _, elem := range []hm.Type{NonNull(IntType), NonNull(FloatType), IntType, NonNull(StringType), record, NonNull(MapOf(IntType))} {
					native, nativeErr := typ.Instantiate([]hm.Type{elem}).nativeMethod(def.Name)
					inst := own.Instantiate([]hm.Type{elem})
					scheme, declared := inst.SchemeOf(def.Name)
					member, ownErr := conditionalMember(inst, def.Name)
					if member != nil {
						scheme, declared = member.scheme, true
					}
					if (nativeErr == nil) != (ownErr == nil && declared) {
						t.Errorf("%s of %s: %v, but declared in a program: %v", def.Name, elem, nativeErr, ownErr)
						continue
					}
					if nativeErr != nil {
						continue
					}
					nativeScheme, _ := native.receiver.SchemeOf(def.Name)
					got, _ := nativeScheme.Type()
					want, _ := scheme.Type()
					if !hm.EqIgnoringIDs(got, want) || FormatType(got) != FormatType(want) {
						t.Errorf("%s of %s: %s, but declared in a program: %s", def.Name, elem, FormatType(got), FormatType(want))
					}
				}
			})
			if want := map[string]int{"List": 32, "Map": 12}[typ.Named]; methods != want {
				t.Errorf("%d methods, want %d", methods, want)
			}
		})
	}
}
