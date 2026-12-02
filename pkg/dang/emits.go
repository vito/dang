package dang

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/vito/dang/v2/pkg/hm"
)

// Emits rows.
//
// `emit v` hands v to the nearest dynamically enclosing handler for v's type
// and carries on; `expr handle { x: T! => ... }` and `collect T! { ... }`
// install handlers around expr. Every function body has a row: the types it
// may emit without handling them itself. A row holds at most one type per
// type constructor (its key, the name of the type's origin): that key is what
// a handler dispatches on at runtime, so Cmd[A] and Cmd[B] can't both flow
// past one handler for Cmd[A].
//
// Rows are found the way closure effects are, as the body is inferred: an
// emit, or a call of a function or block that emits, routes each type outward
// through the emit scopes enclosing it (emitScope): a handler for its key
// takes it (and its type must be the handler's), a function body adds it to
// its row (or checks it against the row the function declares), and anything
// else rejects it: a `{{ }}` field (fields run concurrently), a type body
// (field defaults run whenever values are made, outside any handler), or the
// top level (nothing could handle it).
//
// A call of a function declaring its row (`emits A | B`, or the row of the
// interface member a method implements) routes the declared row, instantiated
// for the call. A call of anything else routes the callee's inferred row; as
// hoisting infers callers before callees, that row may not be known yet, so
// the call is recorded as an edge and routed again until nothing changes
// (effectSolver.solve): a monotone fixed point over sets keyed by type
// constructor.

// emitElem is one type in a row.
type emitElem struct {
	key string
	typ hm.Type // non-null
	// via names what emits it, for messages: "" for an `emit` itself.
	via  string
	node Node
}

type emitScopeKind int

const (
	esFn emitScopeKind = iota
	esHandler
	esField
	esLazy
)

// emitScope is one place an emitted type may be routed through on its way
// out of the code being inferred.
type emitScope struct {
	parent *emitScope
	kind   emitScopeKind

	// esFn: the body's effect, which holds its row, and the row it declares
	// (with the body's rigid type variables), if any.
	eff      *Effect
	name     string
	declared []hm.Type
	hasRow   bool

	// esHandler: the types handled, by key.
	handles map[string]hm.Type

	// esLazy: why nothing may be emitted here.
	why string
}

type emitScopeKey struct{}

func emitScopeFrom(ctx context.Context) *emitScope {
	sc, _ := ctx.Value(emitScopeKey{}).(*emitScope)
	return sc
}

func withEmitScope(ctx context.Context, sc *emitScope) context.Context {
	sc.parent = emitScopeFrom(ctx)
	return context.WithValue(ctx, emitScopeKey{}, sc)
}

// declareEmitRow gives the innermost function body the row it declares.
func declareEmitRow(ctx context.Context, name string, row []hm.Type) {
	sc := emitScopeFrom(ctx)
	if sc == nil || sc.kind != esFn {
		return
	}
	sc.name = name
	sc.declared = row
	sc.hasRow = true
}

// emitKey returns the key handlers dispatch on for values of type t: the name
// of its type constructor.
func emitKey(t hm.Type) (string, bool) {
	t, _ = stripNonNull(t)
	ty, ok := t.(*Type)
	if !ok || ty.Named == "" {
		return "", false
	}
	o := ty.Origin()
	if o.Canonical != nil {
		o = o.Canonical
	}
	return o.Named, true
}

// emitRowType normalizes a row or handler type to the non-null type values
// of it are emitted as.
func emitRowType(t hm.Type) hm.Type {
	if _, ok := t.(hm.NonNullType); ok {
		return t
	}
	return hm.NonNullType{Type: t}
}

// showEmit renders a row type for messages, without its outer `!`.
func showEmit(t hm.Type) string {
	inner, _ := stripNonNull(t)
	return inner.String()
}

func showRow(row []hm.Type) string {
	if len(row) == 0 {
		return "nothing"
	}
	parts := make([]string, len(row))
	for i, t := range row {
		parts[i] = showEmit(t)
	}
	return strings.Join(parts, " | ")
}

// sameEmitType reports whether a value of type have may go where want is
// handled. Types with the same key differ only in type arguments, which are
// invariant.
func sameEmitType(have, want hm.Type) bool {
	_, err := hm.AssignableUncommitted(have, want)
	return err == nil
}

func emitSubject(el emitElem) string {
	if el.via == "" {
		return "this emits " + showEmit(el.typ) + ","
	}
	return fmt.Sprintf("%s emits %s,", el.via, showEmit(el.typ))
}

func handleHint(t hm.Type) string {
	return fmt.Sprintf("`… handle { x: %s => … }`", t)
}

