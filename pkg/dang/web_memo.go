package dang

import (
	"fmt"

	"github.com/vito/dang/v2/pkg/hm"
)

// File imports alias the exporting module's binding in JS. A sequential
// import has its own cell: a write replaces only that block's copy.
func declarationFrame(frame TypeScope, name string) TypeScope {
	if blockImportDecl(frame) != nil {
		return frame
	}
	return providerFrame(frame, name)
}

// providerFrame follows an unqualified import to its source, but not a
// function value stored with let f = &helper.
func providerFrame(frame TypeScope, name string) TypeScope {
	if frame != nil {
		if origin, ok := frame.LocalValueOrigin(name); ok && origin.IsUnqualifiedImport() && len(origin.ImportNames) == 1 {
			module, _ := frame.LocalNamedType(origin.ImportNames[0])
			if declared := importedModuleDeclarations(module); declared != nil {
				return declared
			}
		}
	}
	return frame
}

func memoSites(forms []Node) []Node {
	var sites []Node
	for _, form := range forms {
		form.Walk(func(n Node) bool {
			if callDirective(n) != nil {
				sites = append(sites, n)
			}
			return true
		})
	}
	return sites
}

// Check just the marked calls, after inference: the bodies of helpers may
// follow their callers. Use the JS backend's index of concrete declarations
// and stored fields, including file-local imports. No code generation here.
// With explicit sites, check only those (an editor focus or a new session
// entry) but look for writes and declarations in the whole program.
func checkMemoSites(files []*FileBlock, sites []Node) error {
	// An importing file can assign an unqualified imported function. In
	// the bundle that writes the very binding its declaring module calls.
	// Recheck imported marks too, now that we can see those assignments.
	checkAll := sites == nil
	imports := map[*dangModule]bool{}
	written := map[effTarget]bool{}
	var visit func(Node) bool
	visit = func(n Node) bool {
		if checkAll && callDirective(n) != nil {
			sites = append(sites, n)
		}
		switch x := n.(type) {
		case *ImportDecl:
			if m := x.dangMod; m != nil && !m.std && !imports[m] {
				imports[m] = true
				for _, f := range m.blocks {
					f.Walk(visit)
				}
			}
		case *Reassignment:
			if s, ok := x.Target.(*Symbol); ok {
				written[effTarget{x.writeFrame, s.Name}] = true
			}
		}
		return true
	}
	for _, f := range files {
		f.Walk(visit)
	}
	if len(sites) == 0 {
		return nil
	}
	g := newJSGen(JSOptions{})
	g.addModule("main", files)
	g.prelude = g.addModule("prelude", []*FileBlock{PreludeFile()})
	html := g.stdModule("HTML")
	if html == nil {
		return NewInferError(fmt.Errorf("@memoize requires an HTML view"), callDirective(sites[0]))
	}
	p := memoProof{
		jsGen:     g,
		htmlLib:   html,
		view:      html.decls["View"].node.(*InterfaceDecl).Inferred,
		element:   html.decls["Element"].node.(*ObjectDecl).Inferred,
		functions: map[effTarget]*jsDecl{},
		written:   written,
	}
	for _, m := range g.modules {
		// The emitter's moduleAssigns also includes locals. For this
		// proof declFunc must exclude only writes to the actual slot.
		m.assigned = map[string]bool{}
		for _, d := range m.order {
			if d.kind != jsDeclFunc {
				continue
			}
			f := declFunc(d)
			if f == nil || f.declFrame == nil {
				continue
			}
			slot := effTarget{f.declFrame, d.name}
			if written[slot] {
				if m == html {
					return NewInferError(fmt.Errorf("@memoize cannot rely on HTML: %s is reassigned", d.name), callDirective(sites[0]))
				}
				m.assigned[d.name] = true
				continue
			}
			p.functions[slot] = d
		}
	}
	for _, n := range sites {
		if err := p.site(n); err != nil {
			return NewInferError(fmt.Errorf("@memoize: %w", err), callDirective(n))
		}
	}
	return nil
}

func callDirective(n Node) *DirectiveApplication {
	switch n := n.(type) {
	case *FunCall:
		return n.CallDirective
	case *Select:
		return n.CallDirective
	}
	return nil
}

