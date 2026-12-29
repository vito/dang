package dang

// Implicit query blocks: on the web target (see Target), a GraphQL
// expression outside a query block is one. Nothing there can wait for a
// response, so the expression can't run: it is read as `GraphQL.query {
// <expr> }` would be, by the same planner (buildQueryPlan), and is the same
// Query value on both backends, for a host to send. Its type is
// GraphQL.Query[T], T the data it selects, so using it as that data is an
// ordinary type error where it happens.
//
// The expression is the maximal one: from a way into an import (a root
// field, by its name or off the import) through every field selected and
// called after it, to the `{{ }}` selection or the leaf that ends it.
//
//	users.{{name}}                   one expression: a Query of names
//	user(name: n).manager.{{name}}   one expression, n its variable
//	Test.{{ a: users.{{name}} }}     one expression, a record of root fields
//	serverInfo.version               one expression: a Query of a String
//	users.{{name}}.length            the selection is the expression, and
//	                                 .length is selected on its Query
//	user(name: n)                    one expression, of an object: refused
//
// Where it ends is decided by each node as it is inferred, innermost first.
// A node reading GraphQL (see readsGraphQL) whose value is data ends an
// expression: nothing after it selects GraphQL. One whose value is a
// GraphQL object, or a field still to call, ends it unless a selection or a
// call goes on from it (see markSelectedThrough, markCalled), which then is
// GraphQL too, and decides in turn. So an object is only ever part of an
// expression, and one that isn't is refused by the planner: an object can't
// be held.
//
// The arguments of the fields are inferred as a query block's are
// (withinQueryBlock): they are the query's variables, evaluated where the
// expression is, and GraphQL in them isn't a query of its own. Nor is the
// GraphQL inside an explicit query block, which is the block's.
//
// An expression that starts at an import's Mutation is an implicit mutation
// block the same way: its type is GraphQL.Mutation[T], and it is the
// Mutation `GraphQL.mutation { <expr> }` would be.
//
//	Mutation.addUser(name: n).{{id}}    one expression: a Mutation of an id
//	Test.Mutation.deleteUser(id: x)     one expression: a Mutation of a Boolean
//	Mutation.addUser(name: n)           one expression, of an object: refused
//
// A `!` in a mutation's expression is a part of it, and asserts the step it is
// written on, as in a script: the data the host answers with is decoded so (see
// queryShape.asserted), as nothing else can assert it before then. A query's
// is refused, as in a query block: its data is asserted where it is read.
//
//	Mutation.rename(to: n)!.age         a Mutation of an Int, the user asserted
//	Mutation.rename(to: n)!.age!        a Mutation of an Int!, both asserted
//	Mutation.rename(to: n).{{name}}!    a Mutation of the record, asserted

import (
	"context"
	"errors"
	"fmt"

	"github.com/vito/dang/v2/pkg/hm"
)

// describesGraphQL reports whether GraphQL inferred under ctx describes a
// query of its own, rather than run or belong to a query being described:
// on the web target, outside a query block.
func describesGraphQL(ctx context.Context) bool {
	return !inQueryBlock(ctx) && isWebTarget(ctx)
}

// readsGraphQL reports whether n, inferred, reads GraphQL: a way into an
// import, a field of a GraphQL object, a call of either, or a `{{ }}`
// selection from an object or an import.
func readsGraphQL(n Node) bool {
	switch x := unwrapGrouped(n).(type) {
	case *Symbol:
		return x.gqlEntry != nil
	case *Select:
		return x.staticOwner == nil && (x.gqlEntry != nil || x.gqlChain)
	case *FunCall:
		return readsGraphQL(x.Fun)
	case *ObjectSelection:
		return x.Receiver != nil && selectsGraphQL(x.Receiver.GetInferredType())
	}
	return false
}

// inferImplicitQuery makes n, a node reading GraphQL whose type is t, an
// implicit query block where it is one (see above): where GraphQL
// describes queries, and n ends an expression. continued says a selection
// or a call goes on from n. It returns the query's plan and its type, a
// Query of t, or else no plan and t.
func inferImplicitQuery(ctx context.Context, env hm.Env, n Node, t hm.Type, continued bool) (*queryPlan, hm.Type, error) {
	// An ID read as an object ends one too, though the object it loads is
	// selected from: `Mutation.f(x).sync.manager`.
	if continued && !isGraphQLData(t) && (fnTypeOf(t) != nil || !endsAtSchemaLeaf(n)) {
		return nil, t, nil
	}
	if !describesGraphQL(ctx) {
		// It runs: a mutation's data is selected where it is called (see
		// held_mutation.go).
		return nil, t, checkHeldMutation(ctx, n, t)
	}
	if err := assertedHeldOnWeb(ctx, n, t); err != nil {
		return nil, nil, err
	}
	plan, err := buildImplicitQueryPlan(ctx, env, n)
	if err != nil {
		return nil, nil, err
	}
	plan.advice = adviceFor(ctx, n)
	qt := plan.typ()
	if holder, ok := n.(interface{ SetInferredType(hm.Type) }); ok {
		holder.SetInferredType(qt)
	}
	return plan, qt, nil
}

