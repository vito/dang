package dang

import (
	"context"
	"fmt"
	"slices"

	"github.com/vito/dang/v2/pkg/hm"
)

// Source order within an entry of an interactive session.
//
// An entry is inferred like a module, in phases and in dependency order, but
// evaluated one form at a time, in source order, against the frame earlier
// entries left. What a name is bound to therefore depends on where it is read
// from:
//
//   - A top-level initializer or statement runs where it is written, so it
//     reads the declaration last made above it, else what the name was before
//     the entry: `let w = n; let n = "x"` and `let n = n + 1` both read the
//     earlier n. It is inferred in a view of the frame holding those bindings
//     (sessionEntry.at), whenever inference gets to it.
//   - The body of a function or type runs when it is used, normally once the
//     entry is in, so it is inferred against the entry's last declarations.
//
// A form running in the middle of the entry can also run a body then, while
// what the body reads is still an earlier binding, or keep a closure (or a
// function being redefined) until after what it reads is redefined. Inferring
// can't tell, since nothing follows function values. So the entry's reads are
// recorded, and once it is inferred checkOrder rejects those whose binding
// may then be of a type they weren't checked against.

// sessionBinding is what a frame binds a name to: nothing when scheme is nil,
// and pending while the name's declaration has no type yet.
type sessionBinding struct {
	scheme  *hm.Scheme
	origin  BindingOrigin
	pending bool
}

func (frame *Type) sessionBinding(name string) sessionBinding {
	return sessionBinding{frame.vars[name], frame.valueOrigins[name], frame.pending[name]}
}

func (frame *Type) setSessionBinding(name string, b sessionBinding) {
	if b.scheme == nil {
		if frame.vars[name] != nil {
			frame.Remove(name)
		}
	} else if frame.vars[name] != b.scheme {
		frame.Add(name, b.scheme)
		frame.SetValueOrigin(name, b.origin)
	}
	if b.pending {
		setIn(&frame.pending, name, true)
	} else {
		delete(frame.pending, name)
	}
}

// sessionForm is one top-level form of an entry, at position pos.
type sessionForm struct {
	entry *sessionEntry
	pos   int
	node  Node
	// name is the name the form declares, if any, and binding what that is
	// bound to once the form's type or signature is known.
	name    string
	binding sessionBinding
	// reads are the top-level names the form's code refers to, and writes
	// those it assigns.
	reads  []sessionRead
	writes []string
}

// sessionRead is a reference to a top-level name (at node, under effect frame
// frame): to its value, read as a typ, or, when typ is nil, to the type it
// names, whose constructor and methods may run too.
type sessionRead struct {
	name  string
	node  Node
	frame *effFrame
	typ   hm.Type
	// later marks a name bound nowhere yet, but declared below the form
	// reading it, from code that may run after it is.
	later bool
}

type sessionFormKey struct{}

func sessionFormFrom(ctx context.Context) *sessionForm {
	f, _ := ctx.Value(sessionFormKey{}).(*sessionForm)
	if f == nil || topLevelFrameFrom(ctx) != TypeScope(f.entry.frame) {
		// Nothing, or a module imported from inside the form.
		return nil
	}
	return f
}

// sessionEntryOf returns the entry being inferred whose top-level frame is
// env's, or nil.
func sessionEntryOf(env hm.Env) *sessionEntry {
	if frame, ok := envFrame(env).(*Type); ok && frame.session != nil {
		return frame.session.entry
	}
	return nil
}

// latest returns the last form above pos declaring name, or nil.
func (e *sessionEntry) latest(name string, pos int) *sessionForm {
	var found *sessionForm
	for _, f := range e.decls[name] {
		if f.pos < pos {
			found = f
		}
	}
	return found
}

// last returns the entry's last form declaring name, or nil.
func (e *sessionEntry) last(name string) *sessionForm {
	return e.latest(name, len(e.forms))
}

// visible returns what name is bound to in the session's frame when the form
// at pos runs.
func (e *sessionEntry) visible(name string, pos int) sessionBinding {
	f := e.latest(name, pos)
	switch {
	case f == nil:
		return e.before[name]
	case f.binding.scheme == nil:
		_, field := f.node.(*FieldDecl)
		return sessionBinding{pending: field}
	}
	return f.binding
}

