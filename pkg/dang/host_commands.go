package dang

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/vito/dang/v2/pkg/hm"
)

// Host commands: JavaScript a library ships beside its Dang, which a web app's
// page performs as a command (std Web's hostCommand, hostNotify and hostSource). A call
// names an export of a module by literals, and nothing but a call can reach
// those functions, so what a program may have a page run is known once it is
// checked: every such call in it, and in the native modules it imports,
// directly or not. Checking a program checks them, files included, running
// none of the JavaScript. A host that is to run the program binds them
// (CheckedModule.BindHostCommands): each file gets an identity in the program,
// and all go in one script, which the page needs. A command on the wire then
// names an entry of that script's table, and nothing else.
//
// It is an inventory, not a sandbox: the JavaScript can do all a page can.

// hostFunctions are the functions of std Web making host commands.
var hostFunctions = []string{"hostCommand", "hostNotify", "hostSource"}

// markHostFunctions marks the effects of std Web's host functions, declared in
// scope, for what is called to be told by its declaration, however it is
// spelled where it is called (see Effect.host).
func markHostFunctions(scope TypeScope) {
	for _, name := range hostFunctions {
		scheme, ok := scope.LocalSchemeOf(name)
		if !ok {
			continue
		}
		t, _ := scheme.Type()
		if eff := effectOf(t); eff != nil {
			eff.host = name
		}
	}
}

// hostCall is what a call of a host function names: an export, name, of the JS
// file module, relative to the .dang file. It is on the calls that passed
// their checks (FunCall.host).
type hostCall struct {
	fn           string
	module, name string
	path         string // resolved while checking, for unbound source identity
}

type hostFilesKey struct{}

// withHostFiles has checking a program under ctx read the JS files its host
// commands name, which are on the OS filesystem, beside its source. An
// analysis of other source, an fs.FS or a buffer, checks only the calls.
func withHostFiles(ctx context.Context) context.Context {
	return context.WithValue(ctx, hostFilesKey{}, true)
}

func readsHostFiles(ctx context.Context) bool {
	on, _ := ctx.Value(hostFilesKey{}).(bool)
	return on
}

// noteHostCall has c, a call of a function with the effect callee, checked if
// that is a host function, once all types are known.
func noteHostCall(ctx context.Context, c *FunCall, callee *Effect) {
	if callee == nil || callee.host == "" {
		return
	}
	if s, ok := ctx.Value(effSolverKey{}).(*effectSolver); ok {
		s.hostCalls = append(s.hostCalls, noteOfHostCall{call: c, fn: callee.host})
	}
}

type noteOfHostCall struct {
	call *FunCall
	fn   string
}

// hostFunctionValueError refuses a host function taken as a value at node:
// what is called through one isn't known when the program is checked.
func hostFunctionValueError(node Node, fn string) error {
	return NewInferError(fmt.Errorf(
		"%s can't be used as a value: call it directly, so that the build finds the JavaScript the call names. To pass it on, declare a function that calls it",
		fn), node)
}

// checkHostCalls checks the calls of host functions.
func (s *effectSolver) checkHostCalls(errs *effErrors) {
	seen := map[*FunCall]bool{}
	files := hostFiles{}
	for _, n := range s.hostCalls {
		c := n.call
		if seen[c] {
			continue
		}
		seen[c] = true
		module, name := c.argNode("module"), c.argNode("name")
		if module == nil || name == nil {
			continue // Reported as missing.
		}
		ok := true
		file, literal := writtenString(module)
		if !literal {
			ok = false
			errs.add(module, fmt.Sprintf("%s's module must be written here as a string literal: the build finds the JavaScript to ship by it", n.fn))
		} else if err := checkHostPath(file); err != nil {
			ok = false
			errs.add(module, fmt.Sprintf("%s: %v", n.fn, err))
		}
		export, literal := writtenString(name)
		if !literal {
			ok = false
			errs.add(name, fmt.Sprintf("%s's name must be written here as a string literal: the build finds the export to ship by it", n.fn))
		}
		if args := c.argNode("args"); args != nil {
			if why := hostArgsProblem(staticType(args)); why != "" {
				ok = false
				errs.add(args, fmt.Sprintf("%s's args go to JavaScript as JSON, so they must be data: %s", n.fn, why))
			}
		}
		if !ok {
			continue
		}
		c.host = &hostCall{fn: n.fn, module: file, name: export}
		if !s.hostFiles || c.Loc == nil {
			continue
		}
		mod, err := files.load(c.Loc.Filename, file)
		if err != nil {
			errs.add(module, fmt.Sprintf("%s: %v", n.fn, err))
			continue
		}
		c.host.path = mod.path
		if err := mod.checkExport(export); err != nil {
			errs.add(name, fmt.Sprintf("%s: %v", n.fn, err))
		}
	}
}

