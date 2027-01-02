package dang

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"weak"

	"github.com/Khan/genqlient/graphql"
	"github.com/vito/dang/v2/pkg/hm"
	"github.com/vito/dang/v2/pkg/introspection"
)

type FunctionBase struct {
	InferredTypeHolder
	Args       []*FieldDecl
	BlockParam *FieldDecl // Optional block parameter (prefixed with &)
	Body       Node
	Directives []*DirectiveApplication
	Loc        *SourceLocation

	Inferred *hm.FunctionType
	// declared is the signature a function with a declared return type has
	// before its body is inferred: what its name stays bound to if the body
	// fails to type-check (assignFallbackType), so calls are still checked.
	declared *hm.FunctionType
	// generic is isGenericSignature(Inferred), worked out when Inferred is
	// set rather than for every function value made from it.
	generic bool
	// enclosingVars are the type variables of the generic functions the
	// function is written in, whose calls' type arguments its values see
	// (captureTypeArgs).
	enclosingVars hm.TypeVarSet
	// selfType is the instance of a generic type a method is written for
	// (see FunctionValue.selfType).
	selfType *Type
	// ownVars are the rigid variables the body has for the signature's
	// written variables, with shadowNotes saying what each that shadows an
	// enclosing declaration's is, and what the variable it shadows is, by
	// name, and shadowedBy which of its own shadows each of those (see
	// bodyVars).
	ownVars     hm.Subs
	shadowNotes map[string]string
	shadowedBy  map[string]string
	// owners say whose each of ownVars' variables is, for as long as the
	// declaration is held (see noteRigidOwner).
	owners map[hm.TypeVariable]*rigidOwner

	InferredScope TypeScope
	declFrame     TypeScope // enclosing frame, before binding parameters

	// ExpectedReturnType is set by checkArgumentType for bidirectional type inference
	ExpectedReturnType hm.Type

	// EffectName names the function in effect diagnostics.
	EffectName string
	effects    *fnEffects

	// paramsAreFields marks a constructor, whose parameters have one type
	// each (a field's, for the implicit one), not a generic function's.
	paramsAreFields bool

	// typeParams are the declared type parameters of a function with an
	// explicit list (see FunDecl.TypeParams), checked against its signature.
	typeParams []*TypeParam
	// emitsNodes is the row a function declares (FunDecl.Emits).
	emitsNodes []TypeNode
	// declName names the function in errors about them.
	declName string
}

// fnEffects holds a function's effect and the effect variables of its
// function-typed parameters, created once per declaration and shared by every
// function type built for it (hoisted signature, inferred type, the enclosing
// FieldDecl's annotation).
type fnEffects struct {
	latent *Effect
	params map[string]*Effect
}

func (f *FunctionBase) fnEffects() *fnEffects {
	if f.effects == nil {
		name := f.EffectName
		if name == "" {
			name = "function"
		}
		f.effects = &fnEffects{latent: newClosureEffect(name), params: map[string]*Effect{}}
	}
	return f.effects
}

func (f *FunctionBase) paramEffect(name string) *Effect {
	fe := f.fnEffects()
	if e, ok := fe.params[name]; ok {
		return e
	}
	e := newParamEffect(fe.latent, name)
	fe.params[name] = e
	return e
}

// attachEffects annotates ft, a function type freshly built for this
// declaration (in env), with its effect and its parameters' effect
// variables.
func (f *FunctionBase) attachEffects(ft *hm.FunctionType, env hm.Env) {
	if ft == nil {
		return
	}
	ft.SetEffect(f.fnEffects().latent)
	rec, _ := ft.Arg().(*RecordType)
	f.attachParamEffects(rec, ft.Block())
	if b := jsBindingIn(f.Directives, env); b != nil {
		f.fnEffects().latent.jsOnly = b.only
		// Compiled to JS, a binding hands its function-typed parameters to
		// JS code, which may keep them: they escape.
		for name, p := range f.fnEffects().params {
			requirePure(p, false, fmt.Sprintf("`%s` hands `%s` to JavaScript, which may keep it", f.EffectName, name))
		}
	}
}

// attachParamEffects annotates the function-typed parameters of a signature
// with their effect variables. It must run before the body is inferred.
func (f *FunctionBase) attachParamEffects(rec *RecordType, block *hm.FunctionType) {
	if f.BlockParam != nil && block != nil {
		block.SetEffect(f.paramEffect(f.BlockParam.Name.Name))
	}
	if rec != nil {
		for _, field := range rec.Fields {
			t, _ := field.Value.Type()
			if argFn := fnTypeOf(t); argFn != nil {
				argFn.SetEffect(f.paramEffect(field.Key))
			}
		}
	}
}

// inferFunctionArguments processes FieldDecl arguments into function type arguments
func (f *FunctionBase) inferFunctionArguments(ctx context.Context, env hm.Env, fresh hm.Fresher) ([]Keyed[*hm.Scheme], []Keyed[[]*DirectiveApplication], map[string]string, error) {
	return f.inferFunctionArgumentsWith(ctx, env, fresh, (*FieldDecl).Infer)
}

// declareFunctionSignatureArguments is inferFunctionArguments for a signature
// declared ahead of its body. A default without an annotation is inferred only
// for its type, before the members of a type body it is written in are in scope:
// its names may mean something else there. The body's inference infers it again,
// where they are, and makes its checks (see withProvisionalInference).
func (f *FunctionBase) declareFunctionSignatureArguments(ctx context.Context, env hm.Env, fresh hm.Fresher) ([]Keyed[*hm.Scheme], []Keyed[[]*DirectiveApplication], map[string]string, error) {
	ctx = withProvisionalInference(ctx)
	return f.inferFunctionArgumentsWith(ctx, env, fresh, func(arg *FieldDecl, ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
		t, err := arg.DeclareSignature(ctx, env, fresh)
		var unready *unreadyFragmentError
		if arg.Type_ == nil && errors.As(err, &unready) {
			unready.defaultOf = arg
		}
		return t, err
	})
}

func (f *FunctionBase) inferFunctionArgumentsWith(ctx context.Context, env hm.Env, fresh hm.Fresher, inferArg func(*FieldDecl, context.Context, hm.Env, hm.Fresher) (hm.Type, error)) ([]Keyed[*hm.Scheme], []Keyed[[]*DirectiveApplication], map[string]string, error) {
	args := []Keyed[*hm.Scheme]{}
	directives := []Keyed[[]*DirectiveApplication]{}
	docStrings := make(map[string]string)
	paramCtx := withParamDecl(ctx, !f.paramsAreFields)
	for _, arg := range f.Args {
		finalArgType, err := inferArg(arg, paramCtx, env, fresh)
		if err != nil {
			return nil, nil, nil, err
		}

		if finalArgType == nil {
			scheme, found := env.SchemeOf(arg.Name.Name)
			if !found {
				return nil, nil, nil, fmt.Errorf("argument %q not found in environment after inference", arg.Name.Name)
			}
			var isMono bool
			finalArgType, isMono = scheme.Type()
			if !isMono {
				return nil, nil, nil, fmt.Errorf("argument %q has polymorphic type %s", arg.Name.Name, scheme)
			}
		}

		// For arguments with defaults, make them nullable in the function signature
		// This allows callers to pass null or omit the argument
		signatureType := paramSignatureType(arg, finalArgType)

		// Add to function signature with the appropriate type
		signatureScheme := hm.NewScheme(nil, signatureType)
		args = append(args, Keyed[*hm.Scheme]{
			Key:        arg.Name.Name,
			Value:      signatureScheme,
			Positional: false,
		})
		if len(arg.Directives) > 0 {
			directives = append(directives, Keyed[[]*DirectiveApplication]{
				Key:        arg.Name.Name,
				Value:      arg.Directives,
				Positional: false,
			})
		}
		// Capture doc string if present
		if arg.DocString != "" {
			docStrings[arg.Name.Name] = arg.DocString
		}
	}
	return args, directives, docStrings, nil
}

func (f *FunctionBase) declareFunctionSignature(ctx context.Context, env hm.Env, fresh hm.Fresher, explicitRetType TypeNode, contextName string) (*hm.FunctionType, error) {
	// Clone environment for closure semantics and so argument names don't leak.
	newEnv := env.Clone()
	signatureCtx := contextWithInferFunctionControlBoundary(ctx)

	if typeScope, ok := newEnv.(TypeScope); ok {
		f.InferredScope = typeScope
	}

	args, directives, docStrings, err := f.declareFunctionSignatureArguments(signatureCtx, newEnv, fresh)
	if err != nil {
		return nil, fmt.Errorf("%s.Declare: %w", contextName, err)
	}

	argsRec := NewRecordType("", args...)
	argsRec.Directives = directives
	argsRec.DocStrings = docStrings
	argsRec.Defaulted = defaultedParams(f.Args)
	argsRec.Required = requiredVarParams(f.Args)
	markBlockParams(argsRec, f.Args, f.BlockParam)

	var blockType *hm.FunctionType
	if f.BlockParam != nil {
		blockParamType, err := f.BlockParam.Type_.Infer(signatureCtx, env, fresh)
		if err != nil {
			return nil, fmt.Errorf("%s.Declare block parameter: %w", contextName, err)
		}
		bt, ok := blockParamType.(*hm.FunctionType)
		if !ok {
			return nil, fmt.Errorf("%s.Declare: block parameter must be a function type, got %T", contextName, blockParamType)
		}
		blockType = bt
	}

	var retType hm.Type
	if explicitRetType != nil {
		retType, err = explicitRetType.Infer(signatureCtx, env, fresh)
		if err != nil {
			return nil, fmt.Errorf("%s.Declare return type: %w", contextName, err)
		}
	} else {
		retType = fresh.Fresh()
	}

	declared := hm.NewFnType(argsRec, retType)
	if blockType != nil {
		declared.SetBlock(blockType)
		declared.SetBlockOptional(f.blockOptional())
	}
	row, err := f.emitRow(signatureCtx, env, fresh, declared)
	if err != nil {
		return nil, fmt.Errorf("%s.Declare: %w", contextName, err)
	}
	declared.SetEmits(row.types)
	f.Inferred = declared
	f.generic = isGenericSignature(f.Inferred)
	f.attachEffects(f.Inferred, env)
	f.SetInferredType(f.Inferred)
	return f.Inferred, nil
}

// emitRow returns the row of a function whose signature is otherwise sig. A
// method declaring none takes that of the interface member it implements.
func (f *FunctionBase) emitRow(ctx context.Context, env hm.Env, fresh hm.Fresher, sig *hm.FunctionType) (row emitRow, err error) {
	if f.emitsNodes != nil {
		row.types, err = inferEmitRow(ctx, env, fresh, f.emitsNodes)
	} else if self := methodSelfFrame(env); self != nil && f.declName != "" {
		row = inheritedEmitRow(self.interfaceSupers(), f.declName, sig)
	}
	f.fnEffects().latent.declaredEmits = row.types
	return row, err
}

// blockDefault returns the default block of the function's block parameter,
// if it declares one (`&body: T = { ... }`): what the body gets when a
// caller passes no block.
func (f *FunctionBase) blockDefault() *BlockArg {
	if f.BlockParam == nil {
		return nil
	}
	b, _ := f.BlockParam.Value.(*BlockArg)
	return b
}

// blockOptional reports whether callers may leave out the trailing block:
// it has a default, a block or null.
func (f *FunctionBase) blockOptional() bool {
	return f.BlockParam != nil && f.BlockParam.Value != nil
}

// blockNullable reports whether the trailing block defaults to null, so the
// body sees it as a function that may be null.
func (f *FunctionBase) blockNullable() bool {
	if f.BlockParam == nil {
		return false
	}
	_, isNull := f.BlockParam.Value.(*Null)
	return isNull
}

// inferBlockDefault checks the block parameter's default block, if any,
// against want, the parameter's type as the body sees it. It is inferred
// like a block passed to the function, in the function's own effect frame
// (it runs as part of the call, as argument defaults do), with the other
// parameters in scope but not the block parameter itself. There is no
// return or break target, so a default can't leave itself. It may not write
// anything declared outside it, and its effect is bound to the parameter's
// like a caller's block (so what the body requires of its block, e.g. not
// using `return` when the body stores it, holds for the default too).
func (f *FunctionBase) inferBlockDefault(ctx context.Context, env hm.Env, fresh hm.Fresher, want *hm.FunctionType) error {
	def := f.blockDefault()
	if def == nil {
		return nil
	}
	return f.inferDefaultBlock(ctx, env, fresh, f.BlockParam.Name.Name, def, want)
}

