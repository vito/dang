package dang

import (
	"fmt"
	"slices"
	"strings"

	"github.com/vito/dang/v2/pkg/hm"
)

// jsFn is the JS function being emitted: its statements, temporaries and
// local names.
type jsFn struct {
	g      *jsGen
	parent *jsFn
	mod    *jsModule
	// file is the file whose imports names resolve in.
	file  *jsFile
	lines *[]string
	depth int
	// names are the JS local names taken, shared by every function nested
	// in one top-level declaration, so that a local never shadows one it
	// should see.
	names map[string]int
	temps []string
	// isBlock marks a block argument or nested closure, from which a Dang
	// `return` exits an enclosing function (by throwing).
	isBlock bool
	// isFunc marks a function a `return` returns from.
	isFunc bool
	id     int
	// catchReturn is set when a nested block returns from this function.
	catchReturn bool
	// emitRow, if not nil, are the keys of what is emitted in it that the
	// function lets past to the handlers around it, stopping the rest (see
	// boundEmits).
	emitRow []string
	// class is the type whose method this is, if any.
	class *jsClass
	// breakID identifies a block argument a `break` exits; usedBreak is
	// set when one does, and pendingBreak (on the caller) asks the call
	// it's passed to to catch it.
	breakID      int
	usedBreak    bool
	pendingBreak int
}

func (g *jsGen) newFn(parent *jsFn, file *jsFile, isBlock bool) *jsFn {
	g.fnID++
	fn := &jsFn{g: g, parent: parent, mod: file.mod, file: file, isBlock: isBlock, isFunc: !isBlock, id: g.fnID}
	lines := []string{}
	fn.lines = &lines
	if parent != nil {
		fn.names = parent.names
		fn.class = parent.class
	} else {
		fn.names = map[string]int{}
	}
	return fn
}

func (fn *jsFn) emit(line string) {
	*fn.lines = append(*fn.lines, strings.Repeat("  ", fn.depth)+line)
}

// capture runs f with a fresh statement buffer and returns what it emitted.
func (fn *jsFn) capture(f func()) []string {
	saved, savedDepth := fn.lines, fn.depth
	lines := []string{}
	fn.lines, fn.depth = &lines, 0
	f()
	fn.lines, fn.depth = saved, savedDepth
	return lines
}

// emitLines appends captured lines, nested one level deeper than depth.
func (fn *jsFn) emitLines(lines []string, extra int) {
	prefix := strings.Repeat("  ", fn.depth+extra)
	for _, l := range lines {
		*fn.lines = append(*fn.lines, prefix+l)
	}
}

// local takes a unique JS name for a Dang local.
func (fn *jsFn) local(name string) string {
	base := jsIdent(name)
	n := fn.names[base]
	fn.names[base] = n + 1
	if n == 0 {
		return base
	}
	return fmt.Sprintf("%s$%d", base, n)
}

// temp declares a function-scoped temporary.
func (fn *jsFn) temp() string {
	t := fn.local("$t")
	fn.temps = append(fn.temps, t)
	return t
}

// body renders the function's statements, with temporaries declared first,
// indented by depth levels.
func (fn *jsFn) body(depth int) string {
	var b strings.Builder
	pad := strings.Repeat("  ", depth)
	lines := *fn.lines
	if fn.catchReturn {
		// A token per call: a block returns from the activation it was
		// made in, not from a recursive call of the same function that
		// happens to be running it.
		token := fn.returnToken()
		wrapped := []string{"const " + token + " = {};", "try {"}
		for _, l := range lines {
			wrapped = append(wrapped, "  "+l)
		}
		wrapped = append(wrapped,
			"} catch ($e) {",
			fmt.Sprintf("  if ($e instanceof $Return && $e.fn === %s) return $e.value;", token),
			"  throw $e;",
			"}")
		lines = wrapped
	}
	if fn.emitRow != nil {
		wrapped := []string{"const $outer = $handlers;", "$handlers = $emitRow($outer, [" + strings.Join(fn.emitRow, ", ") + "]);", "try {"}
		for _, l := range lines {
			wrapped = append(wrapped, "  "+l)
		}
		lines = append(wrapped, "} finally {", "  $handlers = $outer;", "}")
	}
	if len(fn.temps) > 0 {
		b.WriteString(pad + "let " + strings.Join(fn.temps, ", ") + ";\n")
	}
	for _, l := range lines {
		b.WriteString(pad + l + "\n")
	}
	return b.String()
}

// returnToken names the object identifying one call of fn, which a `return`
// in a block made during that call throws to reach it.
func (fn *jsFn) returnToken() string {
	return fmt.Sprintf("$ret%d", fn.id)
}

// funcOf returns the function a `return` here exits.
func (fn *jsFn) funcOf() *jsFn {
	for f := fn; f != nil; f = f.parent {
		if f.isFunc {
			return f
		}
	}
	return nil
}

// jsScope is a compile-time lexical scope: Dang names bound to JS
// expressions. A scope with a class is a method boundary, where the
// receiver's members resolve.
type jsScope struct {
	parent *jsScope
	vars   map[string]*jsVar
	class  *jsClass
	// self names the receiver at a method boundary: "self" unless a
	// snapshot of it (a default block sees self as of the call's entry).
	self string
	// ctors are the factories of the local types declared here, which
	// decoding into them uses, whatever names shadow theirs.
	ctors []jsLocalCtor
	// imports are the native modules imports in the scope's block bring
	// in, whose members are visible unqualified in it.
	imports []*jsModule
	// importVars holds the block-local copies, keyed by the import that
	// actually introduced the name, not the last module loaded.
	importVars map[*ImportDecl]map[string]*jsVar
}

type jsLocalCtor struct {
	decl *jsDecl
	js   string
}

// localCtors lists, as JS (base, factory) pairs, the factories sc sees (its
// scope's evaluation's) of the local types among want.
func (sc *jsScope) localCtors(want map[*jsDecl]bool) []string {
	if len(want) == 0 {
		return nil
	}
	seen := map[*jsDecl]bool{}
	var pairs []string
	for s := sc; s != nil; s = s.parent {
		for i := len(s.ctors) - 1; i >= 0; i-- {
			if c := s.ctors[i]; want[c.decl] && !seen[c.decl] {
				seen[c.decl] = true
				pairs = append(pairs, c.decl.js, c.js)
			}
		}
	}
	return pairs
}

