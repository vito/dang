package dang

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/vito/dang/v2/pkg/hm"
)

// Emits rows.
//
// `emit v` hands v to the nearest enclosing handler taking it and carries on;
// `expr handle { x: T! => ... }` installs a handler around expr. What a
// function's `emits` declares (`f(): T emits A! | B!`) is what may come out of
// it, not what everything it calls might do: its row. A method implementing an
// interface member takes the member's row by declaring none.
//
// A function is a boundary. An `emit` written in it that no handler there
// takes must be of a type its row lists. What a call in it emits, and no
// handler there takes, goes on out only when the row lists the type's family:
// its type constructor, by identity, not by name (two modules' `Note`s are
// two) nor by shape. It must fit the row's type then, by assignability, so
// variance applies: a Cmd[At!] fits `emits Cmd[Msg!]!` when Cmd is covariant.
// Otherwise it stops there: nothing further out was told of it. So a row
// holds at most one type per family, and is all a caller needs to know.
//
// A block isn't a boundary: what it emits goes to the handlers, and then to the
// function, that it's written in, wherever it is called from.
//
// A handler's clauses are type patterns, matched as a `case` matches its
// operand (see type_switch.go). A value goes to the first clause that takes
// it; one that no clause takes goes on out. So a handler sees the values its
// code emits, and the types they are emitted as say which clauses can match,
// and what a clause leaves for the handlers further out.
//
// As a body is inferred, an emit, or a call of a function or block that
// emits, routes each type outward through the emit scopes enclosing it
// (emitScope): a handler notes it and keeps what it always takes; a function
// body checks it against its row; a block argument adds it to its own
// (incurred where the block is passed, like its writes). A `{{ }}` field
// (fields run concurrently) and a type body (field defaults run whenever values
// are made, outside any handler) reject it.
//
// Since calls route the callee's declared row, instantiated for the call,
// and a block's row is complete before the call it's passed to is checked,
// routing needs no second pass. Only a handler's clauses wait for all their
// code emits (HandleExpr.Infer).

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
	// past are the clauses that didn't always take it, on its way out.
	past []handlePattern
}

// direct reports whether el is an `emit` rather than what a call emits.
func (el emitElem) direct() bool { return el.via == "" }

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
	// from is the interface member it takes its row from, declaring none,
	// and unsaid what that emits that the row leaves out (see emitRow).
	from   string
	unsaid []hm.Type

	// noRow, for an esFn, is why the function can't declare a row.
	noRow string

	// esHandler: what the clauses match, in order, and what the handled
	// code emits that reaches them.
	patterns []handlePattern
	emitted  []emitElem
	// watch watches the handled code for its clauses' writes (narrowlog.go).
	watch *handleWatch

	// esLazy: why nothing may be emitted here.
	why string
}

// handlePattern is what a handle's clause matches, as far as is known before
// what the handled code emits is.
type handlePattern struct {
	// typ is the pattern's type. For a generic type written without
	// arguments (`c: Cmd! =>`), which has those of what it takes, it is the
	// type itself, and open is set.
	typ  hm.Type
	open bool
}

// family reports whether the pattern names a type of the family key.
func (p handlePattern) family(key *Type) bool {
	k, ok := emitKey(p.typ)
	return ok && k == key
}

// takesAll reports whether the pattern takes every value of type t, which is
// no union.
func (p handlePattern) takesAll(t hm.Type) bool {
	fits := typeFits
	if p.open {
		fits = typeFitsByOrigin
	}
	if !fits(t, p.typ) {
		return false
	}
	// A value kept as an interface it has the shape of isn't declared to
	// implement what the interface extends (see patternOperandLeavesPast).
	mod, ok := unwrapNonNull(t).(*Type)
	want, _ := unwrapNonNull(p.typ).(*Type)
	return !ok || mod.Kind != InterfaceKind || want != nil && want.isStructural() || fits(p.typ, t)
}

