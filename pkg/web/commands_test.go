package web

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/vito/dang/v2/pkg/dang"
)

// These tests drive the JavaScript that libraries ship (Web's hostCommand and
// hostNotify) as a page runs it: what tests/web's host_command cases, which
// play the page, can't see.

// labFiles are an app using two libraries, whose JavaScript has a file and
// exports of the same names. Typing in its input asks for something, by name,
// and what answers goes at the end of its rows. Its paths: the input 0, a drop
// button 1.
var labFiles = map[string]string{
	"lab/lab.dang": `import Web

pub ask(what: String!): Task[Decoded]! {
  hostCommand("./js/page.mjs", "ask", {{what}}, rendered: false) { r => r }
}
pub number(what: String!): Task[Int!]! {
  hostCommand("./js/page.mjs", "ask", {{what}}, rendered: false) { r => r :: Int! }
}
pub broken: Task[Int!]! {
  hostCommand("./broken.mjs", "ask", {{}}, rendered: false) { r => r :: Int! }
}
pub width(selector: String!): Task[String!]! {
  hostCommand("./js/page.mjs", "width", {{selector}}) { r => r :: String! }
}
pub widthNow(selector: String!): Task[String!]! {
  hostCommand("./js/page.mjs", "width", {{selector}}, rendered: false) { r => r :: String! }
}
pub note[m](text: String!): Cmd[m]! {
  hostNotify("./js/page.mjs", "note", {{text}}, rendered: false)
}
pub noteShown[m](text: String!): Cmd[m]! {
  hostNotify("./js/page.mjs", "note", {{text}})
}
`,
	"lab/js/page.mjs": `effects.push("lab loads");

class Box {
  width = 1;
}
const loop = { next: {} };
loop.next.loop = loop;
let writes = 0;

const answers = {
  data: () => ({ list: [1, 2.5, "x", null, true], none: undefined }),
  nothing: () => {},
  frozen: () => Object.freeze(Object.assign(Object.create(null), { deep: Object.freeze([{}]) })),
  handle: () => ({ ok: true, more: [{ open() {} }] }),
  method: () => ({ toJSON: () => "hidden" }),
  bare: () => () => 1,
  nan: () => ({ width: 0 / 0 }),
  big: () => 1n,
  symbol: () => Symbol("s"),
  element: () => ({ found: document.querySelector("input") }),
  instance: () => [new Box()],
  date: () => new Date(0),
  map: () => new Map([[1, 2]]),
  cycle: () => loop,
  shared: () => ((one) => [one, one])({ n: 1 }),
  hole: () => [1, , 3],
  getter: () => ({ get width() { throw new RangeError("no width"); } }),
  throws: () => { throw new TypeError("thrown"); },
  throwsText: () => { throw "just text"; },
  throwsNull: () => { throw null; },
  throwsOddly: () => { throw { get message() { throw 1; } }; },
  resolves: async () => ({ later: 1 }),
  rejects: async () => { throw new RangeError("rejected"); },
  resolvesHandle: async () => ({ open() {} }),
  never: () => new Promise(() => {}),
  twice: () => ({ then(ok, no) { ok(1); ok(2); no(new Error("late")); throw new Error("later"); } }),
  write: () => ++writes,
  held: () => new Promise((resolve) => (globalThis.release = resolve)),
  text: () => "not a number",
};

export const ask = ({ what }) => {
  effects.push("ask " + what);
  return answers[what]();
};

export function width({ selector }) {
  const el = document.querySelector(selector);
  if (!el) throw new Error("nothing matches " + selector);
  return el.getAttribute("data-width");
}

export { say as note };
function say({ text }) {
  if (text === "bad") throw new Error("can't say that");
  effects.push("note " + text);
}

export const unused = "no command names this";
`,
	"lab/broken.mjs": `effects.push("broken loads");
throw new Error("broken as it loads");
export const ask = () => 1;
`,
	"other/other.dang": `import Web

pub ask(what: String!): Task[String!]! {
  hostCommand("./js/page.mjs", "ask", {{what}}, rendered: false) { r => r :: String! }
}
`,
	"other/js/page.mjs": `// Its names are its own, whatever the script around it uses.
const Object = null, once = null, load = null, exports = null;
const ask = ({ what }) => "other's " + what;
export { ask };
`,
	// Imports Other for the app, which never hears of it.
	"between/dang.toml": "[imports.Other]\npath = \"../other\"\n",
	"between/between.dang": `import Other
import Web

pub ask(what: String!): Task[String!]! { Other.ask(what).map { s => "between, ${s}" } }
`,
	"app/dang.toml": `[imports.Lab]
path = "../lab"

[imports.Between]
path = "../between"
`,
	"app/main.dang": `import Between
import HTML
import Lab
import Web

type Do { what: String! }
type Got { what: String!; text: String! }
type Drop {}
type ChildGot { text: String! }
type FromChild { msg: ChildGot! }
union Msg = Do | Got | Drop | FromChild

type Child implements Component[ChildGot!] {
  text: String! = "waiting"

  update(msg: ChildGot!): Child! {
    if (msg.text == "ask") {
      emit Lab.ask("held").map { r => ChildGot("child has ${JSON.encode(r)}") }.attempt(onSuccess: { value => value }, onError: { e => raise e })
    } else {
      text = msg.text
    }
    self
  }

  view: View[ChildGot!]! { p(text) }
}

type App implements Component[Msg!] {
  text: String! = ""
  child: Child = Child
  rows: [String!]! = []

  update(msg: Msg!): App! {
    case (msg) {
      d: Do! => {
        text = d.what
        case (d.what) {
          "other" => emit Between.ask("page").map { s => got("other", s) }.attempt(onSuccess: { value => value }, onError: { e => raise e })
          "broken" => emit Lab.broken.map { n => got("broken", "${n}") }.attempt(onSuccess: { value => value }, onError: { e => failed("broken", e) })
          "text" => emit Lab.number("text").map { n => got("text", "${n}") }.attempt(onSuccess: { value => value }, onError: { e => failed("text", e) })
          "raises" => emit Lab.ask("write").result { r => raise "nobody reads this" }
          "bad note" => {
            emit Lab.note("bad")
            emit Lab.note("after bad")
          }
          "order" => {
            emit saveItem("a", "1").discard
            emit Lab.note("one")
            emit loadItem("a").attempt(onSuccess: { v => got("order", "loaded") }, onError: { e => raise e })
            emit Lab.ask("write").map { r => got("order", "wrote") }.attempt(onSuccess: { value => value }, onError: { e => raise e })
            emit Lab.note("two")
          }
          "mixed" => {
            emit Lab.noteShown("shown")
            emit Lab.note("at once")
            emit focus("input").discard
            emit Lab.noteShown("shown too")
          }
          "chain" => emit Lab.width("p")
            .andThen { w => Lab.ask("write") }
            .andThen { r => Lab.width("section") }
            .map { w => got("chain", w) }
            .attempt(onSuccess: { value => value }, onError: { e => failed("chain", e) })
          "child" => {
            let c = child
            if (c != null) {
              child = c.update(ChildGot("ask")) handle { cmd: Cmd! => emit cmd.map { m => FromChild(m) } }
            }
          }
          else => {
            if (d.what.hasPrefix("z")) {
              let n = d.what.length
              emit Lab.width("p").map { w => got("shown ${n}", w) }.attempt(onSuccess: { value => value }, onError: { e => failed("shown", e) })
              emit Lab.widthNow("p").map { w => got("now ${n}", w) }.attempt(onSuccess: { value => value }, onError: { e => failed("now", e) })
            } else {
              emit Lab.ask(d.what).map { r => got(d.what, JSON.encode(r)) }.attempt(onSuccess: { value => value }, onError: { e => failed(d.what, e) })
            }
          }
        }
      }
      g: Got! => { rows += ["${g.what}: ${g.text}"] }
      f: FromChild! => {
        let c = child
        if (c != null) {
          child = c.update(f.msg) handle { cmd: Cmd! => emit cmd.map { m => FromChild(m) } }
        }
      }
      d: Drop! => { child = null }
    }
    self
  }

  let got(what: String!, text: String!): Msg! { Got(what, text) }
  let failed(what: String!, e: Error!): Msg! {
    let name = case (e) {
      h: HostError! => h.name
      else => "not the host's"
    }
    Got(what, "failed, ${name}: ${e.message}")
  }

  view: View[Msg!]! {
    section(attrs: ["data-width": "section"]) {[
      input(value: text, onInput: { v => Do(v) }),
      button("drop", onClick: Drop),
      p(text, attrs: ["data-width": "${text.length}"]),
      if (child == null) { p("no child") } else { embedView(child!) { m => FromChild(m) } },
      ul { rows.map { r => li(r) } },
    ]}
  }
}

let app = start(App)
`,
}