// selfName is the JS name of `self` in sc.
func (sc *jsScope) selfName() string {
	for s := sc; s != nil; s = s.parent {
		if s.class != nil {
			if s.self != "" {
				return s.self
			}
			return "self"
		}
	}
	return "self"
}

type jsVar struct {
	js string
	// node is set for what a type variable stands for (see typeKey).
	node *typeNode
	// fn is set for a nested function declaration, which auto-calls.
	fn *FunctionBase
	// ref marks a function-typed parameter or local function value.
	ref bool
	// ns is the native module an import in a block binds the name to.
	ns *jsModule
	// decl is the enum, interface, union or scalar a declaration in a
	// block or a type's body binds the name to (see innerDecl).
	decl *jsDecl
	// views are what is written in a local list of views, declared in viewsIn;
	// js is it as a list, once it is read as one (see viewsLocal).
	views   []*htmlView
	viewsIn *jsFn
}

func newJSScope(parent *jsScope) *jsScope {
	return &jsScope{parent: parent, vars: map[string]*jsVar{}}
}

func (sc *jsScope) bind(name, js string) *jsVar {
	v := &jsVar{js: js}
	sc.vars[name] = v
	return v
}

// jsClass describes the JS class of a Dang object type.
type jsClass struct {
	decl    *jsDecl
	od      *ObjectDecl
	stored  []*FieldDecl
	methods map[string]*FunDecl
	order   []string
	ctor    *NewConstructorDecl
	// files are the files the methods that extensions add are written in,
	// whose imports their code sees.
	files map[string]*jsFile
	// inner are the names that imports, enums, interfaces, unions and
	// scalars in the type's body declare, and imports the modules those
	// bring in: its code sees them as a block's does its own.
	inner   map[string]*jsVar
	imports []*jsModule
	// scalar marks a scalar's methods, which are functions of the
	// receiver (methodDecls), not members of it.
	scalar      bool
	methodDecls map[string]*jsDecl
	// meta is the type of the namespace, for a type's statics.
	meta *Type
	// looping marks statics that may hold themselves, as one that is `[self]`
	// does: what compares and encodes values looks out for them.
	looping bool
	// unlike marks a type whose values may hold what doesn't equal itself, so
	// that its methods have to see a self of their own, as the interpreter's
	// do: comparing it to the value they were called on tells.
	unlike bool
	// nested are the types declared in the type's body.
	nested []*ObjectDecl
	// A local type's class is emitted where it's declared (see localClass):
	// js is its JS name there, and outerFn and outerSc the function and
	// scope its code closes over.
	js      string
	outerFn *jsFn
	outerSc *jsScope
}

func (c *jsClass) isStored(name string) bool {
	for _, f := range c.stored {
		if f.Name.Name == name {
			return true
		}
	}
	return false
}

// blockField is the block field declared under name, or nil: a stored field
// like the others, holding a function.
func (c *jsClass) blockField(name string) *FieldDecl {
	for _, f := range c.stored {
		if f.Name.Name == name && f.BlockField {
			return f
		}
	}
	return nil
}

// ctorParams are the parameters of the type's constructor in the order its
// factory takes them: the trailing block, if any, is the last.
func (c *jsClass) ctorParams() []*FieldDecl {
	params, block := c.od.constructorParams()
	if block != nil {
		params = append(slices.Clone(params), block)
	}
	return params
}

// isNested reports whether name is a type declared in the type's body.
func (c *jsClass) isNested(name string) bool {
	for _, od := range c.nested {
		if od.Name.Name == name {
			return true
		}
	}
	return false
}

// isMethod reports whether the class has a method under name: one the type
// declares, or the constructor of a type declared in its body.
func (c *jsClass) isMethod(name string) bool {
	return c.methods[name] != nil || c.isNested(name)
}

// isGetterFn reports whether a member is a zero-parameter computed member,
// emitted as a getter.
func isGetterFn(f *FunDecl) bool {
	return f != nil && len(f.Args) == 0 && f.BlockParam == nil
}

// getter reports whether a member of the class is emitted as a getter.
func (c *jsClass) getter(name string) bool {
	f := c.methods[name]
	// A generic one is passed what its type variables stand for.
	return isGetterFn(f) && len(fnTypeVars(f.FunctionBase.Inferred)) == 0
}

// addMethod adds a method declared in file, or in the type's own file if nil.
func (c *jsClass) addMethod(name string, fd *FunDecl, file *jsFile) {
	c.methods[name] = fd
	c.order = append(c.order, name)
	if file != nil {
		if c.files == nil {
			c.files = map[string]*jsFile{}
		}
		c.files[name] = file
	}
}

// addInner adds form, a declaration in the body of the class's type (or among
// its statics) that isn't a member of its values, reporting whether it is one.
func (g *jsGen) addInner(c *jsClass, form Node) bool {
	bind := func(name string, v *jsVar) {
		if c.inner == nil {
			c.inner = map[string]*jsVar{}
		}
		c.inner[name] = v
	}
	switch f := form.(type) {
	case *ObjectDecl:
		c.nested = append(c.nested, f)
	case *ImportDecl:
		if f.dangMod == nil {
			g.failAt(f, "a GraphQL import in a type's body is not supported: import it at the top of the file")
			return true
		}
		sub := g.importedModule(f)
		bind(f.Name.Name, &jsVar{ns: sub})
		c.imports = append(c.imports, sub)
	case *EnumDecl, *InterfaceDecl, *UnionDecl, *ScalarDecl:
		d := g.innerDecl(c.decl.file, form)
		bind(d.name, &jsVar{decl: d})
	case *DirectiveDecl:
	default:
		return false
	}
	return true
}

