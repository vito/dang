package dang

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/vito/dang/v2/pkg/hm"
)

// maxSuggestions is how many names a "did you mean" offers at most.
const maxSuggestions = 3

// maxListed is how many names an error lists in full when none is close to
// the one not found; past it, the error only counts them.
const maxListed = 8

// similarNames returns the candidates close in spelling to name, a name that
// was not found, closest first and at most maxSuggestions of them, by
// SpellingDistance within MaxEdits; ties keep the candidates' order, so pass
// them in declaration order. Duplicates, and name itself, are skipped.
func similarNames(name string, candidates []string) []string {
	if name == "" {
		return nil
	}
	n := utf8.RuneCountInString(name)
	limit := MaxEdits(name)
	type near struct {
		name string
		dist int
	}
	var found []near
	seen := map[string]bool{name: true}
	for _, cand := range candidates {
		if cand == "" || seen[cand] {
			continue
		}
		seen[cand] = true
		// Names whose lengths alone differ by more edits can't be close.
		if diff := n - utf8.RuneCountInString(cand); diff > limit || -diff > limit {
			continue
		}
		if dist := SpellingDistance(name, cand); dist <= limit {
			found = append(found, near{cand, dist})
		}
	}
	sort.SliceStable(found, func(i, j int) bool { return found[i].dist < found[j].dist })
	if len(found) > maxSuggestions {
		found = found[:maxSuggestions]
	}
	if len(found) == 0 {
		return nil
	}
	names := make([]string, len(found))
	for i, n := range found {
		names[i] = n.name
	}
	return names
}

// SpellingDistance is how far cand is from name, a name that was not found,
// as a misspelling of it: 0 when the two differ only in case (`TOLOWER` for
// toLower), else their EditDistance as written, so a case change costs an
// edit like any other (`totl` is one edit from total, but four from TOML).
func SpellingDistance(name, cand string) int {
	if strings.EqualFold(name, cand) {
		return 0
	}
	return EditDistance(name, cand)
}

// MaxEdits is how many edits (see SpellingDistance) a name may be from
// another and still count as a misspelling of it: more the longer the name
// is.
func MaxEdits(name string) int {
	switch n := utf8.RuneCountInString(name); {
	case n <= 2:
		return 0
	case n <= 5:
		return 1
	case n <= 8:
		return 2
	default:
		return 3
	}
}

// EditDistance is the Damerau-Levenshtein distance between a and b (in its
// optimal string alignment form): how many insertions, deletions,
// substitutions and transpositions of adjacent characters turn one into the
// other. `lenght` is one edit from `length`.
func EditDistance(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	if len(ra) == 0 {
		return len(rb)
	}
	if len(rb) == 0 {
		return len(ra)
	}
	// Three rows: two back for transpositions.
	prev2 := make([]int, len(rb)+1)
	prev := make([]int, len(rb)+1)
	cur := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
			if i > 1 && j > 1 && ra[i-1] == rb[j-2] && ra[i-2] == rb[j-1] {
				cur[j] = min(cur[j], prev2[j-2]+1)
			}
		}
		prev2, prev, cur = prev, cur, prev2
	}
	return prev[len(rb)]
}

// didYouMean phrases suggestions as a question: `did you mean "href"?`,
// `did you mean "a" or "b"?`. Empty when there are none.
func didYouMean(near []string) string {
	if len(near) == 0 {
		return ""
	}
	quoted := make([]string, len(near))
	for i, n := range near {
		quoted[i] = fmt.Sprintf("%q", n)
	}
	return "did you mean " + joinProse(quoted, "or") + "?"
}

// withSuggestions is the error msg, followed by a "did you mean" for name
// among candidates if any of them is close.
func withSuggestions(msg, name string, candidates []string) error {
	if q := didYouMean(similarNames(name, candidates)); q != "" {
		msg += "; " + q
	}
	return errors.New(msg)
}

// joinProse joins items as prose with conj: "a", "a or b", "a, b or c".
func joinProse(items []string, conj string) string {
	switch len(items) {
	case 0:
		return ""
	case 1:
		return items[0]
	}
	return strings.Join(items[:len(items)-1], ", ") + " " + conj + " " + items[len(items)-1]
}

// suggestableName reports whether name is one a user could have meant: not
// bound only for synthesized code, nor a builtin method's environment key.
func suggestableName(name string) bool {
	if IsInternalName(name) {
		return false
	}
	return !(strings.HasPrefix(name, "_") && strings.HasSuffix(name, "_builtin"))
}

