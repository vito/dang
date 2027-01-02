package dang

import (
	"context"
	"fmt"

	"github.com/vito/dang/v2/pkg/hm"
)

// Narrowing refines the type of a symbol in some scope.
type Narrowing struct {
	Symbol string
	Type   hm.Type

	// Set when the refinement is applied (applyNarrowings) under a write log:
	// the binding it refines, the binding's type without it, whether that
	// binding is top-level (as seen from a function body), and the log tick
	// it holds from. pos is 0 when there is no log.
	target   effTarget
	declared hm.Type
	topLevel bool
	pos      int
	// fixed: a caller's code can't write the binding: it is a local nothing
	// assigns, or a top-level one read in a function, which no statement
	// writes (toplevel_order.go).
	fixed bool
	// check is the null comparison the refinement comes from: it holds from
	// the tick the comparison was inferred at.
	check Node

	// path is set for a refinement of a path of stored fields (Symbol is
	// then its key, `d.model`) rather than of a name.
	path *narrowPath
}

// ConditionFacts captures the type refinements that hold along each
// branch of a boolean expression.
//
//	Truthy: refinements that are true when the condition evaluates to true
//	Falsy:  refinements that are true when the condition evaluates to false
type ConditionFacts struct {
	Truthy []Narrowing
	Falsy  []Narrowing
}

// analyzeCondition walks a boolean expression and extracts type refinements
// for each branch. It currently handles:
//   - x == null / null == x  (truthy: x is null, falsy: x is non-null)
//   - x != null / null != x  (truthy: x is non-null, falsy: x is null)
//   - a and b                (truthy: combine both; falsy: cannot narrow)
//   - a or b                 (truthy: cannot narrow; falsy: combine both)
//   - (a)                    (same as a)
//   - !a                     (truthy and falsy swapped)
//
// Unknown shapes contribute no facts.
func analyzeCondition(cond Node, env hm.Env) ConditionFacts {
	switch c := cond.(type) {
	case *Grouped:
		return analyzeCondition(c.Expr, env)
	case *UnaryNegation:
		inner := analyzeCondition(c.Expr, env)
		return ConditionFacts{Truthy: inner.Falsy, Falsy: inner.Truthy}
	case *Equality:
		return equalityFacts(c, c.Left, c.Right, env, true)
	case *Inequality:
		return equalityFacts(c, c.Left, c.Right, env, false)
	case *LogicalAnd:
		left := analyzeCondition(c.Left, env)
		right := analyzeCondition(c.Right, env)
		// Truthy: both sides must be true, so combine refinements from both.
		// Falsy: short-circuit can fire on either side, so we can't narrow.
		return ConditionFacts{
			Truthy: append(append([]Narrowing(nil), left.Truthy...), right.Truthy...),
		}
	case *LogicalOr:
		left := analyzeCondition(c.Left, env)
		right := analyzeCondition(c.Right, env)
		// Falsy: both sides must be false, so combine falsy refinements.
		// Truthy: short-circuit can fire on either side, so we can't narrow.
		return ConditionFacts{
			Falsy: append(append([]Narrowing(nil), left.Falsy...), right.Falsy...),
		}
	}
	return ConditionFacts{}
}

// equalityFacts builds the truthy/falsy facts for an equality (or, when
// isEquality=false, inequality) comparison check between a symbol and null.
func equalityFacts(check, left, right Node, env hm.Env, isEquality bool) ConditionFacts {
	n, ok := nonNullNarrowing(env, nullChecked(left, right), check, nullCheckedType)
	if !ok {
		return ConditionFacts{}
	}
	if isEquality {
		// x == null: truthy says x is null (leave nullable), falsy says x is non-null
		return ConditionFacts{Falsy: []Narrowing{n}}
	}
	// x != null: truthy says x is non-null, falsy says x is null
	return ConditionFacts{Truthy: []Narrowing{n}}
}

// nullChecked returns the side compared with the null literal on the other,
// or nil.
func nullChecked(a, b Node) Node {
	a, b = unwrapGrouped(a), unwrapGrouped(b)
	if _, isNull := b.(*Null); isNull {
		return a
	}
	if _, isNull := a.(*Null); isNull {
		return b
	}
	return nil
}