// innerDecl is the declaration of an enum, interface, union or scalar in a
// block or a type's body. Unlike an object type's (see localClass), its values
// hold nothing of the scope it's in, so the program has one.
func (g *jsGen) innerDecl(file *jsFile, form Node) *jsDecl {
	if d := g.innerDecls[form]; d != nil {
		return d
	}
	d := &jsDecl{mod: file.mod, file: file, node: form}
	switch f := form.(type) {
	case *EnumDecl:
		d.name, d.kind = f.Name.Name, jsDeclEnum
		if f.Inferred != nil {
			g.types[f.Inferred] = d
		}
	case *InterfaceDecl:
		d.name, d.kind = f.Name.Name, jsDeclNS
	case *UnionDecl:
		d.name, d.kind = f.Name.Name, jsDeclNS
	case *ScalarDecl:
		d.name, d.kind = f.Name.Name, jsDeclNone
		if f.Value != nil && len(f.Value.Forms) > 0 {
			g.failAt(f, "scalar %s has a body, and is declared in a function's or type's: declare it at the top of the file", d.name)
		}
	}
	d.js = fmt.Sprintf("%s%s$I%d", file.mod.prefix, d.name, len(g.innerDecls))
	g.innerDecls[form] = d
	return d
}

func (g *jsGen) classOf(d *jsDecl) *jsClass {
	if d.class != nil {
		return d.class
	}
	od := d.node.(*ObjectDecl)
	c := &jsClass{decl: d, od: od, methods: map[string]*FunDecl{}}
	for _, form := range od.Value.Forms {
		switch f := form.(type) {
		case *FieldDecl:
			if fd := f.funDecl(); fd != nil {
				c.addMethod(f.Name.Name, fd, nil)
			} else {
				c.stored = append(c.stored, f)
			}
		case *NewConstructorDecl:
			c.ctor = f
		case *SelfBlockDecl:
			// Statics: see addStatics.
		default:
			if !g.addInner(c, form) {
				g.failAt(form, "unsupported form in type body: %T", form)
			}
		}
	}
	if od.Inferred != nil {
		// What extensions add, whichever of the type's instances have it:
		// the checker has said which do where one is used.
		for _, x := range od.Inferred.extensions {
			for _, form := range x.forms {
				if f, ok := form.(*FieldDecl); ok && f.funDecl() != nil {
					c.addMethod(f.Name.Name, f.funDecl(), g.extFiles[x.decl])
				} else {
					g.failAt(form, "unsupported form in an extension: %T", form)
				}
			}
		}
	}
	d.class = c
	return c
}

// classOfType returns the class of an object type, or nil.
func (g *jsGen) classOfType(t *Type) *jsClass {
	d := g.declOfType(t)
	if d != nil && d.kind == jsDeclStatics {
		return d.class
	}
	if d == nil || d.kind != jsDeclClass {
		return nil
	}
	return g.classOf(d)
}

// localClass emits the class of a type declared in a function, block or
// type body, where it is declared: each evaluation makes one, closing over
// the scope, and links it to the declaration's base class. It binds the
// type's name to the class's factory (js, unless nestedTypes already did).
// A type declared in a type's body sees the instance as it was made (see
// emitClass), from the code of that type sc belongs to. eval says that code
// evaluates the body, and so computes the statics too, and what the type's code
// is to read a field still to be computed as (see evalTypes); nil for the rest.
func (g *jsGen) localClass(fn *jsFn, sc *jsScope, od *ObjectDecl, js string, eval *bodyEval) string {
	d := g.declOfType(od.Inferred)
	if d == nil || !d.local {
		return g.failAt(od, "local type %s was not registered", od.Name.Name)
	}
	c := g.classOf(d)
	inBody := js != ""
	if !inBody {
		js = g.bindLocalType(fn, sc, od)
		for _, st := range d.held {
			fn.emit("let " + st.js + "$v;")
		}
	}
	outer := sc
	if classBoundary(sc) != nil {
		// The class's methods bind self to their own instance: they read
		// the enclosing one through another name, the instance as it was
		// made for a type declared in a type's body, else self as it is.
		if fn.names["self"] == 0 {
			fn.names["self"] = 1
		}
		snap := fn.local("self")
		if inBody {
			// Read when used: a factory declares its nested types
			// before it makes the instance (see emitNewFactory).
			fn.emit("const " + snap + " = () => " + sc.selfName() + ".$init;")
		} else {
			fn.emit("const " + snap + " = () => " + sc.selfName() + ";")
		}
		outer = withSelf(sc, snap+"()")
	}
	if eval != nil && len(eval.later) > 0 {
		outer = newJSScope(outer)
		for _, f := range eval.later {
			name := f.Name.Name
			read := ""
			if ref := g.resolve(fn, outer.parent, name); ref.kind == refMember {
				read = ref.self + jsMember(name)
			} else {
				read = ref.v.js
				if nullTakesDefault(f, f.GetInferredType()) {
					read += " ?? undefined"
				}
			}
			outer.bind(name, "$ready("+read+", "+jsQuote(name)+")")
		}
	}
	prevJS, prevFn, prevSc := c.js, c.outerFn, c.outerSc
	c.js, c.outerFn, c.outerSc = js, fn, outer
	code := g.emitClass(d)
	c.js, c.outerFn, c.outerSc = prevJS, prevFn, prevSc
	for _, line := range strings.Split(strings.TrimSuffix(code, "\n"), "\n") {
		fn.emit(line)
	}
	fn.emit("$localClass(" + js + ", " + d.js + ");")
	if st := d.statics; st != nil && (eval != nil || !inBody) {
		// The statics too, computed now, as the interpreter computes
		// them with the declaration.
		stc := st.class
		prevFn, prevSc := stc.outerFn, stc.outerSc
		stc.outerFn, stc.outerSc = fn, outer
		code := g.emitStatics(st)
		stc.outerFn, stc.outerSc = prevFn, prevSc
		for _, line := range strings.Split(strings.TrimSuffix(code, "\n"), "\n") {
			fn.emit(line)
		}
		fn.emit("$localClass(" + st.js + "$C, " + st.js + "$B);")
		fn.emit(st.js + "();")
	}
	return js + "$new"
}

// withSelf is sc with its class boundary's receiver read from self.
func withSelf(sc *jsScope, self string) *jsScope {
	if sc == nil {
		return nil
	}
	cp := *sc
	if sc.class != nil {
		cp.self = self
	} else {
		cp.parent = withSelf(sc.parent, self)
	}
	return &cp
}

