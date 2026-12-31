package dang

import "strings"

// stdModule is the program's instance of the std module name, or nil: that one,
// whatever an app calls a module of its own.
func (g *jsGen) stdModule(name string) *jsModule {
	for dm, m := range g.byDang {
		if dm.std && dm.dir == stdModules[name] {
			return m
		}
	}
	return nil
}

// htmlJS tells the page's client which classes the library's views are
// ($rt.views): no app's own View is taken for one of them, whatever its name and
// fields. A class that the program has no use for isn't there, as it has no value
// of it either.
func (g *jsGen) htmlJS() string {
	m := g.stdModule("HTML")
	if m == nil || g.stdModule("Web") == nil {
		return ""
	}
	var views []string
	for _, name := range []string{"Element", "Text", "Raw"} {
		if d := m.decls[name]; d.emitted {
			views = append(views, name+": "+d.js)
		}
	}
	return "$rt.views = {" + strings.Join(views, ", ") + "};\n"
}
