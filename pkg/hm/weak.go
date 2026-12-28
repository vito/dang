package hm

import (
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"weak"
)

// Weak type variables are the unknown parts of a mutable binding's type,
// like the element type of `let xs = []`. They are monomorphic: unlike a
// flexible variable, which every unification may bind to something else
// (and which therefore stands for any type at all), a weak variable is
// bound once, by the first unification that pins it, wherever in the
// program that happens, and is that type from then on. So `xs += [1]` makes
// xs an `[Int!]!` for every later use, and `xs += ["s"]` is an error.
//
// A weak variable's binding lives in a WeakCell, which its owner (the
// declaration that weakened it) keeps alive; variables find their cells
// through a process-wide table of weak pointers.
//
// Unification never binds a weak variable itself: it reports the binding
// in its substitution like any other, and Assignable commits it to the
// cell once the whole unification succeeds, so a failed attempt binds
// nothing. Applying any substitution resolves bound weak variables.

// weakBit marks weak type variables.
const weakBit = 1 << 61

// WeakCell holds what a weak variable has been bound to.
type WeakCell struct {
	bound atomic.Pointer[Type]
	// scope is the rigid variables in scope where the variable's binding
	// was declared: the only ones it may be bound to mention.
	scope TypeVarSet
	// open cells may be bound to any rigid variable: their variable stands
	// for an expression's own type (see NewOpenWeakVar), not a binding's,
	// so whatever rigid variable it meets is in scope where it is.
	open bool
	// perInstance are the rigid variables of scope that the binding's type
	// is read with other types in place of (see ReadPerInstance): it may
	// mention them, but hold no type that captures one.
	perInstance TypeVarSet
	// children are the cells of weak variables made for flexible variables
	// in this cell's binding; they live as long as it does.
	mu       sync.Mutex
	children []*WeakCell
}

var weakCells sync.Map // TypeVariable -> weak.Pointer[WeakCell]

// weakVars counts the weak variables ever made; while it is zero, nothing
// needs resolving.
var weakVars atomic.Int64

// NewWeakVar returns a new weak variable named like tv, and its cell. scope
// lists the rigid variables in scope where the binding it belongs to is
// declared (a generic function's own `a`, for a `let` in its body); it may
// be bound to types mentioning those, but no other rigid variable, which
// would escape the function it stands for. The caller must keep the cell
// alive as long as types mention the variable.
func NewWeakVar(tv TypeVariable, scope TypeVarSet) (TypeVariable, *WeakCell) {
	w := Freshen(tv) | weakBit
	cell := &WeakCell{scope: scope}
	weakCells.Store(w, weak.Make(cell))
	runtime.AddCleanup(cell, func(w TypeVariable) { weakCells.Delete(w) }, w)
	weakVars.Add(1)
	return w, cell
}

// NewOpenWeakVar is NewWeakVar for the unknown part of one expression's
// type, like the element type of an empty list literal `[]`, rather than of
// a binding's: there is no declaration for a rigid variable to escape from,
// since any rigid variable the expression's type meets is in scope where the
// expression is. Binding it records the type the program settles on, so the
// expression's value can be given that type when it is evaluated.
func NewOpenWeakVar(tv TypeVariable) (TypeVariable, *WeakCell) {
	w, cell := NewWeakVar(tv, nil)
	cell.open = true
	return w, cell
}

// ReadPerInstance says that the binding the cell's variable belongs to has
// its type read with other types in place of vars, rigid variables of its
// scope: a generic type's field, which each instance reads with its own
// arguments for the type's parameters. That substitution reaches the
// variables the type mentions (a `[a!]!` field is a Box[Int!]'s `[Int!]!`),
// but not the ones a type it names captures (see Capturing), which would be
// the same type for every instance: so the binding may hold no such type.
// Call it before the variable is used.
func (c *WeakCell) ReadPerInstance(vars TypeVarSet) {
	if len(vars) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.perInstance = c.perInstance.Union(vars)
}

// Capturing is a named type declared where rigid variables are in scope: a
// type declared in a generic function's body, or in a generic type's. Its
// members and its code may use those variables without the type's name
// saying so, as a record type's fields do in the open: it is a different
// type for each choice of them, and a value of it belongs to the call (or
// the instance) that made it. So wherever a rigid variable may not go, a
// type capturing it may not go either.
type Capturing interface {
	// CapturedTypeVars returns the rigid variables in scope where the type
	// is declared, or nil.
	CapturedTypeVars() TypeVarSet
}

