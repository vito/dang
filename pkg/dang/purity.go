package dang

import (
	"context"
	"fmt"

	"github.com/vito/dang/v2/pkg/hm"
)

// Top-level bindings are immutable once initialized: no function, method,
// new(), type body, or closure inside one may write one. That makes every
// named function and method free of shared-state effects (their own `self`
// writes are forks), which is what lets closure purity (and the `{{ }}`
// check) stay lexical.
//
// Top-level script code — top-level statements, and the blocks lexically
// inside them outside any function, method, or type body — may still reassign
// top-level bindings while the module initializes, e.g.
// `let total = 0; xs.each { x => total += x }`. A REPL prompt is script code
// too, so reassigning at the prompt keeps working. (Declarations'
// initializers may not: see toplevel_order.go.)

type topLevelFrameKey struct{}

type functionBodyKey struct{}

// withFunctionBody marks ctx as inferring the body of a named function,
// method, constructor, or type body, as opposed to top-level script code.
func withFunctionBody(ctx context.Context) context.Context {
	return context.WithValue(ctx, functionBodyKey{}, true)
}

func inFunctionBody(ctx context.Context) bool {
	in, _ := ctx.Value(functionBodyKey{}).(bool)
	return in
}

// withTopLevelFrame records the frame top-level declarations of the module
// (or REPL session) being inferred land in.
func withTopLevelFrame(ctx context.Context, env hm.Env) context.Context {
	frame := envFrame(env)
	if frame == nil {
		return ctx
	}
	return context.WithValue(ctx, topLevelFrameKey{}, frame)
}

func topLevelFrameFrom(ctx context.Context) TypeScope {
	f, _ := ctx.Value(topLevelFrameKey{}).(TypeScope)
	return f
}

// isTopLevelFrame reports whether frame is the top-level frame top or one it
// extends: a session fork (a literate failure snippet) or a file's clone of
// its module scope still sees the outer top-level bindings as top-level.
func isTopLevelFrame(frame, top TypeScope) bool {
	if frame == nil {
		return false
	}
	for cur := top; cur != nil; {
		if cur == frame {
			return true
		}
		t, ok := cur.(*Type)
		if !ok || t.Parent == nil {
			return false
		}
		cur = t.Parent
	}
	return false
}

// envFrame returns the frame new bindings in env are added to.
func envFrame(env hm.Env) TypeScope {
	switch e := env.(type) {
	case *OverlayTypeScope:
		return envFrame(e.primary)
	case *Type:
		return e
	}
	return nil
}

// resolveBinding returns the declaration frame, or nil for a non-Dang binding.
func resolveBinding(env hm.Env, name string) TypeScope {
	_, _, frame := lookupBinding(env, name)
	return frame
}

// assignmentRoot returns the binding an assignment rebinds: the root symbol of
// `x = v` / `x.a.b = v` (name), or isSelf for `self.a.b = v`. first is the
// first field on a path, for messages. ok is false for unsupported targets.
func assignmentRoot(target Node) (name string, isSelf bool, first string, ok bool) {
	switch t := target.(type) {
	case *Symbol:
		return t.Name, false, "", true
	case *Select, *Index:
		var node Node = t
		for {
			parent, isLink := pathParent(node)
			if !isLink {
				break
			}
			first = ""
			if sel, isSel := pathLink(node).(*Select); isSel {
				first = sel.Field.Name
			}
			node = parent
		}
		switch root := pathLink(node).(type) {
		case *Symbol:
			return root.Name, false, first, true
		case *SelfKeyword:
			return "", true, first, true
		}
	}
	return "", false, "", false
}

// checkTopLevelWrite rejects an assignment whose root is a top-level binding.
func checkTopLevelWrite(ctx context.Context, env hm.Env, r *Reassignment) error {
	top := topLevelFrameFrom(ctx)
	if top == nil {
		return nil
	}
	name, isSelf, _, ok := assignmentRoot(r.Target)
	if !ok || isSelf {
		return nil
	}
	frame := resolveBinding(env, name)
	module := isTopLevelFrame(frame, top)
	if p := profileOf(ctx); p != nil && frame != nil {
		origin, _ := frame.LocalValueOrigin(name)
		// Only an unqualified destination in the block's binding plan
		// has its own cell per activation. File imports can alias the
		// original module binding in JS.
		sharedImport := origin.Kind == BindingOriginImport
		if imp := blockImportDecl(frame); imp != nil {
			root, _ := pathRoot(r.Target).(*Symbol)
			binding, copied := imp.blockBindings[name]
			if copied && root != nil && root.local == imp && root.slot() == binding.slot {
				sharedImport = false
			}
		}
		if module || sharedImport || frame == Prelude || frame == preludeModule {
			p.refuse(r, "cannot reassign module binding %s; keep changing data in the model", name)
		}
	}
	if !module || !inFunctionBody(ctx) {
		return nil
	}
	return NewInferError(
		fmt.Errorf("cannot assign to `%s`: top-level bindings are immutable once initialized; use a local `let`, a field, or return the new value", name),
		r,
	)
}

// checkStaticWrite rejects an assignment through a static member
// (`Counter.count = 5`, `Counter.cfg.x = 1`). Statics are type-level state,
// initialized once like top-level bindings, and immutable afterwards from
// everywhere — script code included, since the type name is not an object to
// copy-on-write. Inside a static method, writes to its own `self` fields stay
// in that call's fork, exactly like an instance method's, so they are pure.
func checkStaticWrite(r *Reassignment) error {
	switch r.Target.(type) {
	case *Select, *Index:
	default:
		return nil
	}
	for node := Node(r.Target); ; {
		if sel, ok := pathLink(node).(*Select); ok && sel.staticOwner != nil {
			return NewInferError(
				fmt.Errorf("cannot assign to `%s.%s`: static members are immutable once initialized; a static method's writes to `self` stay in that call's copy",
					sel.staticOwner.Named, sel.Field.Name),
				r,
			)
		}
		parent, ok := pathParent(node)
		if !ok {
			return nil
		}
		node = parent
	}
}

// pathLink looks through a non-null assertion on a link of a write path:
// `a.b!.c = v` writes through `a.b`, raising if it is null.
func pathLink(node Node) Node {
	for {
		nn, ok := node.(*NonNullAssert)
		if !ok {
			return node
		}
		node = nn.Expr
	}
}

// pathParent returns what a link of a write path is read from: the receiver
// of a field (`a.b`) or of an element (`a[i]`), looking through `!`. ok is
// false past the path's links, at its root.
func pathParent(node Node) (Node, bool) {
	switch n := pathLink(node).(type) {
	case *Select:
		return n.Receiver, true
	case *Index:
		return n.Receiver, true
	}
	return nil, false
}

// pathRoot returns the root of a write path (`a` in `a.b[i].c`), looking
// through `!`.
func pathRoot(target Node) Node {
	node := target
	for {
		parent, ok := pathParent(node)
		if !ok {
			return pathLink(node)
		}
		node = parent
	}
}