// at runs infer, which infers form (an initializer or a statement), with each
// name bound to what it is when the form runs. ctx is infer's, for recording
// what the form reads. infer reports whether the form got a type: its
// declaration is left as it was if not.
func (e *sessionEntry) at(ctx context.Context, form Node, infer func(context.Context) bool) {
	f := e.formOf(form)
	if f == nil {
		infer(ctx)
		return
	}
	// An earlier attempt's.
	f.reads, f.writes = nil, nil
	after := map[string]sessionBinding{}
	for _, name := range e.names {
		if e.latest(name, f.pos) != e.last(name) {
			after[name] = e.frame.sessionBinding(name)
			e.frame.setSessionBinding(name, e.visible(name, f.pos))
		}
	}
	ok := infer(context.WithValue(ctx, sessionFormKey{}, f))
	if ok && f.name != "" {
		f.binding = e.frame.sessionBinding(f.name)
		if e.last(f.name) == f {
			after[f.name] = f.binding
		}
	}
	for _, name := range e.names {
		if b, ok := after[name]; ok {
			e.frame.setSessionBinding(name, b)
		}
	}
}

// declare runs infer, which hoists or infers form, a declaration whose code
// sees the entry's last declarations. A form of the same name below it keeps
// the name. Like at's, infer reports whether the form got a type, and e may be
// nil, outside a session's top level.
func (e *sessionEntry) declare(ctx context.Context, form Node, infer func(context.Context) bool) {
	f := e.formOf(form)
	if f == nil || f.name == "" {
		infer(ctx)
		return
	}
	prev := e.frame.sessionBinding(f.name)
	if infer(context.WithValue(ctx, sessionFormKey{}, f)) {
		f.binding = e.frame.sessionBinding(f.name)
	}
	if e.last(f.name) != f {
		e.frame.setSessionBinding(f.name, prev)
	}
}

func (e *sessionEntry) formOf(form Node) *sessionForm {
	if e == nil {
		return nil
	}
	return e.forms[form]
}

// reserve makes the variables among forms that have no type yet pending, so
// that no body is checked against what they redefine.
func (e *sessionEntry) reserve(forms []scopedForm) {
	if e == nil {
		return
	}
	for _, form := range forms {
		if _, ok := form.node.(*FragmentDecl); ok {
			// Its name is only a type.
			continue
		}
		if f := e.formOf(form.node); f != nil && f.binding.scheme == nil && e.last(f.name) == f {
			setIn(&e.frame.pending, f.name, true)
		}
	}
}

// declarers returns the function telling newFilteredSlotDepGraph which of nodes
// each of them reads a name from, or nil outside a session's top level.
func (e *sessionEntry) declarers(nodes []Node) func(i int, ref string) (int, bool) {
	if e == nil {
		return nil
	}
	index := make(map[Node]int, len(nodes))
	for i, node := range nodes {
		index[node] = i
	}
	return func(i int, ref string) (int, bool) {
		dep, ok := index[e.dependency(nodes[i], ref)]
		return dep, ok
	}
}

// dropNarrowings takes back from env, a clone of the entry's frame narrowed by
// the guards above the statement form, what they found of the names declared
// again since.
func (e *sessionEntry) dropNarrowings(env hm.Env, form Node) {
	f := e.formOf(form)
	if f == nil {
		return
	}
	for pos := f.pos - 1; pos >= 0; pos-- {
		if classifyForm(e.order[pos].node) == phaseNonDeclaration {
			// It dropped those above it.
			break
		}
		name := e.order[pos].name
		for frame, ok := envFrame(env).(*Type); ok && frame != e.frame; frame, ok = frame.Parent.(*Type) {
			if frame.narrowed[name] {
				frame.Remove(name)
				delete(frame.narrowed, name)
				delete(frame.narrowings, name)
			}
		}
	}
}

// dependency returns the form whose declaration of name inferring form needs
// first, or nil: the one form reads, which for a body, or a name bound nowhere
// else, is the last.
func (e *sessionEntry) dependency(form Node, name string) Node {
	f := e.formOf(form)
	if f == nil {
		return nil
	}
	dep := e.last(name)
	if classifyForm(form) == phaseVariable && (e.latest(name, f.pos) != nil || e.boundBefore(name) != nil) {
		dep = e.latest(name, f.pos)
	}
	if dep == nil {
		return nil
	}
	return dep.node
}

// boundBefore returns the type name had before the entry, whether an earlier
// entry, an import or a builtin bound it, or nil.
func (e *sessionEntry) boundBefore(name string) hm.Type {
	if len(e.decls[name]) == 0 {
		return e.typeOf(name)
	}
	now := e.frame.sessionBinding(name)
	e.frame.setSessionBinding(name, e.before[name])
	defer e.frame.setSessionBinding(name, now)
	return e.typeOf(name)
}