// assertImplicitQuery asserts the data of the implicit query block n's operand
// is, with n's `!`, returning its type: the `!` would otherwise assert the
// Query, which is never null, and say nothing of the data.
func assertImplicitQuery(n *NonNullAssert, plan *queryPlan) (hm.Type, error) {
	if !plan.mutation {
		return nil, assertedInQuery(n)
	}
	plan.assert()
	t := plan.typ()
	for operand := n.Expr; operand != nil; {
		if holder, ok := operand.(interface{ SetInferredType(hm.Type) }); ok {
			holder.SetInferredType(t)
		}
		g, ok := operand.(*Grouped)
		if !ok {
			break
		}
		operand = g.Expr
	}
	return t, nil
}

// assertedInQuery is the error of a `!` in a query's expression on the web
// target.
func assertedInQuery(n *NonNullAssert) error {
	return queryError(n, "on the web target a GraphQL expression describes a query, and a `!` in it asserts nothing: assert the data where it is fetched, in .map")
}

// implicitPlanOf returns the plan of the implicit query block n is, or nil.
func implicitPlanOf(n Node) *queryPlan {
	switch x := n.(type) {
	case *Symbol:
		if x != nil {
			return x.implicit
		}
	case *Select:
		if x != nil {
			return x.implicit
		}
	case *FunCall:
		if x != nil {
			return x.implicit
		}
	case *NonNullAssert:
		// Its operand's, which it asserts (see assertImplicitQuery).
		if x != nil {
			return implicitPlanOf(unwrapGrouped(x.Expr))
		}
	case *ObjectSelection:
		if x != nil {
			return x.implicit
		}
	}
	return nil
}

// evalImplicitQuery evaluates n, an implicit query block, to its Query: as
// the query block with n for its body would.
func evalImplicitQuery(ctx context.Context, scope ValueScope, n Node, plan *queryPlan) (Value, error) {
	return (&queryBlockNode{plan: plan, body: n}).Eval(ctx, scope)
}

// canFail reports whether making the plan's Query or Mutation, in env, can
// raise: evaluating its arguments, or encoding them. Conservative as
// rescueOperandCanFail is, it is false only of arguments that are plain data.
func (p *queryPlan) canFail(env hm.Env) bool {
	for _, v := range p.vars {
		at := env
		if v.field != nil {
			// A named fragment's are read where it is declared.
			at = v.field.origin.argEnv(env)
		}
		if c, ok := v.node.(*Coerce); ok && !alwaysEncodes(c.Target) {
			return true
		}
		// What is of these types is passed as it is: nothing is decoded.
		if !alwaysEncodes(argumentType(v.node)) || rescueOperandCanFail(at, uncoerced(v.node)) {
			return true
		}
	}
	return false
}

// alwaysEncodes reports whether every value of t encodes as a variable: a
// text, an Int, a Boolean, an enum, or a list of those. (A Float may be NaN, and
// an object hold one.)
func alwaysEncodes(t hm.Type) bool {
	for {
		elem, ok := listElementTarget(t)
		if !ok {
			break
		}
		t = elem
	}
	switch t := unwrapNonNull(t).(type) {
	case hm.TypeVariable, hm.NullableTypeVariable:
		return true // null
	case *Type:
		return t == StringType || t == IDType || t == IntType || t == BooleanType || t.Kind == EnumKind
	}
	return false
}

// failsAtHost says why a rescue around the plan's expression catches nothing,
// and where to handle the failure instead, advised as its refusals are.
func (p *queryPlan) failsAtHost() string {
	what, done, perform := "query", "fetches", "fetch"
	if p.mutation {
		what, done, perform = "mutation", "performs", "send"
	}
	if p.advice.config != "" {
		return p.advice.asScript("GraphQL only describes a " + what)
	}
	msg := fmt.Sprintf("on the web target this only describes a %s — nothing is sent inside the rescue; it fails where a host %s it, and its command's .rescuing handles that", what, done)
	if p.advice.web {
		return msg + fmt.Sprintf(": `emit %s(...).map { data => ... }.rescuing { err => ... }`", perform)
	}
	return msg + webAside(perform)
}

