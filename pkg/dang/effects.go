package dang

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/vito/dang/v2/pkg/hm"
)

// Closure purity.
//
// A block can use the context of its caller; a captured function must be able
// to stand on its own.
//
// With top-level bindings immutable (purity.go), named functions and methods
// cannot write anything their caller can observe: their own `self` writes are
// forks. The only functions that can write shared state are closures — blocks
// and nested functions — writing locals, args or `self` of the scope they were
// created in. Such an impure closure may only be called; referring to it
// otherwise, even to pass it straight to a call, is a compile error, as it is
// for one that emits (functionValue). So every function value is pure, and
// nothing needs to track function values through storage. Nor does a function
// value say what it does with the blocks passed to it: they must be able to
// stand on their own too. Only calling a declared function tells.
//
// A closure's effect is computed lexically, in source order, while its body
// is inferred: the bindings it writes that it does not declare (including
// through the closures and blocks it calls), and the function-typed parameters
// of enclosing functions it calls. Only a local function's own code can
// reference it before its effect is complete. Check that assumption when
// the body is done (checkLocalRecursion), without an effect fixed point.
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
	// escaped reports whether the closure is referred to as a value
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
	// stopsEmits marks a function whose calls emit what its row leaves out,
	// which goes no further than it: a backend keeping its handlers in a
	// global has to stop it there.
	stopsEmits bool
	// reaches are the closures (functions, methods, blocks, type bodies)
	// the body calls or lets escape, and jsOnly marks a @js(only: true)
	// binding's: what interpreted code may not reach (js_interop.go).
	reaches []effReach
	jsOnly  bool
	// host names the function of std Web's that this is of, if it makes
	// host commands (host_commands.go): it is only ever called.
	host string

	// effParam: the function owning the parameter, and why it must be bound
	// to a pure function: because it escapes, or because it is called inside
	// a `{{ }}` field (empty when it need not be).
	owner         *Effect
	escapeWhy     string
	concurrentWhy string

	// effParam: whether the owner calls the parameter, and whether it may
	// read what a call gives. checked, on the owner's effect, is set once
	// its whole body has been inferred, and so has every call (see
	// dropsResult, must_use.go).
	called, resultRead bool
	checked            bool
}

var _ hm.Effect = (*Effect)(nil)

// builtinParam annotates a function-typed parameter of a builtin, which only
// calls what's passed for it, during the call (TestBuiltinsNeverStoreFunctions
// guards that list).
type builtinParam struct {
	// dropsResult is BuiltinDef.DiscardsBlock.
	dropsResult bool
}

var _ hm.Effect = builtinParam{}

func (builtinParam) EffectName() string { return "builtin" }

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
	e.stopsEmits = false
	e.checked = false
	e.reaches = nil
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

// listWrites lists every binding closure self writes outside it, and through
// which other closure.
func (e *Effect) listWrites(self string) string {
	var writes []string
	for t, via := range e.targets {
		w := fmt.Sprintf("`%s`", t.name)
		if via != "" && via != self {
			w += fmt.Sprintf(" (via `%s`)", via)
		}
		writes = append(writes, w)
	}
	sort.Strings(writes)
	return strings.Join(dedupeSorted(writes), ", ")
}