// onPages runs test against the app in dir on each host, and as a static site.
func onPages(t *testing.T, dir string, test func(t *testing.T, name string, host http.Handler)) {
	t.Helper()
	onHosts(t, dir, test)
	t.Run("static", func(t *testing.T) {
		if _, err := exec.LookPath("node"); err != nil {
			t.Skip("node is not installed")
		}
		files, err := SiteFiles(context.Background(), dir, dang.JSOptions{})
		if err != nil {
			t.Fatal(err)
		}
		out := t.TempDir()
		if err := WriteSite(files, out); err != nil {
			t.Fatal(err)
		}
		test(t, "static", http.FileServer(http.Dir(out)))
	})
}

func (p *clientPage) ask(what string) {
	p.t.Helper()
	p.run(fmt.Sprintf(`fire("0", "input", {value: %q})`, what))
}

// rows are what the lab app shows of its answers.
func (p *clientPage) rows() []string {
	p.t.Helper()
	return p.strings(`return [...document.getElementById("app").descendants()].filter((el) => el.tagName === "LI").map((el) => el.textContent)`)
}

// What an export returns, or its promise resolves to, answers the command as
// JSON says it if it is data; anything else, and what is thrown, is a HostError.
// Nothing is dropped, or said as another thing, without a word.
func TestHostCommandAnswers(t *testing.T) {
	onPages(t, writeApp(t, labFiles), func(t *testing.T, _ string, host http.Handler) {
		page := open(t, host)
		for _, tc := range [][2]string{
			{"data", `{"list":[1,2.5,"x",null,true]}`},
			{"nothing", "null"},
			{"frozen", `{"deep":[{}]}`},
			{"shared", `[{"n":1},{"n":1}]`},
			{"resolves", `{"later":1}`},
			{"twice", "1"},
			{"other", "between, other's page"},
			{"handle", "failed, TypeError: the answer.more[0].open isn't data: it is a function"},
			{"method", "failed, TypeError: the answer.toJSON isn't data: it is a function"},
			{"bare", "failed, TypeError: the answer isn't data: it is a function"},
			{"nan", "failed, TypeError: the answer.width isn't data: it is NaN"},
			{"big", "failed, TypeError: the answer isn't data: it is a bigint"},
			{"symbol", "failed, TypeError: the answer isn't data: it is a symbol"},
			{"element", "failed, TypeError: the answer.found isn't data: it is an instance of Element"},
			{"instance", "failed, TypeError: the answer[0] isn't data: it is an instance of Box"},
			{"date", "failed, TypeError: the answer isn't data: it is an instance of Date"},
			{"map", "failed, TypeError: the answer isn't data: it is an instance of Map"},
			{"cycle", "failed, TypeError: the answer.next.loop isn't data: it is inside itself"},
			{"hole", "failed, TypeError: the answer[1] isn't data: it is undefined"},
			{"getter", "failed, RangeError: no width"},
			{"throws", "failed, TypeError: thrown"},
			{"throwsText", "failed, Error: just text"},
			{"throwsNull", "failed, Error: null"},
			{"throwsOddly", "failed, Error: it threw what can't be shown"},
			{"rejects", "failed, RangeError: rejected"},
			{"resolvesHandle", "failed, TypeError: the answer.open isn't data: it is a function"},
			{"broken", "failed, Error: broken as it loads"},
		} {
			before := len(page.rows())
			page.ask(tc[0])
			page.until("<li>" + tc[0] + ": ")
			if got, want := page.rows()[before:], []string{tc[0] + ": " + tc[1]}; !slices.Equal(got, want) {
				t.Errorf("%s: got %q, want %q", tc[0], got, want)
			}
		}
		// Data, but not what the command says it is.
		page.ask("text")
		page.until("text: failed, not the host's: ")
		page.noErrors()

		// Each module ran once, when a command first called it, also the one
		// that threw.
		page.ask("broken")
		page.run(`for (const end = Date.now() + 10000; html().split("broken as it loads").length < 3 && Date.now() < end; ) await new Promise((r) => setTimeout(r, 5))`)
		effects := page.strings("return effects")
		if effects[0] != "lab loads" || slices.Index(effects[1:], "lab loads") >= 0 {
			t.Errorf("the module ran other than once, first: %q", effects)
		}
		if n := len(slices.DeleteFunc(effects, func(e string) bool { return e != "broken loads" })); n != 1 {
			t.Errorf("the module that threw ran %d times", n)
		}
	})
}

