package dang

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/vito/dang/v2/pkg/hm"
)

type FieldDecl struct {
	InferredTypeHolder
	Name         *Symbol
	Type_        TypeNode
	Value        Node
	Visibility   Visibility
	Directives   []*DirectiveApplication
	DocString    string
	IsBlockParam bool // True if this is a block parameter (prefixed with &)
	// BlockField marks a block field, an object type's field declared like a
	// block parameter (`&decode(e: Event!): m`): it holds a callback. It is
	// one of the implicit constructor too, so IsBlockParam is set as well.
	BlockField bool
	Loc        *SourceLocation

	// TypeParams is an interface member header's explicit type parameter
	// list, `sortBy[a, k: Ordered](...): [a]!`. A field with a function
	// value keeps its list on the FunDecl instead.
	TypeParams []*TypeParam

	// A type inferred from context: a record field's, from the input the
	// record is written for (see ObjectLiteral.expectedInput).
	ContextInferredType hm.Type

	// defaultType is the inferred type of Value, when the field has both a
	// type and a value: for a function's parameter, its default's type.
	defaultType hm.Type

	// weakVars maps the type variables of a binding's type to their weak
	// counterparts, whose cells weakCells keeps alive (see weaken).
	weakVars  hm.Subs
	weakCells []*hm.WeakCell
	// fieldOf is the type a field, or a parameter of its new(), is
	// declared by: each instance of a generic one reads the binding's
	// type for its own arguments (see ObjectDecl.markFields).
	fieldOf *Type
	// declaredType is the (weakened) type a declaration pass gave a field
	// without an annotation, or a constructor parameter. Infer keeps the
	// former and checks that the latter still means the same thing.
	declaredType hm.Type
	// annotated is the type Infer resolved the field's annotation to, set
	// before its value is inferred: what its name stays bound to if the
	// value fails to type-check (assignFallbackType).
	annotated hm.Type
	// recordHint is, for a field of a record literal written without a
	// type, the type the expected record gives its field of this name (see
	// ObjectLiteral.Infer): the field takes it when its value fits.
	recordHint hm.Type

	// rebind is set during inference when the declaration replaces a binding
	// already in its own frame: an unqualified import of the same name, or,
	// in an interactive session, the same name declared by an earlier entry.
	// Evaluation must then bind over the existing value, as inference
	// resolved the name.
	rebind bool

	// home is, for a member an extension adds, as the type's constructor has
	// it (see extensionMembers.bodyForms), the scope of the extension's file:
	// the member is created there, whatever scope the type's body has.
	home ValueScope
}

// noteImportShadow records whether this declaration shadows an unqualified
// import bound in env's own frame (see rebind).
func (s *FieldDecl) noteImportShadow(env hm.Env) {
	e, ok := env.(TypeScope)
	if !ok {
		return
	}
	if _, defined := e.LocalSchemeOf(s.Name.Name); defined && localValueBindingIsUnqualifiedImport(e, s.Name.Name) {
		s.rebind = true
	}
}

var _ Node = (*FieldDecl)(nil)
var _ Evaluator = (*FieldDecl)(nil)
var _ Hoister = (*FieldDecl)(nil)

func (s *FieldDecl) DeclaredSymbols() []string {
	return []string{s.Name.Name} // Field declarations declare their name
}

func (s *FieldDecl) ReferencedSymbols() []string {
	var symbols []string
	if s.Value != nil {
		symbols = append(symbols, s.Value.ReferencedSymbols()...)
	}
	if s.Type_ != nil {
		symbols = append(symbols, s.Type_.ReferencedSymbols()...)
	}
	for _, directive := range s.Directives {
		symbols = append(symbols, directive.ReferencedSymbols()...)
	}
	return symbols
}

func (s *FieldDecl) Body() hm.Expression {
	// TODO(vito): return Value? unclear how Body is used
	return s
}

func (s *FieldDecl) GetSourceLocation() *SourceLocation { return s.Loc }

// funDecl returns the function this field declares, if any, looking through
// the Coerce inference wraps it in.
func (s *FieldDecl) funDecl() *FunDecl {
	value := s.Value
	for {
		c, ok := value.(*Coerce)
		if !ok {
			break
		}
		value = c.Expr
	}
	fd, _ := value.(*FunDecl)
	return fd
}

// uncoerced looks through the Coerce inference wraps a value in.
func uncoerced(n Node) Node {
	for {
		c, ok := n.(*Coerce)
		if !ok {
			return n
		}
		n = c.Expr
	}
}

// withTypeParams brings the declared type parameters of the function s
// declares, if any, into scope for its annotation, which is the function's
// signature: the FunDecl's, or a member header's own.
func (s *FieldDecl) withTypeParams(ctx context.Context) context.Context {
	if fd := s.funDecl(); fd != nil {
		return withTypeParams(ctx, fd.TypeParams)
	}
	return withTypeParams(ctx, s.TypeParams)
}

// checkHeaderTypeParams checks a member header's type parameter list
// against its signature t, as checkTypeParams does a function's.
func (s *FieldDecl) checkHeaderTypeParams(t hm.Type) error {
	if s.funDecl() != nil || len(s.TypeParams) == 0 {
		return nil
	}
	return checkTypeParams(s.Name.Name, s.TypeParams, t)
}

func (s *FieldDecl) Hoist(ctx context.Context, env hm.Env, fresh hm.Fresher, pass int) error {
	s.noteImportShadow(env)
	// If the field value is a hoister (e.g. wraps a FunDecl), delegate while
	// preserving the field's name and metadata. This is the signature boundary:
	// function bodies are not inferred, but callers can see the function type.
	if funDecl, ok := s.Value.(*FunDecl); ok {
		if funDecl.Named == "" {
			funDecl.Named = s.Name.Name
		}
		if err := funDecl.Hoist(ctx, env, fresh, pass); err != nil {
			return err
		}
		if pass == 0 {
			s.SetInferredType(funDecl.Inferred)
			if e, ok := env.(TypeScope); ok {
				e.SetVisibility(s.Name.Name, s.Visibility)
				if s.DocString != "" {
					e.SetDocString(s.Name.Name, s.DocString)
				}
				directives := s.Directives
				if len(directives) == 0 {
					directives = funDecl.Directives
				}
				if len(directives) > 0 {
					e.SetDirectives(s.Name.Name, directives)
				}
			}
		}
		return nil
	}
	// A block initializer may itself implement Hoister, but the names in
	// that block are not the field's signature. Leave it to body inference.

	// For non-function fields, register the type during pass 0 so that
	// sibling declarations (e.g. method default-value expressions) can
	// reference it before full inference runs. This mirrors the declaration
	// pass for function signatures.
	//
	// The type is determined from the explicit annotation if present,
	// otherwise from the value if it implements Constant (literals whose
	// type is known without consulting the environment). Computed values are
	// intentionally not inferred at the hoist boundary.
	if pass == 0 {
		fieldType, err := s.signatureType(ctx, env, fresh, false)
		if err != nil {
			return err
		}
		if fieldType != nil {
			env.Add(s.Name.Name, hm.NewScheme(nil, fieldType))
			s.SetInferredType(fieldType)
			if e, ok := env.(TypeScope); ok {
				e.SetVisibility(s.Name.Name, s.Visibility)
				if s.DocString != "" {
					e.SetDocString(s.Name.Name, s.DocString)
				}
				if len(s.Directives) > 0 {
					e.SetDirectives(s.Name.Name, s.Directives)
				}
			}
		}
	}

	return nil
}

// weaken makes the flexible type variables of a binding's type weak: a
// binding can be written, so its type is one type, which its uses pin down
// (see hm.NewWeakVar), not a type for each use. `let xs = []; xs += [1];
// xs += ["s"]` is then an error, as is reading `xs` as a `[String!]!` after
// the first write. The same variable is weakened the same way each time,
// so hoisting and inference agree. A function declared here isn't a binding
// in this sense (its variables are its generic parameters), but a function
// value held in one is: `let g = &id` holds one instantiation of id, since
// `g = &intOnly` could replace it.
func (s *FieldDecl) weaken(ctx context.Context, t hm.Type) hm.Type {
	if t == nil || s.funDecl() != nil {
		return t
	}
	if _, isFn := s.Value.(*FunDecl); isFn {
		return t
	}
	if s.weakVars == nil {
		s.weakVars = hm.NewSubs()
	}
	t = weakenVars(ctx, t, s.weakVars, &s.weakCells, s.fieldTypeParams())
	// Weak variables of other bindings, now part of this one's type, live
	// as long as it does too.
	s.weakCells = append(s.weakCells, hm.WeakCells(t)...)
	return t
}

// fieldTypeParams returns the parameters of the generic type s is a field
// of, or nil: each of its instances reads the field's type for its own
// arguments (see hm.WeakCell.ReadPerInstance).
func (s *FieldDecl) fieldTypeParams() hm.TypeVarSet {
	if s.fieldOf == nil || len(s.fieldOf.typeParams) == 0 {
		return nil
	}
	return hm.NewTypeVarSet(s.fieldOf.typeParams...)
}

// markFields marks the type's fields, and the parameters of its new(), as
// object's (see FieldDecl.fieldOf): bindings whose types every instance
// shares, unlike the locals of its methods.
func (c *ObjectDecl) markFields(object *Type) {
	for _, form := range c.bodyFormsWithoutNew() {
		if field, ok := form.(*FieldDecl); ok {
			field.fieldOf = object
		}
	}
	if newDecl := c.findNewConstructor(); newDecl != nil {
		for _, arg := range newDecl.Args {
			arg.fieldOf = object
		}
	}
}

// weakenVars makes t's flexible variables weak, reusing (and adding to) the
// ones vars already maps them to, and appends the new ones' cells to cells.
// The weak variables may hold the enclosing generic functions' own
// variables, but no other function's. perInstance are the ones among them
// that the binding's type is read with other types in place of (see
// FieldDecl.fieldTypeParams), or nil.
func weakenVars(ctx context.Context, t hm.Type, vars hm.Subs, cells *[]*hm.WeakCell, perInstance hm.TypeVarSet) hm.Type {
	scope := weakScope(ctx)
	var opened hm.Subs
	for tv := range t.FreeTypeVar() {
		if tv.IsRigid() || (tv.IsWeak() && !tv.IsOpenWeak()) {
			continue
		}
		if _, ok := vars[tv]; ok {
			continue
		}
		w, cell := hm.NewWeakVar(tv, scope)
		cell.ReadPerInstance(perInstance)
		vars[tv] = w
		*cells = append(*cells, cell)
		if tv.IsWeak() {
			// An expression's open variable (an empty literal's element
			// type) is now this binding's, in its scope: the expression
			// takes on whatever the binding's variable is bound to.
			if opened == nil {
				opened = hm.NewSubs()
			}
			opened.Add(tv, w)
		}
	}
	if len(opened) > 0 {
		// Each w is unbound and mentions no rigid variable, so this can't
		// fail; if it somehow did, the expression just stays unrefined.
		_ = hm.CommitWeak(opened)
	}
	if len(vars) == 0 {
		return t
	}
	return t.Apply(vars).(hm.Type)
}

// weakScope returns the rigid variables a weak variable made here may be
// bound to mention: the enclosing generic functions' own (see
// hm.NewWeakVar), whether or not their letters still name them there (see
// rigidVars).
func weakScope(ctx context.Context) hm.TypeVarSet {
	var scope hm.TypeVarSet
	for _, rv := range rigidVars(ctx) {
		if scope == nil {
			scope = hm.NewTypeVarSet()
		}
		scope.Add(rv.tv)
	}
	return scope
}

type paramDeclKey struct{}

// withParamDecl marks ctx as inferring a parameter's declaration (or not):
// parameters' type variables are their function's generic ones, never weak.
func withParamDecl(ctx context.Context, param bool) context.Context {
	if inParamDecl(ctx) == param {
		return ctx
	}
	return context.WithValue(ctx, paramDeclKey{}, param)
}

func inParamDecl(ctx context.Context) bool {
	p, _ := ctx.Value(paramDeclKey{}).(bool)
	return p
}

// isInterfaceField reports whether fields declared in env are an
// interface's.
func isInterfaceField(env hm.Env) bool {
	frame, ok := envFrame(env).(*Type)
	return ok && frame.Kind == InterfaceKind
}

func (s *FieldDecl) signatureType(ctx context.Context, env hm.Env, fresh hm.Fresher, allowComputed bool) (hm.Type, error) {
	t, err := s.unweakenedSignatureType(withParamDecl(ctx, false), env, fresh, allowComputed)
	if err != nil || t == nil || inParamDecl(ctx) || isInterfaceField(env) {
		return t, err
	}
	t = s.weaken(ctx, t)
	if s.Type_ == nil {
		// Inferring the value again would give its unknown parts new
		// variables: Infer reuses these instead (see declaredType).
		s.declaredType = t
	}
	keepWeakCells(env, s)
	return t, nil
}

// keepWeakCells keeps s's weak cells alive as long as the frame binding it,
// whose types mention them: the syntax may be dropped first, as a REPL
// entry's is.
func keepWeakCells(env hm.Env, s *FieldDecl) {
	frame, ok := envFrame(env).(*Type)
	if !ok {
		return
	}
	frame.keepWeakCells(s)
}

func (frame *Type) keepWeakCells(s *FieldDecl) {
	if len(s.weakCells) == 0 {
		return
	}
	if frame.weakDecls == nil {
		frame.weakDecls = map[*FieldDecl]struct{}{}
	}
	frame.weakDecls[s] = struct{}{}
}

func (s *FieldDecl) unweakenedSignatureType(ctx context.Context, env hm.Env, fresh hm.Fresher, allowComputed bool) (hm.Type, error) {
	if s.Type_ != nil {
		return s.inferAnnotation(ctx, env, fresh)
	}
	if constant, ok := s.Value.(Constant); ok {
		return constant.ConstantType(), nil
	}
	if s.Value == nil {
		if allowComputed {
			return fresh.Fresh(), nil
		}
		return nil, nil
	}
	if allowComputed {
		return s.Value.Infer(ctx, env, fresh)
	}
	return nil, nil
}

