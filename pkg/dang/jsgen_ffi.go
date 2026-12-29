package dang

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/vito/dang/v2/pkg/hm"
)

// The JS backend's side of @js bindings (see js_interop.go). A binding
// compiles to a wrapper calling the JS export through the runtime's $ffi
// (js/runtime.js): arguments are converted to plain JS values, a JS throw
// becomes a JSError, and the result is checked and decoded by the declared
// return type, a descriptor of the codecs' $D table.
//
// The JS modules are inlined into the bundle, which stays one classic script
// that runs as is under node and in a page: each module's source becomes the
// body of a function returning its exports (see inlineESModule in
// js_module.go). That needs no bundler, at the price of a restricted module
// shape: top-level `export` declarations and `export { ... }` lists, no
// imports.

// jsInlined is a JS module inlined into the program.
type jsInlined struct {
	path string
	js   string
	// exports maps the names the module exports to its local names.
	exports map[string]string
	body    string
}

// jsBindingFunction emits a @js binding's wrapper, in place of the
// function's body.
func (g *jsGen) jsBindingFunction(d *jsDecl, f *FunDecl, b *jsBinding) string {
	where := d.name
	if d.mod != nil && d.mod.name != "main" && d.mod.name != "" {
		where = d.mod.name + "." + d.name
	}
	fail := func(format string, args ...any) string {
		msg := g.failAt(b.app, format, args...)
		return fmt.Sprintf("function %s() {\n  %s;\n}\n", d.js, msg)
	}
	ft := f.Inferred
	if ft == nil {
		return fail("@js binding %s has no inferred type", where)
	}
	if len(ft.Emits()) > 0 {
		return fail("@js binding %s emits, which JS can't", where)
	}
	mod := g.inlineJSModule(b)
	if mod == nil {
		return fmt.Sprintf("function %s() {\n  $unsupported(%s);\n}\n", d.js, jsQuote("@js binding "+where))
	}
	if _, ok := mod.exports[b.name]; !ok {
		return fail("%s does not export %s (for @js binding %s)", filepath.Base(mod.path), b.name, where)
	}
	g.useJSError()

	fn := g.newFn(nil, d.file, false)
	sc := newJSScope(nil)
	params := g.params(fn, sc, &f.FunctionBase)

	rec, _ := ft.Arg().(*RecordType)
	paramType := func(name string) hm.Type {
		if rec == nil {
			return nil
		}
		for _, field := range rec.Fields {
			if field.Key == name {
				t, _ := field.Value.Type()
				return t
			}
		}
		return nil
	}
	var args []string
	arg := func(name string, t hm.Type) {
		js := sc.vars[name].js
		if cb := fnTypeOf(hm.ResolveWeak(t)); cb != nil {
			args = append(args, g.jsCallback(b, where, name, js, cb))
			return
		}
		if why := g.jsValueProblem(t, false); why != "" {
			g.failAt(b.app, "@js binding %s: parameter %s: %s", where, name, why)
		}
		args = append(args, "$toArg("+js+")")
	}
	for _, a := range f.Args {
		arg(a.Name.Name, paramType(a.Name.Name))
	}
	if f.BlockParam != nil && ft.Block() != nil {
		arg(f.BlockParam.Name.Name, ft.Block())
	}
	ret := ft.Ret(false)
	if why := g.jsValueProblem(ret, true); why != "" {
		return fail("@js binding %s returns %s: %s", where, ret, why)
	}
	args = append([]string{fmt.Sprintf("%s[%s]", mod.js, jsQuote(b.name))}, args...)
	call := fmt.Sprintf("$ffi(%s)", strings.Join(args, ", "))
	fn.emit(fmt.Sprintf("return $fromJS(%s, %d, %s);", call, g.typeDescAt(b.app, ret), jsQuote(where+" returned")))
	return fmt.Sprintf("function %s(%s) {\n%s}\n", d.js, params, fn.body(1))
}