// inferNamedBlockDefaults checks the default blocks of the named block
// parameters, as inferBlockDefault does the trailing block's, against their
// types in the body, env. Like any argument default, one sees the
// parameters before it (as body binds them) over outer, the function's
// enclosing scope, not its own parameter or later ones: they aren't bound
// yet when it is made.
func (f *FunctionBase) inferNamedBlockDefaults(ctx context.Context, outer, body hm.Env, fresh hm.Fresher) error {
	for i, arg := range f.Args {
		def, ok := arg.Value.(*BlockArg)
		if !ok || !arg.IsBlockParam {
			continue
		}
		scheme, found := body.SchemeOf(arg.Name.Name)
		if !found {
			continue
		}
		t, _ := scheme.Type()
		want := fnTypeOf(t)
		if want == nil {
			continue
		}
		defEnv := outer.Clone()
		for _, earlier := range f.Args[:i] {
			if s, ok := body.SchemeOf(earlier.Name.Name); ok {
				defEnv.Add(earlier.Name.Name, s)
			}
		}
		if err := f.inferDefaultBlock(ctx, defEnv, fresh, arg.Name.Name, def, want); err != nil {
			return err
		}
	}
	return nil
}

// inferDefaultBlock checks def, the default block of the block parameter
// named name, against want (see inferBlockDefault).
func (f *FunctionBase) inferDefaultBlock(ctx context.Context, env hm.Env, fresh hm.Fresher, name string, def *BlockArg, want *hm.FunctionType) error {
	if err := def.expect(want); err != nil {
		return err
	}
	def.toDang = true
	have, err := def.Infer(withDroppedBlock(ctx, want, def.BodyNode), env, fresh)
	if err != nil {
		return err
	}
	if _, err := hm.Assignable(have, want); err != nil {
		return NewInferError(
			boundErrorOr(err, fmt.Errorf("default block has type %s but block parameter %q expects %s", have, name, want)),
			def,
		)
	}
	// What the body may do around a call of its block parameter (keep a
	// narrowing, say) holds for any block a caller passes, which can't
	// write the function's locals: neither may the default.
	if def.effect.impure() {
		return NewInferError(
			fmt.Errorf("the default block of &%s %s, which is declared outside it; a default block can't write outer state",
				name, def.effect.describeWrites(def.effect.name)),
			def,
		)
	}
	effectArg(ctx, env, f.EffectName, &Symbol{Name: f.EffectName}, want, def)
	return nil
}

// createFunctionValue creates a FunctionValue from processed arguments
func (f *FunctionBase) createFunctionValue(scope ValueScope, fnType *hm.FunctionType) FunctionValue {
	argNames := make([]string, len(f.Args))
	// Defaults is only read, so a function without any can share the nil
	// map instead of allocating an empty one for every value of it.
	var defaults map[string]Node
	namedDefaultBlocks := false

	for i, arg := range f.Args {
		argNames[i] = arg.Name.Name
		if arg.Value != nil {
			if defaults == nil {
				defaults = make(map[string]Node)
			}
			defaults[arg.Name.Name] = arg.Value
			if _, isBlock := arg.Value.(*BlockArg); isBlock {
				namedDefaultBlocks = true
			}
		}
	}

	var blockParamName string
	if f.BlockParam != nil {
		blockParamName = f.BlockParam.Name.Name
	}

	// Check if this function has access to dynamic scope
	_, hasDynamicScope := scope.Self()

	fv := FunctionValue{
		Args:               argNames,
		Body:               f.Body,
		Closure:            scope,
		FnType:             fnType,
		Defaults:           defaults,
		ArgDecls:           f.Args, // Preserve original argument declarations with directives
		Directives:         f.Directives,
		BlockParamName:     blockParamName,
		DefaultBlock:       f.blockDefault(),
		NamedDefaultBlocks: namedDefaultBlocks,
		IsDynamic:          hasDynamicScope,
		Nested:             hasDynamicScope && inMethodBody(scope),
		Generic:            f.generic && fnType == f.Inferred,
		selfType:           f.selfType,
	}
	if fv.Generic {
		fv.OwnVars = f.ownVars
	}
	return fv
}

// skolemSubs builds a pair of substitutions over the free (flexible) type
// variables appearing in a function's signature: skolem maps each to its rigid
// counterpart (for checking the body), and unskolem maps back (for restoring
// the stored, caller-facing type). Variables that are already rigid are left
// untouched.
func skolemSubs(types ...hm.Type) (skolem, unskolem hm.Subs) {
	skolem = hm.NewSubs()
	unskolem = hm.NewSubs()
	for _, t := range types {
		if t == nil {
			continue
		}
		for tv := range t.FreeTypeVar() {
			if tv.IsRigid() || tv.IsWeak() {
				continue
			}
			if _, seen := skolem.Get(tv); seen {
				continue
			}
			r := hm.Rigid(tv)
			skolem.Add(tv, r)
			unskolem.Add(r, tv)
		}
	}
	return skolem, unskolem
}

// defaultMayBeNull reports whether a default of type have, for a parameter
// typed by the function's own variable want, may be null: it is an a or
// nothing, which fits a? but not every a a caller may pick.
func defaultMayBeNull(have, want hm.Type) bool {
	tv, ok := want.(hm.TypeVariable)
	if !ok || tv.IsRigid() || tv.IsWeak() {
		return false
	}
	skolem, _ := skolemSubs(want)
	have, want = have.Apply(skolem).(hm.Type), want.Apply(skolem).(hm.Type)
	return !hm.IsSubtypeOf(have, want) && hm.IsSubtypeOf(have, hm.Nullable(want))
}

// checkGenericDefault checks the default of the parameter named name, if it
// has one, against its type in the body, rigid: a caller who leaves the
// argument out still picks the function's type variables (from the other
// arguments, or from where the result goes), so the default must be a value
// of every type they might pick. `v: a = 1` would make `let s: String! = f`
// a String! holding 1. The default's own type is made rigid the same way:
// it may mention earlier parameters' types, which are the same variables.
func checkGenericDefault(params []*FieldDecl, name string, rigid hm.Type, skolem hm.Subs) error {
	for _, p := range params {
		if p.Name.Name != name || p.defaultType == nil {
			continue
		}
		if len(rigid.FreeTypeVar()) == 0 {
			return nil
		}
		have := p.defaultType.Apply(skolem).(hm.Type)
		// rigid has free type variables here, which never admit decoded data
		// (assignableDecoded), so no decode target needs an env to check.
		if _, err := assignableForValue(nil, have, rigid, p.Value); err != nil {
			return NewInferError(
				fmt.Errorf("default %s doesn't fit every type the caller may pick for %s: %w", p.defaultType, rigid, err),
				p.Value,
			)
		}
	}
	return nil
}

