package dang

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/vito/dang/v2/pkg/hm"
)

type Block struct {
	InferredTypeHolder
	Forms []Node
	Loc   *SourceLocation

	// Filled in during inference phase for non-inline blocks
	TypeScope TypeScope
	// FormScopes holds just the frames added by individual forms, for
	// editors assembling the visible bindings at a position in the block.
	FormScopes []TypeScope
}

var _ hm.Expression = (*Block)(nil)
var _ Evaluator = (*Block)(nil)
var _ Node = (*Block)(nil)

func (b *Block) DeclaredSymbols() []string {
	return nil // Blocks don't declare symbols directly (their forms do)
}

func (b *Block) ReferencedSymbols() []string {
	var symbols []string

	// Add symbols from all forms in the block
	for _, form := range b.Forms {
		symbols = append(symbols, form.ReferencedSymbols()...)
	}

	return symbols
}

func (f *Block) Body() hm.Expression { return f }

func (f *Block) GetSourceLocation() *SourceLocation { return f.Loc }

type Hoister interface {
	Hoist(context.Context, hm.Env, hm.Fresher, int) error
}

var _ Hoister = (*Block)(nil)

func (b *Block) Hoist(ctx context.Context, env hm.Env, fresh hm.Fresher, depth int) error {
	newEnv := env.Clone()
	var errs []error
	for _, form := range b.Forms {
		if hoister, ok := form.(Hoister); ok {
			if err := hoister.Hoist(ctx, newEnv, fresh, depth); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// ClassifiedForms holds forms categorized by their compilation phase
type ClassifiedForms struct {
	Imports         []Node // ImportDecl (must be processed before anything else)
	Directives      []Node // DirectiveDecl (must be processed first after imports)
	Constants       []Node // FieldDecl with constant values (literals, no function calls)
	Types           []Node // ObjectDecl
	Extensions      []Node // ExtendDecl
	Variables       []Node // FieldDecl with computed values (function calls, references)
	Functions       []Node // FunDecl and FieldDecl with function bodies
	NonDeclarations []Node // Everything else (assignments, expressions, etc.)
}

// formPhase is the compilation phase of a form (see ClassifiedForms).
type formPhase int

const (
	phaseImport formPhase = iota
	phaseDirective
	phaseConstant
	phaseType
	phaseExtension
	phaseVariable
	phaseFunction
	phaseNonDeclaration
)

// classifyForm returns the compilation phase of form.
func classifyForm(form Node) formPhase {
	switch f := form.(type) {
	case *ImportDecl:
		return phaseImport
	case *DirectiveDecl:
		return phaseDirective
	case *InterfaceDecl, *UnionDecl, *ObjectDecl, *EnumDecl, *ScalarDecl:
		return phaseType
	case *FragmentDecl:
		// A fragment's name is a type, and its body is inferred with the
		// type bodies, which may spread it.
		return phaseType
	case *ExtendDecl:
		return phaseExtension
	case *FieldDecl:
		if isConstantValue(f.Value) {
			return phaseConstant
		} else if f.funDecl() != nil {
			// Treat FieldDecl with function bodies as functions for proper
			// hoisting. Inference wraps a typed field's value in a Coerce, so
			// look through it: evaluation must classify the forms as
			// inference did.
			return phaseFunction
		}
		return phaseVariable
	case *FunDecl, *conditionalMembers:
		return phaseFunction
	default:
		// All non-declarations (assignments, expressions, assertions, etc.)
		return phaseNonDeclaration
	}
}

// classifyForms separates forms by their compilation phase requirements
func classifyForms(forms []Node) ClassifiedForms {
	var classified ClassifiedForms

	for _, form := range forms {
		switch classifyForm(form) {
		case phaseImport:
			classified.Imports = append(classified.Imports, form)
		case phaseDirective:
			classified.Directives = append(classified.Directives, form)
		case phaseConstant:
			classified.Constants = append(classified.Constants, form)
		case phaseType:
			classified.Types = append(classified.Types, form)
		case phaseExtension:
			classified.Extensions = append(classified.Extensions, form)
		case phaseVariable:
			classified.Variables = append(classified.Variables, form)
		case phaseFunction:
			classified.Functions = append(classified.Functions, form)
		default:
			classified.NonDeclarations = append(classified.NonDeclarations, form)
		}
	}

	return classified
}

// typeBodies lists the type bodies among the forms, in the order they are
// inferred: those of the types, and then of their extensions, which see all a
// type's own body settles.
func (c ClassifiedForms) typeBodies(env hm.Env) []scopedForm {
	return append(scopedForms(c.Types, env), scopedForms(c.Extensions, env)...)
}

// linkExtensions links the forms' extensions to the types declared beside them.
// Only a module's top-level ones are: any other reports itself, unlinked, when it
// is inferred.
func (c ClassifiedForms) linkExtensions(ctx context.Context, env hm.Env, fresh hm.Fresher, errs *InferenceErrors) {
	if len(c.Extensions) == 0 {
		return
	}
	if top := topLevelFrameFrom(ctx); top != nil && !isTopLevelFrame(envFrame(env), top) || top == nil && inFunctionBody(ctx) {
		return
	}
	linkExtensions(ctx, scopedForms(c.Types, env), scopedForms(c.Extensions, env), fresh, errs)
}

// DeclareFormsWithPhases performs the declaration/signature half of phased
// compilation. It establishes imports, directives, constants, type names,
// object/interface/union shapes, constructors, fields, and function signatures,
// but deliberately does not infer computed variables, function bodies, or other
// executable expressions.
//
// This is the boundary used by tooling that needs a module's public API before
// the full program can be checked, such as Dagger self-call bootstrapping.
func DeclareFormsWithPhases(ctx context.Context, forms []Node, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	errs := &InferenceErrors{}
	checkUnionBodies(errs, forms)
	classified := classifyForms(forms)
	// Unqualified imports don't claim the names these forms declare.
	ctx = withLocalDecls(ctx, forms)

	phases := []struct {
		name string
		fn   func(*InferenceErrors) (hm.Type, error)
	}{
		{"imports", func(errs *InferenceErrors) (hm.Type, error) {
			return inferImportsPhaseResilient(ctx, classified.Imports, env, fresh, errs)
		}},
		{"type names", func(errs *InferenceErrors) (hm.Type, error) {
			return inferTypeNamesPhaseResilient(ctx, classified.Types, env, fresh, errs)
		}},
		{"extensions", func(errs *InferenceErrors) (hm.Type, error) {
			classified.linkExtensions(ctx, env, fresh, errs)
			return nil, nil
		}},
		{"written variances", func(errs *InferenceErrors) (hm.Type, error) {
			inferWrittenVariances(classified.Types)
			return nil, nil
		}},
		{"directives", func(errs *InferenceErrors) (hm.Type, error) {
			return inferDirectivesPhaseResilient(ctx, classified.Directives, env, fresh, errs)
		}},
		{"constants", func(errs *InferenceErrors) (hm.Type, error) {
			return inferConstantsPhaseResilient(ctx, classified.Constants, env, fresh, errs)
		}},
		{"variable signatures", func(errs *InferenceErrors) (hm.Type, error) {
			return declareVariableSignaturesPhaseResilient(ctx, classified.Variables, env, fresh, errs)
		}},
		{"function signatures", func(errs *InferenceErrors) (hm.Type, error) {
			return declareFunctionSignaturesPhaseResilient(ctx, classified.Functions, env, fresh, errs)
		}},
		{"type signatures", func(errs *InferenceErrors) (hm.Type, error) {
			return declareTypeSignaturesPhaseResilient(ctx, classified.Types, env, fresh, errs)
		}},
	}

	var lastT hm.Type
	for _, phase := range phases {
		t, err := phase.fn(errs)
		if err != nil {
			errs.Add(fmt.Errorf("%s phase failed: %w", phase.name, err))
		}
		if t != nil {
			lastT = t
		}
	}

	if errs.HasErrors() {
		return lastT, errs
	}
	return lastT, nil
}

// EvaluateDeclaredFormsWithPhases evaluates only the declaration forms made
// safe by DeclareFormsWithPhases. Function and method bodies are captured as
// closures but not executed; variables and non-declarations are skipped.
func EvaluateDeclaredFormsWithPhases(ctx context.Context, forms []Node, scope ValueScope) (Value, error) {
	var result Value = NullValue{}
	classified := classifyForms(forms)
	// Unqualified imports don't claim the names these forms declare.
	ctx = withLocalDecls(ctx, forms)

	for _, group := range [][]Node{
		classified.Imports,
		classified.Directives,
		classified.Constants,
		classified.Extensions,
		classified.Types,
		classified.Functions,
	} {
		for _, form := range group {
			val, err := EvalNode(ctx, scope, form)
			if err != nil {
				return nil, err
			}
			result = val
		}
	}

	return result, nil
}

// InferFormsWithPhases implements phased compilation:
//  1. Parse all files (already done)
//  2. Build dependency graph of all declarations
//  3. Import external schemas
//  4. Hoist local type names so annotations shadow imported types immediately
//  5. Typecheck constants
//  6. Declare variable signatures
//  7. Declare function signatures (without bodies)
//  8. Declare type signatures (constructors, annotated members)
//  9. Typecheck type bodies and variables in dependency order (see
//     inferTypeBodiesAndVariablesResilient), so a method can read an
//     unannotated variable and a variable an unannotated field
//  10. Typecheck function bodies last (can reference all package-level declarations)
//
// Function signatures only need type names (hoisted in step 4), not inferred type
// bodies, so declaring them before types lets type method bodies call top-level
// functions. Function *bodies* stay last, so nothing loses access to later declarations.
//
// This function collects all errors instead of failing fast, allowing partial inference
// to succeed and providing better error messages showing all problems at once.
func InferFormsWithPhases(ctx context.Context, forms []Node, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	errs := &InferenceErrors{}
	checkUnionBodies(errs, forms)
	classified := classifyForms(forms)
	// Unqualified imports don't claim the names these forms declare.
	ctx = withLocalDecls(ctx, forms)

	// Called outside any entry point (an embedder, a test), this is the
	// entry point: run the post-inference effect checks here too, so no
	// checked program reaches evaluation without them.
	ctx, solver, ownSolver := withEffectSolver(ctx)

	phases := []struct {
		name string
		fn   func(*InferenceErrors) (hm.Type, error)
	}{
		{"imports", func(errs *InferenceErrors) (hm.Type, error) {
			return inferImportsPhaseResilient(ctx, classified.Imports, env, fresh, errs)
		}},
		{"type names", func(errs *InferenceErrors) (hm.Type, error) {
			return inferTypeNamesPhaseResilient(ctx, classified.Types, env, fresh, errs)
		}},
		{"extensions", func(errs *InferenceErrors) (hm.Type, error) {
			classified.linkExtensions(ctx, env, fresh, errs)
			return nil, nil
		}},
		{"written variances", func(errs *InferenceErrors) (hm.Type, error) {
			inferWrittenVariances(classified.Types)
			return nil, nil
		}},
		{"directives", func(errs *InferenceErrors) (hm.Type, error) {
			return inferDirectivesPhaseResilient(ctx, classified.Directives, env, fresh, errs)
		}},
		{"constants", func(errs *InferenceErrors) (hm.Type, error) {
			return inferConstantsPhaseResilient(ctx, classified.Constants, env, fresh, errs)
		}},
		{"variable signatures", func(errs *InferenceErrors) (hm.Type, error) {
			return declareVariableSignaturesPhaseResilient(ctx, classified.Variables, env, fresh, errs)
		}},
		{"function signatures", func(errs *InferenceErrors) (hm.Type, error) {
			return declareFunctionSignaturesPhaseResilient(ctx, classified.Functions, env, fresh, errs)
		}},
		{"type signatures", func(errs *InferenceErrors) (hm.Type, error) {
			return declareTypeSignaturesPhaseResilient(ctx, classified.Types, env, fresh, errs)
		}},
		{"variances", func(errs *InferenceErrors) (hm.Type, error) {
			if err := inferVariances(classified.Types); err != nil {
				errs.addTypeErrors(err)
			}
			return nil, nil
		}},
		{"types and variables", func(errs *InferenceErrors) (hm.Type, error) {
			return inferTypeBodiesAndVariablesResilient(ctx,
				classified.typeBodies(env), scopedForms(classified.Variables, env), fresh, errs)
		}},
		{"function bodies", func(errs *InferenceErrors) (hm.Type, error) {
			return inferFunctionBodiesPhaseResilient(ctx, classified.Functions, env, fresh, errs)
		}},
		{"non-declarations", func(errs *InferenceErrors) (hm.Type, error) {
			return inferNonDeclarationsPhaseResilient(ctx, classified.NonDeclarations, env, fresh, errs)
		}},
	}

	var lastT hm.Type
	for _, phase := range phases {
		t, err := phase.fn(errs)
		if err != nil {
			// Critical error that prevents continuing this phase
			errs.Add(fmt.Errorf("%s phase failed: %w", phase.name, err))
		}
		if t != nil {
			lastT = t
		}
	}

	if ownSolver {
		for _, err := range solver.solve() {
			errs.Add(err)
		}
		if entry := sessionEntryOf(env); entry != nil && !errs.HasErrors() {
			for _, err := range entry.checkOrder(solver) {
				errs.Add(err)
			}
		}
	}

	if errs.HasErrors() {
		return lastT, errs
	}
	return lastT, nil
}

// isConstantValue determines if a value expression is a compile-time constant
func isConstantValue(value Node) bool {
	if value == nil {
		return true // Type-only declarations
	}

	switch v := value.(type) {
	case *String, *Int, *Boolean, *Null:
		return true
	case *Template:
		return v.IsLiteralOnly()
	default:
		return false
	}
}

// EvaluateFormsWithPhases evaluates forms using the same phased approach as
// inference. Computed variables are installed as lazy fields, forced on first
// read, and then forced in source order before non-declarations run. This is
// how type bodies run; a module's top level runs in source order instead (see
// evaluateTopLevelForms).
func EvaluateFormsWithPhases(ctx context.Context, forms []Node, scope ValueScope) (Value, error) {
	return evaluateForms(ctx, forms, scope, false)
}

// evaluateTopLevelForms evaluates a module's top-level forms: imports,
// directives, constants, types and functions are established first, in that
// order, and computed variables are bound as lazy fields, forced on first
// read, so that forward references work. Then the computed variables and the
// statements run in source order: each variable is forced where it is
// written, unless a read above it forced it already, and each statement runs
// where it is written. So a `let` below a statement sees what the statement
// did, a guard stops the `let`s below it, and reading a later `let` from above
// runs it early, visibly in the source.
func evaluateTopLevelForms(ctx context.Context, forms []Node, scope ValueScope) (Value, error) {
	return evaluateForms(ctx, forms, scope, true)
}

// evaluateForms is evaluateTopLevelForms with sourceOrder set, and
// EvaluateFormsWithPhases without: every computed variable, in source order,
// then every statement.
func evaluateForms(ctx context.Context, forms []Node, scope ValueScope, sourceOrder bool) (Value, error) {
	// An entry point: look through a context without a frame once, rather
	// than in every EvalNode below.
	ctx, _ = ensureFrame(ctx)

	var result Value = NullValue{}
	var err error

	// Classify forms by their compilation requirements
	classified := classifyForms(forms)
	// Unqualified imports don't claim the names these forms declare.
	ctx = withLocalDecls(ctx, forms)

	// Phase 1: Evaluate imports
	for _, form := range classified.Imports {
		result, err = EvalNode(ctx, scope, form)
		if err != nil {
			return nil, fmt.Errorf("import evaluation failed: %w", err)
		}
	}

	// Phase 2: Evaluate directives (must be available before any usage)
	for _, form := range classified.Directives {
		_, err = EvalNode(ctx, scope, form)
		if err != nil {
			return nil, fmt.Errorf("directive evaluation failed: %w", err)
		}
	}

	// Phase 3: Evaluate constants (can be in any order, no dependencies)
	for _, form := range classified.Constants {
		_, err = EvalNode(ctx, scope, form)
		if err != nil {
			return nil, fmt.Errorf("constant evaluation failed: %w", err)
		}
	}

	// Phase 4: Evaluate types (objects), after what extends them, for their
	// constructors to add
	for _, form := range classified.Extensions {
		if _, err = EvalNode(ctx, scope, form); err != nil {
			return nil, fmt.Errorf("extension evaluation failed: %w", err)
		}
	}
	for _, form := range classified.Types {
		_, err = EvalNode(ctx, scope, form)
		if err != nil {
			return nil, fmt.Errorf("type evaluation failed: %w", err)
		}
	}

	// Phase 5: Evaluate functions (establish function values in environment)
	for _, form := range classified.Functions {
		_, err = EvalNode(ctx, scope, form)
		if err != nil {
			return nil, fmt.Errorf("function evaluation failed: %w", err)
		}
	}

	// Phase 6: Install lazy fields for computed variables. Forward references
	// hidden behind constructors or function calls are resolved by the
	// force-on-read mechanism; forcing every variable below guarantees side
	// effects still happen.
	bindLazyVariables(ctx, classified.Variables, scope)

	if sourceOrder {
		// Phase 7: Force each variable and run each statement where it is
		// written.
		ran, err := runInSourceOrder(ctx, forms, scope)
		if err != nil {
			return nil, err
		}
		if ran != nil {
			result = ran
		}
		return result, nil
	}

	// Phase 7: Force the variables in source order, then evaluate
	// non-declarations in original order (assignments, expressions, etc.)
	for _, form := range classified.Variables {
		if err := forceVariable(ctx, form, scope); err != nil {
			return nil, err
		}
	}
	for _, form := range classified.NonDeclarations {
		result, err = EvalNode(ctx, scope, form)
		if err != nil {
			return nil, fmt.Errorf("non-declaration evaluation failed: %w", err)
		}
	}

	return result, nil
}

// bindLazyVariables binds each computed variable among variables as a lazy
// field of scope, which runs its initializer on first read. What it emits
// goes to the handlers around it, in ctx, whatever reads it.
func bindLazyVariables(ctx context.Context, variables []Node, scope ValueScope) {
	handlers := currentFrame(ctx).handlers
	for _, form := range variables {
		field, ok := form.(*FieldDecl)
		if !ok {
			continue
		}
		scope.BindLazy(field.Name.Name, func(ctx context.Context) (Value, error) {
			ctx = withHandlers(ctx, handlers)
			return WithEvalErrorHandling(ctx, field, func() (Value, error) {
				return EvalNode(ctx, scope, field.Value)
			})
		}, field.Visibility)
	}
}

// forceVariable runs the initializer of computed variable form, bound lazily
// in scope, unless a read already has.
func forceVariable(ctx context.Context, form Node, scope ValueScope) error {
	field, ok := form.(*FieldDecl)
	if !ok {
		return nil
	}
	if _, _, err := scope.Lookup(ctx, field.Name.Name); err != nil {
		return fmt.Errorf("variable evaluation failed: %w", err)
	}
	return nil
}

// runInSourceOrder runs the top-level code among forms in source order: it
// forces each computed variable (already bound lazily in scope) and evaluates
// each statement where it is written. It skips the other declarations, which
// are established before. It returns the value of the last statement, or nil
// when there is none.
func runInSourceOrder(ctx context.Context, forms []Node, scope ValueScope) (Value, error) {
	var result Value
	for _, form := range forms {
		switch classifyForm(form) {
		case phaseVariable:
			if err := forceVariable(ctx, form, scope); err != nil {
				return nil, err
			}
		case phaseNonDeclaration:
			val, err := EvalNode(ctx, scope, form)
			if err != nil {
				return nil, fmt.Errorf("non-declaration evaluation failed: %w", err)
			}
			result = val
		}
	}
	return result, nil
}

var _ hm.Inferer = (*Block)(nil)

// A declaration and its uses share a binding. ValueScope and jsScope take
// string keys; give a sequential value an unspellable one, once per checked
// declaration (not per inference pass). It never appears in emitted JS.
// Each execution of the block supplies its own live cell for that key.
type localBinding struct {
	local     Node
	localSlot string
}

var nextLocal atomic.Uint64

func (s *Symbol) slot() string {
	if s.localSlot != "" {
		return s.localSlot
	}
	return s.Name
}

func localName(form Node) *Symbol {
	switch d := form.(type) {
	case *FieldDecl:
		return d.Name
	case *ObjectDecl:
		return d.Name
	case *EnumDecl:
		return d.Name
	case *ScalarDecl:
		return d.Name
	}
	return nil
}

// prepareLocal runs in a new frame at this declaration, not at block entry.
// A function sees its own signature, including when it shadows another
// function. An ordinary initializer sees only the preceding bindings.
func (b *Block) prepareLocal(ctx context.Context, env hm.Env, fresh hm.Fresher, form Node) error {
	frame, ok := envFrame(env).(*Type)
	if !ok {
		return fmt.Errorf("cannot bind a local in %T", env)
	}
	frame.local = form
	if name := localName(form); name != nil {
		if name.localSlot == "" {
			name.localSlot = fmt.Sprintf("$local.%d", nextLocal.Add(1))
		}
		frame.localSlot = name.localSlot
	}
	if classifyForm(form) == phaseType {
		// These are still declarations in one block. In particular, a
		// fragment can't redeclare a type or another fragment, and a
		// qualified import's name is protected (see declareLocalType).
		for _, name := range form.DeclaredSymbols() {
			for _, prev := range b.FormScopes {
				if prev == nil {
					continue
				}
				if t, found := prev.LocalNamedType(name); found && !localTypeShadowsImport(prev, name) {
					prior, _ := t.(*Type)
					if _, fragment := form.(*FragmentDecl); fragment || localTypeIsQualifiedImport(prev, name) || prior != nil && prior.fragment != nil {
						frame.AddObject(name, t)
						origin, _ := prev.LocalTypeOrigin(name)
						frame.SetTypeOrigin(name, origin)
					}
				}
			}
		}
	}
	switch d := form.(type) {
	case *ImportDecl:
		// Keep the providers of earlier imports for ambiguity checks,
		// without moving their bindings or changing an earlier lookup.
		for i := len(b.FormScopes) - 1; i >= 0; i-- {
			if prev, ok := b.FormScopes[i].(*Type); ok {
				if _, imported := prev.local.(*ImportDecl); imported {
					frame.valueOrigins = maps.Clone(prev.valueOrigins)
					frame.typeOrigins = maps.Clone(prev.typeOrigins)
					frame.directiveOrigins = maps.Clone(prev.directiveOrigins)
					// A repeated import's qualified and bare roots still
					// belong to the same receiver.
					frame.namespaceSlots = maps.Clone(prev.namespaceSlots)
					break
				}
			}
		}
	case *FieldDecl:
		if fn := d.funDecl(); fn != nil {
			return fn.Hoist(ctx, env, fresh, 0)
		}
	case *ObjectDecl:
		// ConstructorFnType from an earlier inference isn't a declaration
		// in this frame. ObjectDecl.Infer installs it and its members.
		d.ConstructorFnType = nil
	case *EnumDecl, *ScalarDecl:
		return form.(Hoister).Hoist(ctx, env, fresh, 1)
	}
	return nil
}

func (b *Block) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	return WithInferErrorHandling(b, func() (hm.Type, error) {
		newEnv := env.Clone()

		// Nested functions declared here can only be called until the block
		// ends (narrowlog.go).
		ctx, endScope := withNarrowScope(ctx)
		defer endScope()
		// A block written directly in a `{{ }}` field declares its bindings
		// inside that field, even when the field's own scope is not an
		// ancestor of its environment (a selected field's arguments are
		// inferred against the receiver and the enclosing scope).
		if fr := effFrameFrom(ctx); fr != nil && fr.field {
			if own := envFrame(newEnv); own != nil {
				fr.owns = append(fr.owns, own)
			}
		}

		// Store the environment, even if inference fails
		if typeScope, ok := newEnv.(TypeScope); ok {
			b.TypeScope = typeScope
		}

		forms := b.Forms
		if len(forms) == 0 {
			forms = append(forms, &Null{})
		}

		// Collect all inference errors rather than bailing on the first sign of
		// trouble, so that the LSP has something to work with
		errs := &InferenceErrors{}

		var typ hm.Type
		var err error
		// A statement's value goes nowhere, and so does the last form's
		// when the block's does (must_use.go).
		by, blockDropped := droppedBy(ctx, b)
		// Whether what the block is passed to drops it isn't known yet.
		maybeUsed := !blockDropped || by != nil
		types := make([]hm.Type, len(forms))
		b.FormScopes = nil
		ctx, reads := withLocalReads(ctx)
		for i, form := range forms {
			before := newEnv
			reads.form = i
			if inferer, ok := form.(hm.Inferer); ok {
				last := i == len(forms)-1
				dropped := !last || blockDropped
				var formCtx context.Context
				if last {
					formCtx = passDropOn(ctx, b, form)
				} else {
					formCtx = withDropped(ctx, form)
				}
				// Extend rather than overwrite the declaration environment.
				// In particular, a fragment's arguments can be checked again
				// at a spread, after more declarations and guard clauses.
				err = nil
				if len(form.DeclaredSymbols()) > 0 {
					newEnv = newEnv.Clone()
					if _, imported := form.(*ImportDecl); imported {
						formCtx = withBlockImport(formCtx, forms, i)
					}
					err = b.prepareLocal(formCtx, newEnv, fresh, form)
				}
				if err == nil {
					typ, err = inferer.Infer(formCtx, newEnv, fresh)
				}
				if decl, ok := form.(*FieldDecl); ok && err == nil {
					switch {
					case decl.Value == nil && !knownNullable(hm.ResolveWeak(typ)):
						// A sequential local starts with its initializer or null.
						// Unlike a field, no constructor can supply its value.
						err = NewInferError(fmt.Errorf("local `%s` of type %s needs an initializer", decl.Name.Name, typ), decl)
					case last && maybeUsed && fnTypeOf(typ) != nil:
						// The block's value is the function declared last.
						typ, err = functionValue(ctx, decl.Name, decl.Name.Name, typ)
					}
				}
				if err != nil {
					errs.Add(err)
					// Later forms still see the name it declares, as a
					// failure already reported (see poisonType).
					assignFallbackType(form, newEnv)
				} else {
					types[i] = typ
					if dropped {
						errs.Add(droppedValue(formCtx, form, typ))
					}
				}
			}
			// Propagate guard-clause narrowings to subsequent forms: if a
			// conditional's branch diverges (raise/return/break/continue),
			// the opposite branch's refinements are guaranteed to hold.
			if cond, ok := form.(*Conditional); ok {
				newEnv = withNarrowings(ctx, newEnv, conditionalExitNarrowings(cond, newEnv))
			}
			if before != newEnv {
				b.TypeScope, _ = newEnv.(TypeScope)
				if b.FormScopes == nil {
					b.FormScopes = make([]TypeScope, len(forms))
				}
				b.FormScopes[i] = envFrame(newEnv)
			}
		}
		if !inferringProvisionally(ctx) {
			for _, err := range unusedLocals(ctx, forms, types, reads, by, blockDropped) {
				errs.Add(err)
			}
		}

		if errs.HasErrors() {
			// Return all collected inference errors
			return nil, errs
		}

		// Set inferred type only if we're able to fully infer
		b.SetInferredType(typ)

		return typ, nil
	})
}

func (b *Block) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	forms := b.Forms
	if len(forms) == 0 {
		return NullValue{}, nil
	}

	newScope := scope.Derive(false)

	// Blocks evaluate forms in textual order
	var result Value = NullValue{}
	for _, form := range forms {
		// Keep the qualified namespace out of earlier closures. The
		// unqualified bindings have their own slots from inference.
		if _, imported := form.(*ImportDecl); imported {
			newScope = newScope.Derive(false)
		}
		val, err := EvalNode(ctx, newScope, form)
		if err != nil {
			return nil, err
		}
		result = val
	}
	return result, nil
}

func (b *Block) Walk(fn func(Node) bool) {
	if !fn(b) {
		return
	}
	for _, form := range b.Forms {
		form.Walk(fn)
	}
}

type ObjectLiteral struct {
	InferredTypeHolder
	Fields []*FieldDecl
	Loc    *SourceLocation

	// Filled in during inference phase
	// This is a little weird but has come up twice, maybe OK pattern?
	// Requires mutating node in-place.
	Mod *Type

	// input is the input type the record is written for, if any (see
	// expectedInput): the value is one, as its constructor's would be.
	input *Type
}

var _ Node = &ObjectLiteral{}

func (o *ObjectLiteral) DeclaredSymbols() []string {
	return nil // Objects don't declare symbols in the global scope
}

func (o *ObjectLiteral) ReferencedSymbols() []string {
	var symbols []string
	// Objects reference symbols from their fields
	for _, field := range o.Fields {
		symbols = append(symbols, field.ReferencedSymbols()...)
	}
	return symbols
}

func (f *ObjectLiteral) Body() hm.Expression { return f }

func (f *ObjectLiteral) GetSourceLocation() *SourceLocation { return f.Loc }

var _ hm.Inferer = &ObjectLiteral{}

// objectFieldOrder validates the field list and returns field indices in
// dependency order (a field comes after the siblings it references), so
// inference can type-check forward references, and rejects cyclic field
// dependencies. Errors are scoped to the object node so the source location
// points at the literal.
func objectFieldOrder(o *ObjectLiteral) ([]int, error) {
	localNames := make(map[string]int, len(o.Fields))
	nodes := make([]Node, len(o.Fields))
	for i, field := range o.Fields {
		declared := field.DeclaredSymbols()
		if len(declared) != 1 {
			return nil, NewInferError(fmt.Errorf("object field must declare exactly one name"), o)
		}
		name := declared[0]
		if prev, ok := localNames[name]; ok {
			return nil, NewInferError(
				fmt.Errorf("object literal has duplicate field %q (previous declaration at field %d)", name, prev+1),
				o,
			)
		}
		localNames[name] = i
		nodes[i] = field
	}

	graph := newSlotDepGraph(nodes)
	order, cycle := graph.LinearOrder()
	if cycle != nil {
		names := graph.CycleNames(cycle)
		return nil, NewInferError(
			fmt.Errorf("object literal has cyclic field dependencies: %s", strings.Join(names, " -> ")),
			o,
		)
	}
	return order, nil
}

func (o *ObjectLiteral) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	mod := newRecordType()
	inferTypeScope := &OverlayTypeScope{
		primary: mod,
		lexical: env.(TypeScope),
	}
	order, err := objectFieldOrder(o)
	if err != nil {
		return nil, err
	}
	input := o.expectedInput(ctx)
	o.input = input
	// An input types the fields itself; a record expected hints them.
	o.hintFields(expectedTypeOf(ctx, o))
	// Infer in dependency order so a field can reference siblings that are
	// declared later in source order.
	for _, idx := range order {
		field := o.Fields[idx]
		field.ContextInferredType = nil
		if input != nil {
			if field.ContextInferredType = memberType(input, field.Name.Name); field.ContextInferredType == nil {
				return nil, NewInferError(fmt.Errorf("%s has no field %q", input, field.Name.Name), field)
			}
		}
		// Fields evaluate concurrently (see fields_purity.go).
		fieldCtx := withinQueryRecord(withFieldFrame(ctx, mod), o, mod, field)
		if _, err := field.Infer(fieldCtx, inferTypeScope, fresh); err != nil {
			var inferErr *InferError
			if input != nil && errors.As(err, &inferErr) {
				// Shown is the error where the value is: say whose.
				inferErr.Inner = fmt.Errorf("field %q: %w", field.Name.Name, inferErr.Inner)
			}
			return nil, err
		}
	}
	// Fields were inferred in dependency order, but the record's fields keep
	// the order they're written in: sortBy compares records field by field.
	written := make([]string, len(o.Fields))
	for i, field := range o.Fields {
		written[i] = field.Name.Name
	}
	mod.orderBindings(written)
	o.Mod = mod
	if input != nil {
		for name, scheme := range input.Bindings(PublicVisibility) {
			t, _ := scheme.Type()
			if _, required := t.(hm.NonNullType); required && !slices.Contains(written, name) {
				return nil, NewInferError(fmt.Errorf("missing field %q, which %s requires", name, input), o)
			}
		}
		mod = input
	}
	t := hm.NonNullType{Type: mod}
	o.SetInferredType(t)
	return t, nil
}

