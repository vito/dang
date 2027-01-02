package dang

// A JavaScript backend for Dang: compiles a type-checked module (a directory
// or a single script) and the native Dang modules it imports to one JS file,
// with the runtime prelude in js/runtime.js.
//
// The generator works from the inferred AST: hm types are on the nodes, bare
// enum values, local bindings and type patterns record what they resolved
// to, and auto-calls are decided. The generator keeps a compile-time scope
// chain mapping these bindings to JS expressions (see jsScope).

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/vito/dang/v2/pkg/hm"
	"github.com/vito/dang/v2/pkg/introspection"
)

//go:embed js/runtime.js
var appRuntime string

//go:embed js/script.js
var scriptBuiltins string

var jsRuntime string

func init() {
	// The regexp translation ($reTranslate) takes the \p names Go's regexp
	// does: the Unicode categories, scripts and category aliases of this Go.
	names, _ := json.Marshal(map[string]any{
		"c": slices.Sorted(maps.Keys(unicode.Categories)),
		"s": slices.Sorted(maps.Keys(unicode.Scripts)),
		"a": unicode.CategoryAliases,
	})
	appRuntime = strings.Replace(appRuntime, "const $reUnicodeNames = null;", "const $reUnicodeNames = "+string(names)+";", 1)
	jsRuntime = appRuntime + scriptBuiltins
}

// JSRuntime returns the full JS runtime prelude. A checked Web app omits
// the script capabilities at its end.
func JSRuntime() string { return jsRuntime }

// JSOptions configures CompileJS.
type JSOptions struct {
	// Global names the variable the program's exports are assigned to.
	// Defaults to "Dang".
	Global string
	// Dev makes a development build: the values @js bindings receive are
	// deep-frozen, so a binding mutating its input throws.
	Dev bool
	// Queries, if set, collects what the program may query (see
	// QueryManifest).
	Queries *QueryManifest
	// Checked, if set, is called with the program once it type-checks,
	// before any of it is compiled: an error it returns is CompileJS's. A
	// web app's host checks there that the program is one.
	Checked func(*CheckedModule) error
	// ordinaryHTML compiles calls of HTML's tag functions as any others, for
	// tests to compare what their plans make with (see jsgen_html.go).
	ordinaryHTML bool
}

// QueryManifest is what a program compiled to JS may query: the documents
// of its query blocks (see GraphQL.Query), written or implicit (a GraphQL
// expression on the web target, see implicit_query.go), each fixed when it
// is checked, which a host relaying its queries can hold them to, as
// persisted queries. Compiled to JS, a program queries no other way.
type QueryManifest struct {
	// Documents are the queries' documents, by import.
	Documents map[string]map[string]bool
	// Operations are the query and mutation blocks compiled, each once. An
	// imported module's block that nothing in the program can reach isn't
	// compiled, so it isn't here (CheckedModule.Operations has those too).
	Operations []GraphQLOperation
}

func (m *QueryManifest) add(op GraphQLOperation) {
	if m.Documents == nil {
		m.Documents = map[string]map[string]bool{}
	}
	if m.Documents[op.Import] == nil {
		m.Documents[op.Import] = map[string]bool{}
	}
	m.Documents[op.Import][op.Document] = true
	if !slices.Contains(m.Operations, op) {
		m.Operations = append(m.Operations, op)
	}
}

// Allows reports whether document is a query of api the program may send.
func (m *QueryManifest) Allows(api, document string) bool {
	return m != nil && m.Documents[api][document]
}

// CompileJS compiles the Dang module at path (a directory, or a single
// .dang script) to JavaScript.
//
// The module is built for the web target, whatever its dang.toml declares:
// compiled to JS, nothing waits for a response, so GraphQL is only ever a
// query a host sends. A module importing GraphQL must declare the target
// (see ContextWithTarget).
func CompileJS(ctx context.Context, path string, opts JSOptions) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	ctx = withHostFiles(ContextWithTarget(ctx, TargetWeb))
	var blocks []*FileBlock
	types := NewPreludeTypeScope("")
	if info.IsDir() {
		ctx, blocks, err = parseDirBlocks(ctx, path)
		if err != nil {
			return "", err
		}
		if len(blocks) == 0 {
			return "", fmt.Errorf("no .dang files in %s", path)
		}
		ctx = withModuleScope(ctx, &moduleScope{label: "dir:" + path})
		if err := inferFailure(ctx, InferDirectoryFiles(ctx, blocks, types, hm.NewSimpleFresher())); err != nil {
			return "", err
		}
	} else {
		ctx, err = ensureProjectImports(ctx, filepath.Dir(path))
		if err != nil {
			return "", err
		}
		ctx = pinTarget(ctx, filepath.Dir(path))
		version, err := VersionForDir(ctx, filepath.Dir(path))
		if err != nil {
			return "", err
		}
		ctx = bindContextVersion(ctx, filepath.Dir(path))
		parsed, err := ParseFileWithRecovery(path, GlobalStore("filePath", path), WithVersion(version))
		if err != nil {
			return "", err
		}
		node := parsed.(*FileBlock)
		node.Forms = InjectAutoImports(ctx, node.Forms)
		ctx = withModuleScope(ctx, &moduleScope{label: "file:" + path})
		_, err = Infer(ctx, types, node, true)
		if err := inferFailure(ctx, err); err != nil {
			return "", err
		}
		blocks = []*FileBlock{node}
	}
	checked := &CheckedModule{types: types, files: blocks}
	if opts.Checked != nil {
		if err := opts.Checked(checked); err != nil {
			return "", err
		}
	}
	g := newJSGen(opts)
	bindings := checked.bindings()
	for {
		g.host = bindings
		out, err := g.program(blocks)
		if g.recordTypes == g.needsTypes && g.passSites == g.needsSites && g.nameFns == g.needsNames && g.fuseBytes == g.needsFuse && g.blockExprs == g.needsExprs {
			return out, err
		}
		// Something in it needs values to say more than they do: again,
		// with them saying it.
		last := g
		g = newJSGen(opts)
		g.recordTypes = last.recordTypes || last.needsTypes
		g.passSites = last.passSites || last.needsSites
		g.nameFns = last.nameFns || last.needsNames
		g.fuseBytes = last.fuseBytes || last.needsFuse
		g.blockExprs = last.blockExprs || last.needsExprs
		g.needsTypes, g.needsSites, g.needsNames, g.needsFuse = g.recordTypes, g.passSites, g.nameFns, g.fuseBytes
		g.needsExprs = g.blockExprs
	}
}