func (e *sessionEntry) typeOf(name string) hm.Type {
	scheme, status := lookupScheme(e.env, name)
	if status != schemeFound {
		return nil
	}
	t, _ := scheme.Type()
	return t
}

// typeAt returns the type of what name is bound to when the form at pos runs,
// or nil if it is bound to nothing.
func (e *sessionEntry) typeAt(name string, pos int) hm.Type {
	if f := e.latest(name, pos); f != nil {
		return f.declaredType()
	}
	return e.boundBefore(name)
}

func (f *sessionForm) declaredType() hm.Type {
	if f.binding.scheme == nil {
		return nil
	}
	t, _ := f.binding.scheme.Type()
	return t
}

// checkDuplicates reports a declaration that evaluation skips, its name being
// one the entry itself declared first (see FieldDecl.Eval), if the type it
// gives the name isn't that of the value the name keeps.
func (e *sessionEntry) checkDuplicates() error {
	for _, name := range e.names {
		kept := e.decls[name][0]
		for _, f := range e.decls[name][1:] {
			field, ok := f.node.(*FieldDecl)
			if !ok || field.rebind {
				kept = f
				continue
			}
			// The entry may have used the two as values of different types
			// since (`let xs = []`).
			if have, want := hm.ResolveWeak(kept.declaredType()), hm.ResolveWeak(f.declaredType()); !hm.EqIgnoringIDs(have, want) {
				return NewInferError(fmt.Errorf("%q already defined as %s, trying to redefine as %s", name, have, want), field)
			}
		}
	}
	return nil
}

// noteSessionRead records that the code being inferred reads the name s,
// resolved in env, as a t, if that is a top-level name of the session.
func noteSessionRead(ctx context.Context, env hm.Env, s *Symbol, t hm.Type) {
	f := sessionFormFrom(ctx)
	if f == nil {
		return
	}
	e := f.entry
	if frame := resolveBinding(env, s.Name); frame == nil || frame != resolveBinding(e.env, s.Name) {
		return
	}
	f.reads = append(f.reads, sessionRead{name: s.Name, node: s, frame: effFrameFrom(ctx), typ: t})
	if len(e.decls[s.Name]) > 0 && !sameBinding(e.frame.sessionBinding(s.Name), e.last(s.Name)) {
		// A later declaration's proof isn't this binding's.
		if solver, ok := ctx.Value(effSolverKey{}).(*effectSolver); ok {
			solver.numberIndependent[effTarget{e.frame, s.Name}] = numericProof{}
		}
	}
}

func sameBinding(b sessionBinding, f *sessionForm) bool {
	return b.scheme == f.binding.scheme
}

// noteSessionWrite records that the statement being inferred assigns the
// top-level name.
func noteSessionWrite(ctx context.Context, name string) {
	if f := sessionFormFrom(ctx); f != nil {
		f.writes = append(f.writes, name)
	}
}

// noteSessionType records that the code being inferred refers to the type t as
// name, if that is a top-level name of the session.
func noteSessionType(ctx context.Context, name string, t TypeScope) {
	f := sessionFormFrom(ctx)
	if f == nil {
		return
	}
	if top, ok := f.entry.frame.NamedType(name); ok && top == t {
		f.reads = append(f.reads, sessionRead{name: name, frame: effFrameFrom(ctx)})
	}
}

// declaredLater reports whether name, bound nowhere in env yet, is declared
// below the form being inferred.
func declaredLater(ctx context.Context, env hm.Env, name string) bool {
	f := sessionFormFrom(ctx)
	if f == nil || !envEncloses(env, f.entry.frame) {
		return false
	}
	decl := f.entry.last(name)
	return decl != nil && decl.pos > f.pos
}

// readLater returns the type of the name s, bound nowhere in env yet, for code
// that may run after the initializer or statement it is written in, such as a
// block it stores: that of its declaration below, or nil if the entry has
// none. checkClosures reports the read if the code can only run at once.
func readLater(ctx context.Context, env hm.Env, s *Symbol) (hm.Type, error) {
	if !declaredLater(ctx, env, s.Name) {
		return nil, nil
	}
	f, frame := sessionFormFrom(ctx), effFrameFrom(ctx)
	if frame == nil {
		return nil, &nameNotFoundError{Name: s.Name, Later: true}
	}
	t := f.entry.last(s.Name).declaredType()
	if t == nil {
		return nil, &nameNotFoundError{Name: s.Name, Pending: true}
	}
	f.reads = append(f.reads, sessionRead{name: s.Name, node: s, frame: frame, typ: t, later: true})
	noteTopReadOf(ctx, f.entry.frame, s.Name, s)
	return t, nil
}

