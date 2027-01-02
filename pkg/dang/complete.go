package dang

import (
	"context"
	"slices"
	"strings"

	"github.com/vito/dang/v2/pkg/hm"
)

// InspectionScope layers the declarations enclosing a cursor over its file,
// outermost first. Keep the actual declaring frames: copying just their
// schemes loses types, import origins and the slots used to check queries.
// The scratch frame receives any new bindings, never the checked program.
func InspectionScope(file TypeScope, enclosing []TypeScope) TypeScope {
	scope := file
	for _, env := range enclosing {
		if env == file {
			continue
		}
		// Don't reintroduce an overlay's lexical fallback (e.g. file
		// imports) ahead of a binding that shadows it.
		if frame := envFrame(env); frame != nil {
			scope = &OverlayTypeScope{primary: frame, lexical: scope}
		}
	}
	return &OverlayTypeScope{primary: NewType("", ObjectKind), lexical: scope}
}

// CompletionContext describes the cursor context for completion.
type CompletionContext struct {
	Kind         ContextKind
	ReceiverText string   // for DotMember: normalized receiver source
	FuncText     string   // for Argument: normalized function expression
	Partial      string   // prefix the user is typing
	ProvidedArgs []string // for Argument: already-present named args

	// For Selection: the item of a `{{ }}` selection body being typed.
	// The values it selects from are ReceiverText's (a `.{{ }}`'s receiver)
	// or SelectionType's (a fragment's type condition, or an inline
	// fragment's type), then each field of SelectionPath's in turn, nested
	// selections being from their fields. Spread is set after `...`, where a
	// named fragment or `on` goes.
	SelectionType string
	SelectionPath []string
	Spread        bool
}

// ContextKind classifies what kind of completion the cursor needs.
type ContextKind int

const (
	ContextNone      ContextKind = iota
	ContextDotMember             // ctr.fr|  or  ctr.|
	ContextArgument              // container.from(addr|
	ContextBareIdent             // ct|  (no dot, no parens)
	ContextSelection             // ctr.{{na|  or  ctr.{{...Fr|
)

// CompletionResult holds the completions and where to start replacing.
type CompletionResult struct {
	Items       []Completion
	ReplaceFrom int // byte offset in the input where the completed token starts
}

// Completion represents a single completion suggestion.
type Completion struct {
	Label         string // The text to insert
	Detail        string // Type signature or short description
	Documentation string // Longer doc string
	IsFunction    bool   // Whether this is a function/method
	IsArg         bool   // Whether this is a function argument
}

func isIdentByte(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_'
}

// completeMember tries to parse and type-check the receiver expression, then
// returns completions for its members filtered by the partial name.
func completeMember(ctx context.Context, typeScope TypeScope, receiverText, partial string) []Completion {
	receiverType := InferReceiverType(ctx, typeScope, receiverText)
	if receiverType == nil {
		return nil
	}

	return MembersOf(receiverType, partial)
}

// completeArgs returns completions for function arguments given the function
// expression text, the partial argument name being typed, and the set of
// argument names already provided in the call.
func completeArgs(ctx context.Context, typeScope TypeScope, funcExpr, partial string, alreadyProvided []string) []Completion {
	t := InferReceiverType(ctx, typeScope, funcExpr)
	if t == nil {
		return nil
	}
	return ArgsOf(t, partial, alreadyProvided)
}

// ArgsOf returns completions for the arguments of a function type, filtered
// by the partial prefix and excluding already-provided argument names. This
// is the shared logic used by both the LSP and REPL for argument completion.
// The type is unwrapped from NonNull and must be a *hm.FunctionType with a
// RecordType argument.
func ArgsOf(t hm.Type, partial string, alreadyProvided []string) []Completion {
	// Unwrap NonNull
	if nn, ok := t.(hm.NonNullType); ok {
		t = nn.Type
	}

	ft, ok := t.(*hm.FunctionType)
	if !ok {
		return nil
	}

	argType := ft.Arg()
	if argType == nil {
		return nil
	}

	// Unwrap NonNull on arg type
	if nn, ok := argType.(hm.NonNullType); ok {
		argType = nn.Type
	}

	record, ok := argType.(*RecordType)
	if !ok {
		return nil
	}

	provided := make(map[string]bool, len(alreadyProvided))
	for _, name := range alreadyProvided {
		provided[name] = true
	}

	partialLower := strings.ToLower(partial)
	var completions []Completion

	fields := record.Fields
	if record.Trailing != "" && ft.Block() != nil {
		// The trailing block may be passed by name too.
		var block hm.Type = ft.Block()
		if ft.BlockOptional() {
			block = hm.MakeNullable(block)
		}
		fields = append(slices.Clip(fields), Keyed[*hm.Scheme]{Key: record.Trailing, Value: hm.NewScheme(nil, block)})
	}
	for _, field := range fields {
		if provided[field.Key] {
			continue
		}
		if partial != "" && !strings.HasPrefix(strings.ToLower(field.Key), partialLower) {
			continue
		}

		fieldType, _ := field.Value.Type()
		typeStr := fieldType.String()

		var doc string
		if record.DocStrings != nil {
			doc = record.DocStrings[field.Key]
		}

		completions = append(completions, Completion{
			Label:         field.Key,
			Detail:        typeStr,
			Documentation: doc,
			IsArg:         true,
		})
	}

	return completions
}

