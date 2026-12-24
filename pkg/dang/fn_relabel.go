package dang

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/vito/dang/v2/pkg/hm"
)

// A function value handed to a slot of a function type (a block parameter,
// a function-typed field) takes on the slot's parameter names, matched by
// position, as a block literal does: `onInput: Draft` is `onInput: { v =>
// Draft(v) }`. Its type is checked with those names, so positionally and
// contravariantly, and the value is relabeled where it is handed off (a
// Coerce's Relabel), so that callers naming the slot's parameters reach the
// value's parameters in the same positions.
//
// Function types stay name-strict everywhere else (hm.Labelled): a value
// keeps its own names until it meets an expected function type, and then
// has that type's.

// relabelFn returns have, the type of a function value, with the parameter
// names of the function type want expects of it, by position, and the
// renaming (have's name to want's) when it takes any: when both are
// functions taking as many parameters, named differently. Whether the
// relabeled type fits want is for the caller to check.
func relabelFn(have, want hm.Type) (hm.Type, map[string]string, bool) {
	var haveFn *hm.FunctionType
	nullable := false
	switch t := have.(type) {
	case *hm.FunctionType:
		haveFn = t
	case hm.NullableFunctionType:
		haveFn, nullable = t.Fn, true
	default:
		return nil, nil, false
	}
	wantFn := fnTypeOf(want)
	if wantFn == nil {
		return nil, nil, false
	}
	haveRec, ok := haveFn.Arg().(*RecordType)
	if !ok {
		return nil, nil, false
	}
	wantRec, ok := wantFn.Arg().(*RecordType)
	if !ok || len(haveRec.Fields) != len(wantRec.Fields) || haveRec.SameLabels(wantRec) {
		return nil, nil, false
	}
	rename := make(map[string]string, len(haveRec.Fields))
	for i, f := range haveRec.Fields {
		if to := wantRec.Fields[i].Key; to != f.Key {
			rename[f.Key] = to
		}
	}
	rec := relabelRecord(haveRec, rename)
	rec.Trailing = wantRec.Trailing
	var out hm.Type = haveFn.WithArg(rec)
	if nullable {
		out = hm.NullableFunctionType{Fn: out.(*hm.FunctionType)}
	}
	return out, rename, true
}

// relabelRecord returns rec, a parameter list, with its parameters renamed
// as rename says.
func relabelRecord(rec *RecordType, rename map[string]string) *RecordType {
	name := func(k string) string {
		if to, ok := rename[k]; ok {
			return to
		}
		return k
	}
	out := rec.Clone().(*RecordType)
	out.Named = rec.Named
	for i := range out.Fields {
		out.Fields[i].Key = name(out.Fields[i].Key)
	}
	renameSet := func(m map[string]bool) map[string]bool {
		if m == nil {
			return nil
		}
		cp := make(map[string]bool, len(m))
		for k, v := range m {
			cp[name(k)] = v
		}
		return cp
	}
	out.Defaulted = renameSet(rec.Defaulted)
	out.Required = renameSet(rec.Required)
	out.Blocks = renameSet(rec.Blocks)
	if rec.DocStrings != nil {
		out.DocStrings = make(map[string]string, len(rec.DocStrings))
		for k, v := range rec.DocStrings {
			out.DocStrings[name(k)] = v
		}
	}
	if rec.Directives != nil {
		out.Directives = make([]Keyed[[]*DirectiveApplication], len(rec.Directives))
		for i, d := range rec.Directives {
			out.Directives[i] = Keyed[[]*DirectiveApplication]{Key: name(d.Key), Value: d.Value}
		}
	}
	return out
}

// crossedParam finds a parameter that, taking on the slot's names by
// position, would be reached by callers naming another parameter: one
// whose own name is the slot's name for a different position. It returns
// its position. Blocks and function values share this rule: names the slot
// doesn't have bind by position, and names it has must be in place.
func crossedParam(own, slot []string) (int, bool) {
	for i, name := range own {
		for j, s := range slot {
			if j != i && s == name && i < len(slot) {
				return i, true
			}
		}
	}
	return 0, false
}

// crossedParamError reports what crossedParam found: the parameter what
// called own, which takes the slot's name at its position, and fix, how to
// say which is which.
func crossedParamError(what, own, slot, fix string) error {
	return fmt.Errorf("%s %q takes the signature's %q; %q is a different parameter of the signature, so %s",
		what, own, slot, own, fix)
}

// paramNamesOf lists a function type's parameter names in order.
func paramNamesOf(ft *hm.FunctionType) []string {
	rec, ok := ft.Arg().(*RecordType)
	if !ok {
		return nil
	}
	names := make([]string, len(rec.Fields))
	for i, f := range rec.Fields {
		names[i] = f.Key
	}
	return names
}