// inferFunctionType provides shared type inference logic for functions
func (f *FunctionBase) inferFunctionType(ctx context.Context, env hm.Env, fresh hm.Fresher, explicitRetType TypeNode, contextName string) (*hm.FunctionType, error) {
	// A method runs against its receiver: its type body's field-default
	// scope doesn't apply in it.
	if methodSelfFrame(env) != nil {
		ctx = withoutTypeBody(ctx)
	}
	// Clone environment for closure semantics
	f.declFrame = envFrame(env)
	newEnv := env.Clone()
	f.declared = nil
	f.enclosingVars = weakScope(ctx)
	f.selfType = nil
	if self, ok := unwrapNonNull(env.GetDynamicScopeType()).(*Type); ok && self != nil && self.origin != nil {
		f.selfType = self
	}
	functionCtx := withFunctionBody(contextWithInferFunctionControlBoundary(outsideRescue(ctx)))

	// Assign early so we can still use partial inference results.
	f.InferredScope = newEnv.(TypeScope)

	// Writes and calls in the body accumulate into the function's effect. A
	// method or constructor owns its receiver: its `self` writes are forks.
	// Argument defaults are evaluated by the call too, so they count as well.
	effCtx, effFr := withEffFrame(functionCtx, f.fnEffects().latent.reset(), newEnv, methodSelfFrame(env))
	effFr.node = f.Body
	if scalar := scalarBodyType(env); scalar != nil {
		effFr.sealed = scalar
	}

	// Process arguments using shared logic. Defaults are evaluated at function
	// call time, so they must not inherit the caller's return/break/continue targets.
	// The function's row is only known for the variables its arguments
	// settle, so nothing a default emits can be checked against it.
	argsCtx := withEmitScope(effCtx, &emitScope{kind: esLazy, why: "an argument's default may not emit, even what " + f.EffectName + " declares"})
	args, directives, docStrings, err := f.inferFunctionArguments(argsCtx, newEnv, fresh)
	if err != nil {
		return nil, fmt.Errorf("%s.Infer: %w", contextName, err)
	}

	argsRec := NewRecordType("", args...)
	argsRec.Directives = directives
	argsRec.DocStrings = docStrings
	argsRec.Defaulted = defaultedParams(f.Args)
	argsRec.Required = requiredVarParams(f.Args)
	markBlockParams(argsRec, f.Args, f.BlockParam)

	// Process block parameter if present
	var blockType *hm.FunctionType
	if f.BlockParam != nil {
		// Infer block parameter type
		blockParamType, err := f.BlockParam.Type_.Infer(functionCtx, env, fresh)
		if err != nil {
			return nil, fmt.Errorf("%s.Infer block parameter: %w", contextName, err)
		}

		// Block parameter must be a function type
		bt, ok := blockParamType.(*hm.FunctionType)
		if !ok {
			return nil, fmt.Errorf("%s.Infer: block parameter must be a function type, got %T", contextName, blockParamType)
		}
		blockType = bt
		// The block parameter is bound once the signature is skolemized
		// (below), after its default block, which doesn't see it.
	}

	// Handle explicit return type if provided
	var definedRet hm.Type
	if explicitRetType != nil {
		definedRet, err = explicitRetType.Infer(ctx, env, fresh)
		if err != nil {
			return nil, fmt.Errorf("%s.Infer return type: %w", contextName, err)
		}
	}

	// Annotate parameter types with their effect variables before the body is
	// checked (and before skolemization copies them below).
	f.attachParamEffects(argsRec, blockType)

	signature := hm.NewFnType(argsRec, definedRet)
	if blockType != nil {
		signature.SetBlock(blockType)
		signature.SetBlockOptional(f.blockOptional())
	}
	signature.SetEffect(f.fnEffects().latent)
	row, err := f.emitRow(functionCtx, env, fresh, signature)
	if err != nil {
		return nil, fmt.Errorf("%s.Infer: %w", contextName, err)
	}
	signature.SetEmits(row.types)
	if definedRet != nil {
		f.declared = signature
	}

	// Skolemize the function's own signature type variables for the duration of
	// the body check. Within the body these parameters are rigid: each stands
	// for "some caller-chosen type" and so supports no operations — you cannot
	// multiply, add, or otherwise constrain a value whose type is universally
	// quantified. This is what turns `do(&yield: b): b { yield * 2 }` into a
	// definition-time error instead of a runtime failure at the call site. The
	// stored function type keeps the flexible variables so callers stay generic.
	sigTypes := []hm.Type{argsRec}
	if blockType != nil {
		sigTypes = append(sigTypes, blockType)
	}
	if definedRet != nil {
		sigTypes = append(sigTypes, definedRet)
	}
	// A variable that occurs only in the row is the caller's to pick too:
	// the body can't emit an Int as a `Log[a!]`.
	sigTypes = append(sigTypes, row.types...)
	if err := checkTypeParams(f.declName, f.typeParams, sigTypes...); err != nil {
		return nil, err
	}
	skolem, unskolem := skolemSubs(sigTypes...)
	f.bodyVars(ctx, skolem, unskolem)
	// The return type as written, which the stored signature keeps.
	writtenRet := definedRet
	if f.declared != nil {
		// A variable the signature writes `a!` stands for nullable types
		// only, as its callers have it (see instantiateCallee): in the body
		// its bare occurrences are the nullable form of its body variable,
		// `a?`, which null and a possibly-null a are values of. Any other
		// variable may stand for a non-null type, and takes neither. (Every
		// declaration declares its return type, so the whole signature is
		// known here.)
		for tv := range hm.NonNullVars(f.declared) {
			if r, ok := skolem[tv]; ok {
				skolem[tv] = hm.Nullable(r)
			}
		}
	}
	bodyBlockType := blockType
	if len(skolem) > 0 {
		// Rebind each argument from its body binding, not its signature type:
		// a defaulted `x: T! = d` is nullable in the signature (callers may
		// omit it or pass null) but T! in the body.
		for _, arg := range args {
			scheme, found := f.InferredScope.LocalSchemeOf(arg.Key)
			if !found {
				scheme = arg.Value
			}
			if t, ok := scheme.Type(); ok {
				rigid := t.Apply(skolem).(hm.Type)
				newEnv.Add(arg.Key, hm.NewScheme(nil, rigid))
				if err := checkGenericDefault(f.Args, arg.Key, rigid, skolem); err != nil {
					return nil, err
				}
			}
		}
		if blockType != nil {
			bodyBlockType = blockType.Apply(skolem).(*hm.FunctionType)
		}
		if definedRet != nil {
			definedRet = definedRet.Apply(skolem).(hm.Type)
		}
		effCtx = withScopedTypeVars(effCtx, f.declName, skolem)
	}
	bodyRow := row
	if len(skolem) > 0 && row.types != nil {
		bodyRow.types = applyAll(row.types, skolem)
	}
	declareEmitRow(effCtx, bodyRow)
	if err := f.inferNamedBlockDefaults(effCtx, env, newEnv, fresh); err != nil {
		return nil, err
	}
	if bodyBlockType != nil {
		if err := f.inferBlockDefault(effCtx, newEnv, fresh, bodyBlockType); err != nil {
			return nil, err
		}
		var bodyType hm.Type = bodyBlockType
		if f.blockNullable() {
			bodyType = hm.MakeNullable(bodyBlockType)
		}
		newEnv.Add(f.BlockParam.Name.Name, hm.NewScheme(nil, bodyType))
	}

	// Infer return type from function body. A fresh return target lets
	// returns inside block args created in this body contribute to this
	// function, while nested functions/constructors get their own targets.
	// Ordinary functions are control-flow boundaries for break/continue; only
	// block arguments may intentionally hand those effects to an enclosing call.
	returnTarget := NewInferControlTarget(ReturnFrame)
	returnTarget.Declared = definedRet
	bodyCtx := contextWithInferReturnTarget(effCtx, returnTarget)
	// Inferred again, a function the body returns is checked afresh
	// against the declared type, not as the type an earlier pass handed
	// it off as (see Coerce.handoff).
	f.Body = unwrapHandoff(f.Body)
	for _, ret := range collectReturnStatements(f.Body, nil) {
		ret.Value = unwrapHandoff(ret.Value)
	}
	inferredRet, err := f.Body.Infer(withExpectedType(bodyCtx, f.Body, definedRet), newEnv, fresh)
	if err != nil {
		return nil, fmt.Errorf("%s.Infer body: %w", contextName, err)
	}
	exitNarrowBody(bodyCtx, effFr)
	if err := effFr.checkLocalRecursion(); err != nil {
		return nil, err
	}

	var results returnHandoffs
	inferredRet, err = inferReturnTypeWithEarlyReturns(newEnv, f.Body, inferredRet, definedRet, returnTarget, &results)
	if err != nil {
		return nil, err
	}

	// Return to flexible variables for the stored signature so callers remain
	// fully generic; rigidity is confined to the body check above. A declared
	// return type is stored as written: the body's `a?` for a variable that
	// stands for nullable types only is the signature's bare `a`.
	if len(unskolem) > 0 {
		if writtenRet != nil {
			inferredRet = writtenRet
		} else {
			inferredRet = inferredRet.Apply(unskolem).(hm.Type)
		}
	}

	// When the function has an explicit return type, wrap the body and any
	// early returns with Coerce so that decode values (JSON.decode/YAML.decode/
	// TOML.decode) produced at the function boundary materialize against the
	// declared type.
	if definedRet != nil {
		for _, ret := range collectReturnStatements(f.Body, returnTarget) {
			if ret.Value != nil {
				ret.Value = wrapCoerce(ret.Value, inferredRet, "")
				handsOff(ret.Value, results.returns[ret].from, results.returns[ret].to)
			}
		}
		f.Body = wrapCoerce(f.Body, inferredRet, "")
		// A generic function returned as the declared type is typed as it
		// from there on, in the body's own (rigid) terms.
		handsOff(f.Body, results.body.from, results.body.to)
	}

	// Create function type with optional block parameter
	f.Inferred = hm.NewFnType(argsRec, inferredRet)
	if blockType != nil {
		f.Inferred.SetBlock(blockType)
		f.Inferred.SetBlockOptional(f.blockOptional())
	}
	f.Inferred.SetEmits(row.types)
	f.generic = isGenericSignature(f.Inferred)
	// Calls of a method, a sibling's by bare name included, need their
	// number decided whatever its body does with it.
	if f.generic && f.declName != "" && methodSelfFrame(env) == nil {
		if solver, ok := ctx.Value(effSolverKey{}).(*effectSolver); ok {
			target := effTarget{envFrame(env), f.declName}
			if _, written := solver.numberIndependent[target]; !written {
				solver.numberIndependent[target] = numericProof{body: effFr.eff, uses: effFr.numericUses, sig: f.Inferred, own: f.ownVars}
			}
		}
	}
	f.Inferred.SetEffect(f.fnEffects().latent)
	f.fnEffects().latent.checked = true
	return f.Inferred, nil
}

// Eval provides shared evaluation logic for functions
func (f *FunctionBase) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	if f.Inferred == nil {
		return nil, fmt.Errorf("%v.Eval: function type not inferred", f)
	}
	fv := f.createFunctionValue(scope, f.Inferred)
	// Written in a generic body, it sees that call's type variables.
	fv.TypeArgs = captureTypeArgs(ctx, f.enclosingVars)
	return fv, nil
}

type FunDecl struct {
	InferredTypeHolder
	FunctionBase
	Named string
	Ret   TypeNode
	// TypeParams is the explicit type parameter list, `name[a, k:
	// Ordered](...)`, or nil. Without one, the signature's type variables
	// are generic implicitly; with one, it must declare each exactly, and
	// may bound them.
	TypeParams []*TypeParam
	Visibility Visibility
	// Emits is the row the function declares (`f(): T emits A! | B!`), or
	// nil.
	Emits []TypeNode
}

// withTypeParams brings f's declared type parameters into scope, and has
// its signature checked against them.
func (f *FunDecl) withTypeParams(ctx context.Context) context.Context {
	f.typeParams = f.TypeParams
	f.declName = f.Named
	f.emitsNodes = f.Emits
	return withTypeParams(ctx, f.TypeParams)
}

var _ hm.Expression = &FunDecl{}
var _ Evaluator = &FunDecl{}

func (f *FunDecl) DeclaredSymbols() []string {
	// FunDecl doesn't declare symbols - the parent FieldDecl does
	return nil
}

func (f *FunDecl) ReferencedSymbols() []string {
	// Function declarations reference symbols from their body
	return f.FunctionBase.Body.ReferencedSymbols()
}

func (f *FunDecl) Body() hm.Expression { return f.FunctionBase.Body }

func (f *FunDecl) GetSourceLocation() *SourceLocation { return f.Loc }

var _ hm.Inferer = &FunDecl{}
var _ Hoister = &FunDecl{}

func (f *FunDecl) Hoist(ctx context.Context, env hm.Env, fresh hm.Fresher, pass int) error {
	f.nameEffect(env)
	ctx = f.withTypeParams(ctx)
	switch pass {
	case 0:
		// Pass 0: Hoist function signature (declare type without inferring body).
		fnType, err := f.declareFunctionSignature(ctx, env, fresh, f.Ret, fmt.Sprintf("FuncDecl(%s)", f.Named))
		if err != nil {
			return err
		}
		env.Add(f.Named, hm.NewScheme(nil, fnType))
		if e, ok := env.(TypeScope); ok {
			e.SetVisibility(f.Named, f.Visibility)
			if len(f.Directives) > 0 {
				e.SetDirectives(f.Named, f.Directives)
			}
		}
		return nil
	case 1:
		// Pass 1: Infer function body (function signature already available)
		// The actual inference will happen in the normal Infer method.
		return nil
	}
	return nil
}

// nameEffect names the function for effect diagnostics: `Type.method` for
// methods, the plain name otherwise.
func (f *FunDecl) nameEffect(env hm.Env) {
	if f.EffectName != "" {
		return
	}
	f.EffectName = f.Named
	if self := methodSelfFrame(env); self != nil {
		f.EffectName = self.Named + "." + f.Named
	}
}

func (f *FunDecl) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	f.nameEffect(env)
	ctx = f.withTypeParams(ctx)
	noteFunction(ctx, env, f)
	return WithInferErrorHandling(f, func() (hm.Type, error) {
		if b := jsBindingIn(f.Directives, env); b != nil && bodyFrame(ctx) != nil {
			// A method, static or local function: jsgen binds top-level
			// functions only.
			return nil, NewInferError(fmt.Errorf("@js binds top-level functions, not methods, statics or local functions like %s", f.EffectName), b.app)
		}
		t, err := f.inferFunctionType(ctx, env, fresh, f.Ret, fmt.Sprintf("FuncDecl(%s)", f.Named))
		if err != nil {
			return nil, f.explainShadowing(ctx, err)
		}
		return t, nil
	})
}

func (f *FunDecl) Walk(fn func(Node) bool) {
	if !fn(f) {
		return
	}
	for _, d := range f.Directives {
		d.Walk(fn)
	}
	for _, arg := range f.Args {
		if !fn(arg) {
			continue
		}
		// TypeNode doesn't have Walk method - no action needed
		if arg.Value != nil {
			arg.Value.Walk(fn)
		}
	}
	if def := f.blockDefault(); def != nil {
		def.Walk(fn)
	}
	// TypeNode doesn't have Walk method - no action needed
	f.FunctionBase.Body.Walk(fn)
}

type Reassignment struct {
	InferredTypeHolder
	Target   Node   // Left-hand side expression (Symbol, Select, etc.)
	Modifier string // "=" or "+=" etc.
	Value    Node   // Right-hand side expression
	Loc      *SourceLocation

	// targetType is set during inference to the static type of the target,
	// which a list built by `+=` records its element type from.
	targetType hm.Type
	writeFrame TypeScope // the binding written by a direct assignment

	// addendAs is set where `+=` made the functions of the list added the
	// target's function type (see BinaryOperator.rightAs).
	addendAs *typeHandoff
}

var _ Node = (*Reassignment)(nil)
var _ Evaluator = (*Reassignment)(nil)

func (r *Reassignment) DeclaredSymbols() []string {
	return nil // Reassignments don't declare new symbols
}

func (r *Reassignment) ReferencedSymbols() []string {
	var symbols []string
	symbols = append(symbols, r.Target.ReferencedSymbols()...)
	symbols = append(symbols, r.Value.ReferencedSymbols()...)
	return symbols
}

func (r *Reassignment) Body() hm.Expression { return r.Target }

func (r *Reassignment) GetSourceLocation() *SourceLocation { return r.Loc }

// compoundNullableAdvice is how to fix `x += v` on a nullable x: `!` and
// rebinding to a local, the fixes for a nullable operand, don't apply to a
// write target.
func (r *Reassignment) compoundNullableAdvice() string {
	return fmt.Sprintf("declare it non-null (with a default), or write `x = (x ?? default) %s value`", r.Modifier)
}

