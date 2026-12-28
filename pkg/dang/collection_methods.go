package dang

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/vito/dang/v2/pkg/hm"
)

// List's and Map's methods are declared in Dang, in prelude/collections, as any
// generic type's are, and those declarations are all that says what a method
// takes and gives back: the checker, the reference, completion and hover read
// them. Their bodies are Go (listNatives and mapNatives), where the declaration
// has `{ native }`.
//
// `native` means that only here. It isn't bound anywhere, so a program that
// writes it gets the error any unknown name does.

// nativeBody is the body in Go of a method declared in Dang. It gives no types:
// they are the declaration's. What it relies on the declaration for, it says,
// for bindNatives to hold the two to each other.
type nativeBody struct {
	// params are the names impl reads its arguments by, as declared, in order.
	params []string
	// block is how many values impl calls its block with, or 0 if it takes no
	// block.
	block int
	// discardsBlock says that impl throws its block's result away (see
	// BuiltinDef.DiscardsBlock).
	discardsBlock bool
	impl          func(ctx context.Context, self Value, args Args) (Value, error)
}

// natives are the bodies of a type's methods by name.
type natives map[string]nativeBody

const (
	// nativeBodyName is what a declaration with a body in Go has for one.
	nativeBodyName = "native"
	// nativeBlockName is what tools show a builtin's block as. A builtin's
	// block can't be passed by name.
	nativeBlockName = "block"
)

var (
	collectionsOnce sync.Once
	collectionsErr  error
)

// loadCollections declares List's and Map's methods, once. Whatever reads a
// type's builtin methods calls it first.
//
// It is apart from loadPrelude, which checks code that uses these methods, and
// needs only the types the Go-built Prelude has. So it must not infer a body.
func loadCollections() {
	collectionsOnce.Do(func() {
		collections := []struct {
			t      *Type
			file   string
			bodies natives
		}{
			{ListTypeModule, "prelude/collections/list.dang", listNatives()},
			{MapTypeModule, "prelude/collections/map.dang", mapNatives()},
		}
		declared := make([]*nativeType, len(collections))
		errs := make([]error, len(collections))
		var wg sync.WaitGroup
		for i, c := range collections {
			wg.Go(func() {
				src, err := preludeFS.ReadFile(c.file)
				if err == nil {
					declared[i], err = bindNatives(c.t, c.file, src, c.bodies)
				}
				errs[i] = err
			})
		}
		wg.Wait()
		if collectionsErr = errors.Join(errs...); collectionsErr != nil {
			return
		}
		for i, c := range collections {
			c.t.SetTypeDocString(declared[i].doc)
			for _, def := range declared[i].methods {
				Register(def)
				registerMethodType(def)
			}
		}
	})
	if collectionsErr != nil {
		// As for the rest of the prelude, the interpreter is broken.
		panic(fmt.Errorf("prelude: %w", collectionsErr))
	}
}

// nativeType is what a type made in Go is declared to have in Dang.
type nativeType struct {
	doc     string
	methods []BuiltinDef
}

// bindNatives reads src, which declares the methods of t, a generic type made
// in Go, with the bodies given. It is an error for a method to lack a body, or a
// body a method, for one to be declared twice, and for a body to expect other
// parameters than its method declares.
func bindNatives(t *Type, file string, src []byte, bodies natives) (*nativeType, error) {
	parsed, err := ParseWithRecovery(file, src, GlobalStore("filePath", file))
	if err != nil {
		return nil, fmt.Errorf("parsing %s: %w", file, err)
	}
	b := &nativeBinder{
		t:      t,
		env:    &OverlayTypeScope{primary: NewType("collections", ObjectKind), lexical: Prelude},
		fresh:  hm.NewSimpleFresher(),
		bodies: bodies,
		seen:   map[string]bool{},
	}
	ctx := context.Background()
	declared := false
	for _, form := range parsed.(*FileBlock).Forms {
		switch d := form.(type) {
		case *ObjectDecl:
			if declared {
				b.fail(d, "%s is declared twice", t.Named)
				continue
			}
			declared = true
			b.typeDecl(ctx, d)
		case *ExtendDecl:
			b.extension(ctx, d)
		default:
			b.fail(form, "only %s and its extensions can be declared here", t.Named)
		}
	}
	if !declared {
		b.errs = append(b.errs, fmt.Errorf("%s: type %s is not declared", file, t.Named))
	}
	for _, name := range slices.Sorted(maps.Keys(bodies)) {
		if !b.seen[name] {
			b.errs = append(b.errs, fmt.Errorf("%s: %s.%s has a body in Go but isn't declared", file, t.Named, name))
		}
	}
	return &b.out, errors.Join(b.errs...)
}

