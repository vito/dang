package dang

// Must-use values. A GraphQL.Query, a GraphQL.Mutation and Web's Cmd only
// describe what something else does: a query is fetched, a mutation sent, a
// command emitted. Written where its value goes nowhere, one does nothing,
// and says nothing about it, so that is an error, on every target:
//
//	Mutation.deleteUser(id: id)              a statement
//	if (c) { Mutation.deleteUser(id: id) }   the tail of a branch that is one
//	ids.each { id => send(...) }             a block whose result each drops
//	let m = Mutation.deleteUser(id: id)      a local nothing reads
//	send(m).map { ok => Gone(id) }           a command not emitted
//
// A value goes nowhere when it is a statement: a form of a block other than
// its last, or a module's top-level statement, except an interactive
// entry's result (see WithResultForms). A block, an `if`, a `case` or a
// `rescue` whose value goes nowhere passes that on to its tails; a `handle`
// passes it on to its operand. A block's result also goes nowhere in a
// call whose callee can only drop its block's result: one whose result type
// is an unbounded type variable nothing else in its signature has, as
// `each`'s is. A `handle` clause also discards its result.
//
// A `case` whose value goes nowhere must also take every value of its
// operand, or have an else (see Case.uncoveredError): a value no arm takes
// makes it yield null, which is caught where the result is used, but a
// statement's result is used nowhere, so the value would silently do
// nothing. `else => {}` ignores the rest on purpose.

import (
	"context"
	"fmt"
	"reflect"
	"slices"

	"github.com/vito/dang/v2/pkg/hm"
)

type droppedKey struct{}

// withDropped says, to the inference of n, that n's value goes nowhere.
func withDropped(ctx context.Context, n Node) context.Context {
	return context.WithValue(ctx, droppedKey{}, n)
}

// isDropped reports whether n's value goes nowhere (see withDropped).
func isDropped(ctx context.Context, n Node) bool {
	d, _ := ctx.Value(droppedKey{}).(Node)
	return sameNode(d, n)
}

type entryResultKey struct{}

// WithResultForms says, to the inference of top-level forms, that ns are
// results, which are used: an interactive entry's, shown (the last form's,
// or every form's at the terminal REPL), or an expression's whose type is
// asked for. Their values aren't dropped, as other top-level statements'
// are. It adds to the results ctx has.
func WithResultForms(ctx context.Context, ns ...Node) context.Context {
	prev, _ := ctx.Value(entryResultKey{}).([]Node)
	return context.WithValue(ctx, entryResultKey{}, append(slices.Clip(prev), ns...))
}

func isEntryResult(ctx context.Context, n Node) bool {
	results, _ := ctx.Value(entryResultKey{}).([]Node)
	return slices.ContainsFunc(results, func(r Node) bool { return sameNode(r, n) })
}

// sameNode reports whether a and b are the same node: nodes are pointers.
func sameNode(a, b Node) bool {
	if a == nil || b == nil || reflect.ValueOf(a).Kind() != reflect.Pointer || reflect.TypeOf(a) != reflect.TypeOf(b) {
		return false
	}
	return a == b
}

// mustUse is what a value of type t is, if it must be used: "query",
// "mutation" or "command", or "" for any other value.
//
// Not a list of them: a list of mutations may be sent elsewhere, which a
// statement's type can't tell from `ids.map { … }` dropping one.
func mustUse(t hm.Type) string {
	x, ok := unwrapNonNull(hm.ResolveWeak(t)).(*Type)
	if !ok {
		return ""
	}
	return mustUseKind(x)
}

// mustUseKind is what a value of the type x is, if it must be used (see
// mustUse): the kinds of value that only describe what something else
// does.
func mustUseKind(x *Type) string {
	switch {
	case isGraphQLQuery(x):
		return "query"
	case isGraphQLMutation(x):
		return "mutation"
	case isWebCmd(x):
		return "command"
	}
	return ""
}

// mustUseWithin calls yield with the kind of each must-use value t is or
// holds, through lists, maps, unions and records' fields (see
// mustUseKind), until yield returns false. It reports whether yield never
// did. It says what a value holds (see operationsDisjoint), not whether
// dropping it drops anything: that is mustUse, the value's own type.
func mustUseWithin(t hm.Type, yield func(kind string) bool) bool {
	switch v := hm.ResolveWeak(t).(type) {
	case hm.NonNullType:
		return mustUseWithin(v.Type, yield)
	case ListType:
		return mustUseWithin(v.Type, yield)
	case MapType:
		return mustUseWithin(v.Type, yield)
	case *hm.UnionType:
		for _, option := range v.Options {
			if !mustUseWithin(option, yield) {
				return false
			}
		}
	case *Type:
		if kind := mustUseKind(v); kind != "" {
			return yield(kind)
		}
		if !isRecordModule(v) {
			return true
		}
		for _, scheme := range v.Bindings(PublicVisibility) {
			if ft, mono := scheme.Type(); mono && !mustUseWithin(ft, yield) {
				return false
			}
		}
	}
	return true
}