// routeEmit routes el outward from sc, reporting where it can't go. It
// returns whether a row changed.
func routeEmit(sc *emitScope, el emitElem, report func(Node, string)) bool {
	for ; sc != nil; sc = sc.parent {
		switch sc.kind {
		case esHandler:
			want, ok := sc.handles[el.key]
			if !ok {
				continue
			}
			if !sameEmitType(el.typ, want) {
				report(el.node, fmt.Sprintf("%s but the enclosing handler takes %s; handle %s separately, closer in",
					emitSubject(el), showEmit(want), showEmit(el.typ)))
			}
			return false
		case esField:
			report(el.node, fmt.Sprintf("%s but %s, so nothing in a field may emit; handle it inside the field",
				emitSubject(el), concurrentFields))
			return false
		case esLazy:
			report(el.node, fmt.Sprintf("%s but %s; handle it here", emitSubject(el), sc.why))
			return false
		case esFn:
			if sc.hasRow {
				var want hm.Type
				for _, t := range sc.declared {
					if k, _ := emitKey(t); k == el.key {
						want = t
						break
					}
				}
				switch {
				case want == nil:
					report(el.node, fmt.Sprintf("%s but %s may only emit %s: handle it (%s)",
						emitSubject(el), sc.name, showRow(sc.declared), handleHint(el.typ)))
				case !sameEmitType(el.typ, want):
					report(el.node, fmt.Sprintf("%s but %s may only emit %s: handle it, and emit it as a %s (`… handle { x: %s => emit x.map { … } }`)",
						emitSubject(el), sc.name, showRow(sc.declared), showEmit(want), el.typ))
				default:
					// Callers route the declared row, not this body's; the
					// body's says whether the function emits at all (when it
					// escapes), and what an implementation's does.
					sc.eff.addEmit(el, func(Node, string) {})
				}
				return false
			}
			return sc.eff.addEmit(el, report)
		}
	}
	report(el.node, fmt.Sprintf("%s which nothing handles: handle it (%s), or collect it (`collect %s { … }`)",
		emitSubject(el), handleHint(el.typ), el.typ))
	return false
}

// emitTarget returns the type a value emitted at sc with the given key is
// known to go to: the type of the handler or declared row taking it, if one
// does before an inferred row.
func emitTarget(sc *emitScope, key string) hm.Type {
	for ; sc != nil; sc = sc.parent {
		switch sc.kind {
		case esHandler:
			if t, ok := sc.handles[key]; ok {
				return t
			}
		case esFn:
			if !sc.hasRow {
				if sc.eff != nil && sc.eff.block {
					// A block argument's row is routed where the call
					// receiving it is: the code around it.
					continue
				}
				return nil
			}
			for _, t := range sc.declared {
				if k, _ := emitKey(t); k == key {
					return t
				}
			}
			return nil
		default:
			return nil
		}
	}
	return nil
}

// addEmit adds el to a body's row, returning whether the row changed.
func (e *Effect) addEmit(el emitElem, report func(Node, string)) bool {
	for _, have := range e.emits {
		if have.key != el.key {
			continue
		}
		if sameEmitType(el.typ, have.typ) {
			return false
		}
		if sameEmitType(have.typ, el.typ) {
			// The new one is more general (it holds type variables the
			// other pins): keep the specific one.
			return false
		}
		report(el.node, fmt.Sprintf("%s but %s also emits %s; one row holds one type per type constructor (%s): handle one of them",
			emitSubject(el), e.name, showEmit(have.typ), el.key))
		return false
	}
	e.emits = append(e.emits, el)
	return true
}

// emitRow returns a body's row as types, in a stable order.
func (e *Effect) emitRow() []hm.Type {
	if e == nil {
		return nil
	}
	els := append([]emitElem(nil), e.emits...)
	sort.Slice(els, func(i, j int) bool { return els[i].key < els[j].key })
	row := make([]hm.Type, len(els))
	for i, el := range els {
		row[i] = el.typ
	}
	return row
}

// emitEdge is a call whose callee's inferred row may grow after the call was
// inferred: it is routed again from where the call is until nothing changes.
type emitEdge struct {
	callee *Effect
	at     *emitScope
	node   Node
	name   string
}

// emitReporter returns how errors found routing at ctx are reported: queued
// with the solver's (deduplicated), or kept in errs without one.
func emitReporter(ctx context.Context, errs *[]error) func(Node, string) {
	s, _ := ctx.Value(effSolverKey{}).(*effectSolver)
	return func(node Node, msg string) {
		if s != nil {
			s.emitError(node, msg)
			return
		}
		*errs = append(*errs, NewInferError(fmt.Errorf("%s", msg), node))
	}
}