// Nothing runs until a command asks for it, and the page's table has only the
// exports commands name.
func TestHostCommandsTable(t *testing.T) {
	onPages(t, writeApp(t, labFiles), func(t *testing.T, _ string, host http.Handler) {
		page := open(t, host)
		if got := page.strings("return effects"); len(got) != 0 {
			t.Errorf("before any command, %q", got)
		}
		got := page.strings(`return Object.keys(dangCommands)`)
		if want := []string{"js:Other/js/page.mjs", "js:Lab/js/page.mjs", "js:Lab/broken.mjs"}; !slices.Equal(got, want) {
			t.Errorf("the page holds %q, want %q", got, want)
		}
		got = page.strings(`return Object.keys(dangCommands["js:Lab/js/page.mjs"]())`)
		if want := []string{"ask", "note", "width"}; !slices.Equal(got, want) {
			t.Errorf("the page can call %q, want %q", got, want)
		}
		src := page.strings(`return [...document.querySelector("html").descendants()].filter((el) => el.tagName === "SCRIPT").map((el) => el.getAttribute("src"))`)
		if want := []string{"commands.js", "client.js"}; !slices.Equal(src[len(src)-2:], want) {
			t.Errorf("the page loads %q, want %q last", src, want)
		}
	})
}

// A page without the handlers says so to the app, which goes on; a table
// replaced after the client started, or a name every object has, is no way in.
func TestHostCommandWithoutHandler(t *testing.T) {
	onPages(t, writeApp(t, labFiles), func(t *testing.T, _ string, host http.Handler) {
		page := open(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/commands.js" {
				w.Header().Set("Content-Type", "text/javascript")
				return
			}
			host.ServeHTTP(w, r)
		}))
		page.run(`window.dangCommands = {"js:Lab/js/page.mjs": () => ({ask: () => "late"})}`)
		page.ask("data")
		page.until("<li>data: failed, Error: this page has no function ask of js:Lab/js/page.mjs")
		page.ask("bad note")
		page.run(`for (const end = Date.now() + 10000; errors.length < 2 && Date.now() < end; ) await new Promise((r) => setTimeout(r, 5))`)
		if errs := page.strings("return errors"); len(errs) != 2 || !strings.Contains(errs[0], "this page has no function note") {
			t.Errorf("reported %q, want each notification's failure", errs)
		}
	})
}

