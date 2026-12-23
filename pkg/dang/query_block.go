package dang

// Query blocks: a block whose value is declared a GraphQL.Query (see
// stdlib_graphql.go) describes a GraphQL query instead of running it. The
// checker reads its body as a selection from a GraphQL import's root fields
// (see buildQueryPlan) and types the block Query[T], T the data the body
// selects; each backend then evaluates the block to the same Query value:
// the document, written when the block is checked, the variables' values,
// and a decoder of the response. Nothing in such a block runs a query.
//
// On the web target a GraphQL expression is a query block with no block
// written, read by the same planner (see implicit_query.go).
//
// A mutation block is the same for a mutation: a block whose value is
// declared a GraphQL.Mutation, its body selected from the import's Mutation
// (`Mutation.addUser(name: n).{{id}}`, `Test.Mutation.{{ ... }}`, or a
// record of those), typed Mutation[T], its document a `mutation`. The two
// don't mix: a block of one names the other where it finds its fields.
// What a Mutation adds is a promise its type carries to whoever performs
// it: it is sent once (see GraphQL.send).
//
// A query block's body is one of:
//   - a selection from an import's root fields, its receiver the import:
//     `Test.{{ ...Me, info: serverInfo.{{version}} }}`, named fragments on
//     the import's Query type included;
//   - a chain from a root field to a selection or a leaf,
//     `user(id: x).{{ name }}`;
//   - a record literal of bodies, `{{ me: viewer.{{login}}, ... }}`.
//
// Each root field is a field of one document, aliased f0, f1, ..., so a
// query block is one request however many root fields it selects.
// Arguments are any expressions, evaluated when the block is, sent as
// variables $v0, $v1, ..., so the document is the same every time: a host
// can hold a page to the documents its program has (see QueryManifest).

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/Khan/genqlient/graphql"
	"github.com/vektah/gqlparser/v2/gqlerror"
	"github.com/vito/dang/v2/pkg/hm"
	"github.com/vito/dang/v2/pkg/introspection"
)

// queryPlan is a query block's static form, or a mutation block's, built
// when it's checked.
type queryPlan struct {
	// mutation says the block is a mutation block: its fields are the
	// import's Mutation's, and its value a Mutation.
	mutation bool
	// api names the import the block queries.
	api    string
	schema *introspection.Schema
	// types is the import's type scope, for decoding enums and fragments.
	types TypeScope
	// rootName is one of the root fields the block selects, through which
	// the interpreter finds the import's client.
	rootName string
	// fields are the root fields' text; document is the query.
	fields   []string
	document string
	vars     []queryVar
	shape    *queryShape
	// data is the data the body describes: the block is a Query of it.
	data hm.Type
	// advice, for an implicit block, is what its refusals as data advise
	// where it is (see webAdvice).
	advice webAdvice
}

type queryVar struct {
	node Node
	// field is the selected field the argument is written in, whose
	// argScope it is evaluated in (a named fragment's, for a copy of one
	// of its fields), or nil for a field of a chain, written in the block.
	field *FieldSelection
	// typ is the variable's GraphQL type, its argument's.
	typ string
}

type queryShapeKind int

const (
	shapeRoot queryShapeKind = iota
	shapeRecord
)

// queryShape is how the body's data is made of the response.
type queryShape struct {
	kind queryShapeKind
	node SourceLocatable

	// shapeRoot: the field of plan.fields, then the response keys of the
	// fields chained after it, each field's schema field (the root's
	// first), and the selection at the end, nil for a leaf.
	root   int
	keys   []string
	chain  []*introspection.Field
	sel    *ObjectSelection
	listed int // how many list fields the chain passes through

	// shapeRecord
	names []string
	parts []*queryShape
	rec   *Type

	// typ is the data's type.
	typ hm.Type
}

// path is where a root shape's data is in the response, as decoding errors
// name it: the fields of its chain.
func (s *queryShape) path() string {
	names := make([]string, len(s.chain))
	for i, f := range s.chain {
		names[i] = f.Name
	}
	return strings.Join(names, ".")
}

// queryStep is a field of a root shape's chain before its last: where it is
// in the response, and its type if that is non-null.
type queryStep struct {
	path, nonNull string
}

// steps are a root shape's queryStep for each field of its chain before the
// last. Decoding goes down the chain: where a field answers null, the data is
// null if its type allows it, as the shape's type does then, and raises if
// not.
func (s *queryShape) steps() []queryStep {
	steps := make([]queryStep, len(s.chain)-1)
	for i, f := range s.chain[:len(s.chain)-1] {
		names := make([]string, i+1)
		for j, g := range s.chain[:i+1] {
			names[j] = g.Name
		}
		steps[i].path = strings.Join(names, ".")
		if f.TypeRef.Kind == introspection.TypeKindNonNull {
			steps[i].nonNull = gqlTypeString(f.TypeRef)
		}
	}
	return steps
}

// ref is the GraphQL type of a root shape's data, which decoding holds a
// response to (see gqlCheckNulls): its last field's, in a list for each
// list field the chain passes through.
func (s *queryShape) ref() *introspection.TypeRef {
	ref := s.chain[len(s.chain)-1].TypeRef
	for range s.listed {
		ref = &introspection.TypeRef{Kind: introspection.TypeKindList, OfType: ref}
	}
	return ref
}

// queryError is a check error in a query block's body.
func queryError(n SourceLocatable, format string, args ...any) error {
	return NewInferError(fmt.Errorf(format, args...), n)
}

