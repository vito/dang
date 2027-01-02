//go:build js

package dang

// checkJSModuleSyntax checks nothing in the docs playground, which has no files
// to load a module from, and is spared the parser.
func checkJSModuleSyntax(string) error { return nil }