// nestedTypes emits, for code of c's running in sc, the classes of the
// types declared in c's body that the code (or those types) refer to.
func (g *jsGen) nestedTypes(fn *jsFn, sc *jsScope, c *jsClass, nodes ...Node) {
	g.nestedTypesIn(fn, sc, sc, c, nil, nodes...)
}

// bodyEval is the evaluation of a type's body, by its constructor (or of the
// statics in it, by what computes them): later are the fields computed after the
// types declared in it.
type bodyEval struct{ later []*FieldDecl }

// evalTypes is nestedTypes for the code that evaluates c's body, once for each
// evaluation: it computes the statics of the types declared there too, which
// nothing else does. They come before the fields with computed defaults (see
// fieldsAroundTypes), as in the interpreter, where one of those has no value for
// them yet, and reading it raises. The types' names are bound in sc, their code
// closing over codeSc.
func (g *jsGen) evalTypes(fn *jsFn, sc, codeSc *jsScope, c *jsClass, nodes ...Node) {
	eval := &bodyEval{}
	if g.nestedStatics(c) {
		_, eval.later = g.fieldsAroundTypes(c)
	}
	g.nestedTypesIn(fn, sc, codeSc, c, eval, nodes...)
}

// nestedStatics reports whether a type declared in c's body has statics.
func (g *jsGen) nestedStatics(c *jsClass) bool {
	return slices.ContainsFunc(c.nested, func(od *ObjectDecl) bool { return len(staticForms(od.Value)) > 0 })
}

// fieldsAroundTypes are c's stored fields, each after those its default reads:
// first the ones that get their values before the types declared in c's body are
// evaluated, as EvaluateFormsWithPhases orders them, and then the rest. That is
// only told apart where evaluating the types runs code.
func (g *jsGen) fieldsAroundTypes(c *jsClass) (first, rest []*FieldDecl) {
	fields := g.defaultOrder(c.stored)
	if !g.nestedStatics(c) {
		return nil, fields
	}
	for _, f := range fields {
		if classifyForm(f) == phaseConstant {
			first = append(first, f)
		} else {
			rest = append(rest, f)
		}
	}
	return first, rest
}

// nestedTypesIn is nestedTypes or evalTypes, as eval says (see localClass).
func (g *jsGen) nestedTypesIn(fn *jsFn, sc, codeSc *jsScope, c *jsClass, eval *bodyEval, nodes ...Node) {
	if len(c.nested) == 0 {
		return
	}
	need := map[string]bool{}
	var mark func(refs []string)
	mark = func(refs []string) {
		for _, ref := range refs {
			for _, od := range c.nested {
				if od.Name.Name == ref && !need[ref] {
					need[ref] = true
					mark(od.ReferencedSymbols())
				}
			}
		}
	}
	for _, n := range nodes {
		if n != nil && !isNilNode(n) {
			mark(n.ReferencedSymbols())
		}
	}
	if eval != nil {
		for _, od := range c.nested {
			if len(staticForms(od.Value)) > 0 {
				mark([]string{od.Name.Name})
			}
		}
	}
	// Bound before any is emitted: they may refer to each other.
	names := map[*ObjectDecl]string{}
	for _, od := range c.nested {
		if need[od.Name.Name] {
			names[od] = g.bindLocalType(fn, sc, od)
		}
	}
	for _, od := range c.nested {
		if need[od.Name.Name] {
			g.localClass(fn, codeSc, od, names[od], eval)
		}
	}
}

// bindLocalType takes the JS name of a local type's class, binding the
// type's name in sc to its factory.
func (g *jsGen) bindLocalType(fn *jsFn, sc *jsScope, od *ObjectDecl) string {
	// Suffixed: a type's name may be a JS global's (Map, String).
	js := fn.local(od.Name.Name + "$")
	sc.bind(od.Name.slot(), js+"$new")
	if d := g.declOfType(od.Inferred); d != nil {
		sc.ctors = append(sc.ctors, jsLocalCtor{d, js + "$new"})
	}
	return js
}

func fieldNodes(fields []*FieldDecl) []Node {
	nodes := make([]Node, len(fields))
	for i, f := range fields {
		nodes[i] = f
	}
	return nodes
}

func (g *jsGen) emitClass(d *jsDecl) string {
	c := g.classOf(d)
	var b strings.Builder
	name := d.js
	if c.js != "" {
		name = c.js
	}
	for _, f := range c.stored {
		t := memberType(c.od.Inferred, f.Name.Name)
		c.unlike = c.unlike || !isMethodType(t) && mayDifferFromItself(t)
	}
	fmt.Fprintf(&b, "class %s {\n", name)

	// The constructor takes every stored field, in order.
	args := make([]string, len(c.stored))
	for i := range c.stored {
		args[i] = fmt.Sprintf("a%d", i)
	}
	fmt.Fprintf(&b, "  constructor(%s) {\n", strings.Join(args, ", "))
	for i, f := range c.stored {
		fmt.Fprintf(&b, "    this%s = a%d;\n", jsMember(f.Name.Name), i)
	}
	if len(c.nested) > 0 {
		// The types declared in the body see the instance as it was made,
		// before new() and later writes, in its copies too.
		b.WriteString("    this.$init = this;\n")
	}
	b.WriteString("  }\n")
	clone := make([]string, len(c.stored))
	for i, f := range c.stored {
		clone[i] = "this" + jsMember(f.Name.Name)
	}
	fmt.Fprintf(&b, "  $clone() {\n    const c = new %s(%s);\n", name, strings.Join(clone, ", "))
	if len(c.nested) > 0 {
		b.WriteString("    c.$init = this.$init;\n")
	}
	if len(classVars(c)) > 0 {
		b.WriteString("    $copyInst(c, this);\n")
	}
	b.WriteString("    return c;\n  }\n")
	g.emitMethods(&b, d, c)
	b.WriteString("}\n")

	// Metadata for equality, display and encoding: the stored fields that
	// hold data, not functions, and which of them are public.
	var fields, pub, names []string
	for _, f := range c.stored {
		if isMethodType(memberType(c.od.Inferred, f.Name.Name)) {
			continue
		}
		fields = append(fields, jsQuote(f.Name.Name))
		if f.Visibility == PublicVisibility {
			pub = append(pub, jsQuote(f.Name.Name))
		}
		names = append(names, f.Name.Name)
	}
	floatArg := ""
	if shapes := g.fieldShapes(nil, names, func(name string) hm.Type { return memberType(c.od.Inferred, name) }); shapes != "" {
		// Fields display by their types' shapes: Floats as floats (2.0,
		// not 2), and a type parameter's values as only an instance's
		// type says.
		floatArg = ", " + shapes
	}
	fmt.Fprintf(&b, "$meta(%s, %s, [%s], [%s]%s);\n", name, jsQuote(c.od.Name.Name), strings.Join(fields, ", "), strings.Join(pub, ", "), floatArg)
	if nulls := g.jsNullFields(c); len(nulls) > 0 {
		fmt.Fprintf(&b, "%s.$nulls = [%s];\n", name, strings.Join(nulls, ", "))
	}
	if g.nameFns {
		// What its methods take, for one read through an interface to show.
		var params []string
		for _, m := range c.order {
			params = append(params, jsPropName(m)+": "+jsQuote(fnLabel(&c.methods[m].FunctionBase)))
		}
		fmt.Fprintf(&b, "%s.prototype.$fns = {%s};\n", name, strings.Join(params, ", "))
	}
	if g.recordTypes && c.od.Inferred != nil {
		fmt.Fprintf(&b, "%s.prototype.$ty = %s;\n", name, g.typeConst(c.od.Inferred))
	}
	b.WriteString(codecMeta(name, c.od.Inferred, c.stored))
	b.WriteString(g.emitFactory(c))
	return b.String()
}