type queryBuilder struct {
	plan *queryPlan
	env  hm.Env
	// implicit is set for an implicit query block: a GraphQL expression
	// on the web target (see implicit_query.go). What is refused is the
	// same, said of the expression rather than of a block.
	implicit bool
	// web is set for a block checked for the web target, where a host
	// performs it: its refusals name Web's commands.
	web bool
}

// buildQueryPlan checks a query block's body, inferred already, and builds
// its plan; mutation says the block is a mutation block, and web that it is
// checked for the web target.
func buildQueryPlan(env hm.Env, body Node, mutation, web bool) (*queryPlan, error) {
	return (&queryBuilder{plan: &queryPlan{mutation: mutation}, env: env, web: web}).build(body)
}

// buildImplicitQueryPlan is buildQueryPlan for an implicit query block,
// whose body is the GraphQL expression n: a mutation block's, when the
// expression starts at an import's Mutation.
func buildImplicitQueryPlan(env hm.Env, n Node) (*queryPlan, error) {
	return (&queryBuilder{plan: &queryPlan{mutation: startsAtMutation(n)}, env: env, implicit: true, web: true}).build(n)
}

// startsAtMutation reports whether n, a GraphQL expression, starts at an
// import's Mutation rather than at one of its root fields.
func startsAtMutation(n Node) bool {
	for n != nil {
		switch x := unwrapGrouped(n).(type) {
		case *ObjectSelection:
			n = x.Receiver
		case *FunCall:
			n = x.Fun
		case *Select:
			if x.gqlEntry != nil {
				return x.gqlEntry.mutation
			}
			n = x.Receiver
		case *NonNullAssert:
			// `Mutation.f(x)!.id` (see NonNullAssert.chained).
			n = x.Expr
		case *Symbol:
			return x.gqlEntry != nil && x.gqlEntry.mutation
		default:
			return false
		}
	}
	return false
}

// mutationEntry returns the import's Query type when n is a way to the
// import's Mutation, `Mutation` or `Test.Mutation`, or nil.
func mutationEntry(n Node) *Type {
	switch x := unwrapGrouped(n).(type) {
	case *Symbol:
		if x.gqlEntry != nil && x.gqlEntry.mutation {
			return x.gqlEntry.query
		}
	case *Select:
		if x.gqlEntry != nil && x.gqlEntry.mutation {
			return x.gqlEntry.query
		}
	}
	return nil
}

// block is what the block being built is called.
func (b *queryBuilder) block() string {
	if b.plan.mutation {
		return "mutation block"
	}
	return "query block"
}

// what is what the block describes.
func (b *queryBuilder) what() string {
	if b.plan.mutation {
		return "mutation"
	}
	return "query"
}

// rootType is the GraphQL type the block's root fields are fields of: the
// schema's Query type, or its Mutation type.
func (b *queryBuilder) rootType(schema *introspection.Schema) string {
	if b.plan.mutation && schema.MutationType != nil {
		return schema.MutationType.Name
	}
	return schema.QueryType.Name
}

// heldObject is the error of a GraphQL object that is the query's value, or
// one of its fields': what names it, and the field to select from.
func (b *queryBuilder) heldObject(n SourceLocatable, name, field string) error {
	if b.implicit {
		return queryError(n, "on the web target a GraphQL object can't be held: select its fields, %s.{{ ... }}", field)
	}
	return queryError(n, "%s is a GraphQL object, not data: select its fields, %s.{{ ... }}", name, field)
}

// notFromRoot is the error of GraphQL selected from a value at n, described
// by what, rather than from a root field of an import.
func (b *queryBuilder) notFromRoot(n SourceLocatable, what string) error {
	if b.implicit {
		return queryError(n, "on the web target a GraphQL object can't be held, and %s holds one: a query starts at a root field of a GraphQL import and selects its data in the same expression", what)
	}
	if b.plan.mutation {
		return queryError(n, "%s is not a field of a GraphQL import's Mutation: a mutation block selects from the import's Mutation", what)
	}
	return queryError(n, "%s is not a root field of a GraphQL import: a query block selects from the import's root fields", what)
}

// mutationInQuery is the error of a mutation in a query block: a mutation
// block describes it.
func (b *queryBuilder) mutationInQuery(n SourceLocatable) error {
	if b.web {
		return queryError(n, "a query block only queries: a mutation is described in a mutation block (GraphQL.mutation { ... }, or Web's mutate { ... }), which is sent once")
	}
	return queryError(n, "a query block only queries: a mutation is described in a mutation block (GraphQL.mutation { ... }), which is sent once")
}

// queryInMutation is the error of a query's root field, name, in a
// mutation block: a query block describes it.
func (b *queryBuilder) queryInMutation(n SourceLocatable, name string) error {
	if b.web {
		return queryError(n, "a mutation block only mutates: %s is a query's root field, not a field of the import's Mutation, and is described in a query block (GraphQL.query { ... }, or Web's query { ... })", name)
	}
	return queryError(n, "a mutation block only mutates: %s is a query's root field, not a field of the import's Mutation, and is described in a query block (GraphQL.query { ... })", name)
}

// expectedTypeID is the error of an ID that Dang reads as an object.
func (b *queryBuilder) expectedTypeID(n SourceLocatable, name string) error {
	if b.implicit {
		return queryError(n, "%s is an ID that Dang reads as an object (@expectedType): on the web target a %s could only select it as data, which isn't supported yet", name, b.what())
	}
	return queryError(n, "%s is an ID that Dang reads as an object (@expectedType): a %s selects it as data only, which isn't supported yet", name, b.block())
}

