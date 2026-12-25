package dang

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/vito/dang/v2/pkg/hm"
)

// Named fragments among type bodies and variables. Only a fragment's body says
// what fields its record has, and it may read what other bodies infer: a
// member without an annotation, a variable, another fragment's record. What
// reads the record names the fragment, or only a function whose signature
// does, so names alone don't put the two in order; and type bodies keep their
// source order, so a fragment waiting for a later one may have to come after
// its reader.
//
// So a fragment is tried when something may read its record (before), and
// where it is placed by what it names. Trying one that reads something not
// inferred yet settles nothing: it is put off until the next reader, or until
// everything else is inferred. A fragment inferred early is thus checked
// against the same types it would be last.

// lateMember is a member of a type declared in Dang that has no type until the
// type's body is inferred: a computed field without an annotation, or a nested
// type's constructor. An earlier lookup finds nothing.
type lateMember struct {
	owner *Type
	name  string
	// field declares the member, unless it is a constructor.
	field *FieldDecl
	// read is set when the member is looked up, whether its type is known by
	// then or not.
	read bool
	// form is the index of the top-level form declaring it.
	form int
}

func (m *lateMember) known() bool {
	return m.owner.vars[m.name] != nil
}

func (m *lateMember) String() string {
	return fmt.Sprintf("`%s.%s`", m.owner.Named, m.name)
}

// annotationExample is annotationExample for the field, staying private if it
// is.
func (m *lateMember) annotationExample() string {
	example := annotationExample(m.field)
	if m.field.Visibility == PrivateVisibility {
		return strings.Replace(example, "`", "`let ", 1)
	}
	return example
}

// waitingFor lists, once everything is inferred, the variables and members
// that kept a fragment waiting (see fragmentOrder.waitsFor).
type waitingFor func() (vars []*FieldDecl, members []*lateMember)

// lateMembers lists the late members of the types forms declare, and of the
// types nested in those.
func lateMembers(forms []Node) []*lateMember {
	var late []*lateMember
	var top int
	add := func(m *lateMember) {
		if m.form = top; !m.known() {
			late = append(late, m)
		}
	}
	var visit func(owner *Type, members []Node)
	visitType := func(owner *Type, form Node) {
		var t *Type
		var body *Block
		switch d := form.(type) {
		case *ObjectDecl:
			t, body = d.Inferred, d.Value
		case *ScalarDecl:
			t, body = d.Inferred, d.Value
		}
		if t == nil || body == nil {
			return
		}
		if owner != nil {
			add(&lateMember{owner: owner, name: t.Named})
		}
		visit(t, formsWithoutNew(body))
		if statics := staticForms(body); len(statics) > 0 {
			visit(t.MetaType(), statics)
		}
	}
	visit = func(owner *Type, members []Node) {
		for _, form := range members {
			if field, ok := form.(*FieldDecl); ok {
				if field.Type_ != nil || field.funDecl() != nil {
					// Its signature failed to check, if it has no type.
					continue
				}
				add(&lateMember{owner: owner, name: field.Name.Name, field: field})
				continue
			}
			visitType(owner, form)
		}
	}
	for i, form := range forms {
		top = i
		visitType(nil, form)
	}
	return late
}

// noteMemberRead records a lookup of the member name of e, if it is a late one.
func (e *Type) noteMemberRead(name string) {
	if m := e.late[name]; m != nil {
		m.read = true
	}
}

// unnotedReads returns a function forgetting the lookups of scope's members
// made since: listing them all to suggest one reads none.
func unnotedReads(scope TypeScope) func() {
	t, ok := scope.(*Type)
	if !ok {
		return func() {}
	}
	t = t.Origin()
	var unread []*lateMember
	for _, m := range t.late {
		if !m.read {
			unread = append(unread, m)
		}
	}
	return func() {
		for _, m := range unread {
			m.read = false
		}
	}
}

// fragmentNeeds is what inferring a fragment's body looked up: the late
// members, and the other fragments whose fields it read.
type fragmentNeeds struct {
	members   []*lateMember
	fragments []*FragmentDecl
}

