package dang

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/vito/dang/v2/pkg/hm"
)

// Emit is `emit value`: it hands value to the nearest enclosing handler that
// takes it, which runs, and then carries on. It evaluates to null. What goes
// past a function is up to its row (emits.go).
type Emit struct {
	InferredTypeHolder
	Value Node
	Loc   *SourceLocation

	// Key is the family the value is emitted in (see emitKey), which rows
	// let past, set by inference.
	Key *Type
}

var _ Node = (*Emit)(nil)
var _ Evaluator = (*Emit)(nil)

func (e *Emit) DeclaredSymbols() []string          { return nil }
func (e *Emit) ReferencedSymbols() []string        { return e.Value.ReferencedSymbols() }
func (e *Emit) Body() hm.Expression                { return e }
func (e *Emit) GetSourceLocation() *SourceLocation { return e.Loc }

func (e *Emit) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	return WithInferErrorHandling(e, func() (hm.Type, error) {
		// The value is expected to be what values of its type constructor
		// go to here, once a call's callee says what that is: `emit
		// fetch(q).map { … }.rescuing { … }` going to a Cmd[Msg!] handler
		// maps to a Msg!.
		scope := emitScopeFrom(ctx)
		markInEmit(e.Value)
		valueCtx := withResultHint(ctx, e.Value, func(ret hm.Type) hm.Type {
			key, ok := emitKey(ret)
			if !ok {
				return nil
			}
			return emitTarget(scope, key)
		})
		t, err := e.Value.Infer(valueCtx, env, fresh)
		if err != nil {
			return nil, err
		}
		if _, nonNull := t.(hm.NonNullType); !nonNull {
			return nil, NewInferError(fmt.Errorf("emit needs a non-null value, got %s; check it for null first, or assert it with !", t), e.Value)
		}
		key, ok := emitKey(t)
		if !ok {
			return nil, NewInferError(fmt.Errorf("emit needs a value of a named type, got %s; wrap it in a type of its own, so handlers can tell it apart", t), e.Value)
		}
		// Where the value goes says what its type arguments are, like a
		// declared result does: `emit load(...) { r => Loaded(r) }` going to
		// a Cmd[Msg!] handler is a Cmd[Msg!], not a Cmd[Loaded!].
		if want := emitTarget(emitScopeFrom(ctx), key); want != nil {
			fits := emitFits(t, want)
			if !fits {
				if again, err := e.Value.Infer(withExpectedType(ctx, e.Value, want), env, fresh); err == nil {
					t = again
					fits = emitFits(t, want)
				}
			}
			if fits && !concreteHint(t) {
				// A value whose type arguments are still open (`Cmd("x")`)
				// is emitted as what it goes to.
				t = want
			}
		}
		e.Key = key
		if err := routeDirect(ctx, env, key, t, e); err != nil {
			return nil, err
		}
		res := hm.NullableTypeVariable{TypeVariable: fresh.Fresh()}
		e.SetInferredType(res)
		return res, nil
	})
}

// emitHandler is a handler installed by `handle` in the evaluation frame, or
// the boundary of a function with a row between two.
type emitHandler struct {
	parent *emitHandler
	// take runs the clause val matches, if any, telling whether one did. It
	// returns val, resolved to its concrete type if matching took that.
	take func(val Value) (Value, bool, error)
	// row holds, for a boundary, the families the function lets past.
	row []*Type
}

// emitBoundary returns the handlers that what is emitted within a call of a
// function of type t, made under handlers, may reach: those, for the families
// of its row, and none for anything else.
func emitBoundary(handlers *emitHandler, t *hm.FunctionType) *emitHandler {
	if handlers == nil || t == nil || len(t.Emits()) == 0 {
		return nil
	}
	b := &emitHandler{parent: handlers}
	for _, e := range t.Emits() {
		if key, ok := emitKey(e); ok {
			b.row = append(b.row, key)
		}
	}
	return b
}

// withHandlers returns ctx with handlers in place of those around it.
func withHandlers(ctx context.Context, handlers *emitHandler) context.Context {
	f := deriveFrame(ctx)
	if f.handlers == handlers {
		return ctx
	}
	f.handlers = handlers
	return withFrame(ctx, f)
}

