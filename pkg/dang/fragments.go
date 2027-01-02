package dang

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/vito/dang/v2/pkg/hm"
)

// Named fragments (vito/dang#262): `fragment Name on Type {{ ... }}` declares
// a selection body, and `...Name` in a `{{ }}` selection stands for its
// fields. Spreads are expanded at compile time, while the selection is
// inferred (expandSelection): each spread becomes copies of the fragment's
// fields, so query building, result conversion and the JS backend only ever
// see ordinary fields, and a selection using fragments sends the query its
// hand-expanded form would.
//
// A copy remembers where it came from (spreadOrigin): its arguments are
// expressions of the fragment's declaration, inferred in its environment and
// evaluated in its scope, which the declaration binds, as a value no
// identifier can name, where it is declared (see FragmentDecl.Eval).

// SelectionItem is an item of a selection body as written: a
// *FieldSelection, an *InlineFragment or a *FragmentSpread.
type SelectionItem interface {
	GetSourceLocation() *SourceLocation
	selectionItem()
}

func (*FieldSelection) selectionItem() {}
func (*InlineFragment) selectionItem() {}
func (*FragmentSpread) selectionItem() {}

// newObjectSelection builds a selection body from its items, as parsed: its
// fields and inline fragments are the ones written, until inference expands
// its spreads.
func newObjectSelection(items []SelectionItem, loc *SourceLocation) *ObjectSelection {
	o := &ObjectSelection{Items: items, Loc: loc}
	for _, item := range items {
		switch it := item.(type) {
		case *FieldSelection:
			o.Fields = append(o.Fields, it)
		case *InlineFragment:
			o.InlineFragments = append(o.InlineFragments, it)
		}
	}
	return o
}

// selectionItemFields returns the fields among items.
func selectionItemFields(items []SelectionItem) []*FieldSelection {
	var fields []*FieldSelection
	for _, item := range items {
		if f, ok := item.(*FieldSelection); ok {
			fields = append(fields, f)
		}
	}
	return fields
}

// sourceItems returns the body as written. A selection built by code rather
// than parsed has no Items: its fields and inline fragments are its items.
func (o *ObjectSelection) sourceItems() []SelectionItem {
	if o.Items != nil {
		return o.Items
	}
	items := make([]SelectionItem, 0, len(o.Fields)+len(o.InlineFragments))
	for _, f := range o.Fields {
		items = append(items, f)
	}
	for _, f := range o.InlineFragments {
		items = append(items, f)
	}
	return items
}

// sourceItems returns the fragment's body as written (see
// ObjectSelection.sourceItems).
func (f *InlineFragment) sourceItems() []SelectionItem {
	if f.Items != nil {
		return f.Items
	}
	items := make([]SelectionItem, len(f.Fields))
	for i, field := range f.Fields {
		items[i] = field
	}
	return items
}

// FragmentSpread is `...Name` (or `...Lib.Name`) in a selection body: the
// fields of the named fragment, written in its place.
type FragmentSpread struct {
	InferredTypeHolder
	// Qualifier is the import the fragment is reached through ("Lib" in
	// `...Lib.Name`), dot-separated; empty for a fragment in scope.
	Qualifier string
	Name      *Symbol
	Loc       *SourceLocation

	// Fragment is the declaration the spread names, once inferred.
	Fragment *FragmentDecl
}

var _ Node = (*FragmentSpread)(nil)

func (s *FragmentSpread) DeclaredSymbols() []string { return nil }

func (s *FragmentSpread) ReferencedSymbols() []string {
	if s.Qualifier != "" {
		return []string{strings.Split(s.Qualifier, ".")[0]}
	}
	return []string{s.Name.Name}
}

func (s *FragmentSpread) Body() hm.Expression                { return s }
func (s *FragmentSpread) GetSourceLocation() *SourceLocation { return s.Loc }

// Spelling is the spread's fragment name as written, qualifier included.
func (s *FragmentSpread) Spelling() string {
	if s.Qualifier != "" {
		return s.Qualifier + "." + s.Name.Name
	}
	return s.Name.Name
}

// Infer is never reached: a spread is expanded by the selection holding it.
func (s *FragmentSpread) Infer(context.Context, hm.Env, hm.Fresher) (hm.Type, error) {
	return nil, NewInferError(fmt.Errorf("...%s is only valid in a selection", s.Spelling()), s)
}

func (s *FragmentSpread) Walk(fn func(Node) bool) { fn(s) }

// FragmentDecl is a named fragment: `fragment TypeRef on TypeDef depth 3 {{
// ... }}`. Its name is also a type, the record a selection of its body
// produces (a structural alias, not a nominal type).
type FragmentDecl struct {
	InferredTypeHolder
	Name *Symbol
	// TypeName and Qualifier are the type condition, as written.
	TypeName  *Symbol
	Qualifier string
	// Depth bounds a fragment that spreads itself: its body appears at most
	// this many times along any path. Nil without `depth`.
	Depth *Int
	// Selection is the body: a selection with no receiver.
	Selection  *ObjectSelection
	DocString  string
	Directives []*DirectiveApplication
	Loc        *SourceLocation

	// Alias is the type the fragment's name stands for: the record its body
	// selects from its condition, filled in once the body is inferred.
	Alias *Type
	// Condition is the type condition, resolved.
	Condition *Type

	// env is the environment the fragment is declared in, where its
	// arguments and spreads are resolved.
	env hm.Env
	// inferred is set once the body has been inferred, and failed if that
	// failed: its spreads then fail quietly, the error reported once.
	inferred, failed bool
	// selectsFragments is set when the body selects inline fragments rather
	// than fields: its name is then not a type.
	selectsFragments bool
	// hoistErr is the error declaring its name when it was hoisted, which
	// Infer doesn't report again.
	hoistErr error
	// fieldsRead is set when something reads the alias's fields before they
	// are known (see Type.noteFieldRead), or, while waitsFor is set, at all.
	fieldsRead bool
	// readsUnknown, set when the body is tried before all it may read is
	// inferred, reports whether it read something that isn't: it then has
	// no type yet, even if it type-checks.
	readsUnknown func() bool
	// needs is what the body read, once inferred.
	needs fragmentNeeds
	// waitsFor returns a function listing what the body waits for from now
	// on, for messages (see fragmentOrder.waitsFor), and whether there is an
	// order to wait in at all. Set while type bodies and variables are
	// inferred.
	waitsFor func() (waiting waitingFor, ordered bool)
}

var _ Node = (*FragmentDecl)(nil)
var _ Evaluator = (*FragmentDecl)(nil)
var _ Hoister = (*FragmentDecl)(nil)

func (f *FragmentDecl) DeclaredSymbols() []string { return []string{f.Name.Name} }

func (f *FragmentDecl) ReferencedSymbols() []string {
	syms := []string{f.conditionRoot()}
	syms = append(syms, f.Selection.bodySymbols()...)
	// Its arguments may read top-level bindings, which must be inferred
	// first.
	f.Selection.Walk(func(n Node) bool {
		switch n.(type) {
		case nil, *ObjectSelection:
			return true
		case *FragmentSpread:
			return false
		}
		syms = append(syms, n.ReferencedSymbols()...)
		return false
	})
	for _, d := range f.Directives {
		syms = append(syms, d.ReferencedSymbols()...)
	}
	return syms
}

