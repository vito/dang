package dang

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/vito/dang/v2/pkg/hm"
)

// The JS backend's side of the codecs: the builtin namespaces (JSON, Random,
// UUID, Regexp's statics), and materializing Decoded data where a Coerce
// gives it a type. Materialization is the runtime's ($mat in js/runtime.js),
// driven by a descriptor of the target type: an entry of the program's $D
// table, built here once per type.

// coerce compiles a Coerce: data reaching a typed boundary.
func (g *jsGen) coerce(fn *jsFn, sc *jsScope, c *Coerce, auto bool) string {
	if c.handoff != nil {
		g.keepRef(c.Expr)
	}
	v := g.exprAuto(fn, sc, c.Expr, auto)
	if c.handoff != nil {
		kept := g.kept
		g.keep, g.kept = nil, nil
		v = g.handOff(sc, c, v, kept)
	}
	if !coerceAtRuntime(c) {
		// Anything else is a String becoming a custom scalar, if anything.
		v = g.materializeAt(fn, c, v, staticType(c.Expr), c.Target, c.Path)
		return g.retyped(sc, c, v, c.Target)
	}
	return g.matJS(sc, v, g.typeDescAt(c, c.Target), c.Path)
}

// matJS materializes v as descriptor id at path. Local types the descriptor
// reaches decode through the factories of the evaluation sc sees (see
// objectDesc), which $withLocal sets for the duration.
func (g *jsGen) matJS(sc *jsScope, v string, id int, path string) string {
	mat := fmt.Sprintf("$mat(%s, %d, %s)", v, id, jsQuote(path))
	if ctors := sc.localCtors(g.descLocals(id)); len(ctors) > 0 {
		mat = fmt.Sprintf("$withLocal([%s], () => %s)", strings.Join(ctors, ", "), mat)
	}
	return mat
}

// coerceAtRuntime reports whether a Coerce converts at runtime here: when
// Decoded data flows into another type, or a String into an enum.
func coerceAtRuntime(c *Coerce) bool {
	if c.Target == nil || c.ConvertScalars {
		return false
	}
	src := staticType(c.Expr)
	if src == nil {
		// `??`, `if` and `case` record no type of their own: look at what
		// their branches give.
		return branchesHoldDecoded(c.Expr) && !isDecodedType(c.Target)
	}
	if holdsDecoded(src) {
		return !keepsDecoded(src, c.Target, true)
	}
	return stringIntoEnum(src, c.Target)
}

// keepsDecoded reports whether materializing src as dst converts nothing:
// both hold Decoded at the same places, through lists and maps. At the top,
// nullability is the type checker's. Inside, nullability must match: a null
// element going where a non-null one goes would raise, and Decoded data
// holding null going where a nullable Decoded goes becomes null.
func keepsDecoded(src, dst hm.Type, top bool) bool {
	src, dst = hm.ResolveWeak(src), hm.ResolveWeak(dst)
	if !top && isNonNull(dst) != isNonNull(src) {
		return false
	}
	if !top && !isNonNull(dst) && isDecodedType(dst) {
		return false
	}
	if top && !isDecodedType(src) {
		switch baseType(dst).(type) {
		case hm.TypeVariable, hm.NullableTypeVariable:
			// A list or map handed to a type variable stays as it is.
			return true
		}
	}
	if _, ok := baseType(dst).(DecodedType); ok {
		_, ok := baseType(src).(DecodedType)
		return ok
	}
	if se, de, ok := collectionElems(baseType(src), baseType(dst)); ok {
		return keepsDecoded(se, de, false)
	}
	return false
}

// branchesHoldDecoded reports whether a value n gives may be Decoded data,
// looking through the branches of `??`, `if`, `case` and blocks.
func branchesHoldDecoded(n Node) bool {
	if rv := reflect.ValueOf(n); n == nil || rv.Kind() == reflect.Pointer && rv.IsNil() {
		return false
	}
	switch v := n.(type) {
	case *Grouped:
		return branchesHoldDecoded(v.Expr)
	case *Default:
		return branchesHoldDecoded(v.Left) || branchesHoldDecoded(v.Right)
	case *Conditional:
		return branchesHoldDecoded(v.Then) || branchesHoldDecoded(v.Else)
	case *Case:
		for _, clause := range v.Clauses {
			if branchesHoldDecoded(clause.Expr) {
				return true
			}
		}
		return false
	case *Block:
		if len(v.Forms) == 0 {
			return false
		}
		return branchesHoldDecoded(v.Forms[len(v.Forms)-1])
	}
	if t := n.GetInferredType(); t != nil {
		return holdsDecoded(t)
	}
	return false
}