// hintFields gives each field written without a type the type of the field
// of its name in want, when want is a record known enough to decide by: so
// `{{c: 1}}` is a `{{c: Int}}` where one is expected, as `{{c: 1 :: Int}}`
// would be, though a record's field types must otherwise match exactly.
// The field keeps its value's own type when the value doesn't fit (the
// record is then refused as a whole) or is decoded data (see
// fitsRecordHint).
func (o *ObjectLiteral) hintFields(want hm.Type) {
	var rec *Type
	if want != nil {
		if t, ok := baseType(want).(*Type); ok && isRecordModule(t) {
			rec = t
		}
	}
	for _, field := range o.Fields {
		field.recordHint = nil
		if rec == nil || field.Value == nil || field.Type_ != nil || field.funDecl() != nil {
			continue
		}
		// Each field by its own type. One with unknowns of its own (a
		// generic parameter's `a`, a weak variable) is taken only where
		// the field's value already is one, or as an open nullable
		// variable (see FieldDecl.Infer): otherwise unification decides.
		field.recordHint = memberType(rec, field.Name.Name)
	}
}

// fitsRecordHint reports whether a record literal's field, whose value is of
// type have, may take the type hint the expected record gives it. Decoded
// data never does, though a typed binding would take it: a record literal's
// fields aren't materialized as they're built, so decoding into one is
// refused at check time rather than raising later.
func fitsRecordHint(env hm.Env, have, hint hm.Type, value Node) bool {
	if _, err := hm.Assignable(have, hint); err == nil {
		return true
	}
	if assignableDecoded(have, hint) {
		return false
	}
	_, err := assignableForValue(env, have, hint, value)
	return err == nil
}