// InferReceiverType parses and type-checks a receiver expression, returning
// its inferred type. Returns nil if parsing or inference fails.
func InferReceiverType(ctx context.Context, typeScope TypeScope, expr string) hm.Type {
	parsed, err := Parse("completion", []byte(expr), WithVersion(VersionFromContext(ctx)))
	if err != nil {
		return nil
	}

	block, ok := parsed.(*FileBlock)
	if !ok || len(block.Forms) == 0 {
		return nil
	}

	// A selection or a call goes on from the expression, where the cursor
	// is. On the web target that decides what a GraphQL expression is (see
	// implicit_query.go): `serverInfo.` is on its way to a field, where
	// `serverInfo` alone holds an object, and is refused.
	receiver := block.Forms[len(block.Forms)-1]
	markSelectedThrough(receiver)
	markCalled(receiver)

	// Type-check the expression in a cloned env to avoid mutating the original
	fresh := hm.NewSimpleFresher()
	// The receiver's value is what is completed, not dropped (must_use.go).
	_, err = InferFormsWithPhases(WithResultForms(ctx, receiver), block.Forms, typeScope.Clone(), fresh)
	if err != nil {
		return nil
	}

	// Get the inferred type of the last form
	lastForm := block.Forms[len(block.Forms)-1]
	t := lastForm.GetInferredType()
	if t == nil {
		return nil
	}

	return t
}

// SelectionReceiverType returns the type of the values the selection item
// cc completes selects from (see CompletionContext), or nil if it can't be
// inferred. Lists stay as they are: a selection applies to their elements.
func SelectionReceiverType(ctx context.Context, scope TypeScope, cc *CompletionContext) hm.Type {
	var t hm.Type
	if cc.SelectionType != "" {
		named := scope
		for _, part := range strings.Split(cc.SelectionType, ".") {
			next, ok := named.NamedType(part)
			if !ok {
				return nil
			}
			named = next
		}
		t, _ = named.(hm.Type)
	} else {
		t = InferReceiverType(ctx, scope, cc.ReceiverText)
	}
	for _, field := range cc.SelectionPath {
		if t == nil {
			return nil
		}
		rec, ok := selectionElemType(t).(TypeScope)
		if !ok {
			return nil
		}
		scheme, ok := rec.SchemeOf(field)
		if mod, isType := rec.(*Type); isType && !ok {
			if m, found := mod.ConditionalMember(field); found && m.Availability == MemberAvailable {
				scheme, ok = m.Scheme, true
			}
		}
		if !ok {
			return nil
		}
		t, _ = scheme.Type()
		if fn, ok := t.(*hm.FunctionType); ok {
			t = fn.Ret(false)
		}
	}
	return t
}

// CompleteSelection completes an item of a selection body: a field of the
// values it selects from, or after `...`, `on` and the named fragments that
// can be spread there.
func CompleteSelection(ctx context.Context, scope TypeScope, cc *CompletionContext) []Completion {
	recv := SelectionReceiverType(ctx, scope, cc)
	if !cc.Spread {
		if recv == nil {
			return nil
		}
		return MembersOf(selectionElemType(recv), cc.Partial)
	}
	var items []Completion
	if strings.HasPrefix("on", strings.ToLower(cc.Partial)) {
		items = append(items, Completion{Label: "on", Detail: "inline fragment: ... on Type {{ ... }}"})
	}
	for _, f := range FragmentsFor(scope, recv) {
		if !strings.HasPrefix(strings.ToLower(f.Name.Name), strings.ToLower(cc.Partial)) {
			continue
		}
		items = append(items, Completion{
			Label:         f.Name.Name,
			Detail:        f.Signature(),
			Documentation: f.DocString,
		})
	}
	return items
}

