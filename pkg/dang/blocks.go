package dang

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/vito/dang/v2/pkg/hm"
)

// Blocking.
//
// Besides what it writes, a function's effect has flags: what running it may
// do that its type doesn't say. There is one, `blocks`: calling it may wait on
// the world outside the program. Flags are inferred, never declared; a
// declaration can only restrict them, as @nonblocking forbids `blocks`.
//
// A body blocks when it does so itself (a source):
//
//   - GraphQL it runs outside a query block: a leaf read, a `.{{ }}`
//     selection, the null check of a nullable handle escaping the chain, a
//     `case` asking an interface or union value its type, or GraphQL.run.
//     Building a chain runs nothing, nor does a query block, whose queries
//     its host sends;
//   - a builtin marked Blocks (Time.sleep);
//   - calling a function value Dang can't see into: one read off a field, an
//     interface's member, or any other function value whose provenance isn't
//     lexical, unless its type says @nonblocking;
//
// or when it calls a body that blocks. Hoisting infers callers before their
// callees, so calls are edges (Effect.calls) and the solver resolves them once
// inference is done, like checkJSOnly's reaches; the result stays on each
// Effect (resolved), for importers' solvers and hover. A closure passed as an
// argument is called by the callee, so its flags are the caller's, unless the
// parameter is @nonblocking: then it is checked against that instead.
//
// @nonblocking binds a function or method, every implementation of an
// interface member, and the closures passed for a parameter (and,
// forwarded, the parameters of the caller passing its own). A bound body that
// blocks is an error naming what blocks and through which calls. Compiled to
// JS, every entry point is @nonblocking: every source is an error.
//
// `blocks` is not purity: builtins that run their blocks lazily or in
// parallel require them not to write (requirePure), and nothing more, so
// `xs.map { c => c.stdout }` fans out as before.

// effFlags is a set of effect flags.
type effFlags uint8

const (
	// effBlocks: running the function may wait on the world outside it.
	effBlocks effFlags = 1 << iota
)

// allEffFlags lists the flags, for iterating them.
var allEffFlags = []effFlags{effBlocks}

func (f effFlags) String() string {
	var names []string
	if f&effBlocks != 0 {
		names = append(names, "blocks")
	}
	return strings.Join(names, ", ")
}

// effSource is where a body has a flag itself: what it does at node, and a
// hint for doing it otherwise. unknown marks a call of a function value Dang
// can't see into, which blocks only as far as Dang knows.
type effSource struct {
	node    Node
	what    string
	hint    string
	unknown bool
}

// effCall is an edge of the call graph: the body calls eff at node, as name.
type effCall struct {
	eff  *Effect
	node Node
	name string
	// stored marks a function assigned over a method, at node.
	stored bool
}

// effResolved is what solving found of a body: its flags, and for each the
// first step toward a source: a call, or nil for a source of its own.
type effResolved struct {
	flags effFlags
	via   map[effFlags]*effCall
}

// blockingCheck is a solver's state for checkBlocking.
type blockingCheck struct {
	// js reports every source: compiled to JS, every entry point is
	// @nonblocking.
	js bool
	// bodies are the function bodies inferred, and top the top-level code.
	bodies []*Effect
	top    *Effect
	// errs are refusals found during inference, of function values Dang
	// can't see into passed for @nonblocking parameters.
	errs []effFlagErr
}

type effFlagErr struct {
	node Node
	msg  string
}

type compilingJSKey struct{}

// withCompilingToJS marks ctx for checking a program compiled to JS.
func withCompilingToJS(ctx context.Context) context.Context {
	return context.WithValue(ctx, compilingJSKey{}, true)
}

func compilingToJS(ctx context.Context) bool {
	js, _ := ctx.Value(compilingJSKey{}).(bool)
	return js
}

func blockingSolver(ctx context.Context) *effectSolver {
	s, _ := ctx.Value(effSolverKey{}).(*effectSolver)
	return s
}

// noteBody records a function body entering inference.
func noteBody(ctx context.Context, eff *Effect) {
	if s := blockingSolver(ctx); s != nil {
		s.blocking.bodies = append(s.blocking.bodies, eff)
	}
}

