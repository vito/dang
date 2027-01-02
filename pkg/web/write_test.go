package web

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// These tests write through the client as it is shipped, on both hosts, to an
// upstream that counts the mutations it gets: each command is one, whatever is
// cut, posted again, or raised on the way, and none holds up the page.

// ledger is a GraphQL server to add names to: add(name) is written as it
// comes, and answered once the test releases that name.
type ledger struct {
	*upstream
	mu sync.Mutex
	// answered are the names whose answer was sent.
	answered []string
}

func newLedger(t *testing.T) *ledger {
	l := &ledger{upstream: &upstream{held: map[string]chan struct{}{}}}
	l.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Query     string
			Variables map[string]string
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		if !strings.HasPrefix(req.Query, "mutation") {
			_, _ = fmt.Fprintf(w, `{"data": {"f0": %d}}`, len(l.requests()))
			return
		}
		name := req.Variables["v0"]
		l.upstream.mu.Lock()
		l.got = append(l.got, name)
		l.upstream.mu.Unlock()
		select {
		case <-l.gate(name):
		case <-r.Context().Done():
			return
		}
		l.mu.Lock()
		l.answered = append(l.answered, name)
		l.mu.Unlock()
		switch name {
		case "lost":
			// Written, and the connection cut before it says so.
			panic(http.ErrAbortHandler)
		case "nobody":
			_, _ = io.WriteString(w, `{"data": {"f0": null}}`)
		default:
			_, _ = fmt.Fprintf(w, `{"data": {"f0": {"name": %q}}}`, name)
		}
	}))
	t.Cleanup(func() {
		l.CloseClientConnections()
		l.Close()
	})
	return l
}

func (l *ledger) answers() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.answered)
}

// wrote checks that the mutations since the first before are of names.
func (l *ledger) wrote(t *testing.T, before int, names ...string) {
	t.Helper()
	if got := l.requests()[before:]; !slices.Equal(got, names) {
		t.Errorf("the upstream got the mutations %q, want %q", got, names)
	}
}

// ledgerApp is an app adding to the ledger l: its draft names who to add, and
// what came of each goes at the end of its rows. It shows the total it last
// read, -1 until it has. Its paths: the draft 0, add 1, add twice 2, count 3.
func ledgerApp(t *testing.T, l *ledger) string {
	return writeApp(t, map[string]string{
		"schema.graphqls": "type Query { total: Int! }\ntype Mutation { add(name: String!): Person }\ntype Person { name: String! }\n",
		"app/dang.toml":   "[imports.Test]\nschema = \"../schema.graphqls\"\nendpoint = \"" + l.URL + "\"\n",
		"app/main.dang": `import HTML
import Test
import Web

type Load {}
type Draft { text: String! }
type Add {}
type AddTwice {}
type Count {}
type Added { name: String! }
type Total { of: Int! }
type Failed { message: String! }
union Msg = Load | Draft | Add | AddTwice | Count | Added | Total | Failed

type App implements Component[Msg!] {
  draft: String! = "ann"
  count: Int! = 0
  written: Int! = -1
  rows: [String!]! = []

  update(msg: Msg!): App! {
    case (msg) {
      l: Load! => { emit readTotal }
      d: Draft! => { draft = d.text }
      a: Add! => { emit add(draft) }
      a: AddTwice! => {
        emit add(draft)
        emit add(draft)
      }
      c: Count! => { count += 1 }
      a: Added! => {
        if (a.name == "boom") { raise "no row for boom" }
        rows += ["added ${a.name} at ${count}"]
        emit readTotal
      }
      t: Total! => { written = t.of }
      f: Failed! => { rows += ["failed: ${f.message}"] }
    }
    self
  }

  let readTotal: Cmd[Msg!]! { fetch(total).attempt(onSuccess: Total, onError: { e => Failed(e.message) }) }

  let add(name: String!): Cmd[Msg!]! {
    send(Mutation.add(name: name)!.name).map { n => Added(n) }.attempt(onSuccess: { value => value }, onError: { e => Failed(e.message) })
  }

  view: View[Msg!]! {
    section {[
      input(value: draft, onInput: { v => Draft(v) }),
      button("add", onClick: Add),
      button("add twice", onClick: AddTwice),
      button("count", onClick: Count),
      p("count ${count}, draft ${draft}, total ${written}"),
      ul { rows.map { r => li(r) } },
    ]}
  }
}

let app = start(App, init: Load)
`})
}

// add types name and adds it.
func (p *clientPage) add(name string) {
	p.t.Helper()
	p.run(fmt.Sprintf(`fire("0", "input", {value: %q}); fire("1", "click")`, name))
}

