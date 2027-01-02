package web

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// These tests drive the client as it is shipped: a page a host serves, its
// scripts run under node in the DOM of testdata/page.js, on both hosts.

// hosts are the two hosts, by name: every behavior here is both's.
var hosts = map[string]Options{"js": {}, "server": {Server: true}}

// onHosts runs test against the app in dir on each host.
func onHosts(t *testing.T, dir string, test func(t *testing.T, name string, host http.Handler)) {
	t.Helper()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}
	for name, opts := range hosts {
		t.Run(name, func(t *testing.T) {
			opts.Logf = t.Logf
			host, err := NewHost(context.Background(), dir, opts)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(host.Close)
			test(t, name, host)
		})
	}
}

// clientPage is an open page.
type clientPage struct {
	t   *testing.T
	in  io.Writer
	out *bufio.Scanner
	// leave closes the page, and its connections with it.
	leave func()
}

// open opens a page of the host h, as opts say (see testdata/page.js).
func open(t *testing.T, h http.Handler, opts ...string) *clientPage {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(func() {
		srv.CloseClientConnections()
		srv.Close()
	})
	cmd := exec.Command("node", append([]string{"testdata/page.js", srv.URL + "/"}, opts...)...)
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	leave := sync.OnceFunc(func() {
		_ = in.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	t.Cleanup(leave)
	lines := bufio.NewScanner(out)
	lines.Buffer(nil, 1<<20)
	return &clientPage{t: t, in: in, out: lines, leave: leave}
}

// run runs js, the body of an async function, in the page, returning what it
// returns (see testdata/page.js).
func (p *clientPage) run(js string) any {
	p.t.Helper()
	line, err := json.Marshal(js)
	if err != nil {
		p.t.Fatal(err)
	}
	if _, err := fmt.Fprintf(p.in, "%s\n", line); err != nil {
		p.t.Fatal(err)
	}
	if !p.out.Scan() {
		p.t.Fatalf("the page is gone running %s: %v", js, p.out.Err())
	}
	var res struct {
		Value any
		Error string
	}
	if err := json.Unmarshal(p.out.Bytes(), &res); err != nil {
		p.t.Fatal(err)
	}
	if res.Error != "" {
		p.t.Fatalf("%s: %s", js, res.Error)
	}
	return res.Value
}

// until waits for the view to have each of texts.
func (p *clientPage) until(texts ...string) {
	p.t.Helper()
	for _, text := range texts {
		b, _ := json.Marshal(text)
		p.run("await until(" + string(b) + ")")
	}
}

// strings is a list of strings js returns.
func (p *clientPage) strings(js string) []string {
	p.t.Helper()
	list, _ := p.run(js).([]any)
	out := make([]string, len(list))
	for i, v := range list {
		out[i] = fmt.Sprint(v)
	}
	return out
}

// noErrors checks that the page reported no error.
func (p *clientPage) noErrors() {
	p.t.Helper()
	if errs := p.strings("return errors"); len(errs) > 0 {
		p.t.Errorf("the page reported %s", strings.Join(errs, "\n"))
	}
}

// Event paths in a chapter go through both the row and the embedding that
// were shown then, even if the current button says exactly the same thing.
func TestClientHistory(t *testing.T) {
	src, err := os.ReadFile("testdata/history/main.dang")
	if err != nil {
		t.Fatal(err)
	}
	// Keep the server round trips small. The browser example has 1,000 rows.
	program := strings.NewReplacer("1, 501", "1, 4", "501, 1001", "4, 7").Replace(string(src))
	var want []string
	eager := strings.NewReplacer(" @memoize", "", " @Web.memoize", "").Replace(program)
	for _, source := range []string{eager, program} {
		onHosts(t, writeApp(t, map[string]string{"app/main.dang": source}), func(t *testing.T, name string, h http.Handler) {
			p := open(t, h)
			var got []string
			show := func(text string) {
				t.Helper()
				p.until(text)
				got = append(got, p.run(`return html()`).(string))
			}
			show("Entry 6.")
			p.run(`fire("2", "click")`)
			show("Live 1")
			p.run(`fire("3", "input", {value: "Edited"})`)
			show(`value="Edited"`)
			p.run(`fire("4", "click")`)
			show("<strong>Edited</strong>")
			p.until("<p>Revised. <em><strong>Seed log</strong></em>")
			p.run(`fire("0.0.0.2", "click")`)
			show("1: Edited")
			p.run(`fire("2", "click")`)
			show("Live 2")
			// Version 2 reused both chapters. Keep its message and its
			// parent mapper, not today's, and not the initial view's.
			p.run(`fire("0.0.0.2", "click", {version: 2})`)
			show("1: Writer 1")
			p.run(`fire("0.0.0.2", "click", {version: 0})`)
			show("0: Writer 1")
			p.run(`fire("0.1", "keydown", {key: "Enter"})`)
			show("2: Page 2")
			if name == "js" && source == program {
				// Cold build; a hit while typing; just the edited half misses.
				counts := p.strings(`return dangStats.updates.slice(0, 3).map(({memo: m}) => [m.hits, m.misses, m.fitSkips, m.patchSkips].join("/"))`)
				if !slices.Equal(counts, []string{"0/2/0/0", "2/0/2/2", "1/1/1/1"}) {
					t.Errorf("hits/misses/fit skips/patch skips: %q", counts)
				}
			}
			p.noErrors()
			if want == nil {
				want = got
			} else if !slices.Equal(got, want) {
				t.Errorf("history differs between hosts: %q vs %q", got, want)
			}
		})
	}
}

// The same call can move in the page, and the same button can stand for
// a new message. Fields have to be synchronized even on a builder hit.
func TestClientMemoPlacement(t *testing.T) {
	dir := writeApp(t, map[string]string{
		"app/dang.toml": "[imports.Lib]\npath = \"../lib\"\n",
		"lib/main.dang": `import HTML

fields(value: String!, flag: Boolean!): View[String!]! {
  div {[
    input(id: "text", value: value),
    input(id: "check", type: CHECKBOX, checked: flag),
  ]}
}
`,
		"app/main.dang": `import Web
import HTML
import Lib

type Row {
  id: String!
  payload: String!
  pick: View[String!]! { button("Pick", id: id, key: id, onClick: payload) }
}

type App implements Component[String!] {
  row: Row! = Row("one", "old")
  swapped: Boolean! = false
  selected: String! = ""

  update(msg: String!): App! {
    if (msg == "swap") { swapped = !swapped }
    if (msg == "edit") { row.payload = "new" }
    emit saveItem("selected", msg).discard
    selected = msg
    self
  }

  view: View[String!]! {
    let pick = row.pick @memoize
    let other = button("Other", key: "two", onClick: "two")
    # Check argument order and count even on hits, without external effects.
    let calls = ""
    let note(s: String!): String! { calls += s; s }
    let flag: Boolean! { calls += "flag"; true }
    let result: View[String!]! = main {[
      div { if (swapped) { [other, pick] } else { [pick, other] } },
      button("swap", onClick: "swap"),
      button("edit", onClick: "edit"),
      Lib.fields(flag: flag, value: note("text")) @Web.memoize,
      p(selected),
    ]}
    assert { calls == "flagtext" }
    result
  }
}

let app = start(App)
`,
	})
	onHosts(t, dir, func(t *testing.T, name string, h http.Handler) {
		p := open(t, h)
		p.until("Pick")
		p.run(`window.original = document.getElementById("one");
			fire("0.0", "click")`)
		p.until("<p>old</p>")
		p.run(`document.getElementById("text").value = "dirty";
			document.getElementById("check").checked = false;
			fire("1", "click")`)
		p.until("<p>swap</p>")
		if p.run(`return original === document.getElementById("one") && original.dataset.path === "0.1" &&
			document.getElementById("text").value === "text" && document.getElementById("check").checked`) != true {
			t.Fatal("lost the keyed node, its new path or a field value")
		}
		if name == "js" {
			if p.run(`const m = dangStats.updates.at(-1).memo; return m.hits === 2 && !m.patchSkips && !m.fitSkips`) != true {
				t.Fatal("expected two hits but no shortcuts after moving the button")
			}
		}
		p.run(`fire("2", "click")`)
		p.until("<p>edit</p>")
		p.run(`fire("0.1", "click")`)
		p.until("<p>new</p>")
		p.run(`fire("0.1", "click", {version: 2})`)
		p.until("<p>old</p>")
		want := []string{"save selected=old", "save selected=swap", "save selected=edit", "save selected=new", "save selected=old"}
		if got := p.strings(`return effects`); !slices.Equal(got, want) {
			t.Errorf("performed %q, want %q", got, want)
		}
		p.noErrors()
	})
}

// orderFiles are an app whose Go sends a batch of commands that includes two
// loads, the first of whose answers sends a batch too. It shows what each
// load saw, in the order the answers came.
var orderFiles = map[string]string{"app/main.dang": `import HTML
import Web

type Go {}
type Got { load: String!; value: String }
union Msg = Go | Got

type App implements Component[Msg!] {
  seen: [String!]! = []

  update(msg: Msg!): App! {
    case (msg) {
      g: Go! => {
        emit loadItem("K").attempt(onSuccess: { v => Got("first", v) }, onError: { e => raise e })
        emit saveItem("K", "sibling").discard
        emit loadItem("K").attempt(onSuccess: { v => Got("second", v) }, onError: { e => raise e })
        emit focus(".go").discard
        emit saveItem("after", "all").discard
      }
      g: Got! => {
        seen += ["${g.load}=${g.value}"]
        if (g.load == "first") {
          emit saveItem("K", "nested").discard
          emit loadItem("K").attempt(onSuccess: { v => Got("third", v) }, onError: { e => raise e })
        }
      }
    }
    self
  }

  view: View[Msg!]! {
    section {[
      button("go", class: "go", onClick: Go),
      p(seen.join(" ")),
    ]}
  }
}

let app = start(App)
`}

// The commands of one update are all performed, in order, before any of
// their answers is dispatched; the answers then go in order, each sending a
// batch of its own.
func TestClientCommandOrder(t *testing.T) {
	want := []string{
		"load K", "save K=sibling", "load K", "save after=all",
		// The first answer's.
		"save K=nested", "load K",
	}
	onHosts(t, writeApp(t, orderFiles), func(t *testing.T, _ string, host http.Handler) {
		page := open(t, host)
		page.run(`fire("0", "click")`)
		page.until("first=null second=sibling third=nested")
		if got := page.strings("return effects"); !slices.Equal(got, want) {
			t.Errorf("performed %q, want %q", got, want)
		}
		if got := page.run("return storage.K"); got != "nested" {
			t.Errorf("K ends as %v, want nested", got)
		}
		if got := page.run(`return document.activeElement?.tagName`); got != "BUTTON" {
			t.Errorf("focused %v, want the button", got)
		}
		page.noErrors()
	})
}

// One command failing in the browser (its storage is full, say) is reported,
// and holds up neither the rest of its batch nor what comes after.
func TestClientCommandFails(t *testing.T) {
	onHosts(t, writeApp(t, orderFiles), func(t *testing.T, _ string, host http.Handler) {
		page := open(t, host)
		page.run(`const set = localStorage.setItem;
			localStorage.setItem = (k, v) => { if (v === "sibling") throw new Error("full"); set(k, v); };
			fire("0", "click")`)
		page.until("first=null second=null third=nested")
		if got := page.strings("return errors"); len(got) != 1 || !strings.Contains(got[0], "discarded task failed: storage.save") {
			t.Errorf("reported %q, want the failure", got)
		}
	})
}

// editFiles are an app whose Edit shows an input and focuses it, beside a
// count.
var editFiles = map[string]string{"app/main.dang": `import HTML
import Web

type Edit {}
type Count {}
union Msg = Edit | Count

type App implements Component[Msg!] {
  count: Int! = 0
  editing: Boolean! = false

  update(msg: Msg!): App! {
    case (msg) {
      e: Edit! => {
        editing = true
        emit focus(".edit").discard
        emit saveItem("editing", "yes").discard
      }
      c: Count! => { count += 1 }
    }
    self
  }

  view: View[Msg!]! {
    section {[
      button("edit", onClick: Edit),
      button("count ${count}", onClick: Count),
      if (editing) { input(class: "edit") } else { p("idle") },
    ]}
  }
}

let app = start(App)
`}

// A focus is performed once the view it came with is shown, even where that
// waits for the events after it.
func TestClientFocusWaitsForView(t *testing.T) {
	onHosts(t, writeApp(t, editFiles), func(t *testing.T, _ string, host http.Handler) {
		page := open(t, host)
		page.run(`fire("0", "click"); fire("1", "click"); fire("1", "click")`)
		page.until("count 2", "<input")
		if got := page.run(`return document.activeElement?.tagName`); got != "INPUT" {
			t.Errorf("focused %v, want the input", got)
		}
		if got := page.strings("return effects"); !slices.Equal(got, []string{"save editing=yes"}) {
			t.Errorf("performed %q, want one save", got)
		}
		page.noErrors()
	})
}

// upstream is a GraphQL server whose test says when it answers: greet(name)
// waits until the test releases that name.
type upstream struct {
	*httptest.Server
	mu   sync.Mutex
	held map[string]chan struct{}
	// got are the names asked for, in the order they came.
	got []string
}

func newUpstream(t *testing.T) *upstream {
	u := &upstream{held: map[string]chan struct{}{}}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Variables map[string]string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		name := req.Variables["v0"]
		u.mu.Lock()
		u.got = append(u.got, name)
		u.mu.Unlock()
		select {
		case <-u.gate(name):
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		answer := `"hello ` + name + `"`
		if name == "broken" {
			answer = "17"
		}
		_, _ = io.WriteString(w, `{"data": {"f0": `+answer+`}}`)
	}))
	t.Cleanup(func() {
		u.CloseClientConnections()
		u.Close()
	})
	return u
}

