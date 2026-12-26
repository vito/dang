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

// Closure purity.
//
// With top-level bindings immutable (purity.go), named functions and methods
// cannot write anything their caller can observe: their own `self` writes are
// forks. The only functions that can write shared state are closures — blocks
// and nested functions — writing locals, args or `self` of the scope they were
// created in. Such an impure closure may only be called or passed as an
// argument; storing, returning or collecting it is a compile error. So every
// function value that is stored anywhere is pure, and nothing needs to track
// function values through storage.
//
// A closure's effect is computed lexically, in source order, while its body
// is inferred: the bindings it writes that it does not declare (including
// through the closures and blocks it calls), and the function-typed parameters
// of enclosing functions it calls. Nested functions are not hoisted, so every
// closure is fully inferred before anything can reference it: no fixed point.
//
// Function-typed parameters are effect variables. A parameter that escapes
// (`self.cb = f`) must be pure; that requirement is checked against the
// argument at every call site once inference is complete, because hoisting
// infers callers before callees. Forwarding (`outer { x => f(x) }` into an
// escaping parameter) propagates the requirement to `f`: a monotone boolean
// propagation over parameters, not an effect fixed point.

type effKind int

const (
	// effClosure is the effect of a function body: a block, nested function,
	// named function, method, or constructor. Named functions' effects are
	// always empty of targets; they are tracked uniformly anyway.
	effClosure effKind = iota
	// effParam is the effect variable of a function-typed parameter.
	effParam
)

// Effect is the dang implementation of hm.Effect.
type Effect struct {
	kind effKind
	name string

	// effClosure: bindings written outside the closure (target -> name of
	// the closure writing it directly), and outer parameters it may call.
	targets map[effTarget]string
	params  map[*Effect]bool
	// nonLocal is a `return`/`break` in a block that leaves the block.
	nonLocal Node
	// createdIn is the frame the closure was created in.
	createdIn *effFrame
	// escaped reports whether the closure is stored, returned, or collected
	// (narrowlog.go).
	escaped bool
	// block marks a block argument's effect; nullTargets are the targets it
	// may assign null (narrowlog.go).
	block       bool
	nullTargets map[effTarget]bool
	// narrowReads are a closure's reads of refinements made outside it.
	narrowReads []narrowRead
	// emits is a block's row: the types it may emit without handling them;
	// declaredEmits is the row a function declares or inherits (emits.go).
	emits         []emitElem
	declaredEmits []hm.Type

	// effParam: the function owning the parameter, and why it must be bound
	// to a pure function: because it escapes, or because it is called inside
	// a `{{ }}` field (empty when it need not be).
	owner         *Effect
	escapeWhy     string
	concurrentWhy string
	// emitWhy is why it can't be bound to a function that emits, besides
	// those: it goes to code that may store it, for all that's known here.
	emitWhy string
	// slot marks the variable of what holds a function, rather than of the
	// function (see withSlotEffects).
	slot bool
}

var _ hm.Effect = (*Effect)(nil)

// signatureParam annotates a function-typed parameter of a function known
// only by its signature, an interface's method or a block parameter: its
// name. What such a function does with what's passed for it isn't known, so
// that can't emit (see effectArg).
type signatureParam string

var _ hm.Effect = signatureParam("")

func (p signatureParam) EffectName() string { return string(p) }

// builtinParam annotates a function-typed parameter of a builtin, which only
// calls what's passed for it, during the call (see paramAcceptsFn).
type builtinParam struct{}

var _ hm.Effect = builtinParam{}

func (builtinParam) EffectName() string { return "builtin" }

// joinedEffect annotates what may have any of several effects: a parameter of
// `if (c) { &a } else { &b }` is a's or b's. What's passed for it must do for
// each. The parameter of a function taking any value (the x of a Box[a]'s
// `put(x: a)`, where a is a function type) has no effect of its own, but may
// store what it's passed like any value: nil, or the effect of a function
// that isn't a parameter, stands for that.
type joinedEffect struct {
	any []hm.Effect
}

var _ hm.Effect = (*joinedEffect)(nil)

func (j *joinedEffect) EffectName() string {
	names := make([]string, len(j.any))
	for i, e := range j.any {
		names[i] = "any value's"
		if e != nil {
			names[i] = e.EffectName()
		}
	}
	return strings.Join(names, " | ")
}

// isParamEffect reports whether e is the effect of a function-typed parameter.
func isParamEffect(e hm.Effect) bool {
	switch e := e.(type) {
	case *Effect:
		return e.kind == effParam
	case signatureParam, builtinParam, *joinedEffect:
		return true
	}
	return false
}

var (
	_ hm.JoinableEffect = (*Effect)(nil)
	_ hm.JoinableEffect = signatureParam("")
	_ hm.JoinableEffect = builtinParam{}
	_ hm.JoinableEffect = (*joinedEffect)(nil)
)