// argNode is the argument c passes for the parameter name, or nil.
func (c *FunCall) argNode(name string) Node {
	for _, arg := range c.Args {
		if arg.Key == name {
			return arg.Value
		}
	}
	return nil
}

// writtenString is the string n is a literal of: quotes with nothing
// interpolated between them, or not one.
func writtenString(n Node) (string, bool) {
	switch n := uncoerced(n).(type) {
	case *String:
		return n.Value, true
	case *Template:
		if !n.IsLiteralOnly() {
			return "", false
		}
		var b strings.Builder
		for _, p := range n.Parts {
			b.WriteString(p.Lit)
		}
		return b.String(), true
	}
	return "", false
}

// checkHostPath checks that file is the path of a file in the directory of the
// .dang file naming it, or below, as written: hostFiles.load sees to links.
func checkHostPath(file string) error {
	rest, ok := strings.CutPrefix(file, "./")
	if !ok || rest == "." || !fs.ValidPath(rest) || strings.ContainsAny(rest, "\\\x00") {
		return fmt.Errorf("%q isn't a module this library ships: name a file in this .dang file's directory or below it, like \"./layout.mjs\"", file)
	}
	return nil
}

// hostArgsProblem says why values of t can't go to a host command as JSON, or
// "". A function in one would be left out of it without a word, so none may be
// in it, however deep: nor anything that may hold one the checker can't see.
func hostArgsProblem(t hm.Type) string {
	seen := map[*Type]bool{}
	var walk func(t hm.Type, at string) string
	field := func(at, name string) string {
		if at == "" {
			return name
		}
		return at + "." + name
	}
	said := func(at, what string) string {
		if at == "" {
			return "this is " + what
		}
		return at + " is " + what
	}
	walk = func(t hm.Type, at string) string {
		switch tt := hm.ResolveWeak(t).(type) {
		case nil, DecodedType:
			return ""
		case hm.NonNullType:
			return walk(tt.Type, at)
		case hm.TypeVariable:
			if tt.IsRigid() {
				return said(at, fmt.Sprintf("of type %s, a type parameter, which may stand for a function", tt))
			}
			return "" // An empty list's elements, say.
		case hm.NullableTypeVariable:
			return walk(tt.TypeVariable, at)
		case *hm.FunctionType, hm.NullableFunctionType:
			return said(at, "a function")
		case *hm.UnionType:
			for _, option := range tt.Options {
				if why := walk(option, at); why != "" {
					return why
				}
			}
			return ""
		case GraphQLListType:
			return said(at, fmt.Sprintf("of type %s, which GraphQL holds: select its fields", t))
		case *Type:
			if elem, ok := collectionElem(tt); ok {
				return walk(elem, at+"[]")
			}
			if seen[tt] {
				return ""
			}
			seen[tt] = true
			switch tt.Kind {
			case EnumKind, ScalarKind:
				return ""
			case ObjectKind, InputKind:
				if tt.Kind == ObjectKind && tt.SourceSchema != nil && !isRecordModule(tt) {
					return said(at, fmt.Sprintf("of type %s, which GraphQL holds: select its fields", tt))
				}
				origin := tt.Origin()
				for _, f := range tt.AsRecord().Fields {
					ft, _ := f.Value.Type()
					if fnTypeOf(ft) != nil {
						if _, method := origin.methods[f.Key]; method {
							continue
						}
					}
					if fieldOptions(jsonNaming, tt, f.Key).Ignore {
						continue
					}
					if why := walk(ft, field(at, f.Key)); why != "" {
						return why
					}
				}
				return ""
			}
			return said(at, fmt.Sprintf("of type %s, an interface or a union, whose values may hold a function: pass one of its types", tt))
		}
		return said(at, fmt.Sprintf("of type %s", t))
	}
	return walk(t, "")
}