// conditionRoot is the first name the type condition is spelled with.
func (f *FragmentDecl) conditionRoot() string {
	if f.Qualifier != "" {
		return strings.Split(f.Qualifier, ".")[0]
	}
	return f.TypeName.Name
}

// conditionSpelling is the type condition as written.
func (f *FragmentDecl) conditionSpelling() string {
	if f.Qualifier != "" {
		return f.Qualifier + "." + f.TypeName.Name
	}
	return f.TypeName.Name
}

// Signature is the declaration's head, `fragment Name on Type depth N`, as
// hover shows it.
func (f *FragmentDecl) Signature() string {
	sig := "fragment " + f.Name.Name + " on " + f.conditionSpelling()
	if f.Depth != nil {
		sig += fmt.Sprintf(" depth %d", f.Depth.Value)
	}
	return sig
}

func (f *FragmentDecl) Body() hm.Expression                { return f }
func (f *FragmentDecl) GetSourceLocation() *SourceLocation { return f.Loc }

func (f *FragmentDecl) Walk(fn func(Node) bool) {
	if !fn(f) {
		return
	}
	for _, d := range f.Directives {
		d.Walk(fn)
	}
	f.Selection.Walk(fn)
}

// namedTypeNode is the type condition as a type reference.
func (f *FragmentDecl) namedTypeNode() *NamedTypeNode {
	var base *NamedTypeNode
	if f.Qualifier != "" {
		for _, seg := range strings.Split(f.Qualifier, ".") {
			base = &NamedTypeNode{Base: base, Name: seg, Loc: f.TypeName.Loc}
		}
	}
	return &NamedTypeNode{Base: base, Name: f.TypeName.Name, Loc: f.TypeName.Loc}
}

// declare registers the fragment's name as a type in env: its alias, an
// anonymous record filled in when the body is inferred. A fragment and a
// type of one name in one scope are a redeclaration.
func (f *FragmentDecl) declare(env hm.Env) error {
	scope, ok := env.(TypeScope)
	if !ok {
		return fmt.Errorf("FragmentDecl: environment does not support types")
	}
	name := f.Name.Name
	if r, _ := utf8First(name); !unicode.IsUpper(r) {
		return NewInferError(fmt.Errorf("fragment names start with an upper-case letter, like types: %s", upperFirst(name)), f.Name)
	}
	f.env = env
	if existing, found := scope.LocalNamedType(name); found && !localTypeShadowsImport(scope, name) {
		if f.Alias != nil && existing == TypeScope(f.Alias) {
			return nil
		}
		if t, ok := existing.(*Type); ok && t.fragment != nil {
			return NewInferError(fmt.Errorf("fragment %s is already declared", name), f.Name)
		}
		return NewInferError(fmt.Errorf("fragment %s conflicts with type %s: a fragment's name is a type too", name, name), f.Name)
	}
	alias := newRecordType()
	alias.fragment = f
	alias.pendingImplements = []func() error{}
	if f.DocString != "" {
		alias.SetTypeDocString(f.DocString)
	}
	scope.AddObject(name, alias)
	f.Alias = alias
	// Nothing an earlier inference found holds of the new alias.
	f.inferred, f.failed, f.Condition = false, false, nil
	return nil
}

// awaitsFields reports whether t is a fragment's record whose fields aren't
// known: its body isn't inferred yet, or failed. The record then holds no
// fields, which says nothing about it, so that:
//
//   - it is the same type as itself alone (Eq, recordConstructor), never as
//     another record that has no fields or awaits its own;
//   - whatever reads its fields is noted (noteFieldRead), and the declaration
//     being inferred is rejected even if it type-checks, as what it found (that
//     two records don't overlap, or that no field stops one from being decoded)
//     may not hold.
//
// Handing the record on as it is reads nothing, and needs no fields.
func (t *Type) awaitsFields() bool {
	return t.fragment != nil && t.pendingImplements != nil
}

// noteFieldRead records that t's fields are being read, if they aren't known
// or the bodies beside the fragment's are being inferred (see fragmentNeeds).
func (t *Type) noteFieldRead() {
	if t.fragment != nil && (t.awaitsFields() || t.fragment.waitsFor != nil) {
		t.fragment.fieldsRead = true
	}
}

// unreadyFragmentError is reading the fields of fragments' records before
// they are known (see Type.awaitsFields).
type unreadyFragmentError struct {
	what      string // what can't be done
	fragments []*FragmentDecl
	waitsFor  []waitingFor
	// ordered is set once type bodies and variables are inferred, in some
	// order; until then only signatures are.
	ordered bool
	// defaultOf is the field without an annotation whose default was
	// inferred for a constructor's signature, if one was.
	defaultOf *FieldDecl
	// cause is how a copy of a fragment's body failed, which is what to say
	// unless the body reads a member that has no type yet.
	cause error
	// moot is set once one of the fragments turns out never to have fields, if
	// other errors say all there is to (see fragmentOrder.dropMoot).
	moot bool
}

// newUnreadyFragmentError reports that what can't be done because it reads the
// fields of fragments, or fails quietly when they will never be known, for a
// reason reported elsewhere.
func newUnreadyFragmentError(what string, fragments ...*FragmentDecl) error {
	err := &unreadyFragmentError{what: what, fragments: fragments}
	for _, f := range fragments {
		if f.failed {
			return &poisonedError{Name: f.Name.Name}
		}
		if f.waitsFor == nil {
			continue
		}
		waiting, ordered := f.waitsFor()
		if !ordered {
			return &poisonedError{Name: f.Name.Name}
		}
		err.ordered = true
		err.waitsFor = append(err.waitsFor, waiting)
	}
	return err
}

// Error says how to have the fragments inferred first when annotations would:
// on the variables and members they wait for, whose types are known by the
// time the message is shown, though not when the error is found; or on the
// field whose default reads them, which then waits for them.
func (e *unreadyFragmentError) Error() string {
	names := make([]string, len(e.fragments))
	for i, f := range e.fragments {
		names[i] = f.Name.Name
	}
	msg := e.what + ": the fields of "
	if len(names) == 1 {
		msg += "fragment " + names[0] + " aren't known here, as its body is checked later"
	} else {
		msg += "fragments " + strings.Join(names, " and ") + " aren't known here, as their bodies are checked later"
	}
	if e.defaultOf != nil && !e.ordered {
		return fmt.Sprintf("%s; annotate `%s`, so that its default is checked later too", msg, e.defaultOf.Name.Name)
	}
	var hints, members, owners []string
	annotatable := true
	add := func(list *[]string, s string) {
		if !slices.Contains(*list, s) {
			*list = append(*list, s)
		}
	}
	for _, waiting := range e.waitsFor {
		vars, late := waiting()
		for _, v := range vars {
			add(&hints, fmt.Sprintf("`%s`%s", v.Name.Name, annotationExample(v)))
		}
		for _, m := range late {
			add(&members, m.String())
			add(&owners, m.owner.Named)
			if m.field == nil {
				// A constructor takes no annotation, and annotating the
				// rest isn't enough.
				annotatable = false
				continue
			}
			add(&hints, m.String()+m.annotationExample())
		}
	}
	if e.cause != nil && len(members) == 0 {
		return fmt.Sprintf("%s; %s", msg, e.cause)
	}
	it, reads := "it", "it reads"
	if len(names) > 1 {
		it, reads = "them", "they read"
	}
	switch {
	case len(members) == 1:
		msg += fmt.Sprintf(": %s %s, which has no type until the body of %s is checked", reads, members[0], owners[0])
	case len(owners) == 1:
		msg += fmt.Sprintf(": %s %s, which have no types until the body of %s is checked", reads, strings.Join(members, " and "), owners[0])
	case len(owners) > 1:
		msg += fmt.Sprintf(": %s %s, which have no types until the bodies of %s are checked", reads, strings.Join(members, " and "), strings.Join(owners, " and "))
	}
	if len(hints) == 0 || !annotatable {
		return msg
	}
	return fmt.Sprintf("%s; annotate %s, so that checking %s needn't wait", msg, strings.Join(hints, " and "), it)
}