func (b *queryBuilder) build(body Node) (*queryPlan, error) {
	shape, err := b.shapeOf(queryBody(body))
	if err != nil {
		return nil, err
	}
	if b.plan.api == "" {
		if b.plan.mutation {
			return nil, queryError(body, "a mutation block selects from a GraphQL import's Mutation")
		}
		return nil, queryError(body, "a query block selects from a GraphQL import's root fields")
	}
	for _, v := range b.plan.vars {
		if ref := graphQLRefIn(v.node); ref != nil {
			if b.web {
				if b.plan.mutation {
					return nil, queryError(ref, "an argument is evaluated where the mutation is made, so it can't read GraphQL itself: fetch what it needs first, and chain the mutation on it (see Cmd.andThen)")
				}
				return nil, queryError(ref, "an argument is evaluated where the query is made, so it can't query GraphQL itself: fetch what it needs first, and chain the query on it (see Cmd.andThen)")
			}
			if b.plan.mutation {
				return nil, queryError(ref, "an argument is evaluated where the mutation is made, so it can't read GraphQL itself: fetch what it needs in a query of its own first, and pass the data")
			}
			return nil, queryError(ref, "an argument is evaluated where the query is made, so it can't query GraphQL itself: fetch what it needs in a query of its own first, and pass the data")
		}
	}
	b.plan.shape = shape
	b.plan.data = shape.typ
	kind, name := b.plan.operation()
	b.plan.document = queryDocument(kind, name, b.plan.fields, b.plan.vars)
	return b.plan, nil
}

// typ is the type of the block's value: a Query of its data, or a Mutation.
func (p *queryPlan) typ() hm.Type {
	if p.mutation {
		return mutationOf(p.data)
	}
	return queryOf(p.data)
}

// operation is the plan's GraphQL operation: both its kind, as a document
// begins, and its name in one, "query Query" or "mutation Mutation".
func (p *queryPlan) operation() (kind, name string) {
	if p.mutation {
		return "mutation", mutationOperationName
	}
	return "query", queryOperationName
}

// The names of the operations a block's document holds: one, of its kind.
const (
	queryOperationName    = "Query"
	mutationOperationName = "Mutation"
)

// queryDocument writes the operation of a block's root fields.
func queryDocument(kind, name string, fields []string, vars []queryVar) string {
	var doc strings.Builder
	doc.WriteString(kind + " " + name)
	if len(vars) > 0 {
		doc.WriteString("(")
		for i, v := range vars {
			if i > 0 {
				doc.WriteString(", ")
			}
			fmt.Fprintf(&doc, "$v%d: %s", i, v.typ)
		}
		doc.WriteString(")")
	}
	doc.WriteString(" {")
	for i, f := range fields {
		fmt.Fprintf(&doc, " f%d: %s", i, f)
	}
	doc.WriteString(" }")
	return doc.String()
}

// queryBody unwraps a block body of one form.
func queryBody(n Node) Node {
	for {
		switch x := n.(type) {
		case *Block:
			if len(x.Forms) == 1 {
				n = x.Forms[0]
				continue
			}
		case *Grouped:
			n = x.Expr
			continue
		}
		return n
	}
}

func (b *queryBuilder) shapeOf(n Node) (*queryShape, error) {
	n = queryBody(n)
	if blk, ok := n.(*Block); ok {
		at := Node(blk)
		if len(blk.Forms) > 0 {
			at = blk.Forms[0]
		}
		return nil, queryError(at, "a %s holds one selection, not statements: compute what its arguments need outside it", b.block())
	}
	switch x := n.(type) {
	case *ObjectLiteral:
		return b.recordShape(x)
	case *ObjectSelection:
		if q := importQueryRoot(x.Receiver.GetInferredType()); q != nil {
			if b.plan.mutation {
				return nil, b.queryInMutation(x, "a field of "+shortSource(x.Receiver, "the import")+".{{ ... }}")
			}
			return b.rootSelectionShape(x, q)
		}
		if q := mutationEntry(x.Receiver); q != nil {
			// A selection from the Mutation: each field is a root field.
			if !b.plan.mutation {
				return nil, b.mutationInQuery(x.Receiver)
			}
			return b.rootSelectionShape(x, q)
		}
		return b.rootShape(x, x.Receiver, x)
	case *Select, *FunCall, *Symbol:
		return b.rootShape(n, n, nil)
	}
	if b.plan.mutation {
		return nil, queryError(n, "a mutation block only describes what to change: a chain from a field of a GraphQL import's Mutation to a selection or a leaf (Mutation.addUser(name: n).{{id}}), a selection of its fields (Test.Mutation.{{ ... }}), or a record of those; compute with the data in .map")
	}
	return nil, queryError(n, "a query block only describes what to fetch: a selection from a GraphQL import's root fields (Test.{{ ... }}), a chain from one to a selection, or a record of those; compute with the data in .map")
}

func (b *queryBuilder) recordShape(o *ObjectLiteral) (*queryShape, error) {
	s := &queryShape{kind: shapeRecord, node: o}
	rec := NewType("", ObjectKind)
	for _, f := range o.Fields {
		if f.funDecl() != nil || f.Value == nil {
			return nil, queryError(f, "a %s's record holds selections, not functions", b.block())
		}
		part, err := b.shapeOf(f.Value)
		if err != nil {
			return nil, err
		}
		s.names = append(s.names, f.Name.Name)
		s.parts = append(s.parts, part)
		rec.Add(f.Name.Name, hm.NewScheme(nil, part.typ))
		rec.SetVisibility(f.Name.Name, PublicVisibility)
	}
	s.rec = rec
	s.typ = hm.NonNullType{Type: rec}
	return s, nil
}