func (r *Reassignment) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	return inferRecorded(r, func() (hm.Type, error) {
		// A type body's own fields can't be reassigned while it's being built.
		if err := checkDefaultWrite(ctx, env, r.Target); err != nil {
			return nil, NewInferError(err, r)
		}
		if err := r.checkTargetShape(); err != nil {
			return nil, err
		}
		markWrittenElements(r.Target)
		// Infer the type of the target (left-hand side) as a storage location,
		// without auto-calling zero-arity functions stored in that location.
		// A location is not a function value escaping. A plain assignment's
		// target is not a read either: a narrowed name gets the type it is
		// declared with, which is what it may be assigned.
		targetCtx := withAllowedFn(withWriteRoot(ctx, r.Target), r.Target)
		if r.Modifier == "=" {
			targetCtx = withAssignTarget(targetCtx, r.Target)
		}
		targetType, err := inferNodeWithoutAutoCall(targetCtx, env, fresh, r.Target)
		if err != nil {
			return nil, err
		}
		if sym, ok := r.Target.(*Symbol); ok {
			r.writeFrame = declarationFrame(resolveBinding(env, sym.Name), sym.Name)
		}
		if err := r.checkReadOnlyFieldWrite(); err != nil {
			return nil, err
		}
		if err := r.checkSelfAssignment(env, targetType); err != nil {
			return nil, err
		}
		if err := checkStaticWrite(r); err != nil {
			return nil, err
		}
		if err := checkFixedMethodWrite(env, r); err != nil {
			return nil, err
		}
		// Every link must be stored (not computed) and non-null (or
		// asserted with !): there must be something to copy the write into.
		if err := checkPathLinks(env, r.Target); err != nil {
			return nil, err
		}
		if err := checkTopLevelWrite(ctx, env, r); err != nil {
			return nil, err
		}
		if name, isSelf, first, ok := assignmentRoot(r.Target); ok {
			recordEffectWrite(ctx, env, r, name, isSelf, first)
		}

		// Infer the type of the value (right-hand side). Inferred again (a
		// field initializer is), the value is checked afresh, not as the
		// Coerce an earlier pass wrapped it in for the target, which may
		// have renamed a function value's parameters (see relabelFn).
		if co, ok := r.Value.(*Coerce); ok && r.Modifier == "=" {
			r.Value = co.Expr
		}
		valueCtx := ctx
		if r.Modifier == "=" || (r.Modifier == "+" && isListType(targetType)) {
			// `xs += v` appends a list of xs's elements.
			valueCtx = withExpectedType(ctx, r.Value, targetType)
		}
		if r.Modifier == "=" {
			valueCtx = withReplacement(valueCtx, r.Value, targetType)
		}
		valueType, err := r.Value.Infer(valueCtx, env, fresh)
		if err != nil {
			return nil, err
		}
		// The value is evaluated before the target's path is walked, so a
		// value that may null the path's root ends its narrowing first.
		if err := checkRootAfterValue(ctx, env, r.Target); err != nil {
			return nil, err
		}

		// For simple assignment, check compatibility
		switch r.Modifier {
		case "=":
			// The type variables of a generic function declared in a
			// body are each caller's to pick, whatever function its slot
			// holds by then: what is assigned must take them all, as an
			// implementation takes an interface's (see
			// solveImplementation). So they are rigid for the check. (A
			// `let`'s unknowns are weak: one type, which the assignment
			// may settle.)
			slotType := targetType
			skolem, unskolem := skolemSubs(targetType)
			if len(skolem) > 0 && fnTypeOf(targetType) != nil {
				for tv := range hm.NonNullVars(targetType) {
					if rigid, ok := skolem[tv]; ok {
						skolem[tv] = hm.Nullable(rigid)
					}
				}
				slotType = targetType.Apply(skolem).(hm.Type)
			} else {
				unskolem = nil
			}
			if unskolem != nil {
				if err := r.checkOneTypeFn(valueType, slotType, targetType, unskolem); err != nil {
					return nil, err
				}
			}
			subs, rename, err := assignableFnValue(env, valueType, slotType, r.Value, assignableForValue)
			if err != nil {
				if refErr := r.functionRefAssignmentError(ctx, env, fresh, targetType, valueType); refErr != nil {
					return nil, refErr
				}
				if unskolem != nil {
					if _, lessGeneral := hm.AssignableUncommitted(valueType, targetType); lessGeneral == nil {
						return nil, fmt.Errorf("cannot use %s as %s: every call of `%s` picks its type variables, so the function assigned must take whatever they pick",
							valueType, targetType, strings.TrimSpace(Format(r.Target)))
					}
				}
				// err already says which types (`cannot use X as Y`), as
				// for a `let` with a declared type.
				return nil, queryAsData(ctx, valueType, err)
			}
			// A function value assigned to a function slot takes on the
			// slot's parameter names.
			r.Value = wrapCoerceRelabel(r.Value, targetType, materializePathForNode(r.Target), rename)
			// A generic function assigned to a slot is typed as the slot
			// from here on: a declared function's variables are each
			// call's to pick, a `let`'s are whatever the binding's one
			// type has them be.
			from, to := applied(valueType, subs), applied(targetType, subs)
			if unskolem != nil {
				from, to = applied(from, unskolem), targetType
			}
			handsOff(r.Value, from, to)
			noteReplaced(ctx, r.Target, uncoerced(r.Value), targetType, valueType)
			// A possibly-null value ends any narrowing of the target.
			noteAssignment(ctx, env, r.Target, valueType)
			return withoutPromises(targetType), nil
		case "+", "-", "*", "/":
			// `x += v` reads x as an operand, so a nullable target is a
			// nullable operand; say how to fix it as a target, which `!` and
			// rebinding to a local can't.
			if knownNullable(targetType) {
				advice := r.compoundNullableAdvice()
				// `self.b.c += 1` with a nullable `b`: c itself may be
				// non-null, and it's the receiver that needs the check.
				if sel, ok := r.Target.(*Select); ok {
					if typed, ok := sel.Receiver.(interface{ GetInferredType() hm.Type }); ok {
						if rt := typed.GetInferredType(); rt != nil && knownNullable(rt) {
							advice = "it is read through a nullable value; null-check that by its bare name first, e.g. `if (b != null) { b.c += 1 }` (a check on `self.b` doesn't narrow)"
						}
					}
				}
				return nil, NewInferError(fmt.Errorf("compound assignment needs a non-null target, got %s: %s", targetType, advice), r.Target)
			}
			// `x op= v` is `x = x op v`: check it as that operator.
			op := r.compoundOperator()
			sumType, err := op.Infer(withExpectedType(withWriteRoot(ctx, r.Target), op, targetType), env, fresh)
			if err != nil {
				return nil, err
			}
			// The result is what gets stored, so it must fit the target:
			// Int! + Float! is a Float!, which an Int! can't hold.
			if _, err := hm.Assignable(sumType, targetType); err != nil {
				target := strings.TrimSpace(Format(r.Target))
				return nil, fmt.Errorf("cannot assign the sum to `%s`: the sum is %s, but `%s` is %s", target, sumType, target, targetType)
			}
			r.targetType = targetType
			// Functions the value holds are the target's function type
			// from here on, as in the sum itself.
			if add, ok := op.(*Addition); ok {
				r.addendAs = add.rightAs
			}
			return targetType, nil
		default:
			return nil, fmt.Errorf("unsupported assignment modifier %q", r.Modifier)
		}
	})
}

// checkOneTypeFn rejects a function assigned to a generic function's slot
// when it is one function of one type: a local's, or a call's result, whose
// unknowns (weak variables) are decided once, for all its uses, and which
// was made once, with them undecided or decided already. It could only fit
// the slot by taking the slot's variables for its own, and no single type
// is every type a call of the function picks: bound to the check's stand-ins
// for them, the function would run with a type no call decided. slotType is
// the slot's type with its variables rigid, and rigid lists those.
//
// The fit is tried without committing, so a value that doesn't pass leaves
// its unknowns as they were.
func (r *Reassignment) checkOneTypeFn(valueType, slotType, targetType hm.Type, rigid hm.Subs) error {
	have := valueType
	if relabeled, _, ok := relabelFn(valueType, slotType); ok {
		have = relabeled
	}
	subs, err := hm.AssignableUncommitted(have, slotType)
	if err != nil {
		// Reported as any function that doesn't fit.
		return nil
	}
	var decided []string
	for tv, t := range subs {
		if !tv.IsWeak() {
			continue
		}
		for fv := range applied(t, subs).FreeTypeVar() {
			if _, slotVar := rigid[fv]; slotVar {
				decided = append(decided, tv.String())
				break
			}
		}
	}
	if len(decided) == 0 {
		return nil
	}
	slices.Sort(decided)
	return fmt.Errorf("cannot use %s as %s: every call of `%s` picks its type variables, but the value assigned is one function of one type (its %s is decided once, for all its calls), as a local or a call's result is; assign a generic function or method itself, like `&name` or `&object.method`",
		valueType, targetType, strings.TrimSpace(Format(r.Target)), decided[0])
}

// compoundOperator returns the operator a compound assignment applies to
// its target and value: `x -= v` is `x - v`.
func (r *Reassignment) compoundOperator() Node {
	switch r.Modifier {
	case "-":
		return NewSubtraction(r.Target, r.Value, r.Loc)
	case "*":
		return NewMultiplication(r.Target, r.Value, r.Loc)
	case "/":
		return NewDivision(r.Target, r.Value, r.Loc)
	default:
		return NewAddition(r.Target, r.Value, r.Loc)
	}
}

// compoundSymbol is how a compound assignment is written: `+=`, `-=`, ...
func (r *Reassignment) compoundSymbol() string {
	return r.Modifier + "="
}

// checkReadOnlyFieldWrite rejects a field write whose path runs through an
// interface-typed value (`a.x = 2` with `a: HasX!`, or `a.iface.y = 2`). An
// interface only promises its fields can be read: an implementation may
// provide one as a computed `{ }` member, which has nothing to store into, so
// interface fields are read-only.
//
// So are those of a GraphQL.Query or a GraphQL.Mutation, which describe one
// request together: written to, one would no longer say what is sent.
func (r *Reassignment) checkReadOnlyFieldWrite() error {
	for node, more := Node(r.Target), true; more; node, more = pathParent(node) {
		if fixedGraphQLBinding(pathLink(node)) {
			return NewInferError(fmt.Errorf("cannot assign to %s: GraphQL imports and root fields are read-only; bind the namespace to a local instead", Format(r.Target)), r)
		}
		sel, isSel := pathLink(node).(*Select)
		if !isSel {
			continue
		}
		holder, ok := sel.Receiver.(interface{ GetInferredType() hm.Type })
		if !ok {
			continue
		}
		recvType := holder.GetInferredType()
		if recvType == nil {
			continue
		}
		if op := unwrapNonNull(hm.ResolveWeak(recvType)); isGraphQLOperation(op) {
			target := strings.TrimSpace(Format(r.Target))
			return NewInferError(
				fmt.Errorf("cannot assign to %s: the fields of a %s are read-only, as they describe one request: describe another in a block of its own", target, op),
				r,
			)
		}
		if nn, ok := recvType.(hm.NonNullType); ok {
			recvType = nn.Type
		}
		if mod, ok := recvType.(*Type); ok && mod.Kind == InterfaceKind {
			target := strings.TrimSpace(Format(r.Target))
			return NewInferError(
				fmt.Errorf("cannot assign to %s: fields of interface %s are read-only", target, mod),
				r,
			)
		}
	}
	return nil
}

// checkSelfAssignment rejects `x = x` and `a.b = a.b`: assigning a location
// what it already holds does nothing. Its usual cause is a parameter named
// like a field of self, which the bare name reads and writes instead of the
// field; then it says how to set the field. A target holding a function is
// left to the other checks: reading it calls it, so the value isn't what the
// target holds.
func (r *Reassignment) checkSelfAssignment(env hm.Env, targetType hm.Type) error {
	if r.Modifier != "=" || !samePath(r.Target, unwrapGrouped(r.Value)) {
		return nil
	}
	if _, fn := unwrapNonNull(targetType).(*hm.FunctionType); fn {
		return nil
	}
	err := fmt.Errorf("assigns %s to itself, which does nothing", strings.TrimSpace(Format(r.Target)))
	if sym, ok := r.Target.(*Symbol); ok && shadowsSelfField(env, sym.Name) {
		err = fmt.Errorf("%w: to set the field, write `self.%s = %s`", err, sym.Name, sym.Name)
	}
	return NewInferError(err, r)
}