func (e *Effect) JoinEffect(other hm.Effect) (hm.Effect, bool)        { return joinEffect(e, other) }
func (p signatureParam) JoinEffect(other hm.Effect) (hm.Effect, bool) { return joinEffect(p, other) }
func (p builtinParam) JoinEffect(other hm.Effect) (hm.Effect, bool)   { return joinEffect(p, other) }
func (j *joinedEffect) JoinEffect(other hm.Effect) (hm.Effect, bool)  { return joinEffect(j, other) }

func joinEffect(e, other hm.Effect) (hm.Effect, bool) {
	if !isParamEffect(e) && !isParamEffect(other) {
		// Two functions' own effects: one of several functions isn't called
		// or passed on the spot, so each is pure (see checkEscape).
		return e, false
	}
	joined := &joinedEffect{any: slices.Clone(effectAlternatives(e))}
	changed := false
	for _, o := range effectAlternatives(other) {
		if !slices.ContainsFunc(joined.any, func(have hm.Effect) bool {
			return have == o || !isParamEffect(have) && !isParamEffect(o)
		}) {
			joined.any = append(joined.any, o)
			changed = true
		}
	}
	if !changed {
		return e, false
	}
	return joined, true
}

// effectAlternatives returns the effects what's annotated with e may have.
func effectAlternatives(e hm.Effect) []hm.Effect {
	if j, ok := e.(*joinedEffect); ok {
		return j.any
	}
	return []hm.Effect{e}
}

// paramEffectKey spells which parameter's effect e is, or "" when it's none.
func paramEffectKey(e hm.Effect) string {
	if !isParamEffect(e) {
		return ""
	}
	var parts []string
	for _, alt := range effectAlternatives(e) {
		switch p, isEffect := alt.(*Effect); {
		case !isParamEffect(alt):
			parts = append(parts, "any value's")
		case isEffect:
			parts = append(parts, fmt.Sprintf("%p", p))
		default:
			parts = append(parts, fmt.Sprintf("%T %s", alt, alt.EffectName()))
		}
	}
	return strings.Join(parts, " | ")
}

func (e *Effect) EffectName() string {
	if e == nil {
		return "pure"
	}
	return e.name
}

func newClosureEffect(name string) *Effect {
	return &Effect{kind: effClosure, name: name}
}

// reset clears a closure effect before its body is (re-)inferred.
func (e *Effect) reset() *Effect {
	e.targets = nil
	e.params = nil
	e.nonLocal = nil
	e.nullTargets = nil
	e.narrowReads = nil
	e.emits = nil
	return e
}

func newParamEffect(owner *Effect, name string) *Effect {
	return &Effect{kind: effParam, owner: owner, name: name}
}

// impure reports whether a closure writes anything declared outside it.
func (e *Effect) impure() bool {
	return e != nil && e.kind == effClosure && len(e.targets) > 0
}

// firstTarget returns a deterministic witness write.
func (e *Effect) firstTarget() (effTarget, string) {
	var targets []effTarget
	for t := range e.targets {
		targets = append(targets, t)
	}
	sort.Slice(targets, func(i, j int) bool { return targets[i].name < targets[j].name })
	return targets[0], e.targets[targets[0]]
}

func (e *Effect) describeWrites(self string) string {
	t, w := e.firstTarget()
	if w != "" && w != self {
		return fmt.Sprintf("writes `%s` (via `%s`)", t.name, w)
	}
	return fmt.Sprintf("writes `%s`", t.name)
}

// effectOf returns the effect annotation of a function type, if any: of one
// of several functions, the first's, as all are pure by then. What a parameter
// asks of an argument is up to paramEffectsOf.
func effectOf(t hm.Type) *Effect {
	ft := fnTypeOf(t)
	if ft == nil {
		return nil
	}
	for _, alt := range effectAlternatives(ft.Effect()) {
		if e, ok := alt.(*Effect); ok {
			return e
		}
	}
	return nil
}

func fnTypeOf(t hm.Type) *hm.FunctionType {
	switch tt := t.(type) {
	case hm.NonNullType:
		t = tt.Type
	case hm.NullableFunctionType:
		// A function that may be null, like a named block parameter
		// defaulting to null: the same function when it isn't.
		return tt.Fn
	}
	ft, _ := t.(*hm.FunctionType)
	return ft
}

// effTarget identifies a binding: the frame declaring it and its name.
type effTarget struct {
	frame TypeScope
	name  string
}