// hostModule is a JS file host commands name.
type hostModule struct {
	// path is the file's own, links resolved, and rel where it is from the
	// directory of the .dang file naming it, with slashes.
	path, rel string
	// body and exports are the function body it is as (see inlineESModule),
	// and the names in it of what it exports.
	body    string
	exports map[string]string

	// id is the file's identity in a program, and used the exports the
	// program calls (see BindHostCommands).
	id   string
	used map[string]bool
}

// hostFiles are the JS files read, by path, in one check of a program or one
// binding of it: each is read and parsed once, however many calls name it. The
// next check or binding reads them again.
type hostFiles map[string]*hostFile

// hostFile is a JS file as a function's body (see inlineESModule), or why it
// can't be one. It isn't changed once read.
type hostFile struct {
	body    string
	exports map[string]string
	err     error
}

// load gives the JS file the .dang file source names file, checked: that it is
// in source's directory, or below, wherever links lead, and that it is
// JavaScript that can be a function's body, needing no other module. None of it
// runs.
func (files hostFiles) load(source, file string) (*hostModule, error) {
	dir, err := filepath.Abs(filepath.Dir(source))
	if err != nil {
		return nil, err
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	path, err := filepath.EvalSymlinks(filepath.Join(dir, filepath.FromSlash(file)))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%s doesn't exist: it is looked for beside %s", file, filepath.Base(source))
	} else if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	rel, err := filepath.Rel(dir, path)
	if err != nil || !filepath.IsLocal(rel) {
		return nil, fmt.Errorf("%s is a link out of %s's directory: a library ships the JavaScript in its own", file, filepath.Base(source))
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a file", file)
	}
	read, ok := files[path]
	if !ok {
		read = readHostFile(path)
		files[path] = read
	}
	if read.err != nil {
		return nil, fmt.Errorf("%s: %w", file, read.err)
	}
	return &hostModule{path: path, rel: filepath.ToSlash(rel), body: read.body, exports: read.exports, used: map[string]bool{}}, nil
}

func readHostFile(path string) *hostFile {
	src, err := os.ReadFile(path)
	if err != nil {
		return &hostFile{err: err}
	}
	if err := checkJSModuleSyntax(string(src)); err != nil {
		return &hostFile{err: err}
	}
	body, exports, err := inlineESModule(string(src), false)
	return &hostFile{body: body, exports: exports, err: err}
}

func (m *hostModule) checkExport(name string) error {
	if _, ok := m.exports[name]; ok {
		return nil
	}
	names := make([]string, 0, len(m.exports))
	for name := range m.exports {
		names = append(names, name)
	}
	sort.Strings(names)
	exports := "it exports nothing"
	if len(names) > 0 {
		exports = "it exports " + strings.Join(names, ", ")
	}
	return fmt.Errorf("%s doesn't export %s: %s", m.rel, name, exports)
}

// HostCommand is a call of Web's hostCommand, hostNotify or hostSource, in a program or in
// a native module it imports: an export of a JS file a page performs.
type HostCommand struct {
	// Import is what the native module calling it was first imported as, or
	// "" for the program itself.
	Import string
	// File is the JS file, as written, from the .dang file's directory, and
	// Export the function's exported name.
	File, Export string
	Location     *SourceLocation
	Source       bool // hostSource, rather than a one-shot command

	call *FunCall
}

