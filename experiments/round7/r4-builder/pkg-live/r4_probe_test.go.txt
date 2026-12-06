package live

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// r4 probe (round 7 review): the reviewapp whose dang.toml doesn't repeat
// the Users library's [imports.Test], and whose main.dang names no Test,
// served by the server's runtime: the first command is the list's query.
func TestR4UndeclaredLibraryImport(t *testing.T) {
	gql, _ := filepath.Abs("../../tests/gqlserver")
	src := appDir("reviewapp")
	dst := t.TempDir()
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		b, _ := os.ReadFile(p)
		s := string(b)
		for _, up := range []string{"../../../../tests/gqlserver", "../../../tests/gqlserver"} {
			s = strings.ReplaceAll(s, up, filepath.ToSlash(gql))
		}
		switch filepath.ToSlash(rel) {
		case "dang.toml":
			s = s[:strings.Index(s, "# The API those")]
		case "main.dang":
			s = strings.Replace(s, "import Test\n", "", 1)
			s = strings.Replace(s, "send(Mutation.deleteUser(id: r.id))", "send(removeUser(r.id))", 1)
		}
		return os.WriteFile(filepath.Join(dst, rel), []byte(s), 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	live, _ := filepath.Abs(appDir(""))
	rel, _ := filepath.Rel(live, dst)
	r := startServer(t, jsScript{app: rel})
	t.Errorf("started; view: %s\nlog:\n%s", r.view(), strings.Join(r.host.log, "\n"))
}
