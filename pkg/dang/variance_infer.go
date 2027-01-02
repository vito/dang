package dang

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/vito/dang/v2/pkg/hm"
)

// Inferred variance: a generic type's parameter without a mark varies as the
// type's declaration uses it (see variance.go for what marks promise, and
// for the positions both are read from). `type Box[a] { value: a }` only
// produces its `a`, so is covariant in it; a type only holding functions
// that take an `a` is contravariant; one doing both, or holding `a` where it
// must stay exactly the type it is, is invariant.
//
// The evidence is the declaration's, never a use of the type:
//
//   - an object's fields, private ones included: its data. Its own methods
//     are the type's code, which no value replaces, so they say nothing.
//   - an interface's members, whose implementations are concrete.
//   - the members of a union, which must all vary as it does.
//   - the instances of generic interfaces the type implements.
//
// A parameter with no evidence, used by methods alone or not at all, is
// invariant: any variance would do, so the author picks one with a mark. One
// marked `=a` is invariant whatever holds it, so isn't inferred.
//
// Generic types can use each other, so those declared together are settled
// together: each starts out using none of its parameters, and the uses the
// others' variances make of them are added until there are no more. Uses only
// add up, so the result is the same whatever order the types, or the files
// declaring them, come in.
//
// A type's variances are published once, whole. Until then it is invariant
// in every parameter without a mark, which holds of any type. That happens
// in one of two steps, both before any body is checked:
//
//  1. once a group's type names are declared (inferWrittenVariances), for
//     the types whose declarations write down every type they hold, so that
//     signatures are checked with them;
//  2. once its signatures are (inferVariances), for the rest: those with a
//     field typed by its initializer, or naming types their own body
//     declares, and those using them.

// varianceInference is how the variances of a generic type with unmarked
// parameters are found: what declares it, until they are, and then why they
// are what they are.
type varianceInference struct {
	// decl is the *ObjectDecl, *InterfaceDecl or *UnionDecl, and ctx, env
	// and fresh what it was declared in. They are dropped once settled.
	decl  Node
	ctx   context.Context
	env   TypeScope
	fresh hm.Fresher
	// bare are the parameters without a mark.
	bare []bool
	// settled is set once the type's variances are published.
	settled bool
	// uses are what each parameter's variance was found from.
	uses []paramUses
	// checks are the checks made too early to know the type's variances
	// (see implementsCheck).
	checks []func() error
}

// paramUses is the evidence of a parameter's variance: the first use found
// in each kind of position.
type paramUses struct {
	co, contra, inv *memberUse
	// untyped names a field whose type can't be told from the declaration.
	untyped string
	// methods is set when only the type's own methods mention the parameter.
	methods bool
}

// memberUse is a use of a parameter by a member of its type.
type memberUse struct {
	member string
	inside string
}

func (u *paramUses) variance() (_ hm.Variance, used bool) {
	switch {
	case u.untyped != "", u.inv != nil, u.co != nil && u.contra != nil:
		return hm.Invariant, true
	case u.co != nil:
		return hm.Covariant, true
	case u.contra != nil:
		return hm.Contravariant, true
	}
	return hm.Invariant, false
}

func (u *paramUses) add(member string, use varianceUse) {
	at := &u.inv
	switch use.pos {
	case hm.Covariant:
		at = &u.co
	case hm.Contravariant:
		at = &u.contra
	}
	if *at == nil {
		*at = &memberUse{member, use.inside}
	}
}

// heldType is a type a declaration holds in a covariant position: a field's,
// a member's, or an interface it implements.
type heldType struct {
	member string
	t      hm.Type
}

// heldTypes is everything a type's declaration holds.
type heldTypes struct {
	types []heldType
	// untyped names a field whose type isn't known, if any.
	untyped string
}

// inferVarianceOf notes that the variances of t, declared by decl in ctx and
// env, are to be inferred, if it is generic in a parameter without a mark.
func inferVarianceOf(ctx context.Context, env TypeScope, fresh hm.Fresher, t *Type, decl Node, params []*TypeParam) {
	if t.inference != nil || !t.IsGeneric() || len(params) != len(t.typeParams) {
		return
	}
	bare := make([]bool, len(params))
	for i, p := range params {
		bare[i] = !p.Marked
	}
	if !slices.Contains(bare, true) {
		return
	}
	t.inference = &varianceInference{decl: decl, ctx: ctx, env: env, fresh: fresh, bare: bare}
}