// mayBeDecoded reports whether t is Decoded or Decoded!, or a type variable,
// which may stand for one.
func mayBeDecoded(t hm.Type) bool {
	_, isVar := typeVarOf(t)
	return isVar || isDecodedType(t)
}

// isDecodedType reports whether t is Decoded or Decoded!.
func isDecodedType(t hm.Type) bool {
	_, ok := baseType(t).(DecodedType)
	return ok
}

// holdsDecoded is containsDecoded through weak types.
func holdsDecoded(t hm.Type) bool {
	switch v := hm.ResolveWeak(t).(type) {
	case DecodedType:
		return true
	case hm.NonNullType:
		return holdsDecoded(v.Type)
	case *Type:
		if elem, ok := collectionElem(v); ok {
			return holdsDecoded(elem)
		}
	}
	return containsDecoded(hm.ResolveWeak(t))
}

// stringIntoEnum reports whether src holds Strings where dst holds enum
// values, through lists and maps.
func stringIntoEnum(src, dst hm.Type) bool {
	src, dst = baseType(src), baseType(dst)
	if se, de, ok := collectionElems(src, dst); ok {
		return stringIntoEnum(se, de)
	}
	d, ok := dst.(*Type)
	return ok && src == StringType && d.Kind == EnumKind
}

// typeDescAt is typeDesc for code at n, which an error building the
// descriptor names.
func (g *jsGen) typeDescAt(n SourceLocatable, t hm.Type) int {
	saved := g.descAt
	g.descAt = n
	defer func() { g.descAt = saved }()
	return g.typeDesc(t)
}

// typeDesc returns the index in $D of the descriptor of t, building it (and
// those of the types it holds) the first time.
func (g *jsGen) typeDesc(t hm.Type) int {
	key := descKey(t)
	id, ok := g.descIDs[key]
	if !ok {
		if g.descIDs == nil {
			g.descIDs = map[string]int{}
		}
		id = len(g.descs)
		g.descIDs[key] = id
		g.descTypes = append(g.descTypes, hm.ResolveWeak(t))
		// Reserved before it's built, so a recursive type refers to
		// itself.
		g.descs = append(g.descs, "")
		g.descDeps = append(g.descDeps, nil)
		g.descLocal = append(g.descLocal, nil)
	}
	if n := len(g.descBuilding); n > 0 {
		parent := g.descBuilding[n-1]
		g.descDeps[parent] = append(g.descDeps[parent], id)
	}
	if !ok {
		g.descBuilding = append(g.descBuilding, id)
		g.descs[id] = g.buildDesc(t)
		g.descBuilding = g.descBuilding[:len(g.descBuilding)-1]
	}
	return id
}

// descLocals lists the local types whose factories materializing as
// descriptor id may call: those it reaches.
func (g *jsGen) descLocals(id int) map[*jsDecl]bool {
	var locals map[*jsDecl]bool
	seen := map[int]bool{}
	var walk func(int)
	walk = func(i int) {
		if seen[i] {
			return
		}
		seen[i] = true
		if d := g.descLocal[i]; d != nil {
			if locals == nil {
				locals = map[*jsDecl]bool{}
			}
			locals[d] = true
		}
		for _, dep := range g.descDeps[i] {
			walk(dep)
		}
	}
	walk(id)
	return locals
}

// descKey is the key of t's descriptor. It has the addresses of the types t is
// made of, so it says nothing once t is gone: whoever keeps one keeps t too
// (see jsGen.descTypes).
func descKey(t hm.Type) string {
	switch tt := hm.ResolveWeak(t).(type) {
	case nil, hm.TypeVariable, hm.NullableTypeVariable:
		return "a"
	case hm.NonNullType:
		return "!" + descKey(tt.Type)
	case GraphQLListType:
		return "[" + descKey(tt.Type) + "]"
	case DecodedType:
		return "D"
	case *Type:
		if elem, ok := ListElem(tt); ok {
			return "[" + descKey(elem) + "]"
		}
		if val, ok := MapElem(tt); ok {
			return "M[" + descKey(val) + "]"
		}
		return fmt.Sprintf("T%p", tt)
	case *hm.UnionType:
		return fmt.Sprintf("U%p", tt)
	default:
		return fmt.Sprintf("%T:%s", tt, tt)
	}
}