type memoProof struct {
	*jsGen
	htmlLib       *jsModule
	view, element *Type
	functions     map[effTarget]*jsDecl
	written       map[effTarget]bool
	// Visited, NOT individually proved. For these non-generic declarations
	// the defining file and receiver are fixed, independent of the caller.
	seen      map[*FunctionBase]bool
	dataTypes map[*Type]bool
}

// Prove the whole reachable graph at once. A back edge adds no work, but
// every outgoing edge still has to pass: any failure aborts the site. Keep
// both visited sets local to this walk and publish only the root builder.
func (p memoProof) site(n Node) error {
	p.seen = map[*FunctionBase]bool{}
	p.dataTypes = map[*Type]bool{}
	if decl := callDirective(n).Decl(); decl == nil || !decl.webMemo {
		return fmt.Errorf("expected the directive from Web")
	}
	result := staticType(n)
	t := namedType(result)
	if !isNonNull(result) || t == nil || (t.Origin() != p.view && t.Origin() != p.element) {
		return fmt.Errorf("expected a non-null HTML View or Element, got %s", result)
	}
	var sel *Select
	argc := 0
	switch c := n.(type) {
	case *FunCall:
		if c.BlockArg != nil || c.blockKey != "" || c.host != nil || c.implicit != nil {
			return fmt.Errorf("expected a direct call without a block")
		}
		argc = len(c.Args)
		var slot effTarget
		switch fun := c.Fun.(type) {
		case *Symbol:
			slot = effTarget{c.CallDirective.memoFrame, fun.Name}
			// An unwritten block binding still calls its provider. The
			// functions index separately excludes writes to that provider.
			if blockImportDecl(slot.frame) != nil && !p.written[slot] {
				slot.frame = providerFrame(slot.frame, slot.name)
			}
		case *Select:
			if scope, ok := baseType(fun.Receiver.GetInferredType()).(TypeScope); ok {
				slot = effTarget{importedModuleDeclarations(scope), fun.Field.Name}
			}
		}
		if d := p.functions[slot]; d != nil {
			if err := p.function(d.file, nil, d.name, declFunc(d), argc); err != nil {
				return err
			}
			c.CallDirective.memoBuilder = declFunc(d)
			return nil
		}
		sel, _ = c.Fun.(*Select)
	case *Select:
		sel = c
	}
	if sel != nil && !sel.NullableReceiver && sel.staticOwner == nil {
		recv := sel.Receiver.GetInferredType()
		if cls, ok := p.classForType(recv); ok && p.data(recv) {
			name := sel.Field.Name
			if f := cls.methods[name]; f != nil && cls.files[name] == nil {
				if err := p.function(cls.decl.file, cls, name, &f.FunctionBase, argc); err != nil {
					return err
				}
				callDirective(n).memoBuilder = &f.FunctionBase
				return nil
			}
		}
	}
	return fmt.Errorf("expected a fixed module function called directly or a method on concrete immutable data")
}

// The only values that can be supplied to the builder. No stored blocks,
// handles, open interfaces, local classes closing over their environment or
// abstract type parameters. A data argument is already evaluated: we don't
// call its constructor or assume purity of the methods it might have.
func (p *memoProof) data(t hm.Type) bool {
	if elem, ok := ListElem(baseType(t)); ok {
		return p.data(elem)
	}
	tt := namedType(t)
	if tt == nil || tt.Canonical != nil || len(tt.TypeParams()) != 0 {
		return false
	}
	if isPrimitiveScalar(tt) {
		return true
	}
	if p.dataTypes[tt] {
		return true
	}
	p.dataTypes[tt] = true
	c := p.classOfType(tt)
	if c == nil || c.decl.local || c.meta != nil || c.scalar || len(c.nested) != 0 || tt.ImplementsInterface(p.view) {
		return false
	}
	for _, f := range c.stored {
		if f.BlockField || !p.data(memberType(tt, f.Name.Name)) {
			return false
		}
	}
	return true
}

