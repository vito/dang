package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
)

// The two feeds run together, with the initial snapshots coming back as
// ordinary command answers. Only the selected thread changes.
func TestLiveExample(t *testing.T) {
	onPages(t, appDir("live"), func(t *testing.T, _ string, host http.Handler) {
		p := open(t, host)
		p.until("activity (live)", "— event ", "A (live)", "— A")
		p.run(`fire("2", "click")`)
		p.until("B (live)", "— B", "activity (live)")
		p.noErrors()
	})
}

// Drive the real page queue. Keep even retired attempts callable to check
// cancellation independently of whether the library obeys its AbortSignal.
var sourceFiles = map[string]string{
	"app/dang.toml": `[imports.Feed]
path = "../feed"
`,
	"feed/feed.dang": `import Web
pub events(topic: String!, cursor: String): Sub[Signal!]! {
  hostSource("./feed.mjs", "events", {{topic}}, resume: cursor)
}
`,
	"feed/feed.mjs": `window.attempts = [];
export function events({topic}, host) {
  return new Promise(resolve => {
    attempts.push({...host, topic, resolve});
    host.opened();
  });
}
`,
	"app/main.dang": `import Feed
import HTML
import Web

type Select { topic: String! }
type Heard { panel: Int!; signal: Signal! }
union Msg = Select | Heard

type App implements Subscribing[Msg!] {
  topics: [String!]! = ["A"]
  cursor: String = "0"
  seen: [String!]! = []
  broken: Boolean! = false

  subscriptions: [Sub[Msg!]!]! {
    topics.map { t, i => Feed.events(t, if (i == 0) { cursor } else { "other" }).map { s => Heard(i, s) } }
  }

  update(msg: Msg!): App! {
    case (msg) {
      s: Select! => {
        topics = if (s.topic == "drop") { topics.dropFirst } else { topics + [s.topic] }
      }
      h: Heard! => {
        let text = case (h.signal) {
          o: SourceOpened! => "from " + (o.from ?? "?")
          e: SourceEvent! => {
            if (e.data == "break") { broken = true }
            if (e.data == "join") { topics += ["A"] }
            if (e.data == "finish") {
              topics = []
              emit saveItem("final", "${h.panel}").discard
            }
            if (e.data != "skip") { cursor = e.id }
            if (e.data == "save") { emit saveItem("note", e.id ?? "").discard }
            e.data
          }
          l: SourceLost! => "lost"
          e: SourceEnded! => {
            emit saveItem("ended", "${h.panel}").discard
            "ended"
          }
        }
        seen = (seen + ["${h.panel}:${text}"]).takeLast(8)
      }
    }
    self
  }

  view: View[Msg!]! {
    if (broken) { raise "view failed" }
    section {[
      input(onInput: { v => Select(v) }),
      p("topics ${topics.join(",")}! ${seen.join(" ")}"),
    ]}
  }
}
let app = start(App)
`,
}

func TestHostSource(t *testing.T) {
	onPages(t, writeApp(t, sourceFiles), func(t *testing.T, _ string, host http.Handler) {
		p := open(t, host)
		p.until("0:from 0")
		p.ask("A")
		p.until("0:from ? 1:from ?")
		p.run(`attempts[0].push("both", "1"); attempts[0].resolve()`)
		p.until("0:both 1:both 0:lost 1:lost 0:from ? 1:from ?")
		if got := p.run(`return attempts.length === 2 && attempts[1].from === null && !attempts[0].push("late")`); got != true {
			t.Fatal("didn't share, invalidate a conflicting position or retire the old attempt")
		}
		p.ask("drop")
		p.until("topics A!")
		p.run(`attempts[1].push("save", "2"); attempts[1].push("save", "3"); attempts[1].push("skip", "4"); attempts[1].resolve()`)
		p.until("0:save 0:save 0:skip 0:lost 0:from 3")
		if got := p.strings("return effects"); !slices.Equal(got, []string{"save note=2", "save note=3"}) {
			t.Fatalf("batch commands: %q", got)
		}
		p.ask("B")
		p.until("topics A,B!", "1:from other")
		p.ask("drop")
		p.until("topics B!")
		p.ask("A")
		p.until("topics B,A!", "1:from other 1:from other")
		p.run(`if (attempts[2].push("late")) throw Error("stale A")
			attempts[3].push("survivor"); attempts[4].push("fresh")`)
		p.until("0:survivor", "1:fresh")
		if got := p.strings(`return attempts.map(a => a.topic + (a.signal.aborted ? "-" : "+"))`); !slices.Equal(got, []string{"A-", "A-", "A-", "B+", "A+"}) {
			t.Fatalf("listeners: %q", got)
		}
		p.noErrors()
	})
}