// nonNullNarrowing returns the refinement a check (at check) that subject,
// an inferred expression, is not null makes, if it makes one.
//
// Narrowing is restricted to what reads the same each time: a bare name,
// and a path of stored fields from an immutable local (see narrowPath). A
// call result, a computed member or a GraphQL field could read differently
// the next time: the first call might return non-null and the next null. To
// narrow one, bind it to a local first.
func nonNullNarrowing(env hm.Env, subject Node, check Node, symbolType func(hm.Env, string) (hm.Type, bool)) (Narrowing, bool) {
	switch s := subject.(type) {
	case *Symbol:
		nonNull, ok := symbolType(env, s.Name)
		if !ok {
			return Narrowing{}, false
		}
		return Narrowing{Symbol: s.Name, Type: nonNull, check: check}, true
	case *Select:
		if s.path == nil || s.GetInferredType() == nil {
			return Narrowing{}, false
		}
		t := hm.NonNull(hm.ResolveWeak(s.GetInferredType()))
		return Narrowing{Symbol: s.path.key, Type: t, check: check, path: s.path}, true
	}
	return Narrowing{}, false
}

// A direct comparison with null can renew a refinement of an optional
// function that takes arguments: it checks the binding itself, not a call's
// result. A case value arm, by contrast, matches a previously read operand.
func nullCheckedType(env hm.Env, sym string) (hm.Type, bool) {
	if prev := activeNarrowing(env, sym); prev != nil {
		if nfn, ok := prev.declared.(hm.NullableFunctionType); ok && !canAutoCallFunctionType(nfn.Fn) {
			return nfn.Fn, true
		}
	}
	return nonNullType(env, sym)
}

// nonNullType returns the NonNull version of a symbol's current type, or
// false if the symbol isn't in scope or its type can't be narrowed. A
// function-typed symbol (e.g. a zero-arity computed member, auto-called on
// each read) isn't narrowed: like a field access, each call could differ.
func nonNullType(env hm.Env, sym string) (hm.Type, bool) {
	scheme, found := env.SchemeOf(sym)
	if !found {
		return nil, false
	}
	t, mono := scheme.Type()
	if !mono {
		return nil, false
	}
	// A binding pinned since it was declared narrows from what it is now,
	// and a? (a possibly-null a) narrows to a!, not a?!.
	t = hm.ResolveWeak(t)
	// A possibly-null function value narrows to the callable function.
	if nfn, ok := t.(hm.NullableFunctionType); ok {
		return nfn.Fn, true
	}
	if _, isFn := unwrapNonNull(t).(*hm.FunctionType); isFn {
		return nil, false
	}
	return hm.NonNull(t), true
}

// applyNarrowings installs the given refinements on env in place. Each
// refinement rebinds a symbol to a monomorphic scheme of the narrowed type.
// The env should already be cloned from a parent scope.
func applyNarrowings(ctx context.Context, env hm.Env, narrowings []Narrowing) {
	log := narrowLogFrom(ctx)
	for _, n := range narrowings {
		if n.path != nil {
			// Nothing writes the path (see narrowPath): no log.
			if frame, ok := envFrame(env).(*Type); ok {
				setIn(&frame.pathNarrowings, n.path.key, &n)
			}
			continue
		}
		applied := &Narrowing{Symbol: n.Symbol, Type: n.Type}
		// The type without any refinement: an enclosing refinement's, or
		// the binding's current one.
		if prev := activeNarrowing(env, n.Symbol); prev != nil {
			applied.declared = prev.declared
		} else if scheme, ok := env.SchemeOf(n.Symbol); ok {
			applied.declared, _ = scheme.Type()
		}
		frameOfName := resolveBinding(env, n.Symbol)
		applied.target = effTarget{frame: frameOfName, name: n.Symbol}
		if log != nil {
			// A refinement holds from its null check on: writes made after
			// it, even within the same condition, end it.
			if at, ok := log.checks[n.check]; ok && n.check != nil {
				applied.pos = at
			} else {
				applied.pos = log.tick()
			}
			if frame := frameOfName; frame != nil {
				applied.topLevel = inFunctionBody(ctx) && isTopLevelFrame(frame, topLevelFrameFrom(ctx))
				if applied.topLevel {
					// A later entry of a session may write it.
					top, ok := topLevelFrameFrom(ctx).(*Type)
					applied.fixed = ok && top.session == nil
				} else {
					applied.fixed = immutableLocal(ctx, frame, n.Symbol)
				}
			}
		}
		if frame, ok := envFrame(env).(*Type); ok {
			// The refinement shadows the binding's type, not the binding: a
			// write still targets the original declaration (see
			// resolveBinding). Only mark names this frame does not itself
			// declare.
			if _, declared := frame.vars[n.Symbol]; !declared {
				if frame.narrowed == nil {
					frame.narrowed = map[string]bool{}
				}
				frame.narrowed[n.Symbol] = true
			}
			if frame.narrowings == nil {
				frame.narrowings = map[string]*Narrowing{}
			}
			frame.narrowings[n.Symbol] = applied
		}
		// A refinement in the frame declaring the name replaces its scheme
		// there: keep the declaration's, which a path from it is keyed by
		// (narrowPath). Declaring the name again forgets it (Type.Add).
		frame, _ := envFrame(env).(*Type)
		var root *hm.Scheme
		if frame != nil && frame.vars[n.Symbol] != nil {
			root = frame.rootSchemes[n.Symbol]
			if root == nil {
				root = frame.vars[n.Symbol]
			}
		}
		env.Add(n.Symbol, hm.NewScheme(nil, n.Type))
		if root != nil {
			setIn(&frame.rootSchemes, n.Symbol, root)
		}
	}
}