// inferAnnotation infers the field's type annotation: for a block field, the
// type of the function it holds, which may be null when it defaults to null.
func (s *FieldDecl) inferAnnotation(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	t, err := s.Type_.Infer(s.withTypeParams(ctx), env, fresh)
	if err != nil || !s.BlockField {
		return t, err
	}
	if err := s.checkBlockField(t); err != nil {
		return nil, err
	}
	if _, isNull := uncoerced(s.Value).(*Null); isNull {
		t = hm.MakeNullable(t)
	}
	return t, nil
}

// checkBlockField checks that a block field, of type t, is an object type's,
// and that it holds a function of one type. The field's signature is what
// decides that type, not whatever is first stored in it, so its type
// variables must be the type's (or an enclosing function's) parameters.
func (s *FieldDecl) checkBlockField(t hm.Type) error {
	if s.fieldOf == nil {
		return NewInferError(fmt.Errorf(
			"&%s is a block field, which only a type's values have: declare it directly in a type body", s.Name.Name), s)
	}
	var own []string
	for tv := range t.FreeTypeVar() {
		if !tv.IsRigid() {
			own = append(own, tv.Unbounded().String())
		}
	}
	if len(own) == 0 {
		return nil
	}
	slices.Sort(own)
	owner := s.fieldOf
	var params []string
	for _, p := range owner.typeParams {
		params = append(params, writtenName(p))
	}
	declared := fmt.Sprintf("%s[%s]", owner.Named, strings.Join(append(params, own[0]), ", "))
	return NewInferError(fmt.Errorf(
		"&%s's type mentions %s, which is not a type parameter of %s: a block field holds one function, of one type; declare `type %s`, or make %s a method to have each call pick %s",
		s.Name.Name, own[0], owner.Named, declared, s.Name.Name, own[0]), s)
}

// inferBlockFieldDefault checks the default block of a block field of type t.
// It runs like any field default, while the object is built, and the field
// keeps it like any other block.
func (s *FieldDecl) inferBlockFieldDefault(ctx context.Context, env hm.Env, fresh hm.Fresher, t hm.Type) error {
	owner := &FunctionBase{EffectName: s.fieldOf.Named}
	want := owner.keptBlockType(t, s.Name.Name)
	return owner.inferDefaultBlock(ctx, env, fresh, s.Name.Name, s.Value.(*BlockArg), fnTypeOf(want))
}

// keptBlockType is t, the type of the block parameter name of f, a
// constructor, which is a block field: whatever is passed for it is stored,
// so must be able to stand on its own.
func (f *FunctionBase) keptBlockType(t hm.Type, name string) hm.Type {
	eff := newParamEffect(f.fnEffects().latent, name)
	eff.escapeWhy = fmt.Sprintf("`%s` keeps `%s` in a field", f.EffectName, name)
	switch t := t.(type) {
	case *hm.FunctionType:
		return t.WithEffect(eff)
	case hm.NullableFunctionType:
		return hm.NullableFunctionType{Fn: t.Fn.WithEffect(eff)}
	}
	return t
}

// inferDirectives validates the field's directive applications. Besides
// checking arity and types, DirectiveApplication.Infer resolves positional
// directive arguments to their declared parameter names, mutating each
// application's Args keys in place (see validateArguments).
//
// The full-inference path (Infer) calls this for validation and propagates any
// error. The declaration-only paths (DeclareSignature/DeclareKnownSignature)
// call it too but only for the key-resolution side effect — the Dagger SDK
// installs module types from the declaration-only pass when self-calls are
// enabled and reads directive arguments by name, so without this a positional
// directive like @defaultPath("./x") would carry an empty key and be silently
// dropped. Those paths ignore the error to avoid double-reporting, since Infer
// runs later in full inference and surfaces it exactly once.
func (s *FieldDecl) inferDirectives(ctx context.Context, env hm.Env, fresh hm.Fresher) error {
	for _, directive := range s.Directives {
		if _, err := directive.Infer(ctx, env, fresh); err != nil {
			return fmt.Errorf("directive validation: %w", err)
		}
	}
	return nil
}

func (s *FieldDecl) DeclareKnownSignature(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	s.noteImportShadow(env)
	fieldType, err := s.signatureType(ctx, env, fresh, false)
	if err != nil {
		return nil, err
	}
	if fieldType == nil {
		return nil, nil
	}
	env.Add(s.Name.Name, hm.NewScheme(nil, fieldType))
	s.SetInferredType(fieldType)
	if e, ok := env.(TypeScope); ok {
		e.SetVisibility(s.Name.Name, s.Visibility)
		if s.DocString != "" {
			e.SetDocString(s.Name.Name, s.DocString)
		}
		if len(s.Directives) > 0 {
			e.SetDirectives(s.Name.Name, s.Directives)
		}
	}
	// Resolve positional directive arguments during declaration so the Dagger
	// SDK — which installs module types from the declaration-only pass — can
	// read them by name. Validation errors are surfaced once by the
	// body-inference phase (Infer), so ignore them here to avoid double-reporting.
	_ = s.inferDirectives(ctx, env, fresh)
	return fieldType, nil
}

// reserve makes the variable s declares, whose type only its initializer
// gives, shadow the outer bindings of its name from now on: until Infer (or
// assignFallbackType, if it fails) binds it, reading it is an error. What
// reads it early would otherwise be checked against an import or a builtin,
// and evaluated with the variable.
//
// An entry of an interactive session runs one form at a time, so at its top
// level what a name is depends on where it is read: see sessionEntry.reserve.
func (s *FieldDecl) reserve(env hm.Env) {
	frame, ok := envFrame(env).(*Type)
	if !ok || frame.session != nil {
		return
	}
	if _, bound := frame.vars[s.Name.Name]; bound {
		// Declared twice, or inferred again.
		return
	}
	setIn(&frame.pending, s.Name.Name, true)
}

func (s *FieldDecl) DeclareSignature(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	s.noteImportShadow(env)
	fieldType, err := s.signatureType(ctx, env, fresh, true)
	if err != nil {
		return nil, err
	}
	if fieldType == nil {
		fieldType = fresh.Fresh()
	}
	env.Add(s.Name.Name, hm.NewScheme(nil, fieldType))
	s.SetInferredType(fieldType)
	if e, ok := env.(TypeScope); ok {
		e.SetVisibility(s.Name.Name, s.Visibility)
		if s.DocString != "" {
			e.SetDocString(s.Name.Name, s.DocString)
		}
		if len(s.Directives) > 0 {
			e.SetDirectives(s.Name.Name, s.Directives)
		}
	}
	// Resolve positional directive arguments during declaration so the Dagger
	// SDK — which installs module types from the declaration-only pass — can
	// read them by name. Validation errors are surfaced once by the
	// body-inference phase (Infer), so ignore them here to avoid double-reporting.
	_ = s.inferDirectives(ctx, env, fresh)
	return fieldType, nil
}

func (s *FieldDecl) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	if p := profileOf(ctx); p != nil && s.Value != nil && !inParamDecl(ctx) {
		frame := envFrame(env)
		if t, _ := frame.(*Type); bodyFrame(ctx) == nil || t != nil && t.IsMeta() {
			p.commands.initializer(s, frame)
		}
	}
	var err error

	// A parameter's variables are its function's generic ones, and an
	// interface's field is a contract each implementation meets in its own
	// type: neither is a binding that holds one type.
	isParam := inParamDecl(ctx) || isInterfaceField(env)
	ctx = withParamDecl(ctx, false)
	// Nor is a record literal's field: its type is part of the record's,
	// which a binding holding the record weakens as a whole.
	weakens := !isParam && !isRecordFrame(env)

	var definedType hm.Type
	s.annotated = nil
	if s.Type_ != nil {
		definedType, err = s.inferAnnotation(ctx, env, fresh)
		if err != nil {
			return nil, err
		}
		if err := s.checkHeaderTypeParams(definedType); err != nil {
			return nil, err
		}
		if weakens {
			definedType = s.weaken(ctx, definedType)
		}
		if s.declaredType != nil && !hm.EqIgnoringIDs(s.declaredType, definedType) {
			return nil, NewInferError(fmt.Errorf("constructor parameter %q has a different type in the type body than in the constructor signature (check for a shadowed type name)", s.Name.Name), s)
		}
		if _, isNull := uncoerced(s.Value).(*Null); isNull && s.IsBlockParam {
			// A named block parameter defaulting to null may be null in
			// the body too.
			definedType = hm.MakeNullable(definedType)
		} else if isParam && optionalVarParam(s) {
			// So may `x: a = null`, an a or nothing: a?.
			definedType = hm.MakeNullable(definedType)
		}
		s.annotated = definedType
	}

	if s.ContextInferredType != nil {
		if definedType != nil {
			if _, err := hm.Assignable(definedType, s.ContextInferredType); err != nil {
				return nil, NewInferError(err, s)
			}
		} else {
			definedType = s.ContextInferredType
		}
	}

	var inferredType hm.Type
	if _, isBlock := s.Value.(*BlockArg); isBlock && s.IsBlockParam {
		// A named block parameter's default block is checked with the
		// function's signature (FunctionBase.inferBlockDefaults), like a
		// trailing block's. A block field is no function's, so its is
		// checked here.
		if s.BlockField {
			if err := s.inferBlockFieldDefault(ctx, env, fresh, definedType); err != nil {
				return nil, err
			}
		}
	} else if s.Value != nil {
		// Inferred again, a function value is checked afresh against the
		// annotation, not as the type an earlier pass handed it off as:
		// what that check makes of its own variables is what it runs with.
		if definedType != nil {
			s.Value = unwrapHandoff(s.Value)
		}
		valueCtx := ctx
		if definedType != nil {
			valueCtx = withExpectedType(ctx, s.Value, definedType)
		}
		inferredType, err = s.Value.Infer(valueCtx, env, fresh)
		if err != nil {
			return nil, err
		}

		if definedType != nil {
			subs, err := assignableForValue(env, inferredType, definedType, s.Value)
			if err != nil {
				return nil, WrapInferError(err, s.Value)
			}
			s.defaultType = inferredType
			if isParam && defaultMayBeNull(inferredType, definedType) {
				// As for `x: a = null`, the body (and a later parameter's
				// default) sees an a?.
				definedType = hm.MakeNullable(definedType)
				s.annotated = definedType
			}
			s.Value = wrapCoerce(s.Value, definedType, s.Name.Name)
			if s.funDecl() == nil {
				// A function declaration's annotation is its own
				// signature: there is nothing it is handed off as.
				handsOff(s.Value, applied(inferredType, subs), applied(definedType, subs))
			}
		} else if nullable, ok := s.nullableRecordHint(inferredType); ok {
			// `{{c: 1}}` where a `{{c: a?}}` is expected: the field is an
			// Int, as if written `c: 1 :: Int`.
			definedType = nullable
			s.Value = wrapCoerce(s.Value, definedType, s.Name.Name)
		} else if s.recordHint != nil && (concreteHint(s.recordHint) && fitsRecordHint(env, inferredType, s.recordHint, s.Value) ||
			!concreteHint(s.recordHint) && fitsAsIs(inferredType, s.recordHint)) {
			// `{{c: 1}}` where a `{{c: Int}}` is expected: the field is
			// an Int, as if written `c: 1 :: Int`.
			definedType = s.recordHint
			s.Value = wrapCoerce(s.Value, definedType, s.Name.Name)
		} else if !isParam && s.declaredType != nil {
			// Declared (hoisted) from an earlier inference of the value:
			// keep that type, whose unknown parts others may already use.
			if _, err := assignableForValue(env, inferredType, s.declaredType, s.Value); err != nil {
				return nil, NewInferError(err, s.Value)
			}
			definedType = s.declaredType
		} else {
			definedType = inferredType
			if weakens {
				definedType = s.weaken(ctx, definedType)
			}
		}
	}

	if definedType == nil {
		if !isParam && s.declaredType != nil {
			definedType = s.declaredType
		} else {
			definedType = fresh.Fresh()
			if weakens {
				definedType = s.weaken(ctx, definedType)
			}
		}
	}
	if weakens {
		keepWeakCells(env, s)
	}
	// A function field's annotation is built fresh: give it the function's
	// effect and its parameters' effect variables (see effects.go).
	if fd := s.funDecl(); fd != nil && s.Type_ != nil {
		ft := fnTypeOf(definedType)
		fd.attachEffects(ft, env)
		if ft != nil && fd.Emits == nil && fd.Inferred != nil {
			// The row it inherits is no part of the annotation.
			ft.SetEmits(fd.Inferred.Emits())
		}
	}

	if e, ok := env.(TypeScope); ok {
		// An unqualified import in the same frame is shadowed, not redefined.
		s.noteImportShadow(env)
		cur, defined := e.LocalSchemeOf(s.Name.Name)
		if defined && !s.rebind && !localValueBindingIsUnqualifiedImport(e, s.Name.Name) {
			curT, curMono := cur.Type()
			if !curMono {
				return nil, fmt.Errorf("FieldDecl.Infer: TODO: type is not monomorphic")
			}

			// A REPL entry may redefine a binding as it was, e.g. `let xs =
			// []` again, though with variables of its own.
			if !hm.EqIgnoringIDs(definedType, curT) {
				return nil, WrapInferError(
					fmt.Errorf("FieldDecl.Infer: %q already defined as %s, trying to redefine as %s", s.Name.Name, curT, definedType),
					s,
				)
			}
		}

		e.SetVisibility(s.Name.Name, s.Visibility)

		// Store doc string if present
		if s.DocString != "" {
			e.SetDocString(s.Name.Name, s.DocString)
		}

		if len(s.Directives) > 0 {
			e.SetDirectives(s.Name.Name, s.Directives)
		}
	}

	// Validate directive applications (also resolves positional directive args).
	if err := s.inferDirectives(ctx, env, fresh); err != nil {
		return nil, fmt.Errorf("FieldDecl.Infer: %w", err)
	}

	// A saved builtin like &xs.filter carries xs's bounds, not a demand
	// for a concrete number. Only trust a direct, never reassigned local.
	if ref, ok := uncoerced(s.Value).(*FunctionRef); ok && !isParam && takesAnyElement(ref.Expr) {
		if solver, ok := ctx.Value(effSolverKey{}).(*effectSolver); ok && methodSelfFrame(env) == nil {
			target := effTarget{envFrame(env), s.Name.Name}
			if _, written := solver.numberIndependent[target]; !written {
				solver.numberIndependent[target] = numericProof{collection: true}
			}
		}
	}
	env.Add(s.Name.Name, hm.NewScheme(nil, definedType))
	s.SetInferredType(definedType)
	return definedType, nil
}

