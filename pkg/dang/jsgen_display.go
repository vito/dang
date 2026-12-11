package dang

import (
	"fmt"
	"slices"
	"strings"

	"github.com/vito/dang/v2/pkg/hm"
)

// Display. A JS number can't say whether it is an Int or a Float holding an
// integral value, which Dang shows as 2.0 where an Int shows as 2. So a value
// is displayed (toString, interpolation, print, join) by a shape built from
// its static type, which says where its Floats are, all the way down: the
// runtime's $reprAs (js/runtime.js) reads it. A shape is JS:
//
//	0            the value as it is: a number is an Int; a record or a class
//	             instance shows its fields as the shapes it carries say
//	             ($floatFields, $meta)
//	"f"          a Float
//	["l", s]     a list of values of shape s; ["m", s] a map
//	{k: s, ...}  a record or class instance, field k shown as s; with "$n",
//	             a GraphQL input object, shown as a call to the type it names
//	"?"          a value whose type isn't known here: a number holding an
//	             integer stops the program rather than guess
//
// A type variable's shape is known where the generic function it belongs to
// is called directly: the call passes it, after the function's arguments,
// as it passes a Numeric parameter's kind (see numericArgs). Called through
// a function value or an interface, or in a generic type's own code, it is
// "?".

// display renders a value as interpolation and toString do.
func (g *jsGen) display(sc *jsScope, js string, t hm.Type) string {
	nn := isNonNull(t)
	switch {
	case isType(t, StringType) && nn:
		return js
	case isType(t, FloatType):
		return "$dispFloat(" + js + ")"
	case isType(t, IntType) && nn:
		return "String(" + js + ")"
	}
	if shape := g.dispShape(sc, t); shape != "0" {
		return "$dispAs(" + shape + ", " + js + ")"
	}
	return "$disp(" + js + ")"
}

// dispShape is the JS of the display shape of values of type t where sc
// is, "0" for one that shows as it is.
func (g *jsGen) dispShape(sc *jsScope, t hm.Type) string {
	return g.shapeOf(sc, t, &shapeCtx{seen: map[*Type]string{}})
}