// flagTarget returns the body the code being inferred belongs to: the
// innermost function body, or the top-level code.
func flagTarget(ctx context.Context) *Effect {
	if fr := bodyFrame(ctx); fr != nil {
		return fr.eff
	}
	s := blockingSolver(ctx)
	if s == nil {
		return nil
	}
	if s.blocking.top == nil {
		s.blocking.top = newClosureEffect("top-level code")
	}
	return s.blocking.top
}

// markFlag records that the code being inferred has flag f itself, at node.
func markFlag(ctx context.Context, f effFlags, src *effSource) {
	eff := flagTarget(ctx)
	if eff == nil {
		return
	}
	eff.flags |= f
	if eff.sources == nil {
		eff.sources = map[effFlags]*effSource{}
	}
	if _, ok := eff.sources[f]; !ok {
		eff.sources[f] = src
	}
}

// markBlocks records that the code being inferred blocks at node.
func markBlocks(ctx context.Context, node Node, what, hint string) {
	markFlag(ctx, effBlocks, &effSource{node: node, what: what, hint: hint})
}

const (
	hintGraphQL = "put it in a query block and compute with the data in .map"
	hintUnknown = "call the function by name instead, or take it as a @nonblocking parameter, so what is passed there is checked"
)

// markGraphQLBlocks records GraphQL run at node outside a query block.
func markGraphQLBlocks(ctx context.Context, node Node, what string) {
	if inQueryBlock(ctx) {
		return
	}
	markBlocks(ctx, node, what, hintGraphQL)
}

// noteFlagCall records a call of callee, at node: its flags are the
// caller's.
func noteFlagCall(ctx context.Context, callee *Effect, node Node, name string) {
	if callee.kind != effClosure {
		return
	}
	eff := flagTarget(ctx)
	if eff == nil || eff == callee {
		return
	}
	eff.calls = append(eff.calls, effCall{eff: callee, node: node, name: name})
}

// absorbCallee records the flags of calling a function of type fnType (fun
// the expression naming it) at node, beyond absorbCall: a builtin's, or for
// a function value Dang can't see into, `blocks`.
func absorbCallee(ctx context.Context, env hm.Env, fnType hm.Type, node, fun Node, name string) {
	if fnTypeOf(fnType) == nil {
		return
	}
	switch unwrapGrouped(fun).(type) {
	case *Symbol, *Select, *FunctionRef:
	default:
		// A function read out of a list, returned by a call, ...: any
		// value of its type, whatever effect the type was inferred with.
		if !inQueryBlock(ctx) {
			markFlag(ctx, effBlocks, &effSource{
				node:    node,
				what:    fmt.Sprintf("calls `%s`, a function value whose code Dang can't see", name),
				hint:    hintUnknown,
				unknown: true,
			})
		}
		return
	}
	if sym, ok := unwrapGrouped(fun).(*Symbol); ok {
		if owner := selfFieldOwner(env, sym.Name); owner != nil {
			// A field of self, read by its bare name: as `self.name`.
			if !memberNonblocking(owner, sym.Name) && !inQueryBlock(ctx) {
				markFlag(ctx, effBlocks, &effSource{
					node:    node,
					what:    fmt.Sprintf("calls `%s`, a function stored in a field, whose code Dang can't see", sym.Name),
					hint:    hintUnknown,
					unknown: true,
				})
			}
			return
		}
	}
	if sel, ok := unwrapGrouped(fun).(*Select); ok {
		if gqlListReceiver(sel.Receiver) {
			// A list method of a list of GraphQL objects fetches the list.
			markGraphQLBlocks(ctx, node, fmt.Sprintf("fetches a GraphQL list for `.%s`", sel.Field.Name))
			return
		}
		if iface := dangInterfaceOf(sel.Receiver); iface != nil {
			markDispatch(ctx, iface, sel.Field.Name, node)
			return
		}
		if owner := fieldFunctionOwner(sel); owner != nil {
			if !memberNonblocking(owner, sel.Field.Name) {
				markFlag(ctx, effBlocks, &effSource{
					node:    node,
					what:    fmt.Sprintf("calls `%s`, a function stored in a field, whose code Dang can't see", sel.Field.Name),
					hint:    hintUnknown,
					unknown: true,
				})
			}
			return
		}
	}
	e := anyEffectOf(fnType)
	switch {
	case e == nil:
		if !unknownCallee(ctx, env, fun) {
			return
		}
		markFlag(ctx, effBlocks, &effSource{
			node:    node,
			what:    fmt.Sprintf("calls `%s`, a function value whose code Dang can't see", name),
			hint:    hintUnknown,
			unknown: true,
		})
	case e.kind == effOpaque:
		if e.flags&effBlocks != 0 {
			markBlocks(ctx, node, e.sourceWhat(name), e.sourceHint())
		}
	}
}

