package web

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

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
	// commands is the script of the handlers of the app's host commands, or
	// "" (see bindCommands).
	commands    string
	subscribing bool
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
	// timeout bounds sending a query (requestTimeout).
	timeout time.Duration
}

func newServer(mod *dang.Module, title, style, commands string) *server {
	srv := &server{
		ServeMux: http.NewServeMux(),
		mod:      mod,
		title:    title,
		commands: commands,
		logf:     func(string, ...any) {},
		visitors: map[string]*visitor{},
		ttl:      visitorTTL,
		max:      maxVisitors,
		now:      time.Now,
		timeout:  requestTimeout,
	}
	srv.HandleFunc("GET /{$}", srv.page)
	srv.HandleFunc("POST /event", srv.event)
	srv.HandleFunc("POST /answer", srv.answer)
	srv.HandleFunc("POST /perform", srv.perform)
	srv.HandleFunc("POST /sync", srv.sync)
	if commands != "" && hasSources(mod.Checked()) {
		srv.subscribing = true
		srv.HandleFunc("POST /deliver", srv.deliver)
	}
	serveAssets(srv.ServeMux, style, commands)
	return srv
}

// A visitor is one page load's runtime. What changes it, an event or an
// answer, takes its turn holding mu; sending a query's request (see perform)
// doesn't, so events go on being handled while one is on its way.
type visitor struct {
	mu      sync.Mutex
	runtime dang.Value
	// view is the runtime's view, and outbox the commands it sent that the
	// page wasn't given yet, in the order it sent them. The page's client
	// is handed both in answer to one request at a time (see take), so it
	// sees them in that order, whatever request made them.
	view    string
	version int
	dirty   bool
	reports []string
	outbox  []json.RawMessage
	// The desired sources, never connections. Nil for programs without any.
	sources json.RawMessage
	// performs are the query commands whose request was sent, until the
	// runtime takes their answer (see perform).
	performs map[int]*performing
	// posted is the key of the client's last post handled, and reply and
	// failed what it was answered with (see once).
	posted string
	reply  *response
	failed error
	// seen is when the visitor last sent anything, guarded by the
	// server's mu.
	seen time.Time
}

// performing is a query command whose request was sent. done is closed when
// its answer was dispatched, or failed to be, with err.
type performing struct {
	done chan struct{}
	err  error
}

// newVisitor starts a runtime of mod's app.
func newVisitor(ctx context.Context, mod *dang.Module) (*visitor, error) {
	return startVisitor(ctx, mod, false)
}

func startVisitor(ctx context.Context, mod *dang.Module, subscribing bool) (*visitor, error) {
	session, err := mod.NewSession(ctx)
	if err != nil {
		return nil, err
	}
	// The page shows its first view, whatever is handled before it sends
	// anything.
	runtime, err := eval(ctx, session, "app.keep([app.version])")
	if err != nil {
		return nil, err
	}
	v := &visitor{performs: map[int]*performing{}}
	if subscribing {
		v.sources = json.RawMessage{}
	}
	if err := v.become(ctx, session, runtime, false); err != nil {
		return nil, err
	}
	return v, nil
}

// become makes runtime, bound as app in session, the visitor's, with its view
// and the commands it sent, once both are made: a runtime that fails to give
// either isn't kept.
func (v *visitor) become(ctx context.Context, session *dang.Session, runtime dang.Value, answer bool) error {
	var report dang.StringValue
	var completed bool
	if answer {
		value, err := eval(ctx, session, "app.completion")
		if err != nil {
			return err
		}
		report, completed = value.(dang.StringValue)
	}
	view, version := v.view, v.version
	if !completed {
		// Raw and custom views need not have a root element carrying
		// data-version. Send the runtime's version alongside the HTML.
		value, err := eval(ctx, session, "app.version")
		if err != nil {
			return err
		}
		n, ok := value.(dang.IntValue)
		if !ok {
			return fmt.Errorf("app.version: expected an Int, got %s", value)
		}
		version = n.Val
		view, err = evalString(ctx, session, "app.html")
		if err != nil {
			return err
		}
	}
	text, err := evalString(ctx, session, "app.commands")
	if err != nil {
		return err
	}
	var cmds []json.RawMessage
	if err := json.Unmarshal([]byte(text), &cmds); err != nil {
		return fmt.Errorf("app.commands: %w", err)
	}
	if v.sources != nil {
		sources, err := evalString(ctx, session, "app.sources")
		if err != nil {
			return err
		}
		v.sources = json.RawMessage(sources)
	}
	// A discarded GraphQL task may finish between page posts. Queue each
	// report like a command; don't lose an earlier update's view either.
	if !completed {
		v.dirty = true
	} else if report.Val != "" {
		v.reports = append(v.reports, report.Val)
	}
	v.runtime, v.view, v.version = runtime, view, version
	v.outbox = append(v.outbox, cmds...)
	return nil
}

