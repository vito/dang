package dang

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/vito/dang/v2/pkg/hm"
)

// dangModule is a compiled native Dang module: its inferred public type scope
// plus the parsed file blocks needed to evaluate its code. Exactly one is
// produced per module directory per build and shared by every importer, at any
// depth (keyed by resolved absolute dir in the ctx-scoped Dang-module cache):
// in a diamond, where the program and a library it imports both import View,
// both get the one View, so its types unify across the whole dependency graph.
//
// The module is frozen once compiled: its top-level code runs at most once per
// build (on first evaluation), exactly like the prelude.
type dangModule struct {
	// dir is the module's directory: an absolute path on the host, or for a
	// std module (std is set), its directory in stdFS ("std/html").
	dir       string
	std       bool
	name      string // the import that first loaded it (see loadDangModule)
	typeScope TypeScope
	// exportsType is the namespace importers see: the module's own top-level
	// declarations (its typeScope's primary layer), without the prelude
	// typeScope layers them over. It is an overlay with nothing beneath, so
	// it keeps the identity of an import rather than unifying like a record.
	// It is named as the first import named it; namespaces holds the others
	// (see namespace).
	exportsType *OverlayTypeScope
	namespaces  map[string]*OverlayTypeScope
	blocks      []*FileBlock
	// sources holds a std module's file texts by filename, for reporting
	// errors in them: they are on no disk.
	sources map[string]string
	// gqlImport is the first import of a GraphQL schema written in the
	// module's source or in a module it imports, noted while it compiles
	// (see noteGraphQLImport).
	gqlImport *ImportDecl
	profile   *appProfile
	// unbound is set when the module fails its check: its public names, as
	// far as the check got, which an import would have bound unqualified.
	unbound []string

	mu      sync.Mutex
	running chan struct{} // closed when the run in progress ends (see valueScope)
	done    bool
	value   ValueScope
	exports ValueScope // value's own declarations (see moduleExports)
	err     error
}

type dangModuleCacheKey struct{}

// WithDangModuleCache attaches a cache of compiled Dang modules to ctx, keyed
// by directory and target (see dangModuleKey). Consulted by loadDangModule so
// every importer of a module directory, in any module of the build, reuses a
// single compiled *dangModule (and thus one set of *Type identities). Mirrors
// WithSchemaModuleCache. ContextWithImportConfigs auto-creates one when none
// is attached, and the modules a build compiles inherit it.
//
// Imports are local paths today, so within a build, which has one target,
// the resolved directory is the whole identity. Remote imports should key by
// (source, resolved version) too: two versions of one module are then two
// modules with distinct types, side by side, with no version reconciliation
// needed.
func WithDangModuleCache(ctx context.Context, cache *sync.Map) context.Context {
	return context.WithValue(ctx, dangModuleCacheKey{}, cache)
}

func dangModuleCacheFromContext(ctx context.Context) *sync.Map {
	c, _ := ctx.Value(dangModuleCacheKey{}).(*sync.Map)
	return c
}

type compileStackKey struct{}

// compileStackFromContext returns the chain of module directories currently
// mid-compile, outermost first, so a re-entrant import of a directory already
// on the chain is reported as a cycle, naming the whole chain. The Dang-module
// cache only ever holds modules that finished compiling (see loadDangModule).
func compileStackFromContext(ctx context.Context) []string {
	s, _ := ctx.Value(compileStackKey{}).([]string)
	return s
}

func pushCompileStack(ctx context.Context, dir string) context.Context {
	prev := compileStackFromContext(ctx)
	next := make([]string, len(prev)+1)
	copy(next, prev)
	next[len(prev)] = dir
	return context.WithValue(ctx, compileStackKey{}, next)
}

// loadDangModule returns the compiled module rooted at dir, compiling it on a
// cache miss. The result is cached (keyed by resolved absolute dir, and the
// build's target) for the whole build, so every import of that directory,
// from any module, unifies.
// Import cycles are reported via the ctx compile-stack. name is the import
// loading it, which names the module's namespace in messages (the first
// import's, when several load the same directory under different names).
func loadDangModule(ctx context.Context, name, dir string) (*dangModule, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	key := dangModuleKey{dir: dir, target: TargetOf(ctx)}
	return loadModule(ctx, dangModuleCacheFromContext(ctx), key, &dangModule{dir: dir, name: name})
}

