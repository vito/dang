package web

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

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
            if (e.data != "skip") { cursor = e.id }
            if (e.data == "save") { emit saveItem("note", e.id ?? "") }
            e.data
          }
          l: SourceLost! => "lost"
          e: SourceEnded! => "ended"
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
	_, err := LoadApp(context.Background(), fstest.MapFS{"app/main.dang": {Data: []byte(counter + `
let events: Sub[Signal!]! { hostSource("./x.mjs", "open", {{}}) }
`)}}, "app")
	refuses(t, err, "hostSource", "embedded")
}