type nativeBinder struct {
	t      *Type
	env    TypeScope
	fresh  hm.Fresher
	bodies natives
	seen   map[string]bool
	out    nativeType
	errs   []error
}

func (b *nativeBinder) fail(at SourceLocatable, format string, args ...any) {
	err := fmt.Errorf(format, args...)
	if loc := at.GetSourceLocation(); loc != nil {
		err = fmt.Errorf("%s:%d: %w", loc.Filename, loc.Line, err)
	}
	b.errs = append(b.errs, err)
}

// typeDecl reads the type's own declaration. Its header repeats what
// newCollectionType made, which types were built with before this is read.
func (b *nativeBinder) typeDecl(ctx context.Context, d *ObjectDecl) {
	made := &TypeParam{Name: writtenName(b.t.typeParams[0]), Variance: hm.VarianceAt(b.t.variances, 0)}
	made.Marked = made.Variance != hm.Invariant
	header := d.Name.Name + formatTypeParams(d.TypeParams)
	if want := b.t.Named + formatTypeParams([]*TypeParam{made}); header != want || len(d.Implements) > 0 || len(d.Directives) > 0 {
		b.fail(d, "type %s must be declared as it is made in Go, `type %s`", header, want)
	}
	b.out.doc = unwrapDoc(d.DocString)
	b.members(ctx, d.Value.Forms, paramRequirement{})
}

// extension reads an extension, `extend type List[a: Ordered!]`, whose methods
// only the instances it says have.
func (b *nativeBinder) extension(ctx context.Context, d *ExtendDecl) {
	if d.Name.Name != b.t.Named {
		b.fail(d, "only %s can be extended here, not %s", b.t.Named, d.Name.Name)
		return
	}
	x := &typeExtension{decl: d, origin: b.t, env: b.env, receiver: b.t.selfInstance(), frame: b.t}
	l := &extensionLinker{fresh: b.fresh, errs: &InferenceErrors{}}
	if err := l.resolveList(ctx, d, x); err != nil {
		b.fail(d, "%w", err)
		return
	}
	var requires paramRequirement
	if x.conditional() {
		if x.params == nil {
			b.fail(d, "a native method is for all of %s's instances or for those of a bounded parameter, not for %s", b.t.Named, d.header())
			return
		}
		requires = x.params[0]
	}
	b.members(ctx, d.Value.Forms, requires)
}

func (b *nativeBinder) members(ctx context.Context, forms []Node, requires paramRequirement) {
	for _, form := range forms {
		field, ok := form.(*FieldDecl)
		if !ok || field.funDecl() == nil {
			b.fail(form, "only methods can be declared here")
			continue
		}
		name := field.Name.Name
		if b.seen[name] {
			b.fail(field, "%s.%s is declared twice", b.t.Named, name)
			continue
		}
		b.seen[name] = true
		def, err := b.method(ctx, field)
		if err != nil {
			b.fail(field, "%s.%s: %w", b.t.Named, name, err)
			continue
		}
		def.requires = requires
		b.out.methods = append(b.out.methods, def)
	}
}