// expectedInput is the input type expected of the record, if one is: then
// the record is a value of it, like its constructor's, each field typed by
// the input's field of its name. A field left out is absent, unless the
// input requires it.
func (o *ObjectLiteral) expectedInput(ctx context.Context) *Type {
	in, ok := baseType(expectedTypeOf(ctx, o)).(*Type)
	if !ok || in.Kind != InputKind || in.IsMeta() {
		return nil
	}
	for _, f := range o.Fields {
		if f.funDecl() != nil {
			return nil
		}
	}
	return in
}

var _ Evaluator = &ObjectLiteral{}

func (o *ObjectLiteral) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	if o.Mod == nil {
		return nil, errors.New("object has no module inferred")
	}
	newMod := NewObject(o.Mod)
	if o.input != nil {
		// A value of the input, equal to its constructor's, its fields in
		// the input's order.
		newMod = NewObject(o.input)
	} else {
		newMod.inst = recordBuilt(ctx, o.Mod)
	}

	// Bind each field as a lazy initializer in the object, then force them all
	// concurrently. Lazy resolution evaluates fields in dependency order for
	// free: forcing a field that references a sibling forces that sibling first
	// (sharing the single result), while independent fields run in parallel and
	// each runs exactly once. Inference already rejected cyclic fields, so
	// forcing cannot deadlock. force() publishes each field's value, so the
	// resulting object carries every field regardless of completion order.
	for _, field := range o.Fields {
		field := field
		name := field.Name.Name
		newMod.BindLazy(name, func(ctx context.Context) (Value, error) {
			// Each field is a task: sibling references resolve through newMod,
			// forcing them on demand, and everything else through a private
			// fork of the enclosing scope (see recordFieldScope).
			fieldScope := recordFieldScope{CreateOverlayValueScope(newMod.Derive(true), forkTaskScope(scope))}
			// A field's own name refers to the enclosing scope, not the field
			// being defined, so `users: users.{{...}}` reads the outer `users`
			// rather than recursing into itself. Redirect it to the outer scope
			// lazily, so the outer lookup happens only if the field actually
			// references its own name. (A self-reference with no outer binding is
			// already rejected during inference.)
			if scope.Has(name) {
				fieldScope.BindLazy(name, func(ctx context.Context) (Value, error) {
					v, _, err := scope.Lookup(ctx, name)
					return v, err
				}, field.Visibility)
			}
			return WithEvalErrorHandling(ctx, field, func() (Value, error) {
				return field.EvalValue(ctx, fieldScope)
			})
		}, field.Visibility)
	}

	// Force every field concurrently. evalParallel fails fast on the first error
	// (cancelling in-flight siblings) but awaits every field and reports the
	// lowest-source-index error, so the failure surfaced is deterministic
	// regardless of completion order.
	if _, err := evalParallel(ctx, len(o.Fields), func(ctx context.Context, i int) (struct{}, error) {
		_, _, err := newMod.Lookup(ctx, o.Fields[i].Name.Name)
		return struct{}{}, err
	}); err != nil {
		return nil, err
	}
	return newMod, nil
}