// Two independent answers can temporarily split the cursors. Only a
// conflict that remains at dispatch should ask for another pair of reads.
func TestHostSourceSnapshotPair(t *testing.T) {
	dir := writeApp(t, map[string]string{
		"app/feed.mjs": sourceFiles["feed/feed.mjs"] + `
window.reads = 0;
export function snapshot() { return String(Math.min(5, Math.ceil(++window.reads / 2))); }
`,
		"app/main.dang": `import HTML
import Web
union Msg {
  Heard { panel: Int!; signal: Signal! }
  Got { panel: Int!; value: String! }
  Split
}
type Pair implements Subscribing[Msg!] {
  from: [String]! = [null, null]
  subscriptions: [Sub[Msg!]!]! {
    from.map { cursor, i =>
      hostSource("./feed.mjs", "events", {{topic: "A"}}, resume: cursor).map { s => Heard(i, s) }
    }
  }
  update(msg: Msg!): Pair! {
    case (msg) {
      h: Heard! => {
        case (h.signal) {
          o: SourceOpened! => {
            if (o.from == null) {
              emit hostCommand("./feed.mjs", "snapshot", {{}}) { r => Got(h.panel, r :: String!) }.attempt(onSuccess: { m => m }, onError: { e => raise e })
            }
          }
          else => {}
        }
      }
      g: Got! => { from = from.map { v, i => if (g.panel == i) { g.value } else { v } } }
      s: Split! => { from = ["x", "y"] }
    }
    self
  }
  view: View[Msg!]! { button("pair ${from[0] ?? "?"}/${from[1] ?? "?"}", onClick: Split) }
}
let app = start(Pair)
`,
	})
	onPages(t, dir, func(t *testing.T, _ string, host http.Handler) {
		p := open(t, host)
		p.until("pair 1/1")
		p.settled("pair 1/1", 1)
		if got := p.run(`return reads`); got != float64(2) {
			t.Fatalf("converged: %v snapshot reads, want 2", got)
		}
		p.run(`fire("", "click")`)
		p.until("pair 2/2")
		if p.run(`return reads === 4 && attempts.length === 1`) != true {
			t.Fatal("persistent split should recheck both without reconnecting")
		}
		p.noErrors()
	})
}

func TestHostSourceFanout(t *testing.T) {
	onPages(t, writeApp(t, sourceFiles), func(t *testing.T, _ string, host http.Handler) {
		p := open(t, host)
		p.until("0:from 0")
		p.ask("A")
		p.until("0:from ? 1:from ?")
		p.run(`attempts[0].push("finish"); attempts[0].push("save", "late")`)
		p.until("topics !")
		if got := p.strings(`return effects`); !slices.Equal(got, []string{"save final=0", "save final=1"}) {
			t.Fatalf("the final signal belongs to both, the next to neither: %q", got)
		}
		p.until("0:finish 1:finish")
		p.noErrors()
	})
}

