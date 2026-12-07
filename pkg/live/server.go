package live

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/Khan/genqlient/graphql"
	"github.com/vito/dang/v2/pkg/dang"
)

// Visitors the server keeps: a visitor idle for visitorTTL is forgotten,
// and beyond maxVisitors, the one idle longest is. A forgotten visitor's
// page gets 410 Gone for its events, and starts over when reloaded.
const (
	visitorTTL  = time.Hour
	maxVisitors = 1000
)

// server runs each visitor's runtime on the server (Options.Server).
type server struct {
	*http.ServeMux
	mod   *dang.Module
	title string
	// clients are the app's GraphQL imports, which its queries are sent
	// with (see perform).
	clients map[string]graphql.Client
	logf    func(format string, args ...any)
	// verbose logs every event handled, with its time.
	verbose bool

	mu       sync.Mutex
	visitors map[string]*visitor
	// ttl and max bound visitors (visitorTTL, maxVisitors); now is the
	// clock they're timed by.
	ttl time.Duration
	max int
	now func() time.Time
}

func newServer(mod *dang.Module, title, style string) *server {
	srv := &server{
		ServeMux: http.NewServeMux(),
		mod:      mod,
		title:    title,
		logf:     func(string, ...any) {},
		visitors: map[string]*visitor{},
		ttl:      visitorTTL,
		max:      maxVisitors,
		now:      time.Now,
	}
	srv.HandleFunc("GET /{$}", srv.page)
	srv.HandleFunc("POST /event", srv.event)
	srv.HandleFunc("POST /answer", srv.answer)
	srv.HandleFunc("POST /perform", srv.perform)
	serveAssets(srv.ServeMux, style)
	return srv
}

// A visitor is one page load's runtime.
type visitor struct {
	mu      sync.Mutex
	runtime dang.Value
	// sent are the ids of the query and mutation commands whose request
	// was sent and whose answer the runtime didn't take (see perform):
	// they are not sent again. Guarded by mu.
	sent map[int]bool
	// seen is when the visitor last sent anything, guarded by the
	// server's mu.
	seen time.Time
}

func (srv *server) page(w http.ResponseWriter, r *http.Request) {
	v, view, cmds, err := startVisitor(r.Context(), srv.mod)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	id := newID()
	srv.add(id, v)

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	attrs := fmt.Sprintf(` data-visitor="%s" data-commands="%s"`, html.EscapeString(id), html.EscapeString(cmds))
	_, _ = fmt.Fprint(w, page(srv.title, attrs, view, "client.js"))
}

// startVisitor starts a page load's runtime, the one the module's `live`
// is, returning it with its view and the commands it starts with.
func startVisitor(ctx context.Context, mod *dang.Module) (*visitor, string, string, error) {
	session, err := mod.NewSession(ctx)
	if err != nil {
		return nil, "", "", err
	}
	runtime, err := eval(ctx, session, "live")
	if err != nil {
		return nil, "", "", err
	}
	view, err := evalString(ctx, session, "live.html")
	if err != nil {
		return nil, "", "", err
	}
	cmds, err := evalString(ctx, session, "live.commands")
	if err != nil {
		return nil, "", "", err
	}
	return &visitor{runtime: runtime}, view, cmds, nil
}

// add keeps v as the visitor id, forgetting the visitors idle too long, and
// the one idle longest if there are too many.
func (srv *server) add(id string, v *visitor) {
	srv.mu.Lock()
	defer srv.mu.Unlock()
	now := srv.now()
	v.seen = now
	var oldest string
	for k, o := range srv.visitors {
		if now.Sub(o.seen) > srv.ttl {
			delete(srv.visitors, k)
		} else if oldest == "" || o.seen.Before(srv.visitors[oldest].seen) {
			oldest = k
		}
	}
	if len(srv.visitors) >= srv.max && oldest != "" {
		delete(srv.visitors, oldest)
	}
	srv.visitors[id] = v
}

// visitor is the visitor id, if the server still keeps it, now seen.
func (srv *server) visitor(id string) *visitor {
	srv.mu.Lock()
	defer srv.mu.Unlock()
	v := srv.visitors[id]
	if v == nil {
		return nil
	}
	now := srv.now()
	if now.Sub(v.seen) > srv.ttl {
		delete(srv.visitors, id)
		return nil
	}
	v.seen = now
	return v
}

// wireEvent is what the client sends for a DOM event: the version of the view
// it happened in, where, and what the handler may read.
type wireEvent struct {
	Version int    `json:"version"`
	Path    string `json:"path"`
	Type    string `json:"type"`
	Value   string `json:"value"`
	Checked bool   `json:"checked"`
	Key     string `json:"key"`
}

// fireSrc is the snippet firing ev on the runtime bound as live. The event's
// strings go into it as literals that escape every character but letters,
// digits and spaces, so nothing the client sends can be anything but a
// string.
func fireSrc(ev wireEvent) string {
	return fmt.Sprintf("live.fire(%d, %s, %s, value: %s, checked: %t, key: %s)",
		ev.Version, dangString(ev.Path), dangString(ev.Type), dangString(ev.Value), ev.Checked, dangString(ev.Key))
}

