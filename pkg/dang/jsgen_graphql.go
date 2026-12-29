package dang

// GraphQL under the JS backend: a program compiled to JS never runs
// GraphQL. Its GraphQL is what its query blocks describe (see
// jsgen_query.go), whose queries its host sends. Anything else that would
// reach an import or select from a GraphQL object fails to compile. The data
// of a query's response comes back as Dang values by a spec of its
// selection's type, written here; schema enums and the classes of inline
// fragments' results are declared on use.

import (
	"errors"
	"fmt"
	"slices"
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

// importedSchema is the schema of the GraphQL import n: the one its types are
// made of, which imports by one name of schemas that are the same share,
// whichever files each was read from (see schemaModuleKey).
func importedSchema(n *ImportDecl) *introspection.Schema {
	if n.schema != nil {
		if query, ok := n.inferred.NamedType(n.schema.QueryType.Name); ok {
			if t, ok := query.(*Type); ok && t.SourceSchema != nil {
				return t.SourceSchema
			}
		}
	}
	return n.schema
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
		if d := g.schemaEnum(q.schema, name); d != nil {
			return d
		}
	}
	return nil
}

// schemaEnum is the declaration of a schema's enum named name, if it has one.
func (g *jsGen) schemaEnum(schema *introspection.Schema, name string) *jsDecl {
	if t := schema.Types.Get(name); t != nil && t.Kind == introspection.TypeKindEnum {
		return g.schemaTypeDecl(schema, name)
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
	var parts, passed []string
	for i, name := range names {
		if i >= len(slots) || slots[i] == "" {
			continue
		}
		parts = append(parts, jsPropName(name)+": "+slots[i])
		passed = append(passed, name)
	}
	rec := "{" + strings.Join(parts, ", ") + "}"
	if shapes := g.fieldShapes(nil, passed, func(name string) hm.Type { return memberType(in, name) }); shapes != "" {
		return "$floatFields(" + rec + ", " + shapes + ")"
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
func (g *jsGen) gqlInputRef(t hm.Type, name string, called bool) string {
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
	var names []string
	for _, name := range paramNames(jsFnType(t)) {
		names = append(names, jsQuote(name))
	}
	shapes := g.fieldShapes(nil, paramNames(jsFnType(t)), func(name string) hm.Type { return memberType(in, name) })
	if shapes == "" {
		shapes = "{}"
	}
	return "$input([" + strings.Join(names, ", ") + "], " + shapes + ")"
}

// errGraphQLNotCompiled is GraphQL the JS backend was given to run.
var errGraphQLNotCompiled = errors.New("GraphQL the JS backend can't compile: compiled to JS, GraphQL is only ever a query a host sends (a GraphQL.Query, from a query block), and this would have to run")

// gqlOutsideQueryBlock refuses GraphQL at n: compiled to JS, GraphQL is
// only the queries its query blocks describe (see jsgen_query.go), which a
// host sends.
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
// sel off a value of typeName decodes to.
func (g *jsGen) gqlSelectionSet(n SourceLocatable, schema *introspection.Schema, typeName string, sel *ObjectSelection) string {
	fields, frags := sel.Fields, sel.InlineFragments
	common, commonFloats := g.gqlFields(schema, typeName, sel.Inferred, fields)
	if len(frags) == 0 {
		if len(fields) == 0 {
			return g.failAt(n, "an empty selection")
		}
		return "[\"r\", [" + strings.Join(common, ", ") + "], " + gqlFloats(commonFloats) + g.gqlRecords(sel.Inferred) + "]"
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
		own, floats := g.gqlFields(schema, name, frag.Inferred, frag.Fields)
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

// gqlFields compiles fields selected off a value of typeName into rec's,
// returning each one's [key, spec] and the float markers of their record.
func (g *jsGen) gqlFields(schema *introspection.Schema, typeName string, rec *Type, fields []*FieldSelection) (specs, floats []string) {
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
			inner = g.gqlSelectionSet(fs, schema, named, fs.Selection)
		case gqlIsLeaf(schema, named) && gqlChainType(fs.GetInferredType()) != nil:
			inner = g.failAt(fs, "%s is an ID that Dang reads as a %s (@expectedType), which the JS backend can't load yet", key, gqlChainType(fs.GetInferredType()).Named)
		case gqlIsLeaf(schema, named):
			inner = g.gqlLeafSpec(fs, schema, named)
		default:
			inner = g.failAt(fs, "%s is a GraphQL object: select its fields, %s.{{ ... }}, as a query's result is data under the JS backend", key, key)
		}
		specs = append(specs, "["+jsQuote(key)+", "+g.gqlWrapSpec(f.TypeRef, inner, memberType(rec, key))+"]")
		if named == "Float" {
			floats = append(floats, jsQuote(key)+": "+gqlFloatShape(f.TypeRef))
		}
	}
	return specs, floats
}

// gqlFloatShape is the display shape (see dispShape) of a Float field's
// values, through the lists of its type: [[Float!]!]! is ["l", ["l", "f"]].
func gqlFloatShape(r *introspection.TypeRef) string {
	switch {
	case r == nil:
		return `"f"`
	case r.Kind == introspection.TypeKindNonNull:
		return gqlFloatShape(r.OfType)
	case r.Kind == introspection.TypeKindList:
		return `["l", ` + gqlFloatShape(r.OfType) + `]`
	}
	return `"f"`
}

func gqlFloats(floats []string) string {
	if len(floats) == 0 {
		return "null"
	}
	return "{" + strings.Join(floats, ", ") + "}"
}

// gqlRecords is the last part of the spec of a list or record: the type t it
// records, in a program whose patterns ask.
func (g *jsGen) gqlRecords(t hm.Type) string {
	if t = unwrapNonNull(t); !g.recordTypes || !recordsType(t) {
		return ""
	}
	return ", " + g.typeConst(t)
}

// gqlWrapSpec wraps a spec in the lists and non-nulls of a field's type, whose
// data is of type t.
func (g *jsGen) gqlWrapSpec(r *introspection.TypeRef, inner string, t hm.Type) string {
	if r == nil {
		return inner
	}
	switch r.Kind {
	case introspection.TypeKindNonNull:
		return "[\"!\", " + g.gqlWrapSpec(r.OfType, inner, t) + ", " + jsQuote(gqlTypeString(r)) + "]"
	case introspection.TypeKindList:
		elem, _ := ListElem(unwrapNonNull(t))
		return "[\"l\", " + g.gqlWrapSpec(r.OfType, inner, elem) + g.gqlRecords(t) + "]"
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

// sendsScalars reports whether data of type t, to be encoded, may have a
// GraphQL scalar in it, whose value may be other than the string it is here
// (see $sent in js/runtime.js), and notes that the program sends some.
func (g *jsGen) sendsScalars(t hm.Type) bool {
	seen := map[*Type]bool{}
	var holds func(hm.Type) bool
	holds = func(t hm.Type) bool {
		if t == nil {
			return true
		}
		switch v := unwrapNonNull(hm.ResolveWeak(t)).(type) {
		case hm.TypeVariable, hm.NullableTypeVariable:
			return true
		case *hm.UnionType:
			return slices.ContainsFunc(v.Options, holds)
		case *Type:
			if seen[v] {
				return false
			}
			seen[v] = true
			switch v.Kind {
			case ScalarKind:
				return holdsAnyData(v)
			case InterfaceKind, UnionKind:
				return true
			}
			if elem, ok := collectionElem(v); ok {
				return holds(elem)
			}
			for _, scheme := range v.Bindings(PublicVisibility) {
				if ft, mono := scheme.Type(); mono && fnTypeOf(ft) == nil && holds(ft) {
					return true
				}
			}
		}
		return false
	}
	// Without a GraphQL import no value is one.
	if !g.importsGQL || !holds(t) {
		return false
	}
	g.sends = true
	return true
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
