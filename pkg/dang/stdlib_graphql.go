package dang

import (
	"context"
	"fmt"

	"github.com/vito/dang/v2/pkg/hm"
)

// GraphQLModule is the builtin import GraphQL: GraphQL operations as data.
// Its type Query[t] is what a query block (see query_block.go) describes,
// written or implicit (see implicit_query.go), and Mutation[t] what a
// mutation block does; its query and mutation make one in a program, and
// its run sends one from the interpreter, off the web target.
var GraphQLModule = NewType("GraphQL", ObjectKind)

// GraphQLQueryType is GraphQL.Query[+t]: a GraphQL query of one import, as
// data, whose response decodes to a t. A block whose value is declared one
// is a query block, which describes the query rather than running it.
var GraphQLQueryType = newGraphQLOperationType("Query", ObjectKind, queryTypeParam,
	"a GraphQL query of one import, as data: its document and variables, and how its response decodes to a t. "+
		"A block whose value is declared a Query is a query block: it describes the query, selected from the import's root fields, rather than running it. "+
		"On the web target (target = \"web\" in dang.toml) a GraphQL expression is one too, with no block written",
	"the GraphQL import queried, by name",
	"the query's GraphQL document: its root fields aliased f0, f1, ..., its arguments variables $v0, $v1, ...")

// GraphQLMutationType is GraphQL.Mutation[+t]: a GraphQL mutation of one
// import, as data, whose response decodes to a t. A block whose value is
// declared one is a mutation block, which describes the mutation rather
// than running it. It has a Query's members and is no Query: what takes a
// query may send it again (refetch it, cache it), and a mutation is sent
// once by whoever performs it, so nothing takes one for the other.
var GraphQLMutationType = newGraphQLOperationType("Mutation", ObjectKind, mutationTypeParam,
	"a GraphQL mutation of one import, as data: its document and variables, and how its response decodes to a t. "+
		"A block whose value is declared a Mutation is a mutation block: it describes the mutation, selected from the import's Mutation, rather than running it. "+
		"On the web target (target = \"web\" in dang.toml) a GraphQL expression that starts at an import's Mutation is one too, with no block written. "+
		"It is not a Query: a query may be sent again, and a mutation is sent once by whoever performs it (GraphQL.run, Live's send)",
	"the GraphQL import mutated, by name",
	"the mutation's GraphQL document: its root fields aliased f0, f1, ..., which the server runs in that order, its arguments variables $v0, $v1, ...")

// GraphQLOperationType is GraphQL.Operation[+t]: the interface of a Query
// and a Mutation, their members, for what sends either on purpose, as
// GraphQL.run does, once each call. Query and Mutation stay unrelated to
// each other: a function taking a Query takes no Mutation, and one written
// to take an Operation says it takes both.
var GraphQLOperationType = newGraphQLOperationType("Operation", InterfaceKind, operationTypeParam,
	"a GraphQL.Query or a GraphQL.Mutation: a GraphQL operation of one import, as data. "+
		"What takes an Operation takes either, as GraphQL.run does, so it must send what it is given once; "+
		"what sends a query again (a poll, a cache) takes a Query, which no Mutation is",
	"the GraphQL import the operation is sent to, by name",
	"the operation's GraphQL document: its root fields aliased f0, f1, ..., its arguments variables $v0, $v1, ...")

// queryTypeParam, mutationTypeParam and operationTypeParam are the
// parameters of Query, of Mutation and of Operation: the data its response
// decodes to.
var (
	queryTypeParam     = hm.Rigid(hm.Freshen(hm.TypeVariable('t')))
	mutationTypeParam  = hm.Rigid(hm.Freshen(hm.TypeVariable('t')))
	operationTypeParam = hm.Rigid(hm.Freshen(hm.TypeVariable('t')))
)

func init() {
	// A Query[t] is an Operation[t], and so is a Mutation[t].
	GraphQLQueryType.addGenericSuper(GraphQLOperationType, []hm.Type{queryTypeParam})
	GraphQLMutationType.addGenericSuper(GraphQLOperationType, []hm.Type{mutationTypeParam})
}

// operationOf is the type Operation[t].
func operationOf(t hm.Type) hm.Type {
	return NonNull(GraphQLOperationType.Instantiate([]hm.Type{t}))
}

