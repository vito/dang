package dang

// Described calls. `&m(args)` in a type's body, or `&T.m(args)` wherever
// T's method m is visible, describes calling m on a T without calling it: a
// Call[T], data saying which method (name) with which arguments (args, a
// JSON object), whose apply calls it on whichever T it's given. The
// arguments are checked as for a call, and evaluated where the call is
// described. m must return a T!: a described call is a step from one T to
// the next, as a component's messages are.
//
// Applying one may emit whatever any of T's steps (its methods returning a
// T!) emits: see absorbApplyEmits.

import (
	"context"
	"fmt"
	"strings"

	"github.com/vito/dang/v2/pkg/hm"
)

var callTypeParam = hm.Rigid(hm.Freshen(hm.TypeVariable('t')))

// CallType is Call[t]: a call of one of t's methods, described.
var CallType = func() *Type {
	c := NewType("Call", ObjectKind)
	c.typeParams = []hm.TypeVariable{callTypeParam}
	c.variances = []hm.Variance{hm.Invariant}
	c.SetTypeDocString("a call of one of t's methods returning a t, described rather than made (`&toggle(id)`, `&Todos.toggle(id)`): " +
		"which method, with which arguments, and apply, which makes it")
	member := func(name string, t hm.Type, doc string) {
		c.Add(name, hm.NewScheme(nil, t))
		c.SetVisibility(name, PublicVisibility)
		c.SetDocString(name, doc)
	}
	member("name", NonNull(StringType), "the method called")
	member("args", NonNull(StringType), "the arguments given, as a JSON object")
	member("apply", applyFnType(callTypeParam), "the call made on target: the t its method returns")
	c.methods = map[string]bool{"apply": true}
	return c
}()

func applyFnType(t hm.Type) *hm.FunctionType {
	return hm.NewFnType(NewRecordType("", Keyed[*hm.Scheme]{Key: "target", Value: hm.NewScheme(nil, NonNull(t))}), NonNull(t))
}

// describedRecv names a described call's receiver, and describedArg its
// arguments' values, where apply makes it: no identifier spells them.
const describedRecv = "$recv"

func describedArg(i int) string { return fmt.Sprintf("$a%d", i) }

// describedCall is a FunctionRef whose operand is a call.
type describedCall struct {
	recv   *Type
	method string
	// written are the arguments as written, keyed by parameter, which
	// evaluate in that order; args are the same in the method's parameter
	// order, which keys lists, as args holds them and apply takes them.
	written []Keyed[Node]
	args    []Keyed[Node]
	keys    []string
	// apply is `$recv.method(k: $a0, ...)`.
	apply *FunCall
}