// EvalValue computes the field's value without binding it to the scope.
// Callers must invoke Publish to make the value visible to siblings. Object
// literals split these so a layer of independent fields can be evaluated
// concurrently and then published in deterministic source order.
func (s *FieldDecl) EvalValue(ctx context.Context, scope ValueScope) (Value, error) {
	if s.Value == nil {
		// Check if this is a required (non-null) type without a value
		// This is a runtime error - required types must have values
		if inferredType := s.GetInferredType(); inferredType != nil {
			_, isNonNull := inferredType.(hm.NonNullType)
			// A function type is non-null as it is.
			if _, isFn := inferredType.(*hm.FunctionType); isNonNull || isFn {
				return nil, fmt.Errorf("required field %q (type %s) has no value", s.Name.Name, inferredType)
			}
		}

		// If no value is provided, this is just a type declaration. The caller
		// will publish NullValue as a placeholder.
		return NullValue{}, nil
	}

	// Evaluate the value expression with proper error context. The Value
	// node is wrapped in a Coerce by FieldDecl.Infer when the field has an
	// explicit type, so materialization happens during EvalNode.
	return EvalNode(ctx, scope, s.Value)
}

// Publish binds the field's computed value into scope, making it visible to
// sibling declarations and the resulting object.
func (s *FieldDecl) Publish(scope ValueScope, val Value) {
	scope.Bind(s.Name.slot(), val, s.Visibility)
}

func (s *FieldDecl) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	if s.home != nil {
		scope = bodyScopeIn(scope, s.home)
	}
	return WithEvalErrorHandling(ctx, s, func() (Value, error) {
		if val, defined := scope.LookupLocal(s.Name.slot()); defined && !s.rebind {
			// Already defined (e.g. through constructor). The value reached us
			// through a Coerce-wrapped argument so it is already materialized;
			// don't re-evaluate or re-bind it.
			return val, nil
		}

		val, err := s.EvalValue(ctx, scope)
		if err != nil {
			return nil, err
		}
		s.Publish(scope, val)
		return val, nil
	})
}

func (s *FieldDecl) Walk(fn func(Node) bool) {
	if !fn(s) {
		return
	}
	for _, d := range s.Directives {
		d.Walk(fn)
	}
	// TypeNode doesn't have Walk method - skip
	if s.Value != nil {
		s.Value.Walk(fn)
	}
}

type ObjectDecl struct {
	InferredTypeHolder
	Name *Symbol
	// TypeParams are a generic type's parameters, `type Box[a]`.
	TypeParams []*TypeParam
	Value      *Block
	Implements []*Symbol
	// ImplementsArgs are the type arguments of the implemented interfaces
	// that are generic (`implements Container[a]`), by index; nil if none.
	ImplementsArgs [][]TypeNode
	Visibility     Visibility
	Directives     []*DirectiveApplication
	DocString      string
	Loc            *SourceLocation

	Inferred          *Type
	ConstructorFnType *hm.FunctionType

	ctorFn *FunctionBase
}

// NewConstructorDecl represents an explicit `new(...) { ... }` constructor
type NewConstructorDecl struct {
	InferredTypeHolder
	Args       []*FieldDecl
	BlockParam *FieldDecl
	BodyBlock  *Block
	DocString  string
	Loc        *SourceLocation

	Inferred *hm.FunctionType
}

var _ Node = &NewConstructorDecl{}
var _ Evaluator = &NewConstructorDecl{}

func (n *NewConstructorDecl) DeclaredSymbols() []string {
	return nil // new doesn't declare a symbol, it's handled specially by ObjectDecl
}

func (n *NewConstructorDecl) ReferencedSymbols() []string {
	var symbols []string
	for _, arg := range n.Args {
		symbols = append(symbols, arg.ReferencedSymbols()...)
	}
	if n.BlockParam != nil {
		symbols = append(symbols, n.BlockParam.ReferencedSymbols()...)
	}
	symbols = append(symbols, n.BodyBlock.ReferencedSymbols()...)
	return symbols
}

func (n *NewConstructorDecl) Body() hm.Expression { return n.BodyBlock }

func (n *NewConstructorDecl) GetSourceLocation() *SourceLocation { return n.Loc }

func (n *NewConstructorDecl) Walk(fn func(Node) bool) {
	if !fn(n) {
		return
	}
	for _, arg := range n.Args {
		arg.Walk(fn)
	}
	if n.BlockParam != nil {
		n.BlockParam.Walk(fn)
	}
	n.BodyBlock.Walk(fn)
}

// Infer returns an error since new() is only valid inside a object body.
// When used inside a object, it is inferred by ObjectDecl.inferNewConstructor instead.
func (n *NewConstructorDecl) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	return nil, NewInferError(fmt.Errorf("new() constructor can only be defined inside a type body"), n)
}

// Eval is a no-op since NewConstructorDecl is evaluated as part of ConstructorFunction.Call
func (n *NewConstructorDecl) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	// The new() constructor body is evaluated by ConstructorFunction.Call
	return NullValue{}, nil
}

// SelfBlockDecl is a `self { ... }` block inside a type body: it groups static
// members, which land on the type's meta-type rather than on instances. Its
// contents are ordinary declarations (methods, stored fields, let/pub
// visibility, docstrings) processed against the meta scope by the enclosing
// type declaration (see hoistStatics / inferStatics / evalStatics). Like
// NewConstructorDecl, it is handled specially by its container; reaching its own
// Infer means it appeared outside a type body, which is an error.
type SelfBlockDecl struct {
	InferredTypeHolder
	BodyBlock *Block
	Loc       *SourceLocation
}

var _ Node = &SelfBlockDecl{}
var _ Evaluator = &SelfBlockDecl{}

func (s *SelfBlockDecl) DeclaredSymbols() []string { return nil }

func (s *SelfBlockDecl) ReferencedSymbols() []string {
	if s.BodyBlock == nil {
		return nil
	}
	return s.BodyBlock.ReferencedSymbols()
}

func (s *SelfBlockDecl) Body() hm.Expression { return s.BodyBlock }

func (s *SelfBlockDecl) GetSourceLocation() *SourceLocation { return s.Loc }

func (s *SelfBlockDecl) Walk(fn func(Node) bool) {
	if !fn(s) {
		return
	}
	if s.BodyBlock != nil {
		s.BodyBlock.Walk(fn)
	}
}

// Infer errors: a self { } block is only meaningful inside a type body, where
// the enclosing declaration processes its members against the meta-type. At top
// level it reaches this method.
func (s *SelfBlockDecl) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	return nil, NewInferError(fmt.Errorf("self { } block is only valid inside a type body"), s)
}

// Eval is a no-op: static members are evaluated into the type's statics object
// by the enclosing declaration (see evalStatics).
func (s *SelfBlockDecl) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	return NullValue{}, nil
}

var _ Node = &ObjectDecl{}
var _ Evaluator = &ObjectDecl{}

func (c *ObjectDecl) DeclaredSymbols() []string {
	return []string{c.Name.Name} // Object declarations declare their name
}

func (c *ObjectDecl) ReferencedSymbols() []string {
	var symbols []string
	// Object declarations reference symbols from their body (the Block)
	symbols = append(symbols, c.Value.ReferencedSymbols()...)
	// And from directive applications
	for _, directive := range c.Directives {
		symbols = append(symbols, directive.ReferencedSymbols()...)
	}
	return symbols
}

func (c *ObjectDecl) Body() hm.Expression { return c.Value }

func (c *ObjectDecl) GetSourceLocation() *SourceLocation { return c.Loc }

var _ Hoister = &ObjectDecl{}

// Imported schema types are installed into the local type map so they can be
// referenced unqualified. A real type declaration with the same name must
// replace an unqualified imported alias, not mutate the imported schema type.
// Qualified import aliases like Dagger are protected so Dagger.Container keeps
// resolving through the imported module.
func localTypeShadowsImport(env TypeScope, name string) bool {
	origin, found := env.LocalTypeOrigin(name)
	return found && origin.IsUnqualifiedImport()
}

func localTypeIsQualifiedImport(env TypeScope, name string) bool {
	origin, found := env.LocalTypeOrigin(name)
	return found && origin.Kind == BindingOriginImport && origin.Qualified
}

func declareLocalType(ctx context.Context, env TypeScope, name string, kind Kind) (*Type, error) {
	if existing, found := env.LocalNamedType(name); found {
		if localTypeShadowsImport(env, name) {
			// Local declarations intentionally shadow unqualified imports.
		} else if localTypeIsQualifiedImport(env, name) {
			return nil, fmt.Errorf("type %q conflicts with import alias", name)
		} else if mod, ok := existing.(*Type); ok && mod.fragment != nil {
			return nil, fmt.Errorf("type %s conflicts with fragment %s: a fragment's name is a type too", name, name)
		} else if mod, ok := existing.(*Type); ok {
			mod.capture(ctx)
			return mod, nil
		} else {
			return nil, fmt.Errorf("type %q conflicts with existing type", name)
		}
	}

	mod := NewType(name, kind)
	mod.declaredInSource = true
	// Stamp the declaring module so module-level `let` visibility can tell
	// same-module access from foreign access. Nil ctx module (un-instrumented
	// entry point) leaves it nil, which disables enforcement for this type.
	mod.homeModule = moduleScopeFromContext(ctx)
	// Mark a type declared below its module's top level with the frame
	// declaring it (see Type.localFrame). Without a top-level frame in ctx
	// (an un-instrumented entry point), nothing is marked, like homeModule.
	if top := topLevelFrameFrom(ctx); top != nil {
		if frame := envFrame(env); frame != nil && !isTopLevelFrame(frame, top) {
			mod.localFrame = frame
		}
	}
	mod.capture(ctx)
	env.AddObject(name, mod)
	return mod, nil
}

// findNewConstructorIn returns the NewConstructorDecl among a body block's
// forms, if any. Shared by object and scalar declarations.
func findNewConstructorIn(block *Block) *NewConstructorDecl {
	if block == nil {
		return nil
	}
	for _, form := range block.Forms {
		if newDecl, ok := form.(*NewConstructorDecl); ok {
			return newDecl
		}
	}
	return nil
}

// formsWithoutNew returns a body block's instance-member forms: everything
// except the NewConstructorDecl and any self { } blocks (whose members are
// static and processed separately, against the meta-type). Shared by object and
// scalar declarations.
func formsWithoutNew(block *Block) []Node {
	if block == nil {
		return nil
	}
	var forms []Node
	for _, form := range block.Forms {
		switch form.(type) {
		case *NewConstructorDecl, *SelfBlockDecl:
			// handled separately
		default:
			forms = append(forms, form)
		}
	}
	return forms
}

// selfBlocksIn returns the self { } blocks among a body block's forms, in
// source order. Static members live in these blocks.
func selfBlocksIn(block *Block) []*SelfBlockDecl {
	if block == nil {
		return nil
	}
	var blocks []*SelfBlockDecl
	for _, form := range block.Forms {
		if sb, ok := form.(*SelfBlockDecl); ok {
			blocks = append(blocks, sb)
		}
	}
	return blocks
}

// staticForms flattens, in source order, the member forms of every self { }
// block in body, skipping any nested self { } or new() forms (which are
// rejected by validateStaticForms during hoisting).
func staticForms(block *Block) []Node {
	var forms []Node
	for _, sb := range selfBlocksIn(block) {
		if sb.BodyBlock == nil {
			continue
		}
		for _, form := range sb.BodyBlock.Forms {
			switch form.(type) {
			case *SelfBlockDecl, *NewConstructorDecl:
				// rejected in validateStaticForms; skip so downstream phases
				// don't double-report the same structural error.
			default:
				forms = append(forms, form)
			}
		}
	}
	return forms
}

// validateStaticForms rejects forms that may not appear inside a self { } block:
// a nested self { } (one meta level only) and new() (construction is not a
// static). Called once, during hoisting, so the error is reported a single time.
func validateStaticForms(block *Block) error {
	for _, sb := range selfBlocksIn(block) {
		if sb.BodyBlock == nil {
			continue
		}
		for _, form := range sb.BodyBlock.Forms {
			switch form.(type) {
			case *SelfBlockDecl:
				return NewInferError(fmt.Errorf("self { } cannot be nested"), form)
			case *NewConstructorDecl:
				return NewInferError(fmt.Errorf("new() cannot appear inside a self { } block"), form)
			}
		}
	}
	return nil
}