// newGraphQLOperationType makes Query, Mutation, or the Operation both
// are: they have the same members, what a host needs to send one and read
// its response.
func newGraphQLOperationType(name string, kind Kind, param hm.TypeVariable, doc, apiDoc, documentDoc string) *Type {
	q := NewType(name, kind)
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

// takesGraphQLOperation reports whether t is a type that a Query or a
// Mutation is wanted as: one of the two, or the Operation both are.
func takesGraphQLOperation(t hm.Type) bool {
	tt, ok := unwrapNonNull(t).(*Type)
	return isGraphQLOperation(t) || ok && tt.Origin() == GraphQLOperationType
}

// A Query or a Mutation is opaque: what it holds is a request, which says
// nothing of the data it would answer with. So nothing reads one as data:
// shows it as text (toString, print, interpolation), encodes it, or compares
// it with ==, on every target. Its members (request, document, ...) are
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
			verb = "convert %s to text"
		case "print":
			verb = "print %s"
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

// operationIn returns the GraphQL operation t is, or holds in a list, a
// map, a union or the fields of a record or a declared type, or nil.
func operationIn(t hm.Type) hm.Type {
	return operationWithin(t, map[*Type]bool{})
}

// operationWithin is operationIn, through the fields of the types it
// declares too (`type Holder { q: GraphQL.Query[...]! }`), each type once.
// A schema's types hold no operation, and aren't walked.
func operationWithin(t hm.Type, seen map[*Type]bool) hm.Type {
	switch v := t.(type) {
	case hm.NonNullType:
		if takesGraphQLOperation(v) {
			return v
		}
		return operationWithin(v.Type, seen)
	case ListType:
		return operationWithin(v.Type, seen)
	case MapType:
		return operationWithin(v.Type, seen)
	case *hm.UnionType:
		for _, option := range v.Options {
			if op := operationWithin(option, seen); op != nil {
				return op
			}
		}
	case *Type:
		if takesGraphQLOperation(v) {
			return v
		}
		if seen[v] || v.SourceSchema != nil || v.Kind != ObjectKind && v.Kind != InterfaceKind {
			return nil
		}
		seen[v] = true
		for _, scheme := range v.Bindings(PrivateVisibility) {
			if ft, mono := scheme.Type(); mono {
				if op := operationWithin(ft, seen); op != nil {
					return op
				}
			}
		}
	}
	return nil
}

// opaqueRead refuses reading t, the type of n, as data, verb saying how
// (verb's %s is t), when it is or holds a GraphQL operation (see above).
func opaqueRead(ctx context.Context, verb string, t hm.Type, n Node) error {
	op := operationIn(t)
	if op == nil {
		return nil
	}
	err := NewInferError(fmt.Errorf("cannot "+verb+": %s", t, opaqueWhy(op)), n)
	return queryAsData(ctx, t, err)
}

// opaqueComparison refuses comparing an operation with ==, or !=: they
// would compare the requests, not the data. A null test is not this (see
// queryNullTest).
func opaqueComparison(ctx context.Context, left Node, lt hm.Type, right Node, rt hm.Type) error {
	if isNullLiteral(left) || isNullLiteral(right) {
		return nil
	}
	for _, side := range []struct {
		n Node
		t hm.Type
	}{{left, lt}, {right, rt}} {
		if op := operationIn(side.t); op != nil {
			err := NewInferError(fmt.Errorf("cannot compare %s with %s: %s", lt, rt, opaqueWhy(op)), side.n)
			return queryAsData(ctx, side.t, err)
		}
	}
	return nil
}

// opaqueWhy says why op, an operation, can't be read as data.
func opaqueWhy(op hm.Type) string {
	switch {
	case isGraphQLQuery(op):
		return "a query is opaque, a request rather than the data it would fetch"
	case isGraphQLMutation(op):
		return "a mutation is opaque, a request rather than the data it would answer with"
	}
	return "an operation is opaque, a request rather than the data it would answer with"
}

// querySendMember is the member of a Query or Mutation object built by the
// interpreter that sends it, with the import's client: no identifier names
// it.
const querySendMember = "$send"

func registerGraphQL() {
	GraphQLModule.SetTypeDocString("GraphQL operations as data: Query, built by query blocks, Mutation, built by mutation blocks, and run, which sends one")
	GraphQLModule.AddObject("Query", GraphQLQueryType)
	GraphQLModule.AddObject("Mutation", GraphQLMutationType)
	GraphQLModule.AddObject("Operation", GraphQLOperationType)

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
			"Arguments are evaluated when the block is, and sent as variables. Nothing is sent until it is performed: by GraphQL.run, or a host (Live's send)").
		Block(hm.NewFnType(NewRecordType(""), mutationOf(r))).
		Returns(mutationOf(r)).
		Impl(block("mutation"))

	StaticMethod(GraphQLModule, "run").
		Doc("sends q, a Query or a Mutation, to its import and returns its data, in one request; a GraphQL error raises, a GraphQLError. " +
			"Each call sends q once: a Mutation run twice mutates twice. " +
			"Unavailable on the web target, where nothing waits for a response: a web app's queries and mutations are commands its host performs (see Live's fetch and send)").
		Params("q", operationOf(r)).
		Returns(r).
		Impl(func(ctx context.Context, args Args) (Value, error) {
			q, ok := args.Values["q"].(*Object)
			if !ok {
				return nil, fmt.Errorf("GraphQL.run: expected a Query or a Mutation, got %T", args.Values["q"])
			}
			send, found, err := q.Lookup(ctx, querySendMember)
			if err != nil {
				return nil, err
			}
			if !found {
				return nil, fmt.Errorf("GraphQL.run: this %s can't be sent from here", q.Mod)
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
		})
}