// checkOrder rejects the reads of an inferred entry that may find a binding of
// a type they weren't checked against, because of when their code runs.
func (e *sessionEntry) checkOrder(s *effectSolver) []error {
	if err := e.checkDuplicates(); err != nil {
		return []error{err}
	}
	errs := &effErrors{}
	for _, f := range e.order {
		switch classifyForm(f.node) {
		case phaseVariable, phaseNonDeclaration:
			e.checkClosures(s, f, errs)
			w := sessionWalk{entry: e, runner: f, now: f.pos, errs: errs, seen: map[sessionVisit]bool{}}
			w.visitAll(f.reads, f.pos)
		case phaseType:
			// Its computed statics run as it is declared, seeing its name.
			if runsStatics(f.node) {
				w := sessionWalk{entry: e, runner: f, now: f.pos + 1, errs: errs, seen: map[sessionVisit]bool{}}
				statics := slices.DeleteFunc(slices.Clone(f.reads), func(r sessionRead) bool { return !r.inStatics() })
				w.visitBody(f, statics)
			}
		}
	}
	return errs.errs
}

// checkClosures checks what the closures written in f, an initializer or a
// statement, read: one that may be kept can run once a name is redefined.
func (e *sessionEntry) checkClosures(s *effectSolver, f *sessionForm, errs *effErrors) {
	for _, r := range f.reads {
		if r.typ == nil || r.frame == nil {
			continue
		}
		if !r.mayRunLater(s) {
			if r.later {
				errs.add(r.node, (&nameNotFoundError{Name: r.name, Later: true}).Error())
			}
			continue
		}
		for _, later := range e.decls[r.name] {
			// f's own declaration, too, takes over the name it reads.
			if later.pos < f.pos {
				continue
			}
			if t := later.declaredType(); !fitsBinding(t, r.typ) {
				errs.add(r.node, fmt.Sprintf(
					"`%s` is %s here, but this code may be kept and run after `%s` is redefined as %s; bind it to another name with let and read that instead",
					r.name, r.typ, r.name, t))
			}
		}
	}
}

// mayRunLater reports whether r's code may run after the form it is written
// in: all but the form's own code, and blocks (and `{{ }}` fields) in it that
// don't escape.
func (r sessionRead) mayRunLater(s *effectSolver) bool {
	for fr := r.frame; fr != nil; fr = fr.parent {
		if fr.field {
			continue
		}
		if !fr.block || fr.sealed != nil || fr.eff.escaped || s.escapes(fr.eff) {
			return true
		}
	}
	return false
}

// inStatics reports whether r is written in a type's `self { }` block.
func (r sessionRead) inStatics() bool {
	for fr := r.frame; fr != nil; fr = fr.parent {
		if t, ok := fr.scope.(*Type); ok && fr.typeBody && t.IsMeta() {
			return true
		}
	}
	return false
}

// runsStatics reports whether declaring the type form runs code of its own.
func runsStatics(form Node) bool {
	var body *Block
	switch d := form.(type) {
	case *ObjectDecl:
		body = d.Value
	case *ScalarDecl:
		body = d.Value
	}
	return slices.ContainsFunc(staticForms(body), func(n Node) bool { return classifyForm(n) != phaseFunction })
}

// sessionWalk follows the code that runner, running when the forms above now
// have, may run: that of the functions and types it can reach by name.
type sessionWalk struct {
	entry  *sessionEntry
	runner *sessionForm
	now    int
	errs   *effErrors
	seen   map[sessionVisit]bool
}

// sessionVisit is a name read when the forms above pos have run.
type sessionVisit struct {
	name string
	pos  int
}

func (w *sessionWalk) visitAll(reads []sessionRead, pos int) {
	for _, r := range reads {
		w.visit(r.name, pos)
	}
}

func (w *sessionWalk) visit(name string, pos int) {
	e := w.entry
	key := sessionVisit{name, pos}
	if w.seen[key] {
		return
	}
	w.seen[key] = true
	// What was assigned to it may be code too.
	for _, f := range e.order[:w.now] {
		if slices.Contains(f.writes, name) {
			w.visitAll(f.reads, f.pos)
			w.visitAll(f.reads, w.now)
		}
	}
	f := e.latest(name, pos)
	switch {
	case f == nil:
		w.visitEarlier(name)
	case classifyForm(f.node) == phaseFunction || classifyForm(f.node) == phaseType:
		w.visitBody(f, f.reads)
	default:
		// The functions its initializer read are those of its place, and
		// what a closure written there reads, those of now.
		w.visitAll(f.reads, f.pos)
		w.visitAll(f.reads, w.now)
	}
}

