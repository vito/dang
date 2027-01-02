package dang

import (
	"context"
	"fmt"

	"github.com/vito/dang/v2/pkg/hm"
)

// InferDirectoryFiles runs phased type inference across multiple file blocks of
// a directory module with file-local import scopes. Each file's imports populate
// a fresh per-file env, which is then composed with the shared dirScope: lookups
// fall through dirScope → file imports, so local declarations correctly shadow
// imported names. Adds go to dirScope so cross-file declarations are visible to
// siblings.
//
// Phases run in lockstep across files (one phase across all files before the
// next phase begins), matching the behavior of single-module phased inference.
// This makes cross-file references in signatures and bodies resolve regardless
// of file order: every type name is registered before any signature is checked,
// every signature is in place before any body is inferred, and so on.
//
// Auto-imports declared in ctx are injected into each block's Forms in place,
// so subsequent evaluation reuses the same *ImportDecl nodes whose Infer state
// (cached schema/client) was populated here.
func InferDirectoryFiles(ctx context.Context, files []*FileBlock, dirScope TypeScope, fresh hm.Fresher) error {
	return inferDirectoryFiles(ctx, files, dirScope, fresh, nil)
}

func inferDirectoryFiles(ctx context.Context, files []*FileBlock, dirScope TypeScope, fresh hm.Fresher, sites []Node) error {
	overall := &InferenceErrors{}
	ctx = withTopLevelFrame(withImportCaches(pinTarget(ctx, "")), dirScope)
	ctx, solver, ownSolver := withEffectSolver(ctx)
	ctx, previews := newNestedPreviews(ctx)
	ctx = withoutProvisionalInference(ctx)
	for _, file := range files {
		file.webApp = false
	}
	var app *appProfile
	if appCandidate(ctx, files) {
		app = &appProfile{}
		ctx = context.WithValue(ctx, appProfileKey{}, app)
	}
	scopes := prepareFileScopes(ctx, files, dirScope, fresh, overall)
	declareDirectory(ctx, previews, scopes, fresh, overall)
	runDirectoryPhases(ctx, scopes, fresh, overall, bodyPhases)
	if ownSolver {
		for _, err := range solver.solve() {
			overall.Add(err)
		}
	}

	if overall.HasErrors() {
		return overall
	}
	if err := checkMemoSites(files, sites); err != nil {
		return err
	}
	if app != nil {
		return app.finish(files, dirScope)
	}
	return nil
}

// fileScope ties a file's rest-of-forms (everything except its imports) to the
// composite env that scopes its imports file-locally.
type fileScope struct {
	classified ClassifiedForms
	typeScope  TypeScope
}

// prepareFileScopes per-file: prepends auto-imports, splits imports from the
// rest, runs the imports phase against a fresh per-file env, and builds the
// file's composite env. The file-local imports are installed once up front so
// that all subsequent phases can refer to them through the file scope. The composite
// is also stashed on block.TypeScope so editor features can look up symbols
// (e.g. unqualified imported names) against the same env inference saw.
//
// Schema modules dedupe automatically: ImportDecl.Infer consults a
// name-keyed cache on the import context, so every ImportDecl with the same
// name — whether at file top level or nested inside a block — installs the
// same *Type and types like Dagger.Workspace unify across file boundaries.
func prepareFileScopes(ctx context.Context, files []*FileBlock, dirScope TypeScope, fresh hm.Fresher, errs *InferenceErrors) []fileScope {
	// The module's declarations come first, then each file's imports: the
	// builtin imports (see builtin_imports.go), then its explicit ones, which
	// replace a builtin import of the same name.
	moduleScope := withoutBuiltinImports(dirScope)
	scopes := make([]fileScope, 0, len(files))
	fileForms := make([][]Node, len(files))
	for i, block := range files {
		fileForms[i] = block.Forms
	}
	checkUnionBodies(errs, fileForms...)
	for _, block := range files {
		block.Forms = prependAutoImports(ctx, block.Forms)
		imports, rest := partitionImports(block.Forms)

		importsScope := newFileImportsScope()
		if _, err := inferImportsPhaseResilient(ctx, imports, importsScope, fresh, errs); err != nil {
			errs.Add(err)
		}

		composite := &OverlayTypeScope{primary: moduleScope, lexical: importsScope}
		block.TypeScope = composite
		scopes = append(scopes, fileScope{
			classified: classifyForms(rest),
			typeScope:  composite,
		})
	}
	return scopes
}

