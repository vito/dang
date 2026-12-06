package live

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Khan/genqlient/graphql"
	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/gqlerror"
	"github.com/vektah/gqlparser/v2/parser"
	"github.com/vito/dang/v2/pkg/dang"
)

// graphqlProxy serves an app compiled to JS its GraphQL: a query command
// (Live's fetch) posts its request to /graphql/{import}, and the proxy sends
// it on to the app's import of that name, with the endpoint and credentials
// the app's dang.toml configures (dang.GraphQLClients), which the browser
// never sees. It reaches the app's own GraphQL imports and nothing else.
//
// It answers pages of the server's own origin, as browsers tell: JSON only
// (a cross-site form can't send it without asking first), an Origin or
// Sec-Fetch-Site naming another site refused. (On a loopback address, the
// host also refuses a Host header naming another, see allowHosts.) Like any
// server holding credentials, it answers whatever else can reach its port,
// but only with what the app itself may ask (allow): queries made of its
// query blocks' root fields, and mutations of its mutation blocks', whose
// arguments are variables.
//
// With a ttl, a query's response is kept that long, keyed by its import
// and request (query and variables), and served to every page asking the
// same: tabs polling one dashboard share their queries. Responses with
// errors are never kept.
//
// A mutation (a mutation block's request) is relayed, each request once:
// its response is never kept, nor is a request for one ever answered from
// what is kept (see onlyQueries), so every mutation a page posts reaches the import,
// and the same one posted twice reaches it twice. The proxy sends a
// request on once and never again, whatever comes of it. Relaying one
// forgets what is kept of that import's queries, so that a page reading
// after it writes reads what it wrote.
type graphqlProxy struct {
	clients map[string]graphql.Client
	// allow, if set, is what the app may send: the documents of its query
	// blocks and mutation blocks, which their arguments don't change,
	// being variables.
	allow *dang.QueryManifest
	ttl   time.Duration
	// logf logs failing to reach an import; nil logs nothing.
	logf func(format string, args ...any)

	mu    sync.Mutex
	cache map[string]cachedResponse
	// written counts, by import, the times a mutation relayed to it made
	// the proxy forget its queries (see forget).
	written map[string]int
}

type cachedResponse struct {
	body    []byte
	expires time.Time
}

// graphqlRequest is what a page posts: a GraphQL request.
type graphqlRequest struct {
	Query         string         `json:"query"`
	Variables     map[string]any `json:"variables,omitempty"`
	OperationName string         `json:"operationName,omitempty"`
}

// graphqlResponse is the import's response, its data passed on as the
// server wrote it, so that no number loses precision on the way.
type graphqlResponse struct {
	Data   json.RawMessage `json:"data"`
	Errors gqlerror.List   `json:"errors,omitempty"`
}

func (p *graphqlProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	imp := r.PathValue("import")
	client, ok := p.clients[imp]
	if !ok {
		http.Error(w, "the app has no GraphQL import "+imp, http.StatusNotFound)
		return
	}
	if !sameOrigin(r) {
		http.Error(w, "cross-origin GraphQL requests are refused", http.StatusForbidden)
		return
	}
	// JSON only: a cross-site form can't send it without asking first.
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		http.Error(w, "send the query as application/json", http.StatusUnsupportedMediaType)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var req graphqlRequest
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&req); err != nil || req.Query == "" {
		http.Error(w, "expected a GraphQL request: {query, variables}", http.StatusBadRequest)
		return
	}

	if p.allow != nil && !p.allow.Allows(imp, req.Query) {
		http.Error(w, "the app sends no such query to "+imp, http.StatusForbidden)
		return
	}

	key := imp + "\x00" + string(body)
	// Only what is known to be a query: a mutation is sent, every time.
	cacheable := p.ttl > 0 && onlyQueries(req.Query)
	if cacheable {
		if res, ok := p.cached(key); ok {
			writeJSON(w, res)
			return
		}
	} else if p.ttl > 0 {
		// What is kept of the import's queries was answered before this
		// mutation, and so is what answers one while it is on its way.
		p.forget(imp)
		defer p.forget(imp)
	}
	written := p.writes(imp)

	out, ok, err := runGraphQL(r.Context(), client, req)
	if err != nil {
		if p.logf != nil {
			p.logf("graphql %s: %v", imp, err)
		}
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	if cacheable && ok {
		p.mu.Lock()
		// Unless a mutation went to the import meanwhile.
		if p.written[imp] == written {
			if p.cache == nil {
				p.cache = map[string]cachedResponse{}
			}
			now := time.Now()
			// Drop what expired, so the cache holds only live responses.
			for k, c := range p.cache {
				if now.After(c.expires) {
					delete(p.cache, k)
				}
			}
			p.cache[key] = cachedResponse{body: out, expires: now.Add(p.ttl)}
		}
		p.mu.Unlock()
	}
	writeJSON(w, out)
}