func (p *memoProof) function(file *jsFile, cls *jsClass, name string, f *FunctionBase, argc int) error {
	if f == nil || f.Inferred == nil || f.generic || f.BlockParam != nil || len(f.Directives) != 0 || f.Body == nil {
		return fmt.Errorf("%s isn't a fixed, non-generic Dang function", name)
	}
	if len(f.Args) != argc {
		return fmt.Errorf("pass all arguments of %s explicitly", name)
	}
	if p.seen[f] {
		return nil
	}
	p.seen[f] = true
	sc := newJSScope(nil)
	sc.class = cls
	for _, a := range f.Args {
		t := a.GetInferredType()
		if a.Value != nil || !p.data(t) {
			return fmt.Errorf("%s needs an immutable data parameter without a default: %s (%s)", name, a.Name.Name, t)
		}
		sc.bind(a.Name.Name, "")
	}
	if err := p.expr(p.newFn(nil, file, false), sc, f.Body); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

func (p *memoProof) sequence(fn *jsFn, sc *jsScope, nodes ...Node) error {
	for _, n := range nodes {
		if err := p.expr(fn, sc, n); err != nil {
			return err
		}
	}
	return nil
}

// Both operands (including any inserted conversions) must also pass expr.
func memoComparison(left, right Node) error {
	if isNullLiteral(left) || isNullLiteral(right) ||
		isPrimitiveScalar(namedType(comparedType(left))) && isPrimitiveScalar(namedType(comparedType(right))) {
		return nil
	}
	return fmt.Errorf("cannot prove non-primitive comparison is safe to reuse")
}

func (p *memoProof) branches(fn *jsFn, sc *jsScope, c *Case) error {
	if !c.NoOperand {
		if err := p.expr(fn, sc, c.Expr); err != nil {
			return err
		}
		if !p.data(comparedType(c.Expr)) {
			return fmt.Errorf("expected immutable data as case operand")
		}
	}
	for _, arm := range c.Clauses {
		inner := newJSScope(sc)
		switch {
		case arm.IsTypePattern():
			// A decoded pattern can materialize a value, not just bind it.
			if arm.decodedPatternType != nil || arm.byInstance || !p.data(arm.matchType) {
				return fmt.Errorf("cannot prove case pattern %s is safe to reuse", arm.patternSource())
			}
			if arm.Binding != "" {
				inner.bind(arm.Binding, "")
			}
		case !arm.IsElse:
			if err := p.expr(fn, sc, arm.Value); err != nil {
				return err
			}
			if !c.NoOperand {
				if err := memoComparison(c.Expr, arm.Value); err != nil {
					return err
				}
			}
		}
		if arm.resultAs != nil {
			return fmt.Errorf("cannot prove case result conversion is safe to reuse")
		}
		if err := p.expr(fn, inner, arm.Expr); err != nil {
			return err
		}
	}
	return nil
}

// Positive rules only. In particular, never walk through an unfamiliar
// expression assuming that evaluating its children is all that it does.
func (p *memoProof) expr(fn *jsFn, sc *jsScope, n Node) error {
	switch x := n.(type) {
	case *Grouped:
		return p.expr(fn, sc, x.Expr)
	case *TypeHint:
		return p.expr(fn, sc, x.Expr)
	case *Coerce:
		// Unlike planning the shape of a tag, skipping a builder must
		// account for every conversion it runs. Even when coerceAtRuntime
		// is false, materializePath can call a scalar's new, including
		// below any number of list or map boundaries.
		t := namedType(x.Target)
		for t != nil && t.isCollection() {
			elem, _ := collectionElem(t)
			t = namedType(elem)
		}
		if t != nil && t.Kind == ScalarKind && !isPrimitiveScalar(t) {
			return fmt.Errorf("conversion to %s may run a scalar constructor", t.Named)
		}
		if x.ConvertScalars || x.handoff != nil || coerceAtRuntime(x) {
			return fmt.Errorf("cannot prove conversion to %s is safe to reuse", x.Target)
		}
		return p.expr(fn, sc, x.Expr)
	case *Conditional:
		if x.thenAs != nil || x.elseAs != nil {
			return fmt.Errorf("cannot prove if result conversion is safe to reuse")
		}
		if err := p.expr(fn, sc, x.Condition); err != nil {
			return err
		}
		if err := p.expr(fn, newJSScope(sc), x.Then); err != nil {
			return err
		}
		if x.Else != nil {
			return p.expr(fn, newJSScope(sc), x.Else)
		}
		return nil
	case *Case:
		return p.branches(fn, sc, x)
	case *UnaryNegation:
		return p.expr(fn, sc, x.Expr)
	case *LogicalAnd:
		return p.sequence(fn, sc, x.Left, x.Right)
	case *LogicalOr:
		return p.sequence(fn, sc, x.Left, x.Right)
	case *Equality:
		if err := p.sequence(fn, sc, x.Left, x.Right); err != nil {
			return err
		}
		return memoComparison(x.Left, x.Right)
	case *Inequality:
		if err := p.sequence(fn, sc, x.Left, x.Right); err != nil {
			return err
		}
		return memoComparison(x.Left, x.Right)
	case *Emit:
		return fmt.Errorf("cannot reuse an emit")
	case *Block:
		return p.sequence(fn, sc, x.Forms...)
	case *String, *Boolean, *Int, *Float, *Null:
		return nil
	case *Template:
		if x.IsLiteralOnly() {
			return nil
		}
	case *List:
		return p.sequence(fn, sc, x.Elements...)
	case *SelfKeyword:
		if p.data(staticType(x)) {
			return nil
		}
	case *Symbol:
		// Enum literals of the tag library (e.g. input's CHECKBOX)
		// resolve by expected type, before ordinary name lookup.
		if x.enumValue != nil {
			if d := p.declOfType(x.enumValue); d != nil && d.mod == p.htmlLib {
				return nil
			}
		}
		ref := p.resolveSymbol(fn, sc, x)
		if x.enumValue == nil && (ref.kind == refLocal || ref.kind == refMember && ref.class.isStored(x.Name)) {
			return nil
		}
		return fmt.Errorf("cannot prove the read of %s is stable", x.Name)
	case *Select:
		if c, ok := p.classForType(staticType(x.Receiver)); ok && c.isStored(x.Field.Name) && x.staticOwner == nil {
			return p.expr(fn, sc, x.Receiver)
		}
		return fmt.Errorf("%s isn't a stored data field", x.Field.Name)
	case *FunCall:
		return p.call(fn, sc, x)
	}
	if loc := n.GetSourceLocation(); loc != nil {
		return fmt.Errorf("cannot prove the expression at %s:%d:%d is safe to reuse", loc.Filename, loc.Line, loc.Column)
	}
	return fmt.Errorf("cannot prove this expression is safe to reuse")
}

func (p *memoProof) call(fn *jsFn, sc *jsScope, c *FunCall) error {
	if c.host != nil || c.implicit != nil || c.blockKey != "" {
		return fmt.Errorf("cannot reuse a host call, query or block parameter")
	}
	for _, a := range c.Args {
		if err := p.expr(fn, sc, a.Value); err != nil {
			return err
		}
	}
	b := c.BlockArg
	d := p.calledDecl(fn, sc, c)
	switch {
	case d != nil && (d == p.htmlLib.decls["text"] || d == p.htmlLib.decls["raw"]) && declFunc(d) != nil && b == nil:
		// HTML's two leaf constructors. Raw still has to be parsed.
		return nil
	case d != nil && p.isTag(d):
		// Only the standard library's tag constructors. A message value
		// is evaluated now, never an unknown decoder or children function.
		if b == nil {
			return nil
		}
		if !makesViews(b) {
			return fmt.Errorf("unsupported children of %s", d.name)
		}
	case d != nil && d.kind == jsDeclFunc && b == nil:
		return p.function(d.file, nil, d.name, declFunc(d), len(c.Args))
	default:
		s, ok := c.Fun.(*Select)
		if !ok {
			if sym, ok := c.Fun.(*Symbol); ok {
				return fmt.Errorf("cannot prove call to %s is safe to reuse", sym.Name)
			}
			return fmt.Errorf("indirect call")
		}
		t := staticType(s.Receiver)
		_, list := ListElem(baseType(t))
		def, builtin := p.builtinMethod(t, s.Field.Name)
		if !list || !builtin || def.Name != "map" || b == nil || len(c.Args) != 0 || b.ImplicitUnderscore {
			return fmt.Errorf("cannot prove call to %s is safe to reuse", s.Field.Name)
		}
		if err := p.expr(fn, sc, s.Receiver); err != nil {
			return err
		}
	}
	inner := newJSScope(sc)
	for _, a := range b.Args {
		inner.bind(a.Name.Name, "")
	}
	return p.expr(fn, inner, b.BodyNode)
}