// fieldShapes renders the shapes of a record's or class's fields, as
// $floatFields and $meta take them: those that aren't "0", by name, or ""
// for none.
func (g *jsGen) fieldShapes(sc *jsScope, names []string, typeOf func(string) hm.Type) string {
	var parts []string
	for _, name := range names {
		if s := g.dispShape(sc, typeOf(name)); s != "0" {
			parts = append(parts, jsQuote(name)+": "+s)
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return "{" + strings.Join(parts, ", ") + "}"
}

// shapeCtx tracks the generic instances a shape is being built for: a
// recursive one (a Tree[Float!] holding a list of them) refers back to
// itself, through the JS parameter seen names.
type shapeCtx struct {
	seen  map[*Type]string
	depth int
}

func (g *jsGen) shapeOf(sc *jsScope, t hm.Type, ctx *shapeCtx) string {
	t = baseType(t)
	switch v := t.(type) {
	case nil:
		return "0"
	case hm.TypeVariable, hm.NullableTypeVariable:
		return g.varShape(sc, t)
	case ListType:
		return wrapShape("l", g.shapeOf(sc, v.Type, ctx))
	case GraphQLListType:
		return wrapShape("l", g.shapeOf(sc, v.Type, ctx))
	case MapType:
		return wrapShape("m", g.shapeOf(sc, v.Type, ctx))
	case *Type:
		return g.namedShape(sc, v, ctx)
	}
	return "0"
}

func wrapShape(kind, elem string) string {
	if elem == "0" {
		return "0"
	}
	return `["` + kind + `", ` + elem + `]`
}

// namedShape is the shape of a named type's values, or a record's. A class
// instance carries its fields' shapes, except where they are its type
// parameters', which only an instance's type (Box[Float!]) says.
func (g *jsGen) namedShape(sc *jsScope, t *Type, ctx *shapeCtx) string {
	if t == FloatType {
		return `"f"`
	}
	if t.Kind == InputKind && t.Named != "" && !t.IsMeta() {
		// An input object is a record here (see $input), which shows as
		// the call to its type, as the interpreter shows it; its fields
		// show by the shapes it carries.
		return `{"$n": ` + jsQuote(t.Named) + `}`
	}
	if t.Kind != ObjectKind {
		return "0"
	}
	if t.Named == "" && t.metaOf == nil {
		// A record: its fields, where any needs a shape.
		var parts []string
		for _, f := range t.AsRecord().Fields {
			ft, _ := f.Value.Type()
			if s := g.shapeOf(sc, ft, ctx); s != "0" {
				parts = append(parts, jsQuote(f.Key)+": "+s)
			}
		}
		if len(parts) == 0 {
			return "0"
		}
		return "{" + strings.Join(parts, ", ") + "}"
	}
	if t.Origin() == t || len(t.TypeArgs()) == 0 {
		return "0"
	}
	if self, ok := ctx.seen[t]; ok {
		return self
	}
	if ctx.depth > 8 {
		// A type nesting its own instance in a bigger one, endlessly
		// (Tree[a] holding a Tree[[a]]): its own field shapes, where
		// they're known.
		return "0"
	}
	c := g.classOfType(t)
	if c == nil || c.od == nil {
		return "0"
	}
	self := fmt.Sprintf("$s%d", len(ctx.seen))
	ctx.seen[t] = self
	ctx.depth++
	// Every field: one whose own shape is "?" is known here, even as 0.
	var parts []string
	for _, f := range c.stored {
		parts = append(parts, jsQuote(f.Name.Name)+": "+g.shapeOf(sc, memberType(t, f.Name.Name), ctx))
	}
	ctx.depth--
	delete(ctx.seen, t)
	obj := "{" + strings.Join(parts, ", ") + "}"
	if strings.Contains(obj, self) {
		return "((" + self + ") => Object.assign(" + self + ", " + obj + "))({})"
	}
	return obj
}

// varShape is the shape of a type variable's values where sc is: the
// argument its generic function was called with, if sc sees one.
func (g *jsGen) varShape(sc *jsScope, t hm.Type) string {
	if _, ok := numericVar(t); ok {
		switch kind := g.numericKind(sc, t); kind {
		case "true":
			return "0"
		case "false":
			return `"f"`
		case "":
			// A generic type's Numeric parameter: its factory's
			// display shape, if sc sees one.
		default:
			return "$numShape(" + kind + ")"
		}
	}
	tv, ok := typeVarOf(t)
	if !ok || !tv.IsRigid() {
		return `"?"`
	}
	key := displayKey(tv)
	for s := sc; s != nil; s = s.parent {
		if v, ok := s.vars[key]; ok {
			return v.js
		}
	}
	return `"?"`
}

// classDisplayParams are the type parameters of c's type, if it is
// generic: its factory takes the display shape of each one's values after
// its parameters, and records its fields' shapes on the instance it makes
// (see instanceShapes), so that the instance displays by them wherever it
// goes, as an interface's value too.
func classDisplayParams(c *jsClass) []hm.TypeVariable {
	if c == nil || c.od == nil || c.od.Inferred == nil || !c.od.Inferred.IsGeneric() {
		return nil
	}
	return c.od.Inferred.TypeParams()
}

// bindClassDisplayParams binds the factory's parameters for c's type
// parameters in sc, returning their JS names.
func bindClassDisplayParams(fn *jsFn, sc *jsScope, c *jsClass) []string {
	var names []string
	for _, tv := range classDisplayParams(c) {
		js := fn.local("$dsp")
		sc.bind(displayKey(tv), js)
		names = append(names, js)
	}
	return names
}

// instanceShapes wraps made, the JS making an instance of c in its factory
// (sc), to record its fields' shapes as its type parameters' make them, or
// returns it as it is when they say no more than the class's own.
func (g *jsGen) instanceShapes(sc *jsScope, c *jsClass, made string) string {
	if len(classDisplayParams(c)) == 0 {
		return made
	}
	names := make([]string, len(c.stored))
	for i, f := range c.stored {
		names[i] = f.Name.Name
	}
	typeOf := func(name string) hm.Type { return memberType(c.od.Inferred, name) }
	shapes := g.fieldShapes(sc, names, typeOf)
	if shapes == g.fieldShapes(nil, names, typeOf) {
		return made
	}
	return "$instShapes(" + made + ", " + shapes + ")"
}

// factoryWidth is how many parameters c's factory takes before the
// display shapes of its type parameters.
func factoryWidth(c *jsClass) int {
	if c.ctor != nil {
		n := len(c.ctor.Args)
		if c.ctor.BlockParam != nil {
			n++
		}
		return n
	}
	return len(c.od.extractConstructorParameters())
}

// ctorArgs compiles the arguments of call c of the factory of cls, with the
// display shapes of what its type parameters stand for in the call, read
// off the instance type it makes.
func (g *jsGen) ctorArgs(fn *jsFn, sc *jsScope, c *FunCall, params []string, cls *jsClass) string {
	vars := classDisplayParams(cls)
	if len(vars) == 0 || c == nil {
		return g.callArgs(fn, sc, c, params)
	}
	hidden := make([]string, len(vars))
	inst := namedType(c.GetInferredType())
	for i := range vars {
		hidden[i] = "void 0"
		if inst != nil && inst.Origin() == cls.od.Inferred && i < len(inst.TypeArgs()) {
			if s := g.dispShape(sc, inst.TypeArgs()[i]); s != `"?"` {
				hidden[i] = s
			}
		}
	}
	args := g.callArgSlots(fn, sc, c, params)
	if c.BlockArg != nil {
		args = append(args, g.blockArg(fn, sc, c.BlockArg))
	}
	for len(args) < factoryWidth(cls) {
		args = append(args, "")
	}
	args = append(args, hidden...)
	for i := range args {
		if args[i] == "" {
			args[i] = "void 0"
		}
	}
	return strings.Join(args, ", ")
}

// typeVarOf returns the type variable t is, nullable or not.
func typeVarOf(t hm.Type) (hm.TypeVariable, bool) {
	inner, _ := stripNonNull(hm.ResolveWeak(t))
	switch v := inner.(type) {
	case hm.TypeVariable:
		return v, true
	case hm.NullableTypeVariable:
		return v.TypeVariable, true
	}
	return 0, false
}

// displayKey is the scope name of the argument giving the display shape of
// tv's values, however the variable is written (see numericKey).
func displayKey(tv hm.TypeVariable) string {
	return fmt.Sprintf("$dsp:%v", hm.Rigid(tv.Unbounded()))
}

// displayParams are the type variables of fb's signature, other than its
// Numeric type parameters (see numericParams), each of which takes the
// display shape of its values as an argument after fb's parameters and
// Numeric kinds: in order, by name.
func displayParams(fb *FunctionBase) []hm.TypeVariable {
	if fb == nil || fb.Inferred == nil {
		return nil
	}
	numeric := map[string]bool{}
	for _, tv := range numericParams(fb) {
		numeric[tv.Unbounded().String()] = true
	}
	byName := map[string]hm.TypeVariable{}
	typeVarsOf(fb.Inferred, func(tv hm.TypeVariable) {
		if tv.IsRigid() || tv.IsWeak() {
			return
		}
		name := tv.Unbounded().String()
		if numeric[name] {
			return
		}
		if _, ok := byName[name]; !ok {
			byName[name] = tv
		}
	})
	names := make([]string, 0, len(byName))
	for name := range byName {
		names = append(names, name)
	}
	slices.Sort(names)
	vars := make([]hm.TypeVariable, len(names))
	for i, name := range names {
		vars[i] = byName[name]
	}
	return vars
}

// displayArgs are the display shapes of what fb's type variables (see
// displayParams) stand for in call c, "void 0" where that isn't known here.
func (g *jsGen) displayArgs(sc *jsScope, fb *FunctionBase, c *FunCall) []string {
	vars := displayParams(fb)
	if len(vars) == 0 {
		return nil
	}
	subs := map[string]hm.Type{}
	// The callee's type as the call instantiates it, then its arguments'
	// and result's types.
	bindDisplayVars(subs, fb.Inferred, c.Fun.GetInferredType(), 0)
	if rec, ok := fb.Inferred.Arg().(*RecordType); ok {
		pos := 0
		for _, a := range c.Args {
			key := a.Key
			if key == "" && a.Positional && pos < len(rec.Fields) {
				key = rec.Fields[pos].Key
			}
			if a.Positional {
				pos++
			}
			if scheme, ok := rec.SchemeOf(key); ok {
				declared, _ := scheme.Type()
				bindDisplayVars(subs, declared, staticType(a.Value), 0)
			} else if block := fb.Inferred.Block(); block != nil && key == c.blockKey {
				// The trailing block, by name.
				bindDisplayVars(subs, block, staticType(a.Value), 0)
			}
		}
	}
	if block := fb.Inferred.Block(); block != nil && c.BlockArg != nil {
		bindDisplayVars(subs, block, c.BlockArg.GetInferredType(), 0)
	}
	bindDisplayVars(subs, fb.Inferred.Ret(false), c.GetInferredType(), 0)
	args := make([]string, len(vars))
	for i, tv := range vars {
		args[i] = "void 0"
		if t, ok := subs[displayKey(tv)]; ok {
			if s := g.dispShape(sc, t); s != `"?"` {
				args[i] = s
			}
		}
	}
	return args
}

// bindDisplayVars records in subs, by displayKey, what the type variables of
// declared stand for in actual, the type of a value given for it. An
// unknown (a flexible variable, a null's type) says nothing.
func bindDisplayVars(subs map[string]hm.Type, declared, actual hm.Type, depth int) {
	if declared == nil || actual == nil || depth > 16 {
		return
	}
	declared, actual = hm.ResolveWeak(declared), hm.ResolveWeak(actual)
	if nn, ok := declared.(hm.NonNullType); ok {
		declared = nn.Type
	}
	if nn, ok := actual.(hm.NonNullType); ok {
		actual = nn.Type
	}
	if tv, ok := typeVarOf(declared); ok {
		if av, isVar := typeVarOf(actual); isVar && !av.IsRigid() {
			return
		}
		if _, done := subs[displayKey(tv)]; !done {
			subs[displayKey(tv)] = actual
		}
		return
	}
	switch d := declared.(type) {
	case ListType:
		switch a := actual.(type) {
		case ListType:
			bindDisplayVars(subs, d.Type, a.Type, depth+1)
		case GraphQLListType:
			bindDisplayVars(subs, d.Type, a.Type, depth+1)
		}
	case MapType:
		if a, ok := actual.(MapType); ok {
			bindDisplayVars(subs, d.Type, a.Type, depth+1)
		}
	case *hm.FunctionType:
		a := jsFnType(actual)
		if a == nil {
			return
		}
		bindDisplayVars(subs, d.Arg(), a.Arg(), depth+1)
		bindDisplayVars(subs, d.Ret(false), a.Ret(false), depth+1)
		if d.Block() != nil && a.Block() != nil {
			bindDisplayVars(subs, d.Block(), a.Block(), depth+1)
		}
	case hm.NullableFunctionType:
		bindDisplayVars(subs, d.Fn, actual, depth+1)
	case *RecordType:
		a, ok := actual.(*RecordType)
		if !ok {
			return
		}
		for _, f := range d.Fields {
			if s, ok := a.SchemeOf(f.Key); ok {
				dt, _ := f.Value.Type()
				at, _ := s.Type()
				bindDisplayVars(subs, dt, at, depth+1)
			}
		}
	case *Type:
		a, ok := actual.(*Type)
		if !ok {
			return
		}
		if d.Named == "" && a.Named == "" {
			bindDisplayVars(subs, d.AsRecord(), a.AsRecord(), depth+1)
			return
		}
		if d.Origin() == a.Origin() {
			dargs, aargs := d.TypeArgs(), a.TypeArgs()
			for i := range dargs {
				if i < len(aargs) {
					bindDisplayVars(subs, dargs[i], aargs[i], depth+1)
				}
			}
		}
	}
}
