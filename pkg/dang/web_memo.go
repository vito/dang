package dang

import (
	"fmt"

	"github.com/vito/dang/v2/pkg/hm"
)

// Check just the marked calls, after inference: the bodies of helpers may
// follow their callers. Use the JS backend's index of concrete declarations
// and stored fields, including file-local imports. No code generation here.
func checkMemoCalls(files []*FileBlock) error {
	var sites []Node
	for _, f := range files {
		f.Walk(func(n Node) bool {
			if callDirective(n) != nil {
				sites = append(sites, n)
			}
			return true
		})
	}
	if len(sites) == 0 {
		return nil
	}
	g := newJSGen(JSOptions{})
	g.addModule("main", files)
	g.prelude = g.addModule("prelude", []*FileBlock{PreludeFile()})
	p := memoProof{jsGen: g, functions: map[*Effect]*jsDecl{}, seen: map[*FunctionBase]bool{}}
	for _, m := range g.modules {
		for _, d := range m.order {
			if d.kind == jsDeclFunc {
				if f := declFunc(d); f != nil && f.effects != nil {
					// The signature carries its declaration's token through
					// instantiation. Its effect *summary* proves nothing here.
					p.functions[f.effects.latent] = d
				}
			}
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
	functions map[*Effect]*jsDecl
	seen      map[*FunctionBase]bool // false while checking, true when proved
}

func (p *memoProof) site(n Node) error {
	result := staticType(n)
	t := namedType(result)
	html := p.stdModule("HTML")
	if !isNonNull(result) || t == nil || html == nil || (t.Origin() != html.decls["View"].node.(*InterfaceDecl).Inferred && t.Origin() != html.decls["Element"].node.(*ObjectDecl).Inferred) {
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
		if d := p.functions[effectOf(c.Fun.GetInferredType())]; d != nil {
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
		if cls, ok := p.classForType(recv); ok && p.data(recv, 0) {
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
	return fmt.Errorf("expected a fixed module function or a method on concrete immutable data")
}

// The only values that can be supplied to the builder. No stored blocks,
// handles, open interfaces, local classes closing over their environment or
// abstract type parameters. A data argument is already evaluated: we don't
// call its constructor or assume purity of the methods it might have.
func (p *memoProof) data(t hm.Type, depth int) bool {
	if depth > 16 {
		return false
	}
	if elem, ok := ListElem(baseType(t)); ok {
		return p.data(elem, depth+1)
	}
	tt := namedType(t)
	if tt == nil || len(tt.TypeParams()) != 0 {
		return false
	}
	if isPrimitiveScalar(tt) {
		return true
	}
	c := p.classOfType(tt)
	if c == nil || c.decl.local || c.meta != nil || c.scalar || len(c.nested) != 0 {
		return false
	}
	for _, f := range c.stored {
		if f.BlockField || !p.data(memberType(tt, f.Name.Name), depth+1) {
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
	if proved, seen := p.seen[f]; seen {
		if !proved {
			return fmt.Errorf("recursive call to %s", name)
		}
		return nil
	}
	p.seen[f] = false
	sc := newJSScope(nil)
	sc.class = cls
	for _, a := range f.Args {
		t := a.GetInferredType()
		if a.Value != nil || !p.data(t, 0) {
			return fmt.Errorf("%s needs an immutable data parameter without a default: %s (%s)", name, a.Name.Name, t)
		}
		sc.bind(a.Name.Name, "")
	}
	if err := p.expr(p.newFn(nil, file, false), sc, f.Body); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	p.seen[f] = true
	return nil
}

// Positive rules only. In particular, never walk through an unfamiliar
// expression assuming that evaluating its children is all that it does.
func (p *memoProof) expr(fn *jsFn, sc *jsScope, n Node) error {
	n = uncoercedView(n)
	switch x := n.(type) {
	case *Block:
		for _, part := range x.Forms {
			if err := p.expr(fn, sc, part); err != nil {
				return err
			}
		}
		return nil
	case *String, *Boolean, *Int, *Float, *Null:
		return nil
	case *Template:
		if x.IsLiteralOnly() {
			return nil
		}
	case *List:
		for _, elem := range x.Elements {
			if err := p.expr(fn, sc, elem); err != nil {
				return err
			}
		}
		return nil
	case *Symbol:
		ref := p.resolve(fn, sc, x.Name)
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
	return fmt.Errorf("cannot prove this expression is safe to reuse (%T)", n)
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