// assignableFnValue is assignableForValue for a value handed off where a
// function may be expected: a function value meeting a function type with
// other parameter names is checked with those names (see relabelFn). It
// returns the renaming the value then needs (nil for none), for the
// handoff's Coerce. When the relabeled value doesn't fit either, the error
// is about the value as it is, with want made as concrete as what the two
// agree on makes it.
func assignableFnValue(env hm.Env, have, want hm.Type, value Node) (hm.Subs, map[string]string, error) {
	relabeled, rename, ok := relabelFn(have, want)
	if !ok {
		subs, err := assignableForValue(env, have, want, value)
		if err != nil {
			if misfit := fnValueMisfit(have, want); misfit != nil {
				return nil, nil, misfit
			}
		}
		return subs, nil, err
	}
	// A parameter named like another of the slot's is an error, as in a
	// block: `(to:, from:)` for `(from:, to:)` would silently take `from`
	// as its `to`.
	own, slot := paramNamesOf(fnTypeOf(have)), paramNamesOf(fnTypeOf(want))
	if i, crossed := crossedParam(own, slot); crossed {
		return nil, nil, crossedParamError("function parameter", own[i], slot[i],
			fmt.Sprintf("say which is which with a block, `{ %s => … }`, or a function of your own", strings.Join(slot, ", ")))
	}
	subs, err := assignableForValue(env, relabeled, want, value)
	if err == nil {
		return subs, rename, nil
	}
	if misfit := fnValueMisfit(have, want); misfit != nil {
		return nil, nil, misfit
	}
	// Say what doesn't fit in the value's own terms, not the slot's names.
	if _, ownErr := assignableForValue(env, have, want, value); ownErr != nil {
		err = ownErr
	}
	return nil, nil, err
}

// fnValueMisfit explains a function value of type have not fitting want, a
// function type, or returns nil when either isn't a function. It says why:
// the parameter counts differ, a parameter can't take what is passed in its
// position, or the result isn't what is expected. want is shown with the
// type variables its result shares with have's bound, so `onInput: Count`
// reads as not fitting a (value: String!): Count!, not an unknown `m`.
func fnValueMisfit(have, want hm.Type) error {
	var haveFn *hm.FunctionType
	switch t := have.(type) {
	case *hm.FunctionType:
		haveFn = t
	case hm.NullableFunctionType:
		// A possibly-null function into a slot that may be null: what
		// doesn't fit is the function.
		if _, slotNullable := want.(hm.NullableFunctionType); !slotNullable {
			return nil
		}
		haveFn = t.Fn
	default:
		return nil
	}
	wantFn := fnTypeOf(want)
	if wantFn == nil {
		return nil
	}
	haveRec, ok := haveFn.Arg().(*RecordType)
	if !ok {
		return nil
	}
	wantRec, ok := wantFn.Arg().(*RecordType)
	if !ok {
		return nil
	}
	if subs, err := hm.AssignableUncommitted(haveFn.Ret(false), wantFn.Ret(false)); err == nil && len(subs) > 0 {
		wantFn = wantFn.Apply(subs).(*hm.FunctionType)
		wantRec = wantFn.Arg().(*RecordType)
	}
	if misfit := omittedArgMisfit(have, wantFn); misfit != nil {
		return misfit
	}
	prefix := fmt.Sprintf("cannot use %s as %s", have, wantFn)
	if len(haveRec.Fields) != len(wantRec.Fields) {
		return fmt.Errorf("%s: it takes %s, not %d", prefix, plural(len(haveRec.Fields), "parameter"), len(wantRec.Fields))
	}
	for i, hf := range haveRec.Fields {
		wf := wantRec.Fields[i]
		ht, _ := hf.Value.Type()
		wt, _ := wf.Value.Type()
		if _, err := hm.AssignableUncommitted(wt, ht); err != nil {
			pos := ""
			if hf.Key != wf.Key {
				pos = fmt.Sprintf(" (passed as %s)", wf.Key)
			}
			return fmt.Errorf("%s: its parameter %s takes %s, but is given %s%s", prefix, hf.Key, ht, wt, pos)
		}
	}
	if _, err := hm.AssignableUncommitted(haveFn.Ret(false), wantFn.Ret(false)); err != nil {
		return fmt.Errorf("%s: it returns %s, not %s", prefix, haveFn.Ret(false), wantFn.Ret(false))
	}
	return nil
}

// omittedArgError is why a function can't be used as a function type whose
// callers may leave out param, by the name they know it by: the type has a
// default for it, but the function doesn't, and null won't do.
type omittedArgError struct{ param string }