// recordFieldScope is the scope one record-literal field (one `{{ }}` task)
// evaluates in: primary is a sealed frame over the record, so siblings resolve
// first and the field's own `let`s stay in it; lexical is a private fork of the
// enclosing scope (forkTaskScope), with its own `self` cell. Writes to names
// primary doesn't bind already go to lexical (OverlayValueScope.Update), where
// writes to the enclosing locals and fields stay task-local but resolve
// exactly as in the enclosing method body.
//
// `self` writes must go there too: a plain overlay would MutateSelf primary,
// opening a new cell on the record frame that bare reads (which resolve
// through lexical) never consult, so `self.total = 5; total` would read the
// old value.
type recordFieldScope struct {
	OverlayValueScope
}

func (s recordFieldScope) MutateSelf(value Value) {
	s.lexical.MutateSelf(value)
}

func (s recordFieldScope) Derive(sealed bool) ValueScope {
	return recordFieldScope{OverlayValueScope{
		primary: s.primary.Derive(sealed),
		lexical: s.lexical,
	}}
}

func (o *ObjectLiteral) Walk(fn func(Node) bool) {
	if !fn(o) {
		return
	}
	for _, field := range o.Fields {
		field.Walk(fn)
	}
}

// Resilient phase functions for LSP - continue past errors

