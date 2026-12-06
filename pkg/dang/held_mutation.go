package dang

// A mutation's data is selected where it is called. A GraphQL expression
// that starts at an import's Mutation ends in data in the same expression:
// a leaf (`Mutation.touchNode(id: x).id`) or a `{{ }}` selection that
// selects only data (`Mutation.createUser(input: i).{{ id, name }}`). Its
// result can't be a GraphQL object, interface or union, a list of them, or
// a field still to call: such a handle is lazy, and each read of it would
// build a query on the mutation's chain and send the mutation again. So
// holding one in any way, by binding it, passing it, returning it, storing
// it or showing it, is a compile error at the end of the expression.
// Nothing is inferred backwards: the expression alone decides. Where the
// expression ends is decided by each node as it is inferred: a node reading
// GraphQL ends it unless a selection or a call goes on from it (see
// markSelectedThrough, markCalled), and is checked then (checkHeldMutation).
//
// A lazy inline fragment (`.{{ ... on Post }}`) ends the expression even
// when it is selected from: it asks for the object's type with a request of
// its own, which off a mutation sends the mutation, and the selection after
// it sends it again.
//
// A mutation block's body is a description, checked by its planner, so the
// rule doesn't apply in one (see inQueryBlock).
//
// An ID that Dang reads as an object (@expectedType) is a leaf of the
// schema: the mutation answers it once, and the object is loaded by that ID
// (see graphQLResultToValue), so it may be held.

import (
	"context"
	"errors"
	"fmt"

	"github.com/vito/dang/v2/pkg/hm"
	"github.com/vito/dang/v2/pkg/introspection"
)

// heldMutationError is the error of a GraphQL object reached through a
// mutation that the expression doesn't select data from (see above).
// hint, when set, replaces PitfallHeldMutation's: see
// assertedBeforeSelection.
type heldMutationError struct {
	msg  string
	hint string
}

func (e *heldMutationError) Error() string { return e.msg }

type assertedKey struct{}

// withAssertedBeforeSelection says, to the inference of n, that a `!`
// asserts it and is selected from: `Mutation.f(…)!.{{ … }}`.
func withAssertedBeforeSelection(ctx context.Context, n Node) context.Context {
	return context.WithValue(ctx, assertedKey{}, unwrapGrouped(n))
}

// assertedBeforeSelection reports whether a `!` selected from asserts n
// (see withAssertedBeforeSelection).
func assertedBeforeSelection(ctx context.Context, n Node) bool {
	a, _ := ctx.Value(assertedKey{}).(Node)
	return sameNode(a, unwrapGrouped(n))
}

// heldMutationPitfall is PitfallHeldMutation, its hint fit to err.
func heldMutationPitfall(err error) *Pitfall {
	var held *heldMutationError
	if !errors.As(err, &held) || held.hint == "" {
		return PitfallHeldMutation
	}
	advised := *PitfallHeldMutation
	advised.Hint = held.hint
	return &advised
}

// isHeldMutation detects PitfallHeldMutation.
func isHeldMutation(err error, _ SourceLocatable) bool {
	var held *heldMutationError
	return errors.As(err, &held)
}