// samePath reports whether a and b spell the same assignable location: the
// same name, or the same fields read off the same root, `!` and all.
func samePath(a, b Node) bool {
	switch x := a.(type) {
	case *Symbol:
		y, ok := b.(*Symbol)
		return ok && x.Name == y.Name
	case *SelfKeyword:
		_, ok := b.(*SelfKeyword)
		return ok
	case *Select:
		y, ok := b.(*Select)
		return ok && x.Field.Name == y.Field.Name && samePath(x.Receiver, y.Receiver)
	case *NonNullAssert:
		y, ok := b.(*NonNullAssert)
		return ok && samePath(x.Expr, y.Expr)
	case *Grouped:
		return samePath(unwrapGrouped(x), unwrapGrouped(b))
	}
	return false
}

// shadowsSelfField reports whether name, in env, is bound to something other
// than the field of self it is also the name of: a parameter or a local.
func shadowsSelfField(env hm.Env, name string) bool {
	self, ok := unwrapNonNull(env.GetDynamicScopeType()).(*Type)
	if !ok || self == nil {
		return false
	}
	field, ok := self.LocalSchemeOf(name)
	if !ok {
		return false
	}
	bound, ok := env.SchemeOf(name)
	return ok && bound != field
}

// checkTargetShape rejects assignment targets evaluation can't write: only a
// name (`x = v`) or a path of fields and elements from a name or `self`
// (`x.a.b = v`, `self.a = v`, `xs[i].a = v`, `m[k] = v`, with links asserted
// non-null like `a.b!.c = v`) can be assigned. It runs before the target is
// inferred. Targets with a likely intent get advice of their own: an
// assertion (`x! = v`), and a path from anything but a name or `self`
// (checkAssignmentPath). Whether each link of a path can be written through
// (stored, non-null) is checkPathLinks', once it is inferred.
func (r *Reassignment) checkTargetShape() error {
	switch t := r.Target.(type) {
	case *Symbol:
		return nil
	case *NonNullAssert:
		// `x! = v` / `x! += v` would assign to the assertion, not to x.
		if r.Modifier != "=" {
			return NewInferError(fmt.Errorf("cannot assign to a non-null assertion: drop the !, and if the target is nullable, %s", r.compoundNullableAdvice()), t)
		}
		return NewInferError(fmt.Errorf("cannot assign to a non-null assertion; assign to the expression without !"), t)
	case *Select, *Index:
		// A path write copies every link of its path back to a binding, so
		// the path must start at a name or `self`.
		return checkAssignmentPath(t)
	}
	return NewInferError(
		fmt.Errorf("cannot assign to %s: only a name or a field path like `a.b.c` can be assigned", strings.TrimSpace(Format(r.Target))),
		r,
	)
}

func (r *Reassignment) functionRefAssignmentError(ctx context.Context, env hm.Env, fresh hm.Fresher, targetType, valueType hm.Type) error {
	if _, targetIsFn := targetType.(*hm.FunctionType); !targetIsFn {
		return nil
	}
	if fnTypeOf(valueType) != nil {
		// The value is a function already: nothing was called.
		return nil
	}

	valueFnType, err := inferNodeWithoutAutoCall(ctx, env, fresh, r.Value)
	if err != nil {
		return nil
	}
	if _, valueIsFn := valueFnType.(*hm.FunctionType); !valueIsFn {
		return nil
	}
	// The function itself would take on the target's parameter names.
	if relabeled, _, ok := relabelFn(valueFnType, targetType); ok {
		valueFnType = relabeled
	}
	if _, err := hm.Assignable(valueFnType, targetType); err != nil {
		return nil
	}

	expr := strings.TrimSpace(Format(r.Value))
	if expr == "" {
		expr = "this expression"
	}
	return NewInferError(
		fmt.Errorf("assigning `%s` calls it and produces %s; use `&%s` to assign the function itself (%s)", expr, valueType, expr, targetType),
		r.Value,
	)
}

func (r *Reassignment) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	return WithEvalErrorHandling(ctx, r, func() (Value, error) {
		// Evaluate the value first. r.Value is wrapped in a Coerce by
		// Reassignment.Infer (for `=` assignments), so materialization
		// happens inside EvalNode.
		value, err := EvalNode(ctx, scope, r.Value)
		if err != nil {
			return nil, fmt.Errorf("Reassignment.Eval: evaluating value: %w", err)
		}
		value = r.addendAs.apply(ctx, value)

		// Handle different assignment types based on target
		switch target := r.Target.(type) {
		case *Symbol:
			// Simple variable assignment: x = value or x += value
			return r.evalVariableAssignment(ctx, scope, target, value)

		case *Select, *Index:
			// Path assignment: obj.field = value, xs[i].field += value, ...
			return r.evalPathAssignment(ctx, scope, target, value)

		default:
			return nil, fmt.Errorf("Reassignment.Eval: unsupported assignment target type %T", r.Target)
		}
	})
}

func (r *Reassignment) evalVariableAssignment(ctx context.Context, scope ValueScope, target *Symbol, value Value) (Value, error) {
	varName := target.slot()
	switch r.Modifier {
	case "=":
		// Simple assignment: x = value
		if !scope.Has(varName) {
			return nil, fmt.Errorf("Reassignment.Eval: variable %q not found", target.Name)
		}
		scope.Update(varName, value)
		return value, nil
	case "+", "-", "*", "/":
		// Compound assignment: x += value
		currentValue, found, err := scope.Lookup(ctx, varName)
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, fmt.Errorf("Reassignment.Eval: variable %q not found", target.Name)
		}

		newValue, err := r.combine(currentValue, value, target.Name)
		if err != nil {
			return nil, err
		}

		scope.Update(varName, newValue)
		return newValue, nil
	default:
		return nil, fmt.Errorf("Reassignment.Eval: unsupported modifier %q", r.Modifier)
	}
}

// combine applies a compound assignment's operator to the target's current
// value and the assigned value.
func (r *Reassignment) combine(current, value Value, name string) (Value, error) {
	switch r.Modifier {
	case "-":
		return subtractionEval(current, value)
	case "*":
		return multiplicationEval(current, value)
	case "/":
		return divisionEval(current, value)
	default:
		return r.performAddition(current, value, name)
	}
}

// evalPathAssignment writes through a path of fields and elements
// (`obj.a.b = v`, `xs[i].a += v`, `m[k] = v`), copying each link of the
// path on the way down and rebinding its root to the copy.
func (r *Reassignment) evalPathAssignment(ctx context.Context, scope ValueScope, target Node, value Value) (Value, error) {
	p, err := getPath(target)
	if err != nil {
		return nil, err
	}

	// Evaluate each index along the path, after the value and before the
	// root is read, so a key that writes the root (`self.rows[take()] = v`
	// with `take` bumping a field) writes it before the root is copied.
	keys := make([]Value, len(p.links))
	for d, link := range p.links {
		if link.index == nil {
			continue
		}
		keys[d], err = EvalNode(ctx, scope, link.index)
		if err != nil {
			return nil, err
		}
	}

	// Get the root object from the environment or dynamic scope
	var rootObj Value
	var found bool
	var rootSymbolName string

	if _, isSelf := p.root.(*SelfKeyword); isSelf {
		rootObj, found = scope.Self()
		if !found {
			return nil, fmt.Errorf("'self' is not available in this context")
		}
	} else {
		rootSymbolName = p.root.(*Symbol).slot()
		rootObj, found, err = scope.Lookup(ctx, rootSymbolName)
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, fmt.Errorf("object %q not found", p.root.(*Symbol).Name)
		}
	}

	w := &pathWriter{r: r, path: p, keys: keys, value: value}
	if rootSymbolName == "" {
		w.self = selfCell(scope)
	}
	newRoot, err := w.through(ctx, rootObj, 0)
	if err != nil {
		return nil, err
	}

	// Update the root object in the environment (respects sealed scope boundaries)
	// For self, update the dynamic scope so subsequent references see the change
	if rootSymbolName == "" {
		scope.MutateSelf(newRoot)
	} else {
		scope.Update(rootSymbolName, newRoot)
	}

	// The write's value is what it stored at the end of the path, as its
	// type says: `xs[0] += 1` is the new element, not the copied list.
	return w.stored, nil
}

// pathWriter performs one path write: see evalPathAssignment.
type pathWriter struct {
	r      *Reassignment
	path   *writePath
	keys   []Value // keys[d]: the index or key of links[d], an element
	value  Value
	stored Value         // the value written at the end of the path
	self   *DynamicScope // holds the root, when that is `self`
}

// through returns cur, the value at depth d of the path, copied with the
// rest of the path written.
func (w *pathWriter) through(ctx context.Context, cur Value, d int) (Value, error) {
	target, here := w.path.target(), w.path.labels[d]
	if _, isNull := cur.(NullValue); isNull {
		// A link asserted with ! raises like any other assertion.
		if w.path.asserted[d] {
			return nil, fmt.Errorf("non-null assertion failed: value is null")
		}
		return nil, fmt.Errorf("cannot assign to %s: %s is null", target, here)
	}
	link := w.path.links[d]
	// A plain write of the last link doesn't read what it replaces: `m[k]
	// = v` adds a missing key.
	replaces := d == len(w.path.links)-1 && w.r.Modifier == "="

	if link.index == nil {
		obj, ok := cur.(ValueScope)
		if !ok {
			if _, isFn := cur.(FunctionValue); isFn {
				return nil, fmt.Errorf("cannot assign to %s: %s is computed, not a stored field", target, here)
			}
			return nil, fmt.Errorf("cannot assign to %s: %s is not an object", target, here)
		}
		fork := cowFork(obj)
		if made, ok := fork.(*Object); ok {
			if w.self != nil && d == 0 {
				made.inst = w.self.writtenAs(made.inst)
			} else if link.on != nil {
				as, _ := runtimeType(ctx, link.on).(*Type)
				made.inst = writtenInstance(made.inst, as)
			}
		}
		var child Value
		if !replaces {
			v, found, err := fork.Lookup(ctx, link.field)
			if err != nil {
				return nil, err
			}
			if !found {
				return nil, fmt.Errorf("field %q not found", link.field)
			}
			child = v
		}
		next, err := w.next(ctx, child, d)
		if err != nil {
			return nil, err
		}
		cowBind(fork, link.field, next)
		return fork.(Value), nil
	}

	// The element written may not fit the type the collection recorded for
	// its elements (null in a [Int!] widened to [Int]), so each copy records
	// what both fit, as Map.with does (see joinRecordedTypes).
	key := w.keys[d]
	switch c := cur.(type) {
	case ListValue:
		i, ok := key.(IntValue)
		if !ok {
			return nil, fmt.Errorf("index must be an integer, got %T", key)
		}
		if i.Val < 0 || i.Val >= len(c.Elements) {
			return nil, indexOutOfRange(target, i.Val, len(c.Elements))
		}
		next, err := w.next(ctx, c.Elements[i.Val], d)
		if err != nil {
			return nil, err
		}
		elems := slices.Clone(c.Elements)
		elems[i.Val] = next
		elemType := joinRecordedTypes(c.ElemType, false, recordedValueType(next), false)
		return ListValue{Elements: elems, ElemType: elemType}, nil
	case MapValue:
		k, ok := key.(StringValue)
		if !ok {
			return nil, fmt.Errorf("map key must be a string, got %T", key)
		}
		child, found := c.Get(k.Val)
		if !found && !replaces {
			return nil, missingKey(target, k.Val)
		}
		next, err := w.next(ctx, child, d)
		if err != nil {
			return nil, err
		}
		m := c.With(k.Val, next)
		m.ValType = joinRecordedTypes(c.ValType, len(c.Keys) == 0, recordedValueType(next), false)
		return m, nil
	}
	return nil, fmt.Errorf("cannot assign to %s: %s is not a list or map", target, here)
}

// next returns the new value of the link at depth d+1, which holds child:
// the rest of the path written through it, or, at the end of the path, the
// value assigned or combined with it.
func (w *pathWriter) next(ctx context.Context, child Value, d int) (Value, error) {
	if d < len(w.path.links)-1 {
		return w.through(ctx, child, d+1)
	}
	if w.r.Modifier == "=" {
		w.stored = w.value
		return w.value, nil
	}
	combined, err := w.r.combine(child, w.value, w.path.target())
	if err != nil {
		return nil, err
	}
	w.stored = combined
	return combined, nil
}

// cowFork copies one link of a copy-on-write path. Objects copy their top
// write generation as a sibling (see Object.cowCopy) rather than deriving a
// child, so repeated writes don't build ever-deeper parent chains.
func cowFork(v ValueScope) ValueScope {
	if obj, ok := v.(*Object); ok {
		return obj.cowCopy()
	}
	return v.Derive(false)
}

