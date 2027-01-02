package dang

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/vito/dang/v2/pkg/hm"
)

const importedBindingVisibility = PrivateVisibility

// A blockImportBinding is one unqualified binding installed by a
// sequential import. Its source is the import's export of that name or
// a member of enum. Its destination is fresh on each block activation.
type blockImportBinding struct {
	slot string
	enum *Type
}

// planBlockImport records only the names actually bound in this frame.
// Origins alone include earlier providers, and ambiguous names have no
// usable binding (a contextual enum literal doesn't read a binding).
func (i *ImportDecl) planBlockImport(frame TypeScope) error {
	if i.blockID == 0 {
		i.blockID = nextLocal.Add(1)
	}
	bindings := map[string]blockImportBinding{}
	for name, scheme := range frame.Bindings(PrivateVisibility) {
		origin, _ := frame.LocalValueOrigin(name)
		if !origin.IsUnqualifiedImport() || len(origin.ImportNames) != 1 {
			continue
		}
		b := blockImportBinding{slot: fmt.Sprintf("$local.%d.%s", i.blockID, name)}
		if isImportedEnumValue(origin) {
			t, _ := scheme.Type()
			b.enum = expectedEnum(t)
			if b.enum == nil || !enumHasValue(b.enum, name) {
				return fmt.Errorf("cannot resolve enum value %s.%s", origin.ImportNames[0], name)
			}
		}
		bindings[name] = b
	}
	// A fragment is installed as a type, not a value scheme. Its
	// arguments still need the exporting module's declaration scope.
	// The hidden export is already keyed by declaration identity; keep
	// that key so spreadOrigin.scope finds the original fragmentValue.
	for name, typ := range frame.NamedTypes() {
		alias, ok := typ.(*Type)
		if !ok || alias.fragment == nil {
			continue
		}
		origin, _ := frame.LocalTypeOrigin(name)
		if origin.IsUnqualifiedImport() && len(origin.ImportNames) == 1 {
			key := fragmentValueName(alias.fragment)
			bindings[key] = blockImportBinding{slot: key}
		}
	}
	i.blockBindings = bindings
	return nil
}

// A checked GraphQL import pairs the types used for decoding with a
// private slot holding this invocation's namespace, not a cached client.
type graphqlImport struct {
	types TypeScope
	slot  string
}

func registerGraphQLSlot(scope, namespace TypeScope, slot string) string {
	frame, ok := envFrame(scope).(*Type)
	query := importQueryRoot(namespace)
	if !ok || query == nil {
		return ""
	}
	if slot == "" {
		slot = fmt.Sprintf("$graphql.%d", nextLocal.Add(1))
	}
	setIn(&frame.graphqlImports, query, graphqlImport{namespace, slot})
	// In a type body the private namespace, like its visible name, is
	// scope only, not a stored field to encode (see isScopeName).
	frame.SetValueOrigin(slot, ImportedBindingOrigin(query.Qualifier, true))
	return slot
}

// Follow the checked root through the lexical frames. A type or parameter
// may hide the namespace's spelling without hiding the imported fields.
func lookupGraphQLImport(env hm.Env, query *Type) (graphqlImport, bool) {
	for env != nil {
		switch e := env.(type) {
		case *OverlayTypeScope:
			if imp, ok := lookupGraphQLImport(e.primary, query); ok {
				return imp, true
			}
			env = e.lexical
		case *Type:
			e = e.Origin()
			if imp, ok := e.graphqlImports[query]; ok {
				return imp, true
			}
			if e.extends != nil {
				env = e.extends.receiver
			} else {
				env = e.Parent
			}
		default:
			return graphqlImport{}, false
		}
	}
	return graphqlImport{}, false
}

