package dang

import (
	"context"
	"fmt"
	"maps"
	"sort"
	"strings"

	"github.com/vito/dang/v2/pkg/hm"
)

// Emits rows.
//
// `emit v` hands v to the nearest dynamically enclosing handler for v's type
// and carries on; `expr handle { x: T! => ... }` installs a handler
// around expr. What a function may emit without handling it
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
	// env is node's scope, whose names messages call types by: they say
	// what to write there.
	env hm.Env
}

// spell is a type as it's written where el is emitted.
func (el emitElem) spell(t hm.Type) hm.Type { return spelledIn(el.env, t) }

func (el emitElem) show(t hm.Type) string { return showEmit(el.spell(t)) }

func (el emitElem) showRow(row []hm.Type) string {
	spelled := make([]hm.Type, len(row))
	for i, t := range row {
		spelled[i] = el.spell(t)
	}
	return showRow(spelled)
}

// subject starts a message about el.
func (el emitElem) subject() string {
	if el.via == "" {
		return "this emits " + el.show(el.typ) + ","
	}
	return fmt.Sprintf("%s emits %s,", el.via, el.show(el.typ))
}

// handleHint shows how to handle el, doing do, around what emits it. An `emit
// x handle { … }` handles what x emits, so an emit itself needs parentheses.
func (el emitElem) handleHint(do string) string {
	what := "…"
	if _, direct := el.node.(*Emit); direct {
		what = "(emit …)"
	}
	return fmt.Sprintf("`%s handle { x: %s => %s }`", what, el.spell(el.typ), do)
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

// emitFits reports whether a value of type have goes where want is handled
// or declared. It pins what have leaves open: a `Log[_]` holding a local
// that is still only null, taken as a Log[String], makes that a String.
func emitFits(have, want hm.Type) bool {
	_, err := hm.Assignable(have, want)
	return err == nil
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

func rowKeys(row []hm.Type) []*Type {
	var keys []*Type
	for _, t := range row {
		if key, ok := emitKey(t); ok {
			keys = append(keys, key)
		}
	}
	return keys
}

// routeEmit routes el outward from sc, reporting where it can't go.
func routeEmit(sc *emitScope, el emitElem, report func(Node, string)) {
	for ; sc != nil; sc = sc.parent {
		switch sc.kind {
		case esHandler:
			if c, ok := sc.open[el.key]; ok {
				sc.watch.noteEmit(el.key)
				c.takeOpen(el, report)
				return
			}
			want, ok := sc.handles[el.key]
			if !ok {
				continue
			}
			sc.watch.noteEmit(el.key)
			if !emitFits(el.typ, want) {
				report(el.node, fmt.Sprintf("%s but the enclosing handler takes %s; handle %s separately, closer in",
					el.subject(), el.show(want), el.show(el.typ)))
			}
			return
		case esField:
			report(el.node, fmt.Sprintf("%s but %s, so nothing in a field may emit; handle it inside the field",
				el.subject(), concurrentFields))
			return
		case esLazy:
			report(el.node, fmt.Sprintf("%s but %s; handle it here", el.subject(), sc.why))
			return
		case esFn:
			switch {
			case sc.hasRow:
				want := rowWant(sc.declared, el.key)
				switch {
				case want == nil:
					report(el.node, fmt.Sprintf("%s but %s may only emit %s: handle it (%s), or declare it",
						el.subject(), sc.name, el.showRow(sc.declared), el.handleHint("…")))
				case emitFits(el.typ, want):
				case hasEmitMap(el.typ, el.key):
					report(el.node, fmt.Sprintf("%s but %s may only emit %s: handle it, and emit it as a %s (%s)",
						el.subject(), sc.name, el.showRow(sc.declared), el.show(want), el.handleHint("emit x.map { … }")))
				default:
					report(el.node, fmt.Sprintf("%s but %s may only emit %s: handle it (%s), and emit a %s in its place",
						el.subject(), sc.name, el.showRow(sc.declared), el.handleHint("…"), el.show(want)))
				}
			case sc.eff != nil && sc.eff.block:
				// A block argument's row is incurred where it's passed.
				sc.eff.addEmit(el, report)
			default:
				what := fmt.Sprintf("`%s` emits %s here", sc.name, el.show(el.typ))
				if el.via != "" {
					what = fmt.Sprintf("`%s` calls %s, which emits %s", sc.name, el.via, el.show(el.typ))
				}
				report(el.node, fmt.Sprintf("%s, but declares no emits: add `emits %s` to its signature, or handle it (%s)",
					what, el.show(el.typ), el.handleHint("…")))
			}
			return
		}
	}
	report(el.node, fmt.Sprintf("%s which nothing handles: handle it (%s)", el.subject(), el.handleHint("…")))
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

// rowOwner returns the body of the function whose declared row a value with
// the given key, emitted at ctx, leaves through, or nil when it's handled
// first.
func rowOwner(ctx context.Context, key *Type) *effFrame {
	for sc := emitScopeFrom(ctx); sc != nil; sc = sc.parent {
		switch sc.kind {
		case esHandler:
			if _, ok := sc.handles[key]; ok {
				return nil
			}
		case esFn:
			if sc.hasRow {
				return ownerFrame(effFrameFrom(ctx), sc.eff)
			}
			if sc.eff == nil || !sc.eff.block {
				return nil
			}
			// A block's row is routed where the call receiving it is.
		default:
			return nil
		}
	}
	return nil
}

// joinEmit returns the one type values of a and b, both with the given key,
// are emitted as: either, when the other fits it, or their join, which
// variance allows (Cmd[+m]: a Cmd[At!] and a Cmd[Name!] are Cmd[Msg!]s). An
// interface they share isn't one: a handler for their constructor takes them.
func joinEmit(key *Type, a, b hm.Type) (hm.Type, bool) {
	joined, _, err := hm.MergeTypes(a, b)
	if err != nil {
		return nil, false
	}
	if k, ok := emitKey(joined); !ok || k != key {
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
		joined, ok := joinEmit(el.key, have.typ, el.typ)
		if !ok {
			report(el.node, fmt.Sprintf("%s but this block also emits %s; a row holds one type per type constructor (%s): handle one of them",
				el.subject(), el.show(have.typ), el.show(el.key)))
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
	joined, ok := joinEmit(el.key, c.MatchType, el.typ)
	if !ok {
		report(el.node, fmt.Sprintf("%s but the handled code also emits %s, so the type of `%s: %s` is ambiguous: write its type arguments",
			el.subject(), el.show(c.MatchType), c.Binding.Name, el.show(el.key)))
		return
	}
	c.MatchType = joined
}

// emitRow returns what a function emits: the row it declares or inherits, or
// a block's.
func (e *Effect) emitRow() []hm.Type {
	if e == nil {
		return nil
	}
	if e.declaredEmits != nil {
		return e.declaredEmits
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
func routeDirect(ctx context.Context, env hm.Env, key *Type, t hm.Type, node Node) error {
	var errs []error
	noteRowEmit(ctx, node, key)
	routeEmit(emitScopeFrom(ctx), emitElem{key: key, typ: t, node: node, env: env}, emitReporter(ctx, &errs))
	if len(errs) > 0 {
		return errs[0]
	}
	return nil
}

// absorbEmits routes what calling a function of type ft emits, at node:
// its declared row, or a block argument's row. name names the callee in
// messages, and env is node's scope.
func absorbEmits(ctx context.Context, env hm.Env, ft *hm.FunctionType, node Node, name string) {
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
		noteRowEmit(ctx, node, rowKeys(row)...)
		for _, t := range row {
			if key, ok := emitKey(t); ok {
				routeEmit(at, emitElem{key: key, typ: emitRowType(t), via: name, node: node, env: env}, report)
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
func checkEscapeEmits(ctx context.Context, node Node, name string, t hm.Type) error {
	ft := fnTypeOf(t)
	if ft == nil {
		return nil
	}
	row := ft.Emits()
	if row == nil {
		row = effectOf(ft).emitRow()
	}
	if len(row) == 0 {
		return nil
	}
	return reportEffectError(ctx, NewInferError(fmt.Errorf(
		"`%s` emits %s, so it can only be called or passed to be called, not stored, returned, or put in a collection: it may run after any handler around it is gone",
		name, showRow(row)), node))
}

// rowMisfit is solveImplementation's error for a type a method may emit that
// the interface's member may not.
type rowMisfit struct {
	field string
	// emits is the type as the method declares it, and here what that is
	// where the interface's callers reach it.
	emits, here hm.Type
	row         []hm.Type
}

func (e *rowMisfit) Error() string {
	return fmt.Sprintf("field %q emits %s, but the interface's may only emit %s", e.field, showEmit(e.here), showRow(e.row))
}

// between is the error for impl's method, declared in env, naming both sides.
func (e *rowMisfit) between(iface, impl *Type, env hm.Env) error {
	implName, ifaceName := impl.String()+"."+e.field, iface.String()+"."+e.field
	el := emitElem{env: env}
	emitted, here := el.show(e.emits), el.show(e.here)
	if here != emitted {
		emitted = fmt.Sprintf("%s (here %s)", emitted, here)
	}
	if len(e.row) > 0 {
		return fmt.Errorf("%s emits %s, but %s may only emit %s",
			implName, emitted, ifaceName, el.showRow(e.row))
	}
	fix := "handle it in " + implName
	if impl.Kind == InterfaceKind {
		// An interface's member can't handle it.
		fix = "drop it from " + implName
	}
	return fmt.Errorf("%s emits %s, but %s emits nothing: callers through the interface won't handle it; declare it there (`emits %s`), or %s",
		implName, emitted, ifaceName, here, fix)
}

// inheritEmits gives the methods of c that declare no row the ones they take
// from the interfaces c implements (see inheritedEmitRow), for code that
// reads their signatures before c's body is checked. The interfaces' own
// members may be declared later than c, so it waits for them. env is the
// scope c is declared in.
func (c *ObjectDecl) inheritEmits(ctx context.Context, env TypeScope, fresh hm.Fresher) {
	if len(c.Implements) == 0 {
		return
	}
	whenDeclared(ctx, func() error {
		// c may be nested, and not linked to its interfaces yet: read the
		// clause itself.
		links, err := planImplements(ctx, env, fresh, c.Inferred, c.Implements, c.ImplementsArgs)
		if err != nil {
			return err
		}
		var unready error
		var supers, generic []*Type
		for _, link := range links {
			if link.super.incompleteContract {
				unready = fmt.Errorf("%s's field signatures are not yet known", link.super)
			}
			if link.super.IsGeneric() {
				generic = append(generic, link.super.Instantiate(link.args))
			} else {
				supers = append(supers, link.super)
			}
		}
		supers = append(supers, generic...)
		for _, form := range c.bodyFormsWithoutNew() {
			fd, _ := form.(*FunDecl)
			if field, ok := form.(*FieldDecl); ok {
				fd = field.funDecl()
			}
			switch {
			case fd == nil || fd.Emits != nil:
			case fd.Inferred == nil:
				unready = fmt.Errorf("%s's signature is not yet known", fd.Named)
			default:
				row, _ := inheritedEmitRow(supers, fd.Named, fd.Inferred)
				fd.Inferred.SetEmits(row)
				fd.fnEffects().latent.declaredEmits = row
			}
		}
		return unready
	})
}

// interfaceSupers returns the interfaces t is linked to, the generic ones
// for t's own parameters.
func (t *Type) interfaceSupers() []*Type {
	var supers []*Type
	for _, iface := range t.interfaces {
		if it, ok := iface.(*Type); ok && !it.IsGeneric() {
			supers = append(supers, it)
		}
	}
	for _, gs := range t.genericSupers {
		if gs.super.Kind == InterfaceKind {
			supers = append(supers, gs.super.Instantiate(gs.args))
		}
	}
	return supers
}

// inheritedEmitRow returns the row a method named name with signature sig,
// declaring none, takes: that of the member it implements of the first of
// supers whose member has one. It returns the member's name too.
func inheritedEmitRow(supers []*Type, name string, sig *hm.FunctionType) ([]hm.Type, string) {
	for _, it := range supers {
		scheme, ok := it.SchemeOf(name)
		if !ok {
			continue
		}
		t, _ := scheme.Type()
		if ft := fnTypeOf(t); ft != nil && ft.Emits() != nil {
			return implementedRow(ft, sig), it.String() + "." + name
		}
	}
	return nil, ""
}

// implementedRow writes the row of member, an interface's, in the variables
// of sig, the method implementing it: the `Log[a!]` of `send(x: a!)` is a
// `Log[b!]` for `send(x: b!)`. A type sig has no one way to write (the
// `Log[a!]` of `send(x: a!, y: a!)` for `send(x: b!, y: c!)`) is left out:
// the method must declare what it emits.
func implementedRow(member, sig *hm.FunctionType) []hm.Type {
	vars := hm.NewTypeVarSet()
	for _, t := range member.Emits() {
		for tv := range t.FreeTypeVar() {
			if !tv.IsRigid() && !tv.IsWeak() {
				vars.Add(tv)
			}
		}
	}
	if len(vars) == 0 {
		return member.Emits()
	}

	read := hm.NewSubs()
	differs := hm.NewTypeVarSet()
	visit := func(tv hm.TypeVariable, t hm.Type) {
		t = bareReading(t)
		if prev, seen := read[tv]; !seen {
			read[tv] = t
		} else if !sameType(prev, t) {
			differs.Add(tv)
		}
	}
	// Arguments go by name, whatever their order.
	args, _ := member.Arg().(*RecordType)
	sigArgs, _ := sig.Arg().(*RecordType)
	if args != nil && sigArgs != nil {
		for _, arg := range args.Fields {
			if own, ok := sigArgs.SchemeOf(arg.Key); ok {
				at, _ := arg.Value.Type()
				ot, _ := own.Type()
				hm.MatchInstance(at, ot, visit)
			}
		}
	}
	if member.Block() != nil && sig.Block() != nil {
		hm.MatchInstance(member.Block(), sig.Block(), visit)
	}
	// The result may be narrower than the interface's, so it only says what
	// a variable is when nothing else does.
	if sig.Ret(false) != nil {
		fromArgs := maps.Clone(read)
		hm.MatchInstance(member.Ret(false), sig.Ret(false), func(tv hm.TypeVariable, t hm.Type) {
			if _, ok := fromArgs[tv]; !ok {
				visit(tv, t)
			}
		})
	}

	rowless := hm.NewFnType(member.Arg(), member.Ret(false))
	rowless.SetBlock(member.Block())
	used := rowless.FreeTypeVar()
	for tv := range vars {
		if _, ok := read[tv]; !ok && !used.Contains(tv) {
			// It is any type at all, here as there.
			read[tv] = hm.Freshen(tv)
		}
	}
	var row []hm.Type
	for _, t := range member.Emits() {
		written := true
		for tv := range t.FreeTypeVar() {
			_, ok := read[tv]
			if vars.Contains(tv) && (!ok || differs.Contains(tv)) {
				written = false
			}
		}
		if written {
			row = append(row, t.Apply(read).(hm.Type))
		}
	}
	return row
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
// caller's handlers; a handler here would take it first at runtime. (A
// prototype restriction: a parameter could declare a row its function
// handles instead.)
func checkParamUnderHandler(ctx context.Context, callee *Effect, node Node) {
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
			return nil, fmt.Errorf("emits: %s appears twice; a row holds one type per type constructor", showEmit(spelledIn(env, key)))
		}
		seen[key] = true
		row = append(row, t)
	}
	return row, nil
}
