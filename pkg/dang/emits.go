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
// install handlers around expr. What a function may emit without handling it
// is its row, which every function and method that lets anything out
// declares on its signature (`f(): T emits A | B`), or, for a method
// implementing an interface member, takes from the member by declaring none.
// Rows are checked by assignability, so variance applies: a Cmd[At!] fits
// `emits Cmd[Msg!]` when Cmd is covariant. A row holds at most one
// type per type constructor (its key, the type's origin itself, not its
// name: two modules' `Note`s are two keys): that key is what a handler
// dispatches on at runtime, so Cmd[A] and Cmd[B] can't both flow past one
// handler for Cmd[A].
//
// As a body is inferred, an emit, or a call of a function or block that
// emits, routes each type outward through the emit scopes enclosing it
// (emitScope): a handler for its key takes it (and its type must be the
// handler's), a function body checks it against the row it declares, a
// block argument adds it to its own row (incurred where the block is
// passed, like its writes), and anything else rejects it: a `{{ }}` field
// (fields run concurrently), a type body (field defaults run whenever values
// are made, outside any handler), or the top level (nothing could handle it).
//
// Since calls route the callee's declared row, instantiated for the call,
// and a block's row is complete before the call it's passed to is checked,
// every check is made on the spot.

// emitElem is one type in a row.
type emitElem struct {
	key *Type
	typ hm.Type // non-null
	// via names the callee it comes from, for messages: "" for an `emit`.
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

	// esFn: the body's effect, which holds a block's row, the function's
	// name, and the row it declares (with the body's rigid type variables).
	eff      *Effect
	name     string
	declared []hm.Type
	hasRow   bool

	// esHandler: the types handled, by key, and the clauses written without
	// type arguments (`c: Cmd =>`), which take what the handled code emits.
	handles map[*Type]hm.Type
	open    map[*Type]*HandleClause
	// watch watches the handled code for its clauses' writes (narrowlog.go).
	watch *handleWatch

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

// emitKey returns the key handlers dispatch on for values of type t: its
// type constructor, by identity. Every declaration is its own *Type (one per
// module per build: see dangModule), so two modules' types of one name are
// two keys, and a generic type's instances share their origin's.
func emitKey(t hm.Type) (*Type, bool) {
	t, _ = stripNonNull(t)
	ty, ok := t.(*Type)
	if !ok || ty.Named == "" {
		return nil, false
	}
	o := ty.Origin()
	if o.Canonical != nil {
		o = o.Canonical
	}
	return o, true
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

// hasEmitMap reports whether values of t, emitted with key, have a map
// method taking a block and making another instance of their type, as the
// hint `emit x.map { … }` needs.
func hasEmitMap(t hm.Type, key *Type) bool {
	inner, _ := stripNonNull(t)
	ty, ok := inner.(*Type)
	if !ok {
		return false
	}
	scheme, ok := ty.LocalSchemeOf("map")
	if !ok || scheme == nil {
		return false
	}
	mt, _ := scheme.Type()
	ft := fnTypeOf(mt)
	if ft == nil || ft.Block() == nil {
		return false
	}
	k, ok := emitKey(ft.ReturnType())
	return ok && k == key
}

// rowWant returns the type row has for key, or nil.
func rowWant(row []hm.Type, key *Type) hm.Type {
	for _, t := range row {
		if k, ok := emitKey(t); ok && k == key {
			return emitRowType(t)
		}
	}
	return nil
}

// routeEmit routes el outward from sc, reporting where it can't go.
func routeEmit(sc *emitScope, el emitElem, report func(Node, string)) {
	for ; sc != nil; sc = sc.parent {
		switch sc.kind {
		case esHandler:
			if c, ok := sc.open[el.key]; ok {
				sc.watch.noteEmit()
				c.takeOpen(el, report)
				return
			}
			want, ok := sc.handles[el.key]
			if !ok {
				continue
			}
			sc.watch.noteEmit()
			if !sameEmitType(el.typ, want) {
				report(el.node, fmt.Sprintf("%s but the enclosing handler takes %s; handle %s separately, closer in",
					emitSubject(el), showEmit(want), showEmit(el.typ)))
			}
			return
		case esField:
			report(el.node, fmt.Sprintf("%s but %s, so nothing in a field may emit; handle it inside the field",
				emitSubject(el), concurrentFields))
			return
		case esLazy:
			report(el.node, fmt.Sprintf("%s but %s; handle it here", emitSubject(el), sc.why))
			return
		case esFn:
			switch {
			case sc.hasRow:
				want := rowWant(sc.declared, el.key)
				if want != nil && sc.eff != nil && sc.eff.block && hasFlexibleVars(want) {
					// A block's row is its parameter's, whose type variables
					// the call may bind only later, after this check.
					report(el.node, fmt.Sprintf("%s but this block's row, %s, isn't known yet here: declare the type the block is for, e.g. on a `let`",
						emitSubject(el), showEmit(want)))
					return
				}
				switch {
				case want == nil:
					report(el.node, fmt.Sprintf("%s but %s may only emit %s: handle it (%s), or declare it",
						emitSubject(el), sc.name, showRow(sc.declared), handleHint(el.typ)))
				case !sameEmitType(el.typ, want) && hasEmitMap(el.typ, el.key):
					report(el.node, fmt.Sprintf("%s but %s may only emit %s: handle it, and emit it as a %s (`… handle { x: %s => emit x.map { … } }`)",
						emitSubject(el), sc.name, showRow(sc.declared), showEmit(want), el.typ))
				case !sameEmitType(el.typ, want):
					report(el.node, fmt.Sprintf("%s but %s may only emit %s: handle it (%s), and emit a %s in its place",
						emitSubject(el), sc.name, showRow(sc.declared), handleHint(el.typ), showEmit(want)))
				}
			case sc.eff != nil && sc.eff.block:
				// A block argument's row is incurred where it's passed.
				sc.eff.addEmit(el, report)
			default:
				what := fmt.Sprintf("`%s` emits %s here", sc.name, showEmit(el.typ))
				if el.via != "" {
					what = fmt.Sprintf("`%s` calls %s, which emits %s", sc.name, el.via, showEmit(el.typ))
				}
				report(el.node, fmt.Sprintf("%s, but declares no emits: add `emits %s` to its signature, or handle it (%s)",
					what, showEmit(el.typ), handleHint(el.typ)))
			}
			return
		}
	}
	report(el.node, fmt.Sprintf("%s which nothing handles: handle it (%s), or collect it (`collect %s { … }`)",
		emitSubject(el), handleHint(el.typ), el.typ))
}

// hasFlexibleVars reports whether t holds a type variable inference may
// still bind.
func hasFlexibleVars(t hm.Type) bool {
	for tv := range t.FreeTypeVar() {
		if !tv.IsRigid() {
			return true
		}
	}
	return false
}

// emitTarget returns the type a value emitted at sc with the given key is
// known to go to: the type of the handler or declared row taking it.
func emitTarget(sc *emitScope, key *Type) hm.Type {
	for ; sc != nil; sc = sc.parent {
		switch sc.kind {
		case esHandler:
			if _, ok := sc.open[key]; ok {
				return nil
			}
			if t, ok := sc.handles[key]; ok {
				return t
			}
		case esFn:
			if sc.hasRow {
				return rowWant(sc.declared, key)
			}
			if sc.eff == nil || !sc.eff.block {
				return nil
			}
			// A block argument's row is routed where the call receiving it
			// is: the code around it.
		default:
			return nil
		}
	}
	return nil
}

// joinEmit returns the one type values of a and b (with one key) are both
// emitted as: either, when the other fits it, or their join, which variance
// allows (Cmd[+m]: a Cmd[At!] and a Cmd[Name!] are Cmd[Msg!]s).
func joinEmit(a, b hm.Type) (hm.Type, bool) {
	switch {
	case sameEmitType(b, a):
		return a, true
	case sameEmitType(a, b):
		return b, true
	}
	joined, _, err := hm.MergeTypes(a, b)
	if err != nil {
		return nil, false
	}
	if _, ok := emitKey(joined); !ok {
		return nil, false
	}
	return emitRowType(joined), true
}

// addEmit adds el to a block's row.
func (e *Effect) addEmit(el emitElem, report func(Node, string)) {
	for i, have := range e.emits {
		if have.key != el.key {
			continue
		}
		joined, ok := joinEmit(have.typ, el.typ)
		if !ok {
			report(el.node, fmt.Sprintf("%s but this block also emits %s; a row holds one type per type constructor (%s): handle one of them",
				emitSubject(el), showEmit(have.typ), el.key))
			return
		}
		e.emits[i].typ = joined
		return
	}
	e.emits = append(e.emits, el)
}

// takeOpen takes el, emitted by the code a handle with a clause written
// without type arguments (`c: Cmd =>`) handles, into the clause's type.
func (c *HandleClause) takeOpen(el emitElem, report func(Node, string)) {
	if c.MatchType == nil {
		c.MatchType = el.typ
		return
	}
	joined, ok := joinEmit(c.MatchType, el.typ)
	if !ok {
		report(el.node, fmt.Sprintf("%s but the handled code also emits %s, so the type of `%s: %s` is ambiguous: write its type arguments",
			emitSubject(el), showEmit(c.MatchType), c.Binding.Name, el.key))
		return
	}
	c.MatchType = joined
}

// emitRow returns what a function emits: the row it declares, or a block's.
func (e *Effect) emitRow() []hm.Type {
	if e == nil {
		return nil
	}
	if e.declaredEmits != nil {
		return e.declaredEmits
	}
	if e.inheritEmits != nil {
		if row := e.inheritEmits(); row != nil {
			return row
		}
	}
	els := append([]emitElem(nil), e.emits...)
	sort.SliceStable(els, func(i, j int) bool { return els[i].key.String() < els[j].key.String() })
	row := make([]hm.Type, len(els))
	for i, el := range els {
		row[i] = el.typ
	}
	return row
}

// emitReporter returns how errors found routing at ctx are reported: queued
// with the solver's (deduplicated, as a call may be checked twice), or kept
// in errs without one.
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
func routeDirect(ctx context.Context, key *Type, t hm.Type, node Node) error {
	var errs []error
	routeEmit(emitScopeFrom(ctx), emitElem{key: key, typ: t, node: node}, emitReporter(ctx, &errs))
	if len(errs) > 0 {
		return errs[0]
	}
	return nil
}

// absorbEmits routes what calling a function of type ft emits, at node:
// its declared row, or a block argument's row. name names the callee in
// messages.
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
	row := ft.Emits()
	if row == nil && eff != nil && eff.inheritEmits != nil {
		// A method declared before the interface it implements was: its
		// row is looked up now.
		row = eff.inheritEmits()
	}
	if row != nil {
		for _, t := range row {
			if key, ok := emitKey(t); ok {
				routeEmit(at, emitElem{key: key, typ: emitRowType(t), via: name, node: node}, report)
			}
		}
		return
	}
	if eff != nil && eff.block {
		// What a block emits keeps naming where in the block it comes from,
		// which is right there to see.
		for _, el := range append([]emitElem(nil), eff.emits...) {
			routeEmit(at, el, report)
		}
	}
}

// checkEscapeEmits reports a function value that emits being stored,
// returned or collected: it may run after any handler around it is gone.
// A row its type declares goes with it, wherever it is stored (a function
// type fits another only if the other declares its row too), and whoever
// calls it handles that.
func checkEscapeEmits(ctx context.Context, node Node, name string, t hm.Type) error {
	ft := fnTypeOf(t)
	if ft == nil || ft.Emits() != nil {
		return nil
	}
	row := effectOf(ft).emitRow()
	if len(row) == 0 {
		return nil
	}
	return reportEffectError(ctx, NewInferError(fmt.Errorf(
		"`%s` emits %s, so it can only be called or passed to be called, not stored, returned, or put in a collection: it may run after any handler around it is gone",
		name, showRow(row)), node))
}

// checkImplEmits checks that a method emits no more than the interface
// member it implements declares. A method declaring no row is checked with
// the row it inherits, from whichever member that is: a type implementing
// several interfaces must fit every one of them. implIsIface says the
// implementation is itself an interface's member, which can't handle it.
func checkImplEmits(implFn, ifaceFn *hm.FunctionType, implName, ifaceName string, implIsIface bool) error {
	if implFn == nil || ifaceFn == nil {
		return nil
	}
	row := implFn.Emits()
	if row == nil {
		row = effectOf(implFn).emitRow()
	}
	for _, t := range row {
		key, _ := emitKey(t)
		want := rowWant(ifaceFn.Emits(), key)
		switch {
		case want == nil && len(ifaceFn.Emits()) == 0:
			fix := "handle it in " + implName
			if implIsIface {
				fix = "drop it from " + implName
			}
			return fmt.Errorf("%s emits %s, but %s emits nothing: callers through the interface won't handle it; declare it there (`emits %s`), or %s",
				implName, showEmit(t), ifaceName, showEmit(t), fix)
		case want == nil, !sameEmitType(emitRowType(t), want):
			return fmt.Errorf("%s emits %s, but %s may only emit %s",
				implName, showEmit(t), ifaceName, showRow(ifaceFn.Emits()))
		}
	}
	return nil
}

// inheritedEmitRow returns the row of the interface member a method named
// name of self implements, if it declares one, and the member's name. A
// method declaring no row takes it: a lookup, not inference.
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

// emitCalleeName names a callee for messages: `Type.method` for a method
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
// caller's handlers; a handler here would take it first at runtime. A
// parameter declaring a row (`&f(x: T): U emits A`) is exempt: its row is its
// type's, routed wherever it is called, here too.
func checkParamUnderHandler(ctx context.Context, callee *Effect, node Node) {
	var params []*Effect
	switch callee.kind {
	case effParam:
		params = []*Effect{callee}
	case effClosure:
		params = forwardedParams(callee)
	}
	for _, p := range params {
		if p.rowDeclared {
			// Its row is its type's: routed here, like any callee's.
			continue
		}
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
	seen := map[*Type]bool{}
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