// installValues replays the checked plan without consulting outer names.
// File and type-body imports still use their phased installation rules.
func (i *ImportDecl) installValues(scope, exports ValueScope, shadowed func(string) bool) error {
	if i.graphqlSlot != "" {
		scope.Bind(i.graphqlSlot, exports, importedBindingVisibility)
	}
	if i.blockBindings == nil {
		installImportedValueScope(scope, i.Name.Name, exports, shadowed)
		return nil
	}
	installQualifiedImportValueScope(scope, i.Name.Name, exports)
	for name, b := range i.blockBindings {
		var value Value
		if b.enum != nil {
			value = EnumValue{Val: name, EnumType: b.enum}
		} else {
			var ok bool
			value, ok = exports.LookupLocal(name)
			if !ok {
				return fmt.Errorf("missing export %s.%s", i.Name.Name, name)
			}
		}
		scope.Bind(b.slot, value, importedBindingVisibility)
	}
	return nil
}

// installImportedTypeScope installs import importName into parentTypeScope.
// Its unqualified names skip those shadowed reports as locally declared
// (nil: none; see import_shadowing.go).
func installImportedTypeScope(parentTypeScope TypeScope, importName string, schemaModule TypeScope, shadowed func(string) bool) {
	installQualifiedImportTypeScope(parentTypeScope, importName, schemaModule)
	installUnqualifiedImportSymbols(parentTypeScope, schemaModule, importName, shadowed)
}

// installQualifiedImportTypeScope installs only import importName's
// namespace into parentTypeScope, for an import whose names are reached
// qualified only (see builtin_imports.go).
func installQualifiedImportTypeScope(parentTypeScope TypeScope, importName string, schemaModule TypeScope) {
	installQualifiedImport(parentTypeScope, importName, schemaModule, NonNull(schemaModule))
}

// installQualifiedImport installs an import's namespace into parentTypeScope
// as typeScope, the type its name names (and qualified types resolve in), and
// valueType, the type of its name used as a value.
func installQualifiedImport(parentTypeScope TypeScope, importName string, typeScope TypeScope, valueType hm.Type) {
	qualifiedOrigin := ImportedBindingOrigin(importName, true)

	parentTypeScope.AddObject(importName, typeScope)
	parentTypeScope.SetTypeOrigin(importName, qualifiedOrigin)
	parentTypeScope.Add(importName, hm.NewScheme(nil, valueType))
	parentTypeScope.SetVisibility(importName, importedBindingVisibility)
	parentTypeScope.SetValueOrigin(importName, qualifiedOrigin)
}

func installUnqualifiedImportSymbols(parentTypeScope TypeScope, schemaModule TypeScope, importName string, shadowed func(string) bool) {
	installUnqualifiedImportValuesForInference(parentTypeScope, schemaModule, importName, shadowed)

	if mod, ok := schemaModule.(*OverlayTypeScope); ok {
		if primaryMod, ok := mod.primary.(*Type); ok {
			installUnqualifiedImportTypesFromModule(parentTypeScope, primaryMod, importName, shadowed)
			installUnqualifiedImportDirectivesFromModule(parentTypeScope, primaryMod, importName)
		}
		return
	}
	if mod, ok := schemaModule.(*Type); ok {
		installUnqualifiedImportTypesFromModule(parentTypeScope, mod, importName, shadowed)
		installUnqualifiedImportDirectivesFromModule(parentTypeScope, mod, importName)
	}
}

func isShadowed(shadowed func(string) bool, name string) bool {
	return shadowed != nil && shadowed(name)
}

func installUnqualifiedImportValuesForInference(parentTypeScope TypeScope, schemaModule TypeScope, importName string, shadowed func(string) bool) {
	origin := ImportedBindingOrigin(importName, false)
	for name, scheme := range schemaModule.Bindings(PublicVisibility) {
		if name == importName {
			continue
		}

		// An unqualified import never shadows a builtin, a declaration
		// beside it, or another import's namespace (such as a builtin
		// import's, see builtin_imports.go); it is still reachable qualified
		// (see installUnqualifiedImportValues).
		if isBuiltinValueName(name) || isShadowed(shadowed, name) || resolvesToImportNamespace(parentTypeScope, name) {
			continue
		}

		if _, exists := parentTypeScope.LocalSchemeOf(name); exists {
			if localValueBindingIsUnqualifiedImport(parentTypeScope, name) {
				addValueImportProvider(parentTypeScope, name, importName)
			}
			continue
		}

		bindImportedValue(parentTypeScope, name, scheme, origin)
	}
}