func (u *upstream) gate(name string) chan struct{} {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.held[name] == nil {
		u.held[name] = make(chan struct{})
	}
	return u.held[name]
}

// release answers every request for name, those to come too.
func (u *upstream) release(name string) { close(u.gate(name)) }

func (u *upstream) requests() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return slices.Clone(u.got)
}

// await waits for n requests to have come.
func (u *upstream) await(t *testing.T, n int) {
	t.Helper()
	eventually(t, func() bool { return len(u.requests()) >= n }, func() string {
		return fmt.Sprintf("the upstream got %q, want %d requests", u.requests(), n)
	})
}

func eventually(t *testing.T, ok func() bool, why func() string) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal(why())
		}
	}
}

// flightApp is an app asking the upstream u for greetings: its draft names who
// to greet, and a greeting goes on top of its rows, each removed by a click.
// Its paths: the draft 0, ask 1, count 2, and a row's button 4.N.0.
func flightApp(t *testing.T, u *upstream) string {
	return writeApp(t, flightFiles(u))
}

func flightFiles(u *upstream) map[string]string {
	return map[string]string{
		"schema.graphqls": "type Query { greet(name: String!): String! }\n",
		"app/dang.toml":   "[imports.Test]\nschema = \"../schema.graphqls\"\nendpoint = \"" + u.URL + "\"\n",
		"app/main.dang": `import HTML
import Test
import Web

type Draft { text: String! }
type Ask {}
type AskTwice {}
type Count {}
type Remove { row: String! }
type Greeted { text: String! }
type Failed { message: String! }
union Msg = Draft | Ask | AskTwice | Count | Remove | Greeted | Failed

type App implements Component[Msg!] {
  draft: String! = "ann"
  count: Int! = 0
  rows: [String!]! = ["a", "b", "c"]

  update(msg: Msg!): App! {
    case (msg) {
      d: Draft! => { draft = d.text }
      a: Ask! => { emit ask }
      a: AskTwice! => {
        emit ask.andThen { g => saveItem("chained", "yes").discard }
      }
      c: Count! => { count += 1 }
      r: Remove! => { rows = rows.reject { x => x == r.row } }
      g: Greeted! => {
        rows = [g.text] + rows
        emit saveItem("greeted", "${g.text} at ${count}").discard
      }
      f: Failed! => { rows = ["failed: ${f.message}"] + rows }
    }
    self
  }

  # A greeting that doesn't decode is rescued, one that is "boom" raises as its
  # message is made, which nothing rescues.
  let ask: Cmd[Msg!]! {
    let name = draft
    if (name == "broken" or name == "slow") {
      query { greet(name: name) }.map { g => Greeted(g) }.attempt(onSuccess: { value => value }, onError: { e => Failed(e.message) })
    } else {
      query { greet(name: name) }.attempt(onSuccess: { g =>
        if (g == "hello boom") { raise "no greeting for boom" }
        Greeted(g)
      }, onError: { e => raise e })
    }
  }

  view: View[Msg!]! {
    section {[
      input(value: draft, onInput: { v => Draft(v) }),
      button("ask", onClick: Ask),
      button("count", onClick: Count),
      p("count ${count}, draft ${draft}"),
      ul { rows.map { r => li {[button("remove ${r}", onClick: Remove(r))]} } },
      button("ask twice", onClick: AskTwice),
    ]}
  }
}

let app = start(App)
`}
}