// cowBind writes a field on a link cowFork just copied.
func cowBind(v ValueScope, name string, value Value) {
	if obj, ok := v.(*Object); ok {
		obj.bindOverPending(name, value, obj.Visibility(name))
		return
	}
	v.Bind(name, value, v.Visibility(name))
}

// markWrittenElements marks the elements a write path goes through
// (`xs[i] = v`, `xs[i].a = v`, `m[k] += v`): they are typed as the
// collection's elements, not as nullable reads, since a write raises where
// a read would be null (an index out of range; a key missing, but for
// `m[k] = v`, which adds it).
func markWrittenElements(target Node) {
	for node, more := target, true; more; node, more = pathParent(node) {
		if ix, ok := pathLink(node).(*Index); ok {
			ix.written = true
		}
	}
}

// checkAssignmentPath rejects a path write that doesn't start at a name or
// `self` (`f().c = 1`, `f()[0] = 1`): there is no binding to copy the
// updated value back to. A link of the path may be asserted non-null
// (`a.b!.c = 1`): the write raises if it is null.
func checkAssignmentPath(target Node) error {
	node := target
	what := "a field"
	for {
		parent, ok := pathParent(node)
		if !ok {
			break
		}
		what = "a field"
		if _, isIndex := pathLink(node).(*Index); isIndex {
			what = "an element"
		}
		node = parent
	}
	root := pathLink(node)
	switch root.(type) {
	case *Symbol, *SelfKeyword:
		return nil
	}
	return NewInferError(fmt.Errorf("cannot assign to %s of %s: %s write must start at a name or self, which is what it updates; copy the value to a local and assign to that", what, strings.TrimSpace(Format(root)), what), root)
}

// checkRootAfterValue rejects a field write whose root name was narrowed to
// non-null, when inferring the value (which runs first: Reassignment.Eval
// evaluates it before walking the path) may have set the root to null:
// `cur.n = clear` with `clear` assigning `cur = null`. checkPathLinks, run
// before the value, saw the narrowing still in force. A root asserted with
// `!` is checked when the write runs.
func checkRootAfterValue(ctx context.Context, env hm.Env, target Node) error {
	switch target.(type) {
	case *Select, *Index:
	default:
		return nil
	}
	var node Node = target
	asserted := false
walk:
	for {
		switch n := node.(type) {
		case *Select:
			node = n.Receiver
			asserted = false
		case *Index:
			node = n.Receiver
			asserted = false
		case *NonNullAssert:
			node = n.Expr
			asserted = true
		default:
			break walk
		}
	}
	root, ok := node.(*Symbol)
	if !ok || asserted || activeNarrowing(env, root.Name) == nil {
		return nil
	}
	scheme, ok := env.SchemeOf(root.Name)
	if !ok {
		return nil
	}
	narrowed, _ := scheme.Type()
	if t := readNarrowed(ctx, env, root.Name, root, narrowed); !knownNullable(t) {
		return nil
	}
	path := strings.TrimSpace(Format(target))
	rest := strings.TrimPrefix(path, root.Name)
	return NewInferError(fmt.Errorf(
		"cannot assign to %s: the value is evaluated first, and it may set `%s` to null; compute the value into a local, then check `%s` for null (`let v = ...; if (%s != null) { %s = v }`), or assert it (`%s!%s = ...`)",
		path, root.Name, root.Name, root.Name, path, root.Name, rest), root)
}

// checkPathLinks rejects a field write through a link that may be null
// (`a.maybe.x = 4`, which would have nothing to copy and write into) or is a
// computed member (`a.comp.x = 4`, which has nothing to store into), once
// the target is inferred. A link asserted with `!` is non-null. Computed
// links are reported first, anywhere on the path: asserting a link can't
// make the write possible then.
func checkPathLinks(env hm.Env, target Node) error {
	var links []Node
	for node := target; ; {
		recv, ok := pathParent(node)
		if !ok {
			break
		}
		links = append(links, recv)
		node = recv
	}
	for _, recv := range links {
		if computedLink(env, pathLink(recv)) {
			link := strings.TrimSpace(Format(pathLink(recv)))
			return NewInferError(fmt.Errorf("cannot assign to %s: %s is computed, not a stored field", strings.TrimSpace(Format(target)), link), recv)
		}
	}
	for _, recv := range links {
		if typed, ok := recv.(interface{ GetInferredType() hm.Type }); ok {
			if rt := typed.GetInferredType(); rt != nil && knownNullable(rt) {
				link := strings.TrimSpace(Format(recv))
				rest := strings.TrimPrefix(strings.TrimSpace(Format(target)), link)
				// An element read isn't narrowed by a null check.
				check := ", or check it for null first"
				if _, isIndex := recv.(*Index); isIndex {
					check = ""
				}
				return NewInferError(fmt.Errorf("cannot assign to %s: %s may be null; assert it with ! to raise if it is (`%s!%s = ...`)%s", strings.TrimSpace(Format(target)), link, link, rest, check), recv)
			}
		}
	}
	return nil
}

// computedLink reports whether a link of a write path is a computed member
// (a zero-arity function, auto-called on read).
func computedLink(env hm.Env, link Node) bool {
	var t hm.Type
	switch l := link.(type) {
	case *Symbol:
		// A type name is a constructor, not a computed member.
		if ts, ok := env.(TypeScope); ok {
			if _, isType := ts.NamedType(l.Name); isType {
				return false
			}
		}
		scheme, ok := env.SchemeOf(l.Name)
		if !ok {
			return false
		}
		t, _ = scheme.Type()
	case *Select:
		typed, ok := l.Receiver.(interface{ GetInferredType() hm.Type })
		if !ok {
			return false
		}
		rt, _ := stripNonNull(typed.GetInferredType())
		rec, ok := rt.(TypeScope)
		if !ok {
			return false
		}
		scheme, ok := rec.SchemeOf(l.Field.Name)
		if !ok {
			return false
		}
		t, _ = scheme.Type()
	default:
		return false
	}
	return fnTypeOf(t) != nil
}

// writeLink is one link of a write path: a field (`.a`), or an element
// (`[i]`) at an index or key evaluated as the write walks the path.
type writeLink struct {
	field string
	index Node
	// on is the static type of what the field is of.
	on *Type
}

// writePath is a write target's path: its root (a Symbol or self), its
// links from the root, the depths of the links asserted non-null (0 for the
// root, d for the value of links[d-1]), and how each depth is written in
// messages (labels[d]; labels[len(links)] is the whole target).
type writePath struct {
	root     Node
	links    []writeLink
	asserted map[int]bool
	labels   []string
}

// getPath returns a path write's root, links and asserted depths.
func getPath(target Node) (*writePath, error) {
	p := &writePath{asserted: map[int]bool{}}
	var assertedAbove []int
	node := target
walk:
	for {
		switch n := node.(type) {
		case *NonNullAssert:
			assertedAbove = append(assertedAbove, len(p.links))
			node = n.Expr
		case *Select:
			p.links = append([]writeLink{{field: n.Field.Name, on: n.receiverType}}, p.links...)
			node = n.Receiver
		case *Index:
			p.links = append([]writeLink{{index: n.Index}}, p.links...)
			node = n.Receiver
		default:
			break walk
		}
	}
	for _, above := range assertedAbove {
		p.asserted[len(p.links)-above] = true
	}
	switch root := node.(type) {
	case *Symbol:
		p.labels = []string{root.Name}
	case *SelfKeyword:
		p.labels = []string{"self"}
	default:
		return nil, fmt.Errorf("complex receivers must start with a symbol or self keyword")
	}
	p.root = node
	for _, l := range p.links {
		label := p.labels[len(p.labels)-1]
		if l.index == nil {
			label += "." + l.field
		} else {
			label += "[" + strings.TrimSpace(Format(l.index)) + "]"
		}
		p.labels = append(p.labels, label)
	}
	return p, nil
}

// target is how the whole write target is written, for messages.
func (p *writePath) target() string { return p.labels[len(p.labels)-1] }

// indexOutOfRange and missingKey are the errors of a write through an
// element that isn't there: both backends raise them alike.
func indexOutOfRange(target string, i, n int) error {
	return fmt.Errorf("cannot assign to %s: index %d is out of range (length %d)", target, i, n)
}

func missingKey(target, key string) error {
	return fmt.Errorf("cannot assign to %s: no key %q", target, key)
}

func (r *Reassignment) performAddition(left, right Value, varName string) (Value, error) {
	switch l := left.(type) {
	case IntValue:
		switch r := right.(type) {
		case IntValue:
			return IntValue{Val: l.Val + r.Val}, nil
		case FloatValue:
			return FloatValue{Val: float64(l.Val) + r.Val}, nil
		}
		return nil, fmt.Errorf("Reassignment.Eval: cannot add %T to int variable %q", right, varName)

	case FloatValue:
		switch r := right.(type) {
		case IntValue:
			return FloatValue{Val: l.Val + float64(r.Val)}, nil
		case FloatValue:
			return FloatValue{Val: l.Val + r.Val}, nil
		}
		return nil, fmt.Errorf("Reassignment.Eval: cannot add %T to float variable %q", right, varName)

	case StringValue:
		if r, ok := right.(StringValue); ok {
			return StringValue{Val: l.Val + r.Val}, nil
		}
		return nil, fmt.Errorf("Reassignment.Eval: cannot add %T to string variable %q", right, varName)

	case ListValue:
		if rl, ok := right.(ListValue); ok {
			return concatLists(l, rl, r.targetType), nil
		}
		return nil, fmt.Errorf("Reassignment.Eval: cannot add %T to list variable %q", right, varName)

	default:
		return nil, fmt.Errorf("Reassignment.Eval: addition not supported for type %T", left)
	}
}

func (r *Reassignment) Walk(fn func(Node) bool) {
	if !fn(r) {
		return
	}
	r.Target.Walk(fn)
	r.Value.Walk(fn)
}

// DirectiveLocation represents a valid location where a directive can be applied
type DirectiveLocation struct {
	InferredTypeHolder
	Name string
}

// DirectiveDecl represents a directive declaration
type DirectiveDecl struct {
	InferredTypeHolder
	Name       string
	Args       []*FieldDecl
	Locations  []DirectiveLocation
	Directives []*DirectiveApplication
	DocString  string
	Loc        *SourceLocation

	// declScope is the scope the directive is declared in, where its
	// argument types resolve: an imported module's directive names that
	// module's types (its own scalar JSON), not whatever the applying
	// file's scope binds to those names. Nil resolves them where applied.
	declScope TypeScope
	webMemo   bool // the directive declared by the standard Web module
	stdJS     bool // declared by the standard JS module

	// Validate, when set, checks a type whose fields apply the directive,
	// once per type however many of its fields do. Directives checked
	// together (a format's @field and @ignore) share one validator, which
	// then runs once. Set by Go code declaring a builtin directive.
	Validate *DirectiveValidator
}

// DirectiveValidator checks the applications of a set of directives across
// one type's fields, as a type is inferred, so mistakes surface as compile
// errors.
type DirectiveValidator struct {
	Check func(owner *Type) error
}

// validateAppliedDirectives runs the validators of the directives applied to
// mod's fields, each once.
func validateAppliedDirectives(mod *Type) error {
	var seen []*DirectiveValidator
	for name := range mod.Bindings(PrivateVisibility) {
		for _, app := range mod.GetDirectives(name) {
			decl := app.Decl()
			if decl == nil || decl.Validate == nil || slices.Contains(seen, decl.Validate) {
				continue
			}
			seen = append(seen, decl.Validate)
			if err := decl.Validate.Check(mod); err != nil {
				return err
			}
		}
	}
	return nil
}

var _ Node = &DirectiveDecl{}
var _ Hoister = &DirectiveDecl{}

func (d *DirectiveDecl) DeclaredSymbols() []string {
	return []string{d.Name} // Directive declarations declare their name
}

func (d *DirectiveDecl) ReferencedSymbols() []string {
	var symbols []string
	// Add symbols from argument types and default values
	for _, arg := range d.Args {
		if arg.Type_ != nil {
			symbols = append(symbols, arg.Type_.ReferencedSymbols()...)
		}
		if arg.Value != nil {
			symbols = append(symbols, arg.Value.ReferencedSymbols()...)
		}
	}
	return symbols
}