// dangModuleKey keys a module in the Dang-module cache: its directory, and
// the target it was checked for. A build has one target, so within a build
// the directory is the whole identity; a cache an embedder keeps across
// builds (WithDangModuleCache) must not hand a module checked for one
// target, where its GraphQL runs, to a build for another, where it
// describes queries.
type dangModuleKey struct {
	dir    string
	target Target
}

// stdModuleKey keys a std module in the Dang-module cache, apart from any
// directory on the host.
type stdModuleKey struct{ dir string }

// loadStdModule is loadDangModule for the std module in dir, a directory of
// stdFS (see std.go): one instance per build too, however many modules import
// it, or per WithStdModuleCache cache.
//
// A std module is one module for every target, so builds for different
// targets may share it. The target changes what three things mean: a
// GraphQL expression, read from a schema import, GraphQL.run and
// GraphQL.send. A std module has no schema import, as it has no dang.toml
// (see parseStdModuleBlocks: its imports are the builtin ones and other std
// modules), and none calls GraphQL.run or GraphQL.send
// (TestStdModulesHaveOneTarget holds them to that).
func loadStdModule(ctx context.Context, name, dir string) (*dangModule, error) {
	cache := dangModuleCacheFromContext(ctx)
	if std, ok := ctx.Value(stdModuleCacheKey{}).(*sync.Map); ok {
		cache = std
	}
	return loadModule(ctx, cache, stdModuleKey{dir}, &dangModule{dir: dir, std: true, name: name})
}

type stdModuleCacheKey struct{}

// WithStdModuleCache attaches a cache of compiled std modules to ctx, which
// outlives builds: std modules never change, so an editor checking one
// directory after another, or the same one again after an edit, compiles each
// once, and the parses it keeps of unchanged files, which hold their imports'
// types, keep agreeing with the files it parses again. For type checking: a
// std module evaluated from it runs its top-level code once per cache, not
// per build.
func WithStdModuleCache(ctx context.Context, cache *sync.Map) context.Context {
	return context.WithValue(ctx, stdModuleCacheKey{}, cache)
}

// loadModule returns the module cached under key in cache, or compiles mod
// and caches it there. A mod that fails to compile is returned with the
// error, uncached.
func loadModule(ctx context.Context, cache *sync.Map, key any, mod *dangModule) (*dangModule, error) {
	// Never share ordinary instances with a checked app, even when
	// both are compiled to JS. This includes std and nested imports.
	if profileOf(ctx) != nil {
		type profileKey struct{ key any }
		key = profileKey{key}
		mod.profile = &appProfile{}
		ctx = context.WithValue(ctx, appProfileKey{}, mod.profile)
	}
	// Cycle detection against the active compile path. See compileStackFromContext.
	stack := compileStackFromContext(ctx)
	for i, d := range stack {
		if d == mod.dir {
			chain := append(append([]string(nil), stack[i:]...), mod.dir)
			return nil, fmt.Errorf("import cycle detected: %s", strings.Join(chain, " -> "))
		}
	}

	if cache != nil {
		if v, ok := cache.Load(key); ok {
			found := v.(*dangModule)
			// A build that infers none of the module's imports still
			// imports the GraphQL they do (see noteGraphQLImport).
			noteGraphQLImport(ctx, found.gqlImport)
			return found, nil
		}
	}

	compileCtx := context.WithValue(pushCompileStack(ctx, mod.dir), compilingModuleKey{}, mod)
	// An import in a query argument doesn't make the imported module's
	// code part of that operation. Its check must not depend on who
	// populated the cache first.
	compileCtx = context.WithValue(compileCtx, queryBlockKey{}, false)
	if err := mod.compile(compileCtx); err != nil {
		// The module, uncompiled, still says what it declares (unbound).
		return mod, err
	}
	// The module importing this one imports its GraphQL too.
	noteGraphQLImport(ctx, mod.gqlImport)

	// Store only after a successful compile: a failed load leaves no marker, so a
	// later pass (e.g. the LSP re-inferring after an edit) retries from scratch.
	// Imports infer sequentially, dependencies before dependents, so within a
	// build there is no race here — the same discipline the schema-module
	// cache relies on. A std module cache is shared across builds, which may
	// run at once: the first module stored is the one every build gets.
	if cache != nil {
		if v, loaded := cache.LoadOrStore(key, mod); loaded {
			return v.(*dangModule), nil
		}
	}
	return mod, nil
}