// While a request is on its way, the visitor's events are handled and shown,
// each input kept, one from an older view going to that view's handler; the
// answer, when it comes, is handled by the runtime as it is then.
func TestClientInFlight(t *testing.T) {
	up := newUpstream(t)
	onHosts(t, flightApp(t, up), func(t *testing.T, name string, host http.Handler) {
		who := "ann" + name
		page := open(t, host)
		other := open(t, host)
		before := len(up.requests())
		page.run(`fire("0", "input", {value: "` + who + `"}); fire("1", "click")`)
		up.await(t, before+1)

		// Shown before the answer comes: nothing waits for it.
		page.run(`fire("2", "click"); fire("2", "click")`)
		page.until("count 2, draft "+who, "remove a")
		// Typed in one go, faster than a round trip.
		page.run(`for (const v of ["x", "xy", "xyz"]) fire("0", "input", {value: v})`)
		page.until("count 2, draft xyz")
		// The first row's button, twice from the view that showed a there: the
		// second isn't a click on b.
		page.run(`const seen = Number(document.getElementById("app").firstElementChild.dataset.version);
			fire("4.0.0", "click", {version: seen}); await until("remove b"); fire("4.0.0", "click", {version: seen}); fire("2", "click")`)
		page.until("count 3", "remove b", "remove c")
		if html := page.run("return html()").(string); strings.Contains(html, "remove a") || strings.Contains(html, "hello") {
			t.Errorf("before the answer:\n%s", html)
		}
		// Another visitor's runtime is another.
		other.run(`fire("2", "click")`)
		other.until("count 1, draft ann", "remove a")

		// The answer: on top of what the events made, its command performed.
		old := page.run(`return document.getElementById("app").firstElementChild.dataset.version`)
		up.release(who)
		page.until("hello "+who, "count 3, draft xyz", "remove b", "remove c")
		page.run(`for (const end = Date.now() + 10000; !storage.greeted && Date.now() < end; ) await new Promise((r) => setTimeout(r, 5))`)
		if got, want := page.run("return storage.greeted"), "hello "+who+" at 3"; got != want {
			t.Errorf("the answer saved %v, want %s", got, want)
		}
		// A click on b as it was before the answer pushed it down.
		page.run(fmt.Sprintf(`fire("4.0.0", "click", {version: %v}); fire("2", "click")`, old))
		page.until("count 4")
		if html := page.run("return html()").(string); strings.Contains(html, "remove b") || !strings.Contains(html, "remove hello") {
			t.Errorf("after a click from the view before the answer:\n%s", html)
		}
		if html := other.run("return html()").(string); strings.Contains(html, "hello") {
			t.Errorf("the other visitor got the answer:\n%s", html)
		}
		if got := up.requests()[before:]; !slices.Equal(got, []string{who}) {
			t.Errorf("the upstream got %q, want one request", got)
		}
		page.noErrors()
		other.noErrors()
	})
}

