package dang

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
)

// A live app is a module that defines `live`, the runtime a host serves
// (pkg/live): the host compiles the module to JS for a browser to run, or
// runs it itself, an event at a time. Either way its code can't wait: for
// a GraphQL response, least of all. So what such a module may run is
// checked for what code compiled to JS can't do, wherever the module is
// checked, for every way of running it alike: by the interpreter, by
// either host, by the JS backend and in an editor.
//
// The check is one of reachability, over the graph of what each body may
// run (reach.go), from the module's own code, all of which the JS backend
// compiles, whatever `live` itself gets to:
//
//   - a GraphQL read outside a query block (graphql_check.go), or
//     GraphQL.run, or a builtin the JS backend lacks, in the module itself,
//     is reported where it is;
//   - one in another module, a library or a std module, is reported where
//     the module's code reaches it, at the call, with the path there;
//   - the top-level statements of the modules it imports run when they are
//     loaded, so what they reach is reported at the import.
//
// Code the module can't reach isn't checked: a library's other functions
// and declarations, a script, a module with no `live`. What is reached is
// what the JS backend compiles, as nearly as the graph can tell: a call
// reaches its function, though not the body of a @js binding, which
// compiled to JS is the JavaScript it binds; a read of a top-level
// declaration, its initializer; reaching any of a type's code, or using
// the type otherwise (a static, a pattern, a cast of decoded data), all of
// it, since a type is compiled whole; and an imported module with
// top-level statements, all of it likewise. Where a call lands on a
// function value or through an interface, it reaches whatever it may, as
// checkJSOnly has it: every closure is reached where it is made or handed
// on, and a call through an interface reaches each type satisfying it,
// used or not.
//
// The JS backend still refuses what it compiles and can't
// (jsgen_graphql.go): for a program that defines no `live`, and as a
// backstop, where it compiles a type no code here was seen to use (one
// that decoded data is only handed to a place of, say).

// liveName is the declaration that makes a module a live app.
const liveName = "live"

// liveDeclOf returns the top-level declaration of `live` among files, a
// module's, or nil.
func liveDeclOf(files []*FileBlock) *FieldDecl {
	for _, f := range files {
		for _, form := range f.Forms {
			if decl, ok := form.(*FieldDecl); ok && decl.Name != nil && decl.Name.Name == liveName {
				return decl
			}
		}
	}
	return nil
}

// DefinesLive reports whether files, the files of a module, define `live`
// at their top level: whether the module is a live app, which a host can
// serve. It is the one test of that, for the checker, the hosts and the
// editor.
func DefinesLive(files []*FileBlock) bool {
	return liveDeclOf(files) != nil
}

// DefinesLive reports whether the module defines `live` (see DefinesLive).
func (m *Module) DefinesLive() bool {
	return DefinesLive(m.Files)
}

type waitKind int

const (
	// waitGraphQL is a GraphQL read outside a query block: a way into an
	// import, or a selection from a GraphQL object.
	waitGraphQL waitKind = iota
	// waitRun is GraphQL.run.
	waitRun
	// waitUnsupported is a builtin the JS backend lacks: what says why.
	waitUnsupported
)

// jsWait is something a body does, at node, that code compiled to JS
// can't.
type jsWait struct {
	node Node
	kind waitKind
	what string
	// at is where a read starts, which it is reported at: `users`, of
	// `users.{{name}}`.
	at Node
}

// noteJSWait records w on the code being inferred.
func noteJSWait(ctx context.Context, w jsWait) {
	e := bodyEffect(ctx)
	if e == nil {
		return
	}
	w.at = w.node
	if n := len(e.waits); n > 0 && w.kind == waitGraphQL && e.waits[n-1].kind == waitGraphQL && chainThrough(w.node, e.waits[n-1].node) {
		// One read: `users.{{name}}` is noted at `users`, then as a whole.
		w.at = e.waits[n-1].at
		e.waits[n-1] = w
		return
	}
	e.waits = append(e.waits, w)
}

// chainThrough reports whether inner is a link of the chain n reads off:
// its receiver, or its receiver's, through calls.
func chainThrough(n, inner Node) bool {
	for cur := n; cur != nil; {
		switch x := unwrapGrouped(cur).(type) {
		case *ObjectSelection:
			cur = x.Receiver
		case *Select:
			cur = x.Receiver
		case *FunCall:
			cur = x.Fun
		default:
			return false
		}
		if cur == nil {
			return false
		}
		if unwrapGrouped(cur) == inner {
			return true
		}
	}
	return false
}

