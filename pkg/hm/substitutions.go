package hm

import (
	"fmt"
	"maps"
	"slices"
)

// Subs represents a substitution mapping from type variables to types
type Subs map[TypeVariable]Type

// NewSubs creates a new substitution
func NewSubs() Subs {
	return make(Subs)
}

// Apply applies a substitution to a type
func (s Subs) Apply(t Type) Type {
	return t.Apply(s).(Type)
}

// Compose composes substitutions while checking repeated bindings for
// compatibility. When both substitutions constrain the same type variable, the
// variable is bound to the least common assignable type (preserving nullable
// taint) instead of whichever binding happened to be seen first.
func (s Subs) Compose(other Subs) (Subs, error) {
	result := make(Subs)

	// Apply other to all types in s, matching normal substitution composition.
	for tv, t := range s {
		result[tv] = t.Apply(other).(Type)
	}

	// In a fixed order, so the outcome doesn't depend on the map's.
	for _, tv := range sortedVars(other) {
		t := other[tv]
		if existing, exists := result[tv]; exists {
			merged, extraSubs, err := mergeTypes(existing, t)
			if err != nil {
				return nil, err
			}
			// A merge may widen both bindings to a common supertype,
			// which tv's bound must still admit.
			boundExtra, err := boundSubs(tv, merged)
			if err != nil {
				return nil, err
			}
			extraSubs, err = composeExtra(extraSubs, boundExtra)
			if err != nil {
				return nil, err
			}
			if len(extraSubs) > 0 {
				var err error
				result, err = result.mergeIn(extraSubs)
				if err != nil {
					return nil, err
				}
				merged = merged.Apply(extraSubs).(Type)
			}
			result[tv] = merged
			continue
		}
		result[tv] = t
	}

	return result.resolved()
}

// resolved makes s idempotent, in place: a binding that mentions another
// variable s binds is rewritten with that variable's resolved binding.
// Applying s once to a type then leaves in it no variable s binds (but for
// the cycles below).
//
// Compose merges substitutions found independently, against the same
// unsubstituted types, so what one says of a variable may mention a variable
// that only the other, or the merging of a repeated binding, pins down: `c
// := a!` from a function `id(x: a!): a!` passed for `(x: b): c`, with `a :=
// String` learned by merging its `b := a!` with another argument's `b :=
// String!`. Left like that, c is still an unknown `a!` wherever s is
// applied, which any type fits.
//
// Each binding is rewritten once, after the bindings it mentions (in a fixed
// order, so the outcome doesn't depend on the map's): resolving `d := a?`
// before `a := c!` is resolved would collapse `(c!)?` to `c` and lose that d
// may be null.
//
// Variables that stand for one another through `!` and `?` alone (`b :=
// d!, d := b!`, or a null's taint `a := a?`) are the same type up to
// nullability, so such a cycle resolves to one of them bound to its own
// non-null or nullable form, which is as resolved as it gets. A variable
// that occurs within any other part of its own binding stands for no
// finite type.
func (s Subs) resolved() (Subs, error) {
	const (
		visiting = 1
		done     = 2
	)
	state := make(map[TypeVariable]int, len(s))
	var visit func(tv TypeVariable) error
	visit = func(tv TypeVariable) error {
		if state[tv] != 0 {
			// Resolved, or a cycle back to a binding being resolved,
			// which is taken as it is.
			return nil
		}
		state[tv] = visiting
		t := s[tv]
		for _, dep := range sortedVars(t.FreeTypeVar()) {
			if _, bound := s[dep]; bound && dep != tv {
				if err := visit(dep); err != nil {
					return err
				}
			}
		}
		if s.bindsPartOf(tv, t) {
			t = t.Apply(s).(Type)
		}
		if !isOwnForm(tv, t) && occursCheck(tv, t) {
			return fmt.Errorf("occurs check failed: %s occurs in %s", tv, t)
		}
		s[tv] = t
		state[tv] = done
		return nil
	}
	for _, tv := range sortedVars(s) {
		if err := visit(tv); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// sortedVars lists the variables vars has as keys, in a fixed order.
func sortedVars[V any](vars map[TypeVariable]V) []TypeVariable {
	out := make([]TypeVariable, 0, len(vars))
	for tv := range vars {
		out = append(out, tv)
	}
	slices.Sort(out)
	return out
}

// isOwnForm reports whether t is tv itself, its non-null form or its
// nullable form.
func isOwnForm(tv TypeVariable, t Type) bool {
	if nn, ok := t.(NonNullType); ok {
		t = nn.Type
	}
	return varOf(t) == tv
}

// bindsPartOf reports whether s binds a variable t mentions, other than tv,
// the variable t is the binding of.
func (s Subs) bindsPartOf(tv TypeVariable, t Type) bool {
	for v := range t.FreeTypeVar() {
		if v == tv {
			continue
		}
		if _, bound := s[v]; bound {
			return true
		}
	}
	return false
}

// composeExtra composes two substitutions either of which may be empty.
func composeExtra(a, b Subs) (Subs, error) {
	switch {
	case len(b) == 0:
		return a, nil
	case len(a) == 0:
		return b, nil
	}
	return a.Compose(b)
}

// mergeIn adds extra, what merging a repeated binding learned, to s,
// merging each of its bindings with the one s has for the same variable.
// Such a merge may learn more in turn, which is merged in too, before the
// rest of extra (under what it learned), so no binding of extra is lost.
// extra is visited in a fixed order, so the outcome doesn't depend on the
// map's.
func (s Subs) mergeIn(extra Subs) (Subs, error) {
	result := make(Subs, len(s)+len(extra))
	for tv, t := range s {
		result[tv] = t.Apply(extra).(Type)
	}
	pending := maps.Clone(extra)
	for _, tv := range sortedVars(extra) {
		t := pending[tv]
		if existing, exists := result[tv]; exists {
			merged, moreSubs, err := mergeTypes(existing, t)
			if err != nil {
				return nil, err
			}
			boundExtra, err := boundSubs(tv, merged)
			if err != nil {
				return nil, err
			}
			moreSubs, err = composeExtra(moreSubs, boundExtra)
			if err != nil {
				return nil, err
			}
			result[tv] = merged
			if len(moreSubs) > 0 {
				if result, err = result.mergeIn(moreSubs); err != nil {
					return nil, err
				}
				for v, rest := range pending {
					pending[v] = rest.Apply(moreSubs).(Type)
				}
			}
			continue
		}
		result[tv] = t
	}
	return result, nil
}

// Clone creates a copy of the substitution
func (s Subs) Clone() Subs {
	result := make(Subs)
	maps.Copy(result, s)
	return result
}

// Add adds a substitution mapping and returns the updated substitution
func (s Subs) Add(tv TypeVariable, t Type) Subs {
	s[tv] = t
	return s
}

// Get gets a type for a type variable
func (s Subs) Get(tv TypeVariable) (Type, bool) {
	t, exists := s[tv]
	return t, exists
}

// Substitution represents a single type variable to type mapping
type Substitution struct {
	Tv TypeVariable
	T  Type
}

// Iter iterates over the substitutions
func (s Subs) Iter() []Substitution {
	var result []Substitution
	for tv, t := range s {
		result = append(result, Substitution{Tv: tv, T: t})
	}
	return result
}

// ReturnSubs is a no-op function for compatibility with object pooling
func ReturnSubs(s Subs) {
	// No-op - not implementing object pooling
}
