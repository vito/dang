package main

import "testing"

// The dashboard (demos/ghdash), on its fixture's data.
func TestGhdash(t *testing.T) {
	page, send := visit(t, load(t, "../ghdash"))
	contains(t, page,
		`<span class="who">@vito</span>`,
		`<span class="fresh">updated 42s ago</span>`,
		`<button class="tile active" data-filter="all" data-on="click" data-path="2.0"><span class="label">Open PRs</span><span class="value">27</span></button>`,
		`<span class="label"><span class="ic critical">✕</span>Needs attention</span><span class="value">8</span>`,
		`<span class="count">· 27</span>`,
		// Repositories by their newest PR, and stacks root first.
		`<div class="stack-h">stack · 4 PRs · base main</div>`,
		`<div class="stack-h">stack · 3 PRs · base main</div>`,
		`<span class="tree" style="padding-left:14px">└─</span><a href="https://github.com/vito/dang/pull/418"`,
		`<span class="chip" title="engine / test (linux/amd64)`+"\n"+`sdk / go / test`+"\n"+`sdk / python / lint"><span class="ic critical">✕</span>CI · 3+ failing</span>`,
		`<span class="ic accent">○</span>awaiting sipsma, jedevc +1</span>`,
		`<span class="ic serious">✎</span>changes requested · sipsma</span>`,
		`<span class="adds">+2,894</span> <span class="dels">−1,207</span>`,
		`<span class="lbl">→ release/0.12</span>`,
		`<span class="lbl">area/engine · kind/feature · telemetry +2</span>`,
		`<span class="when" title="Nov 2, 2026, 10:00 UTC">1mo</span>`,
		`data-state="critical" data-activity="stale" data-key="vito/bass#312"`,
		// The merge history: 61 of its 62 merges were in the last 90 days.
		`<span class="count">· 61 shown</span>`,
		`<div class="histogram-day" title="Dec 2: 3 merges"><span class="histogram-count">3</span><span class="histogram-bar" style="height:75%"></span><span class="histogram-label">`+"\u00a0"+`</span></div>`,
		`<div class="histogram-day zero" title="Sep 19: 0 merges"><span class="histogram-count"></span><span class="histogram-bar" style="height:2%"></span><span class="histogram-label">Sep 19</span></div>`,
		`<span class="histogram-label">Oct 1</span>`,
		`<span class="histogram-label">Dec 3</span>`,
		`<span class="count">· 10</span><span class="note">last 14 days</span>`,
		`<span class="when">merged 7h ago</span>`,
	)

	view := send(`{"version": 0, "path": "4.1.15.0.0", "type": "click"}`)
	contains(t, view,
		`<div class="row"><span class="k">checks</span>15 passing · 2 pending · 3 failing (of 31, first 20 shown)</div>`,
		`<li><a href="https://github.com/dagger/dagger/actions/runs/7695/job/1" target="_blank" rel="noopener">engine / test (linux/amd64)</a> <span class="lbl">failure</span></li>`,
		`<span class="lbl">timed_out</span>`,
		`opened 5d ago · updated 15h ago · 47 files · 21 comments`,
	)

	view = send(`{"version": 1, "path": "2.1", "type": "click"}`)
	contains(t, view, `<button class="tile active" data-filter="attention"`, `<span class="count">· 8</span>`)

	view = send(`{"version": 2, "path": "3.0", "type": "input", "value": "  cache   DIGEST "}`)
	contains(t, view,
		`value="  cache   DIGEST "`,
		`<span class="count">· 1</span>`,
		`<div class="empty">Nothing merged recently.</div>`,
	)

	view = send(`{"version": 3, "path": "3.0", "type": "input", "value": "zzz"}`)
	contains(t, view, `<div class="empty">No pull requests match the current filters.</div>`)

	view = send(`{"version": 4, "path": "3.3.0", "type": "change", "checked": false}`)
	contains(t, view, `<section id="merged-card" class="card" hidden></section>`)
}
