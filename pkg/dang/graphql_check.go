package dang

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"weak"

	"github.com/vito/dang/v2/pkg/hm"
)

// What reads GraphQL. Inference marks the names and selections that do: a
// way into an import (one of its root fields, its Mutation) and a field or
// a `{{ }}` selection of a GraphQL object. A query block refuses them in
// its arguments (see query_block.go), and on the web target they are what
// make an expression a query (see implicit_query.go). Off it, they run as
// they always did: a script, a Dagger module or any other program reads
// GraphQL anywhere, and each read sends a request.

// gqlEntry is a way into a GraphQL import: one of its root Query fields, or
// its Mutation.
type gqlEntry struct {
	// query is the import's Query type.
	query    *Type
	mutation bool
}

// gqlEntrySchemes are the schemes of every import's root fields and
// Mutation, as TypeScopeFromSchema binds them: a name bound to one of them
// is a way into the import, whatever scope it's found in. A scheme's entry
// goes with the scheme.
var gqlEntrySchemes sync.Map // weak.Pointer[hm.Scheme] -> gqlEntryRef

// gqlEntryRef is an entry as gqlEntrySchemes keeps it: weakly, so that it
// doesn't keep its scheme alive through the Query type holding it.
type gqlEntryRef struct {
	query    weak.Pointer[Type]
	mutation bool
}

func markGQLEntry(s *hm.Scheme, query *Type, mutation bool) {
	key := weak.Make(s)
	gqlEntrySchemes.Store(key, gqlEntryRef{query: weak.Make(query), mutation: mutation})
	runtime.AddCleanup(s, func(key weak.Pointer[hm.Scheme]) {
		gqlEntrySchemes.Delete(key)
	}, key)
}

func gqlEntryOf(s *hm.Scheme) *gqlEntry {
	if s == nil {
		return nil
	}
	if e, ok := gqlEntrySchemes.Load(weak.Make(s)); ok {
		ref := e.(gqlEntryRef)
		if q := ref.query.Value(); q != nil {
			return &gqlEntry{query: q, mutation: ref.mutation}
		}
	}
	return nil
}

type queryBlockKey struct{}

// withinQueryBlock marks ctx for inferring what a query describes: a query
// block's body, or the arguments of an implicit one (see
// implicit_query.go). The GraphQL in it is the query's, not a query of its
// own.
func withinQueryBlock(ctx context.Context) context.Context {
	return context.WithValue(ctx, queryBlockKey{}, true)
}

func inQueryBlock(ctx context.Context) bool {
	in, _ := ctx.Value(queryBlockKey{}).(bool)
	return in
}

// errGraphQLOnWeb is GraphQL.run or GraphQL.send, named name, on the web
// target, where a host sends the queries and mutations; nil for another
// member of GraphQL.
func errGraphQLOnWeb(name string) error {
	switch name {
	case "run":
		return errors.New("GraphQL.run is unavailable on the web target: it sends a query from where the program runs and waits for the response, and here a host sends the queries. Emit it with Live's fetch (a mutation with Live's send) and compute with the data in .map: `emit fetch(q).map { data => ... }`")
	case "send":
		return errors.New("GraphQL.send is unavailable on the web target: it sends a mutation from where the program runs and waits for the response, and here a host sends the mutations. Emit it with Live's send and compute with the data in .map: `emit send(m).map { data => ... }`")
	}
	return nil
}

// checkGraphQLRun refuses GraphQL.run and GraphQL.send, the member name
// selected at n off recv, the builtin import, on the web target: by a
// selection (`GraphQL.run`) or a field of a `{{ }}` one (`GraphQL.{{run}}`).
func checkGraphQLRun(ctx context.Context, recv hm.Type, name string, n SourceLocatable) error {
	if t, ok := unwrapNonNull(recv).(*Type); ok && t == GraphQLModule && isWebTarget(ctx) {
		if err := errGraphQLOnWeb(name); err != nil {
			return NewInferError(err, n)
		}
	}
	return nil
}

// graphQLRootOf returns the import's Query type when n reaches one of its
// root fields: a name bound to one, `Test.field`, or a call of either.
func graphQLRootOf(n Node) *Type {
	switch x := unwrapGrouped(n).(type) {
	case *FunCall:
		return graphQLRootOf(x.Fun)
	case *Symbol:
		if x.gqlEntry != nil && !x.gqlEntry.mutation {
			return x.gqlEntry.query
		}
	case *Select:
		if x.gqlEntry != nil && !x.gqlEntry.mutation {
			return x.gqlEntry.query
		}
	}
	return nil
}

// graphQLRefIn returns the first GraphQL n runs, if any: a way into an
// import, or a selection from a GraphQL object.
func graphQLRefIn(n Node) SourceLocatable {
	var found SourceLocatable
	n.Walk(func(n Node) bool {
		if found != nil {
			return false
		}
		switch x := n.(type) {
		case *Symbol:
			if x.gqlEntry != nil {
				found = x
			}
		case *Select:
			if x.gqlEntry != nil || x.gqlChain {
				found = x
			}
		case *ObjectSelection:
			if x.Receiver != nil && selectsGraphQL(x.Receiver.GetInferredType()) {
				found = x
			}
		}
		return found == nil
	})
	return found
}

// noteGraphQL notes what GraphQL the selection reads, its receiver of type
// recv: a way into an import off the import, or a field of a GraphQL
// object. A selection's field, read off a stand-in for its receiver, is
// its selection's.
func (d *Select) noteGraphQL(ctx context.Context, recv hm.Type) error {
	d.gqlEntry, d.gqlChain = nil, false
	if _, standIn := d.Receiver.(*typedNode); standIn {
		return nil
	}
	if err := checkGraphQLRun(ctx, recv, d.Field.Name, d); err != nil {
		return err
	}
	if q := importQueryRoot(recv); q != nil {
		switch {
		case d.Field.Name == "Mutation" && q.SourceSchema.Mutation() != nil:
			d.gqlEntry = &gqlEntry{query: q, mutation: true}
		case gqlFieldOf(q.SourceSchema, q.SourceSchema.QueryType.Name, d.Field.Name) != nil:
			d.gqlEntry = &gqlEntry{query: q}
		}
		return nil
	}
	if gqlChainType(recv) != nil {
		d.gqlChain = true
	}
	return nil
}

// selectsGraphQL reports whether a selection from a value of type t runs
// GraphQL: t is a GraphQL object, or an import, selected from its root
// fields.
func selectsGraphQL(t hm.Type) bool {
	return t != nil && (gqlChainType(t) != nil || importQueryRoot(t) != nil)
}