// isWebCmd reports whether t is the Cmd of std Web.
func isWebCmd(t *Type) bool {
	o := t.Origin()
	m := o.homeModule
	return o.Named == "Cmd" && m != nil && m.dang != nil && m.dang.std && m.dang.dir == "std/web"
}

// passesDropOn reports whether n hands its value going nowhere on to its
// own tails (see withDropped), which are checked instead of n.
func passesDropOn(n Node) bool {
	switch n.(type) {
	case *Block, *Conditional, *Case, *RescueExpr, *HandleExpr:
		return true
	}
	return false
}

// droppedValue refuses n, of type t, whose value goes nowhere, when it is
// a query, a mutation or a command. A declaration or an assignment keeps
// its value, and a block, an if or a case checked its tails itself.
func droppedValue(ctx context.Context, n Node, t hm.Type) error {
	if n == nil || t == nil || passesDropOn(n) || len(n.DeclaredSymbols()) > 0 {
		return nil
	}
	if _, assigns := n.(*Reassignment); assigns {
		return nil
	}
	kind := mustUse(t)
	if kind == "" {
		return nil
	}
	return droppedError(fmt.Errorf("%s: its value is dropped here; %s", neverUsed(kind), useIt(ctx, kind, n)), n)
}

// droppedError is err on n, which says what to do itself: a value dropped
// is no value used as its data, whatever pitfall n's errors are otherwise.
func droppedError(err error, n Node) error {
	located := NewInferError(err, n)
	located.Pitfall = nil
	return located
}

// unusedLocals refuses each `let` of forms, a block's, holding a query, a
// mutation or a command that no other form of the block reads. types are
// the forms' types, nil for a form that failed. With used, the block's
// value is used, and a `let` that is its last form is that value.
func unusedLocals(ctx context.Context, forms []Node, types []hm.Type, used bool) []error {
	var errs []error
	for i, form := range forms {
		decl, ok := form.(*FieldDecl)
		if !ok || types[i] == nil || decl.Name == nil || used && i == len(forms)-1 {
			continue
		}
		kind := mustUse(types[i])
		if kind == "" {
			continue
		}
		name := decl.Name.Name
		read := false
		for j, other := range forms {
			if j != i && slices.Contains(other.ReferencedSymbols(), name) && !onlyAssigns(other, name) {
				read = true
				break
			}
		}
		if !read {
			errs = append(errs, droppedError(fmt.Errorf("%s: nothing reads `%s`; %s", neverUsed(kind), name, useIt(ctx, kind, decl)), decl))
		}
	}
	return errs
}

// onlyAssigns reports whether n names name only as the target of plain
// assignments (`c = v`) whose values don't read it: a reassignment replaces
// what name held without reading it, so it doesn't use the value held.
func onlyAssigns(n Node, name string) bool {
	assigned, read := false, false
	var visit func(Node) bool
	visit = func(n Node) bool {
		if read {
			return false
		}
		switch x := n.(type) {
		case *Reassignment:
			if target, ok := x.Target.(*Symbol); ok && target.Name == name && x.Modifier == "=" {
				assigned = true
				x.Value.Walk(visit)
				return false
			}
		case *Symbol:
			if x.Name == name {
				read = true
				return false
			}
		}
		return true
	}
	n.Walk(visit)
	return assigned && !read
}

// dropsBlockResult reports whether a callee of type ft can only drop what
// its block returns: the block's result type is a type variable nothing
// else in ft has, so the callee has nowhere to put it (List.each). It may
// still show it, or test it (assert), but not perform it.
func dropsBlockResult(ft *hm.FunctionType) bool {
	block := ft.Block()
	if block == nil {
		return false
	}
	var tv hm.TypeVariable
	switch r := unwrapNonNull(block.Ret(false)).(type) {
	case hm.TypeVariable:
		tv = r
	case hm.NullableTypeVariable:
		tv = r.TypeVariable
	default:
		return false
	}
	if len(tv.Bounds()) > 0 {
		// The callee reads it: sortBy's key is Ordered.
		return false
	}
	for _, t := range []hm.Type{ft.Arg(), ft.Ret(false), block.Arg()} {
		if t != nil && t.FreeTypeVar()[tv] {
			return false
		}
	}
	return true
}

// uncoveredError refuses c, a case whose value goes nowhere and whose arms
// may take none of its operand's values (it isn't exhaustive): it names the
// values they leave out, which would do nothing.
func (c *Case) uncoveredError(env hm.Env, exprType hm.Type, values []Node) error {
	missing, closed := c.uncovered(env, exprType, values)
	if !closed || len(missing) == 0 {
		return NewInferError(fmt.Errorf("this case on %s has no else, and its value is unused, so a value no arm takes does nothing: add `else => {}` to ignore the rest", exprType), c)
	}
	what, ignore := "those do nothing: add arms", "them"
	if len(missing) == 1 {
		what, ignore = "it does nothing: add an arm", "it"
	}
	return NewInferError(fmt.Errorf("this case covers no %s (of %s), and its value is unused, so %s, or `else => {}` to ignore %s", joinProse(missing, "or"), exprType, what, ignore), c)
}