// effectOf returns the effect annotation of a function type, if any.
func effectOf(t hm.Type) *Effect {
	ft := fnTypeOf(t)
	if ft == nil {
		return nil
	}
	e, _ := ft.Effect().(*Effect)
	return e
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
	// recursive is a reference to this local function from within its
	// own definition, possibly through another closure or as a value.
	recursive *Symbol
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
func withTypeBodyEffFrame(ctx context.Context, object, frame *Type, env hm.Env, decl Node) context.Context {
	eff := newClosureEffect(object.Named)
	// What the body runs is reached where the type is declared: statics
	// run there, field defaults wherever its values are made.
	noteReach(ctx, eff, decl, object.Named)
	ctx, fr := withEffFrame(ctx, eff, env, frame)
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
	if t.extends != nil {
		return t.extends.origin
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

// checkLocalRecursion validates the assumption made at a recursive use:
// the unfinished effect needn't tell the caller about any captured state.
// A write, call of an outer parameter or reliance on a mutable refinement
// could otherwise go unnoticed by a field, escaping closure or null check
// inferred before it. Writes to the function's own locals are independent
// on every invocation and don't appear here.
func (fr *effFrame) checkLocalRecursion() error {
	use := fr.recursive
	if use == nil {
		return nil
	}
	e := fr.eff
	var why string
	switch {
	case e.impure():
		why = "it writes to " + e.listWrites(use.Name) + " outside the function"
	case len(e.params) > 0:
		why = "it calls a function parameter of an enclosing function"
	default:
		for _, read := range fr.reads {
			if !read.n.fixed {
				why = fmt.Sprintf("it relies on an outer null check of `%s`", read.n.Symbol)
				break
			}
		}
	}
	if why == "" {
		return nil
	}
	return NewInferError(fmt.Errorf("cannot verify recursive use of local function `%s`: %s; pass the state explicitly instead", use.Name, why), use)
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
	noteReach(ctx, callee, node, name)
	if log := narrowLogFrom(ctx); log != nil {
		log.noteCall(ctx, callee, node)
	}
	checkFieldCall(ctx, callee, node, name)
	noteParamResult(ctx, callee, node)
	fr := bodyFrame(ctx)
	if fr == nil {
		return
	}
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

// Escapes. A function is called where it is a call's callee; anywhere else
// it becomes a value and escapes. allowedFnKey carries the callee's node.

type allowedFnKey struct{}

func withAllowedFn(ctx context.Context, node Node) context.Context {
	return context.WithValue(ctx, allowedFnKey{}, node)
}

func fnAllowedAt(ctx context.Context, node Node) bool {
	allowed, _ := ctx.Value(allowedFnKey{}).(Node)
	return allowed == node
}

// checkEscape checks that a function of type t taken as a value at node may
// outlive the code around it: one that emits or writes anything outside itself
// is an error; a parameter (or one a closure calls) must be passed one that
// may.
func checkEscape(ctx context.Context, node Node, name string, t hm.Type) error {
	eff := effectOf(t)
	if eff != nil && eff.host != "" {
		return reportEffectError(ctx, hostFunctionValueError(node, eff.host))
	}
	if eff != nil && eff.kind == effParam {
		requirePure(eff, false, fmt.Sprintf("`%s` captures `%s`", eff.owner.name, eff.name))
		eff.resultRead = true
		return nil
	}
	// An interface's method has no effect, but may still declare a row.
	if err := checkEscapeEmits(ctx, node, name, t); err != nil || eff == nil {
		return err
	}
	eff.escaped = true
	noteReach(ctx, eff, node, name)
	if eff.impure() {
		return reportEffectError(ctx, NewInferError(fmt.Errorf(
			"Cannot capture `%s`: it writes to %s outside the function. Call `%s` directly instead.",
			name, eff.listWrites(name), name), node))
	}
	for p := range eff.params {
		requirePure(p, false, fmt.Sprintf("`%s`, used as a value, calls `%s`", name, p.name))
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

// reportEffectError queues an error found during inference with the deferred
// ones, so the expression still types and nothing cascades. Without a solver
// (the REPL, literate docs) it returns the error for the caller to raise.
func reportEffectError(ctx context.Context, err error) error {
	if s, ok := ctx.Value(effSolverKey{}).(*effectSolver); ok {
		s.report(err)
		return nil
	}
	return err
}

// report queues err, once: a call may be checked twice.
func (s *effectSolver) report(err error) {
	var ie *InferError
	if errors.As(err, &ie) {
		key := fmt.Sprintf("%p:%s", ie.Node, ie.Inner)
		if s.reported[key] {
			return
		}
		if s.reported == nil {
			s.reported = map[string]bool{}
		}
		s.reported[key] = true
	}
	s.errs = append(s.errs, err)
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
	numeric, replaced, drops := len(s.numeric), len(s.replaced), len(s.drops)
	roots, methods := len(s.roots), len(s.methods)
	hostCalls := len(s.hostCalls)
	reported := maps.Clone(s.reported)
	return func() {
		s.roots = s.roots[:roots]
		s.methods = s.methods[:methods]
		s.hostCalls = s.hostCalls[:hostCalls]
		s.errs = s.errs[:errs]
		s.reported = reported
		s.bindings = s.bindings[:bindings]
		s.replaced = s.replaced[:replaced]
		s.drops = s.drops[:drops]
		s.top.reads = s.top.reads[:reads]
		s.numeric = s.numeric[:numeric]
	}
}

// Deferred checks of arguments against parameter requirements.

// effBinding is a block, with effect arg, passed for a parameter.
type effBinding struct {
	param  *Effect
	arg    *Effect
	block  *BlockArg
	callee string
	// advice is what to do about a parameter requiring more than the
	// block meets, besides changing the block.
	advice string
}

// effReplaced is a function, at node of type with, assigned over the function
// target, of type slot.
type effReplaced struct {
	slot, with hm.Type
	target     string
	node       Node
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
	// drops are errors that hold if a Dang function throws its block's
	// result away, and resultFlows help tell which do (must_use.go).
	drops       []paramDrop
	resultFlows []resultFlow

	// reported tells which errors errs has (see report).
	reported map[string]bool

	// jsOnly, when set, checks that the entry points, roots, reach no
	// @js(only: true) binding (js_interop.go).
	jsOnly *jsOnlyCheck
	roots  []effReach
	// methods are the methods inferred, and dispatches the calls through
	// interfaces, for the same check: a call through an interface may run
	// the method of any type satisfying it.
	methods    []effMethod
	dispatches map[effDispatchKey]*Effect

	// hostCalls are the calls of std Web's host functions, and hostFiles
	// whether to check the JS files they name (host_commands.go).
	hostCalls []noteOfHostCall
	hostFiles bool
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
	s := &effectSolver{
		numberIndependent: make(map[effTarget]numericProof),
		jsOnly:            jsOnlyCheckFrom(ctx),
		hostFiles:         readsHostFiles(ctx),
	}
	return context.WithValue(ctx, effSolverKey{}, s), s, true
}

// effectArg relates a block argument, or a default block, to its parameter
// (of type paramType) at a call: the callee may call it, so its effect is the
// caller's, and what the parameter requires of it is checked once requirements
// are known. env is the call's scope, and fun what it calls, when that isn't
// the function called callee itself. A function value passed instead of a block
// needs none of this: referring to it made sure it may be kept (functionValue).
func effectArg(ctx context.Context, env hm.Env, callee string, fun Node, paramType hm.Type, block *BlockArg) {
	absorbCall(ctx, block.effect, block, "this block")
	absorbEmits(ctx, env, block.Inferred, block, "this block")
	s, ok := ctx.Value(effSolverKey{}).(*effectSolver)
	if !ok {
		return
	}
	param, advice := paramEffect(fnTypeOf(paramType), fun, callee)
	if param != nil {
		s.bindings = append(s.bindings, effBinding{param: param, arg: block.effect, block: block, callee: callee, advice: advice})
	}
}

// paramEffect returns the effect variable of a parameter, of type t, of fun,
// named name: nil for a builtin's, which requires nothing, and one requiring a
// function that may be kept when what fun does with it isn't known. Then it
// may have advice for a caller who can't pass one.
func paramEffect(t *hm.FunctionType, fun Node, name string) (_ *Effect, advice string) {
	switch e := t.Effect().(type) {
	case builtinParam:
		return nil, ""
	case *Effect:
		if e.kind == effParam {
			return e, ""
		}
	}
	what := "a function value"
	if sel, ok := unwrapGrouped(fun).(*Select); ok && sel.receiverType != nil && sel.receiverType.Kind == InterfaceKind {
		what = "an interface's method"
	} else if e := effectOf(fun.GetInferredType()); e != nil && e.kind == effParam {
		what = "a block parameter"
	} else {
		advice = fmt.Sprintf("call the function itself, not through `%s`", name)
	}
	return &Effect{kind: effParam, escapeWhy: fmt.Sprintf("`%s` is %s, which may keep what it's passed", name, what)}, advice
}

// functionValue checks a function of type t taken as a value at node, rather
// than called there, and returns the value's type.
//
// The value may be kept, whatever is done with it here, so the function must
// be able to stand on its own (checkEscape). And whatever holds it may hold
// another function in its place, through an assignment, a join or a type
// argument, so a value's type makes no promise about what is passed to it: its
// function-typed parameters have no effect, which effectArg takes for one that
// may keep its argument. Only calling a declaration itself says more.
func functionValue(ctx context.Context, node Node, name string, t hm.Type) (hm.Type, error) {
	if err := checkEscape(ctx, node, name, t); err != nil {
		return nil, err
	}
	if replacing, _ := ctx.Value(replacementKey{}).(Node); replacing == node {
		return t, nil
	}
	return withoutPromises(t), nil
}

// withoutPromises returns the type of a value of type t: t itself, unless it's
// a function's, whose parameters then have no effect (see functionValue).
func withoutPromises(t hm.Type) hm.Type {
	fn := fnTypeOf(t)
	if fn == nil {
		return t
	}
	// A copy, whose own effect may be set (see attachParamEffects).
	fn = fn.WithEffect(fn.Effect())
	if rec, ok := fn.Arg().(*RecordType); ok {
		own := rec.Clone().(*RecordType)
		own.Named = rec.Named
		for i, field := range own.Fields {
			pt, _ := field.Value.Type()
			switch pt := pt.(type) {
			case *hm.FunctionType:
				own.Fields[i].Value = hm.NewScheme(nil, pt.WithEffect(nil))
			case hm.NullableFunctionType:
				own.Fields[i].Value = hm.NewScheme(nil, hm.NullableFunctionType{Fn: pt.Fn.WithEffect(nil)})
			}
		}
		fn = fn.WithArg(own)
	}
	if block := fn.Block(); block != nil {
		fn.SetBlock(block.WithEffect(nil))
	}
	if _, nullable := t.(hm.NullableFunctionType); nullable {
		return hm.NullableFunctionType{Fn: fn}
	}
	return fn
}

// Replacing a function. A nested function can be assigned another, and a session
// can redefine one, while calls of it go by what the declared one does with the
// blocks it's passed. (A method can't: see fixed_methods.go.) So what replaces
// it must do no more:
// it has to be a declaration itself, whose parameters require nothing that the
// replaced one's don't.

type replacementKey struct{}

// withReplacement has a function referred to at node, about to be assigned
// over one of type slotType, keep what its declaration says of its parameters.
func withReplacement(ctx context.Context, node Node, slotType hm.Type) context.Context {
	if !slices.ContainsFunc(fnParams(slotType), isDeclaredParam) {
		return ctx
	}
	return context.WithValue(ctx, replacementKey{}, unwrapGrouped(node))
}

// noteReplaced has the solver check that value, of type valueType, may be
// assigned over the function target, of type slotType.
func noteReplaced(ctx context.Context, target, value Node, slotType, valueType hm.Type) {
	if s, ok := ctx.Value(effSolverKey{}).(*effectSolver); ok {
		s.replaced = append(s.replaced, effReplaced{slot: slotType, with: valueType, target: calleeNameOf(target), node: value})
	}
}

// replacementKeeps tells why a function of type with can't replace one of type
// slot, for whose callers its parameters require too much, or is empty. Call it
// once requirements have been propagated.
func replacementKeeps(slot, with hm.Type) string {
	by, slots := fnParams(with), fnParams(slot)
	for i, param := range slots {
		if !isDeclaredParam(param) || effectOf(param).escapeWhy != "" {
			continue
		}
		// Parameters go by position (see relabelFn), except that a session
		// may redefine a function to take more of them.
		matches := by
		if len(by) == len(slots) {
			matches = by[i : i+1]
		}
		for _, match := range matches {
			if match == nil {
				continue
			}
			if _, builtin := match.Effect().(builtinParam); builtin {
				continue
			}
			if !isDeclaredParam(match) {
				return "a function value may keep what it's passed, whichever function it is"
			}
			needs := effectOf(match)
			if needs.escapeWhy != "" {
				return needs.escapeWhy
			}
			if effectOf(param).concurrentWhy == "" && needs.concurrentWhy != "" {
				return needs.concurrentWhy
			}
		}
	}
	return ""
}

// fnParams returns the types of the parameters of a function of type t, its
// trailing block's last: nil for one that isn't a function.
func fnParams(t hm.Type) []*hm.FunctionType {
	fn := fnTypeOf(t)
	if fn == nil {
		return nil
	}
	var params []*hm.FunctionType
	if rec, ok := fn.Arg().(*RecordType); ok {
		for _, field := range rec.Fields {
			pt, _ := field.Value.Type()
			params = append(params, fnTypeOf(pt))
		}
	}
	return append(params, fn.Block())
}

// isDeclaredParam reports whether t is the type of a function-typed parameter
// of a declared function, rather than of a function value.
func isDeclaredParam(t *hm.FunctionType) bool {
	if t == nil {
		return false
	}
	e := effectOf(t)
	return e != nil && e.kind == effParam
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
			}
		}
	}
	s.checkDrops()
	errs := &effErrors{errs: s.errs}
	for _, b := range s.bindings {
		advice := b.advice
		if advice != "" {
			advice = "; " + advice
		}
		row := b.arg.emitRow()
		for _, why := range []string{b.param.escapeWhy, b.param.concurrentWhy} {
			if why == "" {
				continue
			}
			if b.arg.impure() {
				errs.add(b.block, fmt.Sprintf("%s, so this block must not write outer state, but it %s%s", why, b.arg.describeWrites(b.arg.name), advice))
			}
			if len(row) > 0 {
				errs.add(b.block, fmt.Sprintf("%s, so this block may run outside any handler here and must not emit, but it emits %s; handle that inside it%s",
					why, showRow(row), strings.Replace(advice, ";", ", or", 1)))
			}
		}
		if b.param.escapeWhy != "" && b.arg.nonLocal != nil {
			errs.add(b.arg.nonLocal, fmt.Sprintf("%s, so this block may outlive this call and cannot use `%s`%s", b.param.escapeWhy, controlKeyword(b.arg.nonLocal), advice))
		}
	}
	for _, r := range s.replaced {
		if why := replacementKeeps(r.slot, r.with); why != "" {
			errs.add(r.node, fmt.Sprintf("cannot replace `%s` with this function: %s, but callers of `%s` may pass it a block that emits, writes their state or returns from them",
				r.target, why, r.target))
		}
	}
	s.narrow.checkCaptures(s, errs)
	s.top.check(errs)
	s.checkNumericCalls(errs)
	s.checkJSOnly(errs)
	s.checkHostCalls(errs)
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