// flagArg handles a function value passed at argNode for a parameter of a
// callee that may call it, when Dang can't see its code: a builtin's flags
// are the caller's, and anything else blocks, which a @nonblocking parameter
// (nb its reason) refuses.
func flagArg(ctx context.Context, callee, nb string, argType hm.Type, argNode Node) {
	if fnTypeOf(argType) == nil {
		return
	}
	e := anyEffectOf(argType)
	if e != nil && e.kind == effOpaque {
		if e.flags&effBlocks == 0 {
			return
		}
		if nb == "" {
			markBlocks(ctx, argNode, e.sourceWhat(calleeNameOf(argNode)), e.sourceHint())
			return
		}
		reportFlagArg(ctx, argNode, fmt.Sprintf("%s, so `%s` must not block, but it %s; %s", nb, calleeNameOf(argNode), e.sourceWhat(calleeNameOf(argNode)), e.sourceHint()))
		return
	}
	if inQueryBlock(ctx) || graphQLCallee(argNode) {
		return
	}
	if sel, ok := unwrapFnRef(argNode).(*Select); ok {
		if iface := dangInterfaceOf(sel.Receiver); iface != nil {
			if dispatchNonblocking(iface, sel.Field.Name) {
				return
			}
		} else if owner := fieldFunctionOwner(sel); owner == nil || memberNonblocking(owner, sel.Field.Name) {
			// A method Go defines, or a @nonblocking field.
			return
		}
	}
	what := fmt.Sprintf("passes `%s` to `%s`, a function value whose code Dang can't see", calleeNameOf(argNode), callee)
	if nb == "" {
		markFlag(ctx, effBlocks, &effSource{node: argNode, what: what, hint: hintUnknown, unknown: true})
		return
	}
	reportFlagArg(ctx, argNode, fmt.Sprintf("%s, so `%s` must not block, but Dang can't see its code; %s", nb, calleeNameOf(argNode), hintUnknown))
}

func reportFlagArg(ctx context.Context, node Node, msg string) {
	if s := blockingSolver(ctx); s != nil {
		s.blocking.errs = append(s.blocking.errs, effFlagErr{node: node, msg: msg})
	}
}

// sourceWhat describes calling an opaque function named name.
func (e *Effect) sourceWhat(name string) string {
	if e.name != "" {
		name = e.name
	}
	return fmt.Sprintf("calls `%s`, which blocks", name)
}

func (e *Effect) sourceHint() string {
	return e.nonblocking
}

// newBlockingBuiltinEffect returns the effect of a builtin marked Blocks:
// hint suggests what to do instead.
func newBlockingBuiltinEffect(name, hint string) *Effect {
	return &Effect{kind: effOpaque, name: name, flags: effBlocks, nonblocking: hint}
}

// opaqueBuiltinEffect is the effect of every builtin that doesn't block.
var opaqueBuiltinEffect = &Effect{kind: effOpaque, name: ""}

// newNonblockingFieldEffect returns the effect of a function-typed field
// declared @nonblocking.
func newNonblockingFieldEffect(why string) *Effect {
	return &Effect{kind: effOpaque, nonblocking: why}
}

// nonblockingParam returns why closures passed for a parameter of type t may
// not block, or "".
func nonblockingParam(t hm.Type) string {
	if e := anyEffectOf(t); e != nil && (e.kind == effParam || e.kind == effOpaque) && e.flags == 0 {
		return e.nonblocking
	}
	return ""
}

