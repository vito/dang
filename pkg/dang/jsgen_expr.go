package dang

import (
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/vito/dang/v2/pkg/hm"
	"github.com/vito/dang/v2/pkg/introspection"
)

// jsQuote writes s as a JS string literal. A byte of invalid UTF-8 becomes
// a lone surrogate, U+DC80 plus the byte, as the runtime's $fromBytes keeps
// it, so that the string's bytes round-trip.
func jsQuote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && size == 1:
			fmt.Fprintf(&b, `\u%04x`, 0xdc00+int(s[i]))
		case r == '"':
			b.WriteString(`\"`)
		case r == '\\':
			b.WriteString(`\\`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x20, r == '\u2028', r == '\u2029':
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			b.WriteString(s[i : i+size])
		}
		i += size
	}
	b.WriteByte('"')
	return b.String()
}

var jsSimpleExpr = regexp.MustCompile(`^(?:[A-Za-z_$][\w$]*|-?\d+(?:\.\d+)?(?:e[+-]?\d+)?|"(?:[^"\\]|\\.)*"|true|false|null|void 0)$`)

// pure reports whether a JS expression can be evaluated at any point
// without changing the program: a name or a literal.
func pure(js string) bool {
	return jsSimpleExpr.MatchString(js)
}

var jsLiteral = regexp.MustCompile(`^(?:-?\d+(?:\.\d+)?(?:e[+-]?\d+)?|"(?:[^"\\]|\\.)*"|true|false|null|void 0)$`)

// literal reports whether a JS expression is a literal: its value can't
// change, unlike a name, which a later statement may assign.
func literal(js string) bool {
	return jsLiteral.MatchString(js)
}

var jsTemp = regexp.MustCompile(`^\$t(?:\$\d+)?$`)

// stable reports whether a JS expression reads the same before and after
// any statement the compiler emits: a literal, or a temporary (each is
// assigned only by the construct that returns it).
func stable(js string) bool {
	return literal(js) || jsTemp.MatchString(js)
}

// spill evaluates js into a temporary now, unless it is stable.
func (g *jsGen) spill(fn *jsFn, js string) string {
	if js == "" || stable(js) {
		return js
	}
	t := fn.temp()
	fn.emit(t + " = " + js + ";")
	return t
}

// exprs compiles nodes in order, as Dang evaluates them: when a later one
// emits statements, earlier results that aren't literals are spilled to
// temporaries first, so they keep being evaluated (and read) first — a
// later statement may assign a variable an earlier operand names.
func (g *jsGen) exprs(fn *jsFn, sc *jsScope, nodes []Node) []string {
	out := make([]string, len(nodes))
	for i, n := range nodes {
		var v string
		lines := fn.capture(func() { v = g.expr(fn, sc, n) })
		if len(lines) > 0 {
			for j := 0; j < i; j++ {
				if !stable(out[j]) {
					t := fn.temp()
					fn.emit(t + " = " + out[j] + ";")
					out[j] = t
				}
			}
			fn.emitLines(lines, 0)
		}
		out[i] = v
	}
	return out
}

// stmt compiles a node for its effects.
func (g *jsGen) stmt(fn *jsFn, sc *jsScope, n Node) {
	if f, ok := n.(*FieldDecl); ok && g.viewsLocal(fn, sc, f) {
		return
	}
	v := g.expr(fn, sc, n)
	if !pure(v) {
		fn.emit(v + ";")
	}
}

// blockForms compiles a block's forms in a scope of their own, returning
// the last one's value.
func (g *jsGen) blockForms(fn *jsFn, sc *jsScope, forms []Node) string {
	if len(forms) == 0 {
		return "null"
	}
	inner := newJSScope(sc)
	for _, f := range forms[:len(forms)-1] {
		g.stmt(fn, inner, f)
	}
	return g.expr(fn, inner, forms[len(forms)-1])
}

func (g *jsGen) expr(fn *jsFn, sc *jsScope, n Node) string {
	return g.exprAuto(fn, sc, n, true)
}

// exprAuto compiles an expression; auto says whether a bare reference to a
// zero-arity function calls it (false under `&`).
func (g *jsGen) exprAuto(fn *jsFn, sc *jsScope, n Node, auto bool) string {
	// A GraphQL expression on the web target is the Query it describes.
	if p := implicitPlanOf(n); p != nil {
		return g.queryValue(fn, sc, p)
	}
	switch n := n.(type) {
	case nil:
		return "null"
	case *Grouped:
		v := g.exprAuto(fn, sc, n.Expr, auto)
		if pure(v) {
			return v
		}
		return "(" + v + ")"
	case *Coerce:
		return g.coerce(fn, sc, n, auto)
	case *TypeHint:
		return g.exprAuto(fn, sc, n.Expr, auto)
	case *String:
		return g.stringLit(n.Value)
	case *Int:
		if n.Value > jsMaxInt || n.Value < -jsMaxInt {
			return g.failAt(n, "Int literal %d is outside the JS backend's 53-bit Int range", n.Value)
		}
		return strconv.FormatInt(n.Value, 10)
	case *Float:
		return jsFloat(n.Value)
	case *Boolean:
		return strconv.FormatBool(n.Value)
	case *Null:
		return "null"
	case *SelfKeyword:
		return sc.selfName()
	case *Template:
		return g.template(fn, sc, n)
	case *List:
		vals := g.exprs(fn, sc, n.Elements)
		return g.built(sc, n, "["+strings.Join(vals, ", ")+"]", n.GetInferredType())
	case *MapLiteral:
		var nodes []Node
		for _, e := range n.Entries {
			nodes = append(nodes, e.Key, e.Value)
		}
		vals := g.exprs(fn, sc, nodes)
		var pairs []string
		for i := 0; i < len(vals); i += 2 {
			pairs = append(pairs, "["+vals[i]+", "+vals[i+1]+"]")
		}
		return g.built(sc, n, "new Map(["+strings.Join(pairs, ", ")+"])", n.GetInferredType())
	case *ObjectLiteral:
		return g.record(fn, sc, n)
	case *Block:
		return g.blockForms(fn, sc, n.Forms)
	case *Symbol:
		v := g.symbol(fn, sc, n, auto)
		if auto && n.AutoCall && !n.keepCallable {
			return v
		}
		return g.reference(fn, sc, n, v)
	case *Select:
		if n.CallDirective != nil {
			return g.memoCall(fn, sc, n)
		}
		v := g.selectExpr(fn, sc, n, auto)
		// Only the runtime's app.view constructs the displayed tree. In
		// particular, an embedView inside it belongs to that same frame.
		if g.html.memo && fn.mod == g.stdModule("Web") && n.Field.Name == "view" {
			if app, ok := n.Receiver.(*Select); ok && app.Field.Name == "app" {
				return "$memoView(() => " + v + ")"
			}
		}
		if auto && n.AutoCall && !n.keepCallable {
			return v
		}
		return g.reference(fn, sc, n, v)
	case *FunctionRef:
		return g.exprAuto(fn, sc, n.Expr, false)
	case *FunCall:
		if n.CallDirective != nil {
			return g.memoCall(fn, sc, n)
		}
		return g.call(fn, sc, n)
	case *Index:
		vals := g.exprs(fn, sc, []Node{n.Receiver, n.Index})
		at := fmt.Sprintf("$at(%s, %s)", vals[0], vals[1])
		if isMapType(n.Receiver.GetInferredType()) {
			at = fmt.Sprintf("$mget(%s, %s)", vals[0], vals[1])
		}
		if auto && indexAutoCalls(n) {
			// A zero-arity function read out of a collection (`[&f][i]`)
			// reads as its result, as inference typed it: a missing one is
			// null.
			elem, _ := collectionElem(baseType(n.Receiver.GetInferredType()))
			return "$call0(" + joinArgs(at, g.valueAutoArgs(sc, n, jsFnType(elem), &n.callSite)) + ")"
		}
		return at
	case *BlockArg:
		return g.blockArg(fn, sc, n)
	case *DotApply:
		vals := g.exprs(fn, sc, []Node{n.Receiver})
		blk := g.blockArg(fn, sc, n.Block)
		return "(" + blk + ")(" + vals[0] + ")"
	case *Conditional:
		return g.conditional(fn, sc, n)
	case *Case:
		return g.caseExpr(fn, sc, n)
	case *FieldDecl:
		return g.localDecl(fn, sc, n)
	case *Reassignment:
		return g.assign(fn, sc, n)
	case *Default:
		l := g.expr(fn, sc, n.Left)
		if mayBeDecoded(n.Left.GetInferredType()) {
			// Decoded data holding null is null here.
			l = "$dn(" + l + ")"
		}
		var r string
		lines := fn.capture(func() { r = g.expr(fn, sc, n.Right) })
		if len(lines) == 0 {
			return "(" + l + " ?? " + r + ")"
		}
		t := fn.temp()
		fn.emit(t + " = " + l + ";")
		fn.emit("if (" + t + " == null) {")
		fn.emitLines(lines, 1)
		fn.emit("  " + t + " = " + r + ";")
		fn.emit("}")
		return t
	case *LogicalAnd:
		return g.logical(fn, sc, n.Left, n.Right, "&&")
	case *LogicalOr:
		return g.logical(fn, sc, n.Left, n.Right, "||")
	case *UnaryNegation:
		return "!" + g.paren(g.expr(fn, sc, n.Expr))
	case *UnaryMinus:
		neg := "(-" + g.paren(g.expr(fn, sc, n.Expr)) + ")"
		switch kind := g.arithKind(sc, staticType(n.Expr), staticType(n.Expr)); kind {
		case "false":
			return neg
		case "true":
			// An Int's -0 is 0.
			if lit, ok := unwrapGrouped(n.Expr).(*Int); ok && lit.Value != 0 {
				return neg
			}
			return "$int" + neg
		default:
			return "$nint(" + kind + ", " + neg + ")"
		}
	case *NonNullAssert:
		// `f!(args)` calls the function: f isn't auto-called first.
		return "$nn(" + g.exprAuto(fn, sc, n.Expr, auto) + ")"
	case *Equality:
		return g.equality(fn, sc, n.Left, n.Right, false)
	case *Inequality:
		return g.equality(fn, sc, n.Left, n.Right, true)
	case *Addition:
		return g.arith(fn, sc, &n.BinaryOperator, "+")
	case *Subtraction:
		return g.arith(fn, sc, &n.BinaryOperator, "-")
	case *Multiplication:
		return g.arith(fn, sc, &n.BinaryOperator, "*")
	case *Division:
		return g.arith(fn, sc, &n.BinaryOperator, "/")
	case *Modulo:
		return g.arith(fn, sc, &n.BinaryOperator, "%")
	case *LessThan:
		return g.compare(fn, sc, &n.BinaryOperator, "<")
	case *GreaterThan:
		return g.compare(fn, sc, &n.BinaryOperator, ">")
	case *LessThanEqual:
		return g.compare(fn, sc, &n.BinaryOperator, "<=")
	case *GreaterThanEqual:
		return g.compare(fn, sc, &n.BinaryOperator, ">=")
	case *Raise:
		v := g.expr(fn, sc, n.Value)
		fn.emit("$raise(" + v + ");")
		return "null"
	case *RescueExpr:
		return g.rescue(fn, sc, n)
	case *Emit:
		v := g.expr(fn, sc, n.Value)
		fn.emit("$emit(" + jsQuote(g.emitKey(n.Key)) + ", " + v + ");")
		return "null"
	case *HandleExpr:
		take := g.handlerFn(fn, sc, n)
		return g.withHandler(fn, take, func() string { return g.expr(fn, sc, n.Operand) })
	case *Return:
		return g.returnExpr(fn, sc, n)
	case *Break:
		return g.breakExpr(fn, sc, n.Value, n.HasValue)
	case *Continue:
		return g.continueExpr(fn, sc, n.Value, n.HasValue)
	case *ImportDecl:
		g.blockImport(fn, sc, n)
		return "null"
	case *DirectiveDecl:
		return "null"
	case *FragmentDecl:
		// Expanded where it's spread: its fields' arguments compile there,
		// in this scope as it is here, without the names bound after it.
		snap := *sc
		snap.vars = maps.Clone(sc.vars)
		g.fragScopes[n] = &snap
		return "null"
	case *EnumDecl, *InterfaceDecl, *UnionDecl, *ScalarDecl:
		d := g.innerDecl(fn.file, n)
		key := d.name
		if name := localName(n); name != nil {
			key = name.slot()
		}
		sc.vars[key] = &jsVar{decl: d}
		return "null"
	case *FunDecl:
		return g.closureValue(g.closure(fn, sc, &n.FunctionBase, ""), &n.FunctionBase)
	case *ObjectDecl:
		return g.localClass(fn, sc, n, "", nil)
	case *ObjectSelection:
		if js, ok := g.gqlSelection(fn, sc, n); ok {
			return js
		}
		if ns, _ := g.namespaceOf(fn, sc, n.Receiver); ns != nil {
			return g.namespaceSelection(fn, sc, n)
		}
		recv := g.expr(fn, sc, n.Receiver)
		if len(n.InlineFragments) > 0 {
			return g.fragments(fn, sc, n, recv)
		}
		return g.selection(fn, sc, n, recv, n.Receiver.GetInferredType())
	}
	return g.failAt(n, "unsupported node %T", n)
}

// indexAutoCalls reports whether reading n calls what it reads: a function
// any call of which may pass no arguments, where inference auto-called it.
func indexAutoCalls(n *Index) bool {
	if !n.AutoCall || n.keepCallable {
		return false
	}
	elem, _ := collectionElem(baseType(n.Receiver.GetInferredType()))
	ft := jsFnType(elem)
	return ft != nil && canAutoCallFunctionType(ft)
}

func (g *jsGen) paren(js string) string {
	if pure(js) || isPostfixChain(js) || strings.HasPrefix(js, "(") && strings.HasSuffix(js, ")") && balanced(js[1:len(js)-1]) {
		return js
	}
	return "(" + js + ")"
}