// awaitsVariance reports whether t is a generic type, or an instance of one,
// whose variances aren't known yet.
func (t *Type) awaitsVariance() bool {
	v := t.Origin().inference
	return v != nil && !v.settled
}

// awaitingVariance returns a generic type t mentions whose variances aren't
// known yet, or nil.
func awaitingVariance(t hm.Type) *Type {
	var found *Type
	walkNamedTypes(t, func(mod *Type) bool {
		if mod.awaitsVariance() {
			found = mod.Origin()
		}
		return found == nil
	})
	return found
}

// walkNamedTypes calls visit with each *Type t is made of, itself and those
// of its arguments, elements, parameters, results and fields included, until
// visit returns false.
func walkNamedTypes(t hm.Type, visit func(*Type) bool) {
	seen := map[*Type]bool{}
	more := true
	var walk func(hm.Type)
	walk = func(t hm.Type) {
		if t == nil || !more {
			return
		}
		switch v := t.(type) {
		case *Type:
			if seen[v] {
				return
			}
			seen[v] = true
			if more = visit(v); !more {
				return
			}
			for _, a := range v.typeArgs {
				walk(a)
			}
			if isRecordModule(v) && !v.awaitsFields() {
				walk(v.AsRecord())
			}
		case *hm.UnionType:
			for _, o := range v.Options {
				walk(o)
			}
		case *RecordType:
			for _, f := range v.Fields {
				ft, _ := f.Value.Type()
				walk(ft)
			}
		case *hm.FunctionType:
			for _, e := range v.Emits() {
				walk(e)
			}
			for _, c := range v.Types() {
				walk(c)
			}
		default:
			for _, c := range t.Types() {
				walk(c)
			}
		}
	}
	walk(t)
}

// typesAwaitingVariance lists the generic types forms declare, themselves or
// in their bodies, whose variances aren't known yet.
func typesAwaitingVariance(forms []Node) []*Type {
	var out []*Type
	add := func(t *Type) {
		if t != nil && t.awaitsVariance() {
			out = append(out, t)
		}
	}
	for _, form := range forms {
		switch d := form.(type) {
		case *ObjectDecl:
			add(d.Inferred)
			if d.Value != nil {
				out = append(out, typesAwaitingVariance(d.Value.Forms)...)
			}
		case *SelfBlockDecl:
			if d.BodyBlock != nil {
				out = append(out, typesAwaitingVariance(d.BodyBlock.Forms)...)
			}
		case *ScalarDecl:
			if d.Value != nil {
				out = append(out, typesAwaitingVariance(d.Value.Forms)...)
			}
		case *InterfaceDecl:
			add(d.Inferred)
		case *UnionDecl:
			add(d.Inferred)
		}
	}
	return out
}

// inferWrittenVariances settles the variances of the types forms declare
// whose declarations write down every type they hold (step 1 above). It is
// called with a whole group's forms, once each has been hoisted by name.
func inferWrittenVariances(forms []Node) {
	held := map[*Type]heldTypes{}
	var ready []*Type
	for _, t := range typesAwaitingVariance(forms) {
		if h, ok := t.inference.written(t); ok {
			held[t] = h
			ready = append(ready, t)
		}
	}
	// A type using one that isn't ready isn't either.
	for changed := true; changed; {
		changed = false
		ready = slices.DeleteFunc(ready, func(t *Type) bool {
			waits := slices.ContainsFunc(held[t].types, func(h heldType) bool {
				waits := false
				walkNamedTypes(h.t, func(m *Type) bool {
					_, isReady := held[m.Origin()]
					waits = m.awaitsVariance() && !isReady
					return !waits
				})
				return waits
			})
			if waits {
				delete(held, t)
				changed = true
			}
			return waits
		})
	}
	settleVariances(ready, held)
}

// inferVariances settles the variances of the types forms declare that still
// wait for them (step 2 above), and makes the checks that waited for them. It
// is called with a whole group's forms, once their signatures are declared.
func inferVariances(forms []Node) error {
	waiting := typesAwaitingVariance(forms)
	if len(waiting) == 0 {
		return nil
	}
	held := make(map[*Type]heldTypes, len(waiting))
	for _, t := range waiting {
		held[t] = t.inference.declared(t, slices.ContainsFunc(forms, func(f Node) bool { return f == t.inference.decl }))
	}
	settleVariances(waiting, held)
	var errs InferenceErrors
	for _, t := range waiting {
		checks := t.inference.checks
		t.inference.checks = nil
		for _, check := range checks {
			if err := check(); err != nil {
				errs.addTypeErrors(err)
			}
		}
	}
	if errs.HasErrors() {
		return &errs
	}
	return nil
}