// effFrame is a function body (named or closure), or a `{{ }}` field, on the
// inference stack.
type effFrame struct {
	parent *effFrame
	eff    *Effect
	// owns lists the frames whose bindings are declared inside this body:
	// its own scope, plus a method's or constructor's receiver type.
	owns []TypeScope
	// block is set for block arguments; entryBreak is the break target of
	// the call receiving the block.
	block      bool
	entryBreak *InferControlTarget
	// field marks a `{{ }}` field (fields_purity.go); it has no eff.
	field bool
	// logStart is the narrowing-log tick the body began at, and reads its
	// reads of refinements made before it (narrowing.go).
	logStart int
	reads    []narrowRead
	// unskips undo skips of writes in branches leaving this block early.
	unskips []func()
	// toDang marks a block passed to a Dang-defined function.
	toDang bool
	// sealed is set for the code of a type: its methods and constructor, and
	// its body (field defaults, statics). That code runs wherever the type's
	// values go — they can be stored, returned and used concurrently — so it
	// may not write, or call anything that writes, outside the type, and an
	// outer parameter it calls must be pure.
	sealed *Type
	// Numeric dependencies may still be refined by later weak bindings.
	numericUses []*hm.FunctionType
	// typeBody marks a type's body (field defaults, statics), as opposed
	// to its methods and constructor.
	typeBody bool
	// scope is the body's own scope, and node its code, when known: the
	// names node assigns (assigned) decide which of the locals declared
	// in scope never change (see immutableLocal).
	scope    TypeScope
	node     Node
	assigned map[string]bool
}

func (fr *effFrame) inside(target TypeScope) bool {
	for cur := target; cur != nil; {
		for _, own := range fr.owns {
			if own == cur {
				return true
			}
		}
		t, ok := cur.(*Type)
		if !ok || t.Parent == nil {
			return false
		}
		cur = t.Parent
	}
	return false
}

type effFrameKey struct{}

func effFrameFrom(ctx context.Context) *effFrame {
	fr, _ := ctx.Value(effFrameKey{}).(*effFrame)
	return fr
}

// bodyFrame returns the innermost function body frame, skipping fields.
func bodyFrame(ctx context.Context) *effFrame {
	fr := effFrameFrom(ctx)
	for fr != nil && fr.field {
		fr = fr.parent
	}
	return fr
}

// withEffFrame enters a function body with effect eff. env is the body's own
// environment; self, when non-nil, is a method's receiver type.
func withEffFrame(ctx context.Context, eff *Effect, env hm.Env, self *Type) (context.Context, *effFrame) {
	fr := &effFrame{parent: effFrameFrom(ctx), eff: eff}
	eff.createdIn = fr.parent
	if log := narrowLogFrom(ctx); log != nil {
		fr.logStart = log.tick()
	}
	if own := envFrame(env); own != nil {
		fr.owns = append(fr.owns, own)
		fr.scope = own
	}
	if self != nil {
		fr.owns = append(fr.owns, self)
		fr.sealed = self
	}
	ctx = withEmitScope(ctx, &emitScope{kind: esFn, eff: eff, name: eff.name})
	return context.WithValue(ctx, effFrameKey{}, fr), fr
}

// withTypeBodyEffFrame enters a body of type object whose bindings are
// declared in frame (the type itself, or its meta-type for statics; env is
// the body scope): field defaults and statics run when the type is used, not
// where it is declared, so they are sealed like its methods.
func withTypeBodyEffFrame(ctx context.Context, object, frame *Type, env hm.Env) context.Context {
	ctx, fr := withEffFrame(ctx, newClosureEffect(object.Named), env, frame)
	fr.sealed = object
	fr.typeBody = true
	return withEmitScope(ctx, &emitScope{kind: esLazy, why: fmt.Sprintf(
		"%s's field defaults and statics run whenever its values are made or used, outside any handler around this", object.Named)})
}

// sealedWhy explains, for messages, why a type's code can't reach outside it.
func sealedWhy(t *Type) string {
	return fmt.Sprintf("%s's methods, constructor and field defaults run wherever its values are used, maybe after this scope is gone or concurrently", t.Named)
}

// scalarBodyType returns the scalar when env is a scalar's body scope, i.e.
// when a function declared directly in env is one of its methods. Its
// receiver is a value, not a frame to own, but its code is sealed like an
// object type's: scalar values go anywhere too.
func scalarBodyType(env hm.Env) *Type {
	ov, ok := env.(*OverlayTypeScope)
	if !ok {
		return nil
	}
	t, ok := ov.primary.(*Type)
	if !ok || t.Parent != nil || t.Kind != ScalarKind {
		return nil
	}
	return t
}

// methodSelfFrame returns the receiver type when env is a type body scope,
// i.e. when a function declared directly in env is a method or constructor.
func methodSelfFrame(env hm.Env) *Type {
	ov, ok := env.(*OverlayTypeScope)
	if !ok {
		return nil
	}
	t, ok := ov.primary.(*Type)
	if !ok || t.Parent != nil || t.Kind != ObjectKind {
		return nil
	}
	if nn, ok := t.dynamicScopeType.(hm.NonNullType); ok {
		// A generic type's `self` is its own instance, Box[a].
		if self, ok := nn.Type.(*Type); ok && self.Origin() == t {
			return t
		}
	}
	return nil
}