// isPostfixChain reports whether js is a name followed only by member
// accesses, calls and indexes (`a.b(c)[d].e`): an operand that binds
// tighter than any operator.
func isPostfixChain(js string) bool {
	if js == "" || !(js[0] == '$' || js[0] == '_' || js[0] >= 'a' && js[0] <= 'z' || js[0] >= 'A' && js[0] <= 'Z') {
		return false
	}
	depth := 0
	inStr := byte(0)
	for i := 0; i < len(js); i++ {
		c := js[i]
		if inStr != 0 {
			if c == '\\' {
				i++
			} else if c == inStr {
				inStr = 0
			}
			continue
		}
		switch {
		case c == '"' || c == '\'' || c == '`':
			if depth == 0 {
				return false
			}
			inStr = c
		case c == '(' || c == '[' || c == '{':
			depth++
		case c == ')' || c == ']' || c == '}':
			depth--
			if depth < 0 {
				return false
			}
		case depth == 0 && !(c == '.' || c == '$' || c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'):
			return false
		}
	}
	return depth == 0
}

// balanced reports whether parentheses in s balance (so wrapping s in one
// pair is the same as the pair it already has).
func balanced(s string) bool {
	depth := 0
	inStr := byte(0)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inStr != 0 {
			if c == '\\' {
				i++
			} else if c == inStr {
				inStr = 0
			}
			continue
		}
		switch c {
		case '"', '\'', '`':
			inStr = c
		case '(':
			depth++
		case ')':
			depth--
			if depth < 0 {
				return false
			}
		}
	}
	return depth == 0
}

func jsFloat(f float64) string {
	if math.IsInf(f, 1) {
		return "Infinity"
	}
	if math.IsInf(f, -1) {
		return "-Infinity"
	}
	if math.IsNaN(f) {
		return "NaN"
	}
	return strconv.FormatFloat(f, 'g', -1, 64)
}

// --- types ---

func isNonNull(t hm.Type) bool {
	_, ok := t.(hm.NonNullType)
	return ok
}

func namedType(t hm.Type) *Type {
	tt, _ := baseType(t).(*Type)
	return tt
}

func isMapType(t hm.Type) bool {
	_, ok := MapElem(baseType(t))
	return ok
}

func isType(t hm.Type, want *Type) bool {
	return namedType(t) == want
}

// isPrimitive reports whether values of t compare with ===: strings, scalars,
// numbers, booleans and enum values.
func isPrimitive(t hm.Type) bool {
	tt := namedType(t)
	if tt == nil {
		return false
	}
	return tt.Kind == ScalarKind || tt.Kind == EnumKind
}

func jsFnType(t hm.Type) *hm.FunctionType {
	switch tt := t.(type) {
	case hm.NonNullType:
		return jsFnType(tt.Type)
	case hm.NullableFunctionType:
		return tt.Fn
	case *hm.FunctionType:
		return tt
	}
	return nil
}

// holdsScalarData reports whether t is a scalar whose values may be other than
// strings ($ScalarData in js/runtime.js).
func holdsScalarData(t hm.Type) bool {
	tt := namedType(t)
	return tt != nil && tt.Kind == ScalarKind && holdsAnyData(tt) && !isPrimitiveScalar(tt)
}

// paramNames are the parameter names of a function type, in order.
func paramNames(ft *hm.FunctionType) []string {
	if ft == nil {
		return nil
	}
	rec, ok := ft.Arg().(*RecordType)
	if !ok {
		return nil
	}
	names := make([]string, len(rec.Fields))
	for i, f := range rec.Fields {
		names[i] = f.Key
	}
	return names
}

// staticType is the type n was inferred to have, looking through the Coerce
// an argument is wrapped in (whose type is the parameter's, maybe a type
// variable).
func staticType(n Node) hm.Type {
	for {
		switch v := n.(type) {
		case *Coerce:
			n = v.Expr
			continue
		case *Grouped:
			n = v.Expr
			continue
		}
		break
	}
	if n == nil {
		return nil
	}
	if t := n.GetInferredType(); t != nil {
		return t
	}
	switch v := n.(type) {
	case *Float:
		return hm.NonNullType{Type: FloatType}
	case *UnaryMinus:
		return staticType(v.Expr)
	}
	return nil
}

func (g *jsGen) template(fn *jsFn, sc *jsScope, t *Template) string {
	var nodes []Node
	for _, p := range t.Parts {
		if p.Expr != nil {
			nodes = append(nodes, p.Expr)
		}
	}
	vals := g.exprs(fn, sc, nodes)
	var parts []string
	i := 0
	for _, p := range t.Parts {
		if p.Expr == nil {
			if p.Lit != "" {
				parts = append(parts, g.stringLit(p.Lit))
			}
			continue
		}
		parts = append(parts, g.display(sc, vals[i], staticType(p.Expr)))
		i++
	}
	if len(parts) == 0 {
		return `""`
	}
	if len(parts) == 1 && !strings.HasPrefix(parts[0], `"`) {
		parts = append([]string{`""`}, parts...)
	}
	return g.fused("(" + strings.Join(parts, " + ") + ")")
}

// splitsBytes notes that the program calls def, where that may make a string
// holding part of a character's bytes.
func (g *jsGen) splitsBytes(def *BuiltinDef) {
	if def.Name == "fromBytes" || def.Name == "fromBase64" {
		g.needsFuse = true
	}
}

// stringLit is the literal s, whose escapes may write part of a character too.
func (g *jsGen) stringLit(s string) string {
	if !utf8.ValidString(s) {
		g.needsFuse = true
	}
	return jsQuote(s)
}

// fused is js, strings put together.
func (g *jsGen) fused(js string) string {
	if !g.fuseBytes {
		return js
	}
	return "$fuse" + js
}

// --- names ---

type jsRefKind int

const (
	refNone jsRefKind = iota
	refLocal
	refMember
	refTop
	refNamespace
	refBuiltin
	// A GraphQL import's namespace, a root Query field of one (gqlField),
	// and an unqualified Mutation (see jsgen_graphql.go).
	refGQLNamespace
	refGQLRoot
	refGQLMutation
)

type jsRef struct {
	kind     jsRefKind
	v        *jsVar
	class    *jsClass
	member   string
	decl     *jsDecl
	ns       *jsModule
	def      *BuiltinDef
	self     string
	gql      *jsGQL
	gqlField *introspection.Field
}

// resolveSymbol follows inference's local slot. Never substitute a member,
// import or builtin with the source name for a missing lexical binding.
func (g *jsGen) resolveSymbol(fn *jsFn, sc *jsScope, sym *Symbol) jsRef {
	if imp, ok := sym.local.(*ImportDecl); ok && imp.dangMod != nil {
		for s := sc; s != nil; s = s.parent {
			if v := s.importVars[imp][sym.Name]; v != nil {
				return v.target()
			}
		}
		if sym.importedEnum != nil || fn.mod.importCopies[imp][sym.Name] != nil {
			g.failAt(sym, "unresolved block import %q", sym.Name)
			return jsRef{}
		}
	}
	if sym.localSlot == "" {
		return g.resolve(fn, sc, sym.Name)
	}
	for s := sc; s != nil; s = s.parent {
		if v := s.vars[sym.localSlot]; v != nil {
			return v.target()
		}
	}
	g.failAt(sym, "unresolved local %q", sym.Name)
	return jsRef{}
}

func (g *jsGen) resolve(fn *jsFn, sc *jsScope, name string) jsRef {
	for s := sc; s != nil; s = s.parent {
		if v, ok := s.vars[name]; ok {
			return v.target()
		}
		if s.class != nil {
			_, isMethod := s.class.methods[name]
			if s.class.isStored(name) || isMethod {
				self := s.self
				if self == "" {
					self = "self"
				}
				return jsRef{kind: refMember, class: s.class, member: name, self: self}
			}
			if v, ok := s.class.inner[name]; ok {
				return v.target()
			}
			if ref, ok := importedName(s.class.imports, name); ok {
				return g.unlessNamespace(fn, s.parent, name, ref)
			}
		}
		if ref, ok := importedName(s.imports, name); ok {
			return g.unlessNamespace(fn, s.parent, name, ref)
		}
	}
	if _, ok := fn.mod.decls[name]; !ok {
		if q := fn.file.gql[name]; q != nil {
			return jsRef{kind: refGQLNamespace, gql: q}
		}
	}
	if d, ns, ok := g.lookupTop(fn.file, name); ok && (d != nil || ns != nil) {
		if ns != nil {
			return jsRef{kind: refNamespace, ns: ns}
		}
		return jsRef{kind: refTop, decl: d}
	}
	if def, ok := lookupBuiltinFunc(name); ok {
		return jsRef{kind: refBuiltin, def: &def}
	}
	// Unqualified imports never shadow builtins.
	if q, f := gqlRoot(fn.file, name); f != nil {
		return jsRef{kind: refGQLRoot, gql: q, gqlField: f}
	}
	if d := g.gqlEnum(fn.file, name); d != nil {
		return jsRef{kind: refTop, decl: d}
	}
	if name == "Mutation" {
		if q := gqlMutationRoot(fn.file); q != nil {
			return jsRef{kind: refGQLMutation, gql: q}
		}
	}
	return jsRef{kind: refNone}
}

// target is what a name bound to v refers to.
func (v *jsVar) target() jsRef {
	switch {
	case v.ns != nil:
		return jsRef{kind: refNamespace, ns: v.ns}
	case v.decl != nil:
		return jsRef{kind: refTop, decl: v.decl}
	}
	return jsRef{kind: refLocal, v: v}
}

// unlessNamespace is ref, what an unqualified import gives name, unless name
// is an import's namespace outside it, which it never shadows (see
// installUnqualifiedImportValues).
func (g *jsGen) unlessNamespace(fn *jsFn, outer *jsScope, name string, ref jsRef) jsRef {
	if out := g.resolve(fn, outer, name); out.kind == refNamespace || out.kind == refGQLNamespace {
		return out
	}
	return ref
}

// importedName finds name among the public members of modules imported in a
// block or a type's body, which are visible unqualified there. They never
// shadow a builtin.
func importedName(imports []*jsModule, name string) (jsRef, bool) {
	if isBuiltinValueName(name) {
		return jsRef{}, false
	}
	for _, m := range imports {
		if d, ok := m.decls[name]; ok && isPublicDecl(d) {
			return jsRef{kind: refTop, decl: d}, true
		}
	}
	return jsRef{}, false
}

func lookupBuiltinFunc(name string) (BuiltinDef, bool) {
	for _, def := range builtins.functions {
		if def.Name == name {
			return def, true
		}
	}
	return BuiltinDef{}, false
}

func (g *jsGen) symbol(fn *jsFn, sc *jsScope, s *Symbol, auto bool) string {
	if s.enumValue != nil {
		ref, ok := g.typeRef(s.enumValue)
		if !ok {
			return g.failAt(s, "enum %s not found", s.enumValue.Named)
		}
		return ref + jsMember(s.Name)
	}
	called := auto && s.AutoCall && !s.keepCallable
	ref := g.resolveSymbol(fn, sc, s)
	switch ref.kind {
	case refLocal:
		if called {
			args := g.autoArgs(sc, s, s.checked, &s.callSite, ref.v.fn)
			if ref.v.fn == nil && !isNonNull(s.GetInferredType()) {
				// A possibly-null function reads as its possibly-null
				// result.
				return "$call0(" + joinArgs(ref.v.js, args) + ")"
			}
			return ref.v.js + "(" + args + ")"
		}
		if ref.v.views != nil {
			return g.readViews(ref.v)
		}
		return ref.v.js
	case refMember:
		return g.member(sc, s, ref.self, ref.class, ref.member, called, &s.callSite)
	case refTop:
		if called {
			if js, ok := g.planBareCall(fn, sc, s, s.callSite, s.Loc, ref.decl); ok {
				return js
			}
		}
		return g.topRef(sc, s, ref.decl, called, &s.callSite)
	case refBuiltin:
		if called {
			return g.builtinCall(fn, sc, s, ref.def, "$fn."+ref.def.Name, "", nil, &s.callSite, nil)
		}
		return g.builtinValue(ref.def, "$fn."+ref.def.Name)
	case refNamespace, refGQLNamespace:
		// An import used as a value, rather than to reach its members, is
		// one shown: a namespace, `module Lib`, as the interpreter shows it.
		return "new $NS(" + jsQuote(s.Name) + ")"
	case refGQLRoot, refGQLMutation:
		return g.gqlOutsideQueryBlock(s)
	case refNone:
		if in := g.gqlInputRef(s.GetInferredType(), s.Name, called); in != "" {
			return in
		}
		if enum := namedType(s.GetInferredType()); enum != nil && enum.Kind == EnumKind && enum.SourceSchema != nil && enumHasValue(enum, s.Name) {
			// An import's enum value, bound unqualified where no enum
			// was expected (`let f = NAME`).
			if ref, ok := g.typeRef(enum); ok {
				return ref + jsMember(s.Name)
			}
		}
	}
	if mod, ok := builtinImport(s.Name); ok {
		if msg := jsUnsupportedStatic(mod); msg != "" {
			return g.failAt(s, "%s", msg)
		}
		return "$B[" + jsQuote(mod.Named) + "]"
	}
	return g.failAt(s, "unresolved name %q", s.Name)
}

// member reads a member of an object of a known class, called as site has it,
// if it is.
func (g *jsGen) member(sc *jsScope, n SourceLocatable, recv string, c *jsClass, name string, called bool, site *callSite) string {
	if c.scalar {
		return g.scalarMember(c.methodDecls[name], recv, called)
	}
	if c.isStored(name) {
		read := recv + jsMember(name)
		if f := c.blockField(name); f != nil && called {
			// The function it holds, called; or null, where it may be.
			args := g.valueAutoArgs(sc, n, fnTypeOf(memberType(c.od.Inferred, name)), site)
			if isNullLiteral(uncoerced(f.Value)) {
				return "$call0(" + joinArgs(read, args) + ")"
			}
			return read + "(" + args + ")"
		} else if called && site.checked != nil {
			// A function that a type parameter stands for here.
			return "$call0(" + joinArgs(read, g.valueAutoArgs(sc, n, site.checked, site)) + ")"
		}
		return read
	}
	if !c.isMethod(name) {
		return g.bodyName(sc, n, recv, c, name)
	}
	if c.getter(name) {
		if called {
			return recv + jsMember(name)
		}
		return "(() => " + recv + jsMember(name) + ")"
	}
	if called {
		return recv + jsMember(name) + "(" + g.autoArgs(sc, n, nil, site, funcBase(c.methods[name])) + ")"
	}
	if recv == "self" {
		// A method referenced through self runs against self as it is
		// when called.
		return "((...a) => self" + jsMember(name) + "(...a))"
	}
	return "$bind(" + recv + ", " + jsQuote(name) + ")"
}