// Captured calls visit with each rigid variable a type within t captures
// (see Capturing), and the type capturing it, until visit returns false. It
// reports whether visit never did.
func Captured(t Type, visit func(by Type, tv TypeVariable) bool) bool {
	switch v := t.(type) {
	case nil:
		return true
	case TypeVariable:
		if b, ok := v.weakBinding(); ok {
			return Captured(b, visit)
		}
		return true
	case NullableTypeVariable:
		if b, ok := v.TypeVariable.weakBinding(); ok {
			return Captured(b, visit)
		}
		return true
	case *UnionType:
		// A union lists no components in Types.
		for _, o := range v.Options {
			if !Captured(o, visit) {
				return false
			}
		}
		return true
	}
	if c, ok := t.(Capturing); ok {
		for tv := range c.CapturedTypeVars() {
			if !visit(t, tv) {
				return false
			}
		}
	}
	for _, c := range t.Types() {
		if c != nil && !Captured(c, visit) {
			return false
		}
	}
	return true
}

// EscapeError reports a rigid variable bound into a weak variable declared
// outside the generic function the rigid one belongs to: mentioned by the
// type bound, or captured by a type it names (Captured, see Capturing).
type EscapeError struct {
	Rigid TypeVariable
	Type  Type
	// Captured is the type within Type that captures Rigid, when Type
	// doesn't mention it.
	Captured Type
	// PerInstance is set when Rigid is in scope where the binding is
	// declared, but the binding's type is read for other types in its
	// place (see WeakCell.ReadPerInstance).
	PerInstance bool
}

func (e EscapeError) Error() string {
	switch {
	case e.Captured == nil:
		return fmt.Sprintf("cannot use %s here: %s is a type its generic function's caller picks, and this binding is declared outside that function", e.Type, e.Rigid)
	case e.PerInstance:
		return fmt.Sprintf("cannot use %s here: %s is declared in the scope of the type parameter %s, so it is a different type for each %s, and this field has one type for every %s", e.Type, e.Captured, e.Rigid, e.Rigid, e.Rigid)
	}
	return fmt.Sprintf("cannot use %s here: %s is declared in the scope of the type variable %s, so it is a different type for each %s, and this binding is declared outside that scope", e.Type, e.Captured, e.Rigid, e.Rigid)
}

// IsWeak reports whether tv is a weak type variable.
func (tv TypeVariable) IsWeak() bool {
	return tv&weakBit != 0
}

// IsOpenWeak reports whether tv is an unbound weak variable made by
// NewOpenWeakVar (or for part of one's binding), which any rigid variable
// may be bound into. A binding whose type holds one weakens it into its own
// scope (see NewWeakVar) by binding it to one of its own.
func (tv TypeVariable) IsOpenWeak() bool {
	cell := tv.cell()
	if cell == nil || cell.bound.Load() != nil {
		return false
	}
	cell.mu.Lock()
	defer cell.mu.Unlock()
	return cell.open
}

// WeakCells returns the cells of the weak variables in t, for whoever keeps
// t to keep alive with it.
func WeakCells(t Type) []*WeakCell {
	var cells []*WeakCell
	for tv := range t.FreeTypeVar() {
		if c := tv.cell(); c != nil {
			cells = append(cells, c)
		}
	}
	return cells
}

func (tv TypeVariable) cell() *WeakCell {
	if !tv.IsWeak() {
		return nil
	}
	p, ok := weakCells.Load(tv)
	if !ok {
		return nil
	}
	return p.(weak.Pointer[WeakCell]).Value()
}

// weakBinding returns what the weak variable tv is bound to, if anything.
func (tv TypeVariable) weakBinding() (Type, bool) {
	cell := tv.cell()
	if cell == nil {
		return nil, false
	}
	t := cell.bound.Load()
	if t == nil {
		return nil, false
	}
	return *t, true
}