// A page with an embedder reaches its host and what it stored only through it,
// with the same order, retries and effects.
func TestClientEmbedded(t *testing.T) {
	up := newUpstream(t)
	onHosts(t, flightApp(t, up), func(t *testing.T, name string, host http.Handler) {
		who := "ann" + name
		up.release(who)
		page := open(t, cuts(host, true, "/event"), "embed")
		page.run(`fire("0", "input", {value: "` + who + `"}); fire("1", "click"); fire("2", "click")`)
		page.until("count 1, draft "+who, "remove hello "+who)
		page.run(`for (const end = Date.now() + 10000; !storage.greeted && Date.now() < end; ) await new Promise((r) => setTimeout(r, 5))`)
		if got := page.strings("return effects"); len(got) != 1 || !strings.HasPrefix(got[0], "save greeted=hello "+who) {
			t.Errorf("performed %q, want one save", got)
		}
		page.noErrors()
	})
	onHosts(t, writeApp(t, orderFiles), func(t *testing.T, _ string, host http.Handler) {
		page := open(t, host, "embed")
		page.run(`fire("0", "click")`)
		page.until("first=null second=sibling third=nested")
		page.noErrors()
	})
}

// Events that outrun their replies are all handled, each once and in the view
// it was fired from, however many there are: typed in one go, or while the
// connection is cut, whether the server hears of an event before the cut or
// only after.
func TestClientBurst(t *testing.T) {
	up := newUpstream(t)
	const text = "the quick brown fox jumps"
	onHosts(t, flightApp(t, up), func(t *testing.T, name string, host http.Handler) {
		cut := []string{"/event", "/event", "/event"}
		for when, h := range map[string]http.Handler{
			"connected":               host,
			"before the server hears": cuts(host, false, cut...),
			"before the reply":        cuts(host, true, cut...),
		} {
			t.Run(when, func(t *testing.T) {
				page := open(t, h)
				page.run(`const text = "` + text + `";
					for (let i = 1; i <= text.length; i++) fire("0", "input", {value: text.slice(0, i)});
					for (let i = 0; i < 20; i++) fire("2", "click")`)
				page.until("count 20, draft "+text+"<", `<input value="`+text+`"`)
				if got := page.run(`return document.querySelector("input").value`); got != text {
					t.Errorf("the input holds %q, want %q", got, text)
				}
				if got, want := page.run(`return document.getElementById("app").firstElementChild.dataset.version`), fmt.Sprint(len(text)+20); got != want {
					t.Errorf("%v events were handled, want %s", got, want)
				}
				page.noErrors()
				if name != "server" {
					return // The page shows each view before the next event.
				}
				// All from the view with a on top, where the second click on
				// its button isn't one on b.
				page.run(`for (let i = 0; i < 20; i++) fire("2", "click")
					fire("4.0.0", "click"); fire("4.0.0", "click"); fire("2", "click")`)
				page.until("count 41", "remove b", "remove c")
				if html := page.run("return html()").(string); strings.Contains(html, "remove a") {
					t.Errorf("a wasn't removed:\n%s", html)
				}
				page.noErrors()
			})
		}
	})
}