// rootSelectionShape is the shape of a selection from an import's root
// fields, query its Query type: each field it selects is a root field. In a
// mutation block the selection is from the import's Mutation, and the root
// fields are its.
func (b *queryBuilder) rootSelectionShape(o *ObjectSelection, query *Type) (*queryShape, error) {
	if len(o.InlineFragments) > 0 {
		return nil, queryError(o, "a selection from an import's root fields selects fields, not inline fragments")
	}
	if err := b.useImport(o, query); err != nil {
		return nil, err
	}
	rec, ok := o.Inferred, o.Inferred != nil
	if !ok {
		return nil, queryError(o, "the selection's type is unknown")
	}
	rootType := b.rootType(query.SourceSchema)
	s := &queryShape{kind: shapeRecord, node: o, rec: rec, typ: o.GetInferredType()}
	for _, fs := range o.Fields {
		f := gqlFieldOf(query.SourceSchema, rootType, fs.Name)
		if f == nil {
			return nil, queryError(fs.errorNode(), "field %s not found on GraphQL type %s", fs.Name, rootType)
		}
		part := &queryShape{kind: shapeRoot, node: fs.errorNode(), root: len(b.plan.fields), chain: []*introspection.Field{f}, sel: fs.Selection}
		var text strings.Builder
		if err := b.fieldText(&text, fs.errorNode(), fs, f, f.Name, fs.Args); err != nil {
			return nil, err
		}
		named := gqlNamed(f.TypeRef)
		switch {
		case fs.Selection != nil:
			text.WriteString(" { ")
			if err := b.selectionSet(&text, fs.errorNode(), query.SourceSchema, named, fs.Selection.Fields, fs.Selection.InlineFragments); err != nil {
				return nil, err
			}
			text.WriteString(" }")
		case !gqlIsLeaf(query.SourceSchema, named):
			return nil, b.heldObject(fs.errorNode(), fs.OutputKey(), fs.Name)
		case gqlChainType(fs.GetInferredType()) != nil:
			return nil, b.expectedTypeID(fs.errorNode(), fs.OutputKey())
		}
		b.plan.fields = append(b.plan.fields, text.String())
		if b.plan.rootName == "" {
			b.plan.rootName = f.Name
		}
		part.typ = memberType(rec, fs.OutputKey())
		s.names = append(s.names, fs.OutputKey())
		s.parts = append(s.parts, part)
	}
	return s, nil
}

// chainStep is a field of a chain from a root field: `search(query: q)`.
type chainStep struct {
	node Node
	name string
	args Record
}

// chainOf splits n, a chain from an import's root field, into its steps,
// returning the import's Query type. In a mutation block the chain is from
// the import's Mutation, and its steps are the fields after it: none, for
// the Mutation alone. top is the whole chain, for errors.
func (b *queryBuilder) chainOf(n Node) (*Type, []chainStep, error) {
	var steps []chainStep
	top := n
	cur := n
	for {
		var args Record
		node := cur
		if c, ok := cur.(*FunCall); ok {
			if c.BlockArg != nil {
				return nil, nil, queryError(c, "a GraphQL field takes no block")
			}
			args = c.Args
			cur = unwrapGrouped(c.Fun)
		}
		if q := mutationEntry(cur); q != nil {
			// The Mutation is where a mutation's chain starts, not a
			// field of it.
			if !b.plan.mutation {
				return nil, nil, b.mutationInQuery(top)
			}
			return q, steps, nil
		}
		switch x := cur.(type) {
		case *Symbol:
			steps = append([]chainStep{{node, x.Name, args}}, steps...)
			q := b.rootQueryType(node, x.Name)
			if q == nil {
				return nil, nil, b.notFromRoot(x, x.Name)
			}
			if b.plan.mutation {
				return nil, nil, b.queryInMutation(x, x.Name)
			}
			return q, steps, nil
		case *Select:
			steps = append([]chainStep{{node, x.Field.Name, args}}, steps...)
			if q := importQueryRoot(x.Receiver.GetInferredType()); q != nil {
				if b.plan.mutation {
					return nil, nil, b.queryInMutation(x, shortSource(x, x.Field.Name))
				}
				return q, steps, nil
			}
			if gqlChainType(x.Receiver.GetInferredType()) == nil {
				if b.implicit {
					return nil, nil, b.notFromRoot(x, shortSource(x, "."+x.Field.Name))
				}
				return nil, nil, queryError(x, "a %s only describes what to %s, and .%s computes with the data (a %s): compute with it in .map", b.block(), b.verb(), x.Field.Name, FormatType(x.Receiver.GetInferredType()))
			}
			cur = unwrapGrouped(x.Receiver)
		case *NonNullAssert:
			if b.implicit && x.chained {
				// `Mutation.f(x)!.id` on the web target: the `!` is the
				// chain's, asserting its end, whose type the data's is
				// (see NonNullAssert.chained).
				cur = unwrapGrouped(x.Expr)
				continue
			}
			// The data is decoded as the schema says; what reads it
			// asserts it (outside a block, a `!` in a mutation's chain
			// asserts its end: NonNullAssert.chained).
			run := "run"
			if b.plan.mutation {
				run = "send"
			}
			return nil, nil, queryError(x, "a %s describes a request, and a `!` in it asserts nothing: assert the data where it is read, `GraphQL.%s(...).field!`", b.block(), run)
		default:
			if b.implicit {
				return nil, nil, b.notFromRoot(cur, shortSource(cur, "this"))
			}
			if b.plan.mutation {
				return nil, nil, queryError(cur, "a mutation block selects GraphQL from an import's Mutation")
			}
			return nil, nil, queryError(cur, "a query block selects GraphQL from an import's root fields")
		}
	}
}

