package dang

// GraphQL under the JS backend, for @async code (see jsgen_async.go): a
// block passed to Live's query, say. A GraphQL object is a $Chain (see the
// runtime's GraphQL section), the query reaching it; selecting a field of
// an object extends the chain, and a leaf field or a {{ }} selection runs
// it, awaiting the response, so only @async code may. Queries are written
// at runtime from the chain and the selection's text, which the compiler
// writes with the arguments' values spliced in (as pkg/querybuilder does),
// and the data comes back as Dang values by a spec of the selection's type.
//
// What isn't supported yet fails to compile: a GraphQL object leaving a
// query block, compared (probing a nullable object for null), or passed as
// an argument, @expectedType IDs read as objects, lazy inline fragments,
// and GraphQL in a block nested in @async code. Input object arguments are
// records, their null fields left out, as pkg/querybuilder leaves them.

import (
	"fmt"
	"sort"
	"strings"

	"github.com/vito/dang/v2/pkg/hm"
	"github.com/vito/dang/v2/pkg/introspection"
)

// jsGQL is a GraphQL import of a module.
type jsGQL struct {
	name   string
	schema *introspection.Schema
}

// schemaKey names a type of a schema, which jsgen emits a declaration of
// on use: an enum's values, or an object type's class, which fragments'
// results are instances of.
type schemaKey struct {
	schema *introspection.Schema
	name   string
}

// gqlRoot finds the import providing an unqualified root Query field.
func gqlRoot(m *jsModule, name string) (*jsGQL, *introspection.Field) {
	for _, imp := range m.impOrder {
		q := m.gql[imp]
		if q == nil || q.schema == nil {
			continue
		}
		if f := gqlFieldOf(q.schema, q.schema.QueryType.Name, name); f != nil {
			return q, f
		}
	}
	return nil, nil
}

// gqlEnum finds the import providing an unqualified enum type, as a value:
// the namespace of its values (`SearchType.ISSUE`).
func (g *jsGen) gqlEnum(m *jsModule, name string) *jsDecl {
	for _, imp := range m.impOrder {
		q := m.gql[imp]
		if q == nil || q.schema == nil {
			continue
		}
		if t := q.schema.Types.Get(name); t != nil && t.Kind == introspection.TypeKindEnum {
			return g.schemaTypeDecl(q.schema, name)
		}
	}
	return nil
}

