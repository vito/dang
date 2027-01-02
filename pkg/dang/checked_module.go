package dang

// What a web app's host asks of the module it is to run, once it is checked:
// that it defines an app to run, and what GraphQL it and the modules it
// imports describe. Both come from the checked program, not from the
// JavaScript it compiles to, so every host, compiled or interpreted, gets one
// answer.

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/vito/dang/v2/pkg/hm"
	"github.com/vito/dang/v2/pkg/querybuilder"
)

// CheckedModule is a type-checked program: a directory module or a script,
// and through its imports, the native Dang modules it is made of. LoadDir
// gives one (Module.Checked), and CompileJS (JSOptions.Checked).
type CheckedModule struct {
	types   TypeScope
	files   []*FileBlock
	sources map[string]string
	// host is set once the program's host commands are bound (see
	// BindHostCommands).
	host *hostBindings
}

// Checked is the module as it was type-checked.
func (m *Module) Checked() *CheckedModule {
	return &CheckedModule{types: m.TypeEnv, files: m.Files, sources: m.sources}
}

// ErrNoWebApp is a module declaring no `app` (see CheckWebApp).
var ErrNoWebApp = errors.New("the module doesn't define app")

// CheckWebApp checks that the module declares `app`, public or private, a
// value of std Web's Runtime: what a web app's host runs. It returns
// ErrNoWebApp if there is no `app`, or an error at the declaration of one
// that a host can't run. A host using LoadDir must set the web target
// before inference and pass this check in LoadOptions.Checked. An ordinary
// module cannot be upgraded to a checked application after the fact.
func (m *CheckedModule) CheckWebApp() error {
	scheme, ok := m.types.LocalSchemeOf("app")
	if !ok {
		return ErrNoWebApp
	}
	t, _ := scheme.Type()
	inner, nonNull := t, false
	if nn, ok := t.(hm.NonNullType); ok {
		inner, nonNull = nn.Type, true
	}
	const makeOne = "make it with Web's start, `let app = start(App)`"
	runtime, _ := inner.(*Type)
	_, function := inner.(*hm.FunctionType)
	switch {
	case function:
		return m.appError("`app` is a function: a web app's host runs one value, the Runtime that Web's start makes, `let app = start(App)`")
	case runtime == nil || !isStdWebType(runtime, "Runtime"):
		return m.appError("`app` is of type %s, not a Runtime of the Web module, which is what a web app's host runs: %s", t, makeOne)
	case !nonNull:
		return m.appError("`app` may be null, being of type %s: a web app's host needs a Runtime to run: %s", t, makeOne)
	}
	if !checkedApp(m.files) {
		return m.appError("app wasn't checked as a Web application: load its directory with ContextWithTarget(ctx, TargetWeb) before evaluation")
	}
	return m.checkSubscriptions()
}

// A web host would silently ignore Sub lists on a plain Component. Diagnose
// just that combination, not unrelated uses of the name subscriptions.
func (m *CheckedModule) checkSubscriptions() error {
	var err error
	seen := map[*dangModule]bool{}
	var visit func(Node) bool
	visit = func(n Node) bool {
		if err != nil {
			return false
		}
		switch d := n.(type) {
		case *ImportDecl:
			if mod := d.dangMod; mod != nil && !mod.std && !seen[mod] {
				seen[mod] = true
				for _, file := range mod.blocks {
					file.Walk(visit)
				}
			}
		case *ObjectDecl:
			if t := d.Inferred; t != nil && ignoredSubscriptions(t) {
				err = withSourceText(ConvertInferError(NewInferError(fmt.Errorf(
					"%s.subscriptions would be ignored: implement Web's Subscribing instead of Component", t.Named), d)), m.sources)
			}
		}
		return true
	}
	for _, file := range m.files {
		file.Walk(visit)
	}
	return err
}

func ignoredSubscriptions(t *Type) bool {
	scheme, ok := t.SchemeOf("subscriptions")
	if !ok {
		return false
	}
	field, _ := scheme.Type()
	if fn := fnTypeOf(field); fn != nil {
		// Like interface conformance, allow extra parameters and a block
		// if the caller can omit them all.
		if fn.Block() != nil && !fn.BlockOptional() {
			return false
		}
		if args, ok := fn.Arg().(*RecordType); ok {
			for _, arg := range args.Fields {
				if requiredCallArgument(args, arg) {
					return false
				}
			}
		}
		field = fn.ReturnType()
	}
	elem, ok := ListElem(field)
	if !ok {
		return false
	}
	sub, ok := unwrapNonNull(elem).(*Type)
	if !ok || !isStdWebType(sub, "Sub") {
		return false
	}
	component := false
	seen := map[*Type]bool{}
	for supers := t.interfaceSupers(); len(supers) > 0; {
		s := supers[0].Origin()
		supers = supers[1:]
		if seen[s] {
			continue
		}
		seen[s] = true
		if isStdWebType(s, "Subscribing") {
			return false
		}
		component = component || isStdWebType(s, "Component")
		supers = append(supers, s.interfaceSupers()...)
	}
	return component
}

