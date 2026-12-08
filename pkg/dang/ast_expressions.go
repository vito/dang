package dang

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/Khan/genqlient/graphql"
	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/gqlerror"
	"github.com/vito/dang/v2/pkg/hm"
	"github.com/vito/dang/v2/pkg/introspection"
	"github.com/vito/dang/v2/pkg/querybuilder"
)

// Grouped represents a parenthesized expression - used to preserve explicit grouping
type Grouped struct {
	InferredTypeHolder
	Expr Node
	Loc  *SourceLocation
}

var _ Node = (*Grouped)(nil)
var _ Evaluator = (*Grouped)(nil)

func (g *Grouped) DeclaredSymbols() []string {
	return g.Expr.DeclaredSymbols()
}

func (g *Grouped) ReferencedSymbols() []string {
	return g.Expr.ReferencedSymbols()
}

func (g *Grouped) Body() hm.Expression { return g.Expr }

func (g *Grouped) GetSourceLocation() *SourceLocation { return g.Loc }

func (g *Grouped) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	t, err := g.Expr.Infer(ctx, env, fresh)
	if err != nil {
		return nil, err
	}
	g.SetInferredType(t)
	return t, nil
}

func (g *Grouped) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	return EvalNode(ctx, scope, g.Expr)
}

func (g *Grouped) Walk(fn func(Node) bool) {
	if fn(g) {
		g.Expr.Walk(fn)
	}
}

// FunCall represents a function call expression
type FunCall struct {
	InferredTypeHolder
	Fun      Node
	Args     Record
	BlockArg *BlockArg // Optional block argument for bidirectional inference
	Loc      *SourceLocation

	// selectedThrough marks a call whose result is immediately selected from
	// (`.field`, `.method(...)` or `.{{ }}`), which defers the null probe of
	// GraphQL object fields to whatever runs the chain. See markSelectedThrough.
	selectedThrough bool

	// chainAssert is the `!` asserting where the call ends a mutation's
	// chain (see NonNullAssert.chained).
	chainAssert *NonNullAssert

	callSite

	// implicit is the plan of the query the call describes, when it is an
	// implicit query block (see implicit_query.go).
	implicit *queryPlan

	// blockKey names the callee's trailing block when the call passes it
	// by name, among Args, rather than after its parentheses (see
	// findBlockByName). Evaluation hands that argument over as the block.
	blockKey string
}

var _ Node = (*FunCall)(nil)
var _ Evaluator = (*FunCall)(nil)

func (c *FunCall) DeclaredSymbols() []string {
	return nil // Function calls don't declare anything
}

func (c *FunCall) ReferencedSymbols() []string {
	var symbols []string

	// Add symbols from the function being called
	symbols = append(symbols, c.Fun.ReferencedSymbols()...)

	// Add symbols from arguments
	for _, arg := range c.Args {
		symbols = append(symbols, arg.Value.ReferencedSymbols()...)
	}

	// Add symbols from block arg if present
	if c.BlockArg != nil {
		symbols = append(symbols, c.BlockArg.ReferencedSymbols()...)
	}

	return symbols
}

func (c *FunCall) Body() hm.Expression { return c.Fun }

func (c *FunCall) GetSourceLocation() *SourceLocation { return c.Loc }

func (c *FunCall) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	return WithInferErrorHandling(c, func() (hm.Type, error) {
		c.implicit = nil
		// The callee is a call position: a function value here does not escape.
		markCalled(c.Fun)
		funCtx := withAllowedFn(ctx, unwrapGrouped(c.Fun))
		if sel, ok := c.Fun.(*Select); ok {
			// What's expected of a method returning its receiver's type
			// is expected of the receiver.
			funCtx = withReceiverHint(funCtx, c, sel)
		}
		fun, err := c.Fun.Infer(funCtx, env, fresh)
		if err != nil {
			return nil, err
		}
		// A call of a GraphQL field may be a query, or part of one, and its
		// arguments then are the query's (see implicit_query.go).
		gql := readsGraphQL(c.Fun)
		outer := ctx
		if gql && describesGraphQL(ctx) {
			ctx = withinQueryBlock(ctx)
		}

		// A function read through a nullable receiver (`t.foo(...)`) calls
		// through null propagation: the call is null when t is. Any other
		// possibly-null function can't be called.
		if nfn, ok := fun.(hm.NullableFunctionType); ok {
			if sel, isSel := c.Fun.(*Select); isSel && sel.NullableReceiver {
				fun = nfn.Fn
			} else {
				return nil, NewInferError(nullableCalleeError(c.Fun, nfn), c.Fun)
			}
		}

		switch ft := fun.(type) {
		case *hm.FunctionType:
			absorbCall(ctx, effectOf(ft), c, calleeNameOf(c.Fun))
			t, err := c.inferFunctionType(ctx, env, fresh, ft)
			if err != nil {
				return nil, err
			}

			c.noteNumeric(ctx, env, c, c.Fun, ft)

			// If the function came from a nullable receiver (e.g. t.foo()
			// where t is nullable), taint the return type as nullable too.
			if sel, ok := c.Fun.(*Select); ok && sel.NullableReceiver {
				if nnType, ok := t.(hm.NonNullType); ok {
					t = nnType.Type
				}
			}

			ends := gql && (!c.selectedThrough || isGraphQLData(t))
			c.chainAssert = nil
			own := t
			if ends {
				t, c.chainAssert = endChain(c, t)
			}
			c.SetInferredType(t)
			if gql {
				// A script checks the object itself (own), and the chain's
				// end asserts it; the web target makes a query of it.
				implicit, qt, err := inferImplicitQuery(outer, env, c, own, c.selectedThrough)
				if err != nil {
					return nil, err
				}
				if c.implicit = implicit; implicit != nil {
					t, c.chainAssert = qt, nil
				}
			}
			return t, nil
		default:
			if union, ok := fun.(*hm.UnionType); ok && allFunctionTypes(union.Options) {
				// Function types only merge when one fits the other, parameter
				// names included, since calls may name arguments.
				return nil, fmt.Errorf("cannot call a value that may be any of the functions %s: their signatures differ (parameter names count, since calls may name arguments)", fun)
			}
			return nil, notCallableError(c.Fun, fun)
		}
	})
}

// dataReaderOf is the verb of the builtin that reads any value as data
// callee names (see dataReaders), or "".
func dataReaderOf(callee Node) string {
	switch f := unwrapGrouped(callee).(type) {
	case *Symbol:
		return f.readsData
	case *Select:
		return f.readsData
	}
	return ""
}

func allFunctionTypes(ts []hm.Type) bool {
	for _, t := range ts {
		if nn, ok := t.(hm.NonNullType); ok {
			t = nn.Type
		}
		if _, ok := t.(*hm.FunctionType); !ok {
			return false
		}
	}
	return len(ts) > 0
}

// nullableCalleeError reports a call of a function value that may be null.
func nullableCalleeError(callee Node, t hm.NullableFunctionType) error {
	name := strings.TrimSpace(Format(callee))
	advice := "bind it to a local with let and check that for null, or assert it with ! (`…!(…)`)"
	if _, isSym := unwrapGrouped(callee).(*Symbol); isSym {
		advice = fmt.Sprintf("check it for null first (`if (%s != null) { … }`), or assert it with ! (`%s!(…)`)", name, name)
	}
	return fmt.Errorf("cannot call %s: it may be null (%s); %s", name, t, advice)
}

// notCallableError reports a call of a value that is not a function.
func notCallableError(callee Node, t hm.Type) error {
	name := strings.TrimSpace(Format(callee))
	if strings.Contains(name, "\n") || len(name) > 40 {
		return fmt.Errorf("cannot call a value of type %s: it is not a function", t)
	}
	return fmt.Errorf("cannot call %s: it has type %s, which is not a function", name, t)
}

// inferFunctionType handles type inference for FunctionType calls.
//
// Where a type is expected of the call's result, the callee's type
// parameters it fixes are first pinned by it (pinToExpected), so the
// arguments are checked as that result requires: `click[m](msg: m):
// Handler[m]!` where a Handler[Msg!]! is expected takes an Add as a Msg!,
// rather than making a Handler[Add!]. That is a hint only: when one of the
// call's own checks fails with the pinned signature (an argument not
// fitting its parameter, the block's result not fitting), it is checked
// again as if nothing were expected. A failure inside an argument or the
// block's body is reported as found, in terms of the pinned types: the
// call couldn't have fit the type expected of it anyway (see
// pinToExpected).
func (c *FunCall) inferFunctionType(ctx context.Context, env hm.Env, fresh hm.Fresher, ft *hm.FunctionType) (hm.Type, error) {
	ft = instantiateCallee(ft)
	if pinned := c.pinToExpected(ctx, ft); pinned != nil {
		args := slices.Clone(c.Args)
		t, retry, err := c.inferCall(ctx, env, fresh, pinned, ft)
		if err == nil || !retry {
			return t, err
		}
		c.Args = args
	}
	t, _, err := c.inferCall(ctx, env, fresh, ft, nil)
	return t, err
}

// pinToExpected returns ft with the type variables of its own that the
// type expected of the call binds in its result, or nil when there are none.
//
// Only variables the result holds as a generic type's arguments are pinned
// (`m` in `Handler[m]!`, not `a` in a bare `a`): arguments are invariant,
// so a result fits the type expected only when those variables are exactly
// what it binds them to, and checking the arguments with them pinned
// rejects nothing that checking them unpinned would then accept. A bare
// `a` may be any subtype of what is expected (`unbox(Box(Toggle(1)))` as a
// Msg!), so it is left to the arguments.
func (c *FunCall) pinToExpected(ctx context.Context, ft *hm.FunctionType) *hm.FunctionType {
	pinned := c.pinResultToExpected(ctx, ft)
	// Where the callee's declared emits go pins their type arguments the
	// same way: `forward(cmd)` inside a Cmd[Msg!] handler forwards a
	// Cmd[Msg!].
	if row := ft.Emits(); row != nil {
		base := ft
		if pinned != nil {
			base = pinned
		}
		pin := hm.NewSubs()
		for _, t := range base.Emits() {
			key, ok := emitKey(t)
			if !ok {
				continue
			}
			want := emitTarget(emitScopeFrom(ctx), key)
			if want == nil {
				continue
			}
			subs, err := hm.AssignableUncommitted(emitRowType(t), want)
			if err != nil {
				continue
			}
			for _, s := range subs.Iter() {
				if !s.Tv.IsRigid() && !s.Tv.IsWeak() && concreteHint(s.T) {
					pin.Add(s.Tv, s.T)
				}
			}
		}
		if len(pin) > 0 {
			return base.Apply(pin).(*hm.FunctionType)
		}
	}
	return pinned
}

// pinResultToExpected is pinToExpected for the type expected of the call's
// result.
func (c *FunCall) pinResultToExpected(ctx context.Context, ft *hm.FunctionType) *hm.FunctionType {
	ret := ft.Ret(false)
	if sel, ok := c.Fun.(*Select); ok && sel.NullableReceiver {
		// The call's result is null when the receiver is.
		ret, _ = stripNonNull(ret)
	}
	want := expectedResultOf(ctx, c, ret)
	if !concreteHint(want) {
		return nil
	}
	own := hm.TypeVarSet{}
	for tv := range typeArgVars(ret) {
		if !tv.IsRigid() && !tv.IsWeak() {
			own[tv] = true
		}
	}
	if len(own) == 0 {
		return nil
	}
	subs, err := hm.AssignableUncommitted(ret, want)
	if err != nil {
		return nil
	}
	pin := hm.NewSubs()
	for _, s := range subs.Iter() {
		if own[s.Tv] && concreteHint(s.T) {
			pin.Add(s.Tv, s.T)
		}
	}
	if len(pin) == 0 {
		return nil
	}
	return ft.Apply(pin).(*hm.FunctionType)
}

// inferCall checks the call against ft. With unpinned, ft is the callee
// pinned by an expected result (pinToExpected) and unpinned the callee
// without, and retry reports a failure the pinning may be to blame for:
// one of the call's own checks, rather than the inference of an argument.
//
// Only the call's own checks count: an argument's own inference failing
// within it is reported as it is, so a mistake deep in nested calls is
// found once, not once per enclosing call's retry.
func (c *FunCall) inferCall(ctx context.Context, env hm.Env, fresh hm.Fresher, ft, unpinned *hm.FunctionType) (_ hm.Type, retry bool, _ error) {
	pin := callPin{pinned: unpinned != nil}
	t, err := c.inferCallChecked(ctx, env, fresh, ft, &pin)
	return t, pin.retry, err
}

// blockResultHint returns what the type expected of the call says of its
// block's result, when the block's result type is still unknown there: with
// `map[b](&f(x: a): b): [b]!` where a [Node[Msg!]!]! is expected, a
// Node[Msg!]!. The block's result is not required to be that (b is any
// subtype of it); it is only handed down as the type expected of the
// block's body, for what it decides there (see expected_type.go).
func (c *FunCall) blockResultHint(ctx context.Context, ft *hm.FunctionType) hm.Type {
	block := ft.Block()
	if block == nil || concreteHint(block.Ret(false)) {
		return nil
	}
	ret := ft.Ret(false)
	if sel, ok := c.Fun.(*Select); ok && sel.NullableReceiver {
		ret, _ = stripNonNull(ret)
	}
	want := expectedResultOf(ctx, c, ret)
	if !concreteHint(want) {
		return nil
	}
	subs, err := hm.AssignableUncommitted(ret, want)
	if err != nil {
		return nil
	}
	// A variable the result holds as a generic type's argument is what the
	// expected type binds it to; one it holds covariantly (map's b in
	// [b]!) is only bounded by it, which says what the block's result is
	// expected to be only when the result is that variable: a Box[b] is no
	// Box of the bound.
	keep := typeArgVars(ret)
	blockRet, _ := stripNonNull(block.Ret(false))
	if tv, ok := blockRet.(hm.TypeVariable); ok {
		keep[tv] = true
	}
	hintSubs := hm.NewSubs()
	for _, s := range subs.Iter() {
		if keep[s.Tv] {
			hintSubs.Add(s.Tv, s.T)
		}
	}
	hint := block.Ret(false).Apply(hintSubs).(hm.Type)
	if !concreteHint(hint) {
		return nil
	}
	return hint
}

// callPin tracks a call checked with its callee pinned by an expected
// result (see inferCall).
type callPin struct {
	pinned bool
	retry  bool
}

// fail marks err, from one of the call's own checks, as one a pinned
// signature may be to blame for.
func (p *callPin) fail(err error) error {
	if p.pinned {
		p.retry = true
	}
	return err
}

func (c *FunCall) inferCallChecked(ctx context.Context, env hm.Env, fresh hm.Fresher, ft *hm.FunctionType, pin *callPin) (hm.Type, error) {
	// Handle positional argument mapping for type inference
	argMapping, err := c.mapArgumentsForInference(ft)
	if err != nil {
		return nil, err
	}

	// Resolve positional argument keys so downstream consumers (e.g. GraphQL
	// query building in ObjectSelection) can read them off arg.Key directly.
	for i := range c.Args {
		if c.Args[i].Positional && c.Args[i].Key == "" {
			if mapped, ok := argMapping[i]; ok {
				c.Args[i].Key = mapped
			}
		}
	}

	// Type check each argument first, collecting substitutions from unifying
	// actual argument types with expected parameter types. We merge the
	// substitutions without applying them eagerly so repeated type variables are
	// inferred from all arguments order-independently (e.g. (Int!, null) for
	// (a, a) becomes Int). The final substitutions are then available before we
	// infer a block arg, which may depend on those type variables.
	var argSubs hm.Subs
	if err := c.findBlockByName(ft); err != nil {
		return nil, err
	}
	argRecord, err := c.argRecordOf(ft)
	if err != nil {
		return nil, err
	}
	// Blocks passed for named block parameters are checked after the other
	// arguments, as the trailing block is, against the signature those
	// pinned.
	var namedBlocks []int
	var callbacks []callbackEffect
	var fits []argFit
	var joinErr error
	for i, arg := range c.Args {
		k := c.getArgumentKey(arg, argMapping, i)
		if block, err := c.namedBlockArg(arg.Value, argRecord, k); err != nil {
			return nil, err
		} else if block != nil {
			c.Args[i].Value = block
			namedBlocks = append(namedBlocks, i)
			continue
		}
		coerced, argType, subs, misfit, err := c.checkArgumentTypeWithSubs(ctx, env, fresh, ft, arg.Value, argRecord, k)
		if err != nil {
			err = fmt.Errorf("argument %q: %w", k, err)
			if misfit {
				err = pin.fail(err)
			}
			return nil, err
		}
		if eff := effectOf(argType); eff != nil {
			callbacks = append(callbacks, callbackEffect{key: k, eff: eff})
		}
		if scheme, has := argRecord.SchemeOf(k); has {
			paramType, _ := scheme.Type()
			effectArg(ctx, calleeNameOf(c.Fun), paramType, argType, arg.Value)
			co, _ := coerced.(*Coerce)
			fits = append(fits, argFit{key: k, value: uncoerced(arg.Value), have: argType, want: paramType, coerce: co, subs: subs})
		}
		if verb := dataReaderOf(c.Fun); verb != "" {
			if err := opaqueRead(ctx, verb, argType, arg.Value); err != nil {
				return nil, err
			}
		}
		c.Args[i].Value = coerced
		if subs != nil && joinErr == nil {
			if argSubs == nil {
				argSubs = subs
			} else if joined, err := argSubs.Compose(subs); err != nil {
				joinErr = NewInferError(err, arg.Value)
			} else {
				argSubs = joined
			}
		}
	}

	// Merging widens a variable two arguments bind differently to a common
	// supertype, which only an argument producing into the variable takes:
	// every argument must fit the signature the arguments make together
	// (see settleArgs). Two that have no common supertype may still have a
	// common subtype both take (a function of Animals and one of Pets).
	if joinErr != nil {
		solved, misfit := solveArgs(fits)
		if misfit != nil {
			solved, misfit = reinferMisfits(ctx, env, fresh, fits, misfit, nil)
		}
		if misfit != nil {
			return nil, pin.fail(joinErr)
		}
		argSubs = solved
	} else if len(argSubs) > 0 {
		settled, misfit := settleArgs(fits, argSubs)
		if misfit != nil {
			settled, misfit = reinferMisfits(ctx, env, fresh, fits, misfit, argSubs)
		}
		if misfit != nil {
			return nil, pin.fail(misfit.inferError())
		}
		argSubs = settled
	}

	// Required arguments are judged once the given arguments have pinned the
	// signature's variables, but before omitted ones make theirs nullable:
	// with `choose(x: a, y: a)`, `choose(1)` misses an Int!.
	signature := ft
	if argSubs != nil {
		signature = ft.Apply(argSubs).(*hm.FunctionType)
	}

	// An omitted argument is null or its default; see omittedParamSubs.
	omittedSubs, err := c.omittedArgSubs(argRecord, argMapping)
	if err != nil {
		return nil, pin.fail(err)
	}
	if omittedSubs != nil {
		if argSubs == nil {
			argSubs = omittedSubs
		} else if argSubs, err = c.composeOmitted(fits, argSubs, omittedSubs, argRecord, argMapping, signature); err != nil {
			return nil, pin.fail(err)
		}
	}
	// Merging the arguments' constraints may pin weak variables (the
	// element type of a `let xs = []`) that no one argument did.
	if err := hm.CommitWeak(argSubs); err != nil {
		return nil, pin.fail(NewInferError(err, c))
	}

	// Apply argument substitutions to the function type before inferring the
	// block arg, so that type variables resolved from arguments (like 'b' from
	// reduce's initial arg) are concrete in the block's expected param types.
	if argSubs != nil {
		ft = ft.Apply(argSubs).(*hm.FunctionType)
		// Blocks passed by name see those too.
		if argRecord, err = c.argRecordOf(ft); err != nil {
			return nil, err
		}
	}

	// Handle block arg if present (needs special bidirectional inference).
	// The block body sees this call as its break target, as do the blocks
	// passed for named block parameters.
	var blockArgSubs hm.Subs
	var blockBreakTarget *InferControlTarget
	if len(namedBlocks) > 0 {
		blockBreakTarget = NewInferControlTarget(BlockCallFrame)
		blockCtx := contextWithInferBreakTarget(ctx, blockBreakTarget)
		for _, i := range namedBlocks {
			k := c.getArgumentKey(c.Args[i], argMapping, i)
			block := c.Args[i].Value.(*BlockArg)
			subs, misfit, err := c.inferNamedBlockArg(blockCtx, env, fresh, ft, block, argRecord, k)
			if err != nil {
				err = fmt.Errorf("argument %q: %w", k, err)
				if misfit {
					err = pin.fail(err)
				}
				return nil, err
			}
			callbacks = append(callbacks, callbackEffect{key: k, eff: block.effect})
			if subs != nil {
				ft = ft.Apply(subs).(*hm.FunctionType)
				if argRecord, err = c.argRecordOf(ft); err != nil {
					return nil, err
				}
				if blockArgSubs == nil {
					blockArgSubs = subs
				} else if blockArgSubs, err = blockArgSubs.Compose(subs); err != nil {
					return nil, pin.fail(NewInferError(err, c.Args[i].Value))
				}
			}
		}
	}
	if c.BlockArg != nil {
		// A block is checked once but may run many times, each run seeing
		// what the last one left through its parameters (reduce's
		// accumulator, say): the unknowns of its parameters' types are one
		// type for all runs, which the block's uses pin down, not a type
		// for each use. (Its result alone carries nothing back.)
		if block := ft.Block(); block != nil {
			own := hm.NewSubs()
			weakenVars(ctx, block.Arg(), own, &c.weakCells, nil)
			if len(own) > 0 {
				ft = ft.Apply(own).(*hm.FunctionType)
			}
		}
		if blockBreakTarget == nil {
			blockBreakTarget = NewInferControlTarget(BlockCallFrame)
		}
		blockCtx := contextWithInferBreakTarget(ctx, blockBreakTarget)
		c.BlockArg.resultHint = c.blockResultHint(ctx, ft)
		subs, misfit, err := c.inferBlockArg(blockCtx, env, fresh, ft)
		if err != nil {
			if ft.Block() != nil {
				c.hintNamedBlocks(err, argRecord)
			}
			err = fmt.Errorf("block argument: %w", err)
			if misfit {
				err = pin.fail(err)
			}
			return nil, err
		}
		if blockArgSubs == nil {
			blockArgSubs = subs
		} else if subs != nil {
			if blockArgSubs, err = blockArgSubs.Compose(subs); err != nil {
				return nil, pin.fail(NewInferError(err, c.BlockArg))
			}
		}
		if ft.Block() != nil && c.BlockArg.Inferred != nil {
			effectArg(ctx, calleeNameOf(c.Fun), ft.Block(), c.BlockArg.Inferred, c.BlockArg)
			callbacks = append(callbacks, callbackEffect{key: argRecord.Trailing, eff: c.BlockArg.effect})
		}
	}
	if len(callbacks) > 1 {
		checkSiblingCallbacks(ctx, callbacks)
	}

	// Check that all required arguments are provided
	err = c.validateRequiredArgumentsInInfer(signature)
	if err != nil {
		return nil, pin.fail(err)
	}

	// Check that a block arg is provided if the function requires one (has
	// no default block)
	if ft.RequiresBlock() && c.BlockArg == nil && c.blockKey == "" {
		return nil, NewInferError(fmt.Errorf("function requires a block argument"), c)
	}

	// Keep the whole signature, before a break or nullable receiver
	// changes the expression's result but not the call itself.
	if blockArgSubs != nil {
		ft = ft.Apply(blockArgSubs).(*hm.FunctionType)
	}
	absorbEmits(ctx, ft, c, emitCalleeName(c.Fun))
	open := c.recordCall(ft)
	// A function passed for a parameter and the parameter need not have
	// the same type. Keep what checking the whole call decided of both: a
	// pair(a, a) passed for (String!, String) takes two nullable Strings.
	settled := func(t hm.Type) hm.Type {
		t, _ = applyTouched(t, argSubs)
		t, _ = applyTouched(t, blockArgSubs)
		t, _ = applyTouched(t, open)
		return t
	}
	for _, fit := range fits {
		if fit.coerce == nil || !holdsFnType(fit.have) {
			continue
		}
		have := settled(fit.have)
		handsOff(fit.coerce, have, settled(fit.want))
		// The slot itself might have no numeric bound. Check the
		// implementation at the handoff while it is still visible.
		if fn := fnTypeOf(fit.have); fn != nil && fnTypeOf(fit.want) != nil {
			callback := callSite{checked: fnTypeOf(have)}
			callback.noteNumeric(ctx, env, fit.value, fit.value, fn)
		}
	}
	retType := c.checked.ReturnType()
	if blockBreakTarget != nil {
		for _, i := range namedBlocks {
			retType = mergeCallBreakTypes(retType, c.Args[i].Value.(*BlockArg).BodyNode, blockBreakTarget, blockArgSubs, fresh)
		}
		if c.BlockArg != nil {
			retType = mergeCallBreakTypes(retType, c.BlockArg.BodyNode, blockBreakTarget, blockArgSubs, fresh)
		}
	}
	return retType, nil
}

