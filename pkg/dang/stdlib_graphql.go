package dang

import (
	"context"
	"fmt"

	"github.com/vito/dang/v2/pkg/hm"
)

// GraphQLModule is the builtin import GraphQL: GraphQL operations as data.
// Its type Query[t] is what a query block (see query_block.go) describes,
// and Mutation[t] what a mutation block does; its query and mutation make
// one in a program, and its run sends a Query and its send a Mutation from
// the interpreter.
var GraphQLModule = NewType("GraphQL", ObjectKind)

// GraphQLQueryType is GraphQL.Query[+t]: a GraphQL query of one import, as
// data, whose response decodes to a t. A block whose value is declared one
// is a query block, which describes the query rather than running it.
var GraphQLQueryType = newGraphQLOperationType("Query", queryTypeParam,
	"a GraphQL query of one import, as data: its document and variables, and how its response decodes to a t. "+
		"A block whose value is declared a Query is a query block: it describes the query, selected from the import's root fields, rather than running it",
	"the GraphQL import queried, by name",
	"the query's GraphQL document: its root fields aliased f0, f1, ..., its arguments variables $v0, $v1, ...")

// GraphQLMutationType is GraphQL.Mutation[+t]: a GraphQL mutation of one
// import, as data, whose response decodes to a t. A block whose value is
// declared one is a mutation block, which describes the mutation rather
// than running it. It has a Query's members and is no Query: what takes a
// query may send it again (refetch it, cache it), and a mutation is sent
// once by whoever performs it, so nothing takes one for the other.
var GraphQLMutationType = newGraphQLOperationType("Mutation", mutationTypeParam,
	"a GraphQL mutation of one import, as data: its document and variables, and how its response decodes to a t. "+
		"A block whose value is declared a Mutation is a mutation block: it describes the mutation, selected from the import's Mutation, rather than running it. "+
		"It is not a Query: a query may be sent again, and a mutation is sent once by whoever performs it (GraphQL.send, or a host)",
	"the GraphQL import mutated, by name",
	"the mutation's GraphQL document: its root fields aliased f0, f1, ..., which the server runs in that order, its arguments variables $v0, $v1, ...")

// queryTypeParam and mutationTypeParam are the parameters of Query and of
// Mutation: the data its response decodes to.
var (
	queryTypeParam    = hm.Rigid(hm.Freshen(hm.TypeVariable('t')))
	mutationTypeParam = hm.Rigid(hm.Freshen(hm.TypeVariable('t')))
)

// newGraphQLOperationType makes Query or Mutation: they have the same
// members, what a host needs to send one and read its response, and no
// type in common, so nothing written over one takes the other.
func newGraphQLOperationType(name string, param hm.TypeVariable, doc, apiDoc, documentDoc string) *Type {
	q := NewType(name, ObjectKind)
	q.Qualifier = "GraphQL"
	q.typeParams = []hm.TypeVariable{param}
	q.variances = []hm.Variance{hm.Covariant}
	q.SetTypeDocString(doc)
	str := NonNull(StringType)
	member := func(name string, t hm.Type, doc string) {
		q.Add(name, hm.NewScheme(nil, t))
		q.SetVisibility(name, PublicVisibility)
		q.SetDocString(name, doc)
	}
	member("api", str, apiDoc)
	member("document", str, documentDoc)
	member("variables", str, "the variables' values, as a JSON object")
	member("request", str, "the request a host sends, as a JSON object: {api, query, variables, operationName}")
	decode := hm.NewFnType(NewRecordType("", Keyed[*hm.Scheme]{Key: "response", Value: hm.NewScheme(nil, str)}), param)
	member("decode", decode, "the data of response, a GraphQL response as JSON text; a GraphQL error in it raises, a GraphQLError")
	q.methods = map[string]bool{"decode": true}
	return q
}

// queryOf is the type Query[t].
func queryOf(t hm.Type) hm.Type {
	return NonNull(GraphQLQueryType.Instantiate([]hm.Type{t}))
}