// bindImportedValue binds name to an unqualified import's value, keeping the
// providers an earlier import recorded for it without binding it (see
// installUnqualifiedImportEnumValuesForInference), which make it ambiguous.
func bindImportedValue(env TypeScope, name string, scheme *hm.Scheme, origin BindingOrigin) {
	if pending, found := env.LocalValueOrigin(name); found && pending.IsUnqualifiedImport() {
		for _, provider := range origin.ImportNames {
			pending = pending.AddImportProvider(provider)
		}
		origin = pending
	}
	env.Add(name, scheme)
	env.SetVisibility(name, importedBindingVisibility)
	env.SetValueOrigin(name, origin)
}

func installUnqualifiedImportTypesFromModule(parentTypeScope TypeScope, mod *Type, importName string, shadowed func(string) bool) {
	origin := ImportedBindingOrigin(importName, false)
	// Enums whose name isn't bound unqualified: their values aren't
	// either, but still make a sibling's same-named value ambiguous.
	var unbound []string
	for _, name := range slices.Sorted(maps.Keys(mod.objects)) {
		object := mod.objects[name]
		if name == importName {
			continue
		}

		enumMod, isEnum := object.(*Type)
		isEnum = isEnum && enumMod.Kind == EnumKind

		// An unqualified import never shadows a declaration beside it nor
		// a builtin type; it is still reachable qualified.
		_, builtinNamespace := builtinImport(name)
		if _, builtin := PreludeType(name); builtin || builtinNamespace || isShadowed(shadowed, name) {
			if isEnum {
				unbound = append(unbound, name)
			}
			continue
		}

		// A block import that bound the namespace or constructor also
		// binds its type (and any enum values), even over an outer type.
		// Only providers beside it compete (prepareLocal carries their
		// origins forward across sequential frames).
		typeOrigin, found := parentTypeScope.LocalTypeOrigin(name)
		lookup := parentTypeScope
		if !found && blockImportDecl(parentTypeScope) != nil && providedBy(parentTypeScope, name, importName) {
			// Keep builtin types such as Map and List. Unlike Decoded
			// (PreludeType above), they're modules in the prelude.
			lookup = preludeChain
		}
		if existing, exists := lookup.NamedType(name); exists {
			if found && typeOrigin.IsUnqualifiedImport() {
				// Sequential imports extend the scope. Record the ambiguity
				// where type lookup stops, without changing earlier uses.
				if _, local := parentTypeScope.LocalNamedType(name); !local {
					parentTypeScope.AddObject(name, existing)
				}
				parentTypeScope.SetTypeOrigin(name, typeOrigin.AddImportProvider(importName))
				// The first type alone can't tell us which values all
				// providers contribute. Enums compete on shared members;
				// a non-enum competes with every member of every enum.
				var others []string
				for _, provider := range typeOrigin.ImportNames {
					if prior := importedEnum(parentTypeScope, provider, name); prior == nil {
						others = append(others, provider)
					} else if !isEnum {
						conflictEnumValues(parentTypeScope, prior, provider, name, importName)
					}
				}
				if isEnum {
					installUnqualifiedImportEnumValuesForInference(parentTypeScope, enumMod, importName, name, shadowed, true, others...)
				}
				continue
			}
			if isEnum {
				unbound = append(unbound, name)
			}
			continue
		}

		parentTypeScope.AddObject(name, object)
		parentTypeScope.SetTypeOrigin(name, origin)

		if isEnum {
			installUnqualifiedImportEnumValuesForInference(parentTypeScope, enumMod, importName, name, shadowed, true)
		}
	}
	for _, name := range unbound {
		installUnqualifiedImportEnumValuesForInference(parentTypeScope, mod.objects[name].(*Type), importName, name, shadowed, false)
	}
}

// importedEnum looks up the provider's own type, not the first type
// installed unqualified under name.
func importedEnum(env TypeScope, provider, name string) *Type {
	mod, ok := env.NamedType(provider)
	if !ok {
		return nil
	}
	t, _ := mod.LocalNamedType(name)
	if enum, ok := t.(*Type); ok && enum.Kind == EnumKind {
		return enum
	}
	return nil
}