// visitBody checks reads, of a function or type declared in this entry, which
// were checked against the entry's last declarations.
func (w *sessionWalk) visitBody(f *sessionForm, reads []sessionRead) {
	e := w.entry
	for _, r := range reads {
		last := e.last(r.name)
		if r.typ != nil && last != nil && e.latest(r.name, w.now) != last {
			// Bound to nothing yet, the read fails as it runs.
			have, want := e.typeAt(r.name, w.now), last.declaredType()
			if have != nil && !fitsBinding(have, want) {
				may := fmt.Sprintf("may run the code of `%s`, which reads", f.name)
				if f == w.runner {
					may = "reads"
				}
				w.errs.add(w.runner.node, fmt.Sprintf(
					"%s %s `%s` as %s, but `%s` is still %s until it is redefined (line %d); move that declaration above this one",
					w.runner.describe(), may, r.name, want, r.name, have, lineOf(last.node)))
			}
		}
		w.visit(r.name, w.now)
	}
}

// visitEarlier checks what the code of name, from an earlier entry, reads. A
// redefinition is checked against such code (see sessionEntry.finish) unless
// this entry redefines the code too, but until it does, the old code is used.
func (w *sessionWalk) visitEarlier(name string) {
	e := w.entry
	replaced := e.last(name)
	for _, read := range e.state.usesOf(name) {
		if replaced != nil {
			for _, decl := range e.decls[read] {
				if decl.pos < w.now && decl != e.latest(read, w.now) || decl.pos >= w.now && !w.runner.keepsCode() {
					continue
				}
				have, want := decl.declaredType(), e.boundBefore(read)
				if want != nil && !fitsBinding(have, want) {
					w.errs.add(w.runner.node, fmt.Sprintf(
						"%s uses `%s` from before this entry, which reads `%s` as %s, but `%s` is redefined as %s (line %d); move the new `%s` above this one",
						w.runner.describe(), name, read, want, read, have, lineOf(decl.node), name))
				}
			}
		}
		w.visit(read, w.now)
	}
}

// keepsCode reports whether f, an initializer or a statement, may keep a
// function, or a value with methods, that it reads.
func (f *sessionForm) keepsCode() bool {
	switch n := f.node.(type) {
	case *FieldDecl:
		return holdsCode(f.declaredType())
	case *ObjectDecl, *ScalarDecl:
		return true
	default:
		keeps := false
		n.Walk(func(n Node) bool {
			if r, ok := n.(*Reassignment); ok && holdsCode(r.Value.GetInferredType()) {
				keeps = true
			}
			return !keeps
		})
		return keeps
	}
}

// holdsCode reports whether a value of type t may be or hold a function or an
// object declared in Dang: anything but plain data.
func holdsCode(t hm.Type) bool {
	if t == nil {
		return true
	}
	t = unwrapNonNull(hm.ResolveWeak(t))
	if _, ok := t.(DecodedType); ok {
		return false
	}
	if elem, ok := listElem(t); ok {
		return holdsCode(elem)
	}
	if val, ok := mapValue(t); ok {
		return holdsCode(val)
	}
	mod, ok := t.(*Type)
	if !ok {
		return true
	}
	if isRecordModule(mod) {
		for _, scheme := range mod.Bindings(PrivateVisibility) {
			if t, _ := scheme.Type(); holdsCode(t) {
				return true
			}
		}
		return false
	}
	// An interface or union a schema or the prelude declares may still be
	// that of a value declared in Dang.
	return mod.Kind != EnumKind && (mod.declaredInSource || mod.Kind == InterfaceKind || mod.Kind == UnionKind)
}

// describe names f as the subject of a message.
func (f *sessionForm) describe() string {
	switch f.node.(type) {
	case *FieldDecl:
		return fmt.Sprintf("`%s`'s initializer", f.name)
	case *ObjectDecl, *ScalarDecl:
		return fmt.Sprintf("the `self { }` block of `%s`", f.name)
	}
	return "this statement"
}

// fitsBinding reports whether code checked against a binding of type want
// still holds with one of type have.
func fitsBinding(have, want hm.Type) bool {
	if have == nil || want == nil {
		return false
	}
	_, err := hm.Assignable(hm.ResolveWeak(have), hm.ResolveWeak(want))
	return err == nil
}

func lineOf(n Node) int {
	if loc := n.GetSourceLocation(); loc != nil {
		return loc.Line
	}
	return 0
}