func inferImportsPhaseResilient(ctx context.Context, imports []Node, env hm.Env, fresh hm.Fresher, errs *InferenceErrors) (hm.Type, error) {
	var lastT hm.Type
	var failed []*ImportDecl
	for _, form := range imports {
		if hoister, ok := form.(Hoister); ok {
			if err := hoister.Hoist(ctx, env, fresh, 0); err != nil {
				errs.Add(err)
				continue
			}
		}
		t, err := form.Infer(ctx, env, fresh)
		if err != nil {
			errs.Add(err)
			// Like a failed declaration: the import's uses fail quietly,
			// rather than each adding `"Users" not found`.
			assignFallbackType(form, env)
			if imp, ok := form.(*ImportDecl); ok {
				failed = append(failed, imp)
			}
			continue
		}
		lastT = t
	}
	// So do the uses of the names a failed module would have bound
	// unqualified, once every import is in: a name another import binds, or
	// a declaration beside the imports, keeps its type.
	if typeScope, ok := env.(TypeScope); ok {
		shadowed := locallyDeclared(ctx)
		for _, imp := range failed {
			for _, name := range imp.unbound {
				if _, bound := typeScope.LocalSchemeOf(name); bound || isBuiltinValueName(name) || shadowed(name) || resolvesToImportNamespace(typeScope, name) {
					continue
				}
				typeScope.Add(name, hm.NewScheme(nil, poisonType{}))
				typeScope.SetVisibility(name, importedBindingVisibility)
			}
		}
	}
	return lastT, nil
}

