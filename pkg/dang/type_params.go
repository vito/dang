package dang

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"runtime"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
	"weak"

	"github.com/vito/dang/v2/pkg/hm"
)

// TypeParam is a type parameter a function declares in its explicit list,
// `name[a, k: Ordered](...)`, with the bounds its type must satisfy.
type TypeParam struct {
	Name string
	// Variance is what a generic type's parameter is marked with, when it is
	// Marked: `+a` covariant, `-a` contravariant, `=a` invariant. How a bare
	// `a` varies is inferred (see variance_infer.go). A function's
	// parameters are never marked.
	Variance hm.Variance
	Marked   bool
	// NonNull is set for `a!`, which stands for non-null types only. A bound
	// may ask for that too (see requiresNonNull).
	NonNull bool
	Bounds  []TypeBound
	Loc     *SourceLocation
}

// TypeBound is a bound of a type parameter, `Ordered`, or `Ordered!`, which
// asks for a non-null type besides.
type TypeBound struct {
	*NamedTypeNode
	NonNull bool
}

func (b TypeBound) String() string {
	if b.NonNull {
		return namedTypeString(b.NamedTypeNode) + "!"
	}
	return namedTypeString(b.NamedTypeNode)
}

func (p *TypeParam) GetSourceLocation() *SourceLocation { return p.Loc }

// newTypeParam builds a parsed type parameter: mark is its variance mark, or
// nil, and requires what follows its name, a `!` or its bounds, or nil.
func newTypeParam(name string, mark, requires any, loc *SourceLocation) *TypeParam {
	p := &TypeParam{Name: name, Variance: varianceOf(mark), Marked: mark != nil, Loc: loc}
	if bounds, ok := requires.([]TypeBound); ok {
		p.Bounds = bounds
	} else {
		p.NonNull = requires != nil
	}
	return p
}

// requiresNonNull reports whether p stands for non-null types only: it is
// written `a!`, or with a bound that asks for that, `a: Ordered!`. Then the
// type written `a` is known to be non-null, as `a!` is, wherever p is in scope;
// `a?` is still that type or null.
//
// The type system has no such variable. In types, p is a variable standing for
// either (see variable), and each `a` written for it is that variable's
// non-null form (see VariableTypeNode.Infer): an argument that may be null then
// fits nothing that is written with it.
func (p *TypeParam) requiresNonNull() bool {
	return p.NonNull || slices.ContainsFunc(p.Bounds, func(b TypeBound) bool { return b.NonNull })
}

// varianceOf reads a parsed variance mark, or its absence.
func varianceOf(mark any) hm.Variance {
	switch mark {
	case "+":
		return hm.Covariant
	case "-":
		return hm.Contravariant
	}
	return hm.Invariant
}

// validTypeParamName reports whether name may name a type parameter: a
// single lowercase letter, like the type variables written in types. (The
// grammar takes a word, so longer names can come; hm.NamedVar already
// interns them. What holds them back is that a lowercase word in a type
// position would then parse, turning the single-brace record pitfall, `{
// name: value }`, from a syntax error into a type error.)
func validTypeParamName(name string) bool {
	return len(name) == 1 && name[0] >= 'a' && name[0] <= 'z'
}

// variable returns the type variable p declares: its letter, bounded as p
// is (by the bounds checkTypeParams finds; others it reports).
func (p *TypeParam) variable() hm.TypeVariable {
	tv := hm.NamedVar(p.Name)
	for _, b := range p.Bounds {
		if c, ok := lookupConstraint(b.NamedTypeNode); ok {
			tv = hm.Bound(tv, c.Constraint)
		}
	}
	return tv
}