func (g *jsGen) buildDesc(t hm.Type) string {
	switch tt := hm.ResolveWeak(t).(type) {
	case nil, hm.TypeVariable, hm.NullableTypeVariable:
		return `{k: "tv"}`
	case DecodedType:
		return `{k: "dec"}`
	case hm.NonNullType:
		return fmt.Sprintf(`{k: "nn", t: %d, nm: %s}`, g.typeDesc(tt.Type), jsQuote(tt.Name()))
	case GraphQLListType:
		return fmt.Sprintf(`{k: "list", t: %d%s}`, g.typeDesc(tt.Type), g.descType(t))
	case *hm.UnionType:
		opts := make([]string, len(tt.Options))
		for i, o := range tt.Options {
			opts[i] = fmt.Sprint(g.typeDesc(o))
		}
		return fmt.Sprintf(`{k: "union", o: [%s], nm: %s}`, strings.Join(opts, ", "), jsQuote(tt.Name()))
	case *Type:
		if elem, ok := ListElem(tt); ok {
			return fmt.Sprintf(`{k: "list", t: %d%s}`, g.typeDesc(elem), g.descType(tt))
		}
		if val, ok := MapElem(tt); ok {
			return fmt.Sprintf(`{k: "map", t: %d%s}`, g.typeDesc(val), g.descType(tt))
		}
		return g.namedDesc(tt)
	case *hm.FunctionType:
		// No data is a function, nor null one that must be there.
		name := jsQuote(tt.Name())
		none := len(g.descs)
		g.descs = append(g.descs, fmt.Sprintf(`{k: "none", nm: %s}`, name))
		g.descDeps = append(g.descDeps, nil)
		g.descLocal = append(g.descLocal, nil)
		return fmt.Sprintf(`{k: "nn", t: %d, nm: %s}`, none, name)
	default:
		return fmt.Sprintf(`{k: "none", nm: %s}`, jsQuote(fmt.Sprint(tt)))
	}
}

func (g *jsGen) namedDesc(t *Type) string {
	none := fmt.Sprintf(`{k: "none", nm: %s}`, jsQuote(t.Name()))
	switch t {
	case StringType:
		return `{k: "str"}`
	case IntType:
		return `{k: "int"}`
	case FloatType:
		return `{k: "float"}`
	case BooleanType:
		return `{k: "bool"}`
	}
	switch t.Kind {
	case EnumKind:
		ref, ok := g.typeRef(t)
		if !ok {
			return none
		}
		return fmt.Sprintf(`{k: "enum", e: %s, nm: %s}`, ref, jsQuote(t.Name()))
	case ScalarKind:
		hook := g.scalarHook(g.descAt, t)
		if hook == "" {
			hook = "null"
		}
		data := ""
		if holdsAnyData(t) {
			data = ", any: true"
		}
		return fmt.Sprintf(`{k: "scalar", nm: %s, h: %s%s}`, jsQuote(t.Name()), hook, data)
	case InputKind:
		return g.inputDesc(t)
	case ObjectKind:
		if t.Named == "" {
			return g.recordDesc(t)
		}
		return g.objectDesc(t, none)
	}
	return none
}

// inputDesc describes a GraphQL input object, a record of its constructor's
// parameters in the input's order.
func (g *jsGen) inputDesc(t *Type) string {
	var fields, names []string
	for name := range t.Bindings(PublicVisibility) {
		fields = append(fields, fmt.Sprintf("[%s, %d]", jsQuote(name), g.typeDesc(memberType(t, name))))
		names = append(names, name)
	}
	return fmt.Sprintf(`{k: "rec", nm: %s, f: [%s], fl: %s}`, jsQuote(t.Name()), strings.Join(fields, ", "), g.inputShapes(t, names))
}