// jsModule is one compiled module: the main module, or a native Dang module
// import, emitted once however many modules import it, as the interpreter
// instantiates it once per build (see dangModule).
type jsModule struct {
	id     int
	prefix string
	name   string
	files  []*FileBlock
	decls  map[string]*jsDecl
	order  []*jsDecl
	// run is the module's top-level code in source order (files in name
	// order, forms in file order): its statements and its computed `let`s.
	run []jsStmt
	// deps are the native modules its files import, in the order they
	// import them (files in name order), and load the function loading it
	// (see emitLoad), once used.
	deps []*jsModule
	load *jsDecl
	// assigned are the names that statements in the module assign, in a
	// block too: a function declared under one may be replaced by another,
	// and a constant isn't one.
	assigned map[string]bool
	// Block imports normally read the module's declaration directly.
	// Enum values have no such declaration, and writes must only change
	// the copy made for this execution of the block (see blockImport).
	importCopies map[string]*Symbol // by checked slot
}

// jsFile is one file of a module, with its imports: as in the interpreter,
// a file's imports are its own, and its siblings don't see them.
type jsFile struct {
	mod *jsModule
	// imports are the native modules the file imports, by import name;
	// all of them are also visible unqualified.
	imports  map[string]*jsModule
	impOrder []string
	// gql are its GraphQL imports, by import name (see jsgen_graphql.go).
	gql map[string]*jsGQL
}

// jsStmt is a top-level statement, with the file it resolves names in, or a
// computed `let` to run where it is written (lazy).
type jsStmt struct {
	file *jsFile
	node Node
	lazy *jsDecl
}

type jsDeclKind int

const (
	jsDeclFunc jsDeclKind = iota
	jsDeclConst
	jsDeclLazy
	jsDeclClass
	jsDeclEnum
	jsDeclNS   // interfaces and unions: a namespace value
	jsDeclNone // directives, body-less scalars: no runtime form
	// jsDeclScalar is a scalar with a body: its js names the new() hook,
	// which is also its constructor.
	jsDeclScalar
	// jsDeclScalarMethod is one method of a scalar, a function of the
	// receiver (a string) and the method's parameters.
	jsDeclScalarMethod
	// jsDeclStatics is a type's self { } members: a singleton namespace
	// object, initialized on first use.
	jsDeclStatics
	// jsDeclSchemaEnum and jsDeclSchemaClass are a GraphQL schema's enum,
	// and the class of an object type's fragments (see schemaTypeDecl).
	jsDeclSchemaEnum
	jsDeclSchemaClass
	// jsDeclLoad is the function loading a module (see emitLoad).
	jsDeclLoad
)

// jsDecl is a top-level declaration of a module.
type jsDecl struct {
	mod *jsModule
	// file is the file declaring it, whose imports its code sees.
	file    *jsFile
	name    string
	node    Node
	kind    jsDeclKind
	js      string
	class   *jsClass
	emitted bool
	// written marks a lazy binding top-level statements assign.
	written bool
	// statics is a type's self { } namespace, if it declares one.
	statics *jsDecl
	// local marks a type declared in a function, block or type body: js
	// names its base class.
	local bool
	// within is the type whose body declares it, for a type declared in one,
	// and its statics. Those are kept beside the outermost type's class, which
	// is where naming one through the other is in scope: at the top of the
	// program, or for a local type, where held lists them.
	within *jsDecl
	held   []*jsDecl
	// schemaType is the GraphQL type of a schema declaration.
	schemaType *introspection.Type
}