func (d *DirectiveDecl) Body() hm.Expression { return nil }

func (d *DirectiveDecl) GetSourceLocation() *SourceLocation { return d.Loc }

func (d *DirectiveDecl) Hoist(ctx context.Context, env hm.Env, fresh hm.Fresher, pass int) error {
	if pass == 0 {
		// Add directive to environment during hoisting so it's available for later use
		if e, ok := env.(TypeScope); ok {
			d.declScope = e
			m := moduleScopeFromContext(ctx)
			d.webMemo = d.Name == "memoize" && m != nil && m.dang != nil && m.dang.std && m.dang.dir == "std/web"
			d.stdJS = m != nil && m.dang != nil && m.dang.std && m.dang.dir == "std/js"
			e.AddDirective(d.Name, d)
		}
	}
	return nil
}

func (d *DirectiveDecl) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	// Validate argument types
	for _, arg := range d.Args {
		if arg.Type_ != nil {
			_, err := arg.Type_.Infer(ctx, env, fresh)
			if err != nil {
				return nil, fmt.Errorf("DirectiveDecl.Infer: arg %q type: %w", arg.Name.Name, err)
			}
		}
		if arg.Value != nil {
			_, err := arg.Value.Infer(ctx, env, fresh)
			if err != nil {
				return nil, fmt.Errorf("DirectiveDecl.Infer: arg %q default value: %w", arg.Name.Name, err)
			}
		}
	}

	// Directive declarations don't have a meaningful runtime type
	return hm.TypeVariable('d'), nil
}

func (d *DirectiveDecl) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	// Directives are compile-time constructs, they don't evaluate to runtime values
	return NullValue{}, nil
}

func (d *DirectiveDecl) Walk(fn func(Node) bool) {
	if !fn(d) {
		return
	}
	for _, arg := range d.Args {
		if arg.Value != nil {
			arg.Value.Walk(fn)
		}
		// TypeNode doesn't have Walk method - skip arg.Type_
	}
}

// DirectiveApplication represents the application of a directive
type DirectiveApplication struct {
	InferredTypeHolder
	Scope       *NamedTypeNode
	Name        string
	Args        []Keyed[Node]
	IsPrefix    bool // True if directive appeared before the name (prefix position)
	OnCall      bool
	memoFrame   TypeScope     // binding of an unqualified callee
	memoBuilder *FunctionBase // exact declaration proved safe at this call
	Loc         *SourceLocation

	// scopeType and decl are what Scope and Name resolved to when the
	// application was inferred, so readers match a directive by identity
	// (the JSON scalar's @field) rather than by how it is spelled.
	scopeType *Type
	decl      *DirectiveDecl
}

// ScopeType is the type the application's scope resolved to (JSONModule for
// @JSON.field), or nil if it is unscoped or not yet inferred.
func (d *DirectiveApplication) ScopeType() *Type { return d.scopeType }

// Decl is the declaration the application resolved to, or nil if it is not
// yet inferred.
func (d *DirectiveApplication) Decl() *DirectiveDecl { return d.decl }

var _ Node = (*DirectiveApplication)(nil)

func (d *DirectiveApplication) DeclaredSymbols() []string {
	return nil // Directive applications don't declare anything
}

func (d *DirectiveApplication) ReferencedSymbols() []string {
	var symbols []string
	symbols = append(symbols, d.Name) // Reference the directive name
	for _, arg := range d.Args {
		symbols = append(symbols, arg.Value.ReferencedSymbols()...)
	}
	return symbols
}

func (d *DirectiveApplication) Body() hm.Expression { return nil }

func (d *DirectiveApplication) GetSourceLocation() *SourceLocation { return d.Loc }

func (d *DirectiveApplication) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	return WithInferErrorHandling(d, func() (hm.Type, error) {
		env := env.(TypeScope)
		if d.Scope != nil {
			// If the directive is scoped, resolve the scope type
			scopeType, err := d.Scope.Infer(ctx, env, fresh)
			if err != nil {
				return nil, fmt.Errorf("DirectiveApplication.Infer: scope type: %w", err)
			}
			scope, ok := scopeType.(TypeScope)
			if !ok {
				return nil, fmt.Errorf("directive @%s.%s not declared", d.Scope.Name, d.Name)
			}
			env = scope
			d.scopeType, _ = scopeType.(*Type)
		}

		// Check for import conflicts before resolving
		if conflicts := env.CheckDirectiveConflict(d.Name); len(conflicts) > 0 {
			return nil, fmt.Errorf("ambiguous reference to directive @%s: provided by imports %v", d.Name, conflicts)
		}

		// Validate that the directive exists and arguments match
		directiveDecl, found := env.GetDirective(d.Name)
		if !found {
			if d.Scope != nil {
				if scopeMod, ok := env.(*Type); ok {
					if scopeMod.IsMeta() {
						scopeMod = scopeMod.InstanceType()
					}
					hasDirective := func(p *Type) bool {
						_, ok := p.GetDirective(d.Name)
						return ok
					}
					if hint := shadowedPreludeMemberHint(scopeMod, hasDirective, hasDirective); hint != "" {
						return nil, fmt.Errorf("directive @%s.%s not declared; %s", d.Scope.Name, d.Name, hint)
					}
				}
				return nil, fmt.Errorf("DirectiveApplication.Infer: directive @%s.%s not declared", d.Scope.Name, d.Name)
			}
			return nil, fmt.Errorf("DirectiveApplication.Infer: directive @%s not declared", d.Name)
		}

		if d.OnCall && !directiveDecl.webMemo {
			return nil, fmt.Errorf("only Web's @memoize may annotate a call")
		}
		if !d.OnCall && directiveDecl.webMemo {
			return nil, fmt.Errorf("write @memoize on the call, not the declaration")
		}
		// Validate arguments match the directive declaration
		err := d.validateArguments(ctx, directiveDecl, env, fresh)
		if err != nil {
			return nil, fmt.Errorf("DirectiveApplication.Infer: %w", err)
		}
		d.decl = directiveDecl
		if p := profileOf(ctx); p != nil && isJSDirective(d) {
			if !jsBindingOf([]*DirectiveApplication{d}, "").pure {
				p.refuse(d, "cannot prove @js pure; move host reads to events or commands, or explicitly trust a deterministic implementation with pure: true")
			}
		}

		// Directive applications don't have a meaningful type for inference
		return hm.TypeVariable('d'), nil
	})
}

func (d *DirectiveApplication) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	// Directive applications are compile-time annotations, no runtime evaluation
	return NullValue{}, nil
}

func (d *DirectiveApplication) Walk(fn func(Node) bool) {
	if !fn(d) {
		return
	}
	for _, arg := range d.Args {
		arg.Value.Walk(fn)
	}
}