// take hands over the view, and the commands sent since the last time.
func (v *visitor) take() response {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.takeLocked()
}

func (v *visitor) takeLocked() response {
	cmds := v.outbox
	if cmds == nil {
		cmds = []json.RawMessage{}
	}
	v.outbox = nil
	res := response{HTML: v.view, Version: v.version, Commands: cmds, Sources: v.sources, Unchanged: !v.dirty, Reports: v.reports}
	v.dirty, v.reports = false, nil
	return res
}

func (srv *server) page(w http.ResponseWriter, r *http.Request) {
	v, err := startVisitor(r.Context(), srv.mod, srv.subscribing)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	start := v.take()
	cmds, err := json.Marshal(start.Commands)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	id := newID()
	srv.add(id, v)

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	attrs := fmt.Sprintf(` data-visitor="%s" data-commands="%s"`, html.EscapeString(id), html.EscapeString(string(cmds)))
	attrs += fmt.Sprintf(` data-initial-version="%d"`, start.Version)
	if start.Sources != nil {
		attrs += ` data-sources="true"` // The page asks /sync for the current list.
	}
	_, _ = fmt.Fprint(w, page(srv.title, attrs, start.HTML, scripts("", srv.commands)...))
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
	wireViews
}

// wireViews is the part of each of the client's posts that says which views the
// page's next events may come from, by their versions: the one it shows, and
// the one before while an event waits that rendering this one fired.
type wireViews struct {
	Views []int `json:"views"`
}

// maxViews is how many views a page may have the server keep.
const maxViews = 2

// call is a snippet to evaluate on a visitor's runtime, bound as app. The
// strings it takes are bound too, as arg0, arg1 and so on. A client may have
// sent them: they are never source, and a long one costs no parsing.
type call struct {
	answer bool
	src    string
	args   []string
}

// fireCall fires ev on the runtime.
func fireCall(ev wireEvent) call {
	return call{
		src:  fmt.Sprintf("app.fire(%d, arg0, arg1, value: arg2, checked: %t, key: arg3)", ev.Version, ev.Checked),
		args: []string{ev.Path, ev.Type, ev.Value, ev.Key},
	}
}

// wireAnswer is what the client sends when it performed a command that
// answers: the command's id, and its result as JSON text.
type wireAnswer struct {
	ID     int    `json:"id"`
	Result string `json:"result"`
	wireViews
}

func answerCall(a wireAnswer) call {
	return call{answer: true, src: fmt.Sprintf("app.answer(%d, arg0)", a.ID), args: []string{a.Result}}
}

// keeping is c, which evaluates to a runtime, keeping the views the page says
// its events may come from, and its newest, which the reply takes there. The
// page renders a reply's view only when no event waits to be posted, so whatever
// it posts next comes from one of these, however many events waited and answers
// were handled meanwhile.
func (c call) keeping(page wireViews) call {
	var versions []string
	for _, v := range page.Views[:min(len(page.Views), maxViews)] {
		versions = append(versions, strconv.Itoa(v))
	}
	c.src += ".keep([" + strings.Join(versions, ", ") + "])"
	return c
}