// bodyName reads name off recv, a value of c's type, where it is no field or
// method of it but a name that the type's body declares or imports: an enum,
// interface or union is its namespace, the one the body's code sees. recv runs
// all the same, for what it does. Anything else is refused: JS's object has no
// such member, and reading it would give undefined.
func (g *jsGen) bodyName(sc *jsScope, n SourceLocatable, recv string, c *jsClass, name string) string {
	var ref jsRef
	if v, ok := c.inner[name]; ok {
		ref = v.target()
	} else {
		ref, _ = importedName(c.imports, name)
	}
	if ref.kind == refTop {
		switch ref.decl.kind {
		case jsDeclEnum, jsDeclNS:
			ns := g.topRef(sc, n, ref.decl, false, nil)
			if pure(recv) {
				return ns
			}
			return "(" + recv + ", " + ns + ")"
		}
	}
	return g.failAt(n, "%s.%s is not supported by the JS backend: it is no field or method, but a scalar or an import's name in the type's body", c.decl.name, name)
}

func (g *jsGen) topRef(sc *jsScope, n SourceLocatable, d *jsDecl, called bool, site *callSite) string {
	g.use(d)
	switch d.kind {
	case jsDeclFunc:
		if called {
			return d.js + "(" + g.autoArgs(sc, n, site.checked, site, declFunc(d)) + ")"
		}
		return d.js
	case jsDeclConst:
		return d.js
	case jsDeclLazy:
		if called {
			args := g.autoArgs(sc, n, site.checked, site, nil)
			if t, ok := n.(interface{ GetInferredType() hm.Type }); ok && !isNonNull(t.GetInferredType()) {
				// One that may be null reads as its result, or null.
				return "$call0(" + joinArgs(d.js+"()", args) + ")"
			}
			return d.js + "()(" + args + ")"
		}
		return d.js + "()"
	case jsDeclClass:
		if called {
			c := g.classOf(d)
			var made hm.Type
			if site.checked != nil {
				made = site.checked.ReturnType()
			}
			return d.js + "$new(" + padArgs(factoryWidth(c), g.ctorTypeArgs(sc, n, c, made)) + ")"
		}
		return d.js + "$new"
	case jsDeclEnum, jsDeclSchemaEnum, jsDeclNS:
		return d.js
	case jsDeclScalar:
		// The constructor, or else the namespace of its statics.
		if d.class.ctor != nil {
			return d.js
		}
		if d.statics != nil {
			g.use(d.statics)
			return d.statics.js + "()"
		}
	}
	return g.failAt(n, "%s has no runtime value", d.name)
}

// --- selection ---

// namespaceRef is what recv, a selection's receiver, refers to by name.
func (g *jsGen) namespaceRef(fn *jsFn, sc *jsScope, recv Node) jsRef {
	if sym, ok := unwrapGrouped(recv).(*Symbol); ok && sym.enumValue == nil {
		return g.resolveSymbol(fn, sc, sym)
	}
	return jsRef{}
}

// receiverKind classifies what a selection's receiver is.
func (g *jsGen) namespaceOf(fn *jsFn, sc *jsScope, recv Node) (*jsModule, *jsDecl) {
	sym, ok := unwrapGrouped(recv).(*Symbol)
	if !ok || sym.enumValue != nil {
		return nil, nil
	}
	ref := g.resolveSymbol(fn, sc, sym)
	switch ref.kind {
	case refNamespace:
		return ref.ns, nil
	case refTop:
		if ref.decl.kind == jsDeclEnum || ref.decl.kind == jsDeclSchemaEnum {
			return nil, ref.decl
		}
	}
	return nil, nil
}

func (g *jsGen) selectExpr(fn *jsFn, sc *jsScope, s *Select, auto bool) string {
	called := auto && s.AutoCall && !s.keepCallable
	if s.staticOwner != nil {
		if st := g.staticsOf(s.staticOwner); st != nil {
			recv, guarded := g.staticsRef(fn, sc, s, st)
			if guarded && !called && st.class.getter(s.Field.Name) {
				// `&Report.LibPoint.origin` fails here, not where it's called.
				recv = g.spill(fn, recv)
			}
			return g.member(sc, s, recv, st.class, s.Field.Name, called, &s.callSite)
		}
		if called {
			return g.staticCall(fn, sc, s, nil)
		}
		if def, ok := builtinStatic(s.staticOwner, s.Field.Name); ok {
			if msg := jsUnsupportedStatic(s.staticOwner); msg != "" {
				return g.failAt(s, "%s", msg)
			}
			return staticHelper(def)
		}
		return g.failAt(s, "static member %s.%s as a value", s.staticOwner.Named, s.Field.Name)
	}
	if js, ok := g.builtinStatic(fn, sc, s, nil, called); ok {
		return js
	}
	if g.gqlInputNamespace(fn, sc, s.Receiver) {
		if in := g.gqlInputRef(s.GetInferredType(), s.Field.Name, called); in != "" {
			return in
		}
	}
	if g.selectsGraphQLJS(fn, sc, s) {
		return g.gqlOutsideQueryBlock(s)
	}
	if ref := g.namespaceRef(fn, sc, s.Receiver); ref.kind == refGQLNamespace {
		if d := g.schemaEnum(ref.gql.schema, s.Field.Name); d != nil {
			return g.topRef(sc, s, d, false, &s.callSite)
		}
		return g.failAt(s, "%s.%s is not supported as a value", ref.gql.name, s.Field.Name)
	}
	if ns, enum := g.namespaceOf(fn, sc, s.Receiver); ns != nil || enum != nil {
		if enum != nil {
			g.use(enum)
			return enum.js + jsMember(s.Field.Name)
		}
		d, ok := ns.decls[s.Field.Name]
		if !ok {
			return g.failAt(s, "%s.%s not found", ns.name, s.Field.Name)
		}
		if called {
			if js, ok := g.planBareCall(fn, sc, s, s.callSite, s.Loc, d); ok {
				return js
			}
		}
		return g.topRef(sc, s, d, called, &s.callSite)
	}
	recvType := s.Receiver.GetInferredType()
	recv := g.expr(fn, sc, s.Receiver)
	if md := g.scalarMethod(recvType, s.Field.Name); md != nil {
		return g.nullSafe(fn, recv, s.NullableReceiver, func(r string) string {
			return g.scalarMember(md, r, called)
		})
	}
	if def, ok := g.builtinMethod(recvType, s.Field.Name); ok {
		if called {
			return g.nullSafe(fn, recv, s.NullableReceiver, func(r string) string {
				return g.builtinCall(fn, sc, s, def, builtinHelper(def), r, nil, &s.callSite, nil)
			})
		}
		return g.nullSafe(fn, recv, s.NullableReceiver, func(r string) string {
			return g.builtinRef(sc, s, def, r, recvType, jsFnType(s.GetInferredType()))
		})
	}
	return g.nullSafe(fn, recv, s.NullableReceiver, func(r string) string {
		return g.objectMember(sc, s, r, recvType, s.Field.Name, called, &s.callSite)
	})
}

// nullSafe applies f to a receiver, propagating null when it may be null.
func (g *jsGen) nullSafe(fn *jsFn, recv string, nullable bool, f func(string) string) string {
	if !nullable {
		return f(g.paren(recv))
	}
	r := recv
	if !pure(recv) {
		r = fn.temp()
		return "((" + r + " = " + recv + ") == null ? null : " + f(r) + ")"
	}
	return "(" + r + " == null ? null : " + f(r) + ")"
}

// objectMember reads a member of an object, by its receiver's static type.
func (g *jsGen) objectMember(sc *jsScope, n SourceLocatable, recv string, recvType hm.Type, name string, called bool, site *callSite) string {
	tt := namedType(recvType)
	if tt != nil && tt.Canonical == nil {
		// Not for a narrowed view of a type (an inline fragment's result):
		// it holds its selected fields as data, read below.
		if c := g.classOfType(tt); c != nil {
			if !c.isStored(name) {
				recv = g.viewed(sc, recv, recvType, c)
			}
			return g.member(sc, n, recv, c, name, called, site)
		}
	}
	// An interface, a record, or a type we don't know: decide by the
	// member's declared type.
	var memberType hm.Type
	if ts, ok := baseType(recvType).(TypeScope); ok {
		if scheme, found := ts.SchemeOf(name); found {
			memberType, _ = scheme.Type()
		}
	}
	ft := jsFnType(memberType)
	switch {
	case ft == nil && tt != nil && tt.Kind == InputKind:
		// An input object's field left out is absent, and reads as null.
		return "$field(" + recv + ", " + jsQuote(name) + ")"
	case ft == nil:
		return recv + jsMember(name)
	case len(paramNames(ft)) == 0 && ft.Block() == nil:
		// A zero-parameter member: a getter on every class, unless an
		// implementation provides it as a method whose parameters all have
		// defaults, which $prop calls.
		if tt != nil && tt.Kind == InterfaceKind {
			if called {
				return g.through(sc, n, recv, tt, name, func(o string) string {
					return g.ifaceProp(sc, n, o, tt, name, ft, site)
				})
			}
			v := g.through(sc, n, recv, tt, name, func(o string) string {
				if alias := g.ifaceMethod(tt, name); alias != name {
					return "$bind(" + o + ", " + jsQuote(alias) + ")"
				}
				return "(() => $prop(" + o + ", " + jsQuote(name) + "))"
			})
			if g.nameFns {
				v = "$ifaceFn(" + v + ", " + recv + ", " + jsQuote(name) + ")"
			}
			return g.ifaceValue(v, ft)
		}
		if called && tt == nil {
			return "$prop(" + recv + ", " + jsQuote(name) + ")"
		}
		if tt != nil && isRecordModule(tt) {
			// The function a record's field holds.
			if called {
				return "$call0(" + joinArgs(recv+jsMember(name), g.valueAutoArgs(sc, n, ft, site)) + ")"
			}
			return recv + jsMember(name)
		}
		if called {
			return recv + jsMember(name)
		}
		return "(() => " + recv + jsMember(name) + ")"
	case called:
		if tt == nil || tt.Kind != InterfaceKind {
			return recv + jsMember(name) + "(" + g.valueAutoArgs(sc, n, ft, site) + ")"
		}
		return g.through(sc, n, recv, tt, name, func(o string) string {
			return o + jsMember(g.ifaceMethod(tt, name)) + "(" + padArgs(fnWidth(ft), g.callTypeArgs(sc, n, ft, site, nil)) + ")"
		})
	case tt != nil && tt.Kind == InterfaceKind:
		// Called later in the interface's parameter order.
		v := g.through(sc, n, recv, tt, name, func(o string) string {
			return "$bind(" + o + ", " + jsQuote(g.ifaceMethod(tt, name)) + ")"
		})
		if g.nameFns {
			v = "$ifaceFn(" + v + ", " + recv + ", " + jsQuote(name) + ")"
		}
		return g.ifaceValue(v, ft)
	default:
		// The function a record's field holds.
		return recv + jsMember(name)
	}
}

// ifaceProp reads the member name of recv, a value of type iface, which declares
// it as ft, taking nothing.
func (g *jsGen) ifaceProp(sc *jsScope, n SourceLocatable, recv string, iface *Type, name string, ft *hm.FunctionType, site *callSite) string {
	if alias := g.ifaceMethod(iface, name); alias != name {
		return recv + jsMember(alias) + "(" + padArgs(fnWidth(ft), g.callTypeArgs(sc, n, ft, site, nil)) + ")"
	}
	return "$prop(" + recv + ", " + jsQuote(name) + ")"
}

// builtinMethod finds the builtin method a selection on a value of type t
// calls, if any.
func (g *jsGen) builtinMethod(t hm.Type, name string) (*BuiltinDef, bool) {
	switch bt := baseType(t).(type) {
	case *Type:
		if bt.Kind != ScalarKind && bt.Kind != EnumKind {
			if def, ok := LookupMethod(bt, name); ok {
				return &def, true
			}
			return nil, false
		}
		if def, ok := LookupMethod(bt, name); ok {
			return &def, true
		}
		if bt.Kind == ScalarKind && bt != IntType && bt != FloatType && bt != BooleanType {
			// Custom scalars are strings.
			if def, ok := LookupMethod(StringType, name); ok {
				return &def, true
			}
		}
	}
	return nil, false
}

// builtinHelper is the runtime function implementing a builtin method.
func builtinHelper(def *BuiltinDef) string {
	switch def.ReceiverType {
	case StringType:
		return "$S." + def.Name
	case ListTypeModule:
		return "$L." + def.Name
	case MapTypeModule:
		return "$M." + def.Name
	}
	recv := "?"
	if def.ReceiverType != nil {
		recv = def.ReceiverType.Named
	}
	return "$B[" + jsQuote(recv) + "]." + def.Name
}

// --- calls ---

