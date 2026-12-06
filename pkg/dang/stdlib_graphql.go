package dang

import (
	"context"
	"fmt"

	"github.com/vito/dang/v2/pkg/hm"
)

// GraphQLModule is the builtin import GraphQL: queries as data. Its type
// Query[t] is what a query block (see query_block.go) describes, written or
// implicit (see implicit_query.go), its query makes one in a program, and
// its run sends one from the interpreter, off the web target.
var GraphQLModule = NewType("GraphQL", ObjectKind)

// GraphQLQueryType is GraphQL.Query[+t]: a GraphQL query of one import, as
// data, whose response decodes to a t. A block whose value is declared one
// is a query block, which describes the query rather than running it.
var GraphQLQueryType = newGraphQLQueryType()

// queryTypeParam is Query's parameter, the data its response decodes to.
var queryTypeParam = hm.Rigid(hm.Freshen(hm.TypeVariable('t')))

func newGraphQLQueryType() *Type {
	q := NewType("Query", ObjectKind)
	q.Qualifier = "GraphQL"
	q.typeParams = []hm.TypeVariable{queryTypeParam}
	q.variances = []hm.Variance{hm.Covariant}
	q.SetTypeDocString("a GraphQL query of one import, as data: its document and variables, and how its response decodes to a t. " +
		"A block whose value is declared a Query is a query block: it describes the query, selected from the import's root fields, rather than running it. " +
		"On the web target (target = \"web\" in dang.toml) a GraphQL expression is one too, with no block written")
	str := NonNull(StringType)
	member := func(name string, t hm.Type, doc string) {
		q.Add(name, hm.NewScheme(nil, t))
		q.SetVisibility(name, PublicVisibility)
		q.SetDocString(name, doc)
	}
	member("api", str, "the GraphQL import queried, by name")
	member("document", str, "the query's GraphQL document: its root fields aliased f0, f1, ..., its arguments variables $v0, $v1, ...")
	member("variables", str, "the variables' values, as a JSON object")
	member("request", str, "the request a host sends, as a JSON object: {api, query, variables, operationName}")
	decode := hm.NewFnType(NewRecordType("", Keyed[*hm.Scheme]{Key: "response", Value: hm.NewScheme(nil, str)}), queryTypeParam)
	member("decode", decode, "the data of response, a GraphQL response as JSON text; a GraphQL error in it raises, a GraphQLError")
	q.methods = map[string]bool{"decode": true}
	return q
}

// queryOf is the type Query[t].
func queryOf(t hm.Type) hm.Type {
	return NonNull(GraphQLQueryType.Instantiate([]hm.Type{t}))
}

// isGraphQLQuery reports whether t is a GraphQL.Query, through non-null.
func isGraphQLQuery(t hm.Type) bool {
	tt, ok := unwrapNonNull(t).(*Type)
	return ok && tt.Origin() == GraphQLQueryType
}

// querySendMember is the member of a Query object built by the interpreter
// that sends it, with the import's client: no identifier names it.
const querySendMember = "$send"

func registerGraphQL() {
	GraphQLModule.SetTypeDocString("GraphQL queries as data: Query, built by query blocks, and run, which sends one")
	GraphQLModule.AddObject("Query", GraphQLQueryType)

	r := TypeVar('r')
	StaticMethod(GraphQLModule, "query").
		Doc("the Query its block describes: a query block, holding a selection from a GraphQL import's root fields (`Test.{{ users.{{name}} }}`), " +
			"a record of such selections, or a chain to one (`user(id: x).{{name}}`). Arguments are evaluated when the block is, and sent as variables").
		Block(hm.NewFnType(NewRecordType(""), queryOf(r))).
		Returns(queryOf(r)).
		Impl(func(ctx context.Context, args Args) (Value, error) {
			if args.Block == nil {
				return nil, fmt.Errorf("GraphQL.query: no block")
			}
			return callFunc(ctx, *args.Block)
		})

	StaticMethod(GraphQLModule, "run").
		Doc("sends q to its import and returns its data, in one request; a GraphQL error raises, a GraphQLError. " +
			"Unavailable on the web target, where nothing waits for a response: a web app's queries are commands its host performs (see Live's fetch)").
		Params("q", queryOf(r)).
		Returns(r).
		Impl(func(ctx context.Context, args Args) (Value, error) {
			q, ok := args.Values["q"].(*Object)
			if !ok {
				return nil, fmt.Errorf("GraphQL.run: expected a Query, got %T", args.Values["q"])
			}
			send, found, err := q.Lookup(ctx, querySendMember)
			if err != nil {
				return nil, err
			}
			if !found {
				return nil, fmt.Errorf("GraphQL.run: this Query can't be sent from here")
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
