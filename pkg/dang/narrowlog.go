package dang

import (
	"context"
	"fmt"
	"slices"

	"github.com/vito/dang/v2/pkg/hm"
)

// Invalidating narrowings.
//
// A refinement (narrowing.go) holds from its null check until its binding may
// have been assigned null. What may do so is logged in inference order, which
// within a function body is source order:
//
//   - an assignment of a possibly-null value (`x = null`, also `self.x = null`
//     for the bare field `x`), made where the read can see it: in the reading
//     body or around it, or in a block (which runs where it is passed), but
//     not in a nested function, which only takes effect when called;
//   - a call of a nested function that assigns the binding null (its effect's
//     nullTargets);
//   - a call of a function parameter, which runs its caller's code, so it may
//     write any binding declared outside the function owning the parameter;
//   - an emit that leaves its function through the row it declares, which
//     likewise runs a handle clause of its caller's.
//
// A read of a narrowed name after such a write sees the binding's unrefined
// type (readNarrowed). Writes in a branch the read can't follow from are
// skipped: the other branch of the same `if`, or a branch that returns.
//
// Source order is not run order for a closure (a block argument or nested
// function), which may run again, or later. So a closure's reads of a
// refinement made outside it are checked once it is inferred against the
// writes in its own body, which a later run would see (exitNarrowBody), and
// against the writes made outside it after which it may run: later in its
// scope for a nested function, anywhere for an escaping closure
// (checkCaptures).

// narrowWrite is a logged write that may set a binding to null.
type narrowWrite struct {
	at     int
	target effTarget
	// wild: a call of a function parameter, which may write any binding
	// declared outside owner, the parameter's function (any top-level
	// binding when owner is unknown).
	wild  bool
	owner *effFrame
	// call: a call of a nested function assigning target.
	call bool
	// emit: a wild write by emitting through owner's declared row, which
	// runs a handle clause of its caller's.
	emit bool
	// frame is the body the write or call is in.
	frame *effFrame
	node  Node
}

// narrowRead is a read of a refinement made outside the closure reading it.
type narrowRead struct {
	n    *Narrowing
	node Node
	// rerun is, for a captured read, the tick the outermost body around the
	// closure that may run again with the same binding began at (0 if none).
	rerun int
}

type narrowCapture struct {
	eff        *Effect
	reads      []narrowRead
	start, end int
	// block: a block argument, which runs during the call it is passed to
	// unless it escapes. A nested function can be called any time later in
	// scope.
	block bool
	// sealed: a type's code (its methods, field defaults or new()), which
	// runs wherever the type's values go, so like an escaping closure it may
	// run any time after it is created.
	sealed bool
	// parent is the body the closure is created in, and scope the block
	// scope it is declared in.
	parent *effFrame
	scope  *narrowScope
}

type narrowLog struct {
	clock    int
	writes   []narrowWrite
	captures []narrowCapture
	errs     []narrowError
	// checks holds the tick each null comparison was inferred at.
	checks map[Node]int
	// skips are tick ranges of writes a read can't follow from.
	skips []*tickRange
	// noRerun are tick ranges of branches after which closure bodies frames
	// don't run again.
	noRerun []rerunRange
	// returns are tick ranges of branches leaving their function.
	returns []tickRange
	// exclusive are groups of tick ranges of which one runs per run of the
	// code around them: the branches of an `if`, the arms of a `case`.
	exclusive [][]tickRange
	// watches are the handles whose operands or clauses are being
	// inferred (see handleWatch).
	watches []*handleWatch
}

// noteExclusive records that one of ranges runs per run.
func noteExclusive(ctx context.Context, ranges []tickRange) {
	if l := narrowLogFrom(ctx); l != nil && len(ranges) > 1 {
		l.exclusive = append(l.exclusive, ranges)
	}
}