// uncovered lists the values of a case's operand, of type exprType, that
// none of its arms take: the members of a union (by type patterns), the
// values of an enum or a Boolean (by value patterns, values), and null for
// a nullable operand without a `null` arm. closed is false for an operand
// whose values can't all be listed, such as a String or an interface.
func (c *Case) uncovered(env hm.Env, exprType hm.Type, values []Node) (missing []string, closed bool) {
	inner, nullable := exprType, true
	if nn, ok := exprType.(hm.NonNullType); ok {
		inner, nullable = nn.Type, false
	}
	var patterns []hm.Type
	for _, clause := range c.Clauses {
		if clause.IsTypePattern() && clause.matchType != nil {
			patterns = append(patterns, clause.matchType)
		}
	}
	add := func(names ...string) {
		for _, name := range names {
			if !slices.Contains(missing, name) {
				missing = append(missing, name)
			}
		}
	}
	mod, _ := inner.(*Type)
	if mod != nil {
		mod = canonicalModule(mod)
	}
	switch {
	case isUnionType(inner):
		// An inline union carries nullability on its options.
		if _, ok := inner.(*hm.UnionType); ok {
			nullable = false
		}
		add(uncoveredMembers(inner, patterns)...)
	case mod == BooleanType:
		seen := map[bool]bool{}
		for _, v := range values {
			if b, ok := unwrapGrouped(v).(*Boolean); ok {
				seen[b.Value] = true
			}
		}
		for _, b := range []bool{true, false} {
			if !seen[b] {
				add(fmt.Sprint(b))
			}
		}
	case mod != nil && mod.Kind == EnumKind && !mod.IsMeta() && len(enumValueNames(mod)) > 0:
		seen := map[string]bool{}
		for _, v := range values {
			if name, ok := enumPatternValue(env, mod, v); ok {
				seen[name] = true
			}
		}
		for _, name := range enumValueNames(mod) {
			if !seen[name] {
				add(name)
			}
		}
	default:
		return nil, false
	}
	if nullable && !hasNullPattern(values) {
		add("null")
	}
	return missing, true
}

// isUnionType reports whether t, not null, is an inline or a named union.
func isUnionType(t hm.Type) bool {
	if _, ok := unionOptions(t); ok {
		return true
	}
	mod, ok := t.(*Type)
	return ok && canonicalModule(mod).Kind == UnionKind
}

// uncoveredMembers names the members of t, a union or one of its members,
// that the type patterns don't cover (see typeCoveredBy), and null for a
// nullable option of an inline union.
func uncoveredMembers(t hm.Type, patterns []hm.Type) []string {
	if opts, ok := unionOptions(t); ok {
		var names []string
		for _, o := range opts {
			if _, nn := o.(hm.NonNullType); !nn {
				names = append(names, "null")
			}
			names = append(names, uncoveredMembers(hm.NonNullType{Type: unwrapNonNull(o)}, patterns)...)
		}
		return names
	}
	if typeCoveredBy(t, patterns) {
		return nil
	}
	inner := unwrapNonNull(t)
	if mod, ok := inner.(*Type); ok && canonicalModule(mod).Kind == UnionKind {
		var names []string
		for _, m := range canonicalModule(mod).GetMembers() {
			names = append(names, uncoveredMembers(m, patterns)...)
		}
		if len(names) > 0 {
			return names
		}
	}
	return []string{inner.String()}
}

func neverUsed(kind string) string {
	switch kind {
	case "query":
		return "this query is never fetched"
	case "mutation":
		return "this mutation is never sent"
	}
	return "this command is never performed"
}

// useIt says what to do with a value of kind, dropped at n: perform it. On
// the web target, what performs it depends on where n is (see webAdvice).
func useIt(ctx context.Context, kind string, n SourceLocatable) string {
	if kind == "command" {
		return "a command does nothing until it is emitted: `emit` it"
	}
	if isWebTarget(ctx) {
		describes, web, perform := "a query only describes a read", "fetch it, `emit fetch(...).map { data => ... }`", "fetch"
		if kind == "mutation" {
			describes, web, perform = "a mutation only describes a change", "send it, `emit send(...).map { data => ... }`", "send"
		}
		switch a := adviceFor(ctx, n); {
		case a.config != "":
			return a.asScript(describes)
		case a.web:
			return "on the web target " + describes + ": " + web
		default:
			return "on the web target " + describes + ": return it, or pass it on, for the host to " + perform + webAside(perform)
		}
	}
	switch {
	case kind == "query":
		return "a query block only describes a read: run it, `GraphQL.run(...)`"
	}
	return "a mutation block only describes a change: send it, `GraphQL.send(...)`"
}