// compile parses and type-checks the module's directory under its OWN module
// identity. The withModuleScope call is what makes cross-module `let` privacy
// work: the module's declared types are stamped with this scope, so a consumer
// compiled under a different scope is rejected by Select.Infer when it touches a
// `let` member (and permitted for a `pub` one). See moduleScope.
func (m *dangModule) compile(ctx context.Context) error {
	var subCtx context.Context
	var blocks []*FileBlock
	var err error
	if m.std {
		subCtx, blocks, m.sources, err = parseStdModuleBlocks(ctx, m.dir)
	} else {
		subCtx, blocks, err = parseModuleBlocks(ctx, m.dir)
	}
	if err != nil {
		return err
	}
	if len(blocks) == 0 {
		return fmt.Errorf("no .dang files found in Dang module directory: %s", m.dir)
	}

	typeScope := NewPreludeTypeScope("")
	fresh := hm.NewSimpleFresher()

	subCtx = withModuleScope(subCtx, &moduleScope{label: "module:" + m.dir, dang: m})

	if err := InferDirectoryFiles(subCtx, blocks, typeScope, fresh); err != nil {
		for name := range typeScope.primary.Bindings(PublicVisibility) {
			m.unbound = append(m.unbound, name)
		}
		return withSourceText(ConvertInferError(err), m.sources)
	}

	m.typeScope = typeScope
	declared := typeScope.primary.(*Type)
	if m.std && m.dir == stdModules["Web"] {
		markHostFunctions(declared)
	}
	declared.importedAs = m.name
	if declared.importedAs == "" {
		declared.importedAs = filepath.Base(m.dir)
	}
	m.exportsType = &OverlayTypeScope{primary: declared, lexical: NewType("", ObjectKind), importedAs: declared.importedAs}
	m.namespaces = map[string]*OverlayTypeScope{declared.importedAs: m.exportsType}
	m.blocks = blocks
	return nil
}

// namespace returns the module's namespace as the imports named name see it:
// exportsType, named name. The module is one instance however many modules
// import it, under whatever names, so messages about the namespace (a
// private member, a missing field) name it as the import being checked wrote
// it, not as whichever import happened to load the module first.
func (m *dangModule) namespace(name string) *OverlayTypeScope {
	m.mu.Lock()
	defer m.mu.Unlock()
	if ns, ok := m.namespaces[name]; ok {
		return ns
	}
	ns := &OverlayTypeScope{primary: m.exportsType.primary, lexical: m.exportsType.lexical, importedAs: name}
	m.namespaces[name] = ns
	return ns
}

// valueScope evaluates the module's code exactly once and returns the resulting
// public value scope. Subsequent calls return the cached scope, so a module's
// top-level side effects run a single time regardless of how many importers it
// has. The module's own imports resolve from their inference-time cached node
// state, so the importer's ctx configs do not leak in here.
//
// A run cut short by cancellation is not kept, like a lazy binding's (see
// pendingInit): a later call runs the module again.
func (m *dangModule) valueScope(ctx context.Context) (ValueScope, error) {
	for {
		m.mu.Lock()
		if m.done {
			value, err := m.value, m.err
			m.mu.Unlock()
			return value, err
		}
		if m.running == nil {
			break
		}
		// Another evaluation is running the module: wait for it, unless ours
		// is cancelled first.
		running := m.running
		m.mu.Unlock()
		select {
		case <-running:
		case <-watchedContext(ctx, currentFrame(ctx)).Done():
		}
		if cancelled := evalCancelled(ctx); cancelled != nil {
			return nil, cancelled
		}
	}
	running := make(chan struct{})
	m.running = running
	m.mu.Unlock()

	var value, exports ValueScope
	var err error
	keep := false
	defer func() {
		m.mu.Lock()
		if keep {
			m.done, m.value, m.exports, m.err = true, value, exports, err
		}
		m.running = nil
		close(running)
		m.mu.Unlock()
	}()

	vs := newDirectoryValueScope(m.typeScope)
	// Give the module its own eval context so runtime errors point at the
	// module's files rather than the importer's.
	evalCtx := NewEvalContext(m.dir, "")
	evalCtx.sources = m.sources
	// No handler around whatever imports it is around its code.
	mctx := WithEvalContext(withHandlers(withEvaluatingModule(ctx, m), nil), evalCtx)
	if err = evaluateDirectoryFiles(mctx, m.blocks, vs); err != nil {
		keep = !cutShort(ctx, err)
		return nil, err
	}
	value, exports, keep = vs, moduleExports(vs.(*Object), m.exportsType), true
	return value, nil
}