// scopeNames lists the value names env resolves, innermost scope first and
// each scope's in declaration order, for suggesting one in place of a name
// that isn't found.
func scopeNames(env hm.Env) []string {
	var names []string
	seen := map[string]bool{}
	add := func(scope TypeScope) {
		defer unnotedReads(scope)()
		for name := range scope.Bindings(PrivateVisibility) {
			if !seen[name] && suggestableName(name) {
				seen[name] = true
				names = append(names, name)
			}
		}
	}
	var walk func(hm.Env, int)
	walk = func(env hm.Env, depth int) {
		if env == nil || depth > 256 {
			return
		}
		switch e := env.(type) {
		case *Type:
			add(e)
			if e.Parent != nil {
				walk(e.Parent, depth+1)
			}
		case *OverlayTypeScope:
			walk(e.primary, depth+1)
			walk(e.lexical, depth+1)
		case TypeScope:
			add(e)
		}
	}
	walk(env, 0)
	return names
}

// namesInScope lists scopeNames(env) that code at ctx could mean: not the
// top-level declaration whose initializer it is, which reading would be a
// cycle (a function body may still call its own declaration).
func namesInScope(ctx context.Context, env hm.Env) []string {
	names := scopeNames(env)
	f := topFormFrom(ctx)
	if f == nil || f.decl == "" || inFunctionBody(ctx) {
		return names
	}
	return slices.DeleteFunc(names, func(name string) bool { return name == f.decl })
}

// scopeTypeNames lists the type names scope resolves, innermost scope
// first, each scope's sorted by name, then the Prelude's types that are not
// modules (Decoded).
func scopeTypeNames(scope TypeScope) []string {
	var names []string
	seen := map[string]bool{}
	add := func(frame []string) {
		sort.Strings(frame)
		for _, name := range frame {
			if !seen[name] {
				seen[name] = true
				names = append(names, name)
			}
		}
	}
	var walk func(TypeScope, int)
	walk = func(scope TypeScope, depth int) {
		if scope == nil || depth > 256 {
			return
		}
		switch e := scope.(type) {
		case *Type:
			var frame []string
			for name := range e.objects {
				frame = append(frame, name)
			}
			add(frame)
			if e.Parent != nil {
				walk(e.Parent, depth+1)
			}
		case *OverlayTypeScope:
			walk(e.primary, depth+1)
			walk(e.lexical, depth+1)
		default:
			var frame []string
			for name := range e.NamedTypes() {
				frame = append(frame, name)
			}
			add(frame)
		}
	}
	walk(scope, 0)
	add(PreludeTypeNames())
	return names
}

// memberNames lists the names of the members values of rec have, for
// suggesting one in place of a member that isn't found: its own bindings in
// declaration order (an object's fields and methods, a namespace's
// members), then the builtin methods of a builtin type. Members it reaches
// through its lexical parent are not its own and are left out, and so are
// its private members unless code at ctx may select them (see
// checkMemberAccessible).
func memberNames(ctx context.Context, rec TypeScope) []string {
	var names []string
	seen := map[string]bool{}
	add := func(name string) {
		if !seen[name] && suggestableName(name) {
			seen[name] = true
			names = append(names, name)
		}
	}
	own := rec
	if overlay, ok := rec.(*OverlayTypeScope); ok {
		// An imported module's namespace: its own declarations, not the
		// lexical scope it overlays.
		own = overlay.primary
	}
	defer unnotedReads(own)()
	for name := range own.Bindings(PrivateVisibility) {
		if checkMemberAccessible(ctx, rec, name) == nil {
			add(name)
		}
	}
	if mod, ok := rec.(*Type); ok {
		for _, name := range builtinMethodNames(mod) {
			add(name)
		}
		for m := range mod.ConditionalMembers(PrivateVisibility) {
			if m.Availability == MemberAvailable && checkMemberAccessible(ctx, rec, m.Name) == nil {
				add(m.Name)
			}
		}
	}
	return names
}

// builtinMethodNames lists the names of the builtin methods of mod, in name
// order.
func builtinMethodNames(mod *Type) []string {
	var names []string
	ForEachMethod(mod, func(def BuiltinDef) { names = append(names, def.Name) })
	sort.Strings(names)
	return names
}

