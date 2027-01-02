package dang

import (
	"fmt"
	"slices"
	"strings"

	"github.com/vito/dang/v2/pkg/hm"
)

// Custom scalars and statics in the JS backend.
//
// A custom scalar is a string at runtime, but for a schema's whose value isn't
// one ($ScalarData in js/runtime.js). Its new() hook is a function of
// the raw string returning the canonical one, which runs wherever the
// interpreter materializes a String as the scalar (a Coerce into it) and at
// explicit construction. Its methods are functions of the receiver and the
// method's parameters, dispatched by the receiver's static type like builtin
// methods; each is its own declaration, emitted when used.
//
// A type's self { } members are a singleton namespace object: an instance of
// a class like an object type's, whose stored fields are initialized on first
// use (and before its module's statements run, as the interpreter computes
// them with the declaration) and whose methods see the namespace as self. A
// static method's writes to self fork it, as an instance method's do.

// scalarClass collects a scalar body's methods and new() hook.
func (g *jsGen) scalarClass(d *jsDecl, s *ScalarDecl) {
	c := &jsClass{decl: d, methods: map[string]*FunDecl{}, scalar: true, methodDecls: map[string]*jsDecl{}}
	for _, form := range s.Value.Forms {
		switch f := form.(type) {
		case *FieldDecl:
			fd := f.funDecl()
			if fd == nil {
				g.failAt(f, "scalar member %s is not a method", f.Name.Name)
				continue
			}
			c.addMethod(f.Name.Name, fd, nil)
			c.methodDecls[f.Name.Name] = &jsDecl{
				mod:   d.mod,
				file:  d.file,
				name:  d.name + "." + f.Name.Name,
				node:  f,
				kind:  jsDeclScalarMethod,
				js:    d.js + "$" + f.Name.Name,
				class: c,
			}
		case *NewConstructorDecl:
			c.ctor = f
		case *SelfBlockDecl:
			// Statics: see addStatics.
		default:
			g.failAt(form, "unsupported form in scalar body: %T", form)
		}
	}
	d.class = c
}

// addStatics registers a type's self { } members, if it declares any.
func (g *jsGen) addStatics(owner *jsDecl, t *Type, body *Block) {
	forms := staticForms(body)
	if len(forms) == 0 || t == nil {
		return
	}
	st := &jsDecl{mod: owner.mod, file: owner.file, name: owner.name, kind: jsDeclStatics, js: owner.js + "$statics", within: owner.within}
	c := &jsClass{decl: st, methods: map[string]*FunDecl{}, meta: t.MetaType()}
	for _, form := range forms {
		f, ok := form.(*FieldDecl)
		if !ok {
			if !g.addInner(c, form) {
				g.failAt(form, "unsupported form in self { }: %T", form)
			}
			continue
		}
		if fd := f.funDecl(); fd != nil {
			c.addMethod(f.Name.Name, fd, nil)
		} else {
			c.stored = append(c.stored, f)
			c.looping = c.looping || mayHoldObjects(f.GetInferredType())
			c.unlike = c.unlike || mayDifferFromItself(f.GetInferredType())
		}
	}
	g.looping = g.looping || c.looping
	st.class = c
	owner.statics = st
	g.types[t.MetaType()] = st
}

// mayHoldObjects reports whether a value of type t may be or hold an object,
// and so lead back to statics that hold it.
func mayHoldObjects(t hm.Type) bool {
	tt := namedType(t)
	if tt == nil {
		return true
	}
	for _, collection := range []*Type{ListTypeModule, MapTypeModule} {
		if elem, ok := elemOf(collection, tt); ok {
			return mayHoldObjects(elem)
		}
	}
	return tt.Kind != ScalarKind && tt.Kind != EnumKind
}

// mayDifferFromItself reports whether a value of type t may not equal itself:
// NaN, a list or map that holds a function, or one that holds such a value. An
// object always does, being the same one.
func mayDifferFromItself(t hm.Type) bool {
	switch v := baseType(t).(type) {
	case nil, hm.TypeVariable, hm.NullableTypeVariable, *hm.FunctionType, hm.NullableFunctionType:
		return true
	case GraphQLListType:
		return mayDifferFromItself(v.Type)
	case *hm.UnionType:
		return slices.ContainsFunc(v.Options, mayDifferFromItself)
	case *Type:
		for _, collection := range []*Type{ListTypeModule, MapTypeModule} {
			if elem, ok := elemOf(collection, v); ok {
				return mayDifferFromItself(elem)
			}
		}
		return v == FloatType
	}
	return false
}