// unreadyMismatch explains why have doesn't go with want, as what (a format of
// the two) says, when they differ in records and the fields of one aren't
// known yet; nil otherwise.
func unreadyMismatch(what string, have, want hm.Type) error {
	unready := unreadyDifference(have, want)
	if len(unready) == 0 {
		return nil
	}
	return newUnreadyFragmentError(fmt.Sprintf(what, have, want), unready...)
}

// unreadyDifference lists the fragments whose records' fields aren't known yet
// that only one of have and want is made of, if both are made of records.
func unreadyDifference(have, want hm.Type) []*FragmentDecl {
	haveRecord, haveUnready := recordsIn(have)
	wantRecord, wantUnready := recordsIn(want)
	if !haveRecord || !wantRecord {
		return nil
	}
	// One on both sides is the same type there: something else differs.
	var unready []*FragmentDecl
	for _, rec := range haveUnready {
		if !slices.Contains(wantUnready, rec) {
			unready = append(unready, rec.fragment)
		}
	}
	for _, rec := range wantUnready {
		if !slices.Contains(haveUnready, rec) {
			unready = append(unready, rec.fragment)
		}
	}
	return unready
}

// recordsIn reports whether t is made of any anonymous record, or projection,
// which a fragment's record may be the same type as (see sameProjection), and
// lists the fragments' records it is made of whose fields aren't known.
func recordsIn(t hm.Type) (found bool, unready []*Type) {
	seen := map[*Type]bool{}
	var walk func(t hm.Type)
	walk = func(t hm.Type) {
		if t == nil {
			return
		}
		if mod, ok := t.(*Type); ok {
			if seen[mod] {
				return
			}
			seen[mod] = true
			found = found || mod.record || mod.Canonical != nil
			if mod.awaitsFields() {
				unready = append(unready, mod)
			}
		}
		parts := t.Types()
		if union, ok := t.(*hm.UnionType); ok {
			parts = union.Options
		}
		for _, part := range parts {
			walk(part)
		}
	}
	walk(t)
	return found, unready
}

// unreadyRead returns the error of form, just inferred, having read the fields
// of any of fragments, those declared beside it, before they were known; nil
// if it read none.
func unreadyRead(form Node, fragments []*FragmentDecl) error {
	var read []*FragmentDecl
	for _, f := range fragments {
		if f.fieldsRead && f.Alias.awaitsFields() {
			read = append(read, f)
		}
	}
	if len(read) == 0 {
		return nil
	}
	what := "cannot check this declaration"
	if names := form.DeclaredSymbols(); len(names) > 0 {
		what = fmt.Sprintf("cannot check `%s`", names[0])
	}
	return NewInferError(newUnreadyFragmentError(what, read...), form)
}

func utf8First(s string) (rune, int) {
	for i, r := range s {
		return r, i
	}
	return 0, 0
}

func upperFirst(s string) string {
	r, _ := utf8First(s)
	return string(unicode.ToUpper(r)) + s[len(string(r)):]
}

func (f *FragmentDecl) Hoist(ctx context.Context, env hm.Env, fresh hm.Fresher, pass int) error {
	if pass == 0 {
		f.hoistErr = f.declare(env)
		return f.hoistErr
	}
	return nil
}

// condition resolves the type condition in the declaration's environment.
func (f *FragmentDecl) condition(ctx context.Context, fresh hm.Fresher) (*Type, error) {
	if f.Condition != nil {
		return f.Condition, nil
	}
	if f.env == nil {
		return nil, &poisonedError{Name: f.Name.Name}
	}
	t, err := f.namedTypeNode().Infer(ctx, f.env, fresh)
	if err != nil {
		return nil, err
	}
	cond, ok := t.(*Type)
	if !ok || cond.fragment != nil {
		return nil, NewInferError(fmt.Errorf("fragment %s: %s is not a type a selection can be made from", f.Name.Name, f.conditionSpelling()), f.TypeName)
	}
	if cond.IsMeta() {
		cond = cond.InstanceType()
	}
	f.Condition = cond
	return cond, nil
}

// maxFragmentFields bounds the fields one selection's fragments expand to,
// so that several self-spreads, whose expansion multiplies, fail to compile
// rather than build a query of millions of fields.
const maxFragmentFields = 5000