func (g *jsGen) call(fn *jsFn, sc *jsScope, c *FunCall) string {
	callee := unwrapGrouped(c.Fun)
	ft := jsFnType(c.Fun.GetInferredType())
	if js, ok := g.planCall(fn, sc, c, g.calledDecl(fn, sc, c)); ok {
		return js
	}

	switch f := callee.(type) {
	case *Symbol:
		if f.enumValue != nil {
			break
		}
		ref := g.resolveSymbol(fn, sc, f)
		if ref.kind == refNone {
			if in := gqlInputType(c.Fun.GetInferredType(), f.Name); in != nil {
				return g.gqlInput(fn, sc, c, in)
			}
		}
		if ref.kind != refLocal && ref.kind != refMember && ref.kind != refTop {
			if hook := builtinScalarCtor(f.Name, ft); hook != "" {
				return hook + "(" + g.callArgs(fn, sc, c, paramNames(ft)) + ")"
			}
		}
		switch ref.kind {
		case refBuiltin:
			if f.Name == "fromYAML" {
				return g.failAt(f, "%s", jsUnsupportedStatic(YAMLModule))
			}
			if f.Name == "toString" && len(c.Args) == 1 && c.BlockArg == nil {
				v := g.expr(fn, sc, c.Args[0].Value)
				return g.display(sc, v, staticType(c.Args[0].Value))
			}
			if f.Name == "assert" {
				return g.assertCall(fn, sc, c)
			}
			if f.Name == "print" && len(c.Args) == 1 && c.BlockArg == nil {
				v := g.expr(fn, sc, c.Args[0].Value)
				return "$print(" + g.display(sc, v, staticType(c.Args[0].Value)) + ")"
			}
			return g.builtinCall(fn, sc, c, ref.def, "$fn."+ref.def.Name, "", c, &c.callSite, nil)
		case refMember:
			if ref.class.scalar {
				md := ref.class.methodDecls[ref.member]
				g.use(md)
				args := g.calleeArgs(fn, sc, c, paramNames(ft), g.typesFor(sc, c, funcBase(ref.class.methods[ref.member]), nil))
				return g.wrapBreak(fn, md.js+"("+joinArgs(ref.self, args)+")")
			}
			if ref.class.getter(ref.member) {
				return ref.self + jsMember(ref.member)
			}
			args := g.calleeArgs(fn, sc, c, paramNames(ft), g.typesFor(sc, c, funcBase(ref.class.methods[ref.member]), nil))
			return g.wrapBreak(fn, ref.self+jsMember(ref.member)+"("+args+")")
		case refTop:
			d := ref.decl
			g.use(d)
			switch d.kind {
			case jsDeclFunc:
				return g.wrapBreak(fn, d.js+"("+g.calleeArgs(fn, sc, c, paramNames(ft), g.typesFor(sc, c, declFunc(d), ft))+")")
			case jsDeclClass:
				return g.wrapBreak(fn, d.js+"$new("+g.ctorArgs(fn, sc, c, paramNames(ft), g.classOf(d))+")")
			}
		case refLocal:
			return g.wrapBreak(fn, ref.v.js+"("+g.calleeArgs(fn, sc, c, paramNames(ft), g.typesFor(sc, c, ref.v.fn, ft))+")")
		case refGQLRoot:
			return g.gqlOutsideQueryBlock(c)
		}
	case *Select:
		if f.staticOwner != nil {
			return g.staticCall(fn, sc, f, c)
		}
		if in := gqlInputType(c.Fun.GetInferredType(), f.Field.Name); in != nil && g.gqlInputNamespace(fn, sc, f.Receiver) {
			return g.gqlInput(fn, sc, c, in)
		}
		if g.selectsGraphQLJS(fn, sc, f) {
			return g.gqlOutsideQueryBlock(c)
		}
		if js, ok := g.builtinStatic(fn, sc, f, c, true); ok {
			return js
		}
		if ns, enum := g.namespaceOf(fn, sc, f.Receiver); ns != nil && enum == nil {
			d, ok := ns.decls[f.Field.Name]
			if !ok {
				return g.failAt(f, "%s.%s not found", ns.name, f.Field.Name)
			}
			g.use(d)
			switch d.kind {
			case jsDeclFunc:
				return g.wrapBreak(fn, d.js+"("+g.calleeArgs(fn, sc, c, paramNames(ft), g.typesFor(sc, c, declFunc(d), ft))+")")
			case jsDeclClass:
				return g.wrapBreak(fn, d.js+"$new("+g.ctorArgs(fn, sc, c, paramNames(ft), g.classOf(d))+")")
			}
			v := g.topRef(sc, f, d, false, nil)
			return g.wrapBreak(fn, v+"("+g.calleeArgs(fn, sc, c, paramNames(ft), g.typesFor(sc, c, nil, ft))+")")
		}
		return g.methodCall(fn, sc, c, f, g.expr(fn, sc, f.Receiver))
	}
	callee2 := g.exprAuto(fn, sc, c.Fun, false)
	args := g.calleeArgsAfter(fn, sc, c, paramNames(ft), g.typesFor(sc, c, nil, ft), &callee2)
	return g.wrapBreak(fn, g.paren(callee2)+"("+args+")")
}

// methodCall lowers an inferred call on an instance. A selection supplies
// its current element as recv, but uses the very same call as direct syntax.
func (g *jsGen) methodCall(fn *jsFn, sc *jsScope, c *FunCall, f *Select, recv string) string {
	recvType := f.Receiver.GetInferredType()
	ft := jsFnType(c.Fun.GetInferredType())
	if md := g.scalarMethod(recvType, f.Field.Name); md != nil {
		args := g.calleeArgsAfter(fn, sc, c, paramNames(ft), g.typesFor(sc, c, funcBase(md.class.methods[f.Field.Name]), nil), &recv)
		return g.wrapBreak(fn, g.nullSafe(fn, recv, f.NullableReceiver, func(r string) string {
			return md.js + "(" + joinArgs(r, args) + ")"
		}))
	}
	if def, ok := g.builtinMethod(recvType, f.Field.Name); ok {
		helper := builtinHelper(def)
		var extra []string
		if elem, ok := ListElem(baseType(recvType)); ok && def.Name == "join" {
			// Elements join as they display: by their type's shape
			// where it has Floats (2.0, not 2), which the runtime
			// can't tell.
			g.showsFns(elem)
			if s := g.dispShape(sc, elem); s != "0" {
				helper, extra = "$L.joinAs", []string{s}
			}
		}
		return g.nullSafe(fn, recv, f.NullableReceiver, func(r string) string {
			return g.builtinCall(fn, sc, c, def, helper, r, c, &c.callSite, extra)
		})
	}
	if cls, _ := g.classForType(recvType); cls != nil && namedType(recvType).Canonical == nil {
		if inner := g.nestedClass(cls, f.Field.Name); inner != nil {
			// The constructor of a type declared in the receiver's.
			var args string
			lines := fn.capture(func() { args = g.ctorArgs(fn, sc, c, paramNames(ft), inner) })
			if len(lines) > 0 {
				recv = g.spill(fn, recv)
				fn.emitLines(lines, 0)
			}
			return g.wrapBreak(fn, g.nullSafe(fn, recv, f.NullableReceiver, func(r string) string {
				return r + jsMember(f.Field.Name) + "(" + args + ")"
			}))
		}
	}
	cls, _ := g.classForType(recvType)
	var callee *FunctionBase
	if cls != nil {
		callee = funcBase(cls.methods[f.Field.Name])
		if namedType(recvType).Canonical == nil && !cls.isStored(f.Field.Name) && !cls.isMethod(f.Field.Name) {
			// The constructor of a type the body imports.
			return g.bodyName(sc, f, recv, cls, f.Field.Name)
		}
	}
	types := g.typesFor(sc, c, callee, ft)
	if tt := namedType(recvType); cls == nil && tt != nil && tt.Kind == InterfaceKind {
		types.args = g.callTypeArgs(sc, c, ft, &c.callSite, nil)
	}
	args := g.calleeArgsAfter(fn, sc, c, paramNames(ft), types, &recv)
	out := g.nullSafe(fn, recv, f.NullableReceiver, func(r string) string {
		if cls != nil {
			if callee != nil {
				r = g.viewed(sc, r, recvType, cls)
				if cls.getter(f.Field.Name) {
					return r + jsMember(f.Field.Name)
				}
			}
		}
		if ft != nil && len(paramNames(ft)) == 0 && ft.Block() == nil && c.BlockArg == nil {
			if tt := namedType(recvType); cls == nil && (tt == nil || !isRecordModule(tt)) {
				if tt != nil && tt.Kind == InterfaceKind {
					return g.through(sc, c, r, tt, f.Field.Name, func(o string) string {
						return g.ifaceProp(sc, c, o, tt, f.Field.Name, ft, &c.callSite)
					})
				}
				// A zero-parameter interface member is a getter, or a
				// method whose parameters all have defaults.
				return "$prop(" + r + ", " + jsQuote(f.Field.Name) + ")"
			}
		}
		member := f.Field.Name
		if tt := namedType(recvType); tt != nil && tt.Kind == InterfaceKind {
			// The arguments are in the interface's order.
			return g.through(sc, c, r, tt, member, func(o string) string {
				return o + jsMember(g.ifaceMethod(tt, member)) + "(" + args + ")"
			})
		}
		return r + jsMember(member) + "(" + args + ")"
	})
	return g.wrapBreak(fn, out)
}

// nestedClass is the class of the type declared under name in the body of c's
// type, or nil.
func (g *jsGen) nestedClass(c *jsClass, name string) *jsClass {
	for _, od := range c.nested {
		if od.Name.Name == name {
			if d := g.declOfType(od.Inferred); d != nil {
				return g.classOf(d)
			}
		}
	}
	return nil
}

func (g *jsGen) classForType(t hm.Type) (*jsClass, bool) {
	tt := namedType(t)
	if tt == nil {
		return nil, false
	}
	c := g.classOfType(tt)
	return c, c != nil
}

// wrapBreak catches a `break` out of the block just passed to a call.
func (g *jsGen) wrapBreak(fn *jsFn, call string) string {
	if fn.pendingBreak == 0 {
		return call
	}
	id := fn.pendingBreak
	fn.pendingBreak = 0
	// The block, written in the call, sees the token of this evaluation of
	// it: its break exits this call, not a recursive one of the same code.
	return fmt.Sprintf("$catchBreak((%s) => %s)", breakToken(id), call)
}

// breakToken names the object identifying one evaluation of the call a
// block argument is passed to, which a `break` in the block throws.
func breakToken(id int) string {
	return fmt.Sprintf("$brk%d", id)
}

// calleeArgsAfter compiles a call's arguments (see calleeArgs) after its callee
// or receiver: if they need statements, those run before the call expression,
// so the callee and receiver are evaluated into temporaries first.
func (g *jsGen) calleeArgsAfter(fn *jsFn, sc *jsScope, c *FunCall, params []string, hidden jsHidden, before ...*string) string {
	var args string
	lines := fn.capture(func() { args = g.calleeArgs(fn, sc, c, params, hidden) })
	if len(lines) > 0 {
		for _, b := range before {
			*b = g.spill(fn, *b)
		}
		fn.emitLines(lines, 0)
	}
	return args
}

// callArgs compiles a call's arguments (and block) into the callee's
// parameter order.
func (g *jsGen) callArgs(fn *jsFn, sc *jsScope, c *FunCall, params []string) string {
	return g.calleeArgs(fn, sc, c, params, jsHidden{})
}

// jsHidden are what a call passes after its arguments that the program doesn't
// write: the types its callee's type variables stand for, say. width is how
// many arguments the callee takes before them.
type jsHidden struct {
	width int
	args  []string
}

// padArgs is an argument list with nothing for the first width parameters,
// then hidden.
func padArgs(width int, hidden []string) string {
	if len(hidden) == 0 {
		return ""
	}
	args := make([]string, width, width+len(hidden))
	for i := range args {
		args[i] = "void 0"
	}
	return strings.Join(append(args, hidden...), ", ")
}

// typesFor are the types call c passes the function callee, or, where that
// isn't known, what it passes a function value of type ft.
func (g *jsGen) typesFor(sc *jsScope, c *FunCall, callee *FunctionBase, ft *hm.FunctionType) jsHidden {
	if callee == nil {
		return jsHidden{fnWidth(ft), g.siteArg(sc, c, c.checked)}
	}
	return jsHidden{fnWidth(callee.Inferred), g.callTypeArgs(sc, c, nil, &c.callSite, callee)}
}

// autoArgs is the argument list of an auto-call of a function: nothing, but
// what typesFor passes.
func (g *jsGen) autoArgs(sc *jsScope, n SourceLocatable, ft *hm.FunctionType, site *callSite, callee *FunctionBase) string {
	if callee == nil {
		return g.valueAutoArgs(sc, n, ft, site)
	}
	return padArgs(fnWidth(callee.Inferred), g.callTypeArgs(sc, n, nil, site, callee))
}

// valueAutoArgs is autoArgs for a function value of type ft.
func (g *jsGen) valueAutoArgs(sc *jsScope, n SourceLocatable, ft *hm.FunctionType, site *callSite) string {
	return padArgs(fnWidth(ft), g.siteArg(sc, n, site.checked))
}

// calleeArgs is callArgs for a callee that takes hidden after its arguments.
func (g *jsGen) calleeArgs(fn *jsFn, sc *jsScope, c *FunCall, params []string, hidden jsHidden) string {
	if c == nil {
		return padArgs(hidden.width, hidden.args)
	}
	args := g.callArgSlots(fn, sc, c, params)
	if c.BlockArg != nil {
		args = append(args, g.blockArg(fn, sc, c.BlockArg))
	}
	if len(hidden.args) > 0 {
		for len(args) < hidden.width {
			args = append(args, "")
		}
		args = append(args, hidden.args...)
	}
	// Trim trailing missing arguments; fill gaps.
	last := len(args) - 1
	for last >= 0 && args[last] == "" {
		last--
	}
	args = args[:last+1]
	for i := range args {
		if args[i] == "" {
			args[i] = "void 0"
		}
	}
	return strings.Join(args, ", ")
}