// dangInterfaceOf returns the Dang interface a receiver is a value of: what
// a member selected off it runs is up to the value's type.
func dangInterfaceOf(recv Node) *Type {
	if recv == nil {
		return nil
	}
	t, ok := unwrapNonNull(recv.GetInferredType()).(*Type)
	if !ok || t.Kind != InterfaceKind || t.SourceSchema != nil {
		return nil
	}
	return t
}

// markDispatch records a read of member name through interface iface, at
// node: what it runs is up to the value's type, so it blocks unless the
// member is @nonblocking, which binds every implementation.
func markDispatch(ctx context.Context, iface *Type, name string, node Node) {
	if dispatchNonblocking(iface, name) {
		return
	}
	markFlag(ctx, effBlocks, &effSource{
		node:    node,
		what:    fmt.Sprintf("calls `%s.%s`, an interface member, which may run any implementation", iface.Origin().Named, name),
		hint:    fmt.Sprintf("declare `%s.%s` @nonblocking, binding every implementation", iface.Origin().Named, name),
		unknown: true,
	})
}

// fieldFunctionOwner returns the Dang object type sel reads a function
// stored in a field of: not a method, whose code Dang sees.
func fieldFunctionOwner(sel *Select) *Type {
	if sel.Receiver == nil || sel.Field == nil {
		return nil
	}
	t, ok := unwrapNonNull(sel.Receiver.GetInferredType()).(*Type)
	if !ok || t.SourceSchema != nil || t.Kind != ObjectKind {
		return nil
	}
	origin := t.Origin()
	if (origin.methods == nil && origin.Named != "") || origin.methods[sel.Field.Name] {
		// Neither a declared object type nor a record (a module, say),
		// or a method.
		return nil
	}
	if _, ok := origin.LocalSchemeOf(sel.Field.Name); !ok {
		return nil
	}
	return origin
}

// selfFieldOwner returns the declared object type whose non-method field a
// bare name resolves to in env, or nil.
func selfFieldOwner(env hm.Env, name string) *Type {
	t, ok := resolveBinding(env, name).(*Type)
	if !ok || t.Kind != ObjectKind || t.SourceSchema != nil {
		return nil
	}
	o := t.Origin()
	if o.methods == nil || o.methods[name] {
		return nil
	}
	return o
}

// isMethodSelect reports whether sel names a method of a declared object
// type, whose body (and what is assigned over it) Dang sees.
func isMethodSelect(sel *Select) bool {
	if sel.Receiver == nil || sel.Field == nil {
		return false
	}
	t, ok := unwrapNonNull(sel.Receiver.GetInferredType()).(*Type)
	return ok && t.Origin().methods[sel.Field.Name]
}

// gqlListReceiver reports whether recv is a list of GraphQL objects still to
// be fetched: a chain, not data.
func gqlListReceiver(recv Node) bool {
	if recv == nil {
		return false
	}
	t := unwrapNonNull(recv.GetInferredType())
	switch t.(type) {
	case GraphQLListType, ListType:
		return gqlChainType(t) != nil
	}
	return false
}

// launderFunctionValue returns t, the type of value bound to a name, without
// its function effect when value isn't lexically a function (a name, `&x`,
// a block or a method): a function read out of a list or returned by a call
// may be any value of its type, whatever effect the type was inferred with.
// Calling the name is then calling a function Dang can't see into. A closure
// writing outside itself keeps its effect: it can't have been stored.
func launderFunctionValue(t hm.Type, value Node) hm.Type {
	switch unwrapGrouped(value).(type) {
	case *Symbol, *FunctionRef, *BlockArg, *FunDecl, *Select:
		return t
	}
	return launderFunctionType(t, value)
}