// hoistMembers publishes the signatures a forward reader can see. Resolve
// annotations in the same scope as InferFormsWithPhases: imports and local
// type names first, regardless of where a method occurs in the block.
func hoistMembers(ctx context.Context, forms []Node, scope TypeScope, fresh hm.Fresher, preview bool) error {
	ctx = withLocalDecls(ctx, forms)
	classified := classifyForms(forms)
	var errs InferenceErrors
	inferImportsPhaseResilient(ctx, classified.Imports, scope, fresh, &errs)
	inferTypeNamesPhaseResilient(ctx, classified.Types, scope, fresh, &errs)
	if errs.HasErrors() {
		return &errs
	}
	inferWrittenVariances(classified.Types)
	// Structural assignability needs the contract even when the only
	// mention of a nested interface is in a method parameter.
	for _, form := range classified.Types {
		if iface, ok := form.(*InterfaceDecl); ok {
			ifaceCtx := withTypeDeclParams(ctx, iface.Inferred, iface.TypeParams)
			if err := iface.hoistFields(ifaceCtx, scope, fresh); err != nil {
				// Until then the contract stays incomplete, so nothing
				// conforms to it by shape.
				retryNestedPreview(ctx, func() error {
					return iface.hoistFields(ifaceCtx, scope, fresh)
				})
			}
		}
	}
	for _, form := range forms {
		h, ok := form.(Hoister)
		if !ok || classifyForm(form) == phaseType {
			continue
		}
		if err := h.Hoist(ctx, scope, fresh, 0); err != nil {
			if !preview {
				return err
			}
			// A signature may name a later sibling's types (Later.Item).
			// Anything still unresolved is reported by the normal pass.
			retryNestedPreview(ctx, func() error {
				return h.Hoist(ctx, scope, fresh, 0)
			})
		}
	}

	// A reader can select through the result, too. Publish just the nested
	// object's members, not its constructor or implements links. Those need
	// the normal body phases (e.g. a default may read an enclosing field).
	for _, form := range classified.Types {
		if nested, ok := form.(*ObjectDecl); ok {
			nestedCtx := withTypeDeclParams(ctx, nested.Inferred, nested.TypeParams)
			if err := nested.hoistInstanceMembers(nestedCtx, scope, fresh, true); err != nil {
				return err
			}
			nested.inheritEmits(nestedCtx, scope, fresh)
		}
	}
	return nil
}

func (c *ObjectDecl) hoistInstanceMembers(ctx context.Context, env TypeScope, fresh hm.Fresher, preview bool) error {
	object := c.Inferred
	object.SetDynamicScopeType(hm.NonNullType{Type: object.selfInstance()})
	scope := &OverlayTypeScope{primary: object, lexical: env}
	return hoistMembers(ctx, c.bodyFormsWithoutNew(), scope, fresh, preview)
}

// hoistStatics registers the schemes of a type's static members (declared in
// self { } blocks) onto its meta-type. The meta scope's lexical fallback is the
// enclosing scope, so statics may reference outer types and the type's own name
// (its constructor), but not its instance members — those live on a separate
// table. Runs during the enclosing declaration's Hoist, pass 1.
func hoistStatics(ctx context.Context, instanceType *Type, block *Block, env hm.Env, fresh hm.Fresher) error {
	if err := validateStaticForms(block); err != nil {
		return err
	}
	forms := staticForms(block)
	if len(forms) == 0 {
		return nil
	}
	meta := instanceType.MetaType()
	// self inside a static resolves to the type-object (the statics namespace).
	meta.SetDynamicScopeType(hm.NonNullType{Type: meta})
	meta.methods = declaredMethods(forms)
	metaScope := &OverlayTypeScope{primary: meta, lexical: env.(TypeScope)}
	return hoistMembers(ctx, forms, metaScope, fresh, false)
}

// inferStatics infers the bodies of a type's static members against its
// meta-type. Runs during the enclosing declaration's Infer.
func inferStatics(ctx context.Context, instanceType *Type, block *Block, env hm.Env, fresh hm.Fresher) error {
	forms := staticForms(block)
	if len(forms) == 0 {
		return nil
	}
	meta := instanceType.MetaType()
	meta.SetDynamicScopeType(hm.NonNullType{Type: meta})
	metaScope := &OverlayTypeScope{primary: meta, lexical: env.(TypeScope)}
	// Statics are sealed like the rest of the type's code, in a frame of
	// their own: their locals are scoped to the meta-type.
	typeFr := effFrameFrom(ctx)
	keepReads := 0
	if typeFr != nil {
		keepReads = len(typeFr.reads)
	}
	ctx = withTypeBodyEffFrame(ctx, instanceType, meta, metaScope, block)
	_, err := InferFormsWithPhases(withStaticsBody(ctx, meta), forms, metaScope, fresh)
	// Static fields are computed once, as the declaration runs, so their
	// reads of outer null narrowings are ordinary reads, not the type's
	// deferred code (see ObjectDecl.Infer); static methods are checked in
	// their own frames.
	if typeFr != nil && typeFr.sealed == instanceType && len(typeFr.reads) > keepReads {
		typeFr.reads = typeFr.reads[:keepReads]
	}
	return err
}

// evalStatics evaluates a type's static members into a fresh statics namespace
// object (whose module is the meta-type) and records it on the type. Static
// methods share the block's closure so bare sibling statics resolve, and self
// resolves to the statics namespace. Runs during the enclosing declaration's
// Eval. A no-op when the type declares no statics.
func evalStatics(ctx context.Context, instanceType *Type, block *Block, scope ValueScope) error {
	forms := staticForms(block)
	if len(forms) == 0 {
		return nil
	}
	meta := instanceType.MetaType()
	statics := NewObject(meta)
	staticsScope := CreateOverlayValueScope(statics, scope)
	staticsScope.EnterSelf(statics)
	if _, err := EvaluateFormsWithPhases(ctx, forms, staticsScope); err != nil {
		return err
	}
	instanceType.SetStatics(statics)
	return nil
}

// findNewConstructor returns the NewConstructorDecl from the object body, if any
func (c *ObjectDecl) findNewConstructor() *NewConstructorDecl {
	return findNewConstructorIn(c.Value)
}

// declaredMethods returns the members forms, a type's, declare as methods:
// those with a body of their own, rather than fields.
func declaredMethods(forms []Node) map[string]*FunDecl {
	var methods map[string]*FunDecl
	for _, form := range forms {
		switch f := form.(type) {
		case *FieldDecl:
			if fd := f.funDecl(); fd != nil {
				setIn(&methods, f.Name.Name, fd)
			}
		case *FunDecl:
			setIn(&methods, f.Named, f)
		}
	}
	return methods
}

// declaredBlockFields returns the names of the block fields declared in a type
// body's forms.
func declaredBlockFields(forms []Node) map[string]bool {
	var fields map[string]bool
	for _, form := range forms {
		if f, ok := form.(*FieldDecl); ok && f.BlockField {
			setIn(&fields, f.Name.Name, true)
		}
	}
	return fields
}

// IsBlockField reports whether t declares name as a block field.
func (t *Type) IsBlockField(name string) bool {
	return t.Origin().blockFields[name]
}

// bodyFormsWithoutNew returns the object body forms excluding the NewConstructorDecl
func (c *ObjectDecl) bodyFormsWithoutNew() []Node {
	return formsWithoutNew(c.Value)
}

func (c *ObjectDecl) Hoist(ctx context.Context, env hm.Env, fresh hm.Fresher, pass int) error {
	mod, ok := env.(TypeScope)
	if !ok {
		return fmt.Errorf("ObjectDecl.Hoist: environment does not support module operations")
	}

	object, declareErr := declareLocalType(ctx, mod, c.Name.Name, ObjectKind)
	if declareErr != nil {
		return WrapInferError(declareErr, c.Name)
	}
	if err := declareTypeParams(object, c.TypeParams); err != nil {
		return err
	}
	inferVarianceOf(ctx, mod, fresh, object, c, c.TypeParams)
	c.markFields(object)
	c.declareMethods(object)
	object.blockFields = declaredBlockFields(c.bodyFormsWithoutNew())
	c.Inferred = object
	c.SetInferredType(object)
	if c.DocString != "" {
		mod.SetDocString(c.Name.Name, c.DocString)
		object.SetTypeDocString(c.DocString)
	}

	// Pass 0 must only register the type name. Other top-level types may refer
	// to this object before its file is reached, so anything that resolves field
	// annotations, constructor params, or implemented interfaces has to wait
	// until every type has had this registration pass.
	if pass == 0 {
		return nil
	}

	// The header sees the type parameters and the enclosing scope, not
	// members that may already be visible to forward readers.
	headerCtx := withTypeDeclParams(ctx, object, c.TypeParams)

	// Build constructor type: use explicit new() if present, otherwise derive from fields
	constructorParams, constructorBlockParam := c.constructorParams()
	constructorType, err := c.buildConstructorType(headerCtx, env, constructorParams, constructorBlockParam, object, fresh)
	if err != nil {
		return err
	}
	c.ConstructorFnType = constructorType
	c.ctorFn.declFrame = envFrame(env)

	// Add the constructor function type to the environment, carrying the
	// declaration's visibility so the type name is exported (or kept private)
	// across a module boundary. Without this the binding defaults to private and
	// an importer can't reach the type unqualified — the eval side already binds
	// the constructor with c.Visibility (see ConstructorFunction binding below).
	constructorScheme := hm.NewScheme(nil, constructorType)
	env.Add(c.Name.Name, constructorScheme)
	mod.SetVisibility(c.Name.Name, c.Visibility)
	if len(c.Directives) > 0 {
		// As a scalar's: the type's name carries them (@example, say).
		mod.SetDirectives(c.Name.Name, c.Directives)
	}

	// Link the implementation after all interface type names have been
	// registered by pass 0.
	if len(c.Implements) > 0 {
		links, err := planImplements(headerCtx, mod, fresh, object, c.Implements, c.ImplementsArgs)
		if err != nil {
			return err
		}
		for _, link := range links {
			if link.super.IsGeneric() {
				object.addGenericSuper(link.super, link.args)
			} else {
				// Add "blindly" initially, we'll validate later.
				object.AddInterface(link.super)
			}
			// The reverse implementer index is only maintained for
			// locally owned interfaces; Prelude interfaces are shared
			// process-wide and must not be mutated by per-module
			// declarations.
			if link.local {
				link.super.AddImplementer(object)
			}
		}
	}

	// Only now is the whole header resolved, including implements arguments.
	// Qualified lookup can expose the body's types (NamedTypeNode.resolve).
	object.constructorType = constructorType
	hoistErr := c.hoistInstanceMembers(headerCtx, mod, fresh, false)
	// Its extensions' members are declared with its own, for any code to see.
	for _, x := range object.extensions {
		if err := x.hoist(ctx, fresh); err != nil {
			errs := &InferenceErrors{}
			if hoistErr != nil {
				errs.addTypeErrors(hoistErr)
			}
			errs.addTypeErrors(err)
			hoistErr = errs
		}
	}
	if hoistErr != nil {
		return hoistErr
	}
	c.inheritEmits(headerCtx, mod, fresh)
	return hoistStatics(withoutTypeDeclParams(headerCtx, object, c.TypeParams), object, c.Value, env, fresh)
}

func (c *ObjectDecl) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	// Field defaults and methods run on behalf of an instance, never as
	// top-level script code. They run whenever the object is built, which
	// may be after the code declaring the type has returned, so a type body
	// is a control-flow boundary: `return`/`break`/`continue` in a field
	// default can't reach an enclosing function or loop.
	ctx = withFunctionBody(contextWithInferFunctionControlBoundary(ctx))
	mod, ok := env.(TypeScope)
	if !ok {
		return nil, fmt.Errorf("ObjectDecl.Infer: environment does not support module operations")
	}

	// Function bodies infer declarations in source order rather than through
	// the module's hoisting phases. Initialize local constructor and member
	// signatures before inferring their bodies as well.
	if c.ConstructorFnType == nil {
		if err := c.Hoist(ctx, env, fresh, 1); err != nil {
			return nil, err
		}
		if err := inferVariances([]Node{c}); err != nil {
			return nil, err
		}
	}

	object, declareErr := declareLocalType(ctx, mod, c.Name.Name, ObjectKind)
	if declareErr != nil {
		return nil, WrapInferError(declareErr, c.Name)
	}
	ctx = withTypeDeclParams(ctx, object, c.TypeParams)

	// Store doc string for the object name in the environment
	if c.DocString != "" {
		mod.SetDocString(c.Name.Name, c.DocString)
		object.SetTypeDocString(c.DocString)
	}

	// Set this early so we can at least partially infer.
	c.Inferred = object

	// Set dynamic scope type to the object type
	selfType := hm.NonNullType{Type: object.selfInstance()}
	object.SetDynamicScopeType(selfType)

	// Validate directive applications
	for _, directive := range c.Directives {
		_, err := directive.Infer(ctx, env, fresh)
		if err != nil {
			return nil, fmt.Errorf("ObjectDecl.Infer: directive validation: %w", err)
		}
	}

	inferTypeScope := &OverlayTypeScope{
		primary: object,
		lexical: env.(TypeScope),
	}

	// Check for fields named "new" — the user likely intended a constructor
	for _, form := range c.Value.Forms {
		if field, ok := form.(*FieldDecl); ok && field.Name.Name == "new" {
			vis := "pub"
			if field.Visibility == PrivateVisibility {
				vis = "let"
			}
			return nil, NewInferError(
				fmt.Errorf("'new' is a constructor, not a method; use `new(...) { ... }` without `%s` or a return type", vis),
				field,
			)
		}
	}

	// Infer body forms (excluding new() which is handled separately).
	// Field defaults are scoped like constructor parameter defaults; methods
	// leave that scope again (see withTypeBody). All of the type's code is
	// sealed: it can't write, or call anything that writes, outside it.
	ctx = withTypeBodyEffFrame(ctx, object, object, inferTypeScope, c)
	typeFr := effFrameFrom(ctx)
	bodyForms := c.bodyFormsWithoutNew()
	unavailable := unavailableInDefaults(c.instanceForms(), c.findNewConstructor() != nil)
	if _, err := InferFormsWithPhases(withTypeBody(ctx, object, unavailable), bodyForms, inferTypeScope, fresh); err != nil {
		return nil, err
	}
	// Members are bound as inference reaches them, which puts annotated
	// fields (bound when hoisted) before ones whose type comes from their
	// initializer. The type lists them as declared instead, so whatever
	// iterates them (JSON.encode, toString's Repr) sees the declaration order.
	var declared []string
	for _, form := range bodyForms {
		declared = append(declared, form.DeclaredSymbols()...)
	}
	object.orderBindings(declared)

	// Infer static members (self { } blocks) against the meta-type.
	if err := inferStatics(withoutTypeDeclParams(ctx, object, c.TypeParams), object, c.Value, env, fresh); err != nil {
		return nil, err
	}
	// Statics are kept once per declared type, which a type declared in a
	// generic type is not (see sharedStateError). It is reported once the
	// rest of the type is checked, so that code reading the statics isn't
	// in error as well.
	var sharedErr error
	if len(staticForms(c.Value)) > 0 {
		if err := sharedStateError(withoutTypeDeclParams(ctx, object, c.TypeParams), object, "a self { } block", "statics"); err != nil {
			sharedErr = NewInferError(err, selfBlocksIn(c.Value)[0])
		}
	}

	// Run the checks of the directives applied to fields (@JSON.field,
	// @YAML.ignore, ...) now that every field's type and directives are
	// known.
	if err := validateAppliedDirectives(object); err != nil {
		return nil, err
	}

	// If there's an explicit new(), infer its body with its args in scope.
	// Errors here (e.g. wrong return type) are collected but don't prevent
	// the object from being usable, avoiding cascading type errors.
	newDecl := c.findNewConstructor()
	var newBodyErr error
	if newDecl != nil {
		newBodyErr = c.inferNewConstructor(ctx, newDecl, inferTypeScope, fresh)
	}
	// The type's code (field defaults, new(), methods, statics) runs when
	// its values are made and used, not here: check its reads of outer
	// null narrowings like a nested function's.
	exitNarrowBody(ctx, typeFr)

	// A parameter declared covariant or contravariant must be used so by
	// every member, now that their types are known: after new() and the
	// methods, which may have pinned a field's weak parts to it.
	if err := checkDeclaredVariance(object, c.TypeParams, c.Name); err != nil {
		return nil, err
	}

	// Validate interface implementations after fields have been inferred
	if len(c.Implements) > 0 {
		objectMod := c.Inferred
		for _, ifaceSym := range c.Implements {
			if err := c.validateInterfaceImplementations(ctx, objectMod, mod, ifaceSym); err != nil {
				return nil, err
			}
		}
		if err := checkGenericSupersAgree(objectMod, c.Name); err != nil {
			return nil, err
		}
	}

	if newBodyErr == nil {
		newBodyErr = sharedErr
	}
	return c.ConstructorFnType, newBodyErr
}