// callArgSlots compiles a call's arguments into the callee's parameter
// order, one slot for each parameter at least: "" for one not passed.
func (g *jsGen) callArgSlots(fn *jsFn, sc *jsScope, c *FunCall, params []string) []string {
	slots := map[string]int{}
	for i, p := range params {
		slots[p] = i
	}
	if c.blockKey != "" {
		// The trailing block passed by name: in its slot, after the
		// parameters.
		slots[c.blockKey] = len(params)
	}
	var nodes []Node
	var at []int
	// Blocks passed by name are made after the other arguments: making one
	// has no effect, so the order is free, and none of the others' calls
	// then takes their pending break. They and the trailing block share one
	// break id: a `break` in any of them exits this call.
	var blocks []*BlockArg
	var blockAt []int
	pos := 0
	for _, a := range c.Args {
		if b, ok := a.Value.(*BlockArg); ok && b.query == nil {
			if i, ok := slots[a.Key]; ok && !a.Positional {
				blocks = append(blocks, b)
				blockAt = append(blockAt, i)
				continue
			}
		}
		key := a.Key
		idx := -1
		if key != "" {
			if i, ok := slots[key]; ok {
				idx = i
			}
		} else if a.Positional {
			idx = pos
		}
		if a.Positional {
			pos++
		}
		if idx < 0 {
			if a.Positional {
				idx = pos - 1
			} else {
				g.failAt(c, "argument %q has no parameter", key)
				continue
			}
		}
		arg := keepsNullData(a.Value, c.checked, params, idx)
		if c.host != nil && g.host != nil && idx < len(params) && params[idx] == "module" {
			// The JS file's identity in the program.
			id, err := g.host.moduleOf(c)
			if err != nil {
				g.failAt(c, "%v", err)
			}
			arg = &String{Value: id, Loc: c.Loc}
		}
		nodes = append(nodes, arg)
		at = append(at, idx)
	}
	vals := g.exprs(fn, sc, nodes)
	// Arguments are evaluated in source order; if that isn't parameter
	// order, evaluate them now: even a name, which another's call may
	// assign.
	for i := 1; i < len(at); i++ {
		if at[i] < at[i-1] {
			for j := range vals {
				vals[j] = g.spill(fn, vals[j])
			}
			break
		}
	}
	if len(blocks) > 0 {
		shared := new(int)
		if g.callBreaks == nil {
			g.callBreaks = map[*BlockArg]*int{}
		}
		for _, b := range blocks {
			g.callBreaks[b] = shared
		}
		if c.BlockArg != nil {
			g.callBreaks[c.BlockArg] = shared
		}
		for i, b := range blocks {
			vals = append(vals, g.blockArg(fn, sc, b))
			at = append(at, blockAt[i])
		}
	}
	n := len(params)
	for _, i := range at {
		if i+1 > n {
			n = i + 1
		}
	}
	args := make([]string, n)
	for i, idx := range at {
		args[idx] = vals[i]
	}
	return args
}

// keepsNullData is arg, passed for parameter idx of params of a call checked
// as checked: Decoded data for a type variable that stands for Decoded! there
// is passed as it is, where it holds null too, which one that stands for
// Decoded has as null.
func keepsNullData(arg Node, checked *hm.FunctionType, params []string, idx int) Node {
	c, ok := arg.(*Coerce)
	if !ok || checked == nil || idx >= len(params) || !isDecodedType(staticType(c.Expr)) {
		return arg
	}
	if _, isVar := typeVarOf(c.Target); !isVar || isNonNull(c.Target) {
		return arg
	}
	rec, ok := checked.Arg().(*RecordType)
	if !ok {
		return arg
	}
	for _, f := range rec.Fields {
		if f.Key != params[idx] {
			continue
		}
		if t, _ := f.Value.Type(); t != nil && isDecodedType(hm.ResolveWeak(t)) && isNonNull(hm.ResolveWeak(t)) {
			return c.Expr
		}
	}
	return arg
}

// builtinCall calls a runtime builtin at n: recv (for a method) first, then
// the parameters in their declared order, then the block, then extra. c is the
// call, or nil for an auto-call, checked as site has it.
func (g *jsGen) builtinCall(fn *jsFn, sc *jsScope, n SourceLocatable, def *BuiltinDef, helper, recv string, c *FunCall, site *callSite, extra []string) string {
	g.splitsBytes(def)
	var names []string
	for _, p := range def.ParamTypes {
		names = append(names, p.Name)
	}
	var ret hm.Type
	if site.checked != nil {
		ret = site.checked.ReturnType()
	}
	hidden := jsHidden{len(names), extra}
	if def.BlockType != nil {
		hidden.width++
	}
	collection := def.ReceiverType == ListTypeModule || def.ReceiverType == MapTypeModule
	switch {
	case collection && def.Name == "sum":
		hidden.args = []string{g.numberOf(sc, ret)}
	case !g.recordTypes || !collection:
	case def.Name == "with" && c != nil:
		for _, a := range c.Args {
			if a.Key == "value" || a.Positional && a.Value != c.Args[0].Value {
				hidden.args = []string{g.writtenType(sc, n, staticType(a.Value), ret)}
			}
		}
	case def.Name == "map" || def.Name == "flatMap":
		// Their results hold what the block returns, whether or not it is
		// called.
		elem, _ := collectionElem(ret)
		if t := passedBlockResult(c); t != nil {
			elem = t
			if def.Name == "flatMap" {
				elem, _ = ListElem(baseType(t))
			}
		}
		v := g.typeOf(sc, elem)
		if ret != nil {
			g.builds(n, ret, v)
		}
		hidden.args = []string{v.js}
	}
	args := g.calleeArgsAfter(fn, sc, c, names, hidden, &recv)
	var all []string
	if recv != "" {
		all = append(all, recv)
	}
	if args != "" {
		all = append(all, args)
	}
	js := g.wrapBreak(fn, helper+"("+strings.Join(all, ", ")+")")
	if !collection || def.Name == "keys" {
		// The others' results take on their receiver's type at runtime.
		return g.built(sc, n, js, ret)
	}
	return js
}

// passedBlockResult is the type of what the block passed to c returns by its
// own type, or nil for no block.
func passedBlockResult(c *FunCall) hm.Type {
	if c == nil {
		return nil
	}
	block := Node(c.BlockArg)
	if c.BlockArg == nil {
		for _, a := range c.Args {
			if co, ok := a.Value.(*Coerce); ok && co.handoff != nil {
				if ft := fnTypeOf(co.handoff.from); ft != nil {
					return ft.ReturnType()
				}
			}
			if b, ok := a.Value.(*BlockArg); ok {
				block = b
			}
		}
	}
	if b, ok := block.(*BlockArg); ok && b != nil {
		if ft := fnTypeOf(b.GetInferredType()); ft != nil {
			return ft.ReturnType()
		}
	}
	return nil
}

// numberOf is the JS of which number a value of type t is (see numericKind),
// "void 0" where nothing says.
func (g *jsGen) numberOf(sc *jsScope, t hm.Type) string {
	if t != nil {
		if kind := g.numericKind(sc, t); kind != "" {
			return kind
		}
	}
	return "void 0"
}

// writtenType is the type of a value of static type t written into a list or
// map of type into at n, which takes it on beside the type it recorded (see
// joinRecordedTypes).
func (g *jsGen) writtenType(sc *jsScope, n SourceLocatable, t, into hm.Type) string {
	if t == nil {
		return freeType
	}
	kinds := map[string]int{}
	for _, leaf := range typeLeaves(t) {
		if kind := jsKind(leaf); kind != "" {
			kinds[kind]++
		}
	}
	v := g.typeOf(sc, t)
	if leaves := typeLeaves(t); len(leaves) > 1 {
		// The one the value is of, which its own test says (see $wrote).
		for _, leaf := range leaves {
			g.patternType(leaf)
		}
		v.js = "$tunion(" + strings.Join(leafTypes(g, sc, leaves), ", ") + ")"
	}
	for _, count := range kinds {
		if count > 1 {
			// Which one the value is can't be told.
			v = typeValue{js: "void 0", unknown: true}
		}
	}
	if into != nil {
		g.builds(n, into, v)
	}
	return v.js
}

// leafTypes is the JS of types.
func leafTypes(g *jsGen, sc *jsScope, types []hm.Type) []string {
	js := make([]string, len(types))
	for i, t := range types {
		js[i] = g.typeOf(sc, t).js
	}
	return js
}

// builtinRef is the builtin method def of recv, not called where it's written:
// a function of type ft.
func (g *jsGen) builtinRef(sc *jsScope, n SourceLocatable, def *BuiltinDef, recv string, recvType hm.Type, ft *hm.FunctionType) string {
	g.splitsBytes(def)
	helper := builtinHelper(def)
	args := []string{recv, fmt.Sprint(builtinWidth(def))}
	var ret hm.Type
	if ft != nil {
		ret = ft.ReturnType()
	}
	bind := func(types ...string) string {
		return "$bindBuiltin(" + strings.Join(append(append([]string{helper}, args...), types...), ", ") + ")"
	}
	switch {
	case def.ReceiverType == ListTypeModule && def.Name == "sum":
		return bind(g.numberOf(sc, ret))
	case def.ReceiverType == ListTypeModule && def.Name == "join":
		if elem, ok := ListElem(baseType(recvType)); ok {
			g.showsFns(elem)
			if s := g.dispShape(sc, elem); s != "0" {
				helper = "$L.joinAs"
				return bind(s)
			}
		}
	case !g.recordTypes || ret == nil || !recordsType(ret):
	case def.ReceiverType != ListTypeModule && def.ReceiverType != MapTypeModule || def.Name == "keys":
		return "$bindTyped(" + g.typeOf(sc, unwrapNonNull(ret)).js + ", " + bind() + ")"
	case def.Name == "with":
		// Of a value of the type it takes, whichever each call passes.
		val, _ := MapElem(baseType(recvType))
		return bind(g.writtenType(sc, n, val, ret))
	case def.Name == "map" || def.Name == "flatMap":
		// What the block returns, which each call of it picks.
		vars := fnTypeVars(ft)
		if len(vars) != 1 {
			g.builders = append(g.builders, typeBuilder{at: n, typ: ret, lost: "a reference to " + def.Name + " doesn't say what it is called with"})
			break
		}
		node := &typeNode{}
		g.builds(n, ret, typeValue{uses: []*typeNode{node}})
		return g.asValue(fmt.Sprintf("$bindGeneric(%s, %s)", helper, strings.Join(args, ", ")), ft, []*typeNode{node})
	}
	return bind()
}

// builtinWidth is how many arguments the builtin def takes, but its receiver
// and what the compiler adds.
func builtinWidth(def *BuiltinDef) int {
	n := len(def.ParamTypes)
	if def.BlockType != nil {
		n++
	}
	return n
}

// builtinValue is js, the builtin function def, as a function value.
func (g *jsGen) builtinValue(def *BuiltinDef, js string) string {
	if def.Name == "assert" {
		// The blocks passed to it say what they assert.
		g.needsExprs = true
	}
	if def.Name != "toString" && def.Name != "print" {
		return js
	}
	// It shows its argument by the type each call passes it as.
	g.needsNames = true
	sig, ok := g.builtinSigs[def.Name]
	if !ok {
		sig = valueSig{createFunctionTypeFromDef(*def), []*typeNode{{}}}
		g.builtinSigs[def.Name] = sig
	}
	return g.asValue(js, sig.typ, sig.nodes)
}

// staticsRef is st, the statics namespace that s selects a member of. Its type
// may be one that another type's body imports, named through that type
// (`Report.LibPoint.origin`). Naming it runs no import, so the static is
// unavailable, as in the interpreter, until something has: constructing a
// Report, say. The same goes for a type declared in another's body, whose
// statics constructing the outer type computes, wherever they are read from.
// guarded reports that the reference checks for that, and fails.
func (g *jsGen) staticsRef(fn *jsFn, sc *jsScope, s *Select, st *jsDecl) (js string, guarded bool) {
	if st.within != nil {
		return fmt.Sprintf("$loadedStatics(%s$v, %s, %s)", st.js, jsQuote(s.staticOwner.Named), jsQuote(s.Field.Name)), true
	}
	path, ok := s.Receiver.(*Select)
	if !ok || g.declOfType(s.staticOwner).local {
		return st.js + "()", false
	}
	if ns, _ := g.namespaceOf(fn, sc, path.Receiver); ns != nil {
		// `Lib.LibPoint.origin`: importing Lib has loaded it.
		return st.js + "()", false
	}
	return fmt.Sprintf("$loadedStatics(%s$v, %s, %s)", st.js, jsQuote(s.staticOwner.Named), jsQuote(s.Field.Name)), true
}

func (g *jsGen) staticCall(fn *jsFn, sc *jsScope, s *Select, c *FunCall) string {
	if st := g.staticsOf(s.staticOwner); st != nil && c != nil {
		recv, _ := g.staticsRef(fn, sc, s, st)
		if st.class.getter(s.Field.Name) {
			return recv + jsMember(s.Field.Name)
		}
		params := paramNames(jsFnType(s.GetInferredType()))
		if inner := g.nestedClass(st.class, s.Field.Name); inner != nil {
			var args string
			lines := fn.capture(func() { args = g.ctorArgs(fn, sc, c, params, inner) })
			if len(lines) > 0 {
				recv = g.spill(fn, recv)
				fn.emitLines(lines, 0)
			}
			return g.wrapBreak(fn, recv+jsMember(s.Field.Name)+"("+args+")")
		}
		if !st.class.isStored(s.Field.Name) && !st.class.isMethod(s.Field.Name) {
			return g.bodyName(sc, s, recv, st.class, s.Field.Name)
		}
		args := g.calleeArgsAfter(fn, sc, c, params, g.typesFor(sc, c, funcBase(st.class.methods[s.Field.Name]), jsFnType(s.GetInferredType())), &recv)
		return g.wrapBreak(fn, recv+jsMember(s.Field.Name)+"("+args+")")
	}
	if def, ok := builtinStaticDef(s.staticOwner, s.Field.Name); ok {
		if msg := jsUnsupportedStatic(s.staticOwner); msg != "" {
			return g.failAt(s, "%s", msg)
		}
		site := &s.callSite
		if c != nil {
			site = &c.callSite
		}
		return g.builtinCall(fn, sc, s, def, "$B["+jsQuote(s.staticOwner.Named)+"]."+def.Name, "", c, site, nil)
	}
	return g.failAt(s, "static member %s.%s is not supported", s.staticOwner.Named, s.Field.Name)
}