// HostCommands are the host commands the program may send: those written in it
// and in the native modules it imports, directly or not, whether or not
// anything calls the code they are in. They are in source order, a module's
// after those of the modules it imports.
func (m *CheckedModule) HostCommands() []HostCommand {
	var cmds []HostCommand
	visited := map[*dangModule]bool{}
	// A named fragment's arguments are in each selection spreading it.
	seen := map[*FunCall]bool{}
	var visit func(name string, files []*FileBlock)
	visit = func(name string, files []*FileBlock) {
		for _, file := range files {
			file.Walk(func(n Node) bool {
				if imp, ok := n.(*ImportDecl); ok {
					if mod := imp.dangMod; mod != nil && !mod.std && !visited[mod] {
						visited[mod] = true
						visit(imp.Name.Name, mod.blocks)
					}
				}
				return true
			})
		}
		var find func(n Node) bool
		var findSelected func(fields []*FieldSelection, frags []*InlineFragment)
		find = func(n Node) bool {
			switch n := n.(type) {
			case *FunCall:
				if seen[n] {
					return false
				}
				seen[n] = true
				if n.host != nil {
					cmds = append(cmds, HostCommand{Import: name, File: n.host.module, Export: n.host.name, Location: n.GetSourceLocation(), Source: n.host.fn == "hostSource", call: n})
				}
			case *ObjectSelection:
				// A field with arguments, `Web.{{c: hostNotify(…)}}`, is a call,
				// which the selection as written, what Walk goes through, isn't.
				if n.Receiver != nil {
					n.Receiver.Walk(find)
				}
				findSelected(n.Fields, n.InlineFragments)
				return false
			}
			return true
		}
		findSelected = func(fields []*FieldSelection, frags []*InlineFragment) {
			for _, f := range fields {
				if f.InferredCall != nil {
					f.InferredCall.Walk(find)
				}
				if f.Selection != nil {
					findSelected(f.Selection.Fields, f.Selection.InlineFragments)
				}
			}
			for _, f := range frags {
				findSelected(f.Fields, nil)
			}
		}
		for _, file := range files {
			file.Walk(find)
		}
	}
	visit("", m.files)
	return cmds
}

// RefuseHostCommands returns an error at the first host command the program may
// send, if any, for a host that can't give a page its JavaScript, saying why.
func (m *CheckedModule) RefuseHostCommands(why string) error {
	cmds := m.HostCommands()
	if len(cmds) == 0 {
		return nil
	}
	return m.hostCommandError(cmds[0], fmt.Errorf("the page has to load %s for this, and %s", cmds[0].File, why))
}

// hostCommandError is err at cmd's call.
func (m *CheckedModule) hostCommandError(cmd HostCommand, err error) error {
	located := &InferError{Inner: fmt.Errorf("%s: %w", cmd.call.host.fn, err), Location: cmd.Location, Node: cmd.call}
	return withSourceText(ConvertInferError(located), m.sources)
}

// A bound program names files by the checked call (a copy made by
// evalFieldSelection shares the hostCall). An unbound program needs only
// to distinguish sources: commands still show their literal module names.
type hostBindings struct {
	bound   map[*hostCall]string
	sources map[string]string
}

// bindings gives browserless tests the same grouping as BindHostCommands,
// without generating a script, exposing absolute paths or changing shared
// library ASTs. Keep the first spelling of each file, disambiguating only
// when another directory ships a different file by that name.
func (m *CheckedModule) bindings() *hostBindings {
	if m.host != nil {
		return m.host
	}
	var names map[string]string
	var counts map[string]int
	for _, cmd := range m.HostCommands() {
		if !cmd.Source {
			continue
		}
		path := cmd.call.sourcePath()
		if names[path] != "" {
			continue
		}
		if names == nil {
			names = map[string]string{}
			counts = map[string]int{}
		}
		counts[cmd.File]++
		name := cmd.File
		if n := counts[name]; n > 1 {
			name = fmt.Sprintf("#%d/%s", n, name)
		}
		names[path] = name
	}
	if names == nil {
		return nil
	}
	return &hostBindings{sources: names}
}

func (c *FunCall) sourcePath() string {
	if c.host.path != "" || c.Loc == nil {
		return c.host.path
	}
	// A virtual filesystem: only the paths as written are available.
	return filepath.Join(filepath.Dir(c.Loc.Filename), c.host.module)
}

type hostBindingsKey struct{}

