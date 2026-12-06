package live

import (
	"slices"
	"strings"
	"testing"
)

// ghdashClock is when the dashboard is viewed in its tests: a little after
// its data's newest change (demos/live/fakegithub/github.json),
// 2026-12-03T10:00:00Z, on a clock at UTC-5 (fakeClockOffset).
const ghdashClock = 1796292000000

// A ghdashStep is an event sent to the dashboard (see jsScripts) and what
// the views it renders and the commands it sends until the next must have.
type ghdashStep struct {
	ev   jsEvent
	want []string
}

// ghdashSteps drive the dashboard (demos/ghdash) over a fakeGitHub, from a
// clock that only moves when they say. It starts by loading its data: my
// open PRs, two pages of them, then the merge history. Each answer is a
// version of the view, so the events start from version 5.
var ghdashSteps = []ghdashStep{
	// Expand a PR, one in a stack, and one with failing checks.
	{jsEvent{Version: 5, Path: "4.1.7.0.0", Type: "click"}, []string{
		`<div class="pr" data-state="good" data-activity="aging" data-key="vito/dang#409"><div class="body"><div class="head" data-on="click" data-path="4.1.7.0.0">`,
		`<div class="row"><span class="k">activity</span>opened 7d ago · updated 6d ago · 4 files · 1 comments</div>`,
	}},
	{jsEvent{Version: 6, Path: "4.1.6.4.0.0", Type: "click"}, nil},
	{jsEvent{Version: 7, Path: "4.1.15.0.0", Type: "click"}, []string{
		`<div class="row"><span class="k">checks</span>15 passing · 2 pending · 3 failing (of 31, first 20 shown)</div>`,
		`<li><a href="https://github.com/dagger/dagger/actions/runs/7695/job/1" target="_blank" rel="noopener">engine / test (linux/amd64)</a> <span class="lbl">failure</span></li>`,
		`<span class="lbl">timed_out</span>`,
		`opened 5d ago · updated 15h ago · 47 files · 21 comments`,
	}},
	// Toggle the "needs attention" tile on and off, then "ready".
	{jsEvent{Version: 8, Path: "2.1", Type: "click"}, []string{
		`<button class="tile active" data-filter="attention"`,
		`<span class="count">· 8</span>`,
	}},
	{jsEvent{Version: 9, Path: "2.1", Type: "click"}, []string{`<span class="count">· 27</span>`}},
	{jsEvent{Version: 10, Path: "2.3", Type: "click"}, nil},
	// Search, sloppily, then show all states again.
	{jsEvent{Version: 11, Path: "3.0", Type: "input", Value: "  Dang   JS "}, []string{`value="  Dang   JS "`}},
	{jsEvent{Version: 12, Path: "2.3", Type: "click"}, []string{`<span class="count">· 4</span>`}},
	// One repository, no drafts, no merged PRs, then merged ones again.
	{jsEvent{Version: 13, Path: "3.1", Type: "change", Value: "vito/dang"}, nil},
	{jsEvent{Version: 14, Path: "3.2.0", Type: "change", Checked: false}, nil},
	{jsEvent{Version: 15, Path: "3.3.0", Type: "change", Checked: false}, []string{
		`<section id="merged-card" class="card" hidden></section>`,
	}},
	{jsEvent{Version: 16, Path: "3.3.0", Type: "change", Checked: true}, nil},
	// Nothing matches.
	{jsEvent{Version: 17, Path: "3.0", Type: "input", Value: "zzz"}, []string{
		`<div class="empty">No pull requests match the current filters.</div>`,
		`<div class="empty">Nothing merged recently.</div>`,
	}},
	{jsEvent{Version: 18, Path: "2.4", Type: "click"}, nil},
	// Collapse the first PR expanded, from the view it was expanded in.
	{jsEvent{Version: 6, Path: "4.1.7.0.0", Type: "click"}, nil},
	// Everything again.
	{jsEvent{Version: 20, Path: "3.0", Type: "input", Value: ""}, nil},
	{jsEvent{Version: 21, Path: "3.1", Type: "change", Value: ""}, nil},
	{jsEvent{Version: 22, Path: "3.2.0", Type: "change", Checked: true}, nil},
	{jsEvent{Version: 23, Path: "2.4", Type: "click"}, []string{`<span class="count">· 27</span>`}},
	// A second later, it asks the time, and counts from the load.
	{jsEvent{Type: "timer"}, []string{
		`cmd time.now {}`,
		`<span class="fresh">updated 1s ago</span>`,
		`cmd time.after {"ms":1000}`,
	}},
	// A stack's button refreshes its repository's PRs.
	{jsEvent{Version: 26, Path: "4.1.6.0.1", Type: "click"}, []string{
		`<button disabled class="stack-refresh" title="Refresh this repository" data-on="click" data-path="4.1.6.0.1">↻ loading…</button>`,
		`<button class="stack-refresh" title="Refresh this repository" data-on="click" data-path="4.1.6.0.1">↻ refresh</button>`,
		`<span class="count">· 27</span>`,
	}},
	// The fake fails dagger/dagger's.
	{jsEvent{Version: 28, Path: "4.1.13.0.1", Type: "click"}, []string{
		`<div id="banner"><span class="ic">✕</span>Could not refresh dagger/dagger: `,
		`Something went wrong while executing your query.`,
	}},
	// The refresh button loads everything again, clearing the error.
	{jsEvent{Version: 30, Path: "0.5", Type: "click"}, []string{
		`<button disabled id="refresh-btn" class="refresh" title="Refresh now" data-on="click" data-path="0.5">↻ Refreshing…</button>`,
		`<div id="banner"><span class="ic accent">⟳</span>Refreshing… loading open PRs · page 1</div>`,
		`<div id="banner"><span class="ic accent">⟳</span>Refreshing… loading open PRs · page 2</div>`,
		`<div id="banner"><span class="ic accent">⟳</span>Refreshing… loading merge history · page 1</div>`,
		`<div id="banner" hidden></div>`,
	}},
	// Auto-refresh off, stored; a minute on, nothing loads.
	{jsEvent{Version: 34, Path: "0.4.0", Type: "change", Checked: false}, []string{
		`<input type="checkbox" id="auto-refresh" data-on="change" data-path="0.4.0">`,
		`cmd storage.save {"key":"ghdash-auto-refresh","value":"off"}`,
	}},
	{jsEvent{Type: "clock", Value: "60000"}, nil},
	{jsEvent{Type: "timer"}, []string{`<span class="fresh">updated 1m ago</span>`}},
	// Back on, it loads a minute after.
	{jsEvent{Version: 37, Path: "0.4.0", Type: "change", Checked: true}, []string{
		`cmd storage.save {"key":"ghdash-auto-refresh","value":"on"}`,
	}},
	{jsEvent{Type: "clock", Value: "58000"}, nil},
	{jsEvent{Type: "timer"}, []string{`<span class="fresh">updated 2m ago</span>`}},
	{jsEvent{Type: "timer"}, []string{
		`Refreshing… loading open PRs · page 1`,
		`<span class="fresh">updated 0s ago</span>`,
	}},
}