// verb is what a host does with what the block describes.
func (b *queryBuilder) verb() string {
	if b.plan.mutation {
		return "change"
	}
	return "fetch"
}

// rootQueryType returns the Query type of the import whose root field name
// n, typed as the field's result, reaches.
func (b *queryBuilder) rootQueryType(n Node, name string) *Type {
	if q := graphQLRootOf(n); q != nil {
		return q
	}
	// An object field's type says which schema it's from.
	tt := gqlChainType(n.GetInferredType())
	if tt == nil || tt.SourceSchema == nil {
		return nil
	}
	schema := tt.SourceSchema
	if gqlFieldOf(schema, schema.QueryType.Name, name) == nil {
		return nil
	}
	if scope, ok := b.env.(TypeScope); ok {
		if mod, found := scope.NamedType(tt.Qualifier); found {
			if q := importQueryRoot(mod); q != nil {
				return q
			}
		}
	}
	return nil
}

// useImport makes query the import the block queries, which must be the
// only one.
func (b *queryBuilder) useImport(n SourceLocatable, query *Type) error {
	schema := query.SourceSchema
	api := query.Qualifier
	if b.plan.api == "" {
		b.plan.api = api
		b.plan.schema = schema
		if scope, ok := b.env.(TypeScope); ok {
			if mod, found := scope.NamedType(api); found {
				b.plan.types = mod
			}
		}
		if b.plan.types == nil {
			return queryError(n, "the GraphQL import %s isn't in scope", api)
		}
		return nil
	}
	if b.plan.api != api || b.plan.schema != schema {
		if b.plan.mutation {
			return queryError(n, "a mutation block mutates one import, %s, not %s too: send each in a mutation of its own", b.plan.api, api)
		}
		return queryError(n, "a query block queries one import, %s, not %s too: fetch each in a query of its own", b.plan.api, api)
	}
	return nil
}

func (b *queryBuilder) rootShape(n Node, chainNode Node, sel *ObjectSelection) (*queryShape, error) {
	query, steps, err := b.chainOf(unwrapGrouped(chainNode))
	if err != nil {
		return nil, err
	}
	if len(steps) == 0 {
		// The Mutation itself, with no field of it.
		return nil, b.heldObject(n, shortSource(n, "Mutation"), shortSource(n, "Mutation"))
	}
	if err := b.useImport(n, query); err != nil {
		return nil, err
	}
	schema := query.SourceSchema
	s := &queryShape{kind: shapeRoot, node: n, root: len(b.plan.fields), sel: sel}
	var text strings.Builder
	typeName := b.rootType(schema)
	for i, step := range steps {
		f := gqlFieldOf(schema, typeName, step.name)
		if f == nil {
			return nil, queryError(step.node, "field %s not found on GraphQL type %s", step.name, typeName)
		}
		if i > 0 {
			text.WriteString(" { ")
			s.keys = append(s.keys, step.name)
			if gqlIsListRef(s.chain[len(s.chain)-1].TypeRef) {
				s.listed++
			}
		} else if b.plan.rootName == "" {
			b.plan.rootName = step.name
		}
		if err := b.fieldText(&text, step.node, nil, f, step.name, step.args); err != nil {
			return nil, err
		}
		s.chain = append(s.chain, f)
		named := gqlNamed(f.TypeRef)
		last := i == len(steps)-1
		leaf := gqlIsLeaf(schema, named)
		switch {
		case leaf && gqlChainType(step.node.GetInferredType()) != nil:
			return nil, b.expectedTypeID(step.node, step.name)
		case !last && leaf:
			return nil, queryError(steps[i+1].node, "%s is a %s: it has no fields to select", step.name, named)
		case last && sel == nil && !leaf:
			return nil, b.heldObject(step.node, step.name, shortSource(n, step.name))
		case last && sel != nil && leaf:
			return nil, queryError(sel, "%s is a %s: it has no fields to select", step.name, named)
		case last && sel == nil && fnTypeOf(step.node.GetInferredType()) != nil:
			return nil, queryError(step.node, "%s takes arguments: call it, %s(...)", step.name, step.name)
		}
		typeName = named
	}
	if sel != nil {
		text.WriteString(" { ")
		if err := b.selectionSet(&text, sel, schema, typeName, sel.Fields, sel.InlineFragments); err != nil {
			return nil, err
		}
		text.WriteString(" }")
	}
	for range steps[1:] {
		text.WriteString(" }")
	}
	b.plan.fields = append(b.plan.fields, text.String())
	s.typ = n.GetInferredType()
	return s, nil
}

// fieldText writes a field with its arguments, as variables:
// `alias: name(a: $v0)`. field is the selected field the arguments are
// written in, nil for a field of a chain.
func (b *queryBuilder) fieldText(w *strings.Builder, n SourceLocatable, field *FieldSelection, f *introspection.Field, alias string, args Record) error {
	if alias != f.Name {
		w.WriteString(alias + ": ")
	}
	w.WriteString(f.Name)
	if len(args) == 0 {
		return nil
	}
	byName := map[string]Node{}
	for i, a := range args {
		key := a.Key
		if key == "" && a.Positional && i < len(f.Args) {
			key = f.Args[i].Name
		}
		if key == "" {
			return queryError(n, "argument %d of %s has no parameter", i+1, f.Name)
		}
		byName[key] = a.Value
	}
	var parts []string
	for _, p := range f.Args {
		v, ok := byName[p.Name]
		if !ok {
			continue
		}
		if tt := gqlChainType(v.GetInferredType()); tt != nil {
			if b.implicit {
				return queryError(v, "a GraphQL %s as an argument: on the web target a %s's arguments are data, so pass its id, from a query fetched before (see Cmd.andThen)", tt.Named, b.what())
			}
			if b.web {
				return queryError(v, "a GraphQL %s as an argument: a %s's arguments are data, so pass its id, selected in a query before (see Cmd.andThen)", tt.Named, b.block())
			}
			return queryError(v, "a GraphQL %s as an argument: a %s's arguments are data, so pass its id, selected in a query before", tt.Named, b.block())
		}
		idx := len(b.plan.vars)
		b.plan.vars = append(b.plan.vars, queryVar{node: v, field: field, typ: gqlTypeString(p.TypeRef)})
		parts = append(parts, fmt.Sprintf("%s: $v%d", p.Name, idx))
	}
	if len(parts) > 0 {
		w.WriteString("(" + strings.Join(parts, ", ") + ")")
	}
	return nil
}