// jsCallback wraps a Dang function passed to JS for parameter name: JS's
// arguments are checked and decoded by the parameter's declared types, and
// its result converted to JS.
func (g *jsGen) jsCallback(b *jsBinding, where, name, js string, cb *hm.FunctionType) string {
	var ids, names []string
	if rec, ok := cb.Arg().(*RecordType); ok {
		for _, field := range rec.Fields {
			t, _ := field.Value.Type()
			if why := g.jsValueProblem(t, true); why != "" {
				g.failAt(b.app, "@js binding %s: %s's parameter %s: %s", where, name, field.Key, why)
				continue
			}
			ids = append(ids, fmt.Sprint(g.typeDescAt(b.app, t)))
			names = append(names, jsQuote(field.Key))
		}
	}
	if cb.Block() != nil {
		g.failAt(b.app, "@js binding %s: %s takes a block, which JS can't pass", where, name)
	}
	if len(cb.Emits()) > 0 {
		g.failAt(b.app, "@js binding %s: %s emits, which JS can't let past", where, name)
	}
	if why := g.jsValueProblem(cb.Ret(false), false); why != "" {
		g.failAt(b.app, "@js binding %s: %s returns %s: %s", where, name, cb.Ret(false), why)
	}
	return fmt.Sprintf("$ffiFn(%s, %s, [%s], [%s])", js, jsQuote(where+" called "+name),
		strings.Join(ids, ", "), strings.Join(names, ", "))
}

// jsValueProblem says why values of t can't cross between Dang and JS, or
// "": they must be data the runtime can convert, out to JS, or in from JS
// when inbound.
func (g *jsGen) jsValueProblem(t hm.Type, inbound bool) string {
	seen := map[*Type]bool{}
	var walk func(t hm.Type) string
	// object checks a named object type: JS gets its public fields, and
	// gives back what its constructor takes, which can't be a private
	// field JS never sees, nor a block, unless it's optional.
	object := func(tt *Type, d *jsDecl) string {
		c := g.classOf(d)
		for _, f := range c.stored {
			if f.Visibility != PublicVisibility {
				continue
			}
			if why := walk(memberType(tt, f.Name.Name)); why != "" {
				return why
			}
		}
		// An instance's constructor is its generic type's.
		ctor := tt.Origin().constructorType
		if !inbound || ctor == nil {
			return ""
		}
		types := map[string]hm.Type{}
		if rec, ok := ctor.Arg().(*RecordType); ok {
			for _, f := range rec.Fields {
				types[f.Key], _ = f.Value.Type()
			}
		}
		for _, p := range c.ctorParams() {
			name := p.Name.Name
			if p.IsBlockParam {
				if p.Value == nil {
					return fmt.Sprintf("%s's constructor needs the block %s, which JS can't give: only a parameter may be a function", tt.Name(), name)
				}
				continue
			}
			pt := types[name]
			if isNonNull(pt) && c.isStored(name) && tt.Visibility(name) != PublicVisibility {
				return fmt.Sprintf("%s's constructor needs its private field %s, which JS never gets: only public fields cross", tt.Name(), name)
			}
			if why := walk(tt.ctorTypeFor(pt)); why != "" {
				return why
			}
		}
		return ""
	}
	walk = func(t hm.Type) string {
		switch tt := hm.ResolveWeak(t).(type) {
		case nil:
			return "its type is unknown"
		case hm.NonNullType:
			return walk(tt.Type)
		case GraphQLListType:
			return walk(tt.Type)
		case DecodedType:
			return ""
		case hm.TypeVariable, hm.NullableTypeVariable:
			return "a type variable can't be checked at runtime"
		case *hm.FunctionType, hm.NullableFunctionType:
			return "only a parameter may be a function"
		case *Type:
			if elem, ok := collectionElem(tt); ok {
				return walk(elem)
			}
			if seen[tt] {
				return ""
			}
			seen[tt] = true
			switch tt.Kind {
			case EnumKind, ScalarKind:
				return ""
			case ObjectKind:
				if tt.Named == "" {
					for _, f := range tt.AsRecord().Fields {
						ft, _ := f.Value.Type()
						if why := walk(ft); why != "" {
							return why
						}
					}
					return ""
				}
				d := g.declOfType(tt)
				if d == nil || d.kind != jsDeclClass {
					return tt.Name() + " isn't a type declared in Dang"
				}
				return object(tt, d)
			case InputKind:
				return tt.Name() + " is a GraphQL input, not a type declared in Dang"
			}
			return tt.Name() + " is an interface or union, which JS values can't be checked against"
		}
		return fmt.Sprintf("%s can't cross to JS", t)
	}
	return walk(t)
}

