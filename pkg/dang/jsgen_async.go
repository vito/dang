package dang

// @async code under the JS backend: functions, members and blocks that may
// wait for I/O compile to async JS functions, and the code calling them
// awaits them. GraphQL runs only there (see jsgen_graphql.go). What isn't
// @async can't call @async code: a host calls it, waiting for its promise.

// isAsyncDirective reports whether d, once inferred, applies the prelude's
// @async, rather than one a program declares itself.
func isAsyncDirective(d *DirectiveApplication) bool {
	return d.Scope == nil && d.Name == "async" && isPreludeJSDirective(d.Decl())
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

// asyncRef checks a reference to @async code that isn't called: it may
// only be stored where it stays known as @async, an @async member or a
// local (see storeAsync), since a call through anything else wouldn't wait
// for it.
func (g *jsGen) asyncRef(n SourceLocatable, what, js string) string {
	if !g.asyncRefOK {
		return g.failAt(n, "%s is @async: under the JS backend it can only be called, or stored in an @async member or a local", what)
	}
	return js
}

// storeAsync compiles value for a place that keeps @async code known as
// such: references to @async code are allowed there.
func (g *jsGen) storeAsync(fn *jsFn, sc *jsScope, value Node) string {
	saved := g.asyncRefOK
	g.asyncRefOK = true
	defer func() { g.asyncRefOK = saved }()
	return g.expr(fn, sc, value)
}

// assignsAsyncMember reports whether an assignment's target is an @async
// member: `c.run = &q`, or a bare `run = &q` in a method.
func (g *jsGen) assignsAsyncMember(fn *jsFn, sc *jsScope, target Node) bool {
	switch t := unwrapGrouped(target).(type) {
	case *Select:
		if cls, ok := g.classForType(t.Receiver.GetInferredType()); ok && cls != nil {
			return cls.asyncs[t.Field.Name]
		}
		if _, ok := unwrapGrouped(t.Receiver).(*SelfKeyword); ok {
			if c := classBoundary(sc); c != nil {
				return c.asyncs[t.Field.Name]
			}
		}
	case *Symbol:
		if r := g.resolve(fn, sc, t.Name); r.kind == refMember {
			return r.class.asyncs[r.member]
		}
	}
	return false
}

// isAsyncRef reports whether n refers to @async code without calling it.
func (g *jsGen) isAsyncRef(fn *jsFn, sc *jsScope, n Node) bool {
	ref, ok := unwrapGrouped(n).(*FunctionRef)
	if !ok {
		return false
	}
	switch e := unwrapGrouped(ref.Expr).(type) {
	case *Symbol:
		r := g.resolve(fn, sc, e.Name)
		switch r.kind {
		case refLocal:
			return r.v.async
		case refMember:
			return r.class.asyncs[r.member]
		case refTop:
			return topAsync(r.decl)
		}
	case *Select:
		if cls, ok := g.classForType(e.Receiver.GetInferredType()); ok && cls != nil {
			return cls.asyncs[e.Field.Name]
		}
	}
	return false
}

// checkAsyncImpl refuses an @async member implementing an interface's: a
// call through the interface wouldn't wait for it.
func (g *jsGen) checkAsyncImpl(c *jsClass, name string) {
	if c.od == nil || c.od.Inferred == nil {
		return
	}
	for _, st := range c.od.Inferred.Supertypes() {
		if it, ok := st.(*Type); ok && it.Kind == InterfaceKind {
			if _, found := it.SchemeOf(name); found {
				g.failAt(c.od, "%s.%s is @async, so under the JS backend it can't implement %s's %s: a call through the interface wouldn't wait for it", c.od.Name.Name, name, it.Named, name)
			}
		}
	}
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