// namedBlockArg returns the block value passes for the parameter key, when
// it is one, or nil: a block with parameters (`{ v => ... }`), which only a
// named block parameter takes, or one without, which is a block for such a
// parameter and an expression run in place for any other.
func (c *FunCall) namedBlockArg(value Node, rec *RecordType, key string) (*BlockArg, error) {
	var paramType hm.Type
	if scheme, ok := rec.SchemeOf(key); ok {
		paramType, _ = scheme.Type()
	}
	takesBlock := rec.Blocks[key] && paramType != nil && fnTypeOf(paramType) != nil
	switch v := uncoerced(value).(type) {
	case *BlockArg:
		if !takesBlock && paramType != nil {
			return nil, NewInferError(fmt.Errorf(
				"argument %q of %s is a %s, not a block parameter, so it can't take a block with parameters",
				key, calleeOrFunction(c.Fun), paramType), v)
		}
		if paramType == nil {
			// An unknown name: reported as one.
			return nil, nil
		}
		return v, nil
	case *Block:
		if !takesBlock {
			return nil, nil
		}
		return &BlockArg{BodyNode: v, Loc: v.Loc}, nil
	}
	return nil, nil
}

// findBlockByName records in c.blockKey whether the call passes the trailing
// block of ft, its callee, by name. It may pass it either way, by name or
// after the parentheses, but not both.
func (c *FunCall) findBlockByName(ft *hm.FunctionType) error {
	c.blockKey = ""
	rec, ok := ft.Arg().(*RecordType)
	if !ok || rec.Trailing == "" || ft.Block() == nil {
		return nil
	}
	for _, arg := range c.Args {
		if arg.Positional || arg.Key != rec.Trailing {
			continue
		}
		if c.BlockArg != nil {
			return NewInferError(fmt.Errorf(
				"%s takes its last block parameter, %s, by name or after the call, not both",
				calleeOrFunction(c.Fun), rec.Trailing), c.BlockArg)
		}
		c.blockKey = rec.Trailing
	}
	return nil
}

// argRecordOf returns the record of the parameters of ft, the callee, that
// the call's arguments are checked against: with the trailing block as one
// more named block parameter when the call passes it by name. It is
// optional, so may be null, when the callee has a default for it.
func (c *FunCall) argRecordOf(ft *hm.FunctionType) (*RecordType, error) {
	rec, ok := ft.Arg().(*RecordType)
	if !ok {
		return nil, fmt.Errorf("internal error: expected a record type for the arguments of %s, got %T", calleeNameOf(c.Fun), ft.Arg())
	}
	if c.blockKey == "" || ft.Block() == nil {
		return rec, nil
	}
	var block hm.Type = ft.Block()
	if ft.BlockOptional() {
		block = hm.MakeNullable(block)
	}
	ext := rec.Clone().(*RecordType)
	ext.Named = rec.Named
	ext.Fields = append(ext.Fields, Keyed[*hm.Scheme]{Key: c.blockKey, Value: hm.NewScheme(nil, block)})
	ext.Blocks = maps.Clone(rec.Blocks)
	if ext.Blocks == nil {
		ext.Blocks = map[string]bool{}
	}
	ext.Blocks[c.blockKey] = true
	return ext, nil
}

// calleeOrFunction names the function a call calls, for messages, or says
// "the function".
func calleeOrFunction(fun Node) string {
	if name := calleeDisplayName(fun); name != "" {
		return name
	}
	return "the function"
}

// hintNamedBlocks adds to err, the trailing block not fitting the callee's
// trailing block, that the callee's other block parameters, in rec, are
// passed by name: a block meant for one of them doesn't go after the call.
func (c *FunCall) hintNamedBlocks(err error, rec *RecordType) {
	var ie *InferError
	if !errors.As(err, &ie) || ie.Node != c.BlockArg ||
		len(c.BlockArg.Args) <= len(c.BlockArg.ExpectedParamTypes) {
		// Only a block with more parameters than the trailing block
		// takes looks meant for another block parameter.
		return
	}
	var named []string
	for _, f := range rec.Fields {
		if rec.Blocks[f.Key] {
			named = append(named, f.Key)
		}
	}
	switch len(named) {
	case 0:
		return
	case 1:
		ie.Inner = fmt.Errorf("%w; the block after the call is for the last block parameter, and &%s is passed by name: %s: { ... }",
			ie.Inner, named[0], named[0])
	default:
		ie.Inner = fmt.Errorf("%w; the block after the call is for the last block parameter, and the others are passed by name, like %s: { ... }",
			ie.Inner, named[0])
	}
}

// inferNamedBlockArg checks block, passed for the named block parameter
// key, as inferBlockArg does the trailing block.
func (c *FunCall) inferNamedBlockArg(ctx context.Context, env hm.Env, fresh hm.Fresher, ft *hm.FunctionType, block *BlockArg, rec *RecordType, key string) (_ hm.Subs, misfit bool, _ error) {
	scheme, _ := rec.SchemeOf(key)
	paramType, _ := scheme.Type()
	want := fnTypeOf(paramType)
	// The block's own unknowns are one type for all its runs (see the
	// trailing block's in inferCallChecked).
	own := hm.NewSubs()
	weakenVars(ctx, want.Arg(), own, &c.weakCells, nil)
	if len(own) > 0 {
		want = want.Apply(own).(*hm.FunctionType)
		paramType = paramType.Apply(own).(hm.Type)
	}
	if err := block.expect(want); err != nil {
		return nil, false, err
	}
	block.toDang = effectOf(ft) != nil
	if key == c.blockKey {
		// The trailing block, by name: checked as after the call (see
		// inferCallChecked and inferBlockArg).
		block.resultHint = c.blockResultHint(ctx, ft)
		if dropsBlockResult(ft) {
			ctx = withDropped(ctx, block.BodyNode)
		}
	}
	have, err := block.Infer(ctx, env, fresh)
	if err != nil {
		return nil, block.resultMisfit, err
	}
	subs, err := hm.Assignable(have, want)
	if err != nil {
		return nil, true, NewInferError(
			boundErrorOr(err, fmt.Errorf("block has type %s but expected %s", have, want)),
			block,
		)
	}
	effectArg(ctx, calleeNameOf(c.Fun), paramType, have, block)
	if len(own) > 0 {
		if subs == nil {
			subs = own
		} else if subs, err = own.Compose(subs); err != nil {
			return nil, true, NewInferError(err, block)
		}
	}
	return subs, false, nil
}

// instantiateCallee gives a callee's flexible type variables new identities
// (keeping their names), so that each call gets its own copy of them, as
// instantiating a type scheme does in HM. Without this, the variables of a
// generic signature meet those of any other written with the same letter: in
// `g(1, w: nonez(1))`, with `g(v: z, w: [String!]!)` and `nonez: [z]!`, `g`'s
// `z := Int!` from `v` clashed with the `z` in `nonez`'s result. Rigid
// variables stand for the enclosing generic function's own parameters and
// are left alone.
func instantiateCallee(ft *hm.FunctionType) *hm.FunctionType {
	subs := freshenSubs(ft.FreeTypeVar())
	if len(subs) == 0 {
		return ft
	}
	// A variable the signature writes `a!` stands for nullable types only
	// (its non-null form being `a!`), so the call's copy is a nullable one:
	// `first(xs: [a!]!): a` may return null, which no use of its result
	// can then take for an Int!.
	for tv := range hm.NonNullVars(ft) {
		if fresh, ok := subs[tv]; ok {
			subs[tv] = hm.Nullable(fresh)
		}
	}
	return ft.Apply(subs).(*hm.FunctionType)
}

// fnValueType gives a function taken as a value (`&first`, a bare `first`
// or `T.m` not called) the type instantiateCallee gives a call's callee: a
// copy of its flexible variables of its own, so that each use of it picks
// its own types (`two(1, "s", f: &id, g: &id)`), and a variable its
// signature writes `a!` stands for nullable types only, so its bare
// occurrences are nullable, `a?`. Otherwise `let f = &first` with
// `first(xs: [a!]!): a` would give `f([])` an `a` some use could take for
// an Int!. Rigid variables are the enclosing body's own, already
// nullable-only by its callers; weak ones are pinned as they are.
func fnValueType(t hm.Type) hm.Type {
	switch ft := t.(type) {
	case *hm.FunctionType:
		return instantiateCallee(ft)
	case hm.NullableFunctionType:
		// A nullable receiver changes whether we have a function,
		// not whether a reference needs its own binder identities.
		return hm.NullableFunctionType{Fn: instantiateCallee(ft.Fn)}
	default:
		return t
	}
}

// freshenSubs maps each flexible variable in tvs to a new one of its name.
// Weak variables, the unknown parts of a mutable binding's type, have one
// identity everywhere.
func freshenSubs(tvs hm.TypeVarSet) hm.Subs {
	subs := hm.NewSubs()
	for tv := range tvs {
		if !tv.IsRigid() && !tv.IsWeak() {
			subs.Add(tv, hm.Freshen(tv))
		}
	}
	return subs
}

// callSite keeps the signature after all arguments (including blocks and
// omissions) and expected-result pins have been applied. Its weak variables
// may still be determined by later uses.
type callSite struct {
	checked   *hm.FunctionType
	weakCells []*hm.WeakCell
}

// A call's result can still be refined by its use. Keep those variables
// linked to the signature, like an empty literal's element (emptyElemType),
// rather than letting a later binding make an unrelated weak copy.
func (site *callSite) recordCall(ft *hm.FunctionType) hm.Subs {
	var open hm.Subs
	for tv := range ft.ReturnType().FreeTypeVar() {
		if tv.IsRigid() || tv.IsWeak() {
			continue
		}
		if open == nil {
			open = hm.NewSubs()
		}
		w, cell := hm.NewOpenWeakVar(tv)
		open[tv] = w
		site.weakCells = append(site.weakCells, cell)
	}
	if open != nil {
		ft = ft.Apply(open).(*hm.FunctionType)
	}
	site.checked = ft
	return open
}

// autoCallInstantiated is autoCallFnType for a reference being inferred: an
// auto-call is a call too, so its result comes from an instantiated callee.
func (site *callSite) autoCallInstantiated(ctx context.Context, env hm.Env, node Node, t hm.Type) (hm.Type, bool, error) {
	ret, called, err := autoCallFnType(t)
	if err != nil || !called {
		return ret, called, err
	}
	if ft, ok := t.(*hm.FunctionType); ok {
		ft = instantiateCallee(ft)
		if rec, ok := ft.Arg().(*RecordType); ok {
			if err := omittedRigidParam(rec, nil); err != nil {
				return nil, false, err
			}
			if subs := omittedParamSubs(rec, nil); subs != nil {
				ft = ft.Apply(subs).(*hm.FunctionType)
			}
		}
		site.recordCall(ft)
		site.noteNumeric(ctx, env, node, node, t)
		return site.checked.ReturnType(), true, nil
	}
	return ret, called, nil
}

// inferBlockArg performs bidirectional type inference for block arguments.
// Returns the substitutions produced by unifying the block arg's inferred type
// with the expected function type, and on failure, whether it is the block
// as a whole that doesn't fit (misfit), rather than something in its body.
func (c *FunCall) inferBlockArg(ctx context.Context, env hm.Env, fresh hm.Fresher, ft *hm.FunctionType) (_ hm.Subs, misfit bool, _ error) {
	// Get the expected block type from the function type
	// The block type is now stored directly on the FunctionType
	expectedFnType := ft.Block()

	// If there's no block type, the function doesn't accept a block argument
	if expectedFnType == nil {
		return nil, false, fmt.Errorf("function does not accept a block argument")
	}

	// The block's parameters and result are the signature's.
	if err := c.BlockArg.expect(expectedFnType); err != nil {
		return nil, false, err
	}
	c.BlockArg.toDang = effectOf(ft) != nil

	// A callee with nowhere to put the block's result drops it, as each
	// does (must_use.go).
	if dropsBlockResult(ft) {
		ctx = withDropped(ctx, c.BlockArg.BodyNode)
	}

	// Now infer the block arg with these constraints
	inferredType, err := c.BlockArg.Infer(ctx, env, fresh)
	if err != nil {
		return nil, c.BlockArg.resultMisfit, err
	}

	// Verify the inferred type matches the expected function type
	// and capture the substitutions produced by unification
	subs, err := hm.Assignable(inferredType, expectedFnType)
	if err != nil {
		return nil, true, NewInferError(
			boundErrorOr(err, fmt.Errorf("block argument has type %s but expected %s", inferredType, expectedFnType)),
			c.BlockArg,
		)
	}

	return subs, false, nil
}

// boundErrorOr returns err when it is a type failing a bound (Ordered),
// which says more than that two types don't unify; or else fallback.
func boundErrorOr(err, fallback error) error {
	var ce hm.ConstraintError
	if errors.As(err, &ce) {
		return ce
	}
	return fallback
}

// nullableResult reports whether a result of type have fails to fit want
// only because it may be null (sortBy's key from a nullable field).
func nullableResult(have, want hm.Type) bool {
	if _, nonNull := want.(hm.NonNullType); !nonNull || !knownNullable(have) {
		return false
	}
	if _, isUnion := have.(*hm.UnionType); isUnion {
		return false
	}
	return hm.IsSubtypeOf(hm.NonNull(have), want)
}

// boundMismatch explains a result of type have that doesn't fit want, a
// bounded variable (sortBy's k!), by a bound have fails: a key mixing types
// across branches would otherwise only be reported as not unifying with the
// variable.
func boundMismatch(have, want hm.Type) (hm.ConstraintError, bool) {
	inner, _ := stripNonNull(want)
	var tv hm.TypeVariable
	switch v := inner.(type) {
	case hm.TypeVariable:
		tv = v
	case hm.NullableTypeVariable:
		tv = v.TypeVariable
	default:
		return hm.ConstraintError{}, false
	}
	if tv.IsRigid() {
		return hm.ConstraintError{}, false
	}
	for _, c := range tv.Bounds() {
		_, err := hm.Require(c, hm.NonNull(have))
		var ce hm.ConstraintError
		if errors.As(err, &ce) {
			ce.Var = tv
			ce.Type = have
			return ce, true
		}
	}
	return hm.ConstraintError{}, false
}

// omittedArgSubs makes nullable each flexible variable that types a
// parameter the call leaves out.
func (c *FunCall) omittedArgSubs(rec *RecordType, argMapping map[int]string) (hm.Subs, error) {
	provided := map[string]bool{}
	for i, arg := range c.Args {
		provided[c.getArgumentKey(arg, argMapping, i)] = true
	}
	if err := omittedRigidParam(rec, provided); err != nil {
		return nil, NewInferError(err, c)
	}
	return omittedParamSubs(rec, provided), nil
}

// omittedParamSubs makes nullable each flexible variable that types a
// parameter in rec not provided: the parameter is then null (or its default,
// which fits any type the call picks). Without it, `id(v: a): a` called as
// `id()` would hand null to any a the result is put to, Int! included. Only
// the callee's own variables are flexible: leaving out a parameter typed by
// an enclosing declaration's rigid a is an error instead (omittedRigidParam).
func omittedParamSubs(rec *RecordType, provided map[string]bool) hm.Subs {
	var subs hm.Subs
	for _, field := range rec.Fields {
		if provided[field.Key] {
			continue
		}
		t, ok := field.Value.Type()
		if !ok {
			continue
		}
		tv, ok := t.(hm.TypeVariable)
		// An enclosing generic function's (or type's) own a can't be made
		// nullable for one call: leaving out a parameter it types is an
		// error (see omittedRigidParam).
		if !ok || tv.IsRigid() {
			continue
		}
		if subs == nil {
			subs = hm.NewSubs()
		}
		subs.Add(tv, hm.NullableTypeVariable{TypeVariable: hm.Freshen(tv)})
	}
	return subs
}

// omittedRigidParam returns an error when a parameter in rec not provided
// has no default and is typed by a bare rigid variable: an enclosing generic
// function's or type's own a, called from its body (a nested function, a
// method of the type). That a may stand for a non-null type, and the
// callee's body takes the parameter for an a, so it can't be handed null:
// not even by making this call's a nullable, since the body may pass the
// value to whatever else it closes over that takes an a. A variable that
// stands for nullable types only is a? there, and may be left out.
func omittedRigidParam(rec *RecordType, provided map[string]bool) error {
	for _, field := range rec.Fields {
		if provided[field.Key] || rec.Defaulted[field.Key] {
			continue
		}
		t, ok := field.Value.Type()
		if !ok {
			continue
		}
		if tv, ok := t.(hm.TypeVariable); ok && tv.IsRigid() {
			return fmt.Errorf("missing argument %q: it is %s, a type the enclosing generic declaration's caller picks, which may be non-null, so it can't be left out as null; pass it, or declare it `%s: %s = null`", field.Key, withArticle(tv.String()), field.Key, writtenName(tv))
		}
	}
	return nil
}

// getArgumentKey determines the argument key for positional or named arguments
func (c *FunCall) getArgumentKey(arg Keyed[Node], argMapping map[int]string, index int) string {
	if arg.Positional {
		return argMapping[index]
	}
	return arg.Key
}

// checkArgumentTypeWithSubs validates an argument's type against the expected
// parameter type and returns the (possibly Coerce-wrapped) argument node along
// with any substitutions produced by unification. The substitutions are used to
// resolve type variables from argument types before inferring block args. On
// failure, misfit reports that the argument was inferred but doesn't fit the
// parameter.
func (c *FunCall) checkArgumentTypeWithSubs(ctx context.Context, env hm.Env, fresh hm.Fresher, callee *hm.FunctionType, value Node, recordType *RecordType, key string) (_ Node, _ hm.Type, _ hm.Subs, misfit bool, _ error) {
	scheme, has := recordType.SchemeOf(key)
	if !has {
		params := make([]string, len(recordType.Fields))
		for i, f := range recordType.Fields {
			params[i] = f.Key
		}
		// A block (or a function) for a builtin's trailing block, which has
		// no name to pass it by? Not one with more parameters than the
		// trailing block takes.
		forTrailing := false
		if trailing := callee.Block(); trailing != nil {
			if recordType.Trailing != "" {
				// The trailing block may be passed by name.
				if !slices.Contains(params, recordType.Trailing) {
					params = append(params, recordType.Trailing)
				}
			} else {
				switch v := unwrapGrouped(value).(type) {
				case *FunctionRef, *Block:
					forTrailing = true
				case *BlockArg:
					rec, _ := trailing.Arg().(*RecordType)
					forTrailing = rec != nil && len(v.Args) <= len(rec.Fields)
				}
			}
		}
		return value, nil, nil, false, c.unknownArgInferError(&unknownArgError{
			Callee:    calleeDisplayName(c.Fun),
			Name:      key,
			Params:    params,
			BlockOnly: callee.Block() != nil,
			Block:     forTrailing,
		}, value)
	}

	dt, isMono := scheme.Type()
	if !isMono {
		return value, nil, nil, false, fmt.Errorf("argument %q has a polymorphic type", key)
	}

	// An earlier inference of this call (one with its callee pinned, say)
	// wrapped the argument for the parameter type it had then; it is
	// checked afresh against this one.
	if co, ok := value.(*Coerce); ok {
		value = co.Expr
	}

	// Infer the argument type. A function value passed for a parameter that
	// is checked (or never stored) is not escaping.
	argCtx := withExpectedType(ctx, value, dt)
	if paramAcceptsFn(callee, dt) {
		argCtx = withAllowedFn(argCtx, unwrapGrouped(value))
	}
	it, err := value.Infer(argCtx, env, fresh)
	if err != nil {
		return value, nil, nil, false, err
	}

	subs, rename, err := assignableFnValue(env, it, dt, value)
	if err != nil {
		return value, it, nil, true, NewInferError(err, value)
	}
	if rename != nil {
		// A function value takes on the parameter's parameter names.
		it, _, _ = relabelFn(it, dt)
	}
	return wrapCoerceRelabel(value, dt, key, rename), it, subs, false, nil
}

// unwrapGrouped strips parentheses around an expression.
func unwrapGrouped(n Node) Node {
	for {
		g, ok := n.(*Grouped)
		if !ok {
			return n
		}
		n = g.Expr
	}
}

var _ hm.Apply = (*FunCall)(nil)

func (c *FunCall) Fn() hm.Expression { return c.Fun }

func (c *FunCall) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	if c.implicit != nil {
		return evalImplicitQuery(ctx, scope, c, c.implicit)
	}
	val, err := c.eval(ctx, scope)
	return assertChainEnd(ctx, c.chainAssert, val, err)
}

func (c *FunCall) eval(ctx context.Context, scope ValueScope) (Value, error) {
	return WithEvalErrorHandling(ctx, c, func() (Value, error) {
		funVal, err := EvalNode(ctx, scope, c.Fun)
		if err != nil {
			// Don't wrap errors - let the specific node error bubble up
			return nil, err
		}

		if funVal == (NullValue{}) {
			// If the function came from a nullable receiver, short-circuit to null
			if sel, ok := c.Fun.(*Select); ok && sel.NullableReceiver {
				return NullValue{}, nil
			}
			return nil, NewSourceError(fmt.Errorf("cannot call null"), c.Fun.GetSourceLocation(), "")
		}

		// Warn at the call site if the callee is a deprecated builtin.
		if fn, ok := funVal.(BuiltinFunction); ok && fn.Deprecated != "" {
			WarnAtSource(ctx, c.Loc, fmt.Sprintf("%s is deprecated: %s", fn.Name, fn.Deprecated))
		}

		// A break in a block passed to this call, trailing or named, exits
		// the whole call expression: the blocks capture its frame.
		var blockCallFrame *ControlFrame
		blockCtx := ctx
		if c.BlockArg != nil || c.hasNamedBlocks() {
			blockCallFrame = NewControlFrame(BlockCallFrame)
			frame := deriveFrame(ctx)
			frame.blockCallFrame = blockCallFrame
			blockCtx = withFrame(ctx, frame)
		}

		// Evaluate arguments and handle positional/named argument mapping
		argValues, err := c.evaluateArguments(ctx, blockCtx, scope, funVal)
		if err != nil {
			return nil, err
		}

		// The trailing block passed by name is the call's block: or no
		// block, when it's null.
		var byName Value
		if c.blockKey != "" {
			byName = argValues[c.blockKey]
			delete(argValues, c.blockKey)
			if _, isNull := byName.(NullValue); isNull {
				byName = nil
			}
		}

		// Evaluate block arg if present and add to context.
		if byName != nil {
			frame := deriveFrame(ctx)
			frame.blockCallFrame = blockCallFrame
			frame.blockArg = byName
			ctx = withFrame(ctx, frame)
		} else if c.BlockArg != nil {
			frame := deriveFrame(ctx)
			frame.blockCallFrame = blockCallFrame
			blockVal, err := c.BlockArg.Eval(withFrame(ctx, frame), scope)
			if err != nil {
				return nil, err
			}
			// Store block in the frame for the callee (builtin or not) to access
			frame.blockArg = blockVal
			ctx = withFrame(ctx, frame)
		} else if currentBlockArg(ctx) != nil {
			// A block handed to whatever is running (a builtin calling a
			// function argument, say) is not this call's.
			frame := deriveFrame(ctx)
			frame.blockArg = nil
			ctx = withFrame(ctx, frame)
		}

		// Dispatch to appropriate function call handler
		val, err := c.callFunction(ctx, scope, withSelectedThrough(funVal, c.selectedThrough), argValues)
		if err != nil && blockCallFrame != nil {
			var breakEx *BreakException
			if errors.As(err, &breakEx) && controlFrameMatches(breakEx.Target, blockCallFrame) {
				if breakEx.HasValue && breakEx.Value != nil {
					return breakEx.Value, nil
				}
				return NullValue{}, nil
			}
		}
		return val, err
	})
}