// settleVariances finds the variances of types, given what each holds, and
// publishes them.
func settleVariances(types []*Type, held map[*Type]heldTypes) {
	if len(types) == 0 {
		return
	}
	uses := make(map[*Type][]paramUses, len(types))
	// at is the variance of a type's parameter as far as it's known; unused
	// ones count for nothing until every use is in, and are invariant then.
	allUsed := false
	unused := map[*Type][]bool{}
	at := func(origin *Type, i int) (hm.Variance, bool) {
		us, ok := uses[origin]
		if !ok || !origin.inference.bare[i] {
			return hm.VarianceAt(origin.variances, i), true
		}
		v, used := us[i].variance()
		return v, used || allUsed
	}
	collect := func(t *Type) []paramUses {
		h := held[t]
		us := make([]paramUses, len(t.typeParams))
		for i := range us {
			us[i].untyped = h.untyped
		}
		for _, ht := range h.types {
			walkVarianceAt(ht.t, hm.Covariant, at, func(tv hm.TypeVariable, u varianceUse) bool {
				if i := slices.Index(t.typeParams, tv); i >= 0 && !(allUsed && unused[t][i]) {
					us[i].add(ht.member, u)
				}
				return true
			})
		}
		return us
	}
	for _, t := range types {
		uses[t] = make([]paramUses, len(t.typeParams))
	}
	settle := func() {
		for changed := true; changed; {
			changed = false
			next := make(map[*Type][]paramUses, len(types))
			for _, t := range types {
				us := collect(t)
				for i := range us {
					was, wasUsed := uses[t][i].variance()
					is, used := us[i].variance()
					changed = changed || was != is || wasUsed != used
				}
				next[t] = us
			}
			uses = next
		}
	}
	settle()
	// What nothing uses is invariant, and so is what is only held there.
	for _, t := range types {
		unused[t] = make([]bool, len(t.typeParams))
		for i := range uses[t] {
			_, used := uses[t][i].variance()
			unused[t][i] = !used
		}
	}
	allUsed = true
	settle()

	for _, t := range types {
		v := t.inference
		v.uses = uses[t]
		variances := make([]hm.Variance, len(t.typeParams))
		for i, p := range t.typeParams {
			if !v.bare[i] {
				variances[i] = hm.VarianceAt(t.variances, i)
				continue
			}
			var used bool
			if variances[i], used = v.uses[i].variance(); !used {
				v.uses[i].methods = v.usedByMethods(p)
			}
		}
		if slices.ContainsFunc(variances, func(v hm.Variance) bool { return v != hm.Invariant }) {
			t.variances = variances
		}
		v.settled = true
		v.decl, v.ctx, v.env, v.fresh = nil, nil, nil, nil
	}
}

// usedByMethods reports whether the signature of one of the declared type's
// methods mentions its parameter p.
func (v *varianceInference) usedByMethods(p hm.TypeVariable) bool {
	obj, ok := v.decl.(*ObjectDecl)
	if !ok {
		return false
	}
	letter := writtenName(p)
	mentions := false
	for _, fd := range declaredMethods(obj.instanceForms()) {
		nodes := []TypeNode{fd.Ret}
		params := fd.Args
		if fd.BlockParam != nil {
			params = append(params[:len(params):len(params)], fd.BlockParam)
		}
		for _, a := range params {
			nodes = append(nodes, a.Type_)
		}
		for _, n := range append(nodes, fd.Emits...) {
			mentions = mentions || mentionsVariable(n, letter)
		}
	}
	return mentions
}

// mentionsVariable reports whether the type written as n mentions the type
// variable written as letter.
func mentionsVariable(n TypeNode, letter string) bool {
	return anyTypeNode(n, func(n TypeNode) bool {
		v, ok := n.(VariableTypeNode)
		return ok && v.Name == letter
	})
}

