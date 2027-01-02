//go:build !js

package dang

import (
	"fmt"

	"github.com/evanw/esbuild/pkg/api"
)

// checkJSModuleSyntax checks that src is an ES module's source, without running
// it: esbuild parses it, but for regular expressions, whose bodies it takes as
// they are (see checkJSRegexps). A module that a script holds with others has to
// parse, or none of them runs.
func checkJSModuleSyntax(src string) error {
	res := api.Transform(src, api.TransformOptions{
		Loader:   api.LoaderJS,
		Format:   api.FormatESModule,
		Target:   api.ESNext,
		LogLevel: api.LogLevelSilent,
	})
	if len(res.Errors) > 0 {
		e := res.Errors[0]
		if e.Location == nil {
			return fmt.Errorf("%s", e.Text)
		}
		return fmt.Errorf("line %d: %s", e.Location.Line, e.Text)
	}
	return checkJSRegexps(src)
}
