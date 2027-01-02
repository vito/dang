// The client side of a web app (pkg/web, dang serve): delivers DOM events
// to the visitor's runtime, and morphs the HTML it answers with into the
// page.
//
// The runtime is on the server unless the page carries the app compiled to
// JS (app.js, which defines window.Dang): then it runs here, and an event
// never leaves the page.
//
// Either way the runtime takes its inputs, events and the answers to its
// commands, from one queue, in order. The commands an input sends are all
// performed, in order, before the next input: an answer that comes at once
// (storage's, the clock's) waits its turn behind them. A query or a timer
// answers when it does, and holds nothing up meanwhile.
(() => {
  const app = document.getElementById("app");
  const visitor = app.dataset.visitor;

  // An embedder may stand in for the server and the page's storage: the
  // docs' live demos run the runtime in WebAssembly (pkg/web's Visit), in
  // a frame of their own. window.dangEmbed.fetch then takes what would be
  // posted to the server, answering as it would, and .storage takes
  // localStorage's getItem and setItem.
  const embed = window.dangEmbed;
  const request = (url, init) => (embed ? embed.fetch(url, init) : fetch(url, init));
  const storage = () => (embed ? embed.storage : localStorage);
  const types = ["click", "dblclick", "submit", "input", "change", "keydown"];

  // Elements with handlers say which events they take in data-on: "click",
  // or "keydown:Enter" for one key (the space bar's spelled Space).
  const takes = (el, ev) => {
    const on = (el.dataset.on || "").split(" ");
    const key = ev.key === " " ? "Space" : ev.key;
    return on.includes(ev.type) || (ev.type === "keydown" && on.includes("keydown:" + key));
  };

  // The version of the view on the page, which the runtime finds the
  // event's handler in: the element at a path then may not be the one there
  // now. While a view is being rendered, that is the one before it: rendering
  // fires events of its own (a field being edited fires change as it is
  // removed), from the elements of the view it takes away.
  let leaving = null;
  const version = () => leaving ?? Number(app.firstElementChild?.dataset.version || 0);

  for (const type of types) {
    app.addEventListener(type, (ev) => {
      let el = ev.target;
      while (el && el !== app && !(el.dataset.on !== undefined && takes(el, ev))) {
        // A click on a link follows it, and isn't also a click on what
        // holds it: a row that toggles when clicked can hold links.
        if (type === "click" && el.tagName === "A" && el.hasAttribute("href")) return;
        el = el.parentElement;
      }
      if (!el || el === app) return;
      if (type === "submit" || type === "keydown") ev.preventDefault();
      send({
        version: version(),
        path: el.dataset.path,
        type,
        value: typeof ev.target.value === "string" ? ev.target.value : "",
        checked: !!ev.target.checked,
        key: ev.key || "",
      });
    });
  }

  // What an event is delivered by, on the elements the page keeps from one
  // view to the next: set once the rest of the view is there, so that until
  // then they are all the leaving view's, as version is.
  const delivery = ["data-version", "data-on", "data-path"];
  let deliveries = [];
  let warned = false; // Whether warnRepeated has.

  const render = (html) => {
    const next = document.createElement("template");
    next.innerHTML = html;
    leaving = version();
    try {
      morphChildren(app, next.content);
    } finally {
      for (const [el, name, value] of deliveries) put(el, name, value);
      deliveries = [];
      leaving = null;
    }
  };

  // put sets an attribute, or with null removes it.
  const put = (el, name, value) => {
    if (value === null) el.removeAttribute(name);
    else if (el.getAttribute(name) !== value) el.setAttribute(name, value);
  };

  // The commands the app emitted (Web's Cmd), [{id, module, name, args}],
  // performed once the view they came with is rendered. A command that
  // answers calls answer(id, result), result JSON text. A query (Web's
  // fetch) is sent from where the runtime is: query(cmd) sends it. So is a
  // mutation (Web's send), the same way.
  //
  // Each command is performed once: a runtime hands over the commands of
  // its last step only (an event or an answer that changes nothing hands
  // over none), perform is called once with them, and no import is sent a
  // request again, whatever becomes of it: a mutation is not to be
  // repeated, and whether one whose response was lost ran is not known.
  //
  // answer only queues the answer: every command of cmds is performed, in
  // order, before any is dispatched. One that fails (storage is full, say)
  // is reported, and the rest are performed.
  const perform = (cmds, answer, query) => {
    for (const cmd of cmds) {
      try {
        performOne(cmd, answer, query);
      } catch (err) {
        console.error(err);
      }
    }
  };

  const performOne = (cmd, answer, query) => {
    const args = JSON.parse(cmd.args);
    switch (cmd.module + "." + cmd.name) {
      case "graphql.query":
      case "graphql.mutation":
        query(cmd);
        break;
      case "storage.load":
        answer(cmd.id, JSON.stringify(storage().getItem(args.key)));
        break;
      case "storage.save":
        storage().setItem(args.key, args.value);
        break;
      case "dom.focus":
        document.querySelector(args.selector)?.focus();
        break;
      // Web's now: the time, and the offset of the visitor's clock in
      // minutes ahead of UTC (getTimezoneOffset counts the other way).
      case "time.now": {
        const date = new Date();
        answer(cmd.id, JSON.stringify({ time: date.toISOString(), offsetMinutes: -date.getTimezoneOffset() || 0 }));
        break;
      }
      // Web's after: a one-shot timer. It dies with the page; a newer
      // view doesn't stop it, the app ignores what it no longer wants.
      case "time.after":
        setTimeout(() => answer(cmd.id, "null"), Math.max(0, args.ms));
        break;
      default:
        if (cmd.module.startsWith("js:")) performHost(cmd, args, answer);
        else console.error("unknown command", cmd);
    }
  };

  // A host command (Web's hostCommand) calls an export of JavaScript that a
  // library ships, which commands.js defines before this script runs:
  // window.dangCommands holds each module by the name the command gives,
  // "js:...", as a function running it once and returning its exports. Only
  // what is the table's own is looked up in it, and nothing is evaluated: a
  // command can name no code the app's build didn't find.
  //
  // The export gets args, and what it returns, or its promise resolves to,
  // answers as {value}; what it throws, or its promise rejects with, as
  // {error: {name, message}}, as does an answer that isn't data, or a command
  // with no handler. One nothing answers (silent) says so here instead. It
  // answers once, whatever a thenable does, and a promise holds nothing up.
  const handlers = window.dangCommands;
  const own = (o, name) => (o != null && Object.prototype.hasOwnProperty.call(o, name) ? o[name] : undefined);
  const performHost = (cmd, args, answer) => {
    let settled = false;
    const failed = (err) => {
      if (settled) return;
      settled = true;
      const error = reason(err);
      if (cmd.silent) console.error(cmd.module + " " + cmd.name + " failed: " + error.name + ": " + error.message, err);
      else answer(cmd.id, JSON.stringify({ error }));
    };
    const done = (value) => {
      if (settled) return;
      let result = "";
      try {
        if (!cmd.silent) result = JSON.stringify({ value: value === undefined ? null : data(value, "the answer", []) });
      } catch (err) {
        return failed(err);
      }
      settled = true;
      if (!cmd.silent) answer(cmd.id, result);
    };
    try {
      const handler = own(own(handlers, cmd.module)?.(), cmd.name);
      if (typeof handler !== "function") throw new Error("this page has no function " + cmd.name + " of " + cmd.module);
      const out = handler(args);
      if (typeof out?.then === "function") Promise.resolve(out).then(done, failed);
      else done(out);
    } catch (err) {
      failed(err);
    }
  };

  // What a handler threw, as data: it may be anything.
  const reason = (err) => {
    try {
      if (err === null || typeof err !== "object") return { name: "Error", message: String(err) };
      return { name: String(err.name || "Error"), message: String(err.message ?? err) };
    } catch {
      return { name: "Error", message: "it threw what can't be shown" };
    }
  };

  // value copied, if it is data: null, a boolean, a finite number, a string,
  // or an array or plain object of them. JSON.stringify would drop a function,
  // make an object of an element or a DOMRect, and null of NaN, without a
  // word. A property that is undefined is left out, being as good as absent.
  const data = (value, at, inside) => {
    const not = (what) => new TypeError(at + " isn't data: it is " + what);
    switch (typeof value) {
      case "string":
      case "boolean":
        return value;
      case "number":
        if (!Number.isFinite(value)) throw not(String(value));
        return value;
      case "object":
        break;
      default:
        throw not(value === undefined ? "undefined" : "a " + typeof value);
    }
    if (value === null) return null;
    if (inside.includes(value)) throw not("inside itself");
    const within = [...inside, value];
    if (Array.isArray(value)) return Array.from(value, (v, i) => data(v, at + "[" + i + "]", within));
    // An object of another frame's is plain too: nothing is above its
    // prototype.
    const proto = Object.getPrototypeOf(value);
    if (proto !== null && Object.getPrototypeOf(proto) !== null) throw not("an instance of " + (proto.constructor?.name || "a class"));
    const copy = Object.create(null);
    for (const key of Object.keys(value)) {
      const v = value[key];
      if (v !== undefined) copy[key] = data(v, at + "." + key, within);
    }
    return copy;
  };

  // What keys this page's posts, for the host to know one made again: a page
  // opened again from the browser's cache is another, of the same visitor.
  const page = Math.random().toString(36).slice(2);

  let send;
  if (window.Dang) {
    // In the page: take each input on the compiled runtime and render its
    // view. An event when nothing else is being taken is handled before
    // send returns. Timings go to window.dangStats, the last thousand
    // events'.
    const stats = (window.dangStats = { start: 0, ready: 0, updates: [] });
    const t0 = performance.now();
    let runtime = window.Dang.app;
    // The inputs waiting for the runtime, functions of it to the next one,
    // and whether it is taking one: what an input's own rendering and
    // commands bring (an answer, an event a change to the page fires) waits
    // here too.
    const queue = [];
    let busy = true;
    const take = (input, timed) => {
      queue.push([input, timed]);
      if (!busy) drain();
    };
    const drain = () => {
      busy = true;
      while (queue.length) {
        const [input, timed] = queue.shift();
        try {
          step(input, timed);
        } catch (err) {
          // The runtime is as it was, and takes the next, as on the server.
          reportError(err);
        }
      }
      busy = false;
    };
    const step = (input, timed) => {
      const t0 = performance.now();
      const next = input(runtime);
      const t1 = performance.now();
      const html = next.html;
      const commands = JSON.parse(next.commands);
      runtime = next;
      const t2 = performance.now();
      render(html);
      const t3 = performance.now();
      if (timed) {
        stats.updates.push({ fire: t1 - t0, html: t2 - t1, morph: t3 - t2 });
        if (stats.updates.length > 1000) stats.updates.shift();
      }
      perform(commands, answer, query);
    };
    const answer = (id, result) => take((r) => r.answer(id, result));
    // A query's request (Web's Query.request) posts to the host, which
    // sends it on with the import's credentials; the response answers it,
    // or, failing that, a GraphQL error saying why. A mutation's request
    // posts the same way, in one fetch that is never tried again: failing
    // to hear back answers it with an error, though it may have run. The
    // browser may post it again by itself, where a connection it used before
    // is cut: keyed by its command, it is still sent on once.
    const query = (cmd) => {
      const api = JSON.parse(cmd.args).api;
      const failed = (msg) => JSON.stringify({ data: null, errors: [{ message: "GraphQL request to " + api + " failed: " + msg }] });
      request("/graphql/" + encodeURIComponent(api) + "?post=" + page + "." + cmd.id, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: cmd.args,
      })
        .then(async (res) => (res.ok ? res.text() : failed(res.status + " " + (await res.text()).trim())))
        .catch((err) => failed(err && err.message !== undefined ? err.message : String(err)))
        .then((result) => answer(cmd.id, result));
    };
    send = (ev) => take((r) => r.fire(ev.version, ev.path, ev.type, ev.value, ev.checked, ev.key), true);
    render(runtime.html);
    stats.ready = performance.now();
    stats.start = stats.ready - t0;
    perform(JSON.parse(runtime.commands), answer, query);
    drain();
  } else {
    // On the server: inputs go one at a time, in order. A view is applied
    // only when no newer event is waiting: the server has seen everything
    // typed so far, so the last view is the page as it should be, and an
    // older one would undo keystrokes it hasn't seen.
    // Commands come with the page and with each view, in the JSON body
    // beside it; their answers queue up like events.
    const queue = [];
    let busy = false;
    let gone = false;
    const push = (route, body) => {
      queue.push([route, body]);
      if (!busy) pump();
    };
    send = (ev) => push("/event", ev);
    const answer = (id, result) => push("/answer", { id, result });
    // post posts body, returning the server's reply, or null if it is an
    // error. Where no reply comes, the connection cut, it posts the same
    // again until one does: the server does what it asks once, knowing a
    // queued post by its key and a query's by its command's id, so what was
    // handled already is only answered again.
    const post = async (route, body, key) => {
      const url = route + "?visitor=" + visitor + (key ? "&post=" + key : "");
      for (let wait = 100; !gone; wait = Math.min(2 * wait, 5000)) {
        try {
          const res = await request(url, {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify(body),
          });
          if (res.ok) return res.status === 204 ? {} : await res.json();
          const why = await res.text();
          // A proxy in between saying the server didn't reply isn't one.
          if (res.status >= 502 && res.status <= 504) throw new Error(res.status + " " + why);
          console.error(why);
          // The server forgot this page's runtime (it was idle too long, or
          // the server restarted): nothing more will reach it.
          if (res.status === 410) {
            gone = true;
            queue.length = queries.length = 0;
            expired();
          }
          return null;
        } catch (err) {
          console.warn(route + ": no reply, trying again:", err);
        }
        await new Promise((resolve) => setTimeout(resolve, wait));
      }
      return null;
    };
    let posts = 0;
    const pump = async () => {
      busy = true;
      // The last view, until it is rendered: also where the event it waited
      // for fails, and brings none. The commands on the page's elements
      // (focus), and those that say they wait for their view (Cmd.rendered),
      // that came meanwhile wait for it too, in order; the rest go ahead.
      let html = null;
      let held = [];
      while (queue.length) {
        const [route, body] = queue.shift();
        // Every post says which views the next events may be from. The server
        // keeps those, and the one it replies with, until the next post. They
        // are the view on the page, since a reply's is rendered only when no
        // event waits, and the one before it, if rendering fired an event
        // that waits still.
        const waiting = queue.filter(([route]) => route === "/event").map(([, ev]) => ev.version);
        const views = [...new Set([...waiting, version()])];
        const res = await post(route, { ...body, views }, page + "." + ++posts);
        let cmds = res ? res.commands : [];
        if (res) html = res.html;
        try {
          if (html !== null && !queue.some(([route]) => route === "/event")) {
            render(html);
            html = null;
          }
          if (html === null) {
            cmds = held.concat(cmds);
            held = [];
          } else {
            const waits = (cmd) => cmd.rendered || cmd.module === "dom";
            held.push(...cmds.filter(waits));
            cmds = cmds.filter((cmd) => !waits(cmd));
          }
          perform(cmds, answer, query);
        } catch (err) {
          console.error(err);
        }
      }
      busy = false;
    };
    // A query is sent from the server too, where the runtime is, and a
    // mutation: its id is posted beside the queue, which goes on meanwhile,
    // so the server handles later events while it waits. The reply says only
    // that the server is done with it. What its answer made, a view and
    // commands, comes with the queue's next response, so everything reaches
    // the page in the order the runtime made it: a sync asks for it when the
    // reply comes.
    //
    // A browser opens a few connections to one server (six, over HTTP/1.1):
    // some are left for the queue.
    const queries = [];
    let sending = 0;
    const query = (cmd) => {
      queries.push(cmd.id);
      sendQueries();
    };
    const sendQueries = () => {
      while (sending < 4 && queries.length) {
        sending++;
        post("/perform", { id: queries.shift() }).then(() => {
          sending--;
          // One sync waiting takes the answers of every query before it.
          if (!gone && queue.at(-1)?.[0] !== "/sync") push("/sync", {});
          sendQueries();
        });
      }
    };
    // expired says so atop the page, once, with a link starting over.
    const expired = () => {
      if (document.getElementById("dang-expired")) return;
      const note = document.createElement("div");
      note.id = "dang-expired";
      note.setAttribute("role", "alert");
      note.style.cssText =
        "position:fixed;top:0;left:0;right:0;z-index:2147483647;padding:.5em 1em;" +
        "background:#fff3cd;color:#664d03;border-bottom:1px solid #ffe69c;font:14px system-ui,sans-serif";
      note.textContent = "This page's session has expired. ";
      const reload = document.createElement("a");
      reload.href = location.href;
      reload.textContent = "Reload";
      note.appendChild(reload);
      document.body.appendChild(note);
    };
    perform(JSON.parse(app.dataset.commands || "[]"), answer, query);
  }

  // Morphing keeps the elements the page has, so focus, the caret and
  // scroll positions survive an update.
  //
  // Children none of which has a key (HTML's Element.key) are matched by their
  // place. Where any has, now or before, a child is matched with the page's of
  // the same tag and key, wherever that is; those without a key, with the
  // page's of the same tag without one, in order. So are those repeating a
  // key, among themselves: the first with the first. What nothing matches is
  // new, or goes, with all it holds: an element never becomes one of another
  // key.
  function morphChildren(from, to) {
    const old = [...from.childNodes];
    const now = [...to.childNodes];
    const keyed = [old, now].filter((nodes) => nodes.some((n) => keyOf(n) !== null));
    keyed.forEach(warnRepeated);
    if (!keyed.length || (old.length === now.length && now.every((n, i) => kind(n) === kind(old[i])))) {
      now.forEach((n, i) => (i < old.length ? morph(old[i], n) : from.appendChild(n)));
      old.slice(now.length).forEach((n) => n.remove());
      return;
    }
    const waiting = new Map();
    for (const n of old) {
      const same = waiting.get(kind(n));
      if (same) same.push(n);
      else waiting.set(kind(n), [n]);
    }
    const kept = now.map((n) => waiting.get(kind(n))?.shift() ?? null);
    for (const gone of waiting.values()) gone.forEach((n) => n.remove());
    kept.forEach((o, i) => o && morph(o, now[i]));

    // The child holding the focus stays where it is, and the others move
    // around it: taken from the page, even to be put back, it would lose it.
    let focused = document.activeElement;
    while (focused && focused.parentNode !== from) focused = focused.parentNode;
    const at = new Map(old.map((n, i) => [n, i]));
    const stays = longestRun(kept.map((o) => (o ? at.get(o) : -1)), focused ? kept.indexOf(focused) : -1);
    let next = null;
    for (let i = now.length - 1; i >= 0; i--) {
      const n = kept[i] ?? now[i];
      // moveBefore keeps what an element loses when it is taken from the page
      // (a frame's document, scroll positions), where the browser has it.
      if (kept[i] && !stays.has(i) && from.moveBefore) from.moveBefore(n, next);
      else if (!stays.has(i)) from.insertBefore(n, next);
      next = n;
    }
  }

  function keyOf(n) {
    return n.nodeType === Node.ELEMENT_NODE ? n.getAttribute("data-dang-key") : null;
  }

  // What a child is matched by: its tag, which has no space, and its key.
  function kind(n) {
    const key = keyOf(n);
    return key === null ? n.nodeName : n.nodeName + " " + key;
  }

  // Siblings of one key can't be told apart, so what one holds may pass to
  // another in any update of theirs, one that leaves the keys as they were
  // too: said once a page.
  function warnRepeated(nodes) {
    if (warned) return;
    const seen = new Set();
    for (const n of nodes) {
      if (keyOf(n) === null) continue;
      if (seen.has(kind(n))) {
        warned = true;
        console.warn("several sibling <" + n.nodeName.toLowerCase() + "> have the key " + JSON.stringify(keyOf(n)) + ": they are told apart by their order only");
        return;
      }
      seen.add(kind(n));
    }
  }

  // The positions of a longest increasing run of order, leaving out the -1s,
  // that goes through position pin, unless that is -1.
  function longestRun(order, pin) {
    const ends = []; // Where the best run of each length ends.
    const before = [];
    order.forEach((v, i) => {
      if (v < 0 || (pin >= 0 && (i < pin ? v > order[pin] : v < order[pin]))) return;
      let lo = 0;
      for (let hi = ends.length; lo < hi; ) {
        const mid = (lo + hi) >> 1;
        if (order[ends[mid]] < v) lo = mid + 1;
        else hi = mid;
      }
      before[i] = ends[lo - 1];
      ends[lo] = i;
    });
    const run = new Set();
    for (let i = ends.at(-1); i !== undefined; i = before[i]) run.add(i);
    return run;
  }

  function morph(x, y) {
    if (x.nodeType !== y.nodeType || x.nodeName !== y.nodeName) {
      x.replaceWith(y);
      return;
    }
    if (x.nodeType === Node.TEXT_NODE) {
      if (x.nodeValue !== y.nodeValue) x.nodeValue = y.nodeValue;
      return;
    }
    if (x.nodeType !== Node.ELEMENT_NODE) return;
    for (const name of new Set([...x.attributes, ...y.attributes].map((a) => a.name))) {
      const value = y.getAttribute(name);
      if (delivery.includes(name)) deliveries.push([x, name, value]);
      else put(x, name, value);
    }
    // Attributes set what a field starts with; what it holds is a property.
    if (x.tagName === "INPUT") {
      if (x.type === "checkbox" || x.type === "radio") {
        x.checked = y.hasAttribute("checked");
      } else {
        const value = y.getAttribute("value") || "";
        if (x.value !== value) x.value = value;
      }
    } else if (x.tagName === "TEXTAREA") {
      if (x.value !== y.textContent) x.value = y.textContent;
    }
    morphChildren(x, y);
    // A select chooses among the options it has as each comes, goes or moves:
    // what the view chose is known once they are all there.
    // Where that is none, one that drops down has its first one that isn't
    // disabled, which WebKit doesn't always go back to by itself.
    if (x.tagName === "SELECT") {
      const options = [...x.options];
      for (const option of options) option.selected = option.hasAttribute("selected");
      if (!x.multiple && x.size < 2 && !options.some((option) => option.hasAttribute("selected"))) {
        const first = options.find((option) => !option.matches(":disabled"));
        if (first) first.selected = true;
      }
    }
  }
})();
