package dang

import (
	"fmt"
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
//	{k: s, ...}  a record or class instance, field k shown as s
//	["u", n, l, m, o]  a union: a number shown as n, a list as l, a map as m
//	             and anything else as o
//	"?"          a value whose type isn't known here: a number holding an
//	             integer stops the program rather than guess
//
// A type variable's shape is that of the type it stands for, which the
// enclosing function is passed or the receiver keeps (see jsgen_types.go), or
// "?" where neither says.

// display renders a value as interpolation and toString do.
func (g *jsGen) display(sc *jsScope, js string, t hm.Type) string {
	g.showsFns(t)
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
	case GraphQLListType:
		return wrapShape("l", g.shapeOf(sc, v.Type, ctx))
	case *hm.UnionType:
		return g.unionShape(sc, v.Options, ctx)
	case *Type:
		if elem, ok := ListElem(v); ok {
			return wrapShape("l", g.shapeOf(sc, elem, ctx))
		}
		if val, ok := MapElem(v); ok {
			return wrapShape("m", g.shapeOf(sc, val, ctx))
		}
		return g.namedShape(sc, v, ctx)
	}
	return "0"
}

// unionShape is the shape of values each of one of the types options: a number,
// a list, a map and an object can be told apart, so each shows as its own kind's
// options say. A number that may be an Int or a Float shows as neither. What a
// type variable stands for may be any of these, which only the runtime sorts
// ($unionShape), where sc sees what that is.
func (g *jsGen) unionShape(sc *jsScope, options []hm.Type, ctx *shapeCtx) string {
	var u unionKinds
	u.add(options)
	if len(u.vars) > 0 {
		if len(u.vars) == 1 && !u.ints && !u.floats && len(u.lists)+len(u.maps)+len(u.objects) == 0 {
			return g.varShape(sc, u.vars[0])
		}
		for _, v := range u.vars {
			if g.varShape(sc, v) == `"?"` {
				return `"?"`
			}
		}
		types := make([]string, len(options))
		for i, o := range options {
			types[i] = g.shownType(sc, o, ctx)
		}
		return "$unionShape([" + strings.Join(types, ", ") + "])"
	}
	num, list, m, object := "0", "0", "0", "0"
	switch {
	case u.ints && u.floats:
		num = `"?"`
	case u.floats:
		num = `"f"`
	}
	if len(u.lists) > 0 {
		list = wrapShape("l", g.unionShape(sc, u.lists, ctx))
	}
	if len(u.maps) > 0 {
		m = wrapShape("m", g.unionShape(sc, u.maps, ctx))
	}
	if len(u.objects) == 1 {
		// Of several, each shows as the shapes it carries say.
		object = g.namedShape(sc, u.objects[0], ctx)
	}
	needed := "0"
	for _, s := range []string{num, list, m, object} {
		switch {
		case s == "0":
		case needed != "0" || s == `"?"` && len(u.lists)+len(u.maps) > 0:
			return `["u", ` + strings.Join([]string{num, list, m, object}, ", ") + `]`
		default:
			needed = s
		}
	}
	return needed
}

// unionKinds sorts a union's options by what the runtime can tell their values
// are: numbers, lists (by their elements' types), maps (by their values'), and
// objects. Anything else shows as it is.
type unionKinds struct {
	ints, floats bool
	lists, maps  []hm.Type
	objects      []*Type
	vars         []hm.Type
}

func (u *unionKinds) add(options []hm.Type) {
	for _, o := range options {
		switch v := baseType(o).(type) {
		case hm.TypeVariable, hm.NullableTypeVariable:
			u.vars = append(u.vars, o)
		case GraphQLListType:
			u.lists = append(u.lists, v.Type)
		case *hm.UnionType:
			u.add(v.Options)
		case *Type:
			if elem, ok := ListElem(v); ok {
				u.lists = append(u.lists, elem)
			} else if val, ok := MapElem(v); ok {
				u.maps = append(u.maps, val)
			} else if v == IntType {
				u.ints = true
			} else if v == FloatType {
				u.floats = true
			} else if v.Kind != ScalarKind && v.Kind != EnumKind {
				u.objects = append(u.objects, v)
			}
		}
	}
}

