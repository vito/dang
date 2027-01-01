// The client side of a web app (pkg/web, dang serve): delivers DOM events
// to the visitor's runtime, and has the page show the view it comes to.
//
// The runtime is on the server unless the page carries the app compiled to
// JS (app.js, which defines window.Dang): then it runs here, and an event
// never leaves the page. A server answers with the view's HTML, which is
// morphed into the page. A runtime here has the view itself, which the page is
// compared with, and only what the parser would alter goes by way of HTML.
//
// Events, command answers and batches of source signals share one input
// queue. A step collects all its messages' commands before handing them to
// the page. Only commands that require a rendered view wait for one. Even
// an immediate answer (storage's, the clock's) takes its turn on the queue.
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
  // now. Rendering itself can fire events. A field being removed still has
  // the leaving view's path, but a new element can fire as soon as it is
  // connected, with the incoming view's path. Follow the element with the
  // handler, not the event target or where a script may have moved it.
  const incoming = new Set();
  let leaving = null;
  // Server views also carry their version independently of the root markup.
  let displayed = Number(app.dataset.initialVersion ?? 0);
  const version = () => leaving ?? Number(app.firstElementChild?.dataset.version ?? displayed);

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
        version: incoming.has(el) ? Number(showing) : version(),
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
  // The last said of an element holds. One that takes no events says so too, by no
  // name: an earlier comparison may have had it be another that does, or a script
  // have changed what it had. It is only looked at if there was either.
  let deliveries = [];
  const silence = (el) => deliveries.push([el, null, null]);
  // What a script that ran meanwhile changed of those, as it was, the last first:
  // where events go is the view's to say, of an element that is the same in it too.
  let astray = [];
  let warned = false; // Whether warnRepeated has.

  // rendering has change make the page's view the next one.
  const rendering = (change) => {
    leaving = version();
    try {
      change();
    } finally {
      catchUp();
      const unsure = repeated || astray.length > 0;
      for (const [el, name, value] of astray) put(el, name, value);
      for (const [el, name, value] of deliveries) {
        if (name !== null) put(el, name, value, true);
        else if (unsure) for (const name of ["data-on", "data-path"]) put(el, name, null);
      }
      astray = [];
      deliveries = [];
      leaving = null;
      catchUp();
      for (const n of left) if (away(n)) forget(n.parentNode);
      for (const kept of [placed, made, incoming, strays, taken, left]) kept.clear();
      [last, patching, again, repeated] = [null, [], false, false];
    }
  };

  // render renders a view as its HTML, whether sent by the server or
  // written here by lookThrough. Its root need not be an Element.
  const render = (html) => {
    const next = document.createElement("template");
    next.innerHTML = html;
    const nodes = [...next.content.childNodes];
    rendering(() => match(app, nodes, []));
  };

  // renderView renders the view of the runtime next as it has it, if html, what
  // lookThrough said of it, is null; else as that.
  const renderView = (next, html) => {
    catchUp();
    if (html !== null) return render(html);
    sharing = true;
    try {
      rendering(() => match(app, [seen(next.tree)], [""]));
    } finally {
      sharing = false;
    }
  };

  // put sets an attribute, or with null removes it.
  const put = (el, name, value, delivering = false) => {
    if (el.getAttribute(name) === value) return;
    // A retained element can fire inside setAttribute too. Once its path
    // changes, that path is the incoming view's, just as on a new element.
    if (delivering && name === "data-path" && value !== null) incoming.add(el);
    if (value === null) el.removeAttribute(name);
    else el.setAttribute(name, value);
    note(el, name.toLowerCase());
  };
  // say sets what a text says.
  const say = (n, text) => {
    n.nodeValue = text;
    note(n, null);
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
      case "storage.save":
      case "dom.focus": {
        let reply;
        try {
          if (cmd.name === "load") {
            reply = { value: storage().getItem(args.key) };
          } else {
            if (cmd.name === "save") storage().setItem(args.key, args.value);
            else {
              const target = document.querySelector(args.selector);
              if (!target) throw new DOMException("No matching focus target", "NotFoundError");
              target.focus();
              if (document.activeElement !== target) throw new Error("Could not focus target");
            }
            reply = { value: true };
          }
        } catch (err) {
          reply = { error: reason(err) };
        }
        answer(cmd.id, JSON.stringify(reply));
        break;
      }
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

  // Commands and source readers call exports of JavaScript that a library
  // ships. commands.js defines window.dangCommands before this script runs.
  // It holds each module by name ("js:...") as a function running it once
  // on first use and returning its exports. Look up only the table's own
  // properties: neither can name code the app's build didn't find.
  //
  // For a command the export gets args. A return or fulfilled promise
  // answers as {value}; a throw or rejected promise answers as
  // {error: {name, message}}, as does an answer that isn't data, or a command
  // with no handler. One nothing answers (silent) says so here instead. It
  // answers once, whatever a thenable does, and a promise holds nothing up.
  const handlers = window.dangCommands;
  const own = (o, name) => (o != null && Object.prototype.hasOwnProperty.call(o, name) ? o[name] : undefined);
  const handlerFor = (module, name) => {
    const handler = own(own(handlers, module)?.(), name);
    if (typeof handler !== "function") throw new Error("this page has no function " + name + " of " + module);
    return handler;
  };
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
      const out = handlerFor(cmd.module, cmd.name)(args);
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

  // ── a view as it is ────────────────────────────────────────────────────
  // In the page a view needn't be HTML first: it is compared with the page
  // element by element, as the runtime has it. But the page has to be what the
  // parser would have made of its HTML, as it is where the server sends that. So
  // an element is taken as it is only where the parser would leave it as it is,
  // by these rules. What they say nothing of (raw markup, an app's own View, an
  // svg, a p in a p) is written as HTML and parsed, by itself where it can be.
  //
  // What an element is in bars others from being in it, however deep: a p
  // would end the one it is in. A rule's bars are what the element can't be in,
  // opens what it bars, and shuts what may be in it again, whatever it is in.
  const [P, A, BUTTON, FORM, LI, DD] = [1, 2, 4, 8, 16, 32];
  const ITEMS = LI | DD;
  const ruled = (tag, more) => ({ tag, name: tag.toUpperCase(), bars: 0, opens: 0, shuts: 0, void: false, raw: false, text: false, strict: false, own: false, heading: false, within: null, ...more });
  const rules = new Map();
  const rule = (tags, bars = 0, opens = 0, shuts = 0, more = {}) => {
    for (const tag of tags.split(" ")) rules.set(tag, ruled(tag, { bars, opens, shuts, ...more }));
  };
  rule("span label abbr cite dfn kbd q sub sup var samp mark time output progress meter data bdi bdo ins del map canvas audio video picture legend datalist slot");
  rule("b big code em font i s small strike strong tt u");
  rule("a", A, A);
  rule("button", BUTTON, BUTTON, P | ITEMS);
  rule("address div dialog search", P);
  rule("p", P, P);
  rule("article aside blockquote center details dl fieldset figcaption figure footer header hgroup main menu nav ol section summary ul", P, 0, ITEMS);
  rule("h1 h2 h3 h4 h5 h6", P, 0, ITEMS, { heading: true });
  rule("form", P | FORM, FORM, ITEMS);
  rule("li", P | LI, LI, DD);
  rule("dd dt", P | DD, DD, LI);
  // It drops a newline it starts with: what is parsed in one is with it.
  rule("pre", P, 0, ITEMS, { own: true });
  rule("area br embed img input link meta source track wbr", 0, 0, 0, { void: true });
  rule("hr", P, 0, 0, { void: true });
  rule("textarea", 0, 0, 0, { text: true });
  rule("style", 0, 0, 0, { text: true, raw: true });
  // These hold only what is for them (within); the parser puts all else, text
  // too, elsewhere.
  rule("table", P, 0, 0, { strict: true });
  rule("thead tbody tfoot", 0, 0, 0, { strict: true, within: ["table"] });
  rule("tr", 0, 0, 0, { strict: true, within: ["thead", "tbody", "tfoot"] });
  rule("td th", 0, 0, A | BUTTON | ITEMS, { within: ["tr"] });
  rule("caption", 0, 0, A | BUTTON | ITEMS, { within: ["table"] });
  rule("colgroup", 0, 0, 0, { strict: true, within: ["table"] });
  rule("col", 0, 0, 0, { void: true, within: ["colgroup"] });
  rule("select", 0, 0, 0, { strict: true });
  rule("optgroup", 0, 0, 0, { strict: true, within: ["select"] });
  rule("option", 0, 0, 0, { text: true, within: ["select", "optgroup", "datalist"] });
  const top = ruled("");

  // remember has map hold what made says of key, asked once while it is held:
  // what a page asks of has no end, so the map does.
  const remember = (map, key, made) => {
    let is = map.get(key);
    if (is === undefined) {
      is = made(key);
      if (map.size >= 1000) map.clear();
      map.set(key, is);
    }
    return is;
  };

  // The rule of tag, an element of a page's own too: undefined if it has none.
  const customs = new Map();
  const ruleOf = (tag) => rules.get(tag) ?? (/^[a-z][a-z0-9]*(-[a-z0-9]+)+$/.test(tag) ? remember(customs, tag, ruled) : undefined);

  // What a view is, by its class: the library's own Element, Text or Raw, which
  // the compiled app says (Dang.$rt.views), or an app's, whatever its name and
  // fields, which says what its HTML is.
  const [ELEMENT, TEXT, RAW, OWN] = [1, 2, 3, 4];
  const library = window.Dang?.$rt?.views ?? {};
  const sortOf = (v) => {
    const C = v.$class;
    return C === library.Element ? ELEMENT : C === library.Text ? TEXT : C === library.Raw ? RAW : OWN;
  };
  // The innermost embedding at this place, if any. Its view is what the page
  // shows. It also supplies markup for custom views below it: render must see
  // the child's message type, not the parent's or the type at construction.
  const embedding = (v) => {
    let child = null;
    while (library.Embedded !== undefined && v.$class === library.Embedded && v.inside !== null) {
      child = v.inside;
      v = child.view;
    }
    return child;
  };
  const seen = (v) => embedding(v)?.view ?? v;

  // Whether an attribute can be set as the parser would by name: not those that
  // only it can (is), or that the client's own would be mistaken for.
  const names = new Map();
  const settable = (name) =>
    remember(names, name, () => /^[a-z_][\w.:-]*$/i.test(name) && !/^(is|data-on|data-path|data-version|data-dang-key)$/i.test(name));
  // Whether a later attribute has the name of the ith: the last one holds.
  const overridden = (attrs, i) => {
    const { name } = attrs[i];
    for (let j = i + 1; j < attrs.length; j++) {
      const other = attrs[j].name;
      if (other === name || (other.length === name.length && other.toLowerCase() === name.toLowerCase())) return true;
    }
    return false;
  };

  // Text as the parser reads it: one newline however it is written, and no NUL.
  const unclean = /[\r\0]/;
  const clean = (s, nul = "\ufffd") => (unclean.test(s) ? s.replace(/\r\n?/g, "\n").replaceAll("\0", nul) : s);
  const childPath = (path, i) => (path === "" ? String(i) : path + "." + i);
  const tokens = (on) => on.map((h) => (h.key == null ? h.event : h.event + ":" + (h.key === " " ? "Space" : h.key))).join(" ");

  // lookThrough looks through the view of the runtime next, before the page's
  // becomes it. It gives null if the view can be compared as it is, having parsed
  // what is to be of it; if it can't, all of its HTML. A view that can't be
  // written raises, which leaves the page and its runtime as they were.
  let showing = ""; // The view's version.
  let chain = []; // The tags of the elements that hold the one looked at.
  let mixed = new Map(); // The children of those that hold something parsed, by view and path.
  let parsed = new Map(); // What was parsed, by what holds it and its HTML,
  let before = new Map(); // and what the view before this one had of that.
  let odd = new Set(); // The paths of the elements whose plan can't be used.
  let said = new Map(); // The HTML of an app's own views, by path: each is asked once.
  let looked = new Map(); // What lookAt said of each element, by path.

  // A builder hit only gives us a view. Separately remember where we could
  // take it as it was, and (in patch) which node actually came to show it.
  // Neither a different parser context nor an equal-looking tree will do.
  const memo = window.Dang?.$rt?.memo?.();
  let cuts = new Map(), previousCuts;
  let unsafe = 0; // Anything that needs a visit even in the very same view.
  let revision = 0; // Changes the page made, not the renderer (see heed).
  const lookThrough = (next) => {
    if (memo) {
      previousCuts = cuts;
      cuts = new Map();
    }
    showing = String(next.version);
    [chain, mixed, before, parsed, odd, said, looked] = [[], new Map(), parsed, new Map(), new Set(), new Map(), new Map()];
    const whole = fits(next.tree, top, "", 0, next);
    if (!whole) cuts.clear();
    before.clear();
    looked.clear();
    return whole ? null : written(next.tree, "", next);
  };

  // Whether v, in an element of the rule parent, is an element that can be taken as
  // it is, with all it holds.
  const fits = (v, parent, path, barred, owner) => {
    const child = embedding(v);
    const tree = child?.view ?? v;
    return sortOf(tree) === ELEMENT && lookAt(tree, parent, path, barred, child ?? owner) === FITS;
  };

  // lookAt looks at element v, in one of the rule parent, inside what bars barred,
  // and through all it holds: by its plan, or else as any other. It says what look
  // does. A plan looks through the lists it was given before it is known to be of
  // use, and if it isn't they are again, as what the element holds. So what came
  // of each element is kept: looked through twice in each that holds it, one ten
  // deep would be a thousand times.
  const lookAt = (v, parent, path, barred, owner) => {
    const was = looked.get(path);
    if (was !== undefined && was.v === v && was.parent === parent && was.barred === barred) {
      unsafe++; // A second look couldn't account for its descendants.
      return was.tried;
    }
    // The root always needs this version's delivery attributes.
    const keep = memo && path && memo.has(v);
    const old = keep && previousCuts.get(path);
    if (old?.v === v && old.parent === parent && old.barred === barred && old.depth === chain.length) {
      memo.counts.fitSkips++;
      cuts.set(path, { v, parent, barred, depth: chain.length, reused: true });
      return FITS;
    }
    const start = unsafe, parsedAt = parses;
    let tried = FITS;
    if (!planned(v, parent, path, barred, owner)) {
      // Plans never make fields. Their values can change without a mutation
      // record. Custom elements and plans needing a fallback get a visit too.
      if (memo && (v.$plan || v.tag === "input" || v.tag === "textarea" || v.tag === "select" || v.tag.includes("-"))) unsafe++;
      const r = fit(v, parent, barred);
      tried = r === null ? 0 : look(v, r, path, barred, owner);
    }
    if (keep && tried === FITS && start === unsafe && parsedAt === parses) {
      cuts.set(path, { v, parent, barred, depth: chain.length });
    }
    looked.set(path, { v, parent, barred, tried });
    return tried;
  };

  // The rule of element v, if it is one the parser leaves as it is in one of
  // the rule parent, inside what bars barred; else null.
  const fit = (v, parent, barred) => {
    const r = ruleOf(v.tag);
    if (r === undefined || r.bars & barred || r.void !== v.void || r.raw !== v.rawText) return null;
    if (r.within === null ? parent.strict : !r.within.includes(parent.tag)) return null;
    if (r.heading && parent.heading) return null;
    if (v.key !== null && unclean.test(v.key)) return null;
    for (const a of v.attrs) if (!settable(a.name)) return null;
    return r;
  };

  // look looks through what v, of rule r, holds. FITS if all of it can be
  // taken as it is, or was parsed; else v has to be parsed with it, and it gives
  // how often parsing a part was in vain: past twice, all of the view is.
  // Nothing closes what is left open somewhere deep, and each try is longer.
  const [FITS, ENOUGH] = [-1, 2];
  const look = (v, r, path, barred, owner) => {
    const { children } = v;
    if (r.void) return children.length ? 0 : FITS;
    if (chain.length > 400) return ENOUGH; // Parsers stop nesting, past 500.
    const inside = (barred & ~r.shuts) | r.opens;
    let nodes = null;
    chain.push(v.tag);
    try {
      for (let i = 0; i < children.length; i++) {
        const child = embedding(children[i]);
        const c = child?.view ?? children[i];
        const sort = sortOf(c);
        if (sort === TEXT) {
          if (r.strict && c.value !== "") return 0;
          if (r.raw && c.value.includes("<")) return 0;
          if (r.text && c.value.includes("\0")) return 0; // Firefox drops a newline after it.
          continue;
        }
        if (r.text) return 0;
        const at = childPath(path, i);
        const tried = sort === ELEMENT ? lookAt(c, r, at, inside, child ?? owner) : 0;
        if (tried === FITS) continue;
        if (tried >= ENOUGH || r.strict || r.own) return tried;
        const got = parse(c, sort, at, child ?? owner);
        if (typeof got === "number") return tried + got;
        (nodes ??= new Map()).set(i, got);
      }
    } finally {
      chain.pop();
    }
    if (nodes !== null) {
      const list = listed(v, path, nodes);
      if (list === null) return 0;
      if (!mixed.has(children)) mixed.set(children, new Map());
      mixed.get(children).set(path, list);
    }
    return FITS;
  };

  // parse gives the nodes the parser makes of v where it is, in chain: a number
  // if that isn't all it does. An element that comes after v, and one after each
  // that v is in once that is closed, are where they should be unless something
  // was left open, or closed, or hides what comes after; and a form at the
  // end is there unless one was left open, which the parser remembers apart.
  let parses = 0; // How many times parse was called.
  const parse = (v, sort, path, owner) => {
    parses++;
    const html = written(v, path, owner);
    const key = chain.join(" ") + "\n" + html;
    const got = parsed.get(key) ?? before.get(key) ?? parseIn(html, sort);
    parsed.set(key, got);
    return got;
  };
  const parseIn = (html, sort) => {
    // What it ends in may go on in what comes next: "&am", or half a tag.
    if (sort !== ELEMENT && /(&[^\s;<]*|<[^>]*|\r)$/.test(html)) return 1;
    const t = document.createElement("template");
    const mark = "<x-end></x-end>";
    const strict = (tag) => tag !== undefined && ruleOf(tag).strict;
    const close = (tag, i) => "</" + tag + ">" + (strict(chain[i - 1]) ? "" : mark);
    // Chromium is slow to parse one: only where it says something.
    const form = /form/i.test(html);
    t.innerHTML = chain.map((tag) => "<" + tag + ">").join("") + html + mark + chain.map(close).reverse().join("") + (form ? "<form x-end>" : "");
    const marks = (n) => n?.localName === "x-end" && n.firstChild === null;
    let parent = t.content;
    let after = form ? parent.lastChild : null;
    if (form && !(after?.localName === "form" && after.hasAttribute("x-end"))) return 1;
    for (const [i, tag] of chain.entries()) {
      const n = parent.firstChild;
      if (n?.localName !== tag) return 1;
      if (strict(chain[i - 1]) ? n.nextSibling !== null : !marks(n.nextSibling) || n.nextSibling.nextSibling !== after) return 1;
      parent = n;
      after = null;
    }
    const end = parent.lastChild;
    if (!marks(end)) return 1;
    // A script the parser made here never runs, but a copy of an svg's would.
    if (parent.querySelector("svg script")) return ENOUGH;
    const nodes = [];
    for (let n = parent.firstChild; n !== end; n = n.nextSibling) nodes.push(n);
    if (!parent.querySelector("input, textarea, select, [data-dang-key]")) for (const n of nodes) plainly.add(n);
    return nodes;
  };
  // The parsed nodes with no field or key in them: one that is equal to the
  // page's leaves nothing to do.
  const plainly = new WeakSet();

  // The attributes v has in the page, by name, however that is written: how it
  // is, and its value, null if it is a name alone. The last of a name holds.
  const attributesOf = (v, path) => {
    const all = new Map();
    const add = (name, value) => all.set(name.toLowerCase(), [name, value]);
    for (const a of v.attrs) add(a.name, a.value);
    if (path === "") add("data-version", showing);
    if (v.on.length) {
      add("data-on", tokens(v.on));
      add("data-path", path);
    }
    if (v.key !== null) add("data-dang-key", v.key);
    return all;
  };

  // written is v as HTML, as the runtime's html writes it (Web's liveHtml), or
  // raises what that does. It is for a part of the view, and asks an app's own
  // View once, however often what holds it has to be parsed.
  const escaped = (s) => s.replaceAll("&", "&amp;").replaceAll("<", "&lt;").replaceAll(">", "&gt;");
  const written = (v, path, owner) => {
    const child = embedding(v);
    if (child) return written(child.view, path, child);
    const sort = sortOf(v);
    if (sort === TEXT) return escaped(v.value);
    if (sort === RAW) return v.markup;
    if (sort === OWN) {
      if (!said.has(path)) said.set(path, owner.markup(v));
      return said.get(path);
    }
    const { tag, children } = v;
    const inside = v.rawText ? children.map((c) => (sortOf(c) === TEXT ? c.value : c.markup ?? null)) : children.map((c, i) => written(c, childPath(path, i), owner));
    const refused =
      v.attrs.some((a) => !/^[^\s"'>/=\x00-\x1f\x7f]+$/.test(a.name)) ||
      (v.void && children.length) ||
      (v.rawText && (children.some((c) => ![TEXT, RAW].includes(sortOf(c))) || inside.join("").toLowerCase().includes("</" + tag)));
    if (refused) {
      // The library says why, of the element alone: what it holds was asked.
      const alone = v.$clone();
      if (!v.void && !v.rawText) alone.children = [];
      owner.markup(alone);
      throw new Error("<" + tag + "> can't be written as HTML");
    }
    const attrs = [...attributesOf(v, path).values()].map(([name, value]) => (value === null ? " " + name : ` ${name}="${escaped(value).replaceAll('"', "&quot;")}"`));
    return "<" + tag + attrs.join("") + ">" + (v.void ? "" : inside.join("") + "</" + tag + ">");
  };

  // What v holds as the parser has it, in now: strings, its texts joined where
  // nothing is between them; elements, their paths in at; and, where nodes has
  // any for a child, by its place, those. null if they can't be joined.
  const listed = (v, path, nodes) => {
    const now = [];
    const at = [];
    const { children } = v;
    const only = v.tag === "textarea" || v.tag === "style";
    let run = "";
    const flush = () => {
      if (run === "") return;
      run = clean(run, only ? "\ufffd" : "");
      if ((v.tag === "textarea" || v.tag === "pre") && now.length === 0 && run[0] === "\n") run = run.slice(1);
      if (run !== "") join(run);
      run = "";
    };
    const join = (s) => {
      if (typeof now.at(-1) === "string") now[now.length - 1] += s;
      else {
        now.push(s);
        at.push("");
      }
    };
    for (let i = 0; i < children.length; i++) {
      const c = seen(children[i]);
      const got = nodes?.get(i);
      if (got) {
        // Its newline would be one with what comes next.
        if (run.endsWith("\r")) return null;
        flush();
        for (const n of got) {
          if (n.nodeType === Node.TEXT_NODE) join(n.nodeValue);
          else {
            now.push(n);
            at.push("");
          }
        }
      } else if (sortOf(c) === TEXT) run += c.value;
      else {
        flush();
        now.push(c);
        at.push(childPath(path, i));
      }
    }
    flush();
    return { now, at };
  };
  const nothing = { now: [], at: [] };
  const listOf = (v, path) => {
    const { children } = v;
    if (children.length === 0) return nothing;
    // Most have one text.
    if (children.length === 1 && sortOf(children[0]) === TEXT && !unclean.test(children[0].value) && v.tag !== "textarea" && v.tag !== "pre") {
      return children[0].value === "" ? nothing : { now: [children[0].value], at: nothing.at };
    }
    return (mixed.size ? mixed.get(children)?.get(path) : undefined) ?? listed(v, path, null);
  };

  // ── what the page shows ────────────────────────────────────────────────
  // What the client wrote since heed was last called, in order: a node, then the
  // attribute's name, null for a text, or CHILDREN, with the child that went and the
  // one that came, if any: a script may have others come and go there meanwhile.
  // PERHAPS is for one taken from elsewhere than the app, where a script had put it:
  // the browser only tells of that if it is of what was the app's until just now.
  const CHILDREN = Symbol("children");
  const PERHAPS = Symbol("perhaps");
  const wrote = [];
  const note = (n, name, went = null, came = null) => wrote.push([n, name, went, came]);
  let last = null; // The last of that, [node, name], heeded in this rendering.

  // An element of the page that a plan made (see below) says what it shows, for
  // the next view to be compared with that rather than with the element: it is
  // as it was left unless something changed it since, which the browser tells: a
  // visitor opening a details, a script, or the client itself. It is then
  // forgotten, and compared once as any other is. While the client is at it, it
  // is BUSY: so that a change meanwhile isn't lost on it either.
  //
  // The browser doesn't tell of what a field holds, and no plan is of a field.
  const SHOWN = Symbol("shown");
  const BUSY = {};
  const shows = (x, v) => {
    x[SHOWN] = v;
    v.$whole = null; // The plan is all there is to keep.
  };
  // What comes into the page by another's hand may have been changed out of it,
  // where the browser tells of nothing, so all it holds is forgotten. What the
  // client put there itself, while rendering, is in placed.
  const placed = new Set();
  const place = (n) => (placed.add(n), n);
  // Those of them that are new, and what of the view each was made of.
  const made = new Map();
  const add = (n, path) => {
    const x = place(fresh(n, path));
    made.set(x, n);
    return x;
  };
  // These put a child into to, wherever it was, take one away, and have another in
  // its place. Each notes what the child was in.
  const noteFrom = (was, n, came) => was !== null && note(was, app.contains(was) ? CHILDREN : PERHAPS, n, came);
  const move = (to, n, next, insert = "insertBefore") => {
    const was = n.parentNode;
    to[insert](n, next);
    noteFrom(was, n);
    note(to, CHILDREN, null, n);
  };
  const take = (n) => {
    const was = n.parentNode;
    if (strays.has(n)) strays.get(n).dropped = true;
    n.remove();
    noteFrom(was, n);
  };
  const swap = (x, n) => {
    const was = x.parentNode;
    x.replaceWith(n);
    noteFrom(was, x, n);
  };
  const forgetAll = (n) => {
    n[SHOWN] = undefined;
    for (let c = n.firstChild; c !== null; c = c.nextSibling) forgetAll(c);
  };
  // What says what n shows, as it or as a part of it, is forgotten.
  const forget = (n) => {
    while (n !== null && n[SHOWN] === undefined) n = n.parentNode;
    if (n !== null) n[SHOWN] = undefined;
  };

  // heed takes in the records of what changed on the page. Those that are, one for
  // one and in order, of what was noted are the client's. A script that runs
  // meanwhile (an element of a page's own hears of an attribute at once) may have
  // written the same: there is then a record more than was written, of that node and
  // name, or child, and whichever is left over has it forgotten. If something
  // written has no record, none is taken for the client's. What had children come
  // or go is forgotten whoever did that.
  const heed = (records) => {
    let i = 0;
    let others = [];
    let missed = [];
    let gone = null;
    for (const r of records) {
      const name = r.type === "attributes" ? r.attributeName.toLowerCase() : r.type === "characterData" ? null : CHILDREN;
      // The client has one go, and one come, at a time.
      const [went, came] = [r.removedNodes, r.addedNodes].map((all) => (all.length > 1 ? undefined : all[0] ?? null));
      const is = (w) => w !== undefined && w[0] === r.target && (w[1] === PERHAPS ? CHILDREN : w[1]) === name && w[2] === went && w[3] === came;
      let j = i;
      while (wrote[j]?.[1] === PERHAPS && !is(wrote[j])) j++;
      const ours = is(wrote[j]);
      if (ours) i = j;
      if (name === CHILDREN && leaving !== null) stray(r, ours);
      if (ours) {
        last = [r.target, name];
        i++;
      } else if (leaving !== null && delivery.includes(name)) astray.unshift([r.target, name, r.oldValue]);
      else if (patching.length && ahead(r, name, (gone ??= new Set(records.flatMap((r) => [...r.removedNodes]))))) missed.push(r);
      if (!ours) revision++;
      if (!ours || name === CHILDREN) others.push(r);
    }
    while (wrote[i]?.[1] === PERHAPS) i++;
    if (i < wrote.length) {
      revision++;
      others = missed = records;
    }
    wrote.length = 0;
    if (patching.length) for (const { target } of missed) miss(target);
    for (const { target, addedNodes } of others) {
      for (const n of addedNodes) if (!placed.has(n)) forgetAll(n);
      forget(target);
    }
  };
  const watching = new MutationObserver(heed);
  if (window.Dang) watching.observe(app, { subtree: true, childList: true, attributes: true, attributeOldValue: true, characterData: true });
  const catchUp = () => heed(watching.takeRecords());

  // A script that runs as the client writes (an element of a page's own hears of an
  // attribute at once) may change what comes after that on the page. Comparing the
  // page with a view goes through it in order, and has that right in the same view.
  // A plan goes only to what differs from the view before, so it would leave it for
  // the next, which may never come. So the elements being patched are kept, each in
  // the one before it: the innermost that such a change is in, if its plan is what
  // it is patched by, is compared too once that is done.
  //
  // What comes before stays until the next view, however the page comes to this
  // one. So do an attribute that a script adds to the element that was written, and
  // what it has the one written say instead.
  let patching = []; // [{x, planned, missed}]
  let again = false; // Whether one is being compared for that: so is all it holds.
  let repeated = false; // Whether one was, in this rendering.
  // Whether record r, of name, is of what comes after that which was last written;
  // gone is all that was taken from its place meanwhile.
  const ahead = (r, name, gone) => {
    if (last === null) return true;
    const [n, was] = last;
    // The children that one came or went among are gone through after that, but for
    // those with keys, which are before any is put in its place: what an element that
    // comes among them does to the others stays until the next view.
    if (was === CHILDREN && n.contains(r.target)) return false;
    // Nor is the one written put back for having gone elsewhere.
    for (const moved of [...r.removedNodes, ...r.addedNodes]) if (moved.contains(n)) return false;
    if (r.target === n && r.type === "attributes") return name !== was && r.oldValue !== null;
    // No order is known of what is out of the page by now, nor what it was of two
    // once either was taken from where it was.
    const [a, b] = [n, r.target].map((n) => {
      const within = [];
      if (gone.size) for (; n !== null; n = n.parentNode) if (gone.has(n)) within.push(n);
      return within;
    });
    if (a.length !== b.length || a.some((n, i) => n !== b[i])) return true;
    return r.target === n || (n.compareDocumentPosition(r.target) & (Node.DOCUMENT_POSITION_FOLLOWING | Node.DOCUMENT_POSITION_DISCONNECTED)) !== 0;
  };
  // The innermost that holds target, which is in what a script took as it was before.
  const miss = (target) => {
    const homes = homesOf(target);
    const holds = patching.findLast(({ x }) => homes.has(x)) ?? patching.findLast(({ x }) => x.contains(target));
    if (holds?.planned) holds.missed = true;
  };
  // What n was in before a script took any from its place, and n. That may come back to
  // one of them, where some have been put back since and some not: it ends there.
  const homesOf = (n) => {
    const homes = new Set();
    for (; n !== null && !homes.has(n); n = strays.get(n)?.parent ?? n.parentNode) homes.add(n);
    return homes;
  };

  // What a script took from its place in this rendering, and that place: what it was
  // in, and between what. What the client has put somewhere since is no stray.
  //
  // An element that is compared after that has its own put back, the same ones: made
  // anew, one that took itself away would hear of all it is given, and do so again.
  // What came into it from elsewhere isn't its to take out of the page, nor to have
  // as another: it is left for what that was in. If that was gone through by then, or
  // is being, it may be without it, or have a second: the innermost element of a view
  // that it is in is then compared once more (see patch). If nothing of the view is
  // to have it, it is there until the next.
  //
  // What an element of a page's own has in its shadow root is its own, and isn't looked
  // at. But one of the view's that a script puts there is had back from there too.
  const strays = new Map();
  const taken = new Map(); // The places, by what they are in.
  const left = new Set(); // Those that are elsewhere in the app.
  const away = (n) => strays.has(n) && strays.get(n).parent !== n.parentNode;
  // Whether n was in x, or in what isn't in the page any more: but for what was put in
  // in this view, which isn't gone through again and so has nothing back.
  const belongs = (n, x) => {
    const homes = homesOf(strays.get(n).parent);
    for (const p of homes) if (made.has(p)) return false;
    return homes.has(x) || (!homes.has(app) && [...homes].pop().parentNode === null);
  };
  const stray = ({ target, addedNodes, removedNodes, previousSibling, nextSibling }, ours) => {
    if (ours) {
      addedNodes.forEach((n) => strays.delete(n));
      removedNodes.forEach((n) => strays.get(n)?.parent === target && strays.delete(n));
      return;
    }
    removedNodes.forEach((n, i) => {
      if (strays.has(n)) return;
      const place = { n, parent: target, before: previousSibling, after: removedNodes[i + 1] ?? nextSibling };
      strays.set(n, place);
      if (!taken.has(target)) taken.set(target, []);
      taken.get(target).push(place);
    });
    addedNodes.forEach((n) => strays.has(n) && left.add(n));
  };
  // The children of from, as they were but for that: the last taken goes back first.
  const unstrayed = (from, children) => {
    const own = children.filter((n) => !strays.has(n));
    for (const place of [...(taken.get(from) ?? [])].reverse()) {
      const { n, before, after } = place;
      if (strays.get(n) !== place || n.contains(from)) continue;
      const i = own.indexOf(after);
      own.splice(i < 0 ? own.indexOf(before) + 1 : i, 0, n);
    }
    return own;
  };

  // ── plans ──────────────────────────────────────────────────────────────
  // An element that a plan makes (pkg/dang/jsgen_html.go) has the values it was
  // passed, $slots, and its $plan, which says what each is. Where the page shows
  // one of the same plan, only what differs needs a look: all else about the
  // element is read as any other's is, which makes it.
  //
  // parts are [kind, at, slot, name]: at are the steps leading to the element
  // or text from the plan's own, in the view as in the page, and the kind is
  //   attr     a string, or null: the attribute of that name
  //   attrs    any other attribute, or some, by a map: the element's are read,
  //            unless all that changed are values of a map (see entriesOf)
  //   message  what a handler sends, or null for none
  //   text     all that the element holds, or null; part  one of its children
  //   list     its children
  //   among    lists of elements among the children that the plan makes: slot has
  //            [step, slot] for each, and name those of the children with a key
  // A step is a child's index, or [index, slot...] with as many more before it as
  // are in the lists in those slots.
  const index = (step, slots) => {
    if (typeof step === "number") return step;
    let i = step[0];
    for (let j = 1; j < step.length; j++) i += slots[step[j]].length;
    return i;
  };
  const under = (path, at, slots) => at.reduce((path, step) => childPath(path, index(step, slots)), path);
  const childOf = (v, at, slots = v.$slots) => at.reduce((c, step) => c.children[index(step, slots)], v);
  const nodeOf = (x, at, slots) => at.reduce((x, step) => x?.childNodes[index(step, slots)], x);

  // The entries of the map now that aren't as they were in then, [place, value]
  // each; null if they aren't two maps of the same keys, in the same order: names
  // may come to one attribute's, the last's.
  const changed = (then, now) => {
    if (!(then instanceof Map && now instanceof Map) || then.size !== now.size) return null;
    const out = [];
    const was = then.entries();
    let i = 0;
    for (const [key, value] of now) {
      const [k, v] = was.next().value;
      if (k !== key) return null;
      if (v !== value) out.push([i, value]);
      i++;
    }
    return out;
  };

  // The attributes that the entries of the map in slot i of v are of the element
  // at, in their order: none if two of the element's have one name, and null if
  // one can't be set as the parser would. How the library writes a map is its own
  // to say: it is asked once for each list of keys a plan is given, by making the
  // element with a mark for each value, and looking where the marks are. No other
  // parameter writes an attribute of a map's (gen.dang sees to that).
  const entriesOf = (v, at, i) => {
    const keys = [...v.$slots[i].keys()];
    return remember((v.$plan.entries ??= new Map()), i + JSON.stringify(keys), () => {
      const slots = [...v.$slots];
      slots[i] = new Map(keys.map((key, j) => [key, "\0" + j]));
      const { attrs } = childOf(v.$plan.make(slots), at, slots);
      const marked = keys.map((_, j) => attrs.filter((a) => a.value === "\0" + j));
      if (!marked.every((own) => own.length === 1 && settable(own[0].name))) return null;
      const names = marked.map(([a]) => a.name);
      const alone = (name) => attrs.filter((a) => a.name.toLowerCase() === name.toLowerCase()).length === 1;
      return names.every(alone) ? names : [];
    });
  };

  // What the parser's rules say of the elements v's plan makes in one of the rule
  // parent, inside what bars barred, by the rules above, of one with nothing in
  // it: null if they aren't left as they are. For each list, which elements it
  // is in, the last one's rule and what is barred there.
  const contextOf = (v, parent, barred, owner) =>
    remember((v.$plan.contexts ??= new Map()), parent.tag + " " + barred, () => {
      const { parts, make } = v.$plan;
      const slots = [...v.$slots];
      for (const [kind, , i] of parts) {
        if (kind === "list") slots[i] = [];
        else if (kind === "among") for (const [, j] of i) slots[j] = [];
        else if (kind !== "attrs" && kind !== "message") slots[i] = "x";
      }
      const bare = make(slots);
      const r = fit(bare, parent, barred);
      const had = parses;
      // At no path of the view's, for what was said of those to stay.
      if (r === null || look(bare, r, "bare", barred, owner) !== FITS || parses !== had) return null;
      const lists = new Map();
      for (const [kind, at] of parts) {
        if (kind !== "list" && kind !== "among") continue;
        const list = { tags: [], rule: r, barred };
        at.reduce((n, step) => {
          const c = n.children[index(step, slots)];
          list.tags.push(n.tag);
          list.barred = (list.barred & ~list.rule.shuts) | list.rule.opens;
          list.rule = ruleOf(c.tag);
          return c;
        }, bare);
        lists.set(at, list);
      }
      return lists;
    });

  // Whether v is one, whose values are all as its plan can take them: else it is
  // looked through, and compared, as any other.
  const planned = (v, parent, path, barred, owner) => {
    if (v.$plan === undefined) return false;
    const lists = unclean.test(v.key ?? "") ? null : contextOf(v, parent, barred, owner);
    const takes = ([kind, at, i]) => {
      const now = v.$slots[i];
      if (kind === "part") return now != null && now !== "" && !unclean.test(now);
      if (kind === "attrs" && now instanceof Map) return entriesOf(v, at, i) !== null;
      if (kind !== "list" && kind !== "among") return true;
      const { tags, rule, barred } = lists.get(at);
      const depth = chain.length;
      const here = under(path, at, v.$slots);
      chain.push(...tags);
      let ok;
      if (kind === "list") ok = look({ tag: rule.tag, children: now }, rule, here, barred, owner) === FITS;
      else {
        // Each has to be an element of the page's: a text could be one with the
        // next, and what is parsed any number.
        chain.push(rule.tag);
        const inside = (barred & ~rule.shuts) | rule.opens;
        ok = depth <= 400 && i.every(([step, j]) => {
          const first = index(step, v.$slots);
          return v.$slots[j].every((c, k) => fits(c, rule, childPath(here, first + k), inside, owner));
        });
      }
      chain.length = depth;
      return ok;
    };
    if (lists !== null && v.$plan.parts.every(takes)) return true;
    odd.add(path);
    return false;
  };

  // Whether the lists among the children that a plan makes have elements of the
  // same tags and keys in the same places, by its slots then and now. If so each
  // child is what it was, changed; if not, they are matched, as any other's are.
  const aligned = (parts, then, now) => parts.every(([kind, , places, keyed]) => {
    if (kind !== "among") return true;
    let keys = keyed.length;
    for (const [, i] of places) {
      if (then[i].length !== now[i].length) return false;
      for (let j = 0; j < now[i].length; j++) {
        const was = seen(then[i][j]);
        const { tag, key } = seen(now[i][j]);
        if (was.tag !== tag || was.key !== key) return false;
        if (key !== null) keys++;
      }
    }
    if (keys > 1) warnRepeated([...keyed, ...places.flatMap(([, i]) => now[i].map(seen))]);
    return true;
  });

  // The page's x, which shows was, comes to show v, by their plan: false, and
  // nothing is done, if it can't. All that the plan leads to is found before any
  // of it changes, as a script that runs meanwhile may take some of it away.
  const update = (x, was, v, path) => {
    const { parts } = v.$plan;
    const [then, now] = [was.$slots, v.$slots];
    if (!aligned(parts, then, now)) return false;
    // Each with the place it is at, for them to go through the page in order: what
    // a script does to a field meanwhile, the browser doesn't tell.
    const changes = [];
    let sorted = true;
    let to; // The place of the part looked at.
    const change = (how, place = to) => changes.push({ place, how });
    for (const [kind, at, i, name] of parts) {
      const stays = kind === "message" && (then[i] == null) === (now[i] == null);
      if (stays ? now[i] == null : kind !== "list" && kind !== "among" && then[i] === now[i]) continue;
      const entries = kind === "attrs" ? changed(then[i], now[i]) : null;
      if (entries?.length === 0) continue;
      const n = nodeOf(x, at, now);
      if (n === undefined) return false;
      const here = under(path, at, now);
      to = at.map((step) => index(step, now));
      if (stays) change(() => deliver(n, "data-path", here));
      else if (kind === "attr") change(() => put(n, name, now[i] == null ? null : clean(now[i])));
      else if (kind === "part") change(() => say(n, now[i]));
      else if (kind === "text") {
        const text = clean(now[i] ?? "", "");
        change(() => match(n, text === "" ? [] : [text], []));
      } else if (kind === "list") {
        const list = listOf({ tag: n.localName, children: now[i] }, here);
        change(() => match(n, list.now, list.at));
      } else if (kind === "among") {
        // This is the last part of an element, whatever its lists come before.
        if (changes.length) sorted = false;
        for (const [step, j] of i) {
          let k = index(step, now);
          let c = n.childNodes[k];
          for (const view of now[j]) {
            if (!c) return false;
            const [child, childAt] = [c, childPath(here, k)];
            change(() => patch(child, seen(view), childAt), [...to, k++]);
            c = c.nextSibling;
          }
        }
      } else {
        const names = entries === null ? [] : entriesOf(v, at, i);
        if (names.length) for (const [j, value] of entries) change(() => put(n, names[j], clean(value)));
        else {
          const all = childOf(v, at);
          change(() => patchAttributes(n, all, here));
        }
      }
    }
    if (!sorted) changes.sort((a, b) => inOrder(a.place, b.place));
    if (path === "") deliver(x, "data-version", showing);
    for (const { how } of changes) how();
    return true;
  };
  // The order of two places, each the indices leading there: what holds another is
  // before it.
  const inOrder = (a, b) => {
    for (let i = 0; i < a.length && i < b.length; i++) if (a[i] !== b[i]) return a[i] - b[i];
    return a.length - b.length;
  };

  // ── a view and the page ────────────────────────────────────────────────
  // fresh is n, of a view, as nodes for the page. They are made in a document
  // that is never shown, as the parser's are: an element of a page's own
  // becomes that once it is in the page, with all it holds. What was parsed may
  // be shown in many places, now and in the views to come, while sharing.
  let sharing = false;
  const inert = document.createElement("template").content.ownerDocument;
  // Parsed children come with their whole subtree, without a call to fresh
  // for each handler. Mark them before any connection callbacks can run.
  const markIncoming = (x) => {
    if (x.nodeType !== Node.ELEMENT_NODE) return;
    if (x.hasAttribute("data-path")) incoming.add(x);
    for (let c = x.firstChild; c; c = c.nextSibling) markIncoming(c);
  };
  const fresh = (n, path) => {
    if (typeof n === "string") return inert.createTextNode(n);
    if (n.nodeType !== undefined) {
      const x = sharing ? n.cloneNode(true) : n;
      markIncoming(x);
      return x;
    }
    const x = inert.createElement(n.tag);
    if (n.on.length) incoming.add(x);
    // The parser gives an element all it has at once: a field's value is what
    // its bounds, and then its type, make of it, and a video muted is silent.
    let all = attributesOf(n, path);
    const when = ([name]) => ["type", "value", ...delivery, "data-dang-key"].indexOf(name);
    if (n.tag === "input") all = [...all].sort((a, b) => when(a) - when(b));
    for (const [name, [, value]] of all) x.setAttribute(name, clean(value ?? ""));
    if (x.defaultMuted) x.muted = true;
    const { now, at } = listOf(n, path);
    for (let i = 0; i < now.length; i++) x.appendChild(fresh(now[i], at[i]));
    if (n.$plan !== undefined && !odd.has(path)) shows(x, n);
    return x;
  };

  // patch has the page's x be v, an element of its tag and key: morph, for a
  // view. The page is what v is compared with, not the view before it, so that
  // what a visitor or a script did to x goes, as it does on the server; but for
  // one of a plan, that is known without a look (see SHOWN).
  const patch = (x, v, path) => {
    const plan = odd.has(path) ? undefined : v.$plan;
    const cut = memo && cuts.get(path);
    if (cut || plan !== undefined || wrote.length) catchUp();
    if (patching.some(({ missed }) => missed)) return; // It is to be compared yet.
    if (cut?.v === v && !again && !repeated && !left.size) {
      const old = cut.reused && previousCuts.get(path);
      cut.node = x;
      cut.container = x.parentNode;
      cut.revision = revision;
      if (old && old.node === x && old.container === x.parentNode && old.revision === revision) {
        memo.counts.patchSkips++;
        return;
      }
    }
    const was = x[SHOWN];
    x[SHOWN] = plan && BUSY;
    const self = { x, planned: plan !== undefined && !again && was?.$plan === plan, missed: false };
    patching.push(self);
    self.planned = self.planned && update(x, was, v, path);
    if (!self.planned) compare(x, v, path);
    if (wrote.length) catchUp();
    // Not if one that it is in is to be, which has this right too.
    const lacks = () => !again && [...left].some((n) => away(n) && belongs(n, x));
    if ((self.missed || lacks()) && !patching.some((other) => other !== self && other.missed)) {
      // Once: in order, and by no plan, it misses nothing more.
      [again, repeated, self.planned, self.missed] = [true, true, false, false];
      compare(x, v, path);
      again = false;
      if (wrote.length) catchUp();
      // All that x holds had its own back. What is left of that is of no view, and goes
      // from wherever it is, if it was dropped or what it was in is gone. Else a script
      // took it once more, after that: it has what the view says of it, and stays there
      // until the next, which has it back.
      for (const n of left) {
        if (away(n) && !belongs(n, x)) continue;
        if (away(n)) {
          const { parent, dropped } = strays.get(n);
          if (dropped || !app.contains(parent)) take(n);
          else [n.parentNode, parent].forEach(forget);
        }
        left.delete(n);
      }
      if (wrote.length) catchUp();
    }
    patching.pop();
    if (x[SHOWN] === BUSY) shows(x, v);
  };
  const compare = (x, v, path) => {
    const all = patchAttributes(x, v, path);
    if (v.tag === "input") {
      // Not x's own by now: one that comes to be hidden has what was typed in it
      // as its value.
      const is = all ?? attributesOf(v, path);
      hold(x, is.has("checked"), clean(is.get("value")?.[1] ?? ""));
    }
    const { now, at } = listOf(v, path);
    if (v.tag === "textarea" && x.value !== (now[0] ?? "")) x.value = now[0] ?? "";
    match(x, now, at);
    if (v.tag === "select") choose(x);
  };
  // Its attributes alone: all it should have, if any wasn't as it should be.
  const patchAttributes = (x, v, path) => {
    const { attrs } = v;
    let has = v.key === null ? 0 : 1; // How many attributes x has that it should.
    let same = true;
    for (let i = 0; same && i < attrs.length; i++) {
      if (overridden(attrs, i)) continue;
      const is = x.getAttribute(attrs[i].name);
      const value = attrs[i].value ?? "";
      same = is === value || is === clean(value);
      has++;
    }
    if (!v.on.length) silence(x);
    if (same && v.on.length) has += deliver(x, "data-on", tokens(v.on)) + deliver(x, "data-path", path);
    if (same && path === "") has += deliver(x, "data-version", showing);
    if (same && x.attributes.length === has) return null;
    const all = attributesOf(v, path);
    for (const name of new Set([...[...x.attributes].map((a) => a.name), ...all.keys()])) {
      const value = all.has(name) ? clean(all.get(name)[1] ?? "") : null;
      if (delivery.includes(name)) deliveries.push([x, name, value]);
      else put(x, name, value);
    }
    return all;
  };
  // Kept though it is so by now: a script may change it before they are set.
  const deliver = (x, name, value) => {
    deliveries.push([x, name, value]);
    return x.hasAttribute(name) ? 1 : 0;
  };

  // Whether the page's x is of the kind of n, a node or a child of a view.
  const alike = (x, n) => {
    if (typeof n === "string") return x.nodeType === Node.TEXT_NODE;
    if (n.nodeType !== undefined) return kind(x) === kind(n);
    return x.nodeName === ruleOf(n.tag).name && x.getAttribute("data-dang-key") === n.key;
  };

  let send, sources;
  const connect = (deliver, requests) => {
    if (typeof window.dangConnect === "function") sources = window.dangConnect(handlerFor, reason, deliver, failed, requests);
  };
  const wanted = ({ live, faults }, batch) => {
    if (batch) for (const fault of faults) console.error(fault);
    if (sources) sources.wanted(live);
    else if (live.length) failed(); // commands.js didn't load.
  };
  // A failed batch may have been applied, even performed writes. Stop and
  // ask for an authoritative reload rather than replaying or going stale.
  const failed = () => stopped("Live updates stopped. Reload to check for changes. ");
  let notice;
  const stopped = (message) => {
    sources?.close();
    notice?.remove();
    const note = (notice = document.createElement("div"));
    note.id = "dang-expired";
    note.setAttribute("role", "alert");
    note.style.cssText =
      "position:fixed;top:0;left:0;right:0;z-index:2147483647;padding:.5em 1em;" +
      "background:#fff3cd;color:#664d03;border-bottom:1px solid #ffe69c;font:14px system-ui,sans-serif";
    note.textContent = message;
    const reload = document.createElement("a");
    reload.href = location.href;
    reload.textContent = "Reload";
    note.appendChild(reload);
    document.body.appendChild(note);
  };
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
    const take = (input, timed, done) => {
      queue.push([input, timed, done]);
      if (!busy) drain();
    };
    const drain = () => {
      busy = true;
      while (queue.length) {
        const [input, timed, done] = queue.shift();
        try {
          step(input, timed, done);
        } catch (err) {
          cuts.clear();
          memo?.discard();
          if (done) failed();
          reportError(err);
        } finally {
          previousCuts = null;
          done?.();
        }
      }
      busy = false;
    };
    const step = (input, timed, batch) => {
      const t0 = performance.now();
      const next = memo ? memo.take(input, runtime) : input(runtime);
      if (!next) return; // No view to apply.
      const t1 = performance.now();
      const html = lookThrough(next);
      const commands = JSON.parse(next.commands);
      if (sources || next.live?.length) wanted(JSON.parse(next.sources), batch);
      runtime = next;
      const t2 = performance.now();
      renderView(next, html);
      memo?.commit();
      const t3 = performance.now();
      if (timed) {
        const update = { fire: t1 - t0, html: t2 - t1, morph: t3 - t2 };
        if (memo) update.memo = memo.counts;
        stats.updates.push(update);
        if (stats.updates.length > 1000) stats.updates.shift();
      }
      perform(commands, answer, query);
    };
    const answer = (id, result) => take((r) => {
      const next = r.answer(id, result);
      if (next.completion == null) return next;
      // No message: retire the answer, run any next leg and leave the DOM alone.
      runtime = next;
      if (next.completion) console.error(next.completion);
      perform(JSON.parse(next.commands), answer, query);
      return null;
    });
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
    send = (ev) => {
      // Hold just the event's view while it waits. Answers ahead of it can
      // push that view out of the runtime's history. Decode and dispatch on
      // the runtime as it is when the event reaches the front of the queue.
      const view = runtime.viewAt(ev.version);
      take((r) => r.fireIn(view, ev.path, ev.type, ev.value, ev.checked, ev.key), true);
    };
    connect((read, done) => take((r) => {
      const batch = read();
      return batch && r.deliver(batch.id, batch.signals);
    }, false, done));
    renderView(runtime, lookThrough(runtime));
    if (sources || runtime.live?.length) wanted(JSON.parse(runtime.sources));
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
    const bootstrap = {};
    let syncing = 0;
    const push = (route, body, done) => {
      if (gone) return;
      if (route === "/sync") syncing++;
      queue.push([route, body, done]);
      if (!busy) pump();
    };
    send = (ev) => push("/event", ev);
    const answer = (id, result) => push("/answer", { id, result });
    // post posts body, returning the server's reply, or null if it is an
    // error. Where no reply comes, the connection cut, it posts the same
    // again. The server does what it asks once, knowing a queued post by
    // its key and a query's by its command's id, so what was
    // handled already is only answered again.
    const post = async (route, body, key) => {
      const url = route + "?visitor=" + visitor + (key ? "&post=" + key : "");
      for (let wait = 100; !gone; wait = Math.min(2 * wait, 5000)) {
        try {
          const res = await request(url, {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify(body),
            signal: route === "/deliver" ? AbortSignal.timeout(30000) : undefined,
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
            stopped("This page's session has expired. ");
          }
          return null;
        } catch (err) {
          if (route === "/deliver" && wait >= 800 && !gone) {
            // Stop the readers, not the visitor. Sync with the SAME key
            // before advancing the queue: visitor.once returns the lost
            // reply (including commands), or, if no attempt reached it,
            // the current state without dispatching the batch.
            failed();
            return post("/sync", { views: body.views }, key);
          }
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
      let view = null;
      let onlyIfNew = false;
      let held = [];
      while (queue.length) {
        const [route, input, done] = queue.shift();
        const body = done ? input() : input;
        if (!body) {
          // The source was retired or its cursor conflict resolved.
          done?.();
          continue;
        }
        // Every post says which views the next events may be from. The server
        // keeps those, and the one it replies with, until the next post. They
        // are the view on the page, since a reply's is rendered only when no
        // event waits, and the one before it, if rendering fired an event
        // that waits still.
        const waiting = queue.filter(([route]) => route === "/event").map(([, ev]) => ev.version);
        const views = [...new Set([...waiting, version()])];
        const res = await post(route, { ...body, views }, page + "." + ++posts);
        if (route === "/sync") syncing--;
        let cmds = res ? res.commands : [];
        // Unchanged means the server already sent this view, not that this
        // document shows it. Don't replace a render waiting on queued events.
        if (res && (!res.unchanged || view === null)) {
          view = res;
          onlyIfNew = res.unchanged || input === bootstrap;
        }
        try {
          for (const report of res?.reports || []) console.error(report);
          if (res?.sources) wanted(res.sources, done);
          else if (res && sources) failed();
          if (!res && !gone && (done || (sources && route === "/sync"))) failed();
          if (view && !queue.some(([route]) => route === "/event")) {
            // On Back even an unchanged reply can bring a newer view. If
            // already displayed, leave uncommitted field edits alone.
            if (!onlyIfNew || view.version !== displayed) {
              showing = String(view.version);
              render(view.html);
              displayed = view.version;
            }
            view = null;
          }
          if (!view) {
            cmds = held.concat(cmds);
            held = [];
          } else {
            const waits = (cmd) => cmd.rendered || cmd.module === "dom";
            held.push(...cmds.filter(waits));
            cmds = cmds.filter((cmd) => !waits(cmd));
          }
          perform(cmds, answer, query);
        } catch (err) {
          if (sources) failed();
          console.error(err);
        } finally {
          done?.();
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
    // leave one for the queue. Share the other five between at most
    // four requests and up to three running readers, in either start order.
    const queries = [];
    let sending = 0;
    const query = (cmd) => {
      queries.push(cmd.id);
      sendQueries();
    };
    const sendQueries = () => {
      while (sending < 4 && sending + (sources?.running ?? 0) < 5 && queries.length) {
        sending++;
        post("/perform", { id: queries.shift() }).then(() => {
          sending--;
          // One sync waiting takes the answers of every query before it.
          if (!gone && queue.at(-1)?.[0] !== "/sync") push("/sync", {});
          sendQueries();
        });
      }
    };
    // A request's answer may retire a waiting reader. Don't start one
    // from an older list before the queued sync reconciles that answer.
    connect((read, done) => push("/deliver", read, done), { slots: () => (syncing ? 0 : 5 - sending), sendQueries });
    // Back can load the original document for an existing visitor. Even
    // an initially empty list may now have readers: ask before connecting.
    if (app.dataset.sources) push("/sync", bootstrap);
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
  //
  // match has the children of from become now: a list of nodes, or of a view's
  // children (see listed), whose places in the view are paths.
  function match(from, now, paths) {
    const first = from.firstChild;
    if (first === null && now.length === 0) return;
    if (now.length === 1 && typeof now[0] === "string" && first?.nodeType === Node.TEXT_NODE && first.nextSibling === null) return morph(first, now[0]);
    let old = [];
    for (let x = first; x !== null; x = x.nextSibling) old.push(x);
    let astir = false; // Whether a script took any from its place, or to this.
    if (again || strays.size) catchUp(); // What from was given may have had a script run.
    if (strays.size) {
      const own = unstrayed(from, old);
      astir = own.length !== old.length || own.some((n, i) => n !== old[i]);
      for (const n of old) if (away(n)) left.add(n); // Passed over here, so that the next view looks.
      old = own;
    }
    let same = old.length === now.length;
    let keyed = false;
    for (let i = 0; i < now.length; i++) {
      if (keyOf(now[i]) !== null) keyed = true;
      if (same && !alike(old[i], now[i])) same = false;
    }
    if (!same && !keyed) keyed = old.some((n) => keyOf(n) !== null);
    if (keyed) {
      warnRepeated(old);
      warnRepeated(now);
    }
    // Gone through again, one that isn't there any more isn't to be had of its next:
    // those after it are there yet, maybe with the focus.
    if (astir || ((keyed || again) && !same)) return settle(from, old, now, paths);
    for (let i = 0; i < now.length; i++) {
      if (i < old.length) morph(old[i], now[i], paths[i]);
      else move(from, add(now[i], paths[i]), null);
    }
    for (let i = now.length; i < old.length; i++) take(old[i]);
  }

  // The children of from, old, become now, by their kind.
  function settle(from, old, now, paths) {
    const waiting = new Map();
    for (const n of old) {
      const same = waiting.get(kind(n));
      if (same) same.push(n);
      else waiting.set(kind(n), [n]);
    }
    const kept = now.map((n) => waiting.get(kind(n))?.shift() ?? null);
    for (const gone of waiting.values()) gone.forEach(take);
    kept.forEach((o, i) => o && morph(o, now[i], paths[i]));

    // The child holding the focus stays where it is, and the others move
    // around it: taken from the page, even to be put back, it would lose it.
    let focused = document.activeElement;
    while (focused && focused.parentNode !== from) focused = focused.parentNode;
    //
    // A script that ran meanwhile (an element of a page's own hears of a change
    // at once) may have taken a child away, or moved it: where each is now is
    // what counts, and may change with every one put in its place.
    const at = new Map([...from.childNodes].map((n, i) => [n, i]));
    const stays = longestRun(kept.map((o) => at.get(o) ?? -1), focused ? kept.indexOf(focused) : -1);
    const all = [...kept];
    for (let i = now.length - 1; i >= 0; i--) {
      const n = (all[i] ??= add(now[i], paths[i]));
      if ((stays.has(i) && n.parentNode === from) || n.contains(from)) continue; // It can't be put in itself.
      let j = i + 1;
      while (j < all.length && all[j].parentNode !== from) j++;
      // moveBefore keeps what an element loses when it is taken from the page
      // (a frame's document, scroll positions), where the browser has it. It
      // takes none that was taken away already.
      const how = from.moveBefore && rootOf(n) === rootOf(from) ? "moveBefore" : "insertBefore";
      move(from, place(n), all[j] ?? null, how);
    }
  }
  function rootOf(n) {
    return n.getRootNode({ composed: true });
  }

  // A child is a node, or of a view, a string or an element (see listed).
  function keyOf(n) {
    if (typeof n === "string") return null;
    if (n.nodeType === undefined) return n.key;
    return n.nodeType === Node.ELEMENT_NODE ? n.getAttribute("data-dang-key") : null;
  }

  function nameOf(n) {
    return typeof n === "string" ? "#text" : n.nodeName ?? ruleOf(n.tag).name;
  }

  // What a child is matched by: its tag, which has no space, and its key.
  function kind(n) {
    const key = keyOf(n);
    return key === null ? nameOf(n) : nameOf(n) + " " + key;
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
        console.warn("several sibling <" + nameOf(n).toLowerCase() + "> have the key " + JSON.stringify(keyOf(n)) + ": they are told apart by their order only");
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

  function morph(x, y, path) {
    // Put in in this view, it isn't gone through: what a script did to it stays until
    // the next, which is to look.
    if (again && made.get(x) === y) return forget(x);
    if (typeof y === "string") {
      if (x.nodeType !== Node.TEXT_NODE) swap(x, fresh(y));
      else if (x.nodeValue !== y) say(x, y);
      return;
    }
    if (y.nodeType === undefined) {
      if (alike(x, y)) patch(x, y, path);
      else swap(x, add(y, path));
      return;
    }
    if (x.nodeType !== y.nodeType || x.nodeName !== y.nodeName) {
      swap(x, add(y));
      return;
    }
    x[SHOWN] = undefined; // It shows what was parsed.
    if (sharing && plainly.has(y) && x.isEqualNode(y)) {
      // Unless more may be said yet of where events go, in it too.
      catchUp();
      if (!again && astray.length === 0) return;
    }
    if (x.nodeType === Node.TEXT_NODE) {
      if (x.nodeValue !== y.nodeValue) say(x, y.nodeValue);
      return;
    }
    if (x.nodeType !== Node.ELEMENT_NODE) return;
    if (!y.hasAttribute("data-on")) silence(x);
    for (const name of new Set([...x.attributes, ...y.attributes].map((a) => a.name))) {
      const value = y.getAttribute(name);
      if (delivery.includes(name)) deliveries.push([x, name, value]);
      else put(x, name, value);
    }
    if (x.tagName === "INPUT") {
      hold(x, y.hasAttribute("checked"), y.getAttribute("value"));
    } else if (x.tagName === "TEXTAREA") {
      if (x.value !== y.textContent) x.value = y.textContent;
    }
    match(x, [...y.childNodes], []);
    if (x.tagName === "SELECT") choose(x);
  }

  // Attributes set what a field starts with; what it holds is a property: that
  // of input x becomes what the view's attributes say.
  function hold(x, checked, value) {
    if (x.type === "checkbox" || x.type === "radio") x.checked = checked;
    else if (x.value !== (value ?? "")) x.value = value ?? "";
  }

  // A select chooses among the options it has as each comes, goes or moves:
  // what the view chose is known once they are all there.
  // Where that is none, one that drops down has its first one that isn't
  // disabled, which WebKit doesn't always go back to by itself.
  function choose(x) {
    const options = [...x.options];
    for (const option of options) option.selected = option.hasAttribute("selected");
    if (!x.multiple && x.size < 2 && !options.some((option) => option.hasAttribute("selected"))) {
      const first = options.find((option) => !option.matches(":disabled"));
      if (first) first.selected = true;
    }
  }
})();
