package dang

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/vito/dang/v2/pkg/hm"
)

// Redefinitions in interactive sessions.
//
// A REPL, literate docs or the playground infer and evaluate one entry at a
// time against the same top-level frame, and an entry may redefine a name an
// earlier one declared. The checker types later code against the new
// definition, so evaluation must bind it too (FieldDecl.rebind), and a
// redefined type starts afresh rather than accumulating the old one's members.
//
// Functions and types declared earlier look names up when they run, so they
// call the new definition as well, but they were checked against the old
// one. A redefinition is therefore rejected when earlier functions or types
// use the name and the new definition doesn't fit where the old one did (for
// a type: at all, since its identity changes), unless the same entry
// redefines those users too.

type sessionState struct {
	// users maps a top-level name to the functions and types declared by
	// earlier entries whose code refers to it.
	users map[string]map[string]bool
	// Declarations, imports and function writes visible to later @memoize calls.
	memoForms []Node
	// Fallback for callers without an import cache: split entries importing
	// HTML and Web must see the same HTML declarations, just as one file does.
	std sync.Map
	// entry is the entry being inferred, if any.
	entry *sessionEntry
}

// sessionEntry is one entry being inferred: what its forms declare and read
// (see session_order.go), and what they redefine, to be checked once it is
// inferred, or rolled back.
type sessionEntry struct {
	frame *Type
	env   hm.Env
	state *sessionState
	// order holds the entry's forms in source order, forms the same by node,
	// and decls those declaring a name, for each of names.
	order []*sessionForm
	forms map[Node]*sessionForm
	names []string
	decls map[string][]*sessionForm
	// before holds what the frame bound names to before the entry.
	before map[string]sessionBinding
	// types holds the redefined types, with the old ones, and freshTypes the
	// names the frame didn't bind to a type.
	types      map[string]TypeScope
	freshTypes map[string]bool
}

// beginSessionEntry prepares forms, an entry of the session whose top-level
// frame env is, for inference: it marks redefinitions and lets redefined
// types start afresh, or reports a type redefinition earlier code depends on.
func beginSessionEntry(forms []Node, env hm.Env) (*sessionEntry, error) {
	frame, ok := envFrame(env).(*Type)
	if !ok {
		return nil, nil
	}
	if frame.session == nil {
		frame.session = &sessionState{users: map[string]map[string]bool{}}
	}
	e := &sessionEntry{
		frame:      frame,
		env:        env,
		state:      frame.session,
		forms:      map[Node]*sessionForm{},
		decls:      map[string][]*sessionForm{},
		before:     map[string]sessionBinding{},
		types:      map[string]TypeScope{},
		freshTypes: map[string]bool{},
	}
	for i, form := range forms {
		name := sessionDeclName(form)
		f := &sessionForm{entry: e, pos: i, node: form, name: name}
		e.order = append(e.order, f)
		e.forms[form] = f
		if name == "" {
			continue
		}
		if len(e.decls[name]) == 0 {
			e.names = append(e.names, name)
			e.before[name] = frame.sessionBinding(name)
			if _, defined := frame.LocalNamedType(name); !defined {
				e.freshTypes[name] = true
			}
		}
		e.decls[name] = append(e.decls[name], f)
	}
	for _, form := range forms {
		// An extension's code is its type's.
		if d, ok := form.(*ExtendDecl); ok {
			if f := e.last(d.Name.Name); f != nil {
				e.forms[form] = f
			}
		}
	}
	for _, form := range forms {
		switch f := form.(type) {
		case *FieldDecl:
			// The first declaration of a name in the entry binds it whether
			// or not it is bound, if only by an assignment above to what an
			// outer scope declares. Another declares it anew only if it was
			// declared before the entry (see checkDuplicates).
			name := f.Name.Name
			if e.before[name].scheme != nil || e.decls[name][0].node == form {
				f.rebind = true
			}
		case *ObjectDecl, *ScalarDecl, *InterfaceDecl, *UnionDecl, *EnumDecl:
			name := sessionDeclName(form)
			old, defined := frame.LocalNamedType(name)
			if !defined {
				continue
			}
			if users := e.outsideUsers(name); len(users) > 0 {
				return nil, NewInferError(fmt.Errorf(
					"redefining type `%s` would leave %s using the old one; redefine %s in the same entry",
					name, describeUsers(users), describeUsers(users)), form)
			}
			e.types[name] = old
			delete(frame.objects, name)
		}
	}
	frame.session.entry = e
	return e, nil
}

// finish checks the entry's redefined declarations against the code that
// uses them, once the entry is inferred, and records what its declarations
// use.
func (e *sessionEntry) finish() error {
	if e == nil {
		return nil
	}
	names := slices.Sorted(slices.Values(e.names))
	for _, name := range names {
		users := e.outsideUsers(name)
		if len(users) == 0 || e.before[name].scheme == nil {
			continue
		}
		oldT, _ := e.before[name].scheme.Type()
		// The users may run after any of them.
		for _, f := range e.decls[name] {
			if _, ok := f.node.(*FieldDecl); !ok {
				continue
			}
			newT := f.declaredType()
			if !fitsBinding(newT, oldT) {
				return NewInferError(fmt.Errorf(
					"redefining `%s` changes its type from %s to %s, but %s, declared earlier, still uses it; keep the type, or redefine %s in the same entry",
					name, oldT, newT, describeUsers(users), describeUsers(users)), f.node)
			}
			if why := replacementKeeps(oldT, newT); why != "" {
				return NewInferError(fmt.Errorf(
					"cannot redefine `%s` so: %s, but %s, declared earlier, may pass it a block that emits, writes their state or returns from them; redefine %s in the same entry",
					name, why, describeUsers(users), describeUsers(users)), f.node)
			}
		}
	}
	return nil
}