// exclusiveOf reports whether ticks a and b are in different ranges of an
// exclusive group, so they can't both run in one run.
func (l *narrowLog) exclusiveOf(a, b int) bool {
	for _, group := range l.exclusive {
		ia, ib := -1, -1
		for i, r := range group {
			if a > r.from && a < r.to {
				ia = i
			}
			if b > r.from && b < r.to {
				ib = i
			}
		}
		if ia >= 0 && ib >= 0 && ia != ib {
			return true
		}
	}
	return false
}

func (l *narrowLog) inReturn(at int) bool {
	for _, r := range l.returns {
		if at > r.from && at < r.to {
			return true
		}
	}
	return false
}

// skipRange makes reads skip the writes in ticks (from, to), returning a
// function undoing it.
func skipRange(ctx context.Context, from, to int) func() {
	l := narrowLogFrom(ctx)
	if l == nil {
		return func() {}
	}
	skip := &tickRange{from: from, to: to}
	l.skips = append(l.skips, skip)
	return func() {
		for i, r := range l.skips {
			if r == skip {
				l.skips = append(l.skips[:i:i], l.skips[i+1:]...)
				return
			}
		}
	}
}

type rerunRange struct {
	from, to int
	frames   []*effFrame
}

// rerunSkips reports whether a write at tick at is in a branch after which
// body fr doesn't run again.
func (l *narrowLog) rerunSkips(at int, fr *effFrame) bool {
	for _, r := range l.noRerun {
		if at > r.from && at < r.to {
			for _, f := range r.frames {
				if f == fr {
					return true
				}
			}
		}
	}
	return false
}

type tickRange struct{ from, to int }

type narrowError struct {
	node Node
	msg  string
}

// narrowScope is a block scope, which ends at tick end (0 until then).
type narrowScope struct{ end int }

type narrowScopeKey struct{}

func narrowLogFrom(ctx context.Context) *narrowLog {
	if s, ok := ctx.Value(effSolverKey{}).(*effectSolver); ok {
		return &s.narrow
	}
	return nil
}

func (l *narrowLog) tick() int {
	l.clock++
	return l.clock
}

// noteCheck records that a null comparison was inferred now.
func noteCheck(ctx context.Context, check Node) {
	if l := narrowLogFrom(ctx); l != nil {
		if l.checks == nil {
			l.checks = map[Node]int{}
		}
		l.checks[check] = l.tick()
	}
}

// enterBranch starts a branch, returning the tick it starts at.
func enterBranch(ctx context.Context) int {
	if l := narrowLogFrom(ctx); l != nil {
		return l.tick()
	}
	return 0
}

// skipWrites makes reads skip the writes in ticks (from, now), returning a
// function undoing it, for the branch of an `if` the other can't see.
func skipWrites(ctx context.Context, from int) func() {
	l := narrowLogFrom(ctx)
	if l == nil {
		return func() {}
	}
	l.skips = append(l.skips, &tickRange{from: from, to: l.tick()})
	skip := l.skips[len(l.skips)-1]
	return func() {
		for i, r := range l.skips {
			if r == skip {
				l.skips = append(l.skips[:i:i], l.skips[i+1:]...)
				return
			}
		}
	}
}

// skipBranch makes reads after a branch (started at tick start) skip its
// writes when it never falls through: for good when it returns, and until
// the end of the block it breaks or continues out of. Inside a `rescue`
// operand nothing is skipped: a raise before the exit may be rescued, and
// any call may raise.
func skipBranch(ctx context.Context, branch Node, start int) {
	l := narrowLogFrom(ctx)
	if l == nil || inRescue(ctx) {
		return
	}
	// Likewise in a block passed to a Dang-defined function, which may
	// rescue a raise from it and carry on.
	for fr := bodyFrame(ctx); fr != nil && fr.block; fr = fr.parent {
		if fr.toDang {
			return
		}
	}
	loopExits, continues := loopExitsIn(branch)
	switch {
	case returnsAlways(branch) && !loopExits:
		skipWrites(ctx, start)
		l.returns = append(l.returns, tickRange{from: start, to: l.clock + 1})
		// The function is left: the blocks within it don't run again.
		var frames []*effFrame
		for fr := bodyFrame(ctx); fr != nil && (fr.block || fr.field); fr = fr.parent {
			frames = append(frames, fr)
		}
		l.noRerun = append(l.noRerun, rerunRange{from: start, to: l.tick(), frames: frames})
	case leavesIteration(branch):
		fr := bodyFrame(ctx)
		if fr == nil || !fr.block {
			return
		}
		fr.unskips = append(fr.unskips, skipWrites(ctx, start))
		if !continues {
			// Breaking (or returning) leaves the block for good.
			l.noRerun = append(l.noRerun, rerunRange{from: start, to: l.tick(), frames: []*effFrame{fr}})
		}
	}
}