func TestHostSourceEndedJoin(t *testing.T) {
	onPages(t, writeApp(t, sourceFiles), func(t *testing.T, _ string, host http.Handler) {
		p := open(t, host)
		p.until("0:from 0")
		p.run(`attempts[0].resolve("ended")`)
		p.until("0:ended")
		p.ask("A")
		p.until("0:ended 1:ended")
		p.ask("drop")
		p.until("topics A!")
		if got := p.run(`return attempts.length`); got != float64(1) {
			t.Errorf("ended source reconnected: %v attempts", got)
		}
		p.noErrors()
	})
}

// A join before the end in a single batch is already covered by that end.
// A subsequent join still needs to hear about it, without reconnecting.
func TestHostSourceJoinBeforeEnd(t *testing.T) {
	onPages(t, writeApp(t, sourceFiles), func(t *testing.T, _ string, host http.Handler) {
		p := open(t, host)
		p.until("0:from 0")
		p.run(`attempts[0].push("join"); attempts[0].resolve("ended")`)
		p.until("0:join 0:ended 1:ended")
		p.settled("1:ended", 1)
		want := []string{"save ended=0", "save ended=1"}
		if got := p.strings("return effects"); !slices.Equal(got, want) {
			t.Fatalf("end in joining batch: got %q, want %q", got, want)
		}
		p.ask("A")
		p.until("0:ended 1:ended 2:ended")
		want = append(want, "save ended=0", "save ended=1", "save ended=2")
		if got := p.strings("return effects"); !slices.Equal(got, want) {
			t.Fatalf("later join: got %q, want %q", got, want)
		}
		if p.run(`return attempts.length === 1`) != true {
			t.Fatal("ended source reconnected")
		}
		p.noErrors()
	})
}

func TestHostSourceOverflow(t *testing.T) {
	onPages(t, writeApp(t, sourceFiles), func(t *testing.T, _ string, host http.Handler) {
		p := open(t, host)
		p.until("0:from 0")
		p.run(`for (let i = 1; i <= 300; i++) attempts[0].push(String(i), String(i))`)
		p.until("0:256 0:lost 0:from 256")
		p.run(`dispatchEvent({type:"pagehide", persisted:true}); fire("0", "input", {value:"drop"})`)
		p.until("topics !")
		p.run(`dispatchEvent({type:"pageshow"}); fire("0", "input", {value:"B"})`)
		p.until("topics B!")
		p.run(`for (let i = 0; i < 100 && attempts.length < 3; i++) await new Promise(r => setTimeout(r, 5))`)
		if got := p.strings(`return attempts.map(a => a.topic + (a.signal.aborted ? "-" : "+"))`); !slices.Equal(got, []string{"A-", "A-", "B+"}) {
			t.Fatalf("after restore: %q", got)
		}
		p.noErrors()
	})
}

func TestHostSourceFailedBatch(t *testing.T) {
	onPages(t, writeApp(t, sourceFiles), func(t *testing.T, _ string, host http.Handler) {
		p := open(t, host)
		p.until("0:from 0")
		p.run(`attempts[0].push("break")
			for (let i = 0; i < 200 && !document.getElementById("dang-expired"); i++) await new Promise(r => setTimeout(r, 10))`)
		if got := p.run(`return attempts[0].signal.aborted && document.getElementById("dang-expired")?.textContent.includes("Reload")`); got != true {
			t.Fatalf("failed batch didn't stop and offer recovery: %v", got)
		}
	})
}