func (e *Emit) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	val, err := EvalNode(ctx, scope, e.Value)
	if err != nil {
		return nil, err
	}
	for h := currentFrame(ctx).handlers; h != nil; h = h.parent {
		if h.take == nil {
			if !slices.Contains(h.row, e.Key) {
				break
			}
			continue
		}
		taken := false
		if val, taken, err = h.take(val); err != nil {
			return nil, err
		}
		if taken {
			break
		}
	}
	return NullValue{}, nil
}

func (e *Emit) Walk(fn func(Node) bool) {
	if !fn(e) {
		return
	}
	e.Value.Walk(fn)
}

// HandleExpr is `operand handle { x: T! => expr, ... }`: while operand runs,
// each value emitted in it runs the first clause whose pattern it matches, as
// a `case` arm would, with the value bound, in the scope the handle is written
// in. One matching none goes on to the handlers further out. The clause's value
// is discarded; the handle's is operand's.
type HandleExpr struct {
	InferredTypeHolder
	Operand Node
	Clauses []*CaseClause
	Loc     *SourceLocation

	// inEmit is set by `emit operand handle { … }`, which emits the handle's
	// value, for messages.
	inEmit bool
}

var _ Node = (*HandleExpr)(nil)
var _ Evaluator = (*HandleExpr)(nil)

// markInEmit marks the handles chained onto the value of an emit, n.
func markInEmit(n Node) {
	switch n := unwrapGrouped(n).(type) {
	case *HandleExpr:
		n.inEmit = true
		markInEmit(n.Operand)
	case *RescueExpr:
		markInEmit(n.Operand)
	}
}

func (h *HandleExpr) DeclaredSymbols() []string { return nil }

func (h *HandleExpr) ReferencedSymbols() []string {
	symbols := h.Operand.ReferencedSymbols()
	for _, c := range h.Clauses {
		symbols = append(symbols, c.patternTypeNode().ReferencedSymbols()...)
		symbols = append(symbols, c.Expr.ReferencedSymbols()...)
	}
	return symbols
}

func (h *HandleExpr) Body() hm.Expression                { return h }
func (h *HandleExpr) GetSourceLocation() *SourceLocation { return h.Loc }

// bareGenericType returns the generic type a clause type names without type
// arguments (`Cmd`, `Cmd!`), if it does.
func bareGenericType(ctx context.Context, env hm.Env, fresh hm.Fresher, n TypeNode) (*Type, bool) {
	if nn, ok := n.(NonNullTypeNode); ok {
		n = nn.Elem
	}
	named, ok := n.(*NamedTypeNode)
	if !ok {
		return nil, false
	}
	t, err := named.resolve(ctx, env, fresh)
	if err != nil {
		return nil, false
	}
	mod, ok := t.(*Type)
	if !ok || !mod.IsGeneric() {
		return nil, false
	}
	return mod, true
}

// inferPatterns resolves what the clauses match, as far as is known before what
// the operand emits is.
func (h *HandleExpr) inferPatterns(ctx context.Context, env hm.Env, fresh hm.Fresher) ([]handlePattern, error) {
	unnamed := func(t hm.Type, c *CaseClause) error {
		return NewInferError(fmt.Errorf("handle clauses take values of a named type, which is all that's emitted, not %s", t), c.patternNode())
	}
	patterns := make([]handlePattern, len(h.Clauses))
	for i, c := range h.Clauses {
		if c.BarePattern {
			return nil, c.barePatternError()
		}
		if generic, ok := bareGenericType(ctx, env, fresh, c.patternTypeNode()); ok {
			if _, ok := emitKey(generic); !ok {
				return nil, unnamed(generic, c)
			}
			patterns[i] = handlePattern{typ: hm.NonNullType{Type: generic}, open: true}
			continue
		}
		t, err := c.patternTypeNode().Infer(ctx, env, fresh)
		if err != nil {
			return nil, WrapInferError(err, c.patternNode())
		}
		if _, ok := emitKey(t); !ok {
			return nil, unnamed(t, c)
		}
		patterns[i] = handlePattern{typ: hm.NonNullType{Type: unwrapNonNull(t)}}
	}
	return patterns, nil
}