// fieldNotFoundError reports a selection of a member that rec doesn't have,
// suggesting its members spelled like it, and any of more (a type name's
// statics, say).
func fieldNotFoundError(ctx context.Context, name string, rec TypeScope, more ...string) error {
	if mod, ok := rec.(*Type); ok && mod.awaitsFields() {
		return newUnreadyFragmentError(fmt.Sprintf("cannot read field %q of %s", name, mod), mod.fragment)
	}
	if mod, ok := rec.(*Type); ok && mod.isCollection() {
		return withSuggestions(fmt.Sprintf("%s does not have method %q", strings.ToLower(mod.Named), name), name, builtinMethodNames(mod))
	}
	members := memberNames(ctx, rec)
	// A native module's namespace prints as the import names it (see
	// dangModule.namespace).
	what := rec.String()
	if mod, ok := rec.(*Type); ok && mod.Named == "" && mod.importedAs == "" {
		// An anonymous record prints as its fields, which reads well only
		// for a few.
		if len(members) > maxListed {
			what = fmt.Sprintf("a record of %d fields", len(members))
		}
	}
	return withSuggestions(fmt.Sprintf("field %q not found in %s", name, what), name, append(members, more...))
}

// receiverTypeName returns the type a selection's receiver names, when it
// is a type's name: `Person` in `Person.make`, or `Lib.Person` in
// `Lib.Person.make`, through a namespace.
func receiverTypeName(env hm.Env, receiver Node) (*Type, bool) {
	scope, ok := namedTypeOf(env, receiver)
	if !ok {
		return nil, false
	}
	owner, ok := scope.(*Type)
	return owner, ok
}

// namedTypeOf resolves a type name written as an expression, a name or a
// selection of one from a namespace, to the type it names. A name two
// imports provide names neither: it resolves to nothing here, so ordinary
// inference reports it as ambiguous rather than the first import's type
// answering for it (`Box.which` reading Alpha's static, or Beta's, by the
// imports' order).
func namedTypeOf(env hm.Env, n Node) (TypeScope, bool) {
	switch x := n.(type) {
	case *Symbol:
		ts, ok := env.(TypeScope)
		if !ok || len(typeConflicts(ts, x.Name)) > 0 {
			return nil, false
		}
		return ts.NamedType(x.Name)
	case *Select:
		if x.Field == nil || x.Receiver == nil {
			return nil, false
		}
		ns, ok := namedTypeOf(env, x.Receiver)
		if !ok || len(typeConflicts(ns, x.Field.Name)) > 0 {
			return nil, false
		}
		return ns.NamedType(x.Field.Name)
	}
	return nil, false
}

// receiverStaticNames lists the statics of the type a selection's receiver
// names, if it names one, that code at ctx may select.
func receiverStaticNames(ctx context.Context, env hm.Env, receiver Node) []string {
	owner, ok := receiverTypeName(env, receiver)
	if !ok || owner.meta == nil {
		return nil
	}
	defer unnotedReads(owner.meta)()
	var names []string
	for name := range owner.meta.Bindings(PrivateVisibility) {
		if suggestableName(name) && staticMemberAccessible(ctx, owner, name) {
			names = append(names, name)
		}
	}
	return names
}

// privateStaticError reports a selection of a static of owner that code at
// ctx may not select, or nil if name is no such static.
func privateStaticError(ctx context.Context, owner *Type, name string) error {
	if _, isStatic := owner.StaticScheme(name); !isStatic || staticMemberAccessible(ctx, owner, name) {
		return nil
	}
	return fmt.Errorf("%q is a private static of %s and cannot be accessed from another module", name, owner.Named)
}

// cannotSelectError reports a selection from a value that has no members:
// one whose type isn't known yet, or a function. A type's name whose
// constructor takes arguments is such a function, when the member selected
// is not one of its statics.
func cannotSelectError(ctx context.Context, env hm.Env, receiver Node, name string, t hm.Type) error {
	if owner, ok := receiverTypeName(env, receiver); ok {
		if err := privateStaticError(ctx, owner, name); err != nil {
			return err
		}
		if _, isMember := owner.LocalSchemeOf(name); isMember {
			return fmt.Errorf("field %q belongs to values of %s, not to %s itself", name, owner, owner)
		}
		return withSuggestions(fmt.Sprintf("%s has no static %q", owner, name), name, receiverStaticNames(ctx, env, receiver))
	}
	switch inner, _ := stripNonNull(t); inner.(type) {
	case hm.TypeVariable, hm.NullableTypeVariable:
		return fmt.Errorf("cannot select %q from a value whose type isn't known yet; annotate it where it starts out, e.g. `reduce([] :: [T!]!)` for an empty list", name)
	}
	return fmt.Errorf("cannot select %q from a value of type %s", name, t)
}