// builtinStatic finds a builtin static member, like String.fromBytes.
func builtinStatic(owner *Type, name string) (*BuiltinDef, bool) {
	for _, def := range builtins.staticMethods[owner] {
		if def.Name == name {
			d := def
			return &d, true
		}
	}
	return nil, false
}

// staticHelper is the runtime function implementing a builtin static.
func staticHelper(def *BuiltinDef) string {
	return "$B[" + jsQuote(def.HostModule.Named) + "]." + def.Name
}

func (g *jsGen) assertCall(fn *jsFn, sc *jsScope, c *FunCall) string {
	var msg string = "null"
	for _, a := range c.Args {
		if a.Key == "message" || a.Positional {
			msg = g.expr(fn, sc, a.Value)
		}
	}
	expr := ""
	if c.BlockArg != nil {
		expr = assertedExpr(c.BlockArg)
	}
	blk := "() => true"
	if c.BlockArg != nil {
		blk = g.blockArg(fn, sc, c.BlockArg)
	}
	loc := ""
	if c.Loc != nil {
		loc = fmt.Sprintf("%s:%d", c.Loc.Filename, c.Loc.Line)
	}
	return fmt.Sprintf("$assert(%s, %s, %s, %s)", blk, msg, jsQuote(expr), jsQuote(loc))
}

// assertedExpr is what the block b asserts, its last form, as the interpreter
// writes it (see buildAssertionError), or "" if it has none.
func assertedExpr(b *BlockArg) string {
	body, ok := b.BodyNode.(*Block)
	if !ok || len(body.Forms) == 0 {
		return ""
	}
	return assertNodeToString(body.Forms[len(body.Forms)-1])
}

// --- blocks and closures ---

func (g *jsGen) blockArg(fn *jsFn, sc *jsScope, b *BlockArg) string {
	return g.blockArgFn(fn, sc, b)
}

func (g *jsGen) blockArgFn(fn *jsFn, sc *jsScope, b *BlockArg) string {
	if b.query != nil {
		return g.queryBlock(fn, sc, b)
	}
	bfn := g.newFn(fn, fn.file, true)
	if shared := g.callBreaks[b]; shared != nil {
		// One of several blocks passed to a call: they break out of it
		// with one id.
		if *shared == 0 {
			g.fnID++
			*shared = g.fnID
		}
		bfn.breakID = *shared
	} else {
		g.fnID++
		bfn.breakID = g.fnID
	}
	bsc := newJSScope(sc)
	var params []string
	names := make([]string, 0, len(b.Args))
	for _, a := range b.Args {
		names = append(names, a.Name.Name)
	}
	if b.ImplicitUnderscore && len(names) == 0 {
		names = []string{"_"}
	}
	for i, name := range names {
		js := bfn.local(name)
		v := bsc.bind(name, js)
		v.ref = true
		if i < len(b.ExpectedParamTypes) && b.ExpectedParamTypes[i] != nil {
			js = nullParam(js, b.ExpectedParamTypes[i], nil)
		}
		params = append(params, js)
	}
	g.functionBody(bfn, bsc, b.BodyNode)
	if bfn.usedBreak {
		fn.pendingBreak = bfn.breakID
	}
	block := arrow(params, bfn)
	if b.effect != nil && len(b.effect.emits) > 0 {
		// What a block emits goes to the handlers where it's written,
		// wherever it's called.
		block = "$emitsHere(" + block + ")"
	}
	if g.blockExprs && len(names) == 0 {
		block = "$asserts(" + block + ", " + jsQuote(assertedExpr(b)) + ")"
	}
	return block
}

func arrow(params []string, fn *jsFn) string {
	lines := *fn.lines
	if len(lines) == 1 && len(fn.temps) == 0 && !fn.catchReturn && strings.HasPrefix(lines[0], "return ") {
		v := strings.TrimSuffix(strings.TrimPrefix(lines[0], "return "), ";")
		if strings.HasPrefix(v, "{") {
			v = "(" + v + ")"
		}
		return "(" + strings.Join(params, ", ") + ") => " + v
	}
	return "(" + strings.Join(params, ", ") + ") => {\n" + indent(fn.body(1), 0) + "}"
}

func indent(s string, n int) string {
	if n == 0 {
		return s
	}
	pad := strings.Repeat("  ", n)
	lines := strings.Split(strings.TrimSuffix(s, "\n"), "\n")
	for i := range lines {
		lines[i] = pad + lines[i]
	}
	return strings.Join(lines, "\n") + "\n"
}

// closure compiles a nested function declaration to an arrow function.
func (g *jsGen) closure(fn *jsFn, sc *jsScope, fb *FunctionBase, name string) string {
	cfn := g.newFn(fn, fn.file, false)
	csc := newJSScope(sc)
	g.boundEmits(cfn, fb)
	params := g.params(cfn, csc, fb)
	g.functionBody(cfn, csc, fb.Body)
	return "(" + params + ") => {\n" + cfn.body(1) + "}"
}

func (g *jsGen) localDecl(fn *jsFn, sc *jsScope, f *FieldDecl) string {
	if fd := f.funDecl(); fd != nil {
		js := fn.local(f.Name.Name)
		v := sc.bind(f.Name.slot(), js)
		decl := "const"
		if fn.mod.assigned[f.Name.slot()] {
			// A function-valued binding a statement may replace: calls of it
			// can't count on the function declared.
			decl = "let"
		} else {
			v.fn = &fd.FunctionBase
		}
		val := g.closure(fn, sc, &fd.FunctionBase, f.Name.Name)
		if v.fn == nil {
			val = g.closureValue(val, &fd.FunctionBase)
		}
		fn.emit(decl + " " + js + " = " + val + ";")
		return js
	}
	val := "null"
	if f.Value != nil {
		val = g.expr(fn, sc, f.Value)
	}
	js := fn.local(f.Name.Name)
	sc.bind(f.Name.slot(), js)
	fn.emit("let " + js + " = " + val + ";")
	return js
}

// --- control flow ---

func (g *jsGen) conditional(fn *jsFn, sc *jsScope, c *Conditional) string {
	cond := g.expr(fn, sc, c.Condition)
	var thenV, elseV string
	thenLines := fn.capture(func() { thenV = g.expr(fn, sc, c.Then) })
	elseV = "null"
	var elseLines []string
	if c.Else != nil {
		elseLines = fn.capture(func() { elseV = g.expr(fn, sc, c.Else) })
	}
	if len(thenLines) == 0 && len(elseLines) == 0 {
		return "(" + cond + " ? " + thenV + " : " + elseV + ")"
	}
	t := fn.temp()
	fn.emit("if (" + cond + ") {")
	fn.emitLines(thenLines, 1)
	fn.emit("  " + t + " = " + thenV + ";")
	fn.emit("} else {")
	fn.emitLines(elseLines, 1)
	fn.emit("  " + t + " = " + elseV + ";")
	fn.emit("}")
	return t
}

func (g *jsGen) logical(fn *jsFn, sc *jsScope, left, right Node, op string) string {
	l := g.expr(fn, sc, left)
	var r string
	lines := fn.capture(func() { r = g.expr(fn, sc, right) })
	if len(lines) == 0 {
		return "(" + l + " " + op + " " + r + ")"
	}
	t := fn.temp()
	fn.emit(t + " = " + l + ";")
	if op == "&&" {
		fn.emit("if (" + t + ") {")
	} else {
		fn.emit("if (!" + t + ") {")
	}
	fn.emitLines(lines, 1)
	fn.emit("  " + t + " = " + r + ";")
	fn.emit("}")
	return t
}

func (g *jsGen) caseExpr(fn *jsFn, sc *jsScope, c *Case) string {
	subject := ""
	if !c.NoOperand {
		subject = g.expr(fn, sc, c.Expr)
		if !pure(subject) {
			t := fn.temp()
			fn.emit(t + " = " + subject + ";")
			subject = t
		}
	}
	result := fn.temp()
	var emitClauses func(i int)
	emitClauses = func(i int) {
		if i >= len(c.Clauses) {
			if c.exhaustive {
				fn.emit("$runtimeError(\"no case matched\");")
			} else {
				fn.emit(result + " = null;")
			}
			return
		}
		clause := c.Clauses[i]
		if clause.IsElse {
			v := g.expr(fn, newJSScope(sc), clause.Expr)
			fn.emit(result + " = " + v + ";")
			return
		}
		armScope := newJSScope(sc)
		var cond string
		bound := subject
		if clause.IsTypePattern() && clause.decodedPatternType != nil {
			// Decoded data matches an arm by its shape; the arm's data
			// then materializes like a cast.
			d := g.typeDescAt(clause, clause.decodedPatternType)
			cond = fmt.Sprintf("$dmatch(%s, %d, %t)", subject, d, c.nullableDecoded)
			bound = g.matJS(armScope, subject, d, "")
		} else if clause.IsTypePattern() {
			t := clause.matchType
			if t == nil && clause.resolvedMemberType != nil {
				t = clause.resolvedMemberType
			}
			if clause.byInstance {
				cond = g.byInstance(clause, t)
			} else {
				cond = g.patternTest(clause, subject, t, c.Expr.GetInferredType())
			}
		} else {
			v := g.expr(fn, sc, clause.Value)
			if c.NoOperand {
				cond = v
			} else {
				cond = g.eqJS(subject, v, comparedType(c.Expr), comparedType(clause.Value), clause.Value)
			}
		}
		fn.emit("if (" + cond + ") {")
		lines := fn.capture(func() {
			if clause.IsTypePattern() && clause.Binding != "" {
				js := fn.local(clause.Binding)
				armScope.bind(clause.Binding, js)
				fn.emit("let " + js + " = " + bound + ";")
			}
			v := g.expr(fn, armScope, clause.Expr)
			fn.emit(result + " = " + v + ";")
		})
		fn.emitLines(lines, 1)
		fn.emit("} else {")
		rest := fn.capture(func() { emitClauses(i + 1) })
		fn.emitLines(rest, 1)
		fn.emit("}")
	}
	emitClauses(0)
	return result
}

// byInstance refuses a pattern that tells the values of a generic type apart by
// their type arguments, which the interpreter's keep and JS's don't.
func (g *jsGen) byInstance(n SourceLocatable, t hm.Type) string {
	return g.failAt(n, "pattern %s takes only some of the values of its type that may get here, by their type arguments, which can't be told when compiled to JS: match types of their own, or fields of theirs", t)
}

// typeTest is a JS test that subject's value, of a type not known here, has
// type t.
func (g *jsGen) typeTest(n SourceLocatable, subject string, t hm.Type) string {
	switch tt := t.(type) {
	case nil:
		return g.failAt(n, "type pattern without a resolved type")
	case hm.NonNullType:
		// Every test below already fails for null.
		return g.typeTest(n, subject, tt.Type)
	case GraphQLListType:
		return "Array.isArray(" + subject + ")"
	case hm.TypeVariable:
		return "true"
	case *hm.UnionType:
		return g.patternTest(n, subject, tt, hm.TypeVariable('a'))
	case *Type:
		if recordsType(tt) {
			return g.leafTest(n, subject, tt, tt, []hm.Type{hm.TypeVariable('a')})
		}
		return g.namedTypeTest(n, subject, tt)
	}
	return g.failAt(n, "unsupported type pattern %s", t)
}

func (g *jsGen) namedTypeTest(n SourceLocatable, subject string, tt *Type) string {
	switch tt {
	case StringType, IDType:
		return "(typeof " + subject + " === \"string\")"
	case IntType:
		return "Number.isInteger(" + subject + ")"
	case FloatType:
		return "(typeof " + subject + " === \"number\")"
	case BooleanType:
		return "(typeof " + subject + " === \"boolean\")"
	case ErrorType:
		return "$isError(" + subject + ")"
	case BasicErrorType, RuntimeErrorType, AssertionErrorType, GraphQLErrorType:
		return "(" + subject + " instanceof $" + tt.Named + ")"
	}
	if isGraphQLOperation(tt) {
		return "(" + subject + " instanceof $" + tt.Named + ")"
	}
	if tt.SourceSchema != nil {
		if test, ok := g.schemaTypeTest(subject, tt); ok {
			return test
		}
	}
	switch tt.Kind {
	case ObjectKind:
		if ref, ok := g.typeRef(tt); ok {
			return "(" + subject + " instanceof " + ref + ")"
		}
		if tt.Named == "" {
			return "$isRecord(" + subject + ")"
		}
	case EnumKind:
		if ref, ok := g.typeRef(tt); ok {
			return "(" + subject + " instanceof $Enum && " + subject + ".$enum === " + ref + ")"
		}
	case ScalarKind:
		if holdsAnyData(tt) {
			return "(typeof " + subject + " === \"string\" || " + subject + " instanceof $ScalarData)"
		}
		return "(typeof " + subject + " === \"string\")"
	case UnionKind:
		var tests []string
		for _, m := range canonicalModule(tt).Origin().GetMembers() {
			if mt, ok := m.(*Type); ok {
				tests = append(tests, g.namedTypeTest(n, subject, mt))
			}
		}
		if len(tests) == 0 {
			return "false"
		}
		return "(" + strings.Join(tests, " || ") + ")"
	case InterfaceKind:
		iface := canonicalModule(tt).Origin()
		var tests []string
		for _, d := range g.ifaceClasses(iface) {
			g.use(d)
			tests = append(tests, "("+subject+" instanceof "+d.js+")")
		}
		if iface == ErrorType || iface.Named == "Error" {
			tests = append(tests, "$isError("+subject+")")
		}
		if len(tests) == 0 {
			return "false"
		}
		return "(" + strings.Join(tests, " || ") + ")"
	}
	return g.failAt(n, "unsupported type pattern %s", tt)
}