// mayMatch reports whether some value of type t may match the pattern.
func (p handlePattern) mayMatch(t hm.Type) bool {
	return typesOverlap(p.typ, t) || p.open && slices.ContainsFunc(patternOperandLeaves(t), func(leaf hm.Type) bool {
		mod, ok := unwrapNonNull(leaf).(*Type)
		return ok && (typeFitsByOrigin(hm.NonNull(leaf), p.typ) || typeFitsByOrigin(p.typ, hm.NonNull(leaf)) || mayHoldOrigin(mod, unwrapNonNull(p.typ).(*Type)))
	})
}

// operandSource is the operand as written, for messages, or `…` when it's long.
func (h *HandleExpr) operandSource() string {
	src := Format(h.Operand)
	if strings.Contains(src, "\n") || len(src) > 40 {
		return "…"
	}
	return src
}

// inferClausePattern resolves the type clause c, for pattern p, matches and
// binds, the way a case's is, on what the operand, a t, emits: emitted, nil
// for nothing. prior holds the clauses before it.
func (h *HandleExpr) inferClausePattern(ctx context.Context, env hm.Env, fresh hm.Fresher, c *CaseClause, p handlePattern, t, emitted hm.Type, prior []*CaseClause) error {
	if emitted == nil || !p.mayMatch(emitted) {
		key, _ := emitKey(p.typ)
		for _, earlier := range prior {
			if k, ok := emitKey(earlier.matchType); ok && k == key {
				return NewInferError(fmt.Errorf("the clause `%s: %s` never runs: a handler has one clause for a generic type, whatever its type arguments, and `%s: %s` is this one's for every %s; handle %s separately, closer in",
					c.Binding, c.patternSource(), earlier.Binding, earlier.patternSource(), showEmit(spelledIn(env, key)), c.patternSource()), c.patternNode())
			}
		}
		what := "nothing"
		if emitted != nil {
			what = "only " + spelledIn(env, emitted).String()
		}
		if h.inEmit && p.mayMatch(t) {
			return NewInferError(fmt.Errorf("the clause `%[1]s: %[2]s` never runs: `emit %[3]s handle { … }` handles what computing `%[3]s` emits, which is %[4]s, and then emits its value; to handle the emit itself, write `(emit %[3]s) handle { %[1]s: %[2]s => … }`",
				c.Binding, c.patternSource(), h.operandSource(), what), c.patternNode())
		}
		row := c.patternSource()
		if p.open {
			// A row says them.
			row = c.PatternName() + "[…]!"
		}
		return NewInferError(fmt.Errorf("the handled code emits %s here, so the clause `%s: %s` never runs: what a function calls emits goes no further unless the function declares it (`emits %s`), and what a block parameter emits goes to the handlers where the block is written",
			what, c.Binding, c.patternSource(), row), c.patternNode())
	}
	if err := (&Case{Clauses: h.Clauses, ofHandler: true}).inferTypePatternClause(ctx, env, fresh, c, emitted, prior); err != nil {
		return err
	}
	return checkClauseReachable(c, nil, prior)
}

func (h *HandleExpr) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	return WithInferErrorHandling(h, func() (hm.Type, error) {
		if len(h.Clauses) == 0 {
			return nil, NewInferError(fmt.Errorf("handle needs at least one clause, `x: T! => …`"), h)
		}
		patterns, err := h.inferPatterns(ctx, env, fresh)
		if err != nil {
			return nil, err
		}
		watch, unwatch := watchHandle(ctx)
		handler := &emitScope{kind: esHandler, patterns: patterns, watch: watch}
		bodyCtx := withEmitScope(ctx, handler)
		dropped := isDropped(ctx, h)
		if dropped {
			bodyCtx = passDropOn(bodyCtx, h, h.Operand)
		}
		t, err := h.Operand.Infer(bodyCtx, env, fresh)
		unwatch()
		if err != nil {
			return nil, err
		}
		if dropped {
			if err := droppedValue(bodyCtx, h.Operand, t); err != nil {
				return nil, err
			}
		}
		emitted := handler.emittedType()
		for i, c := range h.Clauses {
			if err := h.inferClausePattern(ctx, env, fresh, c, patterns[i], t, emitted, h.Clauses[:i]); err != nil {
				return nil, err
			}
		}
		// Clauses run in the handle's own extent: what they emit goes to the
		// handlers around it, and what they write is the enclosing code's,
		// at each emit they take.
		clauseWatch, unwatchClauses := watchHandle(ctx)
		defer unwatchClauses()
		from := enterBranch(ctx)
		var ranges []clauseRange
		for _, c := range h.Clauses {
			if leave := leavesClause(c.Expr); leave != nil {
				kw := "return"
				switch leave.(type) {
				case *Break:
					kw = "break"
				case *Continue:
					kw = "continue"
				}
				return nil, NewInferError(fmt.Errorf("a handle clause runs in the middle of the code that emitted, which carries on afterwards, so it can't `%s`", kw), leave)
			}
			clause := clauseRange{typ: c.matchType, tickRange: tickRange{from: enterBranch(ctx)}}
			clauseEnv := env.Clone()
			clauseEnv.Add(c.Binding, hm.NewScheme(nil, c.matchType))
			// The clause's value is discarded (must_use.go).
			clauseCtx := withDropped(ctx, c.Expr)
			t, err := c.Expr.Infer(clauseCtx, clauseEnv, fresh)
			if err != nil {
				return nil, err
			}
			if err := droppedValue(clauseCtx, c.Expr, t); err != nil {
				return nil, err
			}
			clause.to = enterBranch(ctx)
			ranges = append(ranges, clause)
		}
		unwatchClauses()
		relayEmits(watch, ranges)
		checkClauseWrites(watch, clauseWatch, from, ranges)
		h.SetInferredType(t)
		return t, nil
	})
}