func inferDirectivesPhaseResilient(ctx context.Context, directives []Node, env hm.Env, fresh hm.Fresher, errs *InferenceErrors) (hm.Type, error) {
	var lastT hm.Type
	for _, form := range directives {
		if hoister, ok := form.(Hoister); ok {
			if err := hoister.Hoist(ctx, env, fresh, 0); err != nil {
				errs.Add(err)
				continue
			}
		}
		t, err := form.Infer(ctx, env, fresh)
		if err != nil {
			errs.Add(err)
			continue
		}
		lastT = t
	}
	return lastT, nil
}

func inferConstantsPhaseResilient(ctx context.Context, constants []Node, env hm.Env, fresh hm.Fresher, errs *InferenceErrors) (hm.Type, error) {
	var lastT hm.Type
	entry := sessionEntryOf(env)
	for _, form := range constants {
		entry.at(ctx, form, func(ctx context.Context) bool {
			t, err := form.Infer(ctx, env, fresh)
			if err != nil {
				errs.Add(err)
				assignFallbackType(form, env)
				return true
			}
			lastT = t
			return true
		})
	}
	return lastT, nil
}

func declareVariableSignaturesPhaseResilient(ctx context.Context, variables []Node, env hm.Env, fresh hm.Fresher, errs *InferenceErrors) (hm.Type, error) {
	var lastT hm.Type
	entry := sessionEntryOf(env)
	for _, form := range variables {
		field, ok := form.(*FieldDecl)
		if !ok {
			continue
		}
		entry.declare(ctx, form, func(ctx context.Context) bool {
			t, err := field.DeclareKnownSignature(ctx, env, fresh)
			if err != nil {
				errs.Add(err)
				return false
			}
			if t == nil {
				// Before any signature or body can read the name.
				field.reserve(env)
				return false
			}
			lastT = t
			return true
		})
	}
	return lastT, nil
}

func inferTypeNamesPhaseResilient(ctx context.Context, types []Node, env hm.Env, fresh hm.Fresher, errs *InferenceErrors) (hm.Type, error) {
	// Pass 0 only registers local type names. Running it before any phase that
	// resolves annotations ensures a local type shadows an unqualified import as
	// soon as imports are installed.
	entry := sessionEntryOf(env)
	for _, form := range types {
		if hoister, ok := form.(Hoister); ok {
			entry.declare(ctx, form, func(ctx context.Context) bool {
				err := hoister.Hoist(ctx, env, fresh, 0)
				if err != nil {
					errs.Add(err)
					// Continue to try other types
				}
				return err == nil
			})
		}
	}
	return nil, nil
}

// A clause may contain several bad references. Merge the individual
// diagnostics so Add can recognize the same location and message when
// the body pass reports it again, even inside a nested type.
func (errs *InferenceErrors) addTypeErrors(err error) {
	if group, ok := err.(*InferenceErrors); ok && len(group.Errors) > 0 {
		for _, e := range group.Errors {
			errs.addTypeErrors(e)
		}
		return
	}
	errs.Add(err)
}

func (errs *InferenceErrors) repeatsSignatureError(err error) bool {
	if group, ok := err.(*InferenceErrors); ok {
		for _, e := range group.Errors {
			if errs.repeatsSignatureError(e) {
				return true
			}
		}
		return false
	}
	return errs.contains(err)
}

func declareTypeSignaturesPhaseResilient(ctx context.Context, types []Node, env hm.Env, fresh hm.Fresher, errs *InferenceErrors) (hm.Type, error) {
	// Pass 1: Declare type signatures (constructors, fields, methods,
	// interface members, union members) without inferring executable bodies.
	ctx, previews, own := withNestedPreviews(ctx)
	entry := sessionEntryOf(env)
	for _, form := range types {
		if hoister, ok := form.(Hoister); ok {
			entry.declare(ctx, form, func(ctx context.Context) bool {
				err := hoister.Hoist(ctx, env, fresh, 1)
				if err != nil {
					errs.addTypeErrors(err)
					// Continue to try other types.
				}
				return err == nil
			})
		}
	}
	if own {
		previews.settle()
	}
	return nil, nil
}

// scopedForm is a form and the env it is inferred in: each file of a
// directory module has its own.
type scopedForm struct {
	node Node
	env  hm.Env
}

func scopedForms(forms []Node, env hm.Env) []scopedForm {
	scoped := make([]scopedForm, len(forms))
	for i, form := range forms {
		scoped[i] = scopedForm{form, env}
	}
	return scoped
}