func (g *jsGen) rescue(fn *jsFn, sc *jsScope, r *RescueExpr) string {
	t := fn.temp()
	fn.emit("try {")
	lines := fn.capture(func() {
		v := g.expr(fn, sc, r.Operand)
		fn.emit(t + " = " + v + ";")
	})
	fn.emitLines(lines, 1)
	e := fn.local("$err")
	fn.emit("} catch (" + e + "$x) {")
	fn.emit("  const " + e + " = $rescued(" + e + "$x);")
	arm := fn.capture(func() {
		if r.Fallback != nil {
			v := g.expr(fn, newJSScope(sc), r.Fallback)
			fn.emit(t + " = " + v + ";")
			return
		}
		var emitClauses func(i int)
		emitClauses = func(i int) {
			if i >= len(r.Clauses) {
				fn.emit("throw " + e + "$x;")
				return
			}
			clause := r.Clauses[i]
			asc := newJSScope(sc)
			bind := func() {
				if clause.Binding != "" {
					js := fn.local(clause.Binding)
					asc.bind(clause.Binding, js)
					fn.emit("let " + js + " = " + e + ";")
				}
			}
			if clause.IsElse {
				bind()
				v := g.expr(fn, asc, clause.Expr)
				fn.emit(t + " = " + v + ";")
				return
			}
			cond := ""
			if clause.byInstance {
				cond = g.byInstance(clause, clause.matchType)
			} else {
				cond = g.typeTest(clause, e, clause.matchType)
			}
			fn.emit("if (" + cond + ") {")
			body := fn.capture(func() {
				bind()
				v := g.expr(fn, asc, clause.Expr)
				fn.emit(t + " = " + v + ";")
			})
			fn.emitLines(body, 1)
			fn.emit("} else {")
			rest := fn.capture(func() { emitClauses(i + 1) })
			fn.emitLines(rest, 1)
			fn.emit("}")
		}
		emitClauses(0)
	})
	fn.emitLines(arm, 1)
	fn.emit("}")
	return t
}

// handlerFn compiles a handle's clauses to an arrow function of the key a
// value is emitted with (see Emit.Key) and the value, which runs the first
// clause that takes it and says whether one did. It runs in the middle of the
// code that emitted, like a block called there; inference keeps a clause from
// leaving with return, break or continue.
func (g *jsGen) handlerFn(fn *jsFn, sc *jsScope, h *HandleExpr) string {
	hfn := g.newFn(fn, fn.file, true)
	key, val := hfn.local("$k"), hfn.local("$v")
	for _, c := range h.Clauses {
		hfn.emit("if (" + g.emitTest(c, key, val) + ") {")
		lines := hfn.capture(func() {
			hsc := newJSScope(sc)
			js := hfn.local(c.Binding)
			hsc.bind(c.Binding, js).ref = true
			hfn.emit("let " + js + " = " + val + ";")
			g.stmt(hfn, hsc, c.Expr)
			hfn.emit("return true;")
		})
		hfn.emitLines(lines, 1)
		hfn.emit("}")
	}
	hfn.emit("return false;")
	return arrow([]string{key, val}, hfn)
}

// emitTest tests that a handle's clause c takes the value val, emitted with
// key. What is emitted as a scalar has it for its key, as it holds no other
// type's values (only objects have interfaces and unions), and the value alone
// wouldn't tell an Int from a Float, or an ID from a String.
func (g *jsGen) emitTest(c *CaseClause, key, val string) string {
	if family, ok := emitKey(c.matchType); ok && family.Kind == ScalarKind {
		return key + " === " + jsQuote(g.emitKey(family))
	}
	return g.typeTest(c, val, c.matchType)
}

// boundEmits makes fn, compiling fb, the boundary it is to what is emitted in
// it: where what it calls emits something its row leaves out, that goes no
// further (see routeEmit). Nothing else it lets past differs from its row.
func (g *jsGen) boundEmits(fn *jsFn, fb *FunctionBase) {
	if fb == nil || fb.effects == nil || !fb.effects.latent.stopsEmits {
		return
	}
	row := []string{}
	if fb.Inferred != nil {
		for _, t := range fb.Inferred.Emits() {
			if key, ok := emitKey(t); ok {
				row = append(row, jsQuote(g.emitKey(key)))
			}
		}
	}
	fn.emitRow = row
}

// withHandler compiles operand with the handler take (see handlerFn)
// installed around it, returning its value.
func (g *jsGen) withHandler(fn *jsFn, take string, operand func() string) string {
	saved := fn.temp()
	t := fn.temp()
	fn.emit(saved + " = $handlers;")
	fn.emit("$handlers = $handler(" + saved + ", " + take + ");")
	fn.emit("try {")
	lines := fn.capture(func() {
		v := operand()
		fn.emit(t + " = " + v + ";")
	})
	fn.emitLines(lines, 1)
	fn.emit("} finally {")
	fn.emit("  $handlers = " + saved + ";")
	fn.emit("}")
	return t
}

func (g *jsGen) returnExpr(fn *jsFn, sc *jsScope, r *Return) string {
	v := "null"
	if r.Value != nil {
		v = g.expr(fn, sc, r.Value)
	}
	target := fn.funcOf()
	if target == fn {
		fn.emit("return " + v + ";")
		return "null"
	}
	if target == nil {
		return g.failAt(r, "return outside a function")
	}
	target.catchReturn = true
	fn.emit(fmt.Sprintf("throw new $Return(%s, %s);", target.returnToken(), v))
	return "null"
}

// blockFn returns the nearest enclosing block argument.
func (fn *jsFn) blockFn() *jsFn {
	for f := fn; f != nil; f = f.parent {
		if f.isBlock {
			return f
		}
		if f.isFunc {
			return nil
		}
	}
	return nil
}

func (g *jsGen) breakExpr(fn *jsFn, sc *jsScope, val Node, has bool) string {
	v := "null"
	if has && val != nil {
		v = g.expr(fn, sc, val)
	}
	b := fn.blockFn()
	if b == nil {
		return g.failAt(val, "break outside a block")
	}
	b.usedBreak = true
	fn.emit(fmt.Sprintf("throw new $Break(%s, %s);", breakToken(b.breakID), v))
	return "null"
}

func (g *jsGen) continueExpr(fn *jsFn, sc *jsScope, val Node, has bool) string {
	v := "null"
	if has && val != nil {
		v = g.expr(fn, sc, val)
	}
	if !fn.isBlock {
		return g.failAt(val, "continue outside a block")
	}
	fn.emit("return " + v + ";")
	return "null"
}

// --- selections ---

// selection compiles o, `recv.{{a, b: c, d.{{e}}}}` on a value of type
// recvType: a record of the selected members, mapped over lists, null for
// null.
func (g *jsGen) selection(fn *jsFn, sc *jsScope, o *ObjectSelection, recv string, recvType hm.Type) string {
	elem := recvType
	for {
		inner, ok := ListElem(baseType(elem))
		if !ok {
			break
		}
		elem = inner
	}
	x := fn.local("$x")
	parts, ok := g.selectFields(fn, sc, o, x, elem, o.Fields)
	if !ok {
		return g.failAt(o, "selection arguments that need statements are not supported yet")
	}
	rec := g.selectedRecord(sc, o, parts)
	if strings.HasPrefix(rec, "{") {
		rec = "(" + rec + ")"
	}
	out := "$sel(" + recv + ", (" + x + ") => " + rec
	if t := o.GetInferredType(); g.recordTypes && t != nil && isListType(t) {
		// The lists it makes are of the selection's type.
		v := g.typeOf(sc, unwrapNonNull(t))
		g.builds(o, t, v)
		out += ", " + v.js
	}
	return out + ")"
}

// selectedRecord is the record o makes of one value, of its fields as
// `key: value` parts.
func (g *jsGen) selectedRecord(sc *jsScope, o *ObjectSelection, parts []string) string {
	rec := "{" + strings.Join(parts, ", ") + "}"
	if o.Inferred != nil {
		var names []string
		for _, f := range o.Fields {
			names = append(names, f.OutputKey())
		}
		if shapes := g.fieldShapes(sc, names, func(name string) hm.Type { return memberType(o.Inferred, name) }); shapes != "" {
			rec = "$floatFields(" + rec + ", " + shapes + ")"
		}
		rec = g.built(sc, o, g.recordType(rec, o.Inferred), o.Inferred)
	}
	return rec
}

// namespaceSelection compiles o, a selection from an import of native Dang,
// `Lib.{{a, b: f(x)}}`. An import is no value that its members are read from:
// it is the record of what each says off its name, `{{a: Lib.a, b: Lib.f(x)}}`.
func (g *jsGen) namespaceSelection(fn *jsFn, sc *jsScope, o *ObjectSelection) string {
	nodes := make([]Node, len(o.Fields))
	for i, f := range o.Fields {
		if f.InferredCall != nil {
			// As evaluation has it (see evalFieldSelection).
			call := *f.InferredCall
			sel := *call.Fun.(*Select)
			sel.Receiver = o.Receiver
			call.Fun = &sel
			nodes[i] = &call
		} else {
			sel := &Select{
				Receiver:     o.Receiver,
				Field:        &Symbol{Name: f.Name, Loc: f.Loc},
				AutoCall:     true,
				Loc:          f.Loc,
				keepCallable: f.keepCallable,
				callSite:     f.callSite,
			}
			if f.checked != nil {
				sel.SetInferredType(f.checked.ReturnType())
			} else if scope, ok := baseType(o.Receiver.GetInferredType()).(TypeScope); ok {
				if scheme, found := scope.SchemeOf(f.Name); found {
					t, _ := scheme.Type()
					sel.SetInferredType(t)
				}
			}
			nodes[i] = sel
		}
		if f.Selection != nil {
			if len(f.Selection.InlineFragments) > 0 {
				// As off a value (see selectFields): the interpreter has no
				// answer for it.
				return g.failAt(f.Selection, "nested inline fragments (... on T) on values are not supported")
			}
			inner := *f.Selection
			inner.Receiver = nodes[i]
			nodes[i] = &inner
		}
	}
	parts := g.exprs(fn, sc, nodes)
	for i, f := range o.Fields {
		parts[i] = jsPropName(f.OutputKey()) + ": " + parts[i]
	}
	rec := g.selectedRecord(sc, o, parts)
	if strings.HasPrefix(rec, "{") {
		rec = "(" + rec + ")"
	}
	return rec
}

// selectFields compiles the fields a selection reads from x, a value of
// type elem, as `key: value` parts. ok is false if they need statements.
func (g *jsGen) selectFields(fn *jsFn, sc *jsScope, n SourceLocatable, x string, elem hm.Type, fields []*FieldSelection) (parts []string, ok bool) {
	for _, f := range fields {
		var member hm.Type
		if tt := namedType(elem); tt != nil {
			// With what extensions add to some of a type's instances.
			member = memberType(tt, f.Name)
		}
		var v string
		lines := fn.capture(func() {
			ft := jsFnType(member)
			// A named fragment's field's arguments compile in its
			// declaration's scope.
			afn, asc, done := g.fragmentArgs(fn, sc, f)
			if call := f.InferredCall; call != nil {
				v = g.methodCall(afn, asc, call, call.Fun.(*Select), x)
				member = call.GetInferredType()
			} else {
				// A method that needs arguments is a reference to it, bound
				// to the value, as `x.f` is.
				called := !f.keepCallable && (ft == nil || canAutoCallFunctionType(ft))
				if def, ok := g.builtinMethod(elem, f.Name); ok {
					if called {
						v = g.builtinCall(afn, asc, f, def, builtinHelper(def), x, nil, &f.callSite, nil)
					} else {
						v = g.builtinRef(asc, f, def, x, elem, ft)
					}
				} else if md := g.scalarMethod(elem, f.Name); md != nil {
					v = g.scalarMember(md, x, called)
				} else {
					v = g.objectMember(sc, f, x, elem, f.Name, called, &f.callSite)
					if c, _ := g.classForType(elem); c != nil && !called {
						if fb := funcBase(c.methods[f.Name]); fb != nil {
							v = g.closureValue(v, fb)
						}
					}
				}
				if called {
					if f.checked != nil {
						member = f.checked.ReturnType()
					} else if ft != nil {
						member = ft.Ret(false)
					}
				}
			}
			done()
			if f.Selection != nil {
				if len(f.Selection.InlineFragments) > 0 {
					v = g.failAt(f.Selection, "nested inline fragments (... on T) on values are not supported")
				} else {
					v = g.selection(fn, sc, f.Selection, v, member)
				}
			}
		})
		if len(lines) > 0 {
			return nil, false
		}
		parts = append(parts, jsPropName(f.OutputKey())+": "+v)
	}
	return parts, true
}

// fragments compiles inline fragments on a value,
// `v.{{... on A {{ x }}, ... on B}}`: per value (or list element), the
// first fragment whose type it has gives the result, the value itself or a
// value of that type holding just the selected fields.
func (g *jsGen) fragments(fn *jsFn, sc *jsScope, o *ObjectSelection, recv string) string {
	x := fn.local("$x")
	result := "$NOFRAG"
	var names []string
	nonNull, lazy := false, true
	for _, frag := range o.InlineFragments {
		names = append(names, frag.TypeName.Name)
		nonNull = nonNull || frag.NonNull
		lazy = lazy && len(frag.Fields) == 0
	}
	for i := len(o.InlineFragments) - 1; i >= 0; i-- {
		frag := o.InlineFragments[i]
		if frag.Inferred == nil {
			return g.failAt(frag, "inline fragment without a resolved type")
		}
		test := g.typeTest(frag, x, frag.Inferred)
		v := x
		for _, f := range frag.Fields {
			if len(f.Args) > 0 || f.Selection != nil {
				// The interpreter reads such a field as it is, ignoring
				// them; keep from disagreeing with it.
				return g.failAt(f, "arguments or a sub-selection in an inline fragment on a value are not supported")
			}
		}
		if len(frag.Fields) > 0 {
			member := canonicalModule(frag.Inferred)
			ref, ok := g.typeRef(member)
			if !ok {
				return g.failAt(frag, "inline fragment on %s: no class", member.Named)
			}
			parts, ok := g.selectFields(fn, sc, frag, x, hm.NonNullType{Type: member}, frag.Fields)
			if !ok {
				return g.failAt(frag, "selection arguments that need statements are not supported yet")
			}
			var keys, names []string
			for _, f := range frag.Fields {
				keys = append(keys, jsQuote(f.OutputKey()))
				names = append(names, f.OutputKey())
			}
			shapes := g.fieldShapes(nil, names, func(name string) hm.Type { return memberType(frag.Inferred, name) })
			if shapes == "" {
				shapes = "{}"
			}
			cls := fmt.Sprintf("$F%d", len(g.frags))
			g.frags = append(g.frags, fmt.Sprintf("const %s = $fragment(%s, [%s], %s);\n", cls, ref, strings.Join(keys, ", "), shapes))
			v = "$own(new " + cls + "(), {" + strings.Join(parts, ", ") + "})"
		}
		result = test + " ? " + v + " : " + result
	}
	miss, nullMiss := "null", "null"
	if nonNull {
		miss = jsQuote(strings.Join(names, ", "))
		if lazy && !o.IsList {
			nullMiss = miss
		}
	}
	return g.built(sc, o, "$frag("+recv+", ("+x+") => "+result+", "+miss+", "+nullMiss+")", o.GetInferredType())
}