// takenBy reports whether patterns, tried in order, take every value of type t.
func takenBy(t hm.Type, patterns []handlePattern) bool {
	if mod, ok := unwrapNonNull(t).(*Type); ok && mod.Kind == UnionKind && mod.SourceSchema != nil {
		var types []hm.Type
		for _, p := range patterns {
			types = append(types, p.typ)
		}
		return typeCoveredBy(t, types)
	}
	for _, leaf := range patternOperandLeaves(t) {
		if !slices.ContainsFunc(patterns, func(p handlePattern) bool { return p.takesAll(hm.NonNull(leaf)) }) {
			return false
		}
	}
	return true
}

// mayTake reports whether a pattern of type p may take a value emitted as a
// t. A value of an interface's type may be of any other's too.
func mayTake(p, t hm.Type) bool {
	return slices.ContainsFunc(patternOperandLeaves(t), func(leaf hm.Type) bool {
		if typesOverlap(p, leaf) {
			return true
		}
		mod, _ := unwrapNonNull(leaf).(*Type)
		return mod != nil && isOpenKind(mod) && slices.ContainsFunc(patternOperandLeaves(p), func(q hm.Type) bool {
			want, ok := unwrapNonNull(q).(*Type)
			return ok && isOpenKind(want)
		})
	})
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

// emitRow is what a function's signature says it may emit.
type emitRow struct {
	// types is the row, declared or inherited; nil without one.
	types []hm.Type
	// from is the interface member (`Out.send`) a method declaring no row
	// takes it from.
	from string
	// unsaid are the types in from's row that types leaves out, as from has
	// them: the method's signature doesn't say which of its own they are.
	unsaid []hm.Type
}

// declareEmitRow gives the innermost function body its row.
func declareEmitRow(ctx context.Context, row emitRow) {
	sc := emitScopeFrom(ctx)
	if sc == nil || sc.kind != esFn {
		return
	}
	sc.declared = row.types
	sc.hasRow = row.types != nil
	sc.from = row.from
	sc.unsaid = row.unsaid
}

// describe names the function for messages about its row.
func (sc *emitScope) describe() string {
	if sc.from != "" {
		return fmt.Sprintf("%s (as %s)", sc.name, sc.from)
	}
	return sc.name
}

// unsaidError reports el, of the family of want, which the interface member
// the function takes its row from emits but the row leaves out. It neither
// goes on out, as nothing says as what, nor stops there: the member says it
// comes out.
func (sc *emitScope) unsaidError(el emitElem, want hm.Type) string {
	template := func(t hm.Type) string {
		key, _ := emitKey(t)
		return el.spell(key).String() + "[…]!"
	}
	var row []string
	for _, t := range sc.unsaid {
		if k, _ := emitKey(t); k == el.key && len(el.typ.FreeTypeVar()) > 0 {
			row = append(row, el.spell(el.typ).String())
		} else {
			row = append(row, template(t))
		}
	}
	for _, t := range sc.declared {
		row = append(row, el.spell(t).String())
	}
	return fmt.Sprintf("%s but %s declares no emits, and can't inherit the %[4]s of %[5]s, since its own type variables leave open which %[3]s that is: declare a row that fits %[5]s's (`emits %[6]s`), or handle it (%[7]s)",
		el.subject(), sc.name, el.spell(el.key), el.show(want), sc.from, strings.Join(row, " | "), el.handleHint("…"))
}

// emitKey returns the family a value emitted as a t is in, which a row lists
// it by: its type constructor, by identity. Every declaration is its own *Type (one per
// module per build: see dangModule), so two modules' types of one name are
// two keys, and a generic type's instances share their origin's.
func emitKey(t hm.Type) (*Type, bool) {
	t, _ = stripNonNull(t)
	ty, ok := t.(*Type)
	if !ok || ty.Named == "" || ty.Kind == CollectionKind {
		// A list or a map is told apart by what it holds, not as a family.
		return nil, false
	}
	o := ty.Origin()
	if o.Canonical != nil {
		o = o.Canonical
	}
	return o, true
}

// showEmit renders a row type for messages, which name what is emitted: it is
// never null, so without the outer `!` that writing the type takes.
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
			return t
		}
	}
	return nil
}

// takenIn passes el by the handler sc, returning whether its clauses take all
// of el's values, so that none goes on out.
func (sc *emitScope) takenIn(el *emitElem) bool {
	el.past = append(slices.Clip(el.past), sc.patterns...)
	return takenBy(el.typ, el.past)
}