// emitMethods emits a class's methods, zero-parameter ones as getters.
func (g *jsGen) emitMethods(b *strings.Builder, d *jsDecl, c *jsClass) {
	for _, mname := range c.order {
		f := c.methods[mname]
		file := c.files[mname]
		if file == nil {
			file = d.file
		}
		fn := g.newFn(c.outerFn, file, false)
		fn.class = c
		boundary := &jsScope{parent: c.outerSc, vars: map[string]*jsVar{}, class: c}
		sc := newJSScope(boundary)
		if fn.names["self"] == 0 {
			fn.names["self"] = 1
		}
		g.boundEmits(fn, &f.FunctionBase)
		switch {
		case c.looping || c.unlike && c.meta != nil:
			fn.emit("let self = $receiver(this);")
		case c.unlike:
			fn.emit("let self = $self(this);")
		default:
			fn.emit("let self = this;")
		}
		g.nestedTypes(fn, sc, c, f)
		if c.getter(mname) {
			g.functionBody(fn, sc, f.FunctionBase.Body)
			fmt.Fprintf(b, "  get %s() {\n%s  }\n", jsPropName(mname), fn.body(2))
		} else {
			params := g.params(fn, sc, &f.FunctionBase)
			g.functionBody(fn, sc, f.FunctionBase.Body)
			fmt.Fprintf(b, "  %s(%s) {\n%s  }\n", jsPropName(mname), params, fn.body(2))
		}
	}
	for _, od := range c.nested {
		// A type declared in the body is a member too, `o.Inner(...)`: its
		// constructor, of the instance as it was made.
		fn := g.newFn(c.outerFn, d.file, false)
		fn.class = c
		sc := newJSScope(&jsScope{parent: c.outerSc, vars: map[string]*jsVar{}, class: c})
		if fn.names["self"] == 0 {
			fn.names["self"] = 1
		}
		fn.emit("let self = this;")
		g.nestedTypes(fn, sc, c, od.Name)
		if v := sc.vars[od.Name.Name]; v != nil {
			fn.emit("return " + v.js + "(...$a);")
		}
		fmt.Fprintf(b, "  %s(...$a) {\n%s  }\n", jsPropName(od.Name.Name), fn.body(2))
	}
}

// loadImports emits what loads the modules the body of c's type imports, where
// the interpreter evaluates the body.
func (g *jsGen) loadImports(fn *jsFn, c *jsClass) {
	for _, m := range c.imports {
		fn.emit(g.loadCall(m))
	}
}

// emitFactory emits T$new, the constructor Dang code calls: it takes the
// constructor's parameters, applies field defaults, and builds the
// instance.
func (g *jsGen) emitFactory(c *jsClass) string {
	d := c.decl
	fn := g.newFn(c.outerFn, d.file, false)
	sc := newJSScope(innerScope(c, c.outerSc))
	name := d.js
	if c.js != "" {
		name = c.js
	}
	g.loadImports(fn, c)

	if c.ctor != nil {
		return g.emitNewFactory(c, fn, sc, name)
	}

	params := c.ctorParams()
	isParam := map[string]*FieldDecl{}
	var names []string
	for _, p := range params {
		js := fn.local(p.Name.Name)
		sc.bind(p.Name.Name, js)
		isParam[p.Name.Name] = p
		names = append(names, js)
	}
	names = append(names, g.bindClassTypes(fn, sc, c)...)
	// Fields that aren't parameters are locals too, so defaults can read
	// them.
	values := map[string]string{}
	for _, f := range c.stored {
		if isParam[f.Name.Name] != nil {
			values[f.Name.Name] = sc.vars[f.Name.Name].js
			continue
		}
		js := fn.local(f.Name.Name)
		sc.bind(f.Name.Name, js)
		values[f.Name.Name] = js
		fn.emit("let " + js + ";")
	}
	setField := func(f *FieldDecl) {
		js := values[f.Name.Name]
		if f.Value == nil {
			if isParam[f.Name.Name] == nil {
				fn.emit(js + " = null;")
			} else {
				fn.emit(fmt.Sprintf("if (%s === undefined) %s = null;", js, js))
			}
			return
		}
		var v string
		lines := fn.capture(func() {
			v = g.expr(fn, sc, f.Value)
		})
		// An explicit null takes the default too, unless the field is
		// written as one that may hold it (see nullTakesDefault). One whose
		// type parameter stands for Decoded in the instance made may too,
		// which the caller sees to (see decodedNulls).
		missing := js + " === undefined"
		if p := isParam[f.Name.Name]; p != nil && nullTakesDefault(p, p.GetInferredType()) {
			missing = js + " == null"
		}
		if isParam[f.Name.Name] != nil && len(lines) == 0 {
			fn.emit(fmt.Sprintf("if (%s) %s = %s;", missing, js, v))
			return
		}
		lines = append(lines, js+" = "+v+";")
		if isParam[f.Name.Name] != nil {
			fn.emit(fmt.Sprintf("if (%s) {", missing))
			fn.emitLines(lines, 1)
			fn.emit("}")
		} else {
			fn.emitLines(lines, 0)
		}
	}
	first, rest := g.fieldsAroundTypes(c)
	for _, f := range first {
		setField(f)
	}
	g.evalTypes(fn, sc, sc, c, fieldNodes(c.stored)...)
	for _, f := range rest {
		setField(f)
	}
	args := make([]string, len(c.stored))
	for i, f := range c.stored {
		args[i] = values[f.Name.Name]
	}
	fn.emit("return " + g.instance(sc, c, fmt.Sprintf("new %s(%s)", name, strings.Join(args, ", "))) + ";")
	return fmt.Sprintf("function %s$new(%s) {\n%s}\n", name, strings.Join(names, ", "), fn.body(1))
}

