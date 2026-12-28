package dang

import (
	"context"
	"regexp"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/vito/dang/v2/pkg/hm"
)

func TestBuiltinRegistryClassifiesDefinitions(t *testing.T) {
	functionNames := map[string]bool{}
	functionDefs := map[string]BuiltinDef{}
	ForEachFunction(func(def BuiltinDef) {
		if def.IsMethod || def.IsStatic {
			t.Fatalf("function iterator returned non-function builtin: %+v", def)
		}
		functionNames[def.Name] = true
		functionDefs[def.Name] = def
	})
	for _, name := range []string{"print", "toString"} {
		if !functionNames[name] {
			t.Fatalf("function %q was not registered", name)
		}
	}
	// toJSON/fromJSON/fromYAML are restored as deprecated top-level aliases for
	// their JSON/YAML namespace members so old scripts keep working; each must
	// carry a deprecation reason so callers get a warning pointing at the new
	// namespace.
	for _, name := range []string{"toJSON", "fromJSON", "fromYAML"} {
		if !functionNames[name] {
			t.Fatalf("%q should be registered as a (deprecated) top-level function", name)
		}
		if functionDefs[name].Deprecated == "" {
			t.Fatalf("%q should be marked deprecated", name)
		}
	}
	// Non-deprecated builtins must not carry a deprecation reason.
	if functionDefs["print"].Deprecated != "" {
		t.Fatalf("print should not be marked deprecated")
	}
	for _, mod := range []*Type{JSONModule, YAMLModule, TOMLModule} {
		methods := map[string]bool{}
		ForEachStaticMethod(mod, func(def BuiltinDef) {
			methods[def.Name] = true
		})
		for _, name := range []string{"encode", "decode"} {
			if !methods[name] {
				t.Fatalf("%s.%s was not registered", mod.Named, name)
			}
		}
	}

	for _, name := range []string{"map", "filter", "find", "reduce", "uniq"} {
		if _, ok := LookupMethod(ListTypeModule, name); !ok {
			t.Fatalf("list method %q was not indexed", name)
		}
	}
	listReceiverFound := false
	for _, receiver := range MethodReceivers() {
		if receiver == ListTypeModule {
			listReceiverFound = true
		}
	}
	if !listReceiverFound {
		t.Fatalf("list method receiver was not registered")
	}

	randomMethods := map[string]bool{}
	ForEachStaticMethod(RandomModule, func(def BuiltinDef) {
		if !def.IsStatic || def.HostModule != RandomModule {
			t.Fatalf("random static iterator returned wrong builtin: %+v", def)
		}
		randomMethods[def.Name] = true
	})
	for _, name := range []string{"int", "float", "string"} {
		if !randomMethods[name] {
			t.Fatalf("Random.%s was not registered", name)
		}
		if functionNames[name] {
			t.Fatalf("Random.%s leaked into top-level functions", name)
		}
	}

	randomIndex, uuidIndex := -1, -1
	for i, module := range StaticModules() {
		switch module {
		case RandomModule:
			randomIndex = i
		case UUIDModule:
			uuidIndex = i
		}
	}
	if randomIndex == -1 || uuidIndex == -1 || randomIndex > uuidIndex {
		t.Fatalf("unexpected static module order: %v", StaticModules())
	}
}