// shownType is the type t at runtime (see typeOf) as far as how its values show
// goes: null or not is the same, and an instance of a generic type is one of the
// shape its type arguments make it, which typeOf leaves out.
func (g *jsGen) shownType(sc *jsScope, t hm.Type, ctx *shapeCtx) string {
	t = baseType(t)
	if !recordHoldsVars(t) {
		return g.typeOf(sc, t).js
	}
	switch v := t.(type) {
	case GraphQLListType:
		return "$tlist(" + g.shownType(sc, v.Type, ctx) + ")"
	case *hm.UnionType:
		types := make([]string, len(v.Options))
		for i, o := range v.Options {
			types[i] = g.shownType(sc, o, ctx)
		}
		return "$tunion(" + strings.Join(types, ", ") + ")"
	case *Type:
		if elem, ok := ListElem(v); ok {
			return "$tlist(" + g.shownType(sc, elem, ctx) + ")"
		}
		if val, ok := MapElem(v); ok {
			return "$tmap(" + g.shownType(sc, val, ctx) + ")"
		}
		return "$tname(" + g.namedShape(sc, v, ctx) + ")"
	}
	return g.typeOf(sc, t).js
}

// inputShapes are the shapes a GraphQL input object of type in carries, for
// its fields names, with the name of its type, "$n": a record here, it shows as
// the call to it, as the interpreter shows it.
func (g *jsGen) inputShapes(in *Type, names []string) string {
	named := `{"$n": ` + jsQuote(in.Named)
	if shapes := g.fieldShapes(nil, names, func(name string) hm.Type { return memberType(in, name) }); shapes != "" {
		return named + ", " + shapes[1:]
	}
	return named + "}"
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

// varShape is the shape of a type variable's values where sc is: that of the
// type it stands for, if sc sees what that is.
func (g *jsGen) varShape(sc *jsScope, t hm.Type) string {
	if tv, ok := typeVarOf(t); ok {
		if v, ok := g.typeVar(sc, tv); ok {
			return "$shapeOf(" + v.js + ")"
		}
	}
	return `"?"`
}

// instance wraps made, the JS making an instance of c in its factory (sc), to
// keep what the type parameters of its type stand for, and to show its fields
// as those make them, wherever it goes, as an interface's value too.
func (g *jsGen) instance(sc *jsScope, c *jsClass, made string) string {
	vars := classVars(c)
	if len(vars) == 0 {
		return made
	}
	types := make([]string, len(c.od.Inferred.typeParams))
	for i := range types {
		types[i] = "void 0"
	}
	for _, cv := range vars {
		if v, ok := g.typeVar(sc, cv.tv); ok {
			types[cv.index] = v.js
		}
	}
	names := make([]string, len(c.stored))
	for i, f := range c.stored {
		names[i] = f.Name.Name
	}
	typeOf := func(name string) hm.Type { return memberType(c.od.Inferred, name) }
	shapes := g.fieldShapes(sc, names, typeOf)
	if shapes == g.fieldShapes(nil, names, typeOf) {
		shapes = "void 0"
	} else if c.widens() {
		// Of its types, which a write may change (see writtenAs).
		params := make([]string, len(types))
		for i, t := range types {
			params[i] = t
			if t == "void 0" {
				params[i] = fmt.Sprintf("$_%d", i)
			}
		}
		shapes = "(" + strings.Join(params, ", ") + ") => (" + shapes + ")"
	}
	return "$inst(" + made + ", [" + strings.Join(types, ", ") + "], " + shapes + ")"
}

// factoryWidth is how many parameters c's factory takes before what its type
// parameters stand for.
func factoryWidth(c *jsClass) int {
	return len(c.ctorParams())
}

// ctorArgs compiles the arguments of call c of the factory of cls, with what
// its type parameters stand for in the call, read off the instance it makes.
func (g *jsGen) ctorArgs(fn *jsFn, sc *jsScope, c *FunCall, params []string, cls *jsClass) string {
	if len(classVars(cls)) == 0 || c == nil {
		return g.callArgs(fn, sc, c, params)
	}
	made := c.GetInferredType()
	if c.checked != nil {
		made = c.checked.ReturnType()
	}
	hidden := g.ctorTypeArgs(sc, c, cls, made)
	inst := namedType(made)
	args := g.callArgSlots(fn, sc, c, params)
	if cls.ctor == nil && inst != nil && inst.Origin() == cls.od.Inferred {
		for i, p := range cls.ctorParams() {
			if i >= len(args) || args[i] == "" || p.IsBlockParam {
				continue
			}
			if nullTakesDefault(p, p.GetInferredType()) && !nullTakesDefault(p, memberType(inst, p.Name.Name)) {
				// A field of the type parameter that is Decoded here: it
				// holds null as data, which the factory doesn't take for
				// a missing argument.
				args[i] = "(" + args[i] + " ?? $nullData())"
			}
		}
	}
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