// isReservedInterfaceField reports whether an interface field is provided by
// the Dagger runtime rather than the implementer. Dagger synthesizes `id: ID!`
// on every object and interface in a module's schema, so an imported interface
// carries an `id` field that no user-defined type declares (and shouldn't have
// to: Dagger supplies it for implementers too). Locally-declared interfaces
// never have one. Skip it during conformance checks.
func isReservedInterfaceField(field string, scheme *hm.Scheme) bool {
	if field != "id" {
		return false
	}
	t, ok := scheme.Type()
	if !ok {
		return false
	}
	// Interface fields are stored as `() -> T`; unwrap to the return type.
	if fn, ok := t.(*hm.FunctionType); ok {
		t = fn.Ret(false)
	}
	if nn, ok := t.(hm.NonNullType); ok {
		t = nn.Type
	}
	return t.Name() == "ID"
}

// fieldSignature renders a field and its scheme for conformance error
// messages. Method schemes already lead with their parameter list
// (`greet(): String!`); plain value fields need a separator
// (`message: String!`).
func fieldSignature(field string, scheme *hm.Scheme) string {
	sig := scheme.String()
	if strings.HasPrefix(sig, "(") {
		return field + sig
	}
	return field + ": " + sig
}

// validateInterfaceImplementations checks that this type correctly implements all declared interfaces
func (c *ObjectDecl) validateInterfaceImplementations(ctx context.Context, objectMod *Type, env TypeScope, ifaceSym *Symbol) error {
	ifaceType, err := lookupTypeRef(env, ifaceSym)
	if err != nil || ifaceType == nil {
		// no error; this is raised in Hoist instead
		return nil
	}

	ifaceMod, ok := ifaceType.(*Type)
	if !ok || ifaceMod.Kind != InterfaceKind {
		// no error; this is raised in Hoist instead
		return nil
	}
	if ifaceMod.IsGeneric() {
		// The instance the type implements, for its own parameters.
		inst, ok := objectMod.genericSuperInstance(ifaceMod)
		if !ok {
			// no error; this is raised in Hoist instead
			return nil
		}
		ifaceMod = inst
	}

	var missingFields []string
	// Check that all interface fields are present in the object
	for field, fieldScheme := range ifaceMod.Bindings(PrivateVisibility) {
		objectFieldScheme, objectHasField := objectMod.SchemeOf(field)
		if !objectHasField {
			// The runtime supplies a reserved field (Dagger's `id: ID!`)
			// for implementers that don't declare it; one that does is
			// checked like any other field.
			if isReservedInterfaceField(field, fieldScheme) {
				continue
			}
			missingFields = append(missingFields, field)
			continue
		}
		// Dispatch through the interface sees only its signature, not
		// the implementation's entry into a schema. It can't plan a query.
		if p := profileOf(ctx); p != nil && gqlEntryOf(objectFieldScheme) != nil {
			p.refuse(ifaceSym, "%s.%s reads GraphQL directly; implement %s with a native field", objectMod, field, ifaceMod)
		}
		if ifaceMod.Visibility(field) == PublicVisibility && objectMod.Visibility(field) == PrivateVisibility {
			// Anyone holding the interface may read the field.
			return WrapInferError(
				fmt.Errorf("field %q of %s is private (`let`), but interface %s makes it public", field, objectMod, ifaceMod),
				ifaceSym,
			)
		}

		// Get the types from the schemes
		ifaceFieldType, _ := fieldScheme.Type()
		objectFieldType, _ := objectFieldScheme.Type()

		// Validate field type compatibility
		if err := validateFieldImplementation(field, ifaceFieldType, objectFieldType, ifaceMod, objectMod); err != nil {
			var misfit *rowMisfit
			if errors.As(err, &misfit) {
				err = misfit.between(ifaceMod, objectMod, env)
			}
			return WrapInferError(err, ifaceSym)
		}
	}

	if len(missingFields) > 0 {
		errs := &InferenceErrors{}
		sort.Strings(missingFields)
		for _, field := range missingFields {
			fieldScheme, _ := ifaceMod.SchemeOf(field)
			msg := fmt.Sprintf("object %s is missing `%s`, required by interface %s", objectMod, fieldSignature(field, fieldScheme), ifaceMod)
			if x := objectMod.Origin().conditional[field]; x != nil {
				msg += fmt.Sprintf(": only %s has one, and a type implements an interface for all of its instances or none", x.header())
			}
			errs.Add(WrapInferError(errors.New(msg), ifaceSym))
		}
		return errs
	}

	return nil
}

// constructorParams returns the constructor's parameters, and its trailing
// block, if any: an explicit new()'s, or else the fields callers set, of which
// the last block field is the trailing block, as in any parameter list.
func (c *ObjectDecl) constructorParams() (params []*FieldDecl, block *FieldDecl) {
	if newDecl := c.findNewConstructor(); newDecl != nil {
		return newDecl.Args, newDecl.BlockParam
	}
	return splitBlockParams(c.extractConstructorParameters())
}

// extractConstructorParameters returns the fields that are the implicit
// constructor's parameters: the public ones, and the private ones that are
// required (they have no default).
func (c *ObjectDecl) extractConstructorParameters() []*FieldDecl {
	var params []*FieldDecl

	for _, form := range c.Value.Forms {
		if field, ok := form.(*FieldDecl); ok {
			// Skip function fields. Look through the Coerce inference wraps
			// some of them in: this also runs at eval, after inference, and
			// must find the same parameters the constructor type was built
			// from.
			if field.funDecl() != nil {
				continue
			}

			// Include public non-function fields as constructor parameters
			if field.Visibility == PublicVisibility {
				params = append(params, field)
				continue
			}

			// Include private fields that are required (no default value)
			if field.Visibility == PrivateVisibility && field.Value == nil {
				params = append(params, field)
			}
		}
	}

	return params
}

// buildConstructorType creates a function type for the constructor based on the parameters
func (c *ObjectDecl) buildConstructorType(ctx context.Context, env hm.Env, params []*FieldDecl, blockParam *FieldDecl, objectType *Type, fresh hm.Fresher) (*hm.FunctionType, error) {
	fnDecl := FunctionBase{
		Args:       params,
		BlockParam: blockParam,
		// The constructor's parameters have the types they're declared
		// with, not type variables of their own: the implicit one's are
		// the type's fields, with the fields' types, and an explicit
		// new()'s have one type each too, which a field they're stored in
		// shares. (A generic type's constructor is generic in the type's
		// own parameters only; see the end of this function.)
		paramsAreFields: true,
	}
	signatureCtx := contextWithInferFunctionControlBoundary(ctx)
	argEnv := env.Clone()
	args, directives, docStrings, err := fnDecl.declareFunctionSignatureArguments(signatureCtx, argEnv, fresh)
	if err != nil {
		return nil, declareConstructorError(objectType, "Constructor.Declare", err)
	}
	// The constructor's type outlives argEnv: its parameters' weak
	// variables live as long as the type.
	for _, p := range params {
		// The header resolves annotations outside the type. Save that
		// meaning before a nested declaration can shadow it when the
		// field or explicit new() argument is checked in the body.
		if p.Type_ != nil {
			p.declaredType = p.GetInferredType()
		}
		objectType.keepWeakCells(p)
	}
	argsRec := NewRecordType("", args...)
	argsRec.Directives = directives
	argsRec.DocStrings = docStrings
	argsRec.Defaulted = defaultedParams(params)
	argsRec.Required = requiredVarParams(params)
	markBlockParams(argsRec, params, blockParam)

	ctor := c.ctorEffects(params, blockParam)
	for i, p := range params {
		if p.BlockField {
			t, _ := argsRec.Fields[i].Value.Type()
			argsRec.Fields[i].Value = hm.NewScheme(nil, ctor.keptBlockType(t, p.Name.Name))
		}
	}

	constructorType := hm.NewFnType(argsRec, hm.NonNullType{Type: objectType.selfInstance()})
	if blockParam != nil {
		var blockParamType hm.Type
		if blockParam.BlockField {
			// It is a field too: declared as the other parameters are.
			blockParamType, err = blockParam.DeclareSignature(signatureCtx, argEnv, fresh)
			blockParam.declaredType = blockParamType
			objectType.keepWeakCells(blockParam)
			blockParamType = ctor.keptBlockType(blockParamType, blockParam.Name.Name)
		} else {
			blockParamType, err = blockParam.Type_.Infer(signatureCtx, env, fresh)
		}
		if err != nil {
			return nil, declareConstructorError(objectType, "Constructor.Declare block parameter", err)
		}
		// One defaulting to null is a function that may be null; that
		// callers may leave it out says so.
		blockType := fnTypeOf(blockParamType)
		if blockType == nil {
			return nil, fmt.Errorf("%s Constructor.Declare: block parameter must be a function type, got %T", objectType.Named, blockParamType)
		}
		constructorType.SetBlock(blockType)
		constructorType.SetBlockOptional(blockParam.Value != nil)
	}
	constructorType.SetEffect(ctor.fnEffects().latent)
	if c.findNewConstructor() != nil {
		// An explicit new()'s function-typed parameters are effect
		// variables. The implicit constructor's parameters are fields, so
		// it keeps what's passed for them (see keptBlockType).
		ctor.attachParamEffects(argsRec, constructorType.Block())
	}
	if objectType.IsGeneric() {
		// A generic type's constructor is generic in its parameters:
		// each call picks them, as a generic function's does.
		constructorType = constructorType.Apply(flexibleParams(objectType)).(*hm.FunctionType)
	}
	return constructorType, nil
}

// declareConstructorError says what declaring t's constructor was at when err
// happened, unless err says where it is itself.
func declareConstructorError(t *Type, step string, err error) error {
	var located *InferError
	if errors.As(err, &located) {
		return err
	}
	return fmt.Errorf("%s %s: %w", t.Named, step, err)
}

// ctorEffects returns the effect bookkeeping for the type's constructor.
func (c *ObjectDecl) ctorEffects(params []*FieldDecl, blockParam *FieldDecl) *FunctionBase {
	if c.ctorFn == nil {
		c.ctorFn = &FunctionBase{Args: params, BlockParam: blockParam, EffectName: c.Name.Name}
	}
	return c.ctorFn
}

// withNewBody enters the body of the new() of the type called name: a function
// that declares no row, and can't. So it handles what it emits, and what it
// calls emits stops there.
func withNewBody(ctx context.Context, name string) context.Context {
	return withEmitScope(ctx, &emitScope{kind: esFn, name: name, noRow: "new() can't declare what it emits"})
}