// inferTypeBodiesAndVariablesResilient infers type bodies and computed
// variables (types first, each list in source order) in dependency order, once
// every signature is declared. Type bodies and variables can need each other:
// a method reading `let xs = [...]` needs its inferred type, since only an
// annotated variable has its type declared up front, while `let n =
// T(1).count` may need an unannotated field of T that only T's body infers. So
// a type comes after the unannotated variables its body references, and a
// variable after the variables and types it references. A cycle through a type
// is cut at the variable's edge to the type: the variable goes first, seeing
// the type's declared signature (its constructor and annotated members), which
// is all most initializers use. A cycle of variables alone is an error, as it
// always was.
//
// A type's references are names, not resolved bindings (a body naming its own
// member, parameter or local like a top-level variable orders the variable
// first for nothing), and a variable placed before a type body may still need
// that body (through a function's result, say). So a variable placed before a
// type body is inferred tentatively there, and if that fails, again after
// every type body, where it always was; one that a failed type body read is
// then reported with the annotation that would have let it come first. Until
// then its name is reserved (FieldDecl.reserve, or sessionEntry.reserve in a
// session), so that what reads it fails too, and is put off in turn if a
// variable, instead of being checked against an import, a builtin or a
// session's earlier binding of the same name.
//
// A fragment is inferred before what may read its record, as soon as what its
// own body reads is known (fragmentOrder).
//
// A session runs a variable's initializer where it is written, so there it
// depends on, and is inferred against, what its names are bound to at that
// point (session_order.go).
func inferTypeBodiesAndVariablesResilient(ctx context.Context, types, variables []scopedForm, fresh hm.Fresher, errs *InferenceErrors) (hm.Type, error) {
	forms := slices.Concat(types, variables)
	nodes := make([]Node, len(forms))
	for i, f := range forms {
		nodes[i] = f.node
	}
	isVar := func(i int) bool { return i >= len(types) }
	isFragment := func(i int) bool {
		_, ok := nodes[i].(*FragmentDecl)
		return ok
	}
	var fragments []*FragmentDecl
	for _, n := range nodes {
		if f, ok := n.(*FragmentDecl); ok {
			fragments = append(fragments, f)
		}
	}
	var entry *sessionEntry
	if len(forms) > 0 {
		entry = sessionEntryOf(forms[0].env)
	}
	entry.reserve(forms)
	graph := newFilteredSlotDepGraph(nodes, entry.declarers(nodes), func(i, dep int) bool {
		if isVar(i) {
			return true
		}
		// A fragment's body needs the types and variables it selects
		// from and reads, and a type body naming a fragment as a type needs
		// the record it stands for, which its body infers. A fragment
		// spreading another goes after it, so that one failing fails the
		// other quietly.
		if isFragment(i) || isFragment(dep) {
			return true
		}
		// Types infer in source order; a type body needs a variable inferred
		// only when the variable has no annotation to declare its type.
		field, ok := nodes[dep].(*FieldDecl)
		return ok && isVar(dep) && field.Type_ == nil
	})
	// settled holds the forms inferred for good.
	settled := map[int]bool{}
	bring, end := newFragmentOrder(forms, nodes, graph.deps, settled)
	defer end()
	// A variable can refer to a later type. Don't let following that
	// edge bring its inferred members into an earlier body's scope.
	// Fragments are records inferred on demand, not type bodies.
	prev := -1
	for i := range types {
		if isFragment(i) {
			continue
		}
		if prev >= 0 {
			graph.deps[i] = append(graph.deps[i], prev)
		}
		prev = i
	}
	var order []int
	var cycleErr error
	for order == nil && cycleErr == nil {
		linear, cycle := graph.LinearOrder()
		if cycle == nil {
			order = linear
			if order == nil {
				order = []int{}
			}
			break
		}
		cut := false
		for k := 0; k+1 < len(cycle); k++ {
			if isVar(cycle[k]) && !isVar(cycle[k+1]) {
				graph.removeEdge(cycle[k], cycle[k+1])
				cut = true
				break
			}
		}
		// Otherwise it is cut at an edge into the fragment: naming one,
		// or spreading it, needs only its declaration, and one whose
		// fields are needed is brought forward if it can be (see
		// fragmentOrder), as when a type's methods take its own
		// fragment's record. A cycle of fragments alone is the
		// fragments' to report.
		for k := 0; !cut && k+1 < len(cycle); k++ {
			if !isVar(cycle[k]) && isFragment(cycle[k+1]) {
				graph.removeEdge(cycle[k], cycle[k+1])
				cut = true
			}
		}
		if !cut {
			err := fmt.Errorf("circular module variable initializer: %s", strings.Join(graph.CycleNames(cycle), " -> "))
			node := nodes[cycle[0]]
			if field, ok := node.(*FieldDecl); ok && field.Value != nil {
				node = field.Value
			}
			cycleErr = NewInferError(err, node)
		}
	}
	if cycleErr != nil {
		// Without an order the variables can't be inferred; the types still
		// can.
		order = make([]int, len(types))
		for i := range types {
			order[i] = i
		}
	}

	// typesAfter[k] counts the type bodies after position k of the order.
	typesAfter := make([]int, len(order)+1)
	for k := len(order) - 1; k >= 0; k-- {
		typesAfter[k] = typesAfter[k+1]
		if !isVar(order[k]) {
			typesAfter[k]++
		}
	}

	for i, n := range nodes {
		if f, ok := n.(*FragmentDecl); ok {
			f.waitsFor = func() (waitingFor, bool) {
				return bring.waitsFor(i), cycleErr == nil
			}
		}
	}
	// infer infers form i, failing if it read the fields of a fragment's
	// record before the fragment's body was inferred, though it type-checks.
	// warn reports its warnings, unless the attempt is to be made again.
	infer := func(ctx context.Context, i int) (t hm.Type, warn func(), err error) {
		bring.start()
		attempt, warnings := WithInferWarningSink(ctx)
		t, err = forms[i].node.Infer(attempt, forms[i].env, fresh)
		if err == nil {
			err = unreadyRead(forms[i].node, fragments)
		}
		return t, func() { warnings.forward(ctx) }, err
	}

	var lastT hm.Type
	// inferVar infers variable i, returning how it failed. A tentative failure
	// is not reported: it is tried again.
	inferVar := func(i int, tentative bool) error {
		form, env := forms[i].node, forms[i].env
		undo := snapshotEffectSolver(ctx)
		var err error
		entry.at(ctx, form, func(ctx context.Context) bool {
			var t hm.Type
			var warn func()
			t, warn, err = infer(withTopDecl(ctx, env, form), i)
			if err == nil && bring.triesEarly(i) {
				// It type-checks, but maybe otherwise in its place.
				err = errReadsUnknown
			}
			if err != nil && t != nil {
				// It was bound to the type that can't be trusted.
				unbindVariable(form, env)
			}
			if err != nil {
				if tentative {
					// Forget what the attempt queued: the retry queues it
					// again.
					undo()
					return false
				}
				warn()
				errs.Add(err)
				assignFallbackType(form, env)
				settled[i] = true
				bring.settle(i)
				bring.failed(ctx, i, err)
				return true
			}
			warn()
			lastT = t
			settled[i] = true
			bring.settle(i)
			return true
		})
		return err
	}
	var retry []int
	retrying := map[int]bool{}
	// readBy maps a variable put off to the failed type bodies reading it.
	readBy := map[int][]string{}
	// inferType infers the type body or fragment i. A tentative failure of a
	// fragment is not reported but returned: it may only be waiting, and is
	// tried again.
	inferType := func(i int, tentative bool) error {
		form, env := forms[i].node, forms[i].env
		f, _ := form.(*FragmentDecl)
		undo := snapshotEffectSolver(ctx)
		if f != nil && tentative {
			f.readsUnknown = func() bool { return bring.readsUnknown(f) }
			defer func() { f.readsUnknown = nil }()
		}
		var t hm.Type
		var warn func()
		var err error
		entry.declare(ctx, form, func(ctx context.Context) bool {
			t, warn, err = infer(ctx, i)
			return err == nil
		})
		if f != nil {
			if err != nil && tentative && bring.waits(f, err) {
				undo()
				f.inferred, f.failed = false, false
				return err
			}
			bring.noteNeeds(f)
		}
		warn()
		settled[i] = true
		bring.settle(i)
		if err != nil {
			// Preserve grouping for unrelated errors in the body.
			if errs.repeatsSignatureError(err) {
				errs.addTypeErrors(err)
			} else {
				errs.Add(err)
			}
			if t == nil {
				assignFallbackType(form, env)
			}
			bring.failed(ctx, i, err)
			for _, dep := range graph.deps[i] {
				// It failed reading the variable, not merely naming
				// something else the same.
				if retrying[dep] && strings.Contains(err.Error(), fmt.Sprintf("%q not found", graph.names[dep])) {
					readBy[dep] = append(readBy[dep], graph.names[i])
				}
			}
			return nil
		}
		lastT = t
		return nil
	}
	if bring != nil {
		bring.infer = func(i int) error {
			if !isVar(i) {
				return inferType(i, true)
			}
			if cycleErr != nil {
				return nil
			}
			return inferVar(i, true)
		}
	}
	for k, i := range order {
		if settled[i] {
			continue
		}
		if isFragment(i) {
			bring.try(ctx, i)
			continue
		}
		bring.before(ctx, i)
		if !isVar(i) {
			inferType(i, false)
			continue
		}
		if settled[i] {
			// A fragment reads it.
			continue
		}
		// Once one is put off, so are the variables after it, which may
		// depend on it: they keep their order.
		if len(retry) > 0 && typesAfter[k] == 0 {
			retry = append(retry, i)
			retrying[i] = true
			continue
		}
		tentative := typesAfter[k] > 0
		if inferVar(i, tentative) != nil && tentative {
			retry = append(retry, i)
			retrying[i] = true
		}
	}
	for _, i := range retry {
		bring.before(ctx, i)
		inferred := settled[i] || inferVar(i, false) == nil
		field, ok := forms[i].node.(*FieldDecl)
		if len(readBy[i]) == 0 || !ok || !inferred {
			continue
		}
		// A type body read it before its initializer, which needs a type
		// body, could be inferred: an annotation declares it up front.
		var node Node = field
		if field.Value != nil {
			node = field.Value
		}
		hint := "annotate it" + annotationExample(field)
		errs.Add(NewInferError(fmt.Errorf(
			"`%s` is read by the body of %s, but its initializer needs a type's body inferred first; %s, so its type is known before",
			field.Name.Name, strings.Join(readBy[i], ", "), hint), node))
	}
	// Nothing is left for the remaining fragments to wait for.
	for i := range types {
		if !isFragment(i) || settled[i] {
			continue
		}
		bring.before(ctx, i)
		if !settled[i] {
			inferType(i, false)
		}
	}
	bring.dropMoot()
	errs.dropPoisoned()
	return lastT, cycleErr
}

// annotationExample shows the annotation that gives the variable s the type
// it was inferred to have, in parentheses; nothing if that isn't known.
func annotationExample(s *FieldDecl) string {
	if t := s.GetInferredType(); t != nil && len(t.FreeTypeVar()) == 0 {
		// Only a record's type is shown with braces, single ones.
		written := strings.NewReplacer("{", "{{", "}", "}}").Replace(t.String())
		return fmt.Sprintf(" (`%s: %s = ...`)", s.Name.Name, written)
	}
	return ""
}

// unbindVariable takes back the type Infer bound the variable form declares
// to, leaving its name reserved. One with an annotation keeps it.
func unbindVariable(form Node, env hm.Env) {
	field, ok := form.(*FieldDecl)
	if !ok || field.Type_ != nil {
		return
	}
	if frame, ok := envFrame(env).(*Type); ok {
		frame.Remove(field.Name.Name)
		setIn(&frame.pending, field.Name.Name, true)
	}
}

