package dang

import (
	"context"
	"fmt"
	"slices"

	"github.com/vito/dang/v2/pkg/hm"
)

// A web target directory declaring app might be an application. Collect
// refusals from the start of inference (including imports); commit to them
// only for an actual Web.Runtime. In particular neither a script compiled to
// JS nor a library importing Web is, by itself, an application.
func appCandidate(ctx context.Context, files []*FileBlock) bool {
	if !isWebTarget(ctx) || ctx.Value(compilingModuleKey{}) != nil {
		return false
	}
	for _, file := range files {
		for _, form := range file.Forms {
			if sessionDeclName(form) == "app" {
				return true
			}
		}
	}
	return false
}

// Each module keeps its own verdict, including its dependencies. It survives
// cache hits. Report the first refusal, not missing names downstream of it.
// The ambient checks deliberately use no call graph: even unused siblings
// are checked where defined. Dropped commands, in contrast, depend on what
// runs during a view; keep the local inference facts until the app links.
type appProfile struct {
	fault    *InferError
	commands viewFacts
}
type appProfileKey struct{}

func appExecution(ctx context.Context) context.Context {
	ctx = ContextRefusingGraphQL(ctx, fmt.Errorf("a Web application describes GraphQL requests; only its host sends them"))
	frame := deriveFrame(ctx)
	frame.webApp = true
	return withFrame(ctx, frame)
}

// Even provisional inference must resolve imports in the same cache.
// The imported module itself is inferred for good.
func profilesImports(ctx context.Context) bool { return ctx.Value(appProfileKey{}) != nil }

// Only record refusals once names have their final bindings. A default
// inferred for a signature can still resolve to a different sibling.
func profileOf(ctx context.Context) *appProfile {
	p, _ := ctx.Value(appProfileKey{}).(*appProfile)
	if p != nil && inferringProvisionally(ctx) {
		return nil
	}
	return p
}

func (p *appProfile) refuse(at SourceLocatable, format string, args ...any) {
	if p.fault == nil {
		p.fault = NewInferError(fmt.Errorf("in a Web application, "+format, args...), at)
	}
}

func (p *appProfile) imported(i *ImportDecl) {
	if p.fault != nil || i.dangMod == nil {
		return
	}
	p.commands.imports = append(p.commands.imports, i.dangMod)
	child := i.dangMod.profile
	if child == nil {
		p.refuse(i, "cannot verify import %s", i.Name.Name)
	} else if child.fault != nil {
		fault := *child.fault
		fault.Inner = &ImportedError{Import: i.Loc, note: fmt.Sprintf("import %s: ", i.Name.Name), error: fault.Inner}
		p.fault = &fault
	}
}

// A native type can import a schema into its own body. Reading a root
// field off the native object doesn't supply a lexical operation source.
func refuseAppMemberRead(ctx context.Context, at SourceLocatable, name string) {
	if p := profileOf(ctx); p != nil && !inQueryBlock(ctx) {
		p.refuse(at, "%s reads GraphQL directly; describe a query on the import and let the host fetch it", name)
	}
}

func (p *appProfile) finish(files []*FileBlock, scope TypeScope) error {
	scheme, ok := scope.LocalSchemeOf("app")
	if !ok {
		return nil
	}
	t, _ := scheme.Type()
	runtime, _ := unwrapNonNull(t).(*Type)
	if runtime == nil || !isStdWebType(runtime, "Runtime") {
		return nil
	}
	if p.fault != nil {
		return p.fault
	}
	if err := p.checkViewCommands(files); err != nil {
		return err
	}
	for _, file := range files {
		file.webApp = true
	}
	return nil
}

func checkedApp(files []*FileBlock) bool { return len(files) != 0 && files[0].webApp }