// withNarrowings returns a clone of env with the given refinements applied.
// Use this when refinements should be scoped to a sub-expression and not
// leak out to the surrounding scope.
func withNarrowings(ctx context.Context, env hm.Env, narrowings []Narrowing) hm.Env {
	if len(narrowings) == 0 {
		return env
	}
	cloned := env.Clone()
	applyNarrowings(ctx, cloned, narrowings)
	return cloned
}

// activeNarrowing returns the refinement name's type has in env, or nil when
// it is not narrowed. It mirrors SchemeOf's lookup order (see resolveBinding),
// stopping at the first frame binding name.
func activeNarrowing(env hm.Env, name string) *Narrowing {
	switch e := env.(type) {
	case *OverlayTypeScope:
		if _, found := e.primary.SchemeOf(name); found {
			return activeNarrowing(e.primary, name)
		}
		return activeNarrowing(e.lexical, name)
	case *Type:
		if _, ok := e.vars[name]; ok {
			return e.narrowings[name]
		}
		if e.Parent != nil {
			return activeNarrowing(e.Parent, name)
		}
	}
	return nil
}

// For { x } at a concrete nullable result slot, use x as declared if it
// already fits. Neither side should need inference: widening an unresolved
// type can change which constraints a later read or write contributes. A
// longer body may merge its tail with another result (continue value).
func withBlockResult(ctx context.Context, env hm.Env, body Node, want hm.Type) context.Context {
	b, ok := body.(*Block)
	if !ok || len(b.Forms) != 1 {
		return ctx
	}
	sym, ok := unwrapGrouped(b.Forms[0]).(*Symbol)
	if !ok || want == nil || !knownNullable(want) || len(want.FreeTypeVar()) != 0 {
		return ctx
	}
	if n := activeNarrowing(env, sym.Name); n != nil && n.declared != nil {
		t := hm.ResolveWeak(n.declared)
		if len(t.FreeTypeVar()) == 0 && hm.IsSubtypeOf(t, want) {
			return withNullableOperand(ctx, sym)
		}
	}
	return ctx
}

// narrowPath is a path of stored fields from an immutable local, `d.model`
// or `d.model.owner`, which a null check narrows like a bare name.
//
// A local is immutable when nothing assigns it in the body declaring it,
// nested closures included: no `d = …`, `d.model = …` or `d.n += 1`. Values
// are copied on write, so nothing else changes what it holds: calling a
// method on it changes the method's copy. A stored field of a value that
// never changes doesn't change either, so a check on the path holds for
// every read after it, as long as the local is in scope.
//
// Each link must be a stored field of a Dang object (or a record or input):
// a computed member or method runs again at each read, a field of a GraphQL
// object may be queried again, an interface's field may be computed by the
// type implementing it. Paths from `self`, a top-level binding or a call
// aren't narrowed.
type narrowPath struct {
	key string
	// root is the local's declaration, so a narrowing of one local's path
	// never applies to another of the same name.
	root *hm.Scheme
}