// Lose the reply after applying a batch. Retrying uses the same post key:
// take the result once, then retire the source with more events in flight.
func TestHostSourceCut(t *testing.T) {
	onHosts(t, writeApp(t, sourceFiles), func(t *testing.T, name string, host http.Handler) {
		if name != "server" {
			return
		}
		cut := cuts(host, true, "/deliver", "/deliver")
		var interrupt atomic.Bool
		p := open(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if interrupt.Load() {
				cut.ServeHTTP(w, r)
				return
			}
			host.ServeHTTP(w, r)
		}))
		p.until("0:from 0")
		interrupt.Store(true)
		p.run(`attempts[0].push("save", "1")
			for (let i = 0; i < 200 && !warnings.length; i++) await new Promise(r => setTimeout(r, 5))
			fire("0", "input", {value:"drop"}); fire("0", "input", {value:"A"})
			attempts[0].push("save", "2")`)
		p.until("0:from 0 0:save 0:from 1")
		p.run(`attempts[1].push("fresh")`)
		p.until("0:fresh")
		if got := p.strings(`return effects`); !slices.Equal(got, []string{"save note=1"}) {
			t.Errorf("retired or repeated delivery: %q", got)
		}
		if got := p.strings(`return warnings`); len(got) != 2 {
			t.Errorf("wanted two interrupted replies, got %q", got)
		}
		p.noErrors()
	})
}

func TestHostSourcePostFailure(t *testing.T) {
	reader := strings.Replace(sourceFiles["feed/feed.mjs"], "host.opened();", `host.opened(); host.push("save", "1");`, 1)
	onHosts(t, writeApp(t, with(sourceFiles, "feed/feed.mjs", reader)), func(t *testing.T, name string, host http.Handler) {
		if name != "server" {
			return
		}
		for _, applied := range []bool{true, false} {
			p := open(t, cuts(host, applied, "/deliver", "/deliver", "/deliver", "/deliver"))
			p.run(`for (let i = 0; i < 200 && !warnings.length; i++) await new Promise(r => setTimeout(r, 5))
				fire("0", "input", {value:"B"})
				for (let i = 0; i < 500 && !document.getElementById("dang-expired"); i++) await new Promise(r => setTimeout(r, 10))
				dispatchEvent({type:"pageshow"})`)
			if got := p.run(`return !!document.getElementById("dang-expired") && attempts.length === 1 && attempts[0].signal.aborted`); got != true {
				t.Fatalf("lost batch did not close readers and request reload: %v", p.strings("return errors"))
			}
			p.ask("C")
			var want []string
			if applied {
				p.until("topics A,B,C! 0:from 0 0:save<")
				want = []string{"save note=1"}
			} else {
				p.until("topics A,B,C! <")
			}
			if got := p.strings("return effects"); !slices.Equal(got, want) {
				t.Errorf("after a cut, got %q, want %q", got, want)
			}
			p.noErrors()
		}
	})
}

func TestHostSourceQueueOrder(t *testing.T) {
	onHosts(t, writeApp(t, sourceFiles), func(t *testing.T, name string, host http.Handler) {
		if name != "server" {
			return
		}
		p := open(t, host)
		p.until("0:from 0")
		// Hold a response while a source batch and then a removal queue.
		// A signal arriving even later may not hitch a ride in that batch.
		p.run(`const request = fetch;
			let release;
			window.fetch = (...args) => new Promise(resolve => { release = () => resolve(request(...args)) });
			fire("0", "input", {value:"B"});
			attempts[0].push("before");
			await new Promise(r => setTimeout(r, 0));
			fire("0", "input", {value:"drop"});
			attempts[0].push("save", "late");
			window.fetch = request;
			release()`)
		p.until("topics B!", "0:before")
		if got := p.strings("return effects"); len(got) != 0 {
			t.Fatalf("later signal overtook the removal: %q", got)
		}
		p.noErrors()
	})
}