// A command that isn't answered yet holds up nothing; its answer goes to the
// component that asked, and to none once that is gone.
func TestHostCommandInFlight(t *testing.T) {
	onPages(t, writeApp(t, labFiles), func(t *testing.T, _ string, host http.Handler) {
		page := open(t, host)
		page.ask("never")
		page.ask("child")
		page.ask("data")
		page.until("<li>data: ", "waiting")
		page.run(`release({n: 1})`)
		page.until(`child has {&quot;n&quot;:1}`)

		page.ask("child")
		page.run(`for (const end = Date.now() + 10000; effects.filter((e) => e === "ask held").length < 2 && Date.now() < end; ) await new Promise((r) => setTimeout(r, 5))
			fire("1", "click")`)
		page.until("no child")
		page.run(`release({n: 2})`)
		page.ask("nothing")
		page.until("<li>nothing: null", "no child")
		if got := page.rows(); len(got) != 2 {
			t.Errorf("the rows are %q, want the two answered", got)
		}
		page.noErrors()
	})
}

// Of one update, the commands are performed in order, then the answers go in
// theirs. A notification that fails is the page's to report, and an answer
// whose message raises is too: each once, and the app goes on.
func TestHostCommandOrder(t *testing.T) {
	onPages(t, writeApp(t, labFiles), func(t *testing.T, _ string, host http.Handler) {
		page := open(t, host)
		page.ask("order")
		page.until("order: loaded", "order: wrote")
		if got, want := page.strings("return effects"), []string{"save a=1", "lab loads", "note one", "load a", "ask write", "note two"}; !slices.Equal(got, want) {
			t.Errorf("performed %q, want %q", got, want)
		}
		if got, want := page.rows(), []string{"order: loaded", "order: wrote"}; !slices.Equal(got, want) {
			t.Errorf("answered %q, want %q", got, want)
		}
		page.ask("chain")
		page.until("<li>chain: section")
		page.noErrors()

		page.ask("bad note")
		page.ask("raises")
		page.ask("data")
		page.until("<li>data: ")
		if got := page.strings("return effects"); !slices.Contains(got, "note after bad") {
			t.Errorf("performed %q, want the note after the one that failed", got)
		}
		errs := page.strings("return errors")
		if len(errs) != 2 || !strings.Contains(errs[0], "js:Lab/js/page.mjs note failed: Error: can't say that") || !strings.Contains(errs[1], "nobody reads this") {
			t.Errorf("reported %q, want the notification's failure and the answer's", errs)
		}
	})
}

