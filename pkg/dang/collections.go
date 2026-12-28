package dang

import (
	"errors"
	"fmt"

	"github.com/vito/dang/v2/pkg/hm"
)

// Lists and maps. List[a] and Map[a] are generic types as any other: each has
// an origin with a type parameter, and `[Int!]` and `Map[Int!]` are instances
// of them, looked up, substituted into, related by variance, selected from and
// shown as instances are. `[a]` is List[a] of the builtin List, whatever a
// program declares under that name.
//
// What they are not is declared in Dang. Their values are ListValue and
// MapValue, which record what they hold (see valueInhabits), rather than
// objects of the type, and their methods are Go functions. No constructor
// makes one, so their Kind, CollectionKind, is one of its own: code that asks
// for an object, an interface, a scalar or a union isn't handed a list.
var (
	ListTypeModule = newCollectionType("List",
		"a list of values of one type, in order, written `[a]`")
	MapTypeModule = newCollectionType("Map",
		"a map from String! keys to values of one type, in the order the keys were added")

	// listVar and mapVar are the type parameters of List and Map: what a
	// method's signature writes for what its receiver holds. Any other variable
	// it writes, whatever its letter, is the method's own, picked by each call
	// (see Type.nativeScheme).
	listVar = ListTypeModule.typeParams[0]
	mapVar  = MapTypeModule.typeParams[0]
)

// newCollectionType makes the origin of List or Map. It is covariant in its
// parameter: a collection never changes, so a [Cat!] is an [Animal!], and
// `with` or `+=` through the wider type makes a new one. That is declared here
// because what a collection holds is Go's to know, not a field inference could
// read it from.
//
// A type declared in Dang has rigid parameters, which its body is checked with.
// No Dang code is checked with these, which are flexible.
func newCollectionType(name, doc string) *Type {
	t := NewType(name, CollectionKind)
	t.typeParams = []hm.TypeVariable{hm.Freshen('a')}
	t.variances = []hm.Variance{hm.Covariant}
	t.processWide = true
	t.SetTypeDocString(doc)
	return t
}

// ListOf returns the type of a list of ts, `[t]`.
func ListOf(t hm.Type) hm.Type { return ListTypeModule.Instantiate([]hm.Type{t}) }

// MapOf returns the type of a map of ts, `Map[t]`. Its keys are String!s.
func MapOf(t hm.Type) hm.Type { return MapTypeModule.Instantiate([]hm.Type{t}) }

// ListElem returns the type of the elements of t, a list type (`[a]` or
// `[a]!`), and whether it is one.
func ListElem(t hm.Type) (hm.Type, bool) { return elemOf(ListTypeModule, unwrapNonNull(t)) }

// MapElem returns the type of the values of t, a map type (`Map[a]` or
// `Map[a]!`), and whether it is one.
func MapElem(t hm.Type) (hm.Type, bool) { return elemOf(MapTypeModule, unwrapNonNull(t)) }

// elemOf returns what t holds if it is an instance of collection, without a
// `!`.
func elemOf(collection *Type, t hm.Type) (hm.Type, bool) {
	if c, ok := t.(*Type); ok && c.origin == collection {
		return c.typeArgs[0], true
	}
	return nil, false
}

// collectionElem returns what t holds if it is a list or a map, without a `!`.
func collectionElem(t hm.Type) (hm.Type, bool) {
	if c, ok := t.(*Type); ok && c.isCollection() {
		return c.typeArgs[0], true
	}
	return nil, false
}

// collectionElems returns what a and b hold if they are both lists or both
// maps, without a `!`.
func collectionElems(a, b hm.Type) (ae, be hm.Type, ok bool) {
	ac, aok := a.(*Type)
	bc, bok := b.(*Type)
	if !aok || !bok || !ac.isCollection() || ac.origin != bc.origin {
		return nil, nil, false
	}
	return ac.typeArgs[0], bc.typeArgs[0], true
}

// isCollection reports whether t is a list or map type: an instance of List or
// Map, not one of the two itself.
func (t *Type) isCollection() bool { return t.Kind == CollectionKind && t.origin != nil }

// nativeScheme reads s, a method's signature in terms of the parameter of t's
// origin, for the list or map t, with new variables for the method's own
// (reduce's accumulator `b`), as each use of a generic member has. Both are one
// substitution, so a variable t's argument holds is never taken for one of the
// method's.
func (t *Type) nativeScheme(s *hm.Scheme, args hm.Subs) *hm.Scheme {
	sig, _ := s.Type()
	free := sig.FreeTypeVar()
	subs := freshenSubs(free)
	for tv := range free {
		if arg, ok := args[tv]; ok {
			subs.Add(tv, arg)
		}
	}
	return hm.NewScheme(nil, sig.Apply(subs).(hm.Type))
}

// nativeMethod is a method of a list or a map being selected: its definition,
// and the type it takes the receiver as.
type nativeMethod struct {
	def      BuiltinDef
	receiver *Type
}

// nativeMethod returns the method of the list or map t of that name, or nil
// when there is none or t is another type. It is an error when only some lists
// or maps have the method (sort, those of non-null Ordered elements), checked
// as it is for a member that an extension adds to some instances of a type
// (see typeExtension.view), and t isn't one of them.
func (t *Type) nativeMethod(name string) (*nativeMethod, error) {
	if t == nil || !t.isCollection() {
		return nil, nil
	}
	def, found := LookupMethod(t, name)
	if !found {
		return nil, nil
	}
	if def.requires.none() {
		return &nativeMethod{def: def, receiver: t}, nil
	}
	receiver, err := requireArgs(t, []paramRequirement{def.requires})
	if err != nil {
		var unmet *unmetRequirement
		if errors.As(err, &unmet) {
			return nil, fmt.Errorf("cannot %s a list of %s: %s", def.Name, unmet.arg, unmet.why())
		}
		return nil, err
	}
	return &nativeMethod{def: def, receiver: receiver}, nil
}