// localPath returns the path a read of s starts, when s names an immutable
// local holding a value.
func localPath(ctx context.Context, env hm.Env, s *Symbol) *narrowPath {
	if s.enumValue != nil || s.gqlEntry != nil {
		return nil
	}
	frame, ok := resolveBinding(env, s.Name).(*Type)
	if !ok || isTopLevelFrame(frame, topLevelFrameFrom(ctx)) {
		return nil
	}
	scheme := frame.vars[s.Name]
	if scheme == nil {
		return nil
	}
	root := scheme
	if declared := frame.rootSchemes[s.Name]; declared != nil {
		// Refined in place (`if (d == null or …)`): still the local.
		root = declared
	}
	t, mono := scheme.Type()
	if !mono {
		return nil
	}
	if _, nfn := t.(hm.NullableFunctionType); nfn || fnTypeOf(t) != nil {
		return nil
	}
	if !immutableLocal(ctx, frame, s.Name) {
		return nil
	}
	return &narrowPath{key: s.Name, root: root}
}

// receiverPath returns the path a selection's receiver reads, if any.
func receiverPath(ctx context.Context, env hm.Env, receiver Node) *narrowPath {
	switch r := receiver.(type) {
	case *Symbol:
		return localPath(ctx, env, r)
	case *Select:
		return r.path
	}
	return nil
}

// storedField reports whether member, of type t, is a stored field of rec
// that a path may go through (see narrowPath).
func storedField(rec TypeScope, t hm.Type) bool {
	mod, ok := rec.(*Type)
	if !ok || mod.SourceSchema != nil || mod.fragment != nil || mod.IsMeta() {
		return false
	}
	if mod.Kind != ObjectKind && mod.Kind != InputKind {
		return false
	}
	_, nfn := t.(hm.NullableFunctionType)
	return !nfn && fnTypeOf(t) == nil
}

// immutableLocal reports whether name, declared in frame, is a local that
// nothing assigns: frame is in the scope of a function or block body being
// inferred, and the innermost such body has no assignment to name.
func immutableLocal(ctx context.Context, frame TypeScope, name string) bool {
	for fr := effFrameFrom(ctx); fr != nil; fr = fr.parent {
		if fr.field || fr.typeBody || fr.scope == nil || !scopeWithin(frame, fr.scope) {
			continue
		}
		if fr.node == nil {
			return false
		}
		if fr.assigned == nil {
			fr.assigned = assignedNames(fr.node)
		}
		return !fr.assigned[name]
	}
	return false
}

// scopeWithin reports whether frame is scope or a scope inside it.
func scopeWithin(frame, scope TypeScope) bool {
	for cur := frame; cur != nil; {
		if cur == scope {
			return true
		}
		t, ok := cur.(*Type)
		if !ok || t.Parent == nil {
			return false
		}
		cur = t.Parent
	}
	return false
}

// assignedNames returns the names node's assignments write, through a path
// or not (`x = v`, `x.a.b += v`), by name: shadowing isn't told apart.
func assignedNames(node Node) map[string]bool {
	names := map[string]bool{}
	node.Walk(func(n Node) bool {
		if r, ok := n.(*Reassignment); ok {
			if name, isSelf, _, ok := assignmentRoot(r.Target); ok && !isSelf {
				names[name] = true
			}
		}
		return true
	})
	return names
}

// activePathNarrowing returns the refinement of path in env, or nil.
func activePathNarrowing(env hm.Env, path *narrowPath) *Narrowing {
	switch e := env.(type) {
	case *OverlayTypeScope:
		if n := activePathNarrowing(e.primary, path); n != nil {
			return n
		}
		return activePathNarrowing(e.lexical, path)
	case *Type:
		if n := e.pathNarrowings[path.key]; n != nil && n.path.root == path.root {
			return n
		}
		if e.Parent != nil {
			return activePathNarrowing(e.Parent, path)
		}
	}
	return nil
}

type nullableOperandKey struct{}

// A direct read for a null comparison or the left side of ?? need not use
// the refinement. Reads *within* the operand may still need it: (x + 1) ?? 0.
func withNullableOperand(ctx context.Context, operand Node) context.Context {
	if sym, ok := unwrapGrouped(operand).(*Symbol); ok {
		return context.WithValue(ctx, nullableOperandKey{}, sym)
	}
	return ctx
}

type assignTargetKey struct{}

// withAssignTarget marks node as the target of a plain assignment.
func withAssignTarget(ctx context.Context, node Node) context.Context {
	return context.WithValue(ctx, assignTargetKey{}, node)
}

