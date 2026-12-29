package dang

import (
	"fmt"
	"slices"
	"strings"

	"github.com/vito/dang/v2/pkg/hm"
)

// Types at runtime.
//
// JS values don't say what the interpreter's do of their types: a number may
// be an Int or a Float, and a list or map holds no element type. Where the
// static type doesn't settle it, the compiled program carries types itself,
// as values (js/runtime.js, "types"):
//
//   - A function whose signature has type variables takes what each stands for
//     in the call, after its parameters, in the order its signature first
//     mentions them (see fnTypeVars). So do the factory of a generic type,
//     whose instances keep them ($targs), and a function value: where one is
//     handed off as another type, an adapter works out its own from the
//     slot's (see handOff), as the interpreter's fnView does.
//   - In a program with a pattern that needs it, lists, maps and records
//     record the type they are built with ($ty), as the interpreter's do (see
//     recordedElemType).
//
// What a type variable stands for isn't known everywhere: a generic function
// may be called in a way that can't say. An operation on numbers that depends
// on it then stops the program rather than guess. A pattern does better: the
// compiler follows where types get lost (typeNode), and refuses a pattern that
// may meet a value built where they are (see checkArms).

// typeNode is a type variable whose stand-in is passed at runtime: unknown if
// some call can't say what it is, or passes a type that depends on (deps) one
// that is.
type typeNode struct {
	unknown bool
	why     string
	deps    []*typeNode
}

// lose marks n unknown, for the reason why.
func (n *typeNode) lose(why string) {
	if !n.unknown {
		n.unknown, n.why = true, why
	}
}

// lost returns the unknown node n is or depends on, or nil.
func (n *typeNode) lost(seen map[*typeNode]bool) *typeNode {
	if n.unknown {
		return n
	}
	if seen[n] {
		return nil
	}
	seen[n] = true
	for _, d := range n.deps {
		if l := d.lost(seen); l != nil {
			return l
		}
	}
	return nil
}

// typeValue is the JS of a type at runtime, and the type variables it depends
// on. Its js is "void 0" where it isn't known.
type typeValue struct {
	js      string
	uses    []*typeNode
	unknown bool
}

// typeBuilder is a list, map or record built somewhere in the program: the
// type it has, in the terms of the code building it, with what that depends
// on.
type typeBuilder struct {
	at   SourceLocatable
	typ  hm.Type
	uses []*typeNode
	// lost is set where the type isn't known whatever the calls pass.
	lost string
}

// typeArm is a pattern decided by the types lists, maps and records recorded,
// with the types of the operand's that it doesn't settle.
type typeArm struct {
	at      SourceLocatable
	pattern hm.Type
	from    []hm.Type
}

const freeType = "$free"

// typeKey is the scope name of what the type variable tv stands for: a
// declaration's variables are its own (see FunctionBase.bodyVars).
func typeKey(tv hm.TypeVariable) string {
	return fmt.Sprintf("$ty:%d", int64(tv.Unbounded()))
}

// fnTypeVars are the type variables of a function's signature that each call
// picks, in the order the signature first mentions them.
func fnTypeVars(ft *hm.FunctionType) []hm.TypeVariable {
	if ft == nil {
		return nil
	}
	var vars []hm.TypeVariable
	typeVarsOf(ft, func(tv hm.TypeVariable) {
		if tv.IsRigid() || tv.IsWeak() {
			return
		}
		if !slices.ContainsFunc(vars, func(v hm.TypeVariable) bool { return v.Unbounded() == tv.Unbounded() }) {
			vars = append(vars, tv)
		}
	})
	return vars
}

// fnWidth is how many arguments a function of type ft takes before the types:
// its parameters, and its block.
func fnWidth(ft *hm.FunctionType) int {
	n := len(paramNames(ft))
	if ft != nil && ft.Block() != nil {
		n++
	}
	return n
}

// callTypes reads what the type variables of a function of type sig are in a
// call checked as checked, as the interpreter does (see fnView.retype).
func callTypes(sig, checked *hm.FunctionType) hm.Subs {
	if view := (*fnView)(nil).retype(sig, checked, nil); view != nil {
		return view.args
	}
	return nil
}

// fnNodes are the nodes of the type variables of the function fb.
func (g *jsGen) fnNodes(fb *FunctionBase) []*typeNode {
	nodes, ok := g.nodes[fb]
	if !ok {
		nodes = make([]*typeNode, len(fnTypeVars(fb.Inferred)))
		for i := range nodes {
			nodes[i] = &typeNode{}
		}
		g.nodes[fb] = nodes
	}
	return nodes
}