// checkHeldMutation refuses n, the end of a GraphQL expression whose type
// is t, when the expression starts at an import's Mutation and n doesn't
// end it in data. Where GraphQL describes queries and mutations (a query or
// mutation block) the planner decides instead.
func checkHeldMutation(ctx context.Context, n Node, t hm.Type) error {
	if inQueryBlock(ctx) || !startsAtMutation(n) {
		return nil
	}
	if o, ok := unwrapGrouped(n).(*ObjectSelection); ok {
		return heldInSelection(o)
	}
	if isGraphQLData(t) || endsAtSchemaLeaf(n) {
		return nil
	}
	what := shortSource(n, "the result")
	switch {
	case mutationEntry(n) != nil:
		return NewInferError(&heldMutationError{msg: fmt.Sprintf(
			"%s is the import's Mutation, which can't be held: a mutation is called, and its data selected, in one expression", what)}, n)
	case fnTypeOf(t) != nil:
		return NewInferError(&heldMutationError{msg: fmt.Sprintf(
			"%s is a mutation's field, which can't be held: call it, and select its data in the same expression", what)}, n)
	}
	if assertedBeforeSelection(ctx, n) {
		// `Mutation.f(…)!.{{ … }}`: the `!` holds the object, and the
		// selection after it reads it again.
		asserted := "the result asserted with `!`"
		if what != "the result" {
			asserted = "`" + what + "!`"
		}
		hint := "assert after the selection, `Mutation.f(...).{{ ... }}!`: a `!` before it ends the expression at the object, before its data is selected"
		if _, nonNull := t.(hm.NonNullType); nonNull {
			hint = "drop the `!`, which ends the expression at the object before its data is selected: the result is non-null already"
		}
		return NewInferError(&heldMutationError{msg: fmt.Sprintf(
			"%s is a %s reached through a mutation, held before its data is selected: each read of it would send the mutation again", asserted, t), hint: hint}, n)
	}
	return NewInferError(&heldMutationError{msg: fmt.Sprintf(
		"%s is a %s reached through a mutation, which can't be held: each read of it would send the mutation again", what, t)}, n)
}

// isGraphQLData reports whether a value of type t, read from GraphQL, is
// data: not a GraphQL object, nor a field still to call.
func isGraphQLData(t hm.Type) bool {
	if _, nullableFn := t.(hm.NullableFunctionType); nullableFn {
		return false
	}
	return gqlChainType(t) == nil && fnTypeOf(t) == nil
}

// endsAtSchemaLeaf reports whether n ends at a field whose schema type is a
// leaf, though Dang reads it as an object: an ID with @expectedType.
func endsAtSchemaLeaf(n Node) bool {
	var sel *Select
	switch x := unwrapGrouped(n).(type) {
	case *FunCall:
		sel, _ = unwrapGrouped(x.Fun).(*Select)
	case *Select:
		sel = x
	}
	if sel == nil || sel.gqlEntry != nil {
		return false
	}
	parent := gqlChainType(sel.Receiver.GetInferredType())
	if parent == nil {
		return false
	}
	f := gqlFieldOf(parent.SourceSchema, parent.Name(), sel.Field.Name)
	return f != nil && gqlIsLeaf(parent.SourceSchema, gqlNamed(f.TypeRef))
}

// heldInSelection refuses o, a selection ending an expression that starts
// at an import's Mutation, when it holds a GraphQL object: a field of one
// selected without its fields, or a lazy inline fragment (`... on Post`).
func heldInSelection(o *ObjectSelection) error {
	if o.Receiver == nil {
		return nil
	}
	parent := gqlChainType(o.Receiver.GetInferredType())
	if parent == nil {
		return nil
	}
	return heldInFields(parent.SourceSchema, parent.Name(), o.Fields, o.InlineFragments)
}

func heldInFields(schema *introspection.Schema, typeName string, fields []*FieldSelection, frags []*InlineFragment) error {
	for _, f := range fields {
		def := gqlFieldOf(schema, typeName, f.Name)
		if def == nil {
			continue
		}
		named := gqlNamed(def.TypeRef)
		if f.Selection != nil {
			if err := heldInFields(schema, named, f.Selection.Fields, f.Selection.InlineFragments); err != nil {
				return err
			}
			continue
		}
		if !gqlIsLeaf(schema, named) {
			return NewInferError(&heldMutationError{msg: fmt.Sprintf(
				"%s is a %s, selected without its fields: a GraphQL object reached through a mutation can't be held, as each read of it would send the mutation again", f.OutputKey(), f.GetInferredType())}, f)
		}
	}
	for _, frag := range frags {
		if len(frag.Fields) == 0 {
			return NewInferError(&heldMutationError{msg: fmt.Sprintf(
				"... on %s selects no fields: off a mutation a fragment selects data, as the object it narrows to can't be held, and finding its type would send the mutation again", frag.TypeName.Name)}, frag)
		}
		if err := heldInFields(schema, frag.TypeName.Name, frag.Fields, nil); err != nil {
			return err
		}
	}
	return nil
}