func (f *FragmentDecl) Infer(ctx context.Context, env hm.Env, fresh hm.Fresher) (hm.Type, error) {
	return WithInferErrorHandling(f, func() (hm.Type, error) {
		if typeBodyFrom(ctx) != nil {
			return nil, NewInferError(fmt.Errorf("fragments are declared at the top level or in a block, not in a type's body"), f.Name)
		}
		if err := f.declare(env); err != nil {
			if f.hoistErr != nil {
				// Reported when it was hoisted.
				return nil, &poisonedError{Name: f.Name.Name}
			}
			return nil, err
		}
		// Spreads of a fragment that failed fail quietly: its error is
		// reported here, once.
		f.failed, f.fieldsRead = false, false
		ok := false
		defer func() { f.inferred, f.failed = true, !ok }()
		f.Condition = nil
		for _, d := range f.Directives {
			if _, err := d.Infer(ctx, env, fresh); err != nil {
				return nil, err
			}
		}
		cond, err := f.condition(ctx, fresh)
		if err != nil {
			return nil, err
		}
		if f.Depth != nil && f.Depth.Value < 1 {
			return nil, NewInferError(fmt.Errorf("fragment %s: depth must be at least 1", f.Name.Name), f.Depth)
		}
		if len(f.Selection.sourceItems()) == 0 {
			return nil, NewInferError(fmt.Errorf("fragment %s selects nothing", f.Name.Name), f.Selection)
		}

		// The body is inferred as the outermost spread of the fragment would
		// be: its own level is the first.
		x := newFragmentExpander(ctx, env)
		x.push(f)
		if err := x.selection(f.Selection, nil); err != nil {
			return nil, err
		}
		// What the body's arguments select is within the fragment too.
		ctx := withArgFragments(ctx, f)
		if f.Depth != nil && !x.recursed[f] {
			// Unless it does in an argument, where no depth bounds it.
			if _, err := f.Selection.inferOn(ctx, hm.NonNullType{Type: cond}, env, fresh); isArgumentCycle(err) {
				return nil, err
			}
			return nil, NewInferError(fmt.Errorf("fragment %s does not spread itself, so it takes no depth", f.Name.Name), f.Depth)
		}
		if len(f.Selection.Fields) == 0 && len(f.Selection.InlineFragments) == 0 {
			if f.Depth == nil {
				return nil, NewInferError(fmt.Errorf("fragment %s selects nothing", f.Name.Name), f.Selection)
			}
			// Every field selected only its spread beyond the depth.
			return nil, NewInferError(fmt.Errorf("fragment %s selects nothing at depth %d: select a field beside its spread of itself", f.Name.Name, f.Depth.Value), f.Depth)
		}

		t, err := f.Selection.inferOn(ctx, hm.NonNullType{Type: cond}, env, fresh)
		if err != nil {
			return nil, err
		}
		if f.fieldsRead {
			return nil, NewInferError(fmt.Errorf("fragment %s reads its own fields, which only its body says", f.Name.Name), f.Name)
		}
		if f.readsUnknown != nil && f.readsUnknown() {
			return nil, errReadsUnknown
		}
		f.selectsFragments = len(f.Selection.InlineFragments) > 0
		if rec, ok := unwrapNonNull(t).(*Type); ok && !f.selectsFragments {
			f.Alias.vars, f.Alias.varOrder, f.Alias.visibility = nil, nil, nil
			for name, scheme := range rec.Bindings(PrivateVisibility) {
				f.Alias.Add(name, scheme)
				f.Alias.SetVisibility(name, PublicVisibility)
			}
		}
		ok = true
		f.SetInferredType(f.Alias)
		// Check the implements clauses that saw this alias empty, in the
		// module that owns it, before a successful import can be cached.
		checks := f.Alias.pendingImplements
		f.Alias.pendingImplements = nil
		errs := &InferenceErrors{}
		for _, check := range checks {
			if err := check(); err != nil {
				errs.Add(err)
			}
		}
		if errs.HasErrors() {
			return nil, errs
		}
		// As a block's last form, the declaration is null, as Eval says.
		return hm.NullableTypeVariable{TypeVariable: fresh.Fresh()}, nil
	})
}

// Fragment returns the named fragment t is the type of (see FragmentDecl), or
// nil if it is no fragment's.
func (t *Type) Fragment() *FragmentDecl {
	return t.fragment
}

// FragmentAppliesTo reports whether f can be spread in a selection from
// values of type t (lists of them included): whether they satisfy its
// condition. Unresolved conditions and types say no.
func FragmentAppliesTo(f *FragmentDecl, t hm.Type) bool {
	if f == nil || f.Condition == nil || t == nil {
		return false
	}
	have, ok := selectionElemType(t).(*Type)
	return ok && fragmentConditionHolds(have, f.Condition)
}

// selectionElemType is the type a selection from values of type t selects
// from: t without non-null and list wrappers.
func selectionElemType(t hm.Type) hm.Type {
	for {
		elem, ok := listElementTarget(t)
		if !ok {
			break
		}
		t = elem
	}
	t = unwrapNonNull(t)
	if mod, ok := t.(*Type); ok && mod.IsMeta() {
		return mod.InstanceType()
	}
	return t
}

// sameProjection reports whether a and b, one of them named, are the same
// projection of a GraphQL type: what inline fragments select of a member of
// a union, which a fragment's name may stand for too. Each selection makes
// projections of its own, so they are compared by what they hold: two of
// one type selecting the same fields, of the same types, are one type, and
// so is one and the fragment whose fields it selected (`case (n) { pr:
// PullRequest! => shape(pr) }`, `shape(pr: PRBits!)`), as are two unions of
// such projections of one union.
func sameProjection(a, b *Type) bool {
	switch {
	case a.Canonical != nil && b.Canonical != nil:
		return canonicalModule(a) == canonicalModule(b) && hm.EqIgnoringIDs(a.AsRecord(), b.AsRecord())
	case a.Canonical != nil && b.fragment != nil && b.Named == "":
		return projectsCondition(a, b.fragment) && hm.EqIgnoringIDs(a.AsRecord(), b.AsRecord())
	case b.Canonical != nil && a.fragment != nil && a.Named == "":
		return projectsCondition(b, a.fragment) && hm.EqIgnoringIDs(a.AsRecord(), b.AsRecord())
	case a.narrowedFrom != nil && b.narrowedFrom != nil:
		if a.narrowedFrom.Named != b.narrowedFrom.Named || a.narrowedFrom.SourceSchema != b.narrowedFrom.SourceSchema {
			return false
		}
		am, bm := a.GetMembers(), b.GetMembers()
		if len(am) != len(bm) {
			return false
		}
		for i := range am {
			x, xok := am[i].(*Type)
			y, yok := bm[i].(*Type)
			if !xok || !yok || x.Named != y.Named || !x.Eq(y) {
				return false
			}
		}
		return true
	}
	return false
}

// projectsCondition reports whether p, a projection, is of the type frag's
// name is a projection of, its condition: a fragment on User doesn't stand
// for a Post's data, however alike their fields.
func projectsCondition(p *Type, frag *FragmentDecl) bool {
	return frag.Condition != nil && canonicalModule(p) == canonicalModule(frag.Condition)
}

// RecordString shows the record the fragment's name stands for, its fields
// in the order selected.
func (f *FragmentDecl) RecordString() string {
	if f.Alias == nil || f.selectsFragments {
		return ""
	}
	var fields []string
	for name, scheme := range f.Alias.Bindings(PublicVisibility) {
		t, _ := scheme.Type()
		fields = append(fields, name+": "+FormatType(t))
	}
	return "{" + strings.Join(fields, ", ") + "}"
}

// fragmentValueName is the name a fragment's declaration binds its scope to:
// no identifier spells it (see IsInternalName). It names the declaration
// itself, not just its name, so that a spread finds the declaration
// inference resolved it to, even where a later one of the same name is in
// scope (a closure called after a local fragment shadows a top-level one).
func fragmentValueName(f *FragmentDecl) string {
	return fmt.Sprintf("$fragment.%s@%p", f.Name.Name, f)
}

// fragmentValue is a fragment's declaration as a value: the scope its
// arguments are evaluated in.
type fragmentValue struct {
	decl  *FragmentDecl
	scope ValueScope
}

func (v fragmentValue) Type() hm.Type  { return v.decl.Alias }
func (v fragmentValue) String() string { return "fragment " + v.decl.Name.Name }

func (f *FragmentDecl) Eval(ctx context.Context, scope ValueScope) (Value, error) {
	// Public, so that a module's namespace carries it to its importers.
	v := fragmentValue{decl: f, scope: scope}
	scope.Bind(fragmentValueName(f), v, PublicVisibility)
	return NullValue{}, nil
}

// spreadOrigin says where a copy of a fragment's field comes from: the body
// of fragment, spread by spread, which was itself written in the body of
// outer's fragment, or in the selection being expanded when outer is nil.
type spreadOrigin struct {
	spread   *FragmentSpread
	fragment *FragmentDecl
	outer    *spreadOrigin
	// The import slots through which this spread resolved its type.
	// A parameter of the same name can't change that path at runtime.
	namespaces []string
}