// bindTypeParams binds the types fb takes after its parameters in sc,
// returning their JS names.
func (g *jsGen) bindTypeParams(fn *jsFn, sc *jsScope, fb *FunctionBase) []string {
	var names []string
	for i, tv := range fnTypeVars(fb.Inferred) {
		js := fn.local("$T")
		v := &jsVar{js: js, node: g.fnNodes(fb)[i]}
		sc.vars[typeKey(tv)] = v
		own := hm.Type(hm.Rigid(tv))
		if o, ok := fb.ownVars[tv]; ok {
			own = o
		}
		if otv, ok := own.(hm.TypeVariable); ok {
			sc.vars[typeKey(otv)] = v
		}
		names = append(names, js)
	}
	return names
}

// classVar is one type parameter of a generic type, as its constructor's
// signature has it: index is its place among the type's own.
type classVar struct {
	tv    hm.TypeVariable
	index int
}

// classVars are the type parameters of c's type in the order its factory takes
// them, which is that of any function's (see fnTypeVars).
func classVars(c *jsClass) []classVar {
	if c == nil || c.od == nil || c.od.Inferred == nil || !c.od.Inferred.IsGeneric() {
		return nil
	}
	t := c.od.Inferred
	var vars []classVar
	for _, tv := range fnTypeVars(t.constructorType) {
		i := slices.IndexFunc(t.ctorVars, func(v hm.TypeVariable) bool { return v.Unbounded() == tv.Unbounded() })
		if i >= 0 {
			vars = append(vars, classVar{tv, i})
		}
	}
	return vars
}

// classNodes are the nodes of the type parameters of c's type, as its
// instances are made (made), and as its methods see them (seen): one that is
// covariant or contravariant may have another view of it.
type classNodes struct {
	made, seen []*typeNode
}

func (g *jsGen) classNodes(c *jsClass) *classNodes {
	nodes, ok := g.classTypes[c]
	if !ok {
		nodes = &classNodes{}
		for range c.od.Inferred.typeParams {
			made := &typeNode{}
			nodes.made = append(nodes.made, made)
			nodes.seen = append(nodes.seen, &typeNode{deps: []*typeNode{made}})
		}
		g.classTypes[c] = nodes
	}
	return nodes
}

// bindClassTypes binds the types c's factory takes in sc, returning their JS
// names.
func (g *jsGen) bindClassTypes(fn *jsFn, sc *jsScope, c *jsClass) []string {
	var names []string
	for _, cv := range classVars(c) {
		js := fn.local("$T")
		v := &jsVar{js: js, node: g.classNodes(c).made[cv.index]}
		sc.vars[typeKey(cv.tv)] = v
		for _, tv := range c.paramVars(cv.index) {
			sc.vars[typeKey(tv)] = v
		}
		names = append(names, js)
	}
	return names
}

// paramVars are the variables that c's code has for its type's parameter i:
// the parameter, and those of the extensions that ask more of it.
func (c *jsClass) paramVars(i int) []hm.TypeVariable {
	t := c.od.Inferred
	vars := []hm.TypeVariable{t.typeParams[i]}
	for _, x := range t.extensions {
		if i < len(x.vars) {
			vars = append(vars, x.vars[i])
		}
	}
	return vars
}

// typeVar finds what the type variable tv stands for where sc is: a type the
// enclosing function or factory was passed, or one the enclosing method's
// receiver keeps.
func (g *jsGen) typeVar(sc *jsScope, tv hm.TypeVariable) (typeValue, bool) {
	key := typeKey(tv)
	for s := sc; s != nil; s = s.parent {
		if v, ok := s.vars[key]; ok {
			return typeValue{js: v.js, uses: []*typeNode{v.node}}, true
		}
		c := s.class
		if c == nil || c.od == nil || c.od.Inferred == nil || !c.od.Inferred.IsGeneric() {
			continue
		}
		for i := range c.od.Inferred.typeParams {
			if slices.ContainsFunc(c.paramVars(i), func(v hm.TypeVariable) bool { return v.Unbounded() == tv.Unbounded() }) {
				self := s.self
				if self == "" {
					self = "self"
				}
				return typeValue{js: fmt.Sprintf("$targ(%s, %d)", self, i), uses: []*typeNode{g.classNodes(c).seen[i]}}, true
			}
		}
	}
	return typeValue{}, false
}

