package live

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/vito/dang/v2/pkg/dang"
)

// An app exported as a static site is a page loading the app, the client
// and the style beside it.
func TestWriteSite(t *testing.T) {
	ctx := context.Background()
	dir := appDir("counters")
	js, err := dang.CompileJS(ctx, dir, dang.JSOptions{})
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "site")
	if err := WriteSite(dir, js, out); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(out)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if want := []string{"app.js", "client.js", "index.html", "style.css"}; !slices.Equal(names, want) {
		t.Errorf("wrote %v, want %v", names, want)
	}
	read := func(name string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(out, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if read("app.js") != js {
		t.Errorf("app.js isn't the app")
	}
	if read("client.js") != clientJS {
		t.Errorf("client.js isn't the client")
	}
	if read("style.css") != styleCSS {
		t.Errorf("style.css isn't the default style")
	}

	// The page refers to each, relative to itself, the app before the
	// client, which runs it.
	index := read("index.html")
	contains(t, index, `<title>counters</title>`, `<div id="app"></div>`)
	refs := regexp.MustCompile(`(?:src|href)="([^"]+)"`).FindAllStringSubmatch(index, -1)
	var assets []string
	for _, ref := range refs {
		assets = append(assets, ref[1])
		if _, err := os.Stat(filepath.Join(out, ref[1])); err != nil {
			t.Errorf("index.html refers to %s: %v", ref[1], err)
		}
	}
	if want := []string{"style.css", "app.js", "client.js"}; !slices.Equal(assets, want) {
		t.Errorf("index.html loads %v, want %v", assets, want)
	}
}

// An app querying GraphQL needs its host's proxy, which a static site
// hasn't.
func TestWriteSiteRefusesGraphQL(t *testing.T) {
	dir := appDir("../ghdash")
	js, err := dang.CompileJS(context.Background(), dir, dang.JSOptions{})
	if err != nil {
		t.Fatal(err)
	}
	err = WriteSite(dir, js, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "queries GraphQL (GitHub)") || !strings.Contains(err.Error(), "dang serve") {
		t.Errorf("got %v, want a refusal pointing at dang serve", err)
	}
}