var ghdashScript = jsScript{
	app:        "../ghdash",
	github:     true,
	githubFail: "repo:dagger/dagger",
	clock:      ghdashClock,

	// Every query is one request: the whole script, its refreshes and
	// filters included, sends no more than this.
	maxRequests: 11,
}

func init() {
	for _, s := range ghdashSteps {
		ghdashScript.events = append(ghdashScript.events, s.ev)
	}
	jsScripts["ghdash"] = ghdashScript
	// GitHub failing: the error shows, and a stored auto-refresh setting.
	jsScripts["ghdash failing"] = jsScript{
		app:        "../ghdash",
		github:     true,
		githubFail: "is:pr",
		clock:      ghdashClock,
		storage:    map[string]string{"ghdash-auto-refresh": "off"},
		events: []jsEvent{
			{Version: 3, Path: "0.5", Type: "click"},
			{Type: "clock", Value: "60000"},
			{Type: "timer"},
		},
	}
}

// The dashboard (demos/ghdash) on the server, loading from a fakeGitHub.
func TestGhdash(t *testing.T) {
	r := startServer(t, ghdashScript)
	contains(t, strings.Join(r.host.log, "\n"),
		`<div class="empty">Loading…</div>`,
		`cmd storage.load {"key":"ghdash-auto-refresh"}`,
		`<div id="banner"><span class="ic accent">⟳</span>Refreshing… loading open PRs · page 1</div>`,
		`<div id="banner"><span class="ic accent">⟳</span>Refreshing… loading open PRs · page 2</div>`,
		`<div id="banner"><span class="ic accent">⟳</span>Refreshing… loading merge history · page 1</div>`,
	)
	contains(t, r.view(),
		`<div class="wrap" data-version="5">`,
		`<span class="who">@vito</span>`,
		`<span class="fresh">updated 0s ago</span>`,
		`<input type="checkbox" checked id="auto-refresh" data-on="change" data-path="0.4.0"> Auto-refresh`,
		`<button id="refresh-btn" class="refresh" title="Refresh now" data-on="click" data-path="0.5">↻ Refresh</button>`,
		`<div id="banner" hidden></div>`,
		`<button class="tile active" data-filter="all" data-on="click" data-path="2.0"><span class="label">Open PRs</span><span class="value">27</span></button>`,
		`<span class="label"><span class="ic critical">✕</span>Needs attention</span><span class="value">8</span>`,
		`<span class="count">· 27</span>`,
		// Repositories by their newest PR, and stacks root first.
		`<div class="stack-h">stack · 4 PRs · base main <button class="stack-refresh" title="Refresh this repository" data-on="click" data-path="4.1.6.0.1">↻ refresh</button></div>`,
		`<div class="stack-h">stack · 3 PRs · base main <button class="stack-refresh"`,
		`<span class="tree" style="padding-left:14px">└─</span><a href="https://github.com/vito/dang/pull/418"`,
		`<span class="chip" title="engine / test (linux/amd64)`+"\n"+`sdk / go / test`+"\n"+`sdk / python / lint"><span class="ic critical">✕</span>CI · 3+ failing</span>`,
		`<span class="ic accent">○</span>awaiting sipsma, jedevc +1</span>`,
		// A bot asked to review is one of those awaited.
		`<span class="ic accent">○</span>awaiting shykes, copilot-pull-request-reviewer</span>`,
		`<span class="ic serious">✎</span>changes requested · sipsma</span>`,
		`<span class="adds">+2,894</span> <span class="dels">−1,207</span>`,
		`<span class="lbl">→ release/0.12</span>`,
		`<span class="lbl">area/engine · kind/feature · telemetry +2</span>`,
		// Times on the visitor's clock, UTC-5.
		`<span class="when" title="Nov 2, 2026, 05:00">1mo</span>`,
		`data-state="critical" data-activity="stale" data-key="vito/bass#312"`,
		// The merge history: the 61 merges of the last 90 days, by day on
		// the visitor's clock, where the four on Dec 2 (one of them past
		// midnight UTC) are the most.
		`<span class="count">· 61 shown</span>`,
		`<div class="histogram-day" title="Dec 2: 4 merges"><span class="histogram-count">4</span><span class="histogram-bar" style="height:100%"></span><span class="histogram-label">`+"\u00a0"+`</span></div>`,
		`<div class="histogram-day" title="Nov 19: 3 merges"><span class="histogram-count">3</span><span class="histogram-bar" style="height:75%">`,
		`<div class="histogram-day" title="Sep 5: 1 merges"><span class="histogram-count">1</span><span class="histogram-bar" style="height:25%"></span><span class="histogram-label">Sep 5</span></div>`,
		`<span class="histogram-label">Oct 1</span>`,
		`<div class="histogram-day zero" title="Dec 3: 0 merges"><span class="histogram-count"></span><span class="histogram-bar" style="height:2%"></span><span class="histogram-label">Dec 3</span></div>`,
		`<span class="count">· 19</span><span class="note">last 14 days</span>`,
		`<span class="when">merged 7h ago</span>`,
		`<footer>data via GitHub's GraphQL API · auto-refreshes every 60s</footer>`,
	)
	for i, s := range ghdashSteps {
		before := len(r.host.log)
		r.event(t, s.ev)
		got := strings.Join(r.host.log[before:], "\n")
		for _, w := range s.want {
			if !strings.Contains(got, w) {
				t.Errorf("step %d (%+v): missing %q in:\n%s", i, s.ev, w, got)
			}
		}
	}
}

