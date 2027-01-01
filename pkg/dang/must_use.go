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
// `rescue` whose value goes nowhere passes that on to its tails, and a
// `handle` to its operand; a `handle` clause's value always goes nowhere. So
// does a block's result where the function it is passed to throws it away
// without reading it. A builtin declares that it does (each and loop, see
// BuiltinDef.DiscardsBlock), and a Dang function's body shows it: it calls
// its block parameter, and the value of every such call goes nowhere, by
// these same rules (see dropsResult):
//
//	tap[a, r](xs: [a]!, &f(x: a): r): [a]! { xs.each { x => f(x) }; xs }
//
// Any other callee may read what its block returns, whatever its signature
// says of it: map collects it, and `show[r](&b: r)` shows it. So may one that
// reads it on some path only, or that captures its parameter, and one only
// known by its type: an interface's method or a function value. Reading a
// query or a mutation is a use of it.
//
// A `case` whose value goes nowhere must also take every value of its
// operand, or have an else (see Case.uncoveredError): a value no arm takes
// makes it yield null, which is caught where the result is used, but a
// statement's result is used nowhere, so the value would silently do
// nothing. `else => {}` ignores the rest on purpose. Where a callee may read
// the null, it is a result as any other: `show { case (n) { 1 => "one" } }`
// shows null for 2. Whether the callee takes a null is its signature's to say:
// assert's block returns a Boolean!, so there the same case is a type error.

import (
	"context"
	"fmt"
	"reflect"
	"slices"

	"github.com/vito/dang/v2/pkg/hm"
)

type droppedKey struct{}

// dropped is a node whose value goes nowhere: if by is set, only if the
// function declaring by, a block parameter, never reads what a call of it
// gives. That is known once every body is inferred (see checkDrops).
type dropped struct {
	node Node
	by   *Effect
}

// withDropped says, to the inference of n, that n's value goes nowhere.
func withDropped(ctx context.Context, n Node) context.Context {
	return context.WithValue(ctx, droppedKey{}, dropped{node: n})
}

// withDroppedBlock says, to the inference of body, the body of a block passed
// for a parameter of type param, that its value goes nowhere if the callee
// throws it away: a builtin's declaration says so, and a Dang function's body.
// A parameter of any other callee, a function value or an interface's method,
// has no effect: that callee may read what the block gives.
func withDroppedBlock(ctx context.Context, param *hm.FunctionType, body Node) context.Context {
	switch e := param.Effect().(type) {
	case builtinParam:
		if e.dropsResult {
			return withDropped(ctx, body)
		}
	case *Effect:
		if e != nil && e.kind == effParam {
			return context.WithValue(ctx, droppedKey{}, dropped{node: body, by: e})
		}
	}
	return ctx
}

// paramDrop is an error to report if by's function never reads its result.
type paramDrop struct {
	by  *Effect
	err error
}

// resultFlow is a call of the parameter from whose result is that of a block
// passed for the parameter to: it is read if that is.
type resultFlow struct{ from, to *Effect }

// reportDropped returns err, about a dropped value, or, for one dropped only
// if by's function drops it, leaves it to the solver.
func reportDropped(ctx context.Context, by *Effect, err error) error {
	if by == nil {
		return err
	}
	if s, ok := ctx.Value(effSolverKey{}).(*effectSolver); ok {
		s.drops = append(s.drops, paramDrop{by: by, err: err})
	}
	return nil
}

// noteParamResult records what becomes of the result of a call, at node, of
// the block parameter callee.
func noteParamResult(ctx context.Context, callee *Effect, node Node) {
	if callee.kind != effParam {
		return
	}
	callee.called = true
	by, ok := droppedBy(ctx, node)
	s, solving := ctx.Value(effSolverKey{}).(*effectSolver)
	switch {
	case !ok || !solving:
		callee.resultRead = true
	case by != nil:
		s.resultFlows = append(s.resultFlows, resultFlow{from: callee, to: by})
	}
}

// dropsResult reports whether the function declaring e, a block parameter,
// calls it and never reads what it gives. One whose body failed to infer, or
// never calls it, isn't known to.
func (e *Effect) dropsResult() bool {
	return e.owner != nil && e.owner.checked && e.called && !e.resultRead
}

// checkDrops reports the values dropped by the functions their blocks are
// passed to. A function that hands the result of its own block parameter to
// another's block reads it if the other does.
func (s *effectSolver) checkDrops() {
	for _, r := range s.replaced {
		// Another function may run in this one's place.
		for _, param := range fnParams(r.slot) {
			if isDeclaredParam(param) {
				effectOf(param).resultRead = true
			}
		}
	}
	for changed := true; changed; {
		changed = false
		for _, f := range s.resultFlows {
			if !f.from.resultRead && !f.to.dropsResult() {
				f.from.resultRead, changed = true, true
			}
		}
	}
	for _, d := range s.drops {
		if d.by.dropsResult() {
			s.report(d.err)
		}
	}
}

// droppedWhy says, after a dropped value, which function drops it.
func droppedWhy(by *Effect) string {
	if by == nil {
		return ""
	}
	return fmt.Sprintf(" (`%s` ignores what `%s` gives)", by.owner.name, by.name)
}

// passDropOn says, to the inference of tail, a tail of n (see passesDropOn),
// that its value goes nowhere if n's does.
func passDropOn(ctx context.Context, n, tail Node) context.Context {
	by, ok := droppedBy(ctx, n)
	if !ok {
		return ctx
	}
	return context.WithValue(ctx, droppedKey{}, dropped{node: tail, by: by})
}