// wireAnswer is what the client sends when it performed a command that
// answers: the command's id, and its result as JSON text.
type wireAnswer struct {
	ID     int    `json:"id"`
	Result string `json:"result"`
}

func answerSrc(a wireAnswer) string {
	return fmt.Sprintf("live.answer(%d, %s)", a.ID, dangString(a.Result))
}

func (srv *server) event(w http.ResponseWriter, r *http.Request) {
	var ev wireEvent
	srv.serve(w, r, &ev, func() (string, string) { return fireSrc(ev), ev.Type + " " + ev.Path })
}

// answer dispatches the answer to a command the client performed.
func (srv *server) answer(w http.ResponseWriter, r *http.Request) {
	var a wireAnswer
	srv.serveWith(w, r, &a, func(ctx context.Context, v *visitor) (string, string, string, error) {
		view, cmds, err := v.answer(ctx, srv.mod, a)
		return fmt.Sprintf("answer %d", a.ID), view, cmds, err
	})
}

// answer dispatches a, the answer to a command the client performed. A
// query command is the server's to answer (see perform), and a mutation
// command: the client answering one could forge its data, which a chained
// query's arguments may be made of, sent with the app's credentials. An
// answer refused sends nothing, and leaves the command to be performed.
func (v *visitor) answer(ctx context.Context, mod *dang.Module, a wireAnswer) (string, string, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	session, err := mod.NewSession(ctx)
	if err != nil {
		return "", "", err
	}
	if err := session.Rebind("live", v.runtime); err != nil {
		return "", "", err
	}
	req, err := eval(ctx, session, fmt.Sprintf("live.request(%d)", a.ID))
	if err != nil {
		return "", "", err
	}
	if _, isQuery := req.(dang.StringValue); isQuery {
		return "", "", fmt.Errorf("command %d is a query or a mutation, which the server answers: post its id to /perform", a.ID)
	}
	return v.handleLocked(ctx, mod, answerSrc(a))
}

// wirePerform is what the client sends for a query command (Live's fetch)
// or a mutation command (Live's send): its id. The request is sent from
// here, where the runtime is, with the app's imports' credentials: the
// runtime says what it is (live.request), not the client.
type wirePerform struct {
	ID int `json:"id"`
}

// perform sends a query or mutation command the runtime sent, answering it
// with the response.
func (srv *server) perform(w http.ResponseWriter, r *http.Request) {
	var p wirePerform
	srv.serveWith(w, r, &p, func(ctx context.Context, v *visitor) (string, string, string, error) {
		view, cmds, err := v.perform(ctx, srv.mod, srv.clients, p.ID)
		return fmt.Sprintf("perform %d", p.ID), view, cmds, err
	})
}

// performTimeout is how long the server waits for an import to answer a
// query or a mutation it sent for a visitor, whose other events wait behind
// it: then the command is answered with the failure, and whether a mutation
// ran is not known.
const performTimeout = 2 * time.Minute

// errPerformed is performing a command whose request was sent already, and
// whose answer the runtime didn't take.
var errPerformed = errors.New("its request was sent already, and is not sent again: its answer failed to be handled")

// perform sends the query or the mutation the runtime sent with id, with
// clients, and answers it with the response: one that failed to send
// answers with the failure, as a GraphQL error. It returns the new
// runtime's view and commands, as handle does; a command not pending
// changes nothing.
//
// A command's request is sent once, whatever is asked again (a page
// restored from the browser's cache performs the commands it came with
// again, and anything may post an id twice). The runtime holds a command
// to be answered until its answer is dispatched, and v.mu makes one perform
// wait for another: so a second finds the command answered, and sends
// nothing. Where the answer couldn't be dispatched (the message it makes
// raised, say), the runtime still holds the command, and v.sent says its
// request went: asking again is an error, not a second request.
//
// Once the request is sent, the answer is dispatched whatever becomes of
// the client's request: a page that went away mid-mutation leaves a runtime
// that knows what the mutation answered.
func (v *visitor) perform(ctx context.Context, mod *dang.Module, clients map[string]graphql.Client, id int) (string, string, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.sent[id] {
		return "", "", fmt.Errorf("command %d: %w", id, errPerformed)
	}
	session, err := mod.NewSession(ctx)
	if err != nil {
		return "", "", err
	}
	if err := session.Rebind("live", v.runtime); err != nil {
		return "", "", err
	}
	args, err := eval(ctx, session, fmt.Sprintf("live.request(%d)", id))
	if err != nil {
		return "", "", err
	}
	result := failedResponse(fmt.Sprintf("command %d is no query", id))
	s, pending := args.(dang.StringValue)
	if pending {
		// Marked before it is sent: nothing after this sends it again.
		if v.sent == nil {
			v.sent = map[int]bool{}
		}
		v.sent[id] = true
		// From here on the client's going away changes nothing: a
		// request that is sent gets its answer dispatched, so that the
		// runtime knows what came of it whether or not this response
		// reaches the page. Only time bounds the wait for the import.
		ctx = context.WithoutCancel(ctx)
		sending, cancel := context.WithTimeout(ctx, performTimeout)
		result = sendQuery(sending, clients, s.Val)
		cancel()
	}
	view, cmds, err := v.handleLocked(ctx, mod, answerSrc(wireAnswer{ID: id, Result: result}))
	if err == nil {
		// Answered: the runtime no longer holds it, and says so itself.
		delete(v.sent, id)
	}
	return view, cmds, err
}