// The dashboard loads in three requests, one per query: a page of my open
// PRs (minePage: who I am, the page, and what I merged lately) is one
// query, sent as one request where it was three, one per record field.
func TestGhdashRequests(t *testing.T) {
	r := startServer(t, ghdashScript)
	// Two pages of my open PRs, then one of the merge history.
	if want := []int{1, 1, 1}; !slices.Equal(r.performed, want) {
		t.Errorf("requests per query: got %v, want %v", r.performed, want)
	}
	contains(t, strings.Join(r.host.log, "\n"),
		`cmd graphql.query {"api":"GitHub","query":"query Query($v0: String, $v1: Int, $v2: String!, $v3: SearchType!, $v4: Int, $v5: Int, $v6: Int, $v7: [PullRequestReviewState!], $v8: Int, $v9: Int, $v10: Int, $v11: String!, $v12: SearchType!) { f0: viewer { login } f1: search(after: $v0, first: $v1, query: $v2, type: $v3) {`,
		`f2: search(first: $v10, query: $v11, type: $v12) { issueCount nodes {`,
	)
}

// GitHub failing: the error shows where the data would.
func TestGhdashFailing(t *testing.T) {
	r := startServer(t, jsScripts["ghdash failing"])
	contains(t, r.view(),
		`<input type="checkbox" id="auto-refresh"`,
		`<div id="banner"><span class="ic">✕</span>`,
		`Something went wrong while executing your query.</div>`,
		`<div class="empty">Could not load data.</div>`,
	)
}