// --- records ---

func (g *jsGen) record(fn *jsFn, sc *jsScope, o *ObjectLiteral) string {
	order, err := objectFieldOrder(o)
	if err != nil {
		return g.failAt(o, "%v", err)
	}
	rsc := newJSScope(sc)
	values := make([]string, len(o.Fields))
	for _, idx := range order {
		f := o.Fields[idx]
		if f.funDecl() != nil {
			values[idx] = g.closureValue(g.closure(fn, rsc, &f.funDecl().FunctionBase, f.Name.Name), &f.funDecl().FunctionBase)
		} else if f.Value != nil {
			// A field's own name refers outward.
			fsc := newJSScope(rsc)
			if outer := g.resolve(fn, sc, f.Name.Name); outer.kind == refLocal {
				fsc.vars[f.Name.Name] = outer.v
			}
			// Spilled, so a later field's statements can't change it.
			values[idx] = g.spill(fn, g.expr(fn, fsc, f.Value))
		} else {
			values[idx] = "null"
		}
		rsc.vars[f.Name.Name] = &jsVar{js: values[idx]}
	}
	fields := make([]int, len(o.Fields))
	for i := range fields {
		fields[i] = i
	}
	if o.input != nil {
		// A value of the input, its fields in the input's order, as its
		// constructor builds it.
		slices.SortStableFunc(fields, func(a, b int) int {
			return inputFieldIndex(o.input, o.Fields[a].Name.Name) - inputFieldIndex(o.input, o.Fields[b].Name.Name)
		})
	}
	var parts, names []string
	for _, i := range fields {
		f := o.Fields[i]
		parts = append(parts, jsPropName(f.Name.Name)+": "+values[i])
		if f.funDecl() == nil {
			names = append(names, f.Name.Name)
		}
	}
	rec := "{" + strings.Join(parts, ", ") + "}"
	if o.input != nil {
		rec = "$floatFields(" + rec + ", " + g.inputShapes(o.input, names) + ")"
	} else if shapes := g.fieldShapes(sc, names, func(name string) hm.Type { return memberType(o.Mod, name) }); shapes != "" {
		// The record displays its fields by their types' shapes: its
		// Floats as floats.
		rec = "$floatFields(" + rec + ", " + shapes + ")"
	}
	if o.input == nil {
		rec = g.recordType(rec, o.Mod)
	}
	return g.built(sc, o, rec, o.Mod)
}

// --- operators ---

func (g *jsGen) equality(fn *jsFn, sc *jsScope, left, right Node, negate bool) string {
	for _, side := range []Node{left, right} {
		if tt := gqlChainType(side.GetInferredType()); tt != nil {
			// A chain is never null, nor equal to another: the interpreter
			// would check it against the server.
			return g.failAt(side, "a GraphQL %s can't be compared under the JS backend: select a field of it with .{{ }} and compare that", tt.Named)
		}
	}
	vals := g.exprs(fn, sc, []Node{left, right})
	eq := g.eqJS(vals[0], vals[1], comparedType(left), comparedType(right), right)
	if isNullLiteral(left) {
		eq = g.eqJS(vals[1], vals[0], comparedType(right), comparedType(left), left)
	}
	if negate {
		return "!" + g.paren(eq)
	}
	return eq
}

// comparedType is the type of an operand of an equality: a literal is coerced
// to the other's, which the Coerce names without having been inferred.
func comparedType(n Node) hm.Type {
	if c, ok := n.(*Coerce); ok && c.GetInferredType() == nil {
		return c.Target
	}
	return n.GetInferredType()
}

func (g *jsGen) eqJS(l, r string, lt, rt hm.Type, rightNode Node) string {
	if isNullLiteral(rightNode) {
		if mayBeDecoded(lt) {
			// Decoded data holding null equals null.
			return "($dn(" + l + ") == null)"
		}
		return "(" + l + " == null)"
	}
	if holdsScalarData(lt) && holdsScalarData(rt) {
		return "$scalarEq(" + l + ", " + r + ")"
	}
	// === unless both sides may be null: a missing argument is undefined,
	// which must equal null.
	if isPrimitive(lt) && isPrimitive(rt) && (isNonNull(lt) || isNonNull(rt)) {
		return "(" + l + " === " + r + ")"
	}
	return "$eq(" + l + ", " + r + ")"
}

func (g *jsGen) arith(fn *jsFn, sc *jsScope, b *BinaryOperator, op string) string {
	vals := g.exprs(fn, sc, []Node{b.Left, b.Right})
	t := b.GetInferredType()
	lt, rt := b.Left.GetInferredType(), b.Right.GetInferredType()
	if lt == nil || rt == nil {
		// Without both types an Int division would silently divide as
		// Floats (`-7 / 2` once did): refuse rather than guess.
		return g.failAt(b, "internal error: an operand of %s has no inferred type", op)
	}
	if isType(t, StringType) {
		return g.fused("(" + vals[0] + " + " + vals[1] + ")")
	}
	if list := isListType(t) || isListType(lt); list {
		// A concatenation records its static type, as a literal does.
		return g.built(sc, b, arithJS(op, vals[0], vals[1], true, "false"), t)
	}
	return arithJS(op, vals[0], vals[1], false, g.arithKind(sc, lt, rt))
}

// arithKind says which number `l op r` makes, for operands of types lt and
// rt: "true" for an Int, "false" for a Float (or no number), or, for a
// Numeric type parameter's values, the JS saying which it stands for in
// this call ("void 0" where that isn't known; see numericArgs).
func (g *jsGen) arithKind(sc *jsScope, lt, rt hm.Type) string {
	if isType(lt, IntType) && isType(rt, IntType) {
		return "true"
	}
	_, lv := numericVar(lt)
	_, rv := numericVar(rt)
	if !lv && !rv || isType(lt, FloatType) || isType(rt, FloatType) {
		// Anything with a Float is a Float.
		return "false"
	}
	vt := lt
	if !lv {
		vt = rt
	}
	if kind := g.numericKind(sc, vt); kind != "" {
		return kind
	}
	return "void 0"
}

// arithJS is the JS of `l op r` for an arithmetic operator: list
// concatenates lists; kind (see arithKind) keeps an Int's result an Int.
func arithJS(op, l, r string, list bool, kind string) string {
	ints := kind == "true"
	known := ints || kind == "false"
	switch op {
	case "+":
		if list {
			return "$cat(" + l + ", " + r + ")"
		}
		if ints {
			return "$int(" + l + " + " + r + ")"
		}
		if !known {
			return "$nint(" + kind + ", " + l + " + " + r + ")"
		}
		return "(" + l + " + " + r + ")"
	case "-":
		if ints {
			return "$int(" + l + " - " + r + ")"
		}
		if !known {
			return "$nint(" + kind + ", " + l + " - " + r + ")"
		}
	case "*":
		if ints {
			return "$imul(" + l + ", " + r + ")"
		}
		if !known {
			return "$nint(" + kind + ", " + l + " * " + r + ")"
		}
	case "/":
		if ints {
			return "$idiv(" + l + ", " + r + ")"
		}
		if !known {
			return "$ndiv(" + kind + ", " + l + ", " + r + ")"
		}
		return "$fdiv(" + l + ", " + r + ")"
	case "%":
		if ints {
			return "$imod(" + l + ", " + r + ")"
		}
		if !known {
			return "$nint(" + kind + ", $fmod(" + l + ", " + r + "))"
		}
		return "$fmod(" + l + ", " + r + ")"
	}
	return "(" + l + " " + op + " " + r + ")"
}

func (g *jsGen) compare(fn *jsFn, sc *jsScope, b *BinaryOperator, op string) string {
	vals := g.exprs(fn, sc, []Node{b.Left, b.Right})
	lt := b.Left.GetInferredType()
	if isType(lt, IntType) || isType(lt, FloatType) {
		return "(" + vals[0] + " " + op + " " + vals[1] + ")"
	}
	if isType(lt, StringType) {
		return "($strcmp(" + vals[0] + ", " + vals[1] + ") " + op + " 0)"
	}
	return "($cmp(" + vals[0] + ", " + vals[1] + ") " + op + " 0)"
}

// --- assignment ---

func (g *jsGen) assign(fn *jsFn, sc *jsScope, r *Reassignment) string {
	val := g.expr(fn, sc, r.Value)
	if !pure(val) {
		t := fn.temp()
		fn.emit(t + " = " + val + ";")
		val = t
	}
	targetType := r.targetType
	if targetType == nil {
		targetType = r.Target.GetInferredType()
	}
	combine := func(cur string) string {
		if r.Modifier == "=" {
			return val
		}
		// An Int target's value is an Int too: the result must fit it.
		if isListType(targetType) {
			// The list grown records the target's type.
			return g.built(sc, r, arithJS(r.Modifier, cur, val, true, "false"), targetType)
		}
		if isType(targetType, StringType) {
			return g.fused("(" + cur + " + " + val + ")")
		}
		valType := r.Value.GetInferredType()
		if valType == nil {
			valType = targetType
		}
		return arithJS(r.Modifier, cur, val, false, g.arithKind(sc, targetType, valType))
	}

	// Walk the path down to its root.
	p, err := getPath(r.Target)
	if err != nil {
		return g.failAt(r, "unsupported assignment target %T", r.Target)
	}
	var rootRead, rootWrite string
	switch root := p.root.(type) {
	case *SelfKeyword:
		rootRead, rootWrite = "self", "self"
	case *Symbol:
		ref := g.resolveSymbol(fn, sc, root)
		switch ref.kind {
		case refLocal:
			rootRead, rootWrite = ref.v.js, ref.v.js
		case refMember:
			// A bare field of self: write it through self.
			asserted := map[int]bool{}
			for d := range p.asserted {
				asserted[d+1] = true
			}
			p = &writePath{
				root:     p.root,
				links:    append([]writeLink{{field: root.Name}}, p.links...),
				asserted: asserted,
				labels:   append([]string{"self"}, p.labels...),
			}
			rootRead, rootWrite = "self", "self"
		case refTop:
			// Only top-level statements write top-level bindings.
			d := ref.decl
			g.use(d)
			switch d.kind {
			case jsDeclConst, jsDeclFunc:
				rootRead, rootWrite = d.js, d.js
			case jsDeclLazy:
				rootRead, rootWrite = d.js+"()", d.js+"$v"
			default:
				return g.failAt(r, "cannot assign %s", root.Name)
			}
		case refNamespace, refGQLNamespace:
			return g.failAt(r, "assigning through an import, %s, is not supported", root.Name)
		default:
			return g.failAt(r, "cannot assign %s", root.Name)
		}
	}
	n := len(p.links)
	if n == 0 {
		fn.emit(rootWrite + " = " + combine(rootRead) + ";")
		return rootWrite
	}
	// Evaluate each index along the path, after the value and before the
	// root is read, as in the interpreter (see evalPathAssignment). Then
	// read each link down the path, and rebuild each link from the leaf up:
	// root = $set(root, "a", $setAt(root.a, i, v)). Links written through
	// with `!` raise when null; elements that aren't there raise too
	// ($getAt, $setAt).
	keys := make([]string, n)
	for d, link := range p.links {
		if link.index != nil {
			// Hold the value read first, in case a key reassigns a name
			// it reads.
			val = g.spill(fn, val)
			keys[d] = g.spill(fn, g.expr(fn, sc, link.index))
		}
	}
	target := jsQuote(p.target())
	reads := []string{rootRead}
	readLink := func(d int) string {
		if p.links[d].index == nil {
			return reads[d] + jsMember(p.links[d].field)
		}
		return "$getAt(" + reads[d] + ", " + keys[d] + ", " + target + ")"
	}
	for d := range p.links {
		checked := d > 0 && p.links[d-1].index != nil
		if p.asserted[d] {
			reads[d] = "$nn(" + reads[d] + ")"
			checked = true
		}
		if checked {
			// A checked read is held, so the reads below it and the
			// rebuild share it, and it raises here, in path order.
			t := fn.temp()
			fn.emit(t + " = " + reads[d] + ";")
			reads[d] = t
		}
		if d < n-1 {
			reads = append(reads, readLink(d))
		}
	}
	// The write's value is the element it stores, as in the interpreter:
	// for a compound write, the combined value, held to return it.
	expr := val
	if r.Modifier != "=" {
		expr = g.spill(fn, combine(readLink(n-1)))
	} else if val == rootWrite {
		// `r.next = r`: the root is about to change under its name.
		expr = g.spill(fn, val)
	}
	stored := expr
	for d := n - 1; d >= 0; d-- {
		if p.links[d].index == nil {
			expr = "$set(" + reads[d] + ", " + jsQuote(p.links[d].field) + ", " + expr
			if d > 0 || rootWrite != "self" {
				expr += g.writtenAs(sc, r, p.links[d].on)
			}
			expr += ")"
			continue
		}
		expr = "$setAt(" + reads[d] + ", " + keys[d] + ", " + expr + ", " + target
		if g.recordTypes && d == n-1 {
			t := targetType
			if r.Modifier == "=" {
				t = staticType(r.Value)
			}
			expr += ", " + g.writtenType(sc, r, t, hm.NonNullType{Type: ListOf(targetType)})
		}
		expr += ")"
	}
	fn.emit(rootWrite + " = " + expr + ";")
	return stored
}