// selectionSet writes the fields and fragments selected off a value of
// typeName.
func (b *queryBuilder) selectionSet(w *strings.Builder, n SourceLocatable, schema *introspection.Schema, typeName string, fields []*FieldSelection, frags []*InlineFragment) error {
	if len(fields) == 0 && len(frags) == 0 {
		return queryError(n, "an empty selection")
	}
	if err := b.fieldsText(w, schema, typeName, fields); err != nil {
		return err
	}
	if len(frags) == 0 {
		return nil
	}
	if len(fields) > 0 {
		w.WriteString(" ")
	}
	w.WriteString("__typename")
	for _, frag := range frags {
		if len(frag.Fields) == 0 {
			if b.implicit {
				return queryError(n, "... on %s selects no fields: on the web target a fragment selects data, as a GraphQL object can't be held", frag.TypeName.Name)
			}
			return queryError(n, "... on %s selects no fields: in a %s, a fragment selects data", frag.TypeName.Name, b.block())
		}
		name := frag.TypeName.Name
		if frag.Inferred != nil {
			name = canonicalModule(frag.Inferred).Origin().Named
		}
		w.WriteString(" ... on " + name + " { ")
		if err := b.fieldsText(w, schema, name, frag.Fields); err != nil {
			return err
		}
		w.WriteString(" }")
	}
	return nil
}

func (b *queryBuilder) fieldsText(w *strings.Builder, schema *introspection.Schema, typeName string, fields []*FieldSelection) error {
	for i, fs := range fields {
		if i > 0 {
			w.WriteString(" ")
		}
		at := fs.errorNode()
		f := gqlFieldOf(schema, typeName, fs.Name)
		if f == nil {
			return queryError(at, "field %s not found on GraphQL type %s", fs.Name, typeName)
		}
		if err := b.fieldText(w, at, fs, f, fs.OutputKey(), fs.Args); err != nil {
			return err
		}
		named := gqlNamed(f.TypeRef)
		switch {
		case fs.Selection != nil:
			w.WriteString(" { ")
			if err := b.selectionSet(w, at, schema, named, fs.Selection.Fields, fs.Selection.InlineFragments); err != nil {
				return err
			}
			w.WriteString(" }")
		case !gqlIsLeaf(schema, named):
			return b.heldObject(at, fs.OutputKey(), fs.Name)
		case gqlChainType(fs.GetInferredType()) != nil:
			return b.expectedTypeID(at, fs.OutputKey())
		}
	}
	return nil
}

// gqlTypeString writes a GraphQL type reference, as a variable declares it.
func gqlTypeString(r *introspection.TypeRef) string {
	if r == nil {
		return ""
	}
	switch r.Kind {
	case introspection.TypeKindNonNull:
		return gqlTypeString(r.OfType) + "!"
	case introspection.TypeKindList:
		return "[" + gqlTypeString(r.OfType) + "]"
	}
	return r.Name
}

func gqlFieldOf(schema *introspection.Schema, typeName, field string) *introspection.Field {
	t := schema.Types.Get(typeName)
	if t == nil {
		return nil
	}
	for _, f := range t.Fields {
		if f.Name == field {
			return f
		}
	}
	return nil
}

func gqlNamed(r *introspection.TypeRef) string {
	for r != nil && r.Name == "" {
		r = r.OfType
	}
	if r == nil {
		return ""
	}
	return r.Name
}

func gqlIsLeaf(schema *introspection.Schema, name string) bool {
	t := schema.Types.Get(name)
	return t == nil || t.Kind == introspection.TypeKindScalar || t.Kind == introspection.TypeKindEnum
}

func gqlIsListRef(r *introspection.TypeRef) bool {
	for ; r != nil; r = r.OfType {
		if r.Kind == introspection.TypeKindList {
			return true
		}
	}
	return false
}

// gqlChainType reports the schema type of a GraphQL object a value is a
// chain of: a type of a schema that isn't a fragment's narrowed view (which
// is data), through lists and nullability.
func gqlChainType(t hm.Type) *Type {
	for {
		switch x := t.(type) {
		case hm.NonNullType:
			t = x.Type
			continue
		case GraphQLListType:
			t = x.Type
			continue
		case ListType:
			t = x.Type
			continue
		}
		break
	}
	tt, ok := t.(*Type)
	if !ok || tt.SourceSchema == nil || tt.Canonical != nil {
		return nil
	}
	switch tt.Kind {
	case ObjectKind, InterfaceKind, UnionKind:
		return tt
	}
	return nil
}

// shortSource is n as written, when that is short enough to quote in a
// message, or else fallback.
func shortSource(n Node, fallback string) string {
	s := strings.TrimSpace(Format(n))
	if s == "" || strings.Contains(s, "\n") || len(s) > 40 {
		return fallback
	}
	return s
}