// directoryPhase runs a single phase against every file's forms in order. The
// phase function picks the relevant slice of classified forms for the phase
// (e.g. types, variables) so all phases share one signature.
type directoryPhase struct {
	name string
	fn   func(ctx context.Context, classified ClassifiedForms, env TypeScope, fresh hm.Fresher, errs *InferenceErrors) (hm.Type, error)
	// all, when set, runs the phase once across every file instead, for a
	// phase that orders forms across files.
	all func(ctx context.Context, scopes []fileScope, fresh hm.Fresher, errs *InferenceErrors) (hm.Type, error)
}

func runDirectoryPhases(ctx context.Context, scopes []fileScope, fresh hm.Fresher, errs *InferenceErrors, phases []directoryPhase) {
	for _, phase := range phases {
		if phase.all != nil {
			if _, err := phase.all(ctx, scopes, fresh, errs); err != nil {
				errs.Add(fmt.Errorf("%s phase failed: %w", phase.name, err))
			}
			continue
		}
		for _, scope := range scopes {
			if _, err := phase.fn(ctx, scope.classified, scope.typeScope, fresh, errs); err != nil {
				errs.Add(fmt.Errorf("%s phase failed: %w", phase.name, err))
			}
		}
	}
}

// declarationPhases is the subset of phases that build the directory's public
// API. Body inference is skipped, matching DeclareFormsWithPhases. Phase order
// is critical: type names → extensions → signatures.
var declarationPhases = []directoryPhase{
	{name: "type names", fn: func(ctx context.Context, c ClassifiedForms, env TypeScope, fresh hm.Fresher, errs *InferenceErrors) (hm.Type, error) {
		return inferTypeNamesPhaseResilient(ctx, c.Types, env, fresh, errs)
	}},
	{name: "extensions", all: func(ctx context.Context, scopes []fileScope, fresh hm.Fresher, errs *InferenceErrors) (hm.Type, error) {
		// A type may be declared in one file and extended in others.
		var types, extensions []scopedForm
		for _, scope := range scopes {
			types = append(types, scopedForms(scope.classified.Types, scope.typeScope)...)
			extensions = append(extensions, scopedForms(scope.classified.Extensions, scope.typeScope)...)
		}
		if len(extensions) > 0 {
			linkExtensions(ctx, types, extensions, fresh, errs)
		}
		return nil, nil
	}},
	{name: "written variances", all: func(ctx context.Context, scopes []fileScope, fresh hm.Fresher, errs *InferenceErrors) (hm.Type, error) {
		inferWrittenVariances(directoryTypes(scopes))
		return nil, nil
	}},
	{name: "directives", fn: func(ctx context.Context, c ClassifiedForms, env TypeScope, fresh hm.Fresher, errs *InferenceErrors) (hm.Type, error) {
		return inferDirectivesPhaseResilient(ctx, c.Directives, env, fresh, errs)
	}},
	{name: "constants", fn: func(ctx context.Context, c ClassifiedForms, env TypeScope, fresh hm.Fresher, errs *InferenceErrors) (hm.Type, error) {
		return inferConstantsPhaseResilient(ctx, c.Constants, env, fresh, errs)
	}},
	{name: "variable signatures", fn: func(ctx context.Context, c ClassifiedForms, env TypeScope, fresh hm.Fresher, errs *InferenceErrors) (hm.Type, error) {
		return declareVariableSignaturesPhaseResilient(ctx, c.Variables, env, fresh, errs)
	}},
	{name: "type signatures", fn: func(ctx context.Context, c ClassifiedForms, env TypeScope, fresh hm.Fresher, errs *InferenceErrors) (hm.Type, error) {
		return declareTypeSignaturesPhaseResilient(ctx, c.Types, env, fresh, errs)
	}},
	{name: "function signatures", fn: func(ctx context.Context, c ClassifiedForms, env TypeScope, fresh hm.Fresher, errs *InferenceErrors) (hm.Type, error) {
		return declareFunctionSignaturesPhaseResilient(ctx, c.Functions, env, fresh, errs)
	}},
}