func conflictEnumValues(env TypeScope, enum *Type, provider, enumName, importName string) {
	for name := range enum.Bindings(PublicVisibility) {
		if isUnqualifiedEnumValue(name) && providedBy(env, name, enumValueProvider(provider, enumName)) {
			addValueImportProvider(env, name, importName)
		}
	}
}

// enumValueProvider names the provider of an unqualified enum value: its
// enum, qualified by the import (Import.Enum). A value name two enums
// provide, of one import or of two, then has two providers and is an
// ambiguous reference (see BindingOrigin.ConflictingImports), so a bare
// reference never silently picks one of them.
func enumValueProvider(importName, enumName string) string {
	return importName + "." + enumName
}

// ambiguousValueError reports a bare value name several imports' unqualified
// names provide (see CheckValueConflict). Each provider is an import, or, for
// an enum value, its enum (see enumValueProvider).
func ambiguousValueError(name string, providers []string) error {
	return ambiguousValueErrorIn("", name, providers)
}

// ambiguousValueErrorIn is ambiguousValueError for a member name selected
// from receiver (see selectedValueConflicts): the receiver names the scope
// the imports were made in, not one of them.
func ambiguousValueErrorIn(receiver, name string, providers []string) error {
	what := "imports"
	if !slices.ContainsFunc(providers, func(p string) bool { return !strings.Contains(p, ".") }) {
		what = "enums"
	}
	in := ""
	if receiver != "" {
		in = " in " + receiver
	}
	// Sorted, so the imports' order doesn't change the message.
	return fmt.Errorf("ambiguous reference to %q%s: provided by %s %v", name, in, what, slices.Sorted(slices.Values(providers)))
}

// isUnqualifiedEnumValue reports whether name, a public binding of an enum,
// is one of its values an import binds unqualified: every one but `values`,
// the list of them, which is reached through the enum (Status.values).
func isUnqualifiedEnumValue(name string) bool {
	return name != "values"
}

// installUnqualifiedImportEnumValuesForInference binds enum enumName's values
// unqualified, provided by the enum and by also too, which makes them
// ambiguous. Unless bind, it only records the enum as a provider of them:
// a same-named value bound before or after (bindImportedValue) is then
// ambiguous, whatever the order of the imports (see
// installUnqualifiedImportTypesFromModule).
func installUnqualifiedImportEnumValuesForInference(parentTypeScope TypeScope, enumMod *Type, importName, enumName string, shadowed func(string) bool, bind bool, also ...string) {
	provider := enumValueProvider(importName, enumName)
	origin := ImportedBindingOrigin(provider, false)
	for _, other := range also {
		origin = origin.AddImportProvider(other)
	}
	for enumValName, enumValScheme := range enumMod.Bindings(PublicVisibility) {
		// Like any unqualified import, an enum value never shadows a
		// builtin, a declaration beside it, or an import's namespace.
		if !isUnqualifiedEnumValue(enumValName) || isBuiltinValueName(enumValName) || isShadowed(shadowed, enumValName) || resolvesToImportNamespace(parentTypeScope, enumValName) {
			continue
		}
		if _, exists := parentTypeScope.LocalSchemeOf(enumValName); exists {
			// The import's own value of that name wins over its enum's
			// (as at eval, which binds values before enum values).
			if localValueBindingIsUnqualifiedImport(parentTypeScope, enumValName) && !providedBy(parentTypeScope, enumValName, importName) {
				for _, source := range origin.ImportNames {
					addValueImportProvider(parentTypeScope, enumValName, source)
				}
			}
			continue
		}
		if !bind {
			pending := ImportedBindingOrigin(provider, false)
			if prior, found := parentTypeScope.LocalValueOrigin(enumValName); found && prior.IsUnqualifiedImport() {
				pending = prior.AddImportProvider(provider)
			}
			parentTypeScope.SetValueOrigin(enumValName, pending)
			continue
		}

		bindImportedValue(parentTypeScope, enumValName, enumValScheme, origin)
	}
}

