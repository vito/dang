package dang

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"sync"
)

// The Dang-source prelude: stdlib pieces written in Dang itself, including
// the Path and URL scalars. The files are parsed, inferred, and evaluated exactly
// once per process, and the resulting declarations are layered between the
// Go-built Prelude and every program's own scope. Those in collections declare
// List's and Map's methods, and are read on their own (see loadCollections).
//
//go:embed prelude/*.dang prelude/collections/*.dang
var preludeFS embed.FS

var (
	preludeOnce sync.Once
	// preludeChain is Prelude with the Dang-source prelude layered on top;
	// NewPreludeTypeScope builds user scopes over it.
	preludeChain TypeScope
	// preludeModule holds the prelude's own top-level declarations.
	preludeModule *Type
	// preludeBindings are the prelude's public value bindings (constructor
	// functions and the like), bound builtin-style into every fresh value
	// scope by NewValueScope.
	preludeBindings []Keyed[Value]
	// preludeConstructors are the constructors of the prelude's types, bound
	// into every fresh value scope alongside preludeBindings.
	preludeConstructors map[*Type]Callable
	// preludeFile holds the prelude's inferred forms, which the JS backend
	// compiles like an imported module.
	preludeFile *FileBlock
	// The same frozen tree's command facts, for calls from Web apps.
	preludeProfile *appProfile
)

// PreludeModule returns the module holding the Dang-source prelude's
// top-level declarations (types via NamedTypes, value schemes via Bindings,
// docstrings via GetDocString). Read-only: the prelude is frozen after load.
func PreludeModule() *Type {
	loadPrelude()
	return preludeModule
}

// ExampleDirective returns the runnable example attached to a declaration
// via its @example directive (declared in prelude/docs.dang), per the stdlib
// convention that every public member of the Dang-source prelude documents
// itself with one. The code argument is written as a ```dang fenced template
// literal; any literal string works, but interpolation does not (the example
// must be self-contained), so non-literal arguments report ok=false.
func ExampleDirective(directives []*DirectiveApplication) (code string, ok bool) {
	for _, d := range directives {
		if d.Scope != nil || d.Name != "example" || len(d.Args) == 0 {
			continue
		}
		return literalString(d.Args[0].Value)
	}
	return "", false
}

// literalString extracts the compile-time content of a literal string node:
// a plain string or an interpolation-free template.
func literalString(node Node) (string, bool) {
	switch n := node.(type) {
	case *String:
		return strings.TrimSpace(n.Value), true
	case *Template:
		if !n.IsLiteralOnly() {
			return "", false
		}
		var b strings.Builder
		for _, p := range n.Parts {
			b.WriteString(p.Lit)
		}
		return strings.TrimSpace(b.String()), true
	}
	return "", false
}

// preludeSource returns the embedded source of a prelude file for error
// rendering, matching the "prelude/<name>.dang" filenames that prelude
// source locations carry.
func preludeSource(filename string) (string, bool) {
	if !strings.HasPrefix(filename, "prelude/") {
		return "", false
	}
	src, err := preludeFS.ReadFile(filename)
	if err != nil {
		return "", false
	}
	return string(src), true
}

// loadPrelude evaluates the embedded Dang-source prelude once. Everything it
// produces — the layered type scope, the value bindings, and any state hung
// off the declared *Types (scalar methods, new() hooks) — is frozen after
// this returns and shared process-wide, under the same never-mutate
// discipline as Prelude itself.
//
// Failures panic: the prelude is a build artifact, so a broken prelude is a
// broken interpreter, not a user error.
func loadPrelude() {
	preludeOnce.Do(func() {
		mod := NewType("prelude", ObjectKind)
		chain := &OverlayTypeScope{primary: mod, lexical: Prelude}

		entries, err := preludeFS.ReadDir("prelude")
		if err != nil {
			panic(fmt.Errorf("prelude: %w", err))
		}
		entries = slices.DeleteFunc(entries, fs.DirEntry.IsDir)

		// Parsing is nearly all of the load's time, and the files parse
		// independently, so parse them at once: the load then takes about as
		// long as the largest file's parse, not all of theirs together. Their
		// forms are joined in name order (ReadDir sorts by name) all the same.
		parsed := make([]*FileBlock, len(entries))
		errs := make([]error, len(entries))
		var wg sync.WaitGroup
		// The prelude's own code uses List's and Map's methods.
		wg.Go(loadCollections)
		for i, entry := range entries {
			wg.Go(func() {
				name := "prelude/" + entry.Name()
				src, err := preludeFS.ReadFile(name)
				if err != nil {
					errs[i] = err
					return
				}
				block, err := ParseWithRecovery(name, src, GlobalStore("filePath", name))
				if err != nil {
					errs[i] = fmt.Errorf("parsing %s: %w", name, err)
					return
				}
				parsed[i] = block.(*FileBlock)
			})
		}
		wg.Wait()
		var forms []Node
		for i, block := range parsed {
			if errs[i] != nil {
				panic(fmt.Errorf("prelude: %w", errs[i]))
			}
			forms = append(forms, block.Forms...)
		}

		// Inline: declarations must land in the chain scope itself, not a
		// clone — the whole point is that user scopes layer over them.
		fileBlock := &FileBlock{Forms: forms, Inline: true}

		// Every application sees this same prelude, evaluated once. Check
		// its implementations before freezing them, not just its signatures.
		profile := &appProfile{}
		ctx := context.WithValue(context.Background(), appProfileKey{}, profile)
		// The prelude is its own module: its `let` helpers are reachable across
		// prelude files but invisible to user code (a different module). See
		// moduleScope.
		ctx = withModuleScope(ctx, &moduleScope{label: "prelude"})
		if _, err := Infer(ctx, chain, fileBlock, true); err != nil {
			panic(fmt.Errorf("prelude: inference: %w", err))
		}

		if profile.fault != nil {
			panic(fmt.Errorf("prelude: %w", profile.fault))
		}

		// Build the value scope directly rather than via NewValueScope,
		// which would re-enter this loader.
		scope := NewObject(chain)
		addBuiltinFunctions(scope)
		if _, err := EvalNode(ctx, scope, fileBlock); err != nil {
			panic(fmt.Errorf("prelude: evaluation: %w", err))
		}

		// Snapshot the prelude's public declarations, forcing each lazy
		// binding so nothing evaluates after the freeze.
		for name := range mod.Bindings(PublicVisibility) {
			val, found, err := scope.Lookup(ctx, name)
			if err != nil {
				panic(fmt.Errorf("prelude: %s: %w", name, err))
			}
			if !found {
				continue
			}
			preludeBindings = append(preludeBindings, Keyed[Value]{Key: name, Value: val})
		}
		preludeConstructors = maps.Clone(scope.constructors)

		preludeModule = mod
		preludeChain = chain
		preludeFile = fileBlock
		preludeProfile = profile
	})
}

// PreludeFile returns the Dang-source prelude's inferred forms. Read-only,
// like PreludeModule.
func PreludeFile() *FileBlock {
	loadPrelude()
	return preludeFile
}
