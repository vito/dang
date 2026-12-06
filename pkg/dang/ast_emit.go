package dang

import (
	"context"
	"fmt"

	"github.com/vito/dang/v2/pkg/hm"
)

// Emit is `emit value`: it hands value to the nearest dynamically enclosing
// handler for its type, which runs, and then carries on. It evaluates to
// null. Which types a function may emit is tracked by its row (emits.go).
type Emit struct {
	InferredTypeHolder
	Value Node
	Loc   *SourceLocation

	// Key is what handlers dispatch on: the value's type constructor, by
	// identity (see emitKey), set by inference.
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
			if !sameEmitType(t, want) {
				if again, err := e.Value.Infer(withExpectedType(ctx, e.Value, want), env, fresh); err == nil {
					t = again
				}
			}
			if sameEmitType(t, want) {
				// A value whose type arguments are still open (`Cmd("x")`)
				// is emitted as what it goes to.
				t = want
			}
		}
		e.Key = key
		if err := routeDirect(ctx, key, t, e); err != nil {
			return nil, err
		}
		res := hm.NullableTypeVariable{TypeVariable: fresh.Fresh()}
		e.SetInferredType(res)
		return res, nil
	})
}

// emitHandler is a handler installed by `handle` or `collect`, in the
// evaluation frame.
type emitHandler struct {
	parent *emitHandler
	key    *Type
	run    func(Value) error
}

func (e *Emit) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	val, err := EvalNode(ctx, scope, e.Value)
	if err != nil {
		return nil, err
	}
	for h := currentFrame(ctx).handlers; h != nil; h = h.parent {
		if h.key == e.Key {
			if err := h.run(val); err != nil {
				return nil, err
			}
			return NullValue{}, nil
		}
	}
	what := "value"
	if e.Key != nil {
		what = e.Key.String()
	}
	return nil, CreateEvalError(ctx, fmt.Errorf("nothing handles the %s emitted here", what), e)
}

func (e *Emit) Walk(fn func(Node) bool) {
	if !fn(e) {
		return
	}
	e.Value.Walk(fn)
}

// HandleExpr is `operand handle { x: T! => expr, ... }`: while operand runs,
// each value of a handled type emitted in it runs the clause for its type,
// with the value bound, in the scope the handle is written in. The clause's
// value is discarded; the handle's is operand's.
type HandleExpr struct {
	InferredTypeHolder
	Operand Node
	Clauses []*HandleClause
	Loc     *SourceLocation
}

// HandleClause is one clause of a handle: a binding, its type, and what to do
// with each value.
type HandleClause struct {
	Binding *Symbol
	Type    TypeNode
	Expr    Node
	Loc     *SourceLocation

	// Key and MatchType are set by inference: the key the clause handles, and
	// the type its binding has.
	Key       *Type
	MatchType hm.Type
}

func (c *HandleClause) GetSourceLocation() *SourceLocation { return c.Loc }

var _ Node = (*HandleExpr)(nil)
var _ Evaluator = (*HandleExpr)(nil)

func (h *HandleExpr) DeclaredSymbols() []string { return nil }