type jsGen struct {
	opts    JSOptions
	modules []*jsModule
	prelude *jsModule
	byDang  map[*dangModule]*jsModule
	types   map[*Type]*jsDecl
	// extFiles are the files extensions are written in, and innerDecls the
	// declarations in blocks and type bodies that aren't object types (see
	// innerDecl).
	extFiles   map[*ExtendDecl]*jsFile
	innerDecls map[Node]*jsDecl

	// descs are the type descriptors materialization reads, by $D index
	// (see typeDesc).
	descs   []string
	descIDs map[string]int
	// descTypes are the types descIDs has the keys of, which are made of
	// their addresses: one collected would leave its key, and so its
	// descriptor, to another type made in its place.
	descTypes []hm.Type
	// descDeps are the descriptors each one names, and descLocal the local
	// type each one decodes into, if any: what $withLocal must set for it.
	descDeps  [][]int
	descLocal []*jsDecl
	// descBuilding are the descriptors being built, innermost last.
	descBuilding []int
	// descAt is the code a descriptor is being built for, which errors
	// name.
	descAt SourceLocatable
	// bases are the base classes of local types (see localClass).
	bases []string
	// frags are the classes of inline fragments' results (see fragments).
	frags []string

	// jsMods are the JS modules @js bindings inlined, by path (nil for one
	// that failed to load), in jsModOrder's order; jsErrorDecl is std JS's
	// JSError, emitted for them (see jsgen_ffi.go).
	jsMods      map[string]*jsInlined
	jsModOrder  []*jsInlined
	jsErrorDecl *jsDecl

	// schemaDecls are the GraphQL schema types declared, and schemaIDs
	// number the schemas (see schemaTypeDecl).
	schemaDecls map[schemaKey]*jsDecl
	schemaIDs   map[*introspection.Schema]int

	// fragFiles are the files declaring top-level named fragments, and
	// fragScopes the scopes local ones are declared in: where the
	// arguments of their fields compile (see fragmentArgs).
	fragFiles  map[*FragmentDecl]*jsFile
	fragScopes map[*FragmentDecl]*jsScope

	// ifaceAliases are the aliases calls through interfaces use, "" for a
	// member called directly, in aliasOrder (see ifaceMethod).
	ifaceAliases map[jsIfaceMember]string
	aliasOrder   []jsIfaceMember

	// recordTypes has lists, maps and records record their types, which a
	// pattern needs (needsTypes): the program is compiled again with it
	// when one does. See jsgen_types.go for it and what follows.
	recordTypes bool
	needsTypes  bool
	// typeConsts are the types the program holds, typeDefs their JS, and
	// patternTypes the ones patterns ask for, with typeTests testing values
	// that recorded none.
	typeConsts   []hm.Type
	typeDefs     []string
	patternTypes map[int]bool
	typeTests    []string
	// nodes and classTypes follow what each generic function's and type's
	// type variables stand for, and ifaceTypes what calls through interfaces
	// pass.
	nodes      map[*FunctionBase][]*typeNode
	classTypes map[*jsClass]*classNodes
	ifaceTypes *typeNode
	// passSites has calls of function values say which they are, which a
	// reference to a generic function needs (needsSites), as recordTypes:
	// sites are those calls, and sigs what reads them.
	passSites  bool
	needsSites bool
	sites      []*valueSite
	sigs       []valueSig
	// ifaceReads are the reads of members through interfaces, in a program
	// whose values record their types.
	ifaceReads []*ifaceRead
	// builtinSigs are those of builtin functions.
	builtinSigs map[string]valueSig
	// keep is a reference to a generic function that a handoff is to adapt,
	// and kept its signature, once compiled (see keepRef).
	keep Node
	kept *valueSig
	// nameFns has functions know how they show, which a program that may show
	// one needs (needsNames), as recordTypes.
	nameFns    bool
	needsNames bool
	// fuseBytes has strings that are put together make characters of the
	// bytes that meet (see $fuse in js/runtime.js), which a program that may
	// make part of a character needs (needsFuse), as recordTypes.
	fuseBytes bool
	needsFuse bool
	// blockExprs has blocks say what they assert, which a program that has
	// assert as a value needs (needsExprs), as recordTypes.
	blockExprs bool
	needsExprs bool
	// handles is set in a program with a handle, which what runs once must be
	// kept out of (see outsideHandlers).
	handles bool
	// looping is set in a program with statics that may hold themselves (see
	// jsClass.looping), whose records then say what their types are.
	looping bool
	// arms are the patterns decided by recorded types, and builders what
	// builds values whose types depend on type variables.
	arms     []typeArm
	builders []typeBuilder

	// emitKeys name the types emits dispatch on, one string per type for
	// the whole bundle (see emitKey), and emitNames count the types given
	// each name so far.
	emitKeys  map[*Type]string
	emitNames map[string]int

	out     strings.Builder
	pending []*jsDecl
	fnID    int
	errs    []string
	// host are the program's host commands, once bound (host_commands.go).
	host *hostBindings
	// gqlRuns is the GraphQL the program would run itself, which is refused
	// (see runsGraphQL).
	gqlRuns []SourceLocatable

	// callBreaks gives the blocks passed to one call, by name and trailing,
	// one break id: a `break` in any of them exits that call.
	callBreaks map[*BlockArg]*int

	// html are the plans of the program's HTML (see jsgen_html.go).
	html htmlPlans
}

