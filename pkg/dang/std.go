package dang

import (
	"embed"
	"os"
	"path"
	"slices"
	"strings"
)

// The std modules are native Dang modules shipped inside the dang binary:
// Dang source embedded from std/<dir>/*.dang, compiled like a dang.toml `path`
// import, but only when a program imports one. Unlike the prelude, which
// every program gets, a std module is loaded only by `import <Name>`, and
// unlike the builtin imports (JSON, YAML, …), which are Go, it is Dang source.
//
// Resolution: `import HTML` binds to the std module named HTML when no import
// config of that name applies (see ImportDecl.loadImportConfig): an
// `[imports.HTML]` entry in dang.toml, or one an embedder supplies, overrides
// it. Std modules import each other (Live imports HTML) the same way, and
// nothing else, as they have no dang.toml.
//
// Identity: a std module is one instance per build, shared by every importer
// in the build (the program and any module it imports), exactly like a
// module directory: see loadDangModule. Its source is the current Dang
// version, whatever version the importer is written in.
//
// Only .dang files are embedded, one level deep (so std/html/gen, the
// generator of HTML's elements, is not). A std module can't make @js bindings
// yet: jsgen reads a binding's .mjs from disk, beside the .dang file.
//
//go:embed std/*/*.dang
var stdFS embed.FS

// stdModules maps the import name of each std module to its directory in
// stdFS. Names match exactly (`import HTML`, not `import html`).
var stdModules = map[string]string{
	"HTML": "std/html",
	"JS":   "std/js",
	"Live": "std/live",
}

// StdModules returns the import names of the std modules, sorted.
func StdModules() []string {
	names := make([]string, 0, len(stdModules))
	for name := range stdModules {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// stdModuleDir returns the stdFS directory of the std module named name.
func stdModuleDir(name string) (string, bool) {
	dir, ok := stdModules[name]
	return dir, ok
}

// stdFile returns the embedded contents of a std module's file, named as its
// source locations name it: by its stdFS path ("std/html/node.dang").
func stdFile(filename string) ([]byte, bool) {
	if !strings.HasPrefix(filename, "std/") {
		return nil, false
	}
	data, err := stdFS.ReadFile(path.Clean(filename))
	if err != nil {
		return nil, false
	}
	return data, true
}

// embeddedSource returns the source of a file embedded in the binary, the
// prelude's or a std module's, by the filename its source locations carry.
func embeddedSource(filename string) (string, bool) {
	if src, ok := preludeSource(filename); ok {
		return src, true
	}
	if data, ok := stdFile(filename); ok {
		return string(data), true
	}
	return "", false
}

// readSource returns the source of the file a location names, for
// reporting: embedded in the binary (see embeddedSource), or on disk.
func readSource(filename string) (string, bool) {
	if src, ok := embeddedSource(filename); ok {
		return src, true
	}
	contents, err := os.ReadFile(filename)
	if err != nil {
		return "", false
	}
	return string(contents), true
}