// formatTypeParams renders a type parameter list as written, `[a, k:
// Ordered]`, or "" for none.
func formatTypeParams(params []*TypeParam) string {
	if len(params) == 0 {
		return ""
	}
	parts := make([]string, len(params))
	for i, p := range params {
		parts[i] = p.String()
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

// String renders the parameter as written, `+a: Ordered!`.
func (p *TypeParam) String() string {
	s := p.Name
	if p.Marked {
		s = p.Variance.Mark() + s
	}
	if p.NonNull {
		s += "!"
	}
	if len(p.Bounds) > 0 {
		bounds := make([]string, len(p.Bounds))
		for i, b := range p.Bounds {
			bounds[i] = b.String()
		}
		s += ": " + strings.Join(bounds, " & ")
	}
	return s
}

func namedTypeString(t *NamedTypeNode) string {
	if t.Base != nil {
		return namedTypeString(t.Base) + "." + t.Name
	}
	return t.Name
}

// FormatType renders a type for display, with the type parameter list its
// bounds need, as a user writes one: `[a, k: Ordered](xs: [a!]!, ...)` for
// a function, `[a: Numeric] a` for anything else. Type variables are generic
// implicitly, so the list is only written when a bound would otherwise go
// unseen.
func FormatType(t hm.Type) string {
	if t == nil {
		return ""
	}
	params := TypeParamsOf(t)
	if params == "" {
		return t.String()
	}
	if _, ok := t.(*hm.FunctionType); ok {
		return params + t.String()
	}
	return params + " " + t.String()
}

// FormatScheme renders a scheme's type as FormatType does, in place of
// hm's `forall a. ...` form.
func FormatScheme(s *hm.Scheme) string {
	if s == nil {
		return ""
	}
	t, _ := s.Type()
	return FormatType(t)
}

// TypeParamsOf returns the type parameter list, `[a, k: Ordered]`, of the
// free type variables of types, or "" when none of them is bounded. Rigid
// variables are left out: they belong to an enclosing declaration. A weak
// variable is listed by the name it prints as, so a binding's unknown shows
// its bound too (`[_a: Numeric] [_a!]!` for `let xs = []` summed later),
// and an expression's own open unknown reads as a plain variable (`[].sum`
// is `[a: Numeric] a!`).
func TypeParamsOf(types ...hm.Type) string {
	bounds := map[string][]hm.Constraint{}
	bounded := false
	for _, t := range types {
		typeVarsOf(t, func(tv hm.TypeVariable) {
			if tv.IsRigid() {
				return
			}
			// Not Unbounded's name: a weak variable is known by its bounds
			// too, and an open one would read as a binding's (`_a`).
			name := tv.String()
			cs := bounds[name]
			for _, c := range tv.Bounds() {
				if !slices.Contains(cs, c) {
					cs = append(cs, c)
				}
			}
			bounds[name] = cs
			bounded = bounded || len(cs) > 0
		})
	}
	if !bounded {
		return ""
	}
	names := make([]string, 0, len(bounds))
	for name := range bounds {
		names = append(names, name)
	}
	slices.Sort(names)
	params := make([]*TypeParam, len(names))
	for i, name := range names {
		cs := bounds[name]
		slices.Sort(cs)
		p := &TypeParam{Name: name}
		for _, c := range cs {
			p.Bounds = append(p.Bounds, TypeBound{NamedTypeNode: &NamedTypeNode{Name: c.Name()}})
		}
		params[i] = p
	}
	return formatTypeParams(params)
}

// typeVarsOf visits the type variables t mentions, as its FreeTypeVar would,
// inside anonymous record types (`{{x: xs}}`'s) too, guarding against a
// record that holds itself. A bound weak variable is followed to its
// binding.
func typeVarsOf(t hm.Type, visit func(hm.TypeVariable)) {
	seen := map[*Type]bool{}
	var walk func(hm.Type)
	walk = func(t hm.Type) {
		switch v := t.(type) {
		case nil:
		case hm.TypeVariable:
			if bound := hm.ResolveWeak(v); bound != hm.Type(v) {
				walk(bound)
				return
			}
			visit(v)
		case hm.NullableTypeVariable:
			walk(v.TypeVariable)
		case *hm.UnionType:
			for _, o := range v.Options {
				walk(o)
			}
		case *Type:
			for _, a := range v.typeArgs {
				walk(a)
			}
			// A named type's members aren't part of how it reads.
			if v.metaOf == nil && v.Named == "" && v.importedAs == "" && !seen[v] {
				seen[v] = true
				walk(v.AsRecord())
			}
		case *RecordType:
			for _, f := range v.Fields {
				ft, _ := f.Value.Type()
				walk(ft)
			}
		default:
			for _, c := range t.Types() {
				walk(c)
			}
		}
	}
	walk(t)
}

type typeParamsKey struct{}

// withTypeParams brings a function's declared type parameters into scope for
// its signature and body: there, a written `a` is the declared one, bounded
// as declared. A parameter shadows an enclosing generic function's own
// variable of the same name.
func withTypeParams(ctx context.Context, params []*TypeParam) context.Context {
	if len(params) == 0 {
		return ctx
	}
	vars := declaredVars(ctx, len(params))
	names := map[hm.TypeVariable]bool{}
	for _, p := range params {
		if !validTypeParamName(p.Name) {
			continue // rejected by checkTypeParams
		}
		tv := p.variable()
		vars[tv.Unbounded()] = declaredVar{tv, p.requiresNonNull()}
		names[tv.Unbounded()] = true
	}
	ctx = context.WithValue(ctx, typeParamsKey{}, vars)
	if scoped := scopedTypeVars(ctx); len(scoped) > 0 {
		kept := make(hm.Subs, len(scoped))
		for tv, t := range scoped {
			if !names[tv.Unbounded()] {
				kept[tv] = t
			}
		}
		ctx = context.WithValue(ctx, scopedTypeVarsKey{}, kept)
	}
	return ctx
}

// bodyVars gives each of the written variables of a generic function's
// signature a rigid variable of the function's own for the body, in skolem
// and unskolem, in place of the rigid form of its letter (see skolemSubs).
//
// Variables written with one letter are that letter, so the rigid form of
// one generic function's `a` would be every other's: a nested `inner[a]`'s
// body would take a value of the enclosing `outer[a]`'s type for one of its
// own (`inner[a](y: a!): [a!]! { [x, y] }` with outer's x), as would any
// generic function's a value of another's that got to it some other way (a
// local type's field, say), and its callers would then get it as whatever
// type they picked. With variables of its own, the body takes only values of
// its own types.
//
// A variable written like one of an enclosing generic function or type in
// scope (`inner[a]` in `outer[a]`, a method's `m[a]` in `type Box[a]`, a
// static's `a` in a generic type declared in a generic function, whose
// letters the statics don't see) shadows it. Its body variable is named
// after the function, `inner.a`, so that an error can tell the two apart;
// callers still see the signature's `a`.
func (f *FunctionBase) bodyVars(ctx context.Context, skolem, unskolem hm.Subs) {
	prev, prevOwners := f.ownVars, f.owners
	f.ownVars, f.shadowNotes, f.shadowedBy = nil, nil, nil
	var owners map[hm.TypeVariable]*rigidOwner
	defer func() { f.owners = owners }()
	inScope := rigidVars(ctx)
	name := f.declName
	if name == "" {
		name = "function"
	}
	kind := "type variable"
	if len(f.typeParams) > 0 {
		kind = "type parameter"
	}
	for tv, r := range skolem {
		rigid, ok := r.(hm.TypeVariable)
		if !ok || !tv.IsWritten() {
			// A variable that isn't written is new already.
			continue
		}
		letter := tv.Unbounded().String()
		// The nearest declaration's is the one it shadows.
		var shadowed *rigidVar
		for i := len(inScope) - 1; i >= 0 && shadowed == nil; i-- {
			if inScope[i].letter == letter {
				shadowed = &inScope[i]
			}
		}
		// Inferred again, the body keeps the variables it had.
		own, ok := prev[tv]
		if !ok {
			named := tv
			if shadowed != nil {
				named = hm.NamedVar(name + "." + letter)
				for _, c := range tv.Bounds() {
					named = hm.Bound(named, c)
				}
			}
			own = hm.Rigid(hm.Freshen(named))
		}
		if f.ownVars == nil {
			f.ownVars = hm.NewSubs()
		}
		f.ownVars[tv] = own
		ownTV := own.(hm.TypeVariable)
		if owners == nil {
			owners = map[hm.TypeVariable]*rigidOwner{}
		}
		nonNull := slices.ContainsFunc(f.typeParams, func(p *TypeParam) bool { return p.Name == letter && p.requiresNonNull() })
		owners[ownTV] = noteRigidOwner(prevOwners[ownTV], ownTV, name, kind, letter, nonNull)
		skolem[tv] = own
		delete(unskolem, rigid)
		unskolem[own.(hm.TypeVariable)] = tv
		if shadowed != nil {
			if f.shadowNotes == nil {
				f.shadowNotes = map[string]string{}
			}
			f.shadowNotes[own.String()] = fmt.Sprintf("%s is %s's own %s %s, which shadows %s's %s: the two are different types",
				own, name, kind, letter, ownerName(shadowed.owner), letter)
			// The body may still have values of the shadowed variable,
			// which what it declares of its own doesn't apply to.
			// When an error names both, the note on its own says it all.
			outer := shadowed.tv.String()
			f.shadowNotes[outer] = fmt.Sprintf("%s here is %s's %s, not %s's own %s %s (%s), which shadows it",
				outer, ownerName(shadowed.owner), letter, name, kind, letter, own)
			if f.shadowedBy == nil {
				f.shadowedBy = map[string]string{}
			}
			f.shadowedBy[outer] = own.String()
		}
	}
}

// rigidOwner says whose a rigid variable a generic function or type
// declares is (`f's type parameter a`), for errors where two of them print
// alike (see alikeVarsNote).
type rigidOwner struct {
	desc string
	// nonNull is set if the declaration asks for a non-null type, `[a!]`.
	nonNull bool
}

// rigidOwners finds each rigid variable's rigidOwner. Its declaration keeps
// the rigidOwner alive (FunctionBase.owners, Type.paramOwners), and the
// entry goes when it does, as a weak variable's cell does (hm.NewWeakVar):
// re-checking code, as an editor does on every change, mints new variables
// each time, and the ones of code no longer held aren't kept.
var rigidOwners sync.Map // hm.TypeVariable (unbounded) -> weak.Pointer[rigidOwner]

// rigidOwnerKey is what removes a rigidOwners entry once its rigidOwner is
// gone, unless the variable has been given another since.
type rigidOwnerKey struct {
	tv hm.TypeVariable
	wp weak.Pointer[rigidOwner]
}

// noteRigidOwner records whose tv is, reusing prev when it says so already.
// The caller keeps what it returns as long as tv may be reported.
func noteRigidOwner(prev *rigidOwner, tv hm.TypeVariable, owner, kind, letter string, nonNull bool) *rigidOwner {
	desc := fmt.Sprintf("%s's %s %s", ownerName(owner), kind, letter)
	if prev != nil && prev.desc == desc && prev.nonNull == nonNull {
		return prev
	}
	key := tv.Unbounded()
	e := &rigidOwner{desc: desc, nonNull: nonNull}
	wp := weak.Make(e)
	rigidOwners.Store(key, wp)
	runtime.AddCleanup(e, func(k rigidOwnerKey) {
		rigidOwners.CompareAndDelete(k.tv, k.wp)
	}, rigidOwnerKey{key, wp})
	return e
}

// rigidOwnerOf returns the owner of the rigid variable tv, or nil if its
// declaration isn't held.
func rigidOwnerOf(tv hm.TypeVariable) *rigidOwner {
	p, ok := rigidOwners.Load(tv.Unbounded())
	if !ok {
		return nil
	}
	return p.(weak.Pointer[rigidOwner]).Value()
}

// ownerOf says whose the rigid variable tv is, if its declaration is held.
func ownerOf(tv hm.TypeVariable) (string, bool) {
	e := rigidOwnerOf(tv)
	if e == nil {
		return "", false
	}
	return e.desc, true
}

// declareIt advises on declaring the type variable tv so that it satisfies more
// as well, and stands for non-null types only if nonNull, keeping all that its
// declaration asks for already.
func declareIt(tv hm.TypeVariable, nonNull bool, more ...hm.Constraint) string {
	bounds := slices.Clone(tv.Bounds())
	for _, c := range more {
		if !tv.Has(c) {
			bounds = append(bounds, c)
		}
	}
	if owner := rigidOwnerOf(tv); owner != nil && owner.nonNull {
		nonNull = true
	}
	return fmt.Sprintf("declare it `[%s]`", requiredParam(writtenName(tv), bounds, nonNull))
}

// alikeVarsNote is a note, to append to an error about types, for when
// they mention distinct rigid variables that print alike: two generic
// functions' `a`s are different types (see bodyVars), which `cannot use a!
// as a!` alone doesn't say. It is "" when there are none.
func alikeVarsNote(types ...hm.Type) string {
	byName := map[string][]hm.TypeVariable{}
	var names []string
	for _, t := range types {
		typeVarsOf(t, func(tv hm.TypeVariable) {
			if !tv.IsRigid() {
				return
			}
			tv = tv.Unbounded()
			name := tv.String()
			if slices.Contains(byName[name], tv) {
				return
			}
			if len(byName[name]) == 0 {
				names = append(names, name)
			}
			byName[name] = append(byName[name], tv)
		})
	}
	var notes strings.Builder
	for _, name := range names {
		vars := byName[name]
		if len(vars) < 2 {
			continue
		}
		owners := make([]string, len(vars))
		for i, tv := range vars {
			owners[i] = "another generic declaration's " + name
			if o, ok := ownerOf(tv); ok {
				owners[i] = o
			}
		}
		// The same note however the types are passed, so that it is given
		// once where two checks both see them.
		slices.Sort(owners)
		count := "two"
		if len(vars) > 2 {
			count = fmt.Sprint(len(vars))
		}
		fmt.Fprintf(&notes, "\n  - %s here is %s different types that print alike: %s", name, count, strings.Join(owners, ", and "))
	}
	return notes.String()
}

// withAlikeVars appends alikeVarsNote's note on types to err, if any.
func withAlikeVars(err error, types ...hm.Type) error {
	if err == nil {
		return nil
	}
	if note := alikeVarsNote(types...); note != "" && !strings.Contains(err.Error(), note) {
		return fmt.Errorf("%w%s", err, note)
	}
	return err
}

// writtenName is the name a rigid variable's declaration writes it with: a
// function's own variable that shadows another is `inner.a` in errors (see
// bodyVars), and declared `inner[a]`.
func writtenName(tv hm.TypeVariable) string {
	name := tv.Unbounded().String()
	if i := strings.LastIndexByte(name, '.'); i >= 0 {
		return name[i+1:]
	}
	return name
}

// ownerName is how a note names the declaration a rigid variable belongs to.
func ownerName(owner string) string {
	if owner == "" {
		return "an enclosing function"
	}
	return owner
}

// explainShadowing adds, to each error of the function's body that mentions
// a variable of its own that shadows an enclosing declaration's, which of the
// two that is (see bodyVars). A generic type declared in a generic
// function may take one of its letters too (`type Local[a]` in `f[a]`); its
// parameter keeps the letter as its name, so an error mentioning the letter
// in its methods, which ctx is the scope of, says it stands for two types.
func (f *FunctionBase) explainShadowing(ctx context.Context, err error) error {
	notes := maps.Clone(f.shadowNotes)
	// A letter alone may be a word of the message too (`a value`), so a
	// note on one needs it written as a type.
	letters := map[string]bool{}
	for name := range notes {
		letters[name] = !strings.Contains(name, ".")
	}
	inScope := rigidVars(ctx)
	for i := len(inScope) - 1; i >= 0; i-- {
		inner := inScope[i]
		name := inner.tv.String()
		for j := i - 1; j >= 0; j-- {
			if outer := inScope[j]; outer.tv.String() == name {
				if _, done := notes[name]; !done {
					if notes == nil {
						notes = map[string]string{}
					}
					notes[name] = fmt.Sprintf("%s here may be either of two different types: %s's %s, or %s's %s, which it shadows",
						name, ownerName(inner.owner), name, ownerName(outer.owner), name)
					letters[name] = true
				}
				break
			}
		}
	}
	if len(notes) == 0 {
		return err
	}
	names := slices.Sorted(maps.Keys(notes))
	noted := noteInferErrors(err, func(msg string) string {
		var lines strings.Builder
		for _, name := range names {
			if own, ok := f.shadowedBy[name]; ok && mentionsTypeVar(msg, own, false) {
				continue
			}
			if letters[name] && strings.Contains(msg, "\n  - "+name+" here is ") && strings.Contains(msg, "different types that print alike") {
				// alikeVarsNote said whose each is already.
				continue
			}
			if note := notes[name]; mentionsTypeVar(msg, name, letters[name]) && !strings.Contains(msg, note) {
				lines.WriteString("\n  - " + note)
			}
		}
		return lines.String()
	})
	if noted == nil {
		return err
	}
	return noted
}

// mentionsTypeVar reports whether msg names the type variable name, not
// merely something longer that holds its name. asType has it count only
// where it reads as a type: `a!`, `[a]`, `(a)`, `a, ...`, `type a: ...`.
func mentionsTypeVar(msg, name string, asType bool) bool {
	isWord := func(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) }
	for at := 0; ; {
		i := strings.Index(msg[at:], name)
		if i < 0 {
			return false
		}
		start, end := at+i, at+i+len(name)
		before, _ := utf8.DecodeLastRuneInString(msg[:start])
		after, _ := utf8.DecodeRuneInString(msg[end:])
		if (start == 0 || !(isWord(before) || before == '.')) && (end == len(msg) || !isWord(after)) {
			// `[a: Numeric]` is a hint's declaration, not a type.
			declared := before == '[' && after == ':'
			if !asType || !declared && (before == '[' || strings.ContainsRune("!]),:", after)) {
				return true
			}
		}
		at = end
	}
}

// noteInferErrors appends note's lines for each error err reports, given
// its message, keeping where it was found: err may be one located error or
// the several a block collected. It returns nil when there is nothing to
// note.
func noteInferErrors(err error, note func(msg string) string) error {
	var many *InferenceErrors
	var source *SourceError
	var located *InferError
	switch {
	case errors.As(err, &many):
		cp := *many
		cp.Errors = slices.Clone(many.Errors)
		changed := false
		for i, e := range many.Errors {
			if noted := noteInferErrors(e, note); noted != nil {
				cp.Errors[i] = noted
				changed = true
			}
		}
		if !changed {
			return nil
		}
		return &cp
	case errors.As(err, &source):
		inner := noteInferErrors(source.Inner, note)
		if inner == nil {
			return nil
		}
		cp := *source
		cp.Inner = inner
		return &cp
	case errors.As(err, &located):
		lines := note(located.Inner.Error())
		if lines == "" {
			return nil
		}
		cp := *located
		cp.Inner = fmt.Errorf("%w%s", located.Inner, lines)
		return &cp
	}
	if lines := note(err.Error()); lines != "" {
		return fmt.Errorf("%w%s", err, lines)
	}
	return nil
}

// declaredVar is the variable a type parameter in scope declares, and whether
// the parameter stands for non-null types only (see
// TypeParam.requiresNonNull).
type declaredVar struct {
	tv      hm.TypeVariable
	nonNull bool
}

// typeParamVars maps each declared type parameter in scope, by its letter,
// to what it declares.
func typeParamVars(ctx context.Context) map[hm.TypeVariable]declaredVar {
	s, _ := ctx.Value(typeParamsKey{}).(map[hm.TypeVariable]declaredVar)
	return s
}

// declaredVars is typeParamVars, copied with room for n more.
func declaredVars(ctx context.Context, n int) map[hm.TypeVariable]declaredVar {
	outer := typeParamVars(ctx)
	vars := make(map[hm.TypeVariable]declaredVar, len(outer)+n)
	maps.Copy(vars, outer)
	return vars
}

// checkTypeParams checks a function's declared type parameters against its
// signature: each is a single letter, declared once, bounded only by known
// constraints and used in the signature, and the signature uses no type
// variable of its own that the list leaves out. A rigid variable in the
// signature is an enclosing generic function's, in scope already.
func checkTypeParams(name string, params []*TypeParam, sig ...hm.Type) error {
	if len(params) == 0 {
		return nil
	}
	declared := map[string]*TypeParam{}
	for _, p := range params {
		if !validTypeParamName(p.Name) {
			return NewInferError(fmt.Errorf("type parameter %s: a type parameter is a single lowercase letter, like `a`", p.Name), p)
		}
		if _, dup := declared[p.Name]; dup {
			return NewInferError(fmt.Errorf("type parameter %s is declared twice", p.Name), p)
		}
		if p.Marked {
			return NewInferError(fmt.Errorf("type parameter %s%s: only a generic type's parameters have a variance; %s's are picked per call, so write %s", p.Variance.Mark(), p.Name, name, p.Name), p)
		}
		declared[p.Name] = p
		for _, b := range p.Bounds {
			if err := checkBound(p, b); err != nil {
				return err
			}
		}
	}
	used := map[string]bool{}
	for _, t := range sig {
		if t == nil {
			continue
		}
		for tv := range t.FreeTypeVar() {
			if tv.IsRigid() || tv.IsWeak() || !tv.IsWritten() {
				continue
			}
			v := tv.Unbounded().String()
			if _, ok := declared[v]; !ok {
				return NewInferError(fmt.Errorf("type variable %s is not declared: add it to %s's type parameters, `%s%s`", v, name, name, formatTypeParams(append(params[:len(params):len(params)], &TypeParam{Name: v}))), typeParamList(params))
			}
			used[v] = true
		}
	}
	for _, p := range params {
		if !used[p.Name] {
			return NewInferError(fmt.Errorf("type parameter %s is not used in %s's signature", p.Name, name), p)
		}
	}
	return nil
}

// checkBound rejects a bound that names no constraint.
func checkBound(p *TypeParam, b TypeBound) error {
	if _, ok := lookupConstraint(b.NamedTypeNode); ok {
		return nil
	}
	return NewInferError(fmt.Errorf("unknown bound %s on type parameter %s: known bounds: %s", namedTypeString(b.NamedTypeNode), p.Name, constraintNames()), b.NamedTypeNode)
}

// typeParamList locates a whole type parameter list.
type typeParamList []*TypeParam

func (l typeParamList) GetSourceLocation() *SourceLocation {
	first, last := l[0].Loc, l[len(l)-1].Loc
	if first == nil || last == nil {
		return first
	}
	loc := *first
	loc.End = last.End
	if first.Line == last.Line && last.End != nil {
		loc.Length = last.End.Column - first.Column
	}
	return &loc
}

// checkGenericImplementation checks an object's method (impl) against the
// interface method it implements (iface) as a whole, once the per-part
// variance checks have passed: the interface's type variables stand for
// whatever types its callers pick, within the interface's own bounds, so
// they are made rigid once, bounded as the interface declares them, and the
// method must fit every argument, its block and its return type at once.
// As hm's function assignability does, the arguments and block are fitted
// each on its own and their substitutions composed, so the outcome doesn't
// depend on the arguments' order; the return type is fitted under what
// they say of the method's variables (a `b!` return is one of the
// interface's `a` once an argument says b is a), and every part is checked
// again under the combination.
// That rejects an implementation that is less general than the interface:
// `best(x: String!, ...)` for `best(x: a!, ...)`, one that takes the same
// type for two of the interface's variables (`(x: a!, y: a!)` for `(x: a!,
// y: b!)`), and one that bounds a variable the interface doesn't (`pick[a:
// Ordered](x: a!)` for `pick(x: a!)`, whose `<` would meet values with no
// order). An implementation may bound less than the interface does.
//
// An interface method with no type variables of its own is checked the
// same way: an implementation taking one variable for two of its argument
// types (`f(x: c!, y: c!)` for `f(x: Int!, y: String!)`) would return a
// String where callers expect an Int, while a concrete type the interface
// names (`pick(x: Int!)`) satisfies a bound as usual. Like a stored
// field's, a function-valued field's type is pinned by conforming.
//
// What the method emits is as much a part of its signature as what it
// returns: callers through the interface handle the interface's row, with
// the types they picked.
func checkGenericImplementation(fieldName string, ifaceFn, implFn *hm.FunctionType, iface, object *Type) error {
	solved, err := solveImplementation(fieldName, ifaceFn, implFn, hm.AssignableUncommitted, true)
	if err != nil {
		return err
	}
	if solved != nil {
		// Even a concrete method can be an intermediate interface edge.
		setIn(&object.methodsFor, interfaceMethod{iface.Origin(), fieldName}, fnHandoff{from: solved, to: ifaceFn})
	}
	return nil
}

// solveImplementation is shared by declared and structural conformance.
// Structural fits keep the caller's recursion assumptions and cannot pin
// weak variables. Both must account for omissions before solving the inputs
// and checking the result, or the same method would get two meanings.
//
// It returns the implementation's signature as it was fitted: its own
// variables are what the interface's signature makes them, in terms of the
// interface's variables, which each call through the interface picks. That
// is the step a method read through the interface takes (see fnHandoff).
func solveImplementation(fieldName string, ifaceFn, implFn *hm.FunctionType, fits func(hm.Type, hm.Type) (hm.Subs, error), commit bool) (*hm.FunctionType, error) {
	skolem, unskolem := skolemSubs(ifaceFn)
	// A variable written `a!` stands for nullable types only, for the
	// interface's callers as for the implementation's (see
	// instantiateCallee): its bare occurrences are the nullable a?, in both
	// signatures, so an implementation whose own `b!` makes its result
	// possibly null fits only an interface result that may be null too.
	for tv := range hm.NonNullVars(ifaceFn) {
		if r, ok := skolem[tv]; ok {
			skolem[tv] = hm.Nullable(r)
		}
	}
	rigid := ifaceFn.Apply(skolem).(*hm.FunctionType)
	ifaceArgs, ok := rigid.Arg().(*RecordType)
	if !ok {
		return nil, nil
	}
	implArgs, ok := implFn.Arg().(*RecordType)
	if !ok {
		return nil, nil
	}
	written := implFn.Emits()
	implFn = fnValueType(implFn).(*hm.FunctionType)
	implArgs = implFn.Arg().(*RecordType)
	// Why a type doesn't fit: the interface's callers pick its variables.
	forEvery := ""
	if len(skolem) > 0 {
		forEvery = " for every type the interface's callers pick"
	}

	// A part of the method: values of type from must fit to, and report
	// says why not, given what the parts say of the method's variables.
	type part struct {
		from, to hm.Type
		report   func(err error, subs hm.Subs) error
	}
	// here notes what an implementation's type stands for under subs, when
	// that reads differently: its `b!` may be the interface's `a!`.
	here := func(t hm.Type, subs hm.Subs) string {
		if subs == nil {
			return t.String()
		}
		if applied := t.Apply(subs).(hm.Type); applied.String() != t.String() {
			return fmt.Sprintf("%s (here %s)", t, applied)
		}
		return t.String()
	}
	var parts []part
	for _, arg := range ifaceArgs.Fields {
		iface, _ := arg.Value.Type()
		s, ok := implArgs.SchemeOf(arg.Key)
		if !ok {
			continue // reported by the variance checks
		}
		impl, _ := s.Type()
		key := arg.Key
		parts = append(parts, part{iface, impl, func(err error, subs hm.Subs) error {
			if be, ok := boundError(err); ok {
				return fmt.Errorf("field %q, argument %q: %w, but the interface's callers may pass %s for %s",
					fieldName, key, be, callersPass(be), iface)
			}
			return fmt.Errorf("field %q, argument %q: type %s doesn't fit interface type %s%s",
				fieldName, key, here(impl, subs), iface, forEvery)
		}})
	}
	if ifaceBlock, implBlock := rigid.Block(), implFn.Block(); ifaceBlock != nil && implBlock != nil {
		parts = append(parts, part{ifaceBlock, implBlock, func(err error, subs hm.Subs) error {
			if be, ok := boundError(err); ok {
				return fmt.Errorf("field %q, block argument: %w, but the interface's callers may pass a block of %s",
					fieldName, be, FormatType(ifaceFn.Block()))
			}
			return fmt.Errorf("field %q, block argument: type %s doesn't fit interface block type %s%s",
				fieldName, here(implBlock, subs), ifaceBlock, forEvery)
		}})
	}

	implRet, ifaceRet := implFn.Ret(false), rigid.Ret(false)
	ret := part{implRet, ifaceRet, func(err error, subs hm.Subs) error {
		if be, ok := boundError(err); ok {
			return fmt.Errorf("field %q, return type: %w, but the interface's callers may pick %s for %s",
				fieldName, be, callersPass(be), ifaceRet)
		}
		return fmt.Errorf("field %q: return type %s doesn't fit interface return type %s%s",
			fieldName, here(implRet, subs), ifaceRet, forEvery)
	}}

	// Each type the method may emit goes to the interface's row, as its
	// result goes to the interface's return type.
	results := []part{ret}
	var unlisted func(subs hm.Subs) error
	for i, t := range implFn.Emits() {
		misfit := func(subs hm.Subs) error {
			return &rowMisfit{field: fieldName, emits: written[i], here: applied(t, subs), row: ifaceFn.Emits()}
		}
		key, _ := emitKey(t)
		want := rowWant(rigid.Emits(), key)
		if want == nil {
			if unlisted == nil {
				unlisted = misfit
			}
			continue
		}
		results = append(results, part{t, want, func(_ error, subs hm.Subs) error { return misfit(subs) }})
	}

	// attempt fits first's parts against the originals and composes what
	// they say, then fits each of then's under that, and checks every part
	// again under the combination. Nothing is committed (a weak variable
	// of a function-valued field's type is bound only by the attempt that
	// succeeds), so no part's order pins another's.
	attempt := func(first, then []part) (hm.Subs, error) {
		subs := hm.NewSubs()
		fit := func(p part, from, to hm.Type) error {
			s, err := fits(from, to)
			if err != nil {
				return p.report(err, subs)
			}
			merged, err := subs.Compose(s)
			if err != nil {
				return p.report(err, subs)
			}
			subs = merged
			return nil
		}
		for _, p := range first {
			if err := fit(p, p.from, p.to); err != nil {
				return nil, err
			}
		}
		for _, p := range then {
			if err := fit(p, p.from.Apply(subs).(hm.Type), p.to.Apply(subs).(hm.Type)); err != nil {
				return nil, err
			}
		}
		for _, p := range append(append([]part{}, first...), then...) {
			if _, err := fits(p.from.Apply(subs).(hm.Type), p.to.Apply(subs).(hm.Type)); err != nil {
				return nil, p.report(err, subs)
			}
		}
		return subs, nil
	}

	// The arguments and block decide the method's variables, and the
	// return and row are fitted under them (a `b!` return is the interface's
	// `a` once an argument says b is a). Composing joins what two parts say
	// to one common supertype, which a third may not take, so failing
	// that, each part in turn gets to decide them first, the others
	// fitted under it: `f(x: a!, y: a!): a!` for `f(x: Dog!, y: Cat!):
	// Pet!` takes a as Pet from the return, and `(x: a!, y: a!, z: a!)`
	// for `(x: Dog!, y: Cat!, z: Aged!)` takes it as Aged from z.
	all := append(append([]part{}, parts...), results...)
	subs, err := attempt(parts, results)
	for i := 0; err != nil && i < len(all); i++ {
		others := make([]part, 0, len(all)-1)
		others = append(others, all[:i]...)
		others = append(others, all[i+1:]...)
		if s, seedErr := attempt([]part{all[i]}, others); seedErr == nil {
			subs, err = s, nil
		}
	}
	if err != nil {
		return nil, err
	}
	if unlisted != nil {
		return nil, unlisted(subs)
	}
	// Include parameters occurring only in omitted arguments or blocks.
	vars := implFn.FreeTypeVar()
	if unresolvedNumeric(vars, subs) {
		return nil, fmt.Errorf("field %q: the interface does not determine whether the implementation needs Int or Float", fieldName)
	}
	if commit {
		if err := hm.CommitWeak(subs); err != nil {
			return nil, fmt.Errorf("field %q: %w", fieldName, err)
		}
	} else {
		for v := range subs {
			if v.IsWeak() || v.IsRigid() || !vars.Contains(v) {
				return nil, fmt.Errorf("field %q: structural conformance would bind %s", fieldName, v)
			}
		}
	}
	// The winning substitution, in the interface's original variables: a
	// call through the interface supplies those, and any rigid variable of
	// the receiver is already in the method's lexical scope.
	solved := implFn.Apply(subs).(*hm.FunctionType)
	if len(unskolem) > 0 {
		solved = solved.Apply(unskolem).(*hm.FunctionType)
	}
	return solved, nil
}

// boundError recognizes an implementation's bound that the interface's
// (rigid, declared-bounded) type variable doesn't satisfy.
func boundError(err error) (implementationBoundError, bool) {
	var ce hm.ConstraintError
	if !errors.As(err, &ce) || ce.Var == 0 {
		return implementationBoundError{}, false
	}
	e := implementationBoundError{Var: ce.Var.Unbounded(), Bound: ce.Constraint}
	if t, _ := stripNonNull(ce.Type); t != nil {
		if tv, ok := t.(hm.TypeVariable); ok {
			e.Allowed = tv.Bounds()
		}
	}
	return e, true
}

// implementationBoundError is checkGenericImplementation's error for a
// bound: the implementation bounds Var by Bound, which the interface's type
// variable, bounded only by Allowed, doesn't promise.
type implementationBoundError struct {
	Var     hm.TypeVariable
	Bound   hm.Constraint
	Allowed []hm.Constraint
}

func (e implementationBoundError) Error() string {
	return fmt.Sprintf("the implementation bounds %s by %s", e.Var, e.Bound.Name())
}

// callersPass says what an interface lets its callers pass for the type
// variable a bound error is about: "any type", or "any Ordered type" when
// the interface bounds it.
func callersPass(e implementationBoundError) string {
	if len(e.Allowed) == 0 {
		return "any type"
	}
	names := make([]string, len(e.Allowed))
	for i, c := range e.Allowed {
		names[i] = c.Name()
	}
	return "any " + strings.Join(names, " & ") + " type"
}