// settled checks, once the page had time to send more, that it shows text as
// often as n.
func (p *clientPage) settled(text string, n int) {
	p.t.Helper()
	time.Sleep(300 * time.Millisecond)
	if html := p.run("return html()").(string); strings.Count(html, text) != n {
		p.t.Errorf("the view has %q %d times, want %d:\n%s", text, strings.Count(html, text), n, html)
	}
}

// While a mutation is on its way the page goes on, and its answer reaches the
// runtime as it is then, once, in that visitor's page alone; what the app reads
// next sees the write.
func TestClientWriteInFlight(t *testing.T) {
	l := newLedger(t)
	onHosts(t, ledgerApp(t, l), func(t *testing.T, name string, host http.Handler) {
		before := len(l.requests())
		page, other := open(t, host), open(t, host)
		page.add(name)
		l.await(t, before+1)
		page.run(`fire("3", "click"); fire("3", "click"); fire("0", "input", {value: "next"})`)
		page.until("count 2, draft next")
		page.settled("added", 0)
		other.run(`fire("3", "click")`)
		other.until("count 1, draft ann")

		l.release(name)
		page.until("added "+name+" at 2", fmt.Sprintf("count 2, draft next, total %d", before+1))
		page.settled("added", 1)
		other.settled("added", 0)
		l.wrote(t, before, name)
		page.noErrors()
		other.noErrors()
	})
}

// Two commands are two mutations, alike as they are.
func TestClientWritesTwice(t *testing.T) {
	l := newLedger(t)
	l.release("ann")
	onHosts(t, ledgerApp(t, l), func(t *testing.T, _ string, host http.Handler) {
		before := len(l.requests())
		page := open(t, host)
		page.run(`fire("2", "click")`)
		page.until(fmt.Sprintf("total %d", before+2))
		page.settled("added ann", 2)
		l.wrote(t, before, "ann", "ann")
		page.noErrors()
	})
}

// A mutation that ran without its answer arriving, or being the data asserted
// (the null of a user added), is a failure the app rescues, and one whose
// answer raises in update is reported. None is sent again, and the page goes
// on.
func TestClientWriteFails(t *testing.T) {
	l := newLedger(t)
	for _, name := range []string{"lost", "nobody", "boom", "bo"} {
		l.release(name)
	}
	onHosts(t, ledgerApp(t, l), func(t *testing.T, _ string, host http.Handler) {
		before := len(l.requests())
		page := open(t, host)
		page.until(fmt.Sprintf("total %d", before))
		page.add("lost")
		page.until("failed: GraphQL request to Test failed")
		page.add("nobody")
		page.until("failed: add: null is not allowed for Person!")
		page.noErrors()

		page.add("boom")
		page.run(`for (const end = Date.now() + 10000; !errors.length && Date.now() < end; ) await new Promise((r) => setTimeout(r, 5))`)
		if errs := page.strings("return errors"); len(errs) != 1 || !strings.Contains(errs[0], "no row for boom") {
			t.Errorf("reported %q, want what update raised", errs)
		}
		page.add("bo")
		page.until("added bo at 0")
		page.settled("<li>failed", 2)
		l.wrote(t, before, "lost", "nobody", "boom", "bo")
	})
}

// A page that goes away while its mutation is on its way leaves it to finish:
// the import isn't cut off, and hears of it once.
func TestClientLeavesMidWrite(t *testing.T) {
	l := newLedger(t)
	onHosts(t, ledgerApp(t, l), func(t *testing.T, name string, host http.Handler) {
		before := len(l.requests())
		page := open(t, host)
		page.add(name)
		l.await(t, before+1)
		page.leave()
		// Time for the host to notice, and for the import to.
		time.Sleep(300 * time.Millisecond)
		l.release(name)
		eventually(t, func() bool { return slices.Contains(l.answers(), name) }, func() string {
			return "the mutation was cut off with the page that sent it"
		})
		l.wrote(t, before, name)
		next := open(t, host)
		next.until(fmt.Sprintf("total %d", before+1))
	})
}