// typeOf is the value of type t at runtime, where sc is.
func (g *jsGen) typeOf(sc *jsScope, t hm.Type) typeValue {
	if t == nil {
		return typeValue{js: freeType}
	}
	t = hm.ResolveWeak(t)
	if t == receiverUnknown {
		return typeValue{js: "void 0", unknown: true}
	}
	if len(t.FreeTypeVar()) == 0 && !recordHoldsVars(t) {
		return typeValue{js: g.typeConst(t)}
	}
	build := func(helper string, parts ...hm.Type) typeValue {
		var out typeValue
		args := make([]string, len(parts))
		for i, p := range parts {
			v := g.typeOf(sc, p)
			args[i] = v.js
			out.uses = append(out.uses, v.uses...)
			out.unknown = out.unknown || v.unknown
		}
		out.js = helper + "(" + strings.Join(args, ", ") + ")"
		return out
	}
	switch v := t.(type) {
	case hm.TypeVariable:
		if tv, ok := g.typeVar(sc, v); ok {
			return tv
		}
		if v.IsRigid() {
			return typeValue{js: "void 0", unknown: true}
		}
		// One nothing has decided stands for any type.
		return typeValue{js: freeType}
	case hm.NullableTypeVariable:
		return build("$tnull", v.TypeVariable)
	case hm.NonNullType:
		return build("$tnn", v.Type)
	case *hm.UnionType:
		return build("$tunion", v.Options...)
	case *Type:
		if elem, ok := elemOf(ListTypeModule, v); ok {
			return build("$tlist", elem)
		}
		if val, ok := elemOf(MapTypeModule, v); ok {
			return build("$tmap", val)
		}
		if isRecordModule(v) {
			fields := v.AsRecord().Fields
			types := make([]hm.Type, len(fields))
			names := make([]string, len(fields))
			for i, f := range fields {
				types[i], _ = f.Value.Type()
				names[i] = jsQuote(f.Key)
			}
			out := build("", types...)
			out.js = "$trec([" + strings.Join(names, ", ") + "], [" + strings.TrimSuffix(strings.TrimPrefix(out.js, "("), ")") + "])"
			return out
		}
		// An instance of a generic type: patterns tell it by its origin
		// alone (one that needs the arguments is refused), and it shows
		// its fields by the types it keeps.
		return typeValue{js: g.typeConst(v.Origin())}
	}
	// Functions.
	return typeValue{js: g.typeConst(t)}
}

// recordHoldsVars reports whether t is, or holds, a record with type
// variables, which its own FreeTypeVar leaves out.
func recordHoldsVars(t hm.Type) bool {
	found := false
	typeVarsOf(t, func(hm.TypeVariable) { found = true })
	return found
}

// typeConst returns the constant holding the type t, which has no type
// variables but, for a generic type, its own.
func (g *jsGen) typeConst(t hm.Type) string {
	for i, have := range g.typeConsts {
		if have.Eq(t) && t.Eq(have) {
			return fmt.Sprintf("$T%d", i)
		}
	}
	var def string
	switch v := t.(type) {
	case hm.NonNullType:
		def = "$tnn(" + g.typeConst(v.Type) + ")"
	case *hm.UnionType:
		opts := make([]string, len(v.Options))
		for i, o := range v.Options {
			opts[i] = g.typeConst(o)
		}
		def = "$tunion(" + strings.Join(opts, ", ") + ")"
	case *Type:
		if elem, ok := elemOf(ListTypeModule, v); ok {
			def = "$tlist(" + g.typeConst(elem) + ")"
		} else if val, ok := elemOf(MapTypeModule, v); ok {
			def = "$tmap(" + g.typeConst(val) + ")"
		} else if isRecordModule(v) {
			var names, types []string
			for _, f := range v.AsRecord().Fields {
				ft, _ := f.Value.Type()
				names = append(names, jsQuote(f.Key))
				types = append(types, g.typeConst(ft))
			}
			def = "$trec([" + strings.Join(names, ", ") + "], [" + strings.Join(types, ", ") + "])"
		}
	}
	if def == "" {
		shape := g.dispShape(nil, t)
		def = "$tname(" + shape
		switch t {
		case IntType:
			def += ", true"
		case FloatType:
			def += ", false"
		}
		def += ")"
	}
	// Those of its parts are before it.
	id := len(g.typeConsts)
	g.typeConsts = append(g.typeConsts, t)
	g.typeDefs = append(g.typeDefs, def)
	return fmt.Sprintf("$T%d", id)
}

// typeTable is the program's type constants, with, for each named type a
// pattern asks for, the ones that fit it.
func (g *jsGen) typeTable() string {
	var b strings.Builder
	for i, def := range g.typeDefs {
		fmt.Fprintf(&b, "const $T%d = %s;\n", i, def)
	}
	return b.String()
}