type emitOutcome uint8

const (
	emitInvalid emitOutcome = iota
	emitTaken
	emitInBlock
	emitForwarded
	emitStopped
	emitNoFrame
)

// routeEmit routes el outward from sc, reporting where it can't go.
func routeEmit(sc *emitScope, el emitElem, report func(Node, string)) (outcome emitOutcome) {
	for ; sc != nil; sc = sc.parent {
		switch sc.kind {
		case esHandler:
			sc.watch.noteEmit(el.typ)
			for i, p := range sc.patterns {
				if p.open || !p.family(el.key) || takenBy(el.typ, sc.patterns[:i]) || emitFits(el.typ, p.typ) {
					continue
				}
				// A handler has one clause for a generic type, whatever its
				// arguments, so the clause would take this one too.
				report(el.node, fmt.Sprintf("%s but the enclosing handler takes %s; handle %s separately, closer in",
					el.subject(), el.show(p.typ), el.show(el.typ)))
				el.typ = p.typ
				sc.note(el)
				return
			}
			sc.note(el)
			if sc.takenIn(&el) {
				return emitTaken
			}
		case esField:
			report(el.node, fmt.Sprintf("%s but %s, so nothing in a field may emit; handle it inside the field",
				el.subject(), concurrentFields))
			return
		case esLazy:
			report(el.node, fmt.Sprintf("%s but %s; handle it here", el.subject(), sc.why))
			return
		case esFn:
			if sc.eff != nil && sc.eff.block {
				// A block argument's row is incurred where it's passed.
				sc.eff.addEmit(el)
				return emitInBlock
			}
			want, unsaid := rowWant(sc.declared, el.key), rowWant(sc.unsaid, el.key)
			switch {
			case want != nil && emitFits(el.typ, want):
				return emitForwarded
			case el.direct() && sc.hasRow && holdsNarrowed(el.typ):
				report(el.node, fmt.Sprintf("this emits a selection of %s, which holds only the fields selected, but %s may only emit %s: emit a type of your own holding them",
					el.show(el.typ), sc.describe(), el.showRow(sc.declared)))
			case want != nil && hasEmitMap(el.typ, el.key):
				report(el.node, fmt.Sprintf("%s but %s may only emit %s: handle it, and emit it as a %s (%s)",
					el.subject(), sc.describe(), el.showRow(sc.declared), el.show(want), el.handleHint("emit x.map { … }")))
			case want != nil:
				report(el.node, fmt.Sprintf("%s but %s may only emit %s: handle it (%s), and emit a %s in its place",
					el.subject(), sc.describe(), el.showRow(sc.declared), el.handleHint("…"), el.show(want)))
			case unsaid != nil:
				report(el.node, sc.unsaidError(el, unsaid))
			case !el.direct():
				// The function says nothing of what it calls emitting this:
				// it stops here.
				if eff := sc.eff; eff != nil {
					eff.stopsEmits = true
				} else if sc.parent != nil && sc.parent.eff != nil {
					// The body of a new(), within its constructor's effect
					// (see withNewBody).
					sc.parent.eff.stopsEmits = true
				}
				return emitStopped
			case sc.noRow != "":
				report(el.node, fmt.Sprintf("%s but %s: handle it (%s)", el.subject(), sc.noRow, el.handleHint("…")))
			case sc.hasRow:
				fix := fmt.Sprintf("handle it (%s), or declare it", el.handleHint("…"))
				for _, t := range sc.declared {
					if typeFits(el.typ, t) {
						fix = fmt.Sprintf("emit it as a %s (`emit (… :: %s)`), %s", el.show(t), el.spell(t), fix)
						break
					}
				}
				report(el.node, fmt.Sprintf("%s but %s may only emit %s: %s",
					el.subject(), sc.describe(), el.showRow(sc.declared), fix))
			default:
				report(el.node, fmt.Sprintf("`%s` emits %s here, but declares no emits: add `emits %s` to its signature, or handle it (%s)",
					sc.name, el.show(el.typ), el.spell(el.typ), el.handleHint("…")))
			}
			return
		}
	}
	if el.direct() {
		report(el.node, fmt.Sprintf("%s which nothing handles: handle it (%s)", el.subject(), el.handleHint("…")))
	}
	return emitNoFrame
}