// leavesClause returns a `return`, `break` or `continue` in a handle clause
// that would leave it: a return anywhere outside a nested function, or a
// break or continue outside a block in it.
func leavesClause(n Node) Node {
	var found Node
	var walk func(n Node, inBlock bool)
	walk = func(n Node, inBlock bool) {
		n.Walk(func(m Node) bool {
			if found != nil {
				return false
			}
			switch x := m.(type) {
			case *FunDecl:
				return false
			case *BlockArg:
				if m != n {
					walk(x, true)
					return false
				}
			case *Return:
				found = x
				return false
			case *Break, *Continue:
				if !inBlock {
					found = x
					return false
				}
			}
			return true
		})
	}
	walk(n, false)
	return found
}

func (h *HandleExpr) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	return WithEvalErrorHandling(ctx, h, func() (Value, error) {
		outer := currentFrame(ctx).handlers
		take := func(val Value) (Value, bool, error) { return h.take(ctx, scope, val) }
		return EvalNode(withHandlers(ctx, &emitHandler{parent: outer, take: take}), scope, h.Operand)
	})
}

// take runs the first clause that val, emitted in the operand, matches, where
// the handle is: in ctx and scope.
func (h *HandleExpr) take(ctx context.Context, scope ValueScope, val Value) (Value, bool, error) {
	clauses := h.Clauses
	var unresolved *GraphQLValue
	if g, ok := val.(GraphQLValue); ok && g.isAbstract() {
		// As for a case's operand, the value's concrete type decides. But a
		// case's patterns all match its operand's type; only those that may
		// match this value's are worth asking the server for it.
		clauses = nil
		mod := valueModule(g)
		for _, c := range h.Clauses {
			if mod == nil || mayTake(c.matchType, hm.NonNullType{Type: mod}) {
				clauses = append(clauses, c)
			}
		}
		patterns := &Case{Clauses: clauses}
		if patterns.needsConcreteType(g) {
			resolved, err := g.resolveObject(ctx, "the concrete type of "+g.Name)
			if err != nil {
				return nil, false, err
			}
			val = resolved
		} else if g.IsMutation {
			unresolved = &g
		}
	}
	for _, c := range clauses {
		if c.matches(ctx, val, false) {
			// Like a rescue arm: an unsealed child scope, so the clause can
			// update enclosing bindings.
			cs := scope.Derive(false)
			cs.Bind(c.Binding, val, PrivateVisibility)
			_, err := EvalNode(ctx, cs, c.Expr)
			return val, true, err
		}
		if unresolved != nil {
			return nil, false, CreateEvalError(ctx, (&Case{Clauses: clauses}).unresolvedMutationPatternError(*unresolved, c), c)
		}
	}
	return val, false, nil
}

func (h *HandleExpr) Walk(fn func(Node) bool) {
	if !fn(h) {
		return
	}
	h.Operand.Walk(fn)
	for _, c := range h.Clauses {
		if c.TypePattern != nil && c.PatternBase == nil {
			// Not for a qualified pattern: see Case.Walk.
			fn(c.TypePattern)
		}
		c.Expr.Walk(fn)
	}
}