// Answers are handled as they come, not as they were asked for; and queries
// that never answer, more than a browser opens connections for, hold up no
// event.
func TestClientManyInFlight(t *testing.T) {
	up := newUpstream(t)
	onHosts(t, flightApp(t, up), func(t *testing.T, name string, host http.Handler) {
		before := len(up.requests())
		page := open(t, host)
		names := make([]string, 7)
		for i := range names {
			names[i] = fmt.Sprintf("%s%d", name, i)
			page.run(`fire("0", "input", {value: "` + names[i] + `"}); fire("1", "click")`)
		}
		page.until("draft " + names[6])
		up.await(t, before+4)
		page.run(`fire("2", "click")`)
		page.until("count 1")
		up.release(names[1])
		page.until("remove hello " + names[1])
		if html := page.run("return html()").(string); strings.Contains(html, names[0]) {
			t.Errorf("a query was answered before its response:\n%s", html)
		}
		for _, who := range names {
			if who != names[1] {
				up.release(who)
			}
		}
		for _, who := range names {
			page.until("remove hello " + who)
		}
		if got := up.requests()[before:]; len(got) != len(names) {
			t.Errorf("the upstream got %q, want each once", got)
		}
		page.noErrors()
	})
}

// A command chained on a query is performed once the query answers, and an
// answer that is refused or whose handling raises leaves the runtime as it
// was, taking the next event.
func TestClientAnswersFail(t *testing.T) {
	up := newUpstream(t)
	up.release("ann")
	up.release("broken")
	up.release("boom")
	onHosts(t, flightApp(t, up), func(t *testing.T, _ string, host http.Handler) {
		page := open(t, host)
		page.run(`fire("5", "click")
			for (const end = Date.now() + 10000; !storage.chained && Date.now() < end; ) await new Promise((r) => setTimeout(r, 5))`)
		if got := page.run("return storage.chained"); got != "yes" {
			t.Errorf("the chained command saved %v, want yes", got)
		}
		page.run(`fire("0", "input", {value: "broken"}); fire("1", "click")`)
		page.until("failed: ", "remove a")
		page.noErrors()

		page.run(`fire("0", "input", {value: "boom"}); fire("1", "click")
			for (const end = Date.now() + 10000; !errors.length && Date.now() < end; ) await new Promise((r) => setTimeout(r, 5))
			fire("2", "click")`)
		page.until("count 1, draft boom")
		if errs := page.strings("return errors"); len(errs) != 1 || !strings.Contains(errs[0], "no greeting for boom") {
			t.Errorf("reported %q, want the answer's error", errs)
		}
		if html := page.run("return html()").(string); strings.Contains(html, "hello") {
			t.Errorf("the failed answer changed the view:\n%s", html)
		}
	})
}