// typeFitTable says which named types fit those the program's patterns name.
func (g *jsGen) typeFitTable() string {
	var b strings.Builder
	for w, want := range g.typeConsts {
		wt, ok := want.(*Type)
		if !ok || !g.patternTypes[w] {
			continue
		}
		var fit []string
		for h, have := range g.typeConsts {
			if ht, ok := have.(*Type); ok && strings.HasPrefix(g.typeDefs[h], "$tname") && moduleFitsVia(ht, wt, true, map[*Type]bool{}) {
				fit = append(fit, fmt.Sprintf("$T%d", h))
			}
		}
		fmt.Fprintf(&b, "$T%d.fits = new Set([%s]);\n", w, strings.Join(fit, ", "))
	}
	return b.String()
}

// passTypes is the JS of the types passed for vars, in a call that reads them
// as read, noting which of the callee's nodes depend on what.
func (g *jsGen) passTypes(sc *jsScope, vars []hm.TypeVariable, read hm.Subs, nodes []*typeNode, why string) []string {
	args := make([]string, len(vars))
	for i, tv := range vars {
		v := typeValue{js: freeType}
		if t, ok := read[tv]; ok {
			v = g.typeOf(sc, t)
		}
		args[i] = v.js
		if i < len(nodes) {
			nodes[i].deps = append(nodes[i].deps, v.uses...)
			if v.unknown {
				nodes[i].lose(why)
			}
		}
	}
	return args
}

// callTypeArgs is the JS of the types a call of a function of type sig,
// checked as site has it, passes after its arguments. callee is the function,
// where it is known.
func (g *jsGen) callTypeArgs(sc *jsScope, at SourceLocatable, sig *hm.FunctionType, site *callSite, callee *FunctionBase) []string {
	if callee != nil {
		sig = callee.Inferred
	}
	vars := fnTypeVars(sig)
	if len(vars) == 0 {
		return nil
	}
	why := "the call at " + srcLoc(at)
	var nodes []*typeNode
	if callee != nil {
		nodes = g.fnNodes(callee)
	} else {
		for range vars {
			nodes = append(nodes, g.anyValue)
		}
	}
	if site == nil || site.checked == nil {
		args := make([]string, len(vars))
		for i := range vars {
			args[i] = "void 0"
			nodes[i].lose(why)
		}
		return args
	}
	return g.passTypes(sc, vars, callTypes(sig, site.checked), nodes, why)
}

// ctorTypeArgs is the JS of the types a call of c's factory, making a value of
// type made, passes after its arguments.
func (g *jsGen) ctorTypeArgs(sc *jsScope, at SourceLocatable, c *jsClass, made hm.Type) []string {
	vars := classVars(c)
	if len(vars) == 0 {
		return nil
	}
	inst := namedType(made)
	args := make([]string, len(vars))
	nodes := g.classNodes(c)
	for i, cv := range vars {
		v := typeValue{js: freeType}
		if inst != nil && inst.Origin() == c.od.Inferred && cv.index < len(inst.TypeArgs()) {
			v = g.typeOf(sc, inst.TypeArgs()[cv.index])
		}
		args[i] = v.js
		node := nodes.made[cv.index]
		node.deps = append(node.deps, v.uses...)
		if v.unknown {
			node.lose("the call at " + srcLoc(at))
		}
	}
	return args
}

// srcLoc is where n is, for messages.
func srcLoc(n SourceLocatable) string {
	if n != nil && !isNilNode(n) {
		if loc := n.GetSourceLocation(); loc != nil {
			return fmt.Sprintf("line %d", loc.Line)
		}
	}
	return "some place"
}

// loseFn marks the type variables of fb as unknown: it is used in a way that
// can't pass them.
func (g *jsGen) loseFn(fb *FunctionBase, why string) {
	for _, n := range g.fnNodes(fb) {
		n.lose(why)
	}
}

// loseClass is loseFn for c's factory.
func (g *jsGen) loseClass(c *jsClass, why string) {
	if len(classVars(c)) == 0 {
		return
	}
	for _, n := range g.classNodes(c).made {
		n.lose(why)
	}
}

// useAsValue notes that a generic function is referred to as a value at n:
// kept says that its type variables stay the reference's own, to be passed
// where it is called or handed off. Else nothing passes them.
func (g *jsGen) useAsValue(n SourceLocatable, fb *FunctionBase, c *jsClass, kept bool) {
	why := "the reference at " + srcLoc(n)
	var nodes []*typeNode
	if fb != nil {
		nodes = g.fnNodes(fb)
	} else if c != nil && len(classVars(c)) > 0 {
		nodes = g.classNodes(c).made
	}
	for _, node := range nodes {
		node.deps = append(node.deps, g.anyValue)
		if !kept {
			node.lose(why)
		}
	}
}