func (s *effectSolver) emitError(node Node, msg string) {
	key := fmt.Sprintf("%p:%s", node, msg)
	if s.emitSeen == nil {
		s.emitSeen = map[string]bool{}
	}
	if s.emitSeen[key] {
		return
	}
	s.emitSeen[key] = true
	s.errs = append(s.errs, NewInferError(fmt.Errorf("%s", msg), node))
}

// routeDirect routes an `emit` of type t at node.
func routeDirect(ctx context.Context, key string, t hm.Type, node Node) error {
	var errs []error
	routeEmit(emitScopeFrom(ctx), emitElem{key: key, typ: t, node: node}, emitReporter(ctx, &errs))
	if len(errs) > 0 {
		return errs[0]
	}
	return nil
}

// absorbEmits routes what calling a function of type ft (whose effect is
// eff) emits, at node. name names the callee in messages.
func absorbEmits(ctx context.Context, ft *hm.FunctionType, node Node, name string) {
	if ft == nil {
		return
	}
	var errs []error
	report := emitReporter(ctx, &errs)
	at := emitScopeFrom(ctx)
	eff := effectOf(ft)
	if eff != nil && eff.kind == effClosure && eff.name != "" && eff.name != "block" && eff.name != "function" {
		name = eff.name
	}
	if row := ft.Emits(); row != nil {
		for _, t := range row {
			key, ok := emitKey(t)
			if !ok {
				continue
			}
			routeEmit(at, emitElem{key: key, typ: emitRowType(t), via: name, node: node}, report)
		}
		return
	}
	if eff == nil || eff.kind != effClosure {
		return
	}
	if s, ok := ctx.Value(effSolverKey{}).(*effectSolver); ok {
		s.emitEdges = append(s.emitEdges, emitEdge{callee: eff, at: at, node: node, name: name})
		// Route what is known now too, for errors in source order.
	}
	for _, el := range append([]emitElem(nil), eff.emits...) {
		routeEmit(at, relabel(eff, el, name, node), report)
	}
}

// relabel returns el, emitted by callee, as emitted at a call (node) of it
// named name. What a block argument emits keeps naming where in the block it
// comes from, which is right there to see.
func relabel(callee *Effect, el emitElem, name string, node Node) emitElem {
	if callee.block {
		return el
	}
	return emitElem{key: el.key, typ: el.typ, via: name, node: node}
}

// emitEscape records a closure that is stored, returned or collected: it
// runs outside any handler around it, so it may not emit.
type emitEscape struct {
	eff  *Effect
	node Node
	name string
	why  string
}

// emitImpl records an implementation of an interface member, whose row must
// fit the member's.
type emitImpl struct {
	impl     *hm.FunctionType
	iface    *hm.FunctionType
	implName string
	ifaceNm  string
	node     Node
}

// solveEmits routes the recorded edges until no row changes, then checks
// what needs rows complete.
func (s *effectSolver) solveEmits(errs *effErrors) {
	report := func(node Node, msg string) { s.emitError(node, msg) }
	for changed := true; changed; {
		changed = false
		for _, e := range s.emitEdges {
			for _, el := range append([]emitElem(nil), e.callee.emits...) {
				if routeEmit(e.at, relabel(e.callee, el, e.name, e.node), report) {
					changed = true
				}
			}
		}
	}
	for _, esc := range s.emitEscapes {
		if len(esc.eff.emits) > 0 {
			errs.add(esc.node, fmt.Sprintf("%s, so %s must not emit, but it emits %s",
				esc.why, esc.name, showRow(esc.eff.emitRow())))
		}
	}
	for _, im := range s.emitImpls {
		row := im.impl.Emits()
		if row == nil {
			row = effectOf(im.impl).emitRow()
		}
		for _, t := range row {
			key, _ := emitKey(t)
			var want hm.Type
			for _, w := range im.iface.Emits() {
				if k, _ := emitKey(w); k == key {
					want = emitRowType(w)
				}
			}
			switch {
			case want == nil && len(im.iface.Emits()) == 0:
				errs.add(im.node, fmt.Sprintf("%s emits %s, but %s emits nothing: callers through the interface won't handle it; declare it there (`emits %s`), or handle it in %s",
					im.implName, showEmit(t), im.ifaceNm, showEmit(t), im.implName))
			case want == nil:
				errs.add(im.node, fmt.Sprintf("%s emits %s, but %s may only emit %s",
					im.implName, showEmit(t), im.ifaceNm, showRow(im.iface.Emits())))
			case !sameEmitType(emitRowType(t), want):
				errs.add(im.node, fmt.Sprintf("%s emits %s, but %s may only emit %s",
					im.implName, showEmit(t), im.ifaceNm, showRow(im.iface.Emits())))
			}
		}
	}
}

