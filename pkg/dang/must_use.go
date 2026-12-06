package dang

// Must-use values. A GraphQL.Query, a GraphQL.Mutation and Live's Cmd only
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
// `rescue` whose value goes nowhere passes that on to its tails. So does a
// call whose callee can only drop its block's result: one whose result type
// is an unbounded type variable nothing else in its signature has, as
// `each`'s is. And so do a `handle` clause and a `collect` body, whose
// values are discarded.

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
	case isLiveCmd(x):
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

// isLiveCmd reports whether t is the Cmd of std Live.
func isLiveCmd(t *Type) bool {
	o := t.Origin()
	m := o.homeModule
	return o.Named == "Cmd" && m != nil && m.dang != nil && m.dang.std && m.dang.dir == "std/live"
}

// passesDropOn reports whether n hands its value going nowhere on to its
// own tails (see withDropped), which are checked instead of n.
func passesDropOn(n Node) bool {
	switch n.(type) {
	case *Block, *Conditional, *Case, *RescueExpr:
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
		describes, live, perform := "a query only describes a read", "fetch it, `emit fetch(...).map { data => ... }`", "fetch"
		if kind == "mutation" {
			describes, live, perform = "a mutation only describes a change", "send it, `emit send(...).map { data => ... }`", "send"
		}
		switch a := adviceFor(ctx, n); {
		case a.config != "":
			return a.asScript(describes)
		case a.live:
			return "on the web target " + describes + ": " + live
		default:
			return "on the web target " + describes + ": return it, or pass it on, for the host to " + perform + liveAside(perform)
		}
	}
	switch {
	case kind == "query":
		return "a query block only describes a read: run it, `GraphQL.run(...)`"
	}
	return "a mutation block only describes a change: send it, `GraphQL.send(...)`"
}