// However many edits outrun their replies, a command that waits for its view
// sees that view or a later one, and one that doesn't is performed at once. On
// the server those come apart.
func TestHostCommandRendered(t *testing.T) {
	const n = 12
	onPages(t, writeApp(t, labFiles), func(t *testing.T, name string, host http.Handler) {
		page := open(t, host)
		page.run(fmt.Sprintf(`for (let i = 1; i <= %d; i++) fire("0", "input", {value: "z".repeat(i)})`, n))
		page.run(fmt.Sprintf(`for (const end = Date.now() + 10000; html().split("<li>").length <= %d && Date.now() < end; ) await new Promise((r) => setTimeout(r, 5))`, 2*n))
		stale := map[string]int{}
		rows := page.rows()
		for _, row := range rows {
			var which string
			var typed, saw int
			if _, err := fmt.Sscanf(row, "%s %d: %d", &which, &typed, &saw); err != nil {
				t.Fatalf("%q: %v", row, err)
			}
			if saw < typed {
				stale[which]++
			}
		}
		if len(rows) != 2*n || stale["shown"] != 0 {
			t.Errorf("%d answers, %d of a view older than their own: %q", len(rows), stale["shown"], rows)
		}
		if name == "server" && stale["now"] == 0 {
			t.Error("no command saw an old view without waiting, so this shows nothing")
		}

		// Those that wait stay in order among themselves, focus with them, and
		// the others go ahead.
		page.run(`fire("0", "input", {value: "mixed"}); fire("0", "input", {value: "nothing"})`)
		page.until("<li>nothing: ")
		notes := slices.DeleteFunc(page.strings("return effects"), func(e string) bool { return !strings.HasPrefix(e, "note") })
		want := []string{"note shown", "note at once", "note shown too"}
		if name == "server" {
			want = []string{"note at once", "note shown", "note shown too"}
		}
		if !slices.Equal(notes, want) {
			t.Errorf("noted %q, want %q", notes, want)
		}
		page.noErrors()
	})
}