// recordType is js, a record just made of type t, saying how t is written, in a
// program where a value may hold itself: encoding one names the type of what
// comes round (see $holdsItself in js/runtime.js). One that leads to no object
// says nothing.
func (g *jsGen) recordType(js string, t *Type) string {
	if !g.looping || t == nil {
		return js
	}
	for _, f := range t.AsRecord().Fields {
		if ft, _ := f.Value.Type(); ft != nil && mayHoldObjects(ft) {
			return "$recordType(" + js + ", " + jsQuote(t.String()) + ")"
		}
	}
	return js
}

// staticsOf returns the statics namespace of a type, emitting it, or nil.
func (g *jsGen) staticsOf(t *Type) *jsDecl {
	d := g.declOfType(t)
	if d == nil || d.statics == nil {
		return nil
	}
	g.use(d.statics)
	return d.statics
}

// scalarMethod returns the Dang-defined method name of a value of type t,
// a custom scalar, emitting it; nil when t has no such method. A builtin
// registered on the scalar's own type wins, as in the interpreter.
func (g *jsGen) scalarMethod(t hm.Type, name string) *jsDecl {
	tt := namedType(t)
	if tt == nil || tt.Kind != ScalarKind {
		return nil
	}
	if _, builtin := LookupMethod(tt, name); builtin {
		return nil
	}
	d := g.declOfType(tt)
	if d == nil || d.kind != jsDeclScalar {
		return nil
	}
	md := d.class.methodDecls[name]
	if md == nil {
		return nil
	}
	g.use(md)
	return md
}

// scalarMember reads a scalar method off recv: its result when called,
// else the method bound to recv.
func (g *jsGen) scalarMember(md *jsDecl, recv string, called bool) string {
	g.use(md)
	if called {
		return md.js + "(" + recv + ")"
	}
	f := md.node.(*FieldDecl).funDecl()
	return fmt.Sprintf("$bindGeneric(%s, %s, %d)", md.js, recv, fnWidth(f.FunctionBase.Inferred))
}

// joinArgs prepends a receiver to a compiled argument list.
func joinArgs(recv, args string) string {
	if args == "" {
		return recv
	}
	return recv + ", " + args
}

// jsGoScalarHooks are the runtime counterparts of builtin scalars' Go-native
// new() hooks (Type.GoScalarHook).
var jsGoScalarHooks = map[*Type]string{
	RegexpType: "$hooks.Regexp",
	JSONModule: "$hooks.JSON",
}

// scalarHook returns the JS function of a scalar's new() hook, emitting it,
// or "" when t has none. Code at n needs it: a hook the JS backend lacks
// fails there.
func (g *jsGen) scalarHook(n SourceLocatable, t *Type) string {
	if hook, ok := jsGoScalarHooks[t]; ok {
		return hook
	}
	if t.GoScalarHook() != nil {
		if c, ok := n.(*Coerce); ok && literalOnly(c.Expr) {
			// The type checker ran the hook on the literal text
			// (checkLiterals), and it gives back what it is given.
			return ""
		}
		// YAML and TOML: validating them is decoding them.
		msg := jsUnsupportedStatic(t)
		if msg == "" {
			msg = t.Named + " values are not supported by the JS backend yet"
		}
		g.failAt(n, "%s", msg)
		return ""
	}
	d := g.declOfType(t)
	if d == nil || d.kind != jsDeclScalar || d.class.ctor == nil {
		return ""
	}
	g.use(d)
	return d.js
}

// literalOnly reports whether n's strings are all literal text, which
// checkLiterals validates statically: a string literal, or lists, maps and a
// block's tail of them.
func literalOnly(n Node) bool {
	switch v := n.(type) {
	case *List:
		for _, el := range v.Elements {
			if !literalOnly(el) {
				return false
			}
		}
		return true
	case *MapLiteral:
		for _, entry := range v.Entries {
			if !literalOnly(entry.Value) {
				return false
			}
		}
		return true
	case *Block:
		return len(v.Forms) > 0 && literalOnly(v.Forms[len(v.Forms)-1])
	}
	_, ok := literalText(n)
	return ok
}

// builtinScalarCtor returns the hook constructing a builtin scalar (like
// Regexp("a+")) when name, not bound in Dang, calls one; else "".
func builtinScalarCtor(name string, ft *hm.FunctionType) string {
	if ft == nil {
		return ""
	}
	t := namedType(ft.Ret(false))
	if t == nil || t.Named != name {
		return ""
	}
	return jsGoScalarHooks[t]
}