// sendQuery sends a query or mutation command's request (a Query's or a
// Mutation's request, see Live's fetch and send), with the client of the
// import it names, in one request, returning the response.
func sendQuery(ctx context.Context, clients map[string]graphql.Client, request string) string {
	var req struct {
		graphqlRequest
		API string `json:"api"`
	}
	dec := json.NewDecoder(strings.NewReader(request))
	dec.UseNumber()
	if err := dec.Decode(&req); err != nil {
		return failedResponse("GraphQL request: " + err.Error())
	}
	client, ok := clients[req.API]
	if !ok {
		return failedResponse("the app has no GraphQL import " + req.API)
	}
	out, _, err := runGraphQL(ctx, client, req.graphqlRequest)
	if err != nil {
		return failedResponse(fmt.Sprintf("GraphQL request to %s failed: %v", req.API, err))
	}
	return string(out)
}

// response is what the server answers an event or an answer with: the new
// view, and the commands the runtime sent, as JSON, for the client to
// perform. Both go in the body: in a header, the commands' text would reach
// the client as Latin-1, mangling everything else.
type response struct {
	HTML     string          `json:"html"`
	Commands json.RawMessage `json:"commands"`
}

// serve decodes the request's JSON into req, runs the snippet src returns
// for it on the visitor's runtime, and responds with the new view and the
// commands it sent (see response).
func (srv *server) serve(w http.ResponseWriter, r *http.Request, req any, src func() (string, string)) {
	srv.serveWith(w, r, req, func(ctx context.Context, v *visitor) (string, string, string, error) {
		snippet, what := src()
		view, cmds, err := v.handle(ctx, srv.mod, snippet)
		return what, view, cmds, err
	})
}

// serveWith is serve, with run doing what the request asks of the visitor:
// it returns what it did, for the log, and the new view and commands.
func (srv *server) serveWith(w http.ResponseWriter, r *http.Request, req any, run func(context.Context, *visitor) (string, string, string, error)) {
	if !sameOrigin(r) {
		http.Error(w, "cross-origin events are refused", http.StatusForbidden)
		return
	}
	v := srv.visitor(r.URL.Query().Get("visitor"))
	if v == nil {
		http.Error(w, "unknown visitor; reload the page", http.StatusGone)
		return
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	start := time.Now()
	what, view, cmds, err := run(r.Context(), v)
	if err != nil {
		srv.logf("%s: %v", what, err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if srv.verbose {
		srv.logf("%s: %s", what, time.Since(start).Round(time.Microsecond))
	}
	w.Header().Set("Content-Type", "application/json")
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(response{HTML: view, Commands: json.RawMessage(cmds)}); err != nil {
		srv.logf("%s: %v", what, err)
	}
}

// handle evaluates src, a snippet returning the visitor's runtime after an
// event or an answer, in a session of its own, and returns the new
// runtime's view and the commands it sent (as JSON).
//
// A session is used once: every snippet joining a session adds a frame to
// it, so one kept for the visitor would hold every runtime it ever had.
func (v *visitor) handle(ctx context.Context, mod *dang.Module, src string) (string, string, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.handleLocked(ctx, mod, src)
}

// handleLocked is handle, with v.mu held.
func (v *visitor) handleLocked(ctx context.Context, mod *dang.Module, src string) (string, string, error) {
	session, err := mod.NewSession(ctx)
	if err != nil {
		return "", "", err
	}
	if err := session.Rebind("live", v.runtime); err != nil {
		return "", "", err
	}
	next, err := eval(ctx, session, src)
	if err != nil {
		return "", "", err
	}
	if err := session.Rebind("live", next); err != nil {
		return "", "", err
	}
	view, err := evalString(ctx, session, "live.html")
	if err != nil {
		return "", "", err
	}
	cmds, err := evalString(ctx, session, "live.commands")
	if err != nil {
		return "", "", err
	}
	v.runtime = next
	return view, cmds, nil
}

func eval(ctx context.Context, session *dang.Session, src string) (dang.Value, error) {
	snippet, err := session.Check(ctx, "", src)
	if err != nil {
		return nil, err
	}
	return snippet.Eval(ctx)
}

func evalString(ctx context.Context, session *dang.Session, src string) (string, error) {
	val, err := eval(ctx, session, src)
	if err != nil {
		return "", err
	}
	s, ok := val.(dang.StringValue)
	if !ok {
		return "", fmt.Errorf("%s: expected a String, got %s", src, val)
	}
	return s.Val, nil
}

// dangString writes s as a Dang string literal.
func dangString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		if r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r) || r == ' ') {
			b.WriteRune(r)
		} else {
			fmt.Fprintf(&b, `\U%08x`, r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

func newID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}