// A List or Map method's receiver decides the variable the signature takes for
// it, and nothing about how a signature is written decides which that is: the
// declarations mean the same with the receiver's variable written `b` and the
// methods' own ones `a`.
func TestCollectionMethodReceiverVariable(t *testing.T) {
	letters := regexp.MustCompile(`\b[a-z]\b`)
	rename := func(src string) string {
		lines := strings.Split(src, "\n")
		for i, line := range lines {
			if !strings.HasSuffix(line, "{ native }") && !strings.HasPrefix(line, "type ") && !strings.HasPrefix(line, "extend ") {
				continue
			}
			lines[i] = letters.ReplaceAllStringFunc(line, func(letter string) string {
				if letter == "a" {
					return "b"
				}
				return "a"
			})
		}
		return strings.Join(lines, "\n")
	}
	decls := collectionDecls(t)

	// instantiate reads the signature for a receiver of elem, as selecting it
	// from the collection does.
	instantiate := func(def BuiltinDef, param hm.TypeVariable, elem hm.Type) hm.Type {
		sig := hm.NewScheme(nil, createFunctionTypeFromDef(def))
		subs := hm.NewSubs()
		subs.Add(param, elem)
		inst := def.ReceiverType.Instantiate([]hm.Type{elem})
		got, _ := inst.nativeScheme(sig, subs).Type()
		return got
	}

	for _, collection := range []*Type{ListTypeModule, MapTypeModule} {
		param := collection.typeParams[0]

		renamed := newCollectionType(collection.Named)
		receiver := hm.Freshen('b')
		renamed.typeParams = []hm.TypeVariable{receiver}
		bodies := map[*Type]natives{ListTypeModule: listNatives(), MapTypeModule: mapNatives()}[collection]
		declared, err := bindNatives(renamed, "renamed.dang", []byte(rename(decls[collection])), bodies)
		if err != nil {
			t.Fatal(err)
		}
		renamedDefs := map[string]BuiltinDef{}
		for _, def := range declared.methods {
			renamedDefs[def.Name] = def
		}

		ForEachMethod(collection, func(def BuiltinDef) {
			t.Run(collection.Named+"."+def.Name, func(t *testing.T) {
				for tv := range createFunctionTypeFromDef(def).FreeTypeVar() {
					if tv != param && tv.String() == param.String() {
						t.Errorf("the signature writes a %s that isn't its receiver's", tv)
					}
				}
				for _, elem := range []hm.Type{
					NonNull(IntType),
					IntType,
					NonNull(ListOf(NonNull(StringType))),
					// Written like a method's own variable.
					TypeVar('b'),
					NonNull(ListOf(TypeVar('b'))),
				} {
					got := instantiate(def, param, elem)
					if want := instantiate(renamedDefs[def.Name], receiver, elem); !hm.EqIgnoringIDs(got, want) {
						t.Errorf("for %s: %s, but %s with its variables renamed", elem, got, want)
					}
					for tv := range got.FreeTypeVar() {
						if tv.Unbounded() == param {
							t.Errorf("for %s: %s still has its receiver's variable", elem, got)
						}
					}
				}
			})
		})
	}
}

func TestConcurrentNewValueScopeDoesNotMutateStaticModuleOrigins(t *testing.T) {
	// The Dang-source prelude infers against the real builtin registry;
	// force its one-time load before stubbing the registry out.
	loadPrelude()

	savedBuiltins := builtins
	builtins = newBuiltinRegistry()
	t.Cleanup(func() {
		builtins = savedBuiltins
	})

	host := NewType("TestStatic", ObjectKind)
	StaticMethod(host, "value").
		Returns(NonNull(StringType)).
		Impl(func(context.Context, Args) (Value, error) {
			return StringValue{Val: "ok"}, nil
		})

	if _, found := host.LocalValueOrigin("value"); found {
		t.Fatalf("test static method unexpectedly has an origin before evaluation")
	}

	const goroutines = 128
	synctest.Test(t, func(t *testing.T) {
		start := make(chan struct{})
		misses := make(chan string, goroutines)

		for range goroutines {
			go func() {
				<-start

				env := NewValueScope(NewPreludeTypeScope("test"))
				hostVal, found, err := env.Lookup(context.Background(), "TestStatic")
				if err != nil {
					misses <- err.Error()
					return
				}
				if !found {
					misses <- "module"
					return
				}
				modVal, ok := hostVal.(*Object)
				if !ok {
					misses <- "module type"
					return
				}
				if _, found, err := modVal.Lookup(context.Background(), "value"); err != nil {
					misses <- err.Error()
				} else if !found {
					misses <- "method"
				}
			}()
		}

		close(start)
		synctest.Wait()
		close(misses)

		if len(misses) > 0 {
			t.Fatalf("missing static module runtime values during concurrent NewValueScope: %d", len(misses))
		}
	})

	if _, found := host.LocalValueOrigin("value"); found {
		t.Fatalf("concurrent NewValueScope mutated static module value origins")
	}
}

func TestConcurrentLookupMethod(t *testing.T) {
	const goroutines = 256
	start := make(chan struct{})
	misses := make(chan string, goroutines*3)

	var wg sync.WaitGroup
	for range goroutines {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start

			for _, name := range []string{"map", "filter", "find", "reduce", "uniq"} {
				if _, ok := LookupMethod(ListTypeModule, name); !ok {
					misses <- name
				}
			}
		}()
	}

	close(start)
	wg.Wait()
	close(misses)

	if len(misses) > 0 {
		t.Fatalf("missing list methods during concurrent lookup: %d", len(misses))
	}
}