// emitScalarHook emits a scalar's new() hook, if it has one. It has no
// self: a bare sibling method call passes null for one.
func (g *jsGen) emitScalarHook(d *jsDecl) string {
	c := d.class
	nd := c.ctor
	if nd == nil {
		return ""
	}
	fn := g.newFn(nil, d.file, false)
	fn.class = c
	boundary := &jsScope{vars: map[string]*jsVar{}, class: c, self: "null"}
	sc := newJSScope(boundary)
	if g.handles {
		// It has no row to declare what it emits.
		fn.emitRow = []string{}
	}
	params := g.params(fn, sc, &FunctionBase{Args: nd.Args})
	last := g.blockForms(fn, sc, nd.BodyBlock.Forms)
	fn.emit("return " + last + ";")
	return fmt.Sprintf("function %s(%s) {\n%s}\n", d.js, params, fn.body(1))
}

// emitScalarMethod emits one scalar method as a function of its receiver.
func (g *jsGen) emitScalarMethod(d *jsDecl) string {
	f := d.node.(*FieldDecl).funDecl()
	fn := g.newFn(nil, d.file, false)
	fn.class = d.class
	boundary := &jsScope{vars: map[string]*jsVar{}, class: d.class}
	sc := newJSScope(boundary)
	fn.names["self"] = 1
	g.boundEmits(fn, &f.FunctionBase)
	params := g.params(fn, sc, &f.FunctionBase)
	g.functionBody(fn, sc, f.FunctionBase.Body)
	return fmt.Sprintf("function %s(%s) {\n%s}\n", d.js, joinArgs("self", params), fn.body(1))
}

// emitStatics emits a type's statics: their class, and the function
// returning the namespace, which initializes it on first use. The stored
// fields are computed in dependency order, seeing the namespace as self.
//
// For a type declared in another's body, the function computes them each time
// that body is evaluated, once the outer type's constructor calls it: what reads
// them reads the latest ones whole (see staticsRef), as the interpreter keeps
// them with the type (see evalStatics).
func (g *jsGen) emitStatics(d *jsDecl) string {
	c := d.class
	cls := d.js + "$C"
	var b strings.Builder
	fmt.Fprintf(&b, "class %s {\n", cls)
	args := make([]string, len(c.stored))
	stored := map[string]*FieldDecl{}
	for i, f := range c.stored {
		args[i] = "this" + jsMember(f.Name.Name)
		stored[f.Name.Name] = f
	}
	// In the order the namespace's type has them, which encoding follows: not
	// the one they are written in where only some say their types.
	var fields, pub []string
	for name := range c.meta.Bindings(PrivateVisibility) {
		f := stored[name]
		if f == nil || isMethodType(memberType(c.meta, name)) {
			continue
		}
		fields = append(fields, jsQuote(name))
		if f.Visibility == PublicVisibility {
			pub = append(pub, jsQuote(name))
		}
	}
	fmt.Fprintf(&b, "  $clone() {\n    const c = new %s();\n", cls)
	for i, f := range c.stored {
		fmt.Fprintf(&b, "    c%s = %s;\n", jsMember(f.Name.Name), args[i])
	}
	if len(c.nested) > 0 {
		b.WriteString("    c.$init = this.$init;\n")
	}
	b.WriteString("    return c;\n  }\n")
	g.emitMethods(&b, d, c)
	b.WriteString("}\n")
	fmt.Fprintf(&b, "$meta(%s, %s, [%s], [%s]);\n", cls, jsQuote(d.name), strings.Join(fields, ", "), strings.Join(pub, ", "))
	fmt.Fprintf(&b, "$statics(%s, %s);\n", cls, jsQuote(d.name))
	b.WriteString(codecMeta(cls, c.meta, c.stored))
	if c.looping {
		fmt.Fprintf(&b, "$looping(%s);\n", cls)
	}

	fn := g.newFn(c.outerFn, d.file, false)
	fn.class = c
	boundary := &jsScope{parent: c.outerSc, vars: map[string]*jsVar{}, class: c}
	sc := newJSScope(boundary)
	if fn.names["self"] == 0 {
		fn.names["self"] = 1
	}
	// The namespace is set before its fields are computed, so that they may
	// reach it (Type.member) as they would in the interpreter; a failure
	// leaves it unset.
	if d.within != nil {
		fn.emit(fmt.Sprintf("let self = new %s();", cls))
	} else {
		fn.emit(fmt.Sprintf("let self = %s$v = new %s();", d.js, cls))
	}
	g.loadImports(fn, c)
	compute := func(fields []*FieldDecl) {
		for _, f := range fields {
			fn.emit("self" + jsMember(f.Name.Name) + " = null;")
		}
		for _, f := range fields {
			if f.Value == nil {
				continue
			}
			v := g.expr(fn, sc, f.Value)
			fn.emit("self" + jsMember(f.Name.Name) + " = " + v + ";")
		}
	}
	first, rest := g.fieldsAroundTypes(c)
	compute(first)
	if len(c.nested) > 0 {
		// The types declared among them see the namespace (see localClass).
		fn.emit("self.$init = self;")
		g.evalTypes(fn, sc, sc, c, fieldNodes(c.stored)...)
	}
	compute(rest)
	if d.within != nil {
		fmt.Fprintf(&b, "function %s() {\n%s  %s$v = self;\n}\n", d.js, fn.body(1), d.js)
		return b.String()
	}
	fmt.Fprintf(&b, "let %s$v;\nfunction %s() {\n  if (%s$v === undefined) {\n    try {\n%s    } catch ($e) {\n      %s$v = undefined;\n      throw $e;\n    }\n  }\n  return %s$v;\n}\n",
		d.js, d.js, d.js, fn.body(3), d.js, d.js)
	return b.String()
}