// loopExitsIn reports whether node breaks or continues out of the block it
// is in (not counting blocks and functions within it), and whether it
// continues.
func loopExitsIn(node Node) (exits, continues bool) {
	node.Walk(func(n Node) bool {
		switch n.(type) {
		case *Break:
			exits = true
		case *Continue:
			exits, continues = true, true
		case *BlockArg, *FunDecl:
			return n == node
		}
		return true
	})
	return
}

type rescueKey struct{}

// withinRescue marks ctx as inferring a `rescue` operand, up to the
// function boundary (outsideRescue).
func withinRescue(ctx context.Context) context.Context {
	return context.WithValue(ctx, rescueKey{}, true)
}

func outsideRescue(ctx context.Context) context.Context {
	if inRescue(ctx) {
		return context.WithValue(ctx, rescueKey{}, false)
	}
	return ctx
}

func inRescue(ctx context.Context) bool {
	in, _ := ctx.Value(rescueKey{}).(bool)
	return in
}

// endBlockSkips undoes the skips a block body made for its breaks and
// continues, whose writes reach past the block.
func endBlockSkips(fr *effFrame) {
	if fr == nil {
		return
	}
	for _, undo := range fr.unskips {
		undo()
	}
	fr.unskips = nil
}

func (l *narrowLog) excluded(at int) bool {
	for _, r := range l.skips {
		if at > r.from && at < r.to {
			return true
		}
	}
	return false
}

// withNarrowScope enters a block scope; call the returned function when it
// ends.
func withNarrowScope(ctx context.Context) (context.Context, func()) {
	l := narrowLogFrom(ctx)
	if l == nil {
		return ctx, func() {}
	}
	scope := &narrowScope{}
	return context.WithValue(ctx, narrowScopeKey{}, scope), func() { scope.end = l.tick() }
}

// noteCall logs the writes made by calling (or passing) a function with
// effect callee. A block's own writes are logged where it is written, which
// is where it runs.
func (l *narrowLog) noteCall(ctx context.Context, callee *Effect, node Node) {
	frame := effFrameFrom(ctx)
	switch callee.kind {
	case effParam:
		l.writes = append(l.writes, narrowWrite{at: l.tick(), wild: true, owner: ownerFrame(frame, callee.owner), frame: frame, node: node})
	case effClosure:
		if !callee.block {
			for t := range callee.nullTargets {
				l.writes = append(l.writes, narrowWrite{at: l.tick(), target: t, call: true, frame: frame, node: node})
			}
			// Its reads of outer refinements happen here too.
			for _, r := range callee.narrowReads {
				for fr := frame; fr != nil; fr = fr.parent {
					if fr.field {
						continue
					}
					if fr.logStart < r.n.pos {
						break
					}
					fr.reads = append(fr.reads, r)
				}
			}
		}
		for p := range callee.params {
			l.writes = append(l.writes, narrowWrite{at: l.tick(), wild: true, owner: ownerFrame(frame, p.owner), frame: frame, node: node})
		}
	}
}

