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
//
// A value goes nowhere when it is a statement: a form of a block other than
// its last, or a module's top-level statement, except an interactive
// entry's result (see WithResultForms). A block, an `if`, a `case` or a
// `rescue` whose value goes nowhere passes that on to its tails. So does a
// call whose callee can only drop its block's result: one whose result type
// is an unbounded type variable nothing else in its signature has, as
// `each`'s is.
//
// That callee can't perform the result, but it may still read it: assert
// tests it, and `show[r](&b: r)` may show it. Only a builtin known to throw
// the result away, each or loop, discards it (see BuiltinDef.DiscardsBlock).
//
// A `case` whose value is discarded must also take every value of its
// operand, or have an else (see Case.uncoveredError): a value no arm takes
// makes it yield null, which is caught where the result is used, but a
// statement's result is used nowhere, so the value would silently do
// nothing. `else => {}` ignores the rest on purpose. Where a callee may read
// the null, it is a result as any other: `assert { case (n) { 1 => true } }`
// fails for 2.

import (
	"context"
	"fmt"
	"reflect"
	"slices"

	"github.com/vito/dang/v2/pkg/hm"
)

type droppedKey struct{}

// dropped is a node whose value goes nowhere. readable says that a callee
// may still read it, though it can't perform it.
type dropped struct {
	node     Node
	readable bool
}

// withDropped says, to the inference of n, that n's value goes nowhere:
// nothing reads it.
func withDropped(ctx context.Context, n Node) context.Context {
	return context.WithValue(ctx, droppedKey{}, dropped{node: n})
}

// withDroppedBlock says, to the inference of the body of a block passed to
// callee, of type ft, that its value goes nowhere, if so (see
// dropsBlockResult).
func withDroppedBlock(ctx context.Context, callee Node, ft *hm.FunctionType, body Node) context.Context {
	if !dropsBlockResult(ft) {
		return ctx
	}
	return context.WithValue(ctx, droppedKey{}, dropped{node: body, readable: !discardsBlock(callee)})
}

// blockDiscarders are the builtin functions that throw their block's result
// away without reading it, by their schemes (see BuiltinDef.DiscardsBlock).
var blockDiscarders = map[*hm.Scheme]bool{}

// discardsBlock reports whether callee names a builtin that throws its
// block's result away.
func discardsBlock(callee Node) bool {
	switch f := unwrapGrouped(callee).(type) {
	case *Symbol:
		return f.discardsBlock
	case *Select:
		return f.discardsBlock
	}
	return false
}

// passDropOn says, to the inference of tail, a tail of n (see passesDropOn),
// that its value goes nowhere if n's does, in the same way.
func passDropOn(ctx context.Context, n, tail Node) context.Context {
	d, _ := ctx.Value(droppedKey{}).(dropped)
	if !sameNode(d.node, n) {
		return ctx
	}
	d.node = tail
	return context.WithValue(ctx, droppedKey{}, d)
}

// isDropped reports whether n's value goes nowhere (see withDropped): it is
// never performed.
func isDropped(ctx context.Context, n Node) bool {
	d, _ := ctx.Value(droppedKey{}).(dropped)
	return sameNode(d.node, n)
}

// isDiscarded reports whether n's value goes nowhere and nothing reads it
// either.
func isDiscarded(ctx context.Context, n Node) bool {
	d, _ := ctx.Value(droppedKey{}).(dropped)
	return !d.readable && sameNode(d.node, n)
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

// mustUse is what a value of type t is, if it must be used: "query" or
// "mutation", or "" for any other value.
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
	}
	return ""
}