// A page whose connections are cut writes once. On the server, it posts again
// until it hears, and shows the answer once; in the page, where nobody else
// holds the command, the write is a failure, though it ran.
func TestClientWriteCut(t *testing.T) {
	l := newLedger(t)
	l.release("ann")
	onHosts(t, ledgerApp(t, l), func(t *testing.T, name string, host http.Handler) {
		for _, tc := range []struct {
			what  string
			after bool
			cut   []string
		}{
			{"before the host hears", false, []string{"/event", "/perform", "/sync"}},
			{"before the reply", true, []string{"/event", "/perform", "/sync"}},
			{"before the reply to a perform", true, []string{"/perform", "/perform", "/perform"}},
		} {
			t.Run(tc.what, func(t *testing.T) {
				before := len(l.requests())
				// Once the page read the total: what is cut is the write.
				up := make(chan struct{})
				cutting := cuts(host, tc.after, append(slices.Clone(tc.cut), "/graphql/Test")...)
				page := open(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					select {
					case <-up:
						cutting.ServeHTTP(w, r)
					default:
						host.ServeHTTP(w, r)
					}
				}))
				page.until(fmt.Sprintf("total %d", before))
				close(up)
				page.run(`fire("1", "click")`)
				if name == "js" {
					page.until("failed: GraphQL request to Test failed")
					page.settled("<li>failed", 1)
					if tc.after {
						l.wrote(t, before, "ann")
					} else {
						l.wrote(t, before)
					}
				} else {
					page.until("added ann at 0", fmt.Sprintf("total %d", before+1))
					page.settled("added ann", 1)
					l.wrote(t, before, "ann")
				}
				page.noErrors()
			})
		}
	})
}

// A browser posts again, by itself, what it posted on a connection it used
// before and found cut with no reply, mutations too: the host sends one on
// once for each command, and answers the post made again as the first, whether
// or not the first is done.
func TestProxyRelaysOnce(t *testing.T) {
	l := newLedger(t)
	host, err := NewHost(context.Background(), ledgerApp(t, l), Options{Logf: t.Logf})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	post := func(ctx context.Context, key, name string) <-chan string {
		body, _ := json.Marshal(graphqlRequest{
			Query:         "mutation Mutation($v0: String!) { f0: add(name: $v0) { name } }",
			Variables:     map[string]any{"v0": name},
			OperationName: "Mutation",
		})
		req := httptest.NewRequestWithContext(ctx, "POST", "/graphql/Test"+key, strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		reply := make(chan string, 1)
		go func() {
			rec := httptest.NewRecorder()
			host.ServeHTTP(rec, req)
			reply <- fmt.Sprint(rec.Code, " ", strings.TrimSpace(rec.Body.String()))
		}()
		return reply
	}
	ctx := context.Background()
	cut, leave := context.WithCancel(ctx)
	first := post(cut, "?post=a.1", "ann")
	l.await(t, 1)
	again := post(ctx, "?post=a.1", "ann")
	leave()
	time.Sleep(50 * time.Millisecond)
	l.release("ann")
	want := `200 {"data":{"f0":{"name":"ann"}}}`
	for i, reply := range []<-chan string{first, again, post(ctx, "?post=a.1", "ann")} {
		if got := <-reply; got != want {
			t.Errorf("post %d of the command got %s, want %s", i, got, want)
		}
	}
	l.wrote(t, 0, "ann")

	// Its failure is the answer too, not a reason to send it again.
	l.release("lost")
	for range 2 {
		if got := <-post(ctx, "?post=a.2", "lost"); !strings.HasPrefix(got, "502 ") {
			t.Errorf("a lost answer: got %s, want a failure", got)
		}
	}
	l.wrote(t, 0, "ann", "lost")

	// Another command's, another page's, one of no key, or another mutation
	// by a key: each is its own.
	for _, key := range []string{"?post=a.3", "?post=b.1", "", ""} {
		<-post(ctx, key, "ann")
	}
	l.release("bo")
	<-post(ctx, "?post=a.1", "bo")
	l.wrote(t, 0, "ann", "lost", "ann", "ann", "ann", "ann", "bo")
}

// With queries kept, a mutation forgets those of its import: a page reads what
// was written, by itself or by one that left before it was answered.
func TestWriteForgetsKeptQueries(t *testing.T) {
	l := newLedger(t)
	host, err := NewHost(context.Background(), ledgerApp(t, l), Options{GraphQLTTL: time.Hour, Logf: t.Logf})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	page := open(t, host)
	page.add("ann")
	l.await(t, 1)
	// Kept while the mutation is on its way, and stale once it is written.
	open(t, host).until("total 1")
	l.release("ann")
	page.until("added ann at 0", "total 1")

	leaving := open(t, host)
	leaving.add("bo")
	l.await(t, 2)
	leaving.leave()
	l.release("bo")
	eventually(t, func() bool { return slices.Contains(l.answers(), "bo") }, func() string { return "cut off" })
	next := open(t, host)
	next.until("total 2")
	next.settled("total 2", 1)
}