func installUnqualifiedImportDirectivesFromModule(parentTypeScope TypeScope, mod *Type, importName string) {
	origin := ImportedBindingOrigin(importName, false)
	for directiveName, directive := range mod.directives {
		if _, exists := parentTypeScope.GetDirective(directiveName); exists {
			if localDirectiveBindingIsUnqualifiedImport(parentTypeScope, directiveName) {
				addDirectiveImportProvider(parentTypeScope, directiveName, importName)
			}
			continue
		}

		parentTypeScope.AddDirective(directiveName, directive)
		parentTypeScope.SetDirectiveOrigin(directiveName, origin)
	}
}

func installImportedValueScope(parentScope ValueScope, importName string, importValueScope ValueScope, shadowed func(string) bool) {
	installQualifiedImportValueScope(parentScope, importName, importValueScope)
	installUnqualifiedImportValues(parentScope, importValueScope, importName, shadowed)
}

// installQualifiedImportValueScope binds only import importName's namespace
// in parentScope (see installQualifiedImportTypeScope).
func installQualifiedImportValueScope(parentScope ValueScope, importName string, importValueScope ValueScope) {
	// Binding origins live on the type environment and are established during
	// inference. Evaluation only populates runtime values; mutating origins here
	// can clobber local declarations and races with shared/static type modules.
	parentScope.Bind(importName, importValueScope, importedBindingVisibility)
	markImportNamespace(parentScope, importName)
}

func installUnqualifiedImportValues(parentScope ValueScope, importValueScope ValueScope, importName string, shadowed func(string) bool) {
	// Enum values are bound after every other value, so the import's own
	// value of a name wins over its enum's, as at inference.
	var enums []*Object
	for _, binding := range importValueScope.Bindings(PublicVisibility) {
		name := binding.Key
		value := binding.Value
		if name == importName {
			continue
		}

		// An unqualified import never shadows a builtin, a declaration
		// beside it, or another import's namespace; it is still reachable
		// qualified.
		if isBuiltinValueName(name) || isShadowed(shadowed, name) || bindsImportNamespace(parentScope, name) {
			continue
		}

		enumModuleVal, _ := value.(*Object)
		isEnum := isEnumNamespace(value)

		if existing, exists := parentScope.LookupLocal(name); exists {
			// Already bound here: by another import, whose value wins (or
			// is ambiguous). When both are enums, this one's values still
			// count, as at inference (see
			// installUnqualifiedImportTypesFromModule).
			if isEnum && isEnumNamespace(existing) {
				enums = append(enums, enumModuleVal)
			}
			continue
		}

		parentScope.Bind(name, value, importedBindingVisibility)

		if isEnum {
			enums = append(enums, enumModuleVal)
		}
	}
	for _, enumModuleVal := range enums {
		installUnqualifiedImportEnumValues(parentScope, enumModuleVal, shadowed)
	}
}

// isEnumNamespace reports whether value is an enum's namespace, the object
// holding its values.
func isEnumNamespace(value Value) bool {
	obj, ok := value.(*Object)
	if !ok {
		return false
	}
	mod, ok := obj.Mod.(*Type)
	return ok && mod.Kind == EnumKind
}

func installUnqualifiedImportEnumValues(parentScope ValueScope, enumModuleVal *Object, shadowed func(string) bool) {
	for _, enumBinding := range enumModuleVal.Bindings(PublicVisibility) {
		enumValName := enumBinding.Key
		enumVal := enumBinding.Value

		if !isUnqualifiedEnumValue(enumValName) || isBuiltinValueName(enumValName) {
			continue
		}
		if _, exists := parentScope.LookupLocal(enumValName); exists || isShadowed(shadowed, enumValName) || bindsImportNamespace(parentScope, enumValName) {
			continue
		}

		parentScope.Bind(enumValName, enumVal, importedBindingVisibility)
	}
}

// resolvesToImportNamespace reports whether name, looked up in env, is an
// import's namespace: a qualified import in env's own frame or in a frame env
// resolves through, such as a builtin import below a module's scope.
func resolvesToImportNamespace(env TypeScope, name string) bool {
	switch e := env.(type) {
	case *OverlayTypeScope:
		if _, found := e.primary.SchemeOf(name); found {
			return resolvesToImportNamespace(e.primary, name)
		}
		return resolvesToImportNamespace(e.lexical, name)
	case *Type:
		if _, found := e.LocalSchemeOf(name); !found && e.Parent != nil {
			return resolvesToImportNamespace(e.Parent, name)
		}
	}
	origin, found := env.LocalValueOrigin(name)
	return found && origin.Kind == BindingOriginImport && origin.Qualified
}