// appError is an error at the declaration of `app`.
func (m *CheckedModule) appError(format string, args ...any) error {
	err := fmt.Errorf(format, args...)
	for _, file := range m.files {
		for _, form := range file.Forms {
			decl, ok := form.(*FieldDecl)
			if !ok || decl.Name == nil || decl.Name.Name != "app" {
				continue
			}
			located := &InferError{Inner: err, Location: decl.GetSourceLocation(), Node: decl}
			return withSourceText(ConvertInferError(located), m.sources)
		}
	}
	return err
}

// isStdWebType reports whether t is an instance of the type name of the std
// module Web.
func isStdWebType(t *Type, name string) bool {
	o := t.Origin()
	m := o.homeModule
	return o.Named == name && m != nil && m.dang != nil && m.dang.std && m.dang.dir == "std/web"
}

// GraphQLOperation is a query block or a mutation block of a program, or on the
// web target a GraphQL expression, which is one (see implicit_query.go): a
// GraphQL request it describes, for its host to send.
type GraphQLOperation struct {
	// Module is the native Dang module it is written in, by the name it is
	// first imported as, or "" for the program itself.
	Module string
	// Import is the GraphQL import it selects from, in that module.
	Import string
	// Document is the request's document, which its arguments, variables,
	// don't change.
	Document string
	Mutation bool
}

// Operations are the queries and mutations described in the program and in the
// native modules it imports, directly or not, in blocks or, on the web target,
// as GraphQL expressions, whether or not anything calls them: a module's
// top-level code may, or a function a host's event ends up in, which nothing
// here can rule out. A GraphQL import that nothing selects from is in none of
// them.
func (m *CheckedModule) Operations() []GraphQLOperation {
	var ops []GraphQLOperation
	seen := map[GraphQLOperation]bool{}
	visited := map[*dangModule]bool{}
	add := func(module string, plan *queryPlan) {
		if plan == nil {
			return
		}
		op := plan.operationOf(module)
		if !seen[op] {
			seen[op] = true
			ops = append(ops, op)
		}
	}
	var visit func(module string, files []*FileBlock)
	visit = func(module string, files []*FileBlock) {
		for _, file := range files {
			file.Walk(func(n Node) bool {
				switch n := n.(type) {
				case *ImportDecl:
					if n.dangMod != nil && !visited[n.dangMod] {
						visited[n.dangMod] = true
						visit(n.Name.Name, n.dangMod.blocks)
					}
				case *BlockArg:
					add(module, n.query)
				default:
					add(module, implicitPlanOf(n))
				}
				return true
			})
		}
	}
	visit("", m.files)
	return ops
}

// operationOf is the operation p describes, in module.
func (p *queryPlan) operationOf(module string) GraphQLOperation {
	return GraphQLOperation{Module: module, Import: p.api, Document: p.document, Mutation: p.mutation}
}

// GraphQLRuns is where the program runs GraphQL itself, rather than describing
// it in a query block or a mutation block: a selection from an import or a
// GraphQL object, GraphQL.run and GraphQL.send. Each is found once, in the
// order met.
//
// It is what the JS backend refuses to compile for that reason, so a host that
// interprets the program can refuse the same: anything in the module itself,
// and what it reaches of the modules it imports.
func (m *CheckedModule) GraphQLRuns() []*SourceLocation {
	g := newJSGen(JSOptions{})
	_, _ = g.program(m.files)
	var locs []*SourceLocation
	for _, n := range g.gqlRuns {
		loc := n.GetSourceLocation()
		if loc != nil && !slices.ContainsFunc(locs, func(l *SourceLocation) bool { return *l == *loc }) {
			locs = append(locs, loc)
		}
	}
	return locs
}

// ContextRefusingGraphQL returns ctx for running code that may not send
// GraphQL requests: where it would send one, reason is raised instead. A web
// app's host, which sends the app's GraphQL for it, evaluates the app under it.
// Reading an import's schema isn't refused.
func ContextRefusingGraphQL(ctx context.Context, reason error) context.Context {
	return querybuilder.ContextRefusing(ctx, reason)
}