// event fires a DOM event on the visitor's runtime.
func (srv *server) event(w http.ResponseWriter, r *http.Request) {
	var ev wireEvent
	srv.serve(w, r, &ev, func(ctx context.Context, v *visitor, key string) (string, *response, error) {
		res, err := v.handle(ctx, srv.mod, key, fireCall(ev).keeping(ev.wireViews))
		return ev.Type + " " + ev.Path, res, err
	})
}

// answer dispatches the answer to a command the client performed.
func (srv *server) answer(w http.ResponseWriter, r *http.Request) {
	var a wireAnswer
	srv.serve(w, r, &a, func(ctx context.Context, v *visitor, key string) (string, *response, error) {
		res, err := v.answer(ctx, srv.mod, key, a)
		return fmt.Sprintf("answer %d", a.ID), res, err
	})
}

// deliver takes untrusted input just like an event. The page can't specify
// a handler, command or URL: only the runtime knows what still has this id.
func (srv *server) deliver(w http.ResponseWriter, r *http.Request) {
	var d struct {
		ID      int    `json:"id"`
		Signals string `json:"signals"`
		wireViews
	}
	srv.serve(w, r, &d, func(ctx context.Context, v *visitor, key string) (string, *response, error) {
		// Only count objects here. Don't allocate a copy of every signal in
		// a potentially oversized batch. Web decodes the fields once, below.
		var batch []struct{}
		if err := json.Unmarshal([]byte(d.Signals), &batch); err != nil || len(batch) == 0 || len(batch) > 64 {
			return "deliver", nil, errors.New("expected 1 to 64 signals")
		}
		c := call{src: fmt.Sprintf("app.deliver(%d, arg0)", d.ID), args: []string{d.Signals}}
		res, err := v.handle(ctx, srv.mod, key, c.keeping(d.wireViews))
		return fmt.Sprintf("deliver %d", d.ID), res, err
	})
}

// sync hands the client the runtime's view and commands as they are,
// dispatching nothing: it asks after a query command it had performed settles,
// for what its answer made.
func (srv *server) sync(w http.ResponseWriter, r *http.Request) {
	var s wireViews
	srv.serve(w, r, &s, func(ctx context.Context, v *visitor, key string) (string, *response, error) {
		res, err := v.sync(ctx, srv.mod, key, s)
		return "sync", res, err
	})
}

// sync keeps the views the page says its events may come from, and hands over
// the view and the commands as they are.
func (v *visitor) sync(ctx context.Context, mod *dang.Module, key string, page wireViews) (*response, error) {
	return v.once(ctx, key, func() error {
		// Its view is the same, and its commands are in the outbox.
		next, _, err := v.evalLocked(ctx, mod, call{src: "app"}.keeping(page))
		if err == nil {
			v.runtime = next
		}
		return err
	})
}

// answer dispatches a, the answer to a command the client performed. A
// query command is the server's to answer (see perform), and a mutation
// command: the client answering one could forge its data, which a chained
// query's arguments may be made of, sent with the app's credentials. An
// answer refused sends nothing, and leaves the command to be performed.
func (v *visitor) answer(ctx context.Context, mod *dang.Module, key string, a wireAnswer) (*response, error) {
	return v.once(ctx, key, func() error {
		_, isQuery, err := v.requestLocked(ctx, mod, a.ID)
		if err != nil {
			return err
		}
		if isQuery {
			return fmt.Errorf("command %d is a query or a mutation, which the server answers: post its id to /perform", a.ID)
		}
		return v.handleLocked(ctx, mod, answerCall(a).keeping(a.wireViews))
	})
}

// once does step, what the client's post named key asks, and hands over the
// view and the commands then. The client makes one such post at a time, and
// makes it again, by the same key, when its connection was cut before the
// reply: that is answered as the first was, doing nothing, so that no event is
// handled twice, and no command is lost with the reply it was in. A post with
// no key is a new one.
func (v *visitor) once(ctx context.Context, key string, step func() error) (*response, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if key != "" && key == v.posted {
		return v.reply, v.failed
	}
	err := ctx.Err()
	if err == nil {
		err = step()
	}
	if err != nil && ctx.Err() != nil {
		// Cut short by the client's going away: not handled, as yet.
		return nil, err
	}
	v.posted, v.reply, v.failed = key, nil, err
	if err == nil {
		res := v.takeLocked()
		v.reply = &res
	}
	return v.reply, v.failed
}

