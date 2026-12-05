package dang

import (
	"context"
	"runtime"
	"sync"
	"weak"

	"github.com/vito/dang/v2/pkg/hm"
)

// Where GraphQL runs. Interpreted, a program queries anywhere: a leaf field
// or a `{{ }}` selection of a GraphQL object sends a request and waits for
// the response. Code compiled to JS can't wait, so it queries only in query
// blocks (see query_block.go), which describe a query for a host to send.
// Inference notes each read outside one on the body it is written in (a
// jsWait); what may reach one from a module defining `live`, which is
// compiled to JS or run by a host, is an error wherever the module is
// checked (see live_check.go), and the JS backend refuses the ones it
// compiles besides (jsgen_graphql.go).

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

// withinQueryBlock marks ctx for inferring a query block's body.
func withinQueryBlock(ctx context.Context) context.Context {
	return context.WithValue(ctx, queryBlockKey{}, true)
}

func inQueryBlock(ctx context.Context) bool {
	in, _ := ctx.Value(queryBlockKey{}).(bool)
	return in
}

// noteGraphQLRead notes GraphQL at n, a way into an import or a selection
// from a GraphQL object: outside a query block, it sends a request and
// waits, which code compiled to JS can't.
func noteGraphQLRead(ctx context.Context, n Node) {
	if !inQueryBlock(ctx) {
		noteJSWait(ctx, jsWait{node: n, kind: waitGraphQL})
	}
}

// noteBuiltinStatic notes what d, selecting a member off the builtin import
// mod, does that code compiled to JS can't: GraphQL.run, which sends a
// query and waits, and the statics the JS backend lacks.
func noteBuiltinStatic(ctx context.Context, mod *Type, d *Select) {
	switch {
	case mod == GraphQLModule && d.Field.Name == "run":
		noteJSWait(ctx, jsWait{node: d, kind: waitRun})
	case jsUnsupportedStatic(mod) != "":
		noteJSWait(ctx, jsWait{node: d, kind: waitUnsupported, what: jsUnsupportedStatic(mod)})
	}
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

// noteGraphQL notes what GraphQL the selection runs, its receiver of type
// recv: a way into an import off the import, or a field of a GraphQL
// object. A selection's field, read off a stand-in for its receiver, is
// its selection's.
func (d *Select) noteGraphQL(ctx context.Context, recv hm.Type) {
	d.gqlEntry, d.gqlChain = nil, false
	if _, standIn := d.Receiver.(*typedNode); standIn {
		return
	}
	if mod, ok := unwrapNonNull(recv).(*Type); ok {
		noteBuiltinStatic(ctx, mod, d)
	}
	if q := importQueryRoot(recv); q != nil {
		switch {
		case d.Field.Name == "Mutation" && q.SourceSchema.Mutation() != nil:
			d.gqlEntry = &gqlEntry{query: q, mutation: true}
		case gqlFieldOf(q.SourceSchema, q.SourceSchema.QueryType.Name, d.Field.Name) != nil:
			d.gqlEntry = &gqlEntry{query: q}
		default:
			return
		}
		noteGraphQLRead(ctx, d)
		return
	}
	if gqlChainType(recv) != nil {
		d.gqlChain = true
		noteGraphQLRead(ctx, d)
	}
}

// selectsGraphQL reports whether a selection from a value of type t runs
// GraphQL: t is a GraphQL object, or an import, selected from its root
// fields.
func selectsGraphQL(t hm.Type) bool {
	return t != nil && (gqlChainType(t) != nil || importQueryRoot(t) != nil)
}