// keepRef notes that n, about to be compiled, is where a reference to a
// generic function keeps its type variables its own: a binding, or a handoff.
func (g *jsGen) keepRef(n Node) {
	for {
		switch v := n.(type) {
		case *Grouped:
			n = v.Expr
			continue
		case *FunctionRef:
			n = v.Expr
			continue
		case *NonNullAssert:
			n = v.Expr
			continue
		}
		break
	}
	g.keep = n
}

// refersTo notes the reference n to a function, if it is one.
func (g *jsGen) refersTo(fn *jsFn, sc *jsScope, n Node) {
	kept := g.keep == n
	if fb, c := g.referent(fn, sc, n); fb != nil || c != nil {
		g.useAsValue(n, fb, c, kept)
	} else if !kept && len(fnTypeVars(jsFnType(n.GetInferredType()))) > 0 {
		g.anyValue.lose("the reference at " + srcLoc(n))
	}
}

// viewed is recv, a value of type recvType, of c's, as its methods see it: with
// the type arguments recvType has, which may be wider than those it was made
// with (see FunctionValue.withReceiverType). Only what they build shows it.
func (g *jsGen) viewed(sc *jsScope, recv string, recvType hm.Type, c *jsClass) string {
	if !g.recordTypes || !c.widens() {
		return recv
	}
	args := namedType(recvType).TypeArgs()
	if len(args) == 0 {
		return recv
	}
	nodes := g.classNodes(c)
	types := make([]string, len(args))
	for i, arg := range args {
		v := g.typeOf(sc, arg)
		types[i] = v.js
		nodes.seen[i].deps = append(nodes.seen[i].deps, v.uses...)
		if v.unknown {
			nodes.seen[i].lose("a use of it")
		}
	}
	return "$view(" + recv + ", [" + strings.Join(types, ", ") + "])"
}

// widens reports whether a value of c's type may be one of another instance
// too.
func (c *jsClass) widens() bool {
	if len(classVars(c)) == 0 {
		return false
	}
	t := c.od.Inferred
	for i := range t.typeParams {
		if hm.VarianceAt(t.variances, i) != hm.Invariant {
			return true
		}
	}
	return false
}

// throughInterface notes that the member name of a value of type iface is read
// at n: a method of a generic type then runs with type arguments the interface
// may show otherwise (see bodyArg), and a generic method with none of its own.
func (g *jsGen) throughInterface(n SourceLocatable, iface *Type, name string) {
	why := "the call through " + iface.String() + " at " + srcLoc(n)
	origin := canonicalModule(iface).Origin()
	for _, d := range g.ifaceClasses(origin) {
		if _, ok := d.node.(*ObjectDecl); !ok {
			continue
		}
		c := g.classOf(d)
		if g.recordTypes && c.widens() {
			for _, node := range g.classNodes(c).seen {
				node.lose(why)
			}
		}
		if fb := funcBase(c.methods[name]); fb != nil && len(paramNames(jsFnType(memberType(origin, name)))) == 0 {
			// Read as a value (see $prop).
			g.loseFn(fb, why)
		}
	}
}

// handOff adapts v, a function value of type sig (n's), to the type it is
// handed off as: taking the slot's parameters in the slot's order, and passing
// the function what its own type variables are in terms of the slot's (see
// fnHandoff).
func (g *jsGen) handOff(fn *jsFn, sc *jsScope, n *Coerce, v string) string {
	from, to := fnTypeOf(n.handoff.from), fnTypeOf(n.handoff.to)
	if from == nil {
		return v
	}
	sig, nodes := g.valueSig(fn, sc, n.Expr)
	if sig == nil {
		sig = from
	}
	vars := fnTypeVars(sig)
	if to == nil {
		// A slot of a type variable's: used at the type it has.
		to = from
	}
	own, slot := paramNames(sig), paramNames(to)
	slotOf := map[string]string{}
	for have, want := range n.Relabel {
		slotOf[have] = want
	}
	order := make([]int, len(own))
	same := true
	for i, name := range own {
		if want, ok := slotOf[name]; ok {
			name = want
		}
		order[i] = slices.Index(slot, name)
		same = same && order[i] == i
	}
	block := sig.Block() != nil
	if block && len(own) != len(slot) {
		same = false
	}
	if same && len(vars) == 0 {
		return v
	}
	asc := newJSScope(sc)
	params := make([]string, len(slot))
	for i := range slot {
		params[i] = fmt.Sprintf("$p%d", i)
	}
	if to.Block() != nil {
		params = append(params, "$b")
	}
	for i, tv := range fnTypeVars(to) {
		js := fmt.Sprintf("$t%d", i)
		asc.vars[typeKey(tv)] = &jsVar{js: js, node: g.anyValue}
		params = append(params, js)
	}
	args := make([]string, len(own))
	for i, at := range order {
		args[i] = "void 0"
		if at >= 0 {
			args[i] = params[at]
		}
	}
	if block {
		if to.Block() != nil {
			args = append(args, "$b")
		} else {
			args = append(args, "void 0")
		}
	}
	args = append(args, g.passTypes(asc, vars, callTypes(sig, from), nodes, "the reference at "+srcLoc(n))...)
	return "$adapt(" + v + ", ($f) => (" + strings.Join(params, ", ") + ") => $f(" + strings.Join(args, ", ") + "))"
}

