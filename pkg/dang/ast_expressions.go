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
	CallDirective *DirectiveApplication
	Fun           Node
	Args          Record
	BlockArg      *BlockArg // Optional block argument for bidirectional inference
	Loc           *SourceLocation

	// selectedThrough marks a call whose result is immediately selected from
	// (`.field`, `.method(...)` or `.{{ }}`), which defers the null probe of
	// GraphQL object fields to whatever runs the chain. See markSelectedThrough.
	selectedThrough bool

	callSite

	// implicit is the plan of the query the call describes, when it is an
	// implicit query block (see implicit_query.go).
	implicit *queryPlan

	// blockKey names the callee's trailing block when the call passes it
	// by name, among Args, rather than after its parentheses (see
	// findBlockByName). Evaluation hands that argument over as the block.
	blockKey string

	// host is set when the call makes a host command (see
	// host_commands.go): what it names.
	host *hostCall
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
		profileOf(ctx).resetRoute(c)
		c.implicit, c.host = nil, nil
		if d := c.CallDirective; d != nil {
			if _, err := d.Infer(ctx, env, fresh); err != nil {
				return nil, err
			}
			if sym, ok := c.Fun.(*Symbol); ok {
				frame := resolveBinding(env, sym.Name)
				d.memoFrame = declarationFrame(frame, sym.Name)
				if frame != nil && !isTopLevelFrame(frame, topLevelFrameFrom(ctx)) && !localValueBindingIsUnqualifiedImport(frame, sym.Name) {
					return nil, NewInferError(fmt.Errorf("@memoize requires a direct module call or an explicit method receiver"), d)
				}
			}
		}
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
			noteHostCall(ctx, c, effectOf(ft))

			// If the function came from a nullable receiver (e.g. t.foo()
			// where t is nullable), taint the return type as nullable too.
			if sel, ok := c.Fun.(*Select); ok && sel.NullableReceiver {
				if nnType, ok := t.(hm.NonNullType); ok {
					t = nnType.Type
				}
			}

			c.SetInferredType(t)
			if gql {
				implicit, qt, err := inferImplicitQuery(outer, c, t, c.selectedThrough)
				if err != nil {
					return nil, err
				}
				if c.implicit = implicit; implicit != nil {
					t = qt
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

// allFunctionTypes reports whether each of ts is a function type, one that may
// be null included.
func allFunctionTypes(ts []hm.Type) bool {
	for _, t := range ts {
		if fnTypeOf(hm.ResolveWeak(t)) == nil {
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
// block's body is reported as found, in terms of the pinned types. (Where
// the result's type varies, the call might have fit without them: see
// pinToExpected.)
func (c *FunCall) inferFunctionType(ctx context.Context, env hm.Env, fresh hm.Fresher, ft *hm.FunctionType) (hm.Type, error) {
	ft = instantiateCallee(ft)
	pinned, pin := c.pinToExpected(ctx, ft)
	if pinned != nil {
		args := slices.Clone(c.Args)
		pin.pinned = true
		t, err := c.inferCallChecked(ctx, env, fresh, pinned, pin)
		if err == nil || !pin.retry {
			return t, err
		}
		c.Args = args
	}
	return c.inferCallChecked(ctx, env, fresh, ft, &callPin{nullable: pin.nullable})
}

// pinToExpected returns ft with the type variables of its own that the
// type expected of the call binds in its result, or nil when there are none.
//
// Only variables the result holds as a generic type's arguments are pinned
// (`m` in `Handler[m]!`, not `a` in a bare `a`). Where the type is invariant
// in them, a result fits the type expected only when those variables are
// exactly what it binds them to. A bare `a` may be any subtype of what is
// expected (`unbox(Box(Toggle(1)))` as a Msg!), so it is left to the
// arguments.
//
// Where the type varies, a narrower argument would fit too, and the
// variables are pinned all the same: it is what gives a call the expected
// type when its arguments don't say, or say less (`mk(1)` as a Box[Int]!).
// But a block then takes the wider type. With
// `build[a](v: a, &f(x: a): String!): Box[a]!` and a covariant Box, the
// block of `build(cat) { c => c.meow }` gets a Pet! where a Box[Pet!]! is
// expected, and a Cat! where nothing is. The block's body failing isn't
// tried again without the pin (see callPin).
//
// The callee's undecided weak variables, a saved function's say, are one type
// for its later calls too, so what is expected of this one decides less of
// them. Where the type is invariant in one, it is pinned, as nothing else would
// do. Where the type varies, what the arguments say does, and is better kept: a
// Cat! for a Box[Pet!]! leaves the function making boxes of Cats. The type
// expected only says there which may be null (callPin.nullable), by letting what
// the result holds be: an Int! or an Int for an `a!` says nothing of a.
//
// Where it is pinned may leave open whether it may be null too, as a
// Cell[Int!]! does for a Cell[a!]!. It is taken as non-null only once all that
// is expected, of the result and of what is emitted, has been seen to leave
// that open (callPin.settle): an Exact[Int]! for an emitted Exact[a]! doesn't.
func (c *FunCall) pinToExpected(ctx context.Context, ft *hm.FunctionType) (*hm.FunctionType, *callPin) {
	hint := &callPin{
		weak:     hm.NewSubs(),
		open:     hm.NewSubs(),
		nullable: hm.TypeVarSet{},
		given:    hm.TypeVarSet{},
		blocks:   takesBlocks(ft),
	}
	base := ft
	if pinned := c.pinResultToExpected(ctx, ft, hint); pinned != nil {
		base = pinned
	}
	pin := hm.NewSubs()
	// Where the callee's declared emits go pins their type arguments the
	// same way: `forward(cmd)` inside a Cmd[Msg!] handler forwards a
	// Cmd[Msg!]. But a handler doesn't change what the handled code gives:
	// where any type fitting the handler's will do (Cmd is covariant), one
	// the call also returns is left to its arguments. So is any weak one,
	// which is there after the call whether it returns it or not.
	if row := ft.Emits(); row != nil {
		returned := base.Ret(false).FreeTypeVar()
		for _, t := range base.Emits() {
			t = hm.ResolveWeak(t)
			key, ok := emitKey(t)
			if !ok {
				continue
			}
			want := emitTarget(emitScopeFrom(ctx), key)
			if want == nil {
				continue
			}
			subs, err := hm.AssignableUncommitted(t, want)
			if err != nil {
				continue
			}
			said := hm.TypeVarSet{}
			for _, s := range subs.Iter() {
				if s.Tv.IsRigid() || !concreteHint(s.T) {
					continue
				}
				if s.Tv.IsWeak() {
					if co, _ := variesIn(t, s.Tv); !co && hint.expect(t, want, s) {
						said.Add(s.Tv)
					}
					continue
				}
				if returned.Contains(s.Tv) && varianceViolation(t, s.Tv, hm.Covariant) == nil {
					continue
				}
				pin.Add(s.Tv, s.T)
			}
			if len(said) > 0 {
				hint.emits = append(hint.emits, emitWant{t, want, said})
			}
		}
	}
	hint.settle(pin)
	if len(pin) > 0 {
		base = base.Apply(pin).(*hm.FunctionType)
	}
	if base == ft && len(hint.emits) == 0 {
		return nil, hint
	}
	return base, hint
}

// pinResultToExpected is pinToExpected for the type expected of the call's
// result.
func (c *FunCall) pinResultToExpected(ctx context.Context, ft *hm.FunctionType, hint *callPin) *hm.FunctionType {
	ret := hm.ResolveWeak(ft.Ret(false))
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
	// An `a!` holds no a: what is expected of it says nothing of one.
	weak := hm.TypeVarSet{}
	if bare, nonNull := stripNonNull(hm.ResolveWeak(ft.Ret(false))); !nonNull || !isTypeVar(bare) {
		for tv := range ret.FreeTypeVar() {
			if tv.Undecided() {
				weak[tv] = true
			}
		}
	}
	if len(own) == 0 && len(weak) == 0 {
		return nil
	}
	subs, err := hm.AssignableUncommitted(ret, want)
	if err != nil {
		return nil
	}
	pin := hm.NewSubs()
	for _, s := range subs.Iter() {
		if !concreteHint(s.T) {
			continue
		}
		switch {
		case own[s.Tv]:
			pin.Add(s.Tv, s.T)
		case weak[s.Tv]:
			hint.expect(ret, want, s)
		}
	}
	for tv, t := range hint.weak {
		pin.Add(tv, t)
	}
	if len(pin) == 0 {
		return nil
	}
	return ft.Apply(pin).(*hm.FunctionType)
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

// callPin is what the type expected of a call says of its callee (see
// pinToExpected), and tracks the call checked with the callee pinned by it.
type callPin struct {
	// pinned is set where the call is checked with the callee pinned, and
	// retry reports a failure the pinning may be to blame for: one of the
	// call's own checks, rather than the inference of an argument.
	//
	// Only the call's own checks count: an argument's own inference failing
	// within it is reported as it is, so a mistake deep in nested calls is
	// found once, not once per enclosing call's retry.
	pinned bool
	retry  bool
	// weak is what the callee's weak variables are pinned to. The pinned
	// callee no longer mentions them, so the call commits them itself.
	weak hm.Subs
	// nullable is the other weak variables that the type expected takes as
	// possibly null.
	nullable hm.TypeVarSet
	// open is what is expected of weak variables without saying whether they may
	// be null: an Int, for a Cell[a!] that is to be a Cell[Int!].
	open hm.Subs
	// given is those that something expected passes nulls to, as a Sink[Int] does
	// for a Sink[-a]: only a nullable type takes them.
	given hm.TypeVarSet
	// emits is what the callee emits and what that is expected to be. Once
	// settled, only what the arguments are to be settled with.
	emits []emitWant
	// blocks is that the callee takes blocks.
	blocks bool
}

// emitWant is a type a call emits, in its callee's variables, and the type
// expected of it. That only says what the variables in said are
// (callPin.expect): in a Put[=k, +v], it may say k, and leaves v to the call's
// arguments.
type emitWant struct {
	emit, want hm.Type
	said       hm.TypeVarSet
}

// expect notes what s, relating t with want, the type expected of it, says of an
// undecided weak variable of t, and reports whether only some types of it would
// do. The first to say what one is decides.
func (p *callPin) expect(t, want hm.Type, s hm.Substitution) bool {
	null := hm.TakenAsNull(t, want).Contains(s.Tv)
	nullable := !hm.NonNull(s.T).Eq(s.T)
	if co, contra := variesIn(t, s.Tv); co || contra {
		if !null || !nullable {
			return false
		}
		p.nullable.Add(s.Tv)
		if !co {
			p.given.Add(s.Tv)
		}
		return !co
	}
	if _, said := p.weak[s.Tv]; said {
		return true
	}
	is, said := p.open[s.Tv]
	switch {
	case said && !hm.NonNull(is).Eq(hm.NonNull(s.T)):
		// Another type altogether: one of the two won't fit.
	case !null && nullable:
		p.open.Add(s.Tv, s.T)
	default:
		p.weak.Add(s.Tv, s.T)
	}
	return true
}

// settle decides whether the open variables may be null, now that all that is
// expected of the call is known, and adds the weak variables pinned to pin.
//
// One is non-null, unless something passes it nulls, or a block might need it
// to be nullable. But where the result is only allowed to hold nulls, the
// arguments have a say (see keepNullable), so it isn't pinned. An event
// expected to say what such a variable is gets settled along with the arguments
// instead (emitFits), unless there are blocks: what those are checked against
// doesn't change for it.
func (p *callPin) settle(pin hm.Subs) {
	for tv, t := range p.open {
		if _, said := p.weak[tv]; said {
			continue
		}
		switch {
		case p.blocks || p.given.Contains(tv):
			p.weak.Add(tv, t)
		case !p.nullable.Contains(tv):
			p.weak.Add(tv, hm.NonNull(t))
		}
	}
	for tv, t := range p.weak {
		pin.Add(tv, t)
	}
	p.emits = slices.DeleteFunc(p.emits, func(e emitWant) bool {
		for tv := range e.said {
			if _, pinned := p.weak[tv]; !pinned {
				return p.blocks
			}
		}
		return true
	})
	for i := range p.emits {
		p.emits[i].emit, _ = applyTouched(p.emits[i].emit, pin)
	}
}

// emitFits returns what the call is expected to emit, where that is to be
// settled with its arguments (see settle), as an argument after them. It says
// what the variables in emitWant.said are as an argument's type does. Any other
// only has to fit: the arguments say what it is.
func (p *callPin) emitFits(at int) ([]*argFit, error) {
	var fits []*argFit
	for _, e := range p.emits {
		emit := hm.ResolveWeak(e.emit)
		subs, err := hm.AssignableUncommitted(emit, e.want)
		if err != nil {
			return nil, err
		}
		// Inferring an argument may have made one of them another variable.
		only := hm.TypeVarSet{}
		for tv := range e.said {
			only = only.Union(hm.ResolveWeak(tv).FreeTypeVar())
		}
		fit := &argFit{at: at, have: emit, want: e.want, only: only, open: bindsUndecided(subs)}
		fit.says(subs)
		fits = append(fits, fit)
	}
	return fits, nil
}

// takesBlocks reports whether a call of ft may pass it blocks.
func takesBlocks(ft *hm.FunctionType) bool {
	rec, ok := ft.Arg().(*RecordType)
	return ft.Block() != nil || ok && len(rec.Blocks) > 0
}

// variesIn reports whether t made with a wider type for tv, a variable it
// mentions, is a supertype of t, and whether it is a subtype of it.
func variesIn(t hm.Type, tv hm.TypeVariable) (co, contra bool) {
	// Nullable ones, for t to make non-null where it holds an a!.
	narrow, wide := hm.Type(BooleanType), hm.NewUnionType(BooleanType, StringType)
	with := func(is hm.Type) hm.Type { return t.Apply(hm.Subs{tv: is}).(hm.Type) }
	return hm.IsSubtypeOf(with(narrow), with(wide)), hm.IsSubtypeOf(with(wide), with(narrow))
}

// commit binds the weak variables that subs, what the call's arguments settled
// on, binds, together with those of the callee that were pinned, and returns
// subs with both. It fails when inferring an argument has bound a pinned one as
// something else since (`f(x: 1, c: f(…))`).
func (p *callPin) commit(subs hm.Subs) (hm.Subs, error) {
	if p.pinned && len(p.weak) > 0 {
		if subs == nil {
			subs = hm.NewSubs()
		}
		for tv, t := range p.weak {
			is, said := subs[tv]
			if !tv.Undecided() {
				is, said = tv, true
			}
			if said && !is.Eq(t) {
				return nil, fmt.Errorf("cannot use %s as %s", is, t)
			}
			subs[tv] = t
		}
	}
	return subs, hm.CommitWeak(subs)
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
	var fits []*argFit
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
		if scheme, has := argRecord.SchemeOf(k); has {
			paramType, _ := scheme.Type()
			co, _ := coerced.(*Coerce)
			at := slices.IndexFunc(argRecord.Fields, func(f Keyed[*hm.Scheme]) bool { return f.Key == k })
			fit := &argFit{at: at, key: k, value: uncoerced(arg.Value), have: argType, want: paramType, coerce: co, open: bindsUndecided(subs)}
			fit.says(subs)
			fits = append(fits, fit)
		}
		c.Args[i].Value = coerced
	}
	args := fits
	var settled *argSettlement
	for {
		for _, fit := range args {
			if err := fit.recheck(env); err != nil {
				return nil, pin.fail(err)
			}
		}
		emitted, err := pin.emitFits(len(argRecord.Fields))
		if err != nil {
			return nil, pin.fail(err)
		}
		fits = slices.Concat(args, emitted)
		keepNullable(fits, pin.nullable)

		// Merging widens a variable two arguments bind differently to a common
		// supertype, which only an argument producing into the variable takes:
		// every argument must fit the signature the arguments make together
		// (see argGroup.settle). Two that have no common supertype may still
		// have a common subtype both take (a function of Animals and one of
		// Pets).
		if settled, err = settleArgs(ctx, env, fresh, fits); err != nil {
			return nil, pin.fail(err)
		}
		// Settling may infer an argument again (reinferMisfits), and a call
		// nested in it bind a variable that the others left open. What they
		// settled on is then not what it is, so they are checked and settled
		// again. Each round binds one more, so this ends.
		if !slices.ContainsFunc(fits, (*argFit).outdated) {
			break
		}
	}
	argSubs := settled.subs

	// Which arguments a call must pass is up to the callee's declaration,
	// not to what the given ones make of its variables. It is reported once
	// those, and the blocks, have been checked. A block failing first may be
	// for lack of the argument, which would have told the block's types.
	missing := c.validateRequiredArgumentsInInfer(ft)
	var missingArg *missingArgumentError
	untypedBlock := errors.As(missing, &missingArg) && argRecord.Required[missingArg.Name]

	// Merging the arguments' constraints may pin weak variables (the
	// element type of a `let xs = []`) that no one argument did. The
	// callee's own are only bound here, with those the type expected of the
	// call pinned.
	if argSubs, err = pin.commit(argSubs); err != nil {
		return nil, pin.fail(settled.escapeError(err, c))
	}

	// Apply argument substitutions to the function type before inferring the
	// block arg, so that type variables resolved from arguments (like 'b' from
	// reduce's initial arg) are concrete in the block's expected param types.
	// Blocks don't change what those are, only decide the ones that are left.
	declared, declaredArgs := ft, argRecord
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
				if untypedBlock {
					return nil, missing
				}
				err = fmt.Errorf("argument %q: %w", k, err)
				if misfit {
					scheme, _ := declaredArgs.SchemeOf(k)
					want, _ := scheme.Type()
					settled.explainBlock(err, block, fnTypeOf(want))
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
			if untypedBlock && ft.Block() != nil {
				return nil, missing
			}
			if ft.Block() != nil {
				c.hintNamedBlocks(err, argRecord)
			}
			err = fmt.Errorf("block argument: %w", err)
			if misfit {
				settled.explainBlock(err, c.BlockArg, declared.Block())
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
			effectArg(ctx, env, calleeNameOf(c.Fun), c.Fun, ft.Block(), c.BlockArg)
			callbacks = append(callbacks, callbackEffect{key: argRecord.Trailing, eff: c.BlockArg.effect})
		}
	}
	if len(callbacks) > 1 {
		checkSiblingCallbacks(ctx, callbacks)
	}

	// Check that all required arguments are provided
	if missing != nil {
		return nil, missing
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
	absorbEmits(ctx, env, ft, c, emitCalleeName(c.Fun))
	open := c.recordCall(ft)
	// A function passed for a parameter and the parameter need not have
	// the same type. Keep what checking the whole call decided of both: a
	// pair(a, a) passed for (String!, String) takes two nullable Strings.
	final := func(t hm.Type) hm.Type {
		t, _ = applyTouched(t, argSubs)
		t, _ = applyTouched(t, blockArgSubs)
		t, _ = applyTouched(t, open)
		return t
	}
	for _, fit := range fits {
		if fit.coerce == nil || !holdsFnType(fit.have) {
			continue
		}
		have := final(fit.have)
		handsOff(fit.coerce, have, final(fit.want))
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
	}
	have, err := block.Infer(withDroppedBlock(ctx, want, block.BodyNode), env, fresh)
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
	effectArg(ctx, env, calleeNameOf(c.Fun), c.Fun, paramType, block)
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
	// `find(x: a!): a` may return null, which no use of its result can
	// then take for an Int!. (One written as a list's element too, or any
	// other generic type's argument, stands for what that holds, null or
	// not: see hm.NonNullVars.)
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
// occurrences are nullable, `a?`. Otherwise `let f = &find` with
// `find(x: a!): a` would give `f(1)` an `a` some use could take for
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
	// A nullable function calls through when present too, but doesn't
	// record a specialization in site.checked. Keep the actual decision
	// for the view checker without changing evaluation or reification.
	if err != nil || !called {
		return ret, called, err
	}
	if p := profileOf(ctx); p != nil {
		setIn(&p.commands.auto, node, fnTypeOf(t))
	}
	if ft, ok := t.(*hm.FunctionType); ok {
		ft = instantiateCallee(ft)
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

	// The callee may throw the block's result away (must_use.go).
	ctx = withDroppedBlock(ctx, expectedFnType, c.BlockArg.BodyNode)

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

	it, err := value.Infer(withExpectedType(ctx, value, dt), env, fresh)
	if err != nil {
		return value, nil, nil, false, err
	}

	// Weak variables of the callee's own (a saved function's) are one of the
	// things the arguments decide together: they are bound once those are
	// settled, not by whichever argument comes first.
	assignable := assignableForValue
	for tv := range dt.FreeTypeVar() {
		if tv.IsWeak() {
			assignable = assignableForValueUncommitted
			break
		}
	}
	subs, rename, err := assignableFnValue(env, it, dt, value, assignable)
	if err != nil {
		return value, it, nil, true, NewInferError(err, value)
	}
	if rename != nil {
		// A function value takes on the parameter's parameter names.
		it, _, _ = relabelFn(it, dt)
	}
	wrapped := wrapCoerceRelabel(value, dt, key, rename)
	if co, ok := wrapped.(*Coerce); ok {
		co.argType = it
	}
	return wrapped, it, subs, false, nil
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

		// In a bound program, a host command names its JS file by its
		// identity there.
		if c.host != nil {
			if bindings, ok := ctx.Value(hostBindingsKey{}).(*hostBindings); ok {
				id, err := bindings.moduleOf(c)
				if err != nil {
					return nil, err
				}
				argValues["module"] = StringValue{Val: id}
			}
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
			return NewInferError(&missingArgumentError{Name: field.Key}, c)
		}
	}

	return nil
}

// missingArgumentError reports a call that leaves out a parameter it must
// pass (see requiredCallArgument).
type missingArgumentError struct {
	Name string
}

func (e *missingArgumentError) Error() string {
	return fmt.Sprintf("missing required argument: %q", e.Name)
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
	if c.CallDirective != nil {
		c.CallDirective.Walk(fn)
	}
}

// Symbol represents a symbol/variable reference
type Symbol struct {
	// local is the declaration of a sequential binding, not the value of
	// its cell. A selection resolves its receiver, not its field, this way.
	localBinding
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

	// gqlEntry identifies a root field or mutation namespace. source
	// records the resolved binding for it or a namespace used as a receiver.
	gqlEntry *gqlEntry
	source   *querySource

	// called marks the callee of a call (see markCalled), and implicit is
	// the plan of the query the name describes, when it is an implicit
	// query block (see implicit_query.go).
	called   bool
	implicit *queryPlan

	// selfType is self's type where a function is read by this name: a
	// method's receiver (see bindLexicalSelf).
	selfType *Type
}

var _ Node = (*Symbol)(nil)
var _ Evaluator = (*Symbol)(nil)

func (s *Symbol) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	return WithInferErrorHandling(s, func() (hm.Type, error) {
		profile := profileOf(ctx)
		if profile != nil {
			delete(profile.commands.bindings, s)
			profile.resetRoute(s)
		}
		s.implicit = nil
		s.localBinding = localBinding{}
		s.source, s.gqlEntry = nil, nil
		if err := checkQueryRecordName(ctx, env, s.Name); err != nil {
			return nil, err
		}
		scheme, status, frame := lookupBinding(env, s.Name)
		if status == schemePending {
			// Its declaration has no type yet. No enum value or import of
			// that name is what evaluation would read.
			return nil, &nameNotFoundError{Name: s.Name, Pending: true}
		}
		if status == schemeUnmet {
			return nil, unmetMember(env, s.Name)
		}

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

		if declaration, ok := frame.(*Type); ok {
			s.localBinding = declaration.localBinding
		}
		if d, ok := s.local.(*FieldDecl); ok {
			if fn := d.funDecl(); fn != nil {
				if fr := ownerFrame(effFrameFrom(ctx), fn.fnEffects().latent); fr != nil && fr.recursive == nil {
					fr.recursive = s
				}
			}
		}
		var t hm.Type
		if status == schemeFound {
			if err := checkDefaultName(ctx, env, s.Name); err != nil {
				return nil, err
			}
			t, _ = scheme.Type()
			if imp, ok := s.local.(*ImportDecl); ok && s.Name != imp.Name.Name {
				binding, found := imp.blockBindings[s.Name]
				if !found {
					return nil, fmt.Errorf("cannot resolve unqualified binding %s from %s", s.Name, imp.Name.Name)
				}
				s.localSlot = binding.slot
			}
		} else {
			t, err = readLater(ctx, env, s)
			if err != nil {
				return nil, err
			}
			if t == nil {
				return nil, &nameNotFoundError{Name: s.Name, Near: similarNames(s.Name, namesInScope(ctx, env))}
			}
		}
		if _, failed := t.(poisonType); failed {
			// Its declaration failed, and said so.
			return nil, &poisonedError{Name: s.Name}
		}
		if err := foreignMemberError(s.Name, t); err != nil {
			return nil, err
		}
		if err := webSymbol(ctx, s, scheme, t); err != nil {
			return nil, err
		}
		// A way into a GraphQL import, unless this names a field of a
		// selection, read off the selected type itself.
		if rec, isType := env.(*Type); !isType || rec.SourceSchema == nil {
			s.gqlEntry = gqlEntryOf(scheme)
		}
		s.source = s.querySource(ctx, frame, t)
		// A refinement the read can't trust gives way to the declared type,
		// which, for a mutable binding, is pinned to what it is now.
		t = readNarrowed(ctx, env, s.Name, s, t)
		t = hm.ResolveWeak(t)
		isFn := fnTypeOf(t) != nil
		noteTopReadOf(ctx, frame, s.Name, s)
		noteLocalRead(ctx, s)
		noteSessionRead(ctx, env, s, t)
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
				absorbEmits(ctx, env, fnTypeOf(before), s, s.Name)
			}
		}
		s.selfType = nil
		if self := env.GetDynamicScopeType(); self != nil && isFn {
			s.selfType, _ = unwrapNonNull(self).(*Type)
		}
		// A function value outside a call position escapes.
		if fnTypeOf(t) != nil && !fnAllowedAt(ctx, s) {
			t, err = functionValue(ctx, s, s.Name, t)
			if err != nil {
				return nil, err
			}
		}
		t = fnValueType(t)
		s.SetInferredType(t)
		if s.gqlEntry != nil {
			s.implicit, t, err = inferImplicitQuery(ctx, s, t, s.selectedThrough || s.called)
			if err != nil {
				return nil, err
			}
		}
		if profile != nil {
			profile.commands.bind(s, frame, scheme, bodyFrame(ctx))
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
			if conflicts := modVal.Mod.CheckValueConflict(s.slot()); len(conflicts) > 0 {
				return nil, ambiguousValueError(s.Name, conflicts)
			}
		}

		val, found, err := scope.Lookup(ctx, s.slot())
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
			val = fn.bindLexicalSelf(ctx, scope, s.selfType)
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
	CallDirective    *DirectiveApplication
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
	// builtinNumeric is set for a collection method only numbers have
	// (List.sum), whose result depends on which they are (see noteNumeric).
	builtinNumeric bool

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
	profileOf(ctx).resetRoute(d)
	d.implicit = nil
	if mark := d.CallDirective; mark != nil {
		if _, err := mark.Infer(ctx, env, fresh); err != nil {
			return nil, err
		}
	}
	t, err := d.infer(ctx, env, fresh)
	if err != nil {
		return nil, err
	}
	// A method outside a call position is a value.
	if fnTypeOf(t) != nil && !fnAllowedAt(ctx, d) {
		t, err = functionValue(ctx, d, d.Field.Name, t)
		if err != nil {
			return nil, err
		}
	}
	// A method taken as a value keeps its `a!` meaning (see fnValueType).
	t = fnValueType(t)
	if d.gqlEntry != nil || d.gqlChain {
		implicit, qt, err := inferImplicitQuery(ctx, d, t, d.selectedThrough || d.called)
		if err != nil {
			return nil, WrapInferError(err, d)
		}
		if d.implicit = implicit; implicit != nil {
			t = qt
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
	d.builtinMethodType, d.builtinNumeric = nil, false
	d.staticOwner, d.gqlEntry, d.gqlChain = nil, nil, false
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
					before := t
					t, called, err = d.autoCallInstantiated(ctx, env, d, t)
					d.keepCallable = !called
					if err != nil {
						return nil, err
					}
					if called && fnTypeOf(before) != nil {
						absorbCall(ctx, effectOf(before), d, d.Field.Name)
						absorbEmits(ctx, env, fnTypeOf(before), d, emitCalleeName(d))
					}
				}
				d.staticOwner = owner
				d.noteGraphQLMember(ctx, scheme)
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

		// GraphQL object lists are not directly iterable: callers must first
		// select fields on the elements (e.g. value.{{id}}) to convert them
		// into a regular list. Detect this case before falling through to
		// the env path, which would surface a confusing internal error.
		if _, ok := unwrapNonNull(lt).(GraphQLListType); ok {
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
		// A method may ask for more than any list, or any value of its type,
		// is: read it off the receiver as it takes it.
		native, err := d.receiverType.nativeMethod(d.Field.Name)
		if err != nil {
			return nil, err
		}
		if native != nil {
			rec = native.receiver
		}
		scheme, found := rec.SchemeOf(d.Field.Name)
		if !found {
			member, err := conditionalMember(d.receiverType, d.Field.Name)
			if err != nil {
				if private := checkMemberAccessible(ctx, rec, d.Field.Name); private != nil {
					err = private
				}
				tv := fresh.Fresh()
				d.SetInferredType(tv)
				return tv, err
			}
			if member != nil {
				d.receiverType, rec = member.receiver, member.receiver
				scheme, found = member.scheme, true
			}
		}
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
		if err := webLacksMember(ctx, lt, d.Field.Name, d); err != nil {
			return nil, err
		}
		d.noteGraphQLMember(ctx, scheme)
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
		if native != nil {
			d.builtinMethodType = t.(*hm.FunctionType)
			d.builtinNumeric = native.def.requires.asks(numericConstraint)
			if d.builtinNumeric && !d.AutoCall {
				// Even a bound reference needs a type for the empty zero.
				d.recordCall(d.builtinMethodType)
				d.noteNumeric(ctx, env, d, d, t)
				d.builtinMethodType = d.checked
				t = d.checked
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
				absorbEmits(ctx, env, fnTypeOf(before), d, emitCalleeName(d))
			}
			if called && native != nil {
				d.builtinMethodType = d.checked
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
							return fnVal.bindLexicalSelf(ctx, scope, d.receiverType), nil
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
		// The registry's signature still has the collection's type parameter.
		// Use the signature checked at this selection, resolving variables from
		// an enclosing generic call without modifying the shared builtin value.
		fn.FnType = runtimeType(ctx, d.builtinMethodType).(*hm.FunctionType)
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
	if d.CallDirective != nil {
		d.CallDirective.Walk(fn)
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
		profileOf(ctx).resetRoute(i)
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

		if elem, ok := elemOf(ListTypeModule, unwrapped); ok {
			intType, err := NonNullTypeNode{&NamedTypeNode{nil, "Int", i.Index.GetSourceLocation()}}.Infer(ctx, env, fresh)
			if err != nil {
				return nil, err
			}
			if _, err := hm.Assignable(indexType, intType); err != nil {
				return nil, fmt.Errorf("list index must be Int!, got %s", indexType)
			}
			elementType = elem
		} else if value, ok := elemOf(MapTypeModule, unwrapped); ok {
			strType, err := NonNullTypeNode{&NamedTypeNode{nil, "String", i.Index.GetSourceLocation()}}.Infer(ctx, env, fresh)
			if err != nil {
				return nil, err
			}
			if _, err := hm.Assignable(indexType, strType); err != nil {
				return nil, fmt.Errorf("map key must be String!, got %s", indexType)
			}
			elementType = value
		} else {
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
	Called    bool             `dang:"spelling"` // Written with parentheses, if empty ones; `dang fmt` drops those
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

	// origin is set on a copy of an inline fragment of a named fragment's
	// body (see FieldSelection's).
	origin *spreadOrigin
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

	Inferred *Type
	IsList   bool // TODO respect

	// spreads are the named fragments spread directly into this body, whose
	// conditions the receiver must satisfy.
	spreads []appliedSpread

	// The resolved fields (including expanded spreads) can directly read
	// an imported GraphQL member even on a native receiver. Their
	// synthetic calls and symbols aren't part of the source AST walk.
	gqlMember bool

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
		if gql {
			// What it selects is data: nothing continues the expression. (A
			// lazy inline fragment, `.{{ ... on Post }}`, narrows to an
			// object, but checks the type with a request of its own: off a
			// mutation, that is the mutation sent, so it ends there too.)
			implicit, qt, err := inferImplicitQuery(outer, o, t, false)
			if err != nil {
				return nil, err
			}
			if o.implicit = implicit; implicit != nil {
				t = qt
			}
		}
		return t, nil
	})
}

// inferOn infers the body, its named fragments already expanded, as a
// selection from a value of receiverType. Infer calls it with its receiver's
// type; a named fragment's declaration with its type condition.
func (o *ObjectSelection) inferOn(ctx context.Context, receiverType hm.Type, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	o.gqlMember = false
	// Handle inline fragments (union/interface selection)
	if len(o.InlineFragments) > 0 {
		return o.inferInlineFragments(ctx, receiverType, env, fresh)
	}

	// Handle regular object types
	t, err := o.inferSelectionType(ctx, receiverType, env, fresh)
	if err != nil {
		return nil, err
	}

	resultType := selectedType(receiverType, t)
	o.SetInferredType(resultType)
	return resultType, nil
}

// selectedType is the type of a selection from a value of type receiver, each
// object in it selecting t: receiver's lists, however deep, and nullability,
// holding t.
func selectedType(receiver, t hm.Type) hm.Type {
	if nn, ok := receiver.(hm.NonNullType); ok {
		return hm.NonNullType{Type: selectedType(nn.Type, t)}
	}
	if elem, ok := listElementTarget(receiver); ok {
		// Selecting makes a GraphQL list's elements data, in a regular list.
		return ListOf(selectedType(elem, t))
	}
	return t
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
		markSelectedThrough(n.Expr)
	case *FunCall:
		n.selectedThrough = true
	case *Select:
		n.selectedThrough = true
	case *Symbol:
		n.selectedThrough = true
	case *NonNullAssert:
		// Not passed on here: the assertion decides (see
		// NonNullAssert.Infer).
		n.selectedThrough = true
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
	unwrapped := unwrapNonNull(receiverType)
	_, isGraphQLList := unwrapped.(GraphQLListType)
	isList := false
	if elem, ok := listElementTarget(unwrapped); ok {
		isList = true
		unwrapped = unwrapNonNull(elem)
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
			if isGraphQLList {
				return nil, fieldlessOnGraphQLList(frag, memberMod)
			}
			// Lazy inline fragment: no field sub-selection, use the full concrete type.
			// This allows chaining further calls on the result as a GraphQLValue.
			narrowedUnion.LinkMember(memberMod)
			frag.Inferred = memberMod
		} else {
			// Create a narrowed module with only the selected fields.
			narrowedMember := newProjection(memberMod)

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

	// For a single lazy fragment (no fields), the result type is the concrete type directly,
	// not wrapped in a union. This enables chaining as a GraphQLValue.
	// Nullability is driven by the fragment's NonNull flag (... on Container!).
	if len(o.InlineFragments) == 1 && len(o.InlineFragments[0].Fields) == 0 {
		frag := o.InlineFragments[0]
		var resultType hm.Type = frag.Inferred
		if frag.NonNull {
			resultType = hm.NonNullType{Type: resultType}
		}
		o.SetInferredType(resultType)
		return resultType, nil
	}

	// The result type preserves list/non-null wrapping from the receiver
	resultType := selectedType(receiverType, narrowedUnion)

	o.SetInferredType(resultType)
	return resultType, nil
}

// newProjection returns a projection of mod with no fields yet, linked back to
// it for runtime matching.
func newProjection(mod *Type) *Type {
	p := NewType(mod.Name(), ObjectKind)
	p.Qualifier = mod.Qualifier
	p.SourceSchema = mod.SourceSchema
	p.Canonical = mod
	return p
}

// fieldlessOnGraphQLList is the error of frag, an inline fragment on member
// that selects no fields, in a selection from a GraphQL list. The list is one
// query of all its elements, not a handle on any one of them, so there is
// nothing for the fragment to narrow an element to.
func fieldlessOnGraphQLList(frag *InlineFragment, member *Type) error {
	example := "..."
	if field := selectableLeaf(member); field != "" {
		example = field
	}
	return itemInferError(fmt.Errorf("`... on %s` selects no fields on a GraphQL list; select the fields you need in the fragment, for example `... on %s {{ %s }}`",
		frag.TypeName.Name, frag.TypeName.Name, example), frag, frag.origin)
}

// selectableLeaf names a field of t, a schema's type, that a selection can
// hold as it is: a scalar or enum taking no required arguments, preferably
// not just its ID. It is empty if t has none.
func selectableLeaf(t *Type) string {
	if t.SourceSchema == nil {
		return ""
	}
	def := t.SourceSchema.Types.Get(t.Named)
	if def == nil {
		return ""
	}
	id := ""
	for _, f := range def.Fields {
		if !gqlIsLeaf(t.SourceSchema, gqlNamed(f.TypeRef)) || !hasZeroRequiredArgs(f) || f.Directives.ExpectedType() != "" {
			continue
		}
		if f.Name != "id" {
			return f.Name
		}
		id = f.Name
	}
	return id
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
	if innerType, ok := listElementTarget(receiverType); ok {
		elementType, err := o.inferSelectionType(ctx, innerType, env, fresh)
		if err != nil {
			return nil, err
		}
		o.IsList = true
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
		// A named fragment's arguments are expressions of its declaration,
		// and may not spread it again.
		argCtx := withArgFragments(ctx, field.origin.fragments()...)
		fieldType, err = funCall.Infer(argCtx, field.origin.argEnv(env), fresh)
		if err != nil {
			return nil, fieldInferError(err, field)
		}
		field.InferredCall = funCall
		o.gqlMember = o.gqlMember || readsGraphQL(funCall)
		// The operation's source walk sees a spread, not its arguments.
		// Inspect them here, inferred with the fragment's bindings.
		if field.origin != nil && !o.gqlMember {
			o.gqlMember = graphQLRefIn(funCall) != nil
		}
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
		fieldEnv := rec
		var extension *typeExtension
		if t, ok := rec.(*Type); ok {
			// As for `x.name`: see Select.
			member, err := conditionalMember(t, field.Name)
			if err != nil {
				return nil, fieldInferError(err, field)
			}
			if member != nil {
				extension = member.ext
				rec, fieldEnv = member.receiver, member.scope(field.Name)
			}
		}
		fieldType, err = symbol.Infer(outsideTypeBodies(ctx), fieldEnv, fresh)
		if err != nil {
			var notFound *nameNotFoundError
			if errors.As(err, &notFound) && notFound.Name == field.Name {
				// A field of the receiver, not a name in scope.
				return nil, fieldInferError(fieldNotFoundError(ctx, field.Name, rec), field)
			}
			return nil, fieldInferError(err, field)
		}
		if ft := fnTypeOf(fieldType); field.Called && symbol.keepCallable && ft != nil {
			// `f()` is a call, where the bare name would be a reference.
			if err := (&FunCall{Loc: field.Loc}).validateRequiredArgumentsInInfer(ft); err != nil {
				return nil, err
			}
		}
		if readsGraphQL(symbol) {
			o.gqlMember = true
			// A native projection evaluates a selection on the receiver,
			// not the synthetic symbol's implicit query.
			refuseAppMemberRead(ctx, field, symbol.Name)
		}
		field.receiverType, _ = rec.(*Type)
		field.keepCallable = symbol.keepCallable
		field.callSite = symbol.callSite
		if p := profileOf(ctx); p != nil {
			// Preserve the resolved read; it isn't in the syntax tree.
			setIn(&p.commands.reads, field, symbol)
			if extension != nil {
				// member.scope is temporary; the method belongs to the extension.
				b := p.commands.bindings[symbol]
				b.slot.frame = extension.frame
				setIn(&p.commands.bindings, symbol, b)
			}
		}
	}

	// Symbol.Infer and FunCall.Infer already account for the invocation
	// performed by evaluation. Its result may itself be a function; do not
	// infer a second call that evaluation never makes.
	ret := fieldType

	// Handle nested selections
	if field.Selection != nil {
		// Set the receiver for the nested selection to match the field we're selecting from
		field.Selection.Receiver = nil // Will be inferred from the receiver type

		t, err := field.Selection.inferOn(ctx, ret, env, fresh)
		if err != nil {
			return nil, err
		}
		o.gqlMember = o.gqlMember || field.Selection.gqlMember || selectsGraphQL(ret)
		return t, nil
	}

	return ret, nil
}

func (o *ObjectSelection) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	if o.implicit != nil {
		return evalImplicitQuery(ctx, scope, o, o.implicit)
	}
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
				return ListValue{Elements: results, ElemType: recordedRuntimeType(ctx, recordedElemType(o.GetInferredType()))}, nil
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
		return o.evalGraphQLLazyInlineFragments(gqlVal, ctx)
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
	return o.convertResultOf(gqlVal, o.GetInferredType(), result)
}

// evalGraphQLLazyInlineFragments handles inline fragments with no field sub-selections,
// on a single object (inference refuses them on a list, see fieldlessOnGraphQLList).
// It queries only __typename to determine the concrete type, then returns a GraphQLValue
// that can be chained further. If the runtime type doesn't match any fragment, returns
// null (for nullable receivers) or an error (for non-null receivers).
func (o *ObjectSelection) evalGraphQLLazyInlineFragments(gqlVal GraphQLValue, ctx context.Context) (Value, error) {
	query := gqlVal.QueryChain
	if query == nil {
		return nil, fmt.Errorf("GraphQL lazy inline fragments: no query chain")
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

// convertResultOf converts result, what the server answered o's selection from
// gqlVal with, to a value of static type t. That is o's own type unless gqlVal
// is an element of a list o selects from (see evalSelectionAt).
func (o *ObjectSelection) convertResultOf(gqlVal GraphQLValue, t hm.Type, result any) (Value, error) {
	if gqlVal.Field == nil {
		return nil, fmt.Errorf("GraphQL value %s has no field to read its result as", gqlVal.Name)
	}
	ref := gqlVal.Field.TypeRef
	if gqlVal.MaybeNull && ref.Kind == introspection.TypeKindNonNull {
		// A nullable field before it in the chain may have been null.
		ref = ref.OfType
	}
	return o.convertResult(result, ref, gqlVal.TypeName, t, gqlVal.Schema, gqlVal.TypeScope, gqlVal.Client, gqlVal.fieldName())
}

// convertResult converts raw, the value at path in a GraphQL response of a
// field of type ref that o selects from, its objects of type typeName. ref
// says where raw holds lists, objects and nulls, never raw itself: where the
// two disagree, the response broke the schema the code was checked against,
// so no value is made of it. t is the static type of the result, which the
// lists it holds record their element types from (see recordedElemType).
func (o *ObjectSelection) convertResult(raw any, ref *introspection.TypeRef, typeName string, t hm.Type, schema *introspection.Schema, typeScope TypeScope, client graphql.Client, path string) (Value, error) {
	if ref.Kind == introspection.TypeKindNonNull {
		if raw == nil {
			return nil, materializeError(path, "null is not allowed for %s", gqlTypeString(ref))
		}
		ref = ref.OfType
	}
	if raw == nil {
		// A null object or list stays null, rather than becoming an empty
		// record.
		return NullValue{}, nil
	}
	if ref.Kind == introspection.TypeKindList {
		items, ok := raw.([]any)
		if !ok {
			return nil, materializeError(path, "expected array, got %s", decodedKind(raw))
		}
		elemType := recordedElemType(t)
		elements := make([]Value, len(items))
		for i, item := range items {
			elem, err := o.convertResult(item, ref.OfType, typeName, elemType, schema, typeScope, client, joinIndexPath(path, i))
			if err != nil {
				return nil, err
			}
			elements[i] = elem
		}
		return ListValue{Elements: elements, ElemType: recordedOr(elemType)}, nil
	}
	object, ok := raw.(map[string]any)
	if !ok {
		return nil, materializeError(path, "expected object, got %s", decodedKind(raw))
	}
	if len(o.InlineFragments) > 0 {
		return o.convertFragmentObject(object, schema, typeScope, client, path)
	}
	return convertResultFields(object, o.Fields, typeName, o.Inferred, schema, typeScope, client, path)
}

// convertFragmentObject converts resultMap, the object at path in a GraphQL
// response, by the inline fragment on its __typename.
func (o *ObjectSelection) convertFragmentObject(resultMap map[string]any, schema *introspection.Schema, typeScope TypeScope, client graphql.Client, path string) (Value, error) {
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
			// Fields convert as they do outside a fragment: lists,
			// nulls, enums and further fragments included.
			return convertResultFields(resultMap, frag.Fields, typeName, resultMod, schema, typeScope, client, path)
		}
	}

	return unmatchedMember(), nil
}

// convertResultFields makes a record of type result of the fields selected from
// object, an object of the schema's type typeName at path in a GraphQL
// response. A field the response leaves out is null.
func convertResultFields(object map[string]any, fields []*FieldSelection, typeName string, result TypeScope, schema *introspection.Schema, typeScope TypeScope, client graphql.Client, path string) (Value, error) {
	resultObject := NewObject(result)
	for _, field := range fields {
		schemaField := gqlFieldOf(schema, typeName, field.Name)
		if schemaField == nil {
			return nil, fmt.Errorf("field %s not found on GraphQL type %s", field.Name, typeName)
		}
		// The response is keyed by the output name (alias when present),
		// while schema lookups use the underlying field name.
		key := field.OutputKey()
		raw, at, ref := object[key], joinFieldPath(path, key), schemaField.TypeRef
		var val Value
		var err error
		if sel := field.Selection; sel != nil {
			val, err = sel.convertResult(raw, ref, gqlNamed(ref), sel.GetInferredType(), schema, typeScope, client, at)
		} else {
			val, err = graphQLResultToValue(raw, ref, schemaField.Directives.ExpectedType(), schema, typeScope, client, at)
		}
		if err != nil {
			return nil, err
		}
		resultObject.Bind(key, val, PublicVisibility)
	}
	return resultObject, nil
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
		return ListValue{Elements: results, ElemType: recordedRuntimeType(ctx, elemType)}, nil
	case GraphQLValue:
		// GraphQL receivers are special-cased so the whole selection becomes a
		// single batched query — the GraphQL server resolves the sibling fields
		// in parallel, just as it would for a query written by hand.
		return o.evalGraphQLSelection(v, t, ctx, scope)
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
	resultObject.inst = recordBuilt(ctx, result)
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

// evalGraphQLSelection queries the selected fields of gqlVal in one request.
// The result has static type t (see evalSelectionAt).
func (o *ObjectSelection) evalGraphQLSelection(gqlVal GraphQLValue, t hm.Type, ctx context.Context, scope ValueScope) (Value, error) {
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
	return o.convertResultOf(gqlVal, t, result)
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
	return inferRecorded(c, func() (hm.Type, error) {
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
			return passDropOn(ctx, c, branch)
		}

		thenEnv := withNarrowings(ctx, env, facts.Truthy)
		thenStart := enterBranch(ctx)
		thenType, err := c.Then.Infer(branchCtx(c.Then), thenEnv, fresh)
		if err != nil {
			return nil, err
		}
		if dropped {
			if err := droppedValue(branchCtx(c.Then), c.Then, thenType); err != nil {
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
				if err := droppedValue(branchCtx(c.Else), c.Else, elseType); err != nil {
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
			case *FunDecl, *NewConstructorDecl, *ObjectDecl, *ExtendDecl:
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
			case *FunDecl, *NewConstructorDecl, *ObjectDecl, *ExtendDecl:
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
	// `continue` value) doesn't fit ExpectedReturnType, and gives is what
	// that result is.
	resultMisfit bool
	gives        hm.Type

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
		b.resultMisfit, b.gives = false, nil
		// A block whose value is declared a GraphQL.Query describes one:
		// its body is the data selected, not the Query (see
		// query_block.go). One whose value is declared a GraphQL.Mutation
		// describes a mutation the same way.
		isMutation := b.ExpectedReturnType != nil && isGraphQLMutation(b.ExpectedReturnType)
		isQuery := b.ExpectedReturnType != nil && isGraphQLOperation(b.ExpectedReturnType) && len(b.Args) == 0 && !b.ImplicitUnderscore
		b.query = nil
		if isQuery {
			// No hint: the body's type is the data's.
			bodyCtx = withQueryBody(withinQueryBlock(bodyCtx), b.BodyNode, isMutation)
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
			plan, err := buildQueryPlan(ctx, b.BodyNode, isMutation)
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
			b.resultMisfit, b.gives = true, bodyType
			// misfit is the error err of n, whose type is t. Where t is a query
			// or a mutation, its data may have been meant (see queryAsData).
			misfit := func(t hm.Type, err error, n Node) error {
				return NewInferError(queryAsData(ctx, t, wanting(b.ExpectedReturnType, err)), n)
			}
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
					return nil, misfit(
						contType,
						boundErrorOr(err, fmt.Errorf("continue type mismatch: expected %s, inferred %s", b.ExpectedReturnType, contType)),
						errorNode,
					)
				}
			}

			subs, err := hm.Assignable(bodyType, b.ExpectedReturnType)
			if err != nil {
				if ce, ok := boundMismatch(bodyType, b.ExpectedReturnType); ok {
					return nil, misfit(bodyType, ce, b.BodyNode)
				}
				if nullableResult(bodyType, b.ExpectedReturnType) {
					return nil, NewInferError(
						fmt.Errorf("block argument body may be null (%s), but must not be: supply a default with ??", bodyType),
						b.BodyNode,
					)
				}
				return nil, misfit(
					bodyType,
					boundErrorOr(err, withUnionProvenance(
						fmt.Errorf("block argument body has type %s but expected type %s",
							bodyType, b.ExpectedReturnType),
						bodyType,
					)),
					b.BodyNode,
				)
			}
			bodyType = bodyType.Apply(subs).(hm.Type)
			b.resultMisfit, b.gives = false, nil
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
			CapturedHandlers:    currentFrame(ctx).handlers,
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