// exportsScope evaluates the module like valueScope, and returns the
// namespace importers see: only the module's own declarations.
func (m *dangModule) exportsScope(ctx context.Context) (ValueScope, error) {
	if _, err := m.valueScope(ctx); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.exports, nil
}

// moduleExports builds a native module's namespace from its evaluated scope:
// the module's own public top-level bindings and its constructors, but not
// its `let`s, nor the builtins and prelude its scope hangs off, which belong
// to the importer's scope rather than to the module. evaluateDirectoryFiles
// has forced every top-level binding, and top-level bindings are immutable
// afterwards, so they are copied.
func moduleExports(vs *Object, mod TypeScope) *Object {
	exports := NewObject(mod)
	vs.mu.Lock()
	defer vs.mu.Unlock()
	for name, val := range vs.Values {
		if vs.Visibilities[name] < PublicVisibility {
			continue
		}
		exports.Values[name] = val
		exports.Visibilities[name] = vs.Visibilities[name]
	}
	exports.constructors = maps.Clone(vs.constructors)
	return exports
}

type evaluatingModuleKey struct{}

// withEvaluatingModule marks ctx as running m's top-level code (valueScope).
// A decode there into one of m's own types must not ask m for its value scope,
// which is the one being built: see evaluatingModule and constructorFor.
func withEvaluatingModule(ctx context.Context, m *dangModule) context.Context {
	return context.WithValue(ctx, evaluatingModuleKey{}, m)
}

// evaluatingModule returns the imported module whose top-level code ctx is
// running, or nil. Imports are acyclic, so code running under one module's
// evaluation can only reach its own types and those of modules it imports,
// which finished evaluating first (or are evaluated on demand, apart from it).
func evaluatingModule(ctx context.Context) *dangModule {
	m, _ := ctx.Value(evaluatingModuleKey{}).(*dangModule)
	return m
}

// spelledIn returns t to be printed as a type written in env names it: a type
// of a native module goes by its name alone where that is what the name means
// there, and otherwise (another type has the name, or two imports provide it)
// qualified by an import holding it, `NotesB.Note`. It is only for printing.
func spelledIn(env hm.Env, t hm.Type) hm.Type {
	switch tt := t.(type) {
	case hm.NonNullType:
		return hm.NonNullType{Type: spelledIn(env, tt.Type)}
	case *Type:
		if elem, ok := collectionElem(tt); ok {
			return tt.Reapply([]hm.Type{spelledIn(env, elem)})
		}
		if tt.Named == "" || tt.metaOf != nil {
			return t
		}
		name := typeNameIn(env, tt.Origin())
		if tt.origin == nil {
			if name == tt.String() {
				return t
			}
			return &Type{Named: name}
		}
		args := make([]hm.Type, len(tt.typeArgs))
		for i, a := range tt.typeArgs {
			args[i] = spelledIn(env, a)
		}
		return &Type{Named: name, origin: &Type{Named: name}, typeArgs: args}
	}
	return t
}

// typeNameIn returns the name a type written in env has for t (see
// spelledIn).
func typeNameIn(env hm.Env, t *Type) string {
	scope, ok := env.(TypeScope)
	if !ok || t.Qualifier != "" {
		return t.String()
	}
	declares := func(in TypeScope) bool {
		found, ok := in.NamedType(t.Named)
		return ok && found == TypeScope(t) && len(typeConflicts(in, t.Named)) == 0
	}
	if declares(scope) {
		return t.Named
	}
	imports := map[string]bool{}
	noteQualifiedImports(env, imports)
	for _, name := range slices.Sorted(maps.Keys(imports)) {
		if ns, ok := scope.NamedType(name); ok && declares(ns) {
			return name + "." + t.Named
		}
	}
	// It comes from a module env doesn't import: say which.
	if home := t.HomeModule(); home != nil && home.dang != nil && t.localFrame == nil {
		if _, taken := scope.NamedType(home.dang.name); !taken {
			return home.dang.name + "." + t.Named
		}
	}
	return t.Named
}