// argEnv is the environment the field's arguments are inferred in: the
// fragment's declaration's, or site, the selection's, for a field written in
// the selection.
func (o *spreadOrigin) argEnv(site hm.Env) hm.Env {
	if o == nil || o.fragment.env == nil {
		return site
	}
	return o.fragment.env
}

// resolveScope checks the path to the declaration environment only when
// expansion actually reaches an argument. A type can qualify a fragment
// without providing a runtime namespace. An argument in a nested spread
// needs the whole path, including the spreads that led to that fragment.
func (o *spreadOrigin) resolveScope(site hm.Env) error {
	if o == nil || o.namespaces != nil {
		return nil
	}
	if err := o.outer.resolveScope(site); err != nil {
		return err
	}
	slots := []string{}
	if s := o.spread; s.Qualifier != "" {
		env := o.outer.argEnv(site)
		for _, name := range strings.Split(s.Qualifier, ".") {
			frame, ok := typeBindingFrame(env, name).(*Type)
			if !ok || frame.namespaceSlots[name] == "" {
				return NewInferError(fmt.Errorf("...%s: %s is not an imported namespace for the fragment's arguments", s.Spelling(), name), s)
			}
			slots = append(slots, frame.namespaceSlots[name])
			env, _ = frame.LocalNamedType(name)
		}
	}
	o.namespaces = slots
	return nil
}

// scope finds the scope the field's arguments are evaluated in, from the
// scope the selection is evaluated in: the fragment's declaration's, reached
// by the names its spreads are written with, as they were resolved.
func (o *spreadOrigin) scope(ctx context.Context, site ValueScope) (ValueScope, error) {
	if o == nil {
		return site, nil
	}
	outer, err := o.outer.scope(ctx, site)
	if err != nil {
		return nil, err
	}
	scope := outer
	for _, slot := range o.namespaces {
		v, found, err := scope.Lookup(ctx, slot)
		if err != nil {
			return nil, err
		}
		ns, ok := v.(ValueScope)
		if !found || !ok {
			return nil, fmt.Errorf("...%s: module is not in scope", o.spread.Spelling())
		}
		scope = ns
	}
	v, found, err := scope.Lookup(ctx, fragmentValueName(o.fragment))
	if err != nil {
		return nil, err
	}
	fv, ok := v.(fragmentValue)
	if !found || !ok {
		return nil, fmt.Errorf("...%s: fragment %s is not declared here", o.spread.Spelling(), o.spread.Name.Name)
	}
	return fv.scope, nil
}

// argScope is the scope the field's arguments are evaluated in, given the
// scope the selection is evaluated in (see spreadOrigin.scope). A fragment's
// declaration scope is shared, so the field gets a fork of it, as a `{{ }}`
// field does of its own.
func (f *FieldSelection) argScope(ctx context.Context, site ValueScope) (ValueScope, error) {
	if f.origin == nil || len(f.Args) == 0 {
		return site, nil
	}
	scope, err := f.origin.scope(ctx, site)
	if err != nil {
		return nil, err
	}
	return forkTaskScope(scope), nil
}

// declaration is the fragment whose scope the field's arguments are
// evaluated in, or nil for a field written in the selection. Two fields
// spread from one declaration, by whatever path, are evaluated in one scope:
// every path reaches the declaration's nearest evaluation, since the
// selection sees each fragment it spreads.
func (o *spreadOrigin) declaration() *FragmentDecl {
	if o == nil {
		return nil
	}
	return o.fragment
}

// root is the spread written in the selection itself that the field comes
// through.
func (o *spreadOrigin) root() *FragmentSpread {
	for o.outer != nil {
		o = o.outer
	}
	return o.spread
}

// describe says where a field of this origin comes from, for messages.
func (o *spreadOrigin) describe() string {
	return fmt.Sprintf("in fragment %s spread at %s", o.fragment.Name.Name, shortLoc(o.root().Loc))
}

func shortLoc(loc *SourceLocation) string {
	if loc == nil {
		return "?"
	}
	if loc.Filename == "" {
		return fmt.Sprintf("%d:%d", loc.Line, loc.Column)
	}
	return fmt.Sprintf("%s:%d:%d", filepath.Base(loc.Filename), loc.Line, loc.Column)
}

// errorNode is where an error about the field is reported: the field, or
// for a copy of a fragment's field, the spread in the selection it comes
// through, whose source is the selection's.
func (f *FieldSelection) errorNode() SourceLocatable {
	if f.origin != nil {
		return f.origin.root()
	}
	return f
}

// fieldInferError locates an error inferring the field (see itemInferError).
func fieldInferError(err error, f *FieldSelection) error {
	return itemInferError(err, f, f.origin)
}

// itemInferError locates an error inferring item, a field or inline fragment
// of a selection: at the item, or for a copy of one in a named fragment's
// body, whose origin is set, at the spread it comes through, naming the
// fragment.
func itemInferError(err error, item SelectionItem, origin *spreadOrigin) error {
	if origin == nil || isPoisoned(err) || isArgumentCycle(err) {
		// A cycle is wrong where its spread is written, not here.
		return WrapInferError(err, item)
	}
	inner := err
	var ie *InferError
	if errors.As(err, &ie) {
		inner = ie.Inner
	}
	fragment := origin.fragment
	inner = fmt.Errorf("fragment %s: %w (at %s)", fragment.Name.Name, inner, shortLoc(item.GetSourceLocation()))
	if fragment.waitsFor != nil && !fragment.failed && fragment.Alias.awaitsFields() {
		// What its body reads may have no type here only.
		var unready *unreadyFragmentError
		if errors.As(newUnreadyFragmentError("cannot spread "+fragment.Name.Name, fragment), &unready) {
			unready.cause = inner
			inner = unready
		}
	}
	return NewInferError(inner, origin.root())
}

// setMergedTypes gives the fields a merged field stands for its type, for
// the editor tooling, which finds them where they are written.
func (f *FieldSelection) setMergedTypes(t hm.Type) {
	f.SetInferredType(t)
	for _, m := range f.merged {
		m.SetInferredType(t)
	}
}

// appliedSpread is a fragment spread into a selection body, whose condition
// the body's receiver must satisfy.
type appliedSpread struct {
	spread   *FragmentSpread
	fragment *FragmentDecl
	origin   *spreadOrigin // the origin of the fragment's fields
}

// checkSpreads checks that a selection's receiver, of type rec, satisfies
// the conditions of the fragments spread into it: it is the condition,
// implements it, or is a member of it. Narrowing stays explicit: a spread
// on an interface whose condition is an implementer is an error.
func checkSpreads(ctx context.Context, spreads []appliedSpread, rec TypeScope) error {
	for _, sp := range spreads {
		cond, err := sp.fragment.condition(ctx, hm.NewSimpleFresher())
		if err != nil {
			return &poisonedError{Name: sp.fragment.Name.Name}
		}
		have, _ := rec.(*Type)
		if have != nil && fragmentConditionHolds(have, cond) {
			continue
		}
		var msg string
		switch {
		case have != nil && fragmentConditionHolds(cond, have):
			msg = fmt.Sprintf("fragment %s is on %s, which is narrower than %s; narrow it first: ... on %s {{ ...%s }}",
				sp.spread.Spelling(), cond, have, cond, sp.spread.Spelling())
		default:
			msg = fmt.Sprintf("fragment %s is on %s, but this selects from %s", sp.spread.Spelling(), cond, rec)
		}
		at := SourceLocatable(sp.spread)
		if sp.origin.outer != nil {
			msg += " (" + sp.origin.outer.describe() + ")"
			at = sp.origin.root()
		}
		return NewInferError(errors.New(msg), at)
	}
	return nil
}

