package live

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/vito/dang/v2/demos/live/fakegithub"
)

var githubSDL = sync.OnceValues(func() ([]byte, error) {
	return os.ReadFile(filepath.Join(appDir("../ghdash"), "github.graphqls"))
})

// useFakeGitHub starts a fake GitHub (fakegithub), failing the searches
// containing fail, and points the dashboard's GitHub import at it for the
// rest of the test, through the environment its dang.toml reads.
func useFakeGitHub(t testing.TB, fail string) {
	t.Helper()
	sdl, err := githubSDL()
	if err != nil {
		t.Fatal(err)
	}
	f, err := fakegithub.New(string(sdl))
	if err != nil {
		t.Fatal(err)
	}
	f.Fail = fail
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	t.Setenv("GITHUB_GRAPHQL_URL", srv.URL+"/graphql")
	t.Setenv("GITHUB_TOKEN", fakegithub.Token)
}
