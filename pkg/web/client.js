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

  // rendering has change make the page's view the next one.
  const rendering = (change) => {
    leaving = version();
    try {
      change();
    } finally {
      for (const [el, name, value] of deliveries) put(el, name, value);
      deliveries = [];
      leaving = null;
    }
  };

  // render renders a view as its HTML, which is all that a server sends of it.
  const render = (html) => {
    const next = document.createElement("template");
    next.innerHTML = html;
    rendering(() => match(app, [...next.content.childNodes], []));
  };

  // renderView renders the view of the runtime next as it has it, if html, what
  // lookThrough said of it, is null; else as that.
  const renderView = (next, html) => {
    if (html !== null) return render(html);
    sharing = true;
    try {
      rendering(() => match(app, [next.tree], [""]));
    } finally {
      sharing = false;
    }
  };

  // put sets an attribute, or with null removes it.
  const put = (el, name, value) => {
    if (el.getAttribute(name) === value) return;
    if (value === null) el.removeAttribute(name);
    else el.setAttribute(name, value);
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
  let viewing = null; // The runtime whose view it is,
  let showing = ""; // and the view's version.
  let chain = []; // The tags of the elements that hold the one looked at.
  let mixed = new Map(); // The children of those that hold something parsed, by view and path.
  let parsed = new Map(); // What was parsed, by what holds it and its HTML,
  let before = new Map(); // and what the view before this one had of that.
  let said = new Map(); // The HTML of an app's own views, by path: each is asked once.
  const lookThrough = (next) => {
    [viewing, showing] = [next, String(next.version)];
    [chain, mixed, before, parsed, said] = [[], new Map(), parsed, new Map(), new Map()];
    const whole = fits(next.tree, top, "", 0);
    before.clear();
    return whole ? null : written(next.tree, "");
  };

  // Whether v, in an element of the rule parent, is an element that can be taken as
  // it is, with all it holds.
  const fits = (v, parent, path, barred) => {
    if (sortOf(v) !== ELEMENT) return false;
    const r = fit(v, parent, barred);
    return r !== null && look(v, r, path, barred) === FITS;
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
  const look = (v, r, path, barred) => {
    const { children } = v;
    if (r.void) return children.length ? 0 : FITS;
    if (chain.length > 400) return ENOUGH; // Parsers stop nesting, past 500.
    const inside = (barred & ~r.shuts) | r.opens;
    let nodes = null;
    chain.push(v.tag);
    try {
      for (let i = 0; i < children.length; i++) {
        const c = children[i];
        const sort = sortOf(c);
        if (sort === TEXT) {
          if (r.strict && c.value !== "") return 0;
          if (r.raw && c.value.includes("<")) return 0;
          if (r.text && c.value.includes("\0")) return 0; // Firefox drops a newline after it.
          continue;
        }
        if (r.text) return 0;
        const at = childPath(path, i);
        let tried = 0;
        const own = sort === ELEMENT ? fit(c, r, inside) : null;
        if (own !== null) {
          tried = look(c, own, at, inside);
          if (tried === FITS) continue;
        }
        if (tried >= ENOUGH || r.strict || r.own) return tried;
        const got = parse(c, sort, at);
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
  const parse = (v, sort, path) => {
    const html = written(v, path);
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
  const written = (v, path) => {
    const sort = sortOf(v);
    if (sort === TEXT) return escaped(v.value);
    if (sort === RAW) return v.markup;
    if (sort === OWN) {
      if (!said.has(path)) said.set(path, viewing.markup(v));
      return said.get(path);
    }
    const { tag, children } = v;
    const inside = v.rawText ? children.map((c) => (sortOf(c) === TEXT ? c.value : c.markup ?? null)) : children.map((c, i) => written(c, childPath(path, i)));
    const refused =
      v.attrs.some((a) => !/^[^\s"'>/=\x00-\x1f\x7f]+$/.test(a.name)) ||
      (v.void && children.length) ||
      (v.rawText && (children.some((c) => ![TEXT, RAW].includes(sortOf(c))) || inside.join("").toLowerCase().includes("</" + tag)));
    if (refused) {
      // The library says why, of the element alone: what it holds was asked.
      const alone = v.$clone();
      if (!v.void && !v.rawText) alone.children = [];
      viewing.markup(alone);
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
      const c = children[i];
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

  // ── a view and the page ────────────────────────────────────────────────
  // fresh is n, of a view, as nodes for the page. They are made in a document
  // that is never shown, as the parser's are: an element of a page's own
  // becomes that once it is in the page, with all it holds. What was parsed may
  // be shown in many places, now and in the views to come, while sharing.
  let sharing = false;
  const inert = document.createElement("template").content.ownerDocument;
  const fresh = (n, path) => {
    if (typeof n === "string") return inert.createTextNode(n);
    if (n.nodeType !== undefined) return sharing ? n.cloneNode(true) : n;
    const x = inert.createElement(n.tag);
    // The parser gives an element all it has at once: a field's value is what
    // its bounds, and then its type, make of it, and a video muted is silent.
    let all = attributesOf(n, path);
    const when = ([name]) => ["type", "value", ...delivery, "data-dang-key"].indexOf(name);
    if (n.tag === "input") all = [...all].sort((a, b) => when(a) - when(b));
    for (const [name, [, value]] of all) x.setAttribute(name, clean(value ?? ""));
    if (x.defaultMuted) x.muted = true;
    const { now, at } = listOf(n, path);
    for (let i = 0; i < now.length; i++) x.appendChild(fresh(now[i], at[i]));
    return x;
  };

  // patch has the page's x be v, an element of its tag and key: morph, for a
  // view. The page is what v is compared with, not the view before it, so that
  // what a visitor or a script did to x goes, as it does on the server.
  const patch = (x, v, path) => {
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
  const deliver = (x, name, value) => {
    const is = x.getAttribute(name);
    if (is !== value) deliveries.push([x, name, value]);
    return is === null ? 0 : 1;
  };

  // Whether the page's x is of the kind of n, a node or a child of a view.
  const alike = (x, n) => {
    if (typeof n === "string") return x.nodeType === Node.TEXT_NODE;
    if (n.nodeType !== undefined) return kind(x) === kind(n);
    return x.nodeName === ruleOf(n.tag).name && x.getAttribute("data-dang-key") === n.key;
  };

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
      const html = lookThrough(next);
      const commands = JSON.parse(next.commands);
      runtime = next;
      const t2 = performance.now();
      renderView(next, html);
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
    renderView(runtime, lookThrough(runtime));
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
  //
  // match has the children of from become now: a list of nodes, or of a view's
  // children (see listed), whose places in the view are paths.
  function match(from, now, paths) {
    const first = from.firstChild;
    if (first === null && now.length === 0) return;
    if (now.length === 1 && typeof now[0] === "string" && first?.nodeType === Node.TEXT_NODE && first.nextSibling === null) return morph(first, now[0]);
    const old = [];
    for (let x = first; x !== null; x = x.nextSibling) old.push(x);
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
    if (keyed && !same) return settle(from, old, now, paths);
    for (let i = 0; i < now.length; i++) {
      if (i < old.length) morph(old[i], now[i], paths[i]);
      else from.appendChild(fresh(now[i], paths[i]));
    }
    for (let i = now.length; i < old.length; i++) old[i].remove();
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
    for (const gone of waiting.values()) gone.forEach((n) => n.remove());
    kept.forEach((o, i) => o && morph(o, now[i], paths[i]));

    // The child holding the focus stays where it is, and the others move
    // around it: taken from the page, even to be put back, it would lose it.
    let focused = document.activeElement;
    while (focused && focused.parentNode !== from) focused = focused.parentNode;
    const at = new Map(old.map((n, i) => [n, i]));
    const stays = longestRun(kept.map((o) => (o ? at.get(o) : -1)), focused ? kept.indexOf(focused) : -1);
    let next = null;
    for (let i = now.length - 1; i >= 0; i--) {
      const n = kept[i] ?? fresh(now[i], paths[i]);
      // moveBefore keeps what an element loses when it is taken from the page
      // (a frame's document, scroll positions), where the browser has it.
      if (kept[i] && !stays.has(i) && from.moveBefore) from.moveBefore(n, next);
      else if (!stays.has(i)) from.insertBefore(n, next);
      next = n;
    }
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
    if (typeof y === "string") {
      if (x.nodeType !== Node.TEXT_NODE) x.replaceWith(y);
      else if (x.nodeValue !== y) x.nodeValue = y;
      return;
    }
    if (y.nodeType === undefined) {
      if (alike(x, y)) patch(x, y, path);
      else x.replaceWith(fresh(y, path));
      return;
    }
    if (x.nodeType !== y.nodeType || x.nodeName !== y.nodeName) {
      x.replaceWith(fresh(y));
      return;
    }
    if (sharing && plainly.has(y) && x.isEqualNode(y)) return;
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