// innerScope is outer with what the body of c's type declares besides members
// (see jsClass.inner), for its code that runs before there is a self.
func innerScope(c *jsClass, outer *jsScope) *jsScope {
	if len(c.inner) == 0 {
		return outer
	}
	return &jsScope{parent: outer, vars: c.inner, imports: c.imports}
}

// defaultOrder orders stored fields so that a default reading a sibling
// comes after it.
func (g *jsGen) defaultOrder(fields []*FieldDecl) []*FieldDecl {
	index := map[string]int{}
	for i, f := range fields {
		index[f.Name.Name] = i
	}
	var out []*FieldDecl
	state := make([]int, len(fields))
	var visit func(i int)
	visit = func(i int) {
		if state[i] != 0 {
			return
		}
		state[i] = 1
		if fields[i].Value != nil {
			for _, ref := range fields[i].Value.ReferencedSymbols() {
				if j, ok := index[ref]; ok && j != i {
					visit(j)
				}
			}
		}
		state[i] = 2
		out = append(out, fields[i])
	}
	for i := range fields {
		visit(i)
	}
	return out
}

// emitNewFactory emits the factory of a type with an explicit new(): field
// defaults first, then the body with self and the parameters in scope.
func (g *jsGen) emitNewFactory(c *jsClass, fn *jsFn, sc *jsScope, name string) string {
	nd := c.ctor
	g.boundEmits(fn, c.od.ctorFn)
	// The types declared in the body, which field defaults and the body
	// both see: one evaluation of them per construction, as in the
	// interpreter.
	typeScope := newJSScope(innerScope(c, c.outerSc))
	typeParams := g.bindClassTypes(fn, typeScope, c)
	// Field defaults see each other, but not the parameters.
	fieldScope := newJSScope(typeScope)
	values := map[string]string{}
	first, rest := g.fieldsAroundTypes(c)
	for _, f := range c.stored {
		js := fn.local(f.Name.Name)
		fieldScope.bind(f.Name.Name, js)
		values[f.Name.Name] = js
		if g.nestedStatics(c) {
			// Unset until computed, for the statics that read it first (see
			// evalTypes).
			fn.emit("let " + js + ";")
		} else {
			fn.emit("let " + js + " = null;")
		}
	}
	setField := func(f *FieldDecl) {
		v := "null"
		if f.Value != nil {
			v = g.expr(fn, fieldScope, f.Value)
		}
		fn.emit(values[f.Name.Name] + " = " + v + ";")
	}
	for _, f := range first {
		setField(f)
	}
	// Parameters are declared up front.
	fb := &FunctionBase{Args: nd.Args, BlockParam: nd.BlockParam}
	boundary := &jsScope{parent: typeScope, vars: map[string]*jsVar{}, class: c}
	paramScope := newJSScope(boundary)
	params := ""
	fn.names["self"]++
	args := make([]string, len(c.stored))
	for i, f := range c.stored {
		args[i] = values[f.Name.Name]
	}
	made := g.instance(typeScope, c, fmt.Sprintf("new %s(%s)", name, strings.Join(args, ", ")))
	letSelf := "let self = " + made + ";"
	if len(c.nested) > 0 {
		// Their code sees the instance as it was made, once it is; while
		// the field defaults run, one made of the fields so far.
		fn.emit("let self;")
		letSelf = "self = " + made + ";"
		typeCode := &jsScope{parent: typeScope, vars: map[string]*jsVar{}, class: c, self: "(self ?? " + made + ")"}
		g.evalTypes(fn, typeScope, typeCode, c, append(fieldNodes(c.stored), nd)...)
	}
	if g.handles {
		// It has no row to declare what it emits.
		fn.emitRow = []string{}
	}
	paramLines := fn.capture(func() {
		// As a function's: an explicit null takes the default too.
		params = g.params(fn, paramScope, fb)
	})
	for _, f := range rest {
		if f.Value != nil || g.nestedStatics(c) {
			setField(f)
		}
	}
	fn.class = c
	fn.emit(letSelf)
	fn.emitLines(paramLines, 0)
	last := g.blockForms(fn, paramScope, nd.BodyBlock.Forms)
	fn.emit(fmt.Sprintf("const $r = %s;", last))
	// Any instance of the type, a local type's from any evaluation.
	fn.emit(fmt.Sprintf("return $r instanceof %s ? $r : self;", c.decl.js))
	if len(typeParams) > 0 {
		// After the parameters, and the block's slot.
		all := make([]string, 0, factoryWidth(c)+len(typeParams))
		if params != "" {
			all = append(all, strings.Split(params, ", ")...)
		}
		for len(all) < factoryWidth(c) {
			all = append(all, fn.local("$unused"))
		}
		params = strings.Join(append(all, typeParams...), ", ")
	}
	return fmt.Sprintf("function %s$new(%s) {\n%s}\n", name, params, fn.body(1))
}