// liveCheck asks the effect solver to check what a module defining `live`
// may run: home is its top-level frame, files its files, and decl its
// `live`.
type liveCheck struct {
	home  TypeScope
	files []*FileBlock
	decl  *FieldDecl
}

// checkLiveModule has s check the module of files, whose top-level frame is
// home, if it defines `live`. The module is the one being checked, not one
// it imports: a library defining `live` is checked when it is served.
func (s *effectSolver) checkLiveModule(ctx context.Context, files []*FileBlock, home TypeScope) {
	if ctx.Value(compilingModuleKey{}) != nil || home == nil {
		return
	}
	if decl := liveDeclOf(files); decl != nil {
		s.live = &liveCheck{home: home, files: files, decl: decl}
	}
}

// checkLive reports what the module defining `live` may run that code
// compiled to JS can't.
func (s *effectSolver) checkLive(errs *effErrors) {
	lc := s.live
	if lc == nil {
		return
	}
	g := s.reachGraph()
	inApp := func(e *Effect) bool { return e.home == lc.home }
	// The body of a @js binding is the interpreter's fallback: compiled to
	// JS, a call runs the JavaScript it binds, and the body, with the
	// closures written in it, isn't compiled at all. So a binding is how a
	// module does in JS what Dang compiled to JS can't.
	bound := func(e *Effect) bool {
		if e.jsBound {
			return true
		}
		for fr := e.createdIn; fr != nil; fr = fr.parent {
			if fr.eff != nil && fr.eff.jsBound {
				return true
			}
		}
		return false
	}
	waitsOf := func(e *Effect) []jsWait {
		if e.jsBound {
			return nil
		}
		return e.waits
	}

	// The module's own code: all of it is compiled, its declarations'
	// initializers and its statements with its functions and types.
	var app []*Effect
	seen := map[*Effect]bool{}
	add := func(e *Effect) {
		if e != nil && !seen[e] && !bound(e) {
			seen[e] = true
			app = append(app, e)
		}
	}
	for _, r := range s.declsOf(lc.home) {
		add(r.eff)
	}
	add(s.tops[lc.home])
	for _, e := range s.bodies {
		if inApp(e) {
			add(e)
		}
	}
	// The top-level statements of the modules imported, which run when
	// they are loaded.
	var imported []*Effect
	for frame, top := range s.tops {
		if frame != lc.home {
			imported = append(imported, top)
		}
	}
	sort.Slice(imported, func(i, j int) bool { return moduleName(imported[i].home) < moduleName(imported[j].home) })

	// Loading an imported module runs its statements, if it has any, after
	// initializing every one of its declarations. Without statements, a
	// declaration is initialized where something reads it, compiled to
	// JS, and only then compiled at all. Either way, declaring a type
	// isn't using it: the JS backend compiles an imported module's type
	// where something refers to it.
	loaded := map[*Effect][]effReach{}
	for _, top := range imported {
		var runs []effReach
		for _, r := range g.compiles(top) {
			if !r.declares {
				runs = append(runs, r)
			}
		}
		if top.statements {
			// And the JS backend compiles all of a module with statements.
			note := ", compiled with `" + moduleName(top.home) + "`, which has top-level statements"
			for _, r := range s.declsOf(top.home) {
				r.note = note
				runs = append(runs, r)
			}
			for _, e := range s.bodies {
				if e.home == top.home && !e.block && !bound(e) {
					runs = append(runs, effReach{eff: e, name: e.name, note: note})
				}
			}
		}
		loaded[top] = runs
	}
	compiles := func(e *Effect) []effReach {
		if e.jsBound {
			return nil
		}
		if runs, ok := loaded[e]; ok {
			return runs
		}
		return g.compiles(e)
	}

	// The code of other modules all that takes compiling.
	var outside []*Effect
	visit := func(e *Effect) {
		if !inApp(e) && !seen[e] {
			seen[e] = true
			outside = append(outside, e)
		}
	}
	for _, e := range app {
		for _, r := range compiles(e) {
			visit(r.eff)
		}
	}
	for _, e := range imported {
		visit(e)
	}
	for i := 0; i < len(outside); i++ {
		for _, r := range compiles(outside[i]) {
			visit(r.eff)
		}
	}

	// next is, for code of another module that may do what JS can't, its
	// first step there, by the shortest way. The module's own code is
	// left out: it is reported itself.
	next := map[*Effect]*effReach{}
	tainted := func(e *Effect) bool { return !inApp(e) && (len(waitsOf(e)) > 0 || next[e] != nil) }
	for {
		found := map[*Effect]*effReach{}
		for _, e := range outside {
			if tainted(e) {
				continue
			}
			edges := compiles(e)
			for i := range edges {
				if tainted(edges[i].eff) {
					found[e] = &edges[i]
					break
				}
			}
		}
		if len(found) == 0 {
			break
		}
		for e, r := range found {
			next[e] = r
		}
	}
	// trace follows e, tainted, to what it does: the steps there.
	trace := func(e *Effect) ([]*effReach, jsWait) {
		var steps []*effReach
		for len(waitsOf(e)) == 0 {
			r := next[e]
			steps = append(steps, r)
			e = r.eff
		}
		return steps, e.waits[0]
	}

	for _, e := range app {
		for _, w := range e.waits {
			errs.add(w.at, liveMessage(w, ""))
		}
		// One report for each thing reached, at the first call (or read of
		// a declaration) reaching it.
		reported := map[Node]bool{}
		edges := compiles(e)
		for i := range edges {
			r := &edges[i]
			if r.node == nil || !tainted(r.eff) {
				continue
			}
			steps, w := trace(r.eff)
			if reported[w.node] {
				continue
			}
			reported[w.node] = true
			path := append([]string(nil), enclosingName(e)...)
			path = append(path, reachPath(append([]*effReach{r}, steps...), w)...)
			errs.add(r.node, liveMessage(w, strings.Join(path, " → ")))
		}
	}
	for _, top := range imported {
		if !tainted(top) {
			continue
		}
		steps, w := trace(top)
		path := append([]string{"the top level of `" + moduleName(top.home) + "`"}, reachPath(steps, w)...)
		errs.add(lc.importOf(top.home), liveMessage(w, strings.Join(path, " → ")))
	}
}

