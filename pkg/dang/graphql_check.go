package dang

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"weak"

	"github.com/vito/dang/v2/pkg/hm"
)

// Where GraphQL runs. A script, a Dagger module or any interpreted program
// queries anywhere: a leaf field or a `{{ }}` selection of a GraphQL object
// runs a query. A web app, whose code may run in a browser (dang serve, dang
// build --target web), queries only in query blocks (see query_block.go),
// whose queries its host performs: GraphQL anywhere else is an error when
// the app is checked, for either way of serving it, rather than only when
// it is compiled to JS.
//
// A program is a web app when it imports Live, the module its components
// and their commands come from: what makes queries data in the first place.
// So `dang check` and the editor know it as the hosts do, from the source.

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

type webAppKey struct{}
type queryBlockKey struct{}

// withWebApp marks ctx for checking the code of files, a module's: whether
// it is a web app, as one of them imports Live.
func withWebApp(ctx context.Context, files ...*FileBlock) context.Context {
	web := false
	for _, f := range files {
		for _, form := range f.Forms {
			if imp, ok := form.(*ImportDecl); ok && imp.Name != nil && imp.Name.Name == "Live" {
				web = true
			}
		}
	}
	return context.WithValue(ctx, webAppKey{}, web)
}

func isWebApp(ctx context.Context) bool {
	web, _ := ctx.Value(webAppKey{}).(bool)
	return web
}

// withinQueryBlock marks ctx for inferring a query block's body.
func withinQueryBlock(ctx context.Context) context.Context {
	return context.WithValue(ctx, queryBlockKey{}, true)
}

func inQueryBlock(ctx context.Context) bool {
	in, _ := ctx.Value(queryBlockKey{}).(bool)
	return in
}

// errGraphQLOutsideQueryBlock is GraphQL a web app runs outside a query
// block.
var errGraphQLOutsideQueryBlock = errors.New("GraphQL outside a query block: a web app fetches GraphQL with query blocks, whose queries its host sends, so put this in one (query { ... }) and compute with the data in .map")

// checkWebGraphQL refuses GraphQL at n, a way into an import or a selection
// from a GraphQL object, in a web app outside a query block.
func checkWebGraphQL(ctx context.Context, n SourceLocatable) error {
	if isWebApp(ctx) && !inQueryBlock(ctx) {
		return NewInferError(errGraphQLOutsideQueryBlock, n)
	}
	return nil
}

// errGraphQLRunInWebApp is GraphQL.run in a web app, whose queries its host
// sends.
var errGraphQLRunInWebApp = errors.New("GraphQL.run sends a query from where the program runs, but a web app's queries are commands its host sends: fetch it with Live's query (or fetch) and compute with the data in .map")

// checkWebGraphQLRun refuses GraphQL.run, d selecting it off recv, the
// builtin import, in a web app: it sends a query outside any query command.
func checkWebGraphQLRun(ctx context.Context, recv hm.Type, d *Select) error {
	if t, ok := unwrapNonNull(recv).(*Type); ok && t == GraphQLModule && d.Field.Name == "run" && isWebApp(ctx) {
		return NewInferError(errGraphQLRunInWebApp, d)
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

// noteGraphQL notes what GraphQL the selection runs, its receiver of type
// recv: a way into an import off the import, or a field of a GraphQL
// object. A selection's field, read off a stand-in for its receiver, is
// its selection's.
func (d *Select) noteGraphQL(ctx context.Context, recv hm.Type) error {
	d.gqlEntry, d.gqlChain = nil, false
	if _, standIn := d.Receiver.(*typedNode); standIn {
		return nil
	}
	if err := checkWebGraphQLRun(ctx, recv, d); err != nil {
		return err
	}
	if q := importQueryRoot(recv); q != nil {
		switch {
		case d.Field.Name == "Mutation" && q.SourceSchema.Mutation() != nil:
			d.gqlEntry = &gqlEntry{query: q, mutation: true}
		case gqlFieldOf(q.SourceSchema, q.SourceSchema.QueryType.Name, d.Field.Name) != nil:
			d.gqlEntry = &gqlEntry{query: q}
		default:
			return nil
		}
		return checkWebGraphQL(ctx, d)
	}
	if gqlChainType(recv) != nil {
		d.gqlChain = true
		return checkWebGraphQL(ctx, d)
	}
	return nil
}

// selectsGraphQL reports whether a selection from a value of type t runs
// GraphQL: t is a GraphQL object, or an import, selected from its root
// fields.
func selectsGraphQL(t hm.Type) bool {
	return t != nil && (gqlChainType(t) != nil || importQueryRoot(t) != nil)
}