// maxListedValues is how many values an enum's error lists when none is
// spelled like the literal: they are what the literal must be, so even a
// long list is worth reading.
const maxListedValues = 32

// notEnumValueError reports a string literal that names none of an enum's
// values: suggesting those spelled like it, or else listing them, when
// there are few enough to read.
func notEnumValueError(text string, enum *Type) error {
	names := enumValueNames(enum)
	msg := fmt.Sprintf("%q is not a value of %s", text, enum)
	if q := didYouMean(similarNames(text, names)); q != "" {
		return fmt.Errorf("%s; %s", msg, q)
	}
	if len(names) <= maxListedValues {
		return fmt.Errorf("%s; expected one of %s", msg, strings.Join(names, ", "))
	}
	return fmt.Errorf("%s; none of its %d values is close", msg, len(names))
}

// unknownArgError is a call naming an argument its callee doesn't take.
type unknownArgError struct {
	// Callee names the function called, e.g. `link()`, `Person.greet()`;
	// empty when it has no readable name.
	Callee string
	// Name is the argument the call names.
	Name string
	// Params are the arguments the callee takes, in declaration order.
	Params []string
	// BlockOnly is set when the callee takes a block argument besides
	// Params.
	BlockOnly bool
	// Block is set when the argument named is a block (or a function
	// reference) and the callee is a builtin whose trailing block has no
	// name to pass it by.
	Block bool
}

func (e *unknownArgError) Error() string {
	msg := e.message()
	if e.Block && didYouMean(similarNames(e.Name, e.Params)) == "" {
		call := "f(...) { ... }"
		if name := strings.TrimSuffix(e.Callee, "()"); name != e.Callee && name != "" {
			call = name + "(...) { ... }"
		}
		msg += fmt.Sprintf(" (its block isn't passed by name, but after the parentheses: %s)", call)
	}
	return msg
}

func (e *unknownArgError) message() string {
	callee := e.Callee
	if callee == "" {
		callee = "the function"
	}
	if len(e.Params) == 0 {
		if e.BlockOnly {
			return fmt.Sprintf("%s takes only a block argument, but was given %q", callee, e.Name)
		}
		return fmt.Sprintf("%s takes no arguments, but was given %q", callee, e.Name)
	}
	msg := fmt.Sprintf("%s has no argument %q", callee, e.Name)
	if q := didYouMean(similarNames(e.Name, e.Params)); q != "" {
		return msg + "; " + q
	}
	switch {
	case len(e.Params) == 1:
		return fmt.Sprintf("%s; its only argument is %s", msg, e.Params[0])
	case len(e.Params) <= maxListed:
		return fmt.Sprintf("%s; its arguments are %s", msg, joinProse(e.Params, "and"))
	default:
		return fmt.Sprintf("%s; none of its %d arguments is close", msg, len(e.Params))
	}
}

// unknownArgInferError locates an unknown argument's error at its value,
// the nearest thing to the misspelled name the syntax has a location for,
// while keeping the call as the node it is about, so diagnostics that
// describe the node (analysis's context) describe the callee.
func (c *FunCall) unknownArgInferError(err *unknownArgError, value Node) *InferError {
	ie := NewInferError(err, c)
	if loc := value.GetSourceLocation(); loc != nil {
		ie.Location = loc
	}
	return ie
}

// calleeDisplayName names the function a call calls, for messages: `link()`
// for a name, `Person.greet()` for a method of a named type, `Regexp.escape()`
// for a static. Empty when the callee has no readable name, e.g. a call of a
// call's result.
func calleeDisplayName(fun Node) string {
	switch x := fun.(type) {
	case *Grouped:
		return calleeDisplayName(x.Expr)
	case *FunctionRef:
		return calleeDisplayName(x.Expr)
	case *Symbol:
		return x.Name + "()"
	case *Select:
		if x.Field == nil {
			return ""
		}
		if x.staticOwner != nil {
			return x.staticOwner.String() + "." + x.Field.Name + "()"
		}
		if x.Receiver != nil {
			recv, _ := stripNonNull(x.Receiver.GetInferredType())
			if mod, ok := recv.(*Type); ok && !mod.isCollection() && mod.String() != "" && !strings.ContainsAny(mod.String(), "{}") {
				return mod.String() + "." + x.Field.Name + "()"
			}
			if src := strings.TrimSpace(Format(x)); src != "" && !strings.Contains(src, "\n") && len(src) <= 40 {
				return src + "()"
			}
		}
		return x.Field.Name + "()"
	}
	return ""
}