// params binds a function's parameters in sc, emits their defaults, and
// returns the JS parameter list. An explicit null, like a missing argument,
// takes the default, a constructor's included.
func (g *jsGen) params(fn *jsFn, sc *jsScope, fb *FunctionBase) string {
	var names []string
	bind := func(a *FieldDecl) {
		js := fn.local(a.Name.Name)
		v := sc.bind(a.Name.Name, js)
		v.ref = true
		names = append(names, nullParam(js, a.GetInferredType(), a.Value))
	}
	for _, a := range fb.Args {
		bind(a)
	}
	if fb.BlockParam != nil {
		bind(fb.BlockParam)
	}
	names = append(names, g.bindTypeParams(fn, sc, fb)...)
	// A default sees the parameters before its own, not its own or later
	// ones: those names still refer outward.
	dsc := newJSScope(sc.parent)
	for name, v := range sc.vars {
		if v.node != nil {
			dsc.vars[name] = v
		}
	}
	for _, a := range fb.Args {
		if a.Value == nil {
			dsc.vars[a.Name.Name] = sc.vars[a.Name.Name]
			continue
		}
		if isNullLiteral(a.Value) {
			// What a missing argument is already (see nullParam).
			dsc.vars[a.Name.Name] = sc.vars[a.Name.Name]
			continue
		}
		js := sc.vars[a.Name.Name].js
		if _, isBlock := a.Value.(*BlockArg); isBlock {
			// A named block parameter's default block, made like the
			// trailing block's (below).
			g.defaultBlock(fn, dsc, a.Value, js)
			dsc.vars[a.Name.Name] = sc.vars[a.Name.Name]
			continue
		}
		var v string
		lines := fn.capture(func() {
			v = g.expr(fn, dsc, a.Value)
		})
		dsc.vars[a.Name.Name] = sc.vars[a.Name.Name]
		if len(lines) == 0 {
			fn.emit(fmt.Sprintf("if (%s == null) %s = %s;", js, js, v))
			continue
		}
		fn.emit(fmt.Sprintf("if (%s == null) {", js))
		fn.emitLines(lines, 1)
		fn.emit("  " + js + " = " + v + ";")
		fn.emit("}")
	}
	if fb.BlockParam != nil && fb.BlockParam.Value != nil && !isNullLiteral(fb.BlockParam.Value) {
		g.defaultBlock(fn, dsc, fb.BlockParam.Value, sc.vars[fb.BlockParam.Name.Name].js)
	}
	return strings.Join(names, ", ")
}

// nullParam declares js, a parameter of type t with the default def, if any, in a
// JS parameter list. One that a call may leave out, with no default but null, is
// null then and not undefined: passed on, undefined would be an argument left out
// again, and take the default of the field or parameter it is passed for.
func nullParam(js string, t hm.Type, def Node) string {
	if def == nil && isNonNull(hm.ResolveWeak(t)) || def != nil && !isNullLiteral(def) {
		return js
	}
	return js + " = null"
}

// defaultBlock emits the default block def of the block parameter js, made
// when the call passes none. It is made at call entry: it sees the
// parameters before it (in dsc) as passed, not the body's later writes to
// them.
func (g *jsGen) defaultBlock(fn *jsFn, dsc *jsScope, def Node, js string) {
	bsc := newJSScope(dsc)
	var snaps []string
	if c := classBoundary(dsc); c != nil && fn.names["self"] > 0 {
		// self as of the call's entry too.
		snap := fn.local("self")
		snaps = append(snaps, "const "+snap+" = self;")
		bsc = &jsScope{parent: dsc, vars: map[string]*jsVar{}, class: c, self: snap}
	}
	for _, ref := range def.ReferencedSymbols() {
		if v, ok := dsc.vars[ref]; ok {
			if _, done := bsc.vars[ref]; !done {
				snap := fn.local(ref)
				snaps = append(snaps, "const "+snap+" = "+v.js+";")
				bsc.vars[ref] = &jsVar{js: snap, ref: v.ref}
			}
		}
	}
	lines := fn.capture(func() {
		v := g.expr(fn, bsc, def)
		fn.emit(js + " = " + v + ";")
	})
	lines = append(snaps, lines...)
	fn.emit(fmt.Sprintf("if (%s == null) {", js))
	fn.emitLines(lines, 1)
	fn.emit("}")
}

// Calls through an interface pass arguments in the interface's parameter
// order, but an implementation may declare them in another (only names
// must match). For a member some implementation reorders, every class
// satisfying the interface gets an interface-shaped alias that reorders the
// arguments for its own method, and calls through the interface call the
// alias. Calls on a class's own type stay positional in its order.

type jsIfaceMember struct {
	iface *Type
	name  string
}

// ifaceMethod returns the JS method a call of member name through a value
// of interface type tt calls: the member itself, or its alias when some
// class satisfying the interface orders its parameters differently.
func (g *jsGen) ifaceMethod(tt *Type, name string) string {
	iface := canonicalModule(tt).Origin()
	key := jsIfaceMember{iface, name}
	if alias, ok := g.ifaceAliases[key]; ok {
		if alias == "" {
			return name
		}
		return alias
	}
	ft := jsFnType(memberType(iface, name))
	want := paramNames(ft)
	block := ft != nil && ft.Block() != nil
	alias := ""
	types := len(fnTypeVars(ft)) > 0
	for _, d := range g.ifaceClasses(iface) {
		_, isObject := d.node.(*ObjectDecl)
		have, ok := g.declParams(d, name)
		// What its type variables stand for goes by the interface's too.
		if isObject && (types || g.classOf(d).takesTypes(name)) ||
			ok && (len(want) != 0 || block) && !sameParamOrder(have, want, block) {
			alias = fmt.Sprintf("$%s$i%d", name, len(g.aliasOrder))
			g.aliasOrder = append(g.aliasOrder, key)
			break
		}
	}
	g.ifaceAliases[key] = alias
	if alias == "" {
		return name
	}
	return alias
}

// ifaceClasses are the class declarations of the object types that satisfy
// iface.
func (g *jsGen) ifaceClasses(iface *Type) []*jsDecl {
	var decls []*jsDecl
	for typ, d := range g.types {
		if d.kind != jsDeclClass || typ.Kind != ObjectKind {
			continue
		}
		if typ.ImplementsInterface(iface) || iface.isStructural() && satisfies(typ, iface) {
			decls = append(decls, d)
		}
	}
	slices.SortFunc(decls, func(a, b *jsDecl) int { return strings.Compare(a.js, b.js) })
	return decls
}