// callFunction dispatches function calls to appropriate handlers
func (c *FunCall) callFunction(ctx context.Context, scope ValueScope, funVal Value, argValues map[string]Value) (Value, error) {
	callable, ok := funVal.(Callable)
	if !ok {
		return nil, fmt.Errorf("FunCall.Eval: %T is not callable", funVal)
	}
	return specializeCallable(ctx, callable, c.checked).Call(ctx, scope, argValues)
}

// hasNamedBlocks reports whether a block is passed for a named block
// parameter (see namedBlockArg).
func (c *FunCall) hasNamedBlocks() bool {
	for _, arg := range c.Args {
		if _, ok := arg.Value.(*BlockArg); ok {
			return true
		}
	}
	return false
}

// evaluateArguments handles both positional and named arguments. Blocks
// passed for named block parameters are made in blockCtx, whose frame is the
// call's.
func (c *FunCall) evaluateArguments(ctx, blockCtx context.Context, scope ValueScope, funVal Value) (map[string]Value, error) {
	// Validate argument order first
	if err := c.validateArgumentOrder(); err != nil {
		return nil, err
	}

	argValues := make(map[string]Value)
	positionallySet := make(map[string]bool)
	paramNames := c.getParameterNames(funVal)

	// Process all arguments. Each arg.Value is wrapped in a Coerce by
	// FunCall.checkArgumentTypeWithSubs when types are known, so
	// materialization happens during EvalNode.
	positionalIndex := 0
	for _, arg := range c.Args {
		argCtx := ctx
		if _, ok := arg.Value.(*BlockArg); ok {
			argCtx = blockCtx
		}
		val, err := EvalNode(argCtx, scope, arg.Value)
		if err != nil {
			return nil, err
		}

		if arg.Positional {
			err := c.handlePositionalArgument(arg, val, argValues, positionallySet, paramNames, &positionalIndex)
			if err != nil {
				return nil, err
			}
		} else {
			err := c.handleNamedArgument(arg, val, argValues, positionallySet)
			if err != nil {
				return nil, err
			}
		}
	}

	// Don't add block arg to argValues - it will be handled specially
	// via context and the Args.Block field

	return argValues, nil
}

// validateArgumentOrder ensures positional args come before named args
func (c *FunCall) validateArgumentOrder() error {
	seenNamed := false
	for _, arg := range c.Args {
		if arg.Positional && seenNamed {
			return fmt.Errorf("positional arguments must come before named arguments")
		}
		if !arg.Positional {
			seenNamed = true
		}
	}
	return nil
}

// handlePositionalArgument processes a positional argument
func (c *FunCall) handlePositionalArgument(arg Keyed[Node], val Value, argValues map[string]Value,
	positionallySet map[string]bool, paramNames []string, positionalIndex *int) error {
	if *positionalIndex >= len(paramNames) && arg.Key == "" {
		return fmt.Errorf("too many positional arguments: got %d, expected at most %d",
			*positionalIndex+1, len(paramNames))
	}
	// Inference resolved the position against the callee's static type
	// (see inferFunctionType). Prefer that name: the value called may order
	// its parameters differently, like an object's method called through an
	// interface, which only has to match the interface's parameters by name.
	paramName := arg.Key
	if paramName == "" {
		paramName = paramNames[*positionalIndex]
	}
	if _, exists := argValues[paramName]; exists {
		return fmt.Errorf("argument %q specified both positionally and by name", paramName)
	}
	argValues[paramName] = val
	positionallySet[paramName] = true
	*positionalIndex++
	return nil
}

// handleNamedArgument processes a named argument
func (c *FunCall) handleNamedArgument(arg Keyed[Node], val Value, argValues map[string]Value,
	positionallySet map[string]bool) error {
	if _, exists := argValues[arg.Key]; exists {
		if positionallySet[arg.Key] {
			return fmt.Errorf("argument %q specified both positionally and by name", arg.Key)
		} else {
			return fmt.Errorf("argument %q specified multiple times", arg.Key)
		}
	}
	argValues[arg.Key] = val
	return nil
}

// getParameterNames extracts parameter names from a function value
func (c *FunCall) getParameterNames(funVal Value) []string {
	if callable, ok := funVal.(Callable); ok {
		return callable.ParameterNames()
	}
	return nil
}

// mapArgumentsForInference maps positional arguments to parameter names during type inference
func (c *FunCall) mapArgumentsForInference(ft *hm.FunctionType) (map[int]string, error) {
	argMapping := make(map[int]string)

	// Get parameter names from the function type. Named block parameters
	// (function-typed) are passed by name only, so positions skip them.
	paramNames := []string{}
	var blockParams []string
	if rt, ok := ft.Arg().(*RecordType); ok {
		for _, field := range rt.Fields {
			if rt.Blocks[field.Key] {
				blockParams = append(blockParams, field.Key)
				continue
			}
			paramNames = append(paramNames, field.Key)
		}
	}

	// Validate positional args come before named args
	seenNamed := false
	for _, arg := range c.Args {
		if arg.Positional && seenNamed {
			return nil, fmt.Errorf("positional arguments must come before named arguments")
		}
		if !arg.Positional {
			seenNamed = true
		}
	}

	// Map positional arguments to parameter names by index
	positionalIndex := 0
	for i, arg := range c.Args {
		if arg.Positional {
			if positionalIndex >= len(paramNames) {
				err := fmt.Errorf("too many positional arguments: got %d, expected at most %d",
					positionalIndex+1, len(paramNames))
				if len(blockParams) > 0 {
					err = fmt.Errorf("%w; a block parameter is passed by name, like %s: { ... }", err, blockParams[0])
				}
				return nil, err
			}
			argMapping[i] = paramNames[positionalIndex]
			positionalIndex++
		}
	}

	return argMapping, nil
}

// validateRequiredArgumentsInInfer checks that all required arguments are provided during type inference
func (c *FunCall) validateRequiredArgumentsInInfer(ft *hm.FunctionType) error {
	// Get the record type that represents the function arguments
	rt, ok := ft.Arg().(*RecordType)
	if !ok {
		return nil // Not a record type, no validation needed
	}

	// Build a set of provided argument names for quick lookup
	providedArgs := make(map[string]bool)
	argMapping, err := c.mapArgumentsForInference(ft)
	if err != nil {
		return err
	}

	for i, arg := range c.Args {
		var key string
		if arg.Positional {
			key = argMapping[i]
		} else {
			key = arg.Key
		}
		providedArgs[key] = true
	}

	// Use the same optionality rule for explicit calls and auto-calling.
	for _, field := range rt.Fields {
		if !providedArgs[field.Key] && requiredCallArgument(rt, field) {
			return NewInferError(fmt.Errorf("missing required argument: %q", field.Key), c)
		}
	}

	return nil
}

func (c *FunCall) Walk(fn func(Node) bool) {
	if !fn(c) {
		return
	}
	c.Fun.Walk(fn)
	for _, arg := range c.Args {
		arg.Value.Walk(fn)
	}
	// Walk block arg if present
	if c.BlockArg != nil {
		c.BlockArg.Walk(fn)
	}
}

// Symbol represents a symbol/variable reference
type Symbol struct {
	InferredTypeHolder
	Name     string
	AutoCall bool
	Loc      *SourceLocation

	// keepCallable records that inference kept the function value rather than
	// auto-calling it. Its runtime implementation may accept a wider range of
	// arguments (including none) than the signature through which it was read.
	keepCallable bool
	callSite

	// selectedThrough marks an auto-called symbol whose result is immediately
	// selected from. See markSelectedThrough.
	selectedThrough bool

	// enumValue is the enum this bare name is a value of, resolved from the
	// type expected of it (see enum_context.go), or nil for a binding.
	enumValue *Type

	// gqlEntry is set when the name is a way into a GraphQL import: one of
	// its root fields, or its Mutation (see graphql_check.go).
	gqlEntry *gqlEntry

	// called marks the callee of a call (see markCalled), and implicit is
	// the plan of the query the name describes, when it is an implicit
	// query block (see implicit_query.go).
	called   bool
	implicit *queryPlan

	// readsData is the verb of a builtin that reads any value as data
	// (toString, print), when the name is one (see dataReaders).
	readsData string
}

var _ Node = (*Symbol)(nil)
var _ Evaluator = (*Symbol)(nil)

func (s *Symbol) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	return WithInferErrorHandling(s, func() (hm.Type, error) {
		s.implicit = nil
		// A value of the enum expected here, unless the name is bound.
		var err error
		s.enumValue, err = contextualEnum(ctx, env, s)
		if err != nil {
			return nil, err
		}
		if s.enumValue != nil {
			t := hm.NonNull(s.enumValue)
			s.SetInferredType(t)
			return t, nil
		}

		// Check for import conflicts before resolving, unless a binding of
		// the code's own (a field, a local) shadows the imports' names.
		if typeScope, ok := env.(TypeScope); ok && !shadowsImports(env, s.Name) {
			if conflicts := typeScope.CheckValueConflict(s.Name); len(conflicts) > 0 {
				return nil, ambiguousValueError(s.Name, conflicts)
			}
			if conflicts := typeScope.CheckTypeConflict(s.Name); len(conflicts) > 0 {
				return nil, ambiguousTypeError("", s.Name, conflicts, true)
			}
		}

		scheme, found := env.SchemeOf(s.Name)
		if !found {
			return nil, &nameNotFoundError{Name: s.Name, Near: similarNames(s.Name, namesInScope(ctx, env))}
		}
		if err := checkDefaultName(ctx, env, s.Name); err != nil {
			return nil, err
		}
		t, _ := scheme.Type()
		if _, failed := t.(poisonType); failed {
			// Its declaration failed, and said so.
			return nil, &poisonedError{Name: s.Name}
		}
		if err := foreignMemberError(s.Name, t); err != nil {
			return nil, err
		}
		s.readsData = dataReaders[scheme]
		if err := webSymbol(ctx, s, scheme, t); err != nil {
			return nil, err
		}
		// A way into a GraphQL import, unless this names a field of a
		// selection, read off the selected type itself.
		s.gqlEntry = nil
		if rec, isType := env.(*Type); !isType || rec.SourceSchema == nil {
			s.gqlEntry = gqlEntryOf(scheme)
		}
		// A refinement the read can't trust gives way to the declared type,
		// which, for a mutable binding, is pinned to what it is now.
		t = readNarrowed(ctx, env, s.Name, s, t)
		t = hm.ResolveWeak(t)
		noteTopRead(ctx, env, s.Name, s)
		if s.AutoCall {
			var err error
			var called bool
			before := t
			t, called, err = s.autoCallInstantiated(ctx, env, s, t)
			s.keepCallable = !called
			if err != nil {
				return nil, err
			}
			if called && fnTypeOf(before) != nil {
				absorbCall(ctx, effectOf(before), s, s.Name)
				absorbEmits(ctx, fnTypeOf(before), s, s.Name)
			}
		}
		// A function value outside a call position escapes.
		if fnTypeOf(t) != nil && !fnAllowedAt(ctx, s) {
			if err := checkEscape(ctx, s, s.Name, t); err != nil {
				return nil, err
			}
		}
		t = fnValueType(t)
		s.SetInferredType(t)
		if s.gqlEntry != nil {
			s.implicit, t, err = inferImplicitQuery(ctx, env, s, t, s.selectedThrough || s.called)
			if err != nil {
				return nil, err
			}
		}
		return t, nil
	})
}

func (s *Symbol) Body() hm.Expression { return s }

func (s *Symbol) GetSourceLocation() *SourceLocation { return s.Loc }

func (s *Symbol) DeclaredSymbols() []string {
	return nil // Symbols don't declare anything
}

func (s *Symbol) ReferencedSymbols() []string {
	return []string{s.Name} // Symbols reference themselves
}

func (s *Symbol) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	if s.implicit != nil {
		return evalImplicitQuery(ctx, scope, s, s.implicit)
	}
	return WithEvalErrorHandling(ctx, s, func() (Value, error) {
		// A value of the enum inference resolved it to.
		if s.enumValue != nil {
			return EnumValue{Val: s.Name, EnumType: s.enumValue}, nil
		}

		// Check for import conflicts before resolving
		if modVal, ok := scope.(*Object); ok {
			if conflicts := modVal.Mod.CheckValueConflict(s.Name); len(conflicts) > 0 {
				return nil, ambiguousValueError(s.Name, conflicts)
			}
		}

		val, found, err := scope.Lookup(ctx, s.Name)
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, fmt.Errorf("Symbol.Eval: %q not found in env: %+v", s.Name, scope)
		}

		if val == nil {
			return nil, fmt.Errorf("Symbol: found nil value for %q", s.Name)
		}

		// A bare reference to a method or nested function binds it to this
		// scope's `self`, so it keeps that receiver even if it escapes (e.g.
		// `&helper` stored on another object and called from its methods).
		if fn, ok := val.(FunctionValue); ok {
			val = fn.bindLexicalSelf(ctx, scope)
		}

		// Auto-call zero-arity functions when accessed as symbols
		if s.AutoCall && !s.keepCallable && isAutoCallableFn(val) {
			return s.autoCallFn(ctx, scope, withSelectedThrough(val, s.selectedThrough))
		}

		return val, nil
	})
}

func (s *Symbol) Walk(fn func(Node) bool) {
	fn(s)
}

// Select represents field selection or method call
type Select struct {
	InferredTypeHolder
	Receiver         Node
	Field            *Symbol
	AutoCall         bool
	NullableReceiver bool // set during Infer when receiver is nullable
	// staticOwner is set during Infer when this selection resolved to a static
	// member of a type named directly by the receiver (e.g. Regexp.escape). It
	// tells Eval to read the member from the type's statics namespace rather
	// than evaluating the receiver (which would auto-construct an instance).
	staticOwner *Type
	Loc         *SourceLocation

	// builtinMethodType keeps a collection method's receiver-specialized
	// signature before auto-calling replaces it with the return type. Runtime
	// binding must use this same signature to decide which arguments are optional.
	builtinMethodType *hm.FunctionType

	// The receiver as the caller sees it, possibly widened since construction.
	receiverType *Type

	// See Symbol.keepCallable: the declared member signature governs this read.
	keepCallable bool
	callSite

	// selectedThrough marks an auto-called selection whose result is
	// immediately selected from. See markSelectedThrough.
	selectedThrough bool

	// fromSelf marks a selection a `self.{{ }}` makes on self's value, which
	// is a selection through `self` like one that names it as its receiver.
	fromSelf bool

	// gqlEntry is set when this selects a way into a GraphQL import off
	// it, `Test.users` or `Test.Mutation`, and gqlChain when it selects a
	// field of a GraphQL object (see graphql_check.go).
	gqlEntry *gqlEntry
	gqlChain bool

	// called marks the callee of a call (see markCalled), and implicit is
	// the plan of the query the selection describes, when it is an implicit
	// query block (see implicit_query.go).
	called   bool
	implicit *queryPlan

	// chainAssert: see FunCall's.
	chainAssert *NonNullAssert

	// readsData: see Symbol's (JSON.encode).
	readsData string

	// path is set when the selection reads a path of stored fields from an
	// immutable local, which a null check narrows (see narrowPath).
	path *narrowPath
}

var _ Node = (*Select)(nil)
var _ Evaluator = (*Select)(nil)

// staticMemberAccessible reports whether a static member of owner is reachable
// as `Type.member` from the code currently being inferred. Public statics are
// always reachable; a private (`let`) static only from within its declaring
// module. When the module identity is unknown on either side it stays
// unreachable — the pre-visibility behavior — so a private static never leaks
// to an un-instrumented caller (statics fail closed, the reverse of instance
// members, because each preserves its own backward-compatible default).
func staticMemberAccessible(ctx context.Context, owner *Type, name string) bool {
	if owner.StaticVisibility(name) == PublicVisibility {
		return true
	}
	home := owner.HomeModule()
	cur := moduleScopeFromContext(ctx)
	return home != nil && cur != nil && home == cur
}

// checkMemberAccessible enforces module-level visibility for selecting name
// from a receiver of type rec (`x.name`, `x.{{name}}`): a `let` member is
// private to the module that declares its type — reachable anywhere within
// that module (any file, sibling type, via self or a local value) but
// rejected from another module, so user code cannot reach a prelude type's
// `let` helpers. Enforced only when both the member's home module and the
// current module are known and differ; nil on either side (builtins, schema
// types, an un-instrumented entry point) falls open. Bare names aren't
// selections and are unaffected.
func checkMemberAccessible(ctx context.Context, rec TypeScope, name string) error {
	if declared := importedModuleDeclarations(rec); declared != nil {
		// A native module's namespace, seen from an importer: its top-level
		// `let`s stay with the module.
		if declared.Visibility(name) != PublicVisibility {
			return fmt.Errorf("%q is private to module %s and cannot be accessed from another module", name, rec)
		}
		return nil
	}
	recType, ok := rec.(*Type)
	if !ok {
		return nil
	}
	if recType.IsMeta() {
		// A type's name held as a value (`let ns = Label; ns.secret`), or
		// `self` in a static: its members are the type's statics, private
		// to the module declaring the type.
		owner := recType.InstanceType()
		if owner.StaticVisibility(name) != PrivateVisibility {
			return nil
		}
		if home := owner.HomeModule(); home != nil {
			if cur := moduleScopeFromContext(ctx); cur != nil && home != cur {
				return fmt.Errorf("%q is a private static of %s and cannot be accessed from another module", name, owner.Named)
			}
		}
		return nil
	}
	if recType.Visibility(name) != PrivateVisibility {
		return nil
	}
	if home := recType.HomeModule(); home != nil {
		if cur := moduleScopeFromContext(ctx); cur != nil && home != cur {
			return fmt.Errorf("%q is a private member of %s and cannot be accessed from another module", name, recType.Named)
		}
	}
	return nil
}

func (d *Select) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	d.implicit = nil
	t, err := d.infer(ctx, env, fresh)
	if err != nil {
		return nil, err
	}
	// A method taken as a value keeps its `a!` meaning (see fnValueType).
	t = fnValueType(t)
	d.chainAssert = nil
	if d.staticOwner == nil && (d.gqlEntry != nil || d.gqlChain) {
		own := t
		continued := d.selectedThrough || d.called
		if !continued || isGraphQLData(t) {
			if t, d.chainAssert = endChain(d, t); d.chainAssert != nil {
				d.SetInferredType(t)
			}
		}
		// A script checks the object itself (own), and the chain's end
		// asserts it; the web target makes a query of it.
		implicit, qt, err := inferImplicitQuery(ctx, env, d, own, continued)
		if err != nil {
			return nil, WrapInferError(err, d)
		}
		if d.implicit = implicit; implicit != nil {
			t, d.chainAssert = qt, nil
		}
	}
	return t, nil
}

// importedModuleDeclarations returns the declarations of a native Dang
// module when t is its namespace as importers see it (see
// dangModule.exportsType), or nil.
func importedModuleDeclarations(t TypeScope) *Type {
	overlay, ok := t.(*OverlayTypeScope)
	if !ok {
		return nil
	}
	declared, ok := overlay.primary.(*Type)
	if !ok || declared.importedAs == "" {
		return nil
	}
	return declared
}