// mutationOf is the type Mutation[t].
func mutationOf(t hm.Type) hm.Type {
	return NonNull(GraphQLMutationType.Instantiate([]hm.Type{t}))
}

// isGraphQLQuery reports whether t is a GraphQL.Query, through non-null.
func isGraphQLQuery(t hm.Type) bool {
	tt, ok := unwrapNonNull(t).(*Type)
	return ok && tt.Origin() == GraphQLQueryType
}

// isGraphQLMutation reports whether t is a GraphQL.Mutation, through
// non-null.
func isGraphQLMutation(t hm.Type) bool {
	tt, ok := unwrapNonNull(t).(*Type)
	return ok && tt.Origin() == GraphQLMutationType
}

// isGraphQLOperation reports whether t is a GraphQL.Query or a
// GraphQL.Mutation: GraphQL as data, which describes a request and isn't
// what the request would answer.
func isGraphQLOperation(t hm.Type) bool {
	return isGraphQLQuery(t) || isGraphQLMutation(t)
}

// operationsDisjoint says why values of types a and b have no common type,
// when one is or holds only queries and the other only mutations (see
// mustUseWithin), or returns "". No type is above both, so where they'd
// meet, as the arms of an `if` or the elements of a list, they don't join
// into a union either: what takes the union could only tell them apart
// again.
//
// When that is up to the fields of a fragment's record that aren't known
// yet, it returns the record, to ask again then (see whenFieldsKnown).
func operationsDisjoint(a, b hm.Type) (why string, undecided *Type) {
	kinds := func(t hm.Type) (query, mutation bool, unready *Type) {
		mustUseWithin(t, func(kind string) bool {
			query = query || kind == "query"
			mutation = mutation || kind == "mutation"
			return true
		}, func(rec *Type) { unready = rec })
		return query, mutation, unready
	}
	aq, am, au := kinds(a)
	bq, bm, bu := kinds(b)
	switch {
	case !aq && !am && au == nil, !bq && !bm && bu == nil, aq && (am || bq), bm && (am || bq):
		// One holds neither, or both, or the other holds the same: whatever
		// else they hold, they aren't disjoint.
		return "", nil
	case au != nil:
		return "", au
	case bu != nil:
		return "", bu
	}
	return "a query is run and a mutation sent, and no value is both", nil
}

// disjointArms refuses the arms of a control-flow expression, of types a
// and b, joining a query and a mutation into a union (see
// operationsDisjoint), at the arm of b.
func disjointArms(a, b hm.Type, at Node) error {
	why, undecided := operationsDisjoint(a, b)
	undecided.whenFieldsKnown(func() error { return disjointArms(a, b, at) })
	if why == "" {
		return nil
	}
	if _, _, err := hm.MergeTypes(a, b); err == nil {
		return nil
	}
	return NewInferError(fmt.Errorf("no common type between %s and %s: %s", a, b, why), at)
}

// A Query or a Mutation is opaque: what it holds is a request, which says
// nothing of the data it would answer with. So nothing reads one as data:
// shows it as text (toString, print, interpolation), encodes it, or compares
// it with ==. Its members (request, document, ...) are
// the way to its text.

// dataReaders are the builtins that read a value of any type as data, by
// their schemes: the verb of their error for an operation.
var dataReaders = map[*hm.Scheme]string{}

// noteDataReader notes scheme, the builtin name of host (nil for a
// function), if it reads any value as data.
func noteDataReader(scheme *hm.Scheme, host *Type, name string) {
	verb := ""
	switch host {
	case nil:
		switch name {
		case "toString":
			verb = verbToString
		case "print":
			verb = verbPrint
		case "toJSON":
			verb = "encode %s as JSON"
		}
	case JSONModule, YAMLModule, TOMLModule:
		if name == "encode" {
			verb = "encode %s as " + host.Named
		}
	}
	if verb != "" {
		dataReaders[scheme] = verb
	}
}