// anyTypeNode reports whether match holds of n or of a type written in it.
func anyTypeNode(n TypeNode, match func(TypeNode) bool) bool {
	if n == nil {
		return false
	}
	if match(n) {
		return true
	}
	within := func(n TypeNode) bool { return anyTypeNode(n, match) }
	switch t := n.(type) {
	case NonNullTypeNode:
		return within(t.Elem)
	case NullableTypeNode:
		return within(t.Elem)
	case ListTypeNode:
		return within(t.Elem)
	case *AppliedTypeNode:
		return slices.ContainsFunc(t.Args, within)
	case ObjectTypeNode:
		return slices.ContainsFunc(t.Fields, func(f ObjectTypeField) bool { return within(f.Type) })
	case FunTypeNode:
		return within(t.Ret) ||
			slices.ContainsFunc(t.Args, func(a *FieldDecl) bool { return within(a.Type_) }) ||
			slices.ContainsFunc(t.Emits, within)
	}
	return false
}

// scoped is where what t's declaration writes is read: its parameters are in
// scope. Nothing it reports is kept: what is wrong with a declaration is
// reported where it is checked.
func (v *varianceInference) scoped(t *Type, params []*TypeParam) context.Context {
	ctx, _ := WithInferWarningSink(v.ctx)
	return withTypeDeclParams(ctx, t, params)
}

// written returns what t's declaration holds, read from the types it writes
// before anything but the names of the types around it is declared. It isn't
// ok when that doesn't say all of it.
func (v *varianceInference) written(t *Type) (heldTypes, bool) {
	var held heldTypes
	declaresTypes := func(forms []Node) bool {
		return slices.ContainsFunc(forms, func(f Node) bool {
			phase := classifyForm(f)
			return phase == phaseType || phase == phaseImport
		})
	}
	switch d := v.decl.(type) {
	case *ObjectDecl:
		ctx := v.scoped(t, d.TypeParams)
		forms := d.bodyFormsWithoutNew()
		if declaresTypes(forms) {
			// A field may name them, in place of others of their names.
			return held, false
		}
		for _, form := range forms {
			field, ok := form.(*FieldDecl)
			if !ok || field.funDecl() != nil || field.holdsConstant() {
				continue
			}
			if field.Type_ == nil {
				return held, false
			}
			ft, err := field.inferAnnotation(ctx, v.env, v.fresh)
			if err != nil {
				return held, false
			}
			held.types = append(held.types, heldType{field.Name.Name, ft})
		}
		return held, v.holdSupers(ctx, &held, d.Implements, d.ImplementsArgs)
	case *InterfaceDecl:
		ctx := v.scoped(t, d.TypeParams)
		if declaresTypes(d.Value.Forms) {
			return held, false
		}
		// Its members' signatures, on a type of their own: the
		// interface's are declared with the rest.
		contract := NewType(t.Named, InterfaceKind)
		scope := &OverlayTypeScope{primary: contract, lexical: v.env}
		for _, form := range d.Value.Forms {
			if h, ok := form.(Hoister); ok {
				if err := h.Hoist(ctx, scope, v.fresh, 0); err != nil {
					return held, false
				}
			}
		}
		held.holdMembers(contract)
		return held, v.holdSupers(ctx, &held, d.Implements, d.ImplementsArgs)
	case *UnionDecl:
		return held, v.holdUnionMembers(v.scoped(t, d.TypeParams), &held, d)
	}
	return held, false
}

// declared returns what t's declaration holds, once its signatures are
// declared: what is still unknown then is typed by an initializer. inferable
// says whether those can be inferred, as they can for a type declared
// beside all they read, rather than in another type's body.
func (v *varianceInference) declared(t *Type, inferable bool) heldTypes {
	var held heldTypes
	switch d := v.decl.(type) {
	case *ObjectDecl:
		ctx := v.scoped(t, d.TypeParams)
		var untyped []*FieldDecl
		for _, form := range d.bodyFormsWithoutNew() {
			field, ok := form.(*FieldDecl)
			if !ok || field.funDecl() != nil || field.holdsConstant() {
				continue
			}
			ft := field.declaredType
			if scheme, bound := t.LocalSchemeOf(field.Name.Name); bound {
				ft, _ = scheme.Type()
			}
			switch {
			case ft != nil && field.Type_ != nil:
				held.types = append(held.types, heldType{field.Name.Name, ft})
			case ft != nil:
				held.holdInferred(field.Name.Name, ft)
			case field.Type_ == nil:
				untyped = append(untyped, field)
			}
			// An annotation that names no type is an error of its own.
		}
		if inferable {
			untyped = v.holdInitializers(ctx, t, d, &held, untyped)
		}
		if len(untyped) > 0 && held.untyped == "" {
			held.untyped = untyped[0].Name.Name
		}
		held.waitForFragments(d.Value.Forms)
		v.holdSupers(ctx, &held, d.Implements, d.ImplementsArgs)
	case *InterfaceDecl:
		held.holdMembers(t)
		v.holdSupers(v.scoped(t, d.TypeParams), &held, d.Implements, d.ImplementsArgs)
	case *UnionDecl:
		v.holdUnionMembers(v.scoped(t, d.TypeParams), &held, d)
	}
	return held
}