func (d *Select) infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	d.readsData = ""
	d.path = nil
	return WithInferErrorHandling(d, func() (hm.Type, error) {
		// Every Select has a receiver: bare names are Symbols.
		if d.Receiver == nil {
			return nil, fmt.Errorf("Select.Infer: internal error: %q has no receiver", d.Field.Name)
		}

		// Static member resolution. When the receiver names a type directly
		// (e.g. `Regexp.escape`) and that type declares the field as a static
		// member (in a self { } block), resolve it against the type's meta-type
		// instead of inferring the receiver as a value. This is deliberately
		// static-first: only a *declared* static short-circuits here, so a bare
		// type name whose field is not a static falls through unchanged — most
		// importantly, `AllDefaults.field` still auto-constructs and reads an
		// instance field, exactly as before this feature existed. The type may
		// be named through a namespace, as in `Lib.Point.origin`.
		//
		// An enum's meta-type holds its values, which are read off the enum's
		// namespace value like any field, not from statics.
		if owner, ok := receiverTypeName(env, d.Receiver); ok && owner.Kind != EnumKind {
			// A public static is reachable as `Type.member` anywhere; a
			// private (let) static only from within its declaring module
			// (module-level visibility, matching let instance members).
			// Outside that, resolution falls through to normal receiver
			// inference.
			if scheme, isStatic := owner.StaticScheme(d.Field.Name); isStatic && staticMemberAccessible(ctx, owner, d.Field.Name) {
				if conflicts := staticValueConflicts(owner, d.Field.Name); len(conflicts) > 0 {
					return nil, ambiguousValueErrorIn(owner.Named, d.Field.Name, conflicts)
				}
				d.readsData = dataReaders[scheme]
				if err := webLacksMember(ctx, builtinNamespaceType(owner), d.Field.Name, d); err != nil {
					return nil, err
				}
				t, mono := scheme.Type()
				if !mono {
					return nil, fmt.Errorf("Select.Infer: static %q of %s is not monomorphic", d.Field.Name, owner.Named)
				}
				if _, failed := t.(poisonType); failed {
					return nil, &poisonedError{Name: d.Field.Name}
				}
				if d.AutoCall {
					var err error
					var called bool
					t, called, err = d.autoCallInstantiated(ctx, env, d, t)
					d.keepCallable = !called
					if err != nil {
						return nil, err
					}
				}
				d.staticOwner = owner
				d.SetInferredType(t)
				return t, nil
			}
		}

		// Handle normal receiver
		markSelectedThrough(d.Receiver)
		recvCtx := ctx
		if d.AutoCall {
			// An auto-called method is a call: what's expected of a
			// method returning its receiver's type is expected of the
			// receiver, as for `x.f()` (see FunCall.Infer).
			recvCtx = withReceiverHint(ctx, d, d)
		}
		lt, err := d.Receiver.Infer(recvCtx, env, fresh)
		if err != nil {
			return nil, err
		}
		if err := d.noteGraphQL(ctx, lt); err != nil {
			return nil, err
		}

		// Check if receiver is a list type - handle methods on lists specially.
		// Supports both non-null lists ([T!]!) and nullable lists ([T!]).
		var listElemType hm.Type
		var nullableList bool
		if nn, ok := lt.(hm.NonNullType); ok {
			if listType, ok := nn.Type.(ListType); ok {
				listElemType = listType.Type
			}
		} else if listType, ok := lt.(ListType); ok {
			listElemType = listType.Type
			nullableList = true
		}
		if listElemType != nil {
			// Look up method definition
			def, found := LookupMethod(ListTypeModule, d.Field.Name)
			if !found {
				tv := fresh.Fresh()
				d.SetInferredType(tv)
				return tv, withSuggestions(fmt.Sprintf("list does not have method %q", d.Field.Name), d.Field.Name, builtinMethodNames(ListTypeModule))
			}

			// Build method type with element type substituted for type
			// variable, which a bound on it checks first (sort's).
			listElemType, err = boundedElems(def, listElemType)
			if err != nil {
				return nil, err
			}
			methodType := instantiateListMethod(def, listElemType)
			if def.Name == "sum" {
				// Even a bound reference needs a type for the empty zero.
				d.recordCall(methodType.(*hm.FunctionType))
				d.noteNumeric(ctx, env, d, d, methodType)
				methodType = d.checked
			}
			d.builtinMethodType = methodType.(*hm.FunctionType)

			if d.AutoCall {
				var err error
				var called bool
				methodType, called, err = autoCallFnType(methodType)
				d.keepCallable = !called
				if err != nil {
					return nil, err
				}
			}

			// For nullable list receivers, mark as nullable so the call site
			// propagates null and makes the return type nullable. An
			// auto-called method has no call site: the null propagates here.
			if nullableList {
				d.NullableReceiver = true
				if d.AutoCall {
					methodType, _ = stripNonNull(methodType)
				}
			}

			d.SetInferredType(methodType)
			return methodType, nil
		}

		// Check if receiver is a map type - handle methods on maps specially.
		// Supports both non-null maps (Map[T!]!) and nullable maps (Map[T!]).
		var mapValType hm.Type
		var nullableMap bool
		if nn, ok := lt.(hm.NonNullType); ok {
			if mapType, ok := nn.Type.(MapType); ok {
				mapValType = mapType.Type
			}
		} else if mapType, ok := lt.(MapType); ok {
			mapValType = mapType.Type
			nullableMap = true
		}
		if mapValType != nil {
			def, found := LookupMethod(MapTypeModule, d.Field.Name)
			if !found {
				tv := fresh.Fresh()
				d.SetInferredType(tv)
				return tv, withSuggestions(fmt.Sprintf("map does not have method %q", d.Field.Name), d.Field.Name, builtinMethodNames(MapTypeModule))
			}

			// Build method type with the value type substituted for 'a'.
			methodType := instantiateListMethod(def, mapValType)
			d.builtinMethodType = methodType.(*hm.FunctionType)

			if d.AutoCall {
				var err error
				var called bool
				methodType, called, err = autoCallFnType(methodType)
				d.keepCallable = !called
				if err != nil {
					return nil, err
				}
			}

			if nullableMap {
				d.NullableReceiver = true
				if d.AutoCall {
					methodType, _ = stripNonNull(methodType)
				}
			}

			d.SetInferredType(methodType)
			return methodType, nil
		}

		// GraphQL object lists are not directly iterable: callers must first
		// select fields on the elements (e.g. value.{{id}}) to convert them
		// into a regular list. Detect this case before falling through to
		// the env path, which would surface a confusing internal error.
		var gqlListReceiver bool
		if nn, ok := lt.(hm.NonNullType); ok {
			_, gqlListReceiver = nn.Type.(GraphQLListType)
		} else {
			_, gqlListReceiver = lt.(GraphQLListType)
		}
		if gqlListReceiver {
			if describesGraphQL(ctx) {
				// Nothing is fetched here to compute with.
				return nil, fmt.Errorf("on the web target a list of GraphQL objects can't be held, nor computed with (.%s): select its elements' fields, %s.{{ ... }}, and compute with the data where the query is fetched (.map)", d.Field.Name, shortSource(d.Receiver, "it"))
			}
			if _, found := LookupMethod(ListTypeModule, d.Field.Name); found {
				return nil, fmt.Errorf("cannot call list method %q directly on a GraphQL object list; select fields on its elements first, e.g. value.{{id}}.%s", d.Field.Name, d.Field.Name)
			}
			return nil, fmt.Errorf("cannot select %q from a GraphQL object list; select fields on its elements first, e.g. value.{{id}}", d.Field.Name)
		}

		// Check if receiver is nullable or non-null
		var rec TypeScope
		var isNullable bool

		if _, ok := unwrapNonNull(lt).(DecodedType); ok {
			return nil, fmt.Errorf("cannot select %q from decoded data (%s) before giving it a type; cast it to the type it has first, e.g. `(data :: T).%s`", d.Field.Name, lt, d.Field.Name)
		}

		if nn, ok := lt.(hm.NonNullType); ok {
			// Non-null receiver
			envType, ok := nn.Type.(TypeScope)
			if !ok {
				return nil, cannotSelectError(ctx, env, d.Receiver, d.Field.Name, lt)
			}
			rec = envType
			isNullable = false
		} else if envType, ok := lt.(TypeScope); ok {
			// Nullable receiver - inherit nullability
			rec = envType
			isNullable = true
			d.NullableReceiver = true
		} else {
			return nil, cannotSelectError(ctx, env, d.Receiver, d.Field.Name, lt)
		}

		d.receiverType, _ = rec.(*Type)
		scheme, found := rec.SchemeOf(d.Field.Name)
		if mod, ok := rec.(*Type); ok && mod.Kind == EnumKind {
			// An enum value has no members: the enum's values (and
			// `values`) belong to its namespace, the enum's name.
			tv := fresh.Fresh()
			d.SetInferredType(tv)
			if found {
				return tv, fmt.Errorf("a %s value has no field %q; %s belongs to the enum itself (%s.%s)",
					mod, d.Field.Name, d.Field.Name, mod, d.Field.Name)
			}
			return tv, fmt.Errorf("a %s value has no field %q", mod, d.Field.Name)
		}
		if !found {
			// Return a type variable to allow downstream inference to continue
			tv := fresh.Fresh()
			d.SetInferredType(tv)
			if mod, ok := rec.(*Type); ok && mod.fragment != nil && mod.fragment.failed {
				// Its record has no fields because its body failed, which
				// is reported there.
				return tv, &poisonedError{Name: mod.fragment.Name.Name}
			}
			if mod, ok := rec.(*Type); ok && mod.IsMeta() {
				// The meta-type prints as the type's own name; say which.
				if _, isMember := mod.InstanceType().LocalSchemeOf(d.Field.Name); isMember {
					return tv, fmt.Errorf("field %q belongs to values of %s, not to %s itself", d.Field.Name, mod, mod)
				}
				if hint := shadowedPreludeMemberHint(mod.InstanceType(), func(p *Type) bool {
					// A type's name holds its statics, on its meta-type.
					if p.meta == nil {
						return false
					}
					_, ok := p.meta.LocalSchemeOf(d.Field.Name)
					return ok
				}, func(p *Type) bool {
					// A namespace module's name holds its own members.
					_, ok := p.LocalSchemeOf(d.Field.Name)
					return ok
				}); hint != "" {
					return tv, fmt.Errorf("field %q not found in %s; %s", d.Field.Name, rec, hint)
				}
			}
			if owner, ok := receiverTypeName(env, d.Receiver); ok {
				if err := privateStaticError(ctx, owner, d.Field.Name); err != nil {
					return tv, err
				}
			}
			notFound := fieldNotFoundError(ctx, d.Field.Name, rec, receiverStaticNames(ctx, env, d.Receiver)...)
			if len(similarNames(d.Field.Name, memberNames(ctx, rec))) > 0 {
				// A member misspelled (`q.documnt`), of a Query too.
				return tv, notFound
			}
			return tv, queryAsData(ctx, lt, notFound)
		}
		if err := checkMemberAccessible(ctx, rec, d.Field.Name); err != nil {
			return nil, err
		}
		if conflicts := selectedValueConflicts(rec, d.Field.Name); len(conflicts) > 0 {
			return nil, ambiguousValueErrorIn(fmt.Sprint(rec), d.Field.Name, conflicts)
		}
		d.readsData = dataReaders[scheme]
		if err := webLacksMember(ctx, lt, d.Field.Name, d); err != nil {
			return nil, err
		}
		noteDispatch(ctx, rec, d.Field.Name, d)
		t, mono := scheme.Type()
		if !mono {
			return nil, fmt.Errorf("Select.Infer: type of field %q is not monomorphic", d.Field.Name)
		}
		if _, failed := t.(poisonType); failed {
			// A member whose declaration failed, and said so.
			return nil, &poisonedError{Name: d.Field.Name}
		}
		if err := foreignMemberError(d.Field.Name, t); err != nil {
			return nil, err
		}
		// A stored field of an immutable local's path reads the same each
		// time, so a null check on it holds (see narrowPath).
		if p := receiverPath(ctx, env, d.Receiver); p != nil && storedField(rec, t) {
			d.path = &narrowPath{key: p.key + "." + d.Field.Name, root: p.root}
			if n := activePathNarrowing(env, d.path); n != nil {
				d.SetInferredType(n.Type)
				return n.Type, nil
			}
		}
		if d.AutoCall {
			var err error
			var called bool
			before := t
			t, called, err = d.autoCallInstantiated(ctx, env, d, t)
			d.keepCallable = !called
			if err != nil {
				return nil, err
			}
			if called && fnTypeOf(before) != nil {
				absorbCall(ctx, effectOf(before), d, d.Field.Name)
				absorbEmits(ctx, fnTypeOf(before), d, emitCalleeName(d))
			}
		}

		// If receiver was nullable, make result nullable too
		if isNullable {
			// Remove any existing NonNullType wrapper from the field type. A
			// method read off a nullable receiver is a possibly-null function:
			// a call through the receiver propagates the null (FunCall), but
			// the function itself can't be called once it's taken (`&t.foo`).
			t = Nullable(t)
			d.SetInferredType(t)
			return t, nil
		}

		d.SetInferredType(t)
		return t, nil
	})
}

func (d *Select) DeclaredSymbols() []string {
	return nil // Select expressions don't declare anything
}

func (d *Select) ReferencedSymbols() []string {
	return d.Receiver.ReferencedSymbols()
}

func (d *Select) Body() hm.Expression { return d }

func (d *Select) GetSourceLocation() *SourceLocation { return d.Loc }

// StaticOwner is the type whose static member the selection resolved to
// (Regexp for `Regexp.escape`, JSON for `JSON.encode`), or nil if it selects
// from a value.
func (d *Select) StaticOwner() *Type { return d.staticOwner }

func (d *Select) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	if d.implicit != nil {
		return evalImplicitQuery(ctx, scope, d, d.implicit)
	}
	val, err := d.eval(ctx, scope)
	return assertChainEnd(ctx, d.chainAssert, val, err)
}

func (d *Select) eval(ctx context.Context, scope ValueScope) (Value, error) {
	return WithEvalErrorHandling(ctx, d, func() (Value, error) {
		// Static member: Infer resolved this to a static of a named type. Read
		// it from the type's statics namespace directly, without evaluating the
		// receiver — evaluating it would auto-construct an instance and miss the
		// static entirely.
		if d.staticOwner != nil {
			statics := d.staticOwner.Statics()
			if statics == nil {
				return nil, fmt.Errorf("static %q of %s is unavailable", d.Field.Name, d.staticOwner.Named)
			}
			val, found, err := statics.Lookup(ctx, d.Field.Name)
			if err != nil {
				return nil, err
			}
			if !found {
				return nil, fmt.Errorf("static %q not found in %s", d.Field.Name, d.staticOwner.Named)
			}
			// A static method binds the statics namespace as its receiver, so
			// `self` and bare sibling statics resolve within the block.
			if fnVal, isFn := val.(FunctionValue); isFn {
				val = BoundMethod{Method: fnVal, Receiver: statics}
			}
			// Zero-arg statics auto-call, matching the normal selection path.
			if d.AutoCall && !d.keepCallable && isAutoCallableFn(val) {
				return d.autoCallFn(ctx, scope, val)
			}
			return val, nil
		}

		// Handle normal receiver evaluation
		receiverVal, err := EvalNode(ctx, scope, d.Receiver)
		if err != nil {
			return nil, fmt.Errorf("evaluating receiver: %w", err)
		}

		val, err := (func() (Value, error) {
			switch rec := receiverVal.(type) {
			case NullValue:
				// Null propagation: if receiver is null, result is null
				return NullValue{}, nil

			case ValueScope:
				if val, found, err := rec.Lookup(ctx, d.Field.Name); err != nil {
					return nil, err
				} else if found {
					// Whatever function the slot holds, read through an
					// interface it is typed as the interface's member: the
					// step its type's conformance was checked with.
					if fn, ok := val.(Callable); ok && d.receiverType != nil && d.receiverType.Kind == InterfaceKind {
						val = throughInterface(fn, receiverVal, d.receiverType, d.Field.Name)
					}
					if fnVal, isFunctionValue := val.(FunctionValue); isFunctionValue {
						// A method bound here sees the receiver as this
						// selection's type has it. A delegate the slot was
						// assigned keeps the receiver it was taken from.
						if fnVal.isOwnMethod() {
							fnVal = fnVal.withReceiverType(ctx, d.receiverType, receiverVal)
						}
						// Through `self` itself, bind like a bare reference
						// instead (see bindLexicalSelf): `self` can change
						// generations within a method, and `&self.helper`
						// must read it when called, exactly like `&helper`.
						// Any other receiver is an immutable value, so
						// binding it now is equivalent.
						_, isSelf := d.Receiver.(*SelfKeyword)
						if isSelf && fnVal.IsDynamic && !fnVal.IsBlockArg {
							return fnVal.bindLexicalSelf(ctx, scope), nil
						}
						if !isSelf && !d.fromSelf {
							if dispatched, ok := dispatchMethod(ctx, rec, d.Field.Name, fnVal); ok {
								return dispatched, nil
							}
						}
						return BoundMethod{Method: fnVal, Receiver: rec}, nil
					}
					return val, nil
				}
				if obj, ok := rec.(*Object); ok {
					if t, ok := obj.Mod.(*Type); ok && t.Kind == InputKind {
						// An input object's field left out is absent,
						// and reads as null.
						return NullValue{}, nil
					}
				}
				// this shouldn't happen (should be caught at type checking)
				return nil, fmt.Errorf("module %q does not have a field %q", rec, d.Field.Name)

			case GraphQLValue:
				// Handle GraphQL field selection
				return rec.SelectField(ctx, d.Field.Name)

			case StringValue:
				// Handle methods on string values by looking them up in the evaluation environment
				// The builtin is registered with a special name
				methodKey := fmt.Sprintf("_string_%s_builtin", d.Field.Name)
				if method, found, err := scope.Lookup(ctx, methodKey); err != nil {
					return nil, err
				} else if found {
					if builtinFn, ok := method.(BuiltinFunction); ok {
						// Create a bound method that will pass the string as self
						return BoundBuiltinMethod{Method: builtinFn, Receiver: rec}, nil
					}
				}
				return nil, fmt.Errorf("string value does not have method %q", d.Field.Name)

			case ScalarValue:
				// Methods on custom scalar values dispatch through the builtin
				// registry, then the scalar's Dang-defined methods. Check type
				// identity before using a name-based environment key: a local
				// scalar can have the same name as a builtin (e.g. URL).
				if mod, ok := rec.ScalarType.(*Type); ok {
					if _, registered := LookupMethod(mod, d.Field.Name); registered {
						methodKey := GetMethodKey(mod, d.Field.Name)
						if method, found, err := scope.Lookup(ctx, methodKey); err != nil {
							return nil, err
						} else if found {
							if builtinFn, ok := method.(BuiltinFunction); ok {
								return BoundBuiltinMethod{Method: builtinFn, Receiver: rec}, nil
							}
						}
					}
					if methods := mod.ScalarMethods(); methods != nil {
						if val, found, err := methods.Lookup(ctx, d.Field.Name); err != nil {
							return nil, err
						} else if found {
							if fnVal, ok := val.(FunctionValue); ok {
								return BoundScalarMethod{Method: fnVal, Receiver: rec}, nil
							}
						}
					}
				}
				return nil, fmt.Errorf("%s value does not have method %q", rec.ScalarType.Name(), d.Field.Name)

			case FloatValue:
				// Handle methods on float values by looking them up in the evaluation environment
				// The builtin is registered with a special name
				methodKey := fmt.Sprintf("_float_%s_builtin", d.Field.Name)
				if method, found, err := scope.Lookup(ctx, methodKey); err != nil {
					return nil, err
				} else if found {
					if builtinFn, ok := method.(BuiltinFunction); ok {
						// Create a bound method that will pass the float as self
						return BoundBuiltinMethod{Method: builtinFn, Receiver: rec}, nil
					}
				}
				return nil, fmt.Errorf("float value does not have method %q", d.Field.Name)

			case ListValue:
				// Handle methods on list values by looking them up in the evaluation environment
				// The builtin is registered with a special name
				methodKey := fmt.Sprintf("_list_%s_builtin", d.Field.Name)
				if method, found, err := scope.Lookup(ctx, methodKey); err != nil {
					return nil, err
				} else if found {
					if builtinFn, ok := method.(BuiltinFunction); ok {
						return d.bindBuiltinMethod(ctx, builtinFn, rec), nil
					}
				}
				return nil, fmt.Errorf("list value does not have method %q", d.Field.Name)

			case MapValue:
				// Handle methods on map values by looking them up in the evaluation environment
				// The builtin is registered with a special name
				methodKey := fmt.Sprintf("_map_%s_builtin", d.Field.Name)
				if method, found, err := scope.Lookup(ctx, methodKey); err != nil {
					return nil, err
				} else if found {
					if builtinFn, ok := method.(BuiltinFunction); ok {
						return d.bindBuiltinMethod(ctx, builtinFn, rec), nil
					}
				}
				return nil, fmt.Errorf("map value does not have method %q", d.Field.Name)

			default:
				return nil, fmt.Errorf("Select.Eval: cannot select field %q from %T (value: %q). Expected a record or module value, but got %T", d.Field.Name, receiverVal, receiverVal.String(), receiverVal)
			}
		})()
		if err != nil {
			return nil, err
		}

		// Auto-call zero-arity functions when accessed as symbols
		if d.AutoCall && !d.keepCallable && isAutoCallableFn(val) {
			return d.autoCallFn(ctx, scope, withSelectedThrough(val, d.selectedThrough))
		}

		return val, nil
	})
}

func (d *Select) bindBuiltinMethod(ctx context.Context, fn BuiltinFunction, receiver Value) BoundBuiltinMethod {
	if d.builtinMethodType != nil {
		// The registry's signature still has the collection's element variable.
		// Use the signature checked at this selection, resolving variables from
		// an enclosing generic call without modifying the shared builtin value.
		fn.FnType = runtimeType(ctx, d.builtinMethodType).(*hm.FunctionType)
		// The receiver might come from an abstract source that didn't know
		// the element type. The checked sum signature knows which zero to use.
		if list, ok := receiver.(ListValue); ok && d.Field.Name == "sum" && len(list.Elements) == 0 {
			if t := fn.FnType.ReturnType(); isNumeric(unwrapNonNull(t)) {
				list.ElemType = t
				receiver = list
			}
		}
	}
	return BoundBuiltinMethod{Method: fn, Receiver: receiver}
}

func (d *Select) Walk(fn func(Node) bool) {
	if !fn(d) {
		return
	}
	if d.Receiver != nil {
		d.Receiver.Walk(fn)
	}
}

// Index represents list indexing operations like foo[0]
type Index struct {
	InferredTypeHolder
	Receiver Node
	Index    Node
	AutoCall bool
	Loc      *SourceLocation

	// See Symbol.keepCallable: the collection's element signature governs reads.
	keepCallable bool
	callSite

	// written is set on a link of a write path (see markWrittenElements):
	// it is typed as the element itself, since the write raises where a
	// read would be null.
	written bool
}

var _ Node = (*Index)(nil)
var _ Evaluator = (*Index)(nil)

func (i *Index) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	return WithInferErrorHandling(i, func() (hm.Type, error) {
		// Infer the type of the receiver (should be a list)
		receiverType, err := i.Receiver.Infer(ctx, env, fresh)
		if err != nil {
			return nil, fmt.Errorf("Index.Infer receiver: %w", err)
		}

		// Infer the type of the index
		indexType, err := i.Index.Infer(ctx, env, fresh)
		if err != nil {
			return nil, fmt.Errorf("Index.Infer index: %w", err)
		}

		// Extract element/value type from the receiver. Maps are indexed by
		// String!, lists by Int!.
		var elementType hm.Type

		unwrapped := receiverType
		if nonNull, ok := receiverType.(hm.NonNullType); ok {
			unwrapped = nonNull.Type
		}

		switch recv := unwrapped.(type) {
		case ListType:
			intType, err := NonNullTypeNode{&NamedTypeNode{nil, "Int", i.Index.GetSourceLocation()}}.Infer(ctx, env, fresh)
			if err != nil {
				return nil, err
			}
			if _, err := hm.Assignable(indexType, intType); err != nil {
				return nil, fmt.Errorf("list index must be Int!, got %s", indexType)
			}
			elementType = recv.Type
		case MapType:
			strType, err := NonNullTypeNode{&NamedTypeNode{nil, "String", i.Index.GetSourceLocation()}}.Infer(ctx, env, fresh)
			if err != nil {
				return nil, err
			}
			if _, err := hm.Assignable(indexType, strType); err != nil {
				return nil, fmt.Errorf("map key must be String!, got %s", indexType)
			}
			elementType = recv.Type
		default:
			return nil, queryAsData(ctx, receiverType, fmt.Errorf("cannot index non-collection type %s", receiverType))
		}

		// Apply auto-call if needed
		if i.AutoCall {
			var err error
			var called bool
			elementType, called, err = i.autoCallInstantiated(ctx, env, i, elementType)
			i.keepCallable = !called
			if err != nil {
				return nil, err
			}
		}

		if i.written {
			i.SetInferredType(elementType)
			return elementType, nil
		}

		// Indexing can fail (out of bounds) and the receiver may be null, so
		// the result is the nullable element type — a nullable type variable
		// while the element type is still open (`a?` for `a` or `a!`), so
		// operators can tell.
		resultType := hm.Nullable(elementType)
		i.SetInferredType(resultType)
		return resultType, nil
	})
}

func (i *Index) DeclaredSymbols() []string {
	return nil // Index expressions don't declare anything
}

func (i *Index) ReferencedSymbols() []string {
	var symbols []string
	symbols = append(symbols, i.Receiver.ReferencedSymbols()...)
	symbols = append(symbols, i.Index.ReferencedSymbols()...)
	return symbols
}

func (i *Index) Body() hm.Expression { return i }

func (i *Index) GetSourceLocation() *SourceLocation { return i.Loc }

func (i *Index) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	return WithEvalErrorHandling(ctx, i, func() (Value, error) {
		// Evaluate the receiver
		receiverVal, err := EvalNode(ctx, scope, i.Receiver)
		if err != nil {
			return nil, fmt.Errorf("evaluating receiver: %w", err)
		}

		// Handle null receiver
		if _, ok := receiverVal.(NullValue); ok {
			return NullValue{}, nil
		}

		// Evaluate the index
		indexVal, err := EvalNode(ctx, scope, i.Index)
		if err != nil {
			return nil, fmt.Errorf("evaluating index: %w", err)
		}

		// Map indexing: look up by string key, null if absent.
		if mapVal, ok := receiverVal.(MapValue); ok {
			keyVal, ok := indexVal.(StringValue)
			if !ok {
				return nil, fmt.Errorf("map key must be a string, got %T", indexVal)
			}
			element, found := mapVal.Get(keyVal.Val)
			if !found {
				return NullValue{}, nil
			}
			if i.AutoCall && !i.keepCallable && isAutoCallableFn(element) {
				return i.autoCallFn(ctx, scope, element)
			}
			return element, nil
		}

		// Check that receiver is a list
		listVal, ok := receiverVal.(ListValue)
		if !ok {
			return nil, fmt.Errorf("cannot index non-collection value of type %T", receiverVal)
		}

		// Check that index is an integer
		intVal, ok := indexVal.(IntValue)
		if !ok {
			return nil, fmt.Errorf("index must be an integer, got %T", indexVal)
		}

		// Check bounds
		idx := int(intVal.Val)
		if idx < 0 || idx >= len(listVal.Elements) {
			// Return null for out-of-bounds access (nullable behavior)
			return NullValue{}, nil
		}

		// Get the element
		element := listVal.Elements[idx]

		// Auto-call zero-arity functions when accessed
		if i.AutoCall && !i.keepCallable && isAutoCallableFn(element) {
			return i.autoCallFn(ctx, scope, element)
		}

		return element, nil
	})
}

func (i *Index) Walk(fn func(Node) bool) {
	if !fn(i) {
		return
	}
	i.Receiver.Walk(fn)
	i.Index.Walk(fn)
}

// DotApply is dot-block application: `receiver.{ block }`. It calls the block
// with the receiver as its single argument, so `foo.{ x => bar(x) }` and
// `foo.{ bar(_) }` both mean `bar(foo)`. It sits at `.`'s precedence (a sibling
// of selection and method calls in SelectOrCall), so it interleaves with real
// method calls in a single chain.
type DotApply struct {
	InferredTypeHolder
	Receiver Node
	Block    *BlockArg
	Loc      *SourceLocation
}