// A library shipping even an unused source makes the page check the live
// list at startup. That check must not undo an edit before its change event.
func TestHostSourceBootstrapEdit(t *testing.T) {
	files := with(sourceFiles, "app/main.dang", `import Feed
import HTML
import Web
type Changed { text: String! }
type App implements Component[Changed!] {
  draft: String! = "ann"
  update(msg: Changed!): App! { draft = msg.text; self }
  view: View[Changed!]! {
    section {[input(value: draft, onChange: { v => Changed(v) }), p("draft ${draft}")]}
  }
}
let app = start(App)
`)
	onHosts(t, writeApp(t, files), func(t *testing.T, name string, host http.Handler) {
		if name != "server" {
			return
		}
		release := make(chan struct{})
		p := open(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/sync" {
				host.ServeHTTP(w, r)
				return
			}
			rec := httptest.NewRecorder()
			host.ServeHTTP(rec, r)
			var reply response
			if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil {
				t.Error(err)
				return
			}
			// A command in the reply marks when the page has handled it.
			reply.Commands = append(reply.Commands, json.RawMessage(`{"module":"storage","name":"save","args":"{\"key\":\"ready\",\"value\":\"yes\"}"}`))
			select {
			case <-release:
				_ = json.NewEncoder(w).Encode(reply)
			case <-r.Context().Done():
			}
		}))
		p.run(`fire("0", "input", {value:"my text"})`)
		close(release)
		eventually(t, func() bool { return p.run("return storage.ready") == "yes" }, func() string { return "startup sync not handled" })
		if got := p.run(`return document.querySelector("input").value`); got != "my text" {
			t.Fatalf("unchanged sync restored %q", got)
		}
		p.run(`fire("0", "change")`)
		p.until("draft my text")
		p.noErrors()
	})
}

// Back may load the original HTML without creating a new visitor.
func cachedDocument(host http.Handler) http.Handler {
	first := httptest.NewRecorder()
	host.ServeHTTP(first, httptest.NewRequest("GET", "/", nil))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			_, _ = w.Write(first.Body.Bytes())
			return
		}
		host.ServeHTTP(w, r)
	})
}

func TestHostSourceRestoreEnded(t *testing.T) {
	reader := strings.Replace(sourceFiles["feed/feed.mjs"], "host.opened();", `host.opened(); resolve("ended");`, 1)
	onHosts(t, writeApp(t, with(sourceFiles, "feed/feed.mjs", reader)), func(t *testing.T, name string, host http.Handler) {
		if name != "server" {
			return
		}
		cached := cachedDocument(host)
		p := open(t, cached)
		p.until("0:ended")
		if got := p.strings("return effects"); !slices.Equal(got, []string{"save ended=0"}) {
			t.Fatalf("first completion: %q", got)
		}
		p.leave()
		back := open(t, cached)
		back.until("0:ended")
		back.settled("0:ended", 1)
		if got := back.strings("return effects"); len(got) != 0 {
			t.Fatalf("Back replayed commands: %q", got)
		}
		back.ask("A")
		back.until("0:ended 1:ended")
		if back.run(`return !window.attempts?.length`) != true {
			t.Fatal("restored or joined an ended feed by starting a new attempt")
		}
		back.ask("drop")
		back.ask("drop")
		back.until("topics !")
		back.ask("A")
		back.until("1:ended 0:from 0 0:ended")
		if got := back.strings("return effects"); !slices.Equal(got, []string{"save ended=0", "save ended=1", "save ended=0"}) {
			t.Fatalf("join and re-add: %q", got)
		}
		back.noErrors()
	})
}

func TestLiveExampleRestore(t *testing.T) {
	onHosts(t, appDir("live"), func(t *testing.T, name string, host http.Handler) {
		if name != "server" {
			return
		}
		cached := cachedDocument(host)
		at := func(seconds int) *clientPage {
			return open(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/commands.js" {
					fmt.Fprintf(w, "window.seconds = %d; Date.now = () => 1000 * window.seconds;\n", seconds)
				}
				cached.ServeHTTP(w, r)
			}))
		}
		p := at(1)
		p.until("event 1<", "A (live) 1:1")
		p.run(`window.seconds = 31`)
		p.until("event 31<", "A (live) 4:1")
		p.leave()
		back := at(32)
		back.until("event 32<", "A (live) 4:2")
		back.noErrors()
	})
}