// selfTypeFrame returns the type frame `self` refers to in env: the type
// itself, which for a generic type's `self` (Box[a]) is its origin.
func selfTypeFrame(env hm.Env) TypeScope {
	t := env.GetDynamicScopeType()
	if nn, ok := t.(hm.NonNullType); ok {
		t = nn.Type
	}
	if ts, ok := t.(*Type); ok {
		return ts.Origin()
	}
	return nil
}

// absorbWrite records a write to target in the innermost function body, and
// checks it against enclosing `{{ }}` fields.
func absorbWrite(ctx context.Context, target effTarget, node Node) {
	fieldReported := checkFieldWrite(ctx, target, node)
	if !fieldReported {
		checkInitializerWrite(ctx, target, node)
	}
	noteStatementWrite(ctx, target, node)
	fr := bodyFrame(ctx)
	if fr == nil || fr.inside(target.frame) {
		return
	}
	if fr.sealed != nil {
		if !fieldReported {
			_ = reportEffectError(ctx, NewInferError(fmt.Errorf(
				"cannot assign to `%s`: it is declared outside %s, and %s; return the new value instead",
				target.name, fr.sealed.Named, sealedWhy(fr.sealed)), node))
		}
		return
	}
	if fr.eff.targets == nil {
		fr.eff.targets = map[effTarget]string{}
	}
	if _, ok := fr.eff.targets[target]; !ok {
		fr.eff.targets[target] = fr.eff.name
	}
}

// absorbCall records, in the innermost function body, the effect of calling
// a function with effect callee (named name, at node), and checks it against
// enclosing `{{ }}` fields.
func absorbCall(ctx context.Context, callee *Effect, node Node, name string) {
	if callee == nil {
		return
	}
	if log := narrowLogFrom(ctx); log != nil {
		log.noteCall(ctx, callee, node)
	}
	checkFieldCall(ctx, callee, node, name)
	fr := bodyFrame(ctx)
	if fr == nil {
		return
	}
	checkParamUnderHandler(ctx, callee, node)
	switch callee.kind {
	case effParam:
		if callee.owner != fr.eff {
			fr.eff.addParam(callee)
			if fr.sealed != nil {
				requirePure(callee, false, fmt.Sprintf("`%s` calls `%s`, and %s", fr.eff.name, callee.name, sealedWhy(fr.sealed)))
			}
		}
	case effClosure:
		var escaping []effTarget
		for t, w := range callee.targets {
			if fr.inside(t.frame) {
				continue
			}
			if fr.sealed != nil {
				escaping = append(escaping, t)
				continue
			}
			if fr.eff.targets == nil {
				fr.eff.targets = map[effTarget]string{}
			}
			if _, ok := fr.eff.targets[t]; !ok {
				fr.eff.targets[t] = w
			}
		}
		for t := range callee.nullTargets {
			if fr.inside(t.frame) {
				continue
			}
			if fr.eff.nullTargets == nil {
				fr.eff.nullTargets = map[effTarget]bool{}
			}
			fr.eff.nullTargets[t] = true
		}
		if len(escaping) > 0 {
			reportSealedCall(ctx, fr.sealed, callee, escaping, node, name)
		}
		for p := range callee.params {
			if p.owner != fr.eff {
				fr.eff.addParam(p)
				if fr.sealed != nil {
					requirePure(p, false, fmt.Sprintf("`%s` calls `%s`, which calls `%s`, and %s", fr.eff.name, name, p.name, sealedWhy(fr.sealed)))
				}
			}
		}
	}
}

// reportSealedCall reports a call (at node) from a sealed type's code to a
// closure writing escaping, bindings declared outside the type.
func reportSealedCall(ctx context.Context, sealed *Type, callee *Effect, escaping []effTarget, node Node, name string) {
	sort.Slice(escaping, func(i, j int) bool { return escaping[i].name < escaping[j].name })
	t := escaping[0]
	subject, self := "`"+name+"`", name
	if _, isBlock := node.(*BlockArg); isBlock {
		subject, self = "this block", callee.name
	}
	writes := fmt.Sprintf("writes `%s`", t.name)
	if w := callee.targets[t]; w != "" && w != self {
		writes = fmt.Sprintf("writes `%s` (via `%s`)", t.name, w)
	}
	_ = reportEffectError(ctx, NewInferError(fmt.Errorf(
		"%s %s, which is declared outside %s, and %s",
		subject, writes, sealed.Named, sealedWhy(sealed)), node))
}

func (e *Effect) addParam(p *Effect) {
	if e.params == nil {
		e.params = map[*Effect]bool{}
	}
	e.params[p] = true
}

// recordEffectWrite records an assignment (at node) to name (resolved in
// env), or to a field of self.
func recordEffectWrite(ctx context.Context, env hm.Env, node Node, name string, isSelf bool, first string) {
	var frame TypeScope
	if isSelf {
		frame = selfTypeFrame(env)
		name = first
	} else {
		frame = resolveBinding(env, name)
	}
	if frame == nil {
		return
	}
	target := effTarget{frame: frame, name: name}
	if s, ok := ctx.Value(effSolverKey{}).(*effectSolver); ok {
		s.numberIndependent[target] = numericProof{}
	}
	absorbWrite(ctx, target, node)
}