// isDropped reports whether n's value goes nowhere, or may (see dropped).
func isDropped(ctx context.Context, n Node) bool {
	_, ok := droppedBy(ctx, n)
	return ok
}

// droppedBy is isDropped, and returns the block parameter it depends on.
func droppedBy(ctx context.Context, n Node) (by *Effect, ok bool) {
	d, _ := ctx.Value(droppedKey{}).(dropped)
	if !sameNode(d.node, n) {
		return nil, false
	}
	return d.by, true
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
// "mutation" or "command", "request" for either of the first two
// (`if (c) { fetch } else { save }`), "effect" for a command or one of them,
// or "" for any other value.
//
// Not a list of them: a list of mutations may be sent elsewhere, which a
// statement's type can't tell from `ids.map { … }` dropping one.
func mustUse(t hm.Type) string {
	switch x := unwrapNonNull(hm.ResolveWeak(t)).(type) {
	case *hm.UnionType:
		kind := ""
		for i, option := range x.Options {
			switch k := mustUse(option); {
			case k == "":
				return ""
			case i == 0:
				kind = k
			case k == kind:
			case k == "command" || k == "effect" || kind == "command" || kind == "effect":
				kind = "effect"
			default:
				kind = "request"
			}
		}
		return kind
	case *Type:
		switch {
		case isGraphQLQuery(x):
			return "query"
		case isGraphQLMutation(x):
			return "mutation"
		case isStdWebType(x, "Cmd"):
			return "command"
		}
	}
	return ""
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
	by, _ := droppedBy(ctx, n)
	return reportDropped(ctx, by, droppedError(fmt.Errorf("%s: its value is dropped here%s; %s", neverUsed(kind), droppedWhy(by), useIt(ctx, kind, n)), n))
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

// unusedLocals refuses each `let` of forms, a block's, holding a query, a
// mutation or a command that no form below it reads, going by reads. types
// are the forms' types, nil for a form that failed. A `let` that is the last
// form is the block's value, so it is used unless the block's is dropped (by
// is as in dropped).
//
// A `let` of a name the block has declared already is skipped when the block
// runs (see FieldDecl.Eval): the name keeps its first value, which is what
// is read, and nothing can read the second.
func unusedLocals(ctx context.Context, forms []Node, types []hm.Type, reads *localReads, by *Effect, dropped bool) []error {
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
		var unless *Effect
		if tail, ok := forms[len(forms)-1].(*FieldDecl); ok && !read && tail.Name != nil && tail.Name.Name == name {
			read, unless = !dropped, by
		}
		for j := i + 1; j < len(forms) && !read; j++ {
			// A form that failed may have done so before reading it: its
			// own error is enough, if it names it at all.
			read = types[j] == nil && names(forms[j], name)
		}
		if read {
			continue
		}
		err := droppedError(fmt.Errorf("%s: nothing reads `%s`%s; %s", neverUsed(kind), name, droppedWhy(unless), useIt(ctx, kind, decl)), decl)
		if err := reportDropped(ctx, unless, err); err != nil {
			errs = append(errs, err)
		}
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

// uncoveredError refuses c, a case whose value goes nowhere and whose arms
// may take none of its operand's values (it isn't exhaustive): it names the
// values they leave out, which would do nothing.
func (c *Case) uncoveredError(env hm.Env, exprType hm.Type, values []Node, by *Effect) error {
	missing, closed := c.uncovered(env, exprType, values)
	if !closed || len(missing) == 0 {
		return NewInferError(fmt.Errorf("this case on %s has no else, and its value is unused%s, so a value no arm takes does nothing: add `else => {}` to ignore the rest", exprType, droppedWhy(by)), c)
	}
	what, ignore := "those do nothing: add arms", "them"
	if len(missing) == 1 {
		what, ignore = "it does nothing: add an arm", "it"
	}
	return NewInferError(fmt.Errorf("this case covers no %s (of %s), and its value is unused%s, so %s, or `else => {}` to ignore %s", joinProse(missing, "or"), exprType, droppedWhy(by), what, ignore), c)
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
	case "command":
		return "this command is never performed"
	case "effect":
		return "this command, query or mutation is never performed"
	}
	return "this query or mutation is never run or sent"
}

// useIt says what to do with a value of kind, dropped at n: perform it. On
// the web target, what performs it depends on where n is (see webAdvice).
func useIt(ctx context.Context, kind string, n SourceLocatable) string {
	switch kind {
	case "command":
		return "a command does nothing until it is emitted: `emit` it"
	case "effect":
		return "it only describes what to do: match which it is with `case`, and `emit` the command, or fetch or send the request"
	}
	if isWebTarget(ctx) {
		describes, web, perform := "it only describes a request", "match which it is with `case`, and `emit fetch(...).result { r => ... }` the query, or `emit send(...).result { r => ... }` the mutation", "perform"
		switch kind {
		case "query":
			describes, web, perform = "a query only describes a read", "fetch it, `emit fetch(...).attempt(onSuccess: ..., onError: ...)`", "fetch"
		case "mutation":
			describes, web, perform = "a mutation only describes a change", "send it, `emit send(...).attempt(onSuccess: ..., onError: ...)`", "send"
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
	switch kind {
	case "query":
		return "a query block only describes a read: run it, `GraphQL.run(...)`"
	case "mutation":
		return "a mutation block only describes a change: send it, `GraphQL.send(...)`"
	}
	return "it only describes a request: match which it is with `case`, and run the query, `GraphQL.run(...)`, or send the mutation, `GraphQL.send(...)`"
}
