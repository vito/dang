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
// its last, or a module's top-level statement, except the last one of an
// interactive entry (a REPL's, a snippet's), whose value is its result. A
// block, an `if` or a `case` whose value goes nowhere passes that on to its
// tails. So does a call whose callee can only drop its block's result: one
// whose result type is a type variable nothing else in its signature has, as
// `each`'s is. And so does a `handle` clause, whose value is discarded.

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

// WithResultForm says, to the inference of top-level forms, that n, the
// last of them, is their result, which is used: an interactive entry's,
// shown, or an expression's whose type is asked for. Its value isn't
// dropped, as another top-level statement's is.
func WithResultForm(ctx context.Context, n Node) context.Context {
	return context.WithValue(ctx, entryResultKey{}, n)
}

func isEntryResult(ctx context.Context, n Node) bool {
	r, _ := ctx.Value(entryResultKey{}).(Node)
	return sameNode(r, n)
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
// Not a list of them: `cmds.each { c => emit c }` is a list of commands
// used, which a statement's type can't tell from `ids.map { … }` dropping
// one.
func mustUse(t hm.Type) string {
	x, ok := unwrapNonNull(hm.ResolveWeak(t)).(*Type)
	switch {
	case !ok:
		return ""
	case isGraphQLQuery(x):
		return "query"
	case isGraphQLMutation(x):
		return "mutation"
	case isLiveCmd(x):
		return "command"
	}
	return ""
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
	case *Block, *Conditional, *Case:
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
	return droppedError(fmt.Errorf("%s: its value is dropped here; %s", neverUsed(kind), useIt(ctx, kind)), n)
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
// the forms' types, nil for a form that failed.
func unusedLocals(ctx context.Context, forms []Node, types []hm.Type) []error {
	var errs []error
	for i, form := range forms {
		decl, ok := form.(*FieldDecl)
		if !ok || types[i] == nil || decl.Name == nil {
			continue
		}
		kind := mustUse(types[i])
		if kind == "" {
			continue
		}
		name := decl.Name.Name
		read := false
		for j, other := range forms {
			if j != i && slices.Contains(other.ReferencedSymbols(), name) {
				read = true
				break
			}
		}
		if !read {
			errs = append(errs, droppedError(fmt.Errorf("%s: nothing reads `%s`; %s", neverUsed(kind), name, useIt(ctx, kind)), decl))
		}
	}
	return errs
}

// dropsBlockResult reports whether a callee of type ft can only drop what
// its block returns: the block's result type is a type variable nothing
// else in ft has, so the callee has nowhere to put it (List.each).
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

// useIt says what to do with a value of kind: perform it.
func useIt(ctx context.Context, kind string) string {
	switch {
	case kind == "command":
		return "a command does nothing until it is emitted: `emit` it"
	case isWebTarget(ctx) && kind == "query":
		return "on the web target a query only describes a read: fetch it, `emit fetch(...).map { data => ... }`"
	case isWebTarget(ctx):
		return "on the web target a mutation only describes a change: send it, `emit send(...).map { data => ... }`"
	case kind == "query":
		return "a query block only describes a read: run it, `GraphQL.run(...)`"
	}
	return "a mutation block only describes a change: send it, `GraphQL.run(...)`"
}