func (g *jsGen) recordDesc(t *Type) string {
	var fields, names []string
	types := map[string]hm.Type{}
	// Fields in the order the type declares them, which is how the record
	// displays and encodes (see objectBindings), not AsRecord's.
	byName := map[string]Keyed[*hm.Scheme]{}
	for _, f := range t.AsRecord().Fields {
		byName[f.Key] = f
	}
	var ordered []Keyed[*hm.Scheme]
	for name := range t.Bindings(PrivateVisibility) {
		if f, ok := byName[name]; ok {
			ordered = append(ordered, f)
			delete(byName, name)
		}
	}
	for _, f := range t.AsRecord().Fields {
		if _, left := byName[f.Key]; left {
			ordered = append(ordered, f)
		}
	}
	for _, f := range ordered {
		ft, mono := f.Value.Type()
		if !mono {
			continue
		}
		if f.Key == protoName {
			g.failAt(g.descAt, "decoding a field named %s is not supported by the JS backend", protoName)
		}
		fields = append(fields, fmt.Sprintf("[%s, %d]", jsQuote(f.Key), g.typeDesc(ft)))
		names = append(names, f.Key)
		types[f.Key] = ft
	}
	fl := ""
	if shapes := g.fieldShapes(nil, names, func(name string) hm.Type { return types[name] }); shapes != "" {
		fl = ", fl: " + shapes
	}
	return fmt.Sprintf(`{k: "rec", f: [%s]%s%s}`, strings.Join(fields, ", "), fl, g.descType(t))
}

// descType is the part of a list's, map's or record's descriptor saying the
// type that the values made by it record. With type variables in it, they
// record none, and their contents decide what they match, as in the
// interpreter.
func (g *jsGen) descType(t hm.Type) string {
	if !g.recordTypes || recordHoldsVars(t) {
		return ""
	}
	return ", y: " + g.typeConst(t)
}

// jsNamings are the codecs' field namings, by the name decoded data carries.
var jsNamings = []struct {
	name   string
	naming directiveNaming
}{
	{"JSON", jsonNaming},
	{"YAML", yamlNaming},
	{"TOML", tomlNaming},
}

// objectDesc describes a named object type decoded through its constructor.
func (g *jsGen) objectDesc(t *Type, none string) string {
	d := g.declOfType(t)
	if d == nil || d.kind != jsDeclClass {
		return none
	}
	g.use(d)
	c := g.classOf(d)
	mod := c.od.Inferred
	if mod == nil {
		return none
	}
	params := c.ctorParams()
	var ctorTypes map[string]hm.Type
	if mod.constructorType != nil {
		ctorTypes = map[string]hm.Type{}
		if rec, ok := mod.constructorType.Arg().(*RecordType); ok {
			for _, f := range rec.Fields {
				if ft, mono := f.Value.Type(); mono {
					ctorTypes[f.Key] = ft
				}
			}
		}
	}
	var ps []string
	for _, p := range params {
		name := p.Name.Name
		if p.IsBlockParam {
			// No data is a function: a block takes its default, or
			// refuses the decode.
			ps = append(ps, fmt.Sprintf("{n: %s, b: true, d: %t}", jsQuote(name), p.Value != nil))
			continue
		}
		pt := ctorTypes[name]
		if pt == nil {
			pt = p.GetInferredType()
		}
		pt = t.ctorTypeFor(pt)
		var keys []string
		renamed := false
		for _, n := range jsNamings {
			key, ignore := fieldKey(n.naming, mod, name)
			switch {
			case ignore:
				keys = append(keys, n.name+": null")
				renamed = true
			default:
				keys = append(keys, n.name+": "+jsQuote(key))
				renamed = renamed || key != name
			}
		}
		js := fmt.Sprintf("{n: %s, t: %d", jsQuote(name), g.typeDesc(pt))
		if p.Value != nil {
			js += ", d: true"
		}
		if nullTakesDefault(p, pt) {
			js += ", nd: true"
		} else if c.ctor == nil && nullTakesDefault(p, p.GetInferredType()) {
			js += ", dn: true"
		}
		if renamed {
			js += ", k: {" + strings.Join(keys, ", ") + "}"
		}
		ps = append(ps, js+"}")
	}
	// The keys a strict decode accepts: the parameters', and every data
	// field's, since encoding writes them.
	var known []string
	for _, n := range jsNamings {
		seen := map[string]bool{}
		var keys []string
		accept := func(name string) {
			if key, ignore := fieldKey(n.naming, mod, name); !ignore && !seen[key] {
				seen[key] = true
				keys = append(keys, jsQuote(key))
			}
		}
		for _, p := range params {
			if !p.IsBlockParam {
				accept(p.Name.Name)
			}
		}
		for name, scheme := range mod.Bindings(PrivateVisibility) {
			if isCodecDataField(mod, name, scheme) {
				accept(name)
			}
		}
		known = append(known, n.name+": ["+strings.Join(keys, ", ")+"]")
	}
	mk := d.js + "$new"
	if d.local {
		// The factory of the evaluation the decoding code sees, which
		// $withLocal sets on the base class.
		mk = "(...a) => " + d.js + ".$new(...a)"
		if n := len(g.descBuilding); n > 0 {
			g.descLocal[g.descBuilding[n-1]] = d
		}
	}
	return fmt.Sprintf(`{k: "obj", nm: %s, mk: %s, p: [%s], kn: {%s}%s}`,
		jsQuote(t.Name()), mk, strings.Join(ps, ", "), strings.Join(known, ", "), g.descArgs(t, c))
}

