package dang

import (
	"context"
	"fmt"
	"strings"

	"github.com/vito/dang/v2/pkg/hm"
)

// Places. `&path`, for a path of stored fields and elements (`&draft`,
// `&d.filters.q`, `&counters[i]!.label`) rather than a function, is a
// Place[r, a]: where a write to path would go, as a value. Its root r is the
// path's first name (a local, a parameter, a top-level binding), or self for
// a bare field of self (`&draft` is `&self.draft`), and a the path's type.
// Nothing is written: the place's set returns a root with the path written,
// copy-on-write, as `root.path = value; root` would.
//
// A place is lowered to Dang (see placeTemplate): a Place whose get and set
// are nested functions of the root, built and checked like any others, so
// both backends run the same code.

// placeTemplate is what `&path` stands for, with PlaceRoot and PlaceValue
// standing for r and a, `__path` for path rooted at `__root`, and `__label`
// for the path as written.
const placeTemplate = `{
  let __get(root: PlaceRoot): PlaceValue { __path }
  let __set(root: PlaceRoot, value: PlaceValue): PlaceRoot {
    __path = value
    root
  }
  let __place: Place[PlaceRoot, PlaceValue]! = Place(__label)
  __place.get = &__get
  __place.set = &__set
  __place
}`

// fixedTypeNode is a type already known, for code the compiler writes.
type fixedTypeNode struct {
	t hm.Type
}

var _ TypeNode = fixedTypeNode{}

func (t fixedTypeNode) Infer(context.Context, hm.Env, hm.Fresher) (hm.Type, error) {
	return t.t, nil
}

func (t fixedTypeNode) ReferencedSymbols() []string { return nil }

// isPlacePath reports whether node is shaped like a place: a name, or a
// path of fields and elements from a name or self.
func isPlacePath(node Node) bool {
	switch pathLink(node).(type) {
	case *Symbol:
		return true
	case *Select, *Index:
		switch pathRoot(node).(type) {
		case *Symbol, *SelfKeyword:
			return true
		}
	}
	return false
}

// computedPlaceError explains `&shown` where a Place is expected and shown
// is a function: a computed member, a method, which has nothing to store
// into, so & of it is the function.
func computedPlaceError(ctx context.Context, f *FunctionRef, t hm.Type) error {
	want, _ := stripNonNull(expectedTypeOf(ctx, f))
	mod, ok := want.(*Type)
	if !ok || mod.Origin().Named != "Place" || !isPlacePath(f.Expr) {
		return nil
	}
	name := strings.TrimSpace(Format(f.Expr))
	return NewInferError(fmt.Errorf("&%s is the function %s, not a place: %s is computed (or a method), not a stored field, so there is nothing to write; bind a stored field instead", name, t, name), f)
}

// lowerPlace lowers `&operand`, whose type is a (not a function), to the
// Place it names, inferred in env.
func (f *FunctionRef) lowerPlace(ctx context.Context, env hm.Env, fresh hm.Fresher, a hm.Type) (hm.Type, error) {
	operand := f.Expr
	root := pathRoot(operand)
	selfRooted := false
	switch r := root.(type) {
	case *SelfKeyword:
		selfRooted = true
	case *Symbol:
		frame := resolveBinding(env, r.Name)
		self := selfTypeFrame(env)
		if frame != nil && self != nil && frame == self {
			selfRooted = true
		} else if _, bare := pathLink(operand).(*Symbol); bare {
			// `&x` of a local names no place in anything: the local
			// itself is the whole value.
			return nil, NewInferError(fmt.Errorf("& needs a function or a place, got %s: `%s` is a local, not a field; a place is a path from a value, like `&%s.field`, or a field of self, like `&field`", a, r.Name, r.Name), operand)
		}
	}

	// The same checks as a write to the path, made on the path as written.
	probe := &Reassignment{Target: operand, Modifier: "=", Loc: f.Loc}
	if _, bare := pathLink(operand).(*Symbol); !bare {
		if err := checkAssignmentPath(operand); err != nil {
			return nil, err
		}
		if err := probe.checkInterfaceFieldWrite(); err != nil {
			return nil, err
		}
		if err := checkStaticWrite(probe); err != nil {
			return nil, err
		}
		if err := checkPathLinks(env, operand); err != nil {
			return nil, err
		}
	}
	if err := checkSealedWrite(env, probe); err != nil {
		return nil, err
	}

	// An element is read as possibly null (out of range), but written as
	// what the list holds: the place holds that, and get asserts it.
	read := a
	if _, isIndex := pathLink(operand).(*Index); isIndex {
		markWrittenElements(operand)
		wctx := withAssignTarget(withWriteRoot(withAllowedFn(ctx, operand), operand), operand)
		wt, err := inferNodeWithoutAutoCall(wctx, env, fresh, operand)
		if err != nil {
			return nil, err
		}
		a = wt
	}
	assertRead := knownNullable(read) && !knownNullable(a)

	var rootType hm.Type
	if selfRooted {
		rootType = env.GetDynamicScopeType()
	} else {
		t, err := root.Infer(ctx, env, fresh)
		if err != nil {
			return nil, err
		}
		rootType = t
	}
	if rootType == nil {
		return nil, NewInferError(fmt.Errorf("& of %s: no self to root the place at", strings.TrimSpace(Format(operand))), operand)
	}

	label := strings.TrimSpace(Format(operand))
	parsed, err := Parse("<place>", []byte(placeTemplate))
	if err != nil {
		return nil, fmt.Errorf("place template: %w", err)
	}
	block, ok := parsed.(*FileBlock).Forms[0].(*Block)
	if !ok {
		return nil, fmt.Errorf("place template: got %T", parsed.(*FileBlock).Forms[0])
	}
	types := map[string]hm.Type{"PlaceRoot": rootType, "PlaceValue": a}
	// The path's indexes are evaluated once, where the place is made, into
	// locals of their own: the getter's and setter's parameters would
	// shadow names they use.
	var indexes []Node
	for node, more := operand, true; more; node, more = pathParent(node) {
		if ix, ok := pathLink(node).(*Index); ok {
			name := fmt.Sprintf("__index%d", len(indexes))
			indexes = append(indexes, &FieldDecl{
				Name:       &Symbol{Name: name, Loc: ix.Loc},
				Value:      ix.Index,
				Visibility: PrivateVisibility,
				Loc:        ix.Loc,
			})
		}
	}
	reroot := func() Node {
		n := 0
		return rerootPlace(operand, selfRooted, func() Node {
			s := &Symbol{Name: fmt.Sprintf("__index%d", n), AutoCall: true, Loc: f.Loc}
			n++
			return s
		})
	}
	getPath := func() Node {
		p := reroot()
		if assertRead {
			p = &NonNullAssert{Expr: p, Loc: f.Loc}
		}
		return p
	}
	for _, form := range block.Forms {
		substPlaceForm(form, types, getPath, reroot, label, f.Loc)
	}
	block.Forms = append(indexes, block.Forms...)
	f.lowered = block
	return block.Infer(ctx, env, fresh)
}