// A builder bug must not acquire the private input of the task failure as
// its implicit cause, whether that failure stopped the chain early or not.
func TestClientTaskErrorBoundary(t *testing.T) {
	dir := writeApp(t, map[string]string{"app/main.dang": `import HTML
import Web

let number(key: String!): Task[Int!]! { loadItem(key).map { s => s!.toInt } }

type App implements Component[String!] {
  update(msg: String!): App! {
    let work = number("a").andThen { n => number("b") }
    case (msg) {
      "attempt" => emit work.attempt(onSuccess: { v => "ok" }, onError: { e => raise "builder bug" })
      "result" => emit work.result { r => raise "builder bug" }
      "dispatch" => emit work.result { r => "failed" }
      "follow" => emit work.result { r => raise "builder bug" }.andThen { m => after(1, "ok") }
      else => raise "update bug"
    }
    self
  }
  view: View[String!]! { input(onInput: { v => v }) }
}
let app = start(App)
`})
	onHosts(t, dir, func(t *testing.T, _ string, host http.Handler) {
		page := open(t, host)
		for _, mode := range []string{"attempt", "result", "dispatch", "follow"} {
			for _, bad := range []string{"a", "b"} {
				page.run(fmt.Sprintf(`storage.a = storage.b = "42"; storage[%q] = "private draft";
					fire("", "input", {value: %q})`, bad, mode))
				eventually(t, func() bool { return page.run("return errors.length > 0") == true }, func() string { return "expected application error" })
				errs := page.strings("return errors.splice(0)")
				want := "builder bug"
				if mode == "dispatch" {
					want = "update bug"
				}
				if len(errs) != 1 || !strings.Contains(errs[0], want) || strings.Contains(errs[0], "private draft") || strings.Contains(errs[0], "caused by:") {
					t.Errorf("%s, failing %s: want only %s, got %q", mode, bad, want, errs)
				}
			}
		}
	})
}

// leavingFiles are an app of two inputs that Done replaces, the first with a
// field whose change means something else, the second with an element that
// takes none. It lists the changes, by the handler they reached. Later has Done
// come as the first of 20 answers.
var leavingFiles = map[string]string{"app/main.dang": `import HTML
import Web

type Rename { which: String!; to: String! }
type Color { to: String! }
type Typed { text: String! }
type Done {}
type Later {}
union Msg = Rename | Color | Typed | Done | Later

type App implements Component[Msg!] {
  text: String! = "old"
  done: Boolean! = false
  seen: [String!]! = []

  update(msg: Msg!): App! {
    case (msg) {
      r: Rename! => { seen += ["${r.which}=${r.to}"] }
      c: Color! => { seen += ["color=${c.to}"] }
      t: Typed! => { text = t.text }
      d: Done! => { done = true }
      l: Later! => {
        Int.range(0, 20).each { i => emit loadItem("K").attempt(onSuccess: { v => Done }, onError: { e => raise e }) }
      }
    }
    self
  }

  let field(which: String!): View[Msg!]! {
    input(
      value: text,
      onInput: { v => Typed(v) },
      onChange: { v => Rename(which, v) },
      onKeydown: ["Enter": Done, "Escape": Later],
    )
  }

  view: View[Msg!]! {
    section {[
      if (done) { textarea("color", onChange: { v => Color(v) }) } else { field("first") },
      if (done) { p("no field") } else { field("second") },
      p("saw ${seen.join(" ")}."),
    ]}
  }
}

let app = start(App)
`}

// An event that rendering a view fires is one of the view before it: a field
// that was being edited fires change as it is taken away. Its handler takes it,
// not the one at its place now, nor none.
func TestClientChangeAsFieldLeaves(t *testing.T) {
	onHosts(t, writeApp(t, leavingFiles), func(t *testing.T, _ string, host http.Handler) {
		for i, field := range []string{"first", "second"} {
			// With Escape the change waits behind 19 answers, each making a view.
			for _, key := range []string{"Enter", "Escape"} {
				t.Run(field+" "+key, func(t *testing.T) {
					page := open(t, host)
					page.run(fmt.Sprintf(`document.querySelector("section").childNodes[%d].focus()
						fire("%[1]d", "input", {value: "new"}); fire("%[1]d", "keydown", {key: %q})`, i, key))
					page.until("no field", "saw "+field+"=new.")
					// The new view's handlers take its events.
					page.run(`fire("0", "change", {value: "red"})`)
					page.until("saw " + field + "=new color=red.")
					page.noErrors()
				})
			}
		}
	})
}