// holdsConstant reports whether the field's type is that of the constant it
// defaults to, which mentions no type parameter.
func (s *FieldDecl) holdsConstant() bool {
	_, constant := uncoerced(s.Value).(Constant)
	return s.Type_ == nil && constant
}

// holdMembers adds the types of the members of t, an interface.
func (h *heldTypes) holdMembers(t *Type) {
	for name, scheme := range t.Bindings(PrivateVisibility) {
		if _, isType := t.LocalNamedType(name); isType {
			continue
		}
		if mt, _ := scheme.Type(); mt != nil {
			h.types = append(h.types, heldType{name, mt})
		}
	}
}

// holdInferred adds the type of the field name, inferred from its
// initializer. A part of it still unknown, like the elements of a `[]`, may
// be anything the type's own code makes it, so says nothing.
func (h *heldTypes) holdInferred(name string, t hm.Type) bool {
	t = hm.ResolveWeak(t)
	for tv := range t.FreeTypeVar() {
		if !tv.IsRigid() {
			if h.untyped == "" {
				h.untyped = name
			}
			return false
		}
	}
	h.types = append(h.types, heldType{name, t})
	return true
}

// waitForFragments notes the first type held that is made of the record of a
// fragment among forms, the type's own body: its fields may be of the type's
// parameters, and aren't known until its body is inferred.
func (h *heldTypes) waitForFragments(forms []Node) {
	for _, ht := range h.types {
		walkNamedTypes(ht.t, func(m *Type) bool {
			if m.awaitsFields() && h.untyped == "" && slices.Contains(forms, Node(m.fragment)) {
				h.untyped = ht.member
			}
			return true
		})
	}
}

// holdSupers adds the instances of generic interfaces an implements clause
// names. It reports whether every one of them resolves.
func (v *varianceInference) holdSupers(ctx context.Context, h *heldTypes, names []*Symbol, args [][]TypeNode) bool {
	return v.holdRefs(ctx, h, names, args, InterfaceKind, "implements")
}

// holdUnionMembers adds the instances of generic types that are d's members.
func (v *varianceInference) holdUnionMembers(ctx context.Context, h *heldTypes, d *UnionDecl) bool {
	return v.holdRefs(ctx, h, d.Members, d.MemberArgs, ObjectKind, "")
}

func (v *varianceInference) holdRefs(ctx context.Context, h *heldTypes, names []*Symbol, args [][]TypeNode, kind Kind, how string) bool {
	var errs InferenceErrors
	all := true
	for i, ref := range resolveTypeRefs(v.env, names, kind, &errs) {
		argNodes := typeRefArgs(args, i)
		if ref == nil || len(argNodes) == 0 {
			all = all && ref != nil
			continue
		}
		targs, err := inferTypeArgs(ctx, v.env, v.fresh, argNodes)
		if err != nil {
			all = false
			continue
		}
		inst, err := instantiateNamed(ref, targs, names[i])
		if err != nil {
			all = false
			continue
		}
		h.types = append(h.types, heldType{strings.TrimSpace(how + " " + ref.Named), inst})
	}
	return all
}

// holdInitializers adds the types of the fields of t that only their
// initializers give, inferred for that alone, and returns those that can't
// be told yet: they depend on what isn't known until bodies are checked.
func (v *varianceInference) holdInitializers(ctx context.Context, t *Type, d *ObjectDecl, held *heldTypes, fields []*FieldDecl) []*FieldDecl {
	if len(fields) == 0 {
		return nil
	}
	defer snapshotEffectSolver(ctx)()
	ctx = withProvisionalInference(withFunctionBody(contextWithInferFunctionControlBoundary(ctx)))
	// The fields are bound in a frame of their own as they become known, and
	// until then shadow what else has their names.
	frame := NewType("", ObjectKind)
	scope := &OverlayTypeScope{primary: frame, lexical: &OverlayTypeScope{primary: t, lexical: v.env}}
	for _, field := range fields {
		setIn(&frame.pending, field.Name.Name, true)
	}
	ctx = withLocalDecls(ctx, d.bodyFormsWithoutNew())
	ctx = withTypeBodyEffFrame(ctx, t, t, scope, d)
	ctx = withTypeBody(ctx, t, unavailableInDefaults(d.instanceForms(), d.findNewConstructor() != nil))
	infer := func(field *FieldDecl) bool {
		if field.Value == nil || declaresLocally(field.Value) {
			return false
		}
		ft, err := field.Value.Infer(ctx, scope.Clone(), v.fresh)
		if err != nil || ft == nil || !held.holdInferred(field.Name.Name, ft) {
			return false
		}
		frame.Add(field.Name.Name, hm.NewScheme(nil, ft))
		return true
	}
	// One may read another declared after it.
	for progress := true; progress; {
		progress = false
		fields = slices.DeleteFunc(slices.Clone(fields), func(field *FieldDecl) bool {
			known := infer(field)
			progress = progress || known
			return known
		})
	}
	return fields
}

