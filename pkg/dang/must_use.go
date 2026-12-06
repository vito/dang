package dang

// Must-use values. A GraphQL.Query and a GraphQL.Mutation only describe
// what something else does: a query is fetched, a mutation sent. Written
// where its value goes nowhere, one does nothing, and says nothing about
// it, so that is an error:
//
//	Mutation.deleteUser(id: id)              a statement
//	if (c) { Mutation.deleteUser(id: id) }   the tail of a branch that is one
//	ids.each { id => Mutation.deleteUser(id: id) }
//	                                         a block whose result each drops
//	let m = Mutation.deleteUser(id: id)      a local nothing reads
//	let m = …; m = …                         a local assigned again unread
//	ids.map { id => GraphQL.mutation { … } } a list of them, or a record
//
// A value goes nowhere when it is a statement: a form of a block other than
// its last, or a module's top-level statement, except an interactive
// entry's result (see WithResultForms). A block, an `if`, a `case` or a
// `rescue` whose value goes nowhere passes that on to its tails. So does a
// call whose callee can only drop its block's result: one whose result type
// is an unbounded type variable nothing else in its signature has, as
// `each`'s is. A value holding them goes nowhere as they do (see mustUse),
// but for `each` handing its receiver back (see readOffHolder).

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

// mustUse is what a value of type t is, or holds, if it must be used:
// "query" or "mutation", or "" for any other value. A list, a map, a union
// or a record holding one goes nowhere as the one it holds does: `ids.map {
// id => GraphQL.mutation { … } }` dropped drops each mutation it made.
//
// A declared type holding one in a field isn't one: its value is the
// object, which may be dropped for what made it, as an updated copy is.
func mustUse(t hm.Type) string {
	kind := ""
	mustUseWithin(t, func(k string) bool {
		kind = k
		return false
	})
	return kind
}

// mustUseKind is what a value of the type x is, if it must be used itself
// (see mustUse): the kinds of value that only describe what something else
// does.
func mustUseKind(x *Type) string {
	switch {
	case isGraphQLQuery(x):
		return "query"
	case isGraphQLMutation(x):
		return "mutation"
	}
	return ""
}

// mustUseWithin calls yield with the kind of each must-use value t is or
// holds (see mustUse), until yield returns false. It reports whether yield
// never did.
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
// or holds a query or a mutation. A declaration or an assignment keeps
// its value, and a block, an if or a case checked its tails itself.
func droppedValue(ctx context.Context, n Node, t hm.Type) error {
	if n == nil || t == nil || passesDropOn(n) || len(n.DeclaredSymbols()) > 0 {
		return nil
	}
	if _, assigns := n.(*Reassignment); assigns {
		return nil
	}
	kind := mustUse(t)
	if kind == "" || readOffHolder(n) {
		return nil
	}
	return droppedError(fmt.Errorf("%s: its value is dropped here; %s", neverUsed(kind), useIt(kind)), n)
}

// readOffHolder reports whether n is a held value handed back, a named
// list's or map's `each`, `ms.each { m => GraphQL.send(m) }`: what it holds
// is still the receiver's, which says whether it is used. Anything else
// made of a receiver's values, `ms.filter { … }`, is a value of its own,
// and so is the `each` of a list made where it is called, `ids.map { …
// }.each { … }`, which nothing else holds.
func readOffHolder(n Node) bool {
	call, ok := unwrapGrouped(n).(*FunCall)
	if !ok {
		return false
	}
	sel, ok := unwrapGrouped(call.Fun).(*Select)
	if !ok || sel.staticOwner != nil || sel.Receiver == nil || sel.Field.Name != "each" {
		return false
	}
	switch unwrapGrouped(sel.Receiver).(type) {
	case *Symbol, *Select:
	default:
		return false
	}
	recv, _ := stripNonNull(sel.Receiver.GetInferredType())
	switch recv.(type) {
	case ListType, MapType:
		return true
	}
	return false
}

// holdsNone reports whether v, a `let`'s value, is a literal holding no
// value at all: `null`, `[]` or `[:]`, a must-use type declared for a
// value assigned later.
func holdsNone(v Node) bool {
	if v == nil {
		// `let ms: [GraphQL.Mutation[…]!]!`, assigned later.
		return true
	}
	switch x := unwrapGrouped(v).(type) {
	case *Coerce:
		return holdsNone(x.Expr)
	case *Null:
		return true
	case *List:
		return len(x.Elements) == 0
	case *MapLiteral:
		return len(x.Entries) == 0
	}
	return false
}

// droppedError is err on n, which says what to do itself: a value dropped
// is no value used as its data, whatever pitfall n's errors are otherwise.
func droppedError(err error, n Node) error {
	located := NewInferError(err, n)
	located.Pitfall = nil
	return located
}

// unusedLocals refuses each `let` of forms, a block's, holding a query or a
// mutation that no other form of the block reads. types are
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
			errs = append(errs, droppedError(fmt.Errorf("%s: nothing reads `%s`; %s", neverUsed(kind), name, useIt(kind)), decl))
		} else if overwritten := overwrittenFirst(forms[i+1:], name); overwritten != nil && !holdsNone(decl.Value) {
			errs = append(errs, droppedError(fmt.Errorf("%s: `%s` is assigned again before anything reads it; %s", neverUsed(kind), name, useIt(kind)), decl))
		}
	}
	return errs
}

// overwrittenFirst returns the first of forms that names name, when it is
// a plain assignment of it, `name = v`, whose value doesn't read it: the
// value name held before goes nowhere. An assignment inside another form
// (a branch, a loop) may not run, and isn't one.
func overwrittenFirst(forms []Node, name string) *Reassignment {
	for _, form := range forms {
		if !slices.Contains(form.ReferencedSymbols(), name) && !assignsName(form, name) {
			continue
		}
		r, ok := form.(*Reassignment)
		if ok && assignsName(r, name) && !slices.Contains(r.Value.ReferencedSymbols(), name) {
			return r
		}
		return nil
	}
	return nil
}

// assignsName reports whether n is a plain assignment of name, `name = v`.
func assignsName(n Node, name string) bool {
	r, ok := n.(*Reassignment)
	if !ok || r.Modifier != "=" {
		return false
	}
	target, ok := r.Target.(*Symbol)
	return ok && target.Name == name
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
	if kind == "query" {
		return "this query is never fetched"
	}
	return "this mutation is never sent"
}

// useIt says what to do with a value of kind: perform it.
func useIt(kind string) string {
	if kind == "query" {
		return "a query block only describes a read: run it, `GraphQL.run(...)`"
	}
	return "a mutation block only describes a change: send it, `GraphQL.send(...)`"
}
