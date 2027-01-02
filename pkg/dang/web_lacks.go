package dang

import (
	"context"
	"fmt"

	"github.com/vito/dang/v2/pkg/hm"
)

// What the JS backend lacks, refused on the web target. A web-target module
// is compiled to JS (dang serve, dang build) as well as run by the
// interpreter (dang <dir>, dang serve --server), so what only the
// interpreter can do is refused where it is checked, in the same words by
// every command, rather than by the JS build alone: YAML's and TOML's
// encode and decode, Int literals past 2^53, and an import held as a value.

// jsMaxInt is the largest Int the JS backend holds exactly: an Int is a JS
// number there.
const jsMaxInt = 1<<53 - 1

// webIntLiteral refuses i, an Int literal, on the web target when the JS
// backend can't hold it.
func webIntLiteral(ctx context.Context, i *Int) error {
	if !isWebTarget(ctx) || (i.Value <= jsMaxInt && i.Value >= -jsMaxInt) {
		return nil
	}
	return NewInferError(fmt.Errorf("Int literal %d is outside the web target's 53-bit Int range: compiled to JS, an Int is a number, exact to ±2^53", i.Value), i)
}

// webLacksCodec is the error of using mod's encoding or decoding at n on
// the web target, mod a builtin codec the JS backend lacks (YAML, TOML).
func webLacksCodec(mod *Type, n SourceLocatable) error {
	return NewInferError(fmt.Errorf("%s is unavailable on the web target: compiled to JS, there is no %s encoding or decoding yet", mod.Named, mod.Named), n)
}

// lackedCodec returns the builtin codec the JS backend lacks whose
// namespace t is, or nil.
func lackedCodec(t hm.Type) *Type {
	for _, mod := range []*Type{YAMLModule, TOMLModule} {
		if unwrapNonNull(t) == builtinNamespaceType(mod) {
			return mod
		}
	}
	return nil
}

// webLacksMember refuses selecting name, at n, off recv on the web target,
// when it is a static function of a codec the JS backend lacks
// (`YAML.encode`, `TOML.{{decode}}`). Its other members, the directives
// (`@YAML.ignore`), and its scalar's literals, the JS backend has.
func webLacksMember(ctx context.Context, recv hm.Type, name string, n SourceLocatable) error {
	if p := profileOf(ctx); p != nil {
		p.member(n, recv, name)
	}
	if !isWebTarget(ctx) {
		return nil
	}
	if mod := lackedCodec(recv); mod != nil {
		if _, ok := builtinStaticDef(mod, name); ok {
			return webLacksCodec(mod, n)
		}
	}
	return nil
}

// webSymbol refuses what the JS backend lacks of s, the name bound to
// scheme, of type t, on the web target: a codec it lacks held as a value
// (`let y = YAML`) or fromYAML, and an import held as a value rather than
// selected from.
func webSymbol(ctx context.Context, s *Symbol, scheme *hm.Scheme, t hm.Type) error {
	if p := profileOf(ctx); p != nil {
		p.symbol(s, scheme, t)
	}
	if !isWebTarget(ctx) {
		return nil
	}
	if fromYAML, ok := Prelude.LocalSchemeOf("fromYAML"); ok && scheme == fromYAML {
		return webLacksCodec(YAMLModule, s)
	}
	if s.selectedThrough {
		return nil
	}
	if mod := lackedCodec(t); mod != nil {
		return webLacksCodec(mod, s)
	}
	if isImportNamespace(t) {
		return NewInferError(fmt.Errorf("%s is an import, which on the web target can't be held as a value: select from it where it is used, %s.<name>", s.Name, s.Name), s)
	}
	return nil
}

// isImportNamespace reports whether t is an import's namespace: a GraphQL
// schema's, or a native Dang module's.
func isImportNamespace(t hm.Type) bool {
	if importQueryRoot(t) != nil {
		return true
	}
	scope, ok := unwrapNonNull(t).(TypeScope)
	return ok && importedModuleDeclarations(scope) != nil
}