// A page whose answer's reply is lost posts the answer again: the export isn't
// called again for it.
func TestHostCommandAnswerCut(t *testing.T) {
	onHosts(t, writeApp(t, labFiles), func(t *testing.T, name string, host http.Handler) {
		for when, after := range map[string]bool{"before the server hears": false, "before the reply": true} {
			t.Run(when, func(t *testing.T) {
				page := open(t, cuts(host, after, "/answer", "/answer"))
				page.ask("write")
				page.until("<li>write: 1")
				page.settled("<li>write", 1)
				if got, want := page.strings("return effects"), []string{"lab loads", "ask write"}; !slices.Equal(got, want) {
					t.Errorf("performed %q, want %q", got, want)
				}
				if warned := page.strings("return warnings"); name == "server" && len(warned) != 2 {
					t.Errorf("warned %q, want the two posts lost", warned)
				}
				page.noErrors()
			})
		}
	})
}

// selectedFiles are an app whose host commands are all fields of selections, its
// own and a library's. Its path: the button 0.
var selectedFiles = map[string]string{
	"lib/lib.dang": `import Web

pub count: Task[Int!]! {
  Web.{{
    counted: hostCommand("./count.mjs", "count", {{by: 2}}, rendered: false, decode: { r => r :: Int! })
  }}.counted
}
`,
	"lib/count.mjs": `let n = 0;
export const count = ({ by }) => { effects.push("count"); return (n += by); };
`,
	"app/dang.toml": "[imports.Lib]\npath = \"../lib\"\n",
	"app/x.mjs": `export const say = ({ what }) => effects.push("say " + what);
export const ask = ({ what }) => { effects.push("ask " + what); return what + "!"; };
`,
	"app/main.dang": `import HTML
import Lib
import Web

type Go {}
type Got { text: String! }
union Msg = Go | Got

let asked(what: String!): Cmd[Msg!]! {
  Web.{{hostCommand("./x.mjs", "ask", {{what}}, decode: { r => Got(r :: String!) })}}.hostCommand.attempt(onSuccess: { value => value }, onError: { e => raise e })
}

type App implements Component[Msg!] {
  rows: [String!]! = []
  update(msg: Msg!): App! {
    case (msg) {
      g: Go! => {
        emit Web.{{c: hostNotify("./x.mjs", "say", {{what: "it"}}, rendered: false)}}.c
        emit asked("this")
        emit Lib.count.map { n => Got("${n}") }.attempt(onSuccess: { value => value }, onError: { e => raise e })
      }
      g: Got! => { rows += [g.text] }
    }
    self
  }
  view: View[Msg!]! { div {[button("go", onClick: Go), ul { rows.map { r => li(r) } }]} }
}

let app = start(App)
`,
}

// A command made by a field of a selection is shipped and performed as any,
// once.
func TestHostCommandSelected(t *testing.T) {
	onPages(t, writeApp(t, selectedFiles), func(t *testing.T, _ string, host http.Handler) {
		page := open(t, host)
		if got, want := page.strings(`return Object.keys(dangCommands)`), []string{"js:Lib/count.mjs", "js:app/x.mjs"}; !slices.Equal(got, want) {
			t.Errorf("the page holds %q, want %q", got, want)
		}
		for n, counted := range []string{"2", "4"} {
			page.run(`fire("0", "click")`)
			page.until("<li>" + counted + "</li>")
			page.run(fmt.Sprintf(`for (const end = Date.now() + 10000; html().split("<li>this!").length < %d && Date.now() < end; ) await new Promise((r) => setTimeout(r, 5))`, n+2))
			got := page.strings("return effects")
			slices.Sort(got)
			var want []string
			for _, effect := range []string{"ask this", "count", "say it"} {
				want = append(want, slices.Repeat([]string{effect}, n+1)...)
			}
			if !slices.Equal(got, want) {
				t.Errorf("after %d clicks, performed %q, want %q", n+1, got, want)
			}
			if rows := page.rows(); len(rows) != 2*(n+1) {
				t.Errorf("after %d clicks, answered %q, want two each", n+1, rows)
			}
		}
		page.noErrors()
	})
}