// markNonLocal records a `return`/`break` leaving the enclosing block(s): a
// return leaves every block up to its function; a break leaves the block
// whose receiving call it targets.
func markNonLocalReturn(ctx context.Context, node Node) {
	for fr := bodyFrame(ctx); fr != nil && (fr.block || fr.field); fr = fr.parent {
		if fr.block && fr.eff.nonLocal == nil {
			fr.eff.nonLocal = node
		}
	}
}

func markNonLocalBreak(ctx context.Context, node Node, target *InferControlTarget) {
	fr := bodyFrame(ctx)
	if fr != nil && fr.block && fr.entryBreak == target && fr.eff.nonLocal == nil {
		fr.eff.nonLocal = node
	}
}

// Escapes. A function value expression may appear in a call position (the
// callee, or an argument for a function-typed parameter); anywhere else it
// escapes. allowedFnKey carries the one node allowed at the current position.

type allowedFnKey struct{}

func withAllowedFn(ctx context.Context, node Node) context.Context {
	return context.WithValue(ctx, allowedFnKey{}, node)
}

func fnAllowedAt(ctx context.Context, node Node) bool {
	allowed, _ := ctx.Value(allowedFnKey{}).(Node)
	return allowed == node
}

// checkEscape handles a function value of type t escaping at node: an impure
// closure is an error; a parameter (or a closure calling one) must be pure.
func checkEscape(ctx context.Context, node Node, name string, t hm.Type) error {
	eff := effectOf(t)
	if eff == nil {
		// An interface's method may still declare a row.
		return checkEscapeEmits(ctx, node, name, t)
	}
	if eff.kind == effParam {
		requirePure(eff, false, fmt.Sprintf("`%s` stores, returns, or collects `%s`", eff.owner.name, eff.name))
		return nil
	}
	eff.escaped = true
	if err := checkEscapeEmits(ctx, node, name, t); err != nil {
		return err
	}
	if eff.impure() {
		return reportEffectError(ctx, NewInferError(fmt.Errorf(
			"`%s` %s, which is declared outside it, so it can only be called or passed as an argument, not stored, returned, or put in a collection",
			name, eff.describeWrites(name)), node))
	}
	for p := range eff.params {
		requirePure(p, false, fmt.Sprintf("`%s` calls `%s` and escapes", name, p.name))
	}
	return nil
}

// requirePure records that parameter p must be bound to a pure function:
// because it escapes, or because it is called inside a `{{ }}` field.
func requirePure(p *Effect, concurrent bool, why string) bool {
	if concurrent {
		if p.concurrentWhy != "" {
			return false
		}
		p.concurrentWhy = why
		return true
	}
	if p.escapeWhy != "" {
		return false
	}
	p.escapeWhy = why
	return true
}

// requireNoEmit records that parameter p can't be bound to a function that
// emits.
func requireNoEmit(p *Effect, why string) bool {
	if p.emitWhy != "" {
		return false
	}
	p.emitWhy = why
	return true
}

// reportEffectError queues an error found during inference with the deferred
// ones, so the expression still types and nothing cascades. Without a solver
// (the REPL, literate docs) it returns the error for the caller to raise.
func reportEffectError(ctx context.Context, err error) error {
	if s, ok := ctx.Value(effSolverKey{}).(*effectSolver); ok {
		s.errs = append(s.errs, err)
		return nil
	}
	return err
}

// snapshotEffectSolver returns a function undoing what inference queues on
// ctx's solver from now on: errors, and which of them count as reported,
// bindings and top-level reads, for an inference that is tried and then
// retried.
func snapshotEffectSolver(ctx context.Context) func() {
	s, ok := ctx.Value(effSolverKey{}).(*effectSolver)
	if !ok {
		return func() {}
	}
	errs, bindings, reads := len(s.errs), len(s.bindings), len(s.top.reads)
	numeric, replaced := len(s.numeric), len(s.replaced)
	emitSeen := maps.Clone(s.emitSeen)
	return func() {
		s.errs = s.errs[:errs]
		s.emitSeen = emitSeen
		s.bindings = s.bindings[:bindings]
		s.replaced = s.replaced[:replaced]
		s.top.reads = s.top.reads[:reads]
		s.numeric = s.numeric[:numeric]
	}
}

// Deferred checks of arguments against parameter requirements.

type effBinding struct {
	param   *Effect
	arg     *Effect
	argNode Node
	callee  string
}

// effReplaced is a function assigned over another, a method say: what is
// passed for the slot's parameter goes to the value's.
type effReplaced struct {
	slot, value         *Effect
	slotName, valueName string
}