func (e *omittedArgError) Error() string {
	return fmt.Sprintf("callers may leave out %q, but the function needs it", e.param)
}

// differingDefaults is how two types that read the same, and are equal, can
// still not be one type.
const differingDefaults = "functions in the two types have defaults for different parameters"

// omittedArgMisfit explains have not fitting want for an argument callers of
// a function in it may leave out (see omittedArgError), or returns nil when
// that isn't why. The two types otherwise read the same.
func omittedArgMisfit(have, want hm.Type) error {
	if relabeled, _, ok := relabelFn(have, want); ok {
		have = relabeled
	}
	if !hm.FitsButForDefaults(have, want) {
		return nil
	}
	why := errors.New(differingDefaults)
	if param := omittedParam(have, want); param != "" {
		why = &omittedArgError{param}
	}
	if have.String() == want.String() {
		return fmt.Errorf("cannot use this %s here: %w", have, why)
	}
	return fmt.Errorf("cannot use %s as %s: %w", have, want, why)
}

// omittedParam names the parameter that have, which would fit want if not
// for defaults, has none for, where the two are functions or lists or maps of
// them. It is empty when the functions are deeper in the types.
func omittedParam(have, want hm.Type) string {
	if h, ok := listElem(have); ok {
		if w, ok := listElem(want); ok {
			return omittedParam(h, w)
		}
	}
	if h, ok := mapValue(have); ok {
		if w, ok := mapValue(want); ok {
			return omittedParam(h, w)
		}
	}
	haveFn, wantFn := fnTypeOf(have), fnTypeOf(want)
	if haveFn == nil || wantFn == nil {
		return ""
	}
	haveRec, ok := haveFn.Arg().(*RecordType)
	if !ok {
		return ""
	}
	wantRec, ok := wantFn.Arg().(*RecordType)
	if !ok {
		return ""
	}
	for _, f := range wantRec.Fields {
		if _, omitted := wantRec.omittable(f, haveRec); omitted {
			return f.Key
		}
	}
	return ""
}

// relabelValue gives val, a function value checked with a slot's parameter
// names (see relabelFn), those names: rename maps each of its own to the
// slot's.
func relabelValue(val Value, rename map[string]string) Value {
	if len(rename) == 0 {
		return val
	}
	name := func(k string) string {
		if to, ok := rename[k]; ok {
			return to
		}
		return k
	}
	switch v := val.(type) {
	case NullValue:
		return v
	case FunctionValue:
		// A Dang function binds the slot's names to its own, as a block
		// does (LocalArgs).
		locals := v.LocalArgs
		if len(locals) == 0 {
			locals = v.Args
		}
		args := make([]string, len(v.Args))
		for i, a := range v.Args {
			args[i] = name(a)
		}
		v.LocalArgs = locals
		v.Args = args
		if v.Defaults != nil {
			defaults := make(map[string]Node, len(v.Defaults))
			for k, d := range v.Defaults {
				defaults[name(k)] = d
			}
			v.Defaults = defaults
		}
		if v.FnType != nil {
			if rec, ok := v.FnType.Arg().(*RecordType); ok {
				v.FnType = v.FnType.WithArg(relabelRecord(rec, rename))
			}
		}
		return v
	case Callable:
		inverse := make(map[string]string, len(rename))
		for from, to := range rename {
			inverse[to] = from
		}
		return relabeledCallable{Callable: v, rename: rename, inverse: inverse}
	}
	return val
}

// relabeledCallable is a function value other than a Dang function (a
// constructor, a bound method, a builtin) taking a slot's parameter names:
// calls name its parameters as the slot does, and it calls the function
// with its own.
type relabeledCallable struct {
	Callable
	rename  map[string]string // own name -> slot's
	inverse map[string]string // slot's name -> own
}

func (r relabeledCallable) Type() hm.Type {
	t := r.Callable.Type()
	ft, ok := t.(*hm.FunctionType)
	if !ok {
		return t
	}
	rec, ok := ft.Arg().(*RecordType)
	if !ok {
		return t
	}
	return ft.WithArg(relabelRecord(rec, r.rename))
}

func (r relabeledCallable) ParameterNames() []string {
	own := r.Callable.ParameterNames()
	names := make([]string, len(own))
	for i, n := range own {
		if to, ok := r.rename[n]; ok {
			n = to
		}
		names[i] = n
	}
	return names
}

func (r relabeledCallable) Call(ctx context.Context, scope ValueScope, args map[string]Value) (Value, error) {
	own := make(map[string]Value, len(args))
	for k, v := range args {
		if from, ok := r.inverse[k]; ok {
			k = from
		}
		own[k] = v
	}
	return r.Callable.Call(ctx, scope, own)
}