// defaultedOperation marks err, the error of `left ?? right` of the types lt
// and rt, where one side is a Query or a Mutation and the other the data it
// would bring. The error of a left one says that a Query was wanted, of the
// fallback, which wantsQuery would take for a query's of the wrong data.
func defaultedOperation(ctx context.Context, lt, rt hm.Type, err error) error {
	if op := operationHeld(lt); op != nil && operationHeld(rt) == nil && isWebTarget(ctx) {
		return &queryAsDataError{error: err, mutation: isGraphQLMutation(op), build: buildTargetOf(ctx)}
	}
	return queryAsData(ctx, rt, err)
}

// queryAsDataError marks a type error as a GraphQL.Query used where its
// data was wanted on the web target (see PitfallQueryAsData), or, with
// mutation set, a GraphQL.Mutation (see PitfallMutationAsData).
type queryAsDataError struct {
	error
	mutation bool
	// build is the build it is found in, which knows what its hint advises
	// where it is reported (see advisedPitfall).
	build *buildTarget
}

func (e *queryAsDataError) Unwrap() error { return e.error }

// wantedError is a type error that knows the type that was wanted where it
// is.
type wantedError struct {
	want hm.Type
	error
}

func (e *wantedError) Unwrap() error { return e.error }

// wanting is err, the error of a value that doesn't fit want, knowing so.
func wanting(want hm.Type, err error) error {
	if err == nil || want == nil {
		return err
	}
	return &wantedError{want: want, error: err}
}

// wantsQuery reports whether err is the error of a value used where a
// GraphQL.Query or a GraphQL.Mutation was wanted: a query used as a query,
// of the wrong data, or as a mutation, which it isn't.
func wantsQuery(err error) bool {
	var wanted *wantedError
	if errors.As(err, &wanted) {
		return isGraphQLOperation(wanted.want)
	}
	var mismatch hm.UnificationError
	if errors.As(err, &mismatch) {
		return isGraphQLOperation(mismatch.Want)
	}
	return false
}

// interpolatedQuery refuses n, of type t, interpolated on the web target
// when it is a GraphQL expression written there: a Query is a value as any
// other, whose text is its document, but `Hi ${user(id: x).name}` is meant
// to say the name it would fetch. One held already is known for a Query, and
// interpolates as it does anywhere.
func interpolatedQuery(ctx context.Context, n Node, t hm.Type) error {
	plan := implicitPlanOf(unwrapGrouped(n))
	if plan == nil {
		return nil
	}
	err := fmt.Errorf("cannot interpolate %s: it is a query, not the text it would fetch", t)
	if plan.mutation {
		err = fmt.Errorf("cannot interpolate %s: it is a mutation, not the text it would answer with", t)
	}
	return NewInferError(queryAsData(ctx, t, err), n)
}

// queryNullTest refuses a query compared with null on the web target: the
// test of the data it would fetch (`user(name: n).{{name}} != null`), which
// as written is of the query, and so always the same. A mutation likewise. One
// that may be null, of a nullable type, is tested as any other value is.
func queryNullTest(ctx context.Context, left Node, lt hm.Type, right Node, rt hm.Type) error {
	if !isWebTarget(ctx) {
		return nil
	}
	for _, side := range []struct {
		t     hm.Type
		other Node
	}{{lt, right}, {rt, left}} {
		_, null := unwrapGrouped(side.other).(*Null)
		if _, nonNull := hm.ResolveWeak(side.t).(hm.NonNullType); null && nonNull && isGraphQLOperation(side.t) {
			if isGraphQLMutation(side.t) {
				return &queryAsDataError{error: fmt.Errorf("cannot compare %s with null: it is a mutation, which never is, not the data it would answer with", side.t), mutation: true, build: buildTargetOf(ctx)}
			}
			return &queryAsDataError{error: fmt.Errorf("cannot compare %s with null: it is a query, which never is, not the data it would fetch", side.t), build: buildTargetOf(ctx)}
		}
	}
	return nil
}