// inferNewConstructor infers the body of an explicit new() constructor
func (c *ObjectDecl) inferNewConstructor(ctx context.Context, newDecl *NewConstructorDecl, env hm.Env, fresh hm.Fresher) error {
	constructorCtx := contextWithInferFunctionControlBoundary(ctx)

	// Create an environment with the constructor args in scope
	newEnv := env.Clone().(*OverlayTypeScope)
	// Argument defaults run after the field defaults, against the fields as
	// those leave them, and are scoped like them (see field_defaults.go).
	argCtx := withNewParams(constructorCtx, c.Inferred, unavailableInDefaults(c.instanceForms(), true))
	for _, arg := range newDecl.Args {
		// Fully infer constructor arguments here so default expressions are
		// validated during normal inference. Declaration may have recorded the
		// signature without checking computed defaults.
		argType, err := arg.Infer(argCtx, newEnv, fresh)
		if err != nil {
			return fmt.Errorf("inferring new() arg %s: %w", arg.Name.Name, err)
		}
		if argFn := fnTypeOf(argType); argFn != nil && c.ctorFn != nil {
			argFn.SetEffect(c.ctorFn.paramEffect(arg.Name.Name))
		}
		newEnv.Add(arg.Name.Name, hm.NewScheme(nil, argType))
	}

	effCtx := constructorCtx
	if c.ctorFn != nil {
		// new() owns its receiver like a method does.
		effCtx, _ = withEffFrame(effCtx, c.ctorFn.fnEffects().latent.reset(), newEnv, c.Inferred)
	}
	effCtx = withNewBody(effCtx, c.Name.Name)

	ctor := c.ctorFn
	if ctor == nil {
		ctor = &FunctionBase{Args: newDecl.Args, BlockParam: newDecl.BlockParam, EffectName: c.Name.Name}
	}
	defCtx := withNewParams(withEmitScope(effCtx, &emitScope{kind: esLazy, why: "new() can't declare what it emits"}),
		c.Inferred, unavailableInDefaults(c.instanceForms(), true))
	if err := ctor.inferNamedBlockDefaults(defCtx, env, newEnv, fresh); err != nil {
		return err
	}
	if newDecl.BlockParam != nil {
		var blockType hm.Type
		if c.ConstructorFnType != nil && c.ConstructorFnType.Block() != nil {
			blockType = c.ConstructorFnType.Block()
		} else {
			var err error
			blockType, err = newDecl.BlockParam.Type_.Infer(constructorCtx, env, fresh)
			if err != nil {
				return fmt.Errorf("inferring new() block parameter %s: %w", newDecl.BlockParam.Name.Name, err)
			}
		}
		// The default block runs with the parameter defaults, and is
		// scoped like them.
		if want, ok := blockType.(*hm.FunctionType); ok {
			if err := ctor.inferBlockDefault(defCtx, newEnv, fresh, want); err != nil {
				return err
			}
			if ctor.blockNullable() {
				blockType = hm.MakeNullable(want)
			}
		}
		newEnv.Add(newDecl.BlockParam.Name.Name, hm.NewScheme(nil, blockType))
	}

	// Infer the new() body with a constructor return target. Constructors are
	// function boundaries for break/continue just like ordinary functions.
	returnTarget := NewInferControlTarget(ReturnFrame)
	bodyCtx := contextWithInferReturnTarget(effCtx, returnTarget)
	bodyType, err := newDecl.BodyBlock.Infer(bodyCtx, newEnv, fresh)
	if err != nil {
		return fmt.Errorf("inferring new() body: %w", err)
	}

	// The new() body must return the object type
	expectedType := hm.NonNullType{Type: c.Inferred.selfInstance()}
	if _, err := hm.Assignable(bodyType, expectedType); err != nil {
		errorNode := Node(newDecl.BodyBlock)
		if len(newDecl.BodyBlock.Forms) > 0 {
			errorNode = newDecl.BodyBlock.Forms[len(newDecl.BodyBlock.Forms)-1]
		}
		return NewInferError(
			fmt.Errorf("new() must return %s, got %s", expectedType.Name(), bodyType.Name()),
			errorNode,
		)
	}

	for _, ret := range collectReturnStatements(newDecl.BodyBlock, returnTarget) {
		retType := returnValueType(ret)
		if retType == nil {
			continue
		}
		if _, err := hm.Assignable(retType, expectedType); err != nil {
			return NewInferError(
				fmt.Errorf("new() must return %s, got %s", expectedType, retType),
				ret.Value,
			)
		}
	}

	ctor.fnEffects().latent.checked = true
	return nil
}

func (c *ObjectDecl) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	return WithEvalErrorHandling(ctx, c, func() (Value, error) {
		if c.Inferred == nil {
			panic(fmt.Errorf("ObjectDecl.Eval: object %q has not been inferred", c.Name.Name))
		}

		// Find explicit new() or derive constructor from fields
		constructorParams, constructorBlockParam := c.constructorParams()
		var newBody *Block
		if newDecl := c.findNewConstructor(); newDecl != nil {
			newBody = newDecl.BodyBlock
		}

		var blockParamName string
		var blockField *FieldDecl
		var defaultBlock *BlockArg
		if constructorBlockParam != nil {
			blockParamName = constructorBlockParam.Name.Name
			defaultBlock, _ = constructorBlockParam.Value.(*BlockArg)
			if constructorBlockParam.BlockField {
				blockField = constructorBlockParam
			}
		}

		// Create a constructor function that evaluates the object body when called
		constructor := &ConstructorFunction{
			Closure:         scope,
			ObjectName:      c.Name.Name,
			Parameters:      constructorParams,
			BlockParamName:  blockParamName,
			DefaultBlock:    defaultBlock,
			BlockField:      blockField,
			ObjectType:      c.Inferred,
			ObjectBodyForms: c.bodyFormsWithoutNew(),
			FnType:          c.ConstructorFnType,
			NewBody:         newBody,
			extensions:      evalExtensions(c.Inferred, scope),
		}
		for _, members := range constructor.extensions {
			constructor.ObjectBodyForms = append(constructor.ObjectBodyForms, members.bodyForms()...)
		}

		// Add the constructor to the evaluation environment
		scope.Bind(c.Name.slot(), constructor, c.Visibility)
		scope.BindConstructor(c.Inferred, constructor)

		// Evaluate static members (self { } blocks) into the type's statics
		// namespace. Bound after the constructor so a static may reference the
		// type's name (its constructor) through the shared closure.
		if err := evalStatics(ctx, c.Inferred, c.Value, scope); err != nil {
			return nil, err
		}

		return constructor, nil
	})
}

func (c *ObjectDecl) Walk(fn func(Node) bool) {
	if !fn(c) {
		return
	}
	for _, d := range c.Directives {
		d.Walk(fn)
	}
	c.Value.Walk(fn)
}

type EnumDecl struct {
	InferredTypeHolder
	Name       *Symbol
	Values     []*Symbol
	Visibility Visibility
	Directives []*DirectiveApplication
	DocString  string
	Loc        *SourceLocation

	Inferred *Type
}

var _ Node = &EnumDecl{}
var _ Evaluator = &EnumDecl{}

func (e *EnumDecl) DeclaredSymbols() []string {
	return []string{e.Name.Name}
}

func (e *EnumDecl) ReferencedSymbols() []string {
	return nil // Enum declarations don't reference other symbols
}

func (e *EnumDecl) Body() hm.Expression { return nil }

func (e *EnumDecl) GetSourceLocation() *SourceLocation { return e.Loc }

var _ Hoister = &EnumDecl{}

func (e *EnumDecl) Hoist(ctx context.Context, env hm.Env, fresh hm.Fresher, pass int) error {
	mod, ok := env.(TypeScope)
	if !ok {
		return fmt.Errorf("EnumDecl.Hoist: environment does not support module operations")
	}

	enumType, declareErr := declareLocalType(ctx, mod, e.Name.Name, EnumKind)
	if declareErr != nil {
		return WrapInferError(declareErr, e.Name)
	}

	e.Inferred = enumType
	e.SetInferredType(enumType)
	if e.DocString != "" {
		mod.SetDocString(e.Name.Name, e.DocString)
	}

	// Add the enum's namespace to the environment so it can be referenced.
	// Its members are filled in below, in pass 1.
	enumScheme := hm.NewScheme(nil, typeNameValueType(enumType))
	env.Add(e.Name.Name, enumScheme)
	// Carry the declaration's visibility so the enum's value binding is exported
	// across a module boundary (the eval side binds it with e.Visibility). Without
	// this it defaults to private and an importer can't reach it unqualified.
	mod.SetVisibility(e.Name.Name, e.Visibility)

	// The values depend on nothing but the enum itself, so declare them
	// with its name, in pass 0: constants (inferred before pass 1) may
	// already hand string literals to the enum, which are checked against
	// its values (checkLiterals). Repeating this in pass 1 is harmless.
	{
		// Add each enum value as a field in the enum module
		for _, value := range e.Values {
			// Each enum value has the type of the enum itself (not wrapped)
			valueScheme := hm.NewScheme(nil, NonNull(enumType))
			enumType.Add(value.Name, valueScheme)
			enumType.SetVisibility(value.Name, PublicVisibility)

		}

		// Add the values() method that returns all enum values as a list
		valuesType := hm.NewScheme(nil, NonNull(ListOf(NonNull(enumType))))
		enumType.Add("values", valuesType)
		enumType.SetVisibility("values", PublicVisibility)
		enumNamespaceType(enumType)
	}

	return nil
}

func (e *EnumDecl) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	mod, ok := env.(TypeScope)
	if !ok {
		return nil, fmt.Errorf("EnumDecl.Infer: environment does not support module operations")
	}

	enumType, declareErr := declareLocalType(ctx, mod, e.Name.Name, EnumKind)
	if declareErr != nil {
		return nil, WrapInferError(declareErr, e.Name)
	}
	if e.DocString != "" {
		mod.SetDocString(e.Name.Name, e.DocString)
	}

	e.Inferred = enumType
	e.SetInferredType(enumType)

	return enumType, nil
}

func (e *EnumDecl) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	// Create a module value for the enum
	enumModule := NewObject(e.Inferred)

	// Add each enum value to the module. They are public, as the type
	// declares them (see Hoist) and as a schema enum's are: an importer binds
	// them unqualified from the enum's public bindings.
	enumValues := make([]Value, len(e.Values))
	for i, value := range e.Values {
		enumVal := EnumValue{
			Val:      value.Name,
			EnumType: e.Inferred,
		}
		enumModule.Values[value.Name] = enumVal
		enumModule.Visibilities[value.Name] = PublicVisibility
		enumValues[i] = enumVal
	}

	// Add the values() method that returns all enum values as a list
	enumModule.Values["values"] = ListValue{
		Elements: enumValues,
		ElemType: NonNull(e.Inferred),
	}
	enumModule.Visibilities["values"] = PublicVisibility

	// Register the enum module in the environment
	scope.Bind(e.Name.slot(), enumModule, e.Visibility)

	return enumModule, nil
}

func (e *EnumDecl) Walk(fn func(Node) bool) {
	if !fn(e) {
		return
	}
	for _, d := range e.Directives {
		d.Walk(fn)
	}
	// Enum values are just symbols, no need to walk them
}

type ScalarDecl struct {
	InferredTypeHolder
	Name       *Symbol
	Value      *Block // optional body: method members and an optional new() hook
	Visibility Visibility
	DocString  string
	Directives []*DirectiveApplication
	Loc        *SourceLocation

	Inferred          *Type
	ConstructorFnType *hm.FunctionType // set when the body declares new()
}

var _ Node = &ScalarDecl{}
var _ Evaluator = &ScalarDecl{}

func (s *ScalarDecl) DeclaredSymbols() []string {
	return []string{s.Name.Name}
}

func (s *ScalarDecl) ReferencedSymbols() []string {
	var symbols []string
	for _, directive := range s.Directives {
		symbols = append(symbols, directive.ReferencedSymbols()...)
	}
	if s.Value != nil {
		symbols = append(symbols, s.Value.ReferencedSymbols()...)
	}
	return symbols
}

func (s *ScalarDecl) Body() hm.Expression {
	if s.Value == nil {
		return nil
	}
	return s.Value
}

func (s *ScalarDecl) GetSourceLocation() *SourceLocation { return s.Loc }

var _ Hoister = &ScalarDecl{}

// validateScalarBodyForms enforces that a scalar body declares only methods
// (function-shaped members) and at most one new() hook. Scalars carry no
// state beyond their underlying string, so stored fields are rejected.
func (s *ScalarDecl) validateScalarBodyForms() error {
	sawNew := false
	for _, form := range s.Value.Forms {
		switch f := form.(type) {
		case *NewConstructorDecl:
			if sawNew {
				return NewInferError(fmt.Errorf("scalar %s declares more than one new()", s.Name.Name), f)
			}
			sawNew = true
		case *FieldDecl:
			if f.Name.Name == "new" {
				vis := "pub"
				if f.Visibility == PrivateVisibility {
					vis = "let"
				}
				return NewInferError(
					fmt.Errorf("'new' is a constructor, not a method; use `new(...) { ... }` without `%s` or a return type", vis),
					f,
				)
			}
			if _, isFun := f.Value.(*FunDecl); !isFun {
				return NewInferError(
					fmt.Errorf("scalar member %q must be a method; scalars carry no fields beyond their underlying string", f.Name.Name),
					f,
				)
			}
		case *SelfBlockDecl:
			// Static members live on the meta-type, validated and processed
			// separately (see staticForms). Unlike instances, the type-object is
			// real state, so static stored fields are allowed here.
		default:
			return NewInferError(fmt.Errorf("scalar bodies may only declare methods, new(), and a self { } block"), form)
		}
	}
	return nil
}

// buildScalarConstructorType computes the type of the constructor function
// derived from a scalar's new() hook: exactly one non-null String parameter,
// returning the non-null scalar.
func (s *ScalarDecl) buildScalarConstructorType(ctx context.Context, env hm.Env, newDecl *NewConstructorDecl, fresh hm.Fresher) (*hm.FunctionType, error) {
	if newDecl.BlockParam != nil {
		return nil, NewInferError(fmt.Errorf("scalar new() cannot take a block parameter"), newDecl)
	}
	if len(newDecl.Args) != 1 {
		return nil, NewInferError(fmt.Errorf("scalar new() must take exactly one String! parameter"), newDecl)
	}
	arg := newDecl.Args[0]
	if arg.Value != nil {
		return nil, NewInferError(fmt.Errorf("scalar new() parameter cannot have a default"), arg)
	}

	fnDecl := FunctionBase{Args: newDecl.Args}
	signatureCtx := contextWithInferFunctionControlBoundary(ctx)
	argEnv := env.Clone()
	args, directives, docStrings, err := fnDecl.declareFunctionSignatureArguments(signatureCtx, argEnv, fresh)
	if err != nil {
		return nil, fmt.Errorf("%s new(): %w", s.Name.Name, err)
	}
	argsRec := NewRecordType("", args...)
	argsRec.Directives = directives
	argsRec.DocStrings = docStrings

	argType, _ := argsRec.Fields[0].Value.Type()
	if nn, ok := argType.(hm.NonNullType); !ok || nn.Type != StringType {
		return nil, NewInferError(
			fmt.Errorf("scalar new() parameter must be String!, got %s", argType),
			arg,
		)
	}

	return hm.NewFnType(argsRec, hm.NonNullType{Type: s.Inferred}), nil
}