// useJSError makes sure std JS's JSError is emitted, which the runtime
// raises for JS throws (see jsSetup). A program with a binding has JS among
// its modules: the binding's module imports it for @js.
func (g *jsGen) useJSError() {
	if g.jsErrorDecl != nil {
		return
	}
	for dm, m := range g.byDang {
		if !dm.std || dm.dir != stdModules["JS"] {
			continue
		}
		if d, ok := m.decls["JSError"]; ok {
			g.jsErrorDecl = d
			g.use(d)
		}
		return
	}
}

// jsNullFields are the public fields of c that JS gets as null when they are,
// rather than left out: an object JS gives back without one takes its default,
// which isn't null.
func (g *jsGen) jsNullFields(c *jsClass) []string {
	binds := false
	for dm := range g.byDang {
		binds = binds || dm.std && dm.dir == stdModules["JS"]
	}
	if !binds {
		return nil
	}
	var names []string
	for _, p := range c.ctorParams() {
		if p.Value == nil || p.IsBlockParam || nullTakesDefault(p, p.GetInferredType()) {
			continue
		}
		if _, null := uncoerced(p.Value).(*Null); !null && c.isStored(p.Name.Name) {
			names = append(names, jsQuote(p.Name.Name))
		}
	}
	return names
}

// jsSetup is what the runtime needs to know of a program with bindings:
// the JSError factory, and whether this is a dev build.
func (g *jsGen) jsSetup() string {
	var b strings.Builder
	if g.jsErrorDecl != nil {
		fmt.Fprintf(&b, "$JSError = %s$new;\n", g.jsErrorDecl.js)
	}
	if g.opts.Dev && len(g.jsMods) > 0 {
		b.WriteString("$ffiDev = true;\n")
	}
	return b.String()
}

// jsModules emits the inlined JS modules, each a constant holding its
// exports: what a function returns, whose `this`, like a module's, is
// undefined.
func (g *jsGen) jsModules() string {
	var b strings.Builder
	for _, m := range g.jsModOrder {
		fmt.Fprintf(&b, "// ---- %s ----\nconst %s = (function () {\n%s\n", filepath.Base(m.path), m.js, strings.TrimRight(m.body, "\n"))
		names := make([]string, 0, len(m.exports))
		for name := range m.exports {
			names = append(names, name)
		}
		sort.Strings(names)
		b.WriteString("return Object.freeze({\n")
		for _, name := range names {
			fmt.Fprintf(&b, "  get %s() { return %s; },\n", jsQuote(name), m.exports[name])
		}
		b.WriteString("});\n})();\n")
	}
	return b.String()
}

// inlineJSModule loads the JS module a binding names, once per file. It
// reports failures (and returns nil).
func (g *jsGen) inlineJSModule(b *jsBinding) *jsInlined {
	if b.module == "" {
		g.failAt(b.app, "@js needs a literal module path")
		return nil
	}
	path := b.module
	if !filepath.IsAbs(path) {
		dir := "."
		if loc := b.app.GetSourceLocation(); loc != nil && loc.Filename != "" {
			dir = filepath.Dir(loc.Filename)
		}
		path = filepath.Join(dir, path)
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	if m, ok := g.jsMods[path]; ok {
		return m
	}
	if g.jsMods == nil {
		g.jsMods = map[string]*jsInlined{}
	}
	src, err := os.ReadFile(path)
	if err != nil {
		g.failAt(b.app, "@js module: %v", err)
		g.jsMods[path] = nil
		return nil
	}
	body, exports, err := inlineESModule(string(src))
	if err != nil {
		g.failAt(b.app, "@js module %s: %v", filepath.Base(path), err)
		g.jsMods[path] = nil
		return nil
	}
	m := &jsInlined{path: path, js: fmt.Sprintf("$js%d", len(g.jsModOrder)), exports: exports, body: body}
	g.jsMods[path] = m
	g.jsModOrder = append(g.jsModOrder, m)
	return m
}