// queryRequest writes the request a host sends for a query or a mutation:
// {api, query, variables, operationName}, variables a JSON object and
// operation the name of the document's operation.
func queryRequest(ctx context.Context, api, document, variables, operation string) (string, error) {
	enc := func(s string) (string, error) { return encodeJSON(ctx, StringValue{Val: s}, defaultJSONOptions) }
	a, err := enc(api)
	if err != nil {
		return "", err
	}
	d, err := enc(document)
	if err != nil {
		return "", err
	}
	return `{"api":` + a + `,"query":` + d + `,"variables":` + variables + `,"operationName":"` + operation + `"}`, nil
}

// --- the interpreter ---

// queryBlockNode is the body the interpreter runs for a query block: it
// builds the block's Query.
type queryBlockNode struct {
	InferredTypeHolder
	plan *queryPlan
	body Node
}

var _ Node = (*queryBlockNode)(nil)
var _ Evaluator = (*queryBlockNode)(nil)

func (n *queryBlockNode) Infer(context.Context, hm.Env, hm.Fresher) (hm.Type, error) {
	return n.body.GetInferredType(), nil
}
func (n *queryBlockNode) Body() hm.Expression                { return n }
func (n *queryBlockNode) GetSourceLocation() *SourceLocation { return n.body.GetSourceLocation() }
func (n *queryBlockNode) DeclaredSymbols() []string          { return nil }
func (n *queryBlockNode) ReferencedSymbols() []string        { return n.body.ReferencedSymbols() }
func (n *queryBlockNode) Walk(fn func(Node) bool)            { n.body.Walk(fn) }

func (n *queryBlockNode) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	return WithEvalErrorHandling(ctx, n.body, func() (Value, error) {
		p := n.plan
		var vars strings.Builder
		vars.WriteString("{")
		for i, v := range p.vars {
			argScope := scope
			if v.field != nil {
				s, err := v.field.argScope(ctx, scope)
				if err != nil {
					return nil, err
				}
				argScope = s
			}
			val, err := EvalNode(ctx, argScope, v.node)
			if err != nil {
				return nil, err
			}
			js, err := encodeJSON(ctx, val, defaultJSONOptions)
			if err != nil {
				return nil, CreateEvalError(ctx, fmt.Errorf("GraphQL argument: %w", err), v.node)
			}
			if i > 0 {
				vars.WriteString(",")
			}
			fmt.Fprintf(&vars, `"v%d":%s`, i, js)
		}
		vars.WriteString("}")
		_, operation := p.operation()
		request, err := queryRequest(ctx, p.api, p.document, vars.String(), operation)
		if err != nil {
			return nil, err
		}
		q := NewObject(GraphQLQueryType)
		if p.mutation {
			q = NewObject(GraphQLMutationType)
		}
		str := func(s string) Value { return StringValue{Val: s} }
		q.Bind("api", str(p.api), PublicVisibility)
		q.Bind("document", str(p.document), PublicVisibility)
		q.Bind("variables", str(vars.String()), PublicVisibility)
		q.Bind("request", str(request), PublicVisibility)
		strs := hm.NonNullType{Type: StringType}
		q.Bind("decode", BuiltinFunction{
			Name: "decode",
			FnType: hm.NewFnType(NewRecordType("",
				Keyed[*hm.Scheme]{Key: "response", Value: hm.NewScheme(nil, strs)},
			), p.data),
			CallFn: func(ctx context.Context, _ ValueScope, args map[string]Value) (Value, error) {
				resp, _ := args["response"].(StringValue)
				data, err := queryResponseData(resp.Val)
				if err != nil {
					return nil, err
				}
				return n.decode(ctx, p.shape, data)
			},
		}, PublicVisibility)
		variables := vars.String()
		q.Bind(querySendMember, BuiltinFunction{
			Name:   querySendMember,
			FnType: hm.NewFnType(NewRecordType(""), strs),
			CallFn: func(ctx context.Context, _ ValueScope, _ map[string]Value) (Value, error) {
				client, err := n.client(ctx, scope)
				if err != nil {
					return nil, err
				}
				// One request, each time the member is called: nothing
				// here sends it again.
				resp, err := sendGraphQL(ctx, client, p.document, variables, operation)
				if err != nil {
					return nil, CreateEvalError(ctx, err, n.body)
				}
				return StringValue{Val: resp}, nil
			},
		}, PrivateVisibility)
		return q, nil
	})
}

// client finds the client of the import the block queries, through one of
// its root fields (for a mutation block, the fields of its Mutation), in
// the scope the block is evaluated in.
func (n *queryBlockNode) client(ctx context.Context, scope ValueScope) (graphql.Client, error) {
	p := n.plan
	what, _ := p.operation()
	// find reads name where the import binds it: in its namespace, or
	// else unqualified, in the scope.
	find := func(name string) (Value, error) {
		if ns, found, err := scope.Lookup(ctx, p.api); err == nil && found {
			if nsScope, ok := ns.(ValueScope); ok {
				if v, found := nsScope.LookupLocal(name); found {
					return v, nil
				}
			}
		}
		v, _, err := scope.Lookup(ctx, name)
		return v, err
	}
	var root Value
	var err error
	if p.mutation {
		// A mutation's root fields are its Mutation's.
		var mutation Value
		mutation, err = find("Mutation")
		if fields, ok := mutation.(ValueScope); ok {
			root, _ = fields.LookupLocal(p.rootName)
		}
	} else {
		root, err = find(p.rootName)
	}
	if err != nil {
		return nil, err
	}
	var client graphql.Client
	switch r := root.(type) {
	case GraphQLFunction:
		client = r.Client
	case GraphQLValue:
		client = r.Client
	default:
		return nil, fmt.Errorf("the GraphQL import %s isn't reachable here to send the %s", p.api, what)
	}
	if client == nil {
		// A schema alone, with no endpoint (dang.toml's schema = ...).
		return nil, fmt.Errorf("the GraphQL import %s has no endpoint to send the %s to", p.api, what)
	}
	return client, nil
}