// noteRowEmit logs the writes a caller's handle clause may make when values
// of types are emitted at node: one that may not be handled in the function
// being inferred leaves through the row that function declares, if it lists it.
func noteRowEmit(ctx context.Context, node Node, types ...hm.Type) {
	l := narrowLogFrom(ctx)
	if l == nil {
		return
	}
	for _, t := range types {
		if owner := rowOwner(ctx, t); owner != nil {
			l.writes = append(l.writes, narrowWrite{at: l.tick(), wild: true, emit: true, owner: owner, frame: effFrameFrom(ctx), node: node})
			return
		}
	}
}

// Handle clauses.
//
// A handle's clauses are inferred after its operand, since what they match is
// what the operand emits, but they run in the middle of it, at each
// emit they take: a clause writing a binding null nulls it there. So the
// reads of refinements in the operand are watched (handleWatch), as are the
// ticks of the emits (and emitting calls) routed to the handle, and once the
// clauses are inferred, a read following an emit after its check is checked
// against the clauses' writes. In a block within the operand, which may run
// again, any emit after the check counts. Likewise a clause runs once per
// emit, so its reads of refinements made outside it are checked against all
// of its writes, as a block's are. And a clause that emits runs the clause of
// a handle further out in the middle of this one's operand, so that handle is
// told of the emits here that run it (relayEmits).

// handleWatch watches the inference of a handle's operand or clauses.
type handleWatch struct {
	log   *narrowLog
	frame *effFrame
	// emits are the emits routed to the handle.
	emits []watchedEmit
	reads []watchedRead
}

// watchedEmit is an emit of a value as a typ, at a tick.
type watchedEmit struct {
	typ hm.Type
	at  int
}

// clauseRange holds the ticks the clause matching typ was inferred in.
type clauseRange struct {
	typ hm.Type
	tickRange
}

// clausesRun returns those of clauses, tried in order, that a value emitted
// as a t may run.
func clausesRun(clauses []clauseRange, t hm.Type) []clauseRange {
	var run []clauseRange
	var past []handlePattern
	for _, c := range clauses {
		if mayTake(c.typ, t) {
			run = append(run, c)
		}
		if past = append(past, handlePattern{typ: c.typ}); takenBy(t, past) {
			break
		}
	}
	return run
}

type watchedRead struct {
	n      *Narrowing
	node   Node
	at     int
	reader *effFrame
}

// watchHandle starts watching reads at ctx, returning the watch (nil
// without a log) and a function ending it.
func watchHandle(ctx context.Context) (*handleWatch, func()) {
	l := narrowLogFrom(ctx)
	if l == nil {
		return nil, func() {}
	}
	w := &handleWatch{log: l, frame: effFrameFrom(ctx)}
	l.watches = append(l.watches, w)
	return w, func() {
		for i, o := range l.watches {
			if o == w {
				l.watches = append(l.watches[:i:i], l.watches[i+1:]...)
				return
			}
		}
	}
}

// noteEmit records an emit of a t reaching the watched handle, now.
func (w *handleWatch) noteEmit(t hm.Type) {
	if w != nil {
		w.emits = append(w.emits, watchedEmit{typ: t, at: w.log.tick()})
	}
}

// relayEmits records what a handle's clauses emit with the watches of the
// handles further out that take it, at each emit in operand that runs the
// clause emitting it.
func relayEmits(operand *handleWatch, clauses []clauseRange) {
	if operand == nil {
		return
	}
	for _, w := range operand.log.watches {
		var relayed []watchedEmit
		for _, e := range operand.emits {
			for _, c := range clausesRun(clauses, e.typ) {
				for _, out := range w.emits {
					if out.at > c.from && out.at < c.to {
						relayed = append(relayed, watchedEmit{typ: out.typ, at: e.at})
					}
				}
			}
		}
		w.emits = append(w.emits, relayed...)
	}
}