// A site is the same wherever its sources are, holds the handlers only if there
// are any, and names them as its app does.
func TestSiteHostCommands(t *testing.T) {
	site := func(files map[string]string) map[string]string {
		t.Helper()
		out, err := SiteFiles(context.Background(), writeApp(t, files), dang.JSOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	files := site(labFiles)
	if again := site(labFiles); !maps.Equal(files, again) {
		t.Error("built elsewhere, the site is another")
	}
	commands := files["commands.js"]
	for _, name := range []string{"js:Lab/js/page.mjs", "js:Lab/broken.mjs", "js:Other/js/page.mjs"} {
		if strings.Count(commands, `"`+name+`": once(`) != 1 {
			t.Errorf("commands.js doesn't hold %s once", name)
		}
		if !strings.Contains(files["app.js"], name[len("js:"):]) {
			t.Errorf("app.js doesn't name %s", name)
		}
	}
	refs := regexp.MustCompile(`src="([^"]+)"`).FindAllString(files["index.html"], -1)
	if want := []string{`src="app.js"`, `src="commands.js"`, `src="client.js"`}; !slices.Equal(refs, want) {
		t.Errorf("index.html loads %q, want %q", refs, want)
	}
	if plain := site(orderFiles); plain["commands.js"] != "" || strings.Contains(plain["index.html"], "commands.js") {
		t.Error("a site without host commands has a commands.js")
	}
}

// Every host refuses, before anything runs, an app whose JavaScript isn't
// there.
func TestHostCommandModuleMissing(t *testing.T) {
	files := maps.Clone(labFiles)
	delete(files, "other/js/page.mjs")
	dir := writeApp(t, files)
	const want = "./js/page.mjs doesn't exist: it is looked for beside other.dang"
	if _, err := SiteFiles(context.Background(), dir, dang.JSOptions{}); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("SiteFiles: got %v, want %q", err, want)
	}
	for name, opts := range hosts {
		if _, err := NewHost(context.Background(), dir, opts); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", name, err, want)
		}
	}
}

// An embedder isn't given the JavaScript for its page, so an app needing any is
// refused, whichever module does. One that doesn't is loaded, whatever its
// functions are called.
func TestEmbeddedRefusesHostCommands(t *testing.T) {
	ctx := context.Background()
	const app = `import HTML
import Web

type Go {}
type App implements Component[Go!] {
  update(msg: Go!): App! {
    emit ask
    self
  }
  view: View[Go!]! { p("app") }
}
let app = start(App)
`
	load := func(src string, imports ...dang.ImportConfig) error {
		a, err := LoadApp(ctx, fstest.MapFS{"app/main.dang": {Data: []byte(src)}}, "app", imports...)
		if err == nil {
			a.Close()
		}
		return err
	}
	const want = "the page has to load ./x.mjs for this, and this app is embedded, which can't ship it"
	if err := load(app + "let ask: Cmd[Go!]! { hostNotify(\"./x.mjs\", \"ask\", {{}}) }\n"); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("the app's own: got %v, want %q", err, want)
	}
	if err := load(app + "let ask: Cmd[Go!]! { Web.{{c: hostNotify(\"./x.mjs\", \"ask\", {{}})}}.c }\n"); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("the app's own, selected: got %v, want %q", err, want)
	}
	lib := filepath.Join(filepath.Dir(writeApp(t, map[string]string{
		"lib/lib.dang": "import Web\npub ask[m]: Cmd[m]! { hostNotify(\"./x.mjs\", \"ask\", {{}}) }\n",
		"lib/x.mjs":    "export const ask = () => {};\n",
	})), "lib")
	importing := strings.Replace(app, "import Web\n", "import Lib\nimport Web\n", 1)
	if err := load(importing, dang.ImportConfig{Name: "Lib", DangModuleDir: lib}); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("a library's: got %v, want %q", err, want)
	}
	if err := load(app + "let hostNotify(name: String!): Cmd[Go!]! { saveItem(name, name).discard }\nlet ask: Cmd[Go!]! { hostNotify(\"x\") }\n"); err != nil {
		t.Errorf("an app with its own hostNotify: %v", err)
	}
}
