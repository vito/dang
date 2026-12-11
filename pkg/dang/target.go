package dang

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
)

// A Target is what a module is built for, which decides what GraphQL means
// in it.
//
// By default GraphQL runs as it reads: a leaf field or a `{{ }}` selection
// of a GraphQL object sends a request and waits for it. Scripts and Dagger
// modules are written that way.
//
// On the web target (TargetWeb) nothing can wait: the module's code may run
// in a browser, where a host sends its queries (dang serve, dang build
// --target web). So there a GraphQL expression describes a query instead of
// running one: it is a query block without the `GraphQL.query { }` around
// it, of type GraphQL.Query (see implicit_query.go).
//
// A build has one target, its root module's: the module being run, served,
// built or analysed. The modules it imports are checked for that target
// too, whatever their own dang.toml says, since they are part of what the
// build runs. It is known before anything is inferred (see pinTarget). A
// module may be checked for another (dang check --target,
// ContextOverridingTarget).
type Target string

// TargetWeb is the target of a module whose code may run in a browser:
// `target = "web"` in its dang.toml.
const TargetWeb Target = "web"

// UnmarshalText reads a dang.toml's `target`.
func (t *Target) UnmarshalText(text []byte) error {
	switch Target(text) {
	case "", TargetWeb:
		*t = Target(text)
		return nil
	}
	return fmt.Errorf("unknown target %q: the target a module declares is %q, or none", text, TargetWeb)
}

// buildTarget is the target of a build, pinned in its context before
// anything is inferred, the modules it imports included.
type buildTarget struct {
	target Target

	// host is set when a host builds the module for target whatever its
	// dang.toml declares (see ContextWithTarget), and not when a check
	// overrides it (ContextOverridingTarget).
	host bool

	// declared is what the root module's dang.toml declares, and configPath
	// that file: empty when none governs the module.
	declared   Target
	configPath string

	mu sync.Mutex
	// gqlImport is the first import of a GraphQL schema written in the
	// build's source, the root module's or an imported one's.
	gqlImport *ImportDecl

	// What the web target's refusals advise (see webAdvice): webImporters are
	// the files of the build that import Web, and script the file the
	// build runs as a script under a web app's dang.toml, scriptConfig
	// that dang.toml relative to it (see noteScript).
	webImporters map[string]bool
	script       string
	scriptConfig string
}

type buildTargetKey struct{}
type hostTargetKey struct{}

// hostTarget is the target given for the builds under a context, in place of
// what their root module's dang.toml declares.
type hostTarget struct {
	target Target
	// override is set for a check's choice (ContextOverridingTarget), and
	// not for a host's (ContextWithTarget).
	override bool
}

// ContextWithTarget makes target the target of the builds under ctx,
// whatever their root module's dang.toml declares: a host that can only run
// a module one way says so (dang serve and dang build --target web|js build
// for the web).
//
// A module that imports GraphQL must then declare the target in its
// dang.toml too, if it has one: the editor and `dang <dir>` read the target
// from there, and would otherwise check the same code differently. Such a
// build fails, saying to add it (see targetUndeclared).
func ContextWithTarget(ctx context.Context, target Target) context.Context {
	return context.WithValue(ctx, hostTargetKey{}, hostTarget{target: target})
}

// ContextOverridingTarget makes target the target of the builds under ctx,
// in place of what their root module's dang.toml declares: `dang check
// --target web|script` checks a module so, for its author to see how a
// build for that target sees it (a library, say, which is checked for the
// target of whatever imports it). Unlike ContextWithTarget, it asks no
// module to declare the target: the module's dang.toml stays its own.
func ContextOverridingTarget(ctx context.Context, target Target) context.Context {
	return context.WithValue(ctx, hostTargetKey{}, hostTarget{target: target, override: true})
}

// TargetOf returns the target a build under ctx has: the one pinned for a
// build in progress, else a host's or a check's (ContextWithTarget,
// ContextOverridingTarget), else what the project config in ctx declares.
func TargetOf(ctx context.Context) Target {
	if bt, ok := ctx.Value(buildTargetKey{}).(*buildTarget); ok {
		return bt.target
	}
	if h, ok := ctx.Value(hostTargetKey{}).(hostTarget); ok {
		return h.target
	}
	if _, cfg := projectConfigFromContext(ctx); cfg != nil {
		return cfg.Target
	}
	return ""
}