// forget drops what is kept of imp's queries, and of those on their way:
// a mutation is relayed to it, which may change what they answer. A page
// that reads after it writes reads what it wrote.
func (p *graphqlProxy) forget(imp string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.written == nil {
		p.written = map[string]int{}
	}
	p.written[imp]++
	for k := range p.cache {
		if strings.HasPrefix(k, imp+"\x00") {
			delete(p.cache, k)
		}
	}
}

// writes counts the times imp's queries were forgotten (see forget).
func (p *graphqlProxy) writes(imp string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.written[imp]
}

// onlyQueries reports whether document holds queries and nothing else:
// what a response may be kept for, and answered from. It is read as the
// import will read it, not by how it begins: a mutation after a comment, or
// beside a query in one document (picked by operationName), is a mutation,
// and a document that doesn't parse is nothing to keep.
func onlyQueries(document string) bool {
	doc, err := parser.ParseQuery(&ast.Source{Input: document})
	if err != nil || doc == nil || len(doc.Operations) == 0 {
		return false
	}
	for _, op := range doc.Operations {
		if op.Operation != ast.Query {
			return false
		}
	}
	return true
}

// runGraphQL sends req with client, in one request, returning the response
// as JSON, and whether it has no errors. Errors the server answered with
// are part of the response (the app raises them); failing to reach the
// server is err. It never sends req again: a request that failed may have
// reached the server all the same, and a mutation is not to be repeated.
func runGraphQL(ctx context.Context, client graphql.Client, req graphqlRequest) ([]byte, bool, error) {
	var res graphqlResponse
	gres := &graphql.Response{Data: &res.Data}
	err := client.MakeRequest(ctx, &graphql.Request{
		Query:     req.Query,
		Variables: req.Variables,
		OpName:    req.OperationName,
	}, gres)
	res.Errors = gres.Errors
	if err != nil && len(res.Errors) == 0 && !errors.As(err, &res.Errors) {
		return nil, false, err
	}
	if len(res.Data) == 0 {
		res.Data = json.RawMessage("null")
	}
	out, err := json.Marshal(res)
	if err != nil {
		return nil, false, err
	}
	return out, len(res.Errors) == 0, nil
}

// failedResponse is a GraphQL response holding only the error msg: what a
// host answers a query with when it couldn't send it, so that the app's
// rescuing sees it as it sees the server's errors.
func failedResponse(msg string) string {
	out, _ := json.Marshal(map[string]any{"data": nil, "errors": []map[string]string{{"message": msg}}})
	return string(out)
}

func (p *graphqlProxy) cached(key string) ([]byte, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	c, ok := p.cache[key]
	if !ok {
		return nil, false
	}
	if time.Now().After(c.expires) {
		delete(p.cache, key)
		return nil, false
	}
	return c.body, true
}

// gqlRoot is where a program compiled to JS builds a query block's Query
// of a GraphQL import, or a mutation block's Mutation (see dang's
// jsgen_query.go): $gqQuery("Import", ...), $gqMutation("Import", ...).
var gqlRoot = regexp.MustCompile(`\$gq(?:Query|Mutation)\("([^"\\]+)"`)

// queriedImports are the GraphQL imports js, an app compiled to JS, queries
// or mutates, its own or those of the native modules it imports, sorted.
func queriedImports(js string) []string {
	var imports []string
	for _, m := range gqlRoot.FindAllStringSubmatch(js, -1) {
		imports = append(imports, m[1])
	}
	slices.Sort(imports)
	return slices.Compact(imports)
}

// loopbackHosts are the Host headers a server listening on addr, a
// loopback address, answers to: DNS-rebinding pages name others. For
// another address, any.
func loopbackHosts(addr string) []string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil
	}
	if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return nil
	}
	hosts := []string{addr}
	for _, name := range []string{"localhost", "127.0.0.1", "::1"} {
		hostPort := net.JoinHostPort(name, port)
		hosts = append(hosts, hostPort)
		// Browsers leave the default port out: localhost, [::1].
		if port == "80" {
			hosts = append(hosts, strings.TrimSuffix(hostPort, ":80"))
		}
	}
	return hosts
}

// sameOrigin reports whether a request comes from a page of the server's
// own origin, as far as the browser says: by Sec-Fetch-Site, which browsers
// send, else by Origin, compared with the Host. (Behind a reverse proxy,
// the Host the server sees may not be the one the page names.)
func sameOrigin(r *http.Request) bool {
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" {
		return site == "same-origin" || site == "none"
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || u.Host != r.Host {
			return false
		}
	}
	return true
}

func writeJSON(w http.ResponseWriter, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}