// method reads the declaration of a method and checks it against its body.
func (b *nativeBinder) method(ctx context.Context, field *FieldDecl) (BuiltinDef, error) {
	name, fn := field.Name.Name, field.funDecl()
	def := BuiltinDef{Name: name, IsMethod: true, ReceiverType: b.t, Doc: unwrapDoc(field.DocString)}
	if !isNativeBody(fn.FunctionBase.Body) {
		return def, fmt.Errorf("its body must be { %s }", nativeBodyName)
	}
	if err := checkNativeForm(field, fn); err != nil {
		return def, err
	}
	var ok bool
	if def.Example, ok = ExampleDirective(field.Directives); !ok || len(field.Directives) > 1 {
		return def, errors.New("it needs an @example, and no other directive")
	}

	// The signature is resolved as any method's is, with the type's parameter
	// standing for the variable each instance puts its argument in place of. An
	// instance an extension is for has a non-null argument already, so there is
	// no `!` to add to what the signature writes.
	ctx = withDeclaredParams(ctx, b.t.Named,
		[]*TypeParam{{Name: writtenName(b.t.typeParams[0])}}, b.t.typeParams,
		func(int) bool { return false })
	fn.Named = name
	sig, err := fn.declareFunctionSignature(fn.withTypeParams(ctx), b.env, b.fresh, fn.Ret, name)
	if err != nil {
		return def, err
	}
	def.ReturnType = sig.ReturnType()
	written := []hm.Type{sig.Arg(), def.ReturnType}
	if def.BlockType = sig.Block(); def.BlockType != nil {
		written = append(written, def.BlockType)
	}
	if err := checkTypeParams(name, fn.TypeParams, written...); err != nil {
		return def, err
	}
	for _, arg := range fn.Args {
		param := ParamDef{Name: arg.Name.Name, Type: arg.GetInferredType()}
		if arg.Value != nil {
			if param.DefaultValue, err = nativeDefault(ctx, arg.Value, param.Type); err != nil {
				return def, fmt.Errorf("%s: %w", param.Name, err)
			}
		}
		def.ParamTypes = append(def.ParamTypes, param)
	}

	body, ok := b.bodies[name]
	if !ok {
		return def, errors.New("it has no body in Go")
	}
	if err := body.fits(def); err != nil {
		return def, err
	}
	def.Impl, def.DiscardsBlock = body.impl, body.discardsBlock
	return def, nil
}

// fits checks what the body expects to be called with against what def
// declares.
func (n nativeBody) fits(def BuiltinDef) error {
	params := make([]string, len(def.ParamTypes))
	for i, p := range def.ParamTypes {
		params[i] = p.Name
	}
	if !slices.Equal(params, n.params) {
		return fmt.Errorf("it declares the parameters (%s), but its body in Go reads (%s)",
			strings.Join(params, ", "), strings.Join(n.params, ", "))
	}
	block := 0
	if def.BlockType != nil {
		if block = len(def.BlockType.Arg().(*RecordType).Fields); block == 0 {
			return errors.New("its block must take a value")
		}
	}
	if block != n.block {
		return fmt.Errorf("its block takes %s, but its body in Go passes %d", plural(block, "value"), n.block)
	}
	if n.discardsBlock && block == 0 {
		return errors.New("its body in Go discards the result of a block it doesn't take")
	}
	return nil
}

// isNativeBody reports whether body is `{ native }`.
func isNativeBody(body Node) bool {
	block, ok := body.(*Block)
	if !ok || len(block.Forms) != 1 {
		return false
	}
	sym, ok := block.Forms[0].(*Symbol)
	return ok && sym.Name == nativeBodyName
}

// checkNativeForm reports what field, declaring fn, says that a BuiltinDef has
// no place for, rather than leave it out.
func checkNativeForm(field *FieldDecl, fn *FunDecl) error {
	switch {
	case field.Visibility != PublicVisibility:
		return errors.New("a native method can't be private")
	case fn.Emits != nil:
		return errors.New("a native method can't emit")
	case fn.BlockParam != nil && fn.BlockParam.Name.Name != nativeBlockName:
		return fmt.Errorf("its block is &%s, but tools show a native method's as &%s", fn.BlockParam.Name.Name, nativeBlockName)
	case fn.blockOptional():
		return errors.New("a native method's block can't have a default")
	}
	for _, arg := range fn.Args {
		if arg.IsBlockParam || arg.DocString != "" || len(arg.Directives) > 0 {
			return fmt.Errorf("%s: a native method's parameter has only a name, a type and a default", arg.Name.Name)
		}
	}
	return nil
}

// nativeDefault evaluates a parameter's default, which must be a literal of the
// parameter's type t.
func nativeDefault(ctx context.Context, node Node, t hm.Type) (Value, error) {
	_, isNull := node.(*Null)
	if _, isConstant := node.(Constant); !isConstant && !isNull {
		return nil, errors.New("a native method's default must be a literal")
	}
	v, err := EvalNode(ctx, nil, node)
	if err != nil {
		return nil, err
	}
	if _, err := hm.Assignable(v.Type(), t); err != nil {
		return nil, fmt.Errorf("its default: %w", err)
	}
	return v, nil
}

// unwrapDoc joins the lines a doc is wrapped at in the source: a builtin's is
// one paragraph.
func unwrapDoc(doc string) string { return strings.Join(strings.Fields(doc), " ") }