// noteQualifiedImports adds the names of the import namespaces env's scopes
// hold to names.
func noteQualifiedImports(env hm.Env, names map[string]bool) {
	switch e := env.(type) {
	case *OverlayTypeScope:
		noteQualifiedImports(e.primary, names)
		noteQualifiedImports(e.lexical, names)
	case *Type:
		for name, origin := range e.typeOrigins {
			if origin.Kind == BindingOriginImport && origin.Qualified {
				names[name] = true
			}
		}
		if e.Parent != nil {
			noteQualifiedImports(e.Parent, names)
		}
	}
}

// twinStrings returns have and want as messages print them. When the two
// hold, at the same place, distinct types of one name, declared by two
// different modules, they print alike ("Shape!" for both), so each is
// followed by the module declaring it.
func twinStrings(have, want hm.Type) (string, string) {
	h, w := findTwins(have, want, 0)
	if h == nil {
		return have.String(), want.String()
	}
	ho, wo := twinOrigin(h), twinOrigin(w)
	if ho == wo {
		// Two directories imported under one name, by different modules.
		ho += " at " + h.HomeModule().dang.dir
		wo += " at " + w.HomeModule().dang.dir
	}
	return have.String() + " (" + ho + ")", want.String() + " (" + wo + ")"
}

// findTwins walks have and want together and returns the first pair of
// distinct named types they hold at the same place that print alike.
func findTwins(have, want hm.Type, depth int) (*Type, *Type) {
	if depth > 64 || have == nil || want == nil {
		return nil, nil
	}
	if nn, ok := have.(hm.NonNullType); ok {
		return findTwins(nn.Type, want, depth+1)
	}
	if nn, ok := want.(hm.NonNullType); ok {
		return findTwins(have, nn.Type, depth+1)
	}
	switch h := have.(type) {
	case GraphQLListType:
		if w, ok := want.(GraphQLListType); ok {
			return findTwins(h.Type, w.Type, depth+1)
		}
	case *hm.FunctionType:
		w, ok := want.(*hm.FunctionType)
		if !ok {
			return nil, nil
		}
		if a, b := findTwins(h.Ret(false), w.Ret(false), depth+1); a != nil {
			return a, b
		}
		if a, b := findTwins(h.Arg(), w.Arg(), depth+1); a != nil {
			return a, b
		}
		if h.Block() != nil && w.Block() != nil {
			return findTwins(h.Block(), w.Block(), depth+1)
		}
	case *RecordType:
		w, ok := want.(*RecordType)
		if !ok {
			return nil, nil
		}
		for _, f := range h.Fields {
			ws, found := w.SchemeOf(f.Key)
			if !found {
				continue
			}
			ht, _ := f.Value.Type()
			wt, _ := ws.Type()
			if a, b := findTwins(ht, wt, depth+1); a != nil {
				return a, b
			}
		}
	case *Type:
		w, ok := want.(*Type)
		if !ok {
			return nil, nil
		}
		ho, wo := h.Origin(), w.Origin()
		if ho != wo {
			if isTwin(ho, wo) {
				return ho, wo
			}
			// have may still be a twin of want's by a supertype.
			for _, s := range h.Supertypes() {
				if st, ok := s.(*Type); ok && isTwin(st.Origin(), wo) {
					return st.Origin(), wo
				}
			}
			return nil, nil
		}
		for i := range min(len(h.typeArgs), len(w.typeArgs)) {
			if a, b := findTwins(h.typeArgs[i], w.typeArgs[i], depth+1); a != nil {
				return a, b
			}
		}
	}
	return nil, nil
}