// noteWatchedRead records a read of refinement n with the watches.
func (l *narrowLog) noteWatchedRead(n *Narrowing, node Node, reader *effFrame) {
	if len(l.watches) == 0 {
		return
	}
	at := l.tick()
	for _, w := range l.watches {
		w.reads = append(w.reads, watchedRead{n: n, node: node, at: at, reader: reader})
	}
}

// forgetWatchedReads stops watching the reads at nodes, whose values are
// used where null is fine too.
func forgetWatchedReads(ctx context.Context, nodes ...Node) {
	l := narrowLogFrom(ctx)
	if l == nil {
		return
	}
	for _, w := range l.watches {
		kept := w.reads[:0]
		for _, r := range w.reads {
			if !slices.Contains(nodes, r.node) {
				kept = append(kept, r)
			}
		}
		w.reads = kept
	}
}

// checkClauseWrites checks the reads operand watched against the writes the
// handle's clauses made, which also happen at each of the emits in operand
// that run them; and the reads the clauses made, clauses watched, against
// the same writes, which a later emit's run of a clause may follow. The
// clauses were inferred from tick from on, each in its range.
func checkClauseWrites(operand, clauses *handleWatch, from int, ranges []clauseRange) {
	if operand == nil {
		return
	}
	l := operand.log
	var writes []narrowWrite
	for _, e := range operand.emits {
		for _, c := range clausesRun(ranges, e.typ) {
			for _, w := range l.writes {
				if w.at > c.from && w.at < c.to {
					w.at = e.at
					writes = append(writes, w)
				}
			}
		}
	}
	for _, r := range operand.reads {
		inBlock := r.reader != operand.frame
		for _, w := range writes {
			if w.at <= r.n.pos || !inBlock && (w.at >= r.at || l.exclusiveOf(w.at, r.at)) || !w.hits(r.n, r.reader) {
				continue
			}
			l.errs = append(l.errs, narrowError{node: r.node, msg: fmt.Sprintf(
				"`%s` is checked for null before something is emitted to a handle whose clause may set it to null (%s), and the clause runs where it's emitted; check it again after, or bind the checked value to a local with let and use that instead",
				r.n.Symbol, writeDesc(w))})
			break
		}
	}
	if clauses != nil {
		for _, r := range clauses.reads {
			if r.n.pos > from {
				continue
			}
			for _, w := range writes {
				if w.hits(r.n, r.reader) {
					l.errs = append(l.errs, narrowError{node: r.node, msg: fmt.Sprintf(
						"`%s` is checked for null outside this handle clause, but the clause may set it to null (%s), so it may be null here when the clause runs again; check it inside the clause",
						r.n.Symbol, writeDesc(w))})
					break
				}
			}
		}
	}
	// For the reads (in closures) checked against writes later on.
	l.writes = append(l.writes, writes...)
}

// ownerFrame finds the body of the function with effect owner on the stack.
func ownerFrame(fr *effFrame, owner *Effect) *effFrame {
	for ; fr != nil; fr = fr.parent {
		if fr.eff == owner && owner != nil {
			return fr
		}
	}
	return nil
}

// hits reports whether w may null n's binding, as seen from a read in body
// reader.
func (w narrowWrite) hits(n *Narrowing, reader *effFrame) bool {
	switch {
	case w.emit && n.fixed:
		return false
	case w.wild && w.owner != nil:
		if n.target.frame == nil || w.owner.inside(n.target.frame) {
			return false
		}
	case w.wild:
		if !n.topLevel {
			return false
		}
	default:
		if n.target.frame == nil || w.target != n.target {
			return false
		}
	}
	return inline(w.frame, reader)
}

// inline reports whether a write in body w runs where a read in body r can
// see it: in r or a body around it, or in blocks within those, which run
// where they are passed. A write in a nested function only runs when it is
// called, which is logged as a call.
func inline(w, r *effFrame) bool {
	for f := w; f != nil; f = f.parent {
		for a := r; a != nil; a = a.parent {
			if a == f {
				return true
			}
		}
		if !f.block && !f.field {
			return false
		}
	}
	return true
}
