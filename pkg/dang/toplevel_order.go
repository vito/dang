package dang

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/vito/dang/v2/pkg/hm"
)

// Top-level initialization.
//
// A module's top-level declarations (`let x = ...`, `pub x = ...`) are lazy
// fields: evaluateTopLevelForms installs them all, then walks the top level in
// source order, forcing each declaration where it is written and running each
// statement where it is written. A declaration read before its turn is forced
// on that read, wherever it happens, including inside a `{{ }}` field, whose
// fields run concurrently. Two rules make that safe without following
// function values anywhere:
//
//  1. Initializers write only locals. A declaration's initializer, including
//     the blocks and `{{ }}` fields written in it, may not write any
//     top-level binding. Named functions and methods can't either
//     (purity.go), and impure closures can't be stored (effects.go), so
//     initializers share no mutable state and forcing them concurrently
//     can't race, however they are reached.
//  2. Statement-written state stays in statements. Let W be the top-level
//     bindings some top-level statement writes (in a block written in one
//     too; `box.n = v` writes `box`). Only statement code may read W: a
//     declaration may run before the statements above it (when something
//     reads it first), and a function's, method's or type's code may run
//     while declarations are initialized, so either could see a value from
//     before the write. One exception: a declaration's
//     initializer may read a binding of W directly (not in a block argument,
//     `{{ }}` field, or function or type body written in it) when the read
//     comes before every write of the binding, all in its own file. It sees
//     the value from before the writes, as its place in the source says,
//     since initializers write no top-level binding (rule 1): a snapshot,
//     `let before = ws; ws = ws.withFoo`.
//
// Both are syntactic. W lives on the effect solver, so it spans every file of
// a directory module, and, since each REPL, literate-doc or playground entry
// is inferred with a solver of its own, one entry. Those sessions evaluate
// each entry's forms eagerly, in source order, so neither hazard arises
// there; the rules still apply, so what a session accepts, a script accepts
// too, and runs to the same values.

// topForm is the top-level form being inferred: a declaration's initializer
// (decl is its name) or a statement (decl == ""), of the module whose
// top-level frame is top.
type topForm struct {
	decl string
	top  TypeScope
	// frame is the effect frame a declaration's initializer starts in: a
	// read under no other frame is written directly in the initializer.
	frame *effFrame
}

// topOrder holds what rule 2 needs once everything is inferred: function and
// type bodies are inferred before statements.
type topOrder struct {
	// written is W: each binding some top-level statement writes, with its
	// writes, first inferred first.
	written map[effTarget][]Node
	// reads are the reads of top-level bindings outside statement code.
	reads []outsideRead
}

// outsideRead is a read (at node) of target from code other than top-level
// statements: reader names that code, kind says what it is. direct marks a
// read written directly in a declaration's initializer, which runs where
// the initializer does.
type outsideRead struct {
	target effTarget
	node   Node
	reader string
	kind   readerKind
	direct bool
}

type readerKind int

const (
	readerDecl readerKind = iota
	readerFunction
	readerType
)

type topFormKey struct{}

type writeRootKey struct{}

// withWriteRoot marks the root name of assignment target (`x` in `x = v`,
// `x.a.b += v`) as written rather than read, as far as rule 2 goes: outside
// statement code, writing a top-level binding is an error of its own (rule
// 1, or checkTopLevelWrite), so the read would only repeat it.
func withWriteRoot(ctx context.Context, target Node) context.Context {
	if sym, ok := pathRoot(target).(*Symbol); ok {
		return context.WithValue(ctx, writeRootKey{}, sym)
	}
	return ctx
}

func isWriteRoot(ctx context.Context, node Node) bool {
	root, _ := ctx.Value(writeRootKey{}).(*Symbol)
	return root != nil && Node(root) == node
}

func topOrderFrom(ctx context.Context) *topOrder {
	if s, ok := ctx.Value(effSolverKey{}).(*effectSolver); ok {
		return &s.top
	}
	return nil
}

// topFormFrom returns the top-level form being inferred. A Dang module
// imported from inside a form is compiled with the importer's ctx, under a
// top-level frame of its own: the importer's form says nothing about the
// module's code, so it is ignored there.
func topFormFrom(ctx context.Context) *topForm {
	f, _ := ctx.Value(topFormKey{}).(*topForm)
	if f == nil || f.top != topLevelFrameFrom(ctx) {
		return nil
	}
	return f
}

// topLevelEnv reports whether env is the module's top-level scope, as opposed
// to a type or statics body inferred with the same phases.
func topLevelEnv(ctx context.Context, env hm.Env) bool {
	top := topLevelFrameFrom(ctx)
	return top != nil && envFrame(env) == top
}

// withTopDecl marks ctx as inferring the initializer of top-level
// declaration form (in env).
func withTopDecl(ctx context.Context, env hm.Env, form Node) context.Context {
	field, ok := form.(*FieldDecl)
	if topOrderFrom(ctx) == nil || !ok || !topLevelEnv(ctx, env) {
		return ctx
	}
	return context.WithValue(ctx, topFormKey{}, &topForm{decl: field.Name.Name, top: topLevelFrameFrom(ctx), frame: effFrameFrom(ctx)})
}

// withTopStatement marks ctx as inferring a top-level statement (in env).
func withTopStatement(ctx context.Context, env hm.Env) context.Context {
	if topOrderFrom(ctx) == nil || !topLevelEnv(ctx, env) {
		return ctx
	}
	return context.WithValue(ctx, topFormKey{}, &topForm{top: topLevelFrameFrom(ctx)})
}