// keyedFiles are an app of fields with keys, in the order of the last of its
// orders, each a word of what is typed at 0: "a", say, or "a:k" for a with the
// key k, or "a:" for a without one. What a field hears of is listed.
var keyedFiles = map[string]string{"app/main.dang": `import HTML
import Web

type Order { text: String! }
type Typed { row: String!; text: String! }
union Msg = Order | Typed

type App implements Component[Msg!] {
  order: String! = "a b c"
  heard: [String!]! = []

  update(msg: Msg!): App! {
    case (msg) {
      o: Order! => { order = o.text }
      t: Typed! => { heard += ["${t.row}=${t.text}"] }
    }
    self
  }

  view: View[Msg!]! {
    section {[
      input(value: order, onInput: { v => Order(v) }),
      p("heard ${heard.join(" ")}."),
      ul { order.split(" ").reject { w => w == "" }.map { w => row(w) } },
    ]}
  }

  let row(word: String!): View[Msg!]! {
    let parts = word.split(":")
    let name = parts[0]!
    let key = if (parts.length == 1) { name } else if (parts[1] == "") { null } else { parts[1] }
    li(key: key) { [input(class: name, onInput: { v => Typed(name, v) })] }
  }
}

let app = start(App)
`}

// An item of a list with keys keeps its element, and the focus in it, wherever
// a view puts it, and never becomes another's; what is typed in it next goes to
// it. (tests/browser/keys.test.mjs has more, in browsers.)
func TestClientKeys(t *testing.T) {
	onHosts(t, writeApp(t, keyedFiles), func(t *testing.T, _ string, host http.Handler) {
		for _, test := range []struct {
			order string
			// Whether b's element is kept.
			kept bool
		}{
			{"x a b c", true},
			{"b", true},
			{"c b a", true},
			{"c x a y b", true},
			{"x: a b c", true},
			{"a: b c:", true},
			{"a c", false},
			{"a b:other c", false},
			{"a b: c", false},
			{"", false},
		} {
			t.Run(test.order, func(t *testing.T) {
				page := open(t, host)
				page.run(`globalThis.field = document.querySelector("input.b"); field.focus()
					fire("0", "input", {value: "` + test.order + `"})`)
				page.until(`<input value="` + test.order + `"`)
				got := page.strings(`return [...document.querySelector("ul").childNodes].map((li) => li.childNodes[0].getAttribute("class"))`)
				var want []string
				for _, word := range strings.Fields(test.order) {
					name, _, _ := strings.Cut(word, ":")
					want = append(want, name)
				}
				if !slices.Equal(got, want) {
					t.Errorf("shows %q, want %q", got, want)
				}
				if !test.kept {
					if focused := page.run(`return document.activeElement?.getAttribute("class") ?? null`); focused != nil {
						t.Errorf("%v has the focus b's field had", focused)
					}
					page.noErrors()
					return
				}
				if page.run(`return document.activeElement === field && document.querySelector("input.b") === field`) != true {
					t.Error("b's field isn't the one that had the focus, or has it no more")
				}
				page.run(`fire(document.activeElement.dataset.path, "input", {value: "typed"})`)
				page.until("heard b=typed.")
				page.noErrors()
			})
		}
	})
}

// bigFiles are an app that loads what is stored, adds to it, and stores it.
var bigFiles = map[string]string{"app/main.dang": `import HTML
import Web

type Load {}
type Loaded { value: String }
type Typed { text: String! }
type Add {}
union Msg = Load | Loaded | Typed | Add

type App implements Component[Msg!] {
  text: String! = ""
  what: String! = "nothing"

  update(msg: Msg!): App! {
    case (msg) {
      l: Load! => { emit loadItem("K").attempt(onSuccess: { v => Loaded(v) }, onError: { e => raise e }) }
      l: Loaded! => {
        text = l.value ?? ""
        what = "loaded"
      }
      t: Typed! => {
        text = t.text
        what = "typed"
      }
      a: Add! => {
        text += "+"
        what = "saved"
        emit saveItem("K", text).discard
      }
    }
    self
  }

  view: View[Msg!]! {
    section {[
      button("load", onClick: Load),
      button("add", onClick: Add),
      textarea("", onInput: { v => Typed(v) }),
      p("${what} ${text.length}"),
    ]}
  }
}

let app = start(App)
`}