// fragmentOrder brings the fragments among forms forward, ahead of what reads
// their records.
type fragmentOrder struct {
	forms []scopedForm
	// deps are the forms each one names, before any cycle is cut.
	deps    map[int][]int
	index   map[*FragmentDecl]int
	settled map[int]bool
	late    []*lateMember
	// unknown are the late members without a type when the form being
	// inferred was started: its own body may give some theirs.
	unknown map[*lateMember]bool
	// infer infers form i, a fragment or a variable, if all it reads is
	// known, and settles it then.
	infer func(i int)
	// trying holds the forms being tried, and tried how many forms were
	// settled when each one last was: nothing changed until another is.
	trying map[int]bool
	tried  map[int]int
	// awaits holds a member that each form read when last tried, and that had
	// no type: until it does, trying again settles nothing.
	awaits map[int]*lateMember
	// lacking holds the errors of the forms that failed reading a fragment
	// too early, and lack something for it.
	lacking map[int]error
}

// newFragmentOrder returns nil when there is no fragment among forms. end undoes
// what it does to track what fragments read.
func newFragmentOrder(forms []scopedForm, nodes []Node, deps map[int][]int, settled map[int]bool) (o *fragmentOrder, end func()) {
	o = &fragmentOrder{
		forms:   forms,
		deps:    make(map[int][]int, len(deps)),
		index:   map[*FragmentDecl]int{},
		settled: settled,
		trying:  map[int]bool{},
		tried:   map[int]int{},
		awaits:  map[int]*lateMember{},
		lacking: map[int]error{},
	}
	for i, n := range nodes {
		if f, ok := n.(*FragmentDecl); ok {
			o.index[f] = i
		}
	}
	if len(o.index) == 0 {
		return nil, func() {}
	}
	for i, d := range deps {
		o.deps[i] = slices.Clone(d)
	}
	o.late = lateMembers(nodes)
	for _, m := range o.late {
		setIn(&m.owner.late, m.name, m)
	}
	return o, func() {
		// Whatever imports the types reads them concurrently.
		for _, m := range o.late {
			m.owner.late = nil
		}
		for f := range o.index {
			f.waitsFor = nil
		}
	}
}

// before tries what form i may read that is not inferred yet: the fragments it
// names, or that the declared types of what it names hold (a function returning
// or taking a fragment's record, an annotated variable, a type's constructor,
// members or statics), and the variables without an annotation: those using a
// fragment, which were put off if it was, or, for a form being brought forward
// itself, any.
func (o *fragmentOrder) before(ctx context.Context, i int) {
	if o == nil {
		return
	}
	for _, dep := range o.reads(ctx, i) {
		o.try(ctx, dep)
	}
}

func (o *fragmentOrder) try(ctx context.Context, i int) {
	if o.settled[i] || o.trying[i] {
		return
	}
	if n, ok := o.tried[i]; ok && n == len(o.settled) {
		return
	}
	if m := o.awaits[i]; m != nil && !m.known() {
		return
	}
	o.trying[i] = true
	defer delete(o.trying, i)
	o.before(ctx, i)
	o.tried[i] = len(o.settled)
	o.infer(i)
	delete(o.awaits, i)
	for _, m := range o.late {
		if m.read && !m.known() {
			o.awaits[i] = m
			break
		}
	}
}

// reads lists the unsettled forms that before tries for form i.
func (o *fragmentOrder) reads(ctx context.Context, i int) []int {
	_, isFragment := o.forms[i].node.(*FragmentDecl)
	var read []int
	add := func(dep int) {
		if dep != i && !o.settled[dep] && !slices.Contains(read, dep) {
			read = append(read, dep)
		}
	}
	for _, dep := range o.deps[i] {
		switch n := o.forms[dep].node.(type) {
		case *FragmentDecl:
			// Fragments in a cycle are reported as such, from the first.
			if !isFragment || !o.spreads(dep, i, map[int]bool{}) {
				add(dep)
			}
		case *FieldDecl:
			if n.Type_ == nil && (isFragment || o.trying[i] || o.usesFragment(ctx, dep, map[int]bool{})) {
				add(dep)
			}
		}
	}
	for _, dep := range o.held(ctx, i) {
		add(dep)
	}
	return read
}