var _ Node = (*DotApply)(nil)
var _ Evaluator = (*DotApply)(nil)

func (d *DotApply) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	return WithInferErrorHandling(d, func() (hm.Type, error) {
		receiverType, err := d.Receiver.Infer(ctx, env, fresh)
		if err != nil {
			return nil, err
		}

		// Dot-block supplies exactly one value, so the block must take 0 or 1
		// parameters; 2+ is an error.
		if len(d.Block.Args) > 1 {
			return nil, NewInferError(
				fmt.Errorf("dot-block takes a single value, but the block declares %d parameters",
					len(d.Block.Args)),
				d.Block,
			)
		}

		// The receiver is the block's single argument. Unlike selection,
		// dot-block does not short-circuit on null: the receiver type (nullable
		// or not) passes straight through to the parameter, letting the block
		// decide what to do with null.
		d.Block.ExpectedParamTypes = []hm.Type{receiverType}
		if _, err := d.Block.Infer(ctx, env, fresh); err != nil {
			return nil, err
		}

		result := d.Block.Inferred.Ret(false)
		d.SetInferredType(result)
		return result, nil
	})
}

func (d *DotApply) DeclaredSymbols() []string {
	return nil
}

func (d *DotApply) ReferencedSymbols() []string {
	var symbols []string
	symbols = append(symbols, d.Receiver.ReferencedSymbols()...)
	symbols = append(symbols, d.Block.ReferencedSymbols()...)
	return symbols
}

func (d *DotApply) Body() hm.Expression { return d }

func (d *DotApply) GetSourceLocation() *SourceLocation { return d.Loc }

func (d *DotApply) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	return WithEvalErrorHandling(ctx, d, func() (Value, error) {
		receiverVal, err := EvalNode(ctx, scope, d.Receiver)
		if err != nil {
			return nil, err
		}

		blockVal, err := d.Block.Eval(ctx, scope)
		if err != nil {
			return nil, err
		}

		fn, ok := blockVal.(Callable)
		if !ok {
			return nil, fmt.Errorf("dot-block did not evaluate to a callable, got %T", blockVal)
		}

		// Apply the block to the receiver as its single argument. The receiver
		// is bound even when null (no short-circuit).
		return callFunc(ctx, fn, receiverVal)
	})
}

func (d *DotApply) Walk(fn func(Node) bool) {
	if !fn(d) {
		return
	}
	d.Receiver.Walk(fn)
	d.Block.Walk(fn)
}

// FieldSelection represents a field name in an object selection
type FieldSelection struct {
	InferredTypeHolder
	Alias     string           // GraphQL-style output name; "" means use Name
	Name      string           // The field actually selected off the receiver
	Args      Record           // For arguments like repositories(first: 100)
	Selection *ObjectSelection // For nested selections like profile.{{bio, avatar}}
	Loc       *SourceLocation

	// InferredCall is the call resolved against the receiver's static type,
	// or nil for a field without arguments. Its Select has a type-only
	// receiver: evaluation supplies the current value in its place.
	InferredCall *FunCall

	// Passed to the synthetic Select used to evaluate an argumentless field.
	receiverType *Type
	keepCallable bool
	callSite

	// origin is set on a copy of a field of a named fragment's body, made
	// where the fragment is spread: its arguments belong to the fragment's
	// declaration (see spreadOrigin). Nil for a field written in the
	// selection itself.
	origin *spreadOrigin
	// merged lists the fields a merge of same-keyed fields stands for (see
	// mergeSelectionFields), so that each gets the inferred type.
	merged []*FieldSelection
}

func (f *FieldSelection) GetSourceLocation() *SourceLocation { return f.Loc }

// OutputKey is the name this field is bound to in the resulting record: the
// alias when one is given (`full: name`), otherwise the field name itself
// (`name`, which is sugar for `name: name`). This keeps selection aligned with
// record literals, where `{{ foo }}` is shorthand for `{{ foo: foo }}`.
func (f *FieldSelection) OutputKey() string {
	if f.Alias != "" {
		return f.Alias
	}
	return f.Name
}

// InlineFragment represents a type-conditional selection like ... on User {{ name, email }}
type InlineFragment struct {
	TypeName  *Symbol
	Qualifier string // Optional import/module qualifier (e.g. "Dagger" in ... on Dagger.Editor)
	// Items is the body as written: fields and named fragment spreads.
	Items []SelectionItem
	// Fields are the fields the body selects, spreads expanded (see
	// expandSelection); the parser sets them to the fields written.
	Fields  []*FieldSelection
	NonNull bool // Whether the type assertion is non-null (... on Container!)
	Loc     *SourceLocation

	Inferred *Type // The concrete type module for this fragment

	// spreads are the named fragments spread into the body, whose
	// conditions the fragment's type must satisfy.
	spreads []appliedSpread
}

func (f *InlineFragment) GetSourceLocation() *SourceLocation { return f.Loc }

// ObjectSelection represents multi-field selection like obj.{{field1, field2}}
// or union selection like obj.{{... on User {{ name }}, ... on Post {{ title }}}}
type ObjectSelection struct {
	InferredTypeHolder
	Receiver Node
	// Items is the body as written: fields, inline fragments and named
	// fragment spreads, in source order. The formatter and the editor
	// tooling read it.
	Items []SelectionItem
	// Fields and InlineFragments are what the body selects: its items with
	// named fragments expanded and same-keyed fields merged, computed from
	// Items by inference (see expandSelection). The parser sets them to the
	// fields and inline fragments written. Evaluation, query building and
	// the JS backend read only these.
	Fields          []*FieldSelection
	InlineFragments []*InlineFragment // For union/interface inline fragments
	Loc             *SourceLocation

	Inferred         *Type
	IsList           bool // TODO respect
	ElementIsNonNull bool // Whether list elements are non-null (only used when IsList is true)

	// spreads are the named fragments spread directly into this body, whose
	// conditions the receiver must satisfy.
	spreads []appliedSpread

	// chainAssert: see FunCall's.
	chainAssert *NonNullAssert

	// implicit is the plan of the query the selection describes, when it
	// is an implicit query block (see implicit_query.go).
	implicit *queryPlan
}

var _ Node = (*ObjectSelection)(nil)
var _ Evaluator = (*ObjectSelection)(nil)

func (o *ObjectSelection) DeclaredSymbols() []string {
	return nil // Object selections don't declare anything
}

func (o *ObjectSelection) ReferencedSymbols() []string {
	var symbols []string
	if o.Receiver != nil {
		symbols = o.Receiver.ReferencedSymbols()
	}
	return append(symbols, o.bodySymbols()...)
}

// bodySymbols are the names the body refers to: its inline fragments' types
// and the named fragments it spreads, nested selections' included.
func (o *ObjectSelection) bodySymbols() []string {
	var symbols []string
	var items func([]SelectionItem)
	items = func(list []SelectionItem) {
		for _, item := range list {
			switch it := item.(type) {
			case *InlineFragment:
				symbols = append(symbols, it.TypeName.Name)
				items(it.Items)
			case *FragmentSpread:
				symbols = append(symbols, it.ReferencedSymbols()...)
			case *FieldSelection:
				if it.Selection != nil {
					items(it.Selection.sourceItems())
				}
			}
		}
	}
	items(o.sourceItems())
	return symbols
}

func (o *ObjectSelection) Body() hm.Expression { return o }

func (o *ObjectSelection) GetSourceLocation() *SourceLocation { return o.Loc }

func (o *ObjectSelection) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	return WithInferErrorHandling(o, func() (hm.Type, error) {
		o.implicit = nil
		markSelectedThrough(o.Receiver)

		// Infer the type of the receiver
		receiverType, err := o.Receiver.Infer(ctx, env, fresh)
		if err != nil {
			return nil, fmt.Errorf("ObjectSelection.Infer: %w", err)
		}
		// A selection of GraphQL may be a query, and its fields' arguments
		// then are the query's (see implicit_query.go).
		gql := selectsGraphQL(receiverType)
		outer := ctx
		if gql && describesGraphQL(ctx) {
			ctx = withinQueryBlock(ctx)
		}
		// A selection from an import selects from its root fields: its
		// Query type's, which fragments on Query apply to.
		if q := importQueryRoot(receiverType); q != nil {
			receiverType = hm.NonNullType{Type: q}
		}

		// Named fragments are spread before anything else: the rest sees
		// the fields they stand for.
		if err := expandSelection(ctx, o, env); err != nil {
			return nil, err
		}
		t, err := o.inferOn(ctx, receiverType, env, fresh)
		if err != nil {
			return nil, queryAsData(outer, receiverType, err)
		}
		o.chainAssert = nil
		if gql {
			own := t
			if t, o.chainAssert = endChain(o, t); o.chainAssert != nil {
				o.SetInferredType(t)
			}
			// What it selects is data: nothing continues the query. (A lazy
			// inline fragment, `.{{ ... on Post }}`, narrows to an object,
			// but checks the type with a request of its own: off a
			// mutation, that is the mutation sent, so it ends there too.)
			implicit, qt, err := inferImplicitQuery(outer, env, o, own, false)
			if err != nil {
				return nil, err
			}
			if o.implicit = implicit; implicit != nil {
				t, o.chainAssert = qt, nil
			}
		}
		return t, nil
	})
}

// inferOn infers the body, its named fragments already expanded, as a
// selection from a value of receiverType. Infer calls it with its receiver's
// type; a named fragment's declaration with its type condition.
func (o *ObjectSelection) inferOn(ctx context.Context, receiverType hm.Type, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	// Handle inline fragments (union/interface selection)
	if len(o.InlineFragments) > 0 {
		return o.inferInlineFragments(ctx, receiverType, env, fresh)
	}

	// Handle regular object types
	t, err := o.inferSelectionType(ctx, receiverType, env, fresh)
	if err != nil {
		return nil, err
	}

	// If this is a list selection, wrap the result in a list type
	var resultType hm.Type
	if o.IsList {
		// Wrap the element module in NonNullType if elements are non-null
		var elementType hm.Type = t
		if o.ElementIsNonNull {
			elementType = hm.NonNullType{Type: t}
		}

		listType := ListType{Type: elementType}

		// If receiver was nullable, make result nullable too
		if _, ok := receiverType.(hm.NonNullType); ok {
			// Receiver was non-null, result should be non-null list
			resultType = hm.NonNullType{Type: listType}
		} else {
			// Receiver was nullable, result should be nullable list
			resultType = listType
		}
	} else {
		// If receiver was nullable, make result nullable too
		if _, ok := receiverType.(hm.NonNullType); ok {
			// Receiver was non-null, result should be non-null
			resultType = hm.NonNullType{Type: t}
		} else {
			// Receiver was nullable, result should be nullable
			resultType = t
		}
	}
	o.SetInferredType(resultType)
	return resultType, nil
}

// markSelectedThrough flags the call that produces the receiver of a selection
// — `.field`, `.method(...)` or `.{{ }}` — so that a GraphQL object field
// called there skips its null probe. Whatever runs the chain later reveals
// the null instead: a leaf field resolves to null, a `.{{ }}` projection
// returns null, and a handle that escapes the chain is probed once at its end
// (see GraphQLFunction.Call). Only the outermost call is flagged — the
// receiver's own receiver is flagged by its own selection, and argument
// expressions are separate nodes that keep probing as usual.
func markSelectedThrough(node Node) {
	switch n := node.(type) {
	case *Grouped:
		if a, ok := unwrapGrouped(n.Expr).(*NonNullAssert); ok {
			// Parentheses end a mutation's chain at the `!` (see
			// NonNullAssert.chained).
			a.selectedThrough = true
			return
		}
		markSelectedThrough(n.Expr)
	case *FunCall:
		n.selectedThrough = true
	case *Select:
		n.selectedThrough = true
	case *Symbol:
		n.selectedThrough = true
	case *NonNullAssert:
		// Not passed on here: the assertion decides (see
		// NonNullAssert.chained).
		n.selectedThrough = true
		n.selectedDirectly = true
	}
}

// unmarkSelectedThrough undoes markSelectedThrough of node.
func unmarkSelectedThrough(node Node) {
	switch n := node.(type) {
	case *Grouped:
		unmarkSelectedThrough(n.Expr)
	case *FunCall:
		n.selectedThrough = false
	case *Select:
		n.selectedThrough = false
	case *Symbol:
		n.selectedThrough = false
	case *NonNullAssert:
		n.selectedThrough = false
		n.selectedDirectly = false
	}
}

// markCalled flags the callee of a call: a name or a selection that the call
// goes on from, as a selection goes on from its receiver (see
// markSelectedThrough). A GraphQL field there is part of the call's
// expression, not one of its own (see implicit_query.go).
func markCalled(node Node) {
	switch n := node.(type) {
	case *Grouped:
		markCalled(n.Expr)
	case *Select:
		n.called = true
	case *Symbol:
		n.called = true
	}
}

// inferInlineFragments validates inline fragment selections on a union or interface type.
// The result type preserves the union/interface type and list wrapping from the receiver.
func (o *ObjectSelection) inferInlineFragments(ctx context.Context, receiverType hm.Type, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	// Unwrap list and non-null to find the element type
	unwrapped := receiverType
	isList := false
	elementIsNonNull := false
	receiverIsNonNull := false
	if nn, ok := unwrapped.(hm.NonNullType); ok {
		receiverIsNonNull = true
		unwrapped = nn.Type
	}
	if lt, ok := unwrapped.(ListType); ok {
		isList = true
		unwrapped = lt.Type
		if nn, ok := unwrapped.(hm.NonNullType); ok {
			elementIsNonNull = true
			unwrapped = nn.Type
		}
	} else if lt, ok := unwrapped.(GraphQLListType); ok {
		isList = true
		unwrapped = lt.Type
		if nn, ok := unwrapped.(hm.NonNullType); ok {
			elementIsNonNull = true
			unwrapped = nn.Type
		}
	}

	// The element type must be a union or interface
	unionOrIface, ok := unwrapped.(*Type)
	if !ok {
		return nil, NewInferError(fmt.Errorf("inline fragments require a union or interface type, got %s", unwrapped), o.Receiver)
	}
	if unionOrIface.Kind != UnionKind && unionOrIface.Kind != InterfaceKind {
		return nil, NewInferError(fmt.Errorf("inline fragments require a union or interface type, got %s type %s", unionOrIface.Kind, unionOrIface), o.Receiver)
	}
	if err := checkSpreads(ctx, o.spreads, unionOrIface); err != nil {
		return nil, err
	}

	// Create a narrowed union whose members only have the selected fields.
	// This ensures downstream code (e.g. case type patterns) can only access
	// fields that were actually selected in the inline fragment.
	narrowedUnion := NewType(unionOrIface.Name(), UnionKind)
	narrowedUnion.Qualifier = unionOrIface.Qualifier
	narrowedUnion.narrowedFrom = unionOrIface

	// Validate each fragment
	for _, frag := range o.InlineFragments {
		memberMod, err := resolveInlineFragmentMemberType(unionOrIface, frag.TypeName.Name)
		if err != nil {
			return nil, NewInferError(err, frag.TypeName)
		}

		if len(frag.Fields) == 0 {
			// Lazy inline fragment: no field sub-selection, use the full concrete type.
			// This allows chaining further calls on the result as a GraphQLValue.
			narrowedUnion.LinkMember(memberMod)
			frag.Inferred = memberMod
		} else {
			// Create a narrowed module with only the selected fields.
			// Link back to the canonical type for runtime matching.
			narrowedMember := NewType(memberMod.Name(), ObjectKind)
			narrowedMember.Qualifier = memberMod.Qualifier
			narrowedMember.SourceSchema = memberMod.SourceSchema
			narrowedMember.Canonical = memberMod

			if err := checkSpreads(ctx, frag.spreads, memberMod); err != nil {
				return nil, err
			}

			// Validate each field in the fragment exists on the concrete type
			// and add it to the narrowed module (including nested selections)
			for _, field := range frag.Fields {
				fieldType, err := o.inferFieldType(withFieldFrame(ctx, nil), field, memberMod, env, fresh)
				if err != nil {
					// A field missing from the concrete type gets a message
					// naming it; any other error (in its arguments, say)
					// stands as reported.
					if _, found := memberMod.SchemeOf(field.Name); !found {
						return nil, fieldInferError(fmt.Errorf("field %s not found on type %s", field.Name, memberMod), field)
					}
					return nil, err
				}
				field.setMergedTypes(fieldType)
				narrowedMember.Add(field.OutputKey(), hm.NewScheme(nil, fieldType))
				narrowedMember.SetVisibility(field.OutputKey(), PublicVisibility)
			}

			narrowedUnion.LinkMember(narrowedMember)
			frag.Inferred = narrowedMember
		}
	}

	o.IsList = isList
	o.ElementIsNonNull = elementIsNonNull

	// For a single lazy fragment (no fields), the result type is the concrete type directly,
	// not wrapped in a union. This enables chaining as a GraphQLValue.
	// Nullability is driven by the fragment's NonNull flag (... on Container!).
	if len(o.InlineFragments) == 1 && len(o.InlineFragments[0].Fields) == 0 {
		frag := o.InlineFragments[0]
		var resultType hm.Type = frag.Inferred
		if frag.NonNull {
			resultType = hm.NonNullType{Type: resultType}
		}
		o.IsList = isList
		o.ElementIsNonNull = elementIsNonNull
		o.SetInferredType(resultType)
		return resultType, nil
	}

	var baseType hm.Type = narrowedUnion

	// The result type preserves list/non-null wrapping from the receiver
	resultType := baseType
	if isList {
		elemType := baseType
		if elementIsNonNull {
			elemType = hm.NonNullType{Type: elemType}
		}
		resultType = ListType{Type: elemType}
	}
	if receiverIsNonNull {
		resultType = hm.NonNullType{Type: resultType}
	}

	o.SetInferredType(resultType)
	return resultType, nil
}

func resolveInlineFragmentMemberType(receiver *Type, typeName string) (*Type, error) {
	switch receiver.Kind {
	case UnionKind:
		if member, found := findMemberModuleByName(receiver.GetMembers(), typeName); found {
			return member, nil
		}
		return nil, fmt.Errorf("type %s is not a member of union %s", typeName, receiver)
	case InterfaceKind:
		if implementer, found := findMemberModuleByName(receiver.GetImplementers(), typeName); found {
			return implementer, nil
		}
		return nil, fmt.Errorf("type %s does not implement interface %s", typeName, receiver)
	default:
		return nil, fmt.Errorf("inline fragments require a union or interface type, got %s type %s", receiver.Kind, receiver)
	}
}

func findMemberModuleByName(members []TypeScope, typeName string) (*Type, bool) {
	for _, member := range members {
		if member.Name() != typeName {
			continue
		}
		memberMod, ok := member.(*Type)
		if !ok {
			return nil, false
		}
		return memberMod, true
	}
	return nil, false
}

func (o *ObjectSelection) inferSelectionType(ctx context.Context, receiverType hm.Type, env hm.Env, fresh hm.Fresher) (*Type, error) {
	// Check if receiver is nullable or non-null
	var rec TypeScope

	// Handle list types - apply selection to each element
	var innerType hm.Type
	var elementIsNonNull bool
	if nonNullType, ok := receiverType.(hm.NonNullType); ok {
		receiverType = nonNullType.Type
	}
	if listType, ok := receiverType.(ListType); ok {
		innerType = listType.Type
		// Check if element type is non-null
		_, elementIsNonNull = innerType.(hm.NonNullType)
	} else if gqlListType, ok := receiverType.(GraphQLListType); ok {
		// GraphQL lists can be converted to regular lists via object selection
		innerType = gqlListType.Type
		// Check if element type is non-null
		_, elementIsNonNull = innerType.(hm.NonNullType)
	}

	if innerType != nil {
		elementType, err := o.inferSelectionType(ctx, innerType, env, fresh)
		if err != nil {
			return nil, err
		}

		// Store both the module and whether elements are non-null
		// We'll use elementIsNonNull in the caller to wrap appropriately
		o.Inferred = elementType
		o.IsList = true
		o.ElementIsNonNull = elementIsNonNull
		return elementType, nil
	}

	if nn, ok := receiverType.(hm.NonNullType); ok {
		// Non-null receiver
		envType, ok := nn.Type.(TypeScope)
		if !ok {
			return nil, fmt.Errorf("ObjectSelection.inferSelectionType: expected TypeScope, got %T", nn.Type)
		}
		rec = envType
	} else if envType, ok := receiverType.(TypeScope); ok {
		// Nullable receiver - we can still infer the selection type from the underlying type
		rec = envType
	} else {
		return nil, fmt.Errorf("ObjectSelection.inferSelectionType: expected NonNullType or TypeScope, got %T", receiverType)
	}

	if err := checkSpreads(ctx, o.spreads, rec); err != nil {
		return nil, err
	}

	mod := newRecordType()
	for _, field := range o.Fields {
		// Selected fields (and list elements) evaluate concurrently.
		fieldType, err := o.inferFieldType(withFieldFrame(ctx, nil), field, rec, env, fresh)
		if err != nil {
			return nil, err
		}
		field.setMergedTypes(fieldType)
		mod.Add(field.OutputKey(), hm.NewScheme(nil, fieldType))
		// A selection is a record: its fields are public data.
		mod.SetVisibility(field.OutputKey(), PublicVisibility)
	}
	o.Inferred = mod
	return mod, nil
}

// typedNode stands in, during inference, for an expression whose type is
// already known, such as the receiver of a `{{ }}` selection while one of its
// fields is inferred. It is never evaluated.
type typedNode struct {
	InferredTypeHolder
	Type hm.Type
	Loc  *SourceLocation
}

var _ Node = (*typedNode)(nil)

func (n *typedNode) Infer(context.Context, hm.Env, hm.Fresher) (hm.Type, error) {
	n.SetInferredType(n.Type)
	return n.Type, nil
}
func (n *typedNode) Body() hm.Expression                { return n }
func (n *typedNode) GetSourceLocation() *SourceLocation { return n.Loc }
func (n *typedNode) DeclaredSymbols() []string          { return nil }
func (n *typedNode) ReferencedSymbols() []string        { return nil }
func (n *typedNode) Walk(fn func(Node) bool)            { fn(n) }

func (o *ObjectSelection) inferFieldType(ctx context.Context, field *FieldSelection, rec TypeScope, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	var fieldType hm.Type
	var err error

	if t, ok := rec.(hm.Type); ok {
		if err := checkGraphQLRun(ctx, t, field.Name, field); err != nil {
			return nil, err
		}
		if err := webLacksMember(ctx, t, field.Name, field); err != nil {
			return nil, err
		}
	}

	if len(field.Args) > 0 {
		// Field has arguments: infer it as the call evaluation makes,
		// `<receiver>.field(args)`. Only the field name is looked up on the
		// receiver; the arguments are expressions of the enclosing scope.
		funCall := &FunCall{
			Fun: &Select{
				Receiver: &typedNode{Type: hm.NonNullType{Type: rec}, Loc: field.Loc},
				Field:    &Symbol{Name: field.Name, Loc: field.Loc},
				Loc:      field.Loc,
			},
			Args:            field.Args,
			Loc:             field.Loc,
			selectedThrough: field.Selection != nil,
		}
		// A named fragment's arguments are expressions of its declaration.
		fieldType, err = funCall.Infer(ctx, field.origin.argEnv(env), fresh)
		if err != nil {
			return nil, fieldInferError(err, field)
		}
		field.InferredCall = funCall
	} else {
		// No arguments - use symbol directly as before. The name is the
		// receiver's field, not one in scope, so no type body's field-default
		// scope applies to it, even when the receiver is an instance of a
		// type whose body is being inferred. It's a selection, so the same
		// visibility rule as `x.name` applies.
		if err := checkMemberAccessible(ctx, rec, field.Name); err != nil {
			return nil, fieldInferError(err, field)
		}
		symbol := &Symbol{
			Name:     field.Name,
			AutoCall: true,
			Loc:      field.Loc,
		}
		fieldType, err = symbol.Infer(outsideTypeBodies(ctx), rec, fresh)
		if err != nil {
			var notFound *nameNotFoundError
			if errors.As(err, &notFound) && notFound.Name == field.Name {
				// A field of the receiver, not a name in scope.
				return nil, fieldInferError(fieldNotFoundError(ctx, field.Name, rec), field)
			}
			return nil, fieldInferError(err, field)
		}
		field.receiverType, _ = rec.(*Type)
		field.keepCallable = symbol.keepCallable
		field.callSite = symbol.callSite
	}

	// Symbol.Infer and FunCall.Infer already account for the invocation
	// performed by evaluation. Its result may itself be a function; do not
	// infer a second call that evaluation never makes.
	ret := fieldType

	// Handle nested selections
	if field.Selection != nil {
		// Set the receiver for the nested selection to match the field we're selecting from
		field.Selection.Receiver = nil // Will be inferred from the receiver type

		if len(field.Selection.InlineFragments) > 0 {
			// Nested inline fragments: infer as union/interface type
			t, err := field.Selection.inferInlineFragments(ctx, ret, env, fresh)
			if err != nil {
				return nil, err
			}
			return t, nil
		}

		t, err := field.Selection.inferSelectionType(ctx, ret, env, fresh)
		if err != nil {
			return nil, err
		}

		// A selection on a nullable field is null when the field is, as
		// evaluation has it (see ObjectSelection.nullResult).
		_, fieldNonNull := ret.(hm.NonNullType)
		var selType hm.Type = t
		if field.Selection.IsList {
			// If the nested selection is on a list, wrap the result in a list
			// type.
			var elementType hm.Type = t
			if field.Selection.ElementIsNonNull {
				elementType = hm.NonNullType{Type: elementType}
			}
			selType = ListType{Type: elementType}
		}
		if fieldNonNull {
			selType = hm.NonNullType{Type: selType}
		}
		// Recorded by the lists it builds (see recordedElemType).
		field.Selection.SetInferredType(selType)
		return selType, nil
	}

	return ret, nil
}