// declParams are the names of the parameters, but the trailing block's, that
// the class d declares takes in its method or block field called name, if it
// has one.
func (g *jsGen) declParams(d *jsDecl, name string) (params []string, ok bool) {
	if _, ok := d.node.(*ObjectDecl); !ok {
		return nil, false
	}
	c := g.classOf(d)
	if f := c.methods[name]; f != nil {
		for _, a := range f.Args {
			params = append(params, a.Name.Name)
		}
		return params, true
	}
	if c.blockField(name) != nil {
		return paramNames(jsFnType(memberType(c.od.Inferred, name))), true
	}
	return nil, false
}

// sameParamOrder reports whether each argument the interface can pass is
// already in its slot in an implementation taking have, including the block
// after want.
func sameParamOrder(have, want []string, block bool) bool {
	if len(have) < len(want) || (block && len(have) != len(want)) {
		return false
	}
	for i, name := range want {
		if have[i] != name {
			return false
		}
	}
	return true
}

// ifaceAliasJS defines the aliases calls through interfaces use, on the
// classes emitted (a local type's on its base class, which each
// evaluation's class extends).
func (g *jsGen) ifaceAliasJS() string {
	var b strings.Builder
	for _, key := range g.aliasOrder {
		alias := g.ifaceAliases[key]
		ft := jsFnType(memberType(key.iface, key.name))
		want := paramNames(ft)
		block := ft != nil && ft.Block() != nil
		params := slices.Clone(want)
		if block {
			params = append(params, "$blk")
		}
		for i := range params {
			params[i] = "$" + params[i]
		}
		var types []string
		for i := range fnTypeVars(ft) {
			types = append(types, fmt.Sprintf("$T%d$", i))
		}
		for _, d := range g.ifaceClasses(key.iface) {
			if !d.emitted {
				continue
			}
			var args []string
			if m := g.classOf(d).methods[key.name]; len(want) == 0 && !block && (m == nil || g.classOf(d).getter(key.name)) {
				fmt.Fprintf(&b, "%s.prototype.%s = function () { return $prop(this, %s); };\n", d.js, alias, jsQuote(key.name))
				continue
			}
			if have, ok := g.declParams(d, key.name); ok {
				for _, name := range have {
					if slices.Contains(want, name) {
						args = append(args, "$"+name)
					} else {
						args = append(args, "void 0")
					}
				}
				if block {
					// Named as in params: "$" + "$blk", which no parameter
					// "$name" can be.
					args = append(args, "$$blk")
				}
				if own := g.implTypes(d, key.iface, key.name, ft, types); len(own) > 0 {
					fb := g.classOf(d).methods[key.name].FunctionBase
					for len(args) < fnWidth(fb.Inferred) {
						args = append(args, "void 0")
					}
					args = append(args, own...)
				}
			} else {
				// A method of another shape: called as the interface
				// orders its parameters.
				args = params
			}
			fmt.Fprintf(&b, "%s.prototype.%s = function (%s) { return this%s(%s); };\n",
				d.js, alias, strings.Join(append(slices.Clone(params), types...), ", "), jsMember(key.name), strings.Join(args, ", "))
		}
	}
	return b.String()
}

// funcBase is fd's function, or nil.
func funcBase(fd *FunDecl) *FunctionBase {
	if fd == nil {
		return nil
	}
	return &fd.FunctionBase
}

// declFunc is the function a call of a top-level function calls, or nil where
// it isn't known: d then holds a function value.
func declFunc(d *jsDecl) *FunctionBase {
	if d.mod.assigned[d.name] {
		// A call may be of what a statement put in its place.
		return nil
	}
	if f, ok := d.node.(*FieldDecl); ok {
		return funcBase(f.funDecl())
	}
	return nil
}

// A JS number can't say whether it is an Int or a Float (7 or 7.0), so the
// body of `halve[a: Numeric](x: a!): a! { x / 2 }` can't tell Int division
// from Float division by its operands: what its type parameter stands for in
// the call does (see jsgen_types.go). Where that isn't known, the operations
// that depend on it stop the program rather than guess.

// numericKind is the JS of which number a value of type t is where sc is:
// "true" for an Int, "false" for a Float, what the runtime makes of the type a
// Numeric type parameter stands for, or "" where nothing says.
func (g *jsGen) numericKind(sc *jsScope, t hm.Type) string {
	switch {
	case isType(t, IntType):
		return "true"
	case isType(t, FloatType):
		return "false"
	}
	tv, ok := numericVar(t)
	if !ok {
		return ""
	}
	v, ok := g.typeVar(sc, tv)
	if !ok {
		return ""
	}
	return "$isInt(" + v.js + ")"
}

// classBoundary returns the class whose members sc sees, if any.
func classBoundary(sc *jsScope) *jsClass {
	for s := sc; s != nil; s = s.parent {
		if s.class != nil {
			return s.class
		}
	}
	return nil
}

// functionBody emits a function's body, returning its value.
func (g *jsGen) functionBody(fn *jsFn, sc *jsScope, body Node) {
	v := g.expr(fn, sc, body)
	fn.emit("return " + v + ";")
}

// jsReserved are the words JS reserves, which Dang names may use.
var jsReserved = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`break case catch class const continue debugger default delete do else
		enum export extends false finally for function if import in instanceof new null return super
		switch this throw true try typeof var void while with yield let static implements interface
		package private protected public await arguments eval undefined NaN Infinity self`) {
		jsReserved[w] = true
	}
}

// jsIdent turns a Dang name into a JS identifier for a local.
func jsIdent(name string) string {
	if jsReserved[name] {
		return name + "$"
	}
	return name
}

// jsMember is a property access.
func jsMember(name string) string {
	return "." + name
}

// jsPropName is the key of a member in a class body or an object literal: a
// computed one for the names that say something else to JS there.
func jsPropName(name string) string {
	switch name {
	case "constructor", "__proto__":
		return "[" + jsQuote(name) + "]"
	}
	return name
}
