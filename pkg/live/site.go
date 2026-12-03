package live

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/vito/dang/v2/pkg/dang"
)

// SiteFiles are the files of a live app's static site, by name.
func SiteFiles(dir, appJS string) (map[string]string, error) {
	if !exportsLive(appJS) {
		return nil, noLive(dir)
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

// CheckSite reports why the app in dir can't be a static site, if it
// can't: it isn't a directory, or it imports GraphQL, which it queries
// through a host's proxy holding the imports' credentials (see Serve).
func CheckSite(ctx context.Context, dir string) error {
	info, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory: a live app is a directory module", dir)
	}
	clients, stop, err := dang.GraphQLClients(ctx, dir)
	stop()
	if err != nil {
		return fmt.Errorf("resolving %s's imports: %w", dir, err)
	}
	if len(clients) > 0 {
		imports := make([]string, 0, len(clients))
		for name := range clients {
			imports = append(imports, name)
		}
		slices.Sort(imports)
		return fmt.Errorf("%s imports GraphQL (%s), which it queries through a host holding the credentials: serve it with dang serve instead", dir, strings.Join(imports, ", "))
	}
	return nil
}

// WriteSite writes the app in dir, compiled to appJS (dang.CompileJS), as a
// static site in out: index.html, loading app.js, client.js and style.css,
// which any static file server can serve, from any path, with no host
// behind it. An app CheckSite refuses is refused.
func WriteSite(ctx context.Context, dir, appJS, out string) error {
	if err := CheckSite(ctx, dir); err != nil {
		return err
	}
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