// materializeAt applies what the interpreter's materializeValue does to a
// value of static type src handed off at target by code at n: a String (or,
// under an explicit cast, another custom scalar) becoming a custom scalar
// runs its new() hook, and a schema's scalar becoming a String gives its text,
// element by element in lists and maps. Everything else
// is already what it becomes. A failing hook's error names the Coerce's Path
// (the field, parameter or variable handed the value), with the element's
// index or key in a list or map, as materializeError does.
func (g *jsGen) materializeAt(fn *jsFn, n SourceLocatable, v string, src, target hm.Type, path string) string {
	pathJS := ""
	if path != "" && path != "$" {
		pathJS = jsQuote(path)
	}
	return g.materializePath(fn, n, v, src, target, pathJS)
}

// materializePath does materializeAt's work with the path as a JS
// expression, "" for none.
func (g *jsGen) materializePath(fn *jsFn, n SourceLocatable, v string, src, target hm.Type, pathJS string) string {
	if src == nil || target == nil {
		return v
	}
	nullable := !isNonNull(hm.ResolveWeak(src))
	tt := namedType(target)
	switch {
	case tt == nil:
		return v
	case !tt.isCollection():
		st := namedType(src)
		if st == nil || st == tt || st.Kind != ScalarKind || isPrimitiveScalar(st) && st != StringType {
			return v
		}
		hook := g.scalarHook(n, tt)
		if holdsScalarData(st) && (hook != "" || tt == StringType || isDegradableScalar(tt) && !holdsAnyData(tt)) {
			v, nullable = "$text("+v+")", nullable && hook != ""
		}
		if hook == "" {
			return v
		}
		if pathJS == "" {
			pathJS = `""`
		}
		return g.nullSafe(fn, v, nullable, func(r string) string {
			return "$hookAt(" + hook + ", " + r + ", " + pathJS + ")"
		})
	case tt.origin == ListTypeModule:
		have, want, ok := collectionElems(baseType(src), tt)
		if !ok {
			return v
		}
		x, i := fn.local("$m"), fn.local("$i")
		elPath := `"[" + ` + i + ` + "]"`
		if pathJS != "" {
			elPath = pathJS + " + " + elPath
		}
		el := g.materializePath(fn, n, x, have, want, elPath)
		if el == x {
			return v
		}
		return g.nullSafe(fn, v, nullable, func(r string) string {
			return r + ".map((" + x + ", " + i + ") => " + el + ")"
		})
	default:
		have, want, ok := collectionElems(baseType(src), tt)
		if !ok {
			return v
		}
		x, k := fn.local("$m"), fn.local("$k")
		elPath := `"[" + $quote(` + k + `) + "]"`
		if pathJS != "" {
			elPath = pathJS + " + " + elPath
		}
		el := g.materializePath(fn, n, x, have, want, elPath)
		if el == x {
			return v
		}
		return g.nullSafe(fn, v, nullable, func(r string) string {
			return "$M.map(" + r + ", (" + k + ", " + x + ") => " + el + ")"
		})
	}
}