func newJSGen(opts JSOptions) *jsGen {
	if opts.Global == "" {
		opts.Global = "Dang"
	}
	return &jsGen{
		opts:        opts,
		byDang:      map[*dangModule]*jsModule{},
		types:       map[*Type]*jsDecl{},
		extFiles:    map[*ExtendDecl]*jsFile{},
		innerDecls:  map[Node]*jsDecl{},
		schemaDecls: map[schemaKey]*jsDecl{},
		schemaIDs:   map[*introspection.Schema]int{},
		fragFiles:   map[*FragmentDecl]*jsFile{},
		fragScopes:  map[*FragmentDecl]*jsScope{},

		ifaceAliases: map[jsIfaceMember]string{},
		patternTypes: map[int]bool{},
		nodes:        map[*FunctionBase][]*typeNode{},
		classTypes:   map[*jsClass]*classNodes{},
		ifaceTypes:   &typeNode{},
		builtinSigs:  map[string]valueSig{},

		emitKeys:  map[*Type]string{},
		emitNames: map[string]int{},
	}
}

// emitKey is the string the runtime dispatches an emit of the type t on
// (see Emit.Key): a type is its declaration, not its name, so two modules'
// `Note`s are `Note` and `Note$2`, numbered in the order the bundle first
// names them, with no paths or pointers in the output.
func (g *jsGen) emitKey(t *Type) string {
	if key, ok := g.emitKeys[t]; ok {
		return key
	}
	name := t.Named
	if name == "" {
		name = t.String()
	}
	g.emitNames[name]++
	key := name
	if n := g.emitNames[name]; n > 1 {
		key = fmt.Sprintf("%s$%d", name, n)
	}
	g.emitKeys[t] = key
	return key
}

func (g *jsGen) failAt(n SourceLocatable, format string, args ...any) string {
	msg := fmt.Sprintf(format, args...)
	if n != nil && !isNilNode(n) {
		if loc := n.GetSourceLocation(); loc != nil {
			msg = fmt.Sprintf("%s:%d:%d: %s", filepath.Base(loc.Filename), loc.Line, loc.Column, msg)
		}
	}
	g.errs = append(g.errs, msg)
	return fmt.Sprintf("$unsupported(%s)", jsQuote(msg))
}

func isNilNode(n SourceLocatable) bool {
	v := reflect.ValueOf(n)
	return v.Kind() == reflect.Pointer && v.IsNil()
}

// addModule registers a module and, recursively, the native modules it
// imports.
func (g *jsGen) addModule(name string, files []*FileBlock) *jsModule {
	m := &jsModule{
		id:    len(g.modules),
		name:  name,
		files: files,
		decls: map[string]*jsDecl{},

		assigned: moduleAssigns(files),
	}
	m.prefix = fmt.Sprintf("m%d$", m.id)
	g.modules = append(g.modules, m)
	jsFiles := make([]*jsFile, len(files))
	for i, f := range files {
		jsFiles[i] = &jsFile{mod: m, imports: map[string]*jsModule{}, gql: map[string]*jsGQL{}}
		for _, form := range f.Forms {
			g.addForm(jsFiles[i], form)
		}
		f.Walk(func(n Node) bool {
			g.refuseProto(n)
			if callDirective(n) != nil {
				g.html.memo = true
			}
			switch n := n.(type) {
			case *Symbol:
				if imp, ok := n.local.(*ImportDecl); ok && imp.blockBindings[n.Name].enum != nil {
					setIn(&m.importCopies, n.localSlot, n)
				}
			case *Reassignment:
				if p, err := getPath(n.Target); err == nil {
					if root, ok := p.root.(*Symbol); ok && root.localSlot != "" {
						if _, imported := root.local.(*ImportDecl); imported {
							setIn(&m.importCopies, root.localSlot, root)
						}
					}
				}
			case *HandleExpr:
				g.handles = true
			case *ImportDecl:
				// One in a block too: its types may implement what the
				// code before it uses.
				if n.dangMod != nil {
					g.importedModule(n)
				}
			}
			return true
		})
	}
	for i, f := range files {
		g.addLocalTypes(jsFiles[i], f)
	}
	return m
}

// protoName is the one name a member can't have in JS, where an object's
// __proto__ is what it inherits from.
const protoName = "__proto__"

// refuseProto refuses a declaration or selection of a member by that name.
func (g *jsGen) refuseProto(n Node) {
	var names []string
	switch n := n.(type) {
	case *FieldDecl:
		names = append(names, n.Name.Name)
	case *ObjectSelection:
		for _, f := range n.Fields {
			names = append(names, f.OutputKey())
		}
		for _, frag := range n.InlineFragments {
			for _, f := range frag.Fields {
				names = append(names, f.OutputKey())
			}
		}
	case *EnumDecl:
		for _, v := range n.Values {
			names = append(names, v.Name)
		}
	}
	if slices.Contains(names, protoName) {
		g.failAt(n, "a member named %s is not supported by the JS backend: in JS it is what an object inherits from", protoName)
	}
}