func (o *ObjectSelection) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	if o.implicit != nil {
		return evalImplicitQuery(ctx, scope, o, o.implicit)
	}
	val, err := o.eval(ctx, scope)
	return assertChainEnd(ctx, o.chainAssert, val, err)
}

func (o *ObjectSelection) eval(ctx context.Context, scope ValueScope) (Value, error) {
	return WithEvalErrorHandling(ctx, o, func() (Value, error) {
		receiverVal, err := EvalNode(ctx, scope, o.Receiver)
		if err != nil {
			return nil, fmt.Errorf("ObjectSelection.Eval: %w", err)
		}

		// Handle null values - propagate null
		if _, ok := receiverVal.(NullValue); ok {
			return o.nullResult()
		}

		// Handle inline fragments on GraphQL values
		if len(o.InlineFragments) > 0 {
			if gqlVal, ok := receiverVal.(GraphQLValue); ok {
				return o.evalGraphQLInlineFragments(gqlVal, ctx, scope)
			}
			// For Dang-native values, inline fragments work like regular selection
			// but we need to handle lists. `{{ }}` is always parallel, so apply
			// the fragment to the elements concurrently, failing fast and keeping
			// results in source order.
			if listVal, ok := receiverVal.(ListValue); ok {
				results, err := evalParallel(ctx, len(listVal.Elements), func(ctx context.Context, i int) (Value, error) {
					return o.evalInlineFragmentOnValue(listVal.Elements[i], ctx, scope)
				})
				if err != nil {
					return nil, err
				}
				return ListValue{Elements: results, ElemType: recordedOr(recordedElemType(o.GetInferredType()))}, nil
			}
			return o.evalInlineFragmentOnValue(receiverVal, ctx, scope)
		}

		// Apply the selection. evalSelectionOnValue handles lists (element-wise),
		// GraphQL values (one batched query), objects, and scalar/builtin
		// receivers uniformly.
		return o.evalSelectionOnValue(receiverVal, ctx, scope)
	})
}

// nullResult is the selection's result for a null receiver: null, propagated,
// unless it is a lazy inline fragment selection with a non-null fragment
// (`... on User!`) on a single value. That form asserts the value is of one
// of the fragments' types, and null isn't, just as a mismatched type raises
// in matchLazyInlineFragment.
func (o *ObjectSelection) nullResult() (Value, error) {
	if !o.IsList && o.isLazyInlineFragments() {
		for _, frag := range o.InlineFragments {
			if frag.NonNull {
				return nil, fmt.Errorf("inline fragment type assertion failed: expected one of %s, got null",
					o.inlineFragmentTypeNames())
			}
		}
	}
	return NullValue{}, nil
}

// evalInlineFragmentOnValue handles inline fragment selection on a Dang-native value.
// The value passes through with its original type identity — fragments just validate at compile time.
func (o *ObjectSelection) evalInlineFragmentOnValue(val Value, ctx context.Context, scope ValueScope) (Value, error) {
	modVal, ok := val.(*Object)
	if !ok {
		return nil, fmt.Errorf("inline fragment selection requires an object value, got %T", val)
	}

	// Find the matching fragment based on the concrete type name
	mod, ok := modVal.Mod.(*Type)
	if !ok {
		return nil, fmt.Errorf("inline fragment selection: expected Type, got %T", modVal.Mod)
	}

	for _, frag := range o.InlineFragments {
		if frag.TypeName.Name == mod.Name() {
			if len(frag.Fields) == 0 {
				// Lazy inline fragment: return the value as-is (type assertion only)
				return val, nil
			}
			// The result keeps the concrete type.
			return o.evalFields(modVal, frag.Fields, frag.Inferred, ctx, scope)
		}
	}

	// No fragment matched - check if any fragment requires non-null
	for _, frag := range o.InlineFragments {
		if frag.NonNull {
			return nil, fmt.Errorf("inline fragment type assertion failed: expected one of %s, got %s",
				o.inlineFragmentTypeNames(), mod)
		}
	}

	return NullValue{}, nil
}

// isLazyInlineFragments returns true when all inline fragments have no field
// sub-selections, meaning the result should be a lazy GraphQLValue rather than
// an eagerly-fetched Object.
func (o *ObjectSelection) isLazyInlineFragments() bool {
	for _, frag := range o.InlineFragments {
		if len(frag.Fields) > 0 {
			return false
		}
	}
	return len(o.InlineFragments) > 0
}

// evalGraphQLInlineFragments builds a GraphQL query with __typename and inline fragments,
// executes it, and returns properly-typed results.
func (o *ObjectSelection) evalGraphQLInlineFragments(gqlVal GraphQLValue, ctx context.Context, scope ValueScope) (Value, error) {
	if o.isLazyInlineFragments() {
		return o.evalGraphQLLazyInlineFragments(gqlVal, ctx, scope)
	}

	// Build the query with __typename and inline fragments
	query := gqlVal.QueryChain
	if query == nil {
		return nil, fmt.Errorf("GraphQL inline fragments: no query chain")
	}

	// A handle already narrowed to its concrete type (a probed nullable
	// field, a resolved `case` operand, a `... on T` narrowing) has a chain
	// scoped to that type, where a fragment on any other type is invalid
	// GraphQL. Only its own fragment can match, so only that one is sent;
	// with none, the result is what a server-reported type matching no
	// fragment gives (see unmatchedMember), without a request.
	fragments := o.InlineFragments
	if typeName, ok := gqlVal.concreteObjectTypeName(); ok && !o.IsList {
		frag := o.fragmentFor(typeName)
		if frag == nil {
			return unmatchedMember(), nil
		}
		fragments = []*InlineFragment{frag}
	}

	// { __typename ... on User { name email } ... on Post { title author { name } } }
	query, err := o.buildInlineFragmentQuery(ctx, scope, query, fragments)
	if err != nil {
		return nil, err
	}

	// Execute the query
	var result any
	err = query.Client(gqlVal.Client).Bind(&result).Execute(ctx)
	if err != nil {
		return nil, fmt.Errorf("GraphQL inline fragments: executing query: %w", err)
	}

	// Convert results to properly-typed Objects
	return o.convertInlineFragmentResult(result, gqlVal.Schema, gqlVal.TypeScope, gqlVal.Client, gqlVal.fieldName())
}

// evalGraphQLLazyInlineFragments handles inline fragments with no field sub-selections.
// It queries only __typename to determine the concrete type, then returns a GraphQLValue
// that can be chained further. If the runtime type doesn't match any fragment, returns
// null (for nullable receivers) or an error (for non-null receivers).
func (o *ObjectSelection) evalGraphQLLazyInlineFragments(gqlVal GraphQLValue, ctx context.Context, scope ValueScope) (Value, error) {
	query := gqlVal.QueryChain
	if query == nil {
		return nil, fmt.Errorf("GraphQL lazy inline fragments: no query chain")
	}

	// Handle list types: query __typename for each element, return a list of GraphQLValues
	if o.IsList {
		return o.evalGraphQLLazyInlineFragmentsList(gqlVal, ctx, scope)
	}

	// A handle already narrowed to its concrete type needs no __typename
	// query: its type is known, and its chain is scoped to it already.
	if typeName, ok := gqlVal.concreteObjectTypeName(); ok {
		return o.matchLazyInlineFragment(gqlVal, typeName, nil)
	}

	// Query __typename to discover the concrete type. The receiver may be a
	// nullable field left unprobed (see markSelectedThrough), so a null
	// here propagates like any other null receiver.
	var typeName *string
	err := query.Select("__typename").Client(gqlVal.Client).Bind(&typeName).Execute(ctx)
	if err != nil {
		return nil, fmt.Errorf("GraphQL lazy inline fragments: querying __typename: %w", err)
	}
	if typeName == nil {
		return o.nullResult()
	}

	return o.matchLazyInlineFragment(gqlVal, *typeName, query)
}

// evalGraphQLLazyInlineFragmentsList handles lazy inline fragments on a list-typed GraphQL value.
// It queries __typename for all elements, then returns a list of GraphQLValues.
func (o *ObjectSelection) evalGraphQLLazyInlineFragmentsList(gqlVal GraphQLValue, ctx context.Context, _ ValueScope) (Value, error) {
	query := gqlVal.QueryChain

	// Query __typename for all elements in the list
	var result any
	err := query.Select("__typename").Client(gqlVal.Client).Bind(&result).Execute(ctx)
	if err != nil {
		return nil, fmt.Errorf("GraphQL lazy inline fragments list: querying __typename: %w", err)
	}
	if result == nil {
		// The list sits on a chain through a nullable field that was left
		// unprobed (see markSelectedThrough), and that field was null.
		return NullValue{}, nil
	}

	resultSlice, ok := result.([]any)
	if !ok {
		return nil, fmt.Errorf("GraphQL lazy inline fragments list: expected array, got %T", result)
	}

	var elements []Value
	for _, item := range resultSlice {
		itemMap, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("GraphQL lazy inline fragments list: expected object in array, got %T", item)
		}
		typeName, ok := itemMap["__typename"].(string)
		if !ok {
			return nil, fmt.Errorf("GraphQL lazy inline fragments list: missing __typename in element")
		}

		val, err := o.matchLazyInlineFragment(gqlVal, typeName, query)
		if err != nil {
			return nil, err
		}
		elements = append(elements, val)
	}

	return ListValue{Elements: elements, ElemType: recordedOr(recordedElemType(o.GetInferredType()))}, nil
}

// matchLazyInlineFragment finds the matching fragment for a given __typename and returns
// a GraphQLValue for the concrete type, or null/error if no match. A nil query
// means gqlVal's chain is already scoped to typeName, so no inline fragment is
// added to it.
func (o *ObjectSelection) matchLazyInlineFragment(gqlVal GraphQLValue, typeName string, query *querybuilder.Selection) (Value, error) {
	for _, frag := range o.InlineFragments {
		if frag.TypeName.Name == typeName {
			// Look up the concrete type in the schema
			concreteSchemaType := gqlVal.Schema.Types.Get(typeName)
			if concreteSchemaType == nil {
				return nil, fmt.Errorf("type %s not found in GraphQL schema", typeName)
			}

			// Return a GraphQLValue for the concrete type, with an inline fragment
			// added to the query chain so subsequent field selections are scoped
			// to the concrete type (e.g. node(id:...){... on Container{field}}).
			// The object is known to be there (from the __typename query, or
			// the probe that made the handle concrete), so the handle is no
			// longer MaybeNull; it is still the same object, so a known ID
			// carries over.
			chain := gqlVal.QueryChain
			if query != nil {
				chain = query.InlineFragment(typeName)
			}
			return GraphQLValue{
				Name:       gqlVal.Name,
				TypeName:   typeName,
				Field:      gqlVal.Field,
				ValType:    frag.Inferred,
				Client:     gqlVal.Client,
				Schema:     gqlVal.Schema,
				TypeScope:  gqlVal.TypeScope,
				QueryChain: chain,
				IsMutation: gqlVal.IsMutation,
				KnownID:    gqlVal.KnownID,
			}, nil
		}
	}

	// No fragment matched - check if any fragment requires non-null
	for _, frag := range o.InlineFragments {
		if frag.NonNull {
			return nil, fmt.Errorf("inline fragment type assertion failed: expected one of %s, got %s",
				o.inlineFragmentTypeNames(), typeName)
		}
	}

	return NullValue{}, nil
}

// fragmentFor returns the inline fragment on typeName, if any. Fragments are
// always on concrete member or implementer types (see
// resolveInlineFragmentMemberType), so a concrete type matches by name.
func (o *ObjectSelection) fragmentFor(typeName string) *InlineFragment {
	for _, frag := range o.InlineFragments {
		if frag.TypeName.Name == typeName {
			return frag
		}
	}
	return nil
}

// inlineFragmentTypeNames returns a comma-separated list of type names from inline fragments.
func (o *ObjectSelection) inlineFragmentTypeNames() string {
	names := make([]string, len(o.InlineFragments))
	for i, frag := range o.InlineFragments {
		names[i] = frag.TypeName.Name
	}
	return strings.Join(names, ", ")
}

// unmatchedType is the type of unmatchedMember's values.
var unmatchedType = NewType("", ObjectKind)

// unmatchedMember is a union or interface value of a type none of a
// selection's inline fragments is on: a member the schema grew after the
// code was checked, or one the code left out. It is an empty record, which
// no type pattern matches, so `case … else` takes it, as under the JS
// backend.
func unmatchedMember() *Object {
	return NewObject(unmatchedType)
}

// convertInlineFragmentResult converts a GraphQL response with __typename
// into typed Objects. path is where result is in the response, for errors.
func (o *ObjectSelection) convertInlineFragmentResult(result any, schema *introspection.Schema, typeScope TypeScope, client graphql.Client, path string) (Value, error) {
	// Handle list results
	if resultSlice, ok := result.([]any); ok {
		var elements []Value
		for i, item := range resultSlice {
			elem, err := o.convertInlineFragmentResult(item, schema, typeScope, client, joinIndexPath(path, i))
			if err != nil {
				return nil, err
			}
			elements = append(elements, elem)
		}
		return ListValue{Elements: elements, ElemType: recordedOr(recordedElemType(o.GetInferredType()))}, nil
	}

	// Handle single object result
	resultMap, ok := result.(map[string]any)
	if !ok {
		if result == nil {
			return NullValue{}, nil
		}
		return nil, materializeError(path, "expected object, got %s", decodedKind(result))
	}

	typeName, ok := resultMap["__typename"].(string)
	if !ok {
		return nil, materializeError(path, "missing __typename")
	}

	// Find the matching fragment
	for _, frag := range o.InlineFragments {
		if frag.TypeName.Name == typeName {
			// Look up the concrete type module
			concreteType, found := typeScope.NamedType(typeName)
			if !found {
				return nil, fmt.Errorf("type %s not found in type environment", typeName)
			}

			// A fragment selecting fields builds a record of them, typed (like
			// on native values) by the fragment's narrowed member, which lists
			// them in the order selected; it links back to the concrete type.
			var resultMod TypeScope = concreteType
			if frag.Inferred != nil && len(frag.Fields) > 0 {
				resultMod = frag.Inferred
			}
			resultObject := NewObject(resultMod)
			concreteSchemaType := schema.Types.Get(typeName)
			for _, field := range frag.Fields {
				var schemaField *introspection.Field
				if concreteSchemaType != nil {
					for _, candidate := range concreteSchemaType.Fields {
						if candidate.Name == field.Name {
							schemaField = candidate
							break
						}
					}
				}
				// Fields convert as they do outside a fragment: lists,
				// nulls, enums and further fragments included.
				val, err := field.convertResult(resultMap[field.OutputKey()], schemaField, schema, typeScope, client, path)
				if err != nil {
					return nil, err
				}
				resultObject.Bind(field.OutputKey(), val, PublicVisibility)
			}

			return resultObject, nil
		}
	}

	return unmatchedMember(), nil
}

// convertResult converts the value of a selected field, raw, of the object
// at path in a GraphQL response; schemaField is its schema field, if known.
// A field the response leaves out is null, and a null where the field's
// type allows none raises (see gqlCheckNulls).
func (field *FieldSelection) convertResult(raw any, schemaField *introspection.Field, schema *introspection.Schema, typeScope TypeScope, client graphql.Client, path string) (Value, error) {
	at := joinFieldPath(path, field.OutputKey())
	var typeRef *introspection.TypeRef
	expectedType := ""
	if schemaField != nil {
		typeRef = schemaField.TypeRef
		expectedType = schemaField.Directives.ExpectedType()
	}
	if err := gqlCheckNulls(raw, typeRef, at); err != nil {
		return nil, err
	}
	sel := field.Selection
	switch {
	case sel != nil && len(sel.InlineFragments) > 0:
		return sel.convertInlineFragmentResult(raw, schema, typeScope, client, at)
	case sel != nil:
		// A list converts element by element (see
		// convertGraphQLResultToModule).
		return sel.convertGraphQLResultToModule(raw, sel.Fields, schema, schemaField, typeScope, client, at)
	}
	return graphQLResultToValue(raw, typeRef, expectedType, schema, typeScope, client, at)
}