// descArgs is the part of the descriptor of t, of the class c, saying what the
// type parameters of the instances made by it stand for, which it passes their
// factory. Those that are type variables where the decoding code is aren't
// known here.
func (g *jsGen) descArgs(t *Type, c *jsClass) string {
	vars := classVars(c)
	if len(vars) == 0 {
		return ""
	}
	args := make([]string, len(vars))
	for i, cv := range vars {
		args[i] = "void 0"
		if targs := t.TypeArgs(); cv.index < len(targs) && len(targs[cv.index].FreeTypeVar()) == 0 && !recordHoldsVars(targs[cv.index]) {
			args[i] = g.typeConst(targs[cv.index])
		} else {
			g.classNodes(c).made[cv.index].lose("decoding data into " + t.String())
		}
	}
	return ", y: [" + strings.Join(args, ", ") + "]"
}

// descTable is the program's $D table: each entry built on first use, after
// every declaration it names is initialized.
func (g *jsGen) descTable() string {
	var b strings.Builder
	for i, d := range g.descs {
		fmt.Fprintf(&b, "$D[%d] = () => (%s);\n", i, d)
	}
	return b.String()
}

// codecMeta records the codec field directives of the class name, with the
// stored fields of mod, for encoding: the key each format writes a field under,
// and when it leaves the field out.
func codecMeta(name string, mod *Type, stored []*FieldDecl) string {
	if mod == nil {
		return ""
	}
	var formats []string
	for _, n := range jsNamings {
		var fields []string
		for _, f := range stored {
			o := n.naming.FieldOptions(mod, f.Name.Name)
			var opts []string
			if o.Key != "" {
				opts = append(opts, "key: "+jsQuote(o.Key))
			}
			if o.Ignore {
				opts = append(opts, "ignore: true")
			}
			if o.OmitNull {
				opts = append(opts, "omitNull: true")
			}
			if o.OmitEmpty {
				opt := "omitEmpty: true"
				if t := namedType(memberType(mod, f.Name.Name)); t != nil && isDegradableScalar(t) {
					// No custom scalar is empty, "" either.
					opt = "omitNull: true"
				}
				if !slices.Contains(opts, opt) {
					opts = append(opts, opt)
				}
			}
			if len(opts) > 0 {
				fields = append(fields, jsPropName(f.Name.Name)+": {"+strings.Join(opts, ", ")+"}")
			}
		}
		if len(fields) > 0 {
			formats = append(formats, n.name+": {"+strings.Join(fields, ", ")+"}")
		}
	}
	if len(formats) == 0 {
		return ""
	}
	return fmt.Sprintf("%s.$codec = {%s};\n", name, strings.Join(formats, ", "))
}