// launderFunctionType returns t, if a function type, without its effect:
// the type of a function value that may be any of several (made at node),
// such as a list's elements, which take the effect of whichever was typed
// first. A closure writing outside itself keeps its effect, which writes are
// checked by: it can't be stored, so it is the only one there can be.
func launderFunctionType(t hm.Type, node Node) hm.Type {
	ft := fnTypeOf(t)
	e := anyEffectOf(t)
	if ft == nil || e == nil || e.impure() {
		return t
	}
	var eff hm.Effect
	if e.kind == effClosure && len(e.params) > 0 {
		// A closure calling outer parameters keeps what it requires of
		// them (purity), checked through its effect, but blocks as any
		// function Dang can't see into.
		u := newClosureEffect(e.name)
		u.params = e.params
		u.flags = effBlocks
		u.sources = map[effFlags]*effSource{effBlocks: {
			node:    node,
			what:    "calls a function value whose code Dang can't see",
			hint:    hintUnknown,
			unknown: true,
		}}
		eff = u
	}
	laundered := ft.WithEffect(eff)
	if _, ok := t.(hm.NonNullType); ok {
		return hm.NonNullType{Type: laundered}
	}
	return laundered
}

// unwrapFnRef returns what `&x` refers to.
func unwrapFnRef(n Node) Node {
	n = unwrapGrouped(n)
	if ref, ok := n.(*FunctionRef); ok {
		return unwrapGrouped(ref.Expr)
	}
	return n
}

// unknownCallee reports whether fun, a callee whose type has no effect, is a
// function value Dang can't see into: a local holding one, or the result of
// an expression. Anything else without an effect is a name Dang knows: a
// selection of a GraphQL field (classified where it is selected) or of a
// method Go defines, or a constructor.
func unknownCallee(ctx context.Context, env hm.Env, fun Node) bool {
	if inQueryBlock(ctx) || graphQLCallee(fun) {
		return false
	}
	switch x := unwrapGrouped(fun).(type) {
	case *Select:
		// Dang objects' fields and interfaces' members are classified
		// by absorbCallee; a module's binding is as its bare name, and
		// any other selection is Go's.
		if x.Receiver != nil {
			if t, ok := unwrapNonNull(x.Receiver.GetInferredType()).(*Type); ok && t.importedAs != "" {
				return true
			}
		}
		return false
	case *Symbol:
		if scope, ok := env.(TypeScope); ok {
			if _, isType := scope.NamedType(x.Name); isType {
				return false
			}
		}
		return true
	case *FunctionRef:
		return unknownCallee(ctx, env, x.Expr)
	}
	return true
}

// graphQLCallee reports whether fun names a GraphQL field, whose running is
// classified where it is selected (graphql_check.go).
func graphQLCallee(fun Node) bool {
	switch x := unwrapGrouped(fun).(type) {
	case *Symbol:
		return x.gqlEntry != nil
	case *Select:
		if x.gqlEntry != nil || x.gqlChain {
			return true
		}
		return x.Receiver != nil && selectsGraphQL(x.Receiver.GetInferredType())
	case *FunctionRef:
		return graphQLCallee(x.Expr)
	}
	return false
}

