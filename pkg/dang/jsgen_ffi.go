package dang

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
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
// body of a function returning its exports (see inlineESModule). That needs
// no bundler, at the price of a restricted module shape: top-level
// `export` declarations and `export { ... }` lists, no imports.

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
	call := fmt.Sprintf("$ffi(() => (0, %s[%s])(%s))", mod.js, jsQuote(b.name), strings.Join(args, ", "))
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
// exports.
func (g *jsGen) jsModules() string {
	var b strings.Builder
	for _, m := range g.jsModOrder {
		fmt.Fprintf(&b, "// ---- %s ----\nconst %s = (() => {\n%s\n", filepath.Base(m.path), m.js, strings.TrimRight(m.body, "\n"))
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

var (
	jsImportLine   = regexp.MustCompile(`^\s*import(?:\s+[\w$*{"']|\s*[{*"'])`)
	jsExportLine   = regexp.MustCompile(`^(\s*)export\b\s*`)
	jsExportDecl   = regexp.MustCompile(`^(?:async\s+)?function\s*\*?\s*([A-Za-z_$][\w$]*)|^(?:const|let|var|class)\s+([A-Za-z_$][\w$]*)`)
	jsExportSpec   = regexp.MustCompile(`^([A-Za-z_$][\w$]*)(?:\s+as\s+([A-Za-z_$][\w$]*))?$`)
	jsExportFromRe = regexp.MustCompile(`^\s*from\b`)
	jsTopAwait     = regexp.MustCompile(`^[^\s].*\bawait\b`)
	jsAsync        = regexp.MustCompile(`\basync\b`)
	jsCommentLine  = regexp.MustCompile(`^(//|/\*|\*)`)
)

// inlineESModule turns an ES module's source into a function body: its
// `export` keywords dropped, with the names it exported (by local name).
// The transform is by line, so it understands a restricted shape: every
// export starts a line (after indentation), as a declaration (`export
// function f`, `export async function f`, `export const|let|var|class x`)
// or a list (`export { a, b as c }`, which may span lines). Imports, default
// exports and re-exports are refused: there is no bundler to resolve them.
// So is top-level await, as best a line can tell (an unindented await
// outside an async line): the module's code runs in a plain function.
func inlineESModule(src string) (string, map[string]string, error) {
	lines := strings.Split(src, "\n")
	exports := map[string]string{}
	add := func(line int, name, local string) error {
		if _, dup := exports[name]; dup {
			return fmt.Errorf("line %d: %s is exported twice", line, name)
		}
		exports[name] = local
		return nil
	}
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if jsImportLine.MatchString(line) {
			return "", nil, fmt.Errorf("line %d: a binding module can't import (there is no bundler); put what it needs in the module", i+1)
		}
		if jsTopAwait.MatchString(line) && !jsAsync.MatchString(line) && !jsCommentLine.MatchString(line) {
			// Unindented, so most likely at the top level, where the
			// function the module becomes can't await.
			return "", nil, fmt.Errorf("line %d: top-level await isn't supported", i+1)
		}
		m := jsExportLine.FindStringSubmatchIndex(line)
		if m == nil {
			continue
		}
		indent, rest := line[:m[3]], line[m[1]:]
		switch {
		case strings.HasPrefix(rest, "default"):
			return "", nil, fmt.Errorf("line %d: default exports aren't supported; export a name", i+1)
		case strings.HasPrefix(rest, "*"):
			return "", nil, fmt.Errorf("line %d: re-exports aren't supported", i+1)
		case strings.HasPrefix(rest, "{"):
			// A list, up to its closing brace.
			start := i
			text := rest[1:]
			for !strings.Contains(text, "}") {
				i++
				if i >= len(lines) {
					return "", nil, fmt.Errorf("line %d: unterminated export list", start+1)
				}
				text += "\n" + lines[i]
			}
			end := strings.Index(text, "}")
			after := strings.TrimSpace(text[end+1:])
			if jsExportFromRe.MatchString(after) {
				return "", nil, fmt.Errorf("line %d: re-exports aren't supported", start+1)
			}
			if after != "" && after != ";" {
				return "", nil, fmt.Errorf("line %d: unexpected %q after an export list", i+1, after)
			}
			for _, spec := range strings.Split(text[:end], ",") {
				spec = strings.TrimSpace(spec)
				if spec == "" {
					continue
				}
				sm := jsExportSpec.FindStringSubmatch(spec)
				if sm == nil {
					return "", nil, fmt.Errorf("line %d: unsupported export %q", start+1, spec)
				}
				name := sm[1]
				if sm[2] != "" {
					name = sm[2]
				}
				if err := add(start+1, name, sm[1]); err != nil {
					return "", nil, err
				}
			}
			// Blank the list, keeping line numbers.
			for j := start; j <= i; j++ {
				lines[j] = ""
			}
		default:
			dm := jsExportDecl.FindStringSubmatch(rest)
			if dm == nil {
				return "", nil, fmt.Errorf("line %d: unsupported export; export a function, a class, or a const, let or var of one name", i+1)
			}
			name := dm[1] + dm[2]
			if err := add(i+1, name, name); err != nil {
				return "", nil, err
			}
			lines[i] = indent + rest
		}
	}
	return strings.Join(lines, "\n"), exports, nil
}