// importedModule is the module an import of native Dang brings in, registered
// the first time.
func (g *jsGen) importedModule(n *ImportDecl) *jsModule {
	sub, ok := g.byDang[n.dangMod]
	if !ok {
		sub = g.addModule(n.Name.Name, n.dangMod.blocks)
		g.byDang[n.dangMod] = sub
	}
	return sub
}

// addLocalTypes registers the types declared in function bodies, blocks and
// type bodies. Each evaluation of the declaring scope makes a class (see
// localClass), but values of every evaluation are of one type: the base
// class emitted here, which type tests use.
func (g *jsGen) addLocalTypes(file *jsFile, f *FileBlock) {
	m := file.mod
	within := map[*ObjectDecl]*jsDecl{}
	nest := func(d *jsDecl, body *Block) {
		for _, form := range append(slices.Clone(body.Forms), staticForms(body)...) {
			if od, ok := form.(*ObjectDecl); ok {
				within[od] = d
			}
		}
	}
	f.Walk(func(n Node) bool {
		if s, ok := n.(*ScalarDecl); ok {
			if d := g.types[s.Inferred]; d != nil {
				nest(d, s.Value)
			}
			return true
		}
		od, ok := n.(*ObjectDecl)
		if !ok || od.Inferred == nil {
			return true
		}
		if d, top := g.types[od.Inferred]; top {
			nest(d, od.Value)
			return true
		}
		js := fmt.Sprintf("%s%s$L%d", m.prefix, od.Name.Name, len(g.bases))
		g.bases = append(g.bases, fmt.Sprintf("class %s {}\n", js))
		// Emitted where it's declared, not as a top-level declaration.
		d := &jsDecl{mod: m, file: file, name: od.Name.Name, node: od, kind: jsDeclClass, js: js, emitted: true, local: true, within: within[od]}
		g.types[od.Inferred] = d
		nest(d, od.Value)
		g.addStatics(d, od.Inferred, od.Value)
		if st := d.statics; st != nil {
			// Emitted with the class, per evaluation.
			st.emitted = true
			g.bases = append(g.bases, fmt.Sprintf("class %s$B {}\n", st.js))
			if outer := d.within; outer != nil {
				for outer.within != nil {
					outer = outer.within
				}
				if outer.local {
					outer.held = append(outer.held, st)
				} else {
					g.bases = append(g.bases, fmt.Sprintf("let %s$v;\n", st.js))
				}
			}
		}
		return true
	})
}

func (g *jsGen) addForm(file *jsFile, form Node) {
	m := file.mod
	switch f := form.(type) {
	case *ImportDecl:
		if f.dangMod == nil {
			// A GraphQL import: its queries run in query blocks.
			name := f.Name.Name
			if _, ok := file.imports[name]; !ok {
				file.imports[name] = nil
				file.impOrder = append(file.impOrder, name)
			}
			file.gql[name] = &jsGQL{name: name, schema: importedSchema(f)}
			return
		}
		sub := g.importedModule(f)
		if !slices.Contains(m.deps, sub) {
			m.deps = append(m.deps, sub)
		}
		if _, ok := file.imports[f.Name.Name]; !ok {
			file.impOrder = append(file.impOrder, f.Name.Name)
		}
		file.imports[f.Name.Name] = sub
	case *FieldDecl:
		d := &jsDecl{mod: m, file: file, name: f.Name.Name, node: f}
		if b := jsBindingOf(f.Directives, f.Name.Name); b != nil && f.funDecl() == nil {
			g.failAt(b.app, "@js binds functions, and %s is not one", f.Name.Name)
		}
		switch {
		case f.funDecl() != nil:
			d.kind = jsDeclFunc
			d.js = m.prefix + f.Name.Name
		case f.Value == nil:
			// A declared but unassigned binding: null until a statement
			// writes it.
			d.kind = jsDeclLazy
			d.js = m.prefix + f.Name.Name
		case isJSConstant(f.Value):
			d.kind = jsDeclConst
			d.js = m.prefix + f.Name.Name
		default:
			d.kind = jsDeclLazy
			d.js = m.prefix + f.Name.Name
			m.run = append(m.run, jsStmt{file: file, node: f, lazy: d})
		}
		m.addDecl(d)
	case *ObjectDecl:
		d := &jsDecl{mod: m, file: file, name: f.Name.Name, node: f, kind: jsDeclClass, js: m.prefix + f.Name.Name}
		m.addDecl(d)
		if f.Inferred != nil {
			g.types[f.Inferred] = d
		}
		g.addStatics(d, f.Inferred, f.Value)
	case *EnumDecl:
		d := &jsDecl{mod: m, file: file, name: f.Name.Name, node: f, kind: jsDeclEnum, js: m.prefix + f.Name.Name}
		m.addDecl(d)
		if f.Inferred != nil {
			g.types[f.Inferred] = d
		}
	case *InterfaceDecl:
		m.addDecl(&jsDecl{mod: m, file: file, name: f.Name.Name, node: f, kind: jsDeclNS, js: m.prefix + f.Name.Name})
	case *UnionDecl:
		m.addDecl(&jsDecl{mod: m, file: file, name: f.Name.Name, node: f, kind: jsDeclNS, js: m.prefix + f.Name.Name})
	case *ExtendDecl:
		// Its members are the type's (see classOf), compiled with this
		// file's imports.
		g.extFiles[f] = file
	case *DirectiveDecl:
		// Directives have no runtime meaning here.
	case *FragmentDecl:
		// Expanded where it's spread; only its arguments are compiled,
		// there, in this file's scope.
		g.fragFiles[f] = file
	case *ScalarDecl:
		// A module's scalar is a string at runtime. A body's methods are functions
		// of it (see scalarClass), and its new() hook runs where a String
		// becomes one (see materialize).
		d := &jsDecl{mod: m, file: file, name: f.Name.Name, node: f, kind: jsDeclNone, js: m.prefix + f.Name.Name}
		m.addDecl(d)
		if f.Value != nil && len(f.Value.Forms) > 0 {
			d.kind = jsDeclScalar
			g.scalarClass(d, f)
			if f.Inferred != nil {
				g.types[f.Inferred] = d
			}
			g.addStatics(d, f.Inferred, f.Value)
		}
	default:
		m.run = append(m.run, jsStmt{file: file, node: form})
	}
}