func TestHostSourceRestoredDocument(t *testing.T) {
	for _, initial := range []string{`["A"]`, `[]`} {
		src := strings.Replace(sourceFiles["app/main.dang"], `["A"]`, initial, 1)
		onHosts(t, writeApp(t, with(sourceFiles, "app/main.dang", src)), func(t *testing.T, name string, host http.Handler) {
			if name != "server" {
				return
			}
			cached := cachedDocument(host)
			p := open(t, cached)
			if initial != "[]" {
				p.until("0:from 0")
				p.ask("drop")
				p.until("topics !")
			}
			p.ask("B")
			p.until("topics B!", "0:from 0<")
			p.leave()
			back := open(t, cached)
			back.until("topics B!")
			if got := back.strings(`return attempts.map(a => a.topic)`); !slices.Equal(got, []string{"B"}) {
				t.Errorf("restored document opened %q, want only B", got)
			}
			back.noErrors()
		})
	}
}

// Shipping a library with a reader isn't itself feed demand. When the last
// feed goes away, already queued requests must get their slots back too.
func TestHostSourceRequestSlots(t *testing.T) {
	for _, active := range []bool{false, true} {
		up := newUpstream(t)
		files := flightFiles(up)
		files["app/feed.mjs"] = sourceFiles["feed/feed.mjs"]
		app := files["app/main.dang"] + `
let read(topic: String!): Sub[Msg!]! {
  hostSource("./feed.mjs", "events", {{topic}}).map { s => Draft("live") }
}
`
		if active {
			app = strings.Replace(app, "implements Component[Msg!] {", `implements Subscribing[Msg!] {
  subscriptions: [Sub[Msg!]!]! { if (count == 0) { [read("A"), read("B"), read("C")] } else { [] } }`, 1)
		}
		files["app/main.dang"] = app
		onHosts(t, writeApp(t, files), func(t *testing.T, name string, host http.Handler) {
			if name != "server" {
				return
			}
			who := "ann"
			p := open(t, host)
			if active {
				p.until("draft live")
				who = "live"
			}
			defer up.release(who)
			p.run(`const orig = fetch; window.sent = 0;
				window.fetch = (url, init) => {
					if (url.startsWith("/perform")) window.sent++;
					return orig(url, init);
				};
				for (let i = 0; i < 4; i++) fire("1", "click");
				fire("0", "input", {value:"queued"})`)
			p.until("draft queued")
			if active {
				if got := p.run(`return window.sent`); got != float64(2) {
					t.Fatalf("with three readers, sent %v requests instead of two", got)
				}
				p.run(`fire("2", "click")`)
				p.until("count 1")
			}
			up.await(t, 4)
			p.noErrors()
		})
	}
}

// The answer that frees a slot can also retire the waiting reader. Even a
// response already on its way before that answer still has the old list.
func TestHostSourceSlotAfterAnswer(t *testing.T) {
	for _, answer := range []string{"end", "keep"} {
		t.Run(answer, func(t *testing.T) { checkSourceSlot(t, answer) })
	}
}