// note records that the handler's code emits el.
func (sc *emitScope) note(el emitElem) { sc.emitted = noteElem(sc.emitted, el) }

// noteElem adds el to els. Inferred again, a node emits what it now does.
func noteElem(els []emitElem, el emitElem) []emitElem {
	for i, have := range els {
		if have.node == el.node && have.key == el.key {
			els[i] = el
			return els
		}
	}
	return append(els, el)
}

// emittedType is the type the values handled at sc are matched as, like a
// case's operand: whichever of the types emitted, or nil for none.
func (sc *emitScope) emittedType() hm.Type {
	if len(sc.emitted) == 0 {
		return nil
	}
	types := make([]hm.Type, len(sc.emitted))
	for i, el := range sc.emitted {
		types[i] = el.typ
	}
	return hm.NewUnionType(types...)
}

// emitTarget returns the type a value of the family key, emitted at sc, is
// known to go to: the type of the clause or declared row taking it.
func emitTarget(sc *emitScope, key *Type) hm.Type {
	value := hm.NonNullType{Type: key}
	for ; sc != nil; sc = sc.parent {
		switch sc.kind {
		case esHandler:
			for _, p := range sc.patterns {
				switch {
				case p.family(key) && !p.open:
					return p.typ
				case p.family(key), handlePattern{typ: p.typ, open: true}.takesAll(value):
					return nil
				}
			}
		case esFn:
			if sc.eff == nil || !sc.eff.block {
				return rowWant(sc.declared, key)
			}
			// A block argument's row is routed where the call receiving it
			// is: the code around it.
		default:
			return nil
		}
	}
	return nil
}

// rowOwner returns the body of the function whose declared row a value
// emitted at ctx as a t may leave through, or nil when it goes no further.
func rowOwner(ctx context.Context, t hm.Type) *effFrame {
	key, ok := emitKey(t)
	if !ok {
		return nil
	}
	el := emitElem{key: key, typ: t}
	for sc := emitScopeFrom(ctx); sc != nil; sc = sc.parent {
		switch sc.kind {
		case esHandler:
			if sc.takenIn(&el) {
				return nil
			}
		case esFn:
			if sc.eff != nil && sc.eff.block {
				// A block's row is routed where the call receiving it is.
				continue
			}
			if rowWant(sc.declared, key) == nil {
				return nil
			}
			return ownerFrame(effFrameFrom(ctx), sc.eff)
		default:
			return nil
		}
	}
	return nil
}

// addEmit adds el to a block's row.
func (e *Effect) addEmit(el emitElem) { e.emits = noteElem(e.emits, el) }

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
	var row []hm.Type
	for _, el := range els {
		if !slices.ContainsFunc(row, func(t hm.Type) bool { return sameType(t, el.typ) }) {
			row = append(row, el.typ)
		}
	}
	return row
}

// emitReporter returns how errors found routing at ctx are reported: queued
// with the solver's, or kept in errs without one.
func emitReporter(ctx context.Context, errs *[]error) func(Node, string) {
	s, _ := ctx.Value(effSolverKey{}).(*effectSolver)
	return func(node Node, msg string) {
		if s != nil {
			s.report(NewInferError(fmt.Errorf("%s", msg), node))
			return
		}
		*errs = append(*errs, NewInferError(fmt.Errorf("%s", msg), node))
	}
}

// routeDirect routes an `emit` of type t at node.
func routeDirect(ctx context.Context, env hm.Env, key *Type, t hm.Type, node Node) error {
	var errs []error
	noteRowEmit(ctx, node, t)
	el := emitElem{key: key, typ: t, node: node, env: env}
	p := profileOf(ctx)
	p.resetRoute(node)
	p.route(node, el, routeEmit(emitScopeFrom(ctx), el, emitReporter(ctx, &errs)))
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
		noteRowEmit(ctx, node, row...)
		for _, t := range row {
			if key, ok := emitKey(t); ok {
				el := emitElem{key: key, typ: t, via: name, node: node, env: env}
				profileOf(ctx).route(node, el, routeEmit(at, el, report))
			}
		}
		return
	}
	if eff != nil && eff.block {
		// What a block emits keeps naming where in the block it comes from,
		// which is right there to see.
		for _, el := range append([]emitElem(nil), eff.emits...) {
			profileOf(ctx).route(node, el, routeEmit(at, el, report))
		}
	}
}

