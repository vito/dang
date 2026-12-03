package dang

// JS interop: the prelude's @js directive (prelude/js.dang) binds a function
// to an export of a JavaScript module. The JS backend calls the export
// instead of the function's body (jsgen_ffi.go); the interpreter runs the
// body.

// jsBinding is what a @js application says.
type jsBinding struct {
	app *DirectiveApplication
	// module is the JS module's path as written, relative to the .dang file
	// declaring the binding; name is the export, by default the
	// function's own name.
	module string
	name   string
	only   bool
}

// jsDirectiveParams are @js's parameters, in order.
var jsDirectiveParams = []string{"module", "name", "only"}

// isJSDirective reports whether d applies the prelude's @js, rather than
// one a program declares itself.
func isJSDirective(d *DirectiveApplication) bool {
	if d.Scope != nil || d.Name != "js" {
		return false
	}
	if decl := d.Decl(); decl != nil {
		loc := decl.GetSourceLocation()
		return loc != nil && loc.Filename == "prelude/js.dang"
	}
	return true
}

// jsBindingOf returns the @js binding among a declaration's directives, if
// any. fallback names the export when the application doesn't.
func jsBindingOf(dirs []*DirectiveApplication, fallback string) *jsBinding {
	for _, d := range dirs {
		if !isJSDirective(d) {
			continue
		}
		b := &jsBinding{app: d, name: fallback}
		for i, a := range d.Args {
			key := a.Key
			if key == "" && a.Positional && i < len(jsDirectiveParams) {
				// Not inferred yet: positional arguments are in
				// declaration order.
				key = jsDirectiveParams[i]
			}
			switch key {
			case "module":
				b.module, _ = literalString(a.Value)
			case "name":
				if s, ok := literalString(a.Value); ok {
					b.name = s
				}
			case "only":
				if v, ok := a.Value.(*Boolean); ok {
					b.only = v.Value
				}
			}
		}
		return b
	}
	return nil
}