// checkInitializerWrite enforces rule 1: it reports a write (at node) of
// top-level binding target from a declaration's initializer. Function bodies
// are left to checkTopLevelWrite, which rejects their top-level writes
// everywhere.
func checkInitializerWrite(ctx context.Context, target effTarget, node Node) {
	f := topFormFrom(ctx)
	if f == nil || f.decl == "" || inFunctionBody(ctx) ||
		!isTopLevelFrame(target.frame, topLevelFrameFrom(ctx)) {
		return
	}
	_ = reportEffectError(ctx, NewInferError(fmt.Errorf(
		"cannot assign to `%s` in `%s`'s initializer: top-level declarations run lazily on first read, maybe concurrently from {{ }} fields, so an initializer may only write its own locals; move the write into a top-level statement, or build the value in a local and return it",
		target.name, f.decl), node))
}

// noteStatementWrite adds target to W when the write (at node) is statement
// code.
func noteStatementWrite(ctx context.Context, target effTarget, node Node) {
	f := topFormFrom(ctx)
	if f == nil || f.decl != "" || !isTopLevelFrame(target.frame, topLevelFrameFrom(ctx)) {
		return
	}
	o := topOrderFrom(ctx)
	if o.written == nil {
		o.written = map[effTarget][]Node{}
	}
	o.written[target] = append(o.written[target], node)
	noteSessionWrite(ctx, target.name)
}

// noteTopRead records a read (at node) of name, resolved in env, from code
// that isn't statement code: a declaration's initializer, or the body of a
// function, method, constructor or type (field defaults, statics).
func noteTopRead(ctx context.Context, env hm.Env, name string, node Node) {
	noteTopReadOf(ctx, resolveBinding(env, name), name, node)
}

// noteTopReadOf is noteTopRead for the binding of name in frame.
func noteTopReadOf(ctx context.Context, frame TypeScope, name string, node Node) {
	o := topOrderFrom(ctx)
	f := topFormFrom(ctx)
	if o == nil || (f != nil && f.decl == "") || isWriteRoot(ctx, node) {
		return
	}
	if !isTopLevelFrame(frame, topLevelFrameFrom(ctx)) {
		return
	}
	r := outsideRead{target: effTarget{frame: frame, name: name}, node: node}
	if f != nil && !inFunctionBody(ctx) {
		r.reader, r.kind = f.decl, readerDecl
		r.direct = effFrameFrom(ctx) == f.frame
	} else {
		r.reader, r.kind = "this code", readerFunction
		for fr := effFrameFrom(ctx); fr != nil; fr = fr.parent {
			if fr.field || fr.block {
				continue
			}
			r.reader = fr.eff.name
			if fr.typeBody {
				r.kind = readerType
			}
			break
		}
	}
	o.reads = append(o.reads, r)
}

// check enforces rule 2: it reports reads of W outside statement code, once
// per reader and binding, but for a declaration's direct reads before every
// write.
func (o *topOrder) check(errs *effErrors) {
	if len(o.written) == 0 {
		return
	}
	seen := map[string]bool{}
	for _, r := range o.reads {
		writes, ok := o.written[r.target]
		if !ok {
			continue
		}
		w := writes[0]
		if r.direct {
			w = firstWriteNotAfter(r.node, writes)
			if w == nil {
				continue
			}
		}
		key := fmt.Sprintf("%d:%s:%s", r.kind, r.reader, r.target.name)
		if seen[key] {
			continue
		}
		seen[key] = true
		errs.add(r.node, outsideReadMessage(r, w))
	}
}

// firstWriteNotAfter returns the first of writes that doesn't come after
// read in read's file, or nil when they all do.
func firstWriteNotAfter(read Node, writes []Node) Node {
	rl := read.GetSourceLocation()
	for _, w := range writes {
		wl := w.GetSourceLocation()
		if rl == nil || wl == nil || wl.Filename != rl.Filename ||
			wl.Line < rl.Line || (wl.Line == rl.Line && wl.Column <= rl.Column) {
			return w
		}
	}
	return nil
}

func outsideReadMessage(r outsideRead, write Node) string {
	name := r.target.name
	at := writeSite(r.node, write)
	switch r.kind {
	case readerDecl:
		return fmt.Sprintf(
			"`%s`'s initializer reads `%s`, which a top-level statement writes (%s), but a top-level declaration may run before the statements above it, wherever something reads it first, so it could see the value from before the write; read `%s` in a top-level statement instead, or compute it in a declaration rather than writing it from statements",
			r.reader, name, at, name)
	case readerType:
		return fmt.Sprintf(
			"the body of `%s` reads `%s`, which a top-level statement writes (%s), but field defaults may run while top-level declarations are initialized, before that statement, so they could see the value from before the write; pass `%s` in as an argument instead",
			r.reader, name, at, name)
	default:
		return fmt.Sprintf(
			"`%s` reads `%s`, which a top-level statement writes (%s), but functions may be called while top-level declarations are initialized, before that statement, so it could see the value from before the write; pass `%s` as an argument instead",
			r.reader, name, at, name)
	}
}

// writeSite locates write for a message about read: its line, and its file
// when that differs.
func writeSite(read, write Node) string {
	wl := write.GetSourceLocation()
	if wl == nil {
		return "elsewhere"
	}
	if rl := read.GetSourceLocation(); rl != nil && wl.Filename != "" && rl.Filename != wl.Filename {
		return fmt.Sprintf("%s:%d", filepath.Base(wl.Filename), wl.Line)
	}
	return fmt.Sprintf("line %d", wl.Line)
}