// FragmentsFor lists the named fragments scope sees that can be spread in
// a selection from values of type recv, or all of them if recv is nil.
func FragmentsFor(scope TypeScope, recv hm.Type) []*FragmentDecl {
	var frags []*FragmentDecl
	seen := map[string]bool{}
	for _, name := range scopeTypeNames(scope) {
		if seen[name] {
			continue
		}
		seen[name] = true
		named, ok := scope.NamedType(name)
		if !ok {
			continue
		}
		t, ok := named.(*Type)
		if !ok || t.fragment == nil {
			continue
		}
		if recv == nil || FragmentAppliesTo(t.fragment, recv) {
			frags = append(frags, t.fragment)
		}
	}
	return frags
}

// MembersOf returns completions for the public members of a type, filtered
// by the partial prefix. This is the shared logic used by both the LSP and
// REPL for dot-completion. A member that only some instances of the type have
// (sort, of a list of Ordered elements) is left out for a type that isn't one
// of them, and says what it needs for one that isn't known to be.
func MembersOf(t hm.Type, partial string) []Completion {
	// Unwrap NonNull
	if nn, ok := t.(hm.NonNullType); ok {
		t = nn.Type
	}

	module, ok := t.(TypeScope)
	if !ok {
		return nil
	}
	// An enum value has no members; its enum's values belong to the enum's
	// name (its meta-type).
	if mod, ok := module.(*Type); ok && mod.Kind == EnumKind {
		return nil
	}

	partialLower := strings.ToLower(partial)
	var completions []Completion
	add := func(name string, scheme *hm.Scheme, needs string) {
		if partial != "" && !strings.HasPrefix(strings.ToLower(name), partialLower) {
			return
		}
		memberType, _ := scheme.Type()
		_, isFn := memberType.(*hm.FunctionType)
		detail := FormatType(memberType)
		if needs != "" {
			detail += " (on " + needs + ")"
		}
		doc, _ := module.GetDocString(name)
		completions = append(completions, Completion{
			Label:         name,
			Detail:        detail,
			Documentation: doc,
			IsFunction:    isFn,
		})
	}

	mod, _ := module.(*Type)
	for name, scheme := range module.Bindings(PublicVisibility) {
		if mod != nil && mod.isCollection() {
			if def, found := LookupMethod(mod, name); found {
				switch def.Availability(mod) {
				case MemberUnavailable:
					continue
				case MemberUndecided:
					declared, _ := mod.origin.LocalSchemeOf(name)
					add(name, declared, def.Requires())
					continue
				}
			}
		}
		add(name, scheme, "")
	}
	if mod != nil {
		for m := range mod.ConditionalMembers(PublicVisibility) {
			switch m.Availability {
			case MemberAvailable:
				add(m.Name, m.Scheme, "")
			case MemberUndecided:
				add(m.Name, m.Scheme, m.Requires)
			}
		}
	}

	return completions
}

// completeLexical returns completions from the type environment matching a prefix.
// It filters out type definitions (scalars, enums, etc.) and ID types, which
// are not useful as standalone expressions.
func completeLexical(typeScope TypeScope, prefix string) []Completion {
	if prefix == "" {
		return nil
	}

	prefixLower := strings.ToLower(prefix)
	var completions []Completion

	for name, scheme := range typeScope.Bindings(PrivateVisibility) {
		if !strings.HasPrefix(strings.ToLower(name), prefixLower) {
			continue
		}
		if IsTypeDefBinding(scheme) || IsIDTypeName(name) || IsInternalName(name) {
			continue
		}

		memberType, _ := scheme.Type()
		_, isFn := memberType.(*hm.FunctionType)

		var doc string
		if d, found := typeScope.GetDocString(name); found {
			doc = d
		}

		completions = append(completions, Completion{
			Label:         name,
			Detail:        FormatType(memberType),
			Documentation: doc,
			IsFunction:    isFn,
		})
	}

	return completions
}

// IsTypeDefBinding returns true if the scheme represents a type definition
// (scalar, enum, input, interface, union) rather than a callable field.
func IsTypeDefBinding(scheme *hm.Scheme) bool {
	t, _ := scheme.Type()
	if nn, ok := t.(hm.NonNullType); ok {
		t = nn.Type
	}
	// A type name holds its meta-type. A local of that type (e.g.
	// ctr: String!) is a value and should be offered as an expression.
	mod, ok := t.(*Type)
	if !ok || !mod.IsMeta() {
		return false
	}
	switch mod.InstanceType().Kind {
	case ScalarKind, EnumKind, InputKind, InterfaceKind, UnionKind:
		return true
	}
	return false
}

// IsIDTypeName returns true for GraphQL ID scalar type names (e.g.
// "ContainerID", "DirectoryID") which are internal plumbing.
func IsIDTypeName(name string) bool {
	return len(name) > 2 && strings.HasSuffix(name, "ID")
}