// rerootPlace copies the path of a place onto `root`: `d.filters.q`
// becomes `root.filters.q`, and `draft` (a field of self) `root.draft`.
// Each index, leaf first, is the local next names.
func rerootPlace(node Node, selfRooted bool, next func() Node) Node {
	switch n := node.(type) {
	case *Symbol:
		if selfRooted {
			return &Select{Receiver: &Symbol{Name: "root", AutoCall: true, Loc: n.Loc}, Field: n, AutoCall: true, Loc: n.Loc}
		}
		return &Symbol{Name: "root", AutoCall: true, Loc: n.Loc}
	case *SelfKeyword:
		return &Symbol{Name: "root", AutoCall: true, Loc: n.Loc}
	case *Select:
		return &Select{Receiver: rerootPlace(n.Receiver, selfRooted, next), Field: n.Field, AutoCall: true, Loc: n.Loc}
	case *Index:
		ix := next()
		return &Index{Receiver: rerootPlace(n.Receiver, selfRooted, next), Index: ix, AutoCall: true, Loc: n.Loc}
	case *NonNullAssert:
		return &NonNullAssert{Expr: rerootPlace(n.Expr, selfRooted, next), Loc: n.Loc}
	}
	return node
}

// substPlaceForm fills in a form of placeTemplate.
func substPlaceForm(form Node, types map[string]hm.Type, getPath, path func() Node, label string, loc *SourceLocation) {
	switch n := form.(type) {
	case *FieldDecl:
		n.Type_ = substPlaceType(n.Type_, types)
		switch v := n.Value.(type) {
		case *FunDecl:
			v.Ret = substPlaceType(v.Ret, types)
			for _, arg := range v.Args {
				arg.Type_ = substPlaceType(arg.Type_, types)
			}
			body := v.FunctionBase.Body.(*Block)
			for i, bf := range body.Forms {
				switch b := bf.(type) {
				case *Symbol:
					if b.Name == "__path" {
						body.Forms[i] = getPath()
					}
				case *Reassignment:
					if s, ok := b.Target.(*Symbol); ok && s.Name == "__path" {
						b.Target = path()
						b.Loc = loc
					}
				}
			}
		case *FunCall:
			// Place(__label)
			for i, arg := range v.Args {
				if s, ok := arg.Value.(*Symbol); ok && s.Name == "__label" {
					v.Args[i].Value = &String{Value: label, Loc: loc}
				}
			}
		}
	}
}

func substPlaceType(t TypeNode, types map[string]hm.Type) TypeNode {
	switch n := t.(type) {
	case *NamedTypeNode:
		if fixed, ok := types[n.Name]; ok && n.Base == nil {
			return fixedTypeNode{fixed}
		}
	case NonNullTypeNode:
		n.Elem = substPlaceType(n.Elem, types)
		return n
	case *AppliedTypeNode:
		for i, a := range n.Args {
			n.Args[i] = substPlaceType(a, types)
		}
	case FunTypeNode:
		n.Ret = substPlaceType(n.Ret, types)
		for _, arg := range n.Args {
			arg.Type_ = substPlaceType(arg.Type_, types)
		}
		return n
	}
	return t
}