// noteAssignment logs an assignment of a value of type valueType to target
// (in env), when it may set a narrowed binding to null: a bare name, or
// `self.x`, which is the bare field `x`. A longer path copies its root, which
// stays non-null.
func noteAssignment(ctx context.Context, env hm.Env, target Node, valueType hm.Type) {
	log := narrowLogFrom(ctx)
	if log == nil {
		return
	}
	// Function values are non-null without an explicit NonNullType wrapper;
	// a function that may be null has a distinct NullableFunctionType.
	switch valueType.(type) {
	case hm.NonNullType, *hm.FunctionType:
		return
	}
	var frame TypeScope
	var name string
	switch t := target.(type) {
	case *Symbol:
		name = t.Name
		frame = resolveBinding(env, name)
	case *Select:
		if _, isSelf := t.Receiver.(*SelfKeyword); isSelf {
			name = t.Field.Name
			frame = selfTypeFrame(env)
		}
	}
	if frame == nil {
		return
	}
	t := effTarget{frame: frame, name: name}
	// A closure assigning null to a binding outside it nulls it when called.
	if fr := bodyFrame(ctx); fr != nil && !fr.inside(frame) {
		if fr.eff.nullTargets == nil {
			fr.eff.nullTargets = map[effTarget]bool{}
		}
		fr.eff.nullTargets[t] = true
	}
	log.writes = append(log.writes, narrowWrite{at: log.tick(), target: t, frame: effFrameFrom(ctx), node: target})
}

// readNarrowed returns the type a read (at node) of name gets: its refined
// type t, or the unrefined one once the refinement has been invalidated. The
// target of a plain assignment is not a read: it gets the unrefined type,
// which is what the binding may hold.
func readNarrowed(ctx context.Context, env hm.Env, name string, node Node, t hm.Type) hm.Type {
	n := activeNarrowing(env, name)
	if n == nil || n.declared == nil {
		return t
	}
	if target, _ := ctx.Value(assignTargetKey{}).(Node); target == node {
		return n.declared
	}
	// A comparison with null or a fallback can use the value as declared.
	// An auto-callable name may be a call rather than a read of the value.
	if operand, _ := ctx.Value(nullableOperandKey{}).(*Symbol); operand == node && !canAutoCallFunctionType(fnTypeOf(t)) {
		return n.declared
	}
	if n.pos == 0 {
		return t
	}
	log := narrowLogFrom(ctx)
	if log == nil {
		return t
	}
	reader := effFrameFrom(ctx)
	for _, w := range log.writes {
		if w.at > n.pos && !log.excluded(w.at) && w.hits(n, reader) {
			return n.declared
		}
	}
	log.noteWatchedRead(n, node, reader)
	// Record the read with every enclosing closure the refinement was made
	// outside of.
	for fr := reader; fr != nil; fr = fr.parent {
		if fr.field {
			continue
		}
		if fr.logStart < n.pos {
			break
		}
		fr.reads = append(fr.reads, narrowRead{n: n, node: node})
	}
	return t
}

// exitNarrowBody checks a closure body's reads of outer refinements against
// the writes in the body, once it has been inferred, and keeps them to check
// against the writes elsewhere (see checkCaptures).
func exitNarrowBody(ctx context.Context, fr *effFrame) {
	log := narrowLogFrom(ctx)
	if log == nil || fr == nil || len(fr.reads) == 0 {
		return
	}
	end := log.tick()
	what := "function"
	if fr.block {
		what = "block"
	}
	for _, r := range fr.reads {
		for _, w := range log.writes {
			if w.at > fr.logStart && w.at < end && w.hits(r.n, fr) && !log.rerunSkips(w.at, fr) {
				log.errs = append(log.errs, narrowError{node: r.node, msg: fmt.Sprintf(
					"`%s` is checked for null outside this %s, but the %s may set it to null (%s), so it may be null here when the %s runs again; check it inside the %s",
					r.n.Symbol, what, what, writeDesc(w), what, what)})
				break
			}
		}
	}
	scope, _ := ctx.Value(narrowScopeKey{}).(*narrowScope)
	// Per read, the outermost body around the closure that may run again
	// with the same binding: a write in it made before the check may follow
	// a capture from an earlier run. A body declaring the binding gets a
	// fresh one each run.
	reads := make([]narrowRead, len(fr.reads))
	for i, r := range fr.reads {
		r.rerun = 0
		for f := fr.parent; f != nil; f = f.parent {
			if (f.block || f.parent != nil) && !f.inside(r.n.target.frame) {
				r.rerun = f.logStart
			}
		}
		reads[i] = r
	}
	// Calling the closure (a nested function) reads what it reads, so a
	// closure calling it captures that too (noteCall).
	fr.eff.narrowReads = fr.reads
	log.captures = append(log.captures, narrowCapture{
		eff: fr.eff, reads: reads, start: fr.logStart, end: end,
		block: fr.block, sealed: fr.sealed != nil, parent: fr.parent, scope: scope,
	})
}