// declaresLocally reports whether code in node declares types or imports
// modules, which happens once, where the code is checked.
func declaresLocally(node Node) bool {
	found := false
	node.Walk(func(n Node) bool {
		if n != nil {
			phase := classifyForm(n)
			found = found || phase == phaseType || phase == phaseImport
		}
		return !found
	})
	return found
}

// variantTypeParams renders the parameter list of a generic type with a mark
// on each it varies in, inferred or not, and on each declared invariant, `[+a,
// =b, c: Ordered]`, or "" for a type that isn't generic. One without a mark
// was inferred to be invariant.
func (t *Type) variantTypeParams() string {
	params := make([]*TypeParam, len(t.typeParams))
	for i, tv := range t.typeParams {
		v := hm.VarianceAt(t.variances, i)
		params[i] = requiredParam(writtenName(tv), tv.Bounds(), t.paramNonNull(i))
		params[i].Variance, params[i].Marked = v, v != hm.Invariant || t.declaresVariance(i)
	}
	return formatTypeParams(params)
}

// VarianceNotes says how a generic type varies in each of its parameters,
// and why, for an editor or REPL to show: those without a mark, and with
// marked, the others too.
func (t *Type) VarianceNotes(marked bool) []string {
	t = t.Origin()
	var notes []string
	for i, tv := range t.typeParams {
		if marked || !t.declaresVariance(i) {
			notes = append(notes, fmt.Sprintf("%s in %s: %s", hm.VarianceAt(t.variances, i), writtenName(tv), t.explainVariance(i)))
		}
	}
	return notes
}

// declaresVariance reports whether the generic type t marks its parameter i,
// rather than leaving how it varies to be inferred.
func (t *Type) declaresVariance(i int) bool {
	v := t.Origin().inference
	return v == nil || !v.bare[i]
}

// explainVariance says why the generic type t varies as it does in its
// parameter i.
func (t *Type) explainVariance(i int) string {
	if t.declaresVariance(i) {
		return fmt.Sprintf("declared %s%s", hm.VarianceAt(t.Origin().variances, i).Mark(), t.Origin().typeParams[i])
	}
	v := t.Origin().inference
	if !v.settled {
		return fmt.Sprintf("how %s varies isn't known here yet, as it holds something whose type isn't written; annotate that", t.Origin())
	}
	u := v.uses[i]
	p := t.Origin().typeParams[i]
	switch {
	case u.untyped != "":
		return fmt.Sprintf("the type of `%s` isn't written, so it may use %s in any way; annotate it", u.untyped, p)
	case u.co != nil && u.contra != nil && u.co.member == u.contra.member:
		return fmt.Sprintf("`%s` both produces and consumes it", u.co.member)
	case u.co != nil && u.contra != nil:
		return fmt.Sprintf("`%s` produces it and `%s` consumes it", u.co.member, u.contra.member)
	case u.inv != nil && u.inv.inside != "":
		return fmt.Sprintf("`%s` holds it in %s", u.inv.member, u.inv.inside)
	case u.inv != nil:
		return fmt.Sprintf("`%s` holds it where it must stay exactly the type it is", u.inv.member)
	case u.co != nil:
		return fmt.Sprintf("`%s` produces it", u.co.member)
	case u.contra != nil:
		return fmt.Sprintf("`%s` consumes it", u.contra.member)
	case u.methods:
		return fmt.Sprintf("only its methods use it, which would let it vary either way; declare it +%s or -%s to pick one", p, p)
	}
	return fmt.Sprintf("nothing it holds uses it; declare it +%s or -%s to say how it varies", p, p)
}