// The verbs of the readers that make text of a value: toString, print and
// interpolation. Text shows an object's public fields only.
const (
	verbToString    = "convert %s to text"
	verbPrint       = "print %s"
	verbInterpolate = "interpolate %s"
)

// operationIn returns the GraphQL operation t is, or holds in a list, a
// map, a union or the fields of a record or a declared type, or nil. vis
// is the fields read: PublicVisibility for text, which never shows a `let`
// field, PrivateVisibility for == and encoders, which read them too.
//
// Without one, it returns a fragment's record t is or holds whose fields
// aren't known yet, if any, to ask again then (see whenFieldsKnown).
func operationIn(t hm.Type, vis Visibility) (op hm.Type, undecided *Type) {
	op = operationWithin(t, vis, map[*Type]bool{}, func(rec *Type) { undecided = rec })
	if op != nil {
		return op, nil
	}
	return nil, undecided
}

// operationWithin is operationIn, through the fields of the types it
// declares too (`type Holder { q: GraphQL.Query[...]! }`), each type once.
// A schema's types hold no operation, and aren't walked. unready is called
// with each fragment's record whose fields aren't known.
func operationWithin(t hm.Type, vis Visibility, seen map[*Type]bool, unready func(*Type)) hm.Type {
	switch v := t.(type) {
	case hm.NonNullType:
		if isGraphQLOperation(v) {
			return v
		}
		return operationWithin(v.Type, vis, seen, unready)
	case ListType:
		return operationWithin(v.Type, vis, seen, unready)
	case MapType:
		return operationWithin(v.Type, vis, seen, unready)
	case *hm.UnionType:
		for _, option := range v.Options {
			if op := operationWithin(option, vis, seen, unready); op != nil {
				return op
			}
		}
	case *Type:
		if isGraphQLOperation(v) {
			return v
		}
		if seen[v] || v.SourceSchema != nil || v.Kind != ObjectKind && v.Kind != InterfaceKind {
			return nil
		}
		seen[v] = true
		if v.awaitsFields() {
			unready(v)
			return nil
		}
		for _, scheme := range v.Bindings(vis) {
			if ft, mono := scheme.Type(); mono {
				if op := operationWithin(ft, vis, seen, unready); op != nil {
					return op
				}
			}
		}
	}
	return nil
}

// opaqueRead refuses reading t, the type of n, as data, verb saying how
// (verb's %s is t), when it is or holds a GraphQL operation (see above).
// Text reads only public fields; anything else reads `let` fields too.
func opaqueRead(ctx context.Context, verb string, t hm.Type, n Node) error {
	vis := PrivateVisibility
	switch verb {
	case verbToString, verbPrint, verbInterpolate:
		vis = PublicVisibility
	}
	op, undecided := operationIn(t, vis)
	undecided.whenFieldsKnown(func() error { return opaqueRead(ctx, verb, t, n) })
	if op == nil {
		return nil
	}
	return NewInferError(fmt.Errorf("cannot "+verb+": %s", t, opaqueWhy(op)), n)
}

// opaqueComparison refuses comparing an operation with ==, or !=: they
// would compare the requests, not the data. A null test is not this.
func opaqueComparison(ctx context.Context, left Node, lt hm.Type, right Node, rt hm.Type) error {
	if isNullLiteral(left) || isNullLiteral(right) {
		return nil
	}
	var undecided *Type
	for _, side := range []struct {
		n Node
		t hm.Type
	}{{left, lt}, {right, rt}} {
		op, unready := operationIn(side.t, PrivateVisibility)
		if op != nil {
			return NewInferError(fmt.Errorf("cannot compare %s with %s: %s", lt, rt, opaqueWhy(op)), side.n)
		}
		if unready != nil {
			undecided = unready
		}
	}
	undecided.whenFieldsKnown(func() error { return opaqueComparison(ctx, left, lt, right, rt) })
	return nil
}

// isNullLiteral reports whether n is `null`, maybe grouped or coerced.
func isNullLiteral(n Node) bool {
	switch v := n.(type) {
	case *Null:
		return true
	case *Grouped:
		return isNullLiteral(v.Expr)
	case *Coerce:
		return isNullLiteral(v.Expr)
	}
	return false
}