// variablePhase lets the LSP focused path infer sibling files' variables
// without paying for the rest of body inference (bodyPhases infers them
// together with type bodies). Siblings need it because declaration-phase
// signatures don't cover `pub answer = expr` (no annotation) — without the
// variables phase, the active file's references to such a sibling export
// show up as "not found". Its fragments are inferred too: only that says what
// fields the records they name have.
var variablePhase = []directoryPhase{
	{name: "variables", fn: func(ctx context.Context, c ClassifiedForms, env TypeScope, fresh hm.Fresher, errs *InferenceErrors) (hm.Type, error) {
		var fragments []Node
		for _, form := range c.Types {
			if _, ok := form.(*FragmentDecl); ok {
				fragments = append(fragments, form)
			}
		}
		return inferTypeBodiesAndVariablesResilient(ctx, scopedForms(fragments, env), scopedForms(c.Variables, env), fresh, errs)
	}},
}

// bodyPhases are the post-declaration phases that walk into bodies. Order
// matters: type bodies and variables first, together in dependency order
// across files (a method may read an unannotated variable, and a variable an
// unannotated field; see inferTypeBodiesAndVariablesResilient), then function
// bodies, then non-declarations.
var bodyPhases = []directoryPhase{
	{name: "types and variables", all: func(ctx context.Context, scopes []fileScope, fresh hm.Fresher, errs *InferenceErrors) (hm.Type, error) {
		var types, extensions, variables []scopedForm
		for _, scope := range scopes {
			types = append(types, scopedForms(scope.classified.Types, scope.typeScope)...)
			extensions = append(extensions, scopedForms(scope.classified.Extensions, scope.typeScope)...)
			variables = append(variables, scopedForms(scope.classified.Variables, scope.typeScope)...)
		}
		return inferTypeBodiesAndVariablesResilient(ctx, append(types, extensions...), variables, fresh, errs)
	}},
	{name: "function bodies", fn: func(ctx context.Context, c ClassifiedForms, env TypeScope, fresh hm.Fresher, errs *InferenceErrors) (hm.Type, error) {
		return inferFunctionBodiesPhaseResilient(ctx, c.Functions, env, fresh, errs)
	}},
	{name: "non-declarations", fn: func(ctx context.Context, c ClassifiedForms, env TypeScope, fresh hm.Fresher, errs *InferenceErrors) (hm.Type, error) {
		return inferNonDeclarationsPhaseResilient(ctx, c.NonDeclarations, env, fresh, errs)
	}},
}

// declareDirectory runs the declaration phases across every file as one
// group of siblings, so a nested signature in one file can name a type
// declared later in another, then settles the group before any body is
// checked.
//
// The group is the directory's own (newNestedPreviews), started before its
// imports. A directory compiled as an import never joins its importer's
// group, which settles only after the importer's declarations: long after
// this directory's bodies are checked. The importer's pending retries stay
// with the importer.
func declareDirectory(ctx context.Context, previews *nestedPreviews, scopes []fileScope, fresh hm.Fresher, errs *InferenceErrors) {
	runDirectoryPhases(ctx, scopes, fresh, errs, declarationPhases)
	previews.settle()
	if err := inferVariances(directoryTypes(scopes)); err != nil {
		errs.addTypeErrors(err)
	}
}