// gqlCheckNulls raises a null at path in a GraphQL response where ref, the
// type of the field there, allows none: the field's value, or an element of
// its lists; and a value that isn't a list where ref is one. The response
// broke the schema the code was checked against, so neither backend makes a
// value of it (see docs/lit/web-apps.md).
func gqlCheckNulls(raw any, ref *introspection.TypeRef, path string) error {
	if ref == nil {
		return nil
	}
	if ref.Kind == introspection.TypeKindNonNull {
		if raw == nil {
			return materializeError(path, "null is not allowed for %s", gqlTypeString(ref))
		}
		ref = ref.OfType
	}
	if ref.Kind == introspection.TypeKindList && raw != nil {
		items, ok := raw.([]any)
		if !ok {
			return materializeError(path, "expected array, got %s", decodedKind(raw))
		}
		for i, item := range items {
			if err := gqlCheckNulls(item, ref.OfType, joinIndexPath(path, i)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (o *ObjectSelection) evalSelectionOnValue(val Value, ctx context.Context, scope ValueScope) (Value, error) {
	return o.evalSelectionAt(val, o.GetInferredType(), ctx, scope)
}

// evalSelectionAt applies the selection to val, whose result has static type
// t, which the lists it builds record as their element types (see
// recordedElemType).
func (o *ObjectSelection) evalSelectionAt(val Value, t hm.Type, ctx context.Context, scope ValueScope) (Value, error) {
	switch v := val.(type) {
	case NullValue:
		// Null propagation for individual values in lists
		return NullValue{}, nil
	case ListValue:
		// Apply the selection element-wise. `{{ }}` is always parallel, so the
		// elements are selected concurrently (each forks the scope for isolation)
		// and fail fast; results stay in source order.
		elemType := recordedElemType(t)
		results, err := evalParallel(ctx, len(v.Elements), func(ctx context.Context, i int) (Value, error) {
			return o.evalSelectionAt(v.Elements[i], elemType, ctx, forkTaskScope(scope))
		})
		if err != nil {
			return nil, err
		}
		return ListValue{Elements: results, ElemType: recordedOr(elemType)}, nil
	case GraphQLValue:
		// GraphQL receivers are special-cased so the whole selection becomes a
		// single batched query — the GraphQL server resolves the sibling fields
		// in parallel, just as it would for a query written by hand.
		return o.evalGraphQLSelection(v, ctx, scope)
	default:
		// Any other selectable value — a Dang object, a String, a Float, a Map,
		// etc. — is handled uniformly by evaluating each field through the same
		// Select machinery that powers single-field selection. This keeps
		// `recv.{{ a, b }}` aligned with `recv.a` / `recv.b` by construction:
		// whatever a single selection can reach, a multi-field selection can too.
		return o.evalFieldsBySelection(v, ctx, scope)
	}
}

// evalFieldsBySelection builds the result object by selecting each field off the
// receiver exactly as a standalone `recv.field` expression would. Delegating to
// Select (and FunCall, for fields with arguments) is what guarantees multi-field
// selection works for every selectable value, not just objects and GraphQL.
func (o *ObjectSelection) evalFieldsBySelection(recv Value, ctx context.Context, scope ValueScope) (Value, error) {
	if o.Inferred == nil {
		return nil, fmt.Errorf("ObjectSelection.evalFieldsBySelection: inferred type is nil")
	}
	return o.evalFields(recv, o.Fields, o.Inferred, ctx, scope)
}

// evalFields selects fields off recv into an object of type result: the whole
// selection's fields, or those of an inline fragment of it.
func (o *ObjectSelection) evalFields(recv Value, fields []*FieldSelection, result *Type, ctx context.Context, scope ValueScope) (Value, error) {
	// `{{ }}` is always parallel: selected fields are independent reads off the
	// same receiver, so evaluate them concurrently and fail fast. Each field
	// forks the scope so its incidental local writes stay private — the receiver
	// and lexical scope are only read. Results are bound in source order, so the
	// record layout is deterministic regardless of completion order.
	vals, err := evalParallel(ctx, len(fields), func(ctx context.Context, i int) (Value, error) {
		return o.evalFieldSelection(recv, fields[i], ctx, forkTaskScope(scope))
	})
	if err != nil {
		return nil, err
	}

	resultObject := NewObject(result)
	for i, field := range fields {
		resultObject.Bind(field.OutputKey(), vals[i], PublicVisibility)
	}
	return resultObject, nil
}

// evalFieldSelection evaluates a single selected field against the receiver,
// reusing the Select/FunCall evaluation path so the result matches what the
// equivalent standalone selection would produce.
func (o *ObjectSelection) evalFieldSelection(recv Value, field *FieldSelection, ctx context.Context, scope ValueScope) (Value, error) {
	_, fromSelf := o.Receiver.(*SelfKeyword)
	var node Node
	callScope := scope
	if field.InferredCall != nil {
		// List elements evaluate the same field concurrently. Bind the
		// receiver on local copies, keeping inference's dispatch decisions.
		call := *field.InferredCall
		sel := *call.Fun.(*Select)
		sel.Receiver = createValueNode(recv)
		sel.fromSelf = fromSelf
		call.Fun = &sel
		node = &call
		// The receiver is a value; only the arguments read the scope,
		// which for a fragment's field is its declaration's.
		argScope, err := field.argScope(ctx, scope)
		if err != nil {
			return nil, err
		}
		callScope = argScope
	} else {
		node = &Select{
			Receiver:        createValueNode(recv),
			Field:           &Symbol{Name: field.Name, Loc: field.Loc},
			AutoCall:        true,
			fromSelf:        fromSelf,
			Loc:             field.Loc,
			receiverType:    field.receiverType,
			keepCallable:    field.keepCallable,
			callSite:        field.callSite,
			selectedThrough: field.Selection != nil,
		}
	}

	fieldVal, err := EvalNode(ctx, callScope, node)
	if err != nil {
		return nil, err
	}

	// Handle nested selections, e.g. profile.{{ bio, avatar }}.
	if field.Selection != nil {
		fieldVal, err = field.Selection.evalSelectionOnValue(fieldVal, ctx, scope)
		if err != nil {
			return nil, err
		}
	}

	return fieldVal, nil
}

func (o *ObjectSelection) evalGraphQLSelection(gqlVal GraphQLValue, ctx context.Context, scope ValueScope) (Value, error) {
	if o.Inferred == nil {
		return nil, fmt.Errorf("ObjectSelection.evalModuleSelection: inferred type is nil")
	}

	// Build optimized GraphQL query for all selected fields
	query, err := o.buildGraphQLQuery(ctx, scope, gqlVal.QueryChain, o.Fields)
	if err != nil {
		return nil, fmt.Errorf("ObjectSelection.evalGraphQLSelection: %w", err)
	}

	// Execute the single optimized query
	var result any
	err = query.Client(gqlVal.Client).Bind(&result).Execute(ctx)
	if err != nil {
		// If the server reports which field failed, highlight that specific
		// field in the source rather than the whole selection.
		if field := o.locateErrorField(graphqlErrorFieldPath(err)); field != nil {
			return nil, CreateEvalError(ctx, fmt.Errorf("executing GraphQL query: %w", err), field.errorNode())
		}
		return nil, fmt.Errorf("ObjectSelection.evalGraphQLSelection: executing GraphQL query: %w", err)
	}

	// Convert GraphQL result to Object
	return o.convertGraphQLResultToModule(result, o.Fields, gqlVal.Schema, gqlVal.Field, gqlVal.TypeScope, gqlVal.Client, gqlVal.fieldName())
}

// graphqlErrorFieldPath extracts the field path from a GraphQL execution error
// (e.g. ["viewer", "repositories"]). List indices are ignored since they don't
// correspond to selected fields. Returns nil if the error carries no path.
func graphqlErrorFieldPath(err error) []string {
	var list gqlerror.List
	if !errors.As(err, &list) {
		return nil
	}
	for _, e := range list {
		if e == nil || len(e.Path) == 0 {
			continue
		}
		var names []string
		for _, seg := range e.Path {
			if name, ok := seg.(ast.PathName); ok {
				names = append(names, string(name))
			}
		}
		if len(names) > 0 {
			return names
		}
	}
	return nil
}

// locateErrorField walks the selection tree to find the deepest field matching
// the given GraphQL error path, so its source location can be highlighted. The
// path is absolute from the query root, so any leading segments that don't
// match a selected field (such as the receiver) are skipped. Returns nil if no
// field matches.
func (o *ObjectSelection) locateErrorField(path []string) *FieldSelection {
	if len(path) == 0 {
		return nil
	}

	// GraphQL error paths use response keys, which are the field aliases when
	// present, so match on the output key rather than the field name.
	findField := func(fields []*FieldSelection, name string) *FieldSelection {
		for _, f := range fields {
			if f.OutputKey() == name {
				return f
			}
		}
		return nil
	}

	fields := o.Fields

	// Skip leading path segments (e.g. the receiver) until one matches a
	// selected field at this level.
	start := 0
	for start < len(path) && findField(fields, path[start]) == nil {
		start++
	}

	var deepest *FieldSelection
	for i := start; i < len(path); i++ {
		f := findField(fields, path[i])
		if f == nil {
			break
		}
		deepest = f
		if f.Selection == nil {
			break
		}
		fields = f.Selection.Fields
	}
	return deepest
}

func (o *ObjectSelection) buildGraphQLQuery(ctx context.Context, scope ValueScope, baseQuery *querybuilder.Selection, fields []*FieldSelection) (*querybuilder.Selection, error) {
	// Start with the base query (which contains the context like "serverInfo")
	builder := baseQuery
	if builder == nil {
		builder = querybuilder.Query()
	}

	// Build an ordered, alias-aware selection set. A field with neither
	// arguments nor a nested selection becomes a plain scalar (Sub == nil);
	// otherwise its Sub carries the nested selection and/or arguments. Using an
	// ordered list (rather than a name-keyed map) lets aliases rename fields and
	// lets the same field appear more than once under distinct aliases.
	selections := make([]querybuilder.SelectionField, 0, len(fields))
	for _, field := range fields {
		entry := querybuilder.SelectionField{Name: field.Name}
		// `name` and `name: name` are equivalent, so only emit an explicit
		// GraphQL alias when it actually renames the field.
		if field.Alias != "" && field.Alias != field.Name {
			entry.Alias = field.Alias
		}

		if field.Selection != nil || len(field.Args) > 0 {
			// Field has arguments and/or a nested selection. Build the
			// sub-selection (if any) and attach arguments through the query
			// builder, which owns argument marshalling and formatting.
			var value *querybuilder.Selection
			var err error
			switch {
			case field.Selection == nil:
				// Scalar field that only takes arguments (e.g. avatarUrl(size:
				// 200)); no sub-selection. An empty selection carries the args.
				value = querybuilder.Query().SelectFields()
			case len(field.Selection.InlineFragments) > 0:
				// Nested inline fragments: build __typename + ... on Type { fields }
				value, err = field.Selection.buildInlineFragmentQuery(ctx, scope, querybuilder.Query(), field.Selection.InlineFragments)
			default:
				value, err = field.Selection.buildGraphQLQuery(ctx, scope, querybuilder.Query(), field.Selection.Fields)
			}
			if err != nil {
				return nil, err
			}

			argScope, err := field.argScope(ctx, scope)
			if err != nil {
				return nil, err
			}
			for _, arg := range field.Args {
				argVal, err := EvalNode(ctx, argScope, arg.Value)
				if err != nil {
					return nil, fmt.Errorf("evaluating argument %s: %w", arg.Key, err)
				}
				// Convert Dang value to Go value for GraphQL; the builder marshals it.
				goVal, err := dangValueToGo(argVal)
				if err != nil {
					return nil, fmt.Errorf("converting argument %s: %w", arg.Key, err)
				}
				value = value.Arg(arg.Key, goVal)
			}

			entry.Sub = value
		}

		selections = append(selections, entry)
	}

	return builder.SelectAliased(selections), nil
}

// buildInlineFragmentQuery selects __typename and fragments on baseQuery:
// `{ __typename ... on User { name } ... on Post { title } }`. Each
// fragment's fields are built as any selection's are, with their aliases,
// arguments, and nested selections and fragments. A fragment selecting no
// fields (a lazy one) is only queried alone, on a GraphQL value (see
// evalGraphQLLazyInlineFragments): its result is a value to select from
// later, which a selection's result, data, can't be.
func (o *ObjectSelection) buildInlineFragmentQuery(ctx context.Context, scope ValueScope, baseQuery *querybuilder.Selection, fragments []*InlineFragment) (*querybuilder.Selection, error) {
	entries := []querybuilder.SelectionField{{Name: "__typename"}}
	for _, frag := range fragments {
		if len(frag.Fields) == 0 {
			return nil, fmt.Errorf("... on %s selects no fields: a fragment without fields narrows a value only on its own, outside a selection", frag.TypeName.Name)
		}
		sub, err := o.buildGraphQLQuery(ctx, scope, querybuilder.Query(), frag.Fields)
		if err != nil {
			return nil, err
		}
		entries = append(entries, querybuilder.SelectionField{Name: "... on " + frag.TypeName.Name, Sub: sub})
	}
	return baseQuery.SelectAliased(entries), nil
}

// convertGraphQLResultToModule converts the selected fields of result, an
// object or a list of them at path in a GraphQL response.
func (o *ObjectSelection) convertGraphQLResultToModule(result any, fields []*FieldSelection, schema *introspection.Schema, parentField *introspection.Field, typeScope TypeScope, client graphql.Client, path string) (Value, error) {
	// A nullable object (or list) field the server resolved to null stays
	// null, rather than becoming an empty record that compares unequal to
	// null and lacks every selected field. This covers the top-level result,
	// nested object and list fields, and null items within lists, since they
	// all recurse through here.
	if result == nil {
		return NullValue{}, nil
	}

	// Check if the result is a list/slice
	if resultSlice, ok := result.([]any); ok {
		var elements []Value
		for i, item := range resultSlice {
			itemValue, err := o.convertGraphQLResultToModule(item, fields, schema, parentField, typeScope, client, joinIndexPath(path, i))
			if err != nil {
				return nil, err
			}
			elements = append(elements, itemValue)
		}
		return ListValue{Elements: elements, ElemType: recordedOr(recordedElemType(o.GetInferredType()))}, nil
	}

	resultMap, ok := result.(map[string]any)
	if !ok {
		return nil, materializeError(path, "expected object, got %s", decodedKind(result))
	}
	resultObject := NewObject(o.Inferred)
	for _, field := range fields {
		// The response is keyed by the output name (alias when present),
		// while schema lookups use the underlying field name.
		outKey := field.OutputKey()
		nestedField := o.getFieldFromParent(field.Name, parentField, schema)
		val, err := field.convertResult(resultMap[outKey], nestedField, schema, typeScope, client, path)
		if err != nil {
			return nil, err
		}
		resultObject.Bind(outKey, val, PublicVisibility)
	}
	return resultObject, nil
}

// getFieldFromParent finds a field by name in the parent field's return type
func (o *ObjectSelection) getFieldFromParent(fieldName string, parentField *introspection.Field, schema *introspection.Schema) *introspection.Field {
	if parentField == nil || schema == nil {
		return nil
	}

	// Get the return type of the parent field (unwrapping lists and non-nulls)
	returnType := o.unwrapType(parentField.TypeRef)
	if returnType == nil {
		return nil
	}

	// Find the type in the schema
	schemaType := schema.Types.Get(returnType.Name)
	if schemaType == nil {
		return nil
	}

	// Find the field in the type
	for _, field := range schemaType.Fields {
		if field.Name == fieldName {
			return field
		}
	}

	return nil
}

// unwrapType recursively unwraps LIST and NON_NULL wrappers to get the underlying named type
func (o *ObjectSelection) unwrapType(typeRef *introspection.TypeRef) *introspection.TypeRef {
	if typeRef == nil {
		return nil
	}

	switch typeRef.Kind {
	case "NON_NULL", "LIST":
		return o.unwrapType(typeRef.OfType)
	default:
		return typeRef
	}
}

func (o *ObjectSelection) Walk(fn func(Node) bool) {
	if !fn(o) {
		return
	}
	// A nested selection has no receiver of its own.
	if o.Receiver != nil {
		o.Receiver.Walk(fn)
	}
	// The body as written: an expanded fragment's fields are walked where
	// the fragment is declared.
	walkSelectionItems(o.sourceItems(), fn)
}

func walkSelectionItems(items []SelectionItem, fn func(Node) bool) {
	for _, item := range items {
		switch it := item.(type) {
		case *FieldSelection:
			for _, arg := range it.Args {
				arg.Value.Walk(fn)
			}
			if it.Selection != nil {
				it.Selection.Walk(fn)
			}
		case *InlineFragment:
			walkSelectionItems(it.sourceItems(), fn)
		case *FragmentSpread:
			it.Walk(fn)
		}
	}
}

// Conditional represents an if-then-else expression
type Conditional struct {
	InferredTypeHolder
	Condition Node
	Then      Node
	Else      Node
	Loc       *SourceLocation

	// thenAs and elseAs are set where merging the branches' types made
	// one branch's functions another function type's (see mergeHandoff).
	thenAs, elseAs *typeHandoff
}

var _ Node = (*Conditional)(nil)
var _ Evaluator = (*Conditional)(nil)

func (c *Conditional) DeclaredSymbols() []string {
	return nil // Conditionals don't declare anything
}

func (c *Conditional) ReferencedSymbols() []string {
	var symbols []string
	symbols = append(symbols, c.Condition.ReferencedSymbols()...)
	symbols = append(symbols, c.Then.ReferencedSymbols()...)
	if c.Else != nil {
		symbols = append(symbols, c.Else.ReferencedSymbols()...)
	}
	return symbols
}

func (c *Conditional) Body() hm.Expression { return c }

func (c *Conditional) GetSourceLocation() *SourceLocation { return c.Loc }

func (c *Conditional) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	return WithInferErrorHandling(c, func() (hm.Type, error) {
		condType, err := c.Condition.Infer(ctx, env, fresh)
		if err != nil {
			return nil, err
		}

		if _, err := hm.Assignable(condType, hm.NonNullType{Type: BooleanType}); err != nil {
			return nil, NewInferError(notBooleanError("condition", condType, c.Condition), c.Condition)
		}

		c.thenAs, c.elseAs = nil, nil

		// Apply flow-sensitive narrowings to each branch based on the condition.
		facts := analyzeCondition(c.Condition, env)

		// A conditional whose value goes nowhere hands that on to its
		// branches (must_use.go).
		dropped := isDropped(ctx, c)
		branchCtx := func(branch Node) context.Context {
			if dropped {
				return withDropped(ctx, branch)
			}
			return ctx
		}

		thenEnv := withNarrowings(ctx, env, facts.Truthy)
		thenStart := enterBranch(ctx)
		thenType, err := c.Then.Infer(branchCtx(c.Then), thenEnv, fresh)
		if err != nil {
			return nil, err
		}
		if dropped {
			if err := droppedValue(ctx, c.Then, thenType); err != nil {
				return nil, err
			}
		}
		thenEnd := enterBranch(ctx)
		// Writes in a branch that returns never reach what follows.
		skipBranch(ctx, c.Then, thenStart)

		if c.Else != nil {
			elseEnv := withNarrowings(ctx, env, facts.Falsy)
			// The else branch can't see the then branch's writes.
			unskip := skipRange(ctx, thenStart, thenEnd)
			elseStart := enterBranch(ctx)
			elseType, err := c.Else.Infer(branchCtx(c.Else), elseEnv, fresh)
			unskip()
			if err != nil {
				return nil, err
			}
			if dropped {
				if err := droppedValue(ctx, c.Else, elseType); err != nil {
					return nil, err
				}
			}
			noteExclusive(ctx, []tickRange{{thenStart, thenEnd}, {elseStart, enterBranch(ctx)}})
			skipBranch(ctx, c.Else, elseStart)

			mergedType, subs, err := hm.MergeTypes(thenType, elseType)
			var boundErr hm.ConstraintError
			if errors.As(err, &boundErr) {
				// One branch's type fails a bound the other's carries (a
				// sorted list's elements are Ordered): no union helps.
				return nil, NewInferError(boundErr, c.Else)
			}
			if err != nil {
				// A query and a mutation don't join (see operationsDisjoint).
				if err := disjointArms(thenType, elseType, c.Else); err != nil {
					return nil, err
				}
				// Branches diverge: widen to a union and let downstream usage
				// (or a tail-position type annotation) decide whether that's
				// actually a problem.
				thenType = hm.NewUnionTypeWithSources(
					[]hm.Type{thenType, elseType},
					[]any{nodeOrigin("then branch", c.Then), nodeOrigin("else branch", c.Else)},
				)
			} else {
				// Propagate substitutions backwards to the 'then' branch without
				// widening the branch itself to the merged conditional result.
				c.Then.SetInferredType(thenType.Apply(subs).(hm.Type))
				c.thenAs = mergeHandoff(applied(thenType, subs), mergedType)
				c.elseAs = mergeHandoff(applied(elseType, subs), mergedType)
				thenType = mergedType
			}
		}

		if c.Else == nil {
			// A conditional without an else can skip the then branch and
			// evaluate to null. Preserve that fallthrough even when the then
			// branch is a control-flow expression with a fresh result type.
			thenType = nullableControlResultType(thenType)
		}

		return thenType, nil
	})
}

func (c *Conditional) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	return WithEvalErrorHandling(ctx, c, func() (Value, error) {
		condVal, err := EvalNode(ctx, scope, c.Condition)
		if err != nil {
			return nil, fmt.Errorf("evaluating condition: %w", err)
		}

		boolVal, ok := condVal.(BoolValue)
		if !ok {
			return nil, fmt.Errorf("condition must evaluate to boolean, got %T", condVal)
		}

		if boolVal.Val {
			val, err := EvalNode(ctx, scope, c.Then)
			return c.thenAs.apply(ctx, val), err
		} else if c.Else != nil {
			val, err := EvalNode(ctx, scope, c.Else)
			return c.elseAs.apply(ctx, val), err
		} else {
			return NullValue{}, nil
		}
	})
}

func (c *Conditional) Walk(fn func(Node) bool) {
	if !fn(c) {
		return
	}
	c.Condition.Walk(fn)
	c.Then.Walk(fn)
	if c.Else != nil {
		c.Else.Walk(fn)
	}
}

// Break represents a break statement in a block-taking call.
type Break struct {
	InferredTypeHolder
	Value      Node
	ValueType  hm.Type
	HasValue   bool
	Target     *InferControlTarget
	TargetKind ControlFrameKind
	Loc        *SourceLocation
}

var _ Node = (*Break)(nil)
var _ Evaluator = (*Break)(nil)

func (b *Break) DeclaredSymbols() []string {
	return nil // Break doesn't declare anything
}

func (b *Break) ReferencedSymbols() []string {
	if b.Value == nil {
		return nil
	}
	return b.Value.ReferencedSymbols()
}

func (b *Break) Body() hm.Expression { return b }

func (b *Break) GetSourceLocation() *SourceLocation { return b.Loc }

func (b *Break) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	return WithInferErrorHandling(b, func() (hm.Type, error) {
		target := currentInferBreakTarget(ctx)
		if target == nil {
			return nil, NewInferError(fmt.Errorf("break outside of block-taking call"), b)
		}
		b.Target = target
		b.TargetKind = target.Kind
		b.HasValue = b.Value != nil
		markNonLocalBreak(ctx, b, target)

		if b.Value != nil {
			valueType, err := b.Value.Infer(ctx, env, fresh)
			if err != nil {
				return nil, err
			}
			b.ValueType = valueType
		} else {
			b.ValueType = hm.NullableTypeVariable{TypeVariable: fresh.Fresh()}
		}

		// Break never produces a local value for the surrounding expression.
		t := fresh.Fresh()
		b.SetInferredType(t)
		return t, nil
	})
}

func (b *Break) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	target := currentBreakFrame(ctx)
	if target == nil {
		return nil, &BreakException{Target: target, Location: b.Loc}
	}

	var val Value
	if b.Value != nil {
		var err error
		val, err = EvalNode(ctx, scope, b.Value)
		if err != nil {
			return nil, err
		}
	}

	return nil, &BreakException{Target: target, Value: val, HasValue: b.Value != nil, Location: b.Loc}
}

func (b *Break) Walk(fn func(Node) bool) {
	if !fn(b) {
		return
	}
	if b.Value != nil {
		b.Value.Walk(fn)
	}
}

// Continue represents a continue statement in a block-taking call.
type Continue struct {
	InferredTypeHolder
	Value      Node
	ValueType  hm.Type
	HasValue   bool
	Target     *InferControlTarget
	TargetKind ControlFrameKind
	Loc        *SourceLocation
}

var _ Node = (*Continue)(nil)
var _ Evaluator = (*Continue)(nil)

func (c *Continue) DeclaredSymbols() []string {
	return nil // Continue doesn't declare anything
}

func (c *Continue) ReferencedSymbols() []string {
	if c.Value == nil {
		return nil
	}
	return c.Value.ReferencedSymbols()
}

func (c *Continue) Body() hm.Expression { return c }

func (c *Continue) GetSourceLocation() *SourceLocation { return c.Loc }

func (c *Continue) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	return WithInferErrorHandling(c, func() (hm.Type, error) {
		target := currentInferContinueTarget(ctx)
		if target == nil {
			return nil, NewInferError(fmt.Errorf("continue outside of block-taking call"), c)
		}
		c.Target = target
		c.TargetKind = target.Kind
		c.HasValue = c.Value != nil

		if c.Value != nil {
			valueType, err := c.Value.Infer(ctx, env, fresh)
			if err != nil {
				return nil, err
			}
			c.ValueType = valueType
		} else {
			c.ValueType = hm.NullableTypeVariable{TypeVariable: fresh.Fresh()}
		}

		// Continue never produces a local value for the surrounding expression.
		t := fresh.Fresh()
		c.SetInferredType(t)
		return t, nil
	})
}

func (c *Continue) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	target := currentContinueFrame(ctx)
	if target == nil {
		return nil, &ContinueException{Target: target, Location: c.Loc}
	}

	var val Value
	if c.Value != nil {
		var err error
		val, err = EvalNode(ctx, scope, c.Value)
		if err != nil {
			return nil, err
		}
	}

	return nil, &ContinueException{Target: target, Value: val, HasValue: c.Value != nil, Location: c.Loc}
}

func (c *Continue) Walk(fn func(Node) bool) {
	if !fn(c) {
		return
	}
	if c.Value != nil {
		c.Value.Walk(fn)
	}
}

// BreakException is used to signal a break statement.
type BreakException struct {
	Target   *ControlFrame
	Value    Value
	HasValue bool
	Location *SourceLocation
}

func (e *BreakException) Error() string {
	return "break outside of block-taking call"
}

// ContinueException is used to signal a continue statement.
type ContinueException struct {
	Target   *ControlFrame
	Value    Value
	HasValue bool
	Location *SourceLocation
}

func (e *ContinueException) Error() string {
	return "continue outside of block-taking call"
}

func breakValueType(br *Break) hm.Type {
	if br == nil {
		return nil
	}
	if br.ValueType != nil {
		return br.ValueType
	}
	if br.Value != nil {
		return br.Value.GetInferredType()
	}
	return nil
}

func continueValueType(cont *Continue) hm.Type {
	if cont == nil {
		return nil
	}
	if cont.ValueType != nil {
		return cont.ValueType
	}
	if cont.Value != nil {
		return cont.Value.GetInferredType()
	}
	return nil
}

func collectBreakStatements(root Node, target *InferControlTarget) []*Break {
	if root == nil {
		return nil
	}

	var breaks []*Break
	root.Walk(func(node Node) bool {
		if node != root {
			switch node.(type) {
			case *FunDecl, *NewConstructorDecl, *ObjectDecl:
				return false
			}
		}

		if br, ok := node.(*Break); ok {
			if target == nil || br.Target == target {
				breaks = append(breaks, br)
			}
			// A break's value is evaluated before the break is raised, so
			// nested breaks inside the value can be the one that actually
			// escapes and must be checked too.
			return true
		}

		return true
	})
	return breaks
}

func collectContinueStatements(root Node, target *InferControlTarget) []*Continue {
	if root == nil {
		return nil
	}

	var continues []*Continue
	root.Walk(func(node Node) bool {
		if node != root {
			switch node.(type) {
			case *FunDecl, *NewConstructorDecl, *ObjectDecl:
				return false
			}
		}

		if cont, ok := node.(*Continue); ok {
			if target == nil || cont.Target == target {
				continues = append(continues, cont)
			}
			// A continue's value is evaluated before the continue is raised, so
			// nested continues inside the value can be the one that actually
			// escapes and must be checked too.
			return true
		}

		return true
	})
	return continues
}

func nullableControlResultType(t hm.Type) hm.Type {
	switch typ := t.(type) {
	case hm.NonNullType:
		return Nullable(typ)
	case hm.TypeVariable:
		return hm.NullableTypeVariable{TypeVariable: typ}
	case *hm.FunctionType:
		return Nullable(typ)
	default:
		return t
	}
}

func mergeControlResultTypes(current hm.Type, next hm.Type) hm.Type {
	merged, _, err := hm.MergeTypes(current, next)
	if err == nil {
		return merged
	}
	return hm.NewUnionType(current, next)
}

func mergeCallBreakTypes(retType hm.Type, body Node, target *InferControlTarget, subs hm.Subs, fresh hm.Fresher) hm.Type {
	// retSrc cites the break a merged result came from, once a break value
	// has bound an open result (loop's), so a later widening still names it.
	var retSrc any
	for _, br := range collectBreakStatements(body, target) {
		breakType := breakValueType(br)
		if breakType == nil {
			breakType = hm.NullableTypeVariable{TypeVariable: fresh.Fresh()}
		}
		if subs != nil {
			breakType = breakType.Apply(subs).(hm.Type)
		}
		if br.HasValue {
			// Merge when the break value fits the call's own result (or
			// that result is still an open variable, like loop's, which
			// only ever materializes through breaks); widen to a union,
			// citing the break, when it doesn't.
			_, open := retType.(hm.TypeVariable)
			src := armOrigin("break value", br.Loc)
			retType = mergeControlResultTypesTagged(retType, retSrc, breakType, src)
			if open {
				retSrc = src
			} else {
				retSrc = nil
			}
		} else {
			retType = mergeControlResultTypes(retType, breakType)
		}
	}
	return retType
}