// inferDescribed checks `&m(args)` or `&T.m(args)`.
func (f *FunctionRef) inferDescribed(ctx context.Context, env hm.Env, fresh hm.Fresher, c *FunCall) (hm.Type, error) {
	var recv *Type
	var field *Symbol
	switch fun := unwrapGrouped(c.Fun).(type) {
	case *Symbol:
		self, _ := unwrapNonNull(env.GetDynamicScopeType()).(*Type)
		if self == nil {
			return nil, NewInferError(fmt.Errorf("&%s(…) describes a call of a method of the type it's written in, outside any: write &Type.%s(…)", fun.Name, fun.Name), c)
		}
		recv, field = self, fun
	case *Select:
		owner, ok := receiverTypeName(env, fun.Receiver)
		if !ok {
			return nil, NewInferError(fmt.Errorf("&%s(…) describes a call of a type's method: %s is not a type (write &%s(…) in the type's body, or &Type.%s(…))",
				strings.TrimSpace(Format(fun)), strings.TrimSpace(Format(fun.Receiver)), fun.Field.Name, fun.Field.Name), fun.Receiver)
		}
		recv, field = owner, fun.Field
	default:
		return nil, NewInferError(fmt.Errorf("& before a call describes a call of a type's method: &m(…) or &Type.m(…)"), c)
	}
	if c.BlockArg != nil {
		return nil, NewInferError(fmt.Errorf("a described call takes no block"), c.BlockArg)
	}
	if _, ok := recv.SchemeOf(field.Name); !ok {
		return nil, NewInferError(fmt.Errorf("%s has no method %q to describe a call of", recv.Named, field.Name), field)
	}

	// Neither call below is made here: what it would emit goes nowhere. Its
	// arguments are evaluated here, though: what they emit is routed on.
	outer := ctx
	held := &Effect{kind: effClosure, block: true}
	ctx = withEmitScope(ctx, &emitScope{kind: esFn, eff: held})
	self := NonNull(recv)
	callEnv := env.Clone()
	callEnv.Add(describedRecv, hm.NewScheme(nil, self))
	at := func() *Select {
		return &Select{Receiver: &Symbol{Name: describedRecv, Loc: c.Loc}, Field: &Symbol{Name: field.Name, Loc: field.Loc}, Loc: c.Loc}
	}
	check := &FunCall{Fun: at(), Args: c.Args, Loc: c.Loc}
	ret, err := check.Infer(ctx, callEnv, fresh)
	if err != nil {
		return nil, err
	}
	var errs []error
	for _, el := range held.emits {
		if el.node != Node(check) {
			routeEmit(emitScopeFrom(outer), el, emitReporter(outer, &errs))
		}
	}
	if len(errs) > 0 {
		return nil, errs[0]
	}
	if !isStepOf(ret, recv) {
		return nil, NewInferError(fmt.Errorf("&%s(…) describes a step of %s, a call returning the next %s, but %s.%s returns %s", field.Name, recv.Named, self, recv.Named, field.Name, ret), c)
	}

	d := &describedCall{recv: recv, method: field.Name, written: check.Args}
	given := map[string]Keyed[Node]{}
	for _, a := range check.Args {
		given[a.Key] = a
	}
	params := NewRecordType("")
	if ft := fnTypeOf(check.Fun.GetInferredType()); ft != nil {
		if rec, ok := ft.Arg().(*RecordType); ok {
			params = rec
		}
	}
	for _, p := range params.Fields {
		if a, ok := given[p.Key]; ok {
			d.args = append(d.args, a)
			d.keys = append(d.keys, p.Key)
		}
	}
	applyEnv := callEnv.Clone()
	var applyArgs Record
	for i, a := range d.args {
		t := a.Value.GetInferredType()
		if t == nil {
			s, _ := params.SchemeOf(a.Key)
			t, _ = s.Type()
		}
		applyEnv.Add(describedArg(i), hm.NewScheme(nil, t))
		applyArgs = append(applyArgs, Keyed[Node]{Key: a.Key, Value: &Symbol{Name: describedArg(i), Loc: c.Loc}})
	}
	d.apply = &FunCall{Fun: at(), Args: applyArgs, Loc: c.Loc}
	if _, err := d.apply.Infer(ctx, applyEnv, fresh); err != nil {
		return nil, err
	}
	f.described = d
	t := NonNull(CallType.Instantiate([]hm.Type{recv}))
	f.SetInferredType(t)
	return t, nil
}

// isStepOf reports whether t, a method's result, is a t!: the next recv.
func isStepOf(t hm.Type, recv *Type) bool {
	nn, ok := t.(hm.NonNullType)
	if !ok {
		return false
	}
	rt, ok := nn.Type.(*Type)
	return ok && rt == recv
}

// callReceiver returns T, for t a Call[T], and whether t is a Call at all.
func callReceiver(t hm.Type) (*Type, bool) {
	ct, ok := unwrapNonNull(t).(*Type)
	if !ok || ct.Origin() != CallType || len(ct.TypeArgs()) != 1 {
		return nil, false
	}
	recv, _ := unwrapNonNull(ct.TypeArgs()[0]).(*Type)
	return recv, true
}

// isApplyOf reports whether n selects a Call's apply.
func isApplyOf(n Node) bool {
	sel, ok := unwrapGrouped(n).(*Select)
	if !ok || sel.Field == nil || sel.Field.Name != "apply" || sel.Receiver == nil {
		return false
	}
	_, ok = callReceiver(sel.Receiver.GetInferredType())
	return ok
}