func (m *jsModule) addDecl(d *jsDecl) {
	if _, dup := m.decls[d.name]; dup {
		// A later declaration rebinds the name (interactive entries do
		// this); keep the last.
		for i, prev := range m.order {
			if prev.name == d.name {
				m.order = append(m.order[:i], m.order[i+1:]...)
				break
			}
		}
	}
	m.decls[d.name] = d
	m.order = append(m.order, d)
}

// isJSConstant reports whether a top-level value can be a plain JS const:
// a literal that runs no code.
func isJSConstant(n Node) bool {
	switch v := n.(type) {
	case *Coerce:
		if t := namedType(v.Target); t != nil && t.Kind == ScalarKind && !isPrimitiveScalar(t) {
			// A custom scalar's new() hook may run.
			return false
		}
		return !v.ConvertScalars && !coerceAtRuntime(v) && isJSConstant(v.Expr)
	case *String, *Int, *Float, *Boolean, *Null:
		return true
	case *Template:
		return v.IsLiteralOnly()
	}
	return false
}

// program compiles the main module (and what it imports).
func (g *jsGen) program(blocks []*FileBlock) (string, error) {
	main := g.addModule("main", blocks)
	// The Dang-source prelude (Path, URL, ...) is a module every other one
	// sees; like an import, it contributes what is used.
	g.prelude = g.addModule("prelude", []*FileBlock{PreludeFile()})

	// Everything the main module declares is reachable (it's the API the
	// host calls); imported modules contribute what is used.
	for _, d := range main.order {
		g.use(d)
	}
	// Loading the main module runs the program's top-level code (see
	// emitLoad).
	stmts := "$run(" + g.loadOf(main) + ");\n"
	var body strings.Builder
	for len(g.pending) > 0 {
		d := g.pending[0]
		g.pending = g.pending[1:]
		body.WriteString(g.emitDecl(d))
	}

	aliases := g.ifaceAliasJS()
	tables := g.siteTables()
	ifaces := g.ifaceTables()
	if g.recordTypes {
		g.checkArms()
	}
	descs := g.descTable()
	fits := g.typeFitTable()

	var out strings.Builder
	fmt.Fprintf(&out, "var %s = (() => {\n\"use strict\";\n", g.opts.Global)
	if checkedApp(blocks) {
		out.WriteString(appRuntime)
	} else {
		out.WriteString(jsRuntime)
	}
	out.WriteString(g.jsModules())
	out.WriteString("\n// ---- compiled Dang ----\n")
	out.WriteString(g.typeTable())
	out.WriteString(tables)
	out.WriteString(strings.Join(g.bases, ""))
	out.WriteString(descs)
	out.WriteString(body.String())
	out.WriteString(ifaces)
	out.WriteString(aliases)
	out.WriteString(fits)
	out.WriteString(strings.Join(g.typeTests, ""))
	out.WriteString(g.jsSetup())
	out.WriteString(strings.Join(g.frags, ""))
	out.WriteString(g.htmlJS())
	out.WriteString(stmts)
	// Exports: the main module's public declarations.
	out.WriteString("return {\n")
	names := make([]string, 0, len(main.order))
	for _, d := range main.order {
		names = append(names, d.name)
	}
	sort.Strings(names)
	for _, name := range names {
		d := main.decls[name]
		switch d.kind {
		case jsDeclLazy:
			fmt.Fprintf(&out, "  get %s() { return %s(); },\n", jsPropName(name), d.js)
		case jsDeclConst, jsDeclFunc, jsDeclEnum:
			fmt.Fprintf(&out, "  %s: %s,\n", jsPropName(name), d.js)
		case jsDeclClass:
			fmt.Fprintf(&out, "  %s: %s$new,\n", jsPropName(name), d.js)
		case jsDeclScalar:
			if d.class.ctor != nil {
				fmt.Fprintf(&out, "  %s: %s,\n", jsPropName(name), d.js)
			}
		}
	}
	out.WriteString("  $rt: $rt,\n};\n})();\n")
	out.WriteString("if (typeof module !== \"undefined\") module.exports = " + g.opts.Global + ";\n")

	if len(g.errs) > 0 {
		return out.String(), &JSCompileError{Errors: g.errs, Output: out.String()}
	}
	return out.String(), nil
}

