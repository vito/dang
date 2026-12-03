package live

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Khan/genqlient/graphql"
)

// The proxy reaches the app's own imports, for pages of its own origin.
func TestGraphQLProxyRefuses(t *testing.T) {
	p := &graphqlProxy{
		clients: map[string]graphql.Client{"Test": nil},
		hosts:   loopbackHosts("localhost:8080"),
	}
	mux := http.NewServeMux()
	mux.Handle("POST /graphql/{import}", p)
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
