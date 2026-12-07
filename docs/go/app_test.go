package dangdocs

import (
	"html"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/vito/booklit"
)

const counterHead = `import HTML
import Web

type Increment {}
union Msg = Increment
`

const counterTail = `type Counter implements Component[Msg!] {
  count: Int! = 0

  update(msg: Msg!): Counter! {
    count += 1
    self
  }

  view: Node[Msg!]! {
    button("${count}", onClick: Increment)
  }
}

let app = start(Counter)
`

// appSource is the source a rendered app block holds, as its editor will.
func appSource(t *testing.T, c booklit.Content) string {
	t.Helper()
	styled, ok := c.(booklit.Styled)
	if !ok || styled.Style != "dang-app" {
		t.Fatalf("got %#v, want a dang-app block", c)
	}
	return html.UnescapeString(htmlTagRE.ReplaceAllString(styled.Content.String(), ""))
}

// A ```dang-app fence is an app: its first view is baked into the page, in
// a frame that runs no script.
func TestDangAppFence(t *testing.T) {
	sec := &booklit.Section{Path: "app-test.md"}
	content, err := Plugin{section: sec}.CodeBlock("dang-app", booklit.Preformatted{booklit.String(counterHead + "\n" + counterTail)})
	if err != nil {
		t.Fatal(err)
	}
	if got := appSource(t, content); got != counterHead+"\n"+counterTail {
		t.Errorf("source:\n%s", got)
	}
	frame := content.(booklit.Styled).Partials["Frame"].String()
	for _, want := range []string{
		`sandbox srcdoc="`,
		html.EscapeString(`>0</button>`),
	} {
		if !strings.Contains(frame, want) {
			t.Errorf("frame lacks %q:\n%s", want, frame)
		}
	}
	if strings.Contains(frame, "<script") || strings.Contains(frame, html.EscapeString("<script")) {
		t.Errorf("the baked frame runs a script:\n%s", frame)
	}
}

// An app that doesn't check fails the build.
func TestDangAppBroken(t *testing.T) {
	sec := &booklit.Section{Path: "app-test.md"}
	broken := strings.Replace(counterTail, "count += 1", `count += "1"`, 1)
	_, err := Plugin{section: sec}.CodeBlock("dang-app", booklit.Preformatted{booklit.String(counterHead + "\n" + broken)})
	if err == nil || !strings.Contains(err.Error(), "```dang-app fence in app-test.md") {
		t.Errorf("got %v, want a build error naming the fence", err)
	}
}

// \dang-app-from-fences runs the ```dang fences above it, in its own file
// only, joined as TestTutorialIsTheApps (pkg/web) joins a step's.
func TestDangAppFromFences(t *testing.T) {
	root := &booklit.Section{Path: "fences-test.md"}
	sub := &booklit.Section{Parent: root}
	other := &booklit.Section{Path: "other.md"}
	for _, part := range []string{counterHead, counterTail} {
		if _, err := (Plugin{section: sub}).CodeBlock("dang", booklit.Preformatted{booklit.String(part)}); err != nil {
			t.Fatal(err)
		}
	}
	content, err := Plugin{section: root}.DangAppFromFences()
	if err != nil {
		t.Fatal(err)
	}
	if got := appSource(t, content); got != counterHead+"\n"+counterTail {
		t.Errorf("source:\n%s", got)
	}
	// dang-app.tmpl hides the source if the partial is content that isn't
	// empty, as a template's if reads it.
	if p := content.(booklit.Styled).Partials["FromFences"]; p == nil || p.String() == "" {
		t.Error("the page's code is shown twice without JavaScript")
	}
	if _, err := (Plugin{section: other}).DangAppFromFences(); err == nil {
		t.Error("another file's fences ran")
	}
}

// \dang-app-file runs the file it names, found from the page's own file.
func TestDangAppFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "app"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "app", "main.dang"), []byte(counterHead+"\n"+counterTail), 0o644); err != nil {
		t.Fatal(err)
	}
	page := &booklit.Section{Path: filepath.Join(dir, "lit", "page.md")}
	sub := &booklit.Section{Parent: page}
	content, err := Plugin{section: sub}.DangAppFile("../app/main.dang")
	if err != nil {
		t.Fatal(err)
	}
	if got := appSource(t, content); got != counterHead+"\n"+counterTail {
		t.Errorf("source:\n%s", got)
	}
	_, err = Plugin{section: sub}.DangAppFile("../app/nope.dang")
	if err == nil || !strings.Contains(err.Error(), `\dang-app-file{../app/nope.dang} in `) {
		t.Errorf("got %v, want a build error naming the block", err)
	}
}

// Each tutorial step's page runs its demos/tutorial app, which the pkg/web
// tests run on both hosts: the page's one \dang-app-file is its main.dang.
func TestTutorialApps(t *testing.T) {
	appFile := regexp.MustCompile(`\\dang-app-file\{([^}]*)\}`)
	for page, app := range map[string]string{
		"component.md": "1-component",
		"query.md":     "2-query",
		"mutation.md":  "3-mutation",
	} {
		t.Run(page, func(t *testing.T) {
			path := filepath.Join("..", "lit", "web", "tutorial", page)
			doc, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			blocks := appFile.FindAllStringSubmatch(string(doc), -1)
			if len(blocks) != 1 {
				t.Fatalf("%s runs %d apps, want 1", page, len(blocks))
			}
			sec := &booklit.Section{Path: path}
			got, err := filepath.Abs(appFilePath(sec, blocks[0][1]))
			if err != nil {
				t.Fatal(err)
			}
			want, err := filepath.Abs(filepath.Join("..", "..", "demos", "tutorial", app, "main.dang"))
			if err != nil {
				t.Fatal(err)
			}
			if got != want {
				t.Errorf("%s runs %s, want %s", page, got, want)
			}
			if _, err := (Plugin{section: sec}).DangAppFile(blocks[0][1]); err != nil {
				t.Error(err)
			}
			// The app is the page's code: it isn't run again in pieces.
			if strings.Contains(string(doc), `\literate-fences`) {
				t.Errorf("%s runs its fences besides its app", page)
			}
		})
	}
}