type callbackEffect struct {
	key string
	eff *Effect
}

// A callee chooses the order in which it runs the blocks it's passed. Compare
// their captured refinements and possible writes at the call, independent of
// where their bodies were inferred. (A function reference may run any time: see
// checkCaptures.)
func checkSiblingCallbacks(ctx context.Context, callbacks []callbackEffect) {
	log := narrowLogFrom(ctx)
	if log == nil {
		return
	}
	frame := effFrameFrom(ctx)
	for i, reader := range callbacks {
		for _, r := range reader.eff.narrowReads {
			for j, writer := range callbacks {
				if i != j && writer.eff.mayNull(ctx, r.n, frame) {
					log.errs = append(log.errs, narrowError{node: r.node, msg: fmt.Sprintf(
						"`%s` is checked for null outside callback `%s`, but callback `%s` may set it to null first; check it inside the callback or capture the checked value with let",
						r.n.Symbol, reader.key, writer.key)})
					break
				}
			}
		}
	}
}

func (e *Effect) mayNull(ctx context.Context, n *Narrowing, frame *effFrame) bool {
	if e.nullTargets[n.target] {
		return true
	}
	for _, t := range e.emitRow() {
		if owner := rowOwner(ctx, t); owner != nil {
			w := narrowWrite{wild: true, emit: true, owner: owner, frame: frame}
			if w.hits(n, frame) {
				return true
			}
		}
	}
	for _, p := range forwardedParams(e) {
		w := narrowWrite{wild: true, owner: ownerFrame(frame, p.owner), frame: frame}
		if w.hits(n, frame) {
			return true
		}
	}
	return false
}

func writeDesc(w narrowWrite) string {
	where := ""
	if loc := w.node.GetSourceLocation(); loc != nil {
		where = fmt.Sprintf(" at line %d", loc.Line)
	}
	switch {
	case w.emit:
		return "by emitting" + where + ", which may run its caller's handle clause"
	case w.wild:
		return "by calling a function parameter" + where + ", which may run its caller's code"
	case w.call:
		return "by calling a function that assigns it" + where
	}
	return "by assigning it" + where
}

// checkCaptures reports closures that read an outer refinement whose binding
// may be set to null outside them, and that may run after that: a nested
// function, which can be called later in its scope, or an escaping closure,
// which can run any time.
func (l *narrowLog) checkCaptures(s *effectSolver, errs *effErrors) {
	for _, e := range l.errs {
		errs.add(e.node, e.msg)
	}
	for _, c := range l.captures {
		escapes := c.sealed || c.eff.escaped || s.escapes(c.eff)
		if c.block && !escapes {
			continue
		}
		what := "function, which may be called"
		if c.block {
			what = "block, which may be stored and run"
		}
		for _, r := range c.reads {
			for _, w := range l.writes {
				if w.at > c.start && w.at < c.end {
					continue
				}
				// A function that stays in its scope is called after it is
				// created and before the scope ends or its function returns
				// (a loop creates it anew); a stored one may run any time,
				// but writes before the check only reach it from an earlier
				// run of a body around it.
				if !escapes && (w.at < c.start || (c.scope != nil && c.scope.end != 0 && w.at > c.scope.end) || l.inReturn(w.at)) {
					continue
				}
				if escapes && w.at < r.n.pos && (r.rerun == 0 || w.at < r.rerun) {
					continue
				}
				// A write in another branch than the one creating the
				// closure doesn't run in the same run of the code around it.
				if l.exclusiveOf(c.start, w.at) && (r.rerun == 0 || w.at < r.rerun) {
					continue
				}
				if !w.hits(r.n, c.parent) {
					continue
				}
				errs.add(r.node, fmt.Sprintf(
					"`%s` is checked for null outside this %s after `%s` is set to null (%s); bind the checked value to a local with let and use that instead",
					r.n.Symbol, what, r.n.Symbol, writeDesc(w)))
				break
			}
		}
	}
}