// JSCompileError lists the constructs the JS backend could not compile.
// Output holds the program anyway, with those spots raising at runtime.
type JSCompileError struct {
	Errors []string
	Output string
}

func (e *JSCompileError) Error() string {
	return "js: unsupported:\n  " + strings.Join(e.Errors, "\n  ")
}

// use marks a declaration reachable, queueing it to be emitted.
func (g *jsGen) use(d *jsDecl) {
	if d.emitted || d.kind == jsDeclNone {
		return
	}
	d.emitted = true
	g.pending = append(g.pending, d)
}

// moduleAssigns are the names, not of members, that statements in files
// assign.
func moduleAssigns(files []*FileBlock) map[string]bool {
	assigned := map[string]bool{}
	for _, f := range files {
		f.Walk(func(n Node) bool {
			if r, ok := n.(*Reassignment); ok {
				if sym, ok := r.Target.(*Symbol); ok {
					assigned[sym.slot()] = true
				}
			}
			return true
		})
	}
	return assigned
}

func (g *jsGen) emitDecl(d *jsDecl) string {
	switch d.kind {
	case jsDeclFunc:
		f := d.node.(*FieldDecl)
		return g.topFunction(d, f.funDecl())
	case jsDeclConst:
		f := d.node.(*FieldDecl)
		fn := g.newFn(nil, d.file, false)
		v := g.expr(fn, newJSScope(nil), f.Value)
		decl := "const"
		if d.mod.assigned[d.name] {
			// A top-level statement, or a block in one, may reassign it.
			decl = "let"
		}
		return fmt.Sprintf("%s %s = %s;\n", decl, d.js, v)
	case jsDeclLazy:
		f := d.node.(*FieldDecl)
		fn := g.newFn(nil, d.file, false)
		var init string
		if f.Value == nil {
			init = "null"
		} else {
			init = g.expr(fn, newJSScope(nil), f.Value)
		}
		fn.emit("return " + init + ";")
		return fmt.Sprintf("let %s$v = $UNSET;\nfunction %s() {\n  if (%s$v === $UNSET) {\n    %s$v = $INIT;\n    %s$v = %s;\n  } else if (%s$v === $INIT) {\n    $raise(%s);\n  }\n  return %s$v;\n}\n",
			d.js, d.js, d.js, d.js, d.js, g.outsideHandlers("() => {\n"+fn.body(3)+"    }"), d.js, jsQuote("cycle initializing "+d.name), d.js)
	case jsDeclClass:
		return g.emitClass(d)
	case jsDeclEnum:
		e := d.node.(*EnumDecl)
		vals := make([]string, len(e.Values))
		for i, v := range e.Values {
			vals[i] = jsQuote(v.Name)
		}
		return fmt.Sprintf("const %s = $enum(%s, [%s]);\n", d.js, jsQuote(e.Name.Name), strings.Join(vals, ", "))
	case jsDeclScalar:
		return g.emitScalarHook(d)
	case jsDeclScalarMethod:
		return g.emitScalarMethod(d)
	case jsDeclStatics:
		return g.emitStatics(d)
	case jsDeclNS:
		return fmt.Sprintf("const %s = new $NS(%s);\n", d.js, jsQuote(d.name))
	case jsDeclSchemaEnum, jsDeclSchemaClass:
		return g.emitSchemaDecl(d)
	case jsDeclLoad:
		return g.emitLoad(d)
	}
	return ""
}

// outsideHandlers is the JS calling f, a function of no parameters running what
// is written at the top of a module, whoever gets there first: what it emits
// goes to no handler around them.
func (g *jsGen) outsideHandlers(f string) string {
	if g.handles {
		return "$unhandled(" + f + ")"
	}
	return "(" + f + ")()"
}

// loadCall is the statement loading the module m where code imports it.
func (g *jsGen) loadCall(m *jsModule) string {
	if g.handles {
		return "$unhandled(" + g.loadOf(m) + ");"
	}
	return g.loadOf(m) + "();"
}

// loadOf returns the function loading the module m, queueing it.
func (g *jsGen) loadOf(m *jsModule) string {
	if m.load == nil {
		m.load = &jsDecl{mod: m, name: "$load", kind: jsDeclLoad, js: m.prefix + "$load"}
	}
	g.use(m.load)
	return m.load.js
}