// sendGraphQL sends a query or a mutation, the operation named operation
// of document, with client, in one request, returning the response as
// JSON: errors the server answered with included; failing to reach it is
// err.
func sendGraphQL(ctx context.Context, client graphql.Client, document, variables, operation string) (string, error) {
	var vars map[string]any
	dec := json.NewDecoder(strings.NewReader(variables))
	dec.UseNumber()
	if err := dec.Decode(&vars); err != nil {
		return "", fmt.Errorf("GraphQL variables: %w", err)
	}
	var data json.RawMessage
	resp := &graphql.Response{Data: &data}
	err := client.MakeRequest(ctx, &graphql.Request{Query: document, Variables: vars, OpName: operation}, resp)
	errs := resp.Errors
	if err != nil && len(errs) == 0 && !errors.As(err, &errs) {
		return "", err
	}
	if len(data) == 0 {
		data = json.RawMessage("null")
	}
	out, err := json.Marshal(queryResponse{Data: data, Errors: errs})
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// decode makes a shape's data of a response's data.
func (n *queryBlockNode) decode(ctx context.Context, s *queryShape, data map[string]any) (Value, error) {
	switch s.kind {
	case shapeRoot:
		return n.decodeRoot(ctx, s, data["f"+strconv.Itoa(s.root)])
	case shapeRecord:
		obj := NewObject(s.rec)
		for i, part := range s.parts {
			v, err := n.decode(ctx, part, data)
			if err != nil {
				return nil, err
			}
			obj.Bind(s.names[i], v, PublicVisibility)
		}
		return obj, nil
	}
	return nil, fmt.Errorf("unknown query shape %d", s.kind)
}

// decodeRoot makes a root field's data of its response, raw.
func (n *queryBlockNode) decodeRoot(ctx context.Context, s *queryShape, raw any) (Value, error) {
	p := n.plan
	for i, step := range s.steps() {
		switch {
		case raw != nil:
		case step.nonNull != "":
			return nil, CreateEvalError(ctx, materializeError(step.path, "null is not allowed for %s", step.nonNull), s.node)
		default:
			return NullValue{}, nil
		}
		raw = queryDig(raw, s.keys[i])
	}
	last := s.chain[len(s.chain)-1]
	path := s.path()
	err := gqlCheckNulls(raw, s.ref(), path)
	var v Value
	switch {
	case err != nil:
	case s.sel != nil && len(s.sel.InlineFragments) > 0:
		// A selection reaches into lists itself.
		v, err = s.sel.convertInlineFragmentResult(raw, p.schema, p.types, nil, path)
	case s.sel != nil:
		v, err = s.sel.convertGraphQLResultToModule(raw, s.sel.Fields, p.schema, last, p.types, nil, path)
	default:
		v, err = queryMapLists(raw, s.listed, path, func(raw any, path string) (Value, error) {
			if raw == nil {
				// Where its type allows it (see gqlCheckNulls).
				return NullValue{}, nil
			}
			return graphQLResultToValue(raw, last.TypeRef, "", p.schema, p.types, nil, path)
		})
	}
	if err != nil {
		return nil, CreateEvalError(ctx, err, s.node)
	}
	return v, nil
}

// queryDig reads key of a response's object, through lists.
func queryDig(v any, key string) any {
	switch x := v.(type) {
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = queryDig(e, key)
		}
		return out
	case map[string]any:
		return x[key]
	}
	return nil
}

// queryMapLists applies conv under depth levels of lists, raw being at path
// in the response.
func queryMapLists(raw any, depth int, path string, conv func(raw any, path string) (Value, error)) (Value, error) {
	if depth == 0 {
		return conv(raw, path)
	}
	if raw == nil {
		return NullValue{}, nil
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, materializeError(path, "expected array, got %s", decodedKind(raw))
	}
	vals := make([]Value, len(items))
	for i, item := range items {
		v, err := queryMapLists(item, depth-1, joinIndexPath(path, i), conv)
		if err != nil {
			return nil, err
		}
		vals[i] = v
	}
	return ListValue{Elements: vals}, nil
}

// queryResponse is a GraphQL response as a host answers a query command.
type queryResponse struct {
	Data   json.RawMessage `json:"data"`
	Errors gqlerror.List   `json:"errors,omitempty"`
}

// queryResponseData parses a response's data, raising its first GraphQL
// error.
func queryResponseData(response string) (map[string]any, error) {
	var res queryResponse
	if err := json.Unmarshal([]byte(response), &res); err != nil {
		return nil, fmt.Errorf("GraphQL response: %w", err)
	}
	if len(res.Errors) > 0 {
		return nil, res.Errors
	}
	dec := json.NewDecoder(bytes.NewReader(res.Data))
	dec.UseNumber()
	var data any
	if len(res.Data) > 0 {
		if err := dec.Decode(&data); err != nil {
			return nil, fmt.Errorf("GraphQL response data: %w", err)
		}
	}
	m, ok := data.(map[string]any)
	if !ok {
		return nil, errors.New("GraphQL response has no data")
	}
	return m, nil
}
