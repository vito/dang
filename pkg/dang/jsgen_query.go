package dang

// Query blocks under the JS backend (see query_block.go): a block whose
// value is declared a GraphQL.Query compiles to a function building it: the
// document the checker wrote, the variables' values, each evaluated where
// its argument is written (a named fragment's scope, for a copy of one of
// its fields), and a decoder of the response made of specs, as the
// runtime's $gqMat reads them. Nothing in it waits: a host sends the query,
// and answers with the response. A mutation block compiles the same way, to
// a function building its GraphQL.Mutation.

import (
	"fmt"
	"strings"

	"github.com/vito/dang/v2/pkg/hm"
)

// queryBlock compiles a query block.
func (g *jsGen) queryBlock(fn *jsFn, sc *jsScope, b *BlockArg) string {
	bfn := g.newFn(fn, fn.file, true)
	bsc := newJSScope(sc)
	bfn.emit("return " + g.queryValue(bfn, bsc, b.query) + ";")
	return arrow(nil, bfn)
}

// queryValue compiles the Query of plan p, evaluated in fn: a query
// block's, or that of an implicit one (see implicit_query.go), a GraphQL
// expression on the web target, which is the same Query where it is
// written.
func (g *jsGen) queryValue(fn *jsFn, sc *jsScope, p *queryPlan) string {
	if m := g.opts.Queries; m != nil {
		module := ""
		if mod := fn.file.mod; mod.id != 0 {
			module = mod.name
		}
		m.add(p.operationOf(module))
	}
	// The variables' values, in order, each in its own temporary, so that
	// what one argument's compiling emits runs before the next.
	var vals []string
	for _, v := range p.vars {
		afn, asc := fn, sc
		done := func() {}
		if v.field != nil {
			afn, asc, done = g.fragmentArgs(fn, sc, v.field)
		}
		val := g.expr(afn, asc, v.node)
		done()
		t := fn.temp()
		fn.emit(t + " = " + val + ";")
		vals = append(vals, t)
	}
	shape := g.queryShapeJS(fn, sc, p, p.shape)
	// A mutation block's Mutation is built the same, under its own name:
	// what a host reads of a program to know it mutates.
	build := "$gqQuery"
	if p.mutation {
		build = "$gqMutation"
	}
	return fmt.Sprintf("%s(%s, %s, [%s], %s)",
		build, jsQuote(p.api), g.gqlConst(jsQuote(p.document)), strings.Join(vals, ", "), shape)
}

// queryShapeJS writes a shape as the runtime's $gqQuery reads it:
//
//	["root", index of the root field, [keys after it], spec, its path,
//	  [[path, type] of each field it passes, type null for a nullable one]]
//	["rec", [[key, shape], ...], floats, the type it records]
func (g *jsGen) queryShapeJS(fn *jsFn, sc *jsScope, p *queryPlan, s *queryShape) string {
	if s.kind == shapeRecord {
		var parts []string
		for i, name := range s.names {
			parts = append(parts, "["+jsQuote(name)+", "+g.queryShapeJS(fn, sc, p, s.parts[i])+"]")
		}
		shapes := g.fieldShapes(nil, s.names, func(name string) hm.Type { return memberType(s.rec, name) })
		if shapes == "" {
			shapes = "null"
		}
		return g.gqlConst("[\"rec\", [" + strings.Join(parts, ", ") + "], " + shapes + g.gqlRecords(s.rec) + "]")
	}
	var keys []string
	for _, k := range s.keys {
		keys = append(keys, jsQuote(k))
	}
	last := s.chain[len(s.chain)-1]
	named := gqlNamed(last.TypeRef)
	var spec string
	if s.sel != nil {
		spec = g.gqlSelectionSet(s.sel, p.schema, named, s.sel)
	} else {
		spec = g.gqlLeafSpec(s.node, p.schema, named)
	}
	spec = g.gqlWrapSpec(s.ref(), spec, s.typ)
	var steps []string
	for _, step := range s.steps() {
		nonNull := "null"
		if step.nonNull != "" {
			nonNull = jsQuote(step.nonNull)
		}
		steps = append(steps, "["+jsQuote(step.path)+", "+nonNull+"]")
	}
	return fmt.Sprintf("[\"root\", %d, [%s], %s, %s, [%s]]", s.root, strings.Join(keys, ", "), spec, jsQuote(s.path()), strings.Join(steps, ", "))
}