func withHostBindings(ctx context.Context, b *hostBindings) context.Context {
	if b == nil {
		return ctx
	}
	return context.WithValue(ctx, hostBindingsKey{}, b)
}

// moduleOf is the module call names on the wire, in the program b is of. A call
// that isn't one of b's would be of a handler no page has.
func (b *hostBindings) moduleOf(call *FunCall) (string, error) {
	if b.bound == nil {
		if call.host.fn == "hostSource" {
			if id, ok := b.sources[call.sourcePath()]; ok {
				return id, nil
			}
		}
		return call.host.module, nil
	}
	if id, ok := b.bound[call.host]; ok {
		return id, nil
	}
	return "", fmt.Errorf("%s: %s %s isn't one of the program's host commands: the page it was built for has no such handler", call.host.fn, call.host.module, call.host.name)
}

// BindHostCommands gives each JS file the program's host commands name an
// identity, which its commands name when it is compiled or run after, and
// returns the script defining dangCommands, the table of what they may call, or
// "" if there are none. The page loads it before client.js, which performs
// them. The program must have been read from the OS filesystem.
//
// The script holds each file once, as a function that runs when the first
// command of it is performed, and names only the exports the program calls. It
// is the same whenever the sources are, wherever they are.
func (m *CheckedModule) BindHostCommands() (string, error) {
	cmds := m.HostCommands()
	m.host = &hostBindings{bound: map[*hostCall]string{}}
	var mods []*hostModule
	byPath := map[string]*hostModule{}
	ids := map[string]bool{}
	files := hostFiles{}
	for _, cmd := range cmds {
		fail := func(err error) error {
			return m.hostCommandError(cmd, err)
		}
		if cmd.Location == nil || m.sources != nil && cmd.Import == "" {
			return "", fail(fmt.Errorf("%s can't be shipped: the program wasn't read from files", cmd.File))
		}
		mod, err := files.load(cmd.Location.Filename, cmd.File)
		if err != nil {
			return "", fail(err)
		}
		if known, ok := byPath[mod.path]; ok {
			mod = known
		} else {
			name := cmd.Import
			if name == "" {
				name = "app"
			}
			mod.id = name + "/" + mod.rel
			for n := 2; ids[mod.id]; n++ {
				mod.id = fmt.Sprintf("%s#%d/%s", name, n, mod.rel)
			}
			ids[mod.id] = true
			byPath[mod.path] = mod
			mods = append(mods, mod)
		}
		if err := mod.checkExport(cmd.Export); err != nil {
			return "", fail(err)
		}
		mod.used[cmd.Export] = true
		m.host.bound[cmd.call.host] = mod.id
	}
	if len(mods) == 0 {
		return "", nil
	}
	return hostScript(mods), nil
}

// hostScript is the script defining dangCommands, the table of mods.
func hostScript(mods []*hostModule) string {
	var b strings.Builder
	b.WriteString(`// What the app's commands may call: the exports its Dang modules name in
// hostCommand, hostNotify and hostSource, of the JavaScript they ship. Generated by dang;
// client.js looks a command's up here, and nowhere else.
var dangCommands = (() => {
"use strict";
// A module runs when a command first calls it, once, whether or not it throws.
const once = (load) => {
  let get = () => {
    try {
      const exports = Object.freeze(load());
      get = () => exports;
    } catch (err) {
      get = () => { throw err; };
    }
    return get();
  };
  return () => get();
};
return Object.freeze({
__proto__: null,
`)
	for _, mod := range mods {
		names := make([]string, 0, len(mod.used))
		for name := range mod.used {
			names = append(names, name)
		}
		sort.Strings(names)
		fmt.Fprintf(&b, "%s: once(function () {\n%s\nreturn {\n  __proto__: null,\n", jsQuote("js:"+mod.id), strings.TrimRight(mod.body, "\n"))
		for _, name := range names {
			fmt.Fprintf(&b, "  get %s() { return %s; },\n", jsQuote(name), mod.exports[name])
		}
		b.WriteString("};\n}),\n")
	}
	b.WriteString("});\n})();\n")
	return b.String()
}