func (h *HandleExpr) ReferencedSymbols() []string {
	symbols := h.Operand.ReferencedSymbols()
	for _, c := range h.Clauses {
		symbols = append(symbols, c.Type.ReferencedSymbols()...)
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

// inferHandled resolves the types handled by clauses, keyed, and the
// clauses written without type arguments (`c: Cmd =>`), whose types are
// what the handled code emits (see takeOpen).
func inferHandled(ctx context.Context, env hm.Env, fresh hm.Fresher, clauses []*HandleClause) (map[*Type]hm.Type, map[*Type]*HandleClause, error) {
	handles := map[*Type]hm.Type{}
	open := map[*Type]*HandleClause{}
	for _, c := range clauses {
		if generic, ok := bareGenericType(ctx, env, fresh, c.Type); ok {
			key, _ := emitKey(generic)
			if _, dup := handles[key]; dup {
				return nil, nil, NewInferError(fmt.Errorf("%s is handled twice; a handle takes one type per type constructor", key), c)
			}
			handles[key] = nil
			open[key] = c
			c.Key = key
			c.MatchType = nil
			continue
		}
		t, err := c.Type.Infer(ctx, env, fresh)
		if err != nil {
			return nil, nil, NewInferError(err, c)
		}
		t = emitRowType(t)
		key, ok := emitKey(t)
		if !ok {
			return nil, nil, NewInferError(fmt.Errorf("handle clauses take values of a named type, got %s", showEmit(t)), c)
		}
		if _, dup := handles[key]; dup {
			return nil, nil, NewInferError(fmt.Errorf("%s is handled twice; a handle takes one type per type constructor", key), c)
		}
		handles[key] = t
		c.Key = key
		c.MatchType = t
	}
	return handles, open, nil
}

func (h *HandleExpr) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	return WithInferErrorHandling(h, func() (hm.Type, error) {
		if len(h.Clauses) == 0 {
			return nil, NewInferError(fmt.Errorf("handle needs at least one clause, `x: T! => …`"), h)
		}
		handles, open, err := inferHandled(ctx, env, fresh, h.Clauses)
		if err != nil {
			return nil, err
		}
		watch, unwatch := watchHandle(ctx)
		bodyCtx := withEmitScope(ctx, &emitScope{kind: esHandler, handles: handles, open: open, watch: watch})
		t, err := h.Operand.Infer(bodyCtx, env, fresh)
		unwatch()
		if err != nil {
			return nil, err
		}
		for _, c := range h.Clauses {
			if open[c.Key] == c && c.MatchType == nil {
				return nil, NewInferError(fmt.Errorf(
					"the handled code emits no %s, so there's nothing to infer `%s: %s`'s type arguments from; write them (`%s: %s[…]! =>`), or drop the clause",
					c.Key, c.Binding.Name, c.Key, c.Binding.Name, c.Key), c)
			}
		}
		// Clauses run in the handle's own extent: what they emit goes to the
		// handlers around it, and what they write is the enclosing code's,
		// at each emit they take.
		clauseWatch, unwatchClauses := watchHandle(ctx)
		defer unwatchClauses()
		from := enterBranch(ctx)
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
			clauseEnv := env.Clone()
			clauseEnv.Add(c.Binding.Name, hm.NewScheme(nil, c.MatchType))
			// The clause's value is discarded (must_use.go).
			t, err := c.Expr.Infer(withDropped(ctx, c.Expr), clauseEnv, fresh)
			if err != nil {
				return nil, err
			}
			if err := droppedValue(ctx, c.Expr, t); err != nil {
				return nil, err
			}
		}
		unwatchClauses()
		checkClauseWrites(watch, clauseWatch, from, enterBranch(ctx))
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

// pushHandler returns ctx with a handler for key running run.
func pushHandler(ctx context.Context, key *Type, run func(Value) error) context.Context {
	f := deriveFrame(ctx)
	f.handlers = &emitHandler{parent: f.handlers, key: key, run: run}
	return withFrame(ctx, f)
}

func (h *HandleExpr) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	return WithEvalErrorHandling(ctx, h, func() (Value, error) {
		bodyCtx := ctx
		for _, c := range h.Clauses {
			c := c
			bodyCtx = pushHandler(bodyCtx, c.Key, func(v Value) error {
				// Like a rescue arm: an unsealed child scope, so the clause
				// can update enclosing bindings, run where the handle is.
				cs := scope.Derive(false)
				cs.Bind(c.Binding.Name, v, PrivateVisibility)
				_, err := EvalNode(ctx, cs, c.Expr)
				return err
			})
		}
		return EvalNode(bodyCtx, scope, h.Operand)
	})
}

func (h *HandleExpr) Walk(fn func(Node) bool) {
	if !fn(h) {
		return
	}
	h.Operand.Walk(fn)
	for _, c := range h.Clauses {
		c.Expr.Walk(fn)
	}
}

// Collect is `collect T! { body }`: the list of values of type T! emitted
// while body runs, in order.
type Collect struct {
	InferredTypeHolder
	Type  TypeNode
	Block *Block
	Loc   *SourceLocation

	// Key and ElemType are set by inference.
	Key      *Type
	ElemType hm.Type
}

var _ Node = (*Collect)(nil)
var _ Evaluator = (*Collect)(nil)

func (c *Collect) DeclaredSymbols() []string { return nil }

func (c *Collect) ReferencedSymbols() []string {
	return append(c.Type.ReferencedSymbols(), c.Block.ReferencedSymbols()...)
}

func (c *Collect) Body() hm.Expression                { return c }
func (c *Collect) GetSourceLocation() *SourceLocation { return c.Loc }

func (c *Collect) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	return WithInferErrorHandling(c, func() (hm.Type, error) {
		t, err := c.Type.Infer(ctx, env, fresh)
		if err != nil {
			return nil, err
		}
		t = emitRowType(t)
		key, ok := emitKey(t)
		if !ok {
			return nil, NewInferError(fmt.Errorf("collect takes values of a named type, got %s", showEmit(t)), c)
		}
		c.Key = key
		c.ElemType = t
		bodyCtx := withEmitScope(ctx, &emitScope{kind: esHandler, handles: map[*Type]hm.Type{key: t}})
		// The body's value is discarded: collect's is what it emits
		// (must_use.go).
		if _, err := c.Block.Infer(withDropped(bodyCtx, c.Block), env, fresh); err != nil {
			return nil, err
		}
		res := hm.NonNullType{Type: ListType{t}}
		c.SetInferredType(res)
		return res, nil
	})
}

func (c *Collect) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	return WithEvalErrorHandling(ctx, c, func() (Value, error) {
		var out []Value
		bodyCtx := pushHandler(ctx, c.Key, func(v Value) error {
			out = append(out, v)
			return nil
		})
		if _, err := EvalNode(bodyCtx, scope, c.Block); err != nil {
			return nil, err
		}
		if out == nil {
			out = []Value{}
		}
		return ListValue{Elements: out, ElemType: recordedRuntimeType(ctx, c.ElemType)}, nil
	})
}

func (c *Collect) Walk(fn func(Node) bool) {
	if !fn(c) {
		return
	}
	c.Block.Walk(fn)
}
