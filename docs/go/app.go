package dangdocs

import (
	"context"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing/fstest"

	"github.com/vito/booklit"
	"github.com/vito/dang/v2/pkg/dang"
	"github.com/vito/dang/v2/pkg/web"
	"github.com/vito/dang/v2/tests/gqlserver"
)

// DangApp renders a live web app: its source in an editor, and the app
// running beneath it, in the page. The source is an app's main.dang, which
// defines `app` (see docs/lit/web-apps.md); `import Demo` is the docs'
// in-process GraphQL server (tests/gqlserver), its data the block's own.
//
//	\dang-app{{{
//	import HTML
//	import Web
//	...
//	let app = start(Counter)
//	}}}
//
// A ```dang-app fence is the same block.
//
// The app is loaded at build time, for the web target, as `dang serve
// --server` loads it, and its first view baked into the page, shown in a
// frame with the default stylesheet: an app that doesn't check or start
// fails the build. docs/js/playground.js then runs it in the page, in the
// playground's WebAssembly (dangAppLoad, cmd/dang-playground), client.js in
// the frame, and re-runs it as the source is edited, keeping the last
// version that ran while the edit doesn't check.
func (p Plugin) DangApp(code booklit.Content) (booklit.Content, error) {
	return p.appBlock(strings.TrimRight(code.String(), "\n")+"\n", false, `\dang-app block`)
}

// DangAppFromFences renders the app the page's ```dang fences make, joined
// in order, as a \dang-app block: the fences so far in the source file,
// each followed by a blank line, as TestTutorialIsTheApps (pkg/web) joins
// a tutorial step's fences into its demos/tutorial app. The page already
// shows the code, fence by fence, so the block shows it only once
// playground.js makes it an editor.
//
//	\dang-app-from-fences
func (p Plugin) DangAppFromFences() (booklit.Content, error) {
	fences := pageFencesFor(p.section).fences
	if len(fences) == 0 {
		return nil, fmt.Errorf(`\dang-app-from-fences in %s: no `+"```dang"+` fences above it`, p.section.FilePath())
	}
	return p.appBlock(strings.Join(fences, "\n"), true, `\dang-app-from-fences block`)
}

// DangAppFile renders an app's main.dang, read from a file, as a \dang-app
// block: the page runs the app in the repository as it is, so the two can't
// differ. The path is relative to the page's source file, as
// \include-section's is.
//
//	\dang-app-file{../../demos/tutorial/1-component/main.dang}
func (p Plugin) DangAppFile(path string) (booklit.Content, error) {
	label := fmt.Sprintf(`\dang-app-file{%s}`, path)
	source, err := os.ReadFile(appFilePath(p.section, path))
	if err != nil {
		return nil, fmt.Errorf("%s in %s: %w", label, p.section.FilePath(), err)
	}
	return p.appBlock(string(source), false, label)
}

// appFilePath is where \dang-app-file in section finds path.
func appFilePath(section *booklit.Section, path string) string {
	return filepath.Join(filepath.Dir(section.FilePath()), path)
}

// appBlock loads source as an app, to bake its first view, and renders the
// block; fromFences hides the source until it is an editor.
func (p Plugin) appBlock(source string, fromFences bool, label string) (booklit.Content, error) {
	view, err := appView(source, appStdModulesFor(p.section))
	if err != nil {
		return nil, fmt.Errorf("%s in %s: %w", label, p.section.FilePath(), err)
	}
	partials := booklit.Partials{
		"Frame": booklit.Styled{Style: "raw-html", Content: booklit.String(appFrame(view))},
	}
	if fromFences {
		// Not Empty: a template's if takes empty content for false.
		partials["FromFences"] = booklit.String("true")
	}
	return booklit.Styled{
		Style:    "dang-app",
		Content:  p.highlightDang(source),
		Partials: partials,
		Block:    true,
	}, nil
}

// appView loads source as an app's main.dang, as the playground does
// (dangAppLoad), and returns the view it starts with. std caches the std
// modules apps import (HTML, Web), most of what loading one takes.
func appView(source string, std *sync.Map) (string, error) {
	demo, err := gqlserver.ImportConfig("Demo")
	if err != nil {
		return "", fmt.Errorf("building bundled GraphQL import: %w", err)
	}
	ctx := dang.WithStdModuleCache(context.Background(), std)
	app, err := web.LoadApp(ctx, fstest.MapFS{"main.dang": {Data: []byte(source)}}, ".", demo)
	if err != nil {
		return "", err
	}
	defer app.Close()
	_, start, err := app.Start(ctx)
	if err != nil {
		return "", err
	}
	return start.HTML, nil
}

// appFrameStyle follows the default stylesheet in a demo's frame: the page
// a frame shows needs less room around the app than a browser window.
// playground.js frames the running app with it too.
const appFrameStyle = "body{padding:1rem 1.25rem}"

// appFrame is the frame showing an app's view as a page of its own, with
// the default stylesheet: a document in a srcdoc, which runs no script.
func appFrame(view string) string {
	doc := `<!DOCTYPE html><html lang="en"><head><meta charset="utf-8"><style>` +
		web.DefaultStyle() + appFrameStyle + `</style></head><body><div id="app">` + view + `</div></body></html>`
	return `<iframe class="dang-app-frame" title="The app, as it starts" sandbox srcdoc="` + html.EscapeString(doc) + `"></iframe>`
}

// appStdModulesPartial is the partial of the book's root section under
// which one load of the book keeps the std modules its apps import. Like a
// literate session (see literateSessionPartial), it lives as long as the
// load, which runs on one goroutine: the dev server loads the book again,
// concurrently, for each request, and a compiled module is no more safe for
// concurrent use than a scope.
const appStdModulesPartial = "DangAppStdModules"

type appStdModules struct {
	booklit.Content
	cache *sync.Map
}

func appStdModulesFor(section *booklit.Section) *sync.Map {
	root := section
	for root.Parent != nil {
		root = root.Parent
	}
	if c, ok := root.Partial(appStdModulesPartial).(appStdModules); ok {
		return c.cache
	}
	c := appStdModules{Content: booklit.Empty, cache: &sync.Map{}}
	root.SetPartial(appStdModulesPartial, c)
	return c.cache
}

// pageFencesPartial is the section partial under which a source file's
// ```dang fences are kept, in order, for \dang-app-from-fences, on the
// section carrying the file (as literateSessionPartial is).
const pageFencesPartial = "DangFences"

type pageFences struct {
	booklit.Content
	fences []string
}

// pageFencesFor returns the ```dang fences seen so far in section's source
// file.
func pageFencesFor(section *booklit.Section) *pageFences {
	file := section
	for file.Path == "" && file.Parent != nil {
		file = file.Parent
	}
	if c, ok := file.Partial(pageFencesPartial).(*pageFences); ok {
		return c
	}
	c := &pageFences{Content: booklit.Empty}
	file.SetPartial(pageFencesPartial, c)
	return c
}

// noteFence keeps a ```dang fence's code for \dang-app-from-fences, ending
// in one newline, as the fence's text does.
func (p Plugin) noteFence(code string) {
	f := pageFencesFor(p.section)
	f.fences = append(f.fences, strings.TrimRight(code, "\n")+"\n")
}
