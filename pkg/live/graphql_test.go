package live

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/Khan/genqlient/graphql"
	"github.com/vito/dang/v2/pkg/dang"
)

// The proxy reaches the app's own imports, for pages of its own origin.
func TestGraphQLProxyRefuses(t *testing.T) {
	p := &graphqlProxy{clients: map[string]graphql.Client{"Test": nil}}
	mux := http.NewServeMux()
	mux.Handle("POST /graphql/{import}", allowHosts(loopbackHosts("localhost:8080"), p))
	for name, tc := range map[string]struct {
		path    string
		headers map[string]string
		want    int
	}{
		"another import":    {"/graphql/Other", nil, http.StatusNotFound},
		"another host":      {"/graphql/Test", map[string]string{"Host": "evil.example:8080"}, http.StatusForbidden},
		"another origin":    {"/graphql/Test", map[string]string{"Origin": "http://evil.example"}, http.StatusForbidden},
		"another site":      {"/graphql/Test", map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		"not JSON":          {"/graphql/Test", map[string]string{"Content-Type": "text/plain"}, http.StatusUnsupportedMediaType},
		"not a GraphQL req": {"/graphql/Test", map[string]string{"Content-Type": "application/json"}, http.StatusBadRequest},
		// Behind a reverse proxy, the page's origin isn't the Host the
		// server sees, but the browser says it's the same site.
		"proxied": {"/graphql/Test", map[string]string{
			"Origin":         "https://app.example",
			"Sec-Fetch-Site": "same-origin",
			"Content-Type":   "application/json",
		}, http.StatusBadRequest},
	} {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest("POST", "http://localhost:8080"+tc.path, strings.NewReader(`{}`))
			for k, v := range tc.headers {
				if k == "Host" {
					req.Host = v
				} else {
					req.Header.Set(k, v)
				}
			}
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Errorf("got %d %s, want %d", rec.Code, rec.Body, tc.want)
			}
		})
	}
}

// The proxy of an app compiled to JS takes only the documents of its query
// blocks, which their arguments, variables, don't change: nothing a page
// could write itself.
func TestGraphQLProxyAllows(t *testing.T) {
	queries := &dang.QueryManifest{}
	if _, err := dang.CompileJS(context.Background(), appDir("search"), dang.JSOptions{Queries: queries}); err != nil {
		t.Fatal(err)
	}
	for _, doc := range []string{
		`query Query { f0: primaryUser { name } f1: serverInfo { version users: totalUsers } f2: secondaryUser { id } }`,
		`query Query($v0: ID!) { f0: user(id: $v0) { name manager { name } } }`,
		`query Query($v0: Int, $v1: String) { f0: primaryUser { posts(first: $v0, after: $v1) { posts { title } pageInfo { hasNextPage endCursor } } } }`,
	} {
		if !queries.Allows("Test", doc) {
			t.Errorf("%s: refused", doc)
		}
	}
	for _, doc := range []string{
		// More than it selects, an argument written in, a mutation, or a
		// query written otherwise.
		`query Query { f0: primaryUser { name emails } }`,
		`query Query { f0: user(id: "User:1") { name manager { name } } }`,
		`mutation Mutation { f0: deleteUser(id: "User:1") }`,
		`{ primaryUser { name } }`,
	} {
		if queries.Allows("Test", doc) {
			t.Errorf("%s: allowed", doc)
		}
	}
	// Another import's queries aren't the app's.
	if queries.Allows("Other", `query Query { f0: primaryUser { name } f1: serverInfo { version users: totalUsers } f2: secondaryUser { id } }`) {
		t.Error("another import's query allowed")
	}
}

func TestLoopbackHosts(t *testing.T) {
	for addr, want := range map[string][]string{
		"localhost:8080": {"localhost:8080", "localhost:8080", "127.0.0.1:8080", "[::1]:8080"},
		"127.0.0.1:80":   {"127.0.0.1:80", "localhost:80", "localhost", "127.0.0.1:80", "127.0.0.1", "[::1]:80", "[::1]"},
		":8080":          nil,
		"0.0.0.0:8080":   nil,
		"example.com:80": nil,
	} {
		if got := loopbackHosts(addr); !slices.Equal(got, want) {
			t.Errorf("%s: got %q, want %q", addr, got, want)
		}
	}
}