// noteFunctionStore handles value, a function of type valueType, assigned
// over a member of type targetType: a method's calls may run it instead of
// its body, and a @nonblocking field's value must not block.
func noteFunctionStore(ctx context.Context, target Node, targetType, valueType hm.Type, value Node) {
	te := anyEffectOf(targetType)
	if te == nil || fnTypeOf(valueType) == nil {
		return
	}
	ve := anyEffectOf(valueType)
	name := calleeNameOf(value)
	_, member := unwrapGrouped(target).(*Select)
	if sym, ok := unwrapGrouped(target).(*Symbol); ok && te.kind == effClosure && te.nbOwner != nil && sym.Name == te.nbMember {
		// A method of self, assigned by its bare name.
		member = true
	}
	if !member && !(te.kind == effOpaque && te.nonblocking != "") {
		// A local holding a function: its calls are this body's, so what
		// it now holds is as if called here. (The local's type keeps the
		// effect of what it held first, so its calls can't tell.)
		switch {
		case inQueryBlock(ctx) || graphQLCallee(value):
		case ve != nil && ve.kind == effClosure:
			noteFlagCall(ctx, ve, value, name)
		case ve != nil && ve.kind == effParam:
			// Calls of a parameter are the caller's, as ever.
		case ve != nil && ve.kind == effOpaque:
			if ve.flags&effBlocks != 0 {
				markBlocks(ctx, value, ve.sourceWhat(name), ve.sourceHint())
			}
		default:
			markFlag(ctx, effBlocks, &effSource{node: value, what: fmt.Sprintf("assigns `%s`, a function value whose code Dang can't see, to a local it calls", name), hint: hintUnknown, unknown: true})
		}
		return
	}
	if sel, ok := unwrapGrouped(target).(*Select); ok && te.kind == effClosure && !isMethodSelect(sel) && te.nbOwner == nil {
		// A record's field: its calls count as unknown already.
		return
	}
	nb := ""
	switch te.kind {
	case effClosure:
		if why := te.nonblockingWhy(); why != "" {
			// A @nonblocking method: what is assigned over it is checked
			// here, like an argument for a @nonblocking parameter, so its
			// callers can go on trusting it (and a shared module's
			// method isn't touched).
			nb = fmt.Sprintf("`%s` is @nonblocking", te.name)
			if why != nbDeclared {
				nb = fmt.Sprintf("`%s` is @nonblocking (%s)", te.name, why)
			}
		}
	case effOpaque:
		nb = te.nonblocking
	}
	switch {
	case nb != "":
		s := blockingSolver(ctx)
		if s == nil {
			return
		}
		switch {
		case ve != nil && ve.kind == effClosure:
			p := newParamEffect(nil, "")
			p.nonblocking = nb
			s.bindings = append(s.bindings, effBinding{param: p, arg: ve, argNode: value, callee: name})
		case ve != nil && ve.kind == effParam:
			if ve.nonblocking == "" {
				ve.nonblocking = fmt.Sprintf("`%s` stores `%s` where %s", ve.owner.name, ve.name, nb)
			}
		default:
			flagArg(ctx, name, nb, valueType, value)
		}
	case te.kind == effClosure:
		switch {
		case ve != nil && ve.kind == effClosure:
			te.stored = append(te.stored, effCall{eff: ve, node: value, name: name, stored: true})
		case ve != nil && ve.kind == effOpaque && ve.flags&effBlocks == 0:
		case ve != nil && ve.kind == effParam && ve.nonblocking != "":
			// Checked where the function is passed.
		default:
			// Anything else, a parameter's whose callers' arguments are
			// checked against nothing, say, Dang can't see.
			if graphQLCallee(value) {
				return
			}
			u := newClosureEffect(name)
			src := &effSource{node: value, what: fmt.Sprintf("calls `%s`, assigned over it, whose code Dang can't see", name), hint: hintUnknown, unknown: true}
			if ve != nil && ve.kind == effOpaque {
				src = &effSource{node: value, what: ve.sourceWhat(name), hint: ve.sourceHint()}
			}
			u.flags, u.sources = effBlocks, map[effFlags]*effSource{effBlocks: src}
			te.stored = append(te.stored, effCall{eff: u, node: value, name: name, stored: true})
		}
	}
}

// resolveFlags resolves the flags of every body reachable from bodies.
func resolveFlags(bodies []*Effect) {
	var all []*Effect
	seen := map[*Effect]bool{}
	visit := func(e *Effect) {
		if e != nil && !seen[e] {
			seen[e] = true
			all = append(all, e)
		}
	}
	for _, e := range bodies {
		visit(e)
	}
	for i := 0; i < len(all); i++ {
		for _, c := range all[i].calls {
			visit(c.eff)
		}
		for _, c := range all[i].stored {
			visit(c.eff)
		}
		visit(all[i].ctorBody)
	}
	for _, e := range all {
		e.resolved = &effResolved{flags: e.flags, via: map[effFlags]*effCall{}}
		for f := range e.sources {
			e.resolved.via[f] = nil
		}
	}
	has := func(e *Effect, f effFlags) bool { return e.resolved != nil && e.resolved.flags&f != 0 }
	// What a caller gets of a callee: a @nonblocking callee doesn't block
	// its callers, whatever its body does, which is reported at it.
	passes := func(e *Effect, f effFlags) bool {
		return has(e, f) && !(f == effBlocks && e.nonblockingWhy() != "")
	}
	for changed := true; changed; {
		changed = false
		for _, e := range all {
			for _, f := range allEffFlags {
				if has(e, f) {
					continue
				}
				for _, edges := range [][]effCall{e.calls, e.stored} {
					for i := range edges {
						if c := &edges[i]; !has(e, f) && passes(c.eff, f) {
							e.resolved.flags |= f
							e.resolved.via[f] = c
							changed = true
						}
					}
				}
				if !has(e, f) && e.ctorBody != nil && passes(e.ctorBody, f) {
					e.resolved.flags |= f
					e.resolved.via[f] = &effCall{eff: e.ctorBody, name: e.ctorBody.name + "'s field defaults"}
					changed = true
				}
			}
		}
	}
}

