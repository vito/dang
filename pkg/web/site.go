package web

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/vito/dang/v2/pkg/dang"
)

// SiteFiles are the files of the static site of the web app in dir, by name:
// index.html, loading app.js, the app compiled to JS as opts says, client.js
// and style.css, and between the scripts, for an app whose libraries ship
// JavaScript of their own, commands.js (see bindCommands).
//
// An app sending GraphQL, itself or through a module it imports, is refused:
// its requests post to a host's proxy, which holds the imports' credentials
// (see Serve). What it sends is what the compiler compiled of it: an import
// nothing queries doesn't count, nor a query in a function of a module it
// imports that it never reaches.
//
// As CompileJS does, it returns the files with a dang.JSCompileError for an
// app holding what the JS backend can't compile, which raises when reached.
func SiteFiles(ctx context.Context, dir string, opts dang.JSOptions) (map[string]string, error) {
	if err := checkDir(dir); err != nil {
		return nil, err
	}
	sends := &dang.QueryManifest{}
	var commands string
	opts.Queries, opts.Checked = sends, bindCommands(CheckApp(dir), &commands)
	js, err := dang.CompileJS(ctx, dir, opts)
	var unsupported *dang.JSCompileError
	if errors.As(err, &unsupported) {
		js = unsupported.Output
	} else if err != nil {
		return nil, err
	}
	if uses := usesOf(sends.Operations); len(uses) > 0 {
		said := make([]string, len(uses))
		for i, use := range uses {
			said[i] = use.String()
		}
		return nil, fmt.Errorf("%s needs a host for its GraphQL, holding the credentials (%s): serve it with dang serve instead", dir, strings.Join(said, "; "))
	}
	style, styleErr := Style(dir)
	if styleErr != nil {
		return nil, styleErr
	}
	files := map[string]string{
		"index.html": page(Title(dir), "", "", scripts("app.js", commands)...),
		"app.js":     js,
		"client.js":  clientJS,
		"style.css":  style,
	}
	if commands != "" {
		files["commands.js"] = commands
	}
	return files, err
}

// WriteSite writes the files of a static site (see SiteFiles) in out, which
// any static file server can serve, from any path, with no host behind it.
func WriteSite(files map[string]string, out string) error {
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