func isWebTarget(ctx context.Context) bool {
	return TargetOf(ctx) == TargetWeb
}

// pinTarget pins the target of the build ctx starts, unless one is pinned
// already: by the root module, whose imports are inferred under ctx too, so
// under its target. The target is the host's or the check's
// (ContextWithTarget, ContextOverridingTarget), or else
// what the dang.toml governing the root module declares: the project config
// in ctx, or with none there, the one found from dir (empty to look for
// none).
//
// Every entry point of inference pins, before it infers anything: imports
// are compiled first, and must be checked for the target of the module
// importing them.
func pinTarget(ctx context.Context, dir string) context.Context {
	if _, ok := ctx.Value(buildTargetKey{}).(*buildTarget); ok {
		return ctx
	}
	configPath, cfg := projectConfigFromContext(ctx)
	if cfg == nil && dir != "" {
		// An embedder supplying the imports itself skips dang.toml's (see
		// ensureProjectImports), but the module's target is still its own
		// to declare, like its version (see VersionForDir). A dang.toml
		// that doesn't parse is reported by whatever reads its imports.
		if path, found, err := FindProjectConfig(dir); err == nil && found != nil {
			configPath, cfg = path, found
		}
	}
	return pinTargetOf(ctx, configPath, cfg)
}

// pinTargetOf is pinTarget for a root module governed by cfg, the dang.toml
// at configPath, or by none (nil).
func pinTargetOf(ctx context.Context, configPath string, cfg *ProjectConfig) context.Context {
	if _, ok := ctx.Value(buildTargetKey{}).(*buildTarget); ok {
		return ctx
	}
	bt := &buildTarget{}
	if cfg != nil {
		bt.declared, bt.configPath = cfg.Target, configPath
	}
	bt.target = bt.declared
	if h, ok := ctx.Value(hostTargetKey{}).(hostTarget); ok {
		bt.target, bt.host = h.target, !h.override
	}
	return context.WithValue(ctx, buildTargetKey{}, bt)
}

// noteGraphQLImport notes an import of a GraphQL schema written in the
// build's source, for targetUndeclared.
//
// The module being compiled keeps it too (see compilingModuleKey), for the
// builds that get the module from a cache kept across them, which infer
// none of its imports: loadModule notes it again for each.
func noteGraphQLImport(ctx context.Context, imp *ImportDecl) {
	if imp == nil || imp.Loc == nil {
		// An import injected for an embedder (see prependAutoImports) is
		// not the module's to account for.
		return
	}
	if mod, ok := ctx.Value(compilingModuleKey{}).(*dangModule); ok && mod.gqlImport == nil {
		mod.gqlImport = imp
	}
	bt, ok := ctx.Value(buildTargetKey{}).(*buildTarget)
	if !ok {
		return
	}
	bt.mu.Lock()
	defer bt.mu.Unlock()
	if bt.gqlImport == nil {
		bt.gqlImport = imp
	}
}

// compilingModuleKey holds the native module whose compile a context is
// under, the innermost one.
type compilingModuleKey struct{}

// targetUndeclared returns the error of a build a host made for a target
// its root module doesn't declare, though the build imports GraphQL (see
// ContextWithTarget), or nil. It is the first thing to fix: the entry points
// report it instead of whatever else inference found.
//
// It is the import that counts, written in the root module or in one it
// imports, not a dang.toml configuring one: a module that imports no
// GraphQL means the same under every target, and needs no dang.toml.
func targetUndeclared(ctx context.Context) error {
	bt, ok := ctx.Value(buildTargetKey{}).(*buildTarget)
	if !ok || !bt.host || bt.target == "" || bt.target == bt.declared || bt.configPath == "" {
		return nil
	}
	bt.mu.Lock()
	imp := bt.gqlImport
	bt.mu.Unlock()
	if imp == nil {
		return nil
	}
	return ConvertInferError(NewInferError(fmt.Errorf(
		"%s is a GraphQL import in a build for the %s target (dang serve, dang build), which %s doesn't declare: add `target = %q` at its top level, so that `dang` and the editor check this GraphQL the way it is served",
		imp.Name.Name, bt.target, bt.configPath, string(bt.target)), imp))
}