// flagPath follows a resolved flag from e to its source: the calls on the
// way, and the source.
func flagPath(e *Effect, f effFlags) ([]*effCall, *effSource) {
	var path []*effCall
	seen := map[*Effect]bool{}
	for e != nil && !seen[e] && e.resolved != nil {
		seen[e] = true
		c := e.resolved.via[f]
		if c == nil {
			return path, e.sources[f]
		}
		path = append(path, c)
		e = c.eff
	}
	return path, nil
}

// describeFlag renders why e has flag f: "<first node>, <message>".
func describeBlocking(e *Effect) (Node, string, string) {
	path, src := flagPath(e, effBlocks)
	if src == nil {
		return nil, "", ""
	}
	if len(path) == 0 {
		return src.node, src.what, src.hint
	}
	steps := path
	stored := path[0].stored
	if stored {
		steps = path[1:]
	}
	var via []string
	for _, c := range steps {
		if c.name != "" && c.eff.name != "block" {
			via = append(via, "`"+c.name+"`")
		}
	}
	msg := src.what
	if len(via) > 0 {
		msg = fmt.Sprintf("calls %s, which %s", strings.Join(via, " → "), src.what)
	}
	if stored {
		msg = fmt.Sprintf("`%s` is assigned over it here, and %s", path[0].name, msg)
	} else if len(via) > 0 {
		msg = "it " + msg
	}
	if loc := locationOf(src.node); loc != "" {
		msg += " (" + loc + ")"
	}
	first := path[0].node
	if first == nil {
		first = src.node
	}
	return first, msg, src.hint
}

func locationOf(n Node) string {
	if n == nil {
		return ""
	}
	loc := n.GetSourceLocation()
	if loc == nil || loc.Filename == "" {
		return ""
	}
	return fmt.Sprintf("%s:%d", filepath.Base(loc.Filename), loc.Line)
}

// checkBlocking resolves flags and reports bodies @nonblocking binds that
// block.
func (s *effectSolver) checkBlocking(errs *effErrors) {
	bodies := append([]*Effect(nil), s.blocking.bodies...)
	if s.blocking.top != nil {
		bodies = append(bodies, s.blocking.top)
	}
	for _, b := range s.bindings {
		bodies = append(bodies, b.arg)
	}
	resolveFlags(bodies)

	for _, e := range s.blocking.errs {
		errs.add(e.node, e.msg)
	}

	reported := map[*Effect]bool{}
	for _, e := range s.blocking.bodies {
		if reported[e] {
			continue
		}
		reported[e] = true
		why := e.nonblockingWhy()
		if why == "" || e.resolved == nil || e.resolved.flags&effBlocks == 0 {
			continue
		}
		node, msg, hint := describeBlocking(e)
		if node == nil {
			continue
		}
		subject := fmt.Sprintf("`%s` is @nonblocking (%s)", e.name, why)
		if why == nbDeclared {
			subject = fmt.Sprintf("`%s` is @nonblocking", e.name)
		}
		errs.add(node, withHint(fmt.Sprintf("%s, but it blocks here: %s", subject, msg), hint))
	}

	for _, b := range s.bindings {
		if b.param.nonblocking == "" || b.arg.kind != effClosure || b.arg.resolved == nil || b.arg.resolved.flags&effBlocks == 0 {
			continue
		}
		subject := "this block"
		if _, isBlock := b.argNode.(*BlockArg); !isBlock {
			subject = "`" + calleeNameOf(b.argNode) + "`"
		}
		_, msg, hint := describeBlocking(b.arg)
		errs.add(b.argNode, withHint(fmt.Sprintf("%s, so %s must not block, but it does: %s", b.param.nonblocking, subject, msg), hint))
	}

	if s.blocking.js {
		var srcs []*effSource
		for _, e := range bodies {
			if src := e.sources[effBlocks]; src != nil && !src.unknown {
				srcs = append(srcs, src)
			}
		}
		sort.SliceStable(srcs, func(i, j int) bool { return locationOf(srcs[i].node) < locationOf(srcs[j].node) })
		for _, src := range srcs {
			errs.add(src.node, withHint(fmt.Sprintf("compiled to JS, this program can't block, but this %s", src.what), src.hint))
		}
	}
}