// fragmentConditionHolds reports whether a value of type have satisfies a
// fragment condition cond. A schema's types match by name, so a fragment on
// a schema type works on the same type imported anywhere.
func fragmentConditionHolds(have, cond *Type) bool {
	have = canonicalModule(have)
	if have == cond {
		return true
	}
	if cond.SourceSchema != nil {
		return schemaTypeSatisfies(have, cond.Named, 0)
	}
	return satisfies(have, cond)
}

func schemaTypeSatisfies(have *Type, name string, depth int) bool {
	if have.SourceSchema == nil || depth > 32 {
		return false
	}
	if have.Named == name {
		return true
	}
	for _, s := range have.Supertypes() {
		if st, ok := s.(*Type); ok && schemaTypeSatisfies(st, name, depth+1) {
			return true
		}
	}
	return false
}

// fragmentExpander expands the named fragments of a selection.
type fragmentExpander struct {
	ctx  context.Context
	site hm.Env
	// stack holds the fragments being expanded, outermost first, and marks
	// the length of path where each was entered.
	stack []*FragmentDecl
	marks []int
	// path holds the keys of the fields from the selection to the item
	// being expanded.
	path []string
	// fields counts the fields expanded so far.
	fields int
	// recursed records the fragments that spread themselves.
	recursed map[*FragmentDecl]bool
}

func newFragmentExpander(ctx context.Context, site hm.Env) *fragmentExpander {
	return &fragmentExpander{ctx: ctx, site: site, recursed: map[*FragmentDecl]bool{}}
}

func (x *fragmentExpander) push(f *FragmentDecl) {
	x.stack = append(x.stack, f)
	x.marks = append(x.marks, len(x.path))
}

func (x *fragmentExpander) pop() {
	x.stack = x.stack[:len(x.stack)-1]
	x.marks = x.marks[:len(x.marks)-1]
}

// expandSelection computes o's fields and inline fragments from its items:
// named fragments expanded, same-keyed fields merged.
func expandSelection(ctx context.Context, o *ObjectSelection, env hm.Env) error {
	return newFragmentExpander(ctx, env).selection(o, nil)
}

// selection expands o's items, written in the body of origin's fragment (in
// the selection being expanded, when nil), into its Fields and
// InlineFragments.
func (x *fragmentExpander) selection(o *ObjectSelection, origin *spreadOrigin) error {
	fields, frags, spreads, err := x.items(o.sourceItems(), origin)
	if err != nil {
		return err
	}
	fields, err = mergeSelectionFields(fields)
	if err != nil {
		return err
	}
	frags, err = mergeInlineFragments(frags)
	if err != nil {
		return err
	}
	if len(fields) > 0 && len(frags) > 0 {
		at := SourceLocatable(o)
		if len(spreads) > 0 {
			at = spreads[0].spread
		}
		return NewInferError(fmt.Errorf("a selection selects either fields or inline fragments, not both: select the fields in each fragment"), at)
	}
	o.Fields, o.InlineFragments, o.spreads = fields, frags, spreads
	return nil
}

func (x *fragmentExpander) items(items []SelectionItem, origin *spreadOrigin) (fields []*FieldSelection, frags []*InlineFragment, spreads []appliedSpread, err error) {
	for _, item := range items {
		switch it := item.(type) {
		case *FieldSelection:
			f, keep, err := x.field(it, origin)
			if err != nil {
				return nil, nil, nil, err
			}
			if keep {
				fields = append(fields, f)
			}
		case *InlineFragment:
			fr, keep, err := x.inlineFragment(it, origin)
			if err != nil {
				return nil, nil, nil, err
			}
			if keep {
				frags = append(frags, fr)
			}
		case *FragmentSpread:
			fs, frs, sps, err := x.spread(it, origin)
			if err != nil {
				return nil, nil, nil, err
			}
			fields = append(fields, fs...)
			frags = append(frags, frs...)
			spreads = append(spreads, sps...)
		}
	}
	return fields, frags, spreads, nil
}

// field expands a field: itself, written in the selection, or a copy of a
// fragment's field. A field whose nested selection was all a fragment's
// self-spread beyond its depth is dropped, as it selects nothing.
func (x *fragmentExpander) field(f *FieldSelection, origin *spreadOrigin) (*FieldSelection, bool, error) {
	x.fields++
	if x.fields > maxFragmentFields {
		return nil, false, x.capError(f)
	}
	nf := f
	if origin != nil {
		if len(f.Args) > 0 {
			if err := origin.resolveScope(x.site); err != nil {
				return nil, false, err
			}
		}
		c := *f
		c.InferredTypeHolder = InferredTypeHolder{}
		c.keepCallable = false
		c.origin = origin
		c.merged = nil
		nf = &c
	}
	if f.Selection == nil {
		return nf, true, nil
	}
	sel := f.Selection
	if origin != nil {
		sel = &ObjectSelection{Items: f.Selection.sourceItems(), Loc: f.Selection.Loc}
	}
	x.path = append(x.path, f.OutputKey())
	err := x.selection(sel, origin)
	x.path = x.path[:len(x.path)-1]
	if err != nil {
		return nil, false, err
	}
	if len(sel.Fields) == 0 && len(sel.InlineFragments) == 0 && len(sel.sourceItems()) > 0 {
		return nil, false, nil
	}
	nf.Selection = sel
	return nf, true, nil
}

func (x *fragmentExpander) inlineFragment(fr *InlineFragment, origin *spreadOrigin) (*InlineFragment, bool, error) {
	items := fr.sourceItems()
	nf := fr
	if origin != nil {
		c := *fr
		c.Inferred = nil
		c.origin = origin
		nf = &c
	}
	if len(items) == 0 {
		// A lazy fragment (`... on User`) selects no fields.
		return nf, true, nil
	}
	fields, frags, spreads, err := x.items(items, origin)
	if err != nil {
		return nil, false, err
	}
	if len(frags) > 0 {
		at := SourceLocatable(fr)
		if len(spreads) > 0 {
			at = spreads[0].spread
		}
		return nil, false, NewInferError(fmt.Errorf("... on %s selects inline fragments, which only a selection's body may hold", fr.TypeName.Name), at)
	}
	fields, err = mergeSelectionFields(fields)
	if err != nil {
		return nil, false, err
	}
	if len(fields) == 0 {
		return nil, false, nil
	}
	nf.Fields, nf.spreads = fields, spreads
	return nf, true, nil
}

