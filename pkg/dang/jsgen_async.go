package dang

// @async code under the JS backend: functions, members and blocks that may
// wait for I/O compile to async JS functions, and the code calling them
// awaits them. GraphQL runs only there (see jsgen_graphql.go). What isn't
// @async can't call @async code: a host calls it, waiting for its promise.

// isAsyncDirective reports whether d applies the prelude's @async. A block
// parameter's directives aren't inferred, so one there is taken by name.
func isAsyncDirective(d *DirectiveApplication) bool {
	if d.Scope != nil || d.Name != "async" {
		return false
	}
	return d.Decl() == nil || isPreludeJSDirective(d.Decl())
}

// hasAsync reports whether a declaration's directives make it @async.
func hasAsync(dirs []*DirectiveApplication) bool {
	for _, d := range dirs {
		if isAsyncDirective(d) {
			return true
		}
	}
	return false
}

// awaitCall awaits call, a call of @async code named what, in @async code,
// and refuses it elsewhere.
func (g *jsGen) awaitCall(fn *jsFn, n SourceLocatable, what, call string) string {
	if !fn.async {
		return g.failAt(n, "%s is @async: under the JS backend only @async code calls it (a host calls the rest, waiting for it)", what)
	}
	return "(await " + call + ")"
}

// asyncFn is the JS keyword prefix of a function: "async " for @async code.
func asyncFn(fn *jsFn) string {
	if fn.async {
		return "async "
	}
	return ""
}

// asyncBlock reports whether the block a call passes is for an @async block
// parameter, which makes it @async code.
func (g *jsGen) asyncBlock(fn *jsFn, sc *jsScope, c *FunCall) bool {
	if c.BlockArg == nil {
		return false
	}
	fd := g.calleeDecl(fn, sc, c)
	return fd != nil && fd.BlockParam != nil && hasAsync(fd.BlockParam.Directives)
}

// calleeDecl finds the declaration a call calls, when it is a function or
// method the program declares.
func (g *jsGen) calleeDecl(fn *jsFn, sc *jsScope, c *FunCall) *FunDecl {
	switch f := unwrapGrouped(c.Fun).(type) {
	case *Symbol:
		if f.enumValue != nil {
			return nil
		}
		ref := g.resolve(fn, sc, f.Name)
		switch ref.kind {
		case refMember:
			return ref.class.methods[ref.member]
		case refTop:
			if fdecl, ok := ref.decl.node.(*FieldDecl); ok {
				return fdecl.funDecl()
			}
		}
	case *Select:
		if f.staticOwner != nil {
			if st := g.staticsOf(f.staticOwner); st != nil {
				return st.class.methods[f.Field.Name]
			}
			return nil
		}
		if ns, enum := g.namespaceOf(fn, sc, f.Receiver); ns != nil && enum == nil {
			if d, ok := ns.decls[f.Field.Name]; ok {
				if fdecl, ok := d.node.(*FieldDecl); ok {
					return fdecl.funDecl()
				}
			}
			return nil
		}
		if cls, ok := g.classForType(f.Receiver.GetInferredType()); ok && cls != nil && !cls.scalar {
			return cls.methods[f.Field.Name]
		}
	}
	return nil
}

// topAsync reports whether a top-level declaration is an @async function.
func topAsync(d *jsDecl) bool {
	if d.kind != jsDeclFunc {
		return false
	}
	f, ok := d.node.(*FieldDecl)
	if !ok {
		return false
	}
	fd := f.funDecl()
	return fd != nil && (hasAsync(fd.Directives) || hasAsync(f.Directives))
}