// valueSig is the signature of the function n refers to, as the function is
// called, with its nodes; or n's own type.
func (g *jsGen) valueSig(fn *jsFn, sc *jsScope, n Node) (*hm.FunctionType, []*typeNode) {
	if fb, c := g.referent(fn, sc, n); fb != nil && fb.Inferred != nil {
		return fb.Inferred, g.fnNodes(fb)
	} else if c != nil && c.od != nil && c.od.Inferred != nil && c.od.Inferred.constructorType != nil {
		var nodes []*typeNode
		for _, cv := range classVars(c) {
			nodes = append(nodes, g.classNodes(c).made[cv.index])
		}
		return c.od.Inferred.constructorType, nodes
	}
	return jsFnType(staticType(n)), nil
}

// referent is the function, or the type whose constructor it is, that n refers
// to by name, if it can be told.
func (g *jsGen) referent(fn *jsFn, sc *jsScope, n Node) (*FunctionBase, *jsClass) {
	switch v := unwrapGrouped(n).(type) {
	case *FunctionRef:
		return g.referent(fn, sc, v.Expr)
	case *FunDecl:
		return &v.FunctionBase, nil
	case *Symbol:
		if v.enumValue != nil {
			return nil, nil
		}
		switch ref := g.resolve(fn, sc, v.Name); ref.kind {
		case refLocal:
			return ref.v.fn, nil
		case refMember:
			return funcBase(ref.class.methods[ref.member]), nil
		case refTop:
			return g.declReferent(ref.decl)
		}
	case *Select:
		if v.staticOwner != nil {
			if st := g.staticsOf(v.staticOwner); st != nil {
				return funcBase(st.class.methods[v.Field.Name]), nil
			}
			return nil, nil
		}
		if ns, enum := g.namespaceOf(fn, sc, v.Receiver); ns != nil && enum == nil {
			if d, ok := ns.decls[v.Field.Name]; ok {
				return g.declReferent(d)
			}
			return nil, nil
		}
		if md := g.scalarMethod(v.Receiver.GetInferredType(), v.Field.Name); md != nil {
			return funcBase(md.class.methods[v.Field.Name]), nil
		}
		if c, ok := g.classForType(v.Receiver.GetInferredType()); ok {
			return funcBase(c.methods[v.Field.Name]), nil
		}
	}
	return nil, nil
}

func (g *jsGen) declReferent(d *jsDecl) (*FunctionBase, *jsClass) {
	switch d.kind {
	case jsDeclFunc:
		return declFunc(d), nil
	case jsDeclClass:
		return nil, g.classOf(d)
	}
	return nil, nil
}

// --- what lists, maps and records record ---

// built is js, a list, map or record just built at n as a value of static type
// t, recording that type where the program's patterns ask for it.
func (g *jsGen) built(sc *jsScope, n SourceLocatable, js string, t hm.Type) string {
	if !g.recordTypes || t == nil {
		return js
	}
	t = hm.ResolveWeak(t)
	if !recordsType(t) {
		return js
	}
	v := g.typeOf(sc, unwrapNonNull(t))
	g.builds(n, t, v)
	return "$as(" + js + ", " + v.js + ")"
}

// recordsType reports whether values of type t record what they were built as.
func recordsType(t hm.Type) bool {
	tt, ok := unwrapNonNull(t).(*Type)
	return ok && (tt.isCollection() || isRecordModule(tt))
}

// builds notes that n builds a value of type t, v at runtime.
func (g *jsGen) builds(n SourceLocatable, t hm.Type, v typeValue) {
	b := typeBuilder{at: n, typ: t, uses: v.uses}
	if v.unknown {
		b.lost = "its type parameters aren't known there"
	}
	if len(v.uses) > 0 || v.unknown {
		g.builders = append(g.builders, b)
	}
}

// retyped is js, a value of type src handed off at n as target: a list or map
// in it takes on the target's type, as the interpreter's do.
func (g *jsGen) retyped(sc *jsScope, n SourceLocatable, js string, target hm.Type) string {
	if !g.recordTypes || target == nil {
		return js
	}
	tt, ok := unwrapNonNull(hm.ResolveWeak(target)).(*Type)
	if !ok || !tt.isCollection() {
		return js
	}
	v := g.typeOf(sc, tt)
	if v.js == freeType {
		return js
	}
	g.builds(n, tt, v)
	return "$retype(" + js + ", " + v.js + ")"
}

