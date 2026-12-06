package dang

// GraphQL under the JS backend: a program compiled to JS never runs
// GraphQL. It is checked for the web target (see Target), where GraphQL
// describes queries: query blocks, written or implicit (see
// jsgen_query.go), whose queries its host sends. Anything else that would
// reach an import or select from a GraphQL object fails to compile, a
// backstop behind the checker. The data of a query's response comes back as
// Dang values by a spec of its selection's type, written here; schema enums
// and the classes of inline fragments' results are declared on use.

import (
	"errors"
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
func gqlRoot(file *jsFile, name string) (*jsGQL, *introspection.Field) {
	for _, imp := range file.impOrder {
		q := file.gql[imp]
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
func (g *jsGen) gqlEnum(file *jsFile, name string) *jsDecl {
	for _, imp := range file.impOrder {
		q := file.gql[imp]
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
func gqlMutationRoot(file *jsFile) *jsGQL {
	for _, imp := range file.impOrder {
		if q := file.gql[imp]; q != nil && q.schema != nil && q.schema.Mutation() != nil {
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

// selectsGraphQLJS reports whether s runs GraphQL: it selects a way into
// an import off the import (`Test.users`, `Test.Mutation`), or a field of
// a GraphQL object.
func (g *jsGen) selectsGraphQLJS(fn *jsFn, sc *jsScope, s *Select) bool {
	if sym, ok := unwrapGrouped(s.Receiver).(*Symbol); ok {
		if ref := g.resolve(fn, sc, sym.Name); ref.kind == refGQLNamespace {
			if s.Field.Name == "Mutation" || gqlFieldOf(ref.gql.schema, ref.gql.schema.QueryType.Name, s.Field.Name) != nil {
				return true
			}
		}
	}
	return gqlChainType(s.Receiver.GetInferredType()) != nil
}

// gqlInputType is the schema input type a callee of type t named name is
// the constructor of (`CreateUserInput`, `Test.CreateUserInput`), or nil.
// The caller says the name resolves to the import's, nothing of the code's.
func gqlInputType(t hm.Type, name string) *Type {
	ft := jsFnType(t)
	if ft == nil {
		return nil
	}
	in := namedType(ft.Ret(false))
	if in == nil || in.Kind != InputKind || in.SourceSchema == nil || in.Named != name {
		return nil
	}
	return in
}

// gqlInputNamespace reports whether recv is a GraphQL import's namespace,
// of which a member is a constructor of one of its input types.
func (g *jsGen) gqlInputNamespace(fn *jsFn, sc *jsScope, recv Node) bool {
	sym, ok := unwrapGrouped(recv).(*Symbol)
	return ok && g.resolve(fn, sc, sym.Name).kind == refGQLNamespace
}

// gqlInput builds an input object as the interpreter's constructor does: a
// record of the fields the call passes, in the input's order. A field left
// out is absent, so a query's variables leave it out, and one passed null is
// null.
func (g *jsGen) gqlInput(fn *jsFn, sc *jsScope, c *FunCall, in *Type) string {
	names := paramNames(jsFnType(c.Fun.GetInferredType()))
	slots := g.callArgSlots(fn, sc, c, names)
	var parts, floats []string
	for i, name := range names {
		if i >= len(slots) || slots[i] == "" {
			continue
		}
		parts = append(parts, jsPropName(name)+": "+slots[i])
		if kind := floatKind(memberType(in, name)); kind != "" {
			floats = append(floats, jsQuote(name)+": "+jsQuote(kind))
		}
	}
	rec := "{" + strings.Join(parts, ", ") + "}"
	if len(floats) > 0 {
		return "$floatFields(" + rec + ", {" + strings.Join(floats, ", ") + "})"
	}
	return rec
}

// inputFieldIndex is the position of field name in input's declaration.
func inputFieldIndex(input *Type, name string) int {
	i := 0
	for field := range input.Bindings(PublicVisibility) {
		if field == name {
			return i
		}
		i++
	}
	return i
}

// gqlInputRef is the name of an input type's constructor not called where
// it is written, read as t: auto-called (every field nullable), the empty
// input, or else a function value building one of what it is given. It is
// "" if name isn't one.
func gqlInputRef(t hm.Type, name string, called bool) string {
	if called {
		if in := namedType(t); in != nil && in.Kind == InputKind && in.SourceSchema != nil && in.Named == name {
			return "{}"
		}
		return ""
	}
	in := gqlInputType(t, name)
	if in == nil {
		return ""
	}
	var names, floats []string
	for _, name := range paramNames(jsFnType(t)) {
		names = append(names, jsQuote(name))
		if kind := floatKind(memberType(in, name)); kind != "" {
			floats = append(floats, jsQuote(name)+": "+jsQuote(kind))
		}
	}
	return "$input([" + strings.Join(names, ", ") + "], {" + strings.Join(floats, ", ") + "})"
}

// errGraphQLNotCompiled is GraphQL the JS backend was given to run.
var errGraphQLNotCompiled = errors.New("GraphQL the JS backend can't compile: compiled to JS, GraphQL is only ever a query a host sends (a GraphQL.Query, from a query block or a GraphQL expression on the web target), and this would have to run")

// gqlOutsideQueryBlock refuses GraphQL at n: compiled to JS, GraphQL is
// only the queries its query blocks describe (see jsgen_query.go), written
// or implicit, which a host sends. A backstop: a module is compiled as
// checked for the web target (see CompileJS), where every GraphQL
// expression is one or is refused by the checker, so nothing reaches here.
func (g *jsGen) gqlOutsideQueryBlock(n SourceLocatable) string {
	return g.failAt(n, "%s", errGraphQLNotCompiled)
}

// fragmentArgs returns the function and scope a selected field's arguments
// compile in: the selection's, or for a copy of a named fragment's field, the
// fragment's declaration's, where its names resolve (see spreadOrigin). JS
// names are lexical, and a fragment's declaration encloses where it can be
// spread, or is the top level of another file, whose names the bundle shares;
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
	file, ok := g.fragFiles[decl]
	if !ok {
		g.failAt(f, "fragment %s: its declaration wasn't compiled", decl.Name.Name)
		return fn, sc, nothing
	}
	if file == fn.file {
		return fn, newJSScope(nil), nothing
	}
	view := *fn
	view.mod, view.file = file.mod, file
	return &view, newJSScope(nil), func() {
		fn.temps = view.temps
		fn.catchReturn = view.catchReturn
		fn.usedBreak = view.usedBreak
		fn.pendingBreak = view.pendingBreak
	}
}

// gqlSelection refuses a {{ }} selection off a GraphQL receiver, a GraphQL
// object or an import, outside a query block.
func (g *jsGen) gqlSelection(fn *jsFn, sc *jsScope, o *ObjectSelection) (string, bool) {
	if sym, ok := unwrapGrouped(o.Receiver).(*Symbol); ok {
		if ref := g.resolve(fn, sc, sym.Name); ref.kind == refGQLNamespace || ref.kind == refGQLMutation {
			return g.gqlOutsideQueryBlock(o), true
		}
	}
	if selectsGraphQL(o.Receiver.GetInferredType()) {
		return g.gqlOutsideQueryBlock(o), true
	}
	return "", false
}

// gqlSelectionSet returns the spec of the data a query block's selection
// of fields and fragments off a value of typeName decodes to.
func (g *jsGen) gqlSelectionSet(n SourceLocatable, schema *introspection.Schema, typeName string, fields []*FieldSelection, frags []*InlineFragment) string {
	common, commonFloats := g.gqlFields(schema, typeName, fields)
	if len(frags) == 0 {
		if len(fields) == 0 {
			return g.failAt(n, "an empty selection")
		}
		return gqlRecSpec(common, commonFloats)
	}
	var cases []string
	for _, frag := range frags {
		if len(frag.Fields) == 0 {
			return g.failAt(frag, "a lazy inline fragment (... on %s without fields) on a GraphQL object is not supported by the JS backend yet: select its fields", frag.TypeName.Name)
		}
		name := frag.TypeName.Name
		if frag.Inferred != nil {
			name = canonicalModule(frag.Inferred).Origin().Named
		}
		own, floats := g.gqlFields(schema, name, frag.Fields)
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
func (g *jsGen) gqlFields(schema *introspection.Schema, typeName string, fields []*FieldSelection) (specs, floats []string) {
	for _, fs := range fields {
		key := fs.OutputKey()
		f := gqlFieldOf(schema, typeName, fs.Name)
		if f == nil {
			g.failAt(fs, "field %s not found on GraphQL type %s", fs.Name, typeName)
			continue
		}
		named := gqlNamed(f.TypeRef)
		var inner string
		switch {
		case fs.Selection != nil:
			inner = g.gqlSelectionSet(fs, schema, named, fs.Selection.Fields, fs.Selection.InlineFragments)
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

// gqlWrapSpec wraps a spec in the lists and non-nulls of a field's type.
func (g *jsGen) gqlWrapSpec(r *introspection.TypeRef, inner string) string {
	if r == nil {
		return inner
	}
	switch r.Kind {
	case introspection.TypeKindNonNull:
		return "[\"!\", " + g.gqlWrapSpec(r.OfType, inner) + ", " + jsQuote(gqlTypeString(r)) + "]"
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