// liveWhy is why a module defining `live` can't do what JS can't.
const liveWhy = "this module's `live` is compiled to JS, or run by a host, where code can't wait"

// liveMessage is the error for w, reached by path from where it is
// reported, or done there when path is empty.
func liveMessage(w jsWait, path string) string {
	switch w.kind {
	case waitRun:
		if path == "" {
			return "GraphQL.run sends a query and waits for its data, but " + liveWhy + ": fetch the query with Live's fetch (or write it as query { ... }) and compute with the data in .map"
		}
		return fmt.Sprintf("this reaches GraphQL.run (%s), which sends a query and waits for its data, but %s: have it return the query instead, a GraphQL.Query, and fetch that with Live's fetch", path, liveWhy)
	case waitUnsupported:
		if path == "" {
			return w.what + ", and this module is compiled to JS: it defines `live`, which a host serves"
		}
		return fmt.Sprintf("this reaches code the JS backend can't compile (%s): %s, and this module is compiled to JS, as it defines `live`, which a host serves", path, w.what)
	}
	if path == "" {
		return "GraphQL outside a query block: " + liveWhy + " for a response, so put this in a query block (query { ... }), which the host sends, and compute with the data in .map"
	}
	return fmt.Sprintf("this reaches GraphQL outside a query block (%s), but %s for a response: fetch it in a query block (query { ... }) and compute with the data in .map, or, for a library shared with scripts, have the library return the query (GraphQL.query { ... }), which this module sends with Live's fetch and a script with GraphQL.run", path, liveWhy)
}

// enclosingName names the function e, a body of the module, is code of,
// to start a path with: nothing for its top-level code.
func enclosingName(e *Effect) []string {
	if e.block {
		// A block: the function it is written in, through the blocks and
		// `{{ }}` fields around it.
		fr := e.createdIn
		for fr != nil && (fr.eff == nil || fr.eff.block) {
			fr = fr.parent
		}
		if fr == nil {
			return nil
		}
		e = fr.eff
	}
	if e.name == "" || e.name == "top level" {
		return nil
	}
	return []string{"`" + e.name + "`"}
}

