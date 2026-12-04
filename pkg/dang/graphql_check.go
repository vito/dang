package dang

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"weak"

	"github.com/vito/dang/v2/pkg/hm"
	"github.com/vito/dang/v2/pkg/introspection"
)

// Where GraphQL runs. Any program may query anywhere: a leaf field, a `{{ }}`
// selection of a GraphQL object, the null check of a nullable handle
// escaping its chain, or a `case` on an interface or union value runs a
// query, outside a query block (see query_block.go), whose queries its host
// performs. Running one blocks (blocks.go): code that may not block, such as
// a component's update and view (@nonblocking) or anything compiled to JS,
// queries only in query blocks. Building a chain runs nothing.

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

// errGraphQLOutsideQueryBlock is GraphQL compiled to JS outside a query
// block, where it can't even build a chain.
var errGraphQLOutsideQueryBlock = errors.New("GraphQL outside a query block: compiled to JS, a program fetches GraphQL with query blocks, whose queries its host sends, so put this in one (query { ... }) and compute with the data in .map")

// markGraphQLField records that n, selecting field of typeName in schema,
// runs a query when it does: a leaf, or a nullable handle escaping the chain
// (classifyField; through says the result is selected from, mayBeNull that
// the chain may already be null).
func markGraphQLField(ctx context.Context, n Node, schema *introspection.Schema, typeName, field string, through, mayBeNull bool) {
	if classifyField(schema, typeName, field, through, mayBeNull) != gqlLeafField {
		return
	}
	what := fmt.Sprintf("reads `%s` from GraphQL", field)
	if f := schemaField(schema, typeName, field); f != nil && !isScalarType(f.TypeRef, schema) {
		what = fmt.Sprintf("checks `%s` from GraphQL for null", field)
	}
	markGraphQLBlocks(ctx, n, what)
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
func (d *Select) noteGraphQL(ctx context.Context, recv hm.Type) error {
	d.gqlEntry, d.gqlChain = nil, false
	if _, standIn := d.Receiver.(*typedNode); standIn {
		return nil
	}
	through := d.selectedThrough || d.callThrough
	if q := importQueryRoot(recv); q != nil {
		switch {
		case d.Field.Name == "Mutation" && q.SourceSchema.Mutation() != nil:
			d.gqlEntry = &gqlEntry{query: q, mutation: true}
		case gqlFieldOf(q.SourceSchema, q.SourceSchema.QueryType.Name, d.Field.Name) != nil:
			d.gqlEntry = &gqlEntry{query: q}
			markGraphQLField(ctx, d, q.SourceSchema, q.SourceSchema.QueryType.Name, d.Field.Name, through, false)
		}
		return nil
	}
	if gqlChainType(recv) != nil {
		d.gqlChain = true
		if mod := selectReceiverModule(d.Receiver); mod != nil {
			markGraphQLField(ctx, d, mod.SourceSchema, mod.Named, d.Field.Name, through, chainMayBeNull(d.Receiver))
		}
	}
	return nil
}

// selectsGraphQL reports whether a selection from a value of type t runs
// GraphQL: t is a GraphQL object, or an import, selected from its root
// fields.
func selectsGraphQL(t hm.Type) bool {
	return t != nil && (gqlChainType(t) != nil || importQueryRoot(t) != nil)
}