// inferScalarNew infers the body of a scalar's new() hook. Unlike an object
// constructor, the hook computes the scalar's canonical *underlying string*
// (the runtime wraps it into the scalar value), so the body must return
// String! — and `self` is unavailable, since no value exists yet.
func (s *ScalarDecl) inferScalarNew(ctx context.Context, newDecl *NewConstructorDecl, env hm.Env, fresh hm.Fresher) error {
	var selfErr error
	newDecl.BodyBlock.Walk(func(n Node) bool {
		if _, ok := n.(*SelfKeyword); ok {
			selfErr = NewInferError(fmt.Errorf("self is not available in scalar new(); use the parameter instead"), n)
			return false
		}
		return true
	})
	if selfErr != nil {
		return selfErr
	}

	constructorCtx := contextWithInferFunctionControlBoundary(ctx)
	newEnv := env.Clone().(*OverlayTypeScope)
	arg := newDecl.Args[0]
	argType, err := arg.Infer(withParamDecl(constructorCtx, true), newEnv, fresh)
	if err != nil {
		return fmt.Errorf("inferring new() arg %s: %w", arg.Name.Name, err)
	}
	newEnv.Add(arg.Name.Name, hm.NewScheme(nil, argType))

	returnTarget := NewInferControlTarget(ReturnFrame)
	bodyCtx := contextWithInferReturnTarget(withNewBody(constructorCtx, s.Name.Name), returnTarget)
	bodyType, err := newDecl.BodyBlock.Infer(bodyCtx, newEnv, fresh)
	if err != nil {
		return fmt.Errorf("inferring new() body: %w", err)
	}

	expectedType := hm.NonNullType{Type: StringType}
	if _, err := hm.Assignable(bodyType, expectedType); err != nil {
		errorNode := Node(newDecl.BodyBlock)
		if len(newDecl.BodyBlock.Forms) > 0 {
			errorNode = newDecl.BodyBlock.Forms[len(newDecl.BodyBlock.Forms)-1]
		}
		return NewInferError(
			fmt.Errorf("scalar new() must return String!, got %s", bodyType.Name()),
			errorNode,
		)
	}
	for _, ret := range collectReturnStatements(newDecl.BodyBlock, returnTarget) {
		retType := returnValueType(ret)
		if retType == nil {
			continue
		}
		if _, err := hm.Assignable(retType, expectedType); err != nil {
			return NewInferError(
				fmt.Errorf("scalar new() must return String!, got %s", retType),
				ret.Value,
			)
		}
	}
	return nil
}

func (s *ScalarDecl) Hoist(ctx context.Context, env hm.Env, fresh hm.Fresher, pass int) error {
	mod, ok := env.(TypeScope)
	if !ok {
		return fmt.Errorf("ScalarDecl.Hoist: environment does not support module operations")
	}

	scalarType, declareErr := declareLocalType(ctx, mod, s.Name.Name, ScalarKind)
	if declareErr != nil {
		return WrapInferError(declareErr, s.Name)
	}

	s.Inferred = scalarType
	s.SetInferredType(scalarType)
	scalarType.methods = declaredMethods(formsWithoutNew(s.Value))

	if s.DocString != "" {
		mod.SetDocString(s.Name.Name, s.DocString)
		scalarType.SetTypeDocString(s.DocString)
	}
	if len(s.Directives) > 0 {
		mod.SetDirectives(s.Name.Name, s.Directives)
	}

	// The scalar's value binding. A scalar with new() binds its constructor
	// function instead (added in pass 1 below). Otherwise the name is the
	// scalar's namespace, typed as its meta-type: it holds the scalar's
	// statics. It is not a value of the scalar.
	newDecl := findNewConstructorIn(s.Value)
	if newDecl == nil {
		scalarScheme := hm.NewScheme(nil, typeNameValueType(scalarType))
		env.Add(s.Name.Name, scalarScheme)
		mod.SetVisibility(s.Name.Name, s.Visibility)
	}

	if s.Value == nil {
		return nil
	}

	// Pass 0 must only register the type name; see ObjectDecl.Hoist.
	if pass == 0 {
		return nil
	}

	if err := s.validateScalarBodyForms(); err != nil {
		return err
	}

	inferTypeScope := &OverlayTypeScope{
		primary: scalarType,
		lexical: env.(TypeScope),
	}

	// self resolves to the non-null scalar inside method bodies.
	scalarType.SetDynamicScopeType(hm.NonNullType{Type: scalarType})

	if newDecl != nil {
		ctorType, err := s.buildScalarConstructorType(ctx, inferTypeScope, newDecl, fresh)
		if err != nil {
			return err
		}
		s.ConstructorFnType = ctorType
		env.Add(s.Name.Name, hm.NewScheme(nil, ctorType))
		mod.SetVisibility(s.Name.Name, s.Visibility)
	}

	// Hoist member signatures onto the scalar type so methods can
	// forward-reference each other and other types.
	for _, form := range formsWithoutNew(s.Value) {
		if hoister, ok := form.(Hoister); ok {
			if err := hoister.Hoist(ctx, inferTypeScope, fresh, 0); err != nil {
				return err
			}
		}
	}

	// Hoist static members (self { } blocks) onto the scalar's meta-type.
	if err := hoistStatics(ctx, scalarType, s.Value, env, fresh); err != nil {
		return err
	}

	return nil
}

func (s *ScalarDecl) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	// Like a type body (see ObjectDecl.Infer), a scalar body runs when the
	// scalar is used, not where it is declared: `return`/`break`/`continue`
	// in it can't reach an enclosing function or loop.
	ctx = contextWithInferFunctionControlBoundary(ctx)
	mod, ok := env.(TypeScope)
	if !ok {
		return nil, fmt.Errorf("ScalarDecl.Infer: environment does not support module operations")
	}

	scalarType, declareErr := declareLocalType(ctx, mod, s.Name.Name, ScalarKind)
	if declareErr != nil {
		return nil, WrapInferError(declareErr, s.Name)
	}
	if s.DocString != "" {
		mod.SetDocString(s.Name.Name, s.DocString)
		scalarType.SetTypeDocString(s.DocString)
	}
	if len(s.Directives) > 0 {
		mod.SetDirectives(s.Name.Name, s.Directives)
	}

	s.Inferred = scalarType
	s.SetInferredType(scalarType)

	// Validate directive applications
	for _, directive := range s.Directives {
		if _, err := directive.Infer(ctx, env, fresh); err != nil {
			return nil, fmt.Errorf("ScalarDecl.Infer: directive validation: %w", err)
		}
	}

	if s.Value == nil {
		return scalarType, nil
	}

	// Body-form validation happens in Hoist pass 1 (which always precedes
	// Infer for type declarations); re-validating here would double-report.

	inferTypeScope := &OverlayTypeScope{
		primary: scalarType,
		lexical: env.(TypeScope),
	}
	scalarType.SetDynamicScopeType(hm.NonNullType{Type: scalarType})

	// Like an object type's, a scalar's code is sealed (see ObjectDecl.Infer).
	ctx = withTypeBodyEffFrame(ctx, scalarType, scalarType, inferTypeScope, s)
	typeFr := effFrameFrom(ctx)
	if _, err := InferFormsWithPhases(ctx, formsWithoutNew(s.Value), inferTypeScope, fresh); err != nil {
		return nil, err
	}

	// Infer static members (self { } blocks) against the meta-type.
	if err := inferStatics(ctx, scalarType, s.Value, env, fresh); err != nil {
		return nil, err
	}

	if newDecl := findNewConstructorIn(s.Value); newDecl != nil {
		if err := s.inferScalarNew(ctx, newDecl, inferTypeScope, fresh); err != nil {
			return nil, err
		}
	}
	// Check the scalar's reads of outer null narrowings (see ObjectDecl.Infer).
	exitNarrowBody(ctx, typeFr)

	// A scalar's methods, new() hook and statics are kept once per declared
	// type, which a scalar declared in a generic type is not (see
	// sharedStateError). Reported last, like an object type's statics.
	if len(s.Value.Forms) > 0 {
		if err := sharedStateError(ctx, scalarType, "a body", "methods, new() and statics"); err != nil {
			return scalarType, NewInferError(err, s.Value.Forms[0])
		}
	}

	return scalarType, nil
}

func (s *ScalarDecl) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	return WithEvalErrorHandling(ctx, s, func() (Value, error) {
		newDecl := findNewConstructorIn(s.Value)

		var evalScope ValueScope
		if s.Value != nil {
			// Evaluate method members into a methods object hung off the *Type,
			// where Select.Eval dispatches them for ScalarValue receivers. The
			// members' shared closure overlays the methods object itself, so
			// sibling methods see each other by bare name.
			methods := NewObject(s.Inferred)
			evalScope = CreateOverlayValueScope(methods, scope)
			for _, form := range formsWithoutNew(s.Value) {
				if _, err := EvalNode(ctx, evalScope, form); err != nil {
					return nil, err
				}
			}
			// Methods are dynamic: a bare sibling call inside a method body
			// re-dispatches through the receiver (see FunctionValue.Call).
			for _, kv := range methods.Bindings(PrivateVisibility) {
				if fnVal, ok := kv.Value.(FunctionValue); ok {
					fnVal.IsDynamic = true
					methods.Bind(kv.Key, fnVal, PublicVisibility)
				}
			}
			s.Inferred.SetScalarMethods(methods)
		}

		// evalScalarStatics evaluates the self { } members into the scalar's
		// statics namespace. Deferred until after the scalar's name is bound so
		// a static stored field like `empty: Tag! = Tag("")` can construct the
		// scalar. Closed over the outer scope, not the instance-methods scope, so
		// statics never see instance members by bare name.
		evalScalarStatics := func() error {
			return evalStatics(ctx, s.Inferred, s.Value, scope)
		}

		if newDecl != nil {
			// The new() hook computes the canonical underlying string; the
			// runtime wraps it (see runScalarHook). It runs with no self —
			// deliberately not IsDynamic, so a caller's dynamic scope can
			// never be mistaken for a receiver.
			argName := newDecl.Args[0].Name.Name
			hookArgs := NewRecordType("", Keyed[*hm.Scheme]{
				Key:   argName,
				Value: hm.NewScheme(nil, hm.NonNullType{Type: StringType}),
			})
			hook := FunctionValue{
				Args:    []string{argName},
				Body:    newDecl.BodyBlock,
				Closure: evalScope,
				FnType:  hm.NewFnType(hookArgs, hm.NonNullType{Type: StringType}),
			}
			s.Inferred.SetScalarHook(hook, argName)

			ctor := ScalarConstructor{
				ScalarType: s.Inferred,
				FnType:     s.ConstructorFnType,
				ArgName:    argName,
			}
			scope.Bind(s.Name.slot(), ctor, s.Visibility)
			if err := evalScalarStatics(); err != nil {
				return nil, err
			}
			return ctor, nil
		}

		// No constructor: the scalar's name binds its namespace object.
		scalarModule := NewObject(s.Inferred)
		scope.Bind(s.Name.slot(), scalarModule, s.Visibility)
		if err := evalScalarStatics(); err != nil {
			return nil, err
		}
		// The name is typed as the scalar's meta-type, which holds its
		// statics (see Hoist), so as a value it is the statics namespace:
		// `let ns = Tag; ns.sep` reads it.
		if statics := s.Inferred.Statics(); statics != nil {
			scope.Bind(s.Name.slot(), statics, s.Visibility)
			return statics, nil
		}
		return scalarModule, nil
	})
}

func (s *ScalarDecl) Walk(fn func(Node) bool) {
	if !fn(s) {
		return
	}
	for _, d := range s.Directives {
		d.Walk(fn)
	}
	if s.Value != nil {
		s.Value.Walk(fn)
	}
}

type InterfaceDecl struct {
	InferredTypeHolder
	Name           *Symbol
	TypeParams     []*TypeParam
	Value          *Block
	Implements     []*Symbol
	ImplementsArgs [][]TypeNode
	Visibility     Visibility
	Directives     []*DirectiveApplication
	DocString      string
	Loc            *SourceLocation

	Inferred *Type
}

var _ Node = &InterfaceDecl{}
var _ Evaluator = &InterfaceDecl{}

func (i *InterfaceDecl) DeclaredSymbols() []string {
	return []string{i.Name.Name}
}

func (i *InterfaceDecl) ReferencedSymbols() []string {
	var symbols []string
	for _, parent := range i.Implements {
		symbols = append(symbols, parent.Name)
	}
	// Interface declarations reference symbols from their body (the Block)
	symbols = append(symbols, i.Value.ReferencedSymbols()...)
	return symbols
}

func (i *InterfaceDecl) Body() hm.Expression { return i.Value }

func (i *InterfaceDecl) GetSourceLocation() *SourceLocation { return i.Loc }

var _ Hoister = &InterfaceDecl{}