// recordEmitImpl records that implFn implements ifaceFn, for solveEmits.
func recordEmitImpl(ctx context.Context, implFn, ifaceFn *hm.FunctionType, implName, ifaceName string, node Node) {
	s, ok := ctx.Value(effSolverKey{}).(*effectSolver)
	if !ok || implFn == nil || ifaceFn == nil {
		return
	}
	if implFn.Emits() == nil && effectOf(implFn) == nil {
		return
	}
	s.emitImpls = append(s.emitImpls, emitImpl{impl: implFn, iface: ifaceFn, implName: implName, ifaceNm: ifaceName, node: node})
}

// recordEmitEscape records an escaping closure, for solveEmits.
func recordEmitEscape(ctx context.Context, eff *Effect, node Node, name, why string) {
	s, ok := ctx.Value(effSolverKey{}).(*effectSolver)
	if !ok || eff == nil {
		return
	}
	s.emitEscapes = append(s.emitEscapes, emitEscape{eff: eff, node: node, name: name, why: why})
}

// inheritedEmitRow returns the row of the interface member a method named
// name of self implements, if it declares one, with where it comes from.
func inheritedEmitRow(self *Type, name string) ([]hm.Type, string) {
	if self == nil {
		return nil, ""
	}
	var supers []*Type
	for _, iface := range self.interfaces {
		if it, ok := iface.(*Type); ok && !it.IsGeneric() {
			supers = append(supers, it)
		}
	}
	for _, gs := range self.Origin().genericSupers {
		if gs.super.Kind == InterfaceKind {
			supers = append(supers, gs.super.Instantiate(gs.args))
		}
	}
	for _, it := range supers {
		scheme, ok := it.SchemeOf(name)
		if !ok {
			continue
		}
		t, _ := scheme.Type()
		if ft := fnTypeOf(t); ft != nil && ft.Emits() != nil {
			return ft.Emits(), it.String() + "." + name
		}
	}
	return nil, ""
}

// calleeDisplayName names a callee for messages: `Type.method` for a method
// selected from a value of a named type.
func emitCalleeName(fun Node) string {
	if sel, ok := unwrapGrouped(fun).(*Select); ok && sel.Field != nil && sel.Receiver != nil {
		if rt := sel.Receiver.GetInferredType(); rt != nil {
			if t, ok := unwrapNonNull(rt).(*Type); ok && t.Named != "" {
				return t.String() + "." + sel.Field.Name
			}
		}
	}
	return calleeNameOf(fun)
}

// checkParamUnderHandler reports a call of a function parameter (or of a
// closure calling one) inside a handle written in the parameter's function.
// What the argument emits is routed where the caller passes it, through the
// caller's handlers; a handler here would take it first at runtime. (A
// prototype restriction: a parameter could declare a row its function
// handles instead.)
func checkParamUnderHandler(ctx context.Context, callee *Effect, node Node, name string) {
	var params []*Effect
	switch callee.kind {
	case effParam:
		params = []*Effect{callee}
	case effClosure:
		params = forwardedParams(callee)
	}
	for _, p := range params {
		for sc := emitScopeFrom(ctx); sc != nil; sc = sc.parent {
			if sc.kind == esFn && sc.eff == p.owner {
				break
			}
			if sc.kind == esHandler {
				var errs []error
				emitReporter(ctx, &errs)(node, fmt.Sprintf(
					"`%s` is called inside a handle in `%s`, which would take what the function passed for it emits, before the handlers where it was passed; call it outside the handle",
					p.name, p.owner.name))
				return
			}
		}
	}
}

// inferEmitRow infers a declared row's types.
func inferEmitRow(ctx context.Context, env hm.Env, fresh hm.Fresher, nodes []TypeNode) ([]hm.Type, error) {
	if nodes == nil {
		return nil, nil
	}
	row := make([]hm.Type, 0, len(nodes))
	seen := map[string]bool{}
	for _, n := range nodes {
		t, err := n.Infer(ctx, env, fresh)
		if err != nil {
			return nil, err
		}
		t = emitRowType(t)
		key, ok := emitKey(t)
		if !ok {
			return nil, fmt.Errorf("emits: %s is not a named type; only values of named types can be emitted", showEmit(t))
		}
		if seen[key] {
			return nil, fmt.Errorf("emits: %s appears twice; a row holds one type per type constructor", key)
		}
		seen[key] = true
		row = append(row, t)
	}
	return row, nil
}