// importNamespaceScope is a value scope that tracks which of its bindings are
// imports' namespaces, since runtime frames carry no binding origins (see
// installQualifiedImportValueScope). A scope embedding one (recordFieldScope
// embeds OverlayValueScope) tracks them as it does.
type importNamespaceScope interface {
	// markImportNamespace records that the scope's own frame binds name to
	// an import's namespace.
	markImportNamespace(name string)
	// bindsImportNamespace is resolvesToImportNamespace at runtime: whether
	// name, looked up in the scope (without forcing anything), is an
	// import's namespace.
	bindsImportNamespace(name string) bool
}

var (
	_ importNamespaceScope = (*Object)(nil)
	_ importNamespaceScope = OverlayValueScope{}
	_ importNamespaceScope = recordFieldScope{}
	_ importNamespaceScope = (*ConstructorScope)(nil)
)

func markImportNamespace(scope ValueScope, name string) {
	if s, ok := scope.(importNamespaceScope); ok {
		s.markImportNamespace(name)
	}
}

func bindsImportNamespace(scope ValueScope, name string) bool {
	s, ok := scope.(importNamespaceScope)
	return ok && s.bindsImportNamespace(name)
}

func (m *Object) markImportNamespace(name string) {
	m.mu.Lock()
	setIn(&m.importNamespaces, name, true)
	m.mu.Unlock()
}

func (m *Object) bindsImportNamespace(name string) bool {
	cell := m.dynamicScope
	for o := m; o != nil; {
		o.mu.Lock()
		_, pending := o.Pending[name]
		_, hasVal := o.Values[name]
		namespace := o.importNamespaces[name]
		parent, _ := o.nextFrame(cell)
		o.mu.Unlock()
		if pending || hasVal {
			return namespace
		}
		o = parent
	}
	return false
}

func (c OverlayValueScope) markImportNamespace(name string) {
	markImportNamespace(c.primary, name)
}

func (c OverlayValueScope) bindsImportNamespace(name string) bool {
	if c.primary.Has(name) {
		return bindsImportNamespace(c.primary, name)
	}
	return bindsImportNamespace(c.lexical, name)
}

func (e *ConstructorScope) markImportNamespace(name string) {
	markImportNamespace(e.locals, name)
}

func (e *ConstructorScope) bindsImportNamespace(name string) bool {
	if e.locals.Has(name) {
		return bindsImportNamespace(e.locals, name)
	}
	if e.args.Has(name) {
		return false
	}
	if inst, ok := e.instance(); ok && (inst.Has(name) || declaresField(inst, name)) {
		return false
	}
	return bindsImportNamespace(e.closure, name)
}

func localTypeBindingIsUnqualifiedImport(env TypeScope, name string) bool {
	origin, found := env.LocalTypeOrigin(name)
	return found && origin.IsUnqualifiedImport()
}

func localValueBindingIsUnqualifiedImport(env TypeScope, name string) bool {
	origin, found := env.LocalValueOrigin(name)
	return found && origin.IsUnqualifiedImport()
}

// providedBy reports whether env's own binding of name is one of provider's
// unqualified names.
func providedBy(env TypeScope, name, provider string) bool {
	origin, found := env.LocalValueOrigin(name)
	return found && origin.IsUnqualifiedImport() && slices.Contains(origin.ImportNames, provider)
}

func localDirectiveBindingIsUnqualifiedImport(env TypeScope, name string) bool {
	origin, found := env.LocalDirectiveOrigin(name)
	return found && origin.IsUnqualifiedImport()
}

func addValueImportProvider(env TypeScope, name, importName string) {
	if origin, found := env.LocalValueOrigin(name); found {
		env.SetValueOrigin(name, origin.AddImportProvider(importName))
	}
}

func addDirectiveImportProvider(env TypeScope, name, importName string) {
	if origin, found := env.LocalDirectiveOrigin(name); found {
		env.SetDirectiveOrigin(name, origin.AddImportProvider(importName))
	}
}