func withHint(msg, hint string) string {
	if hint == "" {
		return msg
	}
	return msg + "; " + hint
}

// nbDeclared is Effect.nonblocking for a function declared @nonblocking.
const nbDeclared = "declared"

// hasNonblocking reports whether directives include @nonblocking.
func hasNonblocking(dirs []*DirectiveApplication) bool {
	for _, d := range dirs {
		if d.Name == "nonblocking" && d.Scope == nil {
			return true
		}
	}
	return false
}

// markNonblockingType gives t, the function type a field or parameter decl
// declares, the effect of a @nonblocking one when decl says so: calling what
// it holds doesn't block, and what is passed for it must not.
func markNonblockingType(t hm.Type, decl *FieldDecl) {
	if ft := fnTypeOf(t); ft != nil && hasNonblocking(decl.Directives) {
		ft.SetEffect(newNonblockingFieldEffect(fmt.Sprintf("`%s` is @nonblocking", decl.Name.Name)))
	}
}

// memberNonblocking reports whether t declares its member name
// @nonblocking.
func memberNonblocking(t *Type, name string) bool {
	return hasNonblocking(t.Origin().fieldDirectives[name])
}

// dispatchNonblocking reports whether member name of iface, or of an
// interface it extends, is @nonblocking: what it dispatches to is bound.
func dispatchNonblocking(iface *Type, name string) bool {
	if iface.Origin() == ErrorType && name == "message" {
		// Go declares Error, binding nothing: its message describes an
		// error already raised, which is no place to wait on the world.
		// Trusted, not checked, so scripts' errors may compute theirs
		// however they like.
		return true
	}
	return memberNonblocking(iface, name) || inheritedNonblocking(iface.Origin(), name) != ""
}

// nonblockingWhy returns why a body may not block: its own @nonblocking, or
// the interface whose member it implements is; "" when nothing binds it.
func (e *Effect) nonblockingWhy() string {
	if e.nonblocking != "" {
		return e.nonblocking
	}
	if e.nbOwner != nil {
		if memberNonblocking(e.nbOwner, e.nbMember) {
			return nbDeclared
		}
		if from := inheritedNonblocking(e.nbOwner, e.nbMember); from != "" {
			return from
		}
	}
	return ""
}

// inheritedNonblocking returns the interface whose member name, which self
// implements, is @nonblocking, or "".
func inheritedNonblocking(self *Type, name string) string {
	return inheritedNonblockingFrom(self, name, map[*Type]bool{})
}

// inheritedNonblockingFrom walks self's interfaces transitively: an
// interface's member binds the implementations of interfaces extending it.
func inheritedNonblockingFrom(self *Type, name string, seen map[*Type]bool) string {
	if seen[self] {
		return ""
	}
	seen[self] = true
	var supers []*Type
	for _, iface := range self.interfaces {
		if it, ok := iface.(*Type); ok {
			supers = append(supers, it)
		}
	}
	for _, gs := range self.Origin().genericSupers {
		if gs.super.Kind == InterfaceKind {
			supers = append(supers, gs.super)
		}
	}
	for _, it := range supers {
		if memberNonblocking(it, name) {
			return it.Origin().Named
		}
	}
	for _, it := range supers {
		if from := inheritedNonblockingFrom(it.Origin(), name, seen); from != "" {
			return from
		}
	}
	return ""
}

// blockingSummary renders e's resolved flags for hover.
func (e *Effect) flagSummary() string {
	if e == nil || e.resolved == nil {
		return ""
	}
	return e.resolved.flags.String()
}