func (i *InterfaceDecl) Hoist(ctx context.Context, env hm.Env, fresh hm.Fresher, pass int) error {
	mod, ok := env.(TypeScope)
	if !ok {
		return fmt.Errorf("InterfaceDecl.Hoist: environment does not support module operations")
	}

	iface, declareErr := declareLocalType(ctx, mod, i.Name.Name, InterfaceKind)
	if declareErr != nil {
		return WrapInferError(declareErr, i.Name)
	}
	if err := declareTypeParams(iface, i.TypeParams); err != nil {
		return err
	}
	inferVarianceOf(ctx, mod, fresh, iface, i, i.TypeParams)
	i.Inferred = iface
	i.SetInferredType(iface)
	if i.DocString != "" {
		mod.SetDocString(i.Name.Name, i.DocString)
		iface.SetTypeDocString(i.DocString)
	}

	// Pass 0: Register the interface type.
	if pass == 0 {
		// Add the interface type to the environment so it can be referenced.
		// As a value the name is the interface's namespace, never an
		// instance of it.
		interfaceScheme := hm.NewScheme(nil, typeNameValueType(iface))
		env.Add(i.Name.Name, interfaceScheme)
		// Carry the declaration's visibility so the interface's value binding is
		// exported across a module boundary (the eval side binds it with
		// i.Visibility); otherwise it defaults to private.
		mod.SetVisibility(i.Name.Name, i.Visibility)
		return nil
	}

	ctx = withTypeDeclParams(ctx, iface, i.TypeParams)

	// Link parent interfaces after all type names have been registered by
	// pass 0. Reuse the implementers index used by objects so inline
	// fragments and downstream subtyping see this interface as well.
	if len(i.Implements) > 0 {
		links, err := planImplements(ctx, mod, fresh, iface, i.Implements, i.ImplementsArgs)
		if err != nil {
			return err
		}
		for _, link := range links {
			if link.super.IsGeneric() {
				iface.addGenericSuper(link.super, link.args)
				continue
			}
			iface.AddInterface(link.super)
			if link.local {
				link.super.AddImplementer(iface)
			}
		}
	}

	return i.hoistFields(ctx, mod, fresh)
}

// The interface's fields describe its public shape independently of its
// implements links. Never let a partial preview stand for an empty contract.
func (i *InterfaceDecl) hoistFields(ctx context.Context, mod TypeScope, fresh hm.Fresher) error {
	iface := i.Inferred
	iface.incompleteContract = true
	scope := &OverlayTypeScope{primary: iface, lexical: mod}
	for _, form := range i.Value.Forms {
		if hoister, ok := form.(Hoister); ok {
			if err := hoister.Hoist(ctx, scope, fresh, 0); err != nil {
				return err
			}
		}
	}
	iface.incompleteContract = false
	return nil
}

func (i *InterfaceDecl) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	return WithInferErrorHandling(i, func() (hm.Type, error) {
		mod, ok := env.(TypeScope)
		if !ok {
			return nil, fmt.Errorf("InterfaceDecl.Infer: environment does not support module operations")
		}

		iface, found := mod.LocalNamedType(i.Name.Name)
		if !found {
			return nil, fmt.Errorf("interface %s not found", i.Name.Name)
		}
		if ifaceType, ok := iface.(*Type); ok {
			ctx = withTypeDeclParams(ctx, ifaceType, i.TypeParams)
		}

		// Infer the interface fields using composite environment
		inferTypeScope := &OverlayTypeScope{
			primary: iface,
			lexical: env.(TypeScope),
		}

		// Use phased inference approach (like ObjectDecl) to avoid environment cloning
		if _, err := InferFormsWithPhases(ctx, i.Value.Forms, inferTypeScope, fresh); err != nil {
			return nil, err
		}

		if err := i.checkFieldsConcrete(iface.(*Type)); err != nil {
			return nil, err
		}
		if err := checkDeclaredVariance(iface.(*Type), i.TypeParams, i.Name); err != nil {
			return nil, err
		}

		i.Inferred = iface.(*Type)
		i.SetInferredType(iface)

		// Validate parent interface field compatibility once this interface's
		// own field signatures have been inferred.
		if len(i.Implements) > 0 {
			for _, parentSym := range i.Implements {
				if err := validateInterfaceExtension(i.Inferred, mod, parentSym); err != nil {
					return nil, err
				}
			}
			if err := checkGenericSupersAgree(i.Inferred, i.Name); err != nil {
				return nil, err
			}
		}

		// Set doc string
		if i.DocString != "" {
			mod.SetDocString(i.Name.Name, i.DocString)
			i.Inferred.SetTypeDocString(i.DocString)
		}

		return iface, nil
	})
}

// checkFieldsConcrete rejects an interface field whose type has a type
// variable, like `items: [a]!`. Each implementation would pick its own
// type for it, so a reader through the interface couldn't know which, and
// the variable would unify with anything it is used as: `let s:
// [String!]! = c.items` on an implementation holding Ints. (Methods are
// fine: their variables are generic parameters, picked per call.)
func (i *InterfaceDecl) checkFieldsConcrete(iface *Type) error {
	errs := &InferenceErrors{}
	for _, form := range i.Value.Forms {
		field, ok := form.(*FieldDecl)
		if !ok {
			continue
		}
		scheme, found := iface.LocalSchemeOf(field.Name.Name)
		if !found {
			continue
		}
		t, _ := scheme.Type()
		if fn := fnTypeOf(t); fn != nil {
			// A zero-arity member is read like a field; one taking
			// arguments is a method, generic per call.
			rec, _ := fn.Arg().(*RecordType)
			if fn.Block() != nil || rec == nil || len(rec.Fields) > 0 {
				continue
			}
			t = fn.Ret(false)
		}
		var vars []string
		for tv := range t.FreeTypeVar() {
			if slices.Contains(iface.typeParams, tv) {
				// The interface's own parameter: its instances say what
				// it is.
				continue
			}
			vars = append(vars, tv.String())
		}
		if len(vars) == 0 {
			continue
		}
		sort.Strings(vars)
		errs.Add(NewInferError(
			fmt.Errorf("interface field `%s` can't have a type variable (%s) in its type %s: each implementation would pick its own, so code reading it through %s couldn't know which; use a concrete type",
				field.Name.Name, strings.Join(vars, ", "), t, i.Name.Name),
			field,
		))
	}
	if errs.HasErrors() {
		if len(errs.Errors) == 1 {
			return errs.Errors[0]
		}
		return errs
	}
	return nil
}

// validateInterfaceExtension checks that a child interface satisfies every
// field declared by a parent interface it claims to implement.
func validateInterfaceExtension(child *Type, env TypeScope, parentSym *Symbol) error {
	parentType, err := lookupTypeRef(env, parentSym)
	if err != nil || parentType == nil {
		// Already raised in Hoist
		return nil
	}
	parentMod, ok := parentType.(*Type)
	if !ok || parentMod.Kind != InterfaceKind {
		return nil
	}
	if parentMod.IsGeneric() {
		inst, ok := child.genericSuperInstance(parentMod)
		if !ok {
			return nil
		}
		parentMod = inst
	}

	var missingFields []string
	for field, fieldScheme := range parentMod.Bindings(PrivateVisibility) {
		childScheme, has := child.SchemeOf(field)
		if !has {
			// A reserved field the runtime supplies may be left out; one
			// that's declared is checked like any other field.
			if isReservedInterfaceField(field, fieldScheme) {
				continue
			}
			missingFields = append(missingFields, field)
			continue
		}
		if parentMod.Visibility(field) == PublicVisibility && child.Visibility(field) == PrivateVisibility {
			// A child value widens to the parent, which reads the field.
			return WrapInferError(
				fmt.Errorf("field %q of interface %s is private (`let`), but interface %s makes it public", field, child, parentMod),
				parentSym,
			)
		}
		parentFieldType, _ := fieldScheme.Type()
		childFieldType, _ := childScheme.Type()
		if err := validateFieldImplementation(field, parentFieldType, childFieldType, parentMod, child); err != nil {
			var misfit *rowMisfit
			if errors.As(err, &misfit) {
				err = misfit.between(parentMod, child, env)
			}
			return WrapInferError(err, parentSym)
		}
	}

	if len(missingFields) > 0 {
		errs := &InferenceErrors{}
		sort.Strings(missingFields)
		for _, field := range missingFields {
			fieldScheme, _ := parentMod.SchemeOf(field)
			errs.Add(WrapInferError(
				fmt.Errorf("interface %s is missing `%s`, required by interface %s", child, fieldSignature(field, fieldScheme), parentMod),
				parentSym,
			))
		}
		return errs
	}
	return nil
}

func (i *InterfaceDecl) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	// Interfaces are pure type declarations - they don't have runtime values
	// Just register the interface module in the environment. It is the
	// interface's namespace, typed as its meta-type (see Hoist), so no type
	// pattern on the interface matches it.
	interfaceModule := NewObject(i.Inferred.MetaType())
	scope.Bind(i.Name.Name, interfaceModule, i.Visibility)
	return interfaceModule, nil
}

func (i *InterfaceDecl) Walk(fn func(Node) bool) {
	if !fn(i) {
		return
	}
	for _, d := range i.Directives {
		d.Walk(fn)
	}
	i.Value.Walk(fn)
}

type UnionDecl struct {
	InferredTypeHolder
	Name       *Symbol
	TypeParams []*TypeParam
	Members    []*Symbol
	// MemberArgs are the type arguments of the members that are generic
	// (`Lft[a]`), by index; nil if none.
	MemberArgs [][]TypeNode
	Visibility Visibility
	DocString  string
	// Declared is the body declaring the members, `union Msg { Start }`,
	// or nil if they are only named. Their types are declared by forms
	// beside the union (see union_bodies.go).
	Declared *UnionBody
	Loc      *SourceLocation

	Inferred *Type
}

var _ Node = &UnionDecl{}
var _ Evaluator = &UnionDecl{}
var _ Hoister = &UnionDecl{}

func (u *UnionDecl) DeclaredSymbols() []string {
	return []string{u.Name.Name}
}

func (u *UnionDecl) ReferencedSymbols() []string {
	symbols := make([]string, len(u.Members))
	for i, m := range u.Members {
		symbols[i] = m.Name
	}
	return symbols
}

func (u *UnionDecl) Body() hm.Expression { return nil }

func (u *UnionDecl) GetSourceLocation() *SourceLocation { return u.Loc }

func (u *UnionDecl) Hoist(ctx context.Context, env hm.Env, fresh hm.Fresher, pass int) error {
	mod, ok := env.(TypeScope)
	if !ok {
		return fmt.Errorf("UnionDecl.Hoist: environment does not support module operations")
	}

	unionMod, declareErr := declareLocalType(ctx, mod, u.Name.Name, UnionKind)
	if declareErr != nil {
		return WrapInferError(declareErr, u.Name)
	}
	if err := declareTypeParams(unionMod, u.TypeParams); err != nil {
		return err
	}
	inferVarianceOf(ctx, mod, fresh, unionMod, u, u.TypeParams)
	u.Inferred = unionMod
	u.SetInferredType(unionMod)
	if u.DocString != "" {
		mod.SetDocString(u.Name.Name, u.DocString)
	}

	if pass == 0 {
		// Pass 0: Register the union type so it can be referenced. As a
		// value the name is the union's namespace, never an instance of it.
		env.Add(u.Name.Name, hm.NewScheme(nil, typeNameValueType(unionMod)))
		// Carry the declaration's visibility so the union's value binding is
		// exported across a module boundary (the eval side binds it with
		// u.Visibility); otherwise it defaults to private.
		mod.SetVisibility(u.Name.Name, u.Visibility)
		return nil
	}

	// Pass 1: Link member names. This is still signature information; no
	// expression bodies are inferred.
	ctx = withTypeDeclParams(ctx, unionMod, u.TypeParams)
	return u.linkMembers(ctx, mod, fresh, unionMod)
}

// linkMembers checks every member, arguments included, before linking any:
// a rejected union must not become a supertype of its valid members.
func (u *UnionDecl) linkMembers(ctx context.Context, mod TypeScope, fresh hm.Fresher, unionMod *Type) error {
	var errs InferenceErrors
	members := resolveTypeRefs(mod, u.Members, ObjectKind, &errs)
	links := make([]unionMemberLink, 0, len(members))
	for idx, member := range members {
		if member == nil {
			continue
		}
		link, err := u.planUnionMember(ctx, mod, fresh, unionMod, member, idx)
		if err != nil {
			errs.addTypeErrors(err)
			continue
		}
		links = append(links, link)
	}
	// Infer checks the members again, and reports the same errors once.
	if errs.HasErrors() {
		return &errs
	}
	for _, link := range links {
		link.apply(unionMod)
	}
	return nil
}

func (u *UnionDecl) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	return WithInferErrorHandling(u, func() (hm.Type, error) {
		mod, ok := env.(TypeScope)
		if !ok {
			return nil, fmt.Errorf("UnionDecl.Infer: environment does not support module operations")
		}

		unionType, found := mod.LocalNamedType(u.Name.Name)
		if !found {
			return nil, fmt.Errorf("union %s not found", u.Name.Name)
		}

		unionMod := unionType.(*Type)
		ctx = withTypeDeclParams(ctx, unionMod, u.TypeParams)

		if err := u.linkMembers(ctx, mod, fresh, unionMod); err != nil {
			return nil, err
		}

		u.Inferred = unionMod
		u.SetInferredType(unionMod)

		if err := checkUnionVariance(unionMod, u.TypeParams, u.Name); err != nil {
			return nil, err
		}

		// Set doc string
		if u.DocString != "" {
			mod.SetDocString(u.Name.Name, u.DocString)
		}

		return unionMod, nil
	})
}

func (u *UnionDecl) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	// Unions are pure type declarations - register the union module, the
	// union's namespace, typed as its meta-type (see Hoist), so no type
	// pattern matches it.
	unionModule := NewObject(u.Inferred.MetaType())
	scope.Bind(u.Name.Name, unionModule, u.Visibility)
	return unionModule, nil
}

func (u *UnionDecl) Walk(fn func(Node) bool) {
	if !fn(u) {
		return
	}
	if u.Declared != nil {
		// The members are declared there, by the forms beside the union,
		// not referred to.
		return
	}
	for _, m := range u.Members {
		fn(m)
	}
}