// absorbApplyEmits routes what c, if it's `x.apply(…)` of a Call[T] x,
// may emit: what any of T's steps does. Of a Call of a type not known
// here, a type parameter's, that is unknown, so it's refused (as is taking
// apply as a function, see FunctionRef.Infer).
func absorbApplyEmits(ctx context.Context, c *FunCall) error {
	if !isApplyOf(c.Fun) {
		return nil
	}
	recv, _ := callReceiver(unwrapGrouped(c.Fun).(*Select).Receiver.GetInferredType())
	if recv == nil {
		return NewInferError(fmt.Errorf("applying a Call of a type not known here may emit what any of its steps does, which is unknown: apply it where its type is known"), c)
	}
	for name, scheme := range recv.Bindings(PrivateVisibility) {
		t, _ := scheme.Type()
		if ft := fnTypeOf(t); ft != nil && isStepOf(ft.Ret(false), recv) {
			absorbEmits(ctx, ft, c, recv.Named+"."+name)
		}
	}
	return nil
}

// describedCall compiles d to the runtime's $call: its name, its keys and
// their values, and a function making the call of them on a target.
func (g *jsGen) describedCall(fn *jsFn, sc *jsScope, d *describedCall) string {
	nodes := make([]Node, len(d.written))
	for i, a := range d.written {
		nodes[i] = a.Value
	}
	written := g.exprs(fn, sc, nodes)
	byKey := map[string]string{}
	for i, a := range d.written {
		// Evaluated as written, held in the parameters' order.
		byKey[a.Key] = g.spill(fn, written[i])
	}
	vals := make([]string, len(d.keys))
	for i, k := range d.keys {
		vals[i] = byKey[k]
	}
	afn := g.newFn(fn, fn.file, false)
	asc := newJSScope(sc)
	params := []string{afn.local("recv")}
	asc.bind(describedRecv, params[0])
	keys := make([]string, len(d.keys))
	for i, k := range d.keys {
		p := afn.local("a")
		asc.bind(describedArg(i), p)
		params = append(params, p)
		keys[i] = jsQuote(k)
	}
	afn.emit("return " + g.call(afn, asc, d.apply) + ";")
	return fmt.Sprintf("$call(%s, [%s], [%s], %s)", jsQuote(d.method),
		strings.Join(keys, ", "), strings.Join(vals, ", "), arrow(params, afn))
}

func (d *describedCall) eval(ctx context.Context, scope ValueScope) (Value, error) {
	byKey := map[string]Value{}
	for _, a := range d.written {
		v, err := EvalNode(ctx, scope, a.Value)
		if err != nil {
			return nil, err
		}
		byKey[a.Key] = v
	}
	vals := make([]Value, len(d.keys))
	for i, k := range d.keys {
		vals[i] = byKey[k]
	}
	var args strings.Builder
	args.WriteString("{")
	for i, k := range d.keys {
		key, err := encodeJSON(StringValue{Val: k}, defaultJSONOptions)
		if err != nil {
			return nil, err
		}
		val, err := encodeJSON(vals[i], defaultJSONOptions)
		if err != nil {
			return nil, fmt.Errorf("%s's argument %s: %w", d.method, k, err)
		}
		if i > 0 {
			args.WriteString(",")
		}
		args.WriteString(key + ":" + val)
	}
	args.WriteString("}")
	call := NewObject(CallType)
	call.Bind("name", StringValue{Val: d.method}, PublicVisibility)
	call.Bind("args", StringValue{Val: args.String()}, PublicVisibility)
	call.Bind("apply", BuiltinFunction{
		Name:   "apply",
		FnType: applyFnType(d.recv),
		CallFn: func(ctx context.Context, _ ValueScope, given map[string]Value) (Value, error) {
			s := scope.Derive(true)
			s.Bind(describedRecv, given["target"], PrivateVisibility)
			for i, v := range vals {
				s.Bind(describedArg(i), v, PrivateVisibility)
			}
			return EvalNode(ctx, s, d.apply)
		},
	}, PublicVisibility)
	return call, nil
}