// requestLocked is the request of the query command sent with id, if it is
// one the runtime waits for the answer of. v.mu is held.
func (v *visitor) requestLocked(ctx context.Context, mod *dang.Module, id int) (string, bool, error) {
	req, _, err := v.evalLocked(ctx, mod, call{src: fmt.Sprintf("app.request(%d)", id)})
	if err != nil {
		return "", false, err
	}
	s, isQuery := req.(dang.StringValue)
	return s.Val, isQuery, nil
}

// wirePerform is what the client sends for a query command (Web's fetch)
// or a mutation command (Web's send): its id. The request is sent from
// here, where the runtime is, with the app's imports' credentials: the
// runtime says what it is (app.request), not the client.
type wirePerform struct {
	ID int `json:"id"`
}

// perform sends a query command the runtime sent, answering it with the
// response. It says only that it did (204): what the answer made, the client
// asks for in turn with its events (see sync), so that no view or command
// reaches the page out of order.
func (srv *server) perform(w http.ResponseWriter, r *http.Request) {
	var p wirePerform
	srv.serve(w, r, &p, func(ctx context.Context, v *visitor, _ string) (string, *response, error) {
		return fmt.Sprintf("perform %d", p.ID), nil, v.perform(ctx, srv.mod, srv.clients, srv.timeout, p.ID)
	})
}

// requestTimeout is how long a host waits for an import to answer a query or
// a mutation it sent: then the command is answered with the failure, and
// whether a mutation ran is not known.
const requestTimeout = 2 * time.Minute

// errPerformed is performing a command whose request was sent already, and
// whose answer the runtime didn't take.
var errPerformed = errors.New("its request was sent already, and is not sent again: its answer failed to be handled")

// perform sends the query the runtime sent with id, with clients, waiting up
// to timeout for the response, and answers it with that: one that failed to
// send answers with the failure, as a GraphQL error. Performing a command
// that isn't a query the runtime waits for changes nothing.
//
// The visitor isn't held while the request is on its way: later events, and
// other answers, are handled meanwhile, and the answer is dispatched on
// whatever the runtime is when it comes.
//
// A command's request is sent once, whatever is asked again (a page posts an
// id again when its connection was cut before the reply, and one restored from
// the browser's cache performs the commands it came with again): the first
// perform of an id marks it (v.performs) before it lets go of the visitor to
// send, and any other waits for that one. Once the answer is dispatched, the runtime no longer
// holds the command, and says so. Where the answer couldn't be dispatched
// (the message it makes raised, say), the runtime still holds it, and so does
// v.performs: asking again is an error, not a second request.
//
// Once the request is sent, the answer is dispatched whatever becomes of
// the client's request: a page that went away mid-mutation leaves a runtime
// that knows what the mutation answered.
func (v *visitor) perform(ctx context.Context, mod *dang.Module, clients map[string]graphql.Client, timeout time.Duration, id int) error {
	v.mu.Lock()
	if p := v.performs[id]; p != nil {
		v.mu.Unlock()
		select {
		case <-p.done:
		case <-ctx.Done():
			return ctx.Err()
		}
		if p.err != nil {
			return fmt.Errorf("command %d: %w: %w", id, errPerformed, p.err)
		}
		return nil
	}
	request, isQuery, err := v.requestLocked(ctx, mod, id)
	if err != nil || !isQuery {
		v.mu.Unlock()
		return err
	}
	// Marked before it is sent: nothing after this sends it again.
	p := &performing{done: make(chan struct{}), err: errors.New("the server failed")}
	v.performs[id] = p
	v.mu.Unlock()
	defer close(p.done)

	// From here on the client's going away changes nothing: only time bounds
	// the wait for the import.
	ctx = context.WithoutCancel(ctx)
	sending, cancel := context.WithTimeout(ctx, timeout)
	result := sendQuery(sending, clients, request)
	cancel()

	v.mu.Lock()
	defer v.mu.Unlock()
	p.err = v.handleLocked(ctx, mod, answerCall(wireAnswer{ID: id, Result: result}))
	if p.err == nil {
		// Answered: the runtime no longer holds it, and says so itself.
		delete(v.performs, id)
	}
	return p.err
}