// checkEscapeEmits reports a function that emits taken as a value, which may
// run after any handler around it is gone.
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
		"Cannot capture `%[1]s`: it emits `%[2]s` and could run after the handler is gone. Call `%[1]s` directly or capture a function that handles `%[2]s` itself.",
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
	return fmt.Errorf("%s emits %s, but %s emits nothing: callers through the interface would never hear of it; declare it there (`emits %s`), or %s",
		implName, emitted, ifaceName, el.spell(e.here), fix)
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
		for _, form := range c.instanceForms() {
			fd, _ := form.(*FunDecl)
			if field, ok := form.(*FieldDecl); ok {
				fd = field.funDecl()
			}
			switch {
			case fd == nil || fd.Emits != nil:
			case fd.Inferred == nil:
				unready = fmt.Errorf("%s's signature is not yet known", fd.Named)
			default:
				row := inheritedEmitRow(supers, fd.Named, fd.Inferred).types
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
// supers whose member has one.
func inheritedEmitRow(supers []*Type, name string, sig *hm.FunctionType) emitRow {
	for _, it := range supers {
		scheme, ok := it.SchemeOf(name)
		if !ok {
			continue
		}
		t, _ := scheme.Type()
		if ft := fnTypeOf(t); ft != nil && ft.Emits() != nil {
			row := emitRow{from: it.String() + "." + name}
			row.types, row.unsaid = implementedRow(ft, sig)
			return row
		}
	}
	return emitRow{}
}

// implementedRow writes the row of member, an interface's, in the variables
// of sig, the method implementing it: the `Log[a!]` of `send(x: a!)` is a
// `Log[b!]` for `send(x: b!)`. A type sig has no one way to write (the
// `Log[a!]` of `send(x: a!, y: a!)` for `send(x: b!, y: c!)`) is unsaid:
// the method must declare a row to emit it.
func implementedRow(member, sig *hm.FunctionType) (row, unsaid []hm.Type) {
	vars := hm.NewTypeVarSet()
	for _, t := range member.Emits() {
		for tv := range t.FreeTypeVar() {
			if !tv.IsRigid() && !tv.IsWeak() {
				vars.Add(tv)
			}
		}
	}
	if len(vars) == 0 {
		return member.Emits(), nil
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
		} else {
			unsaid = append(unsaid, t)
		}
	}
	return row, unsaid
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
		fail := func(msg string, t hm.Type) error {
			err := fmt.Errorf(msg, spelledIn(env, t))
			if at := typeNodeSource(n); at != nil {
				return NewInferError(err, at)
			}
			return err
		}
		key, ok := emitKey(t)
		if !ok {
			return nil, fail("emits: only values of named types can be emitted, not %s", t)
		}
		if _, nonNull := t.(hm.NonNullType); !nonNull {
			return nil, fail("emits: what is emitted is never null: write `emits %s!`", t)
		}
		if seen[key] {
			return nil, fail("emits: %s appears twice; a row holds one type per type constructor", key)
		}
		seen[key] = true
		row = append(row, t)
	}
	return row, nil
}

// typeNodeSource returns the part of n, a type as written, that knows where it
// is, or nil.
func typeNodeSource(n TypeNode) SourceLocatable {
	switch n := n.(type) {
	case NonNullTypeNode:
		return typeNodeSource(n.Elem)
	case NullableTypeNode:
		return typeNodeSource(n.Elem)
	case ListTypeNode:
		return typeNodeSource(n.Elem)
	case ObjectTypeNode:
		if len(n.Fields) > 0 {
			return typeNodeSource(n.Fields[0].Type)
		}
	case SourceLocatable:
		if n.GetSourceLocation() != nil {
			return n
		}
	}
	return nil
}