// gqlMutationRoot finds the import providing an unqualified Mutation.
func gqlMutationRoot(m *jsModule) *jsGQL {
	for _, imp := range m.impOrder {
		if q := m.gql[imp]; q != nil && q.schema != nil && q.schema.Mutation() != nil {
			return q
		}
	}
	return nil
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

// gqlReceiver compiles n as the receiver of a GraphQL field: a chain, or
// an import's Mutation, returning its JS value, schema and type name.
func (g *jsGen) gqlReceiver(fn *jsFn, sc *jsScope, n Node) (string, *introspection.Schema, string, bool) {
	switch r := unwrapGrouped(n).(type) {
	case *Symbol:
		ref := g.resolve(fn, sc, r.Name)
		if ref.kind == refGQLMutation {
			return "$gq.root(" + jsQuote(ref.gql.name) + ", \"mutation\")", ref.gql.schema, ref.gql.schema.Mutation().Name, true
		}
	case *Select:
		if sym, ok := unwrapGrouped(r.Receiver).(*Symbol); ok && r.Field.Name == "Mutation" {
			if ref := g.resolve(fn, sc, sym.Name); ref.kind == refGQLNamespace && ref.gql.schema.Mutation() != nil {
				return "$gq.root(" + jsQuote(ref.gql.name) + ", \"mutation\")", ref.gql.schema, ref.gql.schema.Mutation().Name, true
			}
		}
	}
	tt := gqlChainType(n.GetInferredType())
	if tt == nil {
		return "", nil, "", false
	}
	return g.expr(fn, sc, n), tt.SourceSchema, tt.Named, true
}

// gqlNamespaceField reports the import a selection reaches a root field
// through, `Test.users`.
func (g *jsGen) gqlNamespaceField(fn *jsFn, sc *jsScope, s *Select) *jsGQL {
	sym, ok := unwrapGrouped(s.Receiver).(*Symbol)
	if !ok || s.Field.Name == "Mutation" {
		return nil
	}
	if ref := g.resolve(fn, sc, sym.Name); ref.kind == refGQLNamespace {
		return ref.gql
	}
	return nil
}

// gqlSelectField compiles s, a selection off a GraphQL receiver, with args
// if it is called, returning ok false if s isn't one.
func (g *jsGen) gqlSelectField(fn *jsFn, sc *jsScope, s *Select, args Record) (string, bool) {
	if q := g.gqlNamespaceField(fn, sc, s); q != nil {
		return g.gqlField(fn, sc, s, "$gq.root("+jsQuote(q.name)+", \"query\")", q.schema, q.schema.QueryType.Name, s.Field.Name, args), true
	}
	recv, schema, typeName, ok := g.gqlReceiver(fn, sc, s.Receiver)
	if !ok {
		return "", false
	}
	// A chain through a null object reveals it in its query's result.
	return g.gqlField(fn, sc, s, recv, schema, typeName, s.Field.Name, args), true
}

// gqlField compiles the field name of the GraphQL object recv, of the type
// typeName, called with args: a leaf runs the query, awaited; an object
// extends the chain.
func (g *jsGen) gqlField(fn *jsFn, sc *jsScope, n SourceLocatable, recv string, schema *introspection.Schema, typeName, name string, args Record) string {
	f := gqlFieldOf(schema, typeName, name)
	if f == nil {
		return g.failAt(n, "field %s not found on GraphQL type %s", name, typeName)
	}
	var b gqlText
	g.gqlFieldText(fn, sc, n, &b, f, name, args)
	text := b.js()
	named := gqlNamed(f.TypeRef)
	if nd, ok := n.(Node); ok && gqlIsLeaf(schema, named) {
		if tt := gqlChainType(nd.GetInferredType()); tt != nil {
			// @expectedType: an ID Dang reads as the object it names.
			return g.failAt(n, "%s is an ID that Dang reads as a %s (@expectedType), which the JS backend can't load yet", name, tt.Named)
		}
	}
	if gqlIsLeaf(schema, named) {
		if !fn.async {
			return g.gqlNotAsync(n)
		}
		spec := g.gqlWrapSpec(f.TypeRef, g.gqlLeafSpec(n, schema, named))
		return "(await $gq.leaf(" + recv + ", " + jsQuote(name) + ", " + text + ", " + spec + "))"
	}
	return "$gq.step(" + recv + ", " + jsQuote(name) + ", " + text + ")"
}

func (g *jsGen) gqlNotAsync(n SourceLocatable) string {
	return g.failAt(n, "GraphQL runs only in @async code under the JS backend: query it in a block passed to Live's query")
}

// fragmentArgs returns the function and scope a selected field's arguments
// compile in: the selection's, or for a copy of a named fragment's field, the
// fragment's declaration's, where its names resolve (see spreadOrigin). JS
// names are lexical, and a fragment's declaration encloses where it can be
// spread, or is another module's top level, whose names the bundle shares;
// so only resolution moves, and the code still goes in fn. done hands back
// what compiling the arguments changed of fn.
func (g *jsGen) fragmentArgs(fn *jsFn, sc *jsScope, f *FieldSelection) (afn *jsFn, asc *jsScope, done func()) {
	nothing := func() {}
	if f.origin == nil || len(f.Args) == 0 {
		return fn, sc, nothing
	}
	decl := f.origin.fragment
	if local, ok := g.fragScopes[decl]; ok {
		return fn, local, nothing
	}
	m, ok := g.fragMods[decl]
	if !ok {
		g.failAt(f, "fragment %s: its declaration wasn't compiled", decl.Name.Name)
		return fn, sc, nothing
	}
	if m == fn.mod {
		return fn, newJSScope(nil), nothing
	}
	view := *fn
	view.mod = m
	return &view, newJSScope(nil), func() {
		fn.temps = view.temps
		fn.catchReturn = view.catchReturn
		fn.usedBreak = view.usedBreak
		fn.pendingBreak = view.pendingBreak
	}
}

// gqlFieldText compiles a field with its arguments into b, as GraphQL text:
// `name(a: <value>)`, with alias `key: name(...)`.
func (g *jsGen) gqlFieldText(fn *jsFn, sc *jsScope, n SourceLocatable, b *gqlText, f *introspection.Field, alias string, args Record) {
	if alias != f.Name {
		b.lit(alias + ": ")
	}
	b.lit(f.Name)
	if len(args) == 0 {
		return
	}
	byName := map[string]Node{}
	for i, a := range args {
		key := a.Key
		if key == "" && a.Positional && i < len(f.Args) {
			key = f.Args[i].Name
		}
		if key == "" {
			g.failAt(n, "argument %d of %s has no parameter", i+1, f.Name)
			continue
		}
		byName[key] = a.Value
	}
	var names []string
	var nodes []Node
	for _, p := range f.Args {
		if v, ok := byName[p.Name]; ok {
			if tt := gqlChainType(v.GetInferredType()); tt != nil {
				// The interpreter passes its ID, querying for it.
				g.failAt(v, "a GraphQL %s as an argument isn't supported by the JS backend yet: pass its id, selected with .{{ }}", tt.Named)
				continue
			}
			names = append(names, p.Name)
			nodes = append(nodes, v)
		}
	}
	if len(nodes) == 0 {
		return
	}
	vals := g.exprs(fn, sc, nodes)
	b.lit("(")
	for i, name := range names {
		if i > 0 {
			b.lit(", ")
		}
		b.lit(name + ": ")
		b.expr("$gqLit(" + vals[i] + ")")
	}
	b.lit(")")
}

// gqlText builds GraphQL text as a JS expression: literal text and JS
// expressions evaluating to text, concatenated.
type gqlText struct {
	parts []string
	cur   strings.Builder
}

func (b *gqlText) lit(s string) { b.cur.WriteString(s) }

func (b *gqlText) expr(js string) {
	if b.cur.Len() > 0 {
		b.parts = append(b.parts, jsQuote(b.cur.String()))
		b.cur.Reset()
	}
	b.parts = append(b.parts, js)
}

func (b *gqlText) js() string {
	parts := b.parts
	if b.cur.Len() > 0 || len(parts) == 0 {
		parts = append(parts, jsQuote(b.cur.String()))
	}
	return strings.Join(parts, " + ")
}

// gqlSelection compiles a {{ }} selection off a GraphQL receiver: one
// query, awaited.
func (g *jsGen) gqlSelection(fn *jsFn, sc *jsScope, o *ObjectSelection) (string, bool) {
	recv, schema, typeName, ok := g.gqlReceiver(fn, sc, o.Receiver)
	if !ok {
		return "", false
	}
	if !fn.async {
		return g.gqlNotAsync(o), true
	}
	var b gqlText
	spec := g.gqlSelectionSet(fn, sc, o, &b, schema, typeName, o.Fields, o.InlineFragments)
	return "(await $gq.select(" + recv + ", " + b.js() + ", " + g.gqlConst(spec) + "))", true
}

// gqlSelectionSet compiles the fields and fragments selected off a value of
// typeName into b, returning the spec of their result.
func (g *jsGen) gqlSelectionSet(fn *jsFn, sc *jsScope, n SourceLocatable, b *gqlText, schema *introspection.Schema, typeName string, fields []*FieldSelection, frags []*InlineFragment) string {
	common, commonFloats := g.gqlFields(fn, sc, b, schema, typeName, fields)
	if len(frags) == 0 {
		if len(fields) == 0 {
			return g.failAt(n, "an empty selection")
		}
		return gqlRecSpec(common, commonFloats)
	}
	if len(fields) > 0 {
		b.lit(" ")
	}
	b.lit("__typename")
	var cases []string
	for _, frag := range frags {
		if len(frag.Fields) == 0 {
			return g.failAt(frag, "a lazy inline fragment (... on %s without fields) on a GraphQL object is not supported by the JS backend yet: select its fields", frag.TypeName.Name)
		}
		name := frag.TypeName.Name
		if frag.Inferred != nil {
			name = canonicalModule(frag.Inferred).Origin().Named
		}
		b.lit(" ... on " + name + " { ")
		own, floats := g.gqlFields(fn, sc, b, schema, name, frag.Fields)
		b.lit(" }")
		specs := append(append([]string{}, common...), own...)
		floats = append(append([]string{}, commonFloats...), floats...)
		var keys []string
		for _, f := range append(append([]*FieldSelection{}, fields...), frag.Fields...) {
			keys = append(keys, jsQuote(f.OutputKey()))
		}
		concrete := []string{name}
		if t := schema.Types.Get(name); t != nil && t.Kind != introspection.TypeKindObject {
			concrete = nil
			for _, p := range t.PossibleTypes {
				concrete = append(concrete, p.Name)
			}
		}
		for _, c := range concrete {
			d := g.schemaTypeDecl(schema, c)
			if d == nil {
				return g.failAt(frag, "inline fragment on %s: no such object type", c)
			}
			g.use(d)
			cls := fmt.Sprintf("$F%d", len(g.frags))
			g.frags = append(g.frags, fmt.Sprintf("const %s = $fragment(%s, [%s], {%s});\n", cls, d.js, strings.Join(keys, ", "), strings.Join(floats, ", ")))
			cases = append(cases, jsQuote(c)+": ["+cls+", ["+strings.Join(specs, ", ")+"]]")
		}
	}
	return "[\"u\", {" + strings.Join(cases, ", ") + "}, [" + strings.Join(common, ", ") + "], " + gqlFloats(commonFloats) + "]"
}

// gqlFields compiles fields selected off a value of typeName into b,
// returning each one's [key, spec] and the float markers of their record.
func (g *jsGen) gqlFields(fn *jsFn, sc *jsScope, b *gqlText, schema *introspection.Schema, typeName string, fields []*FieldSelection) (specs, floats []string) {
	for i, fs := range fields {
		if i > 0 {
			b.lit(" ")
		}
		key := fs.OutputKey()
		f := gqlFieldOf(schema, typeName, fs.Name)
		if f == nil {
			g.failAt(fs, "field %s not found on GraphQL type %s", fs.Name, typeName)
			continue
		}
		afn, asc, done := g.fragmentArgs(fn, sc, fs)
		g.gqlFieldText(afn, asc, fs, b, f, key, fs.Args)
		done()
		named := gqlNamed(f.TypeRef)
		var inner string
		switch {
		case fs.Selection != nil:
			b.lit(" { ")
			inner = g.gqlSelectionSet(fn, sc, fs, b, schema, named, fs.Selection.Fields, fs.Selection.InlineFragments)
			b.lit(" }")
		case gqlIsLeaf(schema, named) && gqlChainType(fs.GetInferredType()) != nil:
			inner = g.failAt(fs, "%s is an ID that Dang reads as a %s (@expectedType), which the JS backend can't load yet", key, gqlChainType(fs.GetInferredType()).Named)
		case gqlIsLeaf(schema, named):
			inner = g.gqlLeafSpec(fs, schema, named)
		default:
			inner = g.failAt(fs, "%s is a GraphQL object: select its fields, %s.{{ ... }}, as a query's result is data under the JS backend", key, key)
		}
		specs = append(specs, "["+jsQuote(key)+", "+g.gqlWrapSpec(f.TypeRef, inner)+"]")
		switch {
		case named == "Float" && !gqlIsListRef(f.TypeRef):
			floats = append(floats, jsQuote(key)+": \"f\"")
		case named == "Float":
			floats = append(floats, jsQuote(key)+": \"F\"")
		}
	}
	return specs, floats
}

func gqlIsListRef(r *introspection.TypeRef) bool {
	for ; r != nil; r = r.OfType {
		if r.Kind == introspection.TypeKindList {
			return true
		}
	}
	return false
}

func gqlFloats(floats []string) string {
	if len(floats) == 0 {
		return "null"
	}
	return "{" + strings.Join(floats, ", ") + "}"
}

func gqlRecSpec(fields, floats []string) string {
	return "[\"r\", [" + strings.Join(fields, ", ") + "], " + gqlFloats(floats) + "]"
}

// gqlWrapSpec wraps a spec in the lists of a field's type.
func (g *jsGen) gqlWrapSpec(r *introspection.TypeRef, inner string) string {
	if r == nil {
		return inner
	}
	switch r.Kind {
	case introspection.TypeKindNonNull:
		return g.gqlWrapSpec(r.OfType, inner)
	case introspection.TypeKindList:
		return "[\"l\", " + g.gqlWrapSpec(r.OfType, inner) + "]"
	}
	return inner
}

// gqlLeafSpec is the spec of a scalar or enum named name.
func (g *jsGen) gqlLeafSpec(n SourceLocatable, schema *introspection.Schema, name string) string {
	switch name {
	case "Int":
		return `"i"`
	case "Float":
		return `"f"`
	case "String", "ID":
		return `"s"`
	case "Boolean":
		return `"b"`
	}
	t := schema.Types.Get(name)
	if t != nil && t.Kind == introspection.TypeKindEnum {
		d := g.schemaTypeDecl(schema, name)
		g.use(d)
		return "[\"e\", " + d.js + "]"
	}
	// A custom scalar is a string; one whose values aren't keeps their JSON.
	return `"j"`
}

// gqlConst hoists a spec to a constant, built once.
func (g *jsGen) gqlConst(spec string) string {
	name := fmt.Sprintf("$Q%d", len(g.frags))
	g.frags = append(g.frags, "const "+name+" = "+spec+";\n")
	return name
}

// schemaTypeDecl is the declaration of a schema's enum or object type,
// emitted on use: the enum's values, or the class of the type's fragments.
func (g *jsGen) schemaTypeDecl(schema *introspection.Schema, name string) *jsDecl {
	key := schemaKey{schema, name}
	if d, ok := g.schemaDecls[key]; ok {
		return d
	}
	t := schema.Types.Get(name)
	if t == nil {
		return nil
	}
	idx, ok := g.schemaIDs[schema]
	if !ok {
		idx = len(g.schemaIDs)
		g.schemaIDs[schema] = idx
	}
	d := &jsDecl{name: name, js: fmt.Sprintf("s%d$%s", idx, name), schemaType: t}
	switch t.Kind {
	case introspection.TypeKindEnum:
		d.kind = jsDeclSchemaEnum
	case introspection.TypeKindObject:
		d.kind = jsDeclSchemaClass
	default:
		return nil
	}
	g.schemaDecls[key] = d
	return d
}

func (g *jsGen) emitSchemaDecl(d *jsDecl) string {
	t := d.schemaType
	if d.kind == jsDeclSchemaEnum {
		var names []string
		for _, v := range t.EnumValues {
			names = append(names, jsQuote(v.Name))
		}
		return fmt.Sprintf("const %s = $enum(%s, [%s]);\n", d.js, jsQuote(t.Name), strings.Join(names, ", "))
	}
	return fmt.Sprintf("class %s {}\n$meta(%s, %s, [], []);\n", d.js, d.js, jsQuote(t.Name))
}

// schemaTypeTest tests subject against a schema's interface or union:
// whether it's one of the object types that may be one.
func (g *jsGen) schemaTypeTest(subject string, tt *Type) (string, bool) {
	schema := tt.SourceSchema
	t := schema.Types.Get(canonicalModule(tt).Origin().Named)
	if t == nil || (t.Kind != introspection.TypeKindInterface && t.Kind != introspection.TypeKindUnion) {
		return "", false
	}
	var names []string
	for _, p := range t.PossibleTypes {
		names = append(names, p.Name)
	}
	sort.Strings(names)
	var tests []string
	for _, name := range names {
		if d := g.schemaTypeDecl(schema, name); d != nil {
			g.use(d)
			tests = append(tests, "("+subject+" instanceof "+d.js+")")
		}
	}
	if len(tests) == 0 {
		return "false", true
	}
	return "(" + strings.Join(tests, " || ") + ")", true
}

// plainQuery reports whether n only queries: a root Query field, or a field
// or selection off a chain of one, whatever its arguments. A mutation or a
// call of other code isn't.
func (g *jsGen) plainQuery(fn *jsFn, sc *jsScope, n Node) bool {
	switch e := unwrapGrouped(n).(type) {
	case *Coerce:
		return g.plainQuery(fn, sc, e.Expr)
	case *ObjectSelection:
		return g.plainQuery(fn, sc, e.Receiver)
	case *Symbol:
		return g.resolve(fn, sc, e.Name).kind == refGQLRoot
	case *FunCall:
		if e.BlockArg != nil {
			return false
		}
		switch f := unwrapGrouped(e.Fun).(type) {
		case *Symbol:
			return g.resolve(fn, sc, f.Name).kind == refGQLRoot
		case *Select:
			return g.plainQuery(fn, sc, f)
		}
	case *Select:
		if e.Field.Name == "Mutation" {
			return false
		}
		if g.gqlNamespaceField(fn, sc, e) != nil {
			return true
		}
		return gqlChainType(e.Receiver.GetInferredType()) != nil && g.plainQuery(fn, sc, e.Receiver)
	}
	return false
}

// parallelRecord compiles a record literal in @async code whose fields are
// independent queries (see plainQuery), each in an async function of its
// own, awaited together: the queries go at once.
func (g *jsGen) parallelRecord(fn *jsFn, sc *jsScope, o *ObjectLiteral) (string, bool) {
	if !fn.async || len(o.Fields) < 2 {
		return "", false
	}
	names := map[string]bool{}
	for _, f := range o.Fields {
		if f.funDecl() != nil || f.Value == nil || !g.plainQuery(fn, sc, f.Value) {
			// Other code runs in order, as the interpreter's writes
			// (mutations) would.
			return "", false
		}
		names[f.Name.Name] = true
	}
	for _, f := range o.Fields {
		for _, ref := range f.Value.ReferencedSymbols() {
			// A field's own name refers outward; a sibling's is a
			// dependency.
			if names[ref] && ref != f.Name.Name {
				return "", false
			}
		}
	}
	var tasks, temps []string
	for _, f := range o.Fields {
		ffn := g.newFn(fn, fn.mod, true)
		ffn.async = true
		g.functionBody(ffn, newJSScope(sc), f.Value)
		tasks = append(tasks, "("+arrow(nil, ffn)+")()")
		temps = append(temps, fn.temp())
	}
	// Every query is awaited, then the first field's error raised, as the
	// interpreter raises the lowest-index one.
	fn.emit("[" + strings.Join(temps, ", ") + "] = await $gqAll([" + strings.Join(tasks, ", ") + "]);")
	var parts, floats []string
	for i, f := range o.Fields {
		parts = append(parts, jsPropName(f.Name.Name)+": "+temps[i])
		if kind := floatKind(memberType(o.Mod, f.Name.Name)); kind != "" {
			floats = append(floats, jsQuote(f.Name.Name)+": "+jsQuote(kind))
		}
	}
	rec := "{" + strings.Join(parts, ", ") + "}"
	if len(floats) > 0 {
		return "$floatFields(" + rec + ", {" + strings.Join(floats, ", ") + "})", true
	}
	return rec, true
}