// usesFragment reports whether variable i reads a fragment's record, maybe
// through other variables: it may then have been put off for the fragment.
func (o *fragmentOrder) usesFragment(ctx context.Context, i int, seen map[int]bool) bool {
	seen[i] = true
	for _, dep := range o.deps[i] {
		switch o.forms[dep].node.(type) {
		case *FragmentDecl:
			return true
		case *FieldDecl:
			if !seen[dep] && o.usesFragment(ctx, dep, seen) {
				return true
			}
		}
	}
	return len(o.held(ctx, i)) > 0
}

// held lists the fragments whose records the declared types of what form i
// names hold, or, for a type, those of what it is declared to implement. A
// type's own implements clause counts wherever the type is reached, as it may
// stand for what it implements there.
func (o *fragmentOrder) held(ctx context.Context, i int) []int {
	var held []int
	o.walkHeld(ctx, i, func(t *Type) {
		if t.fragment != nil {
			if dep, ok := o.index[t.fragment]; ok {
				held = append(held, dep)
			}
		}
	})
	slices.Sort(held)
	return held
}

// walkHeld calls fn with the types held looks for fragments in.
func (o *fragmentOrder) walkHeld(ctx context.Context, i int, fn func(*Type)) {
	form := o.forms[i]
	if form.env == nil {
		return
	}
	seen := map[*Type]bool{}
	var visit func(t *Type)
	reach := func(t hm.Type) { walkDeclaredTypes(t, seen, visit) }
	visit = func(t *Type) {
		fn(t)
		if t.fragment == nil && t.SourceSchema == nil {
			for _, super := range t.Supertypes() {
				reach(super)
			}
		}
	}
	for _, ref := range form.node.ReferencedSymbols() {
		if scheme, found := form.env.SchemeOf(ref); found && scheme != nil {
			t, _ := scheme.Type()
			reach(t)
		}
	}
	switch d := form.node.(type) {
	case *FragmentDecl:
		if cond, err := d.condition(ctx, hm.NewSimpleFresher()); err == nil {
			reach(cond)
		}
	case *ObjectDecl:
		if d.Inferred != nil {
			reach(d.Inferred)
		}
	case *InterfaceDecl:
		if d.Inferred != nil {
			reach(d.Inferred)
		}
	}
}

// spreads reports whether fragment i spreads fragment j, maybe through others.
func (o *fragmentOrder) spreads(i, j int, seen map[int]bool) bool {
	if i == j {
		return true
	}
	seen[i] = true
	for _, dep := range o.deps[i] {
		if _, ok := o.forms[dep].node.(*FragmentDecl); ok && !seen[dep] && o.spreads(dep, j, seen) {
			return true
		}
	}
	return false
}

// start forgets what was read, before a form is inferred.
func (o *fragmentOrder) start() {
	if o == nil {
		return
	}
	for f := range o.index {
		f.fieldsRead = false
	}
	o.unknown = map[*lateMember]bool{}
	for _, m := range o.late {
		m.read = false
		if !m.known() {
			o.unknown[m] = true
		}
	}
}

// readsUnknown reports whether what was inferred since start looked up a
// member, or the fields of a fragment other than self, that will only be known
// later.
func (o *fragmentOrder) readsUnknown(self *FragmentDecl) bool {
	for _, m := range o.late {
		if m.read && o.unknown[m] {
			return true
		}
	}
	for f, i := range o.index {
		if f != self && f.fieldsRead && !o.settled[i] {
			return true
		}
	}
	return false
}

// errReadsUnknown fails what is tried early though it type-checks, since it
// read something only known later (see readsUnknown).
var errReadsUnknown = errors.New("reads what isn't known yet")

// triesEarly reports whether variable i, just inferred, was only being brought
// forward and read something only known later.
func (o *fragmentOrder) triesEarly(i int) bool {
	return o != nil && o.trying[i] && o.readsUnknown(nil)
}

// waits reports whether fragment f, whose body failed to type-check with err,
// may type-check once more is inferred. No failure is taken to say otherwise:
// a type's body gives more than its members' types (the constructors and
// implements links of the types nested in it), and not finding those reads
// nothing. If the body is wrong after all, it fails again last, and what was
// said of its record in the meantime is dropped (unreadyFragmentError.moot).
func (o *fragmentOrder) waits(f *FragmentDecl, err error) bool {
	if f.Alias == nil || !f.Alias.awaitsFields() {
		// Its name is taken, or only a check waiting for its record failed.
		return false
	}
	// What it read failed for good.
	return !isPoisoned(err)
}