// --- patterns ---

// typeLeaves are the types a value of type t may be of, its unions taken
// apart, each non-null.
func typeLeaves(t hm.Type) []hm.Type {
	var leaves []hm.Type
	seen := map[*Type]bool{}
	var walk func(hm.Type)
	walk = func(t hm.Type) {
		t = unwrapNonNull(hm.ResolveWeak(t))
		if u, ok := t.(*hm.UnionType); ok {
			for _, o := range u.Options {
				walk(o)
			}
			return
		}
		if tt, ok := t.(*Type); ok {
			if c := canonicalModule(tt); c.Kind == UnionKind {
				if seen[c] {
					return
				}
				seen[c] = true
				for _, m := range tt.GetMembers() {
					walk(m)
				}
				return
			}
		}
		leaves = append(leaves, hm.NonNullType{Type: t})
	}
	walk(t)
	return leaves
}

// jsKind is what JS can tell of a value of type t by itself: values of two
// types of one kind look alike.
func jsKind(t hm.Type) string {
	tt := namedType(t)
	if tt == nil {
		return ""
	}
	switch {
	case tt == IntType || tt == FloatType:
		return "number"
	case tt == BooleanType:
		return ""
	case tt.Kind == ScalarKind:
		return "string"
	}
	return ""
}

// patternTest tests that subject, a value of type operand, matches the type
// pattern t, at n.
func (g *jsGen) patternTest(n SourceLocatable, subject string, t, operand hm.Type) string {
	if t == nil {
		return g.failAt(n, "type pattern without a resolved type")
	}
	leaves := typeLeaves(operand)
	var tests []string
	for _, p := range typeLeaves(t) {
		tests = append(tests, g.leafTest(n, subject, p, t, leaves))
	}
	switch len(tests) {
	case 0:
		return "false"
	case 1:
		return tests[0]
	}
	return "(" + strings.Join(tests, " || ") + ")"
}

// leafTest is patternTest for one of the types of the pattern, p.
func (g *jsGen) leafTest(n SourceLocatable, subject string, p, pattern hm.Type, leaves []hm.Type) string {
	covers := func(leaf hm.Type) bool { return fits(leaf, pattern, true) }
	if kind := jsKind(p); kind != "" {
		for _, leaf := range leaves {
			if jsKind(leaf) == kind && !covers(leaf) {
				what := "an Int and a Float are both numbers"
				if kind == "string" {
					what = fmt.Sprintf("a %s and a %s are both strings", unwrapNonNull(p), unwrapNonNull(leaf))
				}
				return g.failAt(n, "pattern %s can't be told from %s when compiled to JS, where %s: give the values records or types of their own to match", p, leaf, what)
			}
		}
	}
	pt, ok := unwrapNonNull(p).(*Type)
	if !ok || !recordsType(pt) {
		return g.typeTest(n, subject, p)
	}
	// By shape alone where every value of that shape the operand may be is
	// of the pattern's type; else by the type it recorded.
	shape := func(t hm.Type) bool {
		tt, ok := unwrapNonNull(t).(*Type)
		if !ok {
			// A type variable: anything.
			return true
		}
		if isRecordModule(pt) {
			return isRecordModule(tt) && sameFieldNames(canonicalModule(tt), canonicalModule(pt))
		}
		return tt.isCollection() && tt.Origin() == pt.Origin()
	}
	var from []hm.Type
	for _, leaf := range leaves {
		if shape(leaf) && !covers(leaf) {
			from = append(from, leaf)
		}
	}
	if len(from) == 0 {
		return g.shapeTest(subject, pt)
	}
	g.needsTypes = true
	g.arms = append(g.arms, typeArm{at: n, pattern: p, from: from})
	return "$is(" + subject + ", " + g.patternType(pt) + ")"
}

// shapeTest tests that subject is a list, a map or a record with t's fields.
func (g *jsGen) shapeTest(subject string, t *Type) string {
	switch {
	case t.Origin() == ListTypeModule:
		return "Array.isArray(" + subject + ")"
	case t.Origin() == MapTypeModule:
		return "(" + subject + " instanceof Map)"
	}
	var keys []string
	for _, f := range t.AsRecord().Fields {
		keys = append(keys, jsQuote(f.Key))
	}
	return "($isRecord(" + subject + ") && $hasFields(" + subject + ", [" + strings.Join(keys, ", ") + "]))"
}

