package dang

import (
	_ "embed"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// HTML plans. In a web app, a call of one of the HTML library's tag functions is
// compiled to a plan, made once, and the values it was passed, evaluated where and
// in the order they are written:
//
//	div(class: c) {[span(name), b("!")]}
//
//	const $P0 = {tag: "div", key: null,
//	  make: (s) => m1$div(…, s[0], …, () => [m1$span(s[1], …), m1$b("!", …)]),
//	  parts: [["attr", [], 0, "class"], ["text", [0], 1, ""]]};
//	new $View($P0, [c, name])
//
// The result is an Element like any other (js/views.js): the plan makes the call,
// the library's own, once something reads what that would say. Its parts say what
// of the element each value is, so that a page showing one view after another of
// the same plan need only write what differs (update in pkg/web's client.js).
//
// What a parameter is to its element is the library's to say: deferrable, in
// its elements.dang, is generated with the functions. It has no word for some,
// attrs and onKeydown among them, nor a line for a tag that is never planned, as
// a field is. A call this can't follow is compiled as any other, and so are all
// where no page will show them, in a program without Web; or whose values record
// their types, which any part of the program may need (recordTypes): what a plan
// makes is made without them.
//
// The new elements that withAttr, append and map make have no plan. Web's
// embedView keeps the child's elements and their plans inside Embedded.

//go:embed js/views.js
var jsViews string

//go:embed js/memo.js
var jsMemo string

// htmlPlans are the program's plans so far.
type htmlPlans struct {
	memo    bool
	sites   int
	methods []string
	// params are what each tag function's parameters are, by its name.
	params map[string]map[string]htmlParam
	// defs define the plans, and names name each by its JS.
	defs  []string
	names map[string]string
	// written are the names that each module's statements write, or write a
	// part of.
	written map[*jsModule]map[string]bool
}

// htmlParam is what a parameter is to its element, a kind of part (see parts in
// client.js), with the attribute it is written as if it is that as it stands. One
// of no kind changes nothing that a page shows of the same plan.
type htmlParam struct{ kind, attr string }

// htmlView is a view as it is written, its values evaluated by now: a call of the
// library's decl, a tag's or text, with kids for its children; or else js, a list
// of views made elsewhere, or with one, one such view.
type htmlView struct {
	decl  *jsDecl
	args  []htmlArg
	types []string
	kids  []*htmlView
	js    string
	one   bool
	// apart is a view that is sure to be no element.
	apart bool
}

// htmlArg is what a parameter is passed, fixed if it is the same in every call.
type htmlArg struct {
	name, js string
	fixed    bool
	is       htmlParam
}

func (v *htmlView) isText() bool { return v.decl != nil && v.decl.name == "text" }

// maxHTMLViews is how many views a local may put into the plans that read it: each
// repeats them.
const maxHTMLViews = 64

// --- the library ---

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

// plansHTML reports whether code of m's is to have its HTML planned.
func (g *jsGen) plansHTML(m *jsModule) bool {
	html := g.stdModule("HTML")
	return html != nil && m != html && g.stdModule("Web") != nil && !g.recordTypes && !g.opts.ordinaryHTML
}

// isTag reports whether d is a function of the HTML library's making an Element.
func (g *jsGen) isTag(d *jsDecl) bool {
	if d.kind != jsDeclFunc || d.mod != g.stdModule("HTML") || declFunc(d) == nil {
		return false
	}
	t := namedType(declFunc(d).Inferred.ReturnType())
	return t != nil && t.Origin() == d.mod.decls["Element"].node.(*ObjectDecl).Inferred
}

// tagParams are what tag function d's parameters are to its element, by name, nil
// if d is never to be planned (see deferrable in the library's gen/gen.dang).
func (g *jsGen) tagParams(d *jsDecl) map[string]htmlParam {
	if g.html.params == nil {
		g.html.params = map[string]map[string]htmlParam{}
		body := uncoercedView(declFunc(d.mod.decls["deferrable"]).Body).(*Block)
		table := uncoercedView(body.Forms[0]).(*String).Value
		for l := range strings.Lines(strings.TrimSpace(table)) {
			words := strings.Fields(l)
			// Those every tag has come first, as *.
			params := maps.Clone(g.html.params["*"])
			if params == nil {
				params = map[string]htmlParam{"text": {}, "key": {}}
			}
			for _, w := range words[1:] {
				name, attr, renamed := strings.Cut(w, "=")
				switch {
				case w[0] == '!':
					params[w[1:]] = htmlParam{kind: "message"}
				case w[0] == '?':
					params[w[1:]] = htmlParam{kind: "attrs"}
				case renamed:
					params[name] = htmlParam{"attr", attr}
				default:
					params[name] = htmlParam{"attr", name}
				}
			}
			g.html.params[words[0]] = params
		}
	}
	return g.html.params[d.name]
}

// --- calls ---

// Keep the ordinary argument lowering (including its spills and hidden
// arguments). For a method the receiver goes first; a fixed adapter per
// site invokes the concrete method, or reads its getter, on a miss.
func (g *jsGen) memoCall(fn *jsFn, sc *jsScope, n Node) string {
	mark := callDirective(n)
	f := mark.memoBuilder
	if f == nil {
		return g.failAt(mark, "unchecked @memoize call")
	}
	g.html.sites++
	site := strconv.Itoa(g.html.sites)
	invoke := func(build, args string) string {
		return "$memoCall(" + site + ", " + joinArgs(build, args) + ")"
	}
	s, _ := n.(*Select)
	c, _ := n.(*FunCall)
	if c != nil {
		// Compare the declaration itself. An unrelated local assignment
		// can still select the ordinary function-value calling convention.
		if d := g.calledDecl(fn, sc, c); d != nil && d.kind == jsDeclFunc && funcBase(d.node.(*FieldDecl).funDecl()) == f {
			g.use(d)
			ft := jsFnType(c.Fun.GetInferredType())
			return invoke(d.js, g.calleeArgs(fn, sc, c, paramNames(ft), g.typesFor(sc, c, declFunc(d), ft)))
		}
		s, _ = c.Fun.(*Select)
	}
	if s != nil {
		name := s.Field.Name
		if cls, ok := g.classForType(s.Receiver.GetInferredType()); ok && funcBase(cls.methods[name]) == f {
			recv := g.spill(fn, g.expr(fn, sc, s.Receiver))
			body, args := "v"+jsMember(name), ""
			if !cls.getter(name) {
				body += "(...a)"
				args = g.calleeArgs(fn, sc, c, paramNames(f.Inferred), g.typesFor(sc, c, f, nil))
			}
			adapter := "$method" + site
			g.html.methods = append(g.html.methods, "const "+adapter+" = (v, ...a) => "+body+";\n")
			return invoke(adapter, joinArgs(recv, args))
		}
	}
	return g.failAt(mark, "@memoize requires a direct call to the checked declaration")
}

// tagCall is a call that can be planned: params are those its arguments are
// passed for, in order, and is what each parameter is.
type tagCall struct {
	*FunCall
	decl   *jsDecl
	params []string
	is     map[string]htmlParam
}

// planTag is c, a call of d, if it can be planned, or nil.
func (g *jsGen) planTag(c *FunCall, d *jsDecl) *tagCall {
	if d == nil || !g.isTag(d) || c.implicit != nil || c.host != nil || c.blockKey != "" {
		return nil
	}
	t := &tagCall{FunCall: c, decl: d, is: g.tagParams(d)}
	if t.is == nil {
		// Whatever it is passed, or if that is nothing: a field, say.
		return nil
	}
	names := paramNames(jsFnType(c.Fun.GetInferredType()))
	pos := 0
	for _, a := range c.Args {
		name := a.Key
		if a.Positional {
			if name == "" && pos < len(names) {
				name = names[pos]
			}
			pos++
		}
		if _, ok := t.is[name]; !ok || isDecodedType(staticType(a.Value)) {
			return nil
		}
		t.params = append(t.params, name)
	}
	if b := c.BlockArg; b != nil && !makesViews(b) {
		return nil
	}
	return t
}

// makesViews reports whether b, the block of a tag's children, does no more than
// make them: it is run where it is written then, being called just there.
func makesViews(b *BlockArg) bool {
	if b.query != nil || len(b.Args) > 0 || b.ImplicitUnderscore || b.effect != nil && len(b.effect.emits) > 0 {
		return false
	}
	leaves := false
	b.BodyNode.Walk(func(n Node) bool {
		switch n.(type) {
		case *Return, *Break, *Continue:
			leaves = true
		}
		return !leaves
	})
	return !leaves
}

// planCall compiles c, a call of d, to its plan, if it can be.
func (g *jsGen) planCall(fn *jsFn, sc *jsScope, c *FunCall, d *jsDecl) (string, bool) {
	if d == nil || !g.plansHTML(fn.mod) {
		return "", false
	}
	t := g.planTag(c, d)
	if t == nil {
		return "", false
	}
	return g.viewJS(g.tagView(fn, sc, t)), true
}

// planBareCall is planCall for a tag called by its name alone, as `br` is.
func (g *jsGen) planBareCall(fn *jsFn, sc *jsScope, name Node, site callSite, loc *SourceLocation, d *jsDecl) (string, bool) {
	return g.planCall(fn, sc, &FunCall{Fun: name, callSite: site, Loc: loc}, d)
}

// calledDecl is the top-level declaration that c calls, by whatever name.
func (g *jsGen) calledDecl(fn *jsFn, sc *jsScope, c *FunCall) *jsDecl {
	switch f := unwrapGrouped(c.Fun).(type) {
	case *Symbol:
		if ref := g.resolveSymbol(fn, sc, f); f.enumValue == nil && ref.kind == refTop {
			return ref.decl
		}
	case *Select:
		if ns, enum := g.namespaceOf(fn, sc, f.Receiver); ns != nil && enum == nil {
			return ns.decls[f.Field.Name]
		}
	}
	return nil
}

// uncoercedView is n without what changes nothing of its value.
func uncoercedView(n Node) Node {
	for {
		switch v := n.(type) {
		case *Coerce:
			if v.ConvertScalars || v.handoff != nil || coerceAtRuntime(v) {
				return n
			}
			n = v.Expr
		case *Grouped:
			n = v.Expr
		case *TypeHint:
			n = v.Expr
		default:
			return n
		}
	}
}

// --- evaluating views ---

// tagView evaluates what t passes, and then its children.
func (g *jsGen) tagView(fn *jsFn, sc *jsScope, t *tagCall) *htmlView {
	g.use(t.decl)
	v := &htmlView{decl: t.decl}
	text := false
	for i, a := range t.Args {
		js, fixed := g.held(fn, sc, a.Value)
		v.args = append(v.args, htmlArg{t.params[i], js, fixed, t.is[t.params[i]]})
		text = text || t.params[i] == "text" && js != "null"
	}
	v.types = g.heldTypes(fn, g.typesFor(sc, t.FunCall, declFunc(t.decl), nil).args)
	if t.BlockArg != nil {
		v.kids = g.arranged(g.listViews(fn, newJSScope(sc), t.BlockArg.BodyNode), text)
	}
	return v
}

// held evaluates n now, whatever is written later to what it names, and reports
// whether it is the same in every call: a literal, or an enum's value.
func (g *jsGen) held(fn *jsFn, sc *jsScope, n Node) (string, bool) {
	js := g.expr(fn, sc, n)
	if t := namedType(staticType(n)); literal(js) || t != nil && t.Kind == EnumKind && jsEnumValue.MatchString(js) {
		return js, true
	}
	return g.spill(fn, js), false
}

var (
	jsEnumValue  = regexp.MustCompile(`^m\d+\$\w+\.\w+$`)
	jsStaticType = regexp.MustCompile(`^\$(?:T\d+|free)$`)
)

func fixedType(js string) bool { return literal(js) || jsStaticType.MatchString(js) }

func (g *jsGen) heldTypes(fn *jsFn, types []string) []string {
	out := slices.Clone(types)
	for i, js := range out {
		if !fixedType(js) {
			out[i] = g.spill(fn, js)
		}
	}
	return out
}

// listViews evaluates n, a list of views, once and in the order it is written.
// It sees into a list written out, two put together, and a local that is either
// (see viewsLocal). Any other is a list made elsewhere.
func (g *jsGen) listViews(fn *jsFn, sc *jsScope, n Node) []*htmlView {
	switch v := uncoercedView(n).(type) {
	case *Block:
		if last := len(v.Forms) - 1; last >= 0 {
			inner := newJSScope(sc)
			for _, f := range v.Forms[:last] {
				g.stmt(fn, inner, f)
			}
			return g.listViews(fn, inner, v.Forms[last])
		}
	case *List:
		if v.elemAs == nil {
			var views []*htmlView
			for _, e := range v.Elements {
				views = append(views, g.oneView(fn, sc, e))
			}
			return views
		}
	case *Addition:
		if concatenates(v) {
			left := g.listViews(fn, sc, v.Left)
			return append(slices.Clip(left), g.listViews(fn, sc, v.Right)...)
		}
	case *Symbol:
		if l := g.viewsOf(fn, sc, v); l != nil {
			return l.views
		}
	}
	return []*htmlView{{js: g.spill(fn, g.expr(fn, sc, n))}}
}

func concatenates(a *Addition) bool {
	return a.leftAs == nil && a.rightAs == nil && isListType(a.GetInferredType())
}

// oneView evaluates n, a view in a list.
func (g *jsGen) oneView(fn *jsFn, sc *jsScope, n Node) *htmlView {
	c, ok := uncoercedView(n).(*FunCall)
	if !ok {
		return &htmlView{js: g.spill(fn, g.expr(fn, sc, n)), one: true}
	}
	d := g.calledDecl(fn, sc, c)
	if t := g.planTag(c, d); t != nil {
		v := g.tagView(fn, sc, t)
		if slices.ContainsFunc(v.args, func(a htmlArg) bool { return a.name == "key" && !a.fixed }) {
			// It may be another element in the next view: the page matches it.
			return &htmlView{js: g.viewJS(v), one: true}
		}
		return v
	}
	apart := d != nil && d.kind == jsDeclFunc && d.mod == g.stdModule("HTML") && !g.isTag(d)
	if apart && d.name == "text" && c.implicit == nil && c.host == nil && len(c.Args) == 1 && !isDecodedType(staticType(c.Args[0].Value)) {
		g.use(d)
		js, fixed := g.held(fn, sc, c.Args[0].Value)
		return &htmlView{decl: d, args: []htmlArg{{name: "text", js: js, fixed: fixed}}, types: g.heldTypes(fn, g.typesFor(sc, c, declFunc(d), nil).args)}
	}
	return &htmlView{js: g.spill(fn, g.expr(fn, sc, n)), one: true, apart: apart}
}

// arranged are views as the children of an element, after its own text if it has
// one: those written out, and between them lists of what is made elsewhere. They
// are one list where nothing is written out, or where the page may have one text
// of two, or parse them together.
func (g *jsGen) arranged(views []*htmlView, text bool) []*htmlView {
	if len(views) == 0 {
		return nil
	}
	whole := !slices.ContainsFunc(views, func(v *htmlView) bool { return v.decl != nil })
	for _, v := range views {
		whole = whole || v.apart || text && v.isText()
		if v.decl != nil {
			text = v.isText()
		}
	}
	if whole {
		return []*htmlView{{js: g.listJS(views)}}
	}
	var out []*htmlView
	for i := 0; i < len(views); {
		j := i
		for j < len(views) && views[j].one {
			j++
		}
		if j > i {
			out = append(out, &htmlView{js: g.listJS(views[i:j])})
			i = j
			continue
		}
		out = append(out, views[i])
		i++
	}
	return out
}

// listJS is the list of views, made anew.
func (g *jsGen) listJS(views []*htmlView) string {
	if len(views) == 1 && views[0].decl == nil && !views[0].one {
		return views[0].js
	}
	parts := make([]string, len(views))
	for i, v := range views {
		switch {
		case v.decl != nil:
			parts[i] = g.viewJS(v)
		case v.one:
			parts[i] = v.js
		default:
			parts[i] = "..." + v.js
		}
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

// --- plans ---

// htmlPlan is a plan being made: its values, and its parts, which say what each
// value is.
type htmlPlan struct{ slots, parts []string }

// slot has js, evaluated by now, in a slot, as what it is to the element at.
func (p *htmlPlan) slot(js string, at []string, is htmlParam) string {
	i := len(p.slots)
	p.slots = append(p.slots, js)
	if is.kind != "" {
		p.parts = append(p.parts, fmt.Sprintf("[%s, [%s], %d, %s]", jsQuote(is.kind), strings.Join(at, ", "), i, jsQuote(is.attr)))
	}
	return fmt.Sprintf("s[%d]", i)
}

// text is slot for a text among siblings, unless it is sure to be one text of
// the page's as it is written.
func (p *htmlPlan) text(js string, at []string) string {
	if literal(js) && js != `""` && js != "null" && !strings.Contains(js, `\`) {
		return js
	}
	return p.slot(js, at, htmlParam{kind: "part"})
}

// types are types, held by now, as they are passed when the call is made.
func (p *htmlPlan) types(types []string) []string {
	out := slices.Clone(types)
	for i, js := range types {
		if !fixedType(js) {
			out[i] = p.slot(js, nil, htmlParam{})
		}
	}
	return out
}

// viewJS is v, a tag's or a text, as a value.
func (g *jsGen) viewJS(v *htmlView) string {
	if v.isText() {
		return callJS(v.decl, []string{v.args[0].js}, v.types)
	}
	p := &htmlPlan{}
	made, key := g.planned(p, v, nil)
	plan := g.htmlDef("P", fmt.Sprintf("{tag: %s, key: %s, make: (s) => %s, parts: [%s]}", jsQuote(v.decl.name), key, made, strings.Join(p.parts, ", ")))
	js := fmt.Sprintf("new $View(%s, [%s])", plan, strings.Join(p.slots, ", "))
	if len(p.slots) == 0 {
		return g.htmlDef("V", js)
	}
	return js
}

func callJS(d *jsDecl, args, types []string) string {
	return d.js + "(" + strings.Join(append(slices.Clip(args), types...), ", ") + ")"
}

// planned puts the values of v, the element at, in p's slots. It is the JS making
// the call with them, and v's key: null, a literal or the number of its slot.
//
// A step of at is a child's place: its index, or [index, slot...] with as many more
// before it as there are in the lists in those slots.
func (g *jsGen) planned(p *htmlPlan, v *htmlView, at []string) (made, key string) {
	if v.isText() {
		return callJS(v.decl, []string{p.text(v.args[0].js, at)}, p.types(v.types)), "null"
	}
	fb := declFunc(v.decl)
	params := paramNames(fb.Inferred)
	args := make([]string, fnWidth(fb.Inferred))
	for i := range args {
		args[i] = "void 0"
	}
	text, key := "null", "null"
	for _, a := range v.args {
		js := a.js
		switch {
		case a.name == "text":
			text = js
			continue
		case a.fixed && a.name == "key":
			key = js
		case a.name == "key":
			key = strconv.Itoa(len(p.slots))
			js = p.slot(js, at, htmlParam{})
		case !a.fixed || a.is.kind == "message" && js != "null":
			// An element with a handler says where it is, whatever it sends.
			js = p.slot(js, at, a.is)
		}
		args[slices.Index(params, a.name)] = js
	}
	switch {
	case len(v.kids) == 0:
		if !literal(text) {
			text = p.slot(text, at, htmlParam{kind: "text"})
		}
	case len(v.kids) == 1 && v.kids[0].decl == nil:
		js := v.kids[0].js
		if text != "null" {
			// The text is the first of the one list that may change.
			with := v.decl.mod.decls["textContent"]
			g.use(with)
			js = callJS(with, []string{text, js}, v.types)
			text = "null"
		}
		args[len(args)-1] = "() => " + p.slot(js, at, htmlParam{kind: "list"})
	default:
		var inner, lists, places, keyed []string
		n := 0
		step := func() string {
			if len(lists) == 0 {
				return strconv.Itoa(n)
			}
			return fmt.Sprintf("[%d, %s]", n, strings.Join(lists, ", "))
		}
		if text != "null" {
			text = p.text(text, append(slices.Clip(at), "0"))
			n++
		}
		for _, k := range v.kids {
			if k.decl == nil {
				i := strconv.Itoa(len(p.slots))
				inner = append(inner, "..."+p.slot(k.js, nil, htmlParam{}))
				places = append(places, "["+step()+", "+i+"]")
				lists = append(lists, i)
				continue
			}
			js, key := g.planned(p, k, append(slices.Clip(at), step()))
			inner = append(inner, js)
			if key != "null" {
				keyed = append(keyed, fmt.Sprintf("{tag: %s, key: %s}", jsQuote(k.decl.name), key))
			}
			n++
		}
		args[len(args)-1] = "() => [" + strings.Join(inner, ", ") + "]"
		// Without a list too, for the page to warn of a key that two of them have.
		if places != nil || len(slices.Compact(slices.Sorted(slices.Values(keyed)))) < len(keyed) {
			p.parts = append(p.parts, fmt.Sprintf(`["among", [%s], [%s], [%s]]`, strings.Join(at, ", "), strings.Join(places, ", "), strings.Join(keyed, ", ")))
		}
	}
	if text != "null" {
		args[slices.Index(params, "text")] = text
	}
	return callJS(v.decl, args, p.types(v.types)), key
}

// --- locals ---

// viewsLocal declares f, a local that is a list with a tag written out in it, as
// what is written, if it is one: each value is evaluated here, once. Where the
// name is read as children it is part of the plan there (listViews). Anywhere
// else it is a list, made when that is first read (readViews).
//
// One that is written to somewhere, in whole or in part, is a variable like any
// other.
func (g *jsGen) viewsLocal(fn *jsFn, sc *jsScope, f *FieldDecl) bool {
	name := f.Name.Name
	if f.Value == nil || f.funDecl() != nil || !g.plansHTML(fn.mod) || g.writesIn(fn.mod)[f.Name.slot()] || !g.writesTag(fn, sc, f.Value) {
		return false
	}
	views := g.listViews(fn, sc, f.Value)
	if countViews(views) > maxHTMLViews {
		js := fn.local(name)
		fn.emit("let " + js + " = " + g.listJS(views) + ";")
		sc.bind(f.Name.slot(), js)
		return true
	}
	v := sc.bind(f.Name.slot(), "")
	v.views, v.viewsIn = views, fn
	return true
}

// readViews is v, a viewsLocal, read as a list: the same one each time.
func (g *jsGen) readViews(v *jsVar) string {
	if v.js == "" {
		v.js = "(" + v.viewsIn.temp() + " ??= " + g.listJS(v.views) + ")"
	}
	return v.js
}

func countViews(views []*htmlView) int {
	n := len(views)
	for _, v := range views {
		n += countViews(v.kids)
	}
	return n
}

// viewsOf is the viewsLocal that s names, or nil.
func (g *jsGen) viewsOf(fn *jsFn, sc *jsScope, s *Symbol) *jsVar {
	if s.enumValue == nil {
		if ref := g.resolveSymbol(fn, sc, s); ref.kind == refLocal && ref.v.views != nil {
			return ref.v
		}
	}
	return nil
}

// writesTag reports whether n is a list that has a tag written out in it, itself
// or in what is put together.
func (g *jsGen) writesTag(fn *jsFn, sc *jsScope, n Node) bool {
	switch v := uncoercedView(n).(type) {
	case *List:
		return v.elemAs == nil && slices.ContainsFunc(v.Elements, func(e Node) bool {
			c, ok := uncoercedView(e).(*FunCall)
			return ok && g.planTag(c, g.calledDecl(fn, sc, c)) != nil
		})
	case *Addition:
		return concatenates(v) && (g.writesTag(fn, sc, v.Left) || g.writesTag(fn, sc, v.Right))
	case *Symbol:
		return g.viewsOf(fn, sc, v) != nil
	}
	return false
}

// writesIn are the names that m's statements write, or write a part of.
func (g *jsGen) writesIn(m *jsModule) map[string]bool {
	names, ok := g.html.written[m]
	if !ok {
		names = map[string]bool{}
		for _, f := range m.files {
			f.Walk(func(n Node) bool {
				if r, ok := n.(*Reassignment); ok {
					if p, err := getPath(r.Target); err == nil {
						if s, ok := p.root.(*Symbol); ok {
							names[s.slot()] = true
						}
					}
				}
				return true
			})
		}
		if g.html.written == nil {
			g.html.written = map[*jsModule]map[string]bool{}
		}
		g.html.written[m] = names
	}
	return names
}

// --- output ---

// htmlDef names the JS js, defined once.
func (g *jsGen) htmlDef(kind, js string) string {
	name, ok := g.html.names[js]
	if !ok {
		if g.html.names == nil {
			g.html.names = map[string]string{}
		}
		name = fmt.Sprintf("$%s%d", kind, len(g.html.names))
		g.html.names[js] = name
		g.html.defs = append(g.html.defs, "const "+name+" = "+js+";\n")
	}
	return name
}

// htmlJS defines the plans, before anything runs, and tells the page's client which
// classes the library's views are ($rt.views): no app's own View is taken for one
// of them, whatever its name and fields. A class that the program has no use for
// isn't there, as it has no value of it either.
func (g *jsGen) htmlJS() string {
	m := g.stdModule("HTML")
	if m == nil || g.stdModule("Web") == nil {
		return ""
	}
	var b strings.Builder
	var views []string
	for _, name := range []string{"Element", "Text", "Raw"} {
		if d := m.decls[name]; d.emitted {
			views = append(views, name+": "+d.js)
		}
	}
	// The page looks through a component's view in another's, to the plans in it.
	if d := g.stdModule("Web").decls["Embedded"]; d != nil && d.emitted {
		views = append(views, "Embedded: "+d.js)
	}
	b.WriteString("$rt.views = {" + strings.Join(views, ", ") + "};\n")
	if g.html.memo {
		b.WriteString(jsMemo)
		b.WriteString(strings.Join(g.html.methods, ""))
	}
	if len(g.html.defs) > 0 {
		b.WriteString(jsViews)
		b.WriteString("const $View = $planned(" + m.decls["Element"].js + ");\n")
		b.WriteString(strings.Join(g.html.defs, ""))
	}
	return b.String()
}
