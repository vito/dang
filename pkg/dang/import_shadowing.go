package dang

import "context"

// Local declarations shadow unqualified imports.
//
// An unqualified import installs its names into the frame the import is in,
// which, in a single-file module, is the same frame the module's own
// declarations go in. Hoisting can register a declaration before the import is
// inferred, while evaluation binds the import before any declaration, so
// whichever came first used to win, differently in the checker and at
// runtime. Phased inference and evaluation instead tell the import which
// names the forms beside it declare, and it leaves them alone: the local
// declaration always wins, in both. Sequential blocks give each import
// just the declarations up to that point: a later declaration shadows
// the import from there on, not before.

type localDeclsKey struct{}

// withLocalDecls records the names forms declare, for imports among them.
// Forms without an import leave ctx alone: nothing there consults it.
func withLocalDecls(ctx context.Context, forms []Node) context.Context {
	hasImport := false
	for _, form := range forms {
		if _, isImport := form.(*ImportDecl); isImport {
			hasImport = true
			break
		}
	}
	if !hasImport {
		return ctx
	}
	names := map[string]bool{}
	for _, form := range forms {
		if _, isImport := form.(*ImportDecl); isImport {
			continue
		}
		for _, name := range form.DeclaredSymbols() {
			names[name] = true
		}
	}
	return context.WithValue(ctx, localDeclsKey{}, func(name string) bool { return names[name] })
}

// blockImportDecl identifies a sequential import's own frame, not a
// module or type body into which imports were installed.
func blockImportDecl(scope TypeScope) *ImportDecl {
	if frame, ok := envFrame(scope).(*Type); ok {
		imp, _ := frame.local.(*ImportDecl)
		return imp
	}
	return nil
}

// A repeated import in one block already introduced its unqualified
// bindings. Don't replace their cells (which may have been written) with
// another copy of the module's exports. A nested block starts afresh.
func withBlockImport(ctx context.Context, forms []Node, i int) context.Context {
	name := forms[i].(*ImportDecl).Name.Name
	for _, form := range forms[:i] {
		if prev, ok := form.(*ImportDecl); ok && prev.Name.Name == name {
			return context.WithValue(ctx, localDeclsKey{}, func(string) bool { return true })
		}
	}
	return withLocalDecls(ctx, forms[:i+1])
}

// locallyDeclared reports which unqualified names the import must skip.
func locallyDeclared(ctx context.Context) func(string) bool {
	if skip, ok := ctx.Value(localDeclsKey{}).(func(string) bool); ok {
		return skip
	}
	return func(string) bool { return false }
}