// patternType is the constant of a type a pattern asks for, with what the
// runtime needs to test values against it: which named types fit it (see
// typeFitTable), and, for a value that recorded no type, a test of its
// contents.
func (g *jsGen) patternType(t hm.Type) string {
	js := g.typeConst(t)
	var mark func(t hm.Type)
	mark = func(t hm.Type) {
		var id int
		fmt.Sscanf(g.typeConst(t), "$T%d", &id)
		if g.patternTypes[id] {
			return
		}
		g.patternTypes[id] = true
		switch v := t.(type) {
		case hm.NonNullType:
			mark(v.Type)
		case *hm.UnionType:
			for _, o := range v.Options {
				mark(o)
			}
		case *Type:
			if elem, ok := collectionElem(v); ok {
				mark(elem)
				return
			}
			if isRecordModule(v) {
				for _, f := range v.AsRecord().Fields {
					ft, _ := f.Value.Type()
					mark(ft)
				}
				return
			}
			g.typeTests = append(g.typeTests, fmt.Sprintf("$T%d.test = ($e) => %s;\n", id, g.namedTypeTest(nil, "$e", v)))
		}
	}
	mark(t)
	return js
}

// checkArms refuses the patterns that may meet a list, map or record built
// where the types it holds aren't known: the interpreter knows, and which arm
// it takes can't be told.
func (g *jsGen) checkArms() {
	for _, arm := range g.arms {
	builders:
		for _, b := range g.builders {
			lost := b.lost
			for _, u := range b.uses {
				if l := u.lost(map[*typeNode]bool{}); lost == "" && l != nil {
					lost = l.why + " doesn't say what its type parameters are"
				}
			}
			if lost == "" {
				continue
			}
			for _, leaf := range arm.from {
				if mayBe(b.typ, leaf) {
					g.failAt(arm.at, "pattern %s can't be decided when compiled to JS: it may meet the %s built at %s, and %s", arm.pattern, hm.NonNull(b.typ), srcLoc(b.at), lost)
					break builders
				}
			}
		}
	}
}

// mayBe reports whether a value of type have, whose type variables may stand
// for anything, may be a value of type want.
func mayBe(have, want hm.Type) bool {
	have, want = unwrapNonNull(hm.ResolveWeak(have)), unwrapNonNull(hm.ResolveWeak(want))
	for _, t := range []hm.Type{have, want} {
		switch t.(type) {
		case hm.TypeVariable, hm.NullableTypeVariable:
			return true
		}
	}
	if u, ok := have.(*hm.UnionType); ok {
		return slices.ContainsFunc(u.Options, func(o hm.Type) bool { return mayBe(o, want) })
	}
	if u, ok := want.(*hm.UnionType); ok {
		return slices.ContainsFunc(u.Options, func(o hm.Type) bool { return mayBe(have, o) })
	}
	h, hok := have.(*Type)
	w, wok := want.(*Type)
	if !hok || !wok {
		return hok == wok && have.Eq(want)
	}
	if he, we, ok := collectionElems(h, w); ok {
		return mayBe(he, we)
	}
	if isRecordModule(h) && isRecordModule(w) {
		return recordFieldsMatch(canonicalModule(h), canonicalModule(w), mayBe)
	}
	return h.Origin() == w.Origin() || modulesOverlap(h, w) ||
		h.Kind == InterfaceKind || w.Kind == InterfaceKind
}

// takesTypes reports whether the class's method called name is passed what its
// own type variables stand for.
func (c *jsClass) takesTypes(name string) bool {
	fb := funcBase(c.methods[name])
	return fb != nil && len(fnTypeVars(fb.Inferred)) > 0
}

// implTypes are the types that the method name of the class d declares takes,
// when called through iface with types for the type variables of its signature
// there, ft: what fitting the method to the interface made of its own.
func (g *jsGen) implTypes(d *jsDecl, iface *Type, name string, ft *hm.FunctionType, types []string) []string {
	c := g.classOf(d)
	if !c.takesTypes(name) {
		return nil
	}
	fb := funcBase(c.methods[name])
	var view *fnView
	for _, step := range c.od.Inferred.implementedAs(iface, name) {
		view = view.retype(fb.Inferred, step.from, step.to)
	}
	vars := fnTypeVars(fb.Inferred)
	if view == nil {
		args := make([]string, len(vars))
		for i := range args {
			args[i] = "void 0"
		}
		g.loseFn(fb, "a call through "+iface.String())
		return args
	}
	sc := &jsScope{vars: map[string]*jsVar{}, class: c, self: "this"}
	for i, tv := range fnTypeVars(ft) {
		sc.vars[typeKey(tv)] = &jsVar{js: types[i], node: g.anyValue}
	}
	return g.passTypes(sc, vars, view.args, g.fnNodes(fb), "a call through "+iface.String())
}