type effectSolver struct {
	bindings []effBinding
	replaced []effReplaced
	// errs holds errors found during inference that are reported with the
	// deferred ones.
	errs []error
	// narrow logs what may invalidate null narrowings (narrowing.go).
	narrow narrowLog
	// top holds the top-level initialization rules' state
	// (toplevel_order.go).
	top topOrder
	// Calls whose numeric type arguments may be settled by later uses.
	numeric []numericCall
	// Direct declarations whose bodies need no numeric choice. A write
	// rules out that proof for this binding, even if checked first.
	numberIndependent map[effTarget]numericProof

	// emitSeen holds the emits errors already reported (emits.go).
	emitSeen map[string]bool
}

// escapes reports whether closure eff is bound to a parameter that escapes.
// Call it once requirements have been propagated.
func (s *effectSolver) escapes(eff *Effect) bool {
	for _, b := range s.bindings {
		if b.arg == eff && b.param.escapeWhy != "" {
			return true
		}
	}
	return false
}

type effSolverKey struct{}

// withEffectSolver installs a solver in ctx unless one is already there. The
// returned bool reports whether the caller created it and so must solve it.
func withEffectSolver(ctx context.Context) (context.Context, *effectSolver, bool) {
	if s, ok := ctx.Value(effSolverKey{}).(*effectSolver); ok {
		return ctx, s, false
	}
	s := &effectSolver{numberIndependent: make(map[effTarget]numericProof)}
	return context.WithValue(ctx, effSolverKey{}, s), s, true
}

// effectArg relates a function-valued argument to its parameter at a call
// site: the callee may call it, so its effect is the caller's; and when the
// parameter is an effect variable, the binding is checked once requirements
// are known. env is the call's scope.
func effectArg(ctx context.Context, env hm.Env, callee string, paramType, argType hm.Type, argNode Node) {
	arg := argEffect(argType, argNode)
	if arg == nil {
		return
	}
	absorbCall(ctx, arg, argNode, calleeNameOf(argNode))
	argName := calleeNameOf(argNode)
	if _, isBlock := argNode.(*BlockArg); isBlock {
		argName = "this block"
	}
	absorbEmits(ctx, env, fnTypeOf(argType), argNode, argName)
	if s, ok := ctx.Value(effSolverKey{}).(*effectSolver); ok {
		for _, param := range paramEffectsOf(callee, paramType) {
			s.bindings = append(s.bindings, effBinding{param: param, arg: arg, argNode: argNode, callee: callee})
		}
	}
}

// argEffect returns the effect of an argument (argNode) of type t: that of
// an interface's method, which has none, is the row it declares.
func argEffect(t hm.Type, argNode Node) *Effect {
	if eff := effectOf(t); eff != nil {
		return eff
	}
	ft := fnTypeOf(t)
	if ft == nil || len(ft.Emits()) == 0 {
		return nil
	}
	eff := newClosureEffect(calleeNameOf(argNode))
	eff.declaredEmits = ft.Emits()
	return eff
}

// paramEffectsOf returns the effect variables of a parameter of callee, of
// type t: one for each function callee may be, but none for a builtin's.
func paramEffectsOf(callee string, t hm.Type) []*Effect {
	ft := fnTypeOf(t)
	if ft == nil || !isParamEffect(ft.Effect()) {
		return nil
	}
	var params []*Effect
	for _, alt := range effectAlternatives(ft.Effect()) {
		if p, ok := alt.(*Effect); ok && p.kind == effParam {
			params = append(params, p)
			continue
		}
		switch p := alt.(type) {
		case builtinParam:
		case signatureParam:
			params = append(params, &Effect{kind: effParam, name: string(p), emitWhy: fmt.Sprintf(
				"`%s` is known here only by its signature, and may store `%s`", callee, string(p))})
		default:
			params = append(params, &Effect{kind: effParam, escapeWhy: fmt.Sprintf(
				"`%s` may be a function taking any value here, and may store it", callee)})
		}
	}
	return params
}

// noteReplaced records that a value (at valueNode, of type valueType) that is
// a function, or holds some (a list's elements), goes where another's type,
// slotType, stands for it from then on: assigned over it, or passed for a
// parameter (a constructor's `on = &quiet`) that has its type. slotName names
// what it's assigned to, or the parameter.
func noteReplaced(ctx context.Context, slotName string, valueNode Node, slotType, valueType hm.Type) {
	s, ok := ctx.Value(effSolverKey{}).(*effectSolver)
	if !ok {
		return
	}
	note := func(slot, value hm.Type) {
		slotFn := fnTypeOf(slot)
		if slotFn == nil {
			return
		}
		// What's passed for slot must do for each of its alternatives, so
		// one tells: the last holder's variable, or else a method's own.
		var to *Effect
		for _, alt := range effectAlternatives(slotFn.Effect()) {
			if e, ok := alt.(*Effect); ok && e.kind == effParam && (to == nil || e.slot) {
				to = e
			}
		}
		if to == nil {
			return
		}
		valueName := calleeNameOf(valueNode)
		for _, from := range paramEffectsOf(valueName, value) {
			if to != from {
				s.replaced = append(s.replaced, effReplaced{slot: to, value: from, slotName: slotName, valueName: valueName})
			}
		}
	}
	eachFnPair(slotType, valueType, func(slot, value *hm.FunctionType) {
		if slot.Block() != nil && value.Block() != nil {
			note(slot.Block(), value.Block())
		}
		// Parameters go by position (see relabelFn).
		slotRec, _ := slot.Arg().(*RecordType)
		valueRec, _ := value.Arg().(*RecordType)
		if slotRec == nil || valueRec == nil {
			return
		}
		for i := range min(len(slotRec.Fields), len(valueRec.Fields)) {
			st, _ := slotRec.Fields[i].Value.Type()
			vt, _ := valueRec.Fields[i].Value.Type()
			note(st, vt)
		}
	})
}