// prune resolves t when it is a bound weak variable, nullable, non-null or
// neither.
func prune(t Type) Type {
	for {
		switch v := t.(type) {
		case TypeVariable:
			b, ok := v.weakBinding()
			if !ok {
				return t
			}
			t = b
		case NullableTypeVariable:
			b, ok := v.TypeVariable.weakBinding()
			if !ok {
				return t
			}
			t = makeNullable(b)
		case NonNullType:
			// a! is an Int! where a is one already.
			if tv := varOf(v.Type); tv >= 0 {
				if _, ok := tv.weakBinding(); ok {
					return NonNull(v.Type)
				}
			}
			return t
		default:
			return t
		}
	}
}

// Prune returns what t is bound to when it is a bound weak variable, nullable
// or not, and t itself otherwise. Unlike ResolveWeak it doesn't look at what t
// is made of.
func Prune(t Type) Type { return prune(t) }

// ResolveWeak returns t with its bound weak variables replaced by what they
// are bound to, or t itself when it has none.
func ResolveWeak(t Type) Type {
	if t == nil || weakVars.Load() == 0 || !mentionsBoundWeak(t) {
		return t
	}
	return t.Apply(Subs{}).(Type)
}

func mentionsBoundWeak(t Type) bool {
	switch v := t.(type) {
	case TypeVariable:
		_, ok := v.weakBinding()
		return ok
	case NullableTypeVariable:
		_, ok := v.TypeVariable.weakBinding()
		return ok
	case *UnionType:
		for _, o := range v.Options {
			if mentionsBoundWeak(o) {
				return true
			}
		}
		return false
	case *FunctionType:
		return mentionsBoundWeak(v.arg) || mentionsBoundWeak(v.ret) ||
			(v.block != nil && mentionsBoundWeak(v.block))
	}
	for _, c := range t.Types() {
		if c != nil && mentionsBoundWeak(c) {
			return true
		}
	}
	return false
}

// Undecided reports whether tv is a weak variable nothing is bound to yet.
func (tv TypeVariable) Undecided() bool {
	cell := tv.cell()
	return cell != nil && cell.bound.Load() == nil
}

// weakBinding is what a substitution binds a weak variable's cell to.
type weakBinding struct {
	cell *WeakCell
	t    Type
}

// weakBindings lists what committing subs would bind (see CommitWeak). It
// fails when one would let a rigid variable escape.
func weakBindings(subs Subs) ([]weakBinding, error) {
	var bindings []weakBinding
	for tv, t := range subs {
		if !tv.IsWeak() {
			continue
		}
		cell := tv.cell()
		if cell == nil || cell.bound.Load() != nil {
			continue
		}
		t = prune(t.Apply(subs).(Type))
		if varOf(t) == tv {
			if _, nullable := t.(NullableTypeVariable); !nullable {
				continue
			}
			// `a := a?`: a may be null, whatever else it turns out to be,
			// so it is the nullable form of a new unknown (weakened below).
			t = NullableTypeVariable{TypeVariable: Freshen(tv &^ weakBit)}
		}
		cell.mu.Lock()
		scope, open, perInstance := cell.scope, cell.open, cell.perInstance
		cell.mu.Unlock()
		for fv := range t.FreeTypeVar() {
			if fv.IsRigid() && !open && !scope.Contains(fv) {
				return nil, EscapeError{Rigid: fv, Type: t}
			}
		}
		if !open {
			if escape, escapes := capturedEscape(t, scope, perInstance); escapes {
				return nil, escape
			}
		}
		bindings = append(bindings, weakBinding{cell, t})
	}
	return bindings, nil
}

// CheckWeak returns the error committing subs would fail with, if any,
// without binding anything.
func CheckWeak(subs Subs) error {
	if weakVars.Load() == 0 {
		return nil
	}
	_, err := weakBindings(subs)
	return err
}