// emitLoad emits the function loading a module: running its top-level code,
// once, as the interpreter does where it imports the module (see
// dangModule.valueScope). Its imports load first, in the order its files
// (in name order) import them. Then its statics, which the interpreter
// computes with the types, then each computed `let` and each statement in
// source order, so a `let` sees the statements above it, whether or not the
// module has any. A `let` read from above has run already, and so has one a
// statement above assigned: the assignment sets its value, which its
// initializer then leaves alone. A failure is what loading it comes to from then
// on: every import of it after that raises the same error, running nothing.
func (g *jsGen) emitLoad(d *jsDecl) string {
	m := d.mod
	fn := g.newFn(nil, &jsFile{mod: m}, false)
	sc := newJSScope(nil)
	for _, dep := range m.deps {
		fn.emit(g.loadOf(dep) + "();")
	}
	for _, t := range m.order {
		if t.statics != nil {
			g.use(t)
			g.use(t.statics)
			fn.emit(t.statics.js + "();")
		}
	}
	for _, s := range m.run {
		if s.lazy != nil {
			if m.decls[s.lazy.name] == s.lazy {
				g.use(s.lazy)
				fn.emit(s.lazy.js + "();")
			}
			continue
		}
		// Each statement resolves names in its own file.
		fn.file = s.file
		g.stmt(fn, sc, s.node)
	}
	return fmt.Sprintf("let %s$done = false, %s$failed;\nfunction %s() {\n  if (%s$failed) throw %s$failed.error;\n  if (%s$done) return;\n  %s$done = true;\n  try {\n%s  } catch ($e) {\n    %s$failed = { error: $e };\n    throw $e;\n  }\n}\n",
		d.js, d.js, d.js, d.js, d.js, d.js, d.js, fn.body(2), d.js)
}

func (g *jsGen) topFunction(d *jsDecl, f *FunDecl) string {
	if b := jsBindingOf(f.Directives, d.name); b != nil {
		return g.jsBindingFunction(d, f, b)
	}
	fn := g.newFn(nil, d.file, false)
	sc := newJSScope(nil)
	g.boundEmits(fn, &f.FunctionBase)
	params := g.params(fn, sc, &f.FunctionBase)
	g.functionBody(fn, sc, f.FunctionBase.Body)
	if d.mod.assigned[d.name] {
		// A statement may replace it. Hoisted all the same: one may call it
		// before this is reached.
		v := g.closureValue(d.js+"$0", &f.FunctionBase)
		if g.nameFns {
			v = "$named(" + v + ", " + jsQuote("function(["+strings.Join(paramNames(f.FunctionBase.Inferred), " ")+"])") + ")"
		}
		return fmt.Sprintf("var %s = %s;\nfunction %s$0(%s) {\n%s}\n", d.js, v, d.js, params, fn.body(1))
	}
	return fmt.Sprintf("function %s(%s) {\n%s}\n", d.js, params, fn.body(1))
}

// lookupTop resolves a name at the top level of a file: its module's
// declarations, then the file's imports, unqualified, which never shadow a
// builtin. ok is false for builtins.
func (g *jsGen) lookupTop(file *jsFile, name string) (*jsDecl, *jsModule, bool) {
	if d, ok := file.mod.decls[name]; ok {
		return d, nil, true
	}
	if sub, ok := file.imports[name]; ok {
		return nil, sub, true
	}
	for _, imp := range file.impOrder {
		sub := file.imports[imp]
		if sub == nil || isBuiltinValueName(name) {
			continue
		}
		if d, ok := sub.decls[name]; ok && isPublicDecl(d) {
			return d, nil, true
		}
	}
	if g.prelude != nil {
		if d, ok := g.prelude.decls[name]; ok && isPublicDecl(d) {
			return d, nil, true
		}
	}
	return nil, nil, false
}

func isPublicDecl(d *jsDecl) bool {
	switch n := d.node.(type) {
	case *FieldDecl:
		return n.Visibility == PublicVisibility
	case *ObjectDecl:
		return n.Visibility == PublicVisibility
	case *EnumDecl:
		return n.Visibility == PublicVisibility
	case *InterfaceDecl, *UnionDecl, *ScalarDecl:
		return true
	}
	return true
}

// declOfType finds the declaration of a named type (an object or an enum),
// looking through generic instances.
func (g *jsGen) declOfType(t *Type) *jsDecl {
	if t == nil {
		return nil
	}
	if d, ok := g.types[t]; ok {
		return d
	}
	c := canonicalModule(t).Origin()
	if d, ok := g.types[c]; ok {
		return d
	}
	if c.SourceSchema != nil && (c.Kind == EnumKind || c.Kind == ObjectKind) {
		return g.schemaTypeDecl(c.SourceSchema, c.Named)
	}
	return nil
}

// typeRef returns the JS name of a named type's class or enum, emitting it.
func (g *jsGen) typeRef(t *Type) (string, bool) {
	d := g.declOfType(t)
	if d == nil {
		return "", false
	}
	g.use(d)
	return d.js, true
}