// inferFailure is what a build's entry point reports of its inference: an
// undeclared target first, else err, located.
func inferFailure(ctx context.Context, err error) error {
	if terr := targetUndeclared(ctx); terr != nil {
		return terr
	}
	if err == nil {
		return nil
	}
	return ConvertInferError(err)
}

// ImportedError is an error in a native Dang module, as an import of the
// module reports it: where it is in the module's source, with where the
// module is imported, for a reader who has only the importer's source (an
// editor showing one file).
type ImportedError struct {
	// Import is where the module is imported.
	Import *SourceLocation

	// note goes before the message: why the module is checked the way it
	// is, when that is the importer's doing (see importedErrors).
	note string
	error
}

func (e *ImportedError) Error() string { return e.note + e.error.Error() }
func (e *ImportedError) Unwrap() error { return e.error }

// importedErrors marks the errors err holds, of the native module imp
// imports from dir, as that import's (see ImportedError). They keep their
// place in the module's source.
//
// On the web target they also say that the module is checked for it, and
// name the import: a library is checked for the target of the build
// importing it (see Target), where its GraphQL describes queries, so code
// of its own that reads GraphQL and computes with it, fine in a script, is
// an error in the library, whether or not the build uses it. A module
// declaring the web target itself is no surprise, and says nothing; nor
// does an error that says so already, of a module imported further in.
//
// The other way round they say so too: a module declaring the web target,
// imported by a build that isn't for it, where its GraphQL runs.
func importedErrors(ctx context.Context, imp *ImportDecl, dir string, err error) error {
	if err == nil {
		return nil
	}
	var declared Target
	if cfg, cfgErr := LoadProjectConfig(filepath.Join(dir, "dang.toml")); cfgErr == nil {
		declared = cfg.Target
	}
	note := ""
	if declared != TargetOf(ctx) {
		who := "`" + imp.Name.Name + "`"
		if imp.Loc != nil {
			who += fmt.Sprintf(" (imported at %s:%d)", shortFilename(imp.Loc.Filename), imp.Loc.Line)
		}
		switch {
		case isWebTarget(ctx):
			note = who + " is checked for the web target: "
		case declared == TargetWeb:
			note = who + " declares the web target, but is checked for this build, which isn't for it: "
		}
	}
	return markImported(err, imp.Loc, note)
}

// shortFilename is a file's name with its directory's, as messages name a
// file of another module: users/users.dang.
func shortFilename(filename string) string {
	return filepath.ToSlash(filepath.Join(filepath.Base(filepath.Dir(filename)), filepath.Base(filename)))
}

// markImported wraps each error err holds in an ImportedError.
func markImported(err error, at *SourceLocation, note string) error {
	var errs *InferenceErrors
	if errors.As(err, &errs) {
		cp := *errs
		cp.Errors = make([]error, len(errs.Errors))
		for i, e := range errs.Errors {
			cp.Errors[i] = markImported(e, at, note)
		}
		return &cp
	}
	// One note is enough: the innermost import's, which brought it in.
	for e := err; note != ""; {
		var inner *ImportedError
		if !errors.As(e, &inner) {
			break
		}
		if inner.note != "" {
			note = ""
		}
		e = inner.error
	}
	wrap := func(err error) error { return &ImportedError{Import: at, note: note, error: err} }
	var sourceErr *SourceError
	if errors.As(err, &sourceErr) {
		cp := *sourceErr
		cp.Pitfall = PitfallOf(sourceErr)
		// The mark goes in the type error a located error wraps, which is
		// what is kept of it when it is reported again (ConvertInferError).
		var inferErr *InferError
		if errors.As(sourceErr.Inner, &inferErr) {
			inner := *inferErr
			inner.Inner = wrap(inferErr.Inner)
			cp.Inner = &inner
		} else {
			cp.Inner = wrap(sourceErr.Inner)
		}
		return &cp
	}
	var inferErr *InferError
	if errors.As(err, &inferErr) {
		cp := *inferErr
		cp.Inner = wrap(inferErr.Inner)
		return &cp
	}
	// Not an error of checking the module (it wasn't found, say): the note
	// isn't about it.
	return &ImportedError{Import: at, error: err}
}
