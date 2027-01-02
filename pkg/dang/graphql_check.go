package dang

import (
	"context"
	"runtime"
	"sync"
	"weak"

	"github.com/vito/dang/v2/pkg/hm"
	"github.com/vito/dang/v2/pkg/introspection"
)

// The schema names the mutation namespace. The operation name in a
// request is independent of it and stays "Mutation".
func isMutationRoot(schema *introspection.Schema, name string) bool {
	return schema.MutationType != nil && name == schema.MutationType.Name
}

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

// querySource identifies a single namespace read. A lexical import has a
// private slot. A namespace passed as a value has a binding frame and slot,
// or is a stored export of a native import. No path here calls user code.
type querySource struct {
	types  TypeScope
	slot   string
	frame  *Type
	member string
}

// A lexical import and its root fields must keep the receiver used by
// operation plans. Ordinary local namespace aliases remain assignable.
func fixedGraphQLBinding(n Node) bool {
	switch x := n.(type) {
	case *Symbol:
		return x.gqlEntry != nil || x.source != nil && x.source.frame == nil && importQueryRoot(x.source.types) != nil
	case *Select:
		if x.gqlEntry != nil {
			return true
		}
		if importQueryRoot(x.GetInferredType()) != nil {
			// A module's stored re-export or a type body's import, not
			// an ordinary field that happens to hold a namespace.
			return isImportNamespace(x.Receiver.GetInferredType()) ||
				x.receiverType != nil && x.receiverType.Origin().namespaceSlots[x.Field.Name] != ""
		}
		if x.receiverType != nil && len(x.receiverType.Origin().namespaceSlots) != 0 {
			scheme, _ := x.receiverType.LocalSchemeOf(x.Field.Name)
			return gqlEntryOf(scheme) != nil
		}
	}
	return false
}

func (s *Symbol) querySource(ctx context.Context, frame TypeScope, t hm.Type) *querySource {
	decl, ok := frame.(*Type)
	if !ok {
		return nil
	}
	if s.gqlEntry != nil {
		// A bare field belongs to the import that bound this scheme,
		// not another import of the same schema in an enclosing scope.
		name := s.gqlEntry.query.Qualifier
		if slot := decl.namespaceSlots[name]; slot != "" && providedBy(decl, s.Name, name) {
			ns, _ := decl.LocalNamedType(name)
			return &querySource{types: ns, slot: slot}
		}
		return nil
	}
	if !isNonNull(t) || !isImportNamespace(t) {
		return nil
	}
	ns := unwrapNonNull(t).(TypeScope)
	if slot := decl.namespaceSlots[s.Name]; slot != "" {
		if origin, _ := decl.LocalValueOrigin(s.Name); origin.Qualified {
			return &querySource{types: ns, slot: slot}
		}
	}
	// Parameters, sequential locals and imported exports have already
	// been evaluated. Don't force a lazy initializer to build a request.
	if s.localSlot != "" || localValueBindingIsUnqualifiedImport(decl, s.Name) {
		return &querySource{types: ns, slot: s.slot(), frame: decl}
	}
	for fr := effFrameFrom(ctx); fr != nil; fr = fr.parent {
		if fr.scope == decl && !fr.typeBody && !fr.field {
			return &querySource{types: ns, slot: s.slot(), frame: decl}
		}
	}
	return nil
}

// operationSource accepts a plain namespace binding or a stored re-export
// such as Lib.remote. Never evaluate a computed receiver to describe a request.
func operationSource(receiver Node) *querySource {
	receiver = unwrapGrouped(receiver)
	if sel, ok := receiver.(*Select); ok && sel.gqlEntry != nil {
		if sel.staticOwner != nil {
			return nil
		}
		receiver = unwrapGrouped(sel.Receiver)
	}
	switch x := receiver.(type) {
	case *Symbol:
		return x.source
	case *Select:
		base, ok := unwrapGrouped(x.Receiver).(*Symbol)
		if !ok || base.source == nil || base.source.frame != nil || importedModuleDeclarations(base.source.types) == nil || x.staticOwner != nil {
			return nil
		}
		scheme, found := base.source.types.LocalSchemeOf(x.Field.Name)
		if !found {
			return nil
		}
		t, _ := scheme.Type()
		if isNonNull(t) && importQueryRoot(t) != nil {
			return &querySource{types: unwrapNonNull(t).(TypeScope), slot: base.source.slot, member: x.Field.Name}
		}
	}
	return nil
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

// checkGraphQLRun refuses GraphQL.run and GraphQL.send, the member name
// selected at n off recv, the builtin import, on the web target: by a
// selection (`GraphQL.run`) or a field of a `{{ }}` one (`GraphQL.{{run}}`).
func checkGraphQLRun(ctx context.Context, recv hm.Type, name string, n SourceLocatable) error {
	if t, ok := unwrapNonNull(recv).(*Type); ok && t == GraphQLModule && isWebTarget(ctx) {
		if err := errGraphQLOnWeb(name, adviceFor(ctx, n)); err != nil {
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
			if x.gqlMember || x.Receiver != nil && selectsGraphQL(x.Receiver.GetInferredType()) {
				found = x
			}
		}
		return found == nil
	})
	return found
}

// A type can import GraphQL into its instance or static body. Preserve
// mutation entries for the held-result check, and query entries inside
// operations for the direct argument-read check. Neither is identified
// by the spelling of the field or by the wrapper's type.
func (d *Select) noteGraphQLMember(ctx context.Context, scheme *hm.Scheme) {
	if entry := gqlEntryOf(scheme); entry != nil {
		if entry.mutation || inQueryBlock(ctx) {
			d.gqlEntry = entry
		} else if d.gqlEntry == nil {
			// A fragment declaration checks calls on a stand-in for
			// Query. Only the schema's own receiver describes a field;
			// a native type importing the same scheme reads it directly.
			if recv, ok := d.Receiver.(*typedNode); ok && unwrapNonNull(recv.Type) == entry.query {
				return
			}
			refuseAppMemberRead(ctx, d, d.Field.Name)
		}
	}
}

// noteGraphQL notes what GraphQL the selection reads, its receiver of type
// recv: a way into an import off the import, or a field of a GraphQL
// object. A selection's field, read off a stand-in for its receiver, is
// its selection's.
func (d *Select) noteGraphQL(ctx context.Context, recv hm.Type) error {
	if _, standIn := d.Receiver.(*typedNode); standIn {
		return nil
	}
	if err := checkGraphQLRun(ctx, recv, d.Field.Name, d); err != nil {
		return err
	}
	if q := importQueryRoot(recv); q != nil {
		switch {
		case isMutationRoot(q.SourceSchema, d.Field.Name):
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
