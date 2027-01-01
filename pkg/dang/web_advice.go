package dang

import (
	"context"
	"fmt"
	"path/filepath"
)

// What a web-target refusal advises depends on where it is. GraphQL.run and
// GraphQL.send, a query or a mutation used as its data, and one whose value
// goes nowhere are all refused because a host sends the requests there, and
// the fix differs:
//
//   - in a file that imports Web, emit it with Web's fetch or send, as the
//     component's host performs commands;
//   - in a file that doesn't (a library for web apps, a helper beside the
//     app), Web's functions aren't in scope, and what the code can do is
//     return the query or pass it on, for a host to send; an aside says
//     where fetch and send come from, for a component that hasn't imported
//     Web yet;
//   - in a script that a web app's dang.toml governs, the web target is the
//     surprise: the script wants a dang.toml of its own, or to be checked as
//     a script.

// webAdvice is the case a web-target refusal is in. The zero value is the
// general one, a file without Web.
type webAdvice struct {
	// web is set in a file that imports Web.
	web bool
	// config, for a script under a web app's dang.toml, is that dang.toml,
	// relative to the script.
	config string
}

// adviceAt is the case of a refusal at loc, in the build bt pins: nil for
// none, which is the general case.
func (bt *buildTarget) adviceAt(loc *SourceLocation) webAdvice {
	if bt == nil || loc == nil {
		return webAdvice{}
	}
	bt.mu.Lock()
	defer bt.mu.Unlock()
	if bt.script != "" && loc.Filename == bt.script {
		return webAdvice{config: bt.scriptConfig}
	}
	return webAdvice{web: bt.webImporters[loc.Filename]}
}

// buildTargetOf is the build ctx is under, or nil.
func buildTargetOf(ctx context.Context) *buildTarget {
	bt, _ := ctx.Value(buildTargetKey{}).(*buildTarget)
	return bt
}

// adviceFor is the case of a refusal of n, in the build under ctx.
func adviceFor(ctx context.Context, n SourceLocatable) webAdvice {
	if n == nil || isNilNode(n) {
		return webAdvice{}
	}
	return buildTargetOf(ctx).adviceAt(n.GetSourceLocation())
}

// noteWebImport notes that the file of imp, an import of std Web, imports
// Web: its refusals name Web's fetch and send.
func noteWebImport(ctx context.Context, imp *ImportDecl) {
	bt := buildTargetOf(ctx)
	if bt == nil || imp.Loc == nil || imp.Loc.Filename == "" {
		return
	}
	bt.mu.Lock()
	defer bt.mu.Unlock()
	if bt.webImporters == nil {
		bt.webImporters = map[string]bool{}
	}
	bt.webImporters[imp.Loc.Filename] = true
}

// importsWeb reports whether imp, inferred, imports std Web.
func importsWeb(imp *ImportDecl) bool {
	m := imp.dangMod
	return m != nil && m.std && m.dir == "std/web"
}

// noteScript notes that the build under ctx runs or checks file as a
// script, when the web target is what a dang.toml in a directory above it
// declares: not a host's, nor a check's choice. A file of a module the
// dang.toml governs is no script: one beside it, the app's own, or one in a
// directory it imports by path, a library of the app's.
func noteScript(ctx context.Context, file string) {
	bt := buildTargetOf(ctx)
	if bt == nil || bt.target != TargetWeb || bt.declared != TargetWeb || bt.configPath == "" {
		return
	}
	if _, given := ctx.Value(hostTargetKey{}).(hostTarget); given {
		return
	}
	dir, err := filepath.Abs(filepath.Dir(file))
	if err != nil {
		return
	}
	config, err := filepath.Abs(bt.configPath)
	if err != nil || filepath.Dir(config) == dir {
		return
	}
	if cfg, err := LoadProjectConfig(config); err == nil {
		for _, imp := range cfg.Imports {
			if imp == nil || imp.Path == "" {
				continue
			}
			path := imp.Path
			if !filepath.IsAbs(path) {
				path = filepath.Join(filepath.Dir(config), path)
			}
			if filepath.Clean(path) == dir {
				return
			}
		}
	}
	rel, err := filepath.Rel(dir, config)
	if err != nil {
		rel = bt.configPath
	}
	bt.mu.Lock()
	defer bt.mu.Unlock()
	bt.script, bt.scriptConfig = file, filepath.ToSlash(rel)
}

// asScript is what a script under a web app's dang.toml is told: why it is
// checked for the web target, where what describes, and how to run it as
// a script instead.
func (a webAdvice) asScript(what string) string {
	return fmt.Sprintf("this script is checked for the web target, which %s declares, where %s: to run it as a script, give it a directory with a dang.toml of its own, or check it as one with `dang check --target script`", a.config, what)
}

// errGraphQLOnWeb is GraphQL.run or GraphQL.send, named name, on the web
// target, where a host sends the queries and mutations, advised as a says;
// nil for another member of GraphQL.
func errGraphQLOnWeb(name string, a webAdvice) error {
	var what, ops, web string
	switch name {
	case "run":
		what, ops = "query", "queries"
		web = "Emit it with Web's fetch (a mutation with Web's send) and handle both outcomes: `emit fetch(q).attempt(onSuccess: ..., onError: ...)`"
	case "send":
		what, ops = "mutation", "mutations"
		web = "Emit it with Web's send and handle both outcomes: `emit send(m).attempt(onSuccess: ..., onError: ...)`"
	default:
		return nil
	}
	why := fmt.Sprintf("GraphQL.%s is unavailable on the web target: it sends a %s from where the program runs and waits for the response", name, what)
	switch {
	case a.config != "":
		return fmt.Errorf("%s, and %s", why, a.asScript("a host sends the "+ops))
	case a.web:
		return fmt.Errorf("%s, and here a host sends the %s. %s", why, ops, web)
	}
	perform := "fetch"
	if name == "send" {
		perform = "send"
	}
	return fmt.Errorf("%s, and here a host sends the %s. Return the %s, or pass it on, for the host to send%s", why, ops, what, webAside(perform))
}

// webAside is what a file without Web is told of Web's fetch or send,
// perform: not that they are in scope, but where they come from, for a
// component that hasn't imported Web yet.
func webAside(perform string) string {
	return fmt.Sprintf(" (a web app imports Web and emits `%s(...).result { r => ... }`)", perform)
}