// withSlotEffects returns t, the type of the function f refers to, for what f
// is held by: a binding, field, list or type argument whose type it gives.
// Another function may replace it there (see noteReplaced), which counts for
// calls of what's held there, not of the function f refers to. So each
// function-typed parameter gets a variable for that, besides its own effect.
func (f *FunctionRef) withSlotEffects(t hm.Type) hm.Type {
	ft := fnTypeOf(t)
	if ft == nil {
		return t
	}
	held := func(name string, param *hm.FunctionType) (*hm.FunctionType, bool) {
		if !isParamEffect(param.Effect()) {
			return param, false
		}
		slot, ok := f.slots[name]
		if !ok {
			slot = newParamEffect(nil, name)
			slot.slot = true
			if f.slots == nil {
				f.slots = map[string]*Effect{}
			}
			f.slots[name] = slot
		}
		effect, _ := joinEffect(param.Effect(), slot)
		return param.WithEffect(effect), true
	}
	if rec, ok := ft.Arg().(*RecordType); ok {
		own := rec.Clone().(*RecordType)
		own.Named = rec.Named
		changed := false
		for i, field := range own.Fields {
			pt, _ := field.Value.Type()
			fn := fnTypeOf(pt)
			if fn == nil {
				continue
			}
			param, did := held(field.Key, fn)
			if !did {
				continue
			}
			changed = true
			own.Fields[i].Value = hm.NewScheme(nil, param)
			if _, nullable := pt.(hm.NullableFunctionType); nullable {
				own.Fields[i].Value = hm.NewScheme(nil, hm.NullableFunctionType{Fn: param})
			}
		}
		if changed {
			ft = ft.WithArg(own)
		}
	}
	if block := ft.Block(); block != nil {
		if param, did := held("", block); did {
			ft = ft.WithEffect(ft.Effect())
			ft.SetBlock(param)
		}
	}
	if _, nullable := t.(hm.NullableFunctionType); nullable {
		return hm.NullableFunctionType{Fn: ft}
	}
	return ft
}

// eachFnPair visits the function types values of types a and b, one of which
// takes the other's, are or hold, with their counterparts.
func eachFnPair(a, b hm.Type, visit func(a, b *hm.FunctionType)) {
	if a == nil || b == nil {
		return
	}
	a, b = unwrapNonNull(hm.ResolveWeak(a)), unwrapNonNull(hm.ResolveWeak(b))
	if af, bf := fnTypeOf(a), fnTypeOf(b); af != nil && bf != nil {
		visit(af, bf)
		eachFnPair(af.Ret(false), bf.Ret(false), visit)
		return
	}
	as, bs := a.Types(), b.Types()
	if at, ok := a.(*Type); ok {
		bt, ok := b.(*Type)
		if !ok {
			return
		}
		actor, _ := at.TypeConstructor()
		if bctor, _ := bt.TypeConstructor(); actor != bctor {
			return
		}
	}
	if len(as) != len(bs) {
		return
	}
	for i := range as {
		eachFnPair(as[i], bs[i], visit)
	}
}

// paramAcceptsFn reports whether a function value may be passed for a
// parameter of type paramType to a callee of type callee without escaping:
// the parameter is an effect variable (checked at the end), or the callee is
// unknown to Dang (builtins, which call their function arguments sequentially
// during the call and never store them; TestBuiltinsNeverStoreFunctions
// guards that list).
func paramAcceptsFn(callee *hm.FunctionType, paramType hm.Type) bool {
	if fnTypeOf(paramType) == nil {
		return false
	}
	return isParamEffect(fnTypeOf(paramType).Effect()) || effectOf(callee) == nil
}