// queryAsData marks err, the error of using a value of type t, when t is a
// Query or a Mutation on the web target: its data was wanted. Not where a
// Query or a Mutation was wanted, of other data or of the other kind.
func queryAsData(ctx context.Context, t hm.Type, err error) error {
	op := operationHeld(t)
	if err == nil || op == nil || !isWebTarget(ctx) || wantsQuery(err) {
		return err
	}
	mutation := isGraphQLMutation(op)
	var located *InferError
	if errors.As(err, &located) {
		if located.Pitfall == nil {
			located.Pitfall = asDataPitfall(mutation, buildTargetOf(ctx).adviceAt(located.Location))
		}
		return err
	}
	return &queryAsDataError{error: err, mutation: mutation, build: buildTargetOf(ctx)}
}

// operationHeld returns t when it is a Query or a Mutation, or the one a
// list or map of t holds (`[serverName]`, a list of queries where a list
// of their data goes), or else nil.
func operationHeld(t hm.Type) hm.Type {
	for t != nil {
		if isGraphQLOperation(t) {
			return t
		}
		elem, ok := collectionElem(unwrapNonNull(hm.ResolveWeak(t)))
		if !ok {
			break
		}
		t = elem
	}
	return nil
}

// asDataPitfall is PitfallQueryAsData, or with mutation set
// PitfallMutationAsData, hinting as a advises (see webAdvice): its hint
// names Web's fetch and send in a file that imports Web.
func asDataPitfall(mutation bool, a webAdvice) *Pitfall {
	p := PitfallQueryAsData
	if mutation {
		p = PitfallMutationAsData
	}
	if a.web {
		return p
	}
	advised := *p
	switch {
	case a.config != "" && mutation:
		advised.Hint = a.asScript("this is a mutation, not its data")
	case a.config != "":
		advised.Hint = a.asScript("this is a query, not its data")
	case mutation:
		advised.Hint = "on the web target this is a mutation, not its data: nothing is sent until a host performs it, once, so return the mutation or pass it on, and use its data where it is sent" + webAside("send")
	default:
		advised.Hint = "on the web target this is a query, not its data: nothing is sent until a host fetches it, so return the query or pass it on, and compute with its data where it is fetched" + webAside("fetch")
	}
	return &advised
}

// advisedPitfall is p, the pitfall err on node is, hinting as is advised
// where it is, when p is PitfallQueryAsData or PitfallMutationAsData, or
// as err says, when p is PitfallHeldMutation.
func advisedPitfall(p *Pitfall, err error, node SourceLocatable) *Pitfall {
	if p == PitfallHeldMutation {
		return heldMutationPitfall(err)
	}
	if p != PitfallQueryAsData && p != PitfallMutationAsData {
		return p
	}
	var a webAdvice
	var marked *queryAsDataError
	if errors.As(err, &marked) {
		if node != nil && !isNilNode(node) {
			a = marked.build.adviceAt(node.GetSourceLocation())
		}
	} else if n, ok := node.(Node); ok && !isNilNode(node) {
		if plan := implicitPlanIn(n); plan != nil {
			a = plan.advice
		}
	}
	return asDataPitfall(p == PitfallMutationAsData, a)
}

// isQueryAsData detects PitfallQueryAsData: an error marked by queryAsData
// (a member of the data selected on its Query), or an error on an implicit
// query block, which checked as a query and so can only be one about its
// type: something else was wanted there. The data, unless the error says a
// Query was wanted (wantsQuery), of other data.
func isQueryAsData(err error, node SourceLocatable) bool {
	return operationAsData(err, node, false)
}

// isMutationAsData detects PitfallMutationAsData, as isQueryAsData does
// for a query: an implicit mutation block, or a Mutation, used as its data.
func isMutationAsData(err error, node SourceLocatable) bool {
	return operationAsData(err, node, true)
}

func operationAsData(err error, node SourceLocatable, mutation bool) bool {
	var marked *queryAsDataError
	if errors.As(err, &marked) {
		return marked.mutation == mutation
	}
	n, ok := node.(Node)
	if !ok || isNilNode(node) || wantsQuery(err) {
		return false
	}
	plan := implicitPlanIn(n)
	return plan != nil && plan.mutation == mutation
}

// implicitPlanIn returns the plan of the implicit query block n is, or of
// the first one an element of n holds, when n is a list literal of them
// (`[serverName]` where a list of its data goes).
func implicitPlanIn(n Node) *queryPlan {
	body := queryBody(n)
	if plan := implicitPlanOf(body); plan != nil {
		return plan
	}
	if l, ok := body.(*List); ok {
		for _, e := range l.Elements {
			if plan := implicitPlanIn(e); plan != nil {
				return plan
			}
		}
	}
	return nil
}