// mustUseWithin calls yield with the kind of each must-use value t is or
// holds, through lists, maps, unions and records' fields (see
// mustUseKind), until yield returns false. It reports whether yield never
// did. It says what a value holds (see operationsDisjoint), not whether
// dropping it drops anything: that is mustUse, the value's own type. What a
// fragment's record holds isn't known before its fields are, nor what a
// binding does before its type is: unready is called instead.
func mustUseWithin(t hm.Type, yield func(kind string) bool, unready func()) bool {
	switch v := hm.ResolveWeak(t).(type) {
	case hm.TypeVariable:
		if v.IsWeak() {
			unready()
		}
	case hm.NullableTypeVariable:
		if v.TypeVariable.IsWeak() {
			unready()
		}
	case hm.NonNullType:
		return mustUseWithin(v.Type, yield, unready)
	case ListType:
		return mustUseWithin(v.Type, yield, unready)
	case MapType:
		return mustUseWithin(v.Type, yield, unready)
	case *hm.UnionType:
		for _, option := range v.Options {
			if !mustUseWithin(option, yield, unready) {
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
		if v.awaitsFields() {
			unready()
			return true
		}
		for _, scheme := range v.Bindings(PublicVisibility) {
			if ft, mono := scheme.Type(); mono && !mustUseWithin(ft, yield, unready) {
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
// a query or a mutation. A declaration or an assignment keeps
// its value, and a block, an if or a case checked its tails itself.
func droppedValue(ctx context.Context, n Node, t hm.Type) error {
	if n == nil || t == nil || passesDropOn(n) || len(n.DeclaredSymbols()) > 0 || inferringProvisionally(ctx) {
		return nil
	}
	if _, assigns := n.(*Reassignment); assigns {
		return nil
	}
	kind := mustUse(t)
	if kind == "" {
		return nil
	}
	return droppedError(fmt.Errorf("%s: its value is dropped here; %s", neverUsed(kind), useIt(kind)), n)
}

// droppedError is err on n, which says what to do itself: a value dropped
// is no value used as its data, whatever pitfall n's errors are otherwise.
func droppedError(err error, n Node) error {
	located := NewInferError(err, n)
	located.Pitfall = nil
	return located
}

// localReads records which of a block's own locals its forms read, as they
// are inferred: a read is of the binding its name resolves to, so one of an
// inner binding of the same name isn't recorded here.
type localReads struct {
	// frame is where the block declares its locals, and outer the reads of
	// the block around it.
	frame TypeScope
	outer *localReads
	// form is the index of the form being inferred, first that of the first
	// form declaring each name, and last that of the last form reading it.
	form        int
	first, last map[string]int
}

type localReadsKey struct{}

// withLocalReads records the reads of the locals declared in env, a block's
// scope, by what is inferred with the context returned.
func withLocalReads(ctx context.Context, env hm.Env) (context.Context, *localReads) {
	outer, _ := ctx.Value(localReadsKey{}).(*localReads)
	reads := &localReads{frame: envFrame(env), outer: outer}
	return context.WithValue(ctx, localReadsKey{}, reads), reads
}

// declare records that form, just inferred, declared its names.
func (r *localReads) declare(form Node) {
	for _, name := range form.DeclaredSymbols() {
		if _, declared := r.first[name]; !declared {
			setIn(&r.first, name, r.form)
		}
	}
}

// resolve returns the frame binding name as seen from env, as resolveBinding
// does, but for a local declared where a null check refined an outer binding
// of its name (`if (m == null) { return }`, then `let m = ...`): its frame
// still marks the name as a refinement, and it is the local that is read.
func (r *localReads) resolve(env hm.Env, name string) TypeScope {
	switch e := env.(type) {
	case *OverlayTypeScope:
		if frame := r.resolve(e.primary, name); frame != nil {
			return frame
		}
		return r.resolve(e.lexical, name)
	case *Type:
		if _, bound := e.vars[name]; bound && (!e.narrowed[name] || r.declares(e, name)) {
			return e
		}
		if e.Parent != nil {
			return r.resolve(e.Parent, name)
		}
	}
	return nil
}

// declares reports whether frame is that of a block being inferred that has
// declared name.
func (r *localReads) declares(frame TypeScope, name string) bool {
	for ; r != nil; r = r.outer {
		if r.frame == frame {
			_, declared := r.first[name]
			return declared
		}
	}
	return false
}

// noteLocalRead records that s, resolved in env, is read, if it names a local
// of an enclosing block. The target of a plain assignment (`c = v`) isn't:
// that replaces what the local held without reading it.
func noteLocalRead(ctx context.Context, env hm.Env, s *Symbol) {
	reads, _ := ctx.Value(localReadsKey{}).(*localReads)
	if reads == nil {
		return
	}
	if target, _ := ctx.Value(assignTargetKey{}).(Node); target == Node(s) {
		return
	}
	frame := reads.resolve(env, s.Name)
	if frame == nil {
		return
	}
	for ; reads != nil; reads = reads.outer {
		if reads.frame == frame {
			setIn(&reads.last, s.Name, reads.form)
			return
		}
	}
}

// unusedLocals refuses each `let` of forms, a block's, holding a query or a
// mutation that no form below it reads, going by reads. types are the forms'
// types, nil for a form that failed. With used, the block's value is used,
// and a `let` that is its last form is that value.
//
// A `let` of a name the block has declared already is skipped when the block
// runs (see FieldDecl.Eval): the name keeps its first value, which is what
// is read, and nothing can read the second.
func unusedLocals(forms []Node, types []hm.Type, reads *localReads, used bool) []error {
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
		if first := reads.first[name]; first < i {
			if types[first] != nil {
				errs = append(errs, droppedError(fmt.Errorf("%s: `%s` is already declared in this block and keeps its first value; give this one another name", neverUsed(kind), name), decl))
			}
			continue
		}
		last, read := reads.last[name]
		read = read && last > i
		if tail, ok := forms[len(forms)-1].(*FieldDecl); ok && used && !read {
			read = tail.Name != nil && tail.Name.Name == name
		}
		for j := i + 1; j < len(forms) && !read; j++ {
			// A form that failed may have done so before reading it: its
			// own error is enough, if it names it at all.
			read = types[j] == nil && names(forms[j], name)
		}
		if read {
			continue
		}
		errs = append(errs, droppedError(fmt.Errorf("%s: nothing reads `%s`; %s", neverUsed(kind), name, useIt(kind)), decl))
	}
	return errs
}

// names reports whether name is written as an expression anywhere in n,
// whatever it is bound to there.
func names(n Node, name string) bool {
	found := false
	n.Walk(func(n Node) bool {
		if s, ok := n.(*Symbol); ok && s.Name == name {
			found = true
		}
		return !found
	})
	return found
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

// uncoveredError refuses c, a case whose value is discarded and whose arms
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