// checkMemo checks the new sites against the entry as a whole, including
// earlier entries in this frame or a parent (a session fork).
func (e *sessionEntry) checkMemo(module []*FileBlock, imports, forms []Node) error {
	sites := memoSites(forms)
	if len(sites) == 0 {
		return nil
	}
	var scopes []*sessionState
	if e != nil {
		for f := e.frame; f != nil; f, _ = envFrame(f.Parent).(*Type) {
			if f.session != nil {
				scopes = append(scopes, f.session)
			}
		}
	}
	var visible []Node
	for _, st := range slices.Backward(scopes) {
		visible = append(visible, st.memoForms...)
	}
	visible = append(visible, imports...)
	visible = append(visible, forms...)
	files := append(slices.Clip(module), &FileBlock{Forms: visible})
	return checkMemoSites(files, sites)
}

// record notes what the entry's functions and types use, once it is in.
func (e *sessionEntry) record(imports, forms []Node) {
	if e == nil {
		return
	}
	for _, name := range e.names {
		for _, users := range e.state.users {
			delete(users, name)
		}
	}
	e.state.memoForms = append(e.state.memoForms, imports...)
	for _, form := range forms {
		user := sessionDeclName(form)
		if d, ok := form.(*ExtendDecl); ok {
			user = d.Name.Name
		}
		if _, imp := form.(*ImportDecl); imp || user != "" {
			e.state.memoForms = append(e.state.memoForms, form)
		} else {
			// Don't retain every command a visitor runs at the prompt.
			form.Walk(func(n Node) bool {
				if r, ok := n.(*Reassignment); ok && r.writeFrame != nil && fnTypeOf(r.Target.GetInferredType()) != nil {
					e.state.memoForms = append(e.state.memoForms, r)
				}
				return true
			})
		}
		if user == "" || !sessionDeclRunsLater(form) {
			continue
		}
		form.Walk(func(n Node) bool {
			sym, ok := n.(*Symbol)
			if !ok || sym.Name == user {
				return true
			}
			if _, defined := e.frame.LocalSchemeOf(sym.Name); !defined {
				return true
			}
			if e.state.users[sym.Name] == nil {
				e.state.users[sym.Name] = map[string]bool{}
			}
			e.state.users[sym.Name][user] = true
			return true
		})
	}
}

// rollback restores what the entry redefined, after it failed to check, so
// the checker keeps agreeing with the values evaluation still holds, and
// takes back what it newly declared: nothing evaluated it, and a declaration
// that failed is bound to poisonType, which later entries mustn't read as a
// failure already reported.
func (e *sessionEntry) rollback() {
	if e == nil {
		return
	}
	for _, name := range e.names {
		e.frame.setSessionBinding(name, e.before[name])
	}
	for name, old := range e.types {
		e.frame.AddObject(name, old)
	}
	for name := range e.freshTypes {
		delete(e.frame.objects, name)
	}
}

// outsideUsers lists the earlier declarations using name that this entry
// doesn't redefine.
func (e *sessionEntry) outsideUsers(name string) []string {
	var out []string
	for user := range e.state.users[name] {
		if len(e.decls[user]) == 0 {
			out = append(out, user)
		}
	}
	sort.Strings(out)
	return out
}

// usesOf lists the names that name, a function or type declared by an earlier
// entry, refers to.
func (st *sessionState) usesOf(name string) []string {
	var out []string
	for used, users := range st.users {
		if users[name] {
			out = append(out, used)
		}
	}
	sort.Strings(out)
	return out
}

func describeUsers(users []string) string {
	quoted := make([]string, len(users))
	for i, u := range users {
		quoted[i] = "`" + u + "`"
	}
	return strings.Join(quoted, ", ")
}

// sessionDeclName names what form declares, or "".
func sessionDeclName(form Node) string {
	switch f := form.(type) {
	case *FieldDecl:
		return f.Name.Name
	case *ObjectDecl:
		return f.Name.Name
	case *ScalarDecl:
		return f.Name.Name
	case *InterfaceDecl:
		return f.Name.Name
	case *UnionDecl:
		return f.Name.Name
	case *EnumDecl:
		return f.Name.Name
	}
	return ""
}

// sessionDeclRunsLater reports whether form declares code that runs after
// its entry, when it may meet later redefinitions: a function or a type.
func sessionDeclRunsLater(form Node) bool {
	switch f := form.(type) {
	case *FieldDecl:
		return f.funDecl() != nil
	case *ObjectDecl, *ScalarDecl, *ExtendDecl:
		return true
	}
	return false
}