// isTwin reports whether a and b are distinct types, declared in different
// modules or one of them a builtin, that print alike.
func isTwin(a, b *Type) bool {
	if a == b || a.Named == "" || a.String() != b.String() {
		return false
	}
	ah, bh := a.HomeModule(), b.HomeModule()
	return (ah != nil || isPreludeType(a)) && (bh != nil || isPreludeType(b)) && ah != bh
}

// isPreludeType reports whether t is the type its name means in the Prelude.
func isPreludeType(t *Type) bool {
	builtin, _ := Prelude.LocalNamedType(t.Named)
	return builtin == TypeScope(t)
}

// twinOrigin says where a type that prints like another comes from: the
// module declaring it.
func twinOrigin(t *Type) string {
	home := t.HomeModule()
	switch {
	case home == nil || home.label == "prelude":
		return t.Named + " built in"
	case home.dang == nil:
		return t.Named + " declared in the main program"
	default:
		return fmt.Sprintf("%s from %s", t.Named, home.dang.name)
	}
}

// parseModuleBlocks parses a native Dang module's .dang files with an import
// context isolated from the importer: the module resolves its OWN dang.toml (at
// its root) and never inherits the importer's imports or auto-imports (e.g. a
// Dagger session the importer configured but the module never asked for).
func parseModuleBlocks(ctx context.Context, dir string) (context.Context, []*FileBlock, error) {
	subCtx, err := moduleImportContext(ctx, dir)
	if err != nil {
		return ctx, nil, err
	}
	return parseDirBlocks(subCtx, dir)
}

// moduleImportContext strips the importer's project/import configs and attaches
// the module's own: a module resolves its OWN dang.toml, so what its import
// names refer to is up to it. The schema and Dang-module caches are left in
// place, shared by the whole build: whatever two modules' imports resolve to
// the same source gets one instance, whose types unify across them.
func moduleImportContext(ctx context.Context, dir string) (context.Context, error) {
	ctx = context.WithValue(ctx, importConfigsKey{}, []ImportConfig(nil))
	// The importer's version does not apply either: the module's version
	// depends only on its own path (see VersionForDir), except that an
	// embedder's pin carries over within the dang.toml it applies to.
	ctx = importContextVersion(ctx, dir)

	configPath := filepath.Join(dir, "dang.toml")
	if _, statErr := os.Stat(configPath); statErr == nil {
		config, err := LoadProjectConfig(configPath)
		if err != nil {
			return ctx, err
		}
		ctx = ContextWithProjectConfig(ctx, configPath, config)
		resolved, err := ResolveImportConfigs(ctx, config, dir)
		if err != nil {
			return ctx, err
		}
		if len(resolved) > 0 {
			ctx = ContextWithImportConfigs(ctx, resolved...)
		}
		return ctx, nil
	}

	// No module-level dang.toml: install an empty project config so
	// parseDirBlocks' ensureProjectImports treats the module as fully resolved
	// and does not walk UP into the importer's directory tree. (The module's
	// version does not come from this config either.)
	ctx = ContextWithProjectConfig(ctx, configPath, &ProjectConfig{})
	return ctx, nil
}

// parseStdModuleBlocks is parseModuleBlocks for a std module, read from
// stdFS: isolated from the importer like any module, with no dang.toml of its
// own, so its imports are the builtin imports and other std modules, and its
// source is the running Dang's version, whatever the importer's is or an
// embedder pins.
func parseStdModuleBlocks(ctx context.Context, dir string) (context.Context, []*FileBlock, map[string]string, error) {
	ctx = context.WithValue(ctx, importConfigsKey{}, []ImportConfig(nil))
	ctx = withoutContextVersion(ctx)
	ctx = ContextWithProjectConfig(ctx, path.Join(dir, "dang.toml"), &ProjectConfig{})
	if _, ok := ctx.Value(syntaxCacheKey{}).(*SyntaxCache); !ok {
		ctx = WithSyntaxCache(ctx, stdSyntaxCache)
	}
	ctx, blocks, _, sources, err := parseFSBlocks(ctx, stdFS, dir)
	return ctx, blocks, sources, err
}

// stdSyntaxCache keeps the parses of std module sources for the life of the
// process. The sources are embedded and never change, so every build that
// imports a std module copies its syntax instead of parsing it again: HTML's
// generated elements are most of the cost of a build that imports it.
var stdSyntaxCache = newSyntaxCache(64, 512<<20)