// CommitWeak binds the weak variables subs binds, now that the unification
// producing it succeeded. Assignable and MergeTypes commit their own; a
// caller composing substitutions itself commits the result. A binding
// mentioning flexible variables weakens them too: they become part of the
// binding's one type. It fails, binding nothing, when a binding would let a
// rigid variable escape (see NewWeakVar).
func CommitWeak(subs Subs) error {
	if weakVars.Load() == 0 {
		return nil
	}
	bindings, err := weakBindings(subs)
	if err != nil {
		return err
	}
	// weakened maps each flexible variable a binding mentions to the weak
	// variable it becomes, shared by every binding mentioning it, and is
	// added to subs: whoever applies subs then has the flexible variable
	// stand for that weak one, so a later unification pinning it binds the
	// binding's part too.
	weakened := NewSubs()
	for _, b := range bindings {
		cell, t := b.cell, b.t
		for fv := range t.FreeTypeVar() {
			switch {
			case fv.IsRigid():
			case fv.IsWeak():
				// It is now part of this binding too, so it may mention
				// only what both may, and lives as long as this one.
				if other := fv.cell(); other != nil && other != cell {
					cell.mu.Lock()
					cellScope, cellOpen, cellPerInstance := cell.scope, cell.open, cell.perInstance
					cell.mu.Unlock()
					other.mu.Lock()
					other.scope, other.open = intersectScopes(other.scope, other.open, cellScope, cellOpen)
					other.perInstance = bothPerInstance(other.perInstance, cellPerInstance)
					other.mu.Unlock()
					cell.mu.Lock()
					cell.children = append(cell.children, other)
					cell.mu.Unlock()
				}
			default:
				if w, done := weakened[fv]; done {
					// Made for another binding: part of this one too.
					if other := varOf(w).cell(); other != nil && other != cell {
						cell.mu.Lock()
						cellScope, cellOpen, cellPerInstance := cell.scope, cell.open, cell.perInstance
						cell.children = append(cell.children, other)
						cell.mu.Unlock()
						other.mu.Lock()
						other.scope, other.open = intersectScopes(other.scope, other.open, cellScope, cellOpen)
						other.perInstance = bothPerInstance(other.perInstance, cellPerInstance)
						other.mu.Unlock()
					}
					continue
				}
				cell.mu.Lock()
				w, child := NewWeakVar(fv, cell.scope)
				child.open = cell.open
				child.perInstance = cell.perInstance
				cell.children = append(cell.children, child)
				cell.mu.Unlock()
				weakened.Add(fv, w)
			}
		}
	}
	for _, b := range bindings {
		cell, t := b.cell, b.t
		if len(weakened) > 0 {
			t = t.Apply(weakened).(Type)
		}
		cell.bound.CompareAndSwap(nil, &t)
	}
	if len(weakened) > 0 {
		for tv, t := range subs {
			subs[tv] = t.Apply(weakened).(Type)
		}
		for fv, w := range weakened {
			if _, bound := subs[fv]; !bound {
				subs[fv] = w
			}
		}
	}
	return nil
}

// capturedEscape reports the rigid variable that a type within t captures
// (see Capturing) and that a weak variable of that scope may not hold: one
// out of scope, or one its binding is read per instance of (see
// WeakCell.ReadPerInstance). Of several, it reports the same one each time.
func capturedEscape(t Type, scope, perInstance TypeVarSet) (EscapeError, bool) {
	var found EscapeError
	escapes := false
	Captured(t, func(by Type, tv TypeVariable) bool {
		outside := !scope.Contains(tv)
		if !outside && !perInstance.Contains(tv) {
			return true
		}
		if !escapes || tv < found.Rigid {
			found = EscapeError{Rigid: tv, Type: t, Captured: by, PerInstance: !outside}
			escapes = true
		}
		return true
	})
	return found, escapes
}

// bothPerInstance is the variables either of two cells' bindings is read
// per instance of: a variable that is part of both bindings may hold a
// type capturing none of them.
func bothPerInstance(a, b TypeVarSet) TypeVarSet {
	if len(b) == 0 {
		return a
	}
	return a.Union(b)
}

// intersectScopes is what both of two cells' scopes allow: an open one
// allows any rigid variable.
func intersectScopes(a TypeVarSet, aOpen bool, b TypeVarSet, bOpen bool) (TypeVarSet, bool) {
	switch {
	case aOpen && bOpen:
		return nil, true
	case aOpen:
		return b, false
	case bOpen:
		return a, false
	}
	return intersect(a, b), false
}

func intersect(a, b TypeVarSet) TypeVarSet {
	out := TypeVarSet{}
	for tv := range a {
		if b.Contains(tv) {
			out.Add(tv)
		}
	}
	return out
}