// nestedPreviews belongs to one group of sibling type declarations (across
// all files of a directory). A nested member's signature may name a later
// sibling's types (Later.Item), which exist once the whole group is
// declared. Retry those signatures then, before any body is checked.
//
// Members without an annotation are not retried: like a top-level type's
// inferred members, they become visible as their declaring body is checked,
// so an earlier body cannot read them. Checking a later body on demand
// would run it while the reader's own body is half done.
type nestedPreviews struct {
	retries []func() error
	settled bool
}

type nestedPreviewsKey struct{}

func nestedPreviewsFrom(ctx context.Context) *nestedPreviews {
	previews, _ := ctx.Value(nestedPreviewsKey{}).(*nestedPreviews)
	return previews
}

// withNestedPreviews joins the group being declared, or starts one (own)
// that the caller settles once all of its signatures are declared.
func withNestedPreviews(ctx context.Context) (context.Context, *nestedPreviews, bool) {
	if previews := nestedPreviewsFrom(ctx); previews != nil && !previews.settled {
		return ctx, previews, false
	}
	ctx, previews := newNestedPreviews(ctx)
	return ctx, previews, true
}

// newNestedPreviews starts a group of its own even while another is being
// declared, for a module compiled from inside an importer's declarations
// (`type Uses { import Lib }`). The module's signatures name only its own
// types, and its bodies must not run before they are settled.
func newNestedPreviews(ctx context.Context) (context.Context, *nestedPreviews) {
	previews := &nestedPreviews{}
	return context.WithValue(ctx, nestedPreviewsKey{}, previews), previews
}

func retryNestedPreview(ctx context.Context, retry func() error) {
	if previews := nestedPreviewsFrom(ctx); previews != nil && !previews.settled {
		previews.retries = append(previews.retries, retry)
	}
}

// whenDeclared runs fn, which needs the types declared beside the one being
// declared, once they are: now, when no group is being declared.
func whenDeclared(ctx context.Context, fn func() error) {
	if previews := nestedPreviewsFrom(ctx); previews == nil || previews.settled {
		_ = fn()
		return
	}
	retryNestedPreview(ctx, fn)
}

// settle retries until no more signatures resolve. What still fails is left
// to the declaring body's own pass, which reports it.
func (previews *nestedPreviews) settle() {
	pending := previews.retries
	previews.retries, previews.settled = nil, true
	for progress := true; progress && len(pending) > 0; {
		progress = false
		var failed []func() error
		for _, retry := range pending {
			if retry() != nil {
				failed = append(failed, retry)
			} else {
				progress = true
			}
		}
		pending = failed
	}
}

type provisionalKey struct{}

// withProvisionalInference is for inferring code only for its type, in a scope
// where its names may not be bound to what they are when it runs. The code must be
// inferred again where they are, which makes the checks that decide no type: what
// is dropped (see must_use.go), and what a query block's arguments read (see
// buildQueryPlan).
func withProvisionalInference(ctx context.Context) context.Context {
	return context.WithValue(ctx, provisionalKey{}, true)
}

// withoutProvisionalInference is for a module imported by code inferred
// provisionally: the module itself is inferred for good.
func withoutProvisionalInference(ctx context.Context) context.Context {
	return context.WithValue(ctx, provisionalKey{}, false)
}

func inferringProvisionally(ctx context.Context) bool {
	provisional, _ := ctx.Value(provisionalKey{}).(bool)
	return provisional
}

// walkDeclaredTypes calls fn with each named type or record t holds: as
// itself, or within a function's parameters or result, a list, a map, a
// union, a type argument, an anonymous record's fields, or the members and
// statics of a type declared in Dang. A fragment's record is not walked
// into, nor are a schema's types and builtins, which can't hold one.
func walkDeclaredTypes(t hm.Type, seen map[*Type]bool, fn func(*Type)) {
	if t == nil {
		return
	}
	if mod, ok := t.(*Type); ok {
		if seen[mod] {
			return
		}
		seen[mod] = true
		fn(mod)
		if mod.fragment != nil {
			return
		}
		walkMembers := func(m *Type) {
			for _, scheme := range m.Bindings(PrivateVisibility) {
				st, _ := scheme.Type()
				walkDeclaredTypes(st, seen, fn)
			}
		}
		switch {
		case mod.IsMeta():
			walkMembers(mod)
			walkDeclaredTypes(mod.InstanceType(), seen, fn)
		case mod.Named == "" && mod.Kind == ObjectKind:
			for _, field := range mod.AsRecord().Fields {
				ft, _ := field.Value.Type()
				walkDeclaredTypes(ft, seen, fn)
			}
		case mod.homeModule != nil && mod.SourceSchema == nil:
			walkMembers(mod)
			if meta := mod.ExistingMetaType(); meta != nil {
				walkDeclaredTypes(meta, seen, fn)
			}
		}
	}
	for _, sub := range t.Types() {
		walkDeclaredTypes(sub, seen, fn)
	}
}

func declareFunctionSignaturesPhaseResilient(ctx context.Context, functions []Node, env hm.Env, fresh hm.Fresher, errs *InferenceErrors) (hm.Type, error) {
	entry := sessionEntryOf(env)
	for _, form := range functions {
		if hoister, ok := form.(Hoister); ok {
			entry.declare(ctx, form, func(ctx context.Context) bool {
				err := hoister.Hoist(ctx, env, fresh, 0)
				if err != nil {
					errs.Add(err)
					// Continue to try other functions
				}
				return err == nil
			})
		}
	}
	return nil, nil
}

func inferFunctionBodiesPhaseResilient(ctx context.Context, functions []Node, env hm.Env, fresh hm.Fresher, errs *InferenceErrors) (hm.Type, error) {
	var lastT hm.Type
	entry := sessionEntryOf(env)
	for _, form := range functions {
		entry.declare(ctx, form, func(ctx context.Context) bool {
			if hoister, ok := form.(Hoister); ok {
				if err := hoister.Hoist(ctx, env, fresh, 1); err != nil {
					errs.Add(err)
					return false
				}
			}
			t, err := form.Infer(ctx, env, fresh)
			if err != nil {
				errs.Add(err)
				// Function already has signature from earlier phase, so no fallback needed
				return false
			}
			lastT = t
			return true
		})
	}
	return lastT, nil
}

func inferNonDeclarationsPhaseResilient(ctx context.Context, nonDeclarations []Node, env hm.Env, fresh hm.Fresher, errs *InferenceErrors) (hm.Type, error) {
	var lastT hm.Type
	// Top-level statements run in source order, so a guard narrows the
	// statements after it, and never a declaration (`let` included), which
	// may run before it: a read from above forces a `let` early, and a
	// function may be called anywhere. The narrowings go in a clone:
	// the module frame is shared with declarations, sibling files and later
	// REPL prompts.
	stmtEnv := env
	entry := sessionEntryOf(env)
	for _, form := range nonDeclarations {
		entry.dropNarrowings(stmtEnv, form)
		// A statement's value goes nowhere, but for an interactive
		// entry's result (must_use.go).
		dropped := !isEntryResult(ctx, form)
		entry.at(ctx, form, func(ctx context.Context) bool {
			formCtx := ctx
			if dropped {
				formCtx = withDropped(ctx, form)
			}
			// The rules key on the module frame itself, not the narrowed
			// clone.
			t, err := form.Infer(withTopStatement(formCtx, env), stmtEnv, fresh)
			if err != nil {
				errs.Add(err)
				// Non-declarations don't need fallback types
				return false
			}
			if cond, ok := form.(*Conditional); ok {
				stmtEnv = withNarrowings(ctx, stmtEnv, conditionalExitNarrowings(cond, stmtEnv))
			}
			if dropped {
				if err := droppedValue(formCtx, form, t); err != nil {
					errs.Add(err)
					return false
				}
			}
			lastT = t
			return true
		})
	}
	return lastT, nil
}
