package live

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// SiteFiles are the files of the static site of the app in dir, compiled to
// appJS (dang.CompileJS), by name: index.html, loading app.js, client.js and
// style.css.
//
// An app querying GraphQL, itself or through a module it imports, is
// refused: its queries post to a host's proxy, which holds the imports'
// credentials (see Serve).
func SiteFiles(dir, appJS string) (map[string]string, error) {
	info, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s is not a directory: a live app is a directory module", dir)
	}
	if !exportsLive(appJS) {
		return nil, noLive(dir)
	}
	if imports := queriedImports(appJS); len(imports) > 0 {
		return nil, fmt.Errorf("%s queries GraphQL (%s) through a host holding the credentials: serve it with dang serve instead", dir, strings.Join(imports, ", "))
	}
	style, err := Style(dir)
	if err != nil {
		return nil, err
	}
	return map[string]string{
		"index.html": page(Title(dir), "", "", "app.js", "client.js"),
		"app.js":     appJS,
		"client.js":  clientJS,
		"style.css":  style,
	}, nil
}

// WriteSite writes the static site of the app in dir, compiled to appJS
// (see SiteFiles), in out, which any static file server can serve, from any
// path, with no host behind it.
func WriteSite(dir, appJS, out string) error {
	files, err := SiteFiles(dir, appJS)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(out, name), []byte(content), 0o644); err != nil {
			return err
		}
	}
	return nil
}