// resolve finds the fragment a spread names, in the scope it is written in.
func (x *fragmentExpander) resolve(s *FragmentSpread, origin *spreadOrigin) (*FragmentDecl, error) {
	env := origin.argEnv(x.site)
	var base *NamedTypeNode
	if s.Qualifier != "" {
		for _, seg := range strings.Split(s.Qualifier, ".") {
			base = &NamedTypeNode{Base: base, Name: seg, Loc: s.Loc}
		}
	}
	node := &NamedTypeNode{Base: base, Name: s.Name.Name, Loc: s.Name.Loc}
	t, err := node.resolve(x.ctx, env, hm.NewSimpleFresher())
	var unresolved UnresolvedTypeError
	if errors.As(err, &unresolved) {
		msg := fmt.Sprintf("fragment %s not found", s.Spelling())
		if s.Qualifier != "" {
			msg = fmt.Sprintf("fragment %s not found in %s", s.Name.Name, s.Qualifier)
		}
		if q := didYouMean(fragmentNames(env, s.Qualifier, s.Name.Name)); q != "" {
			msg += "; " + q
		}
		return nil, NewInferError(errors.New(msg), s.Name)
	}
	if err != nil {
		return nil, NewInferError(err, s.Name)
	}
	alias, ok := t.(*Type)
	if !ok || alias.fragment == nil {
		return nil, NewInferError(fmt.Errorf("%s is a type, not a fragment: spread a fragment, or narrow with ... on %s {{ ... }}", s.Spelling(), s.Spelling()), s.Name)
	}
	return alias.fragment, nil
}

// fragmentNames lists the fragments env (or the import qualifier names)
// declares, spelled like name, closest first.
func fragmentNames(env hm.Env, qualifier, name string) []string {
	scope, ok := env.(TypeScope)
	if !ok {
		return nil
	}
	if qualifier != "" {
		for _, seg := range strings.Split(qualifier, ".") {
			t, found := scope.NamedType(seg)
			if !found {
				return nil
			}
			scope = t
		}
	}
	var names []string
	for _, n := range scopeTypeNames(scope) {
		if t, ok := scope.NamedType(n); ok {
			if tt, ok := t.(*Type); ok && tt.fragment != nil {
				names = append(names, n)
			}
		}
	}
	return similarNames(name, names)
}

// spread expands `...Name` into the fields of the fragment's body. A
// fragment spreading itself (through its fields) expands its body again,
// down to its depth, where the spread expands to nothing.
func (x *fragmentExpander) spread(s *FragmentSpread, origin *spreadOrigin) ([]*FieldSelection, []*InlineFragment, []appliedSpread, error) {
	decl, err := x.resolve(s, origin)
	if err != nil {
		return nil, nil, nil, err
	}
	s.Fragment = decl
	if decl.failed {
		return nil, nil, nil, &poisonedError{Name: decl.Name.Name}
	}
	if decl.env == nil {
		decl.env = x.site
	}

	level := 0
	first := -1
	for i, d := range x.stack {
		if d == decl {
			level++
			if first < 0 {
				first = i
			}
		}
	}
	if level > 0 {
		top := x.stack[len(x.stack)-1]
		if top != decl {
			names := []string{}
			for _, d := range x.stack[first:] {
				names = append(names, d.Name.Name)
			}
			names = append(names, decl.Name.Name)
			return nil, nil, nil, NewInferError(fmt.Errorf("fragment cycle: %s; a fragment may spread itself, but not through other fragments", strings.Join(names, " -> ")), s)
		}
		x.recursed[decl] = true
		if decl.Depth == nil {
			through := strings.Join(x.path[x.marks[len(x.marks)-1]:], ".")
			if through == "" {
				return nil, nil, nil, NewInferError(fmt.Errorf("fragment %s spreads itself directly, which selects nothing new", decl.Name.Name), s)
			}
			return nil, nil, nil, NewInferError(fmt.Errorf("fragment %s spreads itself (through %s); recursive fragments need a bound: fragment %s on %s depth 3 {{ ... }}",
				decl.Name.Name, through, decl.Name.Name, decl.conditionSpelling()), s)
		}
		if int64(level) >= decl.Depth.Value {
			// Beyond the depth: nothing.
			return nil, nil, nil, nil
		}
	}

	if level == 0 {
		if err := argumentCycle(slices.Concat(argFragmentsFrom(x.ctx), x.stack), decl); err != nil {
			return nil, nil, nil, NewInferError(err, s)
		}
	}

	inner := &spreadOrigin{spread: s, fragment: decl, outer: origin}
	x.push(decl)
	fields, frags, spreads, err := x.items(decl.Selection.sourceItems(), inner)
	x.pop()
	if err != nil {
		return nil, nil, nil, err
	}
	applied := append([]appliedSpread{{spread: s, fragment: decl, origin: inner}}, spreads...)
	return fields, frags, applied, nil
}

type argFragmentsKey struct{}

// argFragmentsFrom returns the fragments whose fields' arguments are being
// inferred in ctx, outermost first, each with those it was spread through. A
// selection in an argument is expanded on its own, so its expander's stack
// holds none of them.
func argFragmentsFrom(ctx context.Context) []*FragmentDecl {
	fragments, _ := ctx.Value(argFragmentsKey{}).([]*FragmentDecl)
	return fragments
}

// withArgFragments returns ctx for inferring the arguments of fields in the
// bodies of fragments, outermost first.
func withArgFragments(ctx context.Context, fragments ...*FragmentDecl) context.Context {
	if len(fragments) == 0 {
		return ctx
	}
	return context.WithValue(ctx, argFragmentsKey{}, slices.Concat(argFragmentsFrom(ctx), fragments))
}

// fragments lists the fragments the field is in the bodies of, outermost first.
func (o *spreadOrigin) fragments() []*FragmentDecl {
	var fragments []*FragmentDecl
	for ; o != nil; o = o.outer {
		fragments = append(fragments, o.fragment)
	}
	slices.Reverse(fragments)
	return fragments
}

// argumentCycleError is a fragment coming back to itself through an argument
// of one of its fields. Unlike a spread among its fields, that has no bound:
// every copy of the field has the whole argument, whatever the depth.
type argumentCycleError struct {
	// path is the cycle, from the fragment to itself.
	path []*FragmentDecl
}

func (e *argumentCycleError) Error() string {
	const why = "which never ends, whatever the depth; select the fields the argument needs instead"
	if len(e.path) == 2 {
		return fmt.Sprintf("fragment %s spreads itself in a field's argument, %s", e.path[0].Name.Name, why)
	}
	names := make([]string, len(e.path))
	for i, d := range e.path {
		names[i] = d.Name.Name
	}
	return fmt.Sprintf("fragment cycle through a field's argument: %s, %s", strings.Join(names, " -> "), why)
}

// argumentCycle returns the error of spreading decl within path, the fragments
// being expanded or whose arguments are being inferred, if it is among them.
func argumentCycle(path []*FragmentDecl, decl *FragmentDecl) error {
	for i := len(path) - 1; i >= 0; i-- {
		if path[i] == decl {
			// A fragment spreading itself down to its depth is one step.
			return &argumentCycleError{path: append(slices.Compact(slices.Clone(path[i:])), decl)}
		}
	}
	return nil
}

func isArgumentCycle(err error) bool {
	var cycle *argumentCycleError
	return errors.As(err, &cycle)
}