// opaqueWhy says why op, an operation, can't be read as data.
func opaqueWhy(op hm.Type) string {
	if isGraphQLMutation(op) {
		return "a mutation is opaque, a request rather than the data it would answer with"
	}
	return "a query is opaque, a request rather than the data it would fetch"
}

// querySendMember is the member of a Query or Mutation object built by the
// interpreter that sends it, with the import's client: no identifier names
// it.
const querySendMember = "$send"

func registerGraphQL() {
	GraphQLModule.SetTypeDocString("GraphQL operations as data: Query, built by query blocks and sent by run, and Mutation, built by mutation blocks and sent by send")
	GraphQLModule.AddObject("Query", GraphQLQueryType)
	GraphQLModule.AddObject("Mutation", GraphQLMutationType)

	r := TypeVar('r')
	block := func(what string) func(ctx context.Context, args Args) (Value, error) {
		return func(ctx context.Context, args Args) (Value, error) {
			if args.Block == nil {
				return nil, fmt.Errorf("GraphQL.%s: no block", what)
			}
			return callFunc(ctx, *args.Block)
		}
	}
	StaticMethod(GraphQLModule, "query").
		Doc("the Query its block describes: a query block, holding a selection from a GraphQL import's root fields (`Test.{{ users.{{name}} }}`), " +
			"a record of such selections, or a chain to one (`user(id: x).{{name}}`). Arguments are evaluated when the block is, and sent as variables").
		Block(hm.NewFnType(NewRecordType(""), queryOf(r))).
		Returns(queryOf(r)).
		Impl(block("query"))

	StaticMethod(GraphQLModule, "mutation").
		Doc("the Mutation its block describes: a mutation block, holding a chain from a field of a GraphQL import's Mutation to a selection or a leaf (`Mutation.addUser(name: n).{{id}}`), " +
			"a selection of its fields (`Test.Mutation.{{ ... }}`), or a record of those, which the server runs in order, in one request. " +
			"Arguments are evaluated when the block is, and sent as variables. Nothing is sent until it is performed: by GraphQL.send, or by a host").
		Block(hm.NewFnType(NewRecordType(""), mutationOf(r))).
		Returns(mutationOf(r)).
		Impl(block("mutation"))

	StaticMethod(GraphQLModule, "run").
		Doc("sends q, a Query, to its import and returns its data, in one request; a GraphQL error raises, a GraphQLError. "+
			"A Mutation is sent with GraphQL.send").
		Params("q", queryOf(r)).
		Returns(r).
		Impl(sendOperation("run", "q"))

	StaticMethod(GraphQLModule, "send").
		Doc("sends m, a Mutation, to its import and returns its data, in one request; a GraphQL error raises, a GraphQLError. "+
			"Each call sends m once: a Mutation sent twice mutates twice. A Query is sent with GraphQL.run").
		Params("m", mutationOf(r)).
		Returns(r).
		Impl(sendOperation("send", "m"))
}

// sendOperation is GraphQL.<name>, which sends its argument param, a Query
// or a Mutation the interpreter built, and decodes the response.
func sendOperation(name, param string) func(ctx context.Context, args Args) (Value, error) {
	return func(ctx context.Context, args Args) (Value, error) {
		q, ok := args.Values[param].(*Object)
		if !ok {
			return nil, fmt.Errorf("GraphQL.%s: expected a Query or a Mutation, got %T", name, args.Values[param])
		}
		send, found, err := q.Lookup(ctx, querySendMember)
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, fmt.Errorf("GraphQL.%s: this %s can't be sent from here", name, q.Mod)
		}
		response, err := callFunc(ctx, send)
		if err != nil {
			return nil, err
		}
		decode, _, err := q.Lookup(ctx, "decode")
		if err != nil {
			return nil, err
		}
		return callFunc(ctx, decode, response)
	}
}
