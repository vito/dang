package dang

import (
	"context"
	"fmt"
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
// build runs. It is known before anything is inferred (see pinTarget).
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
	// dang.toml declares (see ContextWithTarget).
	host bool

	// declared is what the root module's dang.toml declares, and configPath
	// that file: empty when none governs the module.
	declared   Target
	configPath string
}

type buildTargetKey struct{}
type hostTargetKey struct{}

// ContextWithTarget makes target the target of the builds under ctx,
// whatever their root module's dang.toml declares: a host that can only run
// a module one way says so (dang serve and dang build --target web|js build
// for the web).
func ContextWithTarget(ctx context.Context, target Target) context.Context {
	return context.WithValue(ctx, hostTargetKey{}, target)
}

// TargetOf returns the target a build under ctx has: the one pinned for a
// build in progress, else a host's (ContextWithTarget), else what the
// project config in ctx declares.
func TargetOf(ctx context.Context) Target {
	if bt, ok := ctx.Value(buildTargetKey{}).(*buildTarget); ok {
		return bt.target
	}
	if t, ok := ctx.Value(hostTargetKey{}).(Target); ok {
		return t
	}
	if _, cfg := projectConfigFromContext(ctx); cfg != nil {
		return cfg.Target
	}
	return ""
}

// pinTarget pins the target of the build ctx starts, unless one is pinned
// already: by the root module, whose imports are inferred under ctx too, so
// under its target. The target is the host's (ContextWithTarget), or else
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
	if t, ok := ctx.Value(hostTargetKey{}).(Target); ok {
		bt.target, bt.host = t, true
	}
	return context.WithValue(ctx, buildTargetKey{}, bt)
}