// reachPath writes the steps to w: each function reached, with where it is
// declared, then what it does.
func reachPath(steps []*effReach, w jsWait) []string {
	var path []string
	located := false
	for _, r := range steps {
		if r.eff.typeUse {
			// A use of a type: the step after says what of the type is
			// reached, and that it is compiled with it.
			continue
		}
		label := "`" + reachName(r) + "`" + r.note
		if r.whole != nil && r.eff.name != r.whole.Named {
			label += ", compiled with `" + r.whole.Named + "`"
		}
		if r.eff.decl != nil {
			if at := shortLocation(r.eff.decl.GetSourceLocation()); at != "" {
				label += " (" + at + ")"
				located = true
			}
		}
		path = append(path, label)
	}
	var last string
	switch w.kind {
	case waitRun:
		last = "calls `GraphQL.run`"
	case waitUnsupported:
		last = "uses `" + sourceText(w.node) + "`"
	default:
		last = "reads `" + sourceText(w.node) + "`"
	}
	if !located {
		if at := shortLocation(w.node.GetSourceLocation()); at != "" {
			last += " (" + at + ")"
		}
	}
	return append(path, last)
}

// reachName names what a step reaches: as the call is written, or else by
// the name of what it lands on.
func reachName(r *effReach) string {
	var callee Node
	switch n := r.node.(type) {
	case *FunCall:
		callee = n.Fun
	case *Symbol, *Select, *FunctionRef, *Grouped:
		callee = n
	case *BlockArg:
		return "a block"
	}
	if callee != nil {
		if text := sourceText(callee); text != "" {
			return text
		}
	}
	if r.eff.name != "" {
		return r.eff.name
	}
	return r.name
}

// sourceText is n as source, on one line and short, for a message: a
// selection's body is elided.
func sourceText(n Node) string {
	n = unwrapGrouped(n)
	var text string
	if sel, ok := n.(*ObjectSelection); ok && sel.Receiver != nil {
		text = strings.TrimSpace(Format(unwrapGrouped(sel.Receiver))) + ".{{…}}"
	} else {
		text = strings.TrimSpace(Format(n))
	}
	text = strings.Join(strings.Fields(text), " ")
	if r := []rune(text); len(r) > 60 {
		text = string(r[:59]) + "…"
	}
	return text
}

// shortLocation is loc for a message: the file with its directory, and the
// line.
func shortLocation(loc *SourceLocation) string {
	if loc == nil || loc.Filename == "" {
		return ""
	}
	name := filepath.ToSlash(loc.Filename)
	if filepath.IsAbs(loc.Filename) {
		// Its module's directory says which module's file it is.
		name = filepath.Base(loc.Filename)
		if dir := filepath.Base(filepath.Dir(loc.Filename)); dir != "." && dir != string(filepath.Separator) {
			name = dir + "/" + name
		}
	}
	return fmt.Sprintf("%s:%d", name, loc.Line)
}

// moduleName names the imported module whose top-level frame is frame.
func moduleName(frame TypeScope) string {
	if t, ok := frame.(*Type); ok && t.importedAs != "" {
		return t.importedAs
	}
	return "a module"
}

// importOf returns where the module imports the module whose top-level
// frame is frame, itself or through another: the import to report its
// top-level code at, or else the declaration of `live`.
func (lc *liveCheck) importOf(frame TypeScope) Node {
	for _, f := range lc.files {
		for _, form := range f.Forms {
			imp, ok := form.(*ImportDecl)
			if ok && imp.Loc != nil && moduleImports(imp.dangMod, frame, map[*dangModule]bool{}) {
				return imp
			}
		}
	}
	return lc.decl
}

// moduleImports reports whether m is the module whose top-level frame is
// frame, or imports it.
func moduleImports(m *dangModule, frame TypeScope, seen map[*dangModule]bool) bool {
	if m == nil || seen[m] {
		return false
	}
	seen[m] = true
	if envFrame(m.typeScope) == frame {
		return true
	}
	for _, b := range m.blocks {
		for _, form := range b.Forms {
			if imp, ok := form.(*ImportDecl); ok && moduleImports(imp.dangMod, frame, seen) {
				return true
			}
		}
	}
	return false
}