// validateArguments checks that directive application arguments match the declaration
func (d *DirectiveApplication) validateArguments(ctx context.Context, decl *DirectiveDecl, env hm.Env, fresh hm.Fresher) error {
	// Validate positional args come before named args
	seenNamed := false
	for _, arg := range d.Args {
		if arg.Positional && seenNamed {
			return fmt.Errorf("positional arguments must come before named arguments")
		}
		if !arg.Positional {
			seenNamed = true
		}
	}

	// Map positional arguments to parameter names by index and resolve their keys
	positionalIndex := 0
	providedArgs := make(map[string]Node)

	// Argument types name types where the directive is declared.
	var declEnv hm.Env = env
	if decl.declScope != nil {
		declEnv = decl.declScope
	}

	for i, arg := range d.Args {
		if arg.Positional {
			if positionalIndex >= len(decl.Args) {
				return fmt.Errorf("too many positional arguments: got %d, expected at most %d",
					positionalIndex+1, len(decl.Args))
			}
			paramName := decl.Args[positionalIndex].Name.Name
			d.Args[i].Key = paramName
			providedArgs[paramName] = arg.Value
			// Resolve the positional argument's key for downstream consumers
			d.Args[i].Key = paramName
			positionalIndex++
		} else {
			providedArgs[arg.Key] = arg.Value
		}
	}

	// Check each declared argument
	for _, declArg := range decl.Args {
		providedArg, provided := providedArgs[declArg.Name.Name]

		if !provided {
			// Check if argument has a default value
			if declArg.Value == nil {
				// Check if the argument type is nullable (optional)
				if declArg.Type_ != nil {
					argType, err := declArg.Type_.Infer(ctx, declEnv, fresh)
					if err != nil {
						return err
					}
					if _, isNonNull := argType.(hm.NonNullType); isNonNull {
						return fmt.Errorf("required argument %q not provided", declArg.Name.Name)
					}
				}
			}
			continue
		}

		// Validate provided argument type matches declared type
		if declArg.Type_ != nil {
			expectedType, err := declArg.Type_.Infer(ctx, declEnv, fresh)
			if err != nil {
				return fmt.Errorf("failed to infer expected type for argument %q: %w", declArg.Name.Name, err)
			}

			// A bare enum value resolves against the parameter's type, as in
			// a call: @cache(policy: NEVER).
			argCtx := withExpectedType(ctx, providedArg, expectedType)
			providedType, err := providedArg.Infer(argCtx, env, fresh)
			if err != nil {
				return fmt.Errorf("failed to infer type for provided argument %q: %w", declArg.Name.Name, err)
			}

			// Use type unification instead of equality to allow non-null types to be provided where nullable types are expected
			if _, err := hm.Assignable(providedType, expectedType); err != nil {
				return fmt.Errorf("argument %q type mismatch: expected %s, got %s", declArg.Name.Name, expectedType, providedType)
			}
		}
	}

	// Check for unexpected arguments
	for argName := range providedArgs {
		found := false
		for _, declArg := range decl.Args {
			if declArg.Name.Name == argName {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("unexpected argument %q", argName)
		}
	}

	return nil
}

// ImportDecl represents a GraphQL schema import statement
type ImportDecl struct {
	InferredTypeHolder
	Name *Symbol // The import name (e.g., "Dagger", "Test")
	Loc  *SourceLocation

	client        graphql.Client
	schema        *introspection.Schema
	inferred      TypeScope
	namespaceSlot string // private runtime namespace for operations and spreads

	// dangMod is set for native Dang module imports (config.DangModuleDir).
	// It carries the compiled module reused at Eval, mirroring how client/schema
	// are stashed for GraphQL imports.
	dangMod *dangModule

	// Only sequential imports have a plan. The declaration ID is stable
	// across inference passes; the installed names are not.
	blockID       uint64
	blockBindings map[string]blockImportBinding

	// unbound is set when the native module failed its check: the public
	// names it declares, which the import would have bound unqualified, for
	// their uses to fail quietly (see inferImportsPhaseResilient).
	unbound []string

	// target is the target the import was resolved for: a native module is
	// checked for its importer's (see Target), so a node inferred again for
	// another target, as an editor's cached parse may be, resolves again.
	target Target

	// Prepared source retains schema/type metadata, never a client. Evaluation
	// resolves this import against the current invocation's configuration.
	prepared bool
}

type ImportConfig struct {
	Name   string
	Client graphql.Client
	Schema *introspection.Schema

	// AutoImport causes this import to be injected into every file
	// without an explicit import statement. Used by SDKs (e.g. Dagger)
	// that want their import available implicitly.
	AutoImport bool

	// Dagger indicates this import connects to a Dagger Engine session.
	// Used by the LSP to find the client for module introspection.
	Dagger bool

	// DaggerVersion is the Dagger API version a Dagger import is written
	// against (see DaggerSource). The session Dang starts serves it, and a
	// Dagger module's schema is introspected at it instead of at the module's
	// engineVersion. Zero means `dagger = true`, which declares no version:
	// the API served follows the version of the dagger CLI that starts the
	// session, and a module's schema follows its engineVersion. Format it
	// with DaggerVersionString ("vX.Y.Z" with any prerelease, or "" for
	// zero), not String, which formats Dang versions.
	DaggerVersion Version

	// DangModuleDir, when non-empty, marks this as a native Dang module import
	// (not a GraphQL schema). It is the resolved absolute path to the module's
	// directory; the module is compiled from source and its `pub` declarations
	// become the import's API. See import_dang.go.
	DangModuleDir string

	// stdDir is set for an import of a std module (see std.go): the module's
	// directory in stdFS. Only loadImportConfig makes these, for a name no
	// config binds.
	stdDir string
}

type importConfigsKey struct{}
type schemaModuleCacheKey struct{}

// WithSchemaModuleCache attaches a schema-module cache to ctx. The cache is
// consulted by ImportDecl.Infer so every import of the same schema under the
// same name — whether at file top level, in a sibling file, nested inside a
// block, or in another module of the build — gets the same *Type identity.
// Without a shared cache, each TypeScopeFromSchema call produces a distinct
// module and types fail to unify. See schemaModuleKey for what identifies a
// schema.
//
// Callers that want the cache to persist across multiple inference passes
// (the LSP, for instance, where each keystroke is a fresh pass over the same
// directory) construct the cache themselves and reuse it. ContextWithImportConfigs
// auto-creates a per-call cache when none is attached, so one-shot callers
// don't have to, and the modules a build compiles inherit it.
func WithSchemaModuleCache(ctx context.Context, cache *sync.Map) context.Context {
	return context.WithValue(ctx, schemaModuleCacheKey{}, cache)
}

func ContextWithImportConfigs(ctx context.Context, configs ...ImportConfig) context.Context {
	return context.WithValue(withImportCaches(ctx), importConfigsKey{}, configs)
}

// withImportCaches attaches fresh schema-module and Dang-module caches to ctx
// unless it has them. The inference entry points call it, so that even a
// program configuring no imports (a script without a dang.toml) gets one
// instance of each std module it reaches, however many of its modules import
// it.
func withImportCaches(ctx context.Context) context.Context {
	if _, ok := ctx.Value(schemaModuleCacheKey{}).(*sync.Map); !ok {
		ctx = WithSchemaModuleCache(ctx, &sync.Map{})
	}
	if _, ok := ctx.Value(dangModuleCacheKey{}).(*sync.Map); !ok {
		ctx = WithDangModuleCache(ctx, &sync.Map{})
	}
	return ctx
}

// ImportConfigsFromContext returns the configs ContextWithImportConfigs
// attached to ctx.
func ImportConfigsFromContext(ctx context.Context) []ImportConfig {
	configs, _ := ctx.Value(importConfigsKey{}).([]ImportConfig)
	return configs
}

// schemaModuleKey identifies a schema module in the schema-module cache: the
// import's name and the schema's content.
//
// The content, not where it came from: two modules that each import one API,
// through sessions or endpoints of their own, get one set of types, so a User
// one returns is a User to the other. (A Dagger module's own schema, which
// adds its functions, differs from the plain API a library introspects, and
// so does not share them.) Values still keep their own import's client (see
// ImportDecl.Eval), so each module talks to the endpoint it configured. A
// schema's types are qualified by the import's name (Test.User), and within
// a module two names for one schema are two namespaces (an enum value both
// provide is ambiguous), so the name is part of the key too.
type schemaModuleKey struct {
	name   string
	schema string // schemaFingerprint
}

type schemaFingerprintKey string // import name

type lastSchemaFingerprint struct {
	schema weak.Pointer[introspection.Schema]
	digest string
}

// A module's files generally share a schema pointer, as do repeated LSP
// passes. Remember the last pointer per name so those hits don't rehash the
// schema. Re-resolving an import replaces the entry; a long-lived cache
// neither accumulates pointers nor keeps duplicate schemas alive.
func schemaFingerprint(cache *sync.Map, name string, schema *introspection.Schema) string {
	key := schemaFingerprintKey(name)
	ptr := weak.Make(schema)
	if v, ok := cache.Load(key); ok {
		if last := v.(lastSchemaFingerprint); last.schema == ptr {
			return last.digest
		}
	}
	// Schemas are plain data: ParentObject, the one back-pointer, isn't
	// marshaled.
	data, err := json.Marshal(schema)
	if err != nil {
		// Unreachable for plain data; fall back to the schema's identity.
		return fmt.Sprintf("%p", schema)
	}
	sum := sha256.Sum256(data)
	fp := hex.EncodeToString(sum[:])
	cache.Store(key, lastSchemaFingerprint{schema: ptr, digest: fp})
	return fp
}

// introspectedSchemaKey keys the schema introspected through a client in the
// Dang-module cache (see introspectOnce).
type introspectedSchemaKey struct {
	client graphql.Client
	dagger bool
}

// introspectOnce introspects the schema of an import that names none, once
// per client per build: every import of it then shares one schema, and so
// one schema module, even if the server lists its types in another order on
// another request. The schemas are kept in the Dang-module cache, which lasts
// one build, rather than the schema-module cache, which the LSP keeps across
// passes that each make new clients for imported modules.
func introspectOnce(ctx context.Context, client graphql.Client, dagger bool) (*introspection.Schema, error) {
	cache := dangModuleCacheFromContext(ctx)
	if cache == nil || client == nil || !reflect.TypeOf(client).Comparable() {
		return introspectSchema(ctx, client, dagger)
	}
	key := introspectedSchemaKey{client: client, dagger: dagger}
	if v, ok := cache.Load(key); ok {
		return v.(*introspection.Schema), nil
	}
	schema, err := introspectSchema(ctx, client, dagger)
	if err != nil {
		return nil, err
	}
	v, _ := cache.LoadOrStore(key, schema)
	return v.(*introspection.Schema), nil
}

// sharedImportModule returns the schema module for an import of schema as
// name, building it on the first request in the build (see schemaModuleKey).
func sharedImportModule(ctx context.Context, name string, schema *introspection.Schema) (TypeScope, error) {
	cache, _ := ctx.Value(schemaModuleCacheKey{}).(*sync.Map)
	if cache == nil {
		return TypeScopeFromSchema(name, schema)
	}
	key := schemaModuleKey{name: name, schema: schemaFingerprint(cache, name, schema)}
	if v, ok := cache.Load(key); ok {
		return v.(TypeScope), nil
	}
	mod, err := TypeScopeFromSchema(name, schema)
	if err != nil {
		return nil, err
	}
	cache.Store(key, mod)
	return mod, nil
}

var _ Node = &ImportDecl{}

func (i *ImportDecl) DeclaredSymbols() []string {
	return []string{i.Name.Name}
}

func (i *ImportDecl) ReferencedSymbols() []string {
	return nil // Imports don't reference existing symbols
}

func (i *ImportDecl) Body() hm.Expression { return nil }

func (i *ImportDecl) GetSourceLocation() *SourceLocation { return i.Loc }

var _ hm.Inferer = &ImportDecl{}

func (i *ImportDecl) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	i.blockBindings = nil
	return WithInferErrorHandling(i, func() (hm.Type, error) {
		// Resolve i.inferred to the shared module for this import in ctx. The
		// build-wide caches ensure every ImportDecl resolving to the same
		// source — whether at file top level, in a sibling file, nested inside
		// a block, or in another module — gets the same *Type identity.
		// Without them, each import would produce a distinct module and types
		// would fail to unify.
		//
		// Subsequent calls (e.g. LSP reusing cached blocks) reuse the
		// per-node i.inferred but still install into the current env, since
		// the env changes per file or per nested scope. A native module
		// resolved for another target is resolved again: its code was
		// checked for that one (a std module is the same for both, see
		// loadStdModule).
		target := TargetOf(ctx)
		profile := profileOf(ctx)
		// The application profile is separate from the GraphQL target.
		// A cached AST can cross that boundary too (including std).
		if mod := i.dangMod; mod != nil && (!mod.std && i.target != target || (mod.profile != nil) != profilesImports(ctx)) {
			i.inferred, i.dangMod = nil, nil
		}
		if i.inferred == nil {
			i.unbound = nil
			config, err := i.loadImportConfig(ctx)
			if err != nil {
				return nil, err
			}
			i.target = target
			if config.DangModuleDir != "" || config.stdDir != "" {
				// Native Dang module: compile the module directory under its
				// own moduleScope and install its public type scope. Keyed by
				// resolved dir in the ctx-scoped Dang-module cache, so every
				// importer of the same dir gets one *Type identity and its
				// types unify — the schema cache's guarantee, by directory.
				// A std module is keyed by its name likewise (loadStdModule).
				var mod *dangModule
				if config.stdDir != "" {
					mod, err = loadStdModule(ctx, i.Name.Name, config.stdDir)
				} else {
					mod, err = loadDangModule(ctx, i.Name.Name, config.DangModuleDir)
					err = importedErrors(ctx, i, config.DangModuleDir, err)
				}
				if err != nil {
					if mod != nil {
						i.unbound = mod.unbound
					}
					return nil, err
				}
				i.dangMod = mod
				// Importers see the module's own declarations, not the
				// prelude it was checked against, named as this import
				// names them.
				i.inferred = mod.namespace(i.Name.Name)
			} else {
				mod, err := sharedImportModule(ctx, i.Name.Name, config.Schema)
				if err != nil {
					return nil, fmt.Errorf("import %s: %w", i.Name.Name, err)
				}
				i.client = config.Client
				i.schema = config.Schema
				i.inferred = mod
			}
		}
		if profile != nil {
			profile.imported(i)
		}
		if i.schema != nil {
			noteGraphQLImport(ctx, i)
		}
		if importsWeb(i) {
			noteWebImport(ctx, i)
		}

		if typeScope, ok := env.(TypeScope); ok {
			installImportedTypeScope(typeScope, i.Name.Name, i.inferred, locallyDeclared(ctx))
			i.namespaceSlot = registerNamespaceSlot(typeScope, i.Name.Name, i.namespaceSlot)
			if blockImportDecl(typeScope) == i {
				if err := i.planBlockImport(envFrame(env)); err != nil {
					return nil, err
				}
			}
		}

		return NonNull(i.inferred), nil
	})
}

func (i *ImportDecl) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	if i.inferred == nil {
		return nil, fmt.Errorf("ImportDecl.Eval: import not properly inferred")
	}

	// Native Dang module: evaluate its code (once, shared across importers) and
	// install its public value scope.
	if i.dangMod != nil {
		importValueScope, err := i.dangMod.exportsScope(ctx)
		if err != nil {
			return nil, err
		}
		if err := i.installValues(scope, importValueScope, locallyDeclared(ctx)); err != nil {
			return nil, err
		}
		return importValueScope, nil
	}

	// Create evaluation environment for the imported schema
	client, schema := i.client, i.schema
	if i.prepared {
		config, err := i.loadImportConfig(ctx)
		if err != nil {
			return nil, err
		}
		if config.DangModuleDir != "" || config.stdDir != "" || !samePreparedSchema(i.schema, config.Schema) {
			return nil, fmt.Errorf("prepared import %q has a different schema", i.Name.Name)
		}
		client, schema = config.Client, config.Schema
	}
	importValueScope := ValueScopeFromSchema(i.inferred, client, schema)

	if err := i.installValues(scope, importValueScope, locallyDeclared(ctx)); err != nil {
		return nil, err
	}

	return importValueScope, nil
}

// loadImportConfig resolves the ImportConfig for this import from context,
// introspecting the schema on demand if it hasn't been loaded yet.
func (i *ImportDecl) loadImportConfig(ctx context.Context) (ImportConfig, error) {
	for _, config := range ImportConfigsFromContext(ctx) {
		if config.Name == i.Name.Name {
			// Native Dang modules carry no GraphQL schema — the module is
			// compiled from source in ImportDecl.Infer. Skip introspection.
			if config.DangModuleDir != "" {
				return config, nil
			}
			if config.Schema == nil {
				var err error
				config.Schema, err = introspectOnce(ctx, config.Client, config.Dagger)
				if err != nil {
					return ImportConfig{}, fmt.Errorf("failed to introspect schema for import %q: %w", i.Name.Name, err)
				}
			}
			return config, nil
		}
	}
	// No config binds the name: a std module of that name, if there is one.
	// A config of the name, from dang.toml or an embedder, overrides it.
	if dir, ok := stdModuleDir(i.Name.Name); ok {
		return ImportConfig{Name: i.Name.Name, stdDir: dir}, nil
	}
	return ImportConfig{}, fmt.Errorf("no import config found for %q", i.Name.Name)
}

func (i *ImportDecl) Walk(fn func(Node) bool) {
	fn(i)
	// ImportDecl has no child nodes to walk
}