// TypeHint represents a type hint expression using :: syntax
type TypeHint struct {
	InferredTypeHolder
	Expr Node
	Type TypeNode
	Loc  *SourceLocation
}

var _ Node = (*TypeHint)(nil)
var _ Evaluator = (*TypeHint)(nil)

func (t *TypeHint) DeclaredSymbols() []string {
	return nil // Type hints don't declare symbols
}

func (t *TypeHint) ReferencedSymbols() []string {
	return t.Expr.ReferencedSymbols()
}

func (t *TypeHint) Body() hm.Expression { return t }

func (t *TypeHint) GetSourceLocation() *SourceLocation { return t.Loc }

func (t *TypeHint) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	return WithInferErrorHandling(t, func() (hm.Type, error) {
		// An earlier inference of this hint wrapped its expression in a
		// Coerce, which reports the hint's own type; the cast is decided
		// from the expression's, every time.
		expr := t.Expr
		if c, ok := expr.(*Coerce); ok {
			expr = c.Expr
		}
		hintType, err := t.Type.Infer(ctx, env, fresh)
		if err != nil {
			return nil, err
		}

		// The hint is the type expected of the expression.
		exprType, err := expr.Infer(withExpectedType(ctx, expr, hintType), env, fresh)
		if err != nil {
			return nil, err
		}

		// Type hints are explicit runtime assertion/materialization boundaries.
		// First accept ordinary pure assignability (including type-variable binding
		// and T! -> T). If that fails, allow explicit scalar/enum coercions. Do not
		// strip non-null wrappers here: nullable-to-non-null casts must either be
		// rejected statically or checked by Coerce for deferred values.
		subs, err := hm.Assignable(exprType, hintType)
		if err != nil {
			subs, err = hm.AssignableWithCoercion(exprType, hintType)
			if err == nil {
				if litErr := checkLiterals(expr, hintType.Apply(subs).(hm.Type)); litErr != nil {
					return nil, litErr
				}
			}
		}
		if err != nil && assignableDecoded(exprType, hintType) {
			subs, err = hm.NewSubs(), nil
			if decodeErr := checkDecodeTarget(env, hintType); decodeErr != nil {
				return nil, NewInferError(decodeErr, expr)
			}
		}
		convertScalars := false
		if err != nil && scalarCastable(exprType, hintType) {
			subs, err = hm.NewSubs(), nil
			convertScalars = true
		}
		if err != nil {
			return nil, NewInferError(fmt.Errorf("type hint mismatch: expression has type %s, but hint expects %s", exprType, hintType), expr)
		}

		result := hintType.Apply(subs).(hm.Type)
		t.SetInferredType(result)
		if c, ok := t.Expr.(*Coerce); ok {
			c.Target, c.ConvertScalars = result, convertScalars
			c.SetInferredType(result)
		} else {
			t.Expr = &Coerce{Expr: expr, Target: result, ConvertScalars: convertScalars}
		}
		handsOff(t.Expr, applied(exprType, subs), result)
		return result, nil
	})
}

func (t *TypeHint) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	return WithEvalErrorHandling(ctx, t, func() (Value, error) {
		// t.Expr is wrapped in a Coerce by TypeHint.Infer, so materialization
		// happens inside EvalNode.
		return EvalNode(ctx, scope, t.Expr)
	})
}

func (t *TypeHint) Walk(fn func(Node) bool) {
	if !fn(t) {
		return
	}
	t.Expr.Walk(fn)
}

// BlockArg represents a block argument expression with bidirectional type inference
// Block args are used in function calls like: numbers.map: { x -> x * 2 }
// They differ from lambdas in that they receive both parameter types AND
// expected return type from the function signature they're passed to.
type BlockArg struct {
	InferredTypeHolder
	Args     []*FieldDecl
	BodyNode Node
	Loc      *SourceLocation

	// ExpectedParamTypes are the parameter types expected by the function signature.
	// Set by FunCall.Infer() before calling BlockArg.Infer()
	ExpectedParamTypes []hm.Type

	// ExpectedParamNames are the parameter names of the function signature
	// the block is passed for, index-aligned with ExpectedParamTypes. The
	// block's type takes them on, so callers may name its arguments as the
	// signature does, whatever the block calls them locally. Nil keeps the
	// block's own names.
	ExpectedParamNames []string

	// ExpectedReturnType is the return type expected by the function signature.
	// Set by FunCall.Infer() before calling BlockArg.Infer()
	ExpectedReturnType hm.Type

	// Inferred is the final inferred function type
	Inferred *hm.FunctionType

	// enclosingVars are the type variables of the generic functions the
	// block is written in, whose calls' type arguments it sees
	// (captureTypeArgs).
	enclosingVars hm.TypeVarSet

	// LocalNames are the names the body binds each parameter of Inferred
	// to, index-aligned with its argument record.
	LocalNames []string

	// InferredScope is the environment with parameters in scope
	InferredScope TypeScope

	// ImplicitUnderscore is set during Infer when the block declares no explicit
	// parameters but references `_`, giving it a single implicit parameter `_`.
	ImplicitUnderscore bool
	// namedUnderscore is set when the block's `_` is used only in braces
	// passed by name that turned out to be an expression run in place (see
	// blockArgUsesImplicitUnderscore).
	namedUnderscore bool

	// effect is the block's closure effect (see effects.go).
	effect *Effect

	// toDang is set when the block is passed to a Dang-defined function,
	// which may rescue a raise from it (narrowlog.go).
	toDang bool

	// resultMisfit is set when Infer fails because the body's result (or a
	// `continue` value) doesn't fit ExpectedReturnType.
	resultMisfit bool

	// resultHint, when ExpectedReturnType is still unknown, is what the
	// type expected of the call taking the block says of its result: the
	// type expected of the body, though not required of it (see
	// FunCall.blockResultHint).
	resultHint hm.Type

	// query is the plan of a query block: one whose value is declared a
	// GraphQL.Query, which describes GraphQL (see query_block.go).
	query *queryPlan
}

// blockArgUsesImplicitUnderscore reports whether the body references the
// implicit `_` parameter. References inside a nested param-less block belong to
// that inner block (it shadows), so descent stops there; blocks with explicit
// parameters are descended into, since `_` inside them refers outward.
func blockArgUsesImplicitUnderscore(body Node) bool {
	return usesUnderscore(body, true)
}

// blockUsesUnderscoreInNamedBraces reports whether body references `_`
// once braces passed by name are known to be blocks (a BlockArg, whose `_`
// is its own) or expressions (still a Block, whose `_` is the enclosing
// block's).
func blockUsesUnderscoreInNamedBraces(body Node) bool {
	return usesUnderscore(body, false)
}

func usesUnderscore(body Node, namedOwn bool) bool {
	found := false
	// Braces passed by name are a block of their own when the parameter is
	// a block parameter, which isn't known yet: until it is, their `_` is
	// taken for theirs (see BlockArg.Infer).
	var named map[*Block]bool
	body.Walk(func(node Node) bool {
		if found {
			return false
		}
		switch n := node.(type) {
		case *Symbol:
			if n.Name == "_" {
				found = true
			}
		case *BlockArg:
			if len(n.Args) == 0 {
				// Nested param-less block captures its own `_`; don't descend.
				return false
			}
		case *FunCall:
			if !namedOwn {
				break
			}
			for _, arg := range n.Args {
				if b, ok := arg.Value.(*Block); ok && !arg.Positional {
					if named == nil {
						named = map[*Block]bool{}
					}
					named[b] = true
				}
			}
		case *Block:
			if named[n] {
				return false
			}
		}
		return true
	})
	return found
}

var _ Node = &BlockArg{}
var _ Evaluator = &BlockArg{}

// expect sets what the block is checked against: the parameter types,
// parameter names and result of want, the signature it is passed for.
func (b *BlockArg) expect(want *hm.FunctionType) error {
	rec, ok := want.Arg().(*RecordType)
	if !ok {
		return fmt.Errorf("expected record type for block parameters, got %T", want.Arg())
	}
	b.ExpectedParamTypes = make([]hm.Type, len(rec.Fields))
	b.ExpectedParamNames = make([]string, len(rec.Fields))
	for i, field := range rec.Fields {
		t, _ := field.Value.Type()
		b.ExpectedParamTypes[i] = t
		b.ExpectedParamNames[i] = field.Key
	}
	b.ExpectedReturnType = want.Ret(false)
	return nil
}

func (b *BlockArg) DeclaredSymbols() []string {
	return nil // BlockArgs don't declare symbols in the global scope
}

func (b *BlockArg) ReferencedSymbols() []string {
	// BlockArgs reference symbols from their body, but not their parameters
	bodySymbols := b.BodyNode.ReferencedSymbols()

	// Filter out parameter names since they're bound locally
	paramNames := make(map[string]bool)
	for _, arg := range b.Args {
		paramNames[arg.Name.Name] = true
	}

	var referenced []string
	for _, sym := range bodySymbols {
		if !paramNames[sym] {
			referenced = append(referenced, sym)
		}
	}

	return referenced
}

func (b *BlockArg) Body() hm.Expression { return b }

func (b *BlockArg) GetSourceLocation() *SourceLocation { return b.Loc }

func (b *BlockArg) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	b.namedUnderscore = false
	undo := snapshotEffectSolver(ctx)
	t, err := b.inferOnce(ctx, env, fresh)
	var nf *nameNotFoundError
	if err != nil && len(b.Args) == 0 && !b.ImplicitUnderscore &&
		errors.As(err, &nf) && nf.Name == "_" && blockUsesUnderscoreInNamedBraces(b.BodyNode) {
		// Braces passed by name that turned out to be an expression for an
		// ordinary parameter, not a block, use this block's `_` after all.
		undo()
		b.namedUnderscore = true
		return b.inferOnce(ctx, env, fresh)
	}
	return t, err
}

func (b *BlockArg) inferOnce(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	return WithInferErrorHandling(b, func() (hm.Type, error) {
		// Check if block has too many parameters
		if len(b.Args) > len(b.ExpectedParamTypes) {
			return nil, NewInferError(
				fmt.Errorf("block has %d parameters but expected at most %d",
					len(b.Args), len(b.ExpectedParamTypes)),
				b,
			)
		}

		// A block's parameters take on the signature's names by position
		// (see paramKey below), so one reusing a signature name in another
		// position would be reached by callers naming the other parameter.
		// (len(b.Args) <= len(b.ExpectedParamNames) whenever any are set.)
		if len(b.ExpectedParamNames) > 0 {
			own := make([]string, len(b.Args))
			for i, arg := range b.Args {
				own[i] = arg.Name.Name
			}
			if i, ok := crossedParam(own, b.ExpectedParamNames); ok {
				return nil, NewInferError(
					crossedParamError("block parameter", own[i], b.ExpectedParamNames[i], "name this one differently"),
					b.Args[i],
				)
			}
		}

		// A block with no explicit parameters that references `_` in its body
		// takes a single implicit parameter named `_` (Kotlin `it`-style). Every
		// `_` in the block refers to that same single argument; a nested
		// param-less block shadows it.
		b.ImplicitUnderscore = len(b.Args) == 0 && (b.namedUnderscore || blockArgUsesImplicitUnderscore(b.BodyNode))

		// Clone environment for closure semantics
		newEnv := env.Clone()
		b.InferredScope = newEnv.(TypeScope)

		// Add user-provided parameters to environment with expected types
		argSchemes := []Keyed[*hm.Scheme]{}
		localNames := []string{}
		// paramKey is the name callers know parameter i by.
		paramKey := func(i int, local string) string {
			if i < len(b.ExpectedParamNames) && b.ExpectedParamNames[i] != "" {
				return b.ExpectedParamNames[i]
			}
			return local
		}
		for i, arg := range b.Args {
			var paramType hm.Type
			if i < len(b.ExpectedParamTypes) && b.ExpectedParamTypes[i] != nil {
				// Use the expected type from the function signature
				paramType = b.ExpectedParamTypes[i]
			} else {
				// No expected type - create a fresh type variable
				paramType = fresh.Fresh()
			}

			// Add parameter to environment
			newEnv.Add(arg.Name.Name, hm.NewScheme(nil, paramType))
			argSchemes = append(argSchemes, Keyed[*hm.Scheme]{
				Key:   paramKey(i, arg.Name.Name),
				Value: hm.NewScheme(nil, paramType),
			})
			localNames = append(localNames, arg.Name.Name)
		}

		// The implicit `_` parameter consumes the first expected parameter slot.
		consumed := len(b.Args)
		if b.ImplicitUnderscore {
			var paramType hm.Type
			if len(b.ExpectedParamTypes) > 0 && b.ExpectedParamTypes[0] != nil {
				paramType = b.ExpectedParamTypes[0]
			} else {
				paramType = fresh.Fresh()
			}
			newEnv.Add("_", hm.NewScheme(nil, paramType))
			argSchemes = append(argSchemes, Keyed[*hm.Scheme]{
				Key:   paramKey(0, "_"),
				Value: hm.NewScheme(nil, paramType),
			})
			localNames = append(localNames, "_")
			consumed = 1
		}

		// Add any remaining expected parameters to the function type signature
		// but NOT to the environment (they will be ignored by the block)
		for i := consumed; i < len(b.ExpectedParamTypes); i++ {
			paramType := b.ExpectedParamTypes[i]
			// Keep its public key, but give it no local binding. Even a
			// synthesized name like _unused0 can shadow a real capture.
			argSchemes = append(argSchemes, Keyed[*hm.Scheme]{
				Key:   paramKey(i, fmt.Sprintf("_unused%d", i)),
				Value: hm.NewScheme(nil, paramType),
			})
			localNames = append(localNames, "")
		}

		// Infer the body with parameters in scope. A block invocation target makes
		// `continue value` contribute to this block's return type, while `return`
		// still targets the enclosing function from the surrounding context.
		continueTarget := NewInferControlTarget(BlockInvocationFrame)
		bodyCtx := contextWithInferContinueTarget(ctx, continueTarget)
		// A block is a closure: its writes and calls make up its effect,
		// incurred wherever it is called. A break targeting the call that
		// receives the block leaves the block.
		if b.effect == nil {
			b.effect = newClosureEffect("block")
			b.effect.block = true
		}
		var fr *effFrame
		bodyCtx, fr = withEffFrame(bodyCtx, b.effect.reset(), newEnv, nil)
		fr.node = b.BodyNode
		fr.block = true
		fr.toDang = b.toDang
		fr.entryBreak = currentInferBreakTarget(ctx)
		bodyCtx = withBlockResult(bodyCtx, newEnv, b.BodyNode, b.ExpectedReturnType)
		b.resultMisfit = false
		// A block whose value is declared a GraphQL.Query describes one:
		// its body is the data selected, not the Query (see
		// query_block.go). One whose value is declared a GraphQL.Mutation
		// describes a mutation the same way.
		isMutation := b.ExpectedReturnType != nil && isGraphQLMutation(b.ExpectedReturnType)
		isQuery := b.ExpectedReturnType != nil && isGraphQLOperation(b.ExpectedReturnType) && len(b.Args) == 0 && !b.ImplicitUnderscore
		b.query = nil
		if isQuery {
			// No hint: the body's type is the data's.
			bodyCtx = withinQueryBlock(bodyCtx)
		} else if b.ExpectedReturnType != nil && concreteHint(b.ExpectedReturnType) {
			bodyCtx = withExpectedType(bodyCtx, b.BodyNode, b.ExpectedReturnType)
		} else if b.resultHint != nil {
			bodyCtx = withExpectedType(bodyCtx, b.BodyNode, b.resultHint)
		} else if b.ExpectedReturnType != nil {
			// Still hands an expected enum down as before.
			bodyCtx = withExpectedType(bodyCtx, b.BodyNode, b.ExpectedReturnType)
		}
		bodyType, err := b.BodyNode.Infer(bodyCtx, newEnv, fresh)
		endBlockSkips(fr)
		if err != nil {
			return nil, fmt.Errorf("BlockArg body: %w", err)
		}
		if isDropped(ctx, b.BodyNode) {
			if err := droppedValue(ctx, b.BodyNode, bodyType); err != nil {
				return nil, err
			}
		}
		exitNarrowBody(bodyCtx, fr)
		if isQuery {
			plan, err := buildQueryPlan(newEnv, b.BodyNode, isMutation, isWebTarget(ctx))
			if err != nil {
				return nil, err
			}
			b.query = plan
			bodyType = plan.typ()
		}

		// Continue values are block-local results. Plain returns inside a block arg
		// are non-local and are checked against the enclosing function instead.
		continues := collectContinueStatements(b.BodyNode, continueTarget)
		for _, cont := range continues {
			contType := continueValueType(cont)
			if contType == nil {
				contType = hm.NullableTypeVariable{TypeVariable: fresh.Fresh()}
			}
			bodyType = mergeControlResultTypesTagged(
				bodyType, nil,
				contType, armOrigin("continue value", cont.Loc),
			)
		}

		// If we have an expected return type, unify with the block's normal result
		// plus any `continue value` results targeting this invocation.
		if b.ExpectedReturnType != nil {
			// Any failure from here on is the result not fitting.
			b.resultMisfit = true
			if _, expectedNonNull := b.ExpectedReturnType.(hm.NonNullType); expectedNonNull {
				for _, cont := range continues {
					if !cont.HasValue {
						return nil, NewInferError(
							fmt.Errorf("continue type mismatch: expected %s, inferred null", b.ExpectedReturnType),
							cont,
						)
					}
				}
			}
			for _, cont := range continues {
				contType := continueValueType(cont)
				if contType == nil {
					continue
				}
				if _, err := hm.Assignable(contType, b.ExpectedReturnType); err != nil {
					errorNode := Node(cont)
					if cont.Value != nil {
						errorNode = cont.Value
					}
					return nil, NewInferError(
						boundErrorOr(err, fmt.Errorf("continue type mismatch: expected %s, inferred %s", b.ExpectedReturnType, contType)),
						errorNode,
					)
				}
			}

			subs, err := hm.Assignable(bodyType, b.ExpectedReturnType)
			if err != nil {
				if ce, ok := boundMismatch(bodyType, b.ExpectedReturnType); ok {
					return nil, NewInferError(ce, b.BodyNode)
				}
				if nullableResult(bodyType, b.ExpectedReturnType) {
					return nil, NewInferError(
						fmt.Errorf("block argument body may be null (%s), but must not be: supply a default with ??", bodyType),
						b.BodyNode,
					)
				}
				return nil, NewInferError(
					boundErrorOr(err, withUnionProvenance(
						fmt.Errorf("block argument body has type %s but expected type %s",
							bodyType, b.ExpectedReturnType),
						bodyType,
					)),
					b.BodyNode,
				)
			}
			bodyType = bodyType.Apply(subs).(hm.Type)
			b.resultMisfit = false
		}

		// Build the function type
		b.Inferred = hm.NewFnType(NewRecordType("", argSchemes...), bodyType)
		b.LocalNames = localNames
		b.enclosingVars = weakScope(ctx)
		b.Inferred.SetEffect(b.effect)
		t := b.Inferred
		b.SetInferredType(t)
		return t, nil
	})
}

func (b *BlockArg) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	return WithEvalErrorHandling(ctx, b, func() (Value, error) {
		if b.Inferred == nil {
			return nil, fmt.Errorf("BlockArg.Eval: function type not inferred")
		}

		// Extract all parameter names from the inferred function type
		// This includes both user-provided and unused parameters
		recordType, ok := b.Inferred.Arg().(*RecordType)
		if !ok {
			return nil, fmt.Errorf("BlockArg.Eval: expected RecordType for function arguments")
		}

		argNames := make([]string, len(recordType.Fields))
		for i, field := range recordType.Fields {
			argNames[i] = field.Key
		}

		body := b.BodyNode
		if b.query != nil {
			body = &queryBlockNode{plan: b.query, body: b.BodyNode}
		}
		return FunctionValue{
			Args:                argNames,
			LocalArgs:           b.LocalNames,
			Body:                body,
			Closure:             scope,
			FnType:              b.Inferred,
			Defaults:            make(map[string]Node), // Block args don't support defaults
			ArgDecls:            b.Args,
			IsBlockArg:          true,
			CapturedReturnFrame: currentReturnFrame(ctx),
			CapturedBreakFrame:  currentBlockCallFrame(ctx),
			// A block in a generic body sees that call's type variables.
			TypeArgs: captureTypeArgs(ctx, b.enclosingVars),
		}, nil
	})
}

func (b *BlockArg) Walk(fn func(Node) bool) {
	if !fn(b) {
		return
	}
	// Walk parameters
	for _, arg := range b.Args {
		arg.Walk(fn)
	}
	// Walk body
	b.BodyNode.Walk(fn)
}

// instantiateListMethod instantiates a list method's type by substituting
// the type variable 'a' with the actual element type of the list.
func instantiateListMethod(def BuiltinDef, elemType hm.Type) hm.Type {
	// The method's other variables (e.g. reduce's accumulator `b`) get new
	// identities first, so that the element type cannot capture them.
	own := hm.NewTypeVarSet()
	for _, param := range def.ParamTypes {
		own = own.Union(param.Type.FreeTypeVar())
	}
	if def.ReturnType != nil {
		own = own.Union(def.ReturnType.FreeTypeVar())
	}
	if def.BlockType != nil {
		own = own.Union(def.BlockType.FreeTypeVar())
	}
	// The element variable may be bounded (sort's); boundedElems checked
	// the element type against its bounds.
	elem := listElemVar(def)
	own.Remove('a')
	own.Remove(elem)
	rename := freshenSubs(own)
	instantiate := func(t hm.Type) hm.Type {
		if t == nil {
			return nil
		}
		return substituteTypeVar(t.Apply(rename).(hm.Type), elem, elemType)
	}

	// Build a record type for the method arguments, replacing TypeVar('a') with elemType
	args := NewRecordType("")
	for _, param := range def.ParamTypes {
		paramType := instantiate(param.Type)
		args.Add(param.Name, hm.NewScheme(nil, paramType))
	}

	// Similarly, handle the return type
	returnType := instantiate(def.ReturnType)

	fnType := hm.NewFnType(args, returnType)

	// Copy the block type if present, substituting type variables
	if def.BlockType != nil {
		blockType := instantiate(def.BlockType).(*hm.FunctionType)
		fnType.SetBlock(blockType)
	}

	return fnType
}

// substituteTypeVar recursively replaces a type variable with a concrete type
func substituteTypeVar(t hm.Type, tv hm.TypeVariable, replacement hm.Type) hm.Type {
	switch typ := t.(type) {
	case hm.NullableTypeVariable:
		if typ.TypeVariable == tv {
			return Nullable(replacement)
		}
		return typ
	case hm.TypeVariable:
		if typ == tv {
			return replacement
		}
		return typ
	case hm.NonNullType:
		// `a!` with a non-null a is a (compact's `[a!]!` of [Int!]!).
		inner := substituteTypeVar(typ.Type, tv, replacement)
		if nn, ok := inner.(hm.NonNullType); ok {
			return nn
		}
		return hm.NonNullType{Type: inner}
	case ListType:
		return ListType{Type: substituteTypeVar(typ.Type, tv, replacement)}
	case MapType:
		return MapType{Type: substituteTypeVar(typ.Type, tv, replacement)}
	case *hm.FunctionType:
		newFnType := hm.NewFnType(
			substituteTypeVar(typ.Arg(), tv, replacement),
			substituteTypeVar(typ.Ret(false), tv, replacement),
		)
		// Preserve the block type
		if typ.Block() != nil {
			newBlockType := substituteTypeVar(typ.Block(), tv, replacement).(*hm.FunctionType)
			newFnType.SetBlock(newBlockType)
			newFnType.SetBlockOptional(typ.BlockOptional())
		}
		return newFnType
	case *RecordType:
		newRec := NewRecordType(typ.Named)
		for _, field := range typ.Fields {
			fieldType, _ := field.Value.Type()
			newFieldType := substituteTypeVar(fieldType, tv, replacement)
			newRec.Add(field.Key, hm.NewScheme(nil, newFieldType))
		}
		newRec.Directives = typ.Directives
		return newRec
	default:
		return t
	}
}