// sendQuery sends a query or mutation command's request (a Query's or a
// Mutation's request, see Web's fetch and send), with the client of the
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

// response is what the server answers an event or an answer with: the view,
// and the commands the runtime sent, as JSON, for the client to perform. Both
// go in the body: in a header, the commands' text would reach the client as
// Latin-1, mangling everything else.
type response struct {
	Unchanged bool              `json:"unchanged,omitempty"`
	Reports   []string          `json:"reports,omitempty"`
	HTML      string            `json:"html"`
	Version   int               `json:"version"`
	Commands  []json.RawMessage `json:"commands"`
	Sources   json.RawMessage   `json:"sources,omitempty"`
}

// maxPost bounds the body of a client's post. An answer may be anything the
// page has stored, which the app could save and so has to be able to load: a
// browser stores about 5 Mi UTF-16 units for a site, and here, as JSON in JSON,
// each takes up to 7 bytes.
const maxPost = 40 << 20

// serve decodes the request's JSON into req and responds with what run, doing
// what it asks of the visitor, returns: what it did, for the log, and the
// response, nil for none. run is given the post's key (see once).
func (srv *server) serve(w http.ResponseWriter, r *http.Request, req any, run func(ctx context.Context, v *visitor, key string) (string, *response, error)) {
	if !sameOrigin(r) {
		http.Error(w, "cross-origin events are refused", http.StatusForbidden)
		return
	}
	v := srv.visitor(r.URL.Query().Get("visitor"))
	if v == nil {
		http.Error(w, "unknown visitor; reload the page", http.StatusGone)
		return
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxPost)).Decode(req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	start := time.Now()
	what, res, err := run(r.Context(), v, r.URL.Query().Get("post"))
	if err != nil {
		srv.logf("%s: %v", what, err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if srv.verbose {
		srv.logf("%s: %s", what, time.Since(start).Round(time.Microsecond))
	}
	if res == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(res); err != nil {
		srv.logf("%s: %v", what, err)
	}
}

// handle evaluates c, a call returning the visitor's runtime after an event or
// an answer, and takes the new runtime's view and commands. If c fails, the
// visitor keeps the runtime it had.
func (v *visitor) handle(ctx context.Context, mod *dang.Module, key string, c call) (*response, error) {
	return v.once(ctx, key, func() error { return v.handleLocked(ctx, mod, c) })
}

// handleLocked is handle, with v.mu held, leaving what it made to be taken.
func (v *visitor) handleLocked(ctx context.Context, mod *dang.Module, c call) error {
	next, session, err := v.evalLocked(ctx, mod, c)
	if err != nil {
		return err
	}
	if err := session.Rebind("app", next); err != nil {
		return err
	}
	return v.become(ctx, session, next, c.answer)
}

// evalLocked evaluates c on the visitor's runtime, in a session of its own,
// which it returns too: every snippet joining a session adds a frame to it, so
// one kept for the visitor would hold every runtime it ever had. v.mu is held.
func (v *visitor) evalLocked(ctx context.Context, mod *dang.Module, c call) (dang.Value, *dang.Session, error) {
	session, err := mod.NewSession(ctx)
	if err != nil {
		return nil, nil, err
	}
	if err := session.Rebind("app", v.runtime); err != nil {
		return nil, nil, err
	}
	for i, arg := range c.args {
		session.BindString(fmt.Sprintf("arg%d", i), arg)
	}
	val, err := eval(ctx, session, c.src)
	return val, session, err
}

// eval evaluates src in session. The host sends the app's GraphQL (see
// perform), so its code may not: that is refused as the app loads, and this
// holds for anything the checks there can't see.
func eval(ctx context.Context, session *dang.Session, src string) (dang.Value, error) {
	ctx = dang.ContextRefusingGraphQL(ctx, errSendsGraphQL)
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

func newID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}