// A Raw root has no data-version. An unchanged reply must leave an edit
// alone on the current page, but bring a cached copy up to date on Back.
func TestClientDiscardRaw(t *testing.T) {
	dir := writeApp(t, map[string]string{"app/main.dang": `import HTML
import Web

union Msg { Load; Loaded }
type App implements Component[Msg!] {
  ready: Boolean! = false
  update(msg: Msg!): App! {
    case (msg) {
      l: Load! => { emit loadItem("key").result { r => Loaded } }
      l: Loaded! => {
        ready = true
        emit focus("#draft").discard
        emit loadItem("other").map { s => s!.toInt }.discard
      }
    }
    self
  }
  view: View[Msg!]! {
    raw(if (ready) { '<form><input id="draft"></form>' } else { "loading" })
  }
}
let app = start(App, init: Load)
`})
	onHosts(t, dir, func(t *testing.T, name string, host http.Handler) {
		if name != "server" {
			return
		}
		cached := cachedDocument(host)
		release := make(chan struct{})
		var answers atomic.Int32
		page := open(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/answer" && answers.Add(1) == 2 {
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
			}
			cached.ServeHTTP(w, r)
		}))
		page.until("draft")
		page.run(`document.activeElement.value = "typed"`)
		close(release)
		eventually(t, func() bool { return page.run("return errors.length > 0") == true }, func() string { return "missing discard report" })
		if got := page.strings("return errors"); !slices.Equal(got, []string{"discarded task failed: storage.load"}) {
			t.Errorf("reports: %q", got)
		}
		if got := page.run(`return document.querySelector("#draft").value`); got != "typed" {
			t.Errorf("discard restored %q", got)
		}
		page.leave()
		back := open(t, cached)
		back.until("draft")
		back.noErrors()
	})
}

// Back can load version zero for a visitor whose startup command already
// settled. Neither a duplicate /answer nor a /sync after a repeated /perform
// produces a new view on the server, but the page still needs the current one.
func TestClientRestoredStartup(t *testing.T) {
	storage := with(bigFiles, "app/main.dang", strings.Replace(bigFiles["app/main.dang"], "start(App)", "start(App, init: Load)", 1))
	for _, tc := range []struct {
		name, want string
		dir        func(*testing.T) string
	}{
		{"storage", "loaded 0", func(t *testing.T) string { return writeApp(t, storage) }},
		{"query", "John Doe", startupQueryApp},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := exec.LookPath("node"); err != nil {
				t.Skip("node is not installed")
			}
			host, err := NewHost(context.Background(), tc.dir(t), Options{Server: true})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(host.Close)
			cached := cachedDocument(host)
			for range 2 {
				page := open(t, cached)
				page.until(tc.want)
				if version := page.run(`return document.getElementById("app").firstElementChild.dataset.version`); version != "1" {
					t.Fatalf("version %v, want the original answer, not another dispatch", version)
				}
				page.noErrors()
				page.leave()
			}
		})
	}
}

// Build the tutorial's service before opening the page. The first query
// still starts it, but the page isn't waiting for go run to compile it.
func startupQueryApp(t *testing.T) string {
	t.Helper()
	main, err := os.ReadFile(filepath.Join(appDir("../tutorial/3-mutation"), "main.dang"))
	if err != nil {
		t.Fatal(err)
	}
	server := filepath.Join("..", "..", "tests", "gqlserver")
	schema, err := os.ReadFile(filepath.Join(server, "schema.graphqls"))
	if err != nil {
		t.Fatal(err)
	}
	dir := writeApp(t, map[string]string{
		"app/main.dang":   string(main),
		"schema.graphqls": string(schema),
		"app/dang.toml": `dang = "2.5"

[imports.Demo]
schema = "../schema.graphqls"
service = ["../service"]
`,
	})
	cmd := exec.CommandContext(t.Context(), "go", "build", "-buildvcs=false", "-o", filepath.Dir(dir), filepath.Join(server, "service"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building GraphQL service: %v\n%s", err, out)
	}
	return dir
}

// What an app could store it can load, and a field may hold as much: however
// long it is, nothing of it is lost, and its length costs little time.
func TestClientBig(t *testing.T) {
	onHosts(t, writeApp(t, bigFiles), func(t *testing.T, _ string, host http.Handler) {
		for what, text := range map[string]string{
			"70 KB":   `"x".repeat(70000)`,
			"escapes": `"\"\\\n${é😀".repeat(200000)`,
		} {
			t.Run(what, func(t *testing.T) {
				page := open(t, host)
				size := page.run("globalThis.big = " + text + "; storage.K = big; return [...big].length").(float64)
				page.run(`fire("0", "click")`)
				page.until(fmt.Sprintf("loaded %.0f<", size))
				page.run(`fire("1", "click")`)
				page.until(fmt.Sprintf("saved %.0f<", size+1))
				if page.run(`return storage.K === big + "+"`) != true {
					t.Error("what was stored isn't what was loaded, and more")
				}
				page.run(`fire("2", "input", {value: big})`)
				page.until(fmt.Sprintf("typed %.0f<", size))
				page.run(`fire("1", "click")`)
				page.until(fmt.Sprintf("saved %.0f<", size+1))
				if page.run(`return storage.K === big + "+"`) != true {
					t.Error("what was stored isn't what was typed, and more")
				}
				page.noErrors()
			})
		}
	})
}