// directoryTypes lists the types every file declares.
func directoryTypes(scopes []fileScope) []Node {
	var types []Node
	for _, scope := range scopes {
		types = append(types, scope.classified.Types...)
	}
	return types
}

// InferDirectoryFilesFocused runs phased inference with full body checks only
// for the active file. Sibling files run the declaration phases plus the
// variables phase (needed to publish types of unannotated exports) but skip
// type-body, function-body, and non-declaration phases. Used by the LSP to
// keep keystroke-driven analysis cheap without losing sibling visibility.
//
// active must be one of files (pointer equality). A nil active runs only the
// declaration phases (plus variables across all scopes).
func InferDirectoryFilesFocused(ctx context.Context, files []*FileBlock, active *FileBlock, dirScope TypeScope, fresh hm.Fresher) error {
	// An application's boundary includes every sibling, even unused ones.
	if appCandidate(ctx, files) {
		return InferDirectoryFiles(ctx, files, dirScope, fresh)
	}
	// A marked call needs the bodies of its helpers and writes to their
	// bindings, even in siblings. Only diagnose marks in the active file.
	if active != nil {
		if sites := memoSites(active.Forms); len(sites) != 0 {
			return inferDirectoryFiles(ctx, files, dirScope, fresh, sites)
		}
	}
	overall := &InferenceErrors{}
	ctx = withTopLevelFrame(withImportCaches(pinTarget(ctx, "")), dirScope)
	ctx, solver, ownSolver := withEffectSolver(ctx)
	ctx, previews := newNestedPreviews(ctx)
	ctx = withoutProvisionalInference(ctx)
	scopes := prepareFileScopes(ctx, files, dirScope, fresh, overall)

	declareDirectory(ctx, previews, scopes, fresh, overall)

	// Identify the active scope (if any) so we can run variable inference for
	// siblings only and run the rest of body inference for the active scope.
	var activeIdx = -1
	if active != nil {
		for i, block := range files {
			if block == active {
				activeIdx = i
				break
			}
		}
	}

	for i, scope := range scopes {
		if i == activeIdx {
			continue
		}
		runDirectoryPhases(ctx, []fileScope{scope}, fresh, overall, variablePhase)
	}

	if activeIdx >= 0 {
		runDirectoryPhases(ctx, scopes[activeIdx:activeIdx+1], fresh, overall, bodyPhases)
	}
	if ownSolver {
		for _, err := range solver.solve() {
			overall.Add(err)
		}
	}

	if overall.HasErrors() {
		return overall
	}
	return nil
}

// partitionImports splits forms into ImportDecls and everything else, preserving
// original order within each partition.
func partitionImports(forms []Node) (imports, rest []Node) {
	for _, f := range forms {
		if _, ok := f.(*ImportDecl); ok {
			imports = append(imports, f)
		} else {
			rest = append(rest, f)
		}
	}
	return
}

// prependAutoImports prepends synthetic ImportDecls for any auto-import configs
// in ctx that aren't already explicitly imported in forms. Used per-file so that
// each file gets the auto-imports it needs without leaking siblings' imports.
func prependAutoImports(ctx context.Context, forms []Node) []Node {
	configs := ImportConfigsFromContext(ctx)
	if len(configs) == 0 {
		return forms
	}

	existing := make(map[string]bool)
	for _, form := range forms {
		if imp, ok := form.(*ImportDecl); ok && imp.Name != nil {
			existing[imp.Name.Name] = true
		}
	}

	var injected []Node
	for _, config := range configs {
		if config.AutoImport && !existing[config.Name] {
			injected = append(injected, &ImportDecl{
				Name: &Symbol{Name: config.Name},
			})
		}
	}

	if len(injected) == 0 {
		return forms
	}
	return append(injected, forms...)
}