func (x *fragmentExpander) capError(f *FieldSelection) error {
	var outer *FragmentDecl
	for _, d := range x.stack {
		if d.Depth != nil {
			outer = d
			break
		}
	}
	if outer == nil && len(x.stack) > 0 {
		outer = x.stack[0]
	}
	var at SourceLocatable = f
	if outer == nil {
		return NewInferError(fmt.Errorf("selection expands to more than %d fields", maxFragmentFields), at)
	}
	msg := fmt.Sprintf("fragment %s expands to more than %d fields", outer.Name.Name, maxFragmentFields)
	if outer.Depth != nil {
		msg += fmt.Sprintf(" at depth %d", outer.Depth.Value)
		at = outer.Depth
	}
	return NewInferError(errors.New(msg+"; lower its depth"), at)
}

// mergeSelectionFields merges the fields of one selection body that have one
// output key, as a GraphQL server merges them: the same field with the same
// arguments is selected once, with its nested selections merged. Anything
// else under one key is an error. Keys stay in order of first occurrence.
func mergeSelectionFields(fields []*FieldSelection) ([]*FieldSelection, error) {
	if len(fields) < 2 {
		return fields, nil
	}
	byKey := make(map[string]int, len(fields))
	out := make([]*FieldSelection, 0, len(fields))
	for _, f := range fields {
		key := f.OutputKey()
		i, dup := byKey[key]
		if !dup {
			byKey[key] = len(out)
			out = append(out, f)
			continue
		}
		merged, err := mergeField(out[i], f)
		if err != nil {
			return nil, err
		}
		out[i] = merged
	}
	return out, nil
}

func mergeField(a, b *FieldSelection) (*FieldSelection, error) {
	switch {
	case a.Name != b.Name:
		return nil, selectionConflict(a, b, fmt.Sprintf("key %q selects two fields, %s and %s", a.OutputKey(), a.Name, b.Name))
	case !sameFieldArgs(a, b):
		if argsWrittenSame(a, b, true) {
			return nil, selectionConflict(a, b, fmt.Sprintf("field %q is selected twice with its arguments read in %s and in %s", a.OutputKey(), argScopeName(b), argScopeName(a)))
		}
		return nil, selectionConflict(a, b, fmt.Sprintf("field %q is selected twice with different arguments", a.OutputKey()))
	case (a.Selection == nil) != (b.Selection == nil):
		return nil, selectionConflict(a, b, fmt.Sprintf("field %q is selected both with and without a selection", a.OutputKey()))
	}
	c := *a
	c.InferredTypeHolder = InferredTypeHolder{}
	c.merged = append(mergedSources(a), mergedSources(b)...)
	if a.Selection != nil {
		fields, err := mergeSelectionFields(append(append([]*FieldSelection{}, a.Selection.Fields...), b.Selection.Fields...))
		if err != nil {
			return nil, err
		}
		frags, err := mergeInlineFragments(append(append([]*InlineFragment{}, a.Selection.InlineFragments...), b.Selection.InlineFragments...))
		if err != nil {
			return nil, err
		}
		if len(fields) > 0 && len(frags) > 0 {
			return nil, selectionConflict(a, b, fmt.Sprintf("field %q is selected with fields and with inline fragments", a.OutputKey()))
		}
		c.Selection = &ObjectSelection{
			Fields:          fields,
			InlineFragments: frags,
			Loc:             a.Selection.Loc,
			spreads:         append(append([]appliedSpread{}, a.Selection.spreads...), b.Selection.spreads...),
		}
	}
	return &c, nil
}

func mergedSources(f *FieldSelection) []*FieldSelection {
	if len(f.merged) > 0 {
		return f.merged
	}
	return []*FieldSelection{f}
}

// mergeInlineFragments merges the inline fragments on one type.
func mergeInlineFragments(frags []*InlineFragment) ([]*InlineFragment, error) {
	if len(frags) < 2 {
		return frags, nil
	}
	byType := map[string]int{}
	out := make([]*InlineFragment, 0, len(frags))
	for _, fr := range frags {
		// By name alone, as members are resolved (see
		// resolveInlineFragmentMemberType): an imported fragment's
		// `... on Cat` is the importer's `... on Lib.Cat`.
		key := fr.TypeName.Name
		i, dup := byType[key]
		if !dup || len(fr.Fields) == 0 || len(out[i].Fields) == 0 {
			if !dup {
				byType[key] = len(out)
			}
			out = append(out, fr)
			continue
		}
		fields, err := mergeSelectionFields(append(append([]*FieldSelection{}, out[i].Fields...), fr.Fields...))
		if err != nil {
			return nil, err
		}
		c := *out[i]
		c.Inferred = nil
		c.Fields = fields
		c.spreads = append(append([]appliedSpread{}, out[i].spreads...), fr.spreads...)
		out[i] = &c
	}
	return out, nil
}

// sameFieldArgs reports whether two fields' arguments are the same, so that
// merging them selects the same thing: the same expressions, which, when
// they name anything, are written in the same scope.
func sameFieldArgs(a, b *FieldSelection) bool {
	return argsWrittenSame(a, b, a.origin.declaration() == b.origin.declaration())
}

// argScopeName names the scope a field's arguments are read in, for
// messages.
func argScopeName(f *FieldSelection) string {
	if d := f.origin.declaration(); d != nil {
		return "fragment " + d.Name.Name + "'s scope"
	}
	return "the selection's scope"
}

// argsWrittenSame reports whether two fields' arguments are written the
// same, and, unless sameScope, name nothing.
func argsWrittenSame(a, b *FieldSelection, sameScope bool) bool {
	if len(a.Args) != len(b.Args) {
		return false
	}
	same := func(x, y Keyed[Node]) bool {
		return Format(x.Value) == Format(y.Value) &&
			(sameScope || !dependsOnScope(x.Value) && !dependsOnScope(y.Value))
	}
	// Positional arguments match by position, keyword arguments by key, in
	// any order. A positional argument's Key is filled in once its field is
	// inferred, so it isn't compared.
	var aPos, bPos []Keyed[Node]
	aKw := map[string]Keyed[Node]{}
	for _, x := range a.Args {
		if x.Positional {
			aPos = append(aPos, x)
		} else {
			aKw[x.Key] = x
		}
	}
	for _, y := range b.Args {
		if y.Positional {
			bPos = append(bPos, y)
			continue
		}
		x, ok := aKw[y.Key]
		if !ok || !same(x, y) {
			return false
		}
	}
	if len(aPos) != len(bPos) {
		return false
	}
	for i := range aPos {
		if !same(aPos[i], bPos[i]) {
			return false
		}
	}
	return true
}

// dependsOnScope reports whether an expression names anything, so that its
// value depends on where it is written.
func dependsOnScope(n Node) bool {
	found := false
	n.Walk(func(n Node) bool {
		switch n.(type) {
		case *Symbol, *SelfKeyword:
			found = true
		}
		return !found
	})
	return found
}

// selectionConflict reports two fields under one key that can't be merged,
// at the second, saying where the first is.
func selectionConflict(a, b *FieldSelection, what string) error {
	here := "here"
	if b.origin != nil {
		here = "here, " + b.origin.describe()
	}
	there := "at " + shortLoc(a.Loc)
	if a.origin != nil {
		there = a.origin.describe()
	}
	return NewInferError(fmt.Errorf("%s (%s, and %s); alias one of them", what, here, there), b.errorNode())
}