// blockImport binds a native module imported inside a block, for the rest of
// the block, and loads it there, as the interpreter runs a module's top-level
// code where an import of it first runs. Its types belong to the module, so
// decoding finds them anywhere.
func (g *jsGen) blockImport(fn *jsFn, sc *jsScope, n *ImportDecl) {
	if n.dangMod == nil {
		g.failAt(n, "a GraphQL import in a block is not supported: import it at the top of the file")
		return
	}
	sub := g.importedModule(n)
	fn.emit(g.loadCall(sub))
	sc.vars[n.Name.Name] = &jsVar{ns: sub}

	// Use the same slots as evaluation. An unwritten export can refer
	// directly to its declaration; a writable binding or a used enum
	// member needs its own variable for this activation.
	for _, name := range slices.Sorted(maps.Keys(n.blockBindings)) {
		binding := n.blockBindings[name]
		d := sub.decls[name]
		if binding.enum == nil && d != nil && isPublicDecl(d) {
			sc.vars[binding.slot] = &jsVar{decl: d}
		}
		sym := fn.mod.importCopies[binding.slot]
		if sym == nil {
			continue
		}
		var init string
		if enum := binding.enum; enum != nil {
			ref, ok := g.typeRef(enum)
			if !ok {
				g.failAt(sym, "enum %s not found", enum.Named)
				continue
			}
			init = ref + jsMember(name)
		} else if sc.vars[binding.slot] != nil {
			// Read the original declaration exactly as &name would,
			// including its label and generic calling convention. Only
			// subsequent references resolve to the writable cell.
			init = g.reference(fn, sc, sym, g.topRef(sc, sym, d, false, nil))
		} else {
			g.failAt(sym, "unresolved import %s.%s", n.Name.Name, name)
			continue
		}
		js := fn.local(name)
		fn.emit("let " + js + " = " + init + ";")
		sc.bind(binding.slot, js)
	}
}

// builtinNamespace returns the builtin import (JSON, Random, UUID, ...) or
// builtin scalar (Regexp) a bare name used as a namespace refers to, when
// nothing in scope shadows it.
func (g *jsGen) builtinNamespace(fn *jsFn, sc *jsScope, n Node) (*Type, bool) {
	sym, ok := unwrapGrouped(n).(*Symbol)
	if !ok || sym.enumValue != nil {
		return nil, false
	}
	if g.resolveSymbol(fn, sc, sym).kind != refNone {
		return nil, false
	}
	if mod, ok := builtinImport(sym.Name); ok {
		return mod, true
	}
	if sym.Name == RegexpType.Named {
		return RegexpType, true
	}
	return nil, false
}

// regexpEscape is Regexp.escape, which Regexp's statics hold rather than the
// builtin registry.
var regexpEscape = BuiltinDef{Name: "escape", ParamTypes: []ParamDef{{Name: "s"}}}

// builtinStaticDef finds a static member of a builtin namespace.
func builtinStaticDef(mod *Type, name string) (*BuiltinDef, bool) {
	if def, ok := builtinStatic(mod, name); ok {
		return def, true
	}
	if mod == RegexpType && name == regexpEscape.Name {
		d := regexpEscape
		return &d, true
	}
	return nil, false
}

// builtinStatic compiles a selection of a builtin namespace's member,
// `Random.int(...)`: called (with c's arguments, if any) or as a value.
func (g *jsGen) builtinStatic(fn *jsFn, sc *jsScope, s *Select, c *FunCall, called bool) (string, bool) {
	mod, ok := g.builtinNamespace(fn, sc, s.Receiver)
	if !ok {
		return "", false
	}
	def, ok := builtinStaticDef(mod, s.Field.Name)
	if !ok {
		return g.failAt(s, "%s.%s is not supported by the JS backend", mod.Named, s.Field.Name), true
	}
	if msg := jsUnsupportedStatic(mod); msg != "" {
		return g.failAt(s, "%s", msg), true
	}
	if mod == GraphQLModule {
		if err := errGraphQLOnWeb(def.Name, webAdvice{}); err != nil {
			// A backstop: inference refuses it first, as CompileJS infers
			// for the web target (see checkGraphQLRun).
			return g.runsGraphQL(s, "%s", err), true
		}
	}
	helper := "$B[" + jsQuote(mod.Named) + "]." + def.Name
	if c == nil && !called {
		return helper, true
	}
	site := &s.callSite
	if c != nil {
		site = &c.callSite
	}
	return g.builtinCall(fn, sc, s, def, helper, "", c, site, nil), true
}

// jsUnsupportedStatic explains why a builtin namespace's statics don't
// compile, or "".
func jsUnsupportedStatic(mod *Type) string {
	switch mod {
	case YAMLModule, TOMLModule:
		return mod.Named + " encoding and decoding are not supported by the JS backend yet"
	}
	return ""
}