// The positive list is about registered implementations, not source names.
// Callbacks and conversions they invoke originate in the same checked graph.
var appMethods = map[*Type][]string{
	StringType: {
		"bytes", "center", "contains", "containsMatch", "fromBase64", "hasPrefix", "hasSuffix", "isEmpty", "length",
		"match", "matchAll", "padLeft", "padRight", "replace", "replaceMatches", "rewriteMatches", "slice", "split",
		"splitMatches", "toBase64", "toInt", "toLower", "toUpper", "trim", "trimLeft", "trimPrefix", "trimRight",
		"trimSpace", "trimSuffix", "truncate",
	},
	MatchType: {"captures", "end", "named", "start", "string"},
	ListTypeModule: {
		"all", "any", "compact", "contains", "dropFirst", "dropLast", "dropWhile", "each", "filter", "find", "findIndex",
		"flatMap", "groupBy", "indexOf", "isEmpty", "join", "length", "map", "max", "maxBy", "min", "minBy", "reduce",
		"reject", "reverse", "sort", "sortBy", "sum", "takeFirst", "takeLast", "takeWhile", "uniq",
	},
	MapTypeModule: {"each", "get", "has", "isEmpty", "keys", "length", "map", "merge", "reduce", "values", "with", "without"},
}

// nil is the prelude. The web target independently refuses YAML and TOML.
var appFunctions = map[*Type][]string{
	nil:           {"assert", "loop", "toString", "toJSON", "fromJSON", "fromYAML"},
	GraphQLModule: {"query", "mutation"},
	IntType:       {"range"},
	StringType:    {"fromBytes"},
	JSONModule:    {"decode", "encode"},
	YAMLModule:    {"decode", "encode"},
	TOMLModule:    {"decode", "encode"},
}

func appBuiltinFault(def BuiltinDef) string {
	if def.IsMethod {
		if slices.Contains(appMethods[def.ReceiverType], def.Name) {
			return ""
		}
	} else if slices.Contains(appFunctions[def.HostModule], def.Name) {
		return ""
	}
	switch def.HostModule {
	case nil:
		if !def.IsMethod && def.Name == "print" {
			return "writes to stdout"
		}
	case UUIDModule:
		if def.Name == "v7" {
			return "reads the clock and uses ambient randomness"
		}
		return "uses ambient randomness"
	case RandomModule:
		return "uses ambient randomness"
	case GraphQLModule:
		return "sends a request"
	}
	return "is not known to be pure"
}

func (p *appProfile) builtin(at SourceLocatable, def BuiltinDef) {
	if why := appBuiltinFault(def); why != "" {
		name := def.Name
		if def.HostModule != nil {
			name = def.HostModule.Named + "." + name
		}
		p.refuse(at, "%s %s; move effects to a host command and use its answer, or split the module", name, why)
	}
}

// registerBuiltinTypes records the actual prelude bindings (aliases too).
// Selecting or passing the value is enough: never wait for a direct call.
var builtinFunctions = map[*hm.Scheme]BuiltinDef{}

func (p *appProfile) symbol(s *Symbol, scheme *hm.Scheme, t hm.Type) {
	if def, ok := builtinFunctions[scheme]; ok {
		p.builtin(s, def)
	}
	if !s.selectedThrough && (unwrapNonNull(t) == UUIDModule || unwrapNonNull(t) == RandomModule) {
		p.refuse(s, "%s provides ambient randomness; request an ID or random value from the host", s.Name)
	}
}

func (p *appProfile) member(at SourceLocatable, recv hm.Type, name string) {
	t, _ := unwrapNonNull(recv).(*Type)
	if t == nil {
		return
	}
	if def, ok := LookupMethod(t, name); ok {
		p.builtin(at, def)
	} else if t.Kind == ScalarKind && t != IntType && t != FloatType && t != BooleanType {
		// Custom scalars can select String's methods too.
		if def, ok := LookupMethod(StringType, name); ok {
			p.builtin(at, def)
		}
	}
	// A scalar's statics live on its meta-type. Object namespaces
	// (UUID, Random) hold theirs directly.
	if t.IsMeta() {
		t = t.metaOf
	}
	if def, ok := builtinStatic(t, name); ok {
		p.builtin(at, *def)
	}
}