// failed records that form i failed for good with err. A type reading a
// fragment too early may be left without a member or a nested type's
// constructor the fragment needs, and a variable without a type: the fragment
// then fails for that, and what they said of it is still the error to report.
func (o *fragmentOrder) failed(ctx context.Context, i int, err error) {
	if o == nil {
		return
	}
	switch o.forms[i].node.(type) {
	case *FragmentDecl:
		if len(o.lacking) > 0 {
			o.blameLacking(ctx, i)
		}
	case *FieldDecl:
		o.lacking[i] = err
	default:
		if slices.ContainsFunc(o.late, func(m *lateMember) bool {
			return m.form == i && !hasKnownType(m.owner, m.name)
		}) {
			o.lacking[i] = err
		}
	}
}

// blameLacking has the errors of the lacking forms that form i names, or holds
// in its declared types, maybe through other forms, reported even though
// fragments fail.
func (o *fragmentOrder) blameLacking(ctx context.Context, i int) {
	declares := map[*Type]int{}
	for j, form := range o.forms {
		switch d := form.node.(type) {
		case *ObjectDecl:
			declares[d.Inferred] = j
		case *ScalarDecl:
			declares[d.Inferred] = j
		case *FragmentDecl:
			declares[d.Alias] = j
		}
	}
	seen := map[int]bool{}
	var visit func(int)
	visit = func(i int) {
		if seen[i] {
			return
		}
		seen[i] = true
		eachUnready(o.lacking[i], func(e *unreadyFragmentError) { e.misleads = true })
		for _, dep := range o.deps[i] {
			visit(dep)
		}
		o.walkHeld(ctx, i, func(t *Type) {
			if j, ok := declares[t.Origin()]; ok {
				visit(j)
			}
		})
	}
	visit(i)
}

// eachUnready calls fn with each unreadyFragmentError err wraps.
func eachUnready(err error, fn func(*unreadyFragmentError)) {
	switch e := err.(type) {
	case *unreadyFragmentError:
		fn(e)
	case interface{ Unwrap() []error }:
		for _, err := range e.Unwrap() {
			eachUnready(err, fn)
		}
	case interface{ Unwrap() error }:
		eachUnready(e.Unwrap(), fn)
	}
}

// noteNeeds records what fragment f, just inferred for good, read.
func (o *fragmentOrder) noteNeeds(f *FragmentDecl) {
	f.needs = fragmentNeeds{}
	for _, m := range o.late {
		if m.read {
			f.needs.members = append(f.needs.members, m)
		}
	}
	for g := range o.index {
		if g != f && g.fieldsRead {
			f.needs.fragments = append(f.needs.fragments, g)
		}
	}
	slices.SortFunc(f.needs.fragments, func(a, b *FragmentDecl) int { return o.index[a] - o.index[b] })
}

// waitsFor returns a function listing what keeps fragment i from being inferred
// now, and an annotation would declare up front: the variables that it, or a
// fragment it spreads, reads, and the late members its body looks up. Only
// inferring the body tells the latter, so ask once everything is inferred.
func (o *fragmentOrder) waitsFor(i int) waitingFor {
	settled, unknown := maps.Clone(o.settled), o.unknown
	return func() (vars []*FieldDecl, members []*lateMember) {
		seen := map[int]bool{}
		var visit func(int)
		visit = func(i int) {
			if seen[i] {
				return
			}
			seen[i] = true
			for _, dep := range o.deps[i] {
				switch n := o.forms[dep].node.(type) {
				case *FragmentDecl:
					visit(dep)
				case *FieldDecl:
					if n.Type_ == nil && !settled[dep] && !slices.Contains(vars, n) {
						vars = append(vars, n)
					}
				}
			}
			needs := o.forms[i].node.(*FragmentDecl).needs
			for _, m := range needs.members {
				if unknown[m] && !slices.Contains(members, m) {
					members = append(members, m)
				}
			}
			for _, g := range needs.fragments {
				if j := o.index[g]; !settled[j] {
					visit(j)
				}
			}
		}
		visit(i)
		return vars, members
	}
}