func checkSourceSlot(t *testing.T, answer string) {
	t.Helper()
	up := newUpstream(t)
	files := flightFiles(up)
	files["app/feed.mjs"] = sourceFiles["feed/feed.mjs"]
	files["app/main.dang"] = strings.Replace(files["app/main.dang"], "implements Component[Msg!] {", `implements Subscribing[Msg!] {
  subscriptions: [Sub[Msg!]!]! {
    if (count == 1 and !rows.contains("hello end")) {
      ["A", "B"].map { topic => hostSource("./feed.mjs", "events", {{topic}}).map { s => Draft("live") } }
    } else { [] }
  }`, 1)
	onHosts(t, writeApp(t, files), func(t *testing.T, name string, host http.Handler) {
		if name != "server" {
			return
		}
		defer up.release("ann")
		p := open(t, host)
		p.run(`const request = fetch;
			window.fetch = async (url, init) => {
				const res = await request(url, init);
				if (url.startsWith("/perform")) window.answered = true;
				if (window.hold && url.startsWith("/event")) await new Promise(r => window.release = r);
				return res;
			};
			for (let i = 0; i < 3; i++) fire("1", "click")`)
		p.ask(answer)
		p.run(`fire("1", "click")`)
		up.await(t, 4)
		p.run(`fire("2", "click")`)
		p.until("draft live")
		p.run(`window.hold = true`)
		p.ask("editing")
		eventually(t, func() bool { return p.run(`return !!window.release`) == true }, func() string { return "event not held" })
		up.release(answer)
		eventually(t, func() bool { return p.run(`return window.answered`) == true }, func() string { return "no answer" })
		p.run(`window.release()`)
		p.until("remove hello " + answer)
		want := []string{"A-"}
		if answer == "keep" {
			p.until("draft live")
			want = []string{"A+", "B+"}
		}
		if got := p.strings(`return attempts.map(a => a.topic + (a.signal.aborted ? "-" : "+"))`); !slices.Equal(got, want) {
			t.Fatalf("after answer: readers %q, want %q", got, want)
		}
		p.noErrors()
	})
}

func TestHostSourceOptionalArguments(t *testing.T) {
	for _, tc := range []struct {
		params  string
		canOmit bool
	}{
		{`topic: String! = "A"`, true},
		{`topic: String`, true},
		{`topic: String!`, false},
		{`&f(n: Int!): Int!`, false},
		{`&f(n: Int!): Int! = { n => n }`, true},
	} {
		src := strings.Replace(sourceFiles["app/main.dang"], "implements Subscribing", "implements Component", 1)
		src = strings.Replace(src, "subscriptions:", "subscriptions("+tc.params+"):", 1)
		dir := writeApp(t, with(sourceFiles, "app/main.dang", src))
		for name, check := range commands {
			t.Run(name+" "+tc.params, func(t *testing.T) {
				err := check(t, dir)
				if tc.canOmit {
					refuses(t, err, "App.subscriptions would be ignored", "Subscribing")
				} else if err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

func TestHostSourceChecks(t *testing.T) {
	const counter = counterApp + "let app = start(Counter)\n"
	for name, check := range commands {
		t.Run(name, func(t *testing.T) {
			plain := strings.Replace(sourceFiles["app/main.dang"], "implements Subscribing", "implements Component", 1)
			refuses(t, check(t, writeApp(t, with(sourceFiles, "app/main.dang", plain))), "App.subscriptions would be ignored", "Subscribing")
			other := strings.Replace(counter, "count: Int!", "subscriptions: String! = \"\"\n  count: Int!", 1)
			if err := check(t, writeApp(t, map[string]string{"app/main.dang": other})); err != nil {
				t.Fatal(err)
			}
		})
	}
	for _, tc := range []struct{ old, replacement, want string }{
		{`.map { s => Heard(i, s) }`, ``, "Signal"},
		{`"events", {{topic}}`, `topic, {{topic}}`, "hostSource's name"},
		{`{{topic}}`, `{{nested: {{fn: &events}}}}`, "hostSource's args"},
	} {
		files := with(sourceFiles,
			"app/main.dang", strings.Replace(sourceFiles["app/main.dang"], tc.old, tc.replacement, 1),
			"feed/feed.dang", strings.Replace(sourceFiles["feed/feed.dang"], tc.old, tc.replacement, 1))
		refuses(t, commands["build --target web"](t, writeApp(t, files)), tc.want)
	}
	_, err := LoadApp(context.Background(), fstest.MapFS{"app/main.dang": {Data: []byte(counter + `
let events: Sub[Signal!]! { hostSource("./x.mjs", "open", {{}}) }
`)}}, "app")
	refuses(t, err, "hostSource", "embedded")
}