// solve propagates parameter requirements through forwarded arguments and
// reports arguments that violate them.
func (s *effectSolver) solve() []error {
	for changed := true; changed; {
		changed = false
		for _, b := range s.bindings {
			for _, q := range forwardedParams(b.arg) {
				if b.param.escapeWhy != "" && requirePure(q, false, fmt.Sprintf("`%s` passes `%s` to `%s`, where %s", q.owner.name, q.name, b.callee, b.param.escapeWhy)) {
					changed = true
				}
				if b.param.concurrentWhy != "" && requirePure(q, true, fmt.Sprintf("`%s` passes `%s` to `%s`, where %s", q.owner.name, q.name, b.callee, b.param.concurrentWhy)) {
					changed = true
				}
				if b.param.emitWhy != "" && requireNoEmit(q, fmt.Sprintf("`%s` passes `%s` to `%s`, where %s", q.owner.name, q.name, b.callee, b.param.emitWhy)) {
					changed = true
				}
			}
		}
		for _, r := range s.replaced {
			for _, why := range []string{r.value.escapeWhy, r.value.concurrentWhy, r.value.emitWhy} {
				if why != "" && requireNoEmit(r.slot, fmt.Sprintf("`%s` may be replaced with `%s`, where %s", r.slotName, r.valueName, why)) {
					changed = true
				}
			}
		}
	}
	errs := &effErrors{errs: s.errs}
	for _, b := range s.bindings {
		if b.arg.kind != effClosure {
			continue
		}
		subject, self := "this block", b.arg.name
		if _, isBlock := b.argNode.(*BlockArg); !isBlock {
			self = calleeNameOf(b.argNode)
			subject = "`" + self + "`"
		}
		for _, why := range []string{b.param.escapeWhy, b.param.concurrentWhy} {
			if why != "" && b.arg.impure() {
				errs.add(b.argNode, fmt.Sprintf("%s, so %s must not write outer state, but it %s", why, subject, b.arg.describeWrites(self)))
			}
		}
		if row := b.arg.emitRow(); len(row) > 0 {
			for _, why := range []string{b.param.escapeWhy, b.param.concurrentWhy} {
				if why != "" {
					errs.add(b.argNode, fmt.Sprintf("%s, so %s runs outside any handler here and must not emit, but it emits %s", why, subject, showRow(row)))
				}
			}
			if why := b.param.emitWhy; why != "" {
				errs.add(b.argNode, fmt.Sprintf("%s, so %s may run outside any handler here and must not emit, but it emits %s; handle that inside it", why, subject, showRow(row)))
			}
		}
		if b.param.escapeWhy != "" && b.arg.nonLocal != nil {
			errs.add(b.arg.nonLocal, fmt.Sprintf("%s, so %s may outlive this call and cannot use `%s`", b.param.escapeWhy, subject, controlKeyword(b.arg.nonLocal)))
		}
	}
	s.narrow.checkCaptures(s, errs)
	s.top.check(errs)
	s.checkNumericCalls(errs)
	return errs.errs
}

func forwardedParams(arg *Effect) []*Effect {
	switch arg.kind {
	case effParam:
		return []*Effect{arg}
	case effClosure:
		var out []*Effect
		for p := range arg.params {
			out = append(out, p)
		}
		sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
		return out
	}
	return nil
}

func controlKeyword(n Node) string {
	if _, ok := n.(*Break); ok {
		return "break"
	}
	return "return"
}

type effErrors struct {
	seen map[string]bool
	errs []error
}

func (c *effErrors) add(node Node, msg string) {
	key := fmt.Sprintf("%p:%s", node, msg)
	if c.seen == nil {
		c.seen = map[string]bool{}
	}
	if c.seen[key] {
		return
	}
	c.seen[key] = true
	c.errs = append(c.errs, NewInferError(fmt.Errorf("%s", msg), node))
}

// calleeNameOf names the function an expression refers to, for messages.
func calleeNameOf(n Node) string {
	switch x := n.(type) {
	case *Symbol:
		return x.Name
	case *Select:
		if x.Field != nil {
			return x.Field.Name
		}
	case *FunctionRef:
		return calleeNameOf(x.Expr)
	case *Grouped:
		return calleeNameOf(x.Expr)
	}
	return strings.TrimSpace(Format(n))
}

// EffectSummary renders a function type's effect for display (LSP hover):
// what a closure writes outside itself and which outer parameters it calls.
// It returns "" for pure functions and non-functions.
func EffectSummary(t hm.Type) string {
	e := effectOf(t)
	if e == nil || e.kind != effClosure {
		return ""
	}
	var parts []string
	var names []string
	for target := range e.targets {
		names = append(names, target.name)
	}
	sort.Strings(names)
	if len(names) > 0 {
		parts = append(parts, "writes "+strings.Join(dedupeSorted(names), ", "))
	}
	var params []string
	for p := range e.params {
		params = append(params, p.name)
	}
	sort.Strings(params)
	if len(params) > 0 {
		parts = append(parts, "calls "+strings.Join(params, ", "))
	}
	if len(e.emits) > 0 {
		parts = append(parts, "emits "+showRow(e.emitRow()))
	}
	return strings.Join(parts, "; ")
}

func dedupeSorted(in []string) []string {
	out := in[:0]
	for i, s := range in {
		if i == 0 || s != in[i-1] {
			out = append(out, s)
		}
	}
	return out
}
